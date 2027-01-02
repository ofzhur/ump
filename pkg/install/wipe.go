// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	iinst "github.com/ofzhur/ump/internal/install"
)

// Wipe erases every disk of the server from the provider's rescue
// system, which the entry entered (EnterRescue: cp is at StepInRescue,
// with the rescue system's host key pinned). It logs in as root at
// cp.Address on port 22 with that key pinned and asked for by its type
// (RescueTarget), and runs the wipe script there: the disks are those the installer takes when the
// specification names none (whole disks, not read-only, not on USB; a
// Hetzner Cloud Volume attached to the server is one), freed first
// (swap, mounts, ZFS, LVM, md, device-mapper). The EFI system partitions,
// the BIOS boot partitions and Talos's BOOT go before anything else, on all
// disks, as Erase has it: so a Wipe that is cut off leaves a system that
// starts from these whole, or none that starts, and no Talos that starts
// without its configuration, open to everybody. (A system that a BIOS
// starts from an MBR has none of them, and its MBR goes last.) A place that
// takes no zeros is named in Progress, and the wipe goes on.
// Then wipefs removes the signatures of each partition and of each disk,
// and blkdiscard discards the blocks of each disk that takes it. That is no
// secure erase: see docs/library.md. Where the disks held secrets, as those
// of a Talos node do, take Erase, which reads back what it erased. Progress
// gets the wipe's own messages and a line per disk ("==> wiped
// /dev/nvme0n1 476.9G MODEL: signatures removed; discarded"), with
// StepWipe. It uses the entry's Machine, Signers, Dial, Record and
// Progress, so a program passes the entry it entered with.
//
// The checkpoint is recorded with Wipe.Started before the script runs,
// and with the result after: Wipe.Done and the disks. A wipe that is
// called again runs the script again, which wipes wiped disks once more
// and changes nothing else: so does one that resumes after its record.
//
// The script refuses before it changes anything (ErrRefused, with the
// reason; the checkpoint is put back as it was): not root, no wipefs,
// lsblk or findmnt, no disk, more than MaxWipedDisks, / on one of the
// disks or on ZFS, or findmnt saying nothing of / (the rescue system
// must run from memory). A disk whose signatures were not all removed is
// ErrFailed, naming it and the script's line about it (the other disks,
// if any, are wiped, and the disks are recorded); a discard that failed
// is reported, and no failure. A connection that ended during the wipe
// is ErrConnectionLost: calling again wipes again. Another exit status, or
// output that cannot be read or does not fit the status, is ErrFailed as
// well. A login that fails (a key the rescue system refuses, ErrAuth;
// another host key than the pinned one; no answer) changes and records
// nothing. A checkpoint of another server, of another way or step, or
// without the rescue system's host key is refused with ErrCheckpoint.
func Wipe(ctx context.Context, e *RescueEntry, cp *Checkpoint) error {
	const step = StepWipe
	if err := e.fits(cp); err != nil {
		return err
	}
	target, err := cp.RescueTarget(e.Signers...)
	if err != nil {
		return err
	}
	if len(e.Signers) == 0 {
		return errors.New("install: no key to log in with (Signers)")
	}
	target.User, target.Dial = "root", e.Dial
	m := e.Machine
	c, err := Dial(ctx, target)
	if err != nil {
		return fmt.Errorf("the provider's rescue system of %s on %s does not let the wipe in; nothing was changed: %w", m.Name, cp.Address, err)
	}
	defer c.Close()

	prev := cp.Wipe
	again := prev != nil && prev.Started
	cp.Wipe = &DiskWipe{Started: true}
	if err := e.record(ctx, cp); err != nil {
		cp.Wipe = prev
		return err
	}
	switch {
	case again && prev.Done:
		e.say(step, "The disks of %s were wiped before; the wipe runs again.", m.Name)
	case again:
		e.say(step, "An earlier wipe of %s's disks may have begun; the wipe runs again, from the start.", m.Name)
	}
	e.say(step, "Wiping every disk of %s in the provider's rescue system on %s.", m.Name, cp.Address)
	lines := &wipeLines{}
	w := &lineWriter{progress: func(l string) { e.say(step, "%s", l) }, take: lines.take}
	status, err := c.Run(ctx, iinst.WipeCommand, strings.NewReader(iinst.WipeScript(iinst.SysRoot)), w, w)
	w.flush()
	switch {
	case err != nil && ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, ErrConnectionLost):
		return fmt.Errorf("%w: the connection to the provider's rescue system on %s ended during the wipe of %s's disks; they may be partly wiped, and calling again wipes them again", ErrConnectionLost, cp.Address, m.Name)
	case err != nil:
		// the server refused the session or the command: the script did
		// not run
		cp.Wipe = prev
		return errors.Join(fmt.Errorf("the wipe of %s's disks did not start in the provider's rescue system on %s; nothing was changed: %w", m.Name, cp.Address, err), e.record(ctx, cp))
	}
	disks, perr := lines.disks()
	switch {
	case status == iinst.WipeRefused && lines.none():
		cp.Wipe = prev
		return errors.Join(fmt.Errorf("%w: the wipe refused the disks of %s (exit status %d)%s; nothing was changed, the server stays in the provider's rescue system", ErrRefused, m.Name, status, wipeReason(w)), e.record(ctx, cp))
	case perr != nil:
		return fmt.Errorf("%w: the wipe of %s's disks ended with exit status %d, and its output cannot be read (%v)%s; the disks may be partly wiped, and the server stays in the provider's rescue system", ErrFailed, m.Name, status, perr, wipeReason(w))
	case status != 0 && status != iinst.WipeFailed:
		return fmt.Errorf("%w: the wipe of %s's disks ended with exit status %d%s; the disks may be partly wiped, and the server stays in the provider's rescue system", ErrFailed, m.Name, status, wipeReason(w))
	}
	var failed []string
	for _, d := range disks {
		if d.Signatures != SignaturesRemoved {
			failed = append(failed, d.Path)
		}
	}
	switch {
	case status == 0 && len(failed) > 0, status == iinst.WipeFailed && len(failed) == 0:
		return fmt.Errorf("%w: the wipe of %s's disks ended with exit status %d, and its output says otherwise%s; the disks may be partly wiped, and the server stays in the provider's rescue system", ErrFailed, m.Name, status, wipeReason(w))
	}
	cp.Wipe.Disks = disks
	cp.Wipe.Done = status == 0
	fitWipe(cp)
	if status == 0 {
		return e.record(ctx, cp)
	}
	// the other disks are wiped, where there are any
	rest := "the other disks are wiped, and the server"
	if len(failed) == len(disks) {
		rest = "the server"
	}
	return errors.Join(fmt.Errorf("%w: wipefs left signatures on %s of %s (exit status %d)%s; %s stays in the provider's rescue system", ErrFailed, strings.Join(failed, ", "), m.Name, status, lines.reason(w), rest), e.record(ctx, cp))
}

// wipeFailures start the script's lines about a disk whose signatures
// were not removed (internal/install's wipe script: a wipefs that
// failed, signatures left), which say why the wipe failed; the lines
// after them, such as a discard that failed, do not.
var wipeFailures = []string{"ump-wipe: wipefs -af ", "ump-wipe: signatures are left on "}

// wipeLines keeps the wipe script's lines for the library, as they come.
type wipeLines struct {
	mu    sync.Mutex
	lines []string
	over  bool
	// failure is the last line about a disk whose signatures were not
	// removed (wipeFailures)
	failure string
}

// take keeps a line for the library (internal/install.IsWipeLine), at
// most a count and MaxWipedDisks disks. It notes the last line about a
// disk whose signatures were not removed, and leaves it to the other
// lines.
func (l *wipeLines) take(line string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !iinst.IsWipeLine(line) {
		for _, p := range wipeFailures {
			if strings.HasPrefix(line, p) {
				l.failure = clip(line, maxShown)
			}
		}
		return false
	}
	if len(l.lines) > MaxWipedDisks {
		l.over = true
		return true
	}
	l.lines = append(l.lines, line)
	return true
}

// none says that no line for the library came: the script refused
// before it changed anything.
func (l *wipeLines) none() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.lines) == 0 && !l.over
}

// disks reads the lines (internal/install.ParseWipe).
func (l *wipeLines) disks() ([]WipedDisk, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over {
		return nil, fmt.Errorf("more than %d disks reported", MaxWipedDisks)
	}
	parsed, err := iinst.ParseWipe(strings.Join(l.lines, "\n"))
	if err != nil {
		return nil, err
	}
	disks := make([]WipedDisk, len(parsed))
	for i, d := range parsed {
		disks[i] = WipedDisk{Path: d.Path, Size: d.Size, Model: d.Model, Serial: d.Serial, Signatures: d.Signatures, Discard: d.Discard}
	}
	return disks, nil
}

// reason is why signatures were left, as ": LINE": the script's last
// line about a disk whose signatures were not removed, without its
// "ump-wipe: ", whatever came after it; wipeReason when there is none.
func (l *wipeLines) reason(w *lineWriter) string {
	l.mu.Lock()
	failure := l.failure
	l.mu.Unlock()
	if failure == "" {
		return wipeReason(w)
	}
	return ": " + strings.TrimPrefix(failure, "ump-wipe: ")
}

// fitWipe keeps the checkpoint within MaxCheckpointSize: the disks'
// models and serial numbers are dropped, the last disk's first, while it
// is larger.
func fitWipe(cp *Checkpoint) {
	disks := cp.Wipe.Disks
	for i := len(disks) - 1; i >= 0; i-- {
		if data, err := json.Marshal(cp); err == nil && len(data) <= MaxCheckpointSize {
			return
		}
		disks[i].Model, disks[i].Serial = "", ""
	}
}

// wipeReason is the script's last line that says why, as ": LINE",
// without the words the error says itself; its count of the disks with
// signatures left gives way to its line about one of them. Empty when
// there is none.
func wipeReason(w *lineWriter) string {
	r := strings.TrimPrefix(w.reason("ump-wipe: wipefs left signatures on "), ": ")
	r = strings.TrimPrefix(r, "ump-wipe: ")
	r = strings.TrimPrefix(r, "refused: ")
	r = strings.TrimSuffix(r, "; nothing was changed")
	if r == "" {
		return ""
	}
	return ": " + r
}
