// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The codes of differences.
const (
	// DiffNewThing: something is there that the decision does not list.
	DiffNewThing = "new-thing"
	// DiffOtherContents: something else is where a listed thing was.
	DiffOtherContents = "other-contents"
	// DiffGrew: a listed thing holds much more than it did.
	DiffGrew = "grew"
	// DiffInUse: a listed thing is mounted, and nobody used it.
	DiffInUse = "in-use"
	// DiffMissing: what was to stay is not there.
	DiffMissing = "missing"
	// DiffDiskGone: a disk of the decision is not there.
	DiffDiskGone = "disk-gone"
	// DiffNotApart: disks that nothing tells apart.
	DiffNotApart = "not-apart"
	// DiffNeeds: something that stays needs something that goes, or only
	// a part of a group goes.
	DiffNeeds = "needs"
	// DiffOtherMachine: the decision is about another machine.
	DiffOtherMachine = "other-machine"
	// DiffUnread: the server or a disk could not be read.
	DiffUnread = "unread"
	// DiffNotBlank: the server holds more than a decision without a look
	// allows.
	DiffNotBlank = "not-blank"
	// DiffUnusable: a disk of the decision is none that ump writes to: it
	// has two paths, or is read-only by now.
	DiffUnusable = "unusable"
	// DiffPlan: the installer plans something that the decision does not
	// allow, or that this version does not know.
	DiffPlan = "plan"
	// DiffNotMounted: something that stayed is not mounted where the new
	// system was to have it.
	DiffNotMounted = "not-mounted"
)

// A listed thing may hold more than it did by a quarter or by 5 GB, and
// never by more than 100 GB.
const (
	growthFree = 5e9
	growthMost = 100e9
)

// Difference is something that a decision does not cover.
type Difference struct {
	Code string `json:"code"`
	Text string `json:"text"`
	// Key is the thing or the disk of the survey that it is about; of
	// what is not there, the disk's key in the decision. Empty when it is
	// the whole server.
	Key string `json:"key,omitempty"`
}

// Written is what an installation that began to write left: the disks, and
// the GUIDs that it gave their partition tables. A mirror of whole disks has
// one of these GUIDs as the UUID of its array, and as that of the table in it;
// its disks have no table of their own. Another attempt with the same decision
// passes it to Check.
type Written struct {
	Disks  []DiskRef `json:"disks"`
	Tables []string  `json:"tables"`
	// Places are, of an attempt that kept the data, the identities of the
	// volumes, arrays and partitions that it formatted: what is in them
	// now is its own.
	Places []Identity `json:"places,omitempty"`
}

// Target is a disk as it is called in one boot.
type Target struct {
	// Key is the disk's key in the survey.
	Key string `json:"key"`
	// Path is /dev/sda.
	Path string `json:"path"`
	// Serial is the serial number, in lower case, and WWID the name that
	// is unique in the world as the kernel writes it (naa.5000…); empty
	// when it has none. SerialKind is where the serial number comes from:
	// the kind of identity.
	Serial     string `json:"serial,omitempty"`
	SerialKind string `json:"serial_kind,omitempty"`
	WWID       string `json:"wwid,omitempty"`
	Size       int64  `json:"size"`
}

// Ref is the target as a disk that was written to (Written.Disks): the
// disk is found again by its size, its serial number and its WWID.
func (t Target) Ref(use string) DiskRef {
	r := DiskRef{Key: t.Key, IDs: []Identity{}, Size: t.Size, Use: use}
	if i, ok := wwid(t.WWID); ok {
		r.IDs = append(r.IDs, i)
	}
	if t.Serial != "" {
		r.IDs = append(r.IDs, Identity{t.SerialKind, t.Serial})
	}
	return r
}

// Targets are the disks to write to: for the new system, and to be erased
// only. The order is that in which the installer takes disks: NVMe first,
// then the others, each by their names as text.
type Targets struct {
	System []Target `json:"system"`
	Erase  []Target `json:"erase"`
}

// Check compares the decision with another look at the server, from the
// system that runs or from a rescue system. Nothing in the answer means
// that nothing is lost but what the decision lists; only then may the
// disks be written to. half is what an earlier attempt with this decision
// left when it failed after it began to write; nil otherwise.
func (d *Decision) Check(now *Survey, half *Written) []Difference {
	c := d.compare(now, half)
	if c.server(); len(c.out) > 0 {
		return c.out
	}
	c.findDisks()
	c.usable()
	if d.Keep != nil {
		c.keeping()
		return c.out
	}
	if d.Allow == AllowListed {
		c.things()
	} else {
		c.word()
	}
	c.groups()
	c.needs()
	if d.Allow == AllowListed {
		c.kept(func(t *Thing) bool { return !c.onWritten(t) })
	}
	return c.out
}

// Targets finds the disks of the decision in a look at the server. The
// paths are good for the boot of that look (Survey.Boot) only. Without
// differences every disk was found, each by itself. half is as for Check.
func (d *Decision) Targets(now *Survey, half *Written) (*Targets, []Difference) {
	c := d.compare(now, half)
	if c.server(); len(c.out) > 0 {
		return nil, c.out
	}
	c.findDisks()
	c.usable()
	t := &Targets{System: []Target{}, Erase: []Target{}}
	var found []*Disk
	for i := range now.Disks {
		if k := &now.Disks[i]; c.use[k.Key] != "" {
			found = append(found, k)
		}
	}
	slices.SortStableFunc(found, func(a, b *Disk) int {
		if n := cmpInt(nvmeFirst(a), nvmeFirst(b)); n != 0 {
			return n
		}
		return strings.Compare(a.Name, b.Name)
	})
	for _, k := range found {
		to := Target{Key: k.Key, Path: "/dev/" + k.Name, WWID: wwidOf(k.IDs), Size: k.Size}
		for _, kind := range []string{IDSerialNVMe, IDSerialVPD, IDSerialUdev} {
			if v := id(k.IDs, kind); v != "" && to.Serial == "" {
				to.Serial, to.SerialKind = v, kind
			}
		}
		if !devicePath.MatchString(to.Path) {
			c.differ(DiffUnusable, k.Key, "%s is called %s: ump does not install on such disks", k.called(), bare(k.Name))
			continue
		}
		if c.use[k.Key] == UseErase {
			t.Erase = append(t.Erase, to)
		} else {
			t.System = append(t.System, to)
		}
	}
	if len(c.out) > 0 {
		return nil, c.out
	}
	return t, nil
}

var devicePath = regexp.MustCompile(`^/dev/[A-Za-z0-9]+$`)

func nvmeFirst(d *Disk) int64 {
	if strings.HasPrefix(d.Name, "nvme") {
		return 0
	}
	return 1
}

// After compares the decision with a look after the installation: what was
// to stay and is not there (missing), or that the look cannot be compared
// with (unread), and, where the data was kept, what the new system that
// answered does not mount at its place (not-mounted). A program asks it of
// the new system or of a rescue system.
func (d *Decision) After(now *Survey) []Difference {
	c := d.compare(now, nil)
	if c.readable(); len(c.out) == 0 {
		c.kept(func(t *Thing) bool { return true })
		c.mounted()
	}
	return c.out
}

// compare is one comparison of a decision with a survey.
type compare struct {
	d    *Decision
	now  *Survey
	x    *lookup
	half *Written
	// use is the use of the disks of now that are written to, by key, and
	// at the disk of now for a key of the decision.
	use map[string]string
	at  map[string]string
	// left are the disks that an earlier attempt left half-written.
	left map[string]bool
	// here is what lies on the disks of now, then what lay on those of the
	// decision, by their keys. These and the maps below are made once: a
	// server can have so many disks and things that looking through all of
	// them for each pair takes minutes.
	here, then map[string]*content
	halves     map[string]bool     // leftBy, by the key of a disk
	mirrors    map[string]string   // the UUID of the array that a whole disk is a part of, by the key of the disk
	on         map[string][]string // written, by the key of a thing
	lay        map[*Item]map[string]bool
	parts      map[string]int // how many partitions have a GUID
	// twice are the contents that are there twice: each counts together
	// with its disk.
	twice map[Identity]bool
	// copied are the contents that are there twice with the snapshots
	// counted: a snapshot of a volume has those of the volume.
	copied map[Identity]bool
	covers map[string]*cover
	// items are the names of what is listed as gone.
	items []names
	out   []Difference
	told  map[string]bool
}

func (d *Decision) compare(now *Survey, half *Written) *compare {
	if now == nil {
		now = &Survey{}
	}
	c := &compare{d: d, now: now, x: now.lookup(), half: half, use: map[string]string{}, at: map[string]string{}, left: map[string]bool{},
		here: map[string]*content{}, then: map[string]*content{}, halves: map[string]bool{}, mirrors: map[string]string{}, on: map[string][]string{}, lay: map[*Item]map[string]bool{}, parts: map[string]int{},
		twice: map[Identity]bool{}, copied: map[Identity]bool{}, covers: map[string]*cover{}, told: map[string]bool{}}
	for i := range d.Gone {
		c.items = append(c.items, namesOf(d.Gone[i].Kind, d.Gone[i].Contents))
	}
	// with the way keep, what stays lies on the disks that are written to
	for _, its := range [][]Item{d.Gone, d.Stays} {
		for i := range its {
			for _, k := range its[i].Disks {
				contentOf(c.then, k).add(its[i].Contents)
				c.then[k].some = true
			}
		}
	}
	for i := range now.Things {
		t := &now.Things[i]
		c.parts[id(t.Place, IDPartition)]++
		if t.Kind == KindWholeDisk && t.Holds == "linux_raid_member" {
			for _, k := range t.On {
				c.mirrors[k] = id(t.Contents, IDArray)
			}
		}
		if !listed(t) {
			continue // as in the decision, which has no word about it
		}
		for _, k := range c.x.disks(t.Key) {
			contentOf(c.here, k).add(t.Contents)
		}
		for _, k := range t.On {
			if c.x.disk[k] != nil {
				contentOf(c.here, k).some = true
			}
		}
	}
	c.findTwice()
	return c
}

// content is what a decision lists of one disk: the identities of all of it
// but those of volume groups, which are on other disks too, and whether
// there is anything. Swap and empty partitions are nothing.
type content struct {
	ids  map[Identity]bool
	some bool
}

func contentOf(of map[string]*content, disk string) *content {
	if of[disk] == nil {
		of[disk] = &content{ids: map[Identity]bool{}}
	}
	return of[disk]
}

func (c *content) add(ids []Identity) {
	for _, i := range ids {
		if i.Kind != IDGroup {
			c.ids[i] = true
		}
	}
}

func (c *compare) differ(code, key, format string, args ...any) {
	x := Difference{Code: code, Key: key, Text: cut(fmt.Sprintf(format, args...), maxSentence)}
	if !c.told[code+x.Text] {
		c.told[code+x.Text] = true
		c.out = append(c.out, x)
	}
}

// readable says whether the look can be compared with at all.
func (c *compare) readable() {
	s := c.now
	if s.Word() == NotLooked {
		c.differ(DiffUnread, "", "%s", s.Sentence())
		return
	}
	for _, n := range s.Notes {
		if n.Code == NoteLimit {
			c.differ(DiffUnread, "", "the look did not end in its time, so there may be more than it saw")
		}
	}
}

// server compares what is about the whole server.
func (c *compare) server() {
	if c.readable(); len(c.out) > 0 {
		return
	}
	a, b := c.d.Machine, c.now.Machine
	other := func(a, b string) bool { return a != "" && b != "" && !strings.EqualFold(a, b) }
	if other(a.UUID, b.UUID) || other(a.Serial, b.Serial) {
		c.differ(DiffOtherMachine, "", "this is another machine than the one that was decided about")
		return
	}
	if len(c.now.Disks) == 0 && c.now.TooMany > 0 {
		c.differ(DiffUnusable, "", "%s: ump installs on a server with at most %d", c.now.Sentence(), maxDisks)
	}
}

// --- disks ---------------------------------------------------------------

func known(ids []Identity) bool {
	return slices.ContainsFunc(ids, func(i Identity) bool { return strong(i.Kind) })
}

// sameIDs says whether two sets of identities are of one disk: a serial
// number or a WWID is equal, and none of one kind differs. The partition
// table is not asked: what is written on a disk does not make it another.
func sameIDs(a, b []Identity) bool {
	equal, differ := compareIDs(a, b)
	return equal && !differ
}

// compareIDs says what sameIDs is made of: whether a serial number or a WWID
// is equal, and whether one kind that both have differs.
func compareIDs(a, b []Identity) (equal, differ bool) {
	for _, i := range a {
		v := id(b, i.Kind)
		switch {
		case i.Kind == IDTable || v == "":
		case v != i.Value:
			differ = true
		default:
			equal = equal || strong(i.Kind)
		}
	}
	return equal, differ
}

// fits says whether a disk of the survey can be one of the decision. One
// without a serial number and a WWID is known by its partition table or by
// its contents; a blank one by its size.
func (c *compare) fits(r *DiskRef, b *Disk) bool {
	if r.Size != b.Size {
		return false
	}
	if known(r.IDs) || known(b.IDs) {
		return sameIDs(r.IDs, b.IDs)
	}
	switch {
	case r.Table != "" && b.Table != "":
		return r.Table == b.Table
	case r.Table != "":
		return false
	case c.d.counted():
		// nothing says what was on it
		return b.Table == ""
	}
	then, here := contentOf(c.then, r.Key), contentOf(c.here, b.Key)
	for i := range then.ids {
		if here.ids[i] {
			return true
		}
	}
	return !then.some && b.Table == "" && c.nothingOn(b)
}

// counted says whether one item with a number stands for all that goes.
func (d *Decision) counted() bool { return len(d.Gone) == 1 && d.Gone[0].Count > 0 }

// nameless says whether a disk without a serial number and a WWID may be
// one of the decision that has none either, where nothing on that one had
// an identity to recognise it by: unknown bytes are taken for those that
// were listed, as they are at one place of a disk. What an earlier attempt
// left may be any disk that it wrote to. While one of those is not known by
// its table, a blank disk may be it as well, and the unknown bytes lie on
// another one that nobody decided about.
func (c *compare) nameless(r *DiskRef, b *Disk) bool {
	if r.Size != b.Size || known(r.IDs) || known(b.IDs) {
		return false
	}
	if c.leftBy(b) || c.given(b) {
		return true
	}
	then, here := contentOf(c.then, r.Key), contentOf(c.here, b.Key)
	if r.Table != "" || b.Table != "" || !then.some || len(then.ids) > 0 || len(here.ids) > 0 {
		return false
	}
	wrote, _, given := c.attempted(b.Size)
	return here.some || wrote > given
}

// standsIn says whether a disk without any identity can stand in for one
// of the decision that has none either and is not recognised: nothing is
// on it.
func (c *compare) standsIn(r *DiskRef, b *Disk) bool {
	return r.Size == b.Size && !known(r.IDs) && !known(b.IDs) && c.nothingOn(b)
}

func (c *compare) nothingOn(b *Disk) bool { return !contentOf(c.here, b.Key).some }

// findDisks finds the disks of the decision in the survey. A disk has to be
// the only one that fits; as many disks as fit the same number of the
// decision's, all with one use, stand in for each other.
func (c *compare) findDisks() {
	if c.d.Allow != AllowListed {
		for i := range c.now.Disks {
			if b := &c.now.Disks[i]; !b.hidden() {
				c.use[b.Key] = UseSystem
				c.left[b.Key] = c.leftBy(b)
			}
		}
		if len(c.use) == 0 {
			c.differ(DiffDiskGone, "", "there is no disk that the new system could go on")
		}
		return
	}
	sets, order := map[string][]*DiskRef{}, []string{}
	fit := map[string][]*Disk{}
	for i := range c.d.Write {
		r := &c.d.Write[i]
		var found []*Disk
		for _, by := range []func(*DiskRef, *Disk) bool{c.fits, c.nameless, c.standsIn} {
			for j := range c.now.Disks {
				if b := &c.now.Disks[j]; len(found) < maxDisks && by(r, b) {
					found = append(found, b)
				}
			}
			if found != nil {
				break
			}
		}
		if found == nil {
			c.differ(DiffDiskGone, r.Key, "%s is not there any more", r.called())
			continue
		}
		name := ""
		for _, b := range found {
			name += b.Key + " "
		}
		if sets[name] = append(sets[name], r); fit[name] == nil {
			fit[name] = found
			order = append(order, name)
		}
	}
	taken := map[string]bool{}
	for _, name := range order {
		refs, found := sets[name], fit[name]
		if len(found[0].SeenAs) > 0 {
			c.differ(DiffUnusable, found[0].Key, "%s", found[0].refused())
			continue
		}
		one := !slices.ContainsFunc(refs, func(r *DiskRef) bool { return r.Use != refs[0].Use })
		if len(refs) > len(found) && one && !slices.ContainsFunc(found, func(b *Disk) bool { return taken[b.Key] }) {
			c.differ(DiffDiskGone, refs[0].Key, "%d of %d disks of %s are not there any more", len(refs)-len(found), len(refs), bytesText(refs[0].Size))
			continue
		}
		if len(refs) != len(found) || !one || slices.ContainsFunc(found, func(b *Disk) bool { return taken[b.Key] }) {
			n := strconv.Itoa(max(2, len(found)))
			if n == "2" {
				n = "two"
			}
			c.differ(DiffNotApart, refs[0].Key, "%s disks of %s cannot be told apart", n, bytesText(refs[0].Size))
			continue
		}
		for i, r := range refs {
			taken[found[i].Key] = true
			c.use[found[i].Key], c.at[r.Key] = r.Use, found[i].Key
			c.left[found[i].Key] = c.leftBy(found[i])
		}
	}
}

// usable refuses the disks that nothing may be written to.
func (c *compare) usable() {
	for i := range c.now.Disks {
		b := &c.now.Disks[i]
		if c.use[b.Key] == "" {
			continue
		}
		if why := b.refused(); why != "" {
			c.differ(DiffUnusable, b.Key, "%s", why)
		}
	}
}

// leftBy says whether a disk is as an earlier attempt left it: it is one
// that the attempt wrote to, its partition table has a GUID that the
// attempt gave, or it has no table and nothing with a name but the attempt's
// mirror, and nobody uses it: no system runs from it, and nothing on it is
// mounted.
func (c *compare) leftBy(b *Disk) bool {
	v, ok := c.halves[b.Key]
	if !ok {
		v = c.findLeft(b)
		c.halves[b.Key] = v
	}
	return v
}

func (c *compare) findLeft(b *Disk) bool {
	if c.half == nil || !c.wroteTo(b) {
		return false
	}
	for _, y := range c.now.Systems {
		if y.Running && (y.Root == "" || slices.Contains(c.x.disks(y.Root), b.Key)) {
			return false
		}
	}
	if c.now.From == FromRunning && slices.ContainsFunc(c.now.Things, func(t Thing) bool { return t.Mounted && slices.Contains(c.x.disks(t.Key), b.Key) }) {
		return false
	}
	if b.Table != "" {
		return c.gave(b.Table)
	}
	if array := c.mirrors[b.Key]; c.gave(array) {
		return c.onlyMirror(b, array)
	}
	return !slices.ContainsFunc(c.now.Things, func(t Thing) bool {
		return slices.Contains(t.On, b.Key) && t.Role != RoleEmpty && (t.Kind != KindWholeDisk || t.Holds != HoldsBytes)
	})
}

// onlyMirror says whether a disk without a table has nothing but the mirror
// that the earlier attempt made: in the array lies the attempt's own table,
// or nothing with a name. That the disk is a part of the array does not say
// so. The superblock is at the disk's end, where it stays when a person
// writes an image on the disk, or gives it another table. What the array has
// the kernel may show on the disk as well: such partitions have the GUIDs of
// those under a table that the attempt made.
func (c *compare) onlyMirror(b *Disk, array string) bool {
	own := map[string]bool{}
	for i := range c.now.Things {
		t := &c.now.Things[i]
		if part := id(t.Place, IDPartition); part != "" && slices.ContainsFunc(t.On, func(k string) bool {
			on, under := c.x.disk[k], c.x.thing[k]
			return on != nil && c.gave(on.Table) || under != nil && under.Kind == KindArray && c.gave(id(under.Contents, IDFS))
		}) {
			own[part] = true
		}
	}
	return !slices.ContainsFunc(c.now.Things, func(t Thing) bool {
		switch {
		case t.Role == RoleEmpty:
			return false
		case t.Kind == KindArray && id(t.Contents, IDArray) == array:
			return t.Holds != HoldsBytes && !c.gave(id(t.Contents, IDFS))
		}
		return slices.Contains(t.On, b.Key) && t.Kind != KindWholeDisk && !own[id(t.Place, IDPartition)]
	})
}

// given says whether the earlier attempt made the disk's partition table,
// or the mirror that the whole disk is a part of: then it is one of the
// disks that the attempt wrote to, whatever is on it now.
func (c *compare) given(b *Disk) bool { return c.gave(b.Table) || c.gave(c.mirrors[b.Key]) }

// gave says whether a partition table or an array has a GUID that the
// earlier attempt gave. That of an array has no dashes.
func (c *compare) gave(uuid string) bool {
	return c.half != nil && uuid != "" && slices.ContainsFunc(c.half.Tables, func(t string) bool { return strings.EqualFold(t, uuid) || hexOnly(t) == uuid })
}

// wroteTo says whether a disk is one that the earlier attempt wrote to. One
// without a serial number and a WWID is known by the table that it was
// given; without that it has to be one of no more disks of its size than
// the attempt wrote to: of more, nobody can tell which are its own.
func (c *compare) wroteTo(b *Disk) bool {
	if known(b.IDs) {
		return slices.ContainsFunc(c.half.Disks, func(r DiskRef) bool { return r.Size == b.Size && sameIDs(r.IDs, b.IDs) })
	}
	wrote, here, _ := c.attempted(b.Size)
	return wrote > 0 && (c.given(b) || here <= wrote)
}

// attempted counts the disks of a size without a serial number and a WWID:
// those that the earlier attempt wrote to, those that are here, and of
// these the ones with a table that the attempt gave.
func (c *compare) attempted(size int64) (wrote, here, given int) {
	if c.half == nil {
		return 0, 0, 0
	}
	for i := range c.half.Disks {
		if r := &c.half.Disks[i]; r.Size == size && !known(r.IDs) {
			wrote++
		}
	}
	for i := range c.now.Disks {
		if b := &c.now.Disks[i]; b.Size == size && !known(b.IDs) {
			here++
			if c.given(b) {
				given++
			}
		}
	}
	return wrote, here, given
}

func (c *compare) onWritten(t *Thing) bool { return len(c.written(t)) > 0 }

// lost says whether a thing is lost with the disks that are written to, or
// may be: where nobody can tell on which disk it lies, only what was to stay
// is taken to be on a disk that stays.
func (c *compare) lost(t *Thing) bool {
	return c.onWritten(t) || c.x.astray(t) && !c.isKept(t)
}

// --- things --------------------------------------------------------------

// names are what a thing is known by: frame is the identity of a volume,
// container or array itself, inner that of what is in it: the UUID of a
// file system, of a container, of a physical volume, or of the array that
// it is a member of. A volume that was formatted again has the same frame
// and another inner.
type names struct{ frame, inner Identity }

func namesOf(kind string, contents []Identity) names {
	var n names
	want := ""
	switch kind {
	case KindVolume, KindSnapshot:
		want = IDVolume
	case KindContainer:
		want = IDLUKS
	case KindArray:
		want = IDArray
	}
	if v := id(contents, want); v != "" {
		n.frame = Identity{want, v}
	}
	for _, k := range [...]string{IDFS, IDLUKS, IDPV, IDArray} {
		if v := id(contents, k); v != "" && k != want {
			n.inner = Identity{k, v}
			break
		}
	}
	return n
}

// findTwice finds the contents that are in two places of one server: a
// copy of a disk or of a volume. The members of an array and of a ZFS pool,
// the disks of a btrfs, and snapshots have the same one by their nature;
// those with a snapshot are noted apart.
func (c *compare) findTwice() {
	type content struct {
		is  Identity
		dev string
	}
	count := func() func(kind, holds string, contents []Identity) {
		seen, all := map[content]bool{}, map[content]bool{}
		return func(kind, holds string, contents []Identity) {
			i := content{is: namesOf(kind, contents).inner}
			if i.is.Kind == "" || i.is.Kind == IDArray || holds == "zfs_member" {
				return
			}
			if holds == "btrfs" {
				i.dev = id(contents, IDBtrfsDevice)
			}
			if all[i] {
				c.copied[i.is] = true
			}
			all[i] = true
			if kind == KindSnapshot {
				return
			}
			if seen[i] {
				c.twice[i.is] = true
			}
			seen[i] = true
		}
	}
	here, then := count(), count()
	for i := range c.now.Things {
		t := &c.now.Things[i]
		here(t.Kind, t.Holds, t.Contents)
	}
	for i := range c.d.Gone {
		then(c.d.Gone[i].Kind, c.d.Gone[i].Holds, c.d.Gone[i].Contents)
	}
	for i := range c.d.Stays {
		// one file system of which a part goes is in both lists
		if it := &c.d.Stays[i]; !c.d.inPart(it) {
			then(it.Kind, it.Holds, it.Contents)
		}
	}
}

// cover is how the decision covers a thing.
type cover struct {
	ok bool
	// item is what it was found as; nil when nothing in it can be lost.
	item *Item
	// inside says that the item was closed when it was decided: what lies
	// on it goes with it.
	inside bool
	// was is, of a thing that is not covered, what was listed in its
	// place.
	was *Item
}

func (c *compare) coverOf(t *Thing) *cover {
	if v, ok := c.covers[t.Key]; ok {
		return v
	}
	c.covers[t.Key] = &cover{} // a survey whose things lie on each other ends here
	v := c.findCover(t)
	c.covers[t.Key] = v
	return v
}

func (c *compare) findCover(t *Thing) *cover {
	if t.Role == RoleSwap || t.Role == RoleEmpty && (t.Kind == KindPartition || t.Kind == KindWholeDisk) {
		return &cover{ok: true}
	}
	if on := c.written(t); len(on) > 0 && !slices.ContainsFunc(on, func(k string) bool { return !c.left[k] }) {
		return &cover{ok: true}
	}
	me := namesOf(t.Kind, t.Contents)
	f, in := me.frame, me.inner

	// the same contents, anywhere
	var best *Item
	most := -1
	for i := range c.d.Gone {
		it := &c.d.Gone[i]
		if in.Kind == "" || c.items[i].inner != in || c.twice[in] && !c.sameDisks(it, t) {
			continue
		}
		n := 0
		if f.Kind != "" && c.items[i].frame == f {
			n += 4
		}
		if it.Kind == t.Kind {
			n += 2
		}
		if c.samePlace(it, t) {
			n++
		}
		if n > most {
			best, most = it, n
		}
	}
	if best != nil {
		return &cover{ok: true, item: best, inside: best.Closed}
	}

	// the same volume, container or array, or the same place
	var was *Item
	for i := range c.d.Gone {
		it := &c.d.Gone[i]
		same := f.Kind != "" && c.items[i].frame == f
		if !same && !(f.Kind == "" && c.samePlace(it, t)) {
			continue
		}
		open := it.Closed && it.Holds == HoldsBytes
		switch {
		case same && (open || t.Inactive || t.Role == RoleEmpty):
			return &cover{ok: true, item: it, inside: open}
		case it.Holds == t.Holds && (in.Kind == "" || c.items[i].inner.Kind == ""):
			// unknown bytes as before, or a file system without a UUID
			return &cover{ok: true, item: it, inside: it.Closed}
		}
		was = it
	}

	// what was closed then is open now
	for i := range c.d.Gone {
		it := &c.d.Gone[i]
		if it.Closed && f.Kind != "" && f.Kind != IDVolume && c.items[i].inner == f {
			return &cover{ok: true, item: it, inside: true}
		}
	}
	// a device of the kernel that has no name of its own
	if f.Kind == "" && in.Kind == "" && len(t.Place) == 0 {
		for i := range c.d.Gone {
			if it := &c.d.Gone[i]; c.items[i] == me && len(it.Place) == 0 && it.Kind == t.Kind && it.Holds == t.Holds && it.Size == t.Size && c.sameDisks(it, t) {
				return &cover{ok: true, item: it, inside: it.Closed}
			}
		}
	}
	if was == nil && len(t.On) > 0 {
		var under *cover
		for _, k := range t.On {
			o := c.x.thing[k]
			if o == nil {
				return &cover{}
			}
			if under = c.coverOf(o); !under.ok || !under.inside {
				return &cover{}
			}
		}
		return &cover{ok: true, item: under.item, inside: true}
	}
	return &cover{was: was}
}

// written are the disks under a thing that are written to.
func (c *compare) written(t *Thing) []string {
	out, ok := c.on[t.Key]
	if !ok {
		for _, k := range c.x.disks(t.Key) {
			if c.use[k] != "" {
				out = append(out, k)
			}
		}
		c.on[t.Key] = out
	}
	return out
}

// sameDisks says whether a thing lies on the disks that an item lay on.
func (c *compare) sameDisks(it *Item, t *Thing) bool {
	on := c.written(t)
	if len(on) == 0 {
		on = c.x.disks(t.Key)
	}
	lay := c.lay[it]
	if lay == nil {
		lay = map[string]bool{}
		for _, old := range it.Disks {
			lay[cmp.Or(c.at[old], old)] = true
		}
		c.lay[it] = lay
	}
	return !slices.ContainsFunc(on, func(k string) bool { return !lay[k] })
}

// samePlace says whether a partition or a whole disk is where an item was.
func (c *compare) samePlace(it *Item, t *Thing) bool {
	if v := id(t.Place, IDPartition); v != "" && v == id(it.Place, IDPartition) && (c.sameDisks(it, t) || c.parts[v] < 2) {
		return true
	}
	disk, sector, ok := strings.Cut(id(it.Place, IDStart), ":")
	if at := c.at[disk]; at != "" {
		disk = at
	}
	return ok && id(t.Place, IDStart) == disk+":"+sector
}

// things compares everything on the disks that are written to.
func (c *compare) things() {
	if c.d.counted() {
		n, before := max(c.now.TooMany, len(c.now.Things)), c.d.Gone[0].Count
		if n > before {
			c.differ(DiffNewThing, "", "%d partitions, volumes and arrays are there now; there were %d when this was decided", n, before)
		}
		return
	}
	if c.now.TooMany > 0 {
		c.differ(DiffNewThing, "", "%s. When this was decided, %d were listed", c.now.Sentence(), len(c.d.Gone)+len(c.d.Stays))
		return
	}
	c.unlisted()
	unread := map[string]bool{}
	for _, n := range c.now.Notes {
		if n.Code == NoteUnread {
			unread[n.Key] = true
		}
	}
	for i := range c.now.Things {
		t := &c.now.Things[i]
		if !c.lost(t) {
			continue
		}
		v := c.coverOf(t)
		switch {
		case !v.ok && v.was == nil && c.x.astray(t):
			c.differ(DiffNewThing, t.Key, "%s (%s) is new, and nobody can tell on which disk it lies. It may be lost", c.x.name(t), c.sizeText(t))
		case !v.ok && t.Holds == HoldsBytes && unread[t.Key]:
			names := list(c.x.diskNames(c.x.disks(t.Key)))
			if t.Kind == KindWholeDisk {
				c.differ(DiffUnread, t.Key, "nothing could be read from %s: it may be failing", names)
			} else {
				c.differ(DiffUnread, t.Key, "%s could not be read: %s may be failing", bare(t.Name), names)
			}
		case !v.ok && v.was != nil:
			c.differ(DiffOtherContents, t.Key, "%s holds something else than when this was decided: %s; it was %s", bare(t.Name), contentText(t.Holds, t.Label, t.Role == RoleEmpty),
				contentText(v.was.Holds, "", v.was.Role == RoleEmpty))
		case !v.ok && c.isKept(t):
			c.differ(DiffNewThing, t.Key, "%s (%s) was to stay, and lies on %s now. It would be lost", shortName(t), c.sizeText(t), list(c.x.diskNames(c.written(t))))
		case !v.ok:
			c.differ(DiffNewThing, t.Key, "%s (%s) is new. It would be lost", c.x.name(t), c.sizeText(t))
		case v.item != nil:
			c.change(t, v)
		}
	}
}

// change compares a covered thing with what it was: how much it holds,
// whether it is in use, and the data folders on the root of a system.
func (c *compare) change(t *Thing, v *cover) {
	it := v.item
	name := bare(t.Name)
	if !v.inside && it.Used >= 0 && t.Used > it.Used {
		if more := t.Used - it.Used; more > growthMost || more > growthFree && more > it.Used/4 {
			c.differ(DiffGrew, t.Key, "%s holds %s now; it was %s", name, bytesText(t.Used), bytesText(it.Used))
		}
	}
	if c.now.From == FromRunning && t.Mounted && !it.Mounted {
		c.differ(DiffInUse, t.Key, "%s is mounted now; nobody used it when this was decided", name)
	}
	if v.inside {
		return
	}
	for _, f := range t.Folders {
		if f.Data && !slices.Contains(it.Folders, f.Path) {
			size := "size not known"
			if f.Size >= 0 {
				size = bytesText(f.Size)
			}
			c.differ(DiffNewThing, t.Key, "%s (%s) on %s is new. It would be lost", bare(f.Path), size, name)
		}
	}
}

// unlisted is for volumes of LVM that the look could not list, all of them
// or those of one physical volume: they may be new.
func (c *compare) unlisted() {
	all := c.now.noted(NoteUnlisted)
	for i := range c.now.Things {
		t := &c.now.Things[i]
		if t.Holds != "LVM2_member" || !all && !t.shut() || !c.onWritten(t) {
			continue
		}
		if v := c.coverOf(t); v.ok && v.item != nil && !v.inside {
			c.differ(DiffUnread, t.Key, "the volumes of LVM on %s could not be listed: there may be more than were decided about", list(c.x.diskNames(c.x.disks(t.Key))))
		}
	}
}

// noted says whether the survey has a note with the code.
func (s *Survey) noted(code string) bool {
	return slices.ContainsFunc(s.Notes, func(n Note) bool { return n.Code == code })
}

// isKept says whether a thing is one that was to stay.
func (c *compare) isKept(t *Thing) bool {
	return slices.ContainsFunc(c.d.Stays, func(it Item) bool { return alike(&it, t) >= 2 && !c.twice[namesOf(t.Kind, t.Contents).inner] })
}

func (c *compare) sizeText(t *Thing) string {
	text := bytesText(t.Size)
	if t.Kind == KindPartition || t.Kind == KindWholeDisk {
		text = contentText(t.Holds, "", t.Role == RoleEmpty) + ", " + text
	}
	return text
}

// contentText says what is in a thing.
func contentText(holds, label string, empty bool) string {
	switch {
	case empty:
		return "nothing"
	case holds == HoldsBytes || holds == "":
		return "bytes nobody can name"
	case holds == "LVM2_member":
		return "a part of a volume group"
	case holds == "linux_raid_member":
		return "a part of an array"
	case holds == "crypto_LUKS":
		return "an encrypted container"
	}
	text := bare(holds)
	if label != "" {
		text += " " + quote(label)
	}
	return text
}

// word compares the server's word with what a decision without a look
// allows. Disks that an earlier attempt left do not count.
func (c *compare) word() {
	if c.d.Allow == AllowAnything {
		return
	}
	counts := func(d *Disk) bool { return c.use[d.Key] != "" && !c.left[d.Key] }
	if !slices.ContainsFunc(c.now.Disks, func(d Disk) bool { return counts(&d) }) {
		return
	}
	w := HasData
	if c.now.TooMany == 0 {
		w = c.now.withAstray(c.x, c.now.wordOf(c.x, counts))
	}
	if w == Blank || w == OldSystem && c.d.Allow == AllowOldSystem {
		return
	}
	only := "it is blank"
	if c.d.Allow == AllowOldSystem {
		only = "it is blank or has an old system and nothing else"
	}
	has := map[string]string{HasData: "it has data", OldSystem: "it has an old system"}[w]
	if has == "" {
		has = "nobody can tell what is on it"
	}
	c.differ(DiffNotBlank, "", "the server was to be installed only if %s, and %s: %s", only, has, c.now.Sentence())
}

// groups finds what only works as a whole and would go in part.
func (c *compare) groups() {
	part := func(keys []string, key, name string) {
		var gone, stays []string
		for _, k := range keys {
			if c.use[k] != "" {
				gone = append(gone, k)
			} else {
				stays = append(stays, k)
			}
		}
		if len(gone) > 0 && len(stays) > 0 {
			c.differ(DiffNeeds, key, "%s needs its part on %s, which would be erased, and its part on %s stays", name, list(c.x.diskNames(gone)), list(c.x.diskNames(stays)))
		}
	}
	covered := map[string]bool{}
	for i := range c.now.Groups {
		g := &c.now.Groups[i]
		key := ""
		if len(g.Members) > 0 {
			key = g.Members[0]
		}
		part(g.Disks, key, quote(g.Name))
		for _, k := range g.Members {
			covered[k] = true
		}
	}
	for i := range c.now.Things {
		if t := &c.now.Things[i]; !covered[t.Key] {
			part(c.x.disks(t.Key), t.Key, c.x.name(t))
		}
	}
}

// needs finds what stays and needs something that goes.
func (c *compare) needs() {
	for i := range c.now.Things {
		t := &c.now.Things[i]
		if len(t.Needs) == 0 || c.lost(t) {
			continue
		}
		// its loss was said: it is listed as gone
		said := c.d.Allow == AllowAnything || slices.ContainsFunc(c.d.Gone, func(it Item) bool { return alike(&it, t) >= 2 })
		for _, k := range t.Needs {
			n := c.x.thing[k]
			if n == nil || !c.lost(n) {
				continue
			}
			switch what, on := need(t, n), c.written(n); {
			case what == needKey && said:
			case len(on) == 0:
				c.differ(DiffNeeds, t.Key, "%s needs %s, and nobody can tell on which disk that lies: it may be erased", c.x.name(t), what)
			default:
				c.differ(DiffNeeds, t.Key, "%s needs %s on %s, which would be erased", c.x.name(t), what, list(c.x.diskNames(on)))
			}
		}
	}
}

// alike says how surely a thing is an item again: 0 for not at all, 1 for
// something of the same kind and size at the same place on some disk, and
// more for each identity that is the same.
func alike(it *Item, t *Thing) int {
	n, a, b := 0, namesOf(t.Kind, t.Contents), namesOf(it.Kind, it.Contents)
	if a.inner.Kind != "" && a.inner == b.inner {
		n += 2
	}
	if a.frame.Kind != "" && a.frame == b.frame {
		n += 2
	}
	if v := id(t.Place, IDPartition); v != "" && v == id(it.Place, IDPartition) {
		n += 2
	}
	if t.Kind != it.Kind || t.Size != it.Size {
		return n
	}
	_, at, _ := strings.Cut(id(t.Place, IDStart), ":")
	_, was, _ := strings.Cut(id(it.Place, IDStart), ":")
	if at != "" && at == was && (n > 0 || len(it.Contents) == 0 && id(it.Place, IDPartition) == "") {
		n++
	}
	return n
}

// kept finds what was to stay and is not among the things that may be it.
// Each thing is found once, so that a copy does not stand for what it was
// copied from.
func (c *compare) kept(may func(t *Thing) bool) {
	if c.now.TooMany > 0 {
		if len(c.d.Stays) > 0 {
			c.differ(DiffUnread, "", "%s: what was to stay cannot be found among them", c.now.Sentence())
		}
		return
	}
	here := make([]*Thing, 0, len(c.now.Things))
	for j := range c.now.Things {
		if t := &c.now.Things[j]; may(t) {
			here = append(here, t)
		}
	}
	type pair struct{ item, thing, like int }
	var pairs []pair
	for i := range c.d.Stays {
		for j, t := range here {
			if n := alike(&c.d.Stays[i], t); n > 0 {
				pairs = append(pairs, pair{i, j, n})
			}
		}
	}
	// the surest first
	slices.SortStableFunc(pairs, func(a, b pair) int { return b.like - a.like })
	found, taken := map[int]bool{}, map[int]bool{}
	for _, p := range pairs {
		if !found[p.item] && !taken[p.thing] {
			found[p.item], taken[p.thing] = true, true
		}
	}
	unseen, inside := map[int]bool{}, map[Identity]bool{}
	for i := range c.d.Stays {
		if it := &c.d.Stays[i]; !found[i] && c.unseen(it) {
			unseen[i] = true
			for _, v := range it.Contents {
				inside[v] = v.Kind != IDGroup
			}
		}
	}
	for i := range c.d.Stays {
		it := &c.d.Stays[i]
		// what lies in something that nobody can see now is unseen as well
		if found[i] || unseen[i] || slices.ContainsFunc(it.Under, func(v Identity) bool { return inside[v] }) {
			continue
		}
		if slices.ContainsFunc(c.now.Things, func(t Thing) bool { return !may(&t) && !c.coverOf(&t).ok && alike(it, &t) >= 2 }) {
			continue // it lies on a disk that is written to: said already
		}
		key := ""
		if len(it.Disks) > 0 {
			key = it.Disks[0]
		}
		c.differ(DiffMissing, key, "%s was to stay, and it is not there", it.Name)
	}
}

// unseen says whether an item lies in something that is here and closed
// now, so that nobody can see whether it is there. A device that somebody
// made with the kernel's device mapper, or a cache, has no identity that
// LVM, an array or LUKS keeps: it is there only while a program makes it,
// and counts as unseen while all that it lay on is here. So does a LUKS
// container whose header is not on what it lies on, while the header is
// here too: nothing on the disk of its data names it.
func (c *compare) unseen(it *Item) bool {
	unlisted := c.now.noted(NoteUnlisted)
	here := map[Identity]bool{}
	for i := range c.now.Things {
		t := &c.now.Things[i]
		for _, v := range t.Contents {
			here[v] = true
			if (t.shut() || unlisted && t.Holds == "LVM2_member") && slices.Contains(it.Under, v) {
				return true
			}
		}
		for _, v := range t.Place {
			here[v] = true
		}
	}
	frame := namesOf(it.Kind, it.Contents).frame
	made := (it.Kind == KindVolume || it.Kind == KindContainer) && frame.Kind == ""
	if it.Kind == KindContainer && frame.Kind == IDLUKS && !slices.Contains(it.Under, frame) {
		// its header is elsewhere: on something that was to stay as well, and
		// that has to be here then, or in a file
		made = here[frame] || !slices.ContainsFunc(c.d.Stays, func(o Item) bool { return o.Kind != KindContainer && slices.Contains(o.Contents, frame) })
	}
	return made && len(it.Under) > 0 && !slices.ContainsFunc(it.Under, func(v Identity) bool { return !here[v] })
}
