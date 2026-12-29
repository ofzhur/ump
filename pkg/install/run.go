// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/profile"
)

// RunInstaller runs the installer in UMP's rescue system, as root with
// its host key pinned: the installation's keys go into root's
// authorized_keys there, the specification (with the storage and the
// private networks) is written from stdin, and the installer is fetched
// from the storage and run with it. It erases every disk the
// specification names (every disk, when it names none). Its "==> "
// lines go to Progress.
//
// With a decision about the disks (Installation.Disks) it erases only the
// disks that CheckDisks found (Checkpoint.Disks; ErrCheckpoint without
// them), and the installer compares them once more right before it writes
// (--checked): a disk that is another one now, or is gone, ends it with
// status 2 (ErrRefused). Before another run of the installer, where an
// earlier one may have written, or another decision is given, the step
// looks at the disks as CheckDisks does, and fails as it does
// (DisksChanged).
//
// With a decision of the way keep the installer formats what its plan says
// and leaves the rest alone. It is started with the hash of the plan that
// CheckDisks compared (--confirm), and plans again: where its plan is
// another one by then, it ends with status 2 (ErrRefused). After a failure
// while it wrote, calling again looks and plans again, and the installer
// goes on from what it saved of the old system.
//
// Where UMP's rescue system has the runner (ump-install-run), the
// installer runs detached from the SSH session: the checkpoint records
// the run (Checkpoint.Run) before its start, and the step follows its
// log and its exit status, Waits.Installer at most per call (ErrWaited:
// the installer goes on, and calling again follows it from the line it
// read last). A connection lost meanwhile is dialled again for
// Waits.Down. A step that resumes takes the outcome of its run where it
// ended, follows it where it goes on, and starts it where its start
// never reached the server. An image without the runner runs the
// installer attached to the session, as images published before it do,
// unless DetachedOnly refuses it (ErrNotCovered) before anything is
// written; a step that resumes after such a run refuses while an
// installer still runs there (ErrStillRunning) and otherwise runs it
// again, which starts over.
//
// The installer's exit status says what came of it: 0 done, 2 nothing
// written to the disks (ErrRefused), another a failure after writing had
// begun (ErrFailed); a connection that ended is ErrConnectionLost, and a
// rescue system that could not fetch the installer fails with ErrFetch.
// A 2 is not believed where the installer said that it writes, as one
// older than that rule could end, nor after a run that wrote: it is
// ErrFailed then, and the disks may be half-written. Checkpoint.Wrote
// records that the disks were written, or may have been, as soon as it
// is known, and Checkpoint.MayHaveWritten says whether the old system
// may be started again. Once the installer is done,
// the installer's record of the new system is read (Checkpoint.Recorded)
// and its host key pinned for Verify (HostKeys.System); a record without
// keys leaves the key to Verify: SystemHostKey checks it where set, else
// the first key that lets the administrator in is taken. A record that
// could not be read leaves the step where it is, and calling again reads
// it again (Run.RecordUnread), without running the installer again; no
// key is taken on first use in its place. With RequireProvedImage, a
// host key of UMP's rescue system that was pinned without a proof, and
// that ImageHostKey does not accept either, is refused before anything
// is sent (ErrNoHostKey). Next: BootFromDisks.
//
// Talos's installer gets the machine configuration beside the specification,
// over the same connection, and has it in the memory of UMP's rescue system.
// Once it ended, or did not start, the step removes it there, before it
// records the end, and also when ctx ended; where that fails, the error says
// so, or a warning in Progress after status 0. A call that leaves a run that
// goes on leaves it to the next one. The record has no host keys then, and its
// facts get two of the machine configuration: talos_machine and
// talos_ca_sha256.
func RunInstaller(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepRunInstaller
	if err := in.begin(cp, step); err != nil {
		return err
	}
	if cp.HostKeys.Image == "" {
		return fmt.Errorf("%w: it has no host key of UMP's rescue system", ErrCheckpoint)
	}
	spec, err := in.spec()
	if err != nil {
		return err
	}
	// a run that is done needs its disks no more
	recordOnly := cp.recordOnly()
	if !recordOnly && (in.Disks == nil) != (cp.Disks == nil) {
		if in.Disks == nil {
			// without the decision the installer would erase every disk
			return fmt.Errorf("%w: it has the disks of a decision, and the Installation has none (Disks)", ErrCheckpoint)
		}
		return fmt.Errorf("%w: it is at step %s without the disks of the decision, which %s finds", ErrCheckpoint, step, StepCheckDisks)
	}
	var plan *iinst.TalosPlan
	if in.isTalos() && !recordOnly {
		if plan, err = in.planTalos(); err != nil {
			return err
		}
	}
	c, err := in.dialPinned(ctx, cp.Address, sshPort, "root", cp.HostKeys.Image)
	if err != nil {
		return fmt.Errorf("UMP's rescue system on %s does not let the installation in: %w", cp.Address, err)
	}
	r := &runner{in: in, cp: cp, c: c, spec: spec, talos: plan}
	defer r.drop()
	if recordOnly {
		in.say(step, "The installer's run %s on %s is done; its record of the new system is read again.", cp.Run.ID, cp.Address)
		r.clean(ctx, iinst.TalosClean, nil)
		return r.recorded(ctx)
	}
	st, err := r.state(ctx)
	if err != nil {
		return err
	}
	if !st.Runner {
		if in.detachedOnly() {
			return fmt.Errorf("%w: UMP's rescue system %s on %s has no runner for the installer (ump-install-run), as images published before it have none, and %s runs the installer detached only; nothing was written: pin RescueVersion to an image that has it (it is %s)", ErrNotCovered, cp.ImageVersion, cp.Address, holds("DetachedOnly", in.DetachedOnly), nonEmpty(in.RescueVersion, "empty, the current one"))
		}
		return r.attached(ctx)
	}
	return r.detached(ctx, st)
}

// runner is a call of RunInstaller: the connection to UMP's rescue
// system, which a follow dials again when it is lost, and how far the
// run's log was read.
type runner struct {
	in   *Installation
	cp   *Checkpoint
	c    *Client
	spec *profile.Spec
	// talos is what Talos's installer gets beside the specification; nil
	// for another system, and once the installer is done
	talos *iinst.TalosPlan
	// data is what the installer gets: the specification as JSON
	// (specify), with the keys of a cluster in it for Talos. It goes to the
	// standard input of a command and nowhere else
	data []byte
	// offset is how far the log was read, lineEnd the end of its last
	// whole line read, and from where this call began to read it
	offset, lineEnd, from int64
}

// specify makes what the installer gets: the specification, with the
// checkpoint's disks where there is a decision about them. It is called
// right before the record of a start.
func (r *runner) specify() error {
	if r.cp.Disks != nil && r.cp.Disks.Plan == "" {
		r.cp.Disks.fill(r.spec)
	}
	data, err := r.spec.JSON()
	if err == nil && r.talos != nil {
		data, err = r.talos.Input(data)
	}
	r.data = data
	return err
}

// lookAgain looks at the disks again before the installer runs, and
// records what it found, where CheckDisks's answer is no longer enough: an
// installer ran since (ran), the decision is another one, or the installer
// planned in another boot (--checked compares the boot by itself).
func (r *runner) lookAgain(ctx context.Context, ran bool) error {
	in, cp := r.in, r.cp
	if in.Disks == nil {
		return nil
	}
	if !ran && cp.Disks.Decision == in.Disks.Hash() {
		if cp.Disks.Plan == "" {
			return nil
		}
		if same, err := r.sameBoot(ctx); same || err != nil {
			return err
		}
	}
	if err := in.checkDisks(ctx, r.c, cp, StepRunInstaller); err != nil {
		return err
	}
	return in.record(ctx, cp)
}

// drop closes the connection.
func (r *runner) drop() {
	if r.c != nil {
		r.c.Close()
		r.c = nil
	}
}

// state asks UMP's rescue system whether it has the runner, and where
// its run stands.
func (r *runner) state(ctx context.Context) (iinst.RunState, error) {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	out, status, err := r.c.Output(pctx, iinst.RunnerStatusCommand)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return iinst.RunState{}, ctx.Err()
		}
		return iinst.RunState{}, fmt.Errorf("whether UMP's rescue system on %s has a runner for the installer cannot be told: %w", r.cp.Address, err)
	}
	st, ok := iinst.ParseRunState(out)
	if status != 0 || !ok {
		return iinst.RunState{}, fmt.Errorf("UMP's rescue system on %s did not say whether it has a runner for the installer (exit status %d): %q", r.cp.Address, status, clip(strings.TrimSpace(out), maxField))
	}
	return st, nil
}

// earlier checks, for a step that resumes after its record, that no
// installer of an earlier run still runs there (ErrStillRunning): the
// earlier run is over, and the installer runs again. How far that run
// came nobody read, so it may have written (Checkpoint.Wrote).
func (r *runner) earlier(ctx context.Context) error {
	in, cp := r.in, r.cp
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	status, err := r.c.Run(pctx, installerRunning, nil, nil, nil)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("whether an installer of an earlier run still runs in UMP's rescue system on %s cannot be told: %w", cp.Address, err)
	}
	if status == 0 {
		return fmt.Errorf("%w in UMP's rescue system on %s, an earlier run's: resume once it ended", ErrStillRunning, cp.Address)
	}
	cp.Wrote = true
	in.say(StepRunInstaller, "The installer of an earlier run on %s is over; it runs again, from the start.", cp.Address)
	return nil
}

// attached runs the installer attached to the SSH session, as on an
// image without the runner: the session's end ends the installer, so
// nothing cuts the run short, and a connection lost meanwhile cannot be
// reattached.
func (r *runner) attached(ctx context.Context) error {
	const step = StepRunInstaller
	in, cp, spec := r.in, r.cp, r.spec
	if cp.Started {
		if err := r.earlier(ctx); err != nil {
			return err
		}
	}
	if err := in.checkProved(cp, r.c); err != nil {
		return err
	}
	if err := r.specify(); err != nil {
		return err
	}
	in.say(step, "UMP's rescue system on %s has no runner for the installer (ump-rescue %s): it runs attached to this connection, and a connection lost meanwhile cannot be reattached.", cp.Address, nonEmpty(cp.ImageVersion, "?"))
	cp.Run = &InstallerRun{ID: newRunID()}
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	in.say(step, "Installing %s on %s as %s.", spec.OS, in.Machine.Name, spec.Hostname)
	lw := in.lines(step)
	status, err := r.c.Run(ctx, iinst.InstallerCommand(spec.Storage, in.keys(), "", iinst.RecordArgs()), bytes.NewReader(r.data), lw, lw)
	lw.flush()
	if err != nil {
		if ctx.Err() != nil {
			// the session's end ended the installer, wherever it was
			cp.Wrote = true
			return errors.Join(err, in.record(context.WithoutCancel(ctx), cp))
		}
		if !errors.Is(err, ErrConnectionLost) {
			return err
		}
		status = 255
	}
	var failed error
	switch lw.installerResult(status, cp.Wrote) {
	case iinst.InstallerDone:
		cp.Run.Ended, cp.Wrote = true, true
		in.say(step, "%s is installed on %s.", spec.OS, in.Machine.Name)
		return r.recorded(ctx)
	case iinst.InstallerLost:
		cp.Wrote = true
		return errors.Join(fmt.Errorf("%w: the connection to %s ended during the installation; the server is in UMP's rescue system, and its disks may be written", ErrConnectionLost, cp.Address), in.record(ctx, cp))
	case iinst.InstallerFailed:
		cp.Run.Ended, cp.Wrote = true, true
		return errors.Join(r.failure(status, lw.last()), in.record(ctx, cp))
	case iinst.InstallerMissing:
		failed = fmt.Errorf("%w: %s could not fetch the installer from %s/install/install.sh (exit status %d); the server must reach the storage", ErrFetch, cp.Address, spec.Storage, status)
	default:
		failed = r.refusal(lw.last())
	}
	// nothing was written: the step may run again
	cp.Started, cp.Run.Ended = false, true
	return errors.Join(failed, in.record(ctx, cp))
}

// refusal is the error of a run that ended before it wrote anything
// (exit status 2); reason is its last line, as lineWriter.last has it.
func (r *runner) refusal(reason string) error {
	return fmt.Errorf("%w: the installer stopped before anything was written to the disks (exit status 2)%s; the server stays in UMP's rescue system", ErrRefused, reason)
}

// failure is the error of a run that ended with another status, or with
// 2 where the disks were written all the same.
func (r *runner) failure(status int, reason string) error {
	half := ""
	switch {
	case r.cp.Disks != nil && r.cp.Disks.Plan != "":
		half = "; the old system may be gone or moved aside, and what was to stay holds its data: calling again goes on from what the installer saved of the old system"
	case status == 2:
		half = "; the disks may be half-written"
	}
	return fmt.Errorf("%w: the installation on %s failed (exit status %d)%s%s; the server stays in UMP's rescue system", ErrFailed, r.in.Machine.Name, status, reason, half)
}

// detached runs the installer through the runner, or follows the run
// this checkpoint started (Checkpoint.Run), as the runner's state says.
func (r *runner) detached(ctx context.Context, st iinst.RunState) error {
	const step = StepRunInstaller
	in, cp := r.in, r.cp
	run := cp.Run
	if cp.Started && run != nil && run.Detached && !run.Ended {
		switch {
		case st.ID == run.ID && st.Running:
			in.say(step, "The installer's run %s on %s goes on; following it.", run.ID, cp.Address)
			return r.follow(ctx)
		case st.ID == run.ID:
			in.say(step, "The installer's run %s on %s ended; reading what it wrote.", run.ID, cp.Address)
			return r.follow(ctx)
		case st.Running:
			return fmt.Errorf("%w in UMP's rescue system on %s: the run %s, not this checkpoint's %s; resume once it ended", ErrStillRunning, cp.Address, st.ID, run.ID)
		case run.Offset > 0:
			// none, or an ended run of another ID, after a call read the
			// run's log: the run reached the server and is gone
			return r.gone(ctx, st)
		}
		if err := r.again(ctx, st); err != nil {
			// (the call that did not get as far as the start may have left
			// the file)
			return r.clean(ctx, iinst.TalosClean, err)
		}
		return r.start(ctx)
	}
	if st.Running {
		return fmt.Errorf("%w in UMP's rescue system on %s: the run %s, not this checkpoint's; resume once it ended", ErrStillRunning, cp.Address, st.ID)
	}
	if cp.Started {
		if err := r.earlier(ctx); err != nil {
			return err
		}
	}
	if err := in.checkProved(cp, r.c); err != nil {
		return err
	}
	// (a run of somebody else's may have written as well)
	if err := r.lookAgain(ctx, run != nil || st.ID != ""); err != nil {
		return err
	}
	if err := r.specify(); err != nil {
		return err
	}
	cp.Run = &InstallerRun{ID: newRunID(), Detached: true}
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	return r.start(ctx)
}

// again prepares another start of the checkpoint's run, which no call read
// the log of, and which UMP's rescue system does not have (st). Where that has
// no run at all, the start never reached it: it keeps its last run until it
// starts anew, and has another host key then. An ended run of another ID may
// have been there before this one's start was lost, or have taken this one's
// place once it ended: the disks may be written, which is recorded before the
// start, for a program that ends before it reads the new run's end.
func (r *runner) again(ctx context.Context, st iinst.RunState) error {
	const step = StepRunInstaller
	in, cp, run := r.in, r.cp, r.cp.Run
	if err := in.checkProved(cp, r.c); err != nil {
		return err
	}
	if st.ID == "" {
		if err := r.lookAgain(ctx, false); err != nil {
			return err
		}
		if err := r.specify(); err != nil {
			return err
		}
		in.say(step, "The start of the installer's run %s never reached %s; it is started now.", run.ID, cp.Address)
		return nil
	}
	cp.Wrote = true
	if err := r.lookAgain(ctx, true); err != nil {
		return err
	}
	if err := r.specify(); err != nil {
		return err
	}
	if err := in.record(ctx, cp); err != nil {
		return err
	}
	in.say(step, "UMP's rescue system on %s has the ended run %s, and not the installer's run %s; it is started now.", cp.Address, st.ID, run.ID)
	return nil
}

// start sends the keys, the specification and the installer, then the
// runner's start of the checkpoint's run, and follows it.
func (r *runner) start(ctx context.Context) error {
	const step = StepRunInstaller
	in, cp, spec, run := r.in, r.cp, r.spec, r.cp.Run
	in.say(step, "Installing %s on %s as %s.", spec.OS, in.Machine.Name, spec.Hostname)
	if r.talos != nil {
		for _, l := range r.talos.Says() {
			in.say(step, "%s", l)
		}
	}
	lw := in.lines(step)
	status, over, err := r.send(ctx, lw)
	lw.flush()
	if !over {
		// what is removed now may be written once more
		r.remove(ctx, iinst.TalosClean)
		return r.left(ctx.Err())
	}
	if err != nil {
		if errors.Is(err, ErrConnectionLost) {
			err = fmt.Errorf("%w: the connection to %s ended before the installer was started; calling again starts it", ErrConnectionLost, cp.Address)
		}
		return r.clean(ctx, iinst.TalosClean, err)
	}
	if status != 0 {
		// nothing started: the step may run again
		err := r.clean(ctx, iinst.TalosClean, fmt.Errorf("%w: %s could not fetch the installer from %s/install/install.sh (exit status %d)%s; the server must reach the storage", ErrFetch, cp.Address, spec.Storage, status, lw.last()))
		cp.Started, cp.Run = false, nil
		return errors.Join(err, in.record(ctx, cp))
	}
	// a new run's log is read from its start
	run.Offset = 0
	sctx, stop := ctx, context.CancelFunc(func() {})
	if r.talos != nil {
		if err := ctx.Err(); err != nil {
			return r.clean(ctx, iinst.TalosClean, err)
		}
		// (its answer says whose the file is now)
		sctx, stop = outlasting(ctx)
	}
	pctx, cancel := context.WithTimeout(sctx, probeTimeout)
	out, status, err := r.c.Output(pctx, iinst.RunnerStartCommand(run.ID, in.installerArgs(cp.Disks)))
	cancel()
	stop()
	if err != nil {
		// the start may have gone out: calling again asks the runner
		switch {
		case ctx.Err() != nil:
			err = ctx.Err()
		case errors.Is(err, ErrConnectionLost):
			err = fmt.Errorf("%w: the connection to %s ended as the installer's run %s was started; calling again follows it, or starts it", ErrConnectionLost, cp.Address, run.ID)
		default:
			err = fmt.Errorf("the runner of UMP's rescue system on %s did not say whether it started the installer's run %s: %w", cp.Address, run.ID, err)
		}
		return r.unanswered(ctx, err)
	}
	if status != 0 {
		if other, ok := strings.CutPrefix(strings.TrimSpace(out), "running "); ok && status == iinst.RunnerBusy {
			if other == run.ID {
				return r.follow(ctx)
			}
			err := r.clean(ctx, iinst.TalosCleanSent, fmt.Errorf("%w in UMP's rescue system on %s: the run %s, not this checkpoint's; resume once it ended", ErrStillRunning, cp.Address, clip(other, maxField)))
			cp.Started, cp.Run = false, nil
			return errors.Join(err, in.record(ctx, cp))
		}
		// the runner refused: nothing started
		err := r.clean(ctx, iinst.TalosClean, fmt.Errorf("the runner of UMP's rescue system on %s did not start the installer (exit status %d): %s", cp.Address, status, clip(strings.TrimSpace(out), maxShown)))
		cp.Started, cp.Run = false, nil
		return errors.Join(err, in.record(ctx, cp))
	}
	in.say(step, "The installer runs on %s as run %s, apart from this connection.", cp.Address, run.ID)
	return r.follow(ctx)
}

// send sends the keys and what the installer gets, and fetches the installer:
// PrepareCommand's status and error. A command goes on in UMP's rescue system
// when its call is called off, and writes the file it was sent even after a
// later command removed it. So Talos's file has a command of its own, which
// comes to its end also where ctx ends meanwhile; over is false where it did
// not.
func (r *runner) send(ctx context.Context, lw *lineWriter) (status int, over bool, err error) {
	keys, data := r.in.keys(), bytes.NewReader(r.data)
	if r.talos == nil {
		status, err = r.c.Run(ctx, iinst.PrepareCommand(r.spec.Storage, keys), data, lw, lw)
		return status, true, err
	}
	if err := ctx.Err(); err != nil {
		return -1, true, err
	}
	octx, stop := outlasting(ctx)
	defer stop()
	status, err = r.c.Run(octx, iinst.UploadCommand(keys), data, lw, lw)
	switch {
	case octx.Err() != nil:
		return -1, false, ctx.Err()
	case err != nil && ctx.Err() != nil:
		return -1, true, ctx.Err()
	case err == nil && status == 0:
		status, err = r.c.Run(ctx, iinst.FetchCommand(r.spec.Storage), nil, lw, lw)
	}
	return status, true, err
}

// calledOff is how long a command goes on that has to come to its end where
// the installation is called off (outlasting). It takes a moment.
var calledOff = iinst.TalosCleanTime / 2

// outlasting is a context that ends calledOff after ctx.
func outlasting(ctx context.Context) (context.Context, context.CancelFunc) {
	octx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		sleep(octx, calledOff)
		cancel()
	})
	return octx, func() { stop(); cancel() }
}

// unanswered is the end of a start that gave no answer. Where the runner has
// no such run that goes on, no installer reads the machine configuration, and
// it is removed.
func (r *runner) unanswered(ctx context.Context, outcome error) error {
	if r.cp.Talos == nil {
		return outcome
	}
	var st iinst.RunState
	err := r.still(ctx, func(ctx context.Context) (err error) {
		st, err = r.state(ctx)
		return err
	})
	switch {
	case err != nil:
		return fmt.Errorf("%w; unless this is called again, %s", outcome, iinst.TalosLeft(r.in.Machine.Name))
	case st.Running && st.ID == r.cp.Run.ID:
		return outcome
	case st.Running:
		return r.clean(ctx, iinst.TalosCleanSent, outcome)
	}
	return r.clean(ctx, iinst.TalosClean, outcome)
}

// follow follows the checkpoint's run: its log from Run.Offset and its
// status, every Waits.Poll, over one connection, which is dialled again
// for Waits.Down when it is lost; until the run ends, or Waits.Installer
// runs out.
func (r *runner) follow(ctx context.Context) error {
	const step = StepRunInstaller
	in, cp, run := r.in, r.cp, r.cp.Run
	w := in.Waits.withDefaults()
	var until time.Time
	if in.Waits.Installer > 0 {
		until = time.Now().Add(in.Waits.Installer)
	}
	lw := in.lines(step)
	r.offset, r.lineEnd, r.from = run.Offset, run.Offset, run.Offset
	var lost time.Time
	for {
		end, err := r.look(ctx, lw)
		switch {
		case err == nil && end != nil:
			return end()
		case err == nil:
			lost = time.Time{}
		case ctx.Err() != nil:
			return r.leave(ctx)
		default:
			r.drop()
			if lost.IsZero() {
				lost = time.Now()
				in.say(step, "The connection to UMP's rescue system on %s broke (%v); following the installer's run %s again.", cp.Address, err, run.ID)
			}
			if time.Since(lost) >= w.Down {
				return errors.Join(fmt.Errorf("%w: UMP's rescue system on %s could not be followed for %s while the installer's run %s goes on there; calling again follows it: %w", ErrConnectionLost, cp.Address, fmtWait(w.Down), run.ID, err), r.recordOffset(ctx))
			}
		}
		if !until.IsZero() && !time.Now().Before(until) {
			return errors.Join(fmt.Errorf("%w: the installer's run %s on %s goes on after %s; calling again follows it", ErrWaited, run.ID, cp.Address, fmtWait(in.Waits.Installer)), r.recordOffset(ctx))
		}
		if sleep(ctx, w.Poll) != nil {
			return r.leave(ctx)
		}
	}
}

// leave ends a follow whose ctx ended: how far the log was read is
// recorded all the same. A call that follows knows by it that the run
// reached the server, should another one have taken its place by then.
func (r *runner) leave(ctx context.Context) error {
	return errors.Join(ctx.Err(), r.recordOffset(context.WithoutCancel(ctx)))
}

// recordOffset records how far the log was read, at the end of a line.
func (r *runner) recordOffset(ctx context.Context) error {
	if r.cp.Run.Offset == r.lineEnd {
		return nil
	}
	r.cp.Run.Offset = r.lineEnd
	return r.in.record(ctx, r.cp)
}

// connect dials UMP's rescue system again, with its host key pinned,
// where the connection was dropped.
func (r *runner) connect(ctx context.Context) error {
	if r.c != nil {
		return nil
	}
	dctx, cancel := context.WithTimeout(ctx, probeTimeout)
	c, err := r.in.dialPinned(dctx, r.cp.Address, sshPort, "root", r.cp.HostKeys.Image)
	cancel()
	if err != nil {
		return err
	}
	r.c = c
	return nil
}

// look reads the run's status, then its log, and records when the
// installer said that it writes; once the run ended, the whole log: end
// is then the outcome, which after status 0 reads the record
// (recorded). An error is the connection's; end is an error of the
// checkpoint's record too, which ends the call as everywhere.
func (r *runner) look(ctx context.Context, lw *lineWriter) (end func() error, err error) {
	in, run := r.in, r.cp.Run
	if err := r.connect(ctx); err != nil {
		return nil, err
	}
	st, err := r.state(ctx)
	if err != nil {
		return nil, err
	}
	if st.ID != run.ID {
		return func() error {
			run.Offset = r.lineEnd
			return r.gone(ctx, st)
		}, nil
	}
	ended := !st.Running
	err = r.readLog(ctx, lw, ended)
	if err == nil && ended {
		lw.flush()
	}
	// (also of a log that broke off: what came before is read)
	if nerr := r.noteWriting(ctx, lw); nerr != nil {
		return func() error { return nerr }, nil
	}
	if err != nil {
		return nil, err
	}
	if !ended {
		return nil, nil
	}
	if st.Status != 0 {
		return func() error { return r.ended(ctx, st.Status, lw) }, nil
	}
	return func() error {
		run.Ended, run.Offset, r.cp.Wrote, r.cp.Disks = true, r.offset, true, nil
		if r.cp.Talos != nil {
			r.cp.Talos.fill(r.talos)
		}
		in.say(StepRunInstaller, "%s is installed on %s.", r.spec.OS, in.Machine.Name)
		r.clean(ctx, iinst.TalosClean, nil)
		return r.recorded(ctx)
	}, nil
}

// gone ends the checkpoint's run that UMP's rescue system no longer has
// (st): it started anew, or another program replaced the run once it
// ended. The run reached the server, so the disks may be written.
func (r *runner) gone(ctx context.Context, st iinst.RunState) error {
	in, cp, run := r.in, r.cp, r.cp.Run
	err := fmt.Errorf("%w: UMP's rescue system on %s no longer has the installer's run %s (it says %s); the disks may be written", ErrFailed, cp.Address, run.ID, st)
	if !st.Running { // (else what is there may be the other run's)
		err = r.clean(ctx, iinst.TalosClean, err)
	}
	run.Ended, cp.Wrote = true, true
	return errors.Join(err, in.record(ctx, cp))
}

// ended takes the outcome of a run that ended with a status other than
// 0: 2 says that nothing was written, any other is a failure after
// writing had begun; so is 2 where the disks were written all the same
// (Checkpoint.Wrote: the run said that it writes, or an earlier one
// did). Its reason is the last line of the log that was not progress,
// also where an earlier call read it.
func (r *runner) ended(ctx context.Context, status int, lw *lineWriter) error {
	in, cp, run := r.in, r.cp, r.cp.Run
	run.Ended, run.Offset = true, r.offset
	reason := lw.last()
	if reason == "" {
		reason = r.readBefore(ctx)
	}
	if status == 2 && !cp.Wrote && !r.wroteBefore(ctx) {
		cp.Started = false
		return errors.Join(r.clean(ctx, iinst.TalosClean, r.refusal(reason)), in.record(ctx, cp))
	}
	cp.Wrote = true
	return errors.Join(r.clean(ctx, iinst.TalosClean, r.failure(status, reason)), in.record(ctx, cp))
}

// readBack is how much of the log before this call readBefore reads.
const readBack = 8 << 10

// readBefore is the last line that was not progress in the part of the
// run's log an earlier call read (before r.from, readBack at most), as
// ": LINE"; empty when there is none, or it does not read. It goes
// neither to Output nor to Progress, which had it then.
func (r *runner) readBefore(ctx context.Context) string {
	if r.from <= 0 || r.c == nil {
		return ""
	}
	from := max(0, r.from-readBack)
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	out, status, err := r.c.Output(pctx, iinst.RunnerLogCommand(from))
	cancel()
	if err != nil || status != 0 {
		return ""
	}
	b := []byte(out)
	if n := r.from - from; int64(len(b)) > n {
		b = b[:n]
	}
	if from > 0 {
		// the first line may be cut: left out
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			return ""
		}
		b = b[i+1:]
	}
	w := &lineWriter{}
	w.Write(b)
	w.flush()
	return w.last()
}

// readLog reads the run's log from the offset read so far: whole lines
// go to lw, and a line not ended yet waits for the next look; all reads
// it to its end, the last line too (the run is over, and its log
// complete).
func (r *runner) readLog(ctx context.Context, lw *lineWriter, all bool) error {
	for {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		out, status, err := r.c.Output(pctx, iinst.RunnerLogCommand(r.offset))
		cancel()
		if err != nil {
			return err
		}
		if status != 0 {
			return fmt.Errorf("the runner's log ended with exit status %d", status)
		}
		chunk := []byte(out)
		if len(chunk) == 0 {
			return nil
		}
		n := len(chunk)
		if !all {
			if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
				n = i + 1
			} else if len(chunk) < iinst.MaxLogChunk {
				return nil
			}
		}
		lw.Write(chunk[:n])
		r.offset += int64(n)
		if chunk[n-1] == '\n' {
			r.lineEnd = r.offset
		}
		if !all && len(chunk) < iinst.MaxLogChunk {
			return nil
		}
	}
}

// errRecordUnread is matched by the error of readRecord when UMP's
// rescue system answered and the record did not read.
var errRecordUnread = errors.New("the installer's record could not be read")

// readRecord reads the installer's record in UMP's rescue system: nil
// when it holds nothing. An error that matches errRecordUnread says
// that the system answered and the record did not read; any other is
// the connection's.
func (r *runner) readRecord(ctx context.Context) (*Recorded, error) {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	out, status, err := r.c.Output(pctx, iinst.RecordCommand)
	cancel()
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, ErrOutputTooLong):
		return nil, fmt.Errorf("%w: %w", errRecordUnread, err)
	case err != nil:
		return nil, err
	case status != 0:
		return nil, fmt.Errorf("%w: reading it ended with exit status %d", errRecordUnread, status)
	}
	lines, facts := iinst.ParseRecord(out)
	rec := &Recorded{HostKeys: recordedKeys(lines), Facts: keptFacts(facts)}
	if len(rec.HostKeys) == 0 && len(rec.Facts) == 0 {
		return nil, nil
	}
	return rec, nil
}

// recorded reads the installer's record once the run ended with exit
// status 0 (Run.Ended), dialling UMP's rescue system again for
// Waits.Down where the connection is lost, and takes it (take). Where a
// read fails, Run.RecordUnread is recorded before anything else, and
// the step stays where the record cannot be read: calling again reads
// it again, and runs the installer no more. Next: BootFromDisks.
func (r *runner) recorded(ctx context.Context) error {
	const step = StepRunInstaller
	in, cp := r.in, r.cp
	w := in.Waits.withDefaults()
	var lost time.Time
	for {
		err := r.connect(ctx)
		var rec *Recorded
		if err == nil {
			rec, err = r.readRecord(ctx)
		}
		switch {
		case err == nil:
			cp.Run.RecordUnread = false
			r.take(rec)
			return in.next(ctx, cp, StepBootFromDisks)
		case ctx.Err() != nil:
			// the call ends: the run's end is recorded all the same
			return errors.Join(ctx.Err(), r.unread(context.WithoutCancel(ctx)))
		case errors.Is(err, errRecordUnread):
			return errors.Join(r.unreadable(err), r.unread(ctx))
		}
		r.drop()
		if lost.IsZero() {
			// the run's end is recorded before the record is read again: a
			// program that ends meanwhile reads it, and runs no installer
			if uerr := r.unread(ctx); uerr != nil {
				return errors.Join(err, uerr)
			}
			lost = time.Now()
			in.say(step, "The connection to UMP's rescue system on %s broke (%v) as the installer's record was read; reading it again.", cp.Address, err)
		}
		if time.Since(lost) >= w.Down {
			return errors.Join(fmt.Errorf("%w: the installer's record of the new system on %s could not be read for %s; the installation is done there, and calling again reads the record: %w", ErrConnectionLost, cp.Address, fmtWait(w.Down), err), r.unread(ctx))
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return errors.Join(err, r.unread(context.WithoutCancel(ctx)))
		}
	}
}

// unread records that the run ended with exit status 0 and its record
// is still to be read (Run.RecordUnread).
func (r *runner) unread(ctx context.Context) error {
	if r.cp.Run.RecordUnread {
		return nil
	}
	r.cp.Run.RecordUnread = true
	return r.in.record(ctx, r.cp)
}

// unreadable is the error of a run that ended with exit status 0 whose
// record UMP's rescue system answered for and did not read: no host key
// is taken on first use in its place.
func (r *runner) unreadable(err error) error {
	return fmt.Errorf("the installer's run %s on %s is done, but %w; the new system's host key is not taken on first use in its place: look at UMP's rescue system there, then call again, which reads the record again", r.cp.Run.ID, r.cp.Address, err)
}

// take puts the installer's record into the checkpoint and pins the new
// system's host key from it: the Ed25519 key, else the ECDSA key, else
// the RSA key. Without one, the key is left to Verify, and a progress
// line says so: SystemHostKey checks it where set, else Verify takes the
// first key that lets the administrator in.
func (r *runner) take(rec *Recorded) {
	const step = StepRunInstaller
	in, cp := r.in, r.cp
	if cp.Talos != nil {
		// no SSH, and so no host key: Verify knows Talos by its certificate
		facts := map[string]string(nil)
		if rec != nil {
			facts = rec.Facts
		}
		cp.Recorded, cp.HostKeys.System = &Recorded{Facts: cp.Talos.facts(facts)}, ""
		return
	}
	cp.Recorded, cp.HostKeys.System = rec, ""
	if rec != nil && len(rec.HostKeys) > 0 {
		cp.HostKeys.System = rec.HostKeys[0]
		if key, err := parseHostKey(rec.HostKeys[0]); err == nil {
			in.say(step, "The installer recorded the new system's host keys; %s %s is pinned for it.", key.Type(), ssh.FingerprintSHA256(key))
		}
		return
	}
	if in.SystemHostKey != nil {
		in.say(step, "The installer recorded no host key of the new system; Verify checks the new system's host key with SystemHostKey.")
		return
	}
	in.say(step, "The installer recorded no host key of the new system; Verify takes the first host key that lets %s in.", in.Spec.Admin())
}

// recordedKeys are the host keys of a record as a checkpoint keeps them:
// in authorized_keys form without a comment, one per type, Ed25519, then
// ECDSA, then RSA; others, and keys too long to keep, are left out.
func recordedKeys(lines []string) []string {
	byKind := map[int]string{}
	for _, l := range lines {
		key, err := parseHostKey(l)
		if err != nil || !keepable(key) {
			continue
		}
		kind := -1
		switch t := key.Type(); {
		case t == ssh.KeyAlgoED25519:
			kind = 0
		case strings.HasPrefix(t, "ecdsa-sha2-"):
			kind = 1
		case t == ssh.KeyAlgoRSA:
			kind = 2
		}
		if _, ok := byKind[kind]; kind >= 0 && !ok {
			byKind[kind] = hostKeyLine(key)
		}
	}
	var keys []string
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		keys = append(keys, byKind[kind])
	}
	return keys
}

// The bounds of the facts a checkpoint keeps (Recorded.Facts,
// System.Facts).
const (
	// maxFactsSize is how much the facts take marshalled, at most.
	maxFactsSize = 4 << 10
	// maxFactValue is the longest value kept, its cut marked with "...".
	maxFactValue = 512
)

// keptFacts are facts as a checkpoint keeps them: those systemFacts
// keeps, each value cut to maxFactValue, and whole facts dropped, the
// last key first, until they take maxFactsSize at most marshalled; nil
// when there are none.
func keptFacts(facts map[string]string) map[string]string { return keptWithin(facts, maxFactsSize) }

// keptWithin is keptFacts for a size.
func keptWithin(facts map[string]string, size int) map[string]string {
	kept := systemFacts(facts)
	for k, v := range kept {
		kept[k] = clip(v, maxFactValue-3)
	}
	keys := slices.Sorted(maps.Keys(kept))
	for len(keys) > 0 {
		data, _ := json.Marshal(kept)
		if len(data) <= size {
			break
		}
		delete(kept, keys[len(keys)-1])
		keys = keys[:len(keys)-1]
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

// newRunID makes a new ID for a run of the installer.
func newRunID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
