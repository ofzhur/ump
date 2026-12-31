// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/talos"
	"github.com/ofzhur/ump/pkg/disks"
)

// newTalosSpec is the installer's input for a machine of the cluster, whose
// part talos change may change.
func newTalosSpec(t *testing.T, cluster *Talos, change func(spec, part map[string]any)) []byte {
	t.Helper()
	config, err := cluster.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	part := map[string]any{
		"platform": "metal", "machine_config": base64.StdEncoding.EncodeToString(config), "network": "add", "address": "",
		"host_route": true, "erase_others": false, "volume_labels": []string{},
	}
	spec := map[string]any{"os": "talos-1.15", "hostname": "web-01", "users": []string{}, "talos": part}
	if change != nil {
		change(spec, part)
	}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newCluster(t *testing.T, machine string, answer TalosAnswer) *Talos {
	t.Helper()
	cluster, err := NewTalos(machine)
	if err != nil {
		t.Fatal(err)
	}
	cluster.Answer = answer
	return cluster
}

// TestTalosConfig: the file of a cluster is one that ump takes, with the
// authority whose key the test has.
func TestTalosConfig(t *testing.T) {
	for _, machine := range []string{talos.ControlPlane, talos.Worker} {
		cluster := newCluster(t, machine, TalosConfirmed)
		data, err := cluster.MachineConfig()
		if err != nil {
			t.Fatal(err)
		}
		c, err := talos.Parse(data)
		if err != nil {
			t.Fatalf("%s: %v", machine, err)
		}
		if i := c.Info(); i.MachineType != machine || i.Cluster != "example" || i.Endpoint != "https://192.0.2.10:6443" || i.Hostname != "" {
			t.Errorf("%s: %+v", machine, i)
		}
		if cas := c.Authorities(); len(cas) != 1 || !slices.Equal(cas[0].Raw, cluster.CA.Certificate[0]) {
			t.Errorf("%s: %d authorities", machine, len(cas))
		}
		if !strings.Contains(string(data), PlantedToken) {
			t.Errorf("%s: the file has no planted secret", machine)
		}
	}
}

// TestTalosRuns drives an installation from outside: the files that lie in
// memory, the record, and what answers on port 50000 afterwards.
func TestTalosRuns(t *testing.T) {
	key, ctx := newKey(t), context.Background()
	for answer, want := range map[TalosAnswer]iinst.TalosAnswer{
		TalosConfirmed: iinst.TalosConfirmed, TalosOpen: iinst.TalosOpen, TalosOtherCluster: iinst.TalosOtherCluster,
		TalosReplay: iinst.TalosElse, TalosNoTLS: iinst.TalosElse, TalosHangs: iinst.TalosElse, TalosSilent: iinst.TalosNothing, TalosNoTable: iinst.TalosNothing,
	} {
		t.Run(string("answer "+answer), func(t *testing.T) {
			cluster := newCluster(t, talos.ControlPlane, answer)
			m := start(t, Options{Talos: cluster})
			c := image(t, m, key)
			if got := m.Files(); len(got) != 0 {
				t.Fatalf("files before anything was sent: %q", slices.Collect(maps.Keys(got)))
			}
			spec := newTalosSpec(t, cluster, nil)
			if out, status := run(t, c, iinst.PrepareCommand("https://example.net/dl", nil), spec); status != 0 {
				t.Fatalf("prepare: %q %d", out, status)
			}
			if got := m.Files(); len(got) != 1 || string(got[iinst.SpecPath]) != string(spec) {
				t.Errorf("files after the specification: %q", slices.Collect(maps.Keys(got)))
			}
			if out, status := run(t, c, iinst.RunnerStartCommand("one", nil), nil); status != 0 {
				t.Fatalf("start: %q %d", out, status)
			}
			for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				out, _ := run(t, c, iinst.RunnerStatusCommand, nil)
				if out == "exited one 0\n" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the status: %q", out)
				}
			}
			config, _ := cluster.MachineConfig()
			if got := m.Files(); len(got) != 2 || string(got[iinst.TalosDir+"/config.yaml"]) != string(config) {
				t.Errorf("files after the run: %q", slices.Collect(maps.Keys(got)))
			}
			rec, _ := run(t, c, iinst.RecordCommand, nil)
			if keys, facts := iinst.ParseRecord(rec); len(keys) != 0 || facts["os"] != "talos-1.15" || facts["hostname"] != "web-01" ||
				facts["talos_platform"] != "metal" || facts["admin"] != "" || facts["boot_disk"] == "" || strings.Contains(rec, PlantedToken) {
				t.Errorf("the record: %q", rec)
			}
			// the file that was sent goes alone, then everything
			if _, status := run(t, c, iinst.TalosCleanSent, nil); status != 0 || len(m.Files()) != 1 || m.Files()[iinst.SpecPath] != nil {
				t.Errorf("without the file that was sent: %d, %q", status, slices.Collect(maps.Keys(m.Files())))
			}
			if _, status := run(t, c, iinst.TalosClean, nil); status != 0 || len(m.Files()) != 0 {
				t.Errorf("cleaned: %d, %q", status, slices.Collect(maps.Keys(m.Files())))
			}

			run(t, c, iinst.RebootCommand, nil)
			if answer == TalosNoTable {
				// (a machine whose disks start nothing keeps booting)
				time.Sleep(50 * time.Millisecond)
			} else if err := waitInstalled(m); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Dial(ctx, "tcp", net.JoinHostPort(m.Address(), "22")); err == nil {
				t.Error("a Talos has no SSH")
			}
			conn, err := m.Dial(ctx, "tcp", net.JoinHostPort(m.Address(), "50000"))
			if want == iinst.TalosNothing {
				if err == nil {
					conn.Close()
					t.Error("port 50000 answers")
				}
				if !errors.Is(err, syscall.ECONNREFUSED) || (m.System() == SystemInstalled) != (answer == TalosSilent) {
					t.Errorf("%s: %v", m.System(), err)
				}
				return
			}
			if err != nil {
				t.Fatalf("port 50000: %v", err)
			}
			ca, err := x509.ParseCertificate(cluster.CA.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			ask, cancel := ctx, context.CancelFunc(func() {})
			if answer == TalosHangs {
				ask, cancel = context.WithTimeout(ctx, 200*time.Millisecond)
			}
			defer cancel()
			if got := iinst.AskTalos(ask, conn, []*x509.Certificate{ca}); got != want {
				t.Errorf("the answer %d, want %d", got, want)
			}
			if p := m.Problems(); len(p) != 0 {
				t.Errorf("problems: %q", p)
			}
		})
	}
}

// TestTalosRefused: what the installer refuses of the part talos before it
// writes, in its words.
func TestTalosRefused(t *testing.T) {
	cluster := newCluster(t, talos.Worker, TalosConfirmed)
	for name, x := range map[string]struct {
		change func(spec, part map[string]any)
		args   []string
		want   string
	}{
		"none":               {func(spec, part map[string]any) { delete(spec, "talos") }, nil, "Talos needs a newer ump: this one sends no machine configuration"},
		"another system":     {func(spec, part map[string]any) { spec["os"] = "ubuntu-26.04" }, nil, "ubuntu-26.04 is not Talos"},
		"a field more":       {func(spec, part map[string]any) { part["wipe"] = true }, nil, "it has a field that this installer does not know"},
		"another type":       {func(spec, part map[string]any) { part["host_route"] = "yes" }, nil, "a value of another type"},
		"no platform":        {func(spec, part map[string]any) { delete(part, "platform") }, nil, "platform is not metal or hcloud"},
		"no configuration":   {func(spec, part map[string]any) { part["machine_config"] = "" }, nil, "machine_config is not a text in base64"},
		"not base64":         {func(spec, part map[string]any) { part["machine_config"] = PlantedToken }, nil, "a value of another type"},
		"no network":         {func(spec, part map[string]any) { part["network"] = "guess" }, nil, "network is not add or keep"},
		"a network at cloud": {func(spec, part map[string]any) { part["platform"] = "hcloud" }, nil, "network is not add or keep"},
		"no labels":          {func(spec, part map[string]any) { delete(part, "volume_labels") }, nil, "volume_labels is not a list"},
		"others, checked":    {func(spec, part map[string]any) { part["erase_others"] = true }, []string{"--checked"}, "erase_others does not go with --checked"},
		"two disks": {func(spec, part map[string]any) { spec["disks"] = []string{"/dev/sda", "/dev/sdb"} }, []string{"--checked"},
			"Talos takes one disk, and the specification names 2"},
		"a mirror that is no bool": {func(spec, part map[string]any) { part["mirror"] = "yes" }, nil, "a value of another type"},
		"a mirror of every disk":   {func(spec, part map[string]any) { part["mirror"] = true }, nil, "a mirror takes two disks, and the specification names 0"},
		"a mirror of one disk": {func(spec, part map[string]any) { part["mirror"], spec["disks"] = true, []string{"/dev/sda"} }, []string{"--checked"},
			"a mirror takes two disks, and the specification names 1"},
		"a mirror of three disks": {func(spec, part map[string]any) {
			part["mirror"], spec["disks"] = true, []string{"/dev/nvme0n1", "/dev/sda", "/dev/sdb"}
		}, nil, "a mirror takes two disks, and the specification names 3"},
		"a mirror of two sizes": {func(spec, part map[string]any) {
			part["mirror"], spec["disks"] = true, []string{"/dev/nvme0n1", "/dev/sda"}
		}, nil, "/dev/nvme0n1 has 512110190592 bytes and /dev/sda has 4000787030016: a mirror takes two disks of one size (they may differ by 64 MiB)"},
		"one GUID for two disks": {func(spec, part map[string]any) {
			spec["disks"] = []string{"/dev/nvme0n1", "/dev/sda"}
			spec["os"] = "debian-13"
			delete(spec, "talos")
			spec["expect"] = map[string]any{"boot_id": "BOOT", "disks": []any{}}
			spec["table_guids"] = map[string]string{"/dev/nvme0n1": "0f0e0d0c-1b2a-4394-8877-665544332211", "/dev/sda": "0F0E0D0C-1B2A-4394-8877-665544332211"}
		}, []string{"--checked"}, "table_guids gives two disks one GUID"},
	} {
		t.Run(name, func(t *testing.T) {
			m, key := start(t, Options{Talos: cluster}), newKey(t)
			c := image(t, m, key)
			before := m.Disks()
			spec := bytes.ReplaceAll(newTalosSpec(t, cluster, x.change), []byte("BOOT"), []byte(before.Boot))
			out, status := run(t, c, iinst.InstallerCommand("https://example.net/dl", nil, "", x.args), spec)
			if status != 2 || !strings.Contains(out, x.want) || strings.Contains(out, PlantedToken) {
				t.Errorf("%d %q, want %q", status, out, x.want)
			}
			if after := m.Disks(); len(after.Disks) != len(before.Disks) || after.Disks[0].Table != before.Disks[0].Table {
				t.Error("it wrote to a disk")
			}
		})
	}
}

// TestTalosMirror: the installer leaves an array over two whole disks, which
// have no table of their own, also where it fails; its record names both
// disks and the array.
func TestTalosMirror(t *testing.T) {
	cluster, key := newCluster(t, talos.ControlPlane, TalosConfirmed), newKey(t)
	of := func(s *disks.Survey) (uuid string) {
		t.Helper()
		var array *disks.Thing
		members := 0
		for i := range s.Things {
			switch x := &s.Things[i]; x.Kind {
			case disks.KindArray:
				if x.Name == "md127" {
					array = x
				}
			case disks.KindWholeDisk:
				if x.Holds == "linux_raid_member" && x.Label == "talos:boot" {
					members++
				}
			default:
				t.Errorf("%s is left of what was there", x.Name)
			}
		}
		i := slices.IndexFunc(s.Groups, func(g disks.Group) bool { return g.Name == "boot" })
		if array == nil || members != 2 || i < 0 || s.Groups[i].Level != "raid1" || len(s.Groups[i].Disks) != 2 || s.Groups[i].Missing != 0 {
			t.Fatalf("the disks: %+v", s)
		}
		// (as the installer has it: 64 MiB less than the smaller disk, in whole MiB)
		if least := min(s.Disks[0].Size, s.Disks[1].Size); array.Size != least>>20<<20-64<<20 || s.Disks[0].Table+s.Disks[1].Table != "" {
			t.Errorf("the array has %d bytes, and the disks have the tables %q and %q", array.Size, s.Disks[0].Table, s.Disks[1].Table)
		}
		return s.Groups[i].UUID
	}
	mirror := func(spec, part map[string]any) {
		part["mirror"], spec["disks"] = true, []string{"/dev/nvme0n1", "/dev/sda"}
	}
	for _, how := range []Outcome{Succeed, Fail} {
		m := start(t, Options{Talos: cluster, Install: how})
		s := m.Disks()
		s.Disks[1].Size = s.Disks[0].Size + 5<<20 // (a few sectors more)
		if err := m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		c := image(t, m, key)
		out, status := run(t, c, iinst.InstallerCommand("https://example.net/dl", nil, "", nil), newTalosSpec(t, cluster, mirror))
		if (status == 0) != (how == Succeed) {
			t.Fatalf("%d %q", status, out)
		}
		uuid := of(m.Disks())
		if again := m.Disks(); m.SetDisks(again) != nil || of(m.Disks()) != uuid {
			t.Error("the disks described again are others")
		}
		if how != Succeed {
			continue
		}
		rec, _ := run(t, c, iinst.RecordCommand, nil)
		if _, facts := iinst.ParseRecord(rec); facts["disks"] != "/dev/nvme0n1,/dev/sda" || facts["boot_disk"] != "/dev/nvme0n1" || facts["talos_mirror"] != uuid || len(uuid) != 32 {
			t.Errorf("the array is %s, and the record %q", uuid, rec)
		}
		// one of the two dies
		if err := m.LoseDisk("sda"); err != nil {
			t.Fatal(err)
		}
		if g := m.Disks().Groups; len(g) != 1 || g[0].Missing != 1 {
			t.Errorf("with one disk: %+v", g)
		}
	}
}

// TestTalosWithoutCluster: a Machine that nobody told of Talos installs it
// as well, and then nothing answers.
func TestTalosWithoutCluster(t *testing.T) {
	m, key := start(t, Options{}), newKey(t)
	c := image(t, m, key)
	if out, status := run(t, c, iinst.InstallerCommand("https://example.net/dl", nil, "", nil), newTalosSpec(t, newCluster(t, talos.Worker, ""), nil)); status != 0 {
		t.Fatalf("%d %q", status, out)
	}
	run(t, c, iinst.RebootCommand, nil)
	if err := waitInstalled(m); err != nil {
		t.Fatal(err)
	}
	for _, port := range []string{"22", "50000"} {
		if conn, err := m.Dial(context.Background(), "tcp", net.JoinHostPort(m.Address(), port)); err == nil {
			conn.Close()
			t.Errorf("port %s answers", port)
		}
	}
}

// waitInstalled dials the machine until its installed system runs.
func waitInstalled(m *Machine) error {
	for deadline := time.Now().Add(5 * time.Second); m.System() != SystemInstalled; time.Sleep(10 * time.Millisecond) {
		if conn, err := m.Dial(context.Background(), "tcp", net.JoinHostPort(m.Address(), "22")); err == nil {
			conn.Close()
		}
		if time.Now().After(deadline) {
			return errors.New("it does not start: " + m.System())
		}
	}
	return nil
}
