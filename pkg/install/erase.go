// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
)

// MaxEraseRecord is the most bytes that the record of an erase has
// (EraseJob.Record).
const MaxEraseRecord = 16 << 10

// EraseJob says what Erase is to erase.
type EraseJob struct {
	// Disks are the disks, 64 at most, and no other disk is written to. Each
	// is found by its serial number or WWID and its size, whatever the
	// kernel calls it now; one that has neither by its partition table
	// (DiskRef.Table). Key stands for the disk in the record and in the
	// EraseState. Use is not looked at.
	Disks []disks.DiskRef
	// Record is empty for a new erase, else what Save was called with last.
	// It is text of MaxEraseRecord bytes at most, which only this package
	// reads: where the partitions were, which places held something, and how
	// far the erase is. Of what was on a disk it has the GUID of the partition
	// table, and nothing else.
	Record string
	// Save keeps the record. Erase calls it before the first write to a disk
	// and whenever it finds that the erase came further. When it fails before
	// the erase was started, nothing is written. Required.
	Save func(ctx context.Context, record string) error
}

// EraseState is how far an erase is.
type EraseState struct {
	// Unbootable says that no disk that is there has a partition table any
	// more: their first and last MiB read back empty, and so do all their
	// small partitions, of 256 MiB at most. Neither the old system nor its
	// boot loader starts, and what Talos keeps in META and STATE, its machine
	// configuration with the keys in it, is gone. Where nobody could say any
	// more where the partitions were, because a record was lost, or because
	// the disks were a mirror that was open, and the kernel shows no partitions
	// of these, that goes with the rest of the disk.
	Unbootable bool
	// Finished says that every disk that is there is erased and reads back
	// empty. Those that are not there have Missing: look at them. It is false,
	// as Unbootable is, while a disk is there of which nobody can say whether
	// it is one of these.
	Finished bool
	// Done and Total are bytes, of all disks that are there. Done may become
	// smaller: a disk that was discarded is read from the beginning, and one
	// that does not hold what it promised with its discard is overwritten.
	Done, Total int64
	// Disks are the disks of the job, in its order.
	Disks []ErasedDisk
}

// ErasePhase is what happens to a disk.
type ErasePhase string

const (
	// EraseWaiting: nothing was erased yet.
	EraseWaiting ErasePhase = iinst.EraseWaiting
	// EraseUnbootable: the partition tables and the small partitions are
	// gone, and the disk as a whole is next.
	EraseUnbootable ErasePhase = iinst.EraseUnbootable
	// EraseDiscard: its blocks are discarded.
	EraseDiscard ErasePhase = iinst.EraseDiscard
	// EraseReadBack: it is read back, after a discard every byte of it. What
	// is not empty there is overwritten and read again.
	EraseReadBack ErasePhase = iinst.EraseReadBack
	// EraseZeros: every byte is overwritten with zeros.
	EraseZeros ErasePhase = iinst.EraseZeros
	// EraseDone: it is erased, and reads back empty.
	EraseDone ErasePhase = iinst.EraseDone
	// EraseFailed: Reason says why it could not be erased.
	EraseFailed ErasePhase = iinst.EraseFailed
)

// ErasedDisk is how far the erase of one disk is.
type ErasedDisk struct {
	// Key is DiskRef.Key. Path is /dev/sda, for the rescue system that runs;
	// empty when the disk was not looked for in this call.
	Key  string
	Path string
	// Missing says that the disk is not in the server. One that may be there,
	// and that nothing tells from another disk, is not missing: its Phase is
	// EraseFailed. Nothing is written to either.
	Missing bool
	Phase   ErasePhase
	// Done and Total are bytes. Done counts from the beginning of the disk: how
	// far Phase is. With EraseZeros and EraseFailed it is the first byte that
	// could not be overwritten, or was not empty after that, if there is one.
	Done, Total int64
	// Reason is why Phase is EraseFailed, or why the disk is Missing; and with
	// EraseZeros what could not be overwritten so far, if there is something.
	Reason string
}

// How long the questions to the script may take. A disk that is about to
// die takes minutes for each place that it does not read; the script waits two
// for it (looks in erase.sh).
const (
	eraseStatusTime = time.Minute
	eraseLookTime   = 10 * time.Minute
	eraseStartTime  = 5 * time.Minute
	eraseStopTime   = 2 * time.Minute
	// maxEraseAnswer is the most bytes of an answer that are read.
	maxEraseAnswer = 256 << 10
	// minErased is the size that a disk has at least.
	minErased = 16 << 20
)

// Erase erases disks of the server in the provider's rescue system, which the
// entry entered (EnterRescue: cp is at StepInRescue), and reads them back. It
// starts the erase there, or looks at the one that runs, and returns at once:
// it goes on by itself, for hours where it has to overwrite a large disk, and
// a program calls Erase again every now and then until the state has Finished.
// It uses the entry as Wipe does.
//
// Its order: it looks where the partitions are and which places hold
// something, and has that saved (EraseJob.Save). It closes what the rescue
// system opened on these disks: swap, mounts, ZFS, arrays, volume groups. It
// writes zeros over what starts the old system, on all disks and before
// anything else, so that an erase that is cut off leaves no Talos that
// starts without its configuration. (A disk that hangs, or takes no zeros
// there, may start one until EraseState.Unbootable.) Then it writes them
// over the first and the last MiB of all disks, then over all their small
// partitions, and reads that back: EraseState.Unbootable. Then, side by
// side, each disk is discarded, where it can be, and read back past the
// kernel's memory, every byte of it. What is not empty is overwritten with
// zeros, 4 MiB at a time, and read again. Every byte is overwritten without
// that reading where the disk knows no discard, where no place is known that
// held something right before the discard (a disk that looked blank is one of
// these), and where a quick look after it finds something: at the small
// partitions, the first and last 4 MiB, the places that held something, and
// others all over the disk. So is the rest of a disk with many places that are
// not empty. A disk that was overwritten gets the same quick look at its end.
// What a disk takes no zeros for is left out and named, and so is a piece that
// was not empty after the discard and is not after its zeros; all the rest is
// overwritten. Such a disk ends with EraseFailed, in the next call too as long
// as the place is as it was.
//
// So a disk with EraseDone is erased and reads back empty. That is no promise
// about what the disk itself put aside: blocks that it replaced, or copies
// that only its maker's tools reach.
//
// Two callers, one that dies, and a connection that breaks do no harm: at most
// one erase runs on a server, and a call that finds one looks at it. After a
// restart of the rescue system (enter it again) the next call goes on from the
// record: what is overwritten is not overwritten again, and finished disks are
// not touched. A disk that was being read is read from the beginning. A disk
// that is not there is named (ErasedDisk.Missing), and the others are erased;
// so they are when one does not answer any more. When a disk failed, or the
// record cannot be saved, the error comes with the state; the next call tries
// again.
//
// The checkpoint is recorded before the first write, with Wipe.Started: from
// then on MayHaveWritten says so.
//
// ErrRefused: nothing was written by this call. The error says why: a tool is
// missing in the rescue system (it needs flock, setsid and blockdev of
// util-linux, od and a dd that can read past the kernel's memory; without
// blkdiscard everything is overwritten); none of the disks is there; one is
// read-only; something uses one, or does not let go of it; / is on one; an
// array or a volume of one lies on a disk too that the job does not name; or
// somebody wrote to a disk again after it was erased, wholly or half: that
// takes a job with an empty Record. ErrFailed: a disk could not be erased, or
// not be told from another one, a start hangs, or the answer does not read.
// ErrConnectionLost: the erase may run; the next call looks. No error repeats
// anything that was read from a disk. Before the server is reset or left,
// StopErase ends an erase that runs.
func Erase(ctx context.Context, e *RescueEntry, cp *Checkpoint, job EraseJob) (EraseState, error) {
	x := &eraser{e: e, cp: cp, job: job}
	if err := x.begin(); err != nil {
		return EraseState{}, err
	}
	c, err := e.eraseLogin(ctx, cp)
	if err != nil {
		return EraseState{}, fmt.Errorf("the provider's rescue system of %s on %s does not let the erase in: %w", e.Machine.Name, cp.Address, err)
	}
	defer c.Close()
	x.c = c
	err = x.erase(ctx)
	return x.state(), err
}

// StopErase ends the erase that runs in the provider's rescue system
// (Erase), if there is one. It returns nil only when nothing writes to the
// disks any more, and nothing that was asked for before will: every other
// answer, one of a server that does not answer too, says that an erase may
// still run. What is erased stays erased. An Erase after it goes on from its
// record.
func StopErase(ctx context.Context, e *RescueEntry, cp *Checkpoint) error {
	c, err := e.eraseLogin(ctx, cp)
	if err != nil {
		return fmt.Errorf("the provider's rescue system of %s on %s does not let the end of the erase in; one may still run there: %w", e.Machine.Name, cp.Address, err)
	}
	defer c.Close()
	a, err := e.askErase(ctx, c, iinst.EraseRequest{Op: iinst.EraseStop}, eraseStopTime)
	switch {
	case err != nil:
		return fmt.Errorf("whether the erase of %s's disks has ended is not known: %w", e.Machine.Name, err)
	case !a.Free && a.Waits != "":
		return fmt.Errorf("%w: the start of an erase of %s's disks does not come to its end: it waits for %s; ask again", ErrFailed, e.Machine.Name, clip(a.Waits, maxField))
	case !a.Free:
		return fmt.Errorf("%w: the erase of %s's disks was ended, and a disk has still not come to the end of a write; ask again", ErrFailed, e.Machine.Name)
	}
	return nil
}

// eraseLogin logs in to the rescue system, as Wipe does.
func (e *RescueEntry) eraseLogin(ctx context.Context, cp *Checkpoint) (*Client, error) {
	if err := e.fits(cp); err != nil {
		return nil, err
	}
	target, err := cp.RescueTarget(e.Signers...)
	if err != nil {
		return nil, err
	}
	if len(e.Signers) == 0 {
		return nil, errors.New("install: no key to log in with (Signers)")
	}
	target.User, target.Dial = "root", e.Dial
	return Dial(ctx, target)
}

// askErase runs the script and reads its answer.
func (e *RescueEntry) askErase(ctx context.Context, c *Client, r iinst.EraseRequest, wait time.Duration) (iinst.EraseAnswer, error) {
	script, err := iinst.EraseScript(r)
	if err != nil {
		return iinst.EraseAnswer{}, err
	}
	whole := ctx
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	out := &limitedBuffer{max: maxEraseAnswer, full: cancel}
	status, err := c.Run(ctx, iinst.EraseCommand, strings.NewReader(script), out, nil)
	switch {
	case out.over():
		return iinst.EraseAnswer{}, fmt.Errorf("%w: %w (%d bytes)", ErrFailed, ErrOutputTooLong, maxEraseAnswer)
	case whole.Err() != nil:
		return iinst.EraseAnswer{}, whole.Err()
	case errors.Is(err, context.DeadlineExceeded):
		return iinst.EraseAnswer{}, fmt.Errorf("%w: there was no answer within %s", ErrFailed, wait)
	case err != nil:
		return iinst.EraseAnswer{}, err
	}
	a, err := iinst.ParseErase(out.String())
	if err != nil {
		return a, fmt.Errorf("%w: %w (exit status %d)", ErrFailed, err, status)
	}
	return a, nil
}

// eraser is one call of Erase.
type eraser struct {
	e   *RescueEntry
	cp  *Checkpoint
	job EraseJob
	c   *Client

	rec   *eraseRecord
	saved string
	// live is what the script said of the disks in this call, by their keys,
	// and spoilt why a disk is not erased, or not any more, though the record
	// says so; and adopted which disks this record did not have, but that of
	// another erase which is over: nobody knows yet whether it is still true
	live    map[string]iinst.EraseAt
	spoilt  map[string]string
	adopted map[string]bool
}

// eraseRecord is EraseJob.Record.
type eraseRecord struct {
	Format int `json:"format"`
	// Run is the erase that was started last, until its end was seen.
	Run   string        `json:"run,omitempty"`
	Disks []*recordDisk `json:"disks"`
}

// recordDisk is a disk in the record.
type recordDisk struct {
	Key   string `json:"key"`
	Size  int64  `json:"size"`
	Phase string `json:"phase"`
	// Missing says why it was not found when it was looked for last, and There
	// that it may be in the server all the same.
	Missing string `json:"missing,omitempty"`
	There   bool   `json:"there,omitempty"`
	// Cut says that its partition tables and small partitions are gone, Zeros
	// how many bytes were overwritten, from the beginning.
	Cut   bool  `json:"cut,omitempty"`
	Zeros int64 `json:"zeros,omitempty"`
	// Looked says that the rest was filled in, Table the GUID that its
	// partition table had then, or unreadTable, Known that the places can
	// prove a discard: see internal/install.EraseDisk.
	Looked bool       `json:"looked,omitempty"`
	Table  string     `json:"table,omitempty"`
	Known  bool       `json:"known,omitempty"`
	Small  [][2]int64 `json:"small,omitempty"`
	Places []int64    `json:"places,omitempty"`
}

// unreadTable is recordDisk.Table of a disk that could not be read.
const unreadTable = "?"

func (r *eraseRecord) disk(key string) *recordDisk {
	for _, d := range r.Disks {
		if d.Key == key {
			return d
		}
	}
	return nil
}

// readEraseRecord reads a record. An error repeats nothing of it.
func readEraseRecord(text string) (*eraseRecord, error) {
	r := &eraseRecord{Format: 1}
	if text == "" {
		return r, nil
	}
	if err := json.Unmarshal([]byte(text), r); err != nil || len(text) > MaxEraseRecord {
		return nil, errors.New("install: the record of the erase does not read")
	}
	if r.Format != 1 {
		return nil, fmt.Errorf("install: the record of the erase has the format %d, which this version does not know", r.Format)
	}
	seen := map[string]bool{}
	for _, d := range r.Disks {
		if d == nil || !iinst.IsEraseKey(d.Key) || seen[d.Key] || d.Size <= 0 || d.Zeros < 0 || d.Zeros > d.Size || len(d.Small) > iinst.MaxErasePlaces || len(d.Places) > iinst.MaxErasePlaces {
			return nil, errors.New("install: the record of the erase has a disk that does not read")
		}
		seen[d.Key] = true
	}
	return r, nil
}

// text is the record as JSON. Where it is larger than MaxEraseRecord, it
// keeps fewer places, evenly; and then fewer partitions, with which the disk
// is one that has to be overwritten.
func (r *eraseRecord) text() (string, error) {
	for places := iinst.MaxErasePlaces; places > 0; places /= 2 {
		for _, d := range r.Disks {
			d.Places = thinned(d.Places, places)
		}
		if data, err := json.Marshal(r); err != nil || len(data) <= MaxEraseRecord {
			return string(data), err
		}
	}
	for parts := iinst.MaxErasePlaces / 2; ; parts /= 2 {
		for _, d := range r.Disks {
			if len(d.Small) > parts {
				d.Small, d.Known = d.Small[:parts], false
			}
		}
		if data, err := json.Marshal(r); err != nil || len(data) <= MaxEraseRecord || parts == 0 {
			return string(data), err
		}
	}
}

// thinned is n of a list at most, evenly.
func thinned(list []int64, n int) []int64 {
	if len(list) <= n {
		return list
	}
	out := make([]int64, n)
	for i := range out {
		out[i] = list[i*len(list)/n]
	}
	return out
}

// begin checks the job and reads the record.
func (x *eraser) begin() error {
	x.live, x.spoilt, x.adopted = map[string]iinst.EraseAt{}, map[string]string{}, map[string]bool{}
	switch n := len(x.job.Disks); {
	case x.job.Save == nil:
		return errors.New("install: an erase needs Save, which keeps its record")
	case n == 0 || n > maxCheckedDisks:
		return fmt.Errorf("install: %d disks to erase, not 1 to %d", n, maxCheckedDisks)
	}
	seen := map[string]bool{}
	for i, d := range x.job.Disks {
		if !iinst.IsEraseKey(d.Key) || seen[d.Key] {
			return fmt.Errorf("install: disk %d of the erase has no key of its own", i+1)
		}
		if d.Size < minErased {
			return fmt.Errorf("install: disk %s of the erase has %d bytes, which is no disk", d.Key, d.Size)
		}
		seen[d.Key] = true
	}
	var err error
	x.rec, err = readEraseRecord(x.job.Record)
	x.saved = x.job.Record
	return err
}

// keep calls Save where the record is not what was saved last.
func (x *eraser) keep(ctx context.Context) error {
	text, err := x.rec.text()
	if err == nil && text != x.saved {
		err = x.job.Save(ctx, text)
	}
	if err != nil {
		return fmt.Errorf("the record of the erase of %s's disks cannot be saved: %w", x.e.Machine.Name, err)
	}
	x.saved = text
	return nil
}

// state is what is known now.
func (x *eraser) state() EraseState {
	s := EraseState{Disks: []ErasedDisk{}}
	here, cut, done := 0, 0, 0
	for _, ref := range x.job.Disks {
		d := ErasedDisk{Key: ref.Key, Phase: EraseWaiting, Total: ref.Size}
		if r := x.rec.disk(ref.Key); r != nil && !x.adopted[ref.Key] {
			d.Phase, d.Missing, d.Done = ErasePhase(r.Phase), r.Missing != "" && !r.There, r.Zeros
			if live, ok := x.live[ref.Key]; ok {
				d.Path, d.Done, d.Reason = "/dev/"+live.Name, min(live.Bytes, ref.Size), live.Reason
			}
			why := x.spoilt[ref.Key]
			if r.There {
				why = r.Missing
			}
			switch {
			case d.Missing:
				d.Reason = clip(r.Missing, maxField)
			case why != "":
				d.Phase, d.Reason = EraseFailed, clip(why, maxField)
			case r.Phase == iinst.EraseDone:
				d.Done = ref.Size
				done++
			}
			if r.Cut && !d.Missing && why == "" {
				cut++
			}
		}
		if !d.Missing {
			here++
			s.Done, s.Total = s.Done+d.Done, s.Total+d.Total
		}
		s.Disks = append(s.Disks, d)
	}
	s.Unbootable, s.Finished = here > 0 && cut == here, here > 0 && done == here
	return s
}

// without names the disks that are not there, after a sentence about the
// others.
func (s *EraseState) without() string {
	var keys []string
	for _, d := range s.Disks {
		if d.Missing {
			keys = append(keys, d.Key)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	return " Not in the server, and not erased: " + strings.Join(keys, ", ") + "."
}

// note takes what the script says of the disks into the record: of all, or
// only of some.
func (x *eraser) note(a iinst.EraseAnswer, only func(key string) bool) {
	was := x.state()
	for _, d := range a.Disks {
		r := x.rec.disk(d.Key)
		if r == nil || only != nil && !only(d.Key) {
			continue
		}
		x.live[d.Key] = d
		r.Missing, r.There, r.Cut = "", false, r.Cut || d.Cut
		if d.Phase != iinst.EraseWaiting {
			r.Phase = d.Phase
		}
		switch d.Phase {
		case iinst.EraseZeros, iinst.EraseFailed:
			r.Zeros = min(d.Bytes, r.Size)
		case iinst.EraseDone:
			r.Cut, r.Zeros, r.Small, r.Places = true, 0, nil, nil
		}
	}
	now := x.state()
	if !was.Unbootable && now.Unbootable && !now.Finished {
		x.e.say(StepErase, "No system starts from the disks of %s any more; they are erased as a whole now.%s", x.e.Machine.Name, now.without())
	}
	if !was.Finished && now.Finished {
		x.e.say(StepErase, "The disks of %s are erased, and read back empty.%s", x.e.Machine.Name, now.without())
	}
}

// adopt takes disks from the record of another erase: all of them, of one
// that runs, or those alone that this record does not have (adopted).
func (x *eraser) adopt(a iinst.EraseAnswer, all bool) {
	other, err := readEraseRecord(a.Record)
	if err != nil {
		return
	}
	for _, ref := range x.job.Disks {
		d, mine := other.disk(ref.Key), x.rec.disk(ref.Key)
		switch {
		case d == nil || d.Size != ref.Size || d.Missing != "":
			continue
		case mine == nil:
			x.rec.Disks = append(x.rec.Disks, d)
			x.adopted[ref.Key] = !all
		case all:
			*mine = *d
		}
	}
}

func (x *eraser) erase(ctx context.Context) error {
	name := x.e.Machine.Name
	a, err := x.e.askErase(ctx, x.c, iinst.EraseRequest{Op: iinst.EraseStatus}, eraseStatusTime)
	switch {
	case err != nil:
		return fmt.Errorf("how the erase of %s's disks stands is not known: %w", name, err)
	case a.Refused != "":
		return x.refused(a.Refused)
	}
	if a.State == iinst.EraseStarting {
		// (somebody else does what this call would)
		if a.Since < int64(eraseStartTime/time.Second) {
			return nil
		}
		return fmt.Errorf("%w: an erase of %s's disks has been starting for %d minutes, and waits for %s; StopErase ends it, if it can be ended", ErrFailed, name, a.Since/60, clip(a.Waits, maxField))
	}
	if a.State != iinst.EraseNone {
		if over, err := x.follow(ctx, a); over || err != nil {
			return err
		}
	}
	todo, err := x.find(ctx)
	if err != nil {
		return err
	}
	if len(todo) > 0 {
		return x.start(ctx, todo, a.Turn)
	}
	if err := x.keep(ctx); err != nil {
		return err
	}
	// nothing is left to be done, but for disks that nobody can be sure of
	var failed []string
	others := false
	for _, d := range x.state().Disks {
		switch {
		case d.Missing:
		case d.Phase == EraseFailed:
			failed = append(failed, "disk "+d.Key+": "+d.Reason)
		default:
			others = true
		}
	}
	return x.failed(failed, others)
}

// failed is the error for disks that could not be erased; others says that
// there are some that could.
func (x *eraser) failed(list []string, others bool) error {
	if len(list) == 0 {
		return nil
	}
	rest := ""
	if others {
		rest = "; the others are erased"
	}
	return fmt.Errorf("%w: not all disks of %s could be erased: %s%s", ErrFailed, x.e.Machine.Name, strings.Join(list, "; "), rest)
}

// follow takes the state of an erase that runs or has ended. over says that
// there is nothing more to do in this call.
func (x *eraser) follow(ctx context.Context, a iinst.EraseAnswer) (over bool, err error) {
	running, mine := a.State == iinst.EraseRunning, a.Run == x.rec.Run
	switch {
	case mine:
		x.note(a, nil)
	case running:
		x.adopt(a, true)
		x.note(a, nil)
	default:
		// (this is saved once a look has said whether it is still true)
		x.adopt(a, false)
		x.note(a, func(key string) bool { return x.adopted[key] })
		x.rec.Run = ""
		return false, nil
	}
	x.rec.Run = ""
	if running {
		x.rec.Run = a.Run
	}
	if err := x.keep(ctx); err != nil || running {
		return running, err
	}
	if a.State == iinst.EraseEndedFailed {
		var failed []string
		for _, d := range a.Disks {
			if d.Phase == iinst.EraseFailed {
				failed = append(failed, "/dev/"+d.Name+": "+clip(d.Reason, maxField))
			}
		}
		return true, x.failed(failed, len(failed) < len(a.Disks))
	}
	// what comes now looks at the disks once more: one that was missing may
	// be back, and somebody may have written to one since it was erased
	return false, nil
}

func (x *eraser) refused(why string) error {
	return fmt.Errorf("%w: the erase of %s's disks: %s; nothing was written to them", ErrRefused, x.e.Machine.Name, why)
}

// foundDisk is a disk of the job that is there.
type foundDisk struct {
	ref  *disks.DiskRef
	disk *disks.Disk
	mark string
	look iinst.EraseFound
}

// ownIDs are the identities that are a disk's own, and not of what is
// written on it.
func ownIDs(ids []disks.Identity) []string {
	var own []string
	for _, i := range ids {
		if i.Kind != disks.IDTable && i.Kind != disks.IDNamespace {
			own = append(own, i.Value)
		}
	}
	return own
}

// absent is why a disk of the job was not found; there says that it may be
// in the server all the same.
type absent struct {
	why   string
	there bool
}

// names lists disks for a person, three at most.
func names(list []*disks.Disk) string {
	var out []string
	for i, d := range list {
		if i == 3 {
			out = append(out, "others")
			break
		}
		out = append(out, "/dev/"+d.Name)
	}
	return strings.Join(out, ", ")
}

// find looks for the disks of the job and at them, and returns those that are
// to be erased, with their places in the record. It writes nothing.
func (x *eraser) find(ctx context.Context) ([]*foundDisk, error) {
	s, err := Survey(ctx, x.c, disks.Options{DisksOnly: true})
	if err != nil {
		return nil, fmt.Errorf("the disks of %s: %w", x.e.Machine.Name, err)
	}
	var found, nameless []*foundDisk
	taken, why := map[string]bool{}, map[string]absent{}
	for i := range x.job.Disks {
		ref := &x.job.Disks[i]
		want := disks.Disk{IDs: ref.IDs, Size: ref.Size}
		var hits, unsure []*disks.Disk
		for j := range s.Disks {
			same, known := want.Same(&s.Disks[j])
			switch {
			case same:
				hits = append(hits, &s.Disks[j])
			case !known && s.Disks[j].Size == ref.Size:
				unsure = append(unsure, &s.Disks[j])
			}
		}
		switch {
		case len(ownIDs(ref.IDs)) == 0:
			nameless = append(nameless, &foundDisk{ref: ref})
		case len(hits) == 0 && len(unsure) > 0:
			why[ref.Key] = absent{"no disk shows its serial number, and nothing tells whether it is " + names(unsure), true}
		case len(hits) == 0:
			why[ref.Key] = absent{why: "no disk of this size has its serial number"}
		case len(hits) > 1:
			why[ref.Key] = absent{"more than one disk has its serial number: " + names(hits), true}
		case taken[hits[0].Name]:
			return nil, x.refused("two of the disks to erase are /dev/" + hits[0].Name)
		default:
			taken[hits[0].Name] = true
			found = append(found, &foundDisk{ref: ref, disk: hits[0], mark: iinst.EraseMark(ownIDs(hits[0].IDs))})
		}
	}
	// a disk without a serial number is looked for among those of its size
	// that have none either
	may := map[*foundDisk][]*foundDisk{}
	look := slices.Clone(found)
	for _, f := range nameless {
		for j := range s.Disks {
			if d := &s.Disks[j]; d.Size == f.ref.Size && len(ownIDs(d.IDs)) == 0 {
				c := &foundDisk{ref: f.ref, disk: d, mark: "-"}
				may[f], look = append(may[f], c), append(look, c)
			}
		}
	}
	for _, f := range look {
		switch {
		case f.disk.ReadOnly:
			return nil, x.refused("/dev/" + f.disk.Name + " is read-only")
		case f.disk.Unusable != "":
			return nil, x.refused("/dev/" + f.disk.Name + " is not one that ump writes to: " + clip(f.disk.Unusable, maxField))
		case !iinst.IsEraseName(f.disk.Name) || !iinst.IsEraseMark(f.mark):
			return nil, x.refused("the name or the serial number of a disk is not of a form that the erase takes")
		}
	}
	if len(look) > 0 {
		if err := x.look(ctx, look); err != nil {
			return nil, err
		}
	}
	// first those that still have their partition table: they are nobody
	// else's then
	take := func(f, c *foundDisk) {
		taken[c.disk.Name] = true
		found = append(found, c)
		nameless = slices.DeleteFunc(nameless, func(o *foundDisk) bool { return o == f })
	}
	for _, f := range slices.Clone(nameless) {
		if c := x.byTable(f.ref, may[f]); c != nil && !taken[c.disk.Name] {
			take(f, c)
		}
	}
	for _, f := range slices.Clone(nameless) {
		left := slices.DeleteFunc(may[f], func(c *foundDisk) bool { return taken[c.disk.Name] })
		alike := 0
		for _, o := range nameless {
			if o.ref.Size == f.ref.Size {
				alike++
			}
		}
		if c, w := x.byLook(f.ref, left, alike); c != nil {
			take(f, c)
		} else {
			why[f.ref.Key] = w
		}
	}
	var unsure []string
	for _, ref := range x.job.Disks {
		w, ok := why[ref.Key]
		if !ok {
			continue
		}
		r := x.rec.disk(ref.Key)
		if r == nil {
			r = &recordDisk{Key: ref.Key}
			x.rec.Disks = append(x.rec.Disks, r)
		}
		if r.Phase == iinst.EraseDone && !x.adopted[ref.Key] {
			continue
		}
		if r.Phase == "" || x.adopted[ref.Key] {
			*r = recordDisk{Key: ref.Key, Size: ref.Size, Phase: iinst.EraseWaiting}
		}
		delete(x.adopted, ref.Key)
		r.Missing, r.There = clip(w.why, maxAbsent), w.there
		if w.there {
			unsure = append(unsure, "disk "+ref.Key+": "+r.Missing)
		}
	}
	var todo []*foundDisk
	for _, f := range found {
		again, err := x.place(f)
		if err != nil {
			return nil, err
		}
		if again {
			todo = append(todo, f)
		}
	}
	if len(found) == 0 && !x.state().Finished {
		if len(unsure) > 0 {
			return nil, x.refused("none of the disks can be told from others: " + strings.Join(unsure, "; "))
		}
		return nil, x.refused("none of the disks is in this server")
	}
	return todo, nil
}

// maxAbsent is the most bytes of recordDisk.Missing: 64 of them fit into the
// record.
const maxAbsent = 128

// byTable finds a disk of the job that has no serial number by its partition
// table: the one it begins with; or, when an erase was started, the one that
// it ends with, where the first was just overwritten.
func (x *eraser) byTable(ref *disks.DiskRef, may []*foundDisk) *foundDisk {
	r := x.rec.disk(ref.Key)
	var hit *foundDisk
	for _, c := range may {
		if ref.Table == "" || !strings.EqualFold(c.look.Table, ref.Table) ||
			c.look.First != iinst.FirstTable && (r == nil || !r.Looked || r.Cut) {
			continue
		}
		if hit != nil {
			return nil
		}
		hit = c
	}
	if hit != nil {
		hit.mark = "table:" + hit.look.Table
	}
	return hit
}

// byLook finds a disk of the job that has no serial number, and whose
// partition table is gone, among those that are left of its size; alike are
// the disks of the job that are looked for in the same way. It is the only
// one there is, once an erase was started, and only while it begins with
// nothing, as the erase leaves it: a disk that begins with something is
// another one, or somebody wrote to it.
func (x *eraser) byLook(ref *disks.DiskRef, left []*foundDisk, alike int) (*foundDisk, absent) {
	r := x.rec.disk(ref.Key)
	erased := r != nil && r.Phase == iinst.EraseDone
	if erased && x.adopted[ref.Key] && !slices.ContainsFunc(left, func(c *foundDisk) bool { return c.look.Blank() }) {
		erased, r = false, nil
	}
	blank := slices.IndexFunc(left, func(c *foundDisk) bool { return c.look.Blank() })
	switch {
	case len(left) == 0:
		return nil, absent{why: "it has no serial number, and no other disk without one has its size"}
	case erased && blank >= 0:
		return left[blank], absent{}
	case erased:
		// (place says what is wrong with it)
		return left[0], absent{}
	case len(left) == 1 && alike == 1 && r != nil && r.Looked && left[0].look.First == iinst.FirstZero:
		return left[0], absent{}
	case len(left) == 1 && left[0].look.First != iinst.FirstZero:
		return nil, absent{"it has no serial number, and /dev/" + left[0].disk.Name + ", of its size, begins with something else", true}
	}
	var list []*disks.Disk
	for _, c := range left {
		list = append(list, c.disk)
	}
	return nil, absent{"it has no serial number, and nothing tells whether it is " + names(list), true}
}

// look asks the script about disks.
func (x *eraser) look(ctx context.Context, list []*foundDisk) error {
	r := iinst.EraseRequest{Op: iinst.EraseLook}
	for i, f := range list {
		r.Disks = append(r.Disks, iinst.EraseDisk{Key: strconv.Itoa(i), Name: f.disk.Name, Mark: f.mark, Size: f.disk.Size})
	}
	a, err := x.e.askErase(ctx, x.c, r, eraseLookTime)
	switch {
	case err != nil:
		return fmt.Errorf("the look at the disks of %s: %w", x.e.Machine.Name, err)
	case a.Refused != "":
		return x.refused(a.Refused)
	}
	for i, f := range list {
		var ok bool
		if f.look, ok = a.Found[strconv.Itoa(i)]; !ok {
			return fmt.Errorf("%w: the look at the disks of %s leaves out /dev/%s", ErrFailed, x.e.Machine.Name, f.disk.Name)
		}
	}
	return nil
}

// place takes what was found on a disk into the record, and says whether the
// disk is still to be erased.
func (x *eraser) place(f *foundDisk) (bool, error) {
	r := x.rec.disk(f.ref.Key)
	if r == nil {
		r = &recordDisk{Key: f.ref.Key, Phase: iinst.EraseWaiting}
		x.rec.Disks = append(x.rec.Disks, r)
	}
	r.Size, r.Missing, r.There = f.ref.Size, "", false
	x.live[r.Key] = iinst.EraseAt{Key: r.Key, Name: f.disk.Name, Phase: r.Phase, Bytes: r.Zeros}
	table := ""
	if f.look.First == iinst.FirstTable {
		table = f.look.Table
	}
	erased := r.Phase == iinst.EraseDone
	// what is there now is not what this erase was asked for
	renewed := r.Looked && table != "" && table != r.Table
	if r.Cut {
		renewed = (f.look.First == iinst.FirstTable || f.look.First == iinst.FirstData) && (table == "" || table != r.Table)
	}
	if x.adopted[r.Key] {
		delete(x.adopted, r.Key)
		if erased && !f.look.Blank() || !erased && renewed {
			// the other erase is over, and this one is a new one
			*r = recordDisk{Key: r.Key, Phase: iinst.EraseWaiting}
			return x.place(f)
		}
	}
	switch {
	case erased && (f.look.First == iinst.FirstUnread || f.look.First == iinst.FirstZero && f.look.Unread):
		// (nobody knows what is on it now; it is not written to for that)
		x.spoilt[r.Key] = "it was erased, and cannot be read any more"
		return false, nil
	case erased && !f.look.Blank():
		x.spoilt[r.Key] = "somebody has written to it since it was erased"
		return false, x.refused("/dev/" + f.disk.Name + " was erased, and somebody has written to it since; a new erase begins with an empty record")
	case erased:
		return false, nil
	case !r.Looked:
		r.Looked, r.Table, r.Known, r.Small, r.Places = true, table, f.look.Known, f.look.Small, f.look.Places
		if f.look.First == iinst.FirstUnread {
			r.Table = unreadTable
		}
		return true, nil
	case r.Table == unreadTable && !r.Cut && table != "":
		// nobody saw what was on it when its erase was asked for
		r.Table, r.Known = table, f.look.Known
	case renewed:
		x.spoilt[r.Key] = "somebody has written something new to it since its erase was asked for"
		return false, x.refused("somebody has written something new to /dev/" + f.disk.Name + " since its erase was asked for; a new erase begins with an empty record")
	case r.Cut && table != "":
		// the disk lost what it had taken, and is what it was: it starts again
		r.Cut, r.Zeros, r.Phase = false, 0, iinst.EraseWaiting
		r.Known = r.Known && f.look.Known
	}
	// the kernel may still have partitions that the table on the disk does
	// not have any more, and the record those of an earlier look
	for _, p := range f.look.Small {
		if !slices.Contains(r.Small, p) {
			r.Small = append(r.Small, p)
		}
	}
	if len(r.Small) > iinst.MaxErasePlaces {
		r.Small, r.Known = r.Small[:iinst.MaxErasePlaces], false
	}
	r.Places = append(r.Places, f.look.Places...)
	slices.Sort(r.Places)
	r.Places = thinned(slices.Compact(r.Places), iinst.MaxErasePlaces)
	return true, nil
}

// start saves the record, and starts the erase.
func (x *eraser) start(ctx context.Context, todo []*foundDisk, turn int64) error {
	name := x.e.Machine.Name
	x.rec.Run = newRunID()
	if err := x.keep(ctx); err != nil {
		return fmt.Errorf("nothing was written to the disks by this call: %w", err)
	}
	prev := x.cp.Wipe
	if prev == nil || !prev.Started {
		x.cp.Wipe = &DiskWipe{Started: true}
		if err := x.e.record(ctx, x.cp); err != nil {
			x.cp.Wipe = prev
			return err
		}
	}
	// back is for an erase that did not begin
	back := func(err error) error {
		if x.cp.Wipe == prev {
			return err
		}
		x.cp.Wipe = prev
		return errors.Join(err, x.e.record(ctx, x.cp))
	}
	r := iinst.EraseRequest{Op: iinst.EraseStart, Run: x.rec.Run, Turn: turn, Record: x.saved}
	var paths []string
	for _, f := range todo {
		d := x.rec.disk(f.ref.Key)
		paths = append(paths, "/dev/"+f.disk.Name)
		one := iinst.EraseDisk{Key: d.Key, Name: f.disk.Name, Mark: f.mark, Size: d.Size, Known: d.Known, Phase: iinst.EraseWaiting, Small: d.Small, Places: d.Places}
		switch {
		case d.Phase == iinst.EraseZeros || d.Zeros > 0:
			one.Phase, one.From = iinst.EraseZeros, d.Zeros
		case d.Phase == iinst.EraseReadBack:
			// (its discard is over, and nothing would prove another one)
			one.Phase = iinst.EraseReadBack
		}
		r.Disks = append(r.Disks, one)
	}
	for _, ref := range x.job.Disks {
		if d := x.rec.disk(ref.Key); d != nil && d.Missing != "" {
			x.e.say(StepErase, "Disk %s of %s is not erased: %s.", d.Key, name, d.Missing)
		}
	}
	x.e.say(StepErase, "Erasing %s of %s in the provider's rescue system on %s, and reading back what was erased.", strings.Join(paths, ", "), name, x.cp.Address)
	a, err := x.e.askErase(ctx, x.c, r, eraseStartTime)
	switch {
	case errors.Is(err, ErrConnectionLost):
		return fmt.Errorf("the connection to the provider's rescue system of %s ended while the erase was started; whether it runs the next call sees: %w", name, err)
	case err != nil:
		return fmt.Errorf("whether the erase of %s's disks has begun is not known; the next call sees: %w", name, err)
	case a.Refused != "":
		return back(x.refused(a.Refused))
	}
	if a.Run != x.rec.Run || a.State == iinst.EraseStarting {
		if a.State == iinst.EraseStarting || a.State == iinst.EraseNone {
			return nil
		}
		// somebody else was faster, after this call had asked how the erase
		// stands: what is said of that one, also when it is over by now, is
		// newer than this record
		x.adopt(a, true)
		x.note(a, nil)
		x.rec.Run = a.Run
		return x.keep(ctx)
	}
	if a.State == iinst.EraseCutOff {
		x.note(a, nil)
		return errors.Join(fmt.Errorf("%w: the erase of %s's disks ended right after its start, without a word", ErrFailed, name), x.keep(ctx))
	}
	_, err = x.follow(ctx, a)
	return err
}
