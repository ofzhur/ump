// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"slices"
	"strings"
)

// keeping compares a decision of the way keep with what is there. What is
// new on the server stays like everything else, unless nobody can tell
// where it lies, so only what goes is compared: it has to be there as it
// was, and nothing that stays may be missing or need it.
func (c *compare) keeping() {
	k := c.d.Keep
	if c.now.TooMany > 0 {
		c.kept(func(*Thing) bool { return true }) // it says so
		return
	}
	roots, formatted := map[string]bool{}, map[string]bool{}
	find := func(it *Item, must bool) {
		t, same := c.again(it)
		switch {
		case t == nil && must:
			c.differ(DiffMissing, firstOf(it.Disks), "%s was to be replaced, and it is not there", it.Name)
			return
		case t == nil:
			return
		case !same && !c.began(t):
			c.differ(DiffOtherContents, t.Key, "%s holds something else than when this was decided: %s; it was %s", bare(t.Name), contentText(t.Holds, t.Label, t.Role == RoleEmpty),
				contentText(it.Holds, "", it.Role == RoleEmpty))
		case same:
			c.more(t, it)
		}
		if it.perhaps() {
			return
		}
		if it.At == "/" {
			roots[t.Key] = true
		}
		if it.At != "/" || k.Subvol == "" && !k.KeepRoot {
			formatted[t.Key] = true
		}
	}
	for i := range c.d.Gone {
		it := &c.d.Gone[i]
		find(it, it.At != "") // what each start makes anew has no place
	}
	if k.KeepRoot {
		for i := range c.d.Stays {
			if it := &c.d.Stays[i]; it.At == "/" {
				find(it, true)
			}
		}
	}
	// what is new stays too, unless it may lie in what goes
	for i := range c.now.Things {
		t := &c.now.Things[i]
		if !listed(t) || !c.x.astray(t) || c.isKept(t) {
			continue
		}
		if v := c.coverOf(t); !v.ok && v.was == nil {
			c.differ(DiffNewThing, t.Key, "%s (%s) is new, and nobody can tell where it lies. It may be lost", c.x.name(t), c.sizeText(t))
		}
	}
	// Which subvolume the old root is, Covers compares: a look from outside
	// finds the system in the first of several, and the installer is told
	// which one is meant.

	live := []string{}
	for r := range roots {
		live = append(live, r)
	}
	for f := range formatted {
		live = append(live, f)
	}
	for i := range k.Mounts {
		if t := c.mountOf(&k.Mounts[i]); t != nil {
			live = append(live, t.Key)
		}
	}
	slices.Sort(live)
	for _, text := range c.x.lacking(c.now, live) {
		c.differ(DiffMissing, "", "%s", text)
	}
	c.x.robbed(c.now, roots, formatted, func(t, n *Thing, what string) {
		switch {
		case what == needKey && roots[n.Key]:
		case slices.ContainsFunc(c.d.Gone, func(it Item) bool { return it.At == "" && c.is(&it, t, true) }):
			// it is made anew at each start
		case c.x.astray(n):
			c.differ(DiffNeeds, t.Key, "%s needs %s, and nobody can tell where that lies: it may be lost", c.x.name(t), what)
		default:
			c.differ(DiffNeeds, t.Key, "%s needs %s on %s, which would be replaced or formatted", c.x.name(t), what, c.x.name(n))
		}
	})
	c.kept(func(t *Thing) bool { return !formatted[t.Key] })
}

func firstOf(s []string) string {
	if len(s) == 0 {
		return ""
	}
	return s[0]
}

func subvolText(s string) string {
	if s == "" {
		return "no subvolume"
	}
	return "the subvolume " + bare(s)
}

// again finds an item of the decision in the survey, and says whether it
// holds what it held: by its contents, else by the volume, the array or
// the place that it was in.
func (c *compare) again(it *Item) (*Thing, bool) {
	var found *Thing
	for i := range c.now.Things {
		if t := &c.now.Things[i]; c.is(it, t, false) {
			return t, true
		} else if found == nil && c.is(it, t, true) {
			found = t
		}
	}
	if found != nil && found.shut() {
		// nobody can look into it now: it is the same volume
		return found, true
	}
	return found, false
}

// is says whether a thing is an item of the decision: it has the same
// contents, and where these are there twice, it is also where the item
// was. Elsewhere they count only while the item's own place is gone: a
// partition that was moved is the same one, and a copy beside it is not,
// also where the item was formatted meanwhile and the copy is the last one
// of what it held. A volume, a container or an array never stands for
// another one: each has a UUID of its own. With anew the contents do not
// count, only the volume, the array or the place.
func (c *compare) is(it *Item, t *Thing, anew bool) bool {
	a, b := namesOf(it.Kind, it.Contents), namesOf(t.Kind, t.Contents)
	there := a.frame.Kind != "" && a.frame == b.frame || a.frame.Kind == "" && b.frame.Kind == "" && c.samePlace(it, t)
	if anew {
		return there
	}
	if a.inner.Kind == "" || b.inner.Kind == "" {
		return there && it.Holds == t.Holds
	}
	if a.inner != b.inner {
		return false
	}
	// the disks of one btrfs have the same file system
	if dev := id(it.Contents, IDBtrfsDevice); dev != "" && id(t.Contents, IDBtrfsDevice) != "" && dev != id(t.Contents, IDBtrfsDevice) {
		return false
	}
	if !there && (a.frame.Kind != "" && b.frame.Kind != "" || c.copied[a.inner] || c.placeTaken(it)) {
		return false
	}
	return !c.twice[a.inner] || c.sameDisks(it, t)
}

// placeTaken says whether the item's own volume, array or place is in the
// survey, whatever it holds now.
func (c *compare) placeTaken(it *Item) bool {
	return slices.ContainsFunc(c.now.Things, func(t Thing) bool { return c.is(it, &t, true) })
}

// began says whether a thing is one that an earlier attempt with this
// decision formatted.
func (c *compare) began(t *Thing) bool {
	if c.half == nil {
		return false
	}
	return slices.ContainsFunc(placesOf(t), func(i Identity) bool { return slices.Contains(c.half.Places, i) })
}

// placesOf are the identities of a volume, an array or a partition that
// stay when it is formatted.
func placesOf(t *Thing) []Identity {
	if f := namesOf(t.Kind, t.Contents).frame; f.Kind != "" {
		return []Identity{f}
	}
	return t.Place
}

// more compares what goes with what it was: how much it holds, whether it
// is in use, and the data folders on the old root.
func (c *compare) more(t *Thing, it *Item) {
	k := c.d.Keep
	if it.At == "/" && k.KeepRoot {
		return // nothing of it is lost
	}
	was := *it
	if it.At == "/" && k.Subvol != "" {
		was.Used = -1 // what it holds is mostly what stays
	}
	now := *t
	now.Folders = slices.DeleteFunc(slices.Clone(t.Folders), func(f Folder) bool {
		return slices.ContainsFunc(k.Mounts, func(m Mount) bool {
			at := m.At
			if m.Was != "" {
				at = m.Was
			}
			return id(k.Root.Contents, m.ID.Kind) == m.ID.Value && (f.Path == at || strings.HasPrefix(f.Path, at+"/"))
		})
	})
	c.change(&now, &cover{ok: true, item: &was, inside: it.Closed || t.shut()})
}

// mountOf finds what a mount of the decision is in the survey: the thing
// itself, or while that is locked the encrypted volume around it.
func (c *compare) mountOf(m *Mount) *Thing {
	it := c.d.stay(m.ID)
	if it == nil {
		return nil
	}
	for i := range c.now.Things {
		if t := &c.now.Things[i]; c.isMount(it, t) && t.Kind == it.Kind {
			return t
		}
	}
	for i := range c.now.Things {
		if t := &c.now.Things[i]; c.isMount(it, t) {
			return t
		}
	}
	return nil
}

func (c *compare) isMount(it *Item, t *Thing) bool {
	if c.is(it, t, false) {
		return true
	}
	if t.shut() && t.Holds != "crypto_LUKS" && c.is(it, t, true) {
		return true
	}
	u := Identity{IDLUKS, id(it.Contents, IDLUKS)}
	if a, b := namesOf(it.Kind, it.Contents).frame, namesOf(t.Kind, t.Contents).frame; c.copied[u] && a.Kind == b.Kind && a != b {
		return false // a volume and its snapshot
	}
	return u.Value != "" && u.Value == id(t.Contents, IDLUKS) && !c.twice[u]
}

// mounted finds what the new system that answered does not have at its
// place.
func (c *compare) mounted() {
	if c.d.Keep == nil || c.now.From != FromRunning {
		return
	}
	for i := range c.d.Keep.Mounts {
		m := &c.d.Keep.Mounts[i]
		it, t := c.d.stay(m.ID), c.mountOf(m)
		if it == nil || t == nil || m.Needs != "" {
			continue // it is missing, which was said, or waits for a passphrase
		}
		there := slices.ContainsFunc(c.now.Systems, func(y System) bool {
			return y.Running && slices.ContainsFunc(y.Mounts, func(l SystemMount) bool {
				o := c.x.thing[l.Thing]
				return l.At == m.At && l.Mounted && o != nil && c.isMount(it, o)
			})
		})
		if !there {
			c.differ(DiffNotMounted, t.Key, "%s is there and unchanged, but not mounted at %s", it.Name, bare(m.At))
		}
	}
}

// Replaced is what a decision of the way keep comes to in one look: how the
// installer is told which root it replaces, and the volumes, arrays and
// partitions that it formats.
type Replaced struct {
	// Root is what install.sh takes with --root: UUID=, or the device's
	// path where the UUID is not there or is there twice (of the disks of
	// one btrfs and of a copy of it the installer takes the first), with
	// :SUBVOLUME where the root is one.
	Root string
	// Places are what stays of each thing when it is formatted, for
	// Written.Places.
	Places []Identity
}

// Replaced finds the old root and what else is formatted in a look at the
// server. Names of devices in it are good for the boot of that look only.
// half is as for Check, which says whether the decision covers what is
// there. Nothing is found for a decision of another way, and where the old
// root is not there.
func (d *Decision) Replaced(now *Survey, half *Written) (Replaced, bool) {
	if d.Keep == nil {
		return Replaced{}, false
	}
	c, k := d.compare(now, half), d.Keep
	root, _ := c.again(&k.Root)
	if root == nil {
		return Replaced{}, false
	}
	r := Replaced{Root: root.path(), Places: []Identity{}}
	if u := id(root.Contents, IDFS); u != "" && !slices.ContainsFunc(now.Things, func(t Thing) bool { return id(t.Contents, IDFS) == u && t.Key != root.Key }) {
		r.Root = "UUID=" + u
	}
	if k.Subvol != "" {
		r.Root += ":" + k.Subvol
	}
	add := func(t *Thing) {
		for _, i := range placesOf(t) {
			if !slices.Contains(r.Places, i) {
				r.Places = append(r.Places, i)
			}
		}
	}
	if !k.KeepRoot && k.Subvol == "" {
		add(root)
	}
	for i := range d.Gone {
		if it := &d.Gone[i]; it.At != "" && it.At != "/" {
			if t, _ := c.again(it); t != nil {
				add(t)
			}
		}
	}
	return r, true
}
