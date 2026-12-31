// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// WayKeep (Decision.Way, Wish.Way): the old root is formatted and the new
// system put there; every other partition and volume stays, and is mounted
// where the old system's fstab has it. No partition table is written.
const WayKeep = "keep"

// Keep is the part of a decision that only the way keep has.
type Keep struct {
	// Root is the file system that the old root is on.
	Root Item `json:"root"`
	// Subvol is the subvolume that the old root is, on a btrfs: only that
	// is replaced.
	Subvol string `json:"subvol,omitempty"`
	// KeepRoot says that the old system's files go to /old-root-DATE, and
	// that the root is not formatted.
	KeepRoot bool `json:"keep_root"`
	// Format are further volumes to format, each with the place where the
	// old fstab mounts it (Item.At).
	Format []Item `json:"format"`
	// Mounts are what stays and where it is expected afterwards.
	Mounts []Mount `json:"mounts"`
}

// Mount is something that stays, and where the new system mounts it.
type Mount struct {
	// ID is an identity of the one of Decision.Stays that is meant.
	ID Identity `json:"id"`
	// At is the place in the new system; Was the one in the old system,
	// where that was another: /var is found at /var.old.
	At  string `json:"at"`
	Was string `json:"was,omitempty"`
	// Needs is unlock when somebody has to give the passphrase before it
	// can be mounted; empty otherwise.
	Needs string `json:"needs,omitempty"`
}

// NeedsUnlock is Mount.Needs of an encrypted volume without a key file.
const NeedsUnlock = "unlock"

// KeepWish is what a form asks for with the way keep.
type KeepWish struct {
	// Root is the key of the thing with the old root; empty for the one
	// old system that the survey shows.
	Root string `json:"root,omitempty"`
	// KeepRoot keeps the old system's files, in /old-root-DATE.
	KeepRoot bool `json:"keep_root,omitempty"`
	// Format are the keys of further things to format.
	Format []string `json:"format,omitempty"`
}

// Needs is what the system that is to be installed asks of a decision. A
// decision does not depend on it; whether one can be made does.
type Needs struct {
	// OS is the image (ubuntu-24.04), Family its kind as
	// pkg/profile's Family says it: image, nixos, freebsd or talos. Talos
	// takes one disk, or two where Mirror is set: more with the use system
	// is a problem of the way disks.
	OS     string `json:"os,omitempty"`
	Family string `json:"family,omitempty"`
	// Unpacked is the size of the unpacked system in bytes: unpacked_mb
	// of the image's manifest, times 1<<20; 0 when it is not known. Only
	// where it is known can a plan say that the old root is too small.
	Unpacked int64 `json:"unpacked,omitempty"`
	// Mirror says that the program knows Talos on two disks of one size as
	// a mirror, and installs it so: pkg/install's TalosMirror. It is for
	// the way disks and for no other system.
	Mirror bool `json:"mirror,omitempty"`
}

// The codes of warnings of the way keep.
const (
	// WarnNoBackup: keeping data is none.
	WarnNoBackup = "no-backup"
	// WarnLost: data on the old root goes with it.
	WarnLost = "lost"
	// WarnMoved: something that stays is found at another place.
	WarnMoved = "moved"
	// WarnNotMounted: something stays, and the new system does not mount
	// it, or that cannot be told.
	WarnNotMounted = "not-mounted"
	// WarnKeyKept: a key file of the old root comes along.
	WarnKeyKept = "key-kept"
	// WarnRoom: how much of the old root's room the new system needs.
	WarnRoom = "room"
	// WarnHome: the new system's users get their folders on a volume that
	// stays.
	WarnHome = "home"
)

// NoKeep says why the system cannot replace another one in its partitions,
// as a problem of the way keep says it; empty for one that can.
func (n Needs) NoKeep() string {
	if name := n.noKeep(); name != "" {
		return name + " cannot be put into existing partitions yet: choose disk by disk"
	}
	return ""
}

// talos is the name of the system that takes one whole disk, or two as a
// mirror (oneDisk).
const talos = "Talos"

// noKeep is the name of a system that cannot be put into existing
// partitions; empty for one that can.
func (n Needs) noKeep() string {
	switch {
	case n.Family == "nixos" || strings.HasPrefix(n.OS, "nixos"):
		return "NixOS"
	case n.Family == "talos" || strings.HasPrefix(n.OS, "talos"):
		return talos
	case n.Family == "freebsd" || strings.HasPrefix(n.OS, "freebsd"):
		return "FreeBSD"
	case n.Family == "arch" || strings.HasPrefix(n.OS, "archlinux"):
		return "Arch Linux"
	case strings.HasPrefix(n.OS, "cachyos"):
		return "CachyOS"
	case n.Family != "" && n.Family != "image":
		return cut(clean(n.Family, maxQuoted), maxQuoted)
	}
	return ""
}

// DecideFor makes a decision as Decide does, for a system that is to be
// installed: where that cannot be put there in the way that is wished, the
// plan says so.
func (s *Survey) DecideFor(w Wish, n Needs) (*Decision, *Plan) {
	p := &Plan{Disks: []PlanDisk{}, Gone: []Item{}, Stays: []Item{}, Problems: []Problem{}, Warnings: []Note{}}
	m := &maker{s: s, w: w, plan: p, use: map[string]string{}, field: map[string]string{}, target: n}
	m.make()
	if len(p.Problems) > 0 {
		return nil, p
	}
	return m.d, p
}

const (
	// smallBoot is the size below which the installer leaves an old /boot
	// alone, spareRoom what has to stay free beside the new system where
	// the old one's files stay.
	smallBoot = 300 << 20
	spareRoom = 1 << 30
	// espAt is where the new system mounts the EFI system partition.
	espAt = "/boot/efi"
)

var (
	// ownPlace are the folders that a new system has its own of, asidePlace
	// those where a volume of the old one is set aside.
	ownPlace   = regexp.MustCompile(`^/(usr|bin|sbin|lib|lib32|lib64|libx32|etc|dev|proc|sys|run)(/|$)`)
	localPlace = regexp.MustCompile(`^/usr/local(/|$)`)
	homePlace  = regexp.MustCompile(`^/(home|root)(/|$)`)
	asidePlace = map[string]bool{"/var": true, "/var/lib": true, "/var/cache": true}
	espPlace   = map[string]bool{espAt: true, "/efi": true}
	// rootTypes are the file systems that the installer puts a root on,
	// formatTypes those that it makes.
	rootTypes   = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true}
	formatTypes = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "vfat": true}
)

func extFS(s string) bool { return s == "ext2" || s == "ext3" || s == "ext4" }

// otherType says whether an fstab names another file system than the one
// that is there. The kernel's ext4 mounts ext2 and ext3 too.
func otherType(says, holds string) bool {
	return formatTypes[says] && says != holds && !(extFS(says) && extFS(holds))
}

// oneFS says whether two things are one file system: the same thing, or
// disks of one btrfs.
func oneFS(a, b *Thing) bool {
	return a == b || a.Holds == "btrfs" && b.Holds == "btrfs" && id(a.Contents, IDFS) != "" && id(a.Contents, IDFS) == id(b.Contents, IDFS)
}

// below are the keys of some things and of all that they lie on.
func (x *lookup) below(keys []string) map[string]bool {
	out := map[string]bool{}
	var down func(k string)
	down = func(k string) {
		if t := x.thing[k]; t != nil && !out[k] {
			out[k] = true
			for _, o := range t.On {
				down(o)
			}
		}
	}
	for _, k := range keys {
		down(k)
	}
	return out
}

// inCrypt says whether a thing is encrypted or lies on something that is.
func (x *lookup) inCrypt(t *Thing) bool {
	for k := range x.below([]string{t.Key}) {
		if o := x.thing[k]; o.Kind == KindContainer || o.Holds == "crypto_LUKS" {
			return true
		}
	}
	return false
}

// lacking says which of the groups that some things are a part of, or lie
// on, are not whole.
func (x *lookup) lacking(s *Survey, keys []string) []string {
	under := x.below(keys)
	var out []string
	for i := range s.Groups {
		g := &s.Groups[i]
		if g.Missing > 0 && slices.ContainsFunc(g.Members, func(k string) bool { return under[k] }) {
			is := "are"
			if g.Missing == 1 {
				is = "is"
			}
			out = append(out, fmt.Sprintf("%d of %d disks of %s %s missing", g.Missing, len(g.Disks)+g.Missing, quote(g.Name), is))
		}
	}
	return out
}

// robbed says which things that stay need something that goes: the header
// of their encryption or their journal, or their key file where nobody
// carries that over. root are the keys of the old root, whose key files
// come along, and goes those of all that is formatted or replaced. What
// lies where nobody can tell may go as well, so it does not count as
// something that stays, and is missed by what does.
func (x *lookup) robbed(s *Survey, root, goes map[string]bool, say func(t, n *Thing, what string)) {
	for i := range s.Things {
		t := &s.Things[i]
		if goes[t.Key] || x.astray(t) {
			continue
		}
		for _, k := range t.Needs {
			if n := x.thing[k]; n != nil && (goes[k] || root[k] || x.astray(n)) {
				say(t, n, need(t, n))
			}
		}
	}
}

// keeper makes the decision of the way keep.
type keeper struct {
	*maker
	k    *Keep
	y    *System
	root *Thing
	boot *Thing
	esp  *Thing
	// roots are the keys of the old root: more than one for a btrfs over
	// several disks. formatted are those of what is made anew now, scratch
	// those of what each start makes anew.
	roots, formatted, scratch map[string]bool
	at                        map[string]string // where the old system has what goes
	mounts                    []keptMount
	live                      []string // the keys of all that the new system uses
}

type keptMount struct {
	t *Thing
	Mount
}

func (m *maker) keep() {
	s := m.s
	if len(m.w.Disks)+len(m.w.Volumes) > 0 {
		m.problem("disks", "", "uses of single disks belong to the way disks, and volumes to erase to the way erase")
	}
	if why := m.target.NoKeep(); why != "" {
		m.problem("way", "", "%s", why)
	}
	if s.TooMany > 0 {
		m.problem("way", "", "%s. Erase everything, or leave the server alone", s.Sentence())
	}
	if len(m.plan.Problems) > 0 {
		return
	}
	w := m.w.Keep
	if w == nil {
		w = &KeepWish{}
	}
	r := &keeper{maker: m, k: &Keep{KeepRoot: w.KeepRoot, Format: []Item{}, Mounts: []Mount{}},
		roots: map[string]bool{}, formatted: map[string]bool{}, scratch: map[string]bool{}, at: map[string]string{}}
	if r.oldSystem(w.Root); r.root == nil {
		return
	}
	r.table()
	r.loader()
	r.format(w.Format)
	if len(m.plan.Problems) > 0 {
		return
	}
	r.whole()
	r.write()
	if len(m.plan.Problems) > 0 {
		return
	}
	r.lists()
	if text, err := json.Marshal(m.d); err == nil && len(text) > MaxDecision {
		m.problem("way", "", "%d partitions, volumes and arrays: too many to list. Erase everything, or leave the server alone", len(s.Things))
		return
	}
	m.plan.Gone, m.plan.Stays = m.d.Gone, m.d.Stays
	c := m.d.compare(s, nil)
	c.findDisks()
	for _, x := range c.out {
		m.problem("", x.Key, "%s", x.Text)
	}
	r.say()
}

// oldSystem finds the system that is replaced: the one that is wished, or
// the only one. A copy of a system has an fstab that names another root.
func (r *keeper) oldSystem(wish string) {
	var all, own []*System
	for i := range r.s.Systems {
		y := &r.s.Systems[i]
		t := r.x.thing[y.Root]
		if wish != "" {
			if t != nil && y.Root == wish {
				all = append(all, y)
			}
			continue
		}
		if t == nil || slices.ContainsFunc(r.x.disks(t.Key), func(k string) bool { return r.x.disk[k].Kind == DiskUSB }) {
			continue
		}
		all = append(all, y)
		if slices.ContainsFunc(y.Mounts, func(l SystemMount) bool { o := r.x.thing[l.Thing]; return l.At == "/" && o != nil && oneFS(o, t) }) {
			own = append(own, y)
		}
	}
	if len(all) > 1 && len(own) == 1 {
		all = own
	}
	switch {
	case wish != "" && r.x.thing[wish] == nil:
		r.problem("keep.root", "", "nothing on the server has the key %q", cut(clean(wish, maxQuoted), maxQuoted))
		return
	case wish != "" && len(all) == 0:
		r.problem("keep.root", wish, "no old system was found on %s", r.x.name(r.x.thing[wish]))
		return
	case len(all) == 0:
		r.unfound()
		return
	case len(all) > 1:
		n := strconv.Itoa(len(all))
		if n == "2" {
			n = "two"
		}
		r.problem("keep.root", "", "%s old systems: pick the one to replace", n)
		return
	}
	r.y = all[0]
	t := r.x.thing[r.y.Root]
	switch {
	case r.x.astray(t):
		r.problem("way", t.Key, "nobody can tell on which disk the old root lies: ump cannot replace such a system and keep the rest")
		return
	case r.x.inCrypt(t):
		r.problem("way", t.Key, "the old root is encrypted: ump cannot replace such a system and keep the rest yet. Choose disk by disk")
		return
	case !rootTypes[t.Holds]:
		r.problem("way", t.Key, "the old root is on %s: ump replaces a system on ext4, xfs or btrfs only. Choose disk by disk", contentText(t.Holds, "", false))
		return
	}
	if wish == "" {
		for _, l := range r.y.Mounts {
			if o := r.x.thing[l.Thing]; l.At == "/" && o != nil && !l.Several && !oneFS(o, t) {
				r.problem("keep.root", t.Key, "the old system on %s has %s as its root by its own fstab: it is a copy, or the other one is the system. Pick the one to replace", r.x.name(t), r.x.name(o))
				return
			}
		}
	}
	r.root, r.k.Subvol = t, r.y.Subvol
	for i := range r.s.Things {
		if o := &r.s.Things[i]; oneFS(o, t) {
			r.roots[o.Key] = true
			if r.k.Subvol == "" && !r.k.KeepRoot {
				r.formatted[o.Key] = true
			}
		}
	}
	r.live = append(r.live, t.Key)
	switch {
	case len(r.roots) > 1 && len(r.formatted) > 0:
		r.problem("way", t.Key, "the old root is a btrfs over %d disks: it cannot be formatted on one of them. Keep the old system's files, or choose disk by disk", len(r.roots))
	case r.k.Subvol != "" && !slices.ContainsFunc(r.y.Mounts, func(l SystemMount) bool { return l.At == "/" && l.Subvol != "" }):
		r.problem("way", t.Key, "the old root is the subvolume %s, and its fstab does not say so: the installer does not replace such a system", bare(r.k.Subvol))
	}
}

// unfound says why there is no old system to replace.
func (r *keeper) unfound() {
	for _, y := range r.s.Systems {
		if y.Running && y.Root == "" {
			r.problem("way", "", "the survey could not read the old system: which of the disks its root is on was not found")
			return
		}
	}
	for _, n := range r.s.Notes {
		switch n.Code {
		case NoteNotRoot:
			r.problem("way", "", "the survey could not read the old system (not root)")
			return
		case NoteTool:
			r.problem("way", n.Key, "the survey could not read the old system (it looked from a system that lacks a program for that: %s)", n.Text)
			return
		case NoteUnread, NoteLimit, NoteUnlisted:
			r.problem("way", n.Key, "the survey could not read the old system (%s)", n.Text)
			return
		case NoteLocked:
			r.problem("way", n.Key, "no old system was found; %s", n.Text)
			return
		}
	}
	r.problem("way", "", "no old system was found")
}

// table goes through the old system's fstab: what is formatted, what stays
// and where it is mounted, and what the new system does not mount.
func (r *keeper) table() {
	uefi := r.s.Firmware == "uefi"
	users := map[*Thing]int{}
	for _, l := range r.y.Mounts {
		if t := r.x.thing[l.Thing]; t != nil {
			users[t]++
		}
	}
	for _, name := range r.y.ScratchNames {
		r.problem("way", "", "the old system makes %s anew at each start, and which device that is cannot be told from here: look at the server while its own system runs, or name it by PARTUUID= in its crypttab", bare(name))
	}
	for _, k := range r.y.Scratch {
		if !r.roots[k] {
			r.scratch[k] = true
		}
	}
	for _, l := range r.y.Mounts {
		t := r.x.thing[l.Thing]
		switch {
		case l.At == "/":
		case l.Several:
			r.problem("way", l.Thing, "the old fstab's name for %s fits several partitions or volumes: the installer does not guess which one is meant. Name it by its UUID there", bare(l.At))
		case t == nil && l.At == "/boot":
			r.problem("way", "", "the old system has %s at /boot, and which device that is cannot be told from here. What is at /boot is formatted: look at the server while its own system runs, or name /boot by UUID= in its fstab", bare(l.Names))
		case t == nil:
			r.warn(WarnNotMounted, "", "the old system has %s at %s, and that is not there, or which device it is cannot be told from here: the installer decides whether the new system mounts it", bare(l.Names), bare(l.At))
		case r.scratch[t.Key]:
			r.at[t.Key] = l.At
		case r.x.astray(t):
			// in a file, or on disks that are missing: whole says the latter
			r.live = append(r.live, t.Key)
			r.warn(WarnNotMounted, t.Key, "the old system has %s at %s, and nobody can tell where that lies: whether the new system mounts it is not checked", r.x.name(t), bare(l.At))
		case r.roots[t.Key]:
			r.beside(t, l)
		case !t.shut() && otherType(l.Type, t.Holds):
			r.warn(WarnNotMounted, t.Key, "%s holds %s, and the old fstab says %s: it stays, and the new system does not mount it", r.x.name(t), contentText(t.Holds, "", t.Holds == ""), bare(l.Type))
		case l.At == "/boot" && !(uefi && t.Holds == "vfat"):
			switch {
			case r.x.inCrypt(t):
				r.problem("way", t.Key, "the old /boot (%s) is encrypted: ump cannot replace such a system and keep the rest", r.x.name(t))
			case t.Size>>20 < smallBoot>>20 && (r.k.KeepRoot || r.k.Subvol != "") && !extFS(r.root.Holds):
				r.problem("way", t.Key, "/boot (%s) is too small for a new system, and it cannot be on the root instead, which is %s", bytesText(t.Size), bare(r.root.Holds))
			case t.Size>>20 < smallBoot>>20:
				r.warn(WarnNotMounted, t.Key, "/boot (%s) is too small for a new system: it stays, and the new /boot is on the root", bytesText(t.Size))
			case r.boot != nil || users[t] > 1:
				r.problem("way", t.Key, "the old fstab has /boot twice, or %s in another place as well: it cannot be formatted", r.x.name(t))
			default:
				r.boot, r.formatted[t.Key], r.at[t.Key] = t, true, l.At
				r.live = append(r.live, t.Key)
			}
		case uefi && (l.At == "/boot" || espPlace[l.At]) && r.esp == nil:
			if t.Holds != "vfat" {
				r.problem("way", t.Key, "the old system has %s at %s, which is no EFI system partition", r.x.name(t), bare(l.At))
				continue
			}
			if r.x.inCrypt(t) || t.Kind == KindVolume {
				r.problem("way", t.Key, "the old system has %s at %s, which is no plain partition", r.x.name(t), bare(l.At))
				continue
			}
			r.esp = t
			r.stays(t, l, espAt)
		case ownPlace.MatchString(l.At) && !localPlace.MatchString(l.At):
			r.warn(WarnNotMounted, t.Key, "%s (%s) stays, and the new system does not mount it: it has its own %s", r.x.name(t), bare(l.At), bare(l.At))
		case asidePlace[l.At]:
			r.stays(t, l, l.At+".old")
			r.warn(WarnMoved, t.Key, "%s is on a volume of its own: it stays and is found at %s", l.At, l.At+".old")
		default:
			r.stays(t, l, l.At)
			if homePlace.MatchString(l.At) {
				r.warn(WarnHome, t.Key, "%s stays: the new system's users get their folders and their keys there", bare(l.At))
			}
		}
	}
}

// beside is for a line that mounts a part of the root's own file system.
func (r *keeper) beside(t *Thing, l SystemMount) {
	root := r.k.Subvol
	switch {
	case t.Holds != "btrfs":
		r.problem("way", t.Key, "the old fstab has the root's own file system at %s as well: ump does not replace such a system", bare(l.At))
	case root == "":
		r.problem("way", t.Key, "the old root is the top of a btrfs, and %s is a part of it: ump cannot replace the one and keep the other", bare(l.At))
	case l.Subvol == "" || l.Subvol == "?" || l.Subvol == root || strings.HasPrefix(l.Subvol, root+"/") || l.At == "/boot":
		r.problem("way", t.Key, "the subvolume at %s and that of the old root (%s) cannot be told apart, or one holds the other: ump does not replace such a system", bare(l.At), bare(root))
	default:
		r.stays(t, l, l.At)
		if homePlace.MatchString(l.At) {
			r.warn(WarnHome, t.Key, "%s stays: the new system's users get their folders and their keys there", bare(l.At))
		}
	}
}

// stays notes where something that stays is mounted afterwards.
func (r *keeper) stays(t *Thing, l SystemMount, at string) {
	m := keptMount{t: t, Mount: Mount{ID: r.identity(t), At: at}}
	if m.ID.Kind == "" {
		r.warn(WarnNotMounted, t.Key, "%s has nothing to know it by again: whether the new system mounts it at %s is not checked", r.x.name(t), bare(at))
		return
	}
	if at != l.At {
		m.Was = l.At
	}
	if l.Asks {
		m.Needs = NeedsUnlock
		r.warn(NoteLocked, t.Key, "%s is encrypted, and the old system asks for its passphrase: it stays locked, and is mounted at %s once somebody opens it", r.x.name(t), bare(at))
	}
	r.mounts = append(r.mounts, m)
	r.live = append(r.live, t.Key)
}

// identity is what one thing is known by, and no other.
func (r *keeper) identity(t *Thing) Identity {
	n := namesOf(t.Kind, t.Contents)
	for _, i := range append([]Identity{n.inner, n.frame}, t.Place...) {
		if i.Kind == "" || i.Kind == IDPV || i.Kind == IDArray && t.Kind != KindArray {
			continue
		}
		twice := false
		for j := range r.s.Things {
			o := &r.s.Things[j]
			twice = twice || o != t && !oneFS(o, t) && (slices.Contains(o.Contents, i) || slices.Contains(o.Place, i))
		}
		if !twice {
			return i
		}
	}
	return Identity{}
}

// loader finds where the boot loader goes: without a line in the fstab the
// installer takes the first EFI system partition, one on the disks of the
// root before others.
func (r *keeper) loader() {
	if r.s.Firmware == "bios" {
		r.bios()
	}
	if r.s.Firmware != "uefi" || r.esp != nil {
		return
	}
	on := r.x.disks(r.root.Key)
	var here, others []*Thing
	for i := range r.s.Things {
		t := &r.s.Things[i]
		if t.Kind != KindPartition || t.Holds != "vfat" || t.Role != RoleBoot {
			continue
		}
		switch d := r.x.disks(t.Key); {
		case slices.ContainsFunc(d, func(k string) bool { return r.x.disk[k].Kind == DiskUSB }):
		case slices.ContainsFunc(d, func(k string) bool { return slices.Contains(on, k) }):
			here = append(here, t)
		default:
			others = append(others, t)
		}
	}
	byName := func(a, b *Thing) int { return strings.Compare(a.Name, b.Name) }
	slices.SortFunc(here, byName)
	slices.SortFunc(others, byName)
	all := append(here, others...)
	for _, l := range r.y.Mounts {
		if l.Thing == "" && espPlace[l.At] && len(all) > 1 {
			r.problem("way", "", "the old system has %s at %s, and which of %d EFI system partitions that is cannot be told from here: look at the server while its own system runs", bare(l.Names), bare(l.At), len(all))
			return
		}
	}
	if len(all) == 0 {
		r.problem("way", "", "the server starts with UEFI, and no EFI system partition was found: the new system could not start without other partitions")
		return
	}
	r.esp = all[0]
	if !slices.ContainsFunc(r.mounts, func(m keptMount) bool { return m.t == r.esp && m.At == espAt }) {
		r.stays(r.esp, SystemMount{At: espAt}, espAt)
	}
}

// bios refuses where the boot loader of a server that starts with BIOS has
// no place, which takes another partition table.
func (r *keeper) bios() {
	if r.s.Arch != "amd64" {
		r.problem("way", "", "the server does not start with UEFI: a new system for %s could not be started", bare(r.s.Arch))
		return
	}
	on := r.root
	if r.boot != nil {
		on = r.boot
	}
	for _, k := range r.x.disks(on.Key) {
		if d := r.x.disk[k]; !r.loaderRoom(d) {
			r.problem("way", k, "the server starts with BIOS, and %s has no place for the boot loader: it takes another partition table. Choose disk by disk", d.called())
		}
	}
}

// format takes the further volumes that are to be formatted.
func (r *keeper) format(keys []string) {
	for i, k := range keys {
		field := "keep.format[" + strconv.Itoa(i) + "]"
		t := r.x.thing[k]
		if t == nil {
			r.problem(field, "", "nothing on the server has the key %q", cut(clean(k, maxQuoted), maxQuoted))
			continue
		}
		var at []string
		for _, l := range r.y.Mounts {
			if o := r.x.thing[l.Thing]; o != nil && oneFS(o, t) {
				at = append(at, l.At)
			}
		}
		n := 0
		for j := range r.s.Things {
			if oneFS(&r.s.Things[j], t) {
				n++
			}
		}
		name := r.x.name(t)
		switch {
		case t == r.boot:
			continue // it is formatted in any case
		case r.roots[k]:
			r.problem(field, k, "%s is the old root: it is formatted unless its files are kept", name)
		case r.formatted[k]:
			r.problem(field, k, "%s is named twice", name)
		case t == r.esp || espPlace[t.atFirst()]:
			r.problem(field, k, "%s is an EFI system partition, which ump never formats", name)
		case len(at) == 0:
			r.problem(field, k, "the old system does not mount %s: ump formats only what it mounts", name)
		case len(at) > 1 || n > 1:
			r.problem(field, k, "%s is mounted at several places or lies on several disks: it cannot be formatted alone", name)
		case t.shut() || t.Kind == KindContainer || t.Holds == "crypto_LUKS":
			r.problem(field, k, "%s is encrypted or not active: ump does not format it", name)
		case !formatTypes[t.Holds]:
			r.problem(field, k, "%s holds %s: ump makes ext4, xfs, btrfs and vfat", name, contentText(t.Holds, "", t.Holds == ""))
		case !slices.ContainsFunc(r.mounts, func(m keptMount) bool { return m.t == t }):
			r.problem(field, k, "the new system does not use %s: it stays as it is", name)
		default:
			r.formatted[k], r.at[k] = true, at[0]
			r.mounts = slices.DeleteFunc(r.mounts, func(m keptMount) bool { return m.t == t })
		}
	}
}

// atFirst is the first place of a thing; empty when it has none.
func (t *Thing) atFirst() string {
	if len(t.At) == 0 {
		return ""
	}
	return t.At[0]
}

// whole refuses where a disk is missing, and where what stays would lose
// something that it needs.
func (r *keeper) whole() {
	for _, text := range r.x.lacking(r.s, r.live) {
		r.problem("way", "", "%s", text)
	}
	r.x.robbed(r.s, r.roots, r.formatted, func(t, n *Thing, what string) {
		switch {
		case what == needKey && r.roots[n.Key]:
			r.warn(WarnKeyKept, t.Key, "the key file of %s is on the old root: it comes along", r.x.name(t))
		case r.scratch[t.Key]:
		case r.x.astray(n):
			r.problem("way", t.Key, "%s needs %s, and nobody can tell where that lies: it may be lost", r.x.name(t), what)
		default:
			r.problem("way", t.Key, "%s needs %s on %s, which would be replaced or formatted", r.x.name(t), what, r.x.name(n))
		}
	})
}

// write lists the disks that are written to: those of the root, of /boot,
// of the EFI system partition and of what is formatted. A server that
// starts with BIOS gets the boot loader also on the other disks that have
// one already and a place for it; which of those have one a survey does
// not show.
func (r *keeper) write() {
	for k := range r.formatted {
		for _, d := range r.x.disks(k) {
			r.use[d] = UseSystem
		}
	}
	for _, t := range []*Thing{r.root, r.boot, r.esp} {
		if t != nil {
			for _, d := range r.x.disks(t.Key) {
				r.use[d] = UseSystem
			}
		}
	}
	for k := range r.roots {
		for _, d := range r.x.disks(k) {
			r.use[d] = UseSystem
		}
	}
	for k := range r.use {
		r.field[k] = "way"
	}
	for i := range r.s.Disks {
		d := &r.s.Disks[i]
		if r.use[d.Key] == "" {
			r.use[d.Key] = UseLeave
			if r.s.Firmware == "bios" && d.Kind != DiskUSB && d.refused() == "" && r.loaderRoom(d) {
				r.use[d.Key] = UseSystem
				r.field[d.Key] = "loader"
			}
		}
	}
	r.refuseDisks()
}

// loaderRoom says whether a disk has a place for the boot loader of a
// server that starts with BIOS: a partition for it, or with an old
// partition table the 2048 sectors before the first partition.
func (r *keeper) loaderRoom(d *Disk) bool {
	first := int64(-1)
	for i := range r.s.Things {
		t := &r.s.Things[i]
		if t.Kind != KindPartition || !slices.Contains(t.On, d.Key) {
			continue
		}
		if d.Table != "" && t.Role == RoleBoot && (t.Holds == "" || t.Holds == HoldsBytes) {
			return true
		}
		if first < 0 || t.Start < first {
			first = t.Start
		}
	}
	return d.Table == "" && first >= 2048*512
}

// lists makes the decision of what was found.
func (r *keeper) lists() {
	s := r.s
	d := &Decision{Format: DecisionFormat, Way: WayKeep, Allow: AllowListed, Machine: s.Machine, Write: []DiskRef{}, Gone: []Item{}, Stays: []Item{}, Keep: r.k}
	r.d = d
	for i := range s.Disks {
		if k := &s.Disks[i]; r.goes(k.Key) {
			d.Write = append(d.Write, DiskRef{Key: k.Key, IDs: slices.Clone(k.IDs), Table: k.Table, Model: k.Model, Size: k.Size, Use: UseSystem})
		}
	}
	for i := range s.Things {
		t := &s.Things[i]
		if !listed(t) && !r.formatted[t.Key] && !r.scratch[t.Key] {
			continue
		}
		it := r.item(t)
		switch {
		case r.roots[t.Key]:
			it.At = "/"
			it.Folders = r.lost(t)
			what := it
			switch {
			case r.k.KeepRoot:
				it.Text = cut(it.Text+"; its files go to /old-root-DATE", maxSentence)
				it.Under = r.x.under(t)
				d.Stays = append(d.Stays, it)
			case r.k.Subvol != "":
				// of one file system a part goes, and the rest stays
				rest := it
				it.Text = cut(it.Text+"; only its subvolume "+bare(r.k.Subvol)+" goes", maxSentence)
				d.Gone = append(d.Gone, it)
				rest.At, rest.Folders, rest.Used, rest.Under = "", nil, -1, r.x.under(t)
				rest.Text = cut(r.x.name(t)+": btrfs, all that is beside the subvolume "+bare(r.k.Subvol), maxSentence)
				d.Stays = append(d.Stays, rest)
			default:
				d.Gone = append(d.Gone, it)
			}
			if t == r.root {
				r.k.Root = what
			}
		case r.formatted[t.Key]:
			it.At = r.at[t.Key]
			d.Gone = append(d.Gone, it)
			if t != r.boot {
				r.k.Format = append(r.k.Format, it)
			}
		case r.ofScratch(t):
			it.Role, it.Closed = RoleSwap, false
			it.Text = cut(r.x.name(t)+": encrypted with a new key at each start, as swap or /tmp: nothing in it outlasts one", maxSentence)
			d.Gone = append(d.Gone, it)
		case r.x.astray(t):
			it.Text = ending(it.Text, "; where it lies is not known: it is lost if that is replaced or formatted")
			d.Gone = append(d.Gone, it)
		case len(t.Contents)+len(t.Place) > 0:
			it.Under = r.x.under(t)
			d.Stays = append(d.Stays, it)
		}
	}
	for _, x := range r.mounts {
		r.k.Mounts = append(r.k.Mounts, x.Mount)
	}
}

// ofScratch says whether a thing is made anew at each start, or is the open
// container on one that is.
func (r *keeper) ofScratch(t *Thing) bool {
	return r.scratch[t.Key] || t.Kind == KindContainer && len(t.On) > 0 && !slices.ContainsFunc(t.On, func(k string) bool { return !r.scratch[k] })
}

// lost are the data folders that go with the old root: not those where
// another subvolume of the same btrfs is mounted, which stays.
func (r *keeper) lost(t *Thing) []string {
	var out []string
	for _, f := range t.Folders {
		if f.Data && !r.keptFolder(f.Path) {
			out = append(out, f.Path)
		}
	}
	return out
}

func (r *keeper) keptFolder(path string) bool {
	return slices.ContainsFunc(r.mounts, func(m keptMount) bool {
		at := m.At
		if m.Was != "" {
			at = m.Was
		}
		return r.roots[m.t.Key] && (path == at || strings.HasPrefix(path, at+"/"))
	})
}

// say writes the plan's texts and warnings.
func (r *keeper) say() {
	s, x := r.s, r.x
	for i := range s.Disks {
		d := &s.Disks[i]
		on := func(t *Thing) bool { return t != nil && slices.Contains(x.disks(t.Key), d.Key) }
		var does []string
		switch {
		case !on(r.root):
		case r.k.KeepRoot:
			does = append(does, "the old system moves to /old-root-DATE, and the new one is put beside it")
		case r.k.Subvol != "":
			does = append(does, "the old root (the subvolume "+bare(r.k.Subvol)+") is replaced")
		default:
			does = append(does, "the old root is formatted")
		}
		if on(r.boot) {
			does = append(does, "the old /boot is formatted")
		}
		for _, f := range r.k.Format {
			if slices.Contains(f.Disks, d.Key) {
				does = append(does, f.Name+" is formatted")
			}
		}
		if on(r.esp) {
			does = append(does, "the new boot loader is added to the EFI system partition")
		}
		text := ""
		switch kept := r.keptOn(d); {
		case len(does) == 0 && r.field[d.Key] == "loader":
			text = "stays as it is, but for its boot loader, when it has one: " + x.holdings(s, d)
		case len(does) == 0:
			text = "stays as it is: " + x.holdings(s, d)
		default:
			if text = strings.Join(does, ", "); kept != "" {
				text += "; " + kept
			}
		}
		r.plan.Disks = append(r.plan.Disks, PlanDisk{Key: d.Key, Use: r.use[d.Key], Text: cut(text, maxSentence)})
	}

	mine := r.plan.Warnings
	r.plan.Warnings = []Note{}
	r.warn(WarnNoBackup, "", "Keeping data is no backup")
	if !r.k.KeepRoot {
		for _, f := range r.root.Folders {
			if !f.Data || r.keptFolder(f.Path) {
				continue
			}
			size := "its size is not known"
			if f.Size >= 0 {
				size = bytesText(f.Size)
			}
			r.warn(WarnLost, r.root.Key, "%s (%s) is on the old root and is lost with it", bare(f.Path), size)
		}
	}
	r.room()
	r.plan.Warnings = append(r.plan.Warnings, mine...)
	for _, y := range s.Systems {
		if t := x.thing[y.Root]; t != nil && !r.roots[t.Key] {
			r.warn(WarnOldSystem, t.Key, "Another old system stays on %s (%s). The server may start that one", x.name(t), cut(y.Name, maxQuoted))
		}
	}
	for i := range s.Things {
		if t := &s.Things[i]; listed(t) && x.astray(t) && t.Role != RoleSwap && !r.ofScratch(t) {
			r.warn(WarnDisk, t.Key, "Nobody can tell where %s lies: it is lost if that is replaced or formatted", x.name(t))
		}
	}
	for i := range s.Things {
		t := &s.Things[i]
		if t.Mounted && s.From == FromRunning && t.Role == RoleData && !slices.Contains(r.live, t.Key) && !r.formatted[t.Key] && !x.astray(t) &&
			!slices.ContainsFunc(r.plan.Warnings, func(n Note) bool { return n.Key == t.Key && n.Code == WarnNotMounted }) {
			r.warn(WarnNotMounted, t.Key, "%s is mounted at %s now, and the old fstab does not say so: it stays, and the new system does not mount it", x.name(t), bare(t.atFirst()))
		}
	}
	for _, n := range s.Notes {
		if n.Code == NoteLimit || n.Code == NoteUnlisted || n.Code == NoteUnread {
			r.warn(n.Code, n.Key, "%s", n.Text)
		}
	}
}

// keptOn says what stays on a disk that is written to: partitions, "data"
// and its volumes stay and are mounted where they were.
func (r *keeper) keptOn(d *Disk) string {
	var groups []string
	noun := "volumes"
	for i := range r.s.Groups {
		g := &r.s.Groups[i]
		if g.Kind != GroupLVM || !slices.Contains(g.Disks, d.Key) {
			continue
		}
		groups = append(groups, quote(g.Name))
		if slices.ContainsFunc(g.Members, func(k string) bool { return r.roots[k] || r.formatted[k] }) {
			noun = "other volumes"
		}
	}
	parts := slices.ContainsFunc(r.d.Stays, func(it Item) bool {
		return slices.Contains(it.Disks, d.Key) && it.Kind == KindPartition && it.Role != RoleBoot && it.At != "/"
	})
	text := ""
	switch {
	case len(groups) == 1:
		text = groups[0] + " and its " + noun + " stay"
	case len(groups) > 1:
		text = list(groups) + " with their " + noun + " stay"
	case parts:
		text = "the other partitions stay"
	default:
		return ""
	}
	if parts && groups != nil {
		text = "partitions, " + text
	}
	if slices.ContainsFunc(r.mounts, func(m keptMount) bool { return m.t != r.esp && slices.Contains(r.x.disks(m.t.Key), d.Key) }) {
		text += " and are mounted where they were"
	}
	return text
}

// room says how much of the old root's room the new system takes: as a
// warning, for the installer knows better and has the last word.
func (r *keeper) room() {
	t := r.root
	unpacked := min(max(0, r.target.Unpacked), 1<<50)
	free := int64(-1)
	if t.Used >= 0 {
		free = max(0, t.Size-t.Used)
	}
	if !r.k.KeepRoot {
		if unpacked > 0 && r.k.Subvol == "" && t.Size < 2*unpacked {
			r.warn(WarnRoom, t.Key, "The old root has %s, and the new system needs %s: the installer refuses that", bytesText(t.Size), bytesText(2*unpacked))
		}
		return
	}
	text := "The old system's files stay in the root, and the new system needs " + bytesText(unpacked+spareRoom) + " of its room"
	if unpacked == 0 {
		text = "The old system's files stay in the root, and the new system needs its own size and " + bytesText(spareRoom) + " of its room"
	}
	switch {
	case free < 0:
	case free < unpacked+spareRoom:
		text += ": only " + bytesText(free) + " are free, and the installer refuses that"
	default:
		text += "; " + bytesText(free) + " are free"
	}
	r.warn(WarnRoom, t.Key, "%s", text)
}

// --- comparing -----------------------------------------------------------

// validate checks what the way keep adds to a decision. The items were
// checked with the others.
func (k *Keep) validate(d *Decision, text func(s string, limit int) bool) error {
	place := func(s string) bool { return strings.HasPrefix(s, "/") && text(s, maxPath) && folder(s) == s }
	switch {
	case len(k.Root.Contents) == 0 || k.Root.Kind == "" || !rootTypes[k.Root.Holds]:
		return fmt.Errorf("disks: the decision's keep.root is no root that can be replaced")
	case !text(k.Subvol, maxPath) || strings.HasPrefix(k.Subvol, "/") || k.Subvol != "" && k.Root.Holds != "btrfs":
		return fmt.Errorf("disks: the decision's keep.subvol is not within its limits")
	case len(k.Format) > maxThings || len(k.Mounts) > maxThings:
		return fmt.Errorf("disks: the decision's keep has longer lists than there can be")
	}
	has := func(its []Item, it *Item) bool {
		return slices.ContainsFunc(its, func(o Item) bool {
			return o.Kind == it.Kind && slices.Equal(o.Contents, it.Contents) && slices.Equal(o.Place, it.Place)
		})
	}
	if in := d.Gone; !has(in, &k.Root) && !k.KeepRoot || k.KeepRoot && !has(d.Stays, &k.Root) {
		return fmt.Errorf("disks: the decision's keep.root is not in the list where it belongs")
	}
	for i := range k.Format {
		if !place(k.Format[i].At) || k.Format[i].At == "/" || !has(d.Gone, &k.Format[i]) {
			return fmt.Errorf("disks: the decision's keep.format[%d] has no place, or is not listed as gone", i)
		}
	}
	for i, m := range k.Mounts {
		switch {
		case !slices.Contains(contentKinds, m.ID.Kind) && !slices.Contains(placeKinds, m.ID.Kind) || m.ID.Value == "" || !text(m.ID.Value, maxIdent):
			return fmt.Errorf("disks: the decision's keep.mounts[%d].id is none", i)
		case !place(m.At) || m.Was != "" && !place(m.Was) || m.Needs != "" && m.Needs != NeedsUnlock:
			return fmt.Errorf("disks: the decision's keep.mounts[%d] is not within its limits", i)
		case d.stay(m.ID) == nil:
			return fmt.Errorf("disks: the decision's keep.mounts[%d] is nothing that stays", i)
		}
	}
	return nil
}

// stay is what stays and has an identity; nil when nothing has it.
func (d *Decision) stay(i Identity) *Item {
	for j := range d.Stays {
		if it := &d.Stays[j]; slices.Contains(it.Contents, i) || slices.Contains(it.Place, i) {
			return it
		}
	}
	return nil
}

// perhaps says of something in Gone with the way keep that nobody can tell
// where it lies: it goes only if that is replaced or formatted.
func (t *Item) perhaps() bool { return len(t.Disks) == 0 && t.Role != RoleSwap }

// inPart says whether an item of the decision is the file system of which
// only a subvolume goes: it is listed as gone and as staying.
func (d *Decision) inPart(it *Item) bool {
	return d.Keep != nil && d.Keep.Subvol != "" && !d.Keep.KeepRoot && it.Holds == "btrfs" && id(it.Contents, IDFS) != "" && id(it.Contents, IDFS) == id(d.Keep.Root.Contents, IDFS)
}
