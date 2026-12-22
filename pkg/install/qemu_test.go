// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// qemuProvider is the provider of a machine that images/test-disks.sh
// starts: it can do nothing.
type qemuProvider struct{}

func (qemuProvider) Type() string                        { return "qemu" }
func (qemuProvider) Account() string                     { return "test" }
func (qemuProvider) Capabilities() []provider.Capability { return nil }

// qemuEnv is a variable that images/test-disks.sh sets, qemuFile the file
// that one names.
func qemuEnv(name string) string { return os.Getenv("UMP_QEMU_" + name) }

func qemuFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(qemuEnv(name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeDecision(t *testing.T, d *disks.Decision) {
	t.Helper()
	data, err := json.Marshal(d)
	if err == nil {
		err = os.WriteFile(qemuEnv("DECISION"), data, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// inQEMU is the installation of the machine that the script started.
func inQEMU(t *testing.T) *Installation {
	t.Helper()
	if qemuEnv("SSH") == "" {
		t.Skip("images/test-disks.sh runs it")
	}
	key, err := ssh.ParsePrivateKey(qemuFile(t, "KEY"))
	if err != nil {
		t.Fatal(err)
	}
	spec := &profile.Spec{}
	if err := json.Unmarshal(qemuFile(t, "SPEC"), spec); err != nil {
		t.Fatal(err)
	}
	to := func(addr string) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
	}
	return &Installation{
		Provider: qemuProvider{}, Machine: provider.Machine{Provider: "qemu", Account: "test", ID: "1", Name: "disks-test", IPv4: "203.0.113.10"},
		Spec: spec, Storage: spec.Storage, Signers: []ssh.Signer{key},
		StorageClient: &http.Client{Transport: &http.Transport{DialContext: to(qemuEnv("STORAGE"))}},
		Dial:          to(qemuEnv("SSH")),
		// the script started the machine, without a word that proves it
		ImageHostKey: ssh.InsecureIgnoreHostKey(),
		Output:       os.Stdout,
		Progress:     func(step Step, line string) { fmt.Printf("%s: %s\n", step, line) },
	}
}

// qemuRescue is a provider whose rescue system nobody needs to start: a
// reset is where the test of the shutdown ends.
type qemuRescue struct {
	qemuProvider
	armed  bool
	resets int
}

var errQEMUReset = errors.New("the machine would be reset now")

func (p *qemuRescue) RescueEnabled(context.Context, provider.Machine) (bool, error) {
	return p.armed, nil
}
func (p *qemuRescue) EnableRescue(context.Context, provider.Machine, provider.RescueOptions) (*provider.RescueInfo, error) {
	p.armed = true
	return &provider.RescueInfo{User: "root"}, nil
}
func (*qemuRescue) DisableRescue(context.Context, provider.Machine) error { return nil }
func (*qemuRescue) PowerState(context.Context, provider.Machine) (provider.PowerState, error) {
	return provider.PowerOn, nil
}
func (*qemuRescue) PowerOn(context.Context, provider.Machine) error        { return nil }
func (*qemuRescue) PowerOff(context.Context, provider.Machine, bool) error { return nil }
func (p *qemuRescue) Reboot(context.Context, provider.Machine, provider.RebootMode) error {
	p.resets++
	return errQEMUReset
}

// heard is a connection whose first bytes were read.
type heard struct {
	net.Conn
	r io.Reader
}

func (h heard) Read(b []byte) (int, error) { return h.r.Read(b) }

// dialGuest connects to the SSH server of a machine in QEMU, which takes a
// connection itself before it asks the machine: one that the machine
// refuses ends without a byte, and one that nobody there answers stays
// silent.
func dialGuest(ctx context.Context, network, _ string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, qemuEnv("SSH"))
	if err != nil {
		return nil, err
	}
	first := make([]byte, 4)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(conn, first); err != nil {
		conn.Close()
		// (the error of the read names the port on this machine, which says
		// nothing about the one in QEMU: see Installation.Dial)
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			err = syscall.ETIMEDOUT
		} else {
			err = syscall.ECONNREFUSED
		}
		return nil, &net.OpError{Op: "dial", Net: network, Err: err}
	}
	conn.SetReadDeadline(time.Time{})
	return heard{conn, io.MultiReader(bytes.NewReader(first), conn)}, nil
}

// TestKeepInQEMU is run by images/test-disks.sh against a system in QEMU
// whose data is to be kept, as the administrator ump. What it does is
// UMP_QEMU_KEEP:
//
//	decide     makes a decision of the way keep in the system that runs;
//	           beside does too, and keeps the old system's files
//	shutdown   shuts that system down, up to where it would be reset
//	after      compares the new system with the decision
//
// TestDecisionInQEMU installs with that decision in between. The other
// variables are the ones it has.
func TestKeepInQEMU(t *testing.T) {
	in := inQEMU(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	look := func() *disks.Survey {
		c, err := in.dial(ctx, in.Machine.IPv4, sshPort, "ump", in.ImageHostKey, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := Survey(ctx, c, disks.Options{})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(s.Word() + ": " + s.Sentence())
		return s
	}
	switch what := qemuEnv("KEEP"); what {
	case "decide", "beside":
		d, plan := look().Decide(disks.Wish{Way: disks.WayKeep, Keep: &disks.KeepWish{KeepRoot: what == "beside"}})
		if d == nil {
			t.Fatalf("no decision: %+v", plan.Problems)
		}
		for _, i := range d.Gone {
			fmt.Printf("gone: %s (%s)\n", i.Text, i.At)
		}
		for _, m := range d.Keep.Mounts {
			fmt.Printf("mounted: %s at %s\n", m.ID.Value, m.At)
		}
		writeDecision(t, d)
		return
	}
	in.Disks = &disks.Decision{}
	if err := json.Unmarshal(qemuFile(t, "DECISION"), in.Disks); err != nil {
		t.Fatal(err)
	}
	switch what := qemuEnv("KEEP"); what {
	case "shutdown":
		p := &qemuRescue{}
		in.Provider, in.Dial, in.RunningUser, in.RescueHostKey = p, dialGuest, "ump", in.ImageHostKey
		cp, err := Start(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := EnterProviderRescue(ctx, in, &cp); !errors.Is(err, errQEMUReset) || p.resets != 1 || !cp.Rescue.Down {
			t.Fatalf("the shutdown: %v, %+v", err, cp)
		}
	case "after":
		for _, d := range in.Disks.After(look()) {
			t.Errorf("%s: %s", d.Code, d.Text)
		}
	default:
		t.Fatalf("UMP_QEMU_KEEP is %q", what)
	}
}

// TestDecisionInQEMU is run by images/test-disks.sh, against UMP's rescue
// system in QEMU: it makes a decision about the disks there, or installs
// with one. Its variables:
//
//	UMP_QEMU_SSH       host:port where the machine answers
//	UMP_QEMU_KEY       the file of the private key that opens it
//	UMP_QEMU_STORAGE   host:port of the storage, for this program
//	UMP_QEMU_SPEC      the file of the specification, whose storage is the
//	                   machine's
//	UMP_QEMU_DECISION  the file of the decision
//	UMP_QEMU_DISKS     the serial numbers of the disks for the system, where
//	                   the decision is to be made: the others are left
//	                   alone. Empty: install with the decision
func TestDecisionInQEMU(t *testing.T) {
	in := inQEMU(t)
	env, read := qemuEnv, func(name string) []byte { t.Helper(); return qemuFile(t, name) }
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	if want := strings.Fields(env("DISKS")); len(want) > 0 {
		c, err := in.dial(ctx, in.Machine.IPv4, sshPort, "root", in.ImageHostKey, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := Survey(ctx, c, disks.Options{Rescue: true})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Println(s.Word() + ": " + s.Sentence())
		w := disks.Wish{Way: disks.WayDisks}
		for _, d := range s.Disks {
			use := disks.UseLeave
			if slices.ContainsFunc(d.IDs, func(id disks.Identity) bool {
				return slices.ContainsFunc(want, func(s string) bool { return strings.EqualFold(s, id.Value) })
			}) {
				use = disks.UseSystem
			}
			w.Disks = append(w.Disks, disks.DiskWish{Key: d.Key, Use: use})
		}
		d, plan := s.Decide(w)
		if d == nil || len(d.Write) != len(want) {
			t.Fatalf("no decision about %q: %+v", want, plan)
		}
		for _, i := range d.Gone {
			fmt.Println("gone: " + i.Text)
		}
		for _, i := range d.Stays {
			fmt.Println("stays: " + i.Text)
		}
		writeDecision(t, d)
		return
	}

	in.Disks = &disks.Decision{}
	if err := json.Unmarshal(read("DECISION"), in.Disks); err != nil {
		t.Fatal(err)
	}
	if err := in.CheckStorage(ctx); err != nil {
		t.Fatal(err)
	}
	cp := &Checkpoint{Format: CheckpointFormat, Server: in.Machine.Ref(), Step: StepWaitImage, Way: WayDirect, Address: in.Machine.IPv4}
	for _, step := range []func(context.Context, *Installation, *Checkpoint) error{WaitImage, CheckDisks, RunInstaller} {
		if err := step(ctx, in, cp); err != nil {
			fmt.Printf("%s failed (written: %v): %v\n", cp.Step, cp.MayHaveWritten(), err)
			t.FailNow()
		}
		if cp.Step == StepRunInstaller {
			for _, d := range cp.Disks.Targets {
				if d.Table != "" {
					fmt.Println("table", d.Path, d.Table)
				}
			}
		}
	}
}
