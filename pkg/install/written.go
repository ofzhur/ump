// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"

	iinst "github.com/ofzhur/ump/internal/install"
)

// MayHaveWritten says whether the server's disks may differ from what
// they were before the installation: a program asks it before it starts
// the old system again (leaves the rescue system, disarms it and
// resets the server, or gives the server back). False is certain:
// nothing was written. Not known counts as written: where the installer
// may have been started and nothing says how far it came, the answer is
// true. It is true once the installer said that it writes, or may have
// written unsaid (Wrote); at StepRunInstaller from the record before its
// start on (Started), until an installer that stopped before it wrote
// anything takes that back; at every later step, StepDone too, also that
// of a RescueEntry, whose server runs its old system by then; and once a
// wipe began (Wipe). It reads a checkpoint of a version that did not
// record Wrote alike, by its step.
func (cp *Checkpoint) MayHaveWritten() bool {
	if cp.Wrote || cp.Wipe != nil && cp.Wipe.Started {
		return true
	}
	switch cp.Step {
	case StepEnterProviderRescue, StepLoadImage, StepWaitImage, StepCheckDisks, StepInRescue:
		return false
	case StepRunInstaller:
		return cp.Started
	}
	return true
}

// noteWriting records that the run wrote to the disks, once the lines
// read so far say so: at once, with how far the log was read, so that a
// program that ends before the next record does not take the disks for
// untouched; also where ctx ended meanwhile. The error is the record's.
func (r *runner) noteWriting(ctx context.Context, lw *lineWriter) error {
	if r.cp.Wrote || !lw.saidWriting() {
		return nil
	}
	r.cp.Wrote = true
	r.cp.Run.Offset = r.lineEnd
	return r.in.record(context.WithoutCancel(ctx), r.cp)
}

// wroteBefore says whether the part of the run's log that an earlier
// call read holds the line that says that writing begins. A call of this
// version recorded that (noteWriting); one of a version that did not know
// the line left nothing of it. Only a run that ended as if nothing was
// written (status 2) is asked; a log that does not read may hold it.
func (r *runner) wroteBefore(ctx context.Context) bool {
	lw := &lineWriter{}
	for at := int64(0); at < r.from; {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		out, status, err := r.c.Output(pctx, iinst.RunnerLogCommand(at))
		cancel()
		if err != nil || status != 0 || out == "" {
			return true
		}
		b := []byte(out)
		if n := r.from - at; int64(len(b)) > n {
			b = b[:n]
		}
		lw.Write(b)
		at += int64(len(b))
	}
	lw.flush()
	return lw.saidWriting()
}
