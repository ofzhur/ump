// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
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
	env := func(name string) string { return os.Getenv("UMP_QEMU_" + name) }
	if env("SSH") == "" {
		t.Skip("images/test-disks.sh runs it")
	}
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(env(name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	key, err := ssh.ParsePrivateKey(read("KEY"))
	if err != nil {
		t.Fatal(err)
	}
	spec := &profile.Spec{}
	if err := json.Unmarshal(read("SPEC"), spec); err != nil {
		t.Fatal(err)
	}
	to := func(addr string) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
	}
	in := &Installation{
		Provider: qemuProvider{}, Machine: provider.Machine{Provider: "qemu", Account: "test", ID: "1", Name: "disks-test", IPv4: "203.0.113.10"},
		Spec: spec, Storage: spec.Storage, Signers: []ssh.Signer{key},
		StorageClient: &http.Client{Transport: &http.Transport{DialContext: to(env("STORAGE"))}},
		Dial:          to(env("SSH")),
		// the script started the machine, without a word that proves it
		ImageHostKey: ssh.InsecureIgnoreHostKey(),
		Output:       os.Stdout,
		Progress:     func(step Step, line string) { fmt.Printf("%s: %s\n", step, line) },
	}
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
		data, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(env("DECISION"), data, 0o600); err != nil {
			t.Fatal(err)
		}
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
				fmt.Println("table", d.Path, d.Table)
			}
		}
	}
}
