// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
)

// The installer's lines as installtest plays them.
var (
	installedLines = []string{"==> writing begins", "==> wiping the disks", "==> partitioning /dev/nvme0n1", "==> unpacking the OS image", "==> installing the boot loader", "==> done"}
	installedLog   = strings.Join(installedLines, "\n") + "\n"
)

// to runs the installation's steps until the checkpoint is at step.
func (r *rig) to(step Step) Checkpoint {
	r.t.Helper()
	cp, err := Start(r.in)
	if err != nil {
		r.t.Fatal(err)
	}
	for cp.Step != step {
		var run func(context.Context, *Installation, *Checkpoint) error
		switch cp.Step {
		case StepEnterProviderRescue:
			run = EnterProviderRescue
		case StepLoadImage:
			run = LoadImage
		case StepWaitImage:
			run = WaitImage
		case StepCheckDisks:
			run = CheckDisks
		case StepRunInstaller:
			run = RunInstaller
		case StepBootFromDisks:
			run = BootFromDisks
		case StepReboot:
			run = Reboot
		default:
			r.t.Fatalf("no step %s", step)
		}
		if err := run(context.Background(), r.in, &cp); err != nil {
			r.t.Fatalf("%s: %v\n%s", cp.Step, err, r.lines())
		}
	}
	return cp
}

// eachOnce checks that each of the installer's lines came to Progress
// once.
func (r *rig) eachOnce(lines []string) {
	r.t.Helper()
	progress := r.lines()
	for _, l := range lines {
		n := 0
		for _, p := range strings.Split(progress, "\n") {
			if p == string(StepRunInstaller)+": "+l {
				n++
			}
		}
		if n != 1 {
			r.t.Errorf("%q came %d times:\n%s", l, n, progress)
		}
	}
}

func TestRunInstallerDetached(t *testing.T) {
	ctx := context.Background()
	// done
	r := newRig(t, installtest.Options{})
	cp := r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); err != nil {
		t.Fatalf("%v\n%s", err, r.lines())
	}
	if cp.Step != StepBootFromDisks || cp.Run == nil || !cp.Run.Detached || !cp.Run.Ended || cp.Run.Offset != int64(len(installedLog)) || r.count("install") != 1 {
		t.Errorf("done: %+v %+v, %s", cp, cp.Run, r.effects())
	}
	if !strings.Contains(r.lines(), "The installer runs on 203.0.113.10 as run "+cp.Run.ID+", apart from this connection.") {
		t.Errorf("progress:\n%s", r.lines())
	}
	r.eachOnce(installedLines)
	if !strings.Contains(r.output.String(), installedLog) {
		t.Errorf("output: %q", r.output.String())
	}
	r.check()

	// refused: nothing changed, and calling again starts a new run
	r = newRig(t, installtest.Options{Install: installtest.Refuse})
	cp = r.to(StepRunInstaller)
	err := RunInstaller(ctx, r.in, &cp)
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "no disk matches the layout") || cp.Started || !cp.Run.Ended || cp.Step != StepRunInstaller || r.count("install") != 0 {
		t.Errorf("refused: %v, %+v", err, cp)
	}
	refused := cp.Run.ID
	r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
	if err := RunInstaller(ctx, r.in, &cp); err != nil || cp.Run.ID == refused || r.count("install") != 1 {
		t.Errorf("after a refusal: %v, %+v", err, cp.Run)
	}
	r.check(err)

	// failed
	r = newRig(t, installtest.Options{Install: installtest.Fail})
	cp = r.to(StepRunInstaller)
	err = RunInstaller(ctx, r.in, &cp)
	if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "exit status 1") || !strings.Contains(err.Error(), "mkfs.ext4") || !cp.Started || !cp.Run.Ended || r.last().Run == nil || !r.last().Run.Ended {
		t.Errorf("failed: %v, %+v", err, cp)
	}
	r.check(err)

	// failed, its line read in an earlier call than its end: the error
	// carries it all the same, and the output has it once
	r = newRig(t, installtest.Options{Install: installtest.Fail, RunTime: 1200 * time.Millisecond})
	r.in.Waits.Installer = 100 * time.Millisecond
	cp = r.to(StepRunInstaller)
	before := false
	for calls := 1; ; calls++ {
		err = RunInstaller(ctx, r.in, &cp)
		if !errors.Is(err, ErrWaited) || calls > 100 {
			break
		}
		before = before || strings.Contains(r.output.String(), "mkfs.ext4")
	}
	if !before || !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "exit status 1): install.sh: mkfs.ext4 /dev/vg0/root failed;") || strings.Count(r.output.String(), "mkfs.ext4") != 1 {
		t.Errorf("failed, its line read before: %v (read before: %v)\n%s", err, before, r.output.String())
	}
	r.check(err)

	// the installer could not be fetched: nothing started
	r = newRig(t, installtest.Options{Install: installtest.FetchFail})
	cp = r.to(StepRunInstaller)
	err = RunInstaller(ctx, r.in, &cp)
	if !errors.Is(err, ErrFetch) || cp.Started || cp.Run != nil || r.last().Started || r.count("install") != 0 {
		t.Errorf("fetch: %v, %+v", err, cp)
	}
	r.check(err)
}

func TestRunInstallerFollows(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{RunTime: 800 * time.Millisecond})
	r.in.Waits.Installer = 100 * time.Millisecond
	cp := r.to(StepRunInstaller)
	calls := 0
	for {
		calls++
		err := RunInstaller(ctx, r.in, &cp)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrWaited) || calls > 50 {
			t.Fatalf("call %d: %v", calls, err)
		}
		if !strings.Contains(err.Error(), "goes on after 100ms; calling again follows it") {
			t.Errorf("call %d: %v", calls, err)
		}
	}
	if calls < 3 || r.count("install") != 1 || cp.Step != StepBootFromDisks {
		t.Errorf("%d calls, %s, %+v", calls, r.effects(), cp)
	}
	r.eachOnce(installedLines)
	// every recorded offset is at the end of a line
	offsets := 0
	for _, rec := range r.records {
		if rec.Run == nil || rec.Step != StepRunInstaller {
			continue
		}
		if o := rec.Run.Offset; o != 0 {
			offsets++
			if o > int64(len(installedLog)) || installedLog[o-1] != '\n' {
				t.Errorf("an offset of %d is not at the end of a line", o)
			}
		}
	}
	if offsets == 0 {
		t.Errorf("no offset recorded")
	}
	r.check()
}

func TestRunInstallerResumes(t *testing.T) {
	ctx := context.Background()
	// the start never reached the server: started now
	r := newRig(t, installtest.Options{})
	cp := r.to(StepRunInstaller)
	cp.Started, cp.Run = true, &InstallerRun{ID: "lost-start", Detached: true}
	if err := RunInstaller(ctx, r.in, &cp); err != nil || !strings.Contains(r.lines(), "The start of the installer's run lost-start never reached 203.0.113.10; it is started now.") || r.count("install") != 1 {
		t.Errorf("a lost start: %v\n%s", err, r.lines())
	}

	// the run goes on: followed
	r = newRig(t, installtest.Options{RunTime: 600 * time.Millisecond})
	r.in.Waits.Installer = 50 * time.Millisecond
	cp = r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrWaited) {
		t.Fatal(err)
	}
	resumed := r.last()
	r.in.Waits.Installer = 0
	if err := RunInstaller(ctx, r.in, &resumed); err != nil || !strings.Contains(r.lines(), "goes on; following it.") || r.count("install") != 1 {
		t.Errorf("a run that goes on: %v\n%s", err, r.lines())
	}
	r.eachOnce(installedLines)

	// the run ended: its outcome taken, no second run
	r = newRig(t, installtest.Options{RunTime: 300 * time.Millisecond})
	r.in.Waits.Installer = 20 * time.Millisecond
	cp = r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrWaited) {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	resumed = r.last()
	if err := RunInstaller(ctx, r.in, &resumed); err != nil || !strings.Contains(r.lines(), "ended; reading what it wrote.") || r.count("install") != 1 || resumed.Step != StepBootFromDisks {
		t.Errorf("a run that ended: %v\n%s", err, r.lines())
	}
	r.eachOnce(installedLines)

	// an earlier run ended, not this checkpoint's: not taken
	r = newRig(t, installtest.Options{})
	cp = r.to(StepRunInstaller)
	other := cp
	if err := RunInstaller(ctx, r.in, &cp); err != nil {
		t.Fatal(err)
	}
	other.Started, other.Run = true, &InstallerRun{ID: "mine", Detached: true}
	if err := RunInstaller(ctx, r.in, &other); err != nil || other.Run.ID != "mine" || !strings.Contains(r.lines(), "has the ended run "+cp.Run.ID+", and not the installer's run mine; it is started now.") || r.count("install") != 2 {
		t.Errorf("an earlier run's end: %v, %+v\n%s", err, other.Run, r.lines())
	}

	// a run whose log a call read is gone (another ended run, or none):
	// it reached the server, so it is not started again
	r = newRig(t, installtest.Options{})
	cp = r.to(StepRunInstaller)
	other = cp
	if err := RunInstaller(ctx, r.in, &cp); err != nil {
		t.Fatal(err)
	}
	other.Started, other.Run = true, &InstallerRun{ID: "mine", Detached: true, Offset: 64}
	err := RunInstaller(ctx, r.in, &other)
	if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "no longer has the installer's run mine (it says exited "+cp.Run.ID+" 0)") || !other.Run.Ended || r.count("install") != 1 || !r.last().Run.Ended {
		t.Errorf("a run read before, replaced: %v, %+v", err, other.Run)
	}
	r = newRig(t, installtest.Options{})
	cp = r.to(StepRunInstaller)
	cp.Started, cp.Run = true, &InstallerRun{ID: "mine", Detached: true, Offset: 64}
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "(it says none)") || r.count("install") != 0 || len(r.m.Spec()) != 0 {
		t.Errorf("a run read before, none: %v, %+v", err, cp.Run)
	}

	// another run goes on: refused
	r = newRig(t, installtest.Options{RunTime: 600 * time.Millisecond})
	r.in.Waits.Installer = 20 * time.Millisecond
	cp = r.to(StepRunInstaller)
	other = cp
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrWaited) {
		t.Fatal(err)
	}
	if err := RunInstaller(ctx, r.in, &other); !errors.Is(err, ErrStillRunning) || !strings.Contains(err.Error(), cp.Run.ID) {
		t.Errorf("another run, a new checkpoint: %v", err)
	}
	other.Started, other.Run = true, &InstallerRun{ID: "mine", Detached: true}
	if err := RunInstaller(ctx, r.in, &other); !errors.Is(err, ErrStillRunning) || r.count("install") != 1 {
		t.Errorf("another run: %v", err)
	}
	r.in.Waits.Installer = 0
	if err := RunInstaller(ctx, r.in, &cp); err != nil {
		t.Errorf("the run itself: %v", err)
	}
	r.check()
}

func TestRunInstallerConnectionLost(t *testing.T) {
	ctx := context.Background()
	// the network drops every connection half-way: followed again
	r := newRig(t, installtest.Options{Install: installtest.LoseConnection, RunTime: 400 * time.Millisecond})
	cp := r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); err != nil || !strings.Contains(r.lines(), "broke") || cp.Step != StepBootFromDisks {
		t.Errorf("a moment: %v\n%s", err, r.lines())
	}
	r.eachOnce(installedLines)

	// for longer than Waits.Down: ErrConnectionLost, and the next call
	// follows it to its end
	r = newRig(t, installtest.Options{RunTime: 600 * time.Millisecond})
	cut := r.in.Waits.Down + 300*time.Millisecond
	r.m.Configure(func(o *installtest.Options) {
		o.Effect = func(name string) {
			if name == "install" {
				time.AfterFunc(100*time.Millisecond, func() { r.m.Cut(cut) })
			}
		}
	})
	cp = r.to(StepRunInstaller)
	err := RunInstaller(ctx, r.in, &cp)
	if !errors.Is(err, ErrConnectionLost) || !strings.Contains(err.Error(), "calling again follows it") || cp.Step != StepRunInstaller || !cp.Started {
		t.Fatalf("long: %v, %+v", err, cp)
	}
	time.Sleep(cut)
	resumed := r.last()
	if err := RunInstaller(ctx, r.in, &resumed); err != nil || r.count("install") != 1 {
		t.Errorf("after the cut: %v\n%s", err, r.lines())
	}
	r.eachOnce(installedLines)
	r.check(err)
}

func TestRunInstallerWithoutRunner(t *testing.T) {
	ctx := context.Background()
	// DetachedOnly refuses before anything is written
	r := newRig(t, installtest.Options{NoRunner: true, ImageVersion: "2026.10.01"})
	r.in.DetachedOnly = true
	cp := r.to(StepRunInstaller)
	records := len(r.records)
	err := RunInstaller(ctx, r.in, &cp)
	if !errors.Is(err, ErrNotCovered) || !strings.Contains(err.Error(), "2026.10.01") || !strings.Contains(err.Error(), "pin RescueVersion") || len(r.m.Spec()) != 0 || len(r.records) != records || cp.Started {
		t.Errorf("DetachedOnly: %v, %+v", err, cp)
	}
	// without it, the installer runs attached
	r.in.DetachedOnly = false
	r.in.Waits.Installer = time.Millisecond
	if err := RunInstaller(ctx, r.in, &cp); err != nil || cp.Step != StepBootFromDisks || cp.Run == nil || cp.Run.Detached || cp.HostKeys.System == "" {
		t.Errorf("attached: %v, %+v", err, cp)
	}
	if !strings.Contains(r.lines(), "has no runner for the installer (ump-rescue 2026.10.01): it runs attached to this connection, and a connection lost meanwhile cannot be reattached.") {
		t.Errorf("progress:\n%s", r.lines())
	}
	r.eachOnce(installedLines)
	r.check(err)
}

func TestRecordedHostKeys(t *testing.T) {
	ctx := context.Background()
	// the new system's key comes from the record, and Verify takes it
	r := newRig(t, installtest.Options{})
	cp := r.to(StepBootFromDisks)
	installed := r.m.HostKeys(installtest.SystemInstalled)
	if cp.Recorded == nil || len(cp.Recorded.HostKeys) != 2 || cp.Recorded.HostKeys[0] != hostKeyLine(installed[0]) || cp.Recorded.HostKeys[1] != hostKeyLine(installed[1]) || cp.HostKeys.System != cp.Recorded.HostKeys[0] {
		t.Fatalf("recorded: %+v, %+v", cp.Recorded, cp.HostKeys)
	}
	if cp.Recorded.Facts["hostname"] != "web-01" || cp.Recorded.Facts["admin"] != "ump" {
		t.Errorf("recorded facts: %v", cp.Recorded.Facts)
	}
	if !strings.Contains(r.lines(), "The installer recorded the new system's host keys; ssh-ed25519 "+ssh.FingerprintSHA256(installed[0])+" is pinned for it.") {
		t.Errorf("progress:\n%s", r.lines())
	}
	asked := false
	r.in.SystemHostKey = func(string, net.Addr, ssh.PublicKey) error { asked = true; return nil }
	if err := Run(ctx, r.in, &cp); err != nil {
		t.Fatal(err)
	}
	if asked || cp.HostKeys.System != hostKeyLine(installed[0]) || cp.System == nil || cp.System.Facts == nil || cp.Recorded.Facts != nil || len(cp.Recorded.HostKeys) != 2 {
		t.Errorf("verified: asked %v, %+v, %+v", asked, cp.System, cp.Recorded)
	}
	r.check()

	// another key answers: refused
	r = newRig(t, installtest.Options{})
	r.in.Waits.System = 500 * time.Millisecond
	cp = r.to(StepVerify)
	other := hostKeyLine(newSigner(t).PublicKey())
	cp.Recorded.HostKeys[0], cp.HostKeys.System = other, other
	err := Verify(ctx, r.in, &cp)
	if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "the server shows a host key the installer did not record") || cp.Step != StepVerify {
		t.Errorf("another key: %v", err)
	}

	// a record without keys: the first key that lets the administrator in
	r = newRig(t, installtest.Options{NoRecordKeys: true})
	cp = r.to(StepBootFromDisks)
	if cp.HostKeys.System != "" || cp.Recorded == nil || len(cp.Recorded.HostKeys) != 0 || cp.Recorded.Facts == nil {
		t.Errorf("no keys recorded: %+v, %+v", cp.HostKeys, cp.Recorded)
	}
	if !strings.Contains(r.lines(), "The installer recorded no host key of the new system; Verify takes the first host key that lets ump in.") {
		t.Errorf("progress:\n%s", r.lines())
	}
	if err := Run(ctx, r.in, &cp); err != nil || !isKey(cp.HostKeys.System, r.m.HostKeys(installtest.SystemInstalled)) {
		t.Errorf("first use: %v, %+v", err, cp.HostKeys)
	}
	r.check(err)

	// a record without keys, and SystemHostKey: it checks the key
	r = newRig(t, installtest.Options{NoRecordKeys: true})
	asked = false
	r.in.SystemHostKey = func(string, net.Addr, ssh.PublicKey) error { asked = true; return nil }
	cp = r.to(StepBootFromDisks)
	if !strings.Contains(r.lines(), "The installer recorded no host key of the new system; Verify checks the new system's host key with SystemHostKey.") || strings.Contains(r.lines(), "first host key") {
		t.Errorf("progress:\n%s", r.lines())
	}
	if err := Run(ctx, r.in, &cp); err != nil || !asked {
		t.Errorf("SystemHostKey: %v, asked %v", err, asked)
	}

	// the record command prints less than Output keeps
	if iinst.MaxRecordOutput >= MaxOutput {
		t.Errorf("the record command prints up to %d bytes, Output keeps %d", iinst.MaxRecordOutput, MaxOutput)
	}
}

// TestRecordUnread: a record that does not read, after a run that ended
// with 0, is read again; the first key that answers is never taken in
// its place, and the installer does not run again.
func TestRecordUnread(t *testing.T) {
	ctx := context.Background()
	// recordHook answers the record command with the status fail says,
	// for the next left reads (all of them while left is below 0): a
	// status below 0 drops the connection, 0 lets the machine answer
	recordHook := func(fail, left, reads *atomic.Int32) func(c *installtest.Command) (int, bool) {
		return func(c *installtest.Command) (int, bool) {
			if c.Line != iinst.RecordCommand {
				return 0, false
			}
			reads.Add(1)
			f := fail.Load()
			if f == 0 || left.Load() == 0 {
				return 0, false
			}
			if left.Load() > 0 {
				left.Add(-1)
			}
			return int(f), true
		}
	}
	for _, detached := range []bool{false, true} {
		name := "attached"
		if detached {
			name = "detached"
		}
		t.Run(name, func(t *testing.T) {
			// the connection drops at the first read: read again within the
			// call, and the recorded key pinned
			var fail, left, reads atomic.Int32
			fail.Store(-1)
			left.Store(1)
			r := newRig(t, installtest.Options{NoRunner: !detached, Exec: recordHook(&fail, &left, &reads)})
			cp := r.to(StepRunInstaller)
			if err := RunInstaller(ctx, r.in, &cp); err != nil || cp.Step != StepBootFromDisks || reads.Load() != 2 || !strings.Contains(r.lines(), "broke") {
				t.Fatalf("a read dropped: %v, %+v, %d reads\n%s", err, cp, reads.Load(), r.lines())
			}
			installed := r.m.HostKeys(installtest.SystemInstalled)
			if cp.Recorded == nil || cp.HostKeys.System != hostKeyLine(installed[0]) || cp.Run.RecordUnread {
				t.Errorf("a read dropped: %+v, %+v", cp.HostKeys, cp.Recorded)
			}
			if strings.Contains(r.lines(), "first host key") {
				t.Errorf("first use:\n%s", r.lines())
			}
			r.check()

			// for longer than Waits.Down: ErrConnectionLost, the step stays,
			// and the next call reads the record, with no second run
			fail.Store(-1)
			left.Store(-1)
			r = newRig(t, installtest.Options{NoRunner: !detached, Exec: recordHook(&fail, &left, &reads)})
			cp = r.to(StepRunInstaller)
			err := RunInstaller(ctx, r.in, &cp)
			last := r.last()
			if !errors.Is(err, ErrConnectionLost) || cp.Step != StepRunInstaller || cp.HostKeys.System != "" || cp.Recorded != nil || last.Step != StepRunInstaller || last.HostKeys.System != "" {
				t.Fatalf("a read dropped for long: %v, %+v", err, cp)
			}
			if !last.Run.RecordUnread || !last.Run.Ended || !strings.Contains(err.Error(), "calling again reads the record") || strings.Contains(err.Error(), "goes on there") {
				t.Errorf("the record unread: %v, %+v", err, last.Run)
			}
			fail.Store(0)
			if err := RunInstaller(ctx, r.in, &last); err != nil || last.Step != StepBootFromDisks || last.HostKeys.System != hostKeyLine(r.m.HostKeys(installtest.SystemInstalled)[0]) || last.Run.RecordUnread || r.count("install") != 1 {
				t.Errorf("after a read dropped for long: %v, %+v, %s", err, last, r.effects())
			}
			if !strings.Contains(r.lines(), "is done; its record of the new system is read again.") {
				t.Errorf("progress:\n%s", r.lines())
			}
			r.check(err)

			// the program ends as the record is read again, after the
			// connection dropped: what it recorded last reads the record,
			// with no second run
			var snap *Checkpoint
			var once sync.Once
			var dropped atomic.Bool
			r = newRig(t, installtest.Options{NoRunner: !detached, Exec: func(c *installtest.Command) (int, bool) {
				if c.Line != iinst.RecordCommand {
					return 0, false
				}
				if dropped.CompareAndSwap(false, true) {
					return -1, true
				}
				once.Do(func() {
					last := r.last()
					snap = &last
				})
				return 0, false
			}})
			cp = r.to(StepRunInstaller)
			if err := RunInstaller(ctx, r.in, &cp); err != nil || cp.Step != StepBootFromDisks {
				t.Fatalf("a read dropped: %v, %+v", err, cp)
			}
			if snap == nil || snap.Step != StepRunInstaller || !snap.Run.Ended || !snap.Run.RecordUnread {
				t.Fatalf("the record as the record is read again: %+v", snap)
			}
			if err := RunInstaller(ctx, r.in, snap); err != nil || snap.Step != StepBootFromDisks || snap.HostKeys.System != cp.HostKeys.System || r.effects() != "arm,reset,entry,install" {
				t.Errorf("resumed from the record as the record was read again: %v, %+v, %s", err, snap, r.effects())
			}
			r.check()

			// the program's context ends as the record is read, and its
			// Record honours the context: the run's end is recorded all the
			// same, and the next call reads the record, with no second run
			cctx, cancel := context.WithCancel(ctx)
			defer cancel()
			var reading atomic.Bool
			r = newRig(t, installtest.Options{NoRunner: !detached, Exec: func(c *installtest.Command) (int, bool) {
				if c.Line == iinst.RecordCommand && reading.CompareAndSwap(false, true) {
					cancel()
					return -1, true
				}
				return 0, false
			}})
			cp = r.to(StepRunInstaller)
			record := r.in.Record
			r.in.Record = func(ctx context.Context, cp Checkpoint) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				return record(ctx, cp)
			}
			err = RunInstaller(cctx, r.in, &cp)
			last = r.last()
			if !errors.Is(err, context.Canceled) || last.Step != StepRunInstaller || !last.Run.Ended || !last.Run.RecordUnread {
				t.Fatalf("cancelled as the record was read: %v, %+v", err, last.Run)
			}
			r.in.Record = record
			if err := RunInstaller(ctx, r.in, &last); err != nil || last.Step != StepBootFromDisks || last.HostKeys.System == "" || r.effects() != "arm,reset,entry,install" {
				t.Errorf("after the cancelled read: %v, %+v, %s", err, last, r.effects())
			}
			r.check(err)

			// it answers, and the record does not read: the step stays, with
			// no key taken
			fail.Store(1)
			left.Store(-1)
			r = newRig(t, installtest.Options{NoRunner: !detached, Exec: recordHook(&fail, &left, &reads)})
			cp = r.to(StepRunInstaller)
			err = RunInstaller(ctx, r.in, &cp)
			if err == nil || !strings.Contains(err.Error(), "reading it ended with exit status 1") || !strings.Contains(err.Error(), "not taken on first use") || cp.Step != StepRunInstaller || cp.HostKeys.System != "" {
				t.Fatalf("a record that does not read: %v, %+v", err, cp)
			}
			fail.Store(0)
			if err := RunInstaller(ctx, r.in, &cp); err != nil || cp.Step != StepBootFromDisks || cp.HostKeys.System == "" || cp.Recorded == nil || r.count("install") != 1 {
				t.Errorf("after a record that did not read: %v, %+v", err, cp)
			}
			r.check(err)
		})
	}
}

// TestShortWaits calls every step as a program that must not wait long
// in one call does: every wait 1 s, and each step called again on
// ErrWaited. The arm, the reset, the jump, the installer and the reboot
// go out once each.
func TestShortWaits(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for a few seconds")
	}
	ctx := context.Background()
	r := newRig(t, installtest.Options{BootDials: 1 << 20, BootTime: 1500 * time.Millisecond, RunTime: 1500 * time.Millisecond})
	r.in.Waits = Waits{Rescue: time.Second, Down: time.Second, Image: time.Second, System: time.Second, Installer: time.Second, Poll: 50 * time.Millisecond}
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	waited := 0
	for calls := 1; ; calls++ {
		err := Run(ctx, r.in, &cp)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrWaited) || calls > 40 {
			t.Fatalf("call %d at %s: %v\n%s", calls, cp.Step, err, r.lines())
		}
		waited++
	}
	if waited < 4 || cp.Step != StepDone {
		t.Errorf("waited %d times: %+v", waited, cp)
	}
	for _, e := range []string{"arm", "reset", "entry", "install", "reboot"} {
		if r.count(e) != 1 {
			t.Errorf("%s: %d times, effects %s", e, r.count(e), r.effects())
		}
	}
	r.check()
}

// TestResumeDetached kills the program at every record and every side
// effect of an installation whose installer runs detached, and resumes
// from its last record: each side effect goes out once, the installer
// too.
func TestResumeDetached(t *testing.T) {
	r := newRig(t, installtest.Options{})
	var fired atomic.Int32
	r.m.Configure(func(o *installtest.Options) { o.Effect = func(string) { fired.Add(1) } })
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil {
		t.Fatal(err)
	}
	ticks := int(fired.Load()) + len(r.records)
	for kill := 1; kill <= ticks; kill++ {
		t.Run(fmt.Sprint(kill), func(t *testing.T) {
			r := newRig(t, installtest.Options{})
			r.in.Waits.Rescue = time.Second
			ctx, die := context.WithCancel(context.Background())
			defer die()
			saved, first := killAt(t, r, kill, die, func(record func(context.Context, Checkpoint) error) {
				r.in.Record = record
			}, func() error {
				cp, err := Start(r.in)
				if err != nil {
					return err
				}
				return Run(ctx, r.in, &cp)
			})
			if first == nil {
				if kill != ticks {
					t.Fatalf("the run did not die at %d", kill)
				}
				return
			}
			resumed, err := ParseCheckpoint(saved)
			if err != nil {
				t.Fatal(err)
			}
			at := fmt.Sprintf("%s/%s/%v", resumed.Step, resumed.Phase, resumed.Started)
			err = Run(context.Background(), r.in, &resumed)
			restarted := false
			if errors.Is(err, ErrLookAtServer) && resumed.Step == StepEnterProviderRescue {
				restarted = true
				resumed.Restart()
				err = Run(context.Background(), r.in, &resumed)
			}
			if err != nil {
				t.Fatalf("resumed at %s: %v\n%s", at, err, r.lines())
			}
			arms := 1
			if restarted {
				arms = 2
			}
			if resumed.Step != StepDone || r.count("arm") != arms || r.count("reset") != 1 || r.count("entry") != 1 || r.count("install") != 1 || r.count("reboot") != 1 {
				t.Errorf("resumed at %s: effects %s", at, r.effects())
			}
			if resumed.Recorded == nil || resumed.HostKeys.System != resumed.Recorded.HostKeys[0] {
				t.Errorf("resumed at %s: host keys %+v, recorded %+v", at, resumed.HostKeys, resumed.Recorded)
			}
			r.check(first)
		})
	}
}

// TestLargestCheckpoint fills every field of a checkpoint as far as the
// library lets it grow: RSA host keys as long as it keeps, the most
// facts, long names. It fits within MaxCheckpointSize.
func TestLargestCheckpoint(t *testing.T) {
	// the longest RSA key a checkpoint keeps
	bits := 4096
	for keepable(rsaHostKey(t, bits+64)) {
		bits += 64
	}
	rsaKey := rsaHostKey(t, bits)
	if !keepable(rsaKey) || keepable(rsaHostKey(t, bits+256)) {
		t.Fatalf("an RSA key of %d bits", bits)
	}
	long := hostKeyLine(rsaKey)
	ecdsa := newECDSASigner(t).PublicKey()
	// the most facts: many, long and full of what JSON escapes
	facts := map[string]string{}
	for i := 0; i < 200; i++ {
		facts[fmt.Sprintf("fact_%03d_%s", i, strings.Repeat("k", 300))] = strings.Repeat("<&>", 400)
	}
	recorded := recordedKeys([]string{long + " root@x", hostKeyLine(ecdsa), hostKeyLine(newSigner(t).PublicKey())})
	if len(recorded) != 3 {
		t.Fatalf("recorded: %d keys", len(recorded))
	}
	name := strings.Repeat("n", 253)
	var fps []provider.HostKeyFingerprint
	for i := 0; i < 4; i++ {
		fps = append(fps, provider.HostKeyFingerprint{Type: ssh.KeyAlgoRSA, Bits: 16384, Fingerprint: ssh.FingerprintSHA256(rsaKey), Hash: provider.FingerprintSHA256})
	}
	var registered []string
	for i := 0; i < 8; i++ {
		registered = append(registered, ssh.FingerprintLegacyMD5(rsaKey))
	}
	var earlier []string
	for range maxEarlierHostKeys {
		earlier = append(earlier, ssh.FingerprintSHA256(rsaKey))
	}
	for _, f := range []func(*Checkpoint){
		func(cp *Checkpoint) { cp.Recorded.Facts = keptFacts(facts) },
		func(cp *Checkpoint) {
			cp.System = &System{Name: name, Root: strings.Repeat("/dev/mapper/", 21), Admin: strings.Repeat("a", 32), Facts: keptFacts(facts)}
		},
		// Talos has no host key, and authorities as large as they may be
		func(cp *Checkpoint) {
			cp.Format, cp.Talos = CheckpointFormatTalos, largestTalos(t, name)
			cp.Recorded, cp.HostKeys.System = &Recorded{Facts: cp.Talos.facts(facts)}, ""
		},
		func(cp *Checkpoint) {
			cp.Format, cp.Talos = CheckpointFormatTalos, largestTalos(t, name)
			cp.Recorded, cp.HostKeys.System = &Recorded{Facts: cp.Talos.facts(facts)}, ""
			cp.Recorded.Facts["image_version"] = strings.Repeat("v", maxFactValue)
			cp.takeTalos(cp.Talos.waitsFor())
		},
	} {
		cp := Checkpoint{
			Format: CheckpointFormat, Server: "hetzner-robot/" + strings.Repeat("a", 64) + "/" + name,
			Step: StepVerify, Started: true, Way: WayProvider,
			Address: "2001:0db8:0000:0000:0000:0000:0000:0001", User: strings.Repeat("u", 32),
			ImageVersion: strings.Repeat("v", 64),
			ImageWord:    strings.Repeat("f", 64),
			HostKeys:     HostKeys{Running: long, Rescue: long, Image: long, ImageProved: true, System: recorded[2]},
			Rescue:       &Rescue{HostKeyFingerprints: fps, RegisteredKeys: registered, WasUp: true, Halted: true, Down: true, Armed: true, EarlierHostKeys: earlier},
			DiskBoot:     true,
			Run:          &InstallerRun{ID: strings.Repeat("r", 64), Detached: true, Offset: 1 << 40, Ended: true, RecordUnread: true},
			Wrote:        true,
			Recorded:     &Recorded{HostKeys: recorded},
		}
		f(&cp)
		data, err := json.Marshal(cp)
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > MaxCheckpointSize {
			t.Errorf("the largest checkpoint takes %d bytes, more than %d", len(data), MaxCheckpointSize)
		}
		if _, err := ParseCheckpoint(data); err != nil {
			t.Error(err)
		}
		t.Logf("the largest checkpoint: %d bytes (RSA %d bits)", len(data), bits)
	}
	// the facts are kept to 4 KiB: values cut, the last keys dropped
	kept := keptFacts(facts)
	data, _ := json.Marshal(kept)
	if len(data) > 4<<10 || len(kept) == 0 {
		t.Errorf("kept facts: %d bytes, %d facts", len(data), len(kept))
	}
	all := slices.Sorted(maps.Keys(facts))
	if got := slices.Sorted(maps.Keys(kept)); !slices.Equal(got, all[:len(got)]) {
		t.Errorf("the facts kept are not the first keys")
	}
	for _, v := range kept {
		if len(v) > 512 {
			t.Errorf("a value of %d bytes", len(v))
		}
	}
	if kept := keptFacts(map[string]string{"os": "ubuntu-26.04", "long": strings.Repeat("x", 600)}); kept["os"] != "ubuntu-26.04" || len(kept["long"]) != 512 || !strings.HasSuffix(kept["long"], "...") {
		t.Errorf("a long value: %d bytes", len(kept["long"]))
	}
}
