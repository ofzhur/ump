// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"cmp"
	"slices"
	"strings"
)

// The kernel gives names such as /dev/sda anew at every start. What one of
// them stood for in one boot is compared here with what it stands for in
// another, for a caller who has nothing but the name.

// Named is the disk with that name of the kernel's (/dev/sda, or sda), for
// the boot of this look; nil where there is none.
func (s *Survey) Named(name string) *Disk {
	if s == nil {
		return nil
	}
	name = strings.ReplaceAll(strings.TrimPrefix(name, "/dev/"), "/", "!")
	for i := range s.Disks {
		if s.Disks[i].Name == name {
			return &s.Disks[i]
		}
	}
	return nil
}

// Same says whether d and e, of two looks at one server, are one disk, by
// their sizes, serial numbers and WWIDs. The partition table is not asked:
// what is written on a disk does not make it another. known is false where
// nothing says it: neither a serial number nor a WWID can be compared, or
// another disk of its look has the same (SeenAs), and the sizes and the places
// where the disks are connected do not differ.
func (d *Disk) Same(e *Disk) (same, known bool) {
	// udev has its serial numbers from programs that differ from system to
	// system: one and the same disk's is written in two ways, or is another
	// number. It counts where there is nothing else to compare
	kernels := func(ids []Identity) []Identity {
		return slices.DeleteFunc(slices.Clone(ids), func(i Identity) bool { return i.Kind == IDSerialUdev })
	}
	equal, differ := compareIDs(kernels(d.IDs), kernels(e.IDs))
	if !equal && !differ {
		equal, differ = compareIDs(d.IDs, e.IDs)
	}
	switch {
	case d.Size != e.Size || differ:
		return false, true
	case equal && (len(d.SeenAs)+len(e.SeenAs) == 0 || d.number() != "" && d.number() == e.number()):
		return true, true
	}
	a, b := d.paths(), e.paths()
	// (one system may know more names of a place than another)
	return false, len(a) > 0 && len(b) > 0 && !slices.ContainsFunc(a, func(l string) bool { return slices.Contains(b, l) })
}

// number is the serial number that the kernel has of the disk; empty where
// another disk of its look has the same.
func (d *Disk) number() string {
	if len(d.SeenAs) > 0 {
		return d.sole
	}
	return cmp.Or(id(d.IDs, IDSerialVPD), id(d.IDs, IDSerialNVMe))
}

// paths are the links that say where the disk is connected.
func (d *Disk) paths() []string {
	var out []string
	for _, l := range d.Links {
		if strings.HasPrefix(l, "/dev/disk/by-path/") {
			out = append(out, l)
		}
	}
	return out
}

// Path is the path that names the disk in every system: below
// /dev/disk/by-id the one with its serial number, which a person can compare,
// else another one there, else the place where it is connected, below
// /dev/disk/by-path; of several the first in the alphabet. It is empty where
// the look found none.
func (d *Disk) Path() string {
	rank := func(l string) int {
		name, byID := strings.CutPrefix(l, "/dev/disk/by-id/")
		switch {
		case !byID:
			return 3
		case slices.ContainsFunc(d.IDs, func(i Identity) bool {
			// (one of a few characters may be in any name)
			return strong(i.Kind) && !isWWIDKind(i.Kind) && len(i.Value) > 3 && strings.Contains(strings.ToLower(name), linkName(i.Value))
		}):
			return 1
		}
		return 2
	}
	best := ""
	for _, l := range d.Links {
		if best == "" || rank(l) < rank(best) || rank(l) == rank(best) && l < best {
			best = l
		}
	}
	return best
}

// linkName is how udev writes a value into the name of a link.
func linkName(v string) string {
	return strings.Map(func(c rune) rune {
		if c < 0x80 && (c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || strings.ContainsRune("#+-.:=@_", c)) {
			return c
		}
		return '_'
	}, v)
}
