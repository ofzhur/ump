// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// eraser of the tests: a rig, its checkpoint in the rescue system, and the
// record that was saved last.
type eraseRig struct {
	*rig
	cp    Checkpoint
	refs  []disks.DiskRef
	saved []string
}

// newEraseRig is a server in its provider's rescue system, whose two disks
// are to be erased: they are taken from a look, as a program does it.
func newEraseRig(t *testing.T, a installtest.EraseAnswer) *eraseRig {
	t.Helper()
	r := &eraseRig{rig: newRig(t, installtest.Options{Erase: a})}
	for _, d := range r.m.Disks().Disks {
		r.refs = append(r.refs, disks.DiskRef{Key: d.Key, IDs: d.IDs, Table: d.Table, Model: d.Model, Size: d.Size, Use: disks.UseErase})
	}
	r.cp = r.enter()
	return r
}

func (r *eraseRig) job() EraseJob {
	j := EraseJob{Disks: r.refs, Save: func(_ context.Context, record string) error {
		r.saved = append(r.saved, record)
		return nil
	}}
	if len(r.saved) > 0 {
		j.Record = r.saved[len(r.saved)-1]
	}
	return j
}

func (r *eraseRig) erase() (EraseState, error) {
	return Erase(context.Background(), r.e, &r.cp, r.job())
}

func TestErase(t *testing.T) {
	r := newEraseRig(t, installtest.EraseAnswer{Looks: 1})
	s, err := r.erase()
	if err != nil || !s.Unbootable || s.Finished || s.Done != 0 || s.Total != r.refs[0].Size+r.refs[1].Size || len(r.saved) < 1 {
		t.Fatalf("%v %+v", err, s)
	}
	if last := r.last(); !last.MayHaveWritten() || last.Step != StepInRescue || r.count("erase") != 1 {
		t.Errorf("after the start: %+v, %s", last, r.effects())
	}
	// the SSD is discarded; the hard disk knows no discard, and was blank
	if s, err = r.erase(); err != nil || s.Finished || s.Disks[0].Phase != EraseDiscard || s.Disks[1].Phase != EraseZeros || s.Done == 0 || s.Done >= s.Total {
		t.Errorf("on the way: %v %+v", err, s)
	}
	if s, err = r.erase(); err != nil || !s.Finished || !s.Unbootable || s.Done != s.Total || s.Disks[0].Path != "/dev/nvme0n1" || s.Disks[1].Path != "/dev/sda" {
		t.Errorf("at the end: %v %+v", err, s)
	}
	if now := r.m.Disks(); now.Word() != disks.Blank {
		t.Errorf("the disks are not blank but %s", now.Word())
	}
	// and once more: nothing is erased again
	if s, err = r.erase(); err != nil || !s.Finished || r.count("erase") != 1 {
		t.Errorf("again: %v %+v %s", err, s, r.effects())
	}
	lines := r.lines()
	for _, want := range []string{
		"erase: Erasing /dev/nvme0n1, /dev/sda of web-01 in the provider's rescue system on 203.0.113.10, and reading back what was erased.",
		"erase: No system starts from the disks of web-01 any more; they are erased as a whole now.",
		"erase: The disks of web-01 are erased, and read back empty.",
	} {
		if strings.Count(lines, want) != 1 {
			t.Errorf("progress lacks %q:\n%s", want, lines)
		}
	}
	r.check()
	// nothing boots from them
	r.m.Reset()
	time.Sleep(20 * time.Millisecond)
	if got := r.m.System(); got == installtest.SystemRunning {
		t.Errorf("a boot from erased disks: %s", got)
	}
}

// TestEraseCallerDies: the program ends at any call of Save, or right after
// the erase was started, and comes back with the last record that it has.
func TestEraseCallerDies(t *testing.T) {
	for at := 1; at <= 4; at++ {
		t.Run(fmt.Sprint(at), func(t *testing.T) {
			r := newEraseRig(t, installtest.EraseAnswer{Looks: 1})
			n := 0
			for i := 0; i < 20; i++ {
				ctx, cancel := context.WithCancel(context.Background())
				job := r.job()
				save := job.Save
				job.Save = func(ctx context.Context, record string) error {
					err := save(ctx, record)
					if n++; n == at {
						cancel()
					}
					return err
				}
				// (it read its checkpoint again as well)
				cp := r.last()
				s, err := Erase(ctx, r.e, &cp, job)
				cancel()
				if n != at && err != nil {
					t.Fatal(err)
				}
				if s.Finished {
					break
				}
			}
			if s, err := r.erase(); err != nil || !s.Finished || r.count("erase") != 1 {
				t.Errorf("%v %+v, %s", err, s, r.effects())
			}
			r.check()
		})
	}
}

// TestEraseConnectionAndRestart: the network fails while it runs, and then the
// rescue system starts again.
func TestEraseConnectionAndRestart(t *testing.T) {
	r := newEraseRig(t, installtest.EraseAnswer{Looks: -1})
	for range 3 {
		if s, err := r.erase(); err != nil || !s.Unbootable {
			t.Fatalf("%v %+v", err, s)
		}
	}
	r.m.Cut(200 * time.Millisecond)
	if s, err := r.erase(); err == nil || s.Finished {
		t.Errorf("without a network: %v %+v", err, s)
	}
	if err := StopErase(context.Background(), r.e, &r.cp); err == nil || !strings.Contains(err.Error(), "one may still run there") {
		t.Errorf("StopErase without a network: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	s, err := r.erase()
	if err != nil || r.count("erase") != 1 {
		t.Fatalf("%v %+v", err, s)
	}
	at := s.Disks[1].Done
	// a new rescue system knows nothing of it
	r.cp = r.enter()
	r.m.Configure(func(o *installtest.Options) { o.Erase.Looks = 1 })
	s, err = r.erase()
	if err != nil || r.count("erase") != 2 || !s.Unbootable || s.Disks[1].Phase != EraseZeros || s.Disks[1].Done != at {
		t.Errorf("it does not go on at %d: %v %+v", at, err, s)
	}
	for i := 0; i < 3 && err == nil && !s.Finished; i++ {
		s, err = r.erase()
	}
	if err != nil || !s.Finished || r.count("erase") != 2 {
		t.Errorf("%v %+v", err, s)
	}
	r.check()
}

func TestEraseAndStop(t *testing.T) {
	ctx := context.Background()
	r := newEraseRig(t, installtest.EraseAnswer{Looks: -1, Stuck: true})
	if _, err := r.erase(); err != nil {
		t.Fatal(err)
	}
	if err := StopErase(ctx, r.e, &r.cp); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "ask again") {
		t.Errorf("a disk that hangs: %v", err)
	}
	r.m.Configure(func(o *installtest.Options) { o.Erase.Stuck = false })
	if err := StopErase(ctx, r.e, &r.cp); err != nil {
		t.Fatal(err)
	}
	r.m.Configure(func(o *installtest.Options) { o.Erase.Looks = 0 })
	s, err := r.erase()
	if err != nil || r.count("erase") != 2 || s.Finished {
		t.Errorf("after the stop: %v %+v", err, s)
	}
	if s, err = r.erase(); err != nil || !s.Finished {
		t.Errorf("%v %+v", err, s)
	}
	r.check()
}

// TestEraseOneFails: the error names the disk once, with the state; the next
// call tries again.
func TestEraseOneFails(t *testing.T) {
	r := newEraseRig(t, installtest.EraseAnswer{Fail: map[string]string{"sda": "it cannot be written: Input/output error"}})
	if _, err := r.erase(); err != nil {
		t.Fatal(err)
	}
	s, err := r.erase()
	if !errors.Is(err, ErrFailed) || err.Error() != "failed on the server: not all disks of web-01 could be erased: /dev/sda: it cannot be written: Input/output error; the others are erased" ||
		s.Finished || s.Disks[0].Phase != EraseDone || s.Disks[1].Phase != EraseFailed || s.Disks[1].Reason != "it cannot be written: Input/output error" {
		t.Errorf("%v %+v", err, s)
	}
	r.m.Configure(func(o *installtest.Options) { o.Erase.Fail = nil })
	if s, err = r.erase(); err != nil || r.count("erase") != 2 || s.Disks[0].Phase != EraseDone {
		t.Errorf("%v %+v", err, s)
	}
	if s, err = r.erase(); err != nil || !s.Finished {
		t.Errorf("%v %+v", err, s)
	}
	r.check(err)
}

func TestEraseRefusals(t *testing.T) {
	ctx := context.Background()
	r := newEraseRig(t, installtest.EraseAnswer{Refuse: "/dev/sda2 is used as swap and cannot be taken out of use"})
	before := r.m.Disks().Hash()
	s, err := r.erase()
	if !errors.Is(err, ErrRefused) || err.Error() != "refused on the server: the erase of web-01's disks: /dev/sda2 is used as swap and cannot be taken out of use; nothing was written to them" || s.Unbootable {
		t.Errorf("%v %+v", err, s)
	}
	if r.cp.Wipe != nil || r.last().Wipe != nil || r.cp.MayHaveWritten() {
		t.Errorf("the checkpoint after it: %+v", r.cp)
	}
	ok := func(context.Context, string) error { return nil }
	ref := r.refs[0]
	small, twice := ref, ref
	small.Size, twice.Key = 1<<20, "other"
	readOnly := func(s *disks.Survey) { s.Disks[1].ReadOnly = true }
	for name, c := range map[string]struct {
		job    EraseJob
		change func(s *disks.Survey)
		why    string
	}{
		"no Save":              {EraseJob{Disks: r.refs}, nil, "needs Save"},
		"no disk":              {EraseJob{Save: ok}, nil, "0 disks to erase"},
		"65 disks":             {EraseJob{Save: ok, Disks: make([]disks.DiskRef, 65)}, nil, "65 disks to erase"},
		"no key":               {EraseJob{Save: ok, Disks: []disks.DiskRef{{Size: 1 << 40}}}, nil, "no key of its own"},
		"a key with a quote":   {EraseJob{Save: ok, Disks: []disks.DiskRef{{Key: "a'b", Size: 1 << 40}}}, nil, "no key of its own"},
		"one key twice":        {EraseJob{Save: ok, Disks: []disks.DiskRef{ref, ref}}, nil, "no key of its own"},
		"no size":              {EraseJob{Save: ok, Disks: []disks.DiskRef{small}}, nil, "which is no disk"},
		"one disk twice":       {EraseJob{Save: ok, Disks: []disks.DiskRef{ref, twice}}, nil, "two of the disks to erase are /dev/nvme0n1"},
		"a record of nobody's": {EraseJob{Save: ok, Disks: r.refs, Record: "nonsense"}, nil, "does not read"},
		"a later record":       {EraseJob{Save: ok, Disks: r.refs, Record: `{"format":2}`}, nil, "format 2, which this version does not know"},
		"a record with quotes": {EraseJob{Save: ok, Disks: r.refs, Record: `{"format":1,"disks":[{"key":"a'b","size":1}]}`}, nil, "a disk that does not read"},
		"a read-only disk":     {EraseJob{Save: ok, Disks: r.refs}, readOnly, "/dev/sda is read-only"},
	} {
		if c.change != nil {
			s := r.m.Disks()
			c.change(s)
			if err := r.m.SetDisks(s); err != nil {
				t.Fatal(err)
			}
			before = r.m.Disks().Hash()
		}
		if _, err := Erase(ctx, r.e, &r.cp, c.job); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if r.count("erase") != 0 || r.m.Disks().Hash() != before {
		t.Errorf("something was written: %s", r.effects())
	}
	// not in the rescue system any more
	if err := LeaveRescue(ctx, r.e, &r.cp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.erase(); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("after the rescue system: %v", err)
	}
	if err := StopErase(ctx, r.e, &r.cp); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("StopErase after the rescue system: %v", err)
	}
	r.check(err)
}

// TestEraseRecordFits: 64 disks with all the partitions and places that a
// look gives of one fit into the record; what is left out makes a disk one
// that is overwritten.
func TestEraseRecordFits(t *testing.T) {
	r := &eraseRecord{Format: 1, Run: newRunID()}
	for i := range maxCheckedDisks {
		d := &recordDisk{Key: fmt.Sprintf("d%010x", i), Size: 20e12, Phase: iinst.EraseWaiting, Looked: true, Known: true}
		for n := range iinst.MaxErasePlaces {
			d.Small = append(d.Small, [2]int64{int64(39e9) + int64(n), 524288})
			d.Places = append(d.Places, int64(48e8)+int64(n))
		}
		r.Disks = append(r.Disks, d)
	}
	text, err := r.text()
	if err != nil || len(text) > MaxEraseRecord {
		t.Fatalf("%v, %d bytes", err, len(text))
	}
	back, err := readEraseRecord(text)
	if err != nil || len(back.Disks) != maxCheckedDisks || back.Disks[0].Known || len(back.Disks[0].Places) == 0 {
		t.Errorf("%v %+v", err, back)
	}
	// twelve disks with a Talos keep all of it
	r.Disks = r.Disks[:12]
	for _, d := range r.Disks {
		d.Known, d.Small, d.Places = true, d.Small[:min(4, len(d.Small))], nil
		for n := range iinst.MaxErasePlaces {
			d.Places = append(d.Places, int64(48e8)+int64(n))
		}
	}
	if text, err = r.text(); err != nil || len(text) > MaxEraseRecord || slices.ContainsFunc(r.Disks, func(d *recordDisk) bool { return !d.Known || len(d.Places) != iinst.MaxErasePlaces }) {
		t.Errorf("%v, %d bytes", err, len(text))
	}
}
