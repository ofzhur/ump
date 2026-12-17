// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"regexp"
	"slices"
	"strings"
)

// SystemMount is a line of a system's fstab that names a device of the
// server. Swap is not among them, nor is what comes over the network.
type SystemMount struct {
	// At is the folder, Type the file system that the fstab says is there.
	At   string `json:"at"`
	Type string `json:"type,omitempty"`
	// Thing is the key of what is mounted there: while that is in an
	// encrypted volume which is locked, the key of this one. It is empty
	// when the device is not there, or which one is meant could not be
	// told; Names is then how the fstab names it.
	Thing string `json:"thing,omitempty"`
	Names string `json:"names,omitempty"`
	// Several says that the fstab's name fits more than one thing: without
	// the system that has it mounted nobody knows which is meant.
	Several bool `json:"several,omitempty"`
	// Subvol is the subvolume of a btrfs, without a slash before it; "?"
	// when the fstab names it by its number.
	Subvol string `json:"subvol,omitempty"`
	// Asks says that it is in an encrypted volume, and that the system has
	// no key for that: somebody types it at each start.
	Asks bool `json:"asks,omitempty"`
	// Mounted says that it is mounted there now.
	Mounted bool `json:"mounted,omitempty"`
}

// mountLine is a SystemMount before the things have their keys.
type mountLine struct {
	SystemMount
	t *thing
}

// deviceSpec is the form in which an fstab or a crypttab names a device.
var deviceSpec = regexp.MustCompile(`^(/dev/.|(PART)?(UUID|LABEL)=.)`)

// opticalSpec are the drives that old installers wrote into every fstab.
var opticalSpec = regexp.MustCompile(`^/dev/(sr[0-9]+|cdrom[0-9]*|dvd[0-9]*|fd[0-9]+)$`)

// kernelSpec are the names that a kernel gives in the order in which it
// finds the devices.
var kernelSpec = regexp.MustCompile(`^/dev/(sd|vd|hd|xvd|nvme|mmcblk|md|dm-)`)

// randomKey is the key of a volume that is made anew at each start.
var randomKey = regexp.MustCompile(`^/dev/(u?random|hwrng)$`)

// subvolume is the subvolume that the options of a btrfs name: empty when
// they name none or its top, "?" when they name one by its number alone.
func subvolume(options string) string {
	out := ""
	for _, o := range strings.Split(options, ",") {
		if v, ok := strings.CutPrefix(o, "subvol="); ok {
			return clean(strings.Trim(v, "/"), maxPath)
		}
		if v, ok := strings.CutPrefix(o, "subvolid="); ok && v != "5" && v != "0" {
			out = "?"
		}
	}
	return out
}

// folder is a mount point as everything here compares it.
func folder(s string) string {
	if s = clean(s, maxPath); len(s) > 1 {
		s = strings.TrimRight(s, "/")
	}
	if s == "" {
		return "/"
	}
	return s
}

// rootSubvolume is the subvolume that a system's root is.
func (b *builder) rootSubvolume(s *system) string {
	if s.root == nil || s.root.Holds != "btrfs" {
		return ""
	}
	if s.Running {
		at := ""
		for _, m := range b.r.mounts {
			if m.dir == "/" {
				at = m.root
			}
		}
		return clean(strings.Trim(at, "/"), maxPath)
	}
	if v, told := s.raw.f["sub"]; told {
		return clean(strings.Trim(v, "/"), maxPath)
	}
	for _, f := range s.raw.fstab {
		if f.dir == "/" {
			return subvolume(f.opts)
		}
	}
	return ""
}

// the returns the one thing that an fstab's or crypttab's source names; nil
// when it names none or several. An array is also found by the name that
// its members give it, which is what its old system called it by.
func (b *builder) the(s *system, spec, at string) (t *thing, several bool) {
	found := b.find(s.raw, spec)
	several = len(found) > 1 && slices.ContainsFunc(found[1:], func(t *thing) bool { return !slices.Contains(b.siblings(found[0]), t) })
	if s.Running && several && at != "" {
		// of several with one name, the one that is in use there is meant
		for _, t := range b.at[at] {
			if slices.Contains(found, t) {
				return t, true
			}
		}
	}
	if name, ok := strings.CutPrefix(spec, "/dev/md"); ok && len(found) == 0 {
		name = strings.TrimPrefix(name, "/")
		for _, g := range b.groups {
			if g.Kind == GroupArray && len(g.members) > 0 && (g.Name == name || g.Name == "md"+name) {
				found = append(found, g.members[0])
			}
		}
		several = len(found) > 1
	}
	if len(found) == 0 || several {
		return nil, several
	}
	return found[0], false
}

// findMounts takes the lines of the systems' fstabs, and what their
// crypttabs make anew at each start.
func (b *builder) findMounts() {
	for _, s := range b.systems {
		s.Subvol = b.rootSubvolume(s)
		crypt := map[string]rawCrypt{}
		for _, c := range s.raw.crypt {
			if _, twice := crypt[c.name]; !twice {
				crypt[c.name] = c
			}
			if !randomKey.MatchString(c.key) {
				continue
			}
			t, _ := b.the(s, c.source, "")
			tag, _, tagged := strings.Cut(c.source, "=")
			if t == nil {
				if name := clean(c.source, maxIdent); kernelSpec.MatchString(name) && !s.Running && !slices.Contains(s.ScratchNames, name) {
					s.ScratchNames = append(s.ScratchNames, name)
				}
				continue
			}
			if slices.Contains(s.scratch, t) {
				continue
			}
			// a file system there is one that somebody wants to keep, but for
			// the small one that stands before the rest to give it a name
			named := tagged && (tag == "UUID" || tag == "LABEL") || strings.HasPrefix(c.source, "/dev/disk/by-uuid/") || strings.HasPrefix(c.source, "/dev/disk/by-label/")
			if t.Holds == "" || t.Holds == HoldsBytes || t.Holds == "swap" || named && t.Holds != "crypto_LUKS" {
				s.scratch = append(s.scratch, t)
			}
		}
		for _, f := range s.raw.fstab {
			spec := strings.Trim(f.spec, `"`)
			if !strings.HasPrefix(f.dir, "/") || f.typ == "swap" || !deviceSpec.MatchString(spec) {
				continue
			}
			m := mountLine{SystemMount: SystemMount{At: folder(f.dir), Type: clean(f.typ, maxIdent)}}
			m.t, m.Several = b.the(s, f.spec, m.At)
			name, mapped := strings.CutPrefix(spec, "/dev/mapper/")
			c, opens := crypt[name]
			if m.t != nil && m.t.Kind == KindContainer {
				c, opens = crypt[m.t.Name]
			} else if opens = opens && mapped && m.t == nil; opens {
				if m.t, m.Several = b.the(s, c.source, ""); m.t != nil && m.t.Holds != "crypto_LUKS" && !slices.Contains(s.scratch, m.t) {
					m.t = nil // there is nothing to open, so that it is never there
				}
			}
			m.Asks = opens && m.t != nil && c.key == "" && s.raw.keys[c.name] == ""
			if m.t == nil && opticalSpec.MatchString(spec) {
				continue
			}
			if m.t == nil {
				m.Names = clean(spec, maxIdent)
			} else {
				m.Mounted = s.Running && slices.ContainsFunc(b.siblings(m.t), func(t *thing) bool { return slices.Contains(b.at[m.At], t) })
			}
			if f.typ == "btrfs" || m.t != nil && m.t.Holds == "btrfs" {
				m.Subvol = subvolume(f.opts)
			}
			s.mounts = append(s.mounts, m)
		}
	}
}

// finish gives a system's lines the keys of the things.
func (s *system) finish() {
	s.Mounts, s.Scratch = nil, nil
	for _, m := range s.mounts {
		if m.t != nil {
			m.Thing = m.t.Key
		}
		s.Mounts = append(s.Mounts, m.SystemMount)
	}
	for _, t := range s.scratch {
		s.Scratch = append(s.Scratch, t.Key)
	}
}
