// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
)

// placeholders are what firmware and disks give in place of a value that
// nobody set.
var placeholders = map[string]bool{
	"none": true, "n/a": true, "na": true, "null": true, "unknown": true, "default": true, "default string": true,
	"to be filled by o.e.m.": true, "to be filled by o.e.m": true, "not specified": true, "not applicable": true,
	"not available": true, "system serial number": true, "system product name": true, "system manufacturer": true,
	"03000200-0400-0500-0006-000700080009": true,
}

// placeholder says whether a value identifies nothing.
func placeholder(v string) bool {
	v = strings.ToLower(strings.TrimSpace(v))
	bare := strings.Map(func(c rune) rune {
		if strings.ContainsRune("-: ._", c) {
			return -1
		}
		return c
	}, v)
	return bare == "" || placeholders[v] || strings.Trim(bare, "0") == "" || strings.Trim(bare, "f") == "" ||
		strings.HasPrefix(bare, "0123456789") || strings.HasPrefix(bare, "123456789")
}

// value makes the value of an identity: lower case, trimmed, empty when it
// identifies nothing.
func value(s string) string {
	s = strings.ToLower(clean(s, maxIdent))
	if placeholder(s) {
		return ""
	}
	return s
}

// hexOnly drops what separates the digits of a number; empty when there is
// anything but hexadecimal digits, or more of them than an identity has.
func hexOnly(s string) string {
	s = strings.ToLower(strings.NewReplacer("-", "", " ", "", ":", "").Replace(s))
	if len(s) > maxIdent || strings.Trim(s, "0123456789abcdef") != "" {
		return ""
	}
	return s
}

// wwid reads a name that is unique in the world as the kernel or udev
// write it: naa.5000…, 0x5000…, eui.…, uuid.…. Names that are made up of a
// model and a serial number (t10, nvme) are none.
func wwid(s string) (Identity, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	typ, rest, ok := strings.Cut(s, ".")
	if v, hex := strings.CutPrefix(s, "0x"); hex {
		typ, rest, ok = "naa", v, true
	}
	if rest = hexOnly(rest); !ok || placeholder(rest) {
		return Identity{}, false
	}
	switch {
	case typ == "naa" && (len(rest) == 16 || len(rest) == 32):
		return Identity{IDNAA, rest}, true
	case typ == "eui" && len(rest) == 32:
		return Identity{IDNGUID, rest}, true
	case typ == "eui" && (len(rest) == 16 || len(rest) == 24):
		return Identity{IDEUI, rest}, true
	case typ == "uuid" && len(rest) == 32:
		return Identity{IDUUID, rest}, true
	}
	return Identity{}, false
}

// diskIDs collects the identities of a disk, the strongest first.
func diskIDs(f fields, table string) []Identity {
	var ids []Identity
	add := func(i Identity) {
		if i.Value != "" && id(ids, i.Kind) == "" {
			ids = append(ids, i)
		}
	}
	for _, s := range []string{f["wwid"], f["udevwwn"], "eui." + f["nguid"], "eui." + f["eui"]} {
		if i, ok := wwid(s); ok {
			add(i)
		}
	}
	// the kernel gives the NGUID as the UUID of a disk that has none
	if i, ok := wwid("uuid." + f["uuid"]); ok && i.Value != id(ids, IDNGUID) {
		add(i)
	}
	slices.SortStableFunc(ids, func(a, b Identity) int { return strength(a.Kind) - strength(b.Kind) })
	// udev gives the WWID of some disks as their serial number
	isWWID := func(v string) bool {
		return slices.ContainsFunc(ids, func(i Identity) bool {
			v := hexOnly(strings.TrimPrefix(v, "0x"))
			return i.Value == v || i.Value == strings.TrimPrefix(v, "3")
		})
	}
	add(Identity{IDSerialVPD, value(f["vpd"])})
	add(Identity{IDSerialNVMe, value(f["nvme"])})
	for _, k := range []string{"udevscsi", "udev", "serial"} {
		if v := value(f[k]); v != "" && !isWWID(v) {
			add(Identity{IDSerialUdev, v})
		}
	}
	if n := f.num("nsid"); n > 0 {
		add(Identity{IDNamespace, strconv.FormatInt(n, 10)})
	}
	add(Identity{IDTable, table})
	if ids == nil {
		ids = []Identity{}
	}
	return ids
}

func strength(kind string) int {
	return slices.Index([]string{IDNAA, IDNGUID, IDUUID, IDEUI, IDSerialVPD, IDSerialNVMe, IDSerialUdev, IDNamespace, IDTable}, kind)
}

// strong says whether a kind of identity is the disk's own, and not only
// of what is written on it.
func strong(kind string) bool {
	return isWWIDKind(kind) || kind == IDSerialNVMe || kind == IDSerialVPD || kind == IDSerialUdev
}

func isWWIDKind(kind string) bool {
	return kind == IDNAA || kind == IDEUI || kind == IDNGUID || kind == IDUUID
}

// digest is the first n hexadecimal digits of the SHA-256 over the lines.
func digest(n int, lines ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])[:n]
}

// key makes the key of a disk: of its strongest identity and its size, so
// that the same disk has the same key in another look, and another disk
// never has it. name is for the disks that have none: theirs is good for
// one boot only.
func (d *Disk) key(name string) string {
	what := "name=" + name
	if len(d.IDs) > 0 {
		what = d.IDs[0].Kind + "=" + d.IDs[0].Value
		if n := id(d.IDs, IDNamespace); n != "" && !isWWIDKind(d.IDs[0].Kind) {
			what += " nsid=" + n
		}
	}
	return "d" + digest(10, what, strconv.FormatInt(d.Size, 10))
}

// sameDisk says whether two devices of one look are the same disk (two
// paths to it): one WWID, or one serial number and size, unless their
// WWIDs of one type, or their namespaces, differ.
func sameDisk(a, b *Disk) bool {
	differ, serial := false, false
	for _, i := range a.IDs {
		v := id(b.IDs, i.Kind)
		switch {
		case v == "":
		case isWWIDKind(i.Kind) && v == i.Value:
			return true
		case isWWIDKind(i.Kind) || i.Kind == IDNamespace:
			differ = differ || v != i.Value
		case strong(i.Kind) && v == i.Value:
			serial = true
		}
	}
	return serial && !differ && a.Size == b.Size
}

// SameDisk finds the disk of t that is a, a disk of s: the size is equal,
// no kind of identity that both have differs, and a serial number or a
// WWID is equal. Where neither has one, the partition table or the
// contents have to be the same. It returns false when none fits, and when
// more than one does: then nothing may be written on the strength of it.
func (s *Survey) SameDisk(a Disk, t *Survey) (*Disk, bool) {
	if t == nil {
		return nil, false
	}
	var found *Disk
	for i := range t.Disks {
		b := &t.Disks[i]
		if !s.fits(&a, b, t) {
			continue
		}
		if found != nil {
			return nil, false
		}
		found = b
	}
	return found, found != nil
}

func (s *Survey) fits(a, b *Disk, t *Survey) bool {
	if a.Size != b.Size {
		return false
	}
	equal, known := false, false
	for _, i := range a.IDs {
		v := id(b.IDs, i.Kind)
		if v != "" && v != i.Value {
			return false
		}
		if strong(i.Kind) {
			known = true
			equal = equal || v == i.Value
		}
	}
	if equal {
		return true
	}
	if known || slices.ContainsFunc(b.IDs, func(i Identity) bool { return strong(i.Kind) }) {
		return false
	}
	if v := id(a.IDs, IDTable); v != "" && v == id(b.IDs, IDTable) {
		return true
	}
	mine := s.contentsOf(a.Key)
	return len(mine) > 0 && slices.Equal(mine, t.contentsOf(b.Key))
}

// contentsOf lists the identities of all that lies on a disk, sorted.
func (s *Survey) contentsOf(disk string) []string {
	if s == nil {
		return nil
	}
	x := s.lookup()
	var out []string
	for i := range s.Things {
		if slices.Contains(x.disks(s.Things[i].Key), disk) {
			for _, c := range s.Things[i].Contents {
				out = append(out, c.Kind+"="+c.Value)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// lookup finds the things of a survey by key, what each lies on and what
// lies on it.
type lookup struct {
	thing  map[string]*Thing
	disk   map[string]*Disk
	above  map[string][]string
	on     map[string][]string // disks, by the key of a thing
	system map[string]bool     // what a system lies on, and the system's own things
}

func (s *Survey) lookup() *lookup {
	x := &lookup{map[string]*Thing{}, map[string]*Disk{}, map[string][]string{}, map[string][]string{}, map[string]bool{}}
	for i := range s.Disks {
		x.disk[s.Disks[i].Key] = &s.Disks[i]
	}
	for i := range s.Things {
		x.thing[s.Things[i].Key] = &s.Things[i]
		for _, k := range s.Things[i].On {
			x.above[k] = append(x.above[k], s.Things[i].Key)
		}
	}
	var down func(key string)
	down = func(key string) {
		if t := x.thing[key]; t != nil && !x.system[key] {
			x.system[key] = true
			for _, k := range t.On {
				down(k)
			}
		}
	}
	for i := range s.Things {
		if t := &s.Things[i]; t.Role == RoleSystem || t.Role == RoleBoot || t.Role == RoleSwap {
			down(t.Key)
		}
	}
	// a volume whose physical volumes were not found lies somewhere in its
	// group
	on := map[string][]string{}
	for i := range s.Groups {
		g := &s.Groups[i]
		if g.Kind != GroupLVM || len(g.Disks) == 0 {
			continue
		}
		for _, k := range g.Members {
			if len(x.disks(k)) == 0 {
				on[k] = g.Disks
			}
		}
	}
	x.on = on
	return x
}

// astray says that nobody can tell on which disk a thing lies: it lies in a
// file (a loop device), or on a physical volume that was not found. What
// happens to it when a disk is erased is not known then.
func (x *lookup) astray(t *Thing) bool { return len(x.disks(t.Key)) == 0 }

// disks are the keys of the disks under a thing (or the disk itself).
func (x *lookup) disks(key string) []string {
	if x.disk[key] != nil {
		return []string{key}
	}
	if d, ok := x.on[key]; ok {
		return d
	}
	x.on[key] = nil // a survey whose things lie on each other ends here
	var out []string
	if t := x.thing[key]; t != nil {
		have := map[string]bool{}
		for _, k := range t.On {
			for _, d := range x.disks(k) {
				if !have[d] {
					have[d] = true
					out = append(out, d)
				}
			}
			if len(out) == len(x.disk) {
				break
			}
		}
	}
	x.on[key] = out
	return out
}

// upward calls f for a thing and everything that lies on it.
func (x *lookup) upward(key string, seen map[string]bool, f func(t *Thing)) {
	if seen[key] {
		return
	}
	seen[key] = true
	if t := x.thing[key]; t != nil {
		f(t)
	}
	for _, k := range x.above[key] {
		x.upward(k, seen, f)
	}
}

// Hash is a checksum over what is on the disks: their identities, places,
// sizes and what is held. It does not depend on the names of devices, on
// what is mounted, on how much is used or on the time. Two looks from the
// same kind of system (Survey.From) in which the same volumes and
// containers are open have the same when nothing came, went or moved. The
// system that runs and a rescue system open different ones: compare looks
// from both by SameDisk and by the identities of the things.
func (s *Survey) Hash() string {
	join := func(ids []Identity) string {
		var out []string
		for _, i := range ids {
			out = append(out, i.Kind+"="+i.Value)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	var lines []string
	disks := map[string]string{}
	for _, d := range s.Disks {
		disks[d.Key] = join(d.IDs) + "|" + strconv.FormatInt(d.Size, 10)
		lines = append(lines, "disk|"+disks[d.Key]+"|"+d.Samples)
	}
	for _, t := range s.Things {
		place := slices.Clone(t.Place)
		for i := range place {
			// the key of a disk without identities is made of its name
			if key, sector, ok := strings.Cut(place[i].Value, ":"); ok && place[i].Kind == IDStart {
				place[i].Value = disks[key] + ":" + sector
			}
		}
		lines = append(lines, strings.Join([]string{"thing", t.Kind, t.Holds, join(t.Contents), join(place),
			strconv.FormatInt(t.Start, 10), strconv.FormatInt(t.Size, 10)}, "|"))
	}
	for _, g := range s.Groups {
		lines = append(lines, strings.Join([]string{"group", g.Kind, g.UUID, strconv.Itoa(g.Missing)}, "|"))
	}
	if s.TooMany > 0 {
		lines = append(lines, "too many|"+strconv.Itoa(s.TooMany))
	}
	slices.Sort(lines)
	return digest(64, append([]string{"format " + strconv.Itoa(s.Format)}, lines...)...)
}
