// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	iprof "github.com/ofzhur/ump/internal/profile"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// What a storage has for Talos: the file of the installer's features, and a
// manifest.
const (
	talosCapabilities = `{"format": 1, "features": ["exact-disks", "writing-begins", "checked", "keep-plan", "talos", "talos-mirror"]}`
	talosManifest     = `{"format": 1, "os": "talos-1.15", "version": "1.15.0", "family": "talos",
		"platforms": {"metal": {"url": "https://example.com/metal.raw.zst"}, "hcloud": {"url": "https://example.com/hcloud.raw.zst"}},
		"talosctl": {"url": "https://example.com/talosctl"}}`
)

// talosStorage is a storage with these files, by their paths below its URL.
// One whose text is a number answers with that status.
func talosStorage(t *testing.T, files map[string]string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text, ok := files[strings.TrimPrefix(r.URL.Path, "/dl/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		status := 0
		if fmt.Sscanf(text, "%d", &status); status > 0 {
			w.WriteHeader(status)
			return
		}
		io.WriteString(w, text)
	}))
	t.Cleanup(s.Close)
	return s.URL + "/dl"
}

// talosFiles are the files of a storage that has Talos.
func talosFiles() map[string]string {
	return map[string]string{
		"install/capabilities.json":         talosCapabilities,
		"os/talos-1.15/amd64/manifest.json": talosManifest,
		"os/talos-1.15/arm64/manifest.json": talosManifest,
	}
}

// talosSpec is the specification of the profile of Talos 1.14, for 1.15.
func talosSpec(t *testing.T) *profile.Spec {
	t.Helper()
	data, err := os.ReadFile("../../profiles/talos-1.14.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := profile.Parse([]byte(strings.ReplaceAll(string(data), "talos-1.14", "talos-1.15")))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := p.Resolve(nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	spec.Hostname = "web-01"
	return spec
}

// talosRig is a rig with the disks of archive that installs Talos, and what
// the server ran.
type talosRig struct {
	*rig
	talos    *installtest.Talos
	commands []string // under rig.mu
}

func newTalosRig(t *testing.T, machine string, answer installtest.TalosAnswer, opts installtest.Options) *talosRig {
	t.Helper()
	cluster, err := installtest.NewTalos(machine)
	if err != nil {
		t.Fatal(err)
	}
	cluster.Answer = answer
	r := &talosRig{talos: cluster}
	opts.Talos = cluster
	asked := opts.Exec
	opts.Exec = func(c *installtest.Command) (int, bool) {
		r.mu.Lock()
		r.commands = append(r.commands, c.Line)
		r.mu.Unlock()
		if asked != nil {
			return asked(c)
		}
		return 0, false
	}
	r.rig = &rig{} // (a command may run before the next line is done)
	r.rig = newDisksRig(t, opts)
	r.in.Spec, r.in.Storage = talosSpec(t), talosStorage(t, talosFiles())
	if r.in.MachineConfig, err = cluster.MachineConfig(); err != nil {
		t.Fatal(err)
	}
	r.in.Waits.System = 300 * time.Millisecond
	return r
}

// answer changes what answers on the installed server.
func (r *talosRig) answer(a installtest.TalosAnswer) {
	r.m.Configure(func(o *installtest.Options) {
		c := *o.Talos
		c.Answer = a
		o.Talos = &c
	})
}

// leaks says whether a text has a secret of the machine configuration: its
// token as it is, in hexadecimal digits, or in base64 wherever it stands in
// the text that was encoded, or the key of the authority.
func (r *talosRig) leaks(text string) bool {
	secrets := []string{installtest.PlantedToken, hex.EncodeToString([]byte(installtest.PlantedToken))}
	for i := range 3 {
		b := base64.StdEncoding.EncodeToString([]byte(strings.Repeat(" ", i) + installtest.PlantedToken))
		secrets = append(secrets, b[4:len(b)-4])
	}
	key, err := x509.MarshalPKCS8PrivateKey(r.talos.CA.PrivateKey)
	if err != nil {
		r.t.Fatal(err)
	}
	secrets = append(secrets, base64.StdEncoding.EncodeToString(key))
	return slices.ContainsFunc(secrets, func(s string) bool { return strings.Contains(text, s) })
}

// check is rig.check, and looks for the secrets of the machine configuration
// everywhere but in the installer's input.
func (r *talosRig) check(errs ...error) {
	r.t.Helper()
	r.rig.check(errs...)
	r.mu.Lock()
	all := append(slices.Clone(r.progress), r.output.String())
	all = append(all, r.commands...)
	for _, cp := range r.records {
		data, _ := json.Marshal(cp)
		all = append(all, string(data), fmt.Sprintf("%+v", cp))
	}
	r.mu.Unlock()
	for _, err := range errs {
		if err != nil {
			all = append(all, err.Error(), fmt.Sprintf("%#v", err))
		}
	}
	for _, s := range append(all, fmt.Sprintf("%v %+v %#v", r.in, *r.in, *r.in)) {
		if r.leaks(s) {
			r.t.Errorf("a secret of the machine configuration: %s", clip(s, 400))
		}
	}
	if !r.leaks(string(r.in.MachineConfig)) {
		r.t.Error("the search finds nothing")
	}
}

// gone checks that UMP's rescue system has neither of the files.
func (r *talosRig) gone(when string) {
	r.t.Helper()
	if files := r.m.Files(); len(files) > 0 {
		r.t.Errorf("%s: UMP's rescue system still has %d files of the installer's", when, len(files))
	}
}

// TestTalosInstall: a whole installation, on both ways, with a disk chosen
// and with everything erased, and with a new system that says who it is.
func TestTalosInstall(t *testing.T) {
	for _, way := range []string{WayProvider, WayDirect} {
		for _, everything := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%v", way, everything), func(t *testing.T) {
				r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Provider: "hetzner-robot"})
				if everything {
					r.in.Disks = decided(t, r.m, nil)
				}
				record := r.in.Record
				r.in.Record = func(ctx context.Context, cp Checkpoint) error {
					if cp.Step != StepRunInstaller || cp.Run != nil && cp.Run.Ended {
						r.gone("the record of " + string(cp.Step))
					}
					if cp.Format != CheckpointFormatTalos || cp.Talos == nil || cp.Talos.Config != r.in.configSum() {
						t.Errorf("the record of %s: format %d, %+v", cp.Step, cp.Format, cp.Talos)
					}
					return record(ctx, cp)
				}
				cp, err := Start(r.in)
				if way == WayDirect {
					r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
					cp, err = FromRunningSystem(r.in, "root", r.m.HostKey(installtest.SystemRunning))
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := Run(context.Background(), r.in, &cp); err != nil {
					t.Fatalf("%v\n%s", err, r.lines())
				}

				sum := sha256.Sum256(r.talos.CA.Certificate[0])
				want := &System{Name: "Talos (v1.15.0)", Facts: map[string]string{
					"os": "talos-1.15", "image_version": "1.15.0", "installed": "2026-12-29T12:00:00Z", "layout": "inline", "disks": "/dev/nvme0n1", "boot_disk": "/dev/nvme0n1", "hostname": "web-01",
					"interfaces": "uplink=52:54:00:12:34:56", "uplink": "uplink", "talos_platform": "metal", "talos_schematic": "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba",
					"talos_machine": "controlplane", "talos_ca_sha256": hex.EncodeToString(sum[:]),
				}}
				if !reflect.DeepEqual(cp.System, want) {
					t.Errorf("the new system: %+v", cp.System)
				}
				if c := cp.Talos; cp.Step != StepDone || c.Platform != "metal" || c.Machine != "controlplane" || c.Endpoint != "https://192.0.2.10:6443" || len(c.CAs) != 1 || cp.HostKeys.System != "" || cp.Disks != nil {
					t.Errorf("the checkpoint: %+v, %+v", cp, c)
				}

				// what the installer got
				var spec struct {
					profile.Spec
					Talos map[string]any
				}
				if err := json.Unmarshal(r.m.Spec(), &spec); err != nil {
					t.Fatal(err)
				}
				erase := []string{"/dev/sda"}
				if everything {
					erase = []string{"/dev/sda", "/dev/sdb"}
				}
				if !slices.Equal(spec.Disks, []string{"/dev/nvme0n1"}) || !slices.Equal(spec.Erase, erase) || len(spec.TableGUIDs) != 1 || spec.Expect == nil || len(spec.Expect.Disks) != 1+len(erase) {
					t.Errorf("the specification has the disks %v, erases %v, and expects %+v", spec.Disks, spec.Erase, spec.Expect)
				}
				if spec.Talos["network"] != "add" || spec.Talos["host_route"] != true || spec.Talos["platform"] != "metal" {
					t.Errorf("the part talos: %v", spec.Talos["network"])
				}
				if got := r.disk("nvme0n1").Table; got != spec.TableGUIDs["/dev/nvme0n1"] {
					t.Errorf("the table of nvme0n1 is %s", got)
				}
				if left := r.in.Disks.After(r.m.Disks()); len(left) > 0 {
					t.Errorf("afterwards: %+v", left)
				}

				lines := r.lines()
				for _, want := range []string{
					"run-installer: Installing talos-1.15 on web-01 as web-01.",
					"run-installer: machine configuration: control plane of the cluster \"example\", https://192.0.2.10:6443, CA " + hex.EncodeToString(sum[:])[:16] + ", ",
					"run-installer: host name: web-01, added",
					"run-installer: ==> writing begins",
					"verify: Waiting for Talos on 203.0.113.10 to show a certificate of its cluster on port 50000 (up to 300ms).",
					"verify: web-01 is up after ",
					": Talos (v1.15.0), hostname web-01; its certificate is the cluster's.",
				} {
					if !strings.Contains(lines, want) {
						t.Errorf("the progress lacks %q:\n%s", want, lines)
					}
				}
				if everything && !strings.Contains(lines, "talos-1.15 goes on /dev/nvme0n1; erased and not used: /dev/sda, /dev/sdb.") {
					t.Errorf("the progress does not say which disks are erased only:\n%s", lines)
				}
				if strings.Contains(lines, "recorded no host key") || strings.Contains(lines, "warning") {
					t.Errorf("the progress:\n%s", lines)
				}
				r.check()
			})
		}
	}
}

// TestTalosInstaller: the installer beside the library does what the library
// asks a storage for, and both are tested with one example.
func TestTalosInstaller(t *testing.T) {
	var file, want map[string]any
	for text, into := range map[string]*map[string]any{capabilities(t): &file, talosCapabilities: &want} {
		if err := json.Unmarshal([]byte(text), into); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(file, want) || !slices.Contains(file["features"].([]any), any(talosFeature)) {
		t.Errorf("install/capabilities.json: %v, want %v", file, want)
	}
	theirs, err := os.ReadFile("../../images/testdata/talos/spec.json")
	if err != nil {
		t.Fatal(err)
	}
	ours, err := os.ReadFile("../../internal/install/testdata/talos-spec.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(theirs, ours) {
		t.Error("images/testdata/talos/spec.json and internal/install/testdata/talos-spec.json differ")
	}
}

// TestTalosSpec: the specification of the library is the one of the example
// that install.sh is tested with.
func TestTalosSpec(t *testing.T) {
	data, err := os.ReadFile("../../internal/install/testdata/talos-spec.json")
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	in := newTalosRig(t, "controlplane", "", installtest.Options{}).in
	in.Storage = "https://storage.example.com/ump"
	spec, err := in.spec()
	if err != nil {
		t.Fatal(err)
	}
	spec.Disks = []string{"/dev/nvme0n1"}
	if data, err = spec.JSON(); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	delete(want, "talos")
	delete(got["profile"].(map[string]any), "description")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the specification:\n%v\nwant\n%v", got, want)
	}
}

// TestTalosVerify: who answers on port 50000, for a program that calls Run
// and for one that calls the steps with short waits.
func TestTalosVerify(t *testing.T) {
	const (
		silent = "Talos does not answer on port 50000 of 203.0.113.10 within 300ms: look at the server's console; a firewall in front of that port and the network in the machine configuration are the usual causes"
		other  = silent + "; something answers there that is no Talos with a certificate"
		waits  = "a worker answers once it reaches its control plane at https://192.0.2.10:6443"
	)
	for _, c := range []struct {
		name    string
		machine string
		answer  installtest.TalosAnswer
		opts    installtest.Options
		as      []error // what Verify's error matches; none: it answers
		text    string
	}{
		{"a control plane", "controlplane", installtest.TalosConfirmed, installtest.Options{}, nil, ""},
		{"a worker", "worker", installtest.TalosConfirmed, installtest.Options{}, nil, ""},
		{"a silent worker", "worker", installtest.TalosSilent, installtest.Options{}, []error{ErrUnconfirmed, ErrWaited}, "web-01 is installed; " + waits},
		{"a silent control plane", "controlplane", installtest.TalosSilent, installtest.Options{}, []error{ErrWaited}, silent},
		{"without a configuration", "controlplane", installtest.TalosOpen, installtest.Options{}, []error{ErrTalosOpen}, "web-01 runs Talos without a configuration and can be taken over by anyone who reaches port 50000: switch it off or install it again"},
		{"a worker without a configuration", "worker", installtest.TalosOpen, installtest.Options{}, []error{ErrTalosOpen}, "web-01 runs Talos without a configuration and can be taken over by anyone who reaches port 50000: switch it off or install it again"},
		{"another cluster", "controlplane", installtest.TalosOtherCluster, installtest.Options{}, []error{ErrWaited}, "another cluster's Talos answers at 203.0.113.10"},
		{"another cluster for a worker", "worker", installtest.TalosOtherCluster, installtest.Options{}, []error{ErrWaited}, "another cluster's Talos answers at 203.0.113.10"},
		{"the certificate without its key", "controlplane", installtest.TalosReplay, installtest.Options{}, []error{ErrWaited}, other},
		{"no TLS", "controlplane", installtest.TalosNoTLS, installtest.Options{}, []error{ErrWaited}, other},
		{"a server that hangs", "controlplane", installtest.TalosHangs, installtest.Options{}, []error{ErrWaited}, other},
		{"no partition table", "controlplane", installtest.TalosNoTable, installtest.Options{}, []error{ErrWaited}, silent},
		{"the old system", "controlplane", installtest.TalosConfirmed, installtest.Options{OldSystemStarts: true}, []error{ErrOldSystem, ErrWaited}, "the new system is installed, but web-01 started the system it ran before: an old system on a disk that stays may start first"},
		{"the old system for a worker", "worker", installtest.TalosSilent, installtest.Options{OldSystemStarts: true}, []error{ErrOldSystem, ErrWaited}, "the new system is installed, but web-01 started the system it ran before: an old system on a disk that stays may start first"},
	} {
		// is checks an error of Verify's
		is := func(t *testing.T, err error) {
			t.Helper()
			for _, as := range []error{ErrUnconfirmed, ErrWaited, ErrTalosOpen, ErrOldSystem} {
				if errors.Is(err, as) != slices.Contains(c.as, as) {
					t.Errorf("%v matches %v: %v", err, as, errors.Is(err, as))
				}
			}
		}
		unconfirmed := slices.Contains(c.as, ErrUnconfirmed)
		t.Run(c.name+"/Run", func(t *testing.T) {
			r := newTalosRig(t, c.machine, c.answer, c.opts)
			cp := r.to(StepVerify)
			err := Run(context.Background(), r.in, &cp)
			switch {
			case c.as == nil && (err != nil || cp.Step != StepDone || cp.System.Unconfirmed != ""):
				t.Errorf("%v, %+v", err, cp.System)
			case unconfirmed && (err != nil || cp.Step != StepDone || cp.System.Unconfirmed != waits || cp.System.Name != "Talos (v1.15.0)" || cp.System.Facts["talos_machine"] != "worker" || r.last().System.Unconfirmed != waits):
				t.Errorf("%v, %+v", err, cp.System)
			case c.as != nil && !unconfirmed:
				is(t, err)
				if err == nil || err.Error() != c.text || cp.Step != StepVerify || cp.System != nil {
					t.Errorf("%v, want %s\n%+v", err, c.text, cp)
				}
			}
			if strings.Contains(r.lines(), "verify: web-01 is installed and not confirmed: "+waits+".") != unconfirmed {
				t.Errorf("the progress:\n%s", r.lines())
			}
			r.check(err)
		})
		t.Run(c.name+"/steps", func(t *testing.T) {
			r := newTalosRig(t, c.machine, c.answer, c.opts)
			cp := r.to(StepVerify)
			r.in.Waits.System = 100 * time.Millisecond
			start := time.Now()
			for n := 0; n < 3 || c.as == nil && time.Since(start) < time.Minute; n++ {
				err := Verify(context.Background(), r.in, &cp)
				if c.as == nil {
					// (the boot takes its time)
					if err != nil && !errors.Is(err, ErrWaited) {
						t.Fatal(err)
					} else if err == nil {
						break
					}
					continue
				}
				is(t, err)
				if cp.Step != StepVerify || cp.System != nil || r.last().Step != StepVerify {
					t.Fatalf("after %v: %+v", err, cp)
				}
			}
			if c.as == nil {
				if cp.Step != StepDone || cp.System == nil {
					t.Errorf("%+v\n%s", cp, r.lines())
				}
				return
			}
			// only a worker is taken without an answer, and only by a call that
			// says so
			err := AcceptUnconfirmed(context.Background(), r.in, &cp)
			if c.machine == "worker" && (err != nil || cp.Step != StepDone || cp.System.Unconfirmed != waits) || c.machine != "worker" && (!errors.Is(err, ErrCheckpoint) || cp.Step != StepVerify) {
				t.Errorf("taken without an answer: %v, %+v", err, cp)
			}
			r.check(err)
		})
	}
}

// TestTalosAnotherSystem: a server on which SSH answers runs no Talos, also
// where nobody knows the host key: neither an old system that was not there
// when the installation began, nor the provider's rescue system.
func TestTalosAnotherSystem(t *testing.T) {
	const (
		another = "the new system is installed, but web-01 runs another one: SSH answers on port 22, and Talos has none; an old system on a disk that stays may start first"
		rescue  = "the new system is installed, but web-01 runs the provider's rescue system"
	)
	toRescue := func(r *talosRig) ssh.PublicKey {
		if _, err := r.m.Arm([]string{hostKeyLine(r.key.PublicKey())}); err != nil {
			r.t.Fatal(err)
		}
		r.m.Reset()
		return r.m.HostKey(installtest.SystemRescue)
	}
	for _, machine := range []string{"worker", "controlplane"} {
		for _, c := range []struct {
			name   string
			opts   installtest.Options
			change func(r *talosRig, cp *Checkpoint)
			as     error // beside ErrWaited
			text   string
		}{
			{"an old system that nobody knows", installtest.Options{Off: true, OldSystemStarts: true}, nil, nil, another},
			{"on a port of its own", installtest.Options{Off: true, OldSystemStarts: true, RunningPort: 2222}, func(r *talosRig, _ *Checkpoint) { r.in.RunningPort = 2222 }, nil, strings.Replace(another, "22", "2222", 1)},
			{"an old system that ran before an earlier arm", installtest.Options{OldSystemStarts: true}, func(_ *talosRig, cp *Checkpoint) {
				cp.Rescue.earlier(cp.HostKeys.Running)
				cp.HostKeys.Running = ""
			}, ErrOldSystem, "the new system is installed, but web-01 started the system it ran before: an old system on a disk that stays may start first"},
			{"the provider's rescue system", installtest.Options{}, func(r *talosRig, cp *Checkpoint) { cp.HostKeys.Rescue = hostKeyLine(toRescue(r)) }, nil, rescue},
			{"the provider's, by what it reported", installtest.Options{}, func(r *talosRig, cp *Checkpoint) {
				key := toRescue(r)
				cp.HostKeys.Rescue, cp.Rescue.HostKeyFingerprints = "", []provider.HostKeyFingerprint{{Type: key.Type(), Hash: provider.FingerprintSHA256, Fingerprint: ssh.FingerprintSHA256(key)}}
			}, nil, rescue},
			{"a rescue system that nobody knows", installtest.Options{}, func(r *talosRig, _ *Checkpoint) { toRescue(r) }, nil, another},
		} {
			t.Run(machine+"/"+c.name, func(t *testing.T) {
				r := newTalosRig(t, machine, installtest.TalosSilent, c.opts)
				cp := r.to(StepVerify)
				if c.change != nil {
					c.change(r, &cp)
				}
				// (the boot takes its time)
				var err error
				for start := time.Now(); time.Since(start) < time.Minute; {
					if err = Verify(context.Background(), r.in, &cp); r.m.System() != installtest.SystemBooting && r.m.System() != installtest.SystemStopping {
						err = Verify(context.Background(), r.in, &cp)
						break
					}
				}
				if err == nil || err.Error() != c.text || !errors.Is(err, ErrWaited) || errors.Is(err, ErrUnconfirmed) || errors.Is(err, ErrOldSystem) != (c.as == ErrOldSystem) || cp.Step != StepVerify {
					t.Errorf("%v, want %s", err, c.text)
				}
				if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrWaited) || cp.Step != StepVerify || cp.System != nil {
					t.Errorf("Run: %v, %+v", err, cp.System)
				}
				if r.leaks(err.Error() + r.lines()) {
					t.Error("a secret of the machine configuration")
				}
			})
		}
	}
}

// TestTalosTryCutShort: a try that the end of the wait cut short is told from
// one that found nothing, also when its dial is back before the context has
// noticed the deadline.
func TestTalosTryCutShort(t *testing.T) {
	refused := errors.New("refused")
	in := &Installation{Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		end, _ := ctx.Deadline()
		for time.Now().Before(end) {
		}
		return nil, refused
	}}
	for range 50 {
		if answer, whole := iinst.TryTalos(context.Background(), in.dialTalos("192.0.2.10"), nil, time.Now().Add(2*time.Millisecond)); answer != iinst.TalosNothing || whole {
			t.Fatalf("cut short: %v, whole %v", answer, whole)
		}
	}
	in.Dial = func(context.Context, string, string) (net.Conn, error) { return nil, refused }
	if answer, whole := iinst.TryTalos(context.Background(), in.dialTalos("192.0.2.10"), nil, time.Now().Add(time.Minute)); answer != iinst.TalosNothing || !whole {
		t.Errorf("refused: %v, whole %v", answer, whole)
	}
}

// TestTalosAnswersLater: a worker whose control plane comes, asked with
// short waits.
func TestTalosAnswersLater(t *testing.T) {
	r := newTalosRig(t, "worker", installtest.TalosSilent, installtest.Options{})
	cp := r.to(StepVerify)
	r.in.Waits.System = 20 * time.Millisecond
	for range 3 {
		if err := Verify(context.Background(), r.in, &cp); !errors.Is(err, ErrUnconfirmed) {
			t.Fatal(err)
		}
	}
	r.answer(installtest.TalosConfirmed)
	r.in.Waits.System = time.Minute
	if err := Verify(context.Background(), r.in, &cp); err != nil || cp.Step != StepDone || cp.System.Unconfirmed != "" {
		t.Errorf("%v, %+v", err, cp.System)
	}
	// what is done is not taken without an answer, nor what did not come here
	early := newTalosRig(t, "worker", installtest.TalosSilent, installtest.Options{})
	for _, at := range []*Checkpoint{&cp, new(early.to(StepReboot))} {
		if err := AcceptUnconfirmed(context.Background(), early.in, at); !errors.Is(err, ErrCheckpoint) {
			t.Errorf("at %s: %v", at.Step, err)
		}
	}
	// nor another system
	ubuntu := newRig(t, installtest.Options{})
	at := ubuntu.to(StepVerify)
	if err := AcceptUnconfirmed(context.Background(), ubuntu.in, &at); !errors.Is(err, ErrCheckpoint) || at.Step != StepVerify {
		t.Errorf("Ubuntu: %v", err)
	}
	r.check()
}

// TestTalosConfirmedLater: a worker that was taken without an answer is asked
// again, once the program wants to know. Until it answers nothing changes.
func TestTalosConfirmedLater(t *testing.T) {
	r := newTalosRig(t, "worker", installtest.TalosSilent, installtest.Options{})
	r.in.Waits.System = 50 * time.Millisecond
	cp := r.to(StepVerify)
	if err := Run(context.Background(), r.in, &cp); err != nil {
		t.Fatal(err)
	}
	cp = r.last() // (as it is read back)
	r.in.MachineConfig, r.in.Disks = nil, nil
	taken, records := r.last(), len(r.records)
	for answer, as := range map[installtest.TalosAnswer]error{installtest.TalosSilent: ErrUnconfirmed, installtest.TalosOtherCluster: ErrWaited, installtest.TalosOpen: ErrTalosOpen} {
		r.answer(answer)
		if err := Verify(context.Background(), r.in, &cp); !errors.Is(err, as) || !reflect.DeepEqual(cp, taken) || len(r.records) != records {
			t.Errorf("%q: %v, %+v", answer, err, cp.System)
		}
	}
	r.answer(installtest.TalosConfirmed)
	r.in.Waits.System = time.Minute
	if err := Verify(context.Background(), r.in, &cp); err != nil {
		t.Fatal(err)
	}
	want := *taken.System
	want.Unconfirmed = ""
	if cp.Step != StepDone || !reflect.DeepEqual(cp.System, &want) || len(want.Facts) < 10 || !reflect.DeepEqual(r.last().System, &want) {
		t.Errorf("%+v, want %+v", cp.System, want)
	}
	// it is asked no more then
	if err := Verify(context.Background(), r.in, &cp); !errors.Is(err, ErrCheckpoint) {
		t.Error(err)
	}
}

// TestTalosRescueStays: UMP's rescue system still answers when the wait is
// over: the reboot did not take, and a resume reboots again.
func TestTalosRescueStays(t *testing.T) {
	r := newTalosRig(t, "worker", installtest.TalosConfirmed, installtest.Options{})
	cp := r.to(StepReboot)
	cp.to(StepVerify)
	r.in.Waits.System = 50 * time.Millisecond
	err := Verify(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrWaited) || errors.Is(err, ErrUnconfirmed) || !strings.Contains(err.Error(), "UMP's rescue system still answers there: the reboot did not take; the checkpoint is back at reboot") || cp.Step != StepReboot || cp.Started || r.last().Step != StepReboot {
		t.Fatalf("%v, %+v", err, cp)
	}
	r.in.Waits.System = time.Minute
	if err := Run(context.Background(), r.in, &cp); err != nil || r.count("reboot") != 1 {
		t.Errorf("%v, %s", err, r.effects())
	}
	r.check(err)
}

// TestTalosStarted: a server that somebody restarted after the installation
// runs Talos, which its certificate shows: it is not restarted again.
func TestTalosStarted(t *testing.T) {
	for answer, resets := range map[installtest.TalosAnswer]int{installtest.TalosConfirmed: 0, installtest.TalosSilent: 1, installtest.TalosOtherCluster: 1} {
		r := newTalosRig(t, "worker", answer, installtest.Options{BootTime: 20 * time.Millisecond})
		cp := r.to(StepReboot)
		r.m.Reset()
		before := r.count("reset")
		for r.m.System() != installtest.SystemInstalled {
			time.Sleep(10 * time.Millisecond)
		}
		if err := Reboot(context.Background(), r.in, &cp); err != nil || cp.Step != StepVerify || r.count("reset") != before+resets {
			t.Errorf("%q: %v, %s", answer, err, r.effects())
		}
	}
}

// deaf is a connection that takes no deadline, and whose reads do not end
// when it is closed: a jump host's channel may be like that.
type deaf struct {
	read func(b []byte) (int, error)
}

func (d deaf) Read(b []byte) (int, error)     { return d.read(b) }
func (deaf) Write(b []byte) (int, error)      { return len(b), nil }
func (deaf) Close() error                     { return nil }
func (deaf) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (deaf) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (deaf) SetDeadline(time.Time) error      { return nil }
func (deaf) SetReadDeadline(time.Time) error  { return nil }
func (deaf) SetWriteDeadline(time.Time) error { return nil }

// TestTalosHostile: a server that takes the connection and never ends holds
// Verify no longer than its wait and a grace.
func TestTalosHostile(t *testing.T) {
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	for name, read := range map[string]func(b []byte) (int, error){
		"silent":  func([]byte) (int, error) { <-ended; return 0, io.EOF },
		"endless": func(b []byte) (int, error) { clear(b); return len(b), nil },
		"slow": func(b []byte) (int, error) {
			time.Sleep(20 * time.Millisecond)
			b[0] = 22
			return 1, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newTalosRig(t, "controlplane", installtest.TalosHangs, installtest.Options{})
			cp := r.to(StepVerify)
			dial := r.in.Dial
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if strings.HasSuffix(addr, ":50000") {
					return deaf{read}, nil
				}
				return dial(ctx, network, addr)
			}
			r.in.Waits.System = 200 * time.Millisecond
			start := time.Now()
			err := Verify(context.Background(), r.in, &cp)
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("it took %v", d)
			}
			if !errors.Is(err, ErrWaited) || !strings.HasSuffix(err.Error(), "something answers there that is no Talos with a certificate") {
				t.Error(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := Verify(ctx, r.in, &cp); !errors.Is(err, context.Canceled) {
				t.Errorf("called off: %v", err)
			}
		})
	}
}

// TestTalosResume: up to the end of the installer each step wants the
// machine configuration that the installation was started with; after that
// none, nor a decision about the disks.
func TestTalosResume(t *testing.T) {
	another, err := installtest.NewTalos("controlplane")
	if err != nil {
		t.Fatal(err)
	}
	otherConfig, err := another.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []Step{StepEnterProviderRescue, StepLoadImage, StepWaitImage, StepCheckDisks, StepRunInstaller, StepBootFromDisks, StepReboot, StepVerify} {
		t.Run(string(step), func(t *testing.T) {
			r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
			r.in.Waits.System = time.Minute
			var cp Checkpoint
			if at := r.to(step); step == StepEnterProviderRescue {
				cp = at
			} else {
				cp = r.last() // (as it is read back)
			}
			in := *r.in
			var without, other error
			effects := r.effects()
			if step.upToInstaller() {
				without = func() error { in.MachineConfig = nil; return Run(context.Background(), &in, &cp) }()
				if !errors.Is(without, ErrNeedsMachineConfig) || !strings.Contains(without.Error(), "Talos needs a machine configuration") {
					t.Errorf("without the file: %v", without)
				}
				other = func() error { in.MachineConfig = otherConfig; return Run(context.Background(), &in, &cp) }()
				if !errors.Is(other, ErrCheckpoint) || !strings.HasSuffix(other.Error(), "it was started with another machine configuration") {
					t.Errorf("with another file: %v", other)
				}
				if cp.Step != step || r.effects() != effects || r.m.Spec() != nil {
					t.Errorf("a step that was refused did something: %s", r.effects())
				}
				in.MachineConfig = r.in.MachineConfig
			} else {
				in.MachineConfig, in.Disks = nil, nil
			}
			if err := Run(context.Background(), &in, &cp); err != nil || cp.Step != StepDone || cp.System == nil {
				t.Errorf("%v, %+v", err, cp)
			}
			// the installation of another system does not take the checkpoint
			ubuntu := newRig(t, installtest.Options{})
			foreign := ubuntu.to(StepVerify)
			if err := Run(context.Background(), r.in, &foreign); !errors.Is(err, ErrCheckpoint) || !strings.Contains(err.Error(), "it is not of an installation of Talos, and the Installation's system is talos-1.15") {
				t.Errorf("a checkpoint of Ubuntu's: %v", err)
			}
			r.check(without, other)
		})
	}
}

// TestTalosProviderID: the installer gets the machine configuration with the
// provider ID, in the form that the file has. Until it is done a step refuses
// another ID, or none, as it refuses another file; so does a version of ump
// that knows of none, since the checkpoint's hash is not the file's alone.
func TestTalosProviderID(t *testing.T) {
	const id = "meshi://hetzner-robot/2345678"
	for form, c := range map[string]struct{ document, want, says string }{
		"machine.kubelet":  {"", "    kubelet:\n        extraConfig:\n            providerID: \"" + id + "\"\n", "provider ID: added"},
		"KubeletConfig":    {"config: {}\n", "\nconfig:\n    providerID: \"" + id + "\"\n", "provider ID: added"},
		"it has the ID":    {"config:\n    providerID: " + id + "\n", "\nconfig:\n    providerID: " + id + "\n", "provider ID: as the machine configuration has it"},
		"no ID is given":   {"config: {}\n", "\nconfig: {}\n", ""},
		"the file's alone": {"config:\n    providerID: " + id + "\n", "\nconfig:\n    providerID: " + id + "\n", ""},
	} {
		t.Run(form, func(t *testing.T) {
			r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
			if c.document != "" {
				r.in.MachineConfig = append(r.in.MachineConfig, "---\napiVersion: v1alpha1\nkind: KubeletConfig\nimage: ghcr.io/siderolabs/kubelet:v1.38.0\n"+c.document...)
			}
			if c.says != "" {
				r.in.ProviderID = id
			}
			file := sha256.Sum256(r.in.MachineConfig)
			r.to(StepRunInstaller)
			cp := r.last() // (as it is read back)
			if (cp.Talos.Config == hex.EncodeToString(file[:])) != (c.says == "") {
				t.Errorf("the checkpoint has the hash %s, and the file %x", cp.Talos.Config, file)
			}

			var errs []error
			effects := r.effects()
			for _, other := range []string{"", id, id + "9"} {
				if other == r.in.ProviderID || form == "it has the ID" && other == id+"9" || form == "the file's alone" && other == id+"9" {
					continue
				}
				in := *r.in
				in.ProviderID = other
				err := Run(context.Background(), &in, &cp)
				want := "it was started with another machine configuration"
				if other != "" {
					want += " or provider ID"
				}
				if !errors.Is(err, ErrCheckpoint) || !strings.HasSuffix(err.Error(), want) {
					t.Errorf("with the provider ID %q: %v, want %q", other, err, want)
				}
				errs = append(errs, err)
			}
			if cp.Step != StepRunInstaller || r.effects() != effects || r.m.Spec() != nil {
				t.Errorf("a step that was refused did something: %s", r.effects())
			}

			if err := Run(context.Background(), r.in, &cp); err != nil || cp.Step != StepDone {
				t.Fatalf("%v\n%s", err, r.lines())
			}
			var spec struct {
				Talos struct {
					Config []byte `json:"machine_config"`
				}
			}
			if err := json.Unmarshal(r.m.Spec(), &spec); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(spec.Talos.Config), c.want) || strings.Count(string(spec.Talos.Config), "providerID") != strings.Count(c.want, "providerID") {
				t.Errorf("the installer got the file\n%s\nwant in it\n%s", spec.Talos.Config, c.want)
			}
			if lines := r.lines(); strings.Count(lines, "provider ID") != strings.Count(c.says, "provider ID") || !strings.Contains(lines, c.says) || strings.Contains(lines, id) {
				t.Errorf("the progress:\n%s", lines)
			}
			r.check(errs...)
		})
	}

	// nothing is asked of the server where the file has another one, and the
	// steps after the installer need no ID
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	r.in.MachineConfig = append(r.in.MachineConfig, "---\napiVersion: v1alpha1\nkind: KubeletConfig\nimage: ghcr.io/siderolabs/kubelet:v1.38.0\nconfig: {providerID: other}\n"...)
	r.in.ProviderID = id
	if _, err := Start(r.in); err == nil || !strings.HasSuffix(err.Error(), " is another provider ID than the installation's: leave it out on one side") || r.effects() != "" {
		t.Errorf("another provider ID in the file: %v, %s", err, r.effects())
	}
	r = newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	r.in.ProviderID = id
	cp := r.to(StepVerify)
	r.in.MachineConfig, r.in.ProviderID, r.in.Disks = nil, "", nil
	if err := Run(context.Background(), r.in, &cp); err != nil {
		t.Errorf("without the ID after the installer: %v", err)
	}
}

// TestTalosRecordUnread: a call that finds the installer done removes the
// file and reads the record, without the machine configuration.
func TestTalosRecordUnread(t *testing.T) {
	broken := true
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		if c.Line == iinst.RecordCommand && broken {
			return 1, true
		}
		return 0, false
	}})
	cp := r.to(StepRunInstaller)
	err := RunInstaller(context.Background(), r.in, &cp)
	if err == nil || !strings.Contains(err.Error(), "is done, but the installer's record could not be read") {
		t.Fatal(err)
	}
	cp = r.last()
	if cp.Step != StepRunInstaller || !cp.Run.RecordUnread || cp.Talos.Machine != "controlplane" || len(cp.Talos.CAs) != 1 {
		t.Fatalf("%+v, %+v", cp, cp.Talos)
	}
	r.gone("the record is unread")
	r.m.Configure(func(o *installtest.Options) { broken = false })
	r.in.MachineConfig, r.in.Disks = nil, nil
	if err := Run(context.Background(), r.in, &cp); err != nil || cp.System.Facts["talos_machine"] != "controlplane" || r.count("install") != 1 {
		t.Errorf("%v, %+v", err, cp.System)
	}
	n := 0
	for _, c := range r.commands {
		if c == iinst.TalosClean {
			n++
		}
	}
	if n != 2 {
		t.Errorf("the files were removed %d times, want once for each call", n)
	}
}

// TestTalosRecordWithHostKeys: a record with host keys, as an earlier
// installation in the same rescue system may have left it, gives Talos none.
func TestTalosRecordWithHostKeys(t *testing.T) {
	key := hostKeyLine(newSigner(t).PublicKey())
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		if c.Line == iinst.RecordCommand {
			fmt.Fprintf(c.Stdout, "key %s\nfact os=talos-1.15\n", key)
			return 0, true
		}
		return 0, false
	}})
	cp := r.to(StepBootFromDisks)
	if cp.HostKeys.System != "" || len(cp.Recorded.HostKeys) != 0 || cp.Recorded.Facts["os"] != "talos-1.15" {
		t.Errorf("%+v, %+v", cp.HostKeys, cp.Recorded)
	}
}

// TestTalosFiles: whatever comes of the installer, neither file is left once
// that is recorded; while it runs, nobody touches them.
func TestTalosFiles(t *testing.T) {
	ctx := context.Background()
	const left = "the machine configuration may still be in the memory of the rescue system of web-01: restart it"
	for _, c := range []struct {
		name string
		opts installtest.Options
		as   error
		runs int
	}{
		{"status 0", installtest.Options{}, nil, 1},
		{"status 1", installtest.Options{Install: installtest.Fail}, ErrFailed, 1},
		{"status 2", installtest.Options{Install: installtest.Refuse}, ErrRefused, 0},
		{"an installer that is too old", installtest.Options{OldInstaller: true}, ErrRefused, 0},
		{"a failed fetch", installtest.Options{Install: installtest.FetchFail}, ErrFetch, 0},
		{"a lost connection", installtest.Options{Install: installtest.LoseConnection}, nil, 1},
	} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%v", c.name, fails), func(t *testing.T) {
				opts := c.opts
				opts.Exec = func(c *installtest.Command) (int, bool) { return 1, fails && c.Line == iinst.TalosClean }
				r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, opts)
				cp := r.to(StepRunInstaller)
				record := r.in.Record
				r.in.Record = func(ctx context.Context, cp Checkpoint) error {
					if over := cp.Step != StepRunInstaller || !cp.Started || cp.Run.Ended; over && !fails {
						r.gone("the record of the end")
					}
					return record(ctx, cp)
				}
				err := RunInstaller(ctx, r.in, &cp)
				if !errors.Is(err, c.as) || r.count("install") != c.runs {
					t.Errorf("%v, %s", err, r.effects())
				}
				said := r.lines()
				if err != nil {
					said = err.Error()
					if strings.Contains(said, "\n") {
						t.Errorf("the error has several lines: %q", said)
					}
				}
				if strings.Contains(said, left) != fails || len(r.m.Files()) > 0 != fails {
					t.Errorf("%d files are left, and it says\n%s", len(r.m.Files()), said)
				}
				r.check(err)
			})
		}
	}

	t.Run("a run that goes on", func(t *testing.T) {
		r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{RunTime: 600 * time.Millisecond})
		r.in.Waits.Installer = 50 * time.Millisecond
		cp := r.to(StepRunInstaller)
		first := cp
		if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrWaited) {
			t.Fatal(err)
		}
		files := r.m.Files()
		if len(files) != 2 || !strings.Contains(string(files["/run/ump-talos/config.yaml"]), installtest.PlantedToken) || !r.leaks(string(files["/tmp/ump-install.json"])) {
			t.Fatalf("the installer has %d files", len(files))
		}
		// another checkpoint's call, and one that is called off
		if err := RunInstaller(ctx, r.in, &first); !errors.Is(err, ErrStillRunning) {
			t.Error(err)
		}
		cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		defer cancel()
		r.in.Waits.Installer = 0
		if err := RunInstaller(cctx, r.in, &cp); !errors.Is(err, context.DeadlineExceeded) {
			t.Error(err)
		}
		if len(r.m.Files()) != 2 {
			t.Error("the files of a run that goes on were removed")
		}
		if err := RunInstaller(ctx, r.in, &cp); err != nil {
			t.Error(err)
		}
		r.gone("done")
		r.check()
	})

	t.Run("a runner that is busy", func(t *testing.T) {
		// (between the question and the start somebody else's run began)
		r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
			if strings.HasPrefix(c.Line, iinst.RunnerPath+" start ") {
				fmt.Fprintln(c.Stdout, "running somebody")
				return iinst.RunnerBusy, true
			}
			return 0, false
		}})
		cp := r.to(StepRunInstaller)
		err := RunInstaller(ctx, r.in, &cp)
		if !errors.Is(err, ErrStillRunning) || cp.Started {
			t.Errorf("%v, %+v", err, cp)
		}
		if slices.Contains(r.commands, iinst.TalosClean) || !slices.Contains(r.commands, iinst.TalosCleanSent) {
			t.Error("what the other run has was removed, or what was sent was not")
		}
		r.gone("busy")
		r.check(err)
	})

	t.Run("a runner that refuses", func(t *testing.T) {
		r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
			return 1, strings.HasPrefix(c.Line, iinst.RunnerPath+" start ")
		}})
		cp := r.to(StepRunInstaller)
		if err := RunInstaller(ctx, r.in, &cp); err == nil || !strings.Contains(err.Error(), "did not start the installer") {
			t.Error(err)
		}
		r.gone("refused by the runner")
	})

	t.Run("a connection that ends as the file is sent", func(t *testing.T) {
		var r *talosRig
		sent := 0
		r = newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
			if strings.Contains(c.Line, "cat > "+iinst.SpecPath) {
				sent++
				return -1, sent == 1
			}
			return 0, false
		}})
		cp := r.to(StepRunInstaller)
		err := RunInstaller(ctx, r.in, &cp)
		if !errors.Is(err, ErrConnectionLost) || strings.Contains(err.Error(), left) || !slices.Contains(r.commands, iinst.TalosClean) {
			t.Errorf("%v", err)
		}
		if err := Run(ctx, r.in, &cp); err != nil {
			t.Error(err)
		}
		r.check(err)
	})

	// called off while a command runs, which goes on in the rescue system: the
	// file is written after the call was called off
	for _, c := range []struct {
		name, at string
		lasts    time.Duration // calledOff
		says     bool          // that the file may still be there
	}{
		{"called off as the file is sent", "cat > " + iinst.SpecPath, calledOff, false},
		{"called off as the file is sent, which does not end", "cat > " + iinst.SpecPath, 20 * time.Millisecond, true},
		{"called off as the installer is fetched", "f=" + iinst.InstallerPath, calledOff, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func(d time.Duration) { calledOff = d }(calledOff)
			calledOff = c.lasts
			cctx, cancel := context.WithCancel(ctx)
			defer cancel()
			r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Exec: func(cmd *installtest.Command) (int, bool) {
				if cctx.Err() == nil && strings.HasPrefix(cmd.Line, "f=") == strings.HasPrefix(c.at, "f=") && strings.Contains(cmd.Line, c.at) {
					cancel()
					time.Sleep(200 * time.Millisecond)
				}
				return 0, false
			}})
			cp := r.to(StepRunInstaller)
			err := RunInstaller(cctx, r.in, &cp)
			if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), left) != c.says || !slices.Contains(r.commands, iinst.TalosClean) || r.count("install") != 0 {
				t.Errorf("%v, %s", err, r.effects())
			}
			time.Sleep(300 * time.Millisecond) // (the command is over then)
			if !c.says {
				r.gone("called off")
			}
			if err := Run(ctx, r.in, &cp); err != nil {
				t.Error(err)
			}
			r.gone("done")
			r.check(err)
		})
	}

	// a start that gives no answer: the runner says whose the file is
	const start, unless = iinst.RunnerPath + " start ", "; unless this is called again, " + left
	for _, c := range []struct {
		name    string
		answer  func(r *talosRig, id string, cancel func()) (int, bool) // of the start
		state   string                                                  // the runner's afterwards, ID for the run's; its own where empty
		as      error
		text    string
		removes string // the command that removes the file
		runs    int    // of the installer's, after the call
	}{
		{"a connection that ends at the start", func(*talosRig, string, func()) (int, bool) { return -1, true }, "", ErrConnectionLost, "calling again follows it, or starts it", iinst.TalosClean, 0},
		{"another run after that", func(*talosRig, string, func()) (int, bool) { return -1, true }, "exited somebody 0", ErrConnectionLost, "calling again follows it, or starts it", iinst.TalosClean, 0},
		{"another run that goes on", func(*talosRig, string, func()) (int, bool) { return -1, true }, "running somebody", ErrConnectionLost, "calling again follows it, or starts it", iinst.TalosCleanSent, 0},
		{"the run itself, which goes on", func(*talosRig, string, func()) (int, bool) { return -1, true }, "running ID", ErrConnectionLost, "calling again follows it, or starts it", "", 0},
		{"a network that stays away", func(r *talosRig, _ string, _ func()) (int, bool) { r.m.Cut(300 * time.Millisecond); return -1, true }, "", ErrConnectionLost, "calling again follows it, or starts it" + unless, "", 0},
		{"called off and refused", func(_ *talosRig, _ string, cancel func()) (int, bool) { cancel(); return 1, true }, "", nil, "did not start the installer", iinst.TalosClean, 0},
		{"called off and started", func(_ *talosRig, _ string, cancel func()) (int, bool) {
			cancel()
			time.Sleep(50 * time.Millisecond)
			return 0, false
		}, "", context.Canceled, "context canceled", "", 1},
		{"called off, and the connection ends", func(_ *talosRig, _ string, cancel func()) (int, bool) { cancel(); return -1, true }, "", context.Canceled, "context canceled", iinst.TalosClean, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			cctx, cancel := context.WithCancel(ctx)
			defer cancel()
			var r *talosRig
			id, first := "", true
			opts := installtest.Options{RunTime: 400 * time.Millisecond, Exec: func(cmd *installtest.Command) (int, bool) {
				r.mu.Lock()
				defer r.mu.Unlock()
				switch rest, ok := strings.CutPrefix(cmd.Line, start); {
				case ok && first:
					first = false
					id, _, _ = strings.Cut(rest, " ")
					return c.answer(r, id, cancel)
				case cmd.Line == iinst.RunnerStatusCommand && id != "" && c.state != "":
					fmt.Fprintln(cmd.Stdout, strings.ReplaceAll(c.state, "ID", id))
					return 0, true
				}
				return 0, false
			}}
			r = newTalosRig(t, "controlplane", installtest.TalosConfirmed, opts)
			cp := r.to(StepRunInstaller)
			r.commands = nil
			err := RunInstaller(cctx, r.in, &cp)
			if c.as != nil && !errors.Is(err, c.as) || err == nil || !strings.Contains(err.Error(), c.text) || r.count("install") != c.runs {
				t.Errorf("%v, %s", err, r.effects())
			}
			if strings.Contains(err.Error(), left) != strings.HasSuffix(c.text, left) {
				t.Errorf("the file: %v", err)
			}
			for _, command := range []string{iinst.TalosClean, iinst.TalosCleanSent} {
				if slices.Contains(r.commands, command) != (command == c.removes) {
					t.Errorf("%s: %v", command, slices.Contains(r.commands, command))
				}
			}
			if files := r.m.Files(); (len(files) == 0) != (c.removes != "") {
				t.Errorf("%d files are left", len(files))
			}
			// the next call takes up what came of it
			r.m.Configure(func(*installtest.Options) { c.state = "" })
			time.Sleep(300 * time.Millisecond)
			if err := Run(ctx, r.in, &cp); err != nil || r.count("install") != 1 {
				t.Errorf("the next call: %v, %s", err, r.effects())
			}
			r.gone("done")
			r.check(err)
		})
	}

	t.Run("a next call that does not come to the start", func(t *testing.T) {
		var r *talosRig
		r = newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
			if strings.HasPrefix(c.Line, start) {
				r.m.Cut(200 * time.Millisecond)
				return -1, true
			}
			return 0, false
		}})
		cp := r.to(StepRunInstaller)
		if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrConnectionLost) || len(r.m.Files()) != 1 {
			t.Fatalf("%v, %d files", err, len(r.m.Files()))
		}
		time.Sleep(200 * time.Millisecond)
		// (another decision, and by now a disk of it is gone)
		r.in.Disks = decided(t, r.m, map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseLeave, "sdb": disks.UseErase})
		if err := r.m.LoseDisk("sdb"); err != nil {
			t.Fatal(err)
		}
		var changed *DisksChanged
		if err := RunInstaller(ctx, r.in, &cp); !errors.As(err, &changed) || strings.Contains(err.Error(), left) {
			t.Errorf("%v", err)
		}
		r.gone("the disks are others")
	})

	t.Run("another run in the place of this one", func(t *testing.T) {
		looks := 0
		r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{RunTime: time.Minute, Exec: func(c *installtest.Command) (int, bool) {
			if c.Line == iinst.RunnerStatusCommand {
				if looks++; looks > 3 {
					fmt.Fprintln(c.Stdout, "running somebody")
					return 0, true
				}
			}
			return 0, false
		}})
		cp := r.to(StepRunInstaller)
		err := RunInstaller(ctx, r.in, &cp)
		if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "no longer has the installer's run") || !strings.Contains(err.Error(), "(it says running somebody)") {
			t.Error(err)
		}
		if slices.Contains(r.commands, iinst.TalosClean) || slices.Contains(r.commands, iinst.TalosCleanSent) {
			t.Error("the files of the run that goes on were removed")
		}
	})

	t.Run("a rescue system that started again", func(t *testing.T) {
		r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
		cp := r.to(StepRunInstaller)
		cp.Started, cp.Run = true, &InstallerRun{ID: "mine", Detached: true, Offset: 64}
		if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || !slices.Contains(r.commands, iinst.TalosClean) {
			t.Error(err)
		}
	})
}

// TestTalosUnproved: a rescue system that does not show the word gets no
// word of the machine configuration.
func TestTalosUnproved(t *testing.T) {
	for name, opts := range map[string]installtest.Options{"no word": {NoWord: true}, "another word": {OtherWord: true}} {
		r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, opts)
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		r.in.Waits.Image = 300 * time.Millisecond
		err = Run(context.Background(), r.in, &cp)
		if err == nil || cp.Step != StepWaitImage || r.m.Spec() != nil || len(r.m.Files()) > 0 || name == "no word" && !errors.Is(err, ErrNoHostKey) {
			t.Errorf("%s: %v, at %s", name, err, cp.Step)
		}
		// a checkpoint that says it all the same
		cp.to(StepRunInstaller)
		cp.HostKeys.Image, cp.HostKeys.ImageProved = hostKeyLine(r.m.HostKey(installtest.SystemImage)), false
		cp.Disks = &CheckedDisks{Decision: r.in.Disks.Hash(), BootID: newGUID(), Targets: []CheckedDisk{{Path: "/dev/nvme0n1", Use: disks.UseSystem, Size: 1, Table: newGUID()}}}
		if name == "no word" {
			if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrNoHostKey) || r.m.Spec() != nil {
				t.Errorf("%s, the installer: %v", name, err)
			}
		}
		r.check(err)
	}
}

// TestTalosStorage: what the storage has to have, before anything is
// touched.
func TestTalosStorage(t *testing.T) {
	set := func(path, text string) func(map[string]string) {
		return func(files map[string]string) { files[path] = text }
	}
	const amd64, arm64 = "os/talos-1.15/amd64/manifest.json", "os/talos-1.15/arm64/manifest.json"
	for _, c := range []struct {
		name     string
		provider string
		arch     string
		change   func(files map[string]string)
		as       error // nil: it will do
		text     string
	}{
		{"everything", "", "", func(map[string]string) {}, nil, ""},
		{"an older installer", "", "amd64", set("install/capabilities.json", `{"format": 1, "features": ["exact-disks", "writing-begins", "checked", "keep-plan"]}`), ErrNotCovered,
			"the installer in the storage is too old for this: publish the installer of this version of ump, or of a newer one (URL/install/capabilities.json lacks talos)"},
		{"no version for the machine", "", "arm64", func(files map[string]string) { delete(files, arm64) }, ErrNotCovered, "the storage has no Talos 1.15 for arm64: URL/os/talos-1.15/arm64/manifest.json is not there"},
		{"the other architecture's alone", "", "amd64", func(files map[string]string) { delete(files, arm64) }, nil, ""},
		{"one, for a machine that does not say its own", "", "", func(files map[string]string) { delete(files, amd64) }, nil, ""},
		{"none, for one that does not say its own", "", "", func(files map[string]string) { delete(files, amd64); delete(files, arm64) }, ErrNotCovered, "the storage has no Talos 1.15 for amd64: URL/os/talos-1.15/amd64/manifest.json is not there"},
		{"a bucket that may not be listed", "", "amd64", set(amd64, "403"), ErrNotCovered, "is not there"},
		{"gone", "", "amd64", set(amd64, "410"), ErrNotCovered, "is not there"},
		{"a storage with a fault", "", "amd64", set(amd64, "503"), ErrStorage, "the storage does not answer: URL/os/talos-1.15/amd64/manifest.json: HTTP 503"},
		{"another system's manifest", "", "amd64", set(amd64, strings.Replace(talosManifest, `"family": "talos"`, `"family": "arch"`, 1)), ErrNotCovered, "is no manifest of Talos"},
		{"no manifest", "", "amd64", set(amd64, "<html>"), ErrNotCovered, "says nothing that can be read"},
		{"too large", "", "amd64", set(amd64, strings.Repeat(" ", 64<<10)+talosManifest), ErrNotCovered, "is larger than 64 KiB"},
		{"no image for metal", "", "amd64", set(amd64, strings.Replace(talosManifest, `"metal"`, `"nocloud"`, 1)), ErrNotCovered, "has no image for metal"},
		{"no image for hcloud", "hetzner-cloud", "amd64", set(amd64, strings.Replace(talosManifest, `"hcloud"`, `"nocloud"`, 1)), ErrNotCovered, "has no image for hcloud"},
		{"none for metal, at Hetzner Cloud", "hetzner-cloud", "amd64", set(amd64, strings.Replace(talosManifest, `"metal"`, `"nocloud"`, 1)), nil, ""},
		{"no talosctl", "", "amd64", set(amd64, strings.Replace(talosManifest, `"talosctl"`, `"tool"`, 1)), ErrNotCovered, "has no talosctl"},
		{"not supported", "", "amd64", set(amd64, `{"family": "talos", "unsupported": "withdrawn\nby its makers"}`), ErrNotCovered, "says: withdrawn by its makers"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Provider: c.provider})
			files := talosFiles()
			c.change(files)
			r.in.Storage, r.in.Machine.Arch = talosStorage(t, files), c.arch
			r.in.RescueHostKey = func(string, net.Addr, ssh.PublicKey) error { return nil }
			err := r.in.CheckStorage(context.Background())
			if older := c.name == "an older installer"; errors.Is(err, ErrNotInStorage) != (errors.Is(err, ErrNotCovered) && !older) {
				t.Errorf("ErrNotInStorage: %v", err)
			}
			if want := strings.ReplaceAll(c.text, "URL", r.in.Storage); c.as == nil && err != nil || c.as != nil && (!errors.Is(err, c.as) || !strings.Contains(err.Error(), want)) {
				t.Errorf("%v, want %v: %s", err, c.as, want)
			}
			cp, serr := Start(r.in)
			if serr != nil {
				t.Fatal(serr)
			}
			if c.as != nil {
				if err := Run(context.Background(), r.in, &cp); !errors.Is(err, c.as) || r.effects() != "" {
					t.Errorf("the installation: %v, %s", err, r.effects())
				}
			}
			r.check(err)
		})
	}
	// the whole takes no longer than its context
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.in.CheckStorage(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, ErrStorage) {
		t.Errorf("called off: %v", err)
	}
}

// TestCheckTalos: what Check refuses of an installation of Talos, and in
// which order: what a program that has neither the file nor a decision yet
// cannot help comes last.
func TestCheckTalos(t *testing.T) {
	const file = "install: "
	config := func(old, new string) func(*talosRig) {
		return func(r *talosRig) {
			s := strings.Replace(string(r.in.MachineConfig), old, new, 1)
			if s == string(r.in.MachineConfig) {
				r.t.Fatalf("the machine configuration has no %q", old)
			}
			r.in.MachineConfig = []byte(s)
		}
	}
	dhcp := config("cluster:\n", "    network:\n        interfaces:\n            - interface: eth0\n              dhcp: true\ncluster:\n")
	for _, c := range []struct {
		name    string
		change  func(*talosRig)
		covered bool // the error does not match ErrNotCovered
		text    string
	}{
		{"nothing", func(*talosRig) {}, true, ""},
		{"no users", func(r *talosRig) { r.in.Spec.Users = nil }, true, ""},
		{"a storage of the owner's network", func(r *talosRig) { r.in.Storage = "http://10.0.0.5/dl" }, true, ""},
		{"no file", func(r *talosRig) { r.in.MachineConfig = nil }, true, "install: Talos needs a machine configuration (MachineConfig)"},
		{"neither the file nor a decision", func(r *talosRig) { r.in.MachineConfig, r.in.Disks = nil, nil }, true, "install: Talos needs a machine configuration (MachineConfig)"},
		{"no decision", func(r *talosRig) { r.in.Disks = nil }, false, "Talos takes one disk: say which (Disks)"},
		{"no signer", func(r *talosRig) { r.in.Signers = nil }, true, "no key to log in with"},
		{"no part of an image", func(r *talosRig) { r.in.Spec.Layout, r.in.MachineConfig = nil, nil }, false, "Talos (talos-1.15) with a layout that is not its own: it takes one image part"},
		{"two parts", func(r *talosRig) {
			r.in.Spec.Layout.Parts = append(r.in.Spec.Layout.Parts, r.in.Spec.Layout.Parts[0])
			r.in.MachineConfig = nil
		}, true, file},
		{"keep-data", func(r *talosRig) { r.in.KeepData, r.in.MachineConfig = true, nil }, false, "Talos cannot be put into existing partitions yet: choose disk by disk"},
		{"the way keep", func(r *talosRig) {
			if err := r.m.SetDisks(installtest.LVMSurvey()); err != nil {
				r.t.Fatal(err)
			}
			r.in.Disks, r.in.MachineConfig = kept(r.t, r.m, disks.KeepWish{}), nil
		}, false, "Talos cannot be put into existing partitions yet: choose disk by disk"},
		{"unattended", func(r *talosRig) { r.in.Unattended = true }, false, "an unattended installation"},
		{"two disks", func(r *talosRig) {
			r.in.Disks = decided(r.t, r.m, map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseSystem, "sdb": disks.UseLeave})
			r.in.MachineConfig = nil
		}, false, "Talos takes one disk: s675nx0t123456 and zc1abcde are both chosen for it"},
		{"three disks", func(r *talosRig) {
			r.in.Disks = decided(r.t, r.m, map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseSystem, "sdb": disks.UseSystem})
		}, false, "Talos takes one disk: s675nx0t123456, zc1abcde and zc1fghij are all chosen for it"},
		{"a storage over plain http", func(r *talosRig) { r.in.Storage, r.in.MachineConfig = "http://ump.example.net/dl", nil }, true,
			"install: the storage http://ump.example.net/dl is plain http: whoever is on the way could read the machine configuration, with the keys of the cluster"},
		{"a rescue image over plain http", func(r *talosRig) { r.in.RescueImage = "http://ump.example.net/rescue" }, true, "install: the storage http://ump.example.net/rescue is plain http"},
		{"a file that is none", func(r *talosRig) { r.in.MachineConfig = []byte("x: " + installtest.PlantedToken) }, true, file + "the machine configuration"},
		{"a file without a token", config("    token: "+installtest.PlantedToken+"\n    ca", "    ca"), true, file + "the machine configuration: machine.token is missing"},
		{"another host name", config("cluster:\n", "    network:\n        hostname: node-7\ncluster:\n"), true, file},
		{"a network that leaves the server without its address", dhcp, false, "the machine configuration sets up the network itself and does not name 203.0.113.10: the server may not come back. Give the address to one of its links, or say that its network is right as it is (NetworkFromConfig)"},
		{"such a network that is right", func(r *talosRig) { dhcp(r); r.in.NetworkFromConfig = true }, true, ""},
		{"a provider ID", func(r *talosRig) { r.in.ProviderID = "meshi://hetzner-robot/2345678" }, true, ""},
		{"a provider ID that is blank, and no file", func(r *talosRig) { r.in.ProviderID, r.in.MachineConfig = " ", nil }, true, "install: the provider ID is empty (ProviderID)"},
		{"a provider ID of two lines", func(r *talosRig) { r.in.ProviderID = "meshi://1\nx: 1" }, true, "install: the provider ID has a character that cannot be printed (ProviderID)"},
		{"a provider ID and no file", func(r *talosRig) { r.in.ProviderID, r.in.MachineConfig = "meshi://hetzner-robot/2345678", nil }, true, "install: Talos needs a machine configuration (MachineConfig)"},
		{"another provider ID", func(r *talosRig) {
			config("cluster:\n", "    kubelet:\n        extraConfig:\n            providerID: "+installtest.PlantedToken+"\ncluster:\n")(r)
			r.in.ProviderID = "meshi://hetzner-robot/2345678"
		}, true, "install: the machine configuration: machine.kubelet.extraConfig.providerID (line "},
		{"more authorities than a checkpoint keeps", func(r *talosRig) {
			var more strings.Builder
			for range 16 {
				other, err := installtest.NewTalos("worker")
				if err != nil {
					r.t.Fatal(err)
				}
				s, err := other.MachineConfig()
				if err != nil {
					r.t.Fatal(err)
				}
				_, crt, _ := strings.Cut(string(s), "        crt: ")
				crt, _, _ = strings.Cut(crt, "\n")
				more.WriteString("        - crt: " + crt + "\n")
			}
			config("cluster:\n", "    acceptedCAs:\n"+more.String()+"cluster:\n")(r)
		}, true, "install: the authorities of the machine configuration (machine.ca, machine.acceptedCAs) take "},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Provider: "hetzner-robot"})
			whole := r.in.MachineConfig
			c.change(r)
			err := r.in.Check()
			_, serr := Start(r.in)
			if fmt.Sprint(err) != fmt.Sprint(serr) {
				t.Errorf("Check says %v, and Start %v", err, serr)
			}
			if (err == nil) != (c.text == "") || err != nil && (!strings.Contains(err.Error(), c.text) || errors.Is(err, ErrNotCovered) == c.covered) {
				t.Errorf("%v, want %q", err, c.text)
			}
			if errors.Is(err, ErrNeedsMachineConfig) != strings.Contains(c.text, "needs a machine configuration") {
				t.Errorf("ErrNeedsMachineConfig: %v", err)
			}
			if errors.Is(err, ErrMachineConfigNetwork) != strings.Contains(c.text, "sets up the network itself") {
				t.Errorf("ErrMachineConfigNetwork: %v", err)
			}
			if err != nil && r.leaks(err.Error()) {
				t.Errorf("the error holds a secret: %v", err)
			}
			r.in.MachineConfig = whole
			r.check(err)
		})
	}
}

// TestTalosCheckpointValidate: what a checkpoint of Talos has to hold, and
// that no other has any of it.
func TestTalosCheckpointValidate(t *testing.T) {
	r := newTalosRig(t, "worker", installtest.TalosSilent, installtest.Options{})
	early, late := r.to(StepLoadImage), Checkpoint{}
	r = newTalosRig(t, "worker", installtest.TalosSilent, installtest.Options{})
	late = r.to(StepVerify)
	for _, c := range []struct {
		name   string
		cp     Checkpoint
		change func(cp *Checkpoint)
		text   string
	}{
		{"early", early, func(*Checkpoint) {}, ""},
		{"late", late, func(*Checkpoint) {}, ""},
		{"a version from later", early, func(cp *Checkpoint) { cp.Format = 4 }, "format 4, this version reads the formats 1, 2 and 3"},
		{"no Talos", early, func(cp *Checkpoint) { cp.Talos = nil }, "format 3 and what is kept of Talos belong together"},
		{"another format", late, func(cp *Checkpoint) { cp.Format = CheckpointFormat }, "format 3 and what is kept of Talos belong together"},
		{"no hash", early, func(cp *Checkpoint) { cp.Talos.Config = "abc" }, "talos: no SHA-256 of a machine configuration"},
		{"another platform", late, func(cp *Checkpoint) { cp.Talos.Platform = "aws" }, `talos: unknown platform "aws"`},
		{"another machine", late, func(cp *Checkpoint) { cp.Talos.Machine = "init" }, `talos: unknown type of machine "init"`},
		{"no authority", late, func(cp *Checkpoint) { cp.Talos.CAs = nil }, "talos: it does not say how to know the server again"},
		{"no type", late, func(cp *Checkpoint) { cp.Talos.Machine = "" }, "talos: it does not say how to know the server again"},
		{"no base64", late, func(cp *Checkpoint) { cp.Talos.CAs = []string{"-"} }, "talos: authority 1 is no base64"},
		{"no certificate", late, func(cp *Checkpoint) { cp.Talos.CAs = append(slices.Clone(cp.Talos.CAs), "AAAA") }, "talos: authority 2 is no certificate"},
		{"too many", late, func(cp *Checkpoint) { cp.Talos.CAs = slices.Repeat(cp.Talos.CAs, 20) }, "talos: the authorities take "},
	} {
		cp := c.cp
		kept := *cp.Talos
		cp.Talos = &kept
		c.change(&cp)
		if err := cp.Validate(); (err == nil) != (c.text == "") || err != nil && (!errors.Is(err, ErrCheckpoint) || !strings.Contains(err.Error(), c.text)) {
			t.Errorf("%s: %v, want %q", c.name, err, c.text)
		}
	}

	// LeaveRescue ends one that did not come to the installer, and reads
	// back
	r = newTalosRig(t, "worker", installtest.TalosSilent, installtest.Options{})
	cp := r.to(StepLoadImage)
	if err := LeaveRescue(context.Background(), r.e, &cp); err != nil || cp.Step != StepDone || cp.Format != CheckpointFormatTalos {
		t.Errorf("LeaveRescue: %v, %+v", err, cp)
	}
}

// TestMachineConfigPrints: the text comes out of no way of printing or
// marshalling it.
func TestMachineConfigPrints(t *testing.T) {
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	c := r.in.MachineConfig
	want := fmt.Sprintf("(machine configuration, %d KB)", (len(c)+500)/1000)
	type holder struct {
		Config MachineConfig
		List   []MachineConfig
		Any    any
	}
	for _, v := range []any{c, &c, holder{c, []MachineConfig{c}, c}, &holder{Config: c}, map[string]MachineConfig{"k": c}, *r.in} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "% x", "%40.5v"} {
			if s := fmt.Sprintf(verb, v); r.leaks(s) || strings.Contains(s, hex.EncodeToString(c[:20])) || strings.Contains(s, "118 101 114 115") {
				t.Errorf("%s of a %T: %s", verb, v, clip(s, 300))
			}
		}
	}
	data, err := json.Marshal(holder{c, []MachineConfig{c}, c})
	if err != nil || string(data) != `{"Config":"`+want+`","List":["`+want+`"],"Any":"`+want+`"}` {
		t.Errorf("JSON: %s, %v", data, err)
	}
	if text, err := c.MarshalText(); err != nil || string(text) != want || c.String() != want || c.GoString() != want {
		t.Errorf("text: %s, %v", text, err)
	}

	info, err := ReadMachineConfig(c)
	if err != nil || info.MachineType != "controlplane" || info.Cluster != "example" || info.Size != len(c) || r.leaks(fmt.Sprintf("%+v", *info)) {
		t.Errorf("ReadMachineConfig: %+v, %v", info, err)
	}
	if info, err := ReadMachineConfig(append(slices.Clone(c), "\nx: ["+installtest.PlantedToken...)); err == nil || info != nil || r.leaks(err.Error()) {
		t.Errorf("a file with a fault: %v", err)
	}
}

// TestTalosTarget: the disk that the layout names, of those that are erased.
func TestTalosTarget(t *testing.T) {
	all := []disks.Target{{Path: "/dev/sda", Size: 9_999_999_999}, {Path: "/dev/sdb", Size: 10_000_000_000}, {Path: "/dev/nvme0n1", Size: 80 << 30}}
	for target, want := range map[string]string{
		"first": "/dev/sdb", "/dev/nvme0n1": "/dev/nvme0n1", "/dev/sda": "/dev/sda", "nvme": "/dev/nvme0n1", "^/dev/sdb$": "/dev/sdb",
		"/dev/sd": `the layout's target "/dev/sd" fits none of its disks`, "/dev/sd.": `the layout's target "/dev/sd." fits several of its disks (/dev/sda, /dev/sdb), and Talos takes one`,
		"xvd": `the layout's target "xvd" fits none of its disks`,
	} {
		i, err := talosTarget(&profile.Layout{Parts: []iprof.Part{{Type: "image", Target: []string{target}}}}, all)
		got := all[i].Path
		if err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("%s: %s, want %s", target, got, want)
		}
	}
	small := []disks.Target{all[0], {Path: "/dev/sdc", Size: 512 << 20}}
	if _, err := talosTarget(talosSpec(t).Layout, small); err == nil || err.Error() != "none of its disks has the 10 GB that Talos needs: /dev/sda (9 GB), /dev/sdc (0 GB)" {
		t.Errorf("small disks alone: %v", err)
	}

	// a target that fits none ends the check before anything is written
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	blind, err := disks.Blind(disks.Wish{Way: disks.WayErase, Allow: disks.AllowAnything}, r.m.Disks().Machine)
	if err != nil {
		t.Fatal(err)
	}
	r.in.Disks, r.in.Spec.Layout.Parts[0].Target = blind, []string{"xvd"}
	before := r.m.Disks()
	cp := r.to(StepCheckDisks)
	if err := CheckDisks(context.Background(), r.in, &cp); !errors.Is(err, ErrRefused) || !strings.HasSuffix(err.Error(), "web-01: the layout's target \"xvd\" fits none of its disks; nothing was written") {
		t.Error(err)
	}
	r.untouched(before)
	// and one that fits is taken, whatever is on the disks
	r.in.Spec.Layout.Parts[0].Target = []string{"sdb"}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.disk("nvme0n1").Word != disks.Blank || cp.System.Facts["boot_disk"] != "/dev/sdb" {
		t.Errorf("%v, %+v", err, cp.System)
	}
}

// TestTalosFirstDisk: of several disks that are all erased, Talos gets the
// first one that it fits on, and the installer is told its name, with what the
// disk is. Where it fits on none, nothing is written.
func TestTalosFirstDisk(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "install", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(script), fmt.Sprintf("\ntl_least=%d ", int64(firstDisk))) {
		t.Errorf("install.sh has another size than %d for the smallest disk", int64(firstDisk))
	}
	sizes := func(r *talosRig, nvme, sda int64) *disks.Survey {
		s := r.m.Disks()
		s.Systems, s.Things, s.Groups = nil, nil, nil
		s.Disks = slices.DeleteFunc(s.Disks, func(d disks.Disk) bool { return d.Name == "sdb" })
		for i := range s.Disks {
			d := &s.Disks[i]
			d.Table, d.Word = "", ""
			d.Size = map[string]int64{"nvme0n1": nvme, "sda": sda}[d.Name]
		}
		if err := r.m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		blind, err := disks.Blind(disks.Wish{Way: disks.WayErase, Allow: disks.AllowAnything}, s.Machine)
		if err != nil {
			t.Fatal(err)
		}
		r.in.Disks = blind
		return r.m.Disks()
	}
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	sizes(r, 8_000_000_000, 4<<40)
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || cp.System.Facts["boot_disk"] != "/dev/sda" {
		t.Errorf("%v, %+v", err, cp.System)
	}
	spec, _ := r.sent()
	if !slices.Equal(spec.Disks, []string{"/dev/sda"}) || !slices.Equal(spec.Erase, []string{"/dev/nvme0n1"}) || spec.Expect == nil || len(spec.Expect.Disks) != 2 ||
		spec.Expect.Disks[0].Path != "/dev/sda" || spec.Expect.Disks[0].Size != 4<<40 || spec.Expect.Disks[0].Serial == "" {
		t.Errorf("the installer is told: %q, erase %q, %+v", spec.Disks, spec.Erase, spec.Expect)
	}
	r.check()

	r = newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	before := sizes(r, 8_000_000_000, 9_999_999_488)
	cp = r.to(StepCheckDisks)
	if err := CheckDisks(context.Background(), r.in, &cp); !errors.Is(err, ErrRefused) ||
		!strings.HasSuffix(err.Error(), "web-01: none of its disks has the 10 GB that Talos needs: /dev/nvme0n1 (8 GB), /dev/sda (9 GB); nothing was written") {
		t.Error(err)
	}
	r.untouched(before)
}

// TestTalosAtHetznerCloud: Talos's image asks the metadata service there, and
// the provider reports no host key.
func TestTalosAtHetznerCloud(t *testing.T) {
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{Provider: "hetzner-cloud"})
	r.p.Report = installtest.ReportNothing
	r.in.RescueHostKey = func(string, net.Addr, ssh.PublicKey) error { return nil }
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || cp.Talos.Platform != "hcloud" || cp.System.Facts["talos_platform"] != "hcloud" || cp.System.Facts["interfaces"] != "" {
		t.Errorf("%v, %+v", err, cp.System)
	}
	r.check()
}

// largestTalos is the most that a checkpoint keeps of Talos, for an API of
// this name.
func largestTalos(t *testing.T, name string) *TalosCheckpoint {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &TalosCheckpoint{Config: strings.Repeat("f", 64), Platform: "hcloud", Machine: "controlplane", Endpoint: "https://" + name + ":65535"}
	for size := maxTalosCAs; len(c.CAs) == 0; size-- {
		ca := &x509.Certificate{SerialNumber: big.NewInt(1), ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 2, 3}, Value: make([]byte, size)}}}
		der, err := x509.CreateCertificate(rand.Reader, ca, ca, key.Public(), key)
		if err != nil {
			t.Fatal(err)
		}
		if s := base64.StdEncoding.EncodeToString(der); len(s) <= maxTalosCAs {
			c.CAs = []string{s}
		}
	}
	return c
}

// TestTalosFactsFit: the record of a Talos leaves room for the authorities.
func TestTalosFactsFit(t *testing.T) {
	facts := map[string]string{}
	for i := range 100 {
		facts[fmt.Sprintf("fact_%03d", i)] = strings.Repeat("x", 600)
	}
	cp := &TalosCheckpoint{Machine: "worker", CAs: []string{"AAAA"}}
	got := cp.facts(facts)
	data, err := json.Marshal(got)
	if err != nil || len(data) > maxTalosFacts+200 || got["talos_machine"] != "worker" || len(got["talos_ca_sha256"]) != 64 || got["fact_000"] == "" {
		t.Errorf("%d bytes, %v", len(data), err)
	}
	if got := cp.facts(nil); len(got) != 2 {
		t.Errorf("without a record: %v", got)
	}
}
