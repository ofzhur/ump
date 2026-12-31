// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"fmt"
	"io"
	"slices"
	"strings"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
)

// EraseAnswer is how the provider's rescue system plays an erase
// (Options.Erase). It erases the disks that SetDisks describes and the
// program names: when it starts, their partitions are gone and nothing boots
// from them, and once it is over a look finds them blank. It is held in the
// rescue system's memory: a reset forgets it, and half-erased disks stay
// behind.
type EraseAnswer struct {
	// Looks is how many calls of pkg/install's Erase after the one that
	// starts it find it running: with 0 the second call finds it over. Below
	// zero it never ends by itself.
	Looks int
	// Refuse is why the script refuses to start it; nothing is written then.
	Refuse string
	// Fail are the disks that cannot be erased, by the kernel's name (sda),
	// each with the reason.
	Fail map[string]string
	// Stuck: a disk does not come to the end of a write, so that StopErase
	// fails and the erase counts as one that runs.
	Stuck bool
}

// eraseRun is an erase in the rescue system's memory.
type eraseRun struct {
	id, record string
	disks      []iinst.EraseDisk
	at         []iinst.EraseAt
	looks      int
	ended      string
	stopped    bool
}

// erasedKey names a disk in what is remembered of erases: by what it is and
// not by the name the kernel gives it.
func erasedKey(d *disks.Disk) string { return fmt.Sprint(d.IDs, d.Size) }

func (m *Machine) diskLocked(name string) *disks.Disk {
	for i := range m.survey.Disks {
		if d := &m.survey.Disks[i]; d.Name == name {
			return d
		}
	}
	return nil
}

// erase answers the script of an erase.
func (m *Machine) erase(c *Command, script string) result {
	r, ok := iinst.ReadEraseRequest(script)
	if !ok {
		fmt.Fprintln(c.Stderr, "sh: 1: Syntax error")
		return result{status: 2}
	}
	m.mu.Lock()
	defer m.unlock()
	a := iinst.EraseAnswer{}
	switch r.Op {
	case iinst.EraseLook:
		a.Found = map[string]iinst.EraseFound{}
		for _, d := range r.Disks {
			a.Found[d.Key] = m.eraseLookLocked(d)
		}
	case iinst.EraseStart:
		if m.erases != nil && (m.erases.ended == "" || r.Turn != m.eraseTurn && !m.erases.stopped) {
			a = m.eraseStateLocked()
			break
		}
		if a.Refused = m.eraseStartLocked(r); a.Refused == "" {
			a = m.eraseStateLocked()
		}
	case iinst.EraseStatus:
		m.eraseGoesOnLocked()
		a = m.eraseStateLocked()
	case iinst.EraseStop:
		if m.erases != nil && m.erases.ended == "" && !m.opts.Erase.Stuck {
			m.erases.ended, m.erases.stopped = iinst.EraseCutOff, true
		}
		a.Free = m.erases == nil || m.erases.ended != ""
		m.eraseTurn++
	}
	io.WriteString(c.Stdout, a.String())
	if a.Refused != "" {
		return result{status: 2}
	}
	return result{}
}

// eraseLookLocked is what a look finds on a disk: its partitions, or nothing
// once they are erased.
func (m *Machine) eraseLookLocked(want iinst.EraseDisk) iinst.EraseFound {
	d := m.diskLocked(want.Name)
	if d == nil {
		return iinst.EraseFound{First: iinst.FirstUnread}
	}
	f := iinst.EraseFound{First: iinst.FirstZero, Table: d.Table}
	for _, t := range m.survey.Things {
		if !slices.Contains(t.On, d.Key) {
			continue
		}
		switch {
		case d.Table == "" && m.erased[erasedKey(d)]:
		case t.Kind == disks.KindPartition:
			f.First, f.Known = iinst.FirstTable, true
			if t.Size <= iinst.EraseSmall {
				f.Small = append(f.Small, [2]int64{t.Start / 512, t.Size / 512})
			} else {
				f.Places = append(f.Places, t.Start/4096)
			}
		case t.Holds != "":
			f.First, f.Known, f.Places = iinst.FirstData, true, []int64{512}
		}
	}
	if d.Table != "" {
		f.First = iinst.FirstTable
	}
	f.Known = f.Known && len(f.Places) > 0
	return f
}

// eraseStartLocked starts an erase, or says why not.
func (m *Machine) eraseStartLocked(r iinst.EraseRequest) (refused string) {
	switch {
	case m.opts.Erase.Refuse != "":
		return m.opts.Erase.Refuse
	case r.Turn != m.eraseTurn:
		return "it was stopped by somebody else at this moment"
	}
	run := &eraseRun{id: r.Run, record: r.Record, disks: r.Disks, looks: m.opts.Erase.Looks}
	gone, boots := map[string]bool{}, false
	for _, want := range r.Disks {
		d := m.diskLocked(want.Name)
		if d == nil || d.Size != want.Size || !m.eraseMarkLocked(d, want.Mark) {
			return want.Name + " is not the disk that was found under this name"
		}
		for _, t := range m.survey.Things {
			boots = boots || slices.Contains(t.On, d.Key) && (t.Role == disks.RoleBoot || t.Role == disks.RoleSystem)
		}
		at := iinst.EraseAt{Key: want.Key, Name: want.Name, Phase: iinst.EraseUnbootable, Bytes: want.From, Cut: true}
		if want.Phase == iinst.EraseZeros {
			at.Phase = iinst.EraseZeros
		}
		run.at, gone[d.Key] = append(run.at, at), true
	}
	m.sideLocked("erase")
	if r.Record == "" {
		m.problems = append(m.problems, "erase without a record of where the partitions were")
	}
	if boots {
		m.disks = "wiped"
	}
	// what was on them is there still, and nobody finds its beginning
	s := copied(m.survey)
	clearDisks(s, gone)
	for i, d := range s.Disks {
		if gone[d.Key] {
			m.erased[erasedKey(&s.Disks[i])] = true
			s.Things = append(s.Things, disks.Thing{Key: "erased-" + d.Name, On: []string{d.Key}, Kind: disks.KindWholeDisk, Name: d.Name, Holds: disks.HoldsBytes, Size: d.Size, Used: -1, Written: -1, Role: disks.RoleClosed})
		}
	}
	if err := m.changeLocked(s); err != nil {
		m.problems = append(m.problems, err.Error())
	}
	m.erases = run
	m.eraseTurn++
	return ""
}

// eraseMarkLocked says whether a disk is known by a mark.
func (m *Machine) eraseMarkLocked(d *disks.Disk, mark string) bool {
	if table, ok := strings.CutPrefix(mark, "table:"); ok {
		return table == d.Table
	}
	if mark == "-" {
		return m.eraseLookLocked(iinst.EraseDisk{Name: d.Name}).First == iinst.FirstZero
	}
	var ids []string
	for _, i := range d.IDs {
		if i.Kind != disks.IDTable && i.Kind != disks.IDNamespace {
			ids = append(ids, i.Value)
		}
	}
	return mark == iinst.EraseMark(ids)
}

// eraseGoesOnLocked takes the erase a step further.
func (m *Machine) eraseGoesOnLocked() {
	run := m.erases
	if run == nil || run.ended != "" {
		return
	}
	over := run.looks == 0
	if run.looks > 0 {
		run.looks--
	}
	run.ended = ""
	if over {
		run.ended = iinst.EraseEnded
	}
	blank := map[string]bool{}
	for i, want := range run.disks {
		at := &run.at[i]
		why, fails := m.opts.Erase.Fail[want.Name]
		d := m.diskLocked(want.Name)
		switch {
		case fails || d == nil:
			at.Phase, at.Reason = iinst.EraseFailed, or(why, "the disk is not there any more")
			if over {
				run.ended = iinst.EraseEndedFailed
			}
		case over:
			at.Phase, at.Bytes = iinst.EraseDone, want.Size
			blank[d.Key] = true
		case want.Known && want.Phase != iinst.EraseZeros && d.Kind != disks.DiskHDD:
			at.Phase, at.Bytes = iinst.EraseDiscard, at.Bytes+(want.Size-at.Bytes)/2
		default:
			at.Phase, at.Bytes = iinst.EraseZeros, at.Bytes+(want.Size-at.Bytes)/2
		}
	}
	if len(blank) == 0 {
		return
	}
	s := copied(m.survey)
	clearDisks(s, blank)
	if err := m.changeLocked(s); err != nil {
		m.problems = append(m.problems, err.Error())
	}
}

func (m *Machine) eraseStateLocked() iinst.EraseAnswer {
	a := iinst.EraseAnswer{State: iinst.EraseNone, Turn: m.eraseTurn}
	if run := m.erases; run != nil {
		a.State, a.Run, a.Record, a.Disks = or(run.ended, iinst.EraseRunning), run.id, run.record, slices.Clone(run.at)
	}
	return a
}
