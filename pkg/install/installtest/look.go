// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
)

// look writes what the script of package disks writes on a machine whose
// disks are as s describes them.
type look struct {
	s    *disks.Survey
	out  strings.Builder
	dev  map[string]string // the kernel's name, by the key of a disk or a thing
	num  map[string]string // the device's numbers, by its name
	on   map[string]*disks.Thing
	disk map[string]*disks.Disk
}

// What the script reads of a disk or a partition without a signature, and
// the checksums of that much of zeros and of something else.
const (
	sampleSize = "75497472"
	zerosSum   = "3db0cafd8b4f62b468524b2b975318814b193dd89edfa89bfd4ee86c2a39a4af"
)

// The types of partitions (GPT).
const (
	typeEFI   = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	typeSwap  = "0657fd6d-a4ab-43c4-84e5-0933c84b4f4f"
	typeLinux = "0fc63daf-8483-4772-8e79-3d69d8477de4"
)

// escaped is a field as the script writes it.
func escaped(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x21 || c == '\\' || c > 0x7e {
			fmt.Fprintf(&b, "\\%03o", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// line writes a record; a field KEY= without a value is left out.
func (l *look) line(fields ...string) {
	var kept []string
	for i, f := range fields {
		if k, v, ok := strings.Cut(f, "="); i > 0 && ok && v == "" && k != "" {
			continue
		}
		kept = append(kept, escaped(f))
	}
	l.out.WriteString(strings.Join(kept, "\t") + "\n")
}

// row writes a record whose fields have no names: an empty one stays.
func (l *look) row(fields ...string) {
	for i := range fields {
		fields[i] = escaped(fields[i])
	}
	l.out.WriteString(strings.Join(fields, "\t") + "\n")
}

func num(n int64) string { return strconv.FormatInt(n, 10) }

// identity is the value of an identity; empty when there is none.
func identity(ids []disks.Identity, kind string) string {
	for _, i := range ids {
		if i.Kind == kind {
			return i.Value
		}
	}
	return ""
}

func bare(uuid string) string { return strings.ReplaceAll(uuid, "-", "") }

// group is the group of a kind with this UUID, or the one whose volume has
// this name.
func (l *look) group(kind, uuid, volume string) *disks.Group {
	for i := range l.s.Groups {
		g := &l.s.Groups[i]
		if g.Kind == kind && (uuid != "" && g.UUID == uuid || volume != "" && strings.HasPrefix(volume, g.Name+"/")) {
			return g
		}
	}
	return nil
}

// render writes the output of a look. mode is disks.FromRunning or
// FromRescue; in the system that runs, what has a place (Thing.At) is
// mounted there. With FromDisks nothing but the devices is in it.
// memory says that the system is a rescue system.
func render(s *disks.Survey, marker, mode, boot string, folders, memory bool) (string, error) {
	l := &look{s: s, dev: map[string]string{}, num: map[string]string{}, on: map[string]*disks.Thing{}, disk: map[string]*disks.Disk{}}
	section := func(name string) { l.out.WriteString(marker + " " + name + "\n") }
	arch := map[string]string{"arm64": "aarch64"}[s.Arch]
	if arch == "" {
		arch = "x86_64"
	}
	section("about")
	for _, f := range [][]string{{"format", "1"}, {"mode", mode}, {"uid", "0"}, {"arch", arch}, {"firmware", or(s.Firmware, "uefi")}, {"boot", boot}, {"uptime", "42"}, {"now", num(time.Now().Unix())},
		{"machine", "vendor=" + s.Machine.Vendor, "product=" + s.Machine.Product, "serial=" + s.Machine.Serial, "uuid=" + s.Machine.UUID},
		{"tools", "blkid", "lvs", "mdadm", "btrfs", "dumpe2fs", "xfs_db", "sha256sum", "timeout"}} {
		l.line(f...)
	}
	if memory {
		l.line("memory", "1")
	}
	section("devices")
	if err := l.devices(); err != nil {
		return "", err
	}
	if mode == disks.FromDisks {
		section("end ok")
		return l.out.String(), nil
	}
	if mode == disks.FromRunning {
		section("mounts")
		l.mounts()
	}
	section("signatures")
	if err := l.signatures(); err != nil {
		return "", err
	}
	section("volumes")
	l.volumes()
	section("sets")
	l.sets()
	section("unmounted")
	for i := range s.Things {
		if t := &s.Things[i]; filesystem(t) && t.Used >= 0 {
			l.line("super", l.dev[t.Key], "blocks="+num(t.Used), "free=0", "block=1")
		}
	}
	section("systems")
	if err := l.systems(mode, folders); err != nil {
		return "", err
	}
	section("samples")
	l.samples()
	section("end ok")
	return l.out.String(), nil
}

// filesystem says whether a thing holds something whose use is known.
func filesystem(t *disks.Thing) bool {
	switch t.Holds {
	case "", disks.HoldsBytes, "LVM2_member", "linux_raid_member", "crypto_LUKS", "swap":
		return false
	}
	return true
}

// devices writes the disks and what lies on them as the kernel knows them.
func (l *look) devices() error {
	minor := 0
	dev := func(key, name string) error {
		switch {
		case key == "" || l.dev[key] != "":
			return fmt.Errorf("%s: no key of its own: %q", name, key)
		case name == "" || l.num[name] != "":
			return fmt.Errorf("two disks or partitions with the name %q", name)
		}
		minor++
		l.dev[key], l.num[name] = name, "8:"+strconv.Itoa(minor)
		return nil
	}
	for i := range l.s.Disks {
		d := &l.s.Disks[i]
		if err := dev(d.Key, d.Name); err != nil {
			return err
		}
		l.disk[d.Key] = d
		f := []string{"dev", d.Name, "dev=" + l.num[d.Name], "size=" + num(d.Size/512), "writes=0", "model=" + d.Model}
		if d.ReadOnly {
			f = append(f, "ro=1")
		}
		switch d.Kind {
		case disks.DiskHDD:
			f = append(f, "rotational=1", "vendor=ATA")
		case disks.DiskUSB:
			f = append(f, "usb=1")
		case disks.DiskVolume:
			f = append(f, "vendor=HC")
		case disks.DiskVirtual:
			f = append(f, "vendor=QEMU")
		case disks.DiskRAID:
			f = append(f, "driver=megaraid_sas")
		}
		for _, id := range d.IDs {
			name, ok := map[string]string{disks.IDNAA: "wwid=naa.", disks.IDNGUID: "nguid=", disks.IDEUI: "eui=", disks.IDUUID: "uuid=", disks.IDSerialVPD: "vpd=",
				disks.IDSerialNVMe: "nvme=", disks.IDSerialUdev: "udevscsi=", disks.IDNamespace: "nsid="}[id.Kind]
			if !ok && id.Kind != disks.IDTable {
				return fmt.Errorf("disk %s: an unknown identity %q", d.Name, id.Kind)
			}
			if ok {
				f = append(f, name+id.Value)
			}
		}
		l.line(f...)
	}
	maps := 0
	for done := false; !done; {
		done = true
		for i := range l.s.Things {
			t := &l.s.Things[i]
			if l.on[t.Key] != nil {
				continue
			}
			var under []string
			for _, k := range t.On {
				if l.dev[k] == "" {
					under = nil
					break
				}
				under = append(under, l.dev[k])
			}
			if len(under) == 0 {
				// (what it lies on may come later in the list)
				continue
			}
			done = false
			if t.Key == "" || l.dev[t.Key] != "" {
				return fmt.Errorf("%s: no key of its own: %q", t.Name, t.Key)
			}
			l.on[t.Key] = t
			slaves, size := "slaves="+strings.Join(under, ","), "size="+num(t.Size/512)
			lv := identity(t.Contents, disks.IDVolume)
			switch {
			case len(t.Needs) > 0:
				return fmt.Errorf("%s needs something elsewhere: that is not played", t.Name)
			case t.Kind == disks.KindPartition:
				d := l.disk[t.On[0]]
				if d == nil || !strings.HasPrefix(t.Name, d.Name) {
					return fmt.Errorf("the partition %s lies on no disk of its name", t.Name)
				}
				if err := dev(t.Key, t.Name); err != nil {
					return err
				}
				n := t.Name[len(strings.TrimRight(t.Name, "0123456789")):]
				l.line("dev", t.Name, "dev="+l.num[t.Name], size, "writes=0", "parent="+d.Name, "part="+or(n, "1"), "start="+num(t.Start/512))
			case t.Kind == disks.KindWholeDisk:
				if l.disk[t.On[0]] == nil {
					return fmt.Errorf("%s is over a whole disk, and lies on none", t.Name)
				}
				l.dev[t.Key] = under[0]
			case t.Inactive && (t.Kind == disks.KindArray || lv != ""):
				// the kernel does not know it
				l.dev[t.Key] = "-"
			case t.Kind == disks.KindArray:
				name := t.Name
				if !strings.HasPrefix(name, "md") {
					return fmt.Errorf("the array %s: the kernel calls one that runs md and a number", name)
				}
				if err := dev(t.Key, name); err != nil {
					return err
				}
				level, missing := "raid1", 0
				if g := l.group(disks.GroupArray, identity(t.Contents, disks.IDArray), ""); g != nil {
					level, missing = or(g.Level, level), g.Missing
				}
				l.line("dev", name, "dev="+l.num[name], size, "writes=0", slaves, "virtual=1", "md="+level, "mdmeta=1.2", "mdmissing="+strconv.Itoa(missing))
			case t.Kind == disks.KindVolume && lv != "", t.Kind == disks.KindContainer:
				f := []string{"dm=" + t.Name, "dmuuid=CRYPT-LUKS2-" + bare(identity(t.Contents, disks.IDLUKS)) + "-" + t.Name}
				if t.Kind == disks.KindVolume {
					g := l.group(disks.GroupLVM, "", t.Name)
					if g == nil {
						return fmt.Errorf("the volume %s has no group of its name", t.Name)
					}
					f = []string{"dm=" + doubled(g.Name) + "-" + doubled(strings.TrimPrefix(t.Name, g.Name+"/")), "dmuuid=LVM-" + bare(g.UUID) + bare(lv)}
				}
				name := "dm-" + strconv.Itoa(maps)
				maps++
				if err := dev(t.Key, name); err != nil {
					return err
				}
				l.line(append([]string{"dev", name, "dev=" + l.num[name], size, "writes=0", slaves, "virtual=1"}, f...)...)
			default:
				return fmt.Errorf("%s: a %s of this kind is not played", t.Name, t.Kind)
			}
		}
	}
	for _, t := range l.s.Things {
		if l.on[t.Key] == nil {
			return fmt.Errorf("%s lies on nothing that is described", t.Name)
		}
	}
	return nil
}

// signatures writes what blkid reads of each device.
func (l *look) signatures() error {
	tables := map[string]bool{}
	for _, t := range l.s.Things {
		if t.Kind == disks.KindPartition {
			tables[t.On[0]] = true
		}
	}
	signed := map[string]bool{}
	sig := func(name string, f ...string) {
		signed[name] = true
		l.line(append([]string{"sig", name, "status=0"}, f...)...)
	}
	for _, t := range l.s.Things {
		name := l.dev[t.Key]
		if name == "-" || t.Holds == "" && t.Kind != disks.KindPartition {
			continue
		}
		var f []string
		uuid := ""
		switch t.Holds {
		case "", disks.HoldsBytes:
		case "LVM2_member":
			uuid = identity(t.Contents, disks.IDPV)
		case "linux_raid_member":
			uuid = identity(t.Contents, disks.IDArray)
		case "crypto_LUKS":
			uuid = identity(t.Contents, disks.IDLUKS)
		case "gpt", "dos", "bcache", "drbd", "ceph_bluestore":
			return fmt.Errorf("%s: %s is not played", t.Name, t.Holds)
		default:
			uuid = identity(t.Contents, disks.IDFS)
			f = append(f, "sub="+identity(t.Contents, disks.IDBtrfsDevice))
		}
		if t.Holds != "" && t.Holds != disks.HoldsBytes {
			f = append(f, "label="+t.Label, "uuid="+uuid, "type="+t.Holds)
		}
		if t.Kind == disks.KindPartition {
			typ := typeLinux
			switch {
			case t.Role == disks.RoleBoot && t.Holds == "vfat":
				typ = typeEFI
			case t.Holds == "swap":
				typ = typeSwap
			}
			if part := identity(t.Place, disks.IDPartition); part != "" || l.disk[t.On[0]].Table != "" {
				f = append(f, "scheme=gpt", "part="+part, "parttype="+typ)
			} else {
				f = append(f, "scheme=dos", "parttype=0x83")
			}
		}
		if t.Kind == disks.KindWholeDisk && tables[t.On[0]] {
			return fmt.Errorf("%s has partitions, and something over the whole disk", t.Name)
		}
		sig(name, f...)
	}
	for _, d := range l.s.Disks {
		switch {
		case signed[d.Name]:
		case d.Table != "":
			sig(d.Name, "tableid="+d.Table, "table=gpt")
		case tables[d.Key]:
			sig(d.Name, "table=dos")
		default:
			l.line("sig", d.Name, "status=2")
		}
	}
	return nil
}

// volumes writes LVM's reports.
func (l *look) volumes() {
	for _, t := range l.s.Things {
		if t.Holds != "LVM2_member" {
			continue
		}
		group, attr := identity(t.Contents, disks.IDGroup), "a--"
		switch {
		case group == "" && t.Role == disks.RoleClosed:
			// in use, and its group's metadata is gone
			attr = "u--"
		case group == "":
			attr = "---"
		}
		l.row("pv", identity(t.Contents, disks.IDPV), group, attr, "/dev/"+l.dev[t.Key])
	}
	l.row("ran", "pvs", "0")
	for _, g := range l.s.Groups {
		if g.Kind == disks.GroupLVM {
			l.row("vg", g.UUID, num(g.Size), num(g.Free), strconv.Itoa(g.Missing), g.Name)
		}
	}
	l.row("ran", "vgs", "0")
	for _, t := range l.s.Things {
		g := l.group(disks.GroupLVM, "", t.Name)
		if t.Kind != disks.KindVolume || g == nil {
			continue
		}
		var on []string
		for _, k := range t.On {
			on = append(on, "/dev/"+l.dev[k]+"(0)")
		}
		l.row("lv", g.UUID, identity(t.Contents, disks.IDVolume), num(t.Size), "linear", "", "", strings.TrimPrefix(t.Name, g.Name+"/"), "", strings.Join(on, ","))
	}
	l.row("ran", "lvs", "0")
}

// sets writes the arrays and the file systems over several disks.
func (l *look) sets() {
	for _, g := range l.s.Groups {
		switch g.Kind {
		case disks.GroupArray:
			name := g.Name
			if n := strings.TrimPrefix(name, "md"); n != "" && strings.Trim(n, "0123456789") == "" {
				name = n
			}
			f := []string{"level=" + g.Level, "uuid=" + g.UUID, "name=" + name}
			var members []string
			for _, k := range g.Members {
				if t := l.on[k]; t != nil && t.Holds == "linux_raid_member" {
					members = append(members, l.dev[k])
				} else if t != nil && l.dev[k] != "-" {
					l.line(append([]string{"array", l.dev[k]}, f...)...)
				}
			}
			for _, m := range members {
				l.line(append([]string{"member", m, "devices=" + strconv.Itoa(len(members)+g.Missing)}, f...)...)
			}
		case disks.GroupBtrfs:
			l.row("btrfs", g.UUID, strconv.Itoa(len(g.Members)+g.Missing), strconv.Itoa(len(g.Members)), "-1")
		}
	}
}

// mounts writes what the system that runs has mounted: everything with a
// place.
func (l *look) mounts() {
	for _, t := range l.s.Things {
		name := l.dev[t.Key]
		if name == "-" {
			continue
		}
		for _, at := range t.At {
			l.row("mount", l.num[name], t.Holds, "/", at, "/dev/"+name, "-")
		}
		if t.Holds == "swap" {
			l.row("swap", "/dev/"+name)
		}
	}
}

// systems writes the systems and where the first one mounts what has a
// place.
func (l *look) systems(mode string, folders bool) error {
	placed := slices.ContainsFunc(l.s.Things, func(t disks.Thing) bool { return len(t.At) > 0 })
	if placed && len(l.s.Systems) == 0 {
		return fmt.Errorf("something is mounted (At), and no system is described that mounts it")
	}
	for i, s := range l.s.Systems {
		if mode == disks.FromRunning && i > 0 {
			break
		}
		root := l.on[s.Root]
		if s.Root != "" && root == nil {
			return fmt.Errorf("the root of %s is not described", s.Name)
		}
		// the name is made of the ID and the version where the ID is known
		name := strings.TrimSpace(strings.TrimSuffix(s.Name, s.Version))
		l.line("system", or(l.dev[s.Root], "-"), "id="+s.ID, "version_id="+s.Version, "name="+name, "host="+s.HostName)
		if i == 0 {
			for _, t := range l.s.Things {
				for _, at := range t.At {
					if at == "/" {
						continue
					}
					spec := "UUID=" + identity(t.Contents, disks.IDFS)
					if part := identity(t.Place, disks.IDPartition); part != "" {
						spec = "PARTUUID=" + part
					} else if identity(t.Contents, disks.IDVolume) != "" {
						spec = "/dev/" + t.Name
					}
					l.row("fstab", spec, at, or(t.Holds, "auto"), "defaults")
				}
			}
		}
		if root == nil {
			continue
		}
		for _, f := range root.Folders {
			kib := "-"
			if f.Size >= 0 {
				kib = num(f.Size / 1024)
			}
			l.row("folder", f.Path, kib)
			if folders {
				l.row("dir", f.Path, kib)
			}
		}
	}
	return nil
}

// samples writes what was read of what has no signature: zeros where
// nothing is, something where there are bytes.
func (l *look) samples() {
	sample := func(name string, zeros bool, sum string) {
		set := "0"
		if !zeros {
			x := sha256.Sum256([]byte("bytes of " + name))
			set, sum = "1", or(sum, hex.EncodeToString(x[:]))
		}
		l.row("sample", name, sampleSize, sampleSize, set, or(sum, zerosSum))
	}
	holds := map[string]bool{}
	for _, t := range l.s.Things {
		for _, k := range t.On {
			holds[k] = true
		}
		if name := l.dev[t.Key]; name != "-" && (t.Holds == "" || t.Holds == disks.HoldsBytes) {
			sum := ""
			if t.Kind == disks.KindWholeDisk {
				sum = l.disk[t.On[0]].Samples
			}
			sample(name, t.Holds == "", sum)
		}
	}
	for _, d := range l.s.Disks {
		switch {
		case holds[d.Key]:
		case d.Table != "":
			l.row("beside", d.Name, sampleSize, sampleSize, "0")
		default:
			sample(d.Name, true, d.Samples)
		}
	}
}

// see is what a look in a rescue system says of disks as s describes them.
func see(s *disks.Survey, boot string) (*disks.Survey, error) {
	marker := disks.NewMarker()
	out, err := render(s, marker, disks.FromRescue, boot, false, false)
	if err != nil {
		return nil, err
	}
	return disks.Parse(marker, []byte(out))
}

// missed is the first thing of a description that a look does not say; what
// the description leaves empty is the look's to say.
func missed(want, got *disks.Survey) error {
	names := func(s *disks.Survey, keys []string) []string {
		out := []string{}
		for _, k := range keys {
			for _, d := range s.Disks {
				if d.Key == k {
					out = append(out, d.Name)
				}
			}
			for _, t := range s.Things {
				if t.Key == k {
					out = append(out, t.Name)
				}
			}
		}
		slices.Sort(out)
		return out
	}
	differ := func(of, what string, want, got any) error {
		return fmt.Errorf("%s: its %s is described as %v, and a look says %v", of, what, want, got)
	}
	for _, w := range want.Disks {
		i := slices.IndexFunc(got.Disks, func(d disks.Disk) bool { return d.Name == w.Name })
		if i < 0 {
			return fmt.Errorf("the look has no disk %s", w.Name)
		}
		g := got.Disks[i]
		ids := slices.DeleteFunc(slices.Clone(g.IDs), func(i disks.Identity) bool { return i.Kind == disks.IDTable })
		switch {
		case w.Size != g.Size:
			return differ(w.Name, "size", w.Size, g.Size)
		case w.Kind != "" && w.Kind != g.Kind:
			return differ(w.Name, "kind", w.Kind, g.Kind)
		case w.Model != g.Model:
			return differ(w.Name, "model", w.Model, g.Model)
		case w.Table != g.Table:
			return differ(w.Name, "table", w.Table, g.Table)
		case w.Unusable != g.Unusable:
			return differ(w.Name, "reason to leave it alone", w.Unusable, g.Unusable)
		case w.Word != "" && w.Word != g.Word:
			return differ(w.Name, "word", w.Word, g.Word)
		}
		for _, id := range w.IDs {
			if id.Kind != disks.IDTable && !slices.Contains(ids, id) {
				return differ(w.Name, "identities", w.IDs, g.IDs)
			}
		}
	}
	for _, w := range want.Things {
		i := slices.IndexFunc(got.Things, func(t disks.Thing) bool {
			return t.Kind == w.Kind && t.Name == w.Name && slices.Equal(names(want, w.On), names(got, t.On))
		})
		if i < 0 {
			return fmt.Errorf("the look has no %s %s on %s", w.Kind, w.Name, strings.Join(names(want, w.On), ", "))
		}
		g := got.Things[i]
		switch {
		case w.Holds != g.Holds:
			return differ(w.Name, "contents", w.Holds, g.Holds)
		case w.Label != g.Label:
			return differ(w.Name, "label", w.Label, g.Label)
		case w.Start != g.Start:
			return differ(w.Name, "start", w.Start, g.Start)
		case !w.Inactive && w.Size != g.Size:
			return differ(w.Name, "size", w.Size, g.Size)
		case w.Used > 0 && w.Used != g.Used:
			return differ(w.Name, "use", w.Used, g.Used)
		case w.Role != "" && w.Role != g.Role:
			return differ(w.Name, "role", w.Role, g.Role)
		case w.Inactive != g.Inactive:
			return differ(w.Name, "state", w.Inactive, g.Inactive)
		}
		for _, at := range w.At {
			if !slices.Contains(g.At, at) {
				return differ(w.Name, "places", w.At, g.At)
			}
		}
		for _, f := range w.Folders {
			if !slices.ContainsFunc(g.Folders, func(x disks.Folder) bool { return x.Path == f.Path && x.Size == f.Size }) {
				return differ(w.Name, "folders", w.Folders, g.Folders)
			}
		}
		for _, id := range w.Contents {
			if !slices.Contains(g.Contents, id) {
				return differ(w.Name, "identities", w.Contents, g.Contents)
			}
		}
		for _, id := range w.Place {
			if id.Kind == disks.IDPartition && !slices.Contains(g.Place, id) {
				return differ(w.Name, "place", w.Place, g.Place)
			}
		}
	}
	if len(want.Things) != len(got.Things) {
		return fmt.Errorf("%d things are described, and a look says %d", len(want.Things), len(got.Things))
	}
	for _, w := range want.Groups {
		if !slices.ContainsFunc(got.Groups, func(g disks.Group) bool {
			return g.Kind == w.Kind && g.Name == w.Name && g.UUID == w.UUID && g.Missing == w.Missing
		}) {
			return fmt.Errorf("the look has no %s group %s with %d missing", w.Kind, w.Name, w.Missing)
		}
	}
	for _, w := range want.Systems {
		if !slices.ContainsFunc(got.Systems, func(g disks.System) bool {
			return (w.Name == "" || g.Name == w.Name) && g.ID == w.ID && g.Version == w.Version && g.HostName == w.HostName
		}) {
			return fmt.Errorf("the look has no system %s %s", or(w.Name, w.ID), w.HostName)
		}
	}
	return nil
}
