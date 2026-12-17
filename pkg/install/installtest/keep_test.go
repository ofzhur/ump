// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/provider"
)

func TestWords(t *testing.T) {
	for _, args := range [][]string{{"--keep-data", "--root", "UUID=x:@"}, {"a b", "", "it's", `\`, "*"}, nil} {
		if got := words(iinst.ShellJoin(args)); !slices.Equal(got, args) {
			t.Errorf("%q: %q", args, got)
		}
	}
}

// TestShutdown: a system that is told to halt refuses connections, then it
// is silent with the power on, until the machine is reset.
func TestShutdown(t *testing.T) {
	ctx := context.Background()
	key := newKey(t)
	for _, user := range []string{"root", "admin"} {
		m := start(t, Options{ShutdownTime: 300 * time.Millisecond})
		m.Allow(SystemRunning, user, key.PublicKey())
		c, err := login(t, m, 22, user, key, ssh.FixedHostKey(m.HostKey(SystemRunning)), ssh.KeyAlgoED25519)
		if err != nil {
			t.Fatal(err)
		}
		m.Record(map[string]any{"step": "enter-provider-rescue", "started": true})
		run(t, c, iinst.HaltCommand(false, user != "root"), nil)
		if _, err := m.Dial(ctx, "tcp", m.Address()+":22"); m.System() == SystemStopping && !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("while it shuts down: %v", err)
		}
		for deadline := time.Now().Add(5 * time.Second); m.System() != SystemHalted && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		_, err = m.Dial(ctx, "tcp", m.Address()+":22")
		var timeout net.Error
		if m.System() != SystemHalted || m.Power() != provider.PowerOn || !errors.As(err, &timeout) || !timeout.Timeout() || errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("after it: %s, %s, %v", m.System(), m.Power(), err)
		}
		m.Reset()
		if _, err := login(t, m, 22, user, key, ssh.FixedHostKey(m.HostKey(SystemRunning)), ssh.KeyAlgoED25519); err != nil {
			t.Errorf("after a reset: %v", err)
		}
		if got := strings.Join(m.Effects(), ","); got != "shutdown,reset" || len(m.Problems()) > 0 {
			t.Errorf("the side effects: %s, %q", got, m.Problems())
		}
		m.PowerOff()
		if _, err := m.Dial(ctx, "tcp", m.Address()+":22"); !errors.As(err, &timeout) || !timeout.Timeout() {
			t.Errorf("a machine that is off: %v", err)
		}
	}

	m := start(t, Options{ShutdownTime: -1})
	m.Allow(SystemRunning, "root", key.PublicKey())
	c, err := login(t, m, 22, "root", key, ssh.FixedHostKey(m.HostKey(SystemRunning)), ssh.KeyAlgoED25519)
	if err != nil {
		t.Fatal(err)
	}
	m.Record(map[string]any{"step": "reboot", "started": true})
	run(t, c, iinst.HaltCommand(false, false), nil)
	time.Sleep(150 * time.Millisecond)
	if _, err := m.Dial(ctx, "tcp", m.Address()+":22"); m.System() != SystemStopping || !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("one that hangs: %s, %v", m.System(), err)
	}
	if p := m.Problems(); len(p) != 1 || !strings.Contains(p[0], "shutdown") {
		t.Errorf("a shutdown without its record: %q", p)
	}
}

// TestPlan: the installer's plan is what pkg/disks decides about the same
// disks, has the same hash each time, and writes nothing.
func TestPlan(t *testing.T) {
	key := newKey(t)
	spec := []byte(`{"os":"ubuntu-26.04","hostname":"db-01","users":[{"name":"ump","sudo":true,"keys":["` + line(key.PublicKey()) + `"]}]}`)
	command := func(args ...string) string {
		return iinst.InstallerCommand("https://example.net/dl", nil, iinst.KeepPlanFirst, args)
	}
	m := start(t, Options{})
	if err := m.SetDisks(LVMSurvey()); err != nil {
		t.Fatal(err)
	}
	c := image(t, m, key)
	plan := func(args ...string) disks.KeepPlan {
		t.Helper()
		args = append([]string{"--keep-data"}, args...)
		if out, status := run(t, c, command(append(args, "--plan", iinst.KeepPlanPath)...), spec); status != 0 || !strings.Contains(out, "no disk was touched") {
			t.Fatalf("%q: %d\n%s", args, status, out)
		}
		text, _ := run(t, c, iinst.KeepPlanCommand, nil)
		p, err := disks.ParseKeepPlan([]byte(text))
		if err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		return p
	}
	s := m.Disks()
	home := ""
	for _, x := range s.Things {
		if x.Name == "system/home" {
			home = x.Key
		}
	}
	const root = "UUID=0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e001"
	hashes := map[string]bool{}
	for _, x := range []struct {
		wish disks.KeepWish
		args []string
	}{
		{disks.KeepWish{}, nil},
		{disks.KeepWish{}, []string{"--root", root}},
		{disks.KeepWish{}, []string{"--root", "/dev/mapper/system-root"}},
		{disks.KeepWish{KeepRoot: true}, []string{"--root", root, "--keep-root"}},
		{disks.KeepWish{Format: []string{home}}, []string{"--root", root, "--format", "/home"}},
	} {
		d, p := s.Decide(disks.Wish{Way: disks.WayKeep, Keep: &x.wish})
		if d == nil {
			t.Fatalf("no decision: %+v", p.Problems)
		}
		made := plan(x.args...)
		if not := d.Covers(m.Disks(), made); len(not) > 0 {
			t.Errorf("%q: %+v", x.args, not)
		}
		if again := plan(x.args...); again.Hash != made.Hash || hashes[made.Hash] {
			t.Errorf("%q: the hash %s, then %s", x.args, made.Hash, again.Hash)
		}
		hashes[made.Hash] = true
	}

	for _, x := range []struct {
		args []string
		want string
	}{
		{[]string{"--keep-data", "--root", "UUID=nobody", "--plan", "x"}, "refused: --root UUID=nobody: no such device"},
		{[]string{"--keep-data", "--format", "/srv", "--plan", "x"}, "refused: --format /srv: the old fstab has no such mountpoint"},
		{[]string{"--keep-data", "--format", "/boot/efi", "--plan", "x"}, "refused: --format /boot/efi"},
		{[]string{"--keep-data", "--confirm", strings.Repeat("0", 64)}, "is not the one that was confirmed ("},
		{[]string{"--keep-data"}, "--confirm HASH installs it"},
		{[]string{"--keep-data", "--checked"}, "contradict"},
		{[]string{"--keep-root"}, "belong to --keep-data"},
		{[]string{"--later"}, "unknown argument --later"},
	} {
		out, status := run(t, c, command(x.args...), spec)
		if status != 2 || !strings.Contains(out, x.want) || !strings.HasSuffix(out, "install.sh: nothing was written to the disks\n") {
			t.Errorf("%q: %d\n%s", x.args, status, out)
		}
		// a refusal is in the file as well, and nothing of an earlier run
		text, status := run(t, c, iinst.KeepPlanCommand, nil)
		if refused := strings.Contains(out, "refused: --"); refused != (status == 0) || refused && !strings.Contains(text, `"refused"`) {
			t.Errorf("%q: the plan's file: %d\n%s", x.args, status, text)
		}
	}
	if m.Count("install") != 0 || m.Disks().Hash() != s.Hash() {
		t.Errorf("something was written: %v", m.Effects())
	}

	// the plan that was confirmed, attached to the session
	confirm := []string{"--keep-data", "--root", root, "--confirm", plan("--root", root).Hash}
	m.Configure(func(o *Options) { o.Install = Fail })
	if out, status := run(t, c, command(confirm...), spec); status != 1 || !strings.Contains(out, "==> keep-data: writing begins\n") || len(m.Disks().Systems) != 0 {
		t.Errorf("a run that fails: %d\n%s", status, out)
	}
	m.Configure(func(o *Options) { o.Install = Succeed })
	if out, status := run(t, c, command(confirm...), spec); status != 2 || !strings.Contains(out, "no such device") {
		t.Errorf("the plan of the old system is confirmed again: %d\n%s", status, out)
	}
	confirm = []string{"--keep-data", "--confirm", plan().Hash}
	if out, status := run(t, c, command(confirm...), spec); status != 0 || !strings.HasSuffix(out, "==> done\n") {
		t.Errorf("the second attempt: %d\n%s", status, out)
	}
	after := m.Disks()
	i := slices.IndexFunc(after.Things, func(x disks.Thing) bool { return x.Name == "data/pg" })
	if x := after.Things[i]; len(after.Systems) != 1 || after.Systems[0].ID != "ubuntu" || after.Systems[0].HostName != "db-01" || !slices.Equal(x.At, []string{"/var/lib/postgresql"}) || x.Used != 412<<30 {
		t.Errorf("the disks afterwards: %+v, %+v", after.Systems, x)
	}
}
