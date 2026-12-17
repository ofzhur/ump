// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// written is MayHaveWritten of a checkpoint as it was recorded.
func written(cp Checkpoint) bool { return cp.MayHaveWritten() }

// TestMayHaveWritten: each step, as it begins, with its record before the
// side effect, with Wrote, and after a wipe.
func TestMayHaveWritten(t *testing.T) {
	for step, want := range map[Step]struct{ plain, started bool }{
		StepEnterProviderRescue: {false, false},
		StepLoadImage:           {false, false},
		StepWaitImage:           {false, false},
		StepCheckDisks:          {false, false},
		StepInRescue:            {false, false},
		StepRunInstaller:        {false, true},
		StepBootFromDisks:       {true, true},
		StepReboot:              {true, true},
		StepVerify:              {true, true},
		StepDone:                {true, true},
		// a step this version does not know is not known to leave the disks
		// alone
		"polish": {true, true},
	} {
		for _, c := range []struct {
			name string
			cp   Checkpoint
			want bool
		}{
			{"plain", Checkpoint{Step: step}, want.plain},
			{"started", Checkpoint{Step: step, Started: true}, want.started},
			{"wrote", Checkpoint{Step: step, Wrote: true}, true},
			{"wiped", Checkpoint{Step: step, Wipe: &DiskWipe{Started: true}}, true},
			{"a wipe that was refused", Checkpoint{Step: step, Wipe: &DiskWipe{}}, want.plain},
		} {
			if got := c.cp.MayHaveWritten(); got != c.want {
				t.Errorf("%s, %s: %v, want %v", step, c.name, got, c.want)
			}
		}
	}
	for _, s := range steps {
		if s != StepInRescue && s != StepEnterProviderRescue && s != StepLoadImage && s != StepWaitImage && s != StepCheckDisks && s != StepRunInstaller && !(&Checkpoint{Step: s}).MayHaveWritten() {
			t.Errorf("%s: the disks are taken for untouched", s)
		}
	}
}

// TestWroteJSON: wrote goes out and comes back, is left out while it is
// false, and a checkpoint without it reads (format 1 both).
func TestWroteJSON(t *testing.T) {
	cp := Checkpoint{Format: CheckpointFormat, Server: "fake/1", Step: StepRunInstaller, Started: true, Wrote: true, Run: &InstallerRun{ID: "a", Detached: true, Offset: 42}}
	data, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"format":1,"server":"fake/1","step":"run-installer","started":true,"run":{"id":"a","detached":true,"offset":42},"wrote":true}`; string(data) != want {
		t.Errorf("JSON:\n%s\nwant\n%s", data, want)
	}
	back, err := ParseCheckpoint(data)
	if err != nil || !back.Wrote || !back.MayHaveWritten() {
		t.Errorf("read back: %v, %+v", err, back)
	}
	cp.Wrote = false
	if data, _ := json.Marshal(cp); strings.Contains(string(data), "wrote") {
		t.Errorf("false: %s", data)
	}
	old, err := ParseCheckpoint([]byte(`{"format":1,"server":"fake/1","step":"run-installer","started":true,"run":{"id":"a","detached":true}}`))
	if err != nil || old.Wrote || !old.MayHaveWritten() {
		t.Errorf("without wrote: %v, %+v", err, old)
	}
	// starting the step over takes back that it started, not what it wrote
	back.Restart()
	if back.Started || !back.Wrote || !back.MayHaveWritten() {
		t.Errorf("restart: %+v", back)
	}
	// nor what a run may have written whose end nobody read
	old.Restart()
	if old.Started || !old.Wrote || !old.MayHaveWritten() {
		t.Errorf("restart of a run that was started: %+v", old)
	}
	for _, cp := range []Checkpoint{{Step: StepRunInstaller}, {Step: StepInRescue, Started: true}, {Step: StepEnterProviderRescue, Started: true, Phase: PhaseReset}} {
		cp.Restart()
		if cp.Started || cp.Wrote || cp.MayHaveWritten() {
			t.Errorf("restart where no installer was started: %+v", cp)
		}
	}
}

// player is a runner whose run the test plays: its log and its end are
// what the test says, when it says.
type player struct {
	mu     sync.Mutex
	id     string // empty: no run
	log    string
	status int // the run's exit status; -1 while it runs
}

// play makes the rig's runner the player.
func (r *rig) play() *player {
	p := &player{status: -1}
	r.m.Configure(func(o *installtest.Options) { o.Exec = p.exec })
	return p
}

func (p *player) exec(c *installtest.Command) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f := strings.Fields(c.Line)
	switch {
	case c.System != installtest.SystemImage:
		return 0, false
	case c.Line == iinst.RunnerStatusCommand && p.id == "":
		fmt.Fprintln(c.Stdout, "none")
	case c.Line == iinst.RunnerStatusCommand && p.status < 0:
		fmt.Fprintf(c.Stdout, "running %s\n", p.id)
	case c.Line == iinst.RunnerStatusCommand:
		fmt.Fprintf(c.Stdout, "exited %s %d\n", p.id, p.status)
	case c.Line == iinst.InstallerRunning:
		return 1, true
	case strings.HasPrefix(c.Line, iinst.RunnerPath+" start "):
		p.id = f[2]
		fmt.Fprintf(c.Stdout, "started %s\n", p.id)
	case strings.HasPrefix(c.Line, iinst.RunnerPath+" log "):
		at, _ := strconv.Atoi(f[2])
		at = min(at, len(p.log))
		fmt.Fprint(c.Stdout, p.log[at:min(len(p.log), at+iinst.MaxLogChunk)])
	default:
		return 0, false
	}
	return 0, true
}

// set plays on: the log so far, and the run's exit status, -1 while it
// runs.
func (p *player) set(log string, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.log, p.status = log, status
}

// replace is a run of another ID, which took the place of the one that
// was there.
func (p *player) replace(id, log string, status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.id, p.log, p.status = id, log, status
}

// forget is a rescue system that no longer has the run.
func (p *player) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.id = ""
}

// The lines of the installer's log, as the tests play them.
const (
	logPlan  = "==> machine: amd64, UEFI firmware\n==> releasing the disks\n"
	logWrite = "==> writing begins\n"
	logTar   = "tar: Error is not recoverable: exiting now\n"
)

// TestRunInstallerWrote: a run that ends with exit status 2 after it said
// that it writes failed; its line is recorded with how far the log was
// read at the latest when the call returns, however the log comes.
func TestRunInstallerWrote(t *testing.T) {
	ctx := context.Background()
	// a log that fills the runner's first chunk up to its last byte with
	// the line at its end, and one whose line is cut by the chunk's end
	filled := func(before int) string {
		const line = "==> keep-data: looking\n"
		fill := strings.Repeat(line, (iinst.MaxLogChunk-before)/len(line)-1)
		rest := iinst.MaxLogChunk - before - len(fill)
		return fill + strings.Repeat("x", rest-1) + "\n"
	}
	for _, c := range []struct {
		name, first, rest string
	}{
		{"the line in an earlier call than the end", logPlan + logWrite, "==> wiping the disks\n" + logTar},
		{"an older installer's line", logPlan + "==> wiping the disks\n", logTar},
		{"keep-data's line", logPlan + "==> keep-data: writing begins\n", logTar},
		{"the line alone", logWrite, logTar},
		{"the line at the end of a chunk", filled(len(logWrite)) + logWrite, logTar},
		{"the line over the end of a chunk", filled(len(logWrite)/2) + logWrite, logTar},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, installtest.Options{})
			p := r.play()
			p.set(c.first, -1)
			r.in.Waits.Installer = 20 * time.Millisecond
			cp := r.to(StepRunInstaller)
			if cp.MayHaveWritten() {
				t.Fatalf("before the installer: %+v", cp)
			}
			err := RunInstaller(ctx, r.in, &cp)
			if !errors.Is(err, ErrWaited) {
				t.Fatalf("the first call: %v", err)
			}
			if last := r.last(); !last.Wrote || last.Run == nil || last.Run.Offset != int64(len(c.first)) || !cp.Wrote {
				t.Fatalf("recorded by the first call: %+v, %+v (the line ends at %d)", last, last.Run, len(c.first))
			}
			// another program takes over with the record
			p.set(c.first+c.rest, 2)
			resumed := r.last()
			err = RunInstaller(ctx, r.in, &resumed)
			if !errors.Is(err, ErrFailed) || errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "the installation on web-01 failed (exit status 2): "+strings.TrimSpace(logTar)+"; the disks may be half-written; the server stays in UMP's rescue system") {
				t.Errorf("the end: %v", err)
			}
			for _, cp := range []Checkpoint{resumed, r.last()} {
				if !cp.Started || !cp.Wrote || !cp.Run.Ended || cp.Step != StepRunInstaller || !cp.MayHaveWritten() {
					t.Errorf("after the end: %+v, %+v", cp, cp.Run)
				}
			}
			// a run after it that stops before it writes does not make the
			// disks whole
			p.set(logPlan+"install.sh: no disk matches\ninstall.sh: nothing was written to the disks\n", 2)
			err = RunInstaller(ctx, r.in, &resumed)
			if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "(exit status 2): install.sh: no disk matches; the disks may be half-written;") || !resumed.MayHaveWritten() {
				t.Errorf("the next run: %v, %+v", err, resumed)
			}
		})
	}

	// the line and the end in one look: the line cut by a chunk's end, and
	// the last one, without its newline
	var r *rig
	for _, log := range []string{filled(len(logWrite)/2) + logWrite + logTar, logPlan + strings.TrimSpace(logWrite)} {
		r = newRig(t, installtest.Options{})
		p := r.play()
		p.set(log, 2)
		cp := r.to(StepRunInstaller)
		if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || !cp.Wrote || !cp.Started || !r.last().Wrote || cp.Run.Offset != int64(len(log)) {
			t.Errorf("the line and the end at once: %v, %+v, %+v", err, cp, cp.Run)
		}
	}

	// recorded while the run goes on, once
	n := 0
	for _, rec := range r.records {
		if rec.Wrote && !rec.Run.Ended {
			n++
		}
	}
	if n != 1 {
		t.Errorf("recorded %d times that writing began", n)
	}
}

// TestRunInstallerNothingWritten: status 2 without the line is a
// refusal, over as many calls as it takes, and the old system may be
// started again.
func TestRunInstallerNothingWritten(t *testing.T) {
	ctx := context.Background()
	const reason = "install.sh: the image cannot be fetched from https://ump.example.net/dl/os/debian-13/amd64/rootfs.tar.zst (HTTP 404)"
	const nothing = "\ninstall.sh: nothing was written to the disks\n"
	// words of the specification that look alike are no such line
	const alike = "==> userdata: ==> writing begins\n ==> wiping the disks\n==> writing begins soon\n"
	for _, calls := range []int{1, 2} {
		r := newRig(t, installtest.Options{})
		p := r.play()
		cp := r.to(StepRunInstaller)
		if calls == 2 {
			p.set(logPlan+alike+reason+"\n", -1)
			r.in.Waits.Installer = 20 * time.Millisecond
			if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrWaited) || cp.Wrote || !cp.MayHaveWritten() {
				t.Fatalf("a run that goes on: %v, %+v", err, cp)
			}
		}
		p.set(logPlan+alike+reason+nothing, 2)
		err := RunInstaller(ctx, r.in, &cp)
		if !errors.Is(err, ErrRefused) || errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "the installer stopped before anything was written to the disks (exit status 2): "+reason+"; the server stays in UMP's rescue system") {
			t.Errorf("%d calls: %v", calls, err)
		}
		if cp.Started || cp.Wrote || cp.MayHaveWritten() || written(r.last()) {
			t.Errorf("%d calls: %+v", calls, cp)
		}
	}
}

// TestRunInstallerWroteUnsaid: the disks count as written where nobody
// said so: another exit status, a run that is gone, and a checkpoint of a
// version that did not record the line.
func TestRunInstallerWroteUnsaid(t *testing.T) {
	ctx := context.Background()
	for _, status := range []int{1, 4, 255} {
		r := newRig(t, installtest.Options{})
		p := r.play()
		p.set(logPlan, status)
		cp := r.to(StepRunInstaller)
		err := RunInstaller(ctx, r.in, &cp)
		if !errors.Is(err, ErrFailed) || strings.Contains(err.Error(), "half-written") || !cp.Wrote || !cp.Started || !r.last().Wrote {
			t.Errorf("status %d: %v, %+v", status, err, cp)
		}
	}

	// gone
	r := newRig(t, installtest.Options{})
	p := r.play()
	p.set(logPlan, -1)
	r.in.Waits.Installer = 20 * time.Millisecond
	cp := r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrWaited) || cp.Wrote {
		t.Fatalf("a run that goes on: %v, %+v", err, cp)
	}
	p.forget()
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "the disks may be written") || !cp.Wrote || !r.last().Wrote || !written(r.last()) {
		t.Errorf("gone: %v, %+v", err, cp)
	}

	// done
	r = newRig(t, installtest.Options{})
	p = r.play()
	p.set(logPlan+logWrite, 0)
	cp = r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); err != nil || !cp.Wrote || !cp.MayHaveWritten() || cp.Step != StepBootFromDisks {
		t.Errorf("done: %v, %+v", err, cp)
	}

	// a version that did not know the line read it in an earlier call, and
	// left how far it read alone; what it did not read of it is unknown
	for _, log := range []string{logPlan + "==> wiping the disks\n" + strings.Repeat("==> unpacking\n", 6000) + logTar, logPlan + logTar} {
		r = newRig(t, installtest.Options{})
		p = r.play()
		p.id = "earlier"
		p.set(log, 2)
		cp = r.to(StepRunInstaller)
		cp.Started, cp.Run = true, &InstallerRun{ID: "earlier", Detached: true, Offset: int64(len(log))}
		err := RunInstaller(ctx, r.in, &cp)
		if wrote := strings.Contains(log, "wiping"); cp.Wrote != wrote || cp.MayHaveWritten() != wrote || errors.Is(err, ErrFailed) != wrote || errors.Is(err, ErrRefused) == wrote {
			t.Errorf("a checkpoint without wrote (wiped: %v): %v, %+v", wrote, err, cp)
		}
	}

	// the installer of an earlier run is over, and nothing says how far it
	// came: a refusal after it does not make the disks whole
	r = newRig(t, installtest.Options{Install: installtest.Refuse})
	cp = r.to(StepRunInstaller)
	cp.Started, cp.Run = true, &InstallerRun{ID: "attached"}
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || !cp.Wrote || !cp.MayHaveWritten() {
		t.Errorf("after an earlier run: %v, %+v", err, cp)
	}
}

// TestRunInstallerUnread: a run whose end no call read counts as one that
// wrote, also when the next run stops before it writes: where the call
// that followed it was cancelled and another run took its place, with and
// without a line read, and where the step is started over.
func TestRunInstallerUnread(t *testing.T) {
	ctx := context.Background()
	const refused = logPlan + "install.sh: no disk matches\ninstall.sh: nothing was written to the disks\n"
	// follow starts a run whose log is log, and cancels the call as it
	// reads the log once more
	follow := func(t *testing.T, log string) (*rig, *player) {
		r := newRig(t, installtest.Options{})
		p := r.play()
		p.set(log, -1)
		cp := r.to(StepRunInstaller)
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		reads := 0
		r.m.Configure(func(o *installtest.Options) {
			o.Exec = func(c *installtest.Command) (int, bool) {
				if strings.HasPrefix(c.Line, iinst.RunnerPath+" log ") {
					if reads++; reads == 2 {
						cancel()
					}
				}
				return p.exec(c)
			}
		})
		if err := RunInstaller(cctx, r.in, &cp); !errors.Is(err, context.Canceled) || !cp.Started || cp.Wrote || !written(r.last()) {
			t.Fatalf("the first call: %v, %+v", err, cp)
		}
		return r, p
	}

	// a line was read: the run was there, and is gone
	r, p := follow(t, logPlan)
	if o := r.last().Run.Offset; o != int64(len(logPlan)) {
		t.Errorf("recorded by a call that was cancelled: an offset of %d, want %d", o, len(logPlan))
	}
	p.replace("another", refused, 2)
	cp := r.last()
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "no longer has the installer's run") || !cp.Wrote || !written(r.last()) {
		t.Errorf("gone after a cancelled call: %v, %+v", err, cp)
	}

	// none was read: it is started again, and nobody knows what it did
	r, p = follow(t, "")
	p.replace("another", refused, 2)
	cp = r.last()
	id, before := cp.Run.ID, len(r.records)
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "the disks may be half-written") || cp.Run.ID != id || !cp.Wrote || !written(r.last()) {
		t.Errorf("replaced, and a refusal after it: %v, %+v", err, cp)
	}
	if rec := r.records[before]; !rec.Wrote || !rec.Started || rec.Run.Ended {
		t.Errorf("recorded before the start: %+v, %+v", rec, rec.Run)
	}

	// the rescue system has no run: the start never reached it, and a
	// refusal leaves the old system as it was
	r = newRig(t, installtest.Options{})
	p = r.play()
	p.set(refused, 2)
	cp = r.to(StepRunInstaller)
	cp.Started, cp.Run = true, &InstallerRun{ID: "lost", Detached: true}
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrRefused) || cp.Wrote || cp.MayHaveWritten() {
		t.Errorf("a lost start, and a refusal after it: %v, %+v", err, cp)
	}

	// the step started over while the run's end was not read
	r, p = follow(t, logPlan)
	cp = r.last()
	cp.Restart()
	if !cp.MayHaveWritten() {
		t.Errorf("started over: %+v", cp)
	}
	p.set(refused, 2)
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "the disks may be half-written") || !written(r.last()) {
		t.Errorf("started over, and a refusal after it: %v, %+v", err, cp)
	}
}

// TestRunInstallerWroteRecord: a program that cannot record that writing
// began gets its own error at once, and the installer goes on.
func TestRunInstallerWroteRecord(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{})
	p := r.play()
	p.set(logPlan+logWrite, -1)
	cp := r.to(StepRunInstaller)
	full := errors.New("the store is full")
	record := r.in.Record
	r.in.Record = func(ctx context.Context, cp Checkpoint) error {
		if cp.Wrote {
			return full
		}
		return record(ctx, cp)
	}
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, full) || !strings.Contains(err.Error(), "recording the checkpoint") || cp.Run.Ended {
		t.Fatalf("a record that fails: %v, %+v", err, cp)
	}
	r.in.Record = record
	resumed := r.last()
	if resumed.Wrote || !resumed.MayHaveWritten() {
		t.Errorf("what was recorded before: %+v", resumed)
	}
	p.set(logPlan+logWrite+logTar, 1)
	if err := RunInstaller(ctx, r.in, &resumed); !errors.Is(err, ErrFailed) || !r.last().Wrote {
		t.Errorf("the next call: %v, %+v", err, resumed)
	}
}

// TestAttachedWrote: the same for an installer that runs attached to the
// session, on an image without the runner.
func TestAttachedWrote(t *testing.T) {
	// the connection breaks, or the program gives up, while it runs
	r := newRig(t, installtest.Options{NoRunner: true, Install: installtest.LoseConnection})
	cp := r.to(StepRunInstaller)
	if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrConnectionLost) || !cp.Started || !cp.Wrote || !r.last().Wrote || !written(r.last()) {
		t.Errorf("the connection broke: %v, %+v", err, cp)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	over := make(chan struct{})
	defer close(over)
	answer := func(lines string, status int, wait bool) func(c *installtest.Command) (int, bool) {
		return func(c *installtest.Command) (int, bool) {
			if !strings.Contains(c.Line, "cat > "+iinst.SpecPath) {
				return 0, false
			}
			fmt.Fprint(c.Stdout, lines)
			if wait {
				cancel()
				<-over
			}
			return status, true
		}
	}
	r = newRig(t, installtest.Options{NoRunner: true, Exec: answer(logPlan, 0, true)})
	cp = r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, context.Canceled) || !cp.Started || !cp.Wrote || !r.last().Wrote {
		t.Errorf("the context ended: %v, %+v", err, cp)
	}

	// exit status 2 with the line, and without it
	r = newRig(t, installtest.Options{NoRunner: true, Exec: answer(logPlan+"==> wiping the disks\n"+logTar, 2, false)})
	cp = r.to(StepRunInstaller)
	if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "the disks may be half-written") || !cp.Started || !cp.Wrote || !r.last().Wrote {
		t.Errorf("2 after the wipe: %v, %+v", err, cp)
	}
	r = newRig(t, installtest.Options{NoRunner: true, Exec: answer(logPlan+"install.sh: no disk matches\n", 2, false)})
	cp = r.to(StepRunInstaller)
	if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrRefused) || cp.Started || cp.Wrote || written(r.last()) {
		t.Errorf("2 before it: %v, %+v", err, cp)
	}
	// the installer could not be fetched: nothing ran
	r = newRig(t, installtest.Options{NoRunner: true, Install: installtest.FetchFail})
	cp = r.to(StepRunInstaller)
	if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrFetch) || cp.MayHaveWritten() {
		t.Errorf("not fetched: %v, %+v", err, cp)
	}
}
