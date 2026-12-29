// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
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
	} {
		t.Run(name, func(t *testing.T) {
			m, key := start(t, Options{Talos: cluster}), newKey(t)
			c := image(t, m, key)
			before := m.Disks()
			out, status := run(t, c, iinst.InstallerCommand("https://example.net/dl", nil, "", x.args), newTalosSpec(t, cluster, x.change))
			if status != 2 || !strings.Contains(out, x.want) || strings.Contains(out, PlantedToken) {
				t.Errorf("%d %q, want %q", status, out, x.want)
			}
			if after := m.Disks(); len(after.Disks) != len(before.Disks) || after.Disks[0].Table != before.Disks[0].Table {
				t.Error("it wrote to a disk")
			}
		})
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
