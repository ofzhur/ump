// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// DecisionFormat is the form of a Decision that this package writes and
// reads.
const DecisionFormat = 1

// MaxDecision is the most bytes of a decision as JSON.
const MaxDecision = 64 << 10

// The ways of a decision (Decision.Way, Wish.Way).
const (
	// WayErase: every disk is erased for the new system, but those that
	// are never chosen by themselves: volumes of the provider, USB disks
	// and read-only ones.
	WayErase = "erase"
	// WayDisks: each disk has a use of its own.
	WayDisks = "disks"
)

// What a decision allows to be lost (Decision.Allow).
const (
	// AllowListed: what the decision lists, and nothing else.
	AllowListed = "listed"
	// AllowBlank, AllowOldSystem and AllowAnything are for a server that
	// nobody could look at: it has to be blank, or blank or with nothing
	// but an old system, or may hold whatever it does.
	AllowBlank     = "ifBlank"
	AllowOldSystem = "ifOldSystem"
	AllowAnything  = "anything"
)

// The uses of a disk (DiskWish.Use, DiskRef.Use).
const (
	// UseSystem: the new system is put on it. The disk is erased for
	// that, but not with the way keep, where only what the decision gives
	// up is formatted, and some disks get nothing but a boot loader
	// (PlanDisk.Text says which).
	UseSystem = "system"
	// UseErase: erased, and not used.
	UseErase = "erase"
	// UseLeave: nothing is written to it. A decision lists no such disk.
	UseLeave = "leave"
)

// Decision says what may be lost on a server's disks and what must stay.
// Decide and Blind make one; Check compares it with another look at the
// server. It does not depend on the system that is to be installed, and
// it belongs to one machine.
type Decision struct {
	// Format is 1.
	Format int `json:"format"`
	// Way is keep, disks or erase.
	Way string `json:"way"`
	// Allow is listed; for a decision without a look ifBlank, ifOldSystem
	// or anything, and then the lists are empty.
	Allow string `json:"allow"`
	// Machine is the machine that was looked at.
	Machine Machine `json:"machine"`
	// Write are the disks that may be written to.
	Write []DiskRef `json:"write"`
	// Gone is what may be lost, Stays what must be there as before.
	Gone  []Item `json:"gone"`
	Stays []Item `json:"stays"`
	// Keep is the old root and what becomes of the rest, for the way keep.
	Keep *Keep `json:"keep,omitempty"`
}

// DiskRef is a disk that may be written to, with all it is known by.
type DiskRef struct {
	// Key is the disk's key in the survey of the decision (Disk.Key):
	// Item.Disks name it. A later look may have another one.
	Key   string     `json:"key"`
	IDs   []Identity `json:"ids"`
	Table string     `json:"table,omitempty"`
	Model string     `json:"model,omitempty"`
	Size  int64      `json:"size"`
	// Use is system or erase.
	Use string `json:"use"`
}

// Item is a thing of the survey in a decision. Empty partitions and swap
// partitions are in no list: there is nothing in them to lose.
type Item struct {
	// Kind is Thing.Kind; empty for the one item that stands for more
	// than a survey lists (Count).
	Kind string `json:"kind,omitempty"`
	// Role is Thing.Role. System says that it belongs to a system, or
	// carries a part of one.
	Role   string `json:"role,omitempty"`
	System bool   `json:"system,omitempty"`
	// Name is data/pg, or sda1 with its disk. The kernel's names are
	// those of the look that the decision was made from.
	Name string `json:"name,omitempty"`
	// Contents and Place are Thing.Contents and Thing.Place.
	Contents []Identity `json:"contents,omitempty"`
	Place    []Identity `json:"place,omitempty"`
	// At is, with the way keep, the place where the old system mounts
	// something that goes.
	At string `json:"at,omitempty"`
	// Disks are the keys of the disks that it lies on; none when nobody
	// can tell them. Such a thing is always listed as gone.
	Disks []string `json:"disks,omitempty"`
	// Under are, of what stays, the containers, arrays, volumes and caches
	// that it lies in, by their contents or else by their place: while they
	// are closed nobody can see it.
	Under []Identity `json:"under,omitempty"`
	// Text says in words what it is.
	Text string `json:"text"`
	// Holds is Thing.Holds. Closed says that nothing could look into it:
	// it is locked or not active, or a program for it was missing. What
	// it holds goes with it, whatever that is.
	Holds  string `json:"holds,omitempty"`
	Closed bool   `json:"closed,omitempty"`
	Size   int64  `json:"size"`
	// Used is -1 when it was not known.
	Used int64 `json:"used"`
	// Mounted says that it was in use: mounted in the system that was
	// running, or, in a look from a rescue system, part of a system or
	// mounted by its fstab.
	Mounted bool `json:"mounted,omitempty"`
	// Folders are the known data folders that were found on a system's
	// root.
	Folders []string `json:"folders,omitempty"`
	// Count is the number of things that this item stands for, when there
	// were too many to list.
	Count int `json:"count,omitempty"`
}

// Wish is what a form or a flag asks for. Everything else of a decision
// comes from the survey.
type Wish struct {
	Way   string `json:"way"`
	Allow string `json:"allow,omitempty"`
	// Disks are for the way disks: each disk of the survey once.
	Disks []DiskWish `json:"disks,omitempty"`
	// Volumes are for the way erase: the keys of the provider's volumes
	// that are to be erased as well.
	Volumes []string `json:"volumes,omitempty"`
	// Keep is for the way keep; nil for the one old system that is there,
	// with nothing more formatted.
	Keep *KeepWish `json:"keep,omitempty"`
}

// DiskWish is the use of one disk: system, erase or leave.
type DiskWish struct {
	Key string `json:"key"`
	Use string `json:"use"`
}

// Plan says in words what a decision does, for people.
type Plan struct {
	Disks []PlanDisk `json:"disks"`
	Gone  []Item     `json:"gone"`
	Stays []Item     `json:"stays"`
	// Problems are why the decision cannot be made.
	Problems []Problem `json:"problems"`
	// Warnings are what a person should know before.
	Warnings []Note `json:"warnings"`
}

// PlanDisk is a disk of the survey and what happens to it.
type PlanDisk struct {
	Key  string `json:"key"`
	Use  string `json:"use"`
	Text string `json:"text"`
}

// Problem is a reason why a wish cannot be fulfilled: the field of the
// wish that it is about (disks[2].use), and the key of the disk.
type Problem struct {
	Field string `json:"field,omitempty"`
	Key   string `json:"key,omitempty"`
	Text  string `json:"text"`
}

// The codes of warnings that are no notes of a survey.
const (
	// WarnOldSystem: a system stays on a disk that is left alone.
	WarnOldSystem = "old-system"
	// WarnNameOnly: of something that goes, only the name is known.
	WarnNameOnly = "name-only"
	// WarnKey: an encrypted volume loses its key file.
	WarnKey = "key"
	// WarnDisk: of something that is listed as gone nobody can tell on
	// which disk it lies, and some disks stay, or with the way keep most of
	// what is on them.
	WarnDisk = "disk"
)

// Decide makes a decision of a wish and what the survey shows. It returns
// the decision and the plan; where the wish cannot be fulfilled, no
// decision, and a plan with the problems.
func (s *Survey) Decide(w Wish) (*Decision, *Plan) { return s.DecideFor(w, Needs{}) }

// maker makes one decision.
type maker struct {
	s     *Survey
	w     Wish
	x     *lookup
	plan  *Plan
	d     *Decision
	use   map[string]string // by the key of a disk
	field map[string]string // of the wish, by the key of a disk
	// target is the system that is to be installed, as far as it is known.
	target Needs
}

func (m *maker) problem(field, key, format string, args ...any) {
	text := cut(fmt.Sprintf(format, args...), maxSentence)
	if len(m.plan.Problems) < maxNotes {
		m.plan.Problems = append(m.plan.Problems, Problem{field, key, text})
	}
}

func (m *maker) warn(code, key, format string, args ...any) {
	if len(m.plan.Warnings) < maxNotes {
		m.plan.Warnings = append(m.plan.Warnings, Note{Code: code, Key: key, Text: cut(fmt.Sprintf(format, args...), maxSentence)})
	}
}

func (m *maker) make() {
	s := m.s
	if s.Word() == NotLooked {
		m.problem("", "", "%s", s.Sentence())
		return
	}
	if m.w.Allow != "" && m.w.Allow != AllowListed {
		m.problem("allow", "", "the server was looked at: what may be lost is what that look lists")
		return
	}
	m.x = s.lookup()
	if m.w.Way == WayKeep {
		m.keep()
		return
	}
	if m.w.Keep != nil {
		m.problem("keep", "", "an old root and volumes to format belong to the way keep")
		return
	}
	switch m.w.Way {
	case WayErase:
		m.eraseAll()
	case WayDisks:
		m.eachDisk()
	default:
		m.problem("way", "", "%q is no way: keep, disks, or erase", cut(m.w.Way, maxQuoted))
	}
	if len(m.plan.Problems) > 0 {
		return
	}
	if len(s.Disks) == 0 && s.TooMany > 0 {
		m.problem("", "", "%s: ump installs on a server with at most %d", s.Sentence(), maxDisks)
		return
	}
	m.sayDisks()
	if !slices.ContainsFunc(s.Disks, func(d Disk) bool { return m.use[d.Key] == UseSystem }) {
		if m.w.Way == WayErase {
			m.problem("", "", "there is no disk that the new system could go on")
		} else {
			m.problem("disks", "", "choose at least one disk for the new system")
		}
	}
	if m.w.Way == WayDisks && m.target.noKeep() == talos {
		m.oneDisk()
	}
	m.refuseDisks()
	if s.TooMany > 0 && m.w.Way == WayDisks {
		m.problem("way", "", "%s. Erase everything, or leave the server alone", s.Sentence())
	}
	if len(m.plan.Problems) > 0 {
		return
	}

	d := &Decision{Format: DecisionFormat, Way: m.w.Way, Allow: AllowListed, Machine: s.Machine, Write: []DiskRef{}, Gone: []Item{}, Stays: []Item{}}
	for i := range s.Disks {
		if k := &s.Disks[i]; m.goes(k.Key) {
			d.Write = append(d.Write, DiskRef{Key: k.Key, IDs: slices.Clone(k.IDs), Table: k.Table, Model: k.Model, Size: k.Size, Use: m.use[k.Key]})
		}
	}
	m.d = d
	if s.TooMany > 0 {
		m.tooMany(s.TooMany, s.Sentence())
	} else {
		m.groups()
		m.needs()
		m.items()
		if text, err := json.Marshal(d); err == nil && len(text) > MaxDecision {
			text := fmt.Sprintf("%d partitions, volumes and arrays: too many to list", len(s.Things))
			if m.w.Way == WayDisks {
				m.problem("way", "", "%s. Erase everything, or leave the server alone", text)
			}
			m.tooMany(len(s.Things), text)
		}
	}
	m.plan.Gone, m.plan.Stays = d.Gone, d.Stays
	if len(m.plan.Problems) > 0 {
		return
	}
	c := d.compare(s, nil)
	c.findDisks()
	for _, x := range c.out {
		m.problem(m.field[x.Key], x.Key, "%s", x.Text)
	}
	m.warnings()
}

// tooMany puts one item with their number in the place of all things.
func (m *maker) tooMany(n int, text string) {
	m.d.Gone = []Item{{Text: cut(text+". All of them would be lost", maxSentence), Used: -1, Count: n}}
	m.d.Stays = []Item{}
}

// goes says whether a disk is erased.
func (m *maker) goes(disk string) bool {
	u := m.use[disk]
	return u == UseSystem || u == UseErase
}

// lost says whether a thing goes with the disks that are erased, or may:
// where nobody can tell on which disk it lies, nobody can promise that it
// stays.
func (m *maker) lost(t *Thing) bool {
	return m.x.astray(t) || slices.ContainsFunc(m.x.disks(t.Key), m.goes)
}

func (m *maker) eraseAll() {
	if len(m.w.Disks) > 0 {
		m.problem("disks", "", "uses of single disks belong to the way disks")
	}
	for i := range m.s.Disks {
		d := &m.s.Disks[i]
		if m.use[d.Key] = UseSystem; d.hidden() {
			m.use[d.Key] = UseLeave
		}
	}
	for i, k := range m.w.Volumes {
		field := "volumes[" + strconv.Itoa(i) + "]"
		switch d := m.x.disk[k]; {
		case d == nil:
			m.problem(field, "", "no disk of the server has the key %q", cut(clean(k, maxQuoted), maxQuoted))
		case d.Kind != DiskVolume || d.ReadOnly:
			m.problem(field, k, "%s is no volume of the provider that can be erased", d.called())
		case m.use[k] == UseSystem:
			m.problem(field, k, "%s is named twice", d.called())
		default:
			m.use[k], m.field[k] = UseSystem, field
		}
	}
}

func (m *maker) eachDisk() {
	if len(m.w.Volumes) > 0 {
		m.problem("volumes", "", "volumes belong to the way erase: give each disk its use")
	}
	for i, w := range m.w.Disks {
		field := "disks[" + strconv.Itoa(i) + "]"
		d := m.x.disk[w.Key]
		switch {
		case d == nil:
			m.problem(field+".key", "", "no disk of the server has the key %q", cut(clean(w.Key, maxQuoted), maxQuoted))
		case m.use[w.Key] != "":
			m.problem(field+".key", w.Key, "%s is named twice", d.called())
		case w.Use != UseSystem && w.Use != UseErase && w.Use != UseLeave:
			m.problem(field+".use", w.Key, "%s: %q is no use of a disk: system, erase or leave", d.called(), cut(clean(w.Use, maxQuoted), maxQuoted))
		default:
			m.use[w.Key], m.field[w.Key] = w.Use, field+".use"
		}
	}
	if len(m.plan.Problems) > 0 {
		return
	}
	for i := range m.s.Disks {
		if d := &m.s.Disks[i]; m.use[d.Key] == "" {
			m.problem("disks", d.Key, "say what happens to %s: system, erase or leave", d.called())
		}
	}
}

// MirrorRoom is by how many bytes two disks may differ that become a
// mirror: disks of one size have not always the same number of sectors.
const MirrorRoom = 64 << 20

// talosRoom is the smallest disk that Talos takes, in bytes.
const talosRoom = 10_000_000_000

// MirrorPairs are the disks of the server that can become a mirror for
// Talos, two and two by their keys, in the order of Disks: of one size, with
// room for Talos, each with a serial number or a WWID, and none that ump does
// not write to or never chooses by itself. What they hold does not count.
func (s *Survey) MirrorPairs() [][2]string {
	var fit []*Disk
	for i := range s.Disks {
		if d := &s.Disks[i]; !d.hidden() && d.refused() == "" && d.Size >= talosRoom && known(d.IDs) {
			fit = append(fit, d)
		}
	}
	var pairs [][2]string
	for i, a := range fit {
		for _, b := range fit[i+1:] {
			if oneSize(a, b) {
				pairs = append(pairs, [2]string{a.Key, b.Key})
			}
		}
	}
	return pairs
}

func oneSize(a, b *Disk) bool { return max(a.Size, b.Size)-min(a.Size, b.Size) <= MirrorRoom }

// systemDisks are the disks that are chosen for the new system.
func (m *maker) systemDisks() []*Disk {
	var on []*Disk
	for i := range m.s.Disks {
		if d := &m.s.Disks[i]; m.use[d.Key] == UseSystem {
			on = append(on, d)
		}
	}
	return on
}

// oneDisk refuses a second disk for a system that is the image of one whole
// disk, and a third for one that may be a mirror. Of the way erase the
// installation takes one, and erases the others.
func (m *maker) oneDisk() {
	on := m.systemDisks()
	if len(on) < 2 {
		return
	}
	var keys []string
	for _, d := range on {
		keys = append(keys, d.Key)
	}
	switch {
	case !m.target.Mirror:
		what := "both"
		if len(on) > 2 {
			what = "all"
		}
		m.problem(m.field[keys[1]], keys[1], "Talos takes one disk: %s are %s chosen for it", list(m.x.diskNames(keys)), what)
	case len(on) > 2:
		m.problem(m.field[keys[2]], keys[2], "Talos takes one disk, or two as a mirror: %s are all chosen for it", list(m.x.diskNames(keys)))
	default:
		if a, b := on[0], on[1]; !oneSize(a, b) {
			m.problem(m.field[b.Key], b.Key, "%s has %d bytes and %s has %d: a mirror takes two disks of one size (they may differ by %d MiB)", a.called(), a.Size, b.called(), b.Size, MirrorRoom>>20)
		}
		for _, d := range on {
			if d.Size < talosRoom {
				m.problem(m.field[keys[1]], keys[1], "%s has %d GB, and Talos needs %d", d.called(), d.Size/1_000_000_000, talosRoom/1_000_000_000)
			}
			if !known(d.IDs) {
				m.problem(m.field[keys[1]], keys[1], "%s has no serial number, and a mirror needs one to know its disks again", d.called())
			}
		}
	}
}

// sayDisks says of each disk what happens to it.
func (m *maker) sayDisks() {
	mirror := map[string]string{} // the other disk's name, by the key of one
	if m.target.Mirror && m.w.Way == WayDisks && m.target.noKeep() == talos {
		if on := m.systemDisks(); len(on) == 2 {
			mirror[on[0].Key], mirror[on[1].Key] = bare(on[1].Name), bare(on[0].Name)
		}
	}
	for i := range m.s.Disks {
		d := &m.s.Disks[i]
		holds := m.x.holdings(m.s, d)
		text := ""
		switch u := m.use[d.Key]; {
		case mirror[d.Key] != "":
			text = "erased for the new system, a mirror with " + mirror[d.Key] + ": " + holds
		case u == UseSystem:
			text = "erased for the new system: " + holds
		case u == UseErase:
			text = "erased, not used: " + holds
		case m.w.Way == WayErase && d.Kind == DiskVolume && !d.ReadOnly:
			text = "a volume of the provider: it stays, unless you choose it. " + upperFirst(holds)
		case m.w.Way == WayErase && d.Kind == DiskUSB:
			text = "a USB disk: it stays. " + upperFirst(holds)
		case m.w.Way == WayErase:
			text = "read-only: it stays. " + upperFirst(holds)
		default:
			text = "stays as it is: " + holds
		}
		m.plan.Disks = append(m.plan.Disks, PlanDisk{Key: d.Key, Use: m.use[d.Key], Text: cut(text, maxSentence)})
	}
}

// refuseDisks refuses the disks that nothing may be written to.
func (m *maker) refuseDisks() {
	told := map[string]bool{}
	for i := range m.s.Disks {
		d := &m.s.Disks[i]
		if !m.goes(d.Key) || told[d.Name] {
			continue
		}
		for _, n := range d.SeenAs {
			told[n] = true
		}
		if why := d.refused(); why != "" {
			m.problem(m.field[d.Key], d.Key, "%s", why)
		}
	}
}

// groups refuses to erase a part of what only works as a whole.
func (m *maker) groups() {
	told := map[string]bool{}
	split := func(keys []string, name string) {
		var gone, stays []string
		for _, k := range keys {
			if m.goes(k) {
				gone = append(gone, k)
			} else {
				stays = append(stays, k)
			}
		}
		at := list(m.x.diskNames(keys))
		if len(gone) == 0 || len(stays) == 0 || told[name+at] {
			return
		}
		told[name+at] = true
		what := "both"
		if len(keys) > 2 {
			what = "all of them"
		}
		field := m.field[stays[0]]
		if field == "" {
			field = "volumes"
		}
		m.problem(field, stays[0], "%s lies on %s: choose the same for %s", name, at, what)
	}
	covered := map[string]bool{}
	for i := range m.s.Groups {
		g := &m.s.Groups[i]
		split(g.Disks, quote(g.Name))
		for _, k := range g.Members {
			covered[k] = true
		}
	}
	for i := range m.s.Things {
		if t := &m.s.Things[i]; !covered[t.Key] {
			split(m.x.disks(t.Key), m.x.name(t))
		}
	}
}

// needs refuses what would leave a kept thing without something it needs,
// and adds to what goes the encrypted volumes whose key file goes.
func (m *maker) needs() {
	for i := range m.s.Things {
		t := &m.s.Things[i]
		if m.lost(t) {
			continue
		}
		told := map[string]bool{}
		for _, k := range t.Needs {
			n := m.x.thing[k]
			if n == nil || !m.lost(n) {
				continue
			}
			what, on := need(t, n), m.x.disks(k)
			at := what + strings.Join(on, " ")
			if told[at] {
				continue
			}
			told[at] = true
			switch {
			case what == needKey:
				m.warn(WarnKey, t.Key, "%s", m.x.lostKey(t))
			case len(on) == 0:
				disk := m.x.disks(t.Key)[0]
				m.problem(m.field[disk], disk, "%s needs %s, and nobody can tell on which disk that lies: it may be erased", m.x.name(t), what)
			default:
				m.problem(m.field[on[0]], on[0], "%s needs %s on %s, which would be erased", m.x.name(t), what, list(m.x.diskNames(on)))
			}
		}
	}
}

// What a thing needs elsewhere.
const (
	needJournal = "its journal"
	needHeader  = "the header of its encryption"
	needKey     = "its key file"
	needPart    = "a part of it"
)

// need says what a thing needs another one for.
func need(t, n *Thing) string {
	switch {
	case n.Holds == "jbd" || n.Holds == "xfs_external_log":
		return needJournal
	case strings.HasPrefix(t.Holds, "ceph"):
		return needPart
	case t.Holds != "crypto_LUKS" || n.Holds == "crypto_LUKS":
		return needHeader
	}
	return needKey
}

// lostKey says what becomes of an encrypted volume without its key file.
func (x *lookup) lostKey(t *Thing) string {
	return x.name(t) + " is encrypted, and its key file is erased: it can never be opened again, unless you have the passphrase"
}

// items lists what goes and what stays.
func (m *maker) items() {
	gone := map[string]bool{}
	text := map[string]string{}
	for i := range m.s.Things {
		t := &m.s.Things[i]
		if m.lost(t) {
			gone[t.Key] = true
			continue
		}
		if slices.ContainsFunc(t.Needs, func(k string) bool { n := m.x.thing[k]; return n != nil && need(t, n) == needKey && m.lost(n) }) {
			text[t.Key] = m.x.lostKey(t)
			m.x.upward(t.Key, map[string]bool{}, func(t *Thing) { gone[t.Key] = true })
		}
	}
	unlisted := slices.ContainsFunc(m.s.Notes, func(n Note) bool { return n.Code == NoteUnlisted })
	for i := range m.s.Things {
		t := &m.s.Things[i]
		if !listed(t) {
			continue
		}
		it := m.item(t)
		if unlisted && t.Holds == "LVM2_member" {
			it.Closed = true
			it.Text = ending(it.Text, "; its volumes could not be listed, there may be more")
		}
		if m.x.astray(t) {
			it.Text = ending(it.Text, "; which disk it lies on is not known: it is lost if that one is erased")
		}
		if s := text[t.Key]; s != "" {
			it.Text = cut(s, maxSentence)
		}
		if gone[t.Key] {
			m.d.Gone = append(m.d.Gone, it)
		} else if len(t.Contents)+len(t.Place) > 0 { // else nothing to find it by again
			it.Under = m.x.under(t)
			m.d.Stays = append(m.d.Stays, it)
		}
	}
}

// ending puts an end to a sentence, which is cut rather than its end.
func ending(text, end string) string {
	return cut(text, maxSentence-len(end)) + end
}

// listed says whether a thing is in a decision's lists. Volumes, arrays and
// containers are there also when nothing or swap is in them: another look
// may find them closed.
func listed(t *Thing) bool {
	if t.Kind == KindPartition || t.Kind == KindWholeDisk {
		return t.Role != RoleEmpty && t.Role != RoleSwap
	}
	return true
}

func (m *maker) item(t *Thing) Item {
	it := Item{Kind: t.Kind, Role: t.Role, System: m.x.system[t.Key], Name: m.x.name(t), Contents: slices.Clone(t.Contents), Place: slices.Clone(t.Place),
		Disks: slices.Clone(m.x.disks(t.Key)), Text: m.x.text(m.s, t), Holds: t.Holds, Closed: t.shut(), Size: max(0, t.Size), Used: max(-1, t.Used), Mounted: t.Mounted}
	if m.s.From == FromRescue {
		it.Mounted = len(t.At) > 0 || t.Role == RoleSystem
	}
	for _, f := range t.Folders {
		if f.Data {
			it.Folders = append(it.Folders, f.Path)
		}
	}
	return it
}

// shut says that nothing could look into a thing, and that this is not
// because its bytes are unknown.
func (t *Thing) shut() bool {
	return t.Inactive || t.Role == RoleClosed && t.Holds != HoldsBytes
}

// under are the identities of the containers, arrays, volumes and caches
// that a thing lies in; of one without any, such as a partition of a plain
// dm-crypt, the place. The UUID of something that other things lie on is
// never that of a file system: it is the superblock of a cache, or a
// partition table.
func (x *lookup) under(t *Thing) []Identity {
	var out []Identity
	have := map[Identity]bool{}
	add := func(i Identity) {
		if !have[i] {
			have[i] = true
			out = append(out, i)
		}
	}
	seen := map[string]bool{}
	var down func(t *Thing)
	down = func(t *Thing) {
		for _, k := range t.On {
			o := x.thing[k]
			if o == nil || seen[k] {
				continue
			}
			seen[k] = true
			named := false
			for _, i := range o.Contents {
				if i.Kind != IDGroup && i.Kind != IDBtrfsDevice {
					add(i)
					named = true
				}
			}
			if !named && len(o.Place) > 0 {
				add(o.Place[0])
			}
			down(o)
		}
	}
	down(t)
	return out
}

func (m *maker) warnings() {
	for _, y := range m.s.Systems {
		if t := m.x.thing[y.Root]; t != nil && !m.lost(t) {
			m.warn(WarnOldSystem, t.Key, "An old system stays on %s (%s). The server may start that one", list(m.x.diskNames(m.x.disks(t.Key))), cut(y.Name, maxQuoted))
		}
	}
	if slices.ContainsFunc(m.s.Disks, func(d Disk) bool { return !m.goes(d.Key) }) {
		for i := range m.s.Things {
			if t := &m.s.Things[i]; listed(t) && m.x.astray(t) {
				m.warn(WarnDisk, t.Key, "Nobody can tell on which disk %s lies: it is lost if that one is erased", m.x.name(t))
			}
		}
	}
	for _, n := range m.s.Notes {
		keys := m.x.disks(n.Key)
		switch {
		case n.Code == NoteLimit:
			m.warn(n.Code, "", "the look did not end in its time: what it did not see stops the installation")
		case n.Code == NoteUnlisted:
			m.warn(n.Code, "", "%s", n.Text)
		case n.Key == "" || !slices.ContainsFunc(keys, m.goes):
		case n.Code == NoteUnread:
			m.warn(n.Code, keys[0], "%s. The disk %s may be failing", n.Text, list(m.x.diskNames(keys)))
		case n.Code == NoteClosed || n.Code == NoteLocked || n.Code == NoteTool:
			m.warn(WarnNameOnly, n.Key, "%s: only its name is known", n.Text)
		}
	}
}

// Blind makes a decision about a server that nobody could look at. Its way
// is erase, and it says what the server may hold: ifBlank, ifOldSystem or
// anything. Check compares that with what is there, before anything is
// written.
func Blind(w Wish, m Machine) (*Decision, error) {
	switch {
	case w.Way != WayErase:
		return nil, fmt.Errorf("disks: way: without a look at the server only %q can be decided", WayErase)
	case w.Allow != AllowBlank && w.Allow != AllowOldSystem && w.Allow != AllowAnything:
		return nil, fmt.Errorf("disks: allow: without a look at the server it is %s, %s or %s", AllowBlank, AllowOldSystem, AllowAnything)
	case len(w.Disks) > 0 || len(w.Volumes) > 0:
		return nil, errors.New("disks: without a look at the server no disk can be named")
	}
	d := &Decision{Format: DecisionFormat, Way: w.Way, Allow: w.Allow, Machine: m, Write: []DiskRef{}, Gone: []Item{}, Stays: []Item{}}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return d, nil
}

// Loses says whether anything known is lost with the decision, or anything
// that nobody could look into. A system alone with at most 10 GiB used and
// no data in the known folders is nothing known, nor is what is swap or
// empty. A boot partition of more than 10 GiB is, when nobody knows how
// much it holds.
func (d *Decision) Loses() bool {
	if d.Allow != AllowListed {
		return d.Allow != AllowBlank && d.Allow != AllowOldSystem
	}
	var used int64
	seen := map[string]bool{}
	for i := range d.Gone {
		t := &d.Gone[i]
		switch {
		case t.Count > 0:
			return true
		case t.Role == RoleSwap || t.Role == RoleEmpty:
		case !t.System || t.Closed || len(t.Disks) == 0 || len(t.Folders) > 0 || t.unsure() || t.Role == RoleData:
			return true
		case t.Role == RoleSystem || t.Role == RoleBoot:
			// the disks of one btrfs each say what all of it holds
			k := strconv.Itoa(i)
			if v := id(t.Contents, IDFS); v != "" && (t.Holds == "btrfs" || t.Holds == "zfs_member") {
				k = t.Holds + v
			}
			if !seen[k] {
				seen[k] = true
				used += max(0, min(t.Used, 2*systemUsed))
			}
		}
	}
	return used > systemUsed
}

// unsure is Thing.unsure for an item.
func (t *Item) unsure() bool {
	x := Thing{Role: t.Role, Holds: t.Holds, Size: t.Size, Used: t.Used}
	return x.unsure()
}

// Hash is the SHA-256 of the decision without its texts, with used sizes in
// steps. It shows that two decisions are the same one, and protects
// nothing.
func (d *Decision) Hash() string {
	ids := func(ids []Identity) string {
		out := make([]string, 0, len(ids))
		for _, i := range ids {
			out = append(out, i.Kind+"="+i.Value)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	disk := map[string]string{}
	lines := []string{}
	add := func(v ...any) {
		// as JSON: no value can look like two
		text, _ := json.Marshal(v)
		lines = append(lines, string(text))
	}
	for _, r := range d.Write {
		if disk[r.Key] = ids(r.IDs); len(r.IDs) == 0 {
			disk[r.Key] = r.Key
		}
		add("write", disk[r.Key], r.Table, r.Size, r.Use)
	}
	items := func(list string, its []Item) {
		for _, t := range its {
			on := []string{}
			for _, k := range t.Disks {
				if on = append(on, disk[k]); disk[k] == "" {
					on[len(on)-1] = k
				}
			}
			slices.Sort(on)
			folders := slices.Sorted(slices.Values(t.Folders))
			add(list, t.Kind, t.Role, t.System, ids(t.Contents), ids(t.Place), on, t.Holds, t.Closed, t.Size, step(t.Used), t.Mounted, folders, t.Count)
		}
	}
	items("gone", d.Gone)
	items("stays", d.Stays)
	if k := d.Keep; k != nil {
		add("keep", ids(k.Root.Contents), ids(k.Root.Place), k.Subvol, k.KeepRoot)
		for _, f := range k.Format {
			add("format", ids(f.Contents), ids(f.Place), f.At)
		}
		for _, m := range k.Mounts {
			add("mount", m.ID.Kind, m.ID.Value, m.At, m.Was, m.Needs)
		}
	}
	slices.Sort(lines)
	head, _ := json.Marshal([]any{d.Format, d.Way, d.Allow, d.Machine})
	return digest(64, append([]string{string(head)}, lines...)...)
}

// step is the largest of 1, 2, 5, 10, 20, 50 GB and so on that is not over
// a size; 0 below 1 GB, -1 for an unknown one.
func step(n int64) int64 {
	if n < 0 {
		return -1
	}
	at := int64(0)
	for unit := int64(1e9); unit > 0 && unit <= n && unit <= 1e18; unit *= 10 {
		for _, k := range []int64{1, 2, 5} {
			if n/k >= unit {
				at = unit * k
			}
		}
	}
	return at
}

// --- reading ------------------------------------------------------------

var (
	diskKinds    = []string{IDNAA, IDNGUID, IDUUID, IDEUI, IDSerialVPD, IDSerialNVMe, IDSerialUdev, IDNamespace, IDTable}
	contentKinds = []string{IDFS, IDLUKS, IDVolume, IDGroup, IDPV, IDArray, IDBtrfsDevice}
	placeKinds   = []string{IDPartition, IDStart}
	thingKinds   = []string{KindPartition, KindArray, KindVolume, KindContainer, KindSnapshot, KindWholeDisk}
	roles        = []string{RoleSystem, RoleBoot, RoleSwap, RoleData, RoleClosed, RoleCarrier, RoleEmpty}
)

// keyForm is the form of a disk's key.
var keyForm = regexp.MustCompile(`^d[0-9a-f]{10}(-[0-9]{1,5})?$`)

// ParseDecision reads a decision from its JSON: at most 64 KiB, of format
// 1, with every field within its limits. A field that this version does not
// know is an error, so that nothing of a decision is passed over.
func ParseDecision(text []byte) (*Decision, error) {
	if len(text) > MaxDecision {
		return nil, fmt.Errorf("disks: the decision is over %d bytes", MaxDecision)
	}
	// first the format alone: another one may have other fields
	var head struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(text, &head); err != nil {
		return nil, errors.New("disks: the decision is no JSON")
	}
	if head.Format != DecisionFormat {
		return nil, fmt.Errorf("disks: a decision of format %d: this version reads format %d", head.Format, DecisionFormat)
	}
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields()
	d := &Decision{}
	if err := dec.Decode(d); err != nil {
		return nil, fmt.Errorf("disks: the decision cannot be read: %s", clean(err.Error(), maxName))
	}
	if err := d.Validate(); err != nil {
		return nil, err
	}
	return d, nil
}

// Validate checks every field, as ParseDecision does. An error names the
// field and never its value.
func (d *Decision) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("disks: the decision's "+format, args...)
	}
	text := func(s string, limit int) bool {
		return utf8.ValidString(s) && utf8.RuneCountInString(s) <= limit && clean(s, limit) == s
	}
	identities := func(ids []Identity, kinds []string) bool {
		if len(ids) > 2*len(kinds) {
			return false
		}
		for _, i := range ids {
			if !slices.Contains(kinds, i.Kind) || i.Value == "" || !text(i.Value, maxIdent) {
				return false
			}
		}
		return true
	}
	switch {
	case d.Format != DecisionFormat:
		return bad("format is %d: this version knows format %d", d.Format, DecisionFormat)
	case d.Way != WayErase && d.Way != WayDisks && d.Way != WayKeep:
		return bad("way is none that this version knows")
	case (d.Way == WayKeep) != (d.Keep != nil):
		return bad("way and its keep do not belong together")
	case !slices.Contains([]string{AllowListed, AllowBlank, AllowOldSystem, AllowAnything}, d.Allow):
		return bad("allow is none that this version knows")
	case !text(d.Machine.Vendor, maxName) || !text(d.Machine.Product, maxName) || !text(d.Machine.Serial, maxName) || !text(d.Machine.UUID, maxName):
		return bad("machine is not within its limits")
	case len(d.Write) > maxDisks || len(d.Gone) > maxThings || len(d.Stays) > maxThings:
		return bad("lists are longer than they can be")
	}
	if d.Allow != AllowListed {
		if d.Way != WayErase || len(d.Write)+len(d.Gone)+len(d.Stays) > 0 {
			return bad("lists and its allow do not belong together")
		}
		return nil
	}
	keys, system := map[string]bool{}, false
	for i, r := range d.Write {
		switch {
		case !keyForm.MatchString(r.Key) || keys[r.Key]:
			return bad("write[%d].key is none, or is there twice", i)
		case !identities(r.IDs, diskKinds) || !text(r.Table, maxIdent) || !text(r.Model, maxIdent) || r.Size <= 0:
			return bad("write[%d] is not within its limits", i)
		case r.Use != UseSystem && (r.Use != UseErase || d.Way != WayDisks):
			return bad("write[%d].use is none of its way", i)
		}
		keys[r.Key] = true
		system = system || r.Use == UseSystem
	}
	if !system {
		return bad("write names no disk for a system")
	}
	lists := map[string][]Item{"gone": d.Gone, "stays": d.Stays}
	if d.Keep != nil {
		lists["keep.root"], lists["keep.format"] = []Item{d.Keep.Root}, d.Keep.Format
	}
	for name, its := range lists {
		for i, t := range its {
			switch {
			case t.Count != 0:
				if name != "gone" || len(its) != 1 || len(d.Stays) > 0 || d.Way != WayErase || t.Count < 0 || len(t.Contents)+len(t.Place)+len(t.Disks) > 0 {
					return bad("%s[%d].count does not belong there", name, i)
				}
			case !slices.Contains(thingKinds, t.Kind) || !slices.Contains(roles, t.Role):
				return bad("%s[%d] has an unknown kind or role", name, i)
			case len(t.Disks) == 0 && len(t.Contents) == 0 && len(t.Place) == 0 && (name != "gone" || t.Name == ""):
				return bad("%s[%d] says nothing to know it by", name, i)
			}
			if !identities(t.Contents, contentKinds) || !identities(t.Place, placeKinds) || len(t.Under) > 4*maxThings || len(t.Disks) > maxDisks || len(t.Folders) > 2*maxFolders ||
				!text(t.Name, maxSentence) || !text(t.Text, maxSentence) || !text(t.At, maxPath) || !text(t.Holds, maxIdent) || t.Size < 0 || t.Used < -1 {
				return bad("%s[%d] is not within its limits", name, i)
			}
			for _, u := range t.Under {
				if !identities([]Identity{u}, contentKinds) && !identities([]Identity{u}, placeKinds) {
					return bad("%s[%d].under is not within its limits", name, i)
				}
			}
			if slices.ContainsFunc(t.Disks, func(k string) bool { return !keyForm.MatchString(k) }) ||
				slices.ContainsFunc(t.Folders, func(f string) bool { return !text(f, maxPath) || !strings.HasPrefix(f, "/") }) {
				return bad("%s[%d] names a disk or a folder that is none", name, i)
			}
		}
	}
	if d.Keep != nil {
		return d.Keep.validate(d, text)
	}
	return nil
}

// --- words ---------------------------------------------------------------

// plain are the names that stand in a sentence as they are.
var plain = regexp.MustCompile(`^[A-Za-z0-9/][A-Za-z0-9+_./:-]{0,79}$`)

// bare is a name of the server in a sentence: in double quotes when it
// could be taken for a part of it.
func bare(s string) string {
	if plain.MatchString(s) {
		return s
	}
	return quote(s)
}

func upperFirst(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = []rune(strings.ToUpper(string(r[:1])))[0]
	}
	return string(r)
}

// serialOf is the serial number or the WWID by which a person finds a disk;
// empty when it has none.
func serialOf(ids []Identity) string {
	for _, k := range []string{IDSerialNVMe, IDSerialVPD, IDSerialUdev} {
		if v := id(ids, k); v != "" {
			return bare(strings.ToUpper(v))
		}
	}
	return wwidOf(ids)
}

// wwidOf is the WWID as the kernel writes it; empty when there is none.
func wwidOf(ids []Identity) string {
	for _, k := range []struct{ kind, prefix string }{{IDNAA, "naa."}, {IDNGUID, "eui."}, {IDUUID, "uuid."}, {IDEUI, "eui."}} {
		if v := id(ids, k.kind); v != "" {
			return k.prefix + v
		}
	}
	return ""
}

// called is a disk's serial number, or its size and the kernel's name.
func (d *Disk) called() string {
	if n := serialOf(d.IDs); n != "" {
		return n
	}
	return "the disk of " + bytesText(d.Size) + " (" + bare(d.Name) + ")"
}

// called is a disk of a decision with its model and size: the kernel's name
// was good for one boot.
func (r *DiskRef) called() string {
	what := bytesText(r.Size)
	if r.Model != "" {
		what = bare(r.Model) + ", " + what
	}
	if n := serialOf(r.IDs); n != "" {
		return "the disk " + n + " (" + what + ")"
	}
	return "a disk (" + what + ")"
}

// refused says why ump does not write to a disk at all; empty when it does.
func (d *Disk) refused() string {
	switch {
	case len(d.SeenAs) > 0:
		name := wwidOf(d.IDs)
		if name == "" {
			name = serialOf(d.IDs)
		}
		if len(d.SeenAs) == 1 {
			return "two of the disks are one disk seen twice (" + name + "): ump does not install on multipath disks"
		}
		n := len(d.SeenAs) + 1
		return fmt.Sprintf("%d of the disks are one disk seen %d times (%s): ump does not install on multipath disks", n, n, name)
	case d.Unusable == UnusableMultipath:
		return d.called() + " is reached over several paths: ump does not install on multipath disks"
	case d.Unusable != "":
		return d.called() + " belongs to a set of " + clean(d.Unusable, maxQuoted) + ": ump does not install on these"
	case d.ReadOnly:
		return d.called() + " is read-only"
	case d.Kind == DiskUSB:
		return d.called() + " is a USB disk: ump does not write to it"
	}
	return ""
}

func (x *lookup) diskNames(keys []string) []string {
	var out []string
	for _, k := range keys {
		if d := x.disk[k]; d != nil {
			out = append(out, d.called())
		}
	}
	if len(out) > 4 {
		out = append(out[:3], count(len(out)-3, "other disk"))
	}
	return out
}

// name is a thing's name: that of a volume, or the kernel's with the disk.
func (x *lookup) name(t *Thing) string {
	n := shortName(t)
	if t.Kind != KindPartition && t.Kind != KindWholeDisk {
		return n
	}
	if on := x.diskNames(x.disks(t.Key)); len(on) == 1 && !strings.HasPrefix(on[0], "the disk") {
		n += " on " + on[0]
	}
	return n
}

// shortName is the name without the disk; the label of a partition says
// more than the kernel's name.
func shortName(t *Thing) string {
	if (t.Kind == KindPartition || t.Kind == KindWholeDisk) && t.Label != "" && t.Role == RoleData {
		return quote(t.Label)
	}
	return bare(t.Name)
}

// text says what a thing is.
func (x *lookup) text(s *Survey, t *Thing) string {
	n := x.name(t)
	used := ", used size not known"
	if t.Used >= 0 {
		used = ", " + bytesText(t.Used) + " used"
	}
	at := ""
	if len(t.At) > 0 {
		at = " at " + bare(t.At[0])
	}
	text := ""
	switch {
	case t.Role == RoleSystem:
		name := "a system"
		for _, y := range s.Systems {
			if y.Root == t.Key {
				name = cut(y.Name, maxQuoted)
			}
		}
		text = name + " on " + n + used
		var data []string
		for _, f := range t.Folders {
			if f.Data {
				data = append(data, bare(f.Path))
			}
		}
		if len(data) > 3 {
			data = append(data[:2], count(len(data)-2, "other folder"))
		}
		if data != nil {
			text += ", with data in " + list(data)
		}
		return cut(text, maxSentence)
	case t.Role == RoleBoot:
		return cut(n+": a boot partition"+at, maxSentence)
	case t.Role == RoleSwap:
		text = "swap"
	case t.Role == RoleEmpty:
		text = "empty"
	case t.Inactive:
		text = "not active: cannot tell what is in it"
	case t.Role == RoleClosed && lockedTypes[t.Holds]:
		text = "encrypted, locked: cannot tell what is in it"
	case t.Holds == HoldsBytes:
		text = "bytes nobody can name"
	case t.Role == RoleClosed:
		text = bare(t.Holds) + ", and nothing could look into it"
	case t.Holds == "LVM2_member":
		text = "a part of a volume group"
	case t.Holds == "linux_raid_member":
		text = "a part of an array"
	case t.Holds == "crypto_LUKS":
		text = "an encrypted container"
	default:
		if text = cmp.Or(t.Holds, "nothing that is known"); t.Role == RoleData {
			text += at + used
		}
	}
	if t.Kind == KindSnapshot {
		text = "a snapshot, " + text
	}
	return cut(n+": "+text, maxSentence)
}

// holdings says in few words what lies on a disk.
func (x *lookup) holdings(s *Survey, d *Disk) string {
	if s.TooMany > 0 {
		return "a part of " + s.Sentence()
	}
	var names []string
	boot := false
	for i := range s.Things {
		t := &s.Things[i]
		if !slices.Contains(x.disks(t.Key), d.Key) {
			continue
		}
		switch t.Role {
		case RoleSystem:
			for _, y := range s.Systems {
				if y.Root == t.Key {
					names = append([]string{cut(y.Name, maxQuoted)}, names...)
				}
			}
		case RoleBoot:
			boot = true
		case RoleData, RoleClosed:
			n := bare(t.Name)
			if t.Kind == KindPartition || t.Kind == KindWholeDisk {
				n = contentText(t.Holds, t.Label, false)
			}
			names = append(names, n)
		}
	}
	if len(names) == 0 && boot {
		names = []string{"boot partitions"}
	}
	switch {
	case len(names) > 4:
		names = append(names[:3], strconv.Itoa(len(names)-3)+" more")
	case len(names) == 0 && d.Word == Blank:
		return "it looks empty"
	case len(names) == 0:
		return "nothing is known to be on it"
	}
	return "it has " + list(names)
}

// DiskSentence says what one disk holds: sdb, a volume of the provider (537
// GB), holds ext4 "customers", 412 GB used. It is for the disks that Word
// and Sentence pass over, and empty for one that holds nothing, or swap
// alone, and where nothing is listed (TooMany).
func (s *Survey) DiskSentence(key string) string {
	if s.Word() == NotLooked || s.TooMany > 0 {
		return ""
	}
	x := s.lookup()
	d := x.disk[key]
	if d == nil {
		return ""
	}
	var used int64
	carries, atLeast, seen := "", "", map[string]bool{}
	for i := range s.Things {
		t := &s.Things[i]
		if seen[t.fsKey()] || !slices.Contains(x.disks(t.Key), key) {
			continue
		}
		seen[t.fsKey()] = true
		switch t.Role {
		case RoleCarrier:
			carries = contentText(t.Holds, "", false)
		case RoleSystem, RoleBoot, RoleData, RoleClosed:
			switch {
			case t.Used >= 0 && used <= math.MaxInt64-t.Used:
				used += t.Used
			case t.Role != RoleBoot:
				atLeast = "at least "
			}
		}
	}
	holds, ok := strings.CutPrefix(x.holdings(s, d), "it has ")
	switch {
	case !ok && carries == "":
		return ""
	case !ok:
		holds = carries
	}
	if used > 0 {
		holds += ", " + atLeast + bytesText(used) + " used"
	}
	noun := "a disk"
	switch {
	case d.Kind == DiskVolume:
		noun = "a volume of the provider"
	case d.Kind == DiskUSB:
		noun = "a USB disk"
	case d.ReadOnly:
		noun = "a read-only disk"
	}
	return cut(fmt.Sprintf("%s, %s (%s), holds %s", bare(d.Name), noun, bytesText(d.Size), holds), maxSentence)
}
