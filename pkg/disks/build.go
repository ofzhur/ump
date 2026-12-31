// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Parse reads the output of the script that ran with this marker. It is an
// error when the output is not what the script writes from its first
// section to its end; the error says where, and repeats nothing of it.
// ErrNotInMemory, ErrNotLinux and ErrInstallerRunning are the script's
// refusals.
func Parse(marker string, out []byte) (*Survey, error) {
	r, err := readRaw(marker, out)
	if err != nil {
		return nil, err
	}
	if r.from != FromRunning && r.from != FromRescue && r.from != FromDisks {
		return nil, errors.New("disks: section about: an unknown mode")
	}
	b := newBuilder(r)
	s := b.build()
	for shortened := false; ; shortened = true {
		j, err := json.Marshal(s)
		switch {
		case err != nil:
			return nil, fmt.Errorf("disks: %w", err)
		case len(j) <= MaxSurvey:
			return s, nil
		case shortened:
			return nil, fmt.Errorf("disks: the survey is over %d bytes", MaxSurvey)
		}
		b.tooMany(s, nil)
	}
}

// device is a block device while the survey is made.
type device struct {
	rawDev
	size   int64
	parent *device // of a partition
	parts  []*device
	slaves []*device
	class  class
	lv     *rawLV
	t      *thing // what it is in the survey; nil: passed through to what it lies on
	d      *disk
	busy   bool
	seen   int // the walk that came by last (builder.walk)
}

type class int

const (
	classOther class = iota
	classDisk
	classPart
	classVolume
	classContainer
	classArray
	// classThrough: a layer between (half of a mirror, a path, a pool)
	classThrough
)

// disk and thing are those of the survey with pointers in place of keys.
type disk struct {
	Disk
	dev   *device
	blank bool
}

type thing struct {
	Thing
	dev    *device
	disk   *disk // for partitions and whole disks: the one it is on
	on     []*thing
	above  []*thing
	needs  []*thing
	needed map[*thing]bool // the same as needs
	seen   int             // as device.seen
	sig    fields
	why    string // the note's code of a closed one
	fsID   string
	isPart string // the type of the partition
	vg     string
	tags   fields
	roots  bool
}

type group struct {
	Group
	members []*thing
	disks   []*disk
	// apart are the disks of a mirror that are all here and not in step.
	apart []string
}

type note struct {
	code, text string
	t          *thing
	d          *disk
}

type builder struct {
	r       *raw
	devs    map[string]*device
	order   []*device
	dm      map[string]*device // by name of the device mapper
	disks   []*disk
	things  []*thing
	groups  []*group
	systems []*system
	notes   []note
	pvs     map[string]rawPV // by UUID
	vgs     map[string]rawVG
	lvs     map[string]*rawLV // by the UUIDs of group and volume, without dashes
	caches  map[string][]*device
	marked  map[string]map[*device]bool // the devices under disks that are unusable, by the reason
	named   index
	crowded bool // there is more than a survey lists: nothing more is found out
	walk    int  // the number of the last walk over devices or things, so that each is passed once
	// at are the things that are mounted at a place now.
	at map[string][]*thing
}

// index finds things by what an fstab, a crypttab or a mount names.
type index struct {
	uuid, label, part, partLabel map[string][]*thing
	set                          map[string][]*thing // by what they hold and its UUID
	volume                       map[string][]*thing // by the volume's UUID
	pool                         map[string]*thing   // the first of a ZFS pool, by its name
	path                         map[string]*rawLV   // by the paths of a volume
}

type system struct {
	System
	raw     *rawSystem
	root    *thing
	mounts  []mountLine
	scratch []*thing
}

func newBuilder(r *raw) *builder {
	b := &builder{r: r, devs: map[string]*device{}, dm: map[string]*device{}, pvs: map[string]rawPV{}, vgs: map[string]rawVG{},
		lvs: map[string]*rawLV{}, caches: map[string][]*device{}, marked: map[string]map[*device]bool{}, at: map[string][]*thing{}}
	for _, d := range r.devs {
		if b.devs[d.name] != nil {
			continue
		}
		dev := &device{rawDev: d, size: max(0, times(d.f.num("size"), 512))}
		b.devs[d.name] = dev
		b.order = append(b.order, dev)
		if n := d.f["dm"]; n != "" {
			b.dm[n] = dev
		}
	}
	slices.SortFunc(b.order, func(x, y *device) int { return natural(x.name, y.name) })
	for _, d := range b.order {
		if p := b.devs[d.f["parent"]]; p != nil && p != d {
			d.parent = p
			p.parts = append(p.parts, d)
		}
		for _, s := range strings.Split(d.f["slaves"], ",") {
			if x := b.devs[s]; x != nil && x != d {
				d.slaves = append(d.slaves, x)
			}
		}
		if set := d.f["bcache"]; set != "" {
			b.caches[set] = append(b.caches[set], d)
		}
	}
	for _, p := range r.pvs {
		if _, twice := b.pvs[p.id]; !twice && p.id != "" {
			b.pvs[p.id] = p
		}
	}
	for _, g := range r.vgs {
		b.vgs[g.id] = g
	}
	for _, lv := range r.lvs {
		b.lvs[plainID(lv.vg+lv.id)] = lv
	}
	return b
}

// natural compares names with their numbers as numbers: sda2 before sda10.
func natural(a, b string) int {
	for a != "" && b != "" {
		da, db := digits(a), digits(b)
		if da > 0 && db > 0 {
			na, nb := strings.TrimLeft(a[:da], "0"), strings.TrimLeft(b[:db], "0")
			if len(na) != len(nb) {
				return len(na) - len(nb)
			}
			if c := strings.Compare(na, nb); c != 0 {
				return c
			}
			a, b = a[da:], b[db:]
			continue
		}
		if a[0] != b[0] {
			return int(a[0]) - int(b[0])
		}
		a, b = a[1:], b[1:]
	}
	return len(a) - len(b)
}

func digits(s string) int {
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	return n
}

func (b *builder) note(code string, t *thing, d *disk, format string, args ...any) {
	b.notes = append(b.notes, note{code, cut(fmt.Sprintf(format, args...), maxSentence), t, d})
}

func (b *builder) build() *Survey {
	r := b.r
	s := &Survey{Format: Format, From: r.from, Root: r.root && r.from != FromDisks, InMemory: r.memory || r.from == FromRescue, Boot: clean(r.boot, maxIdent), Uptime: max(0, r.uptime), Firmware: clean(r.firmware, maxIdent)}
	switch s.Arch = clean(r.arch, maxIdent); s.Arch {
	case "x86_64":
		s.Arch = "amd64"
	case "aarch64":
		s.Arch = "arm64"
	}
	for k, to := range map[string]*string{"vendor": &s.Machine.Vendor, "product": &s.Machine.Product, "serial": &s.Machine.Serial, "uuid": &s.Machine.UUID} {
		if v := clean(r.machine[k], maxIdent); !placeholder(v) {
			*to = v
		}
	}
	if r.limit {
		b.note(NoteLimit, nil, nil, "the look did not end in its time")
	}
	if !r.root && r.from != FromDisks {
		b.note(NoteNotRoot, nil, nil, "the login is not root and has no sudo: what is on the disks was not read")
	}
	b.findDisks()
	if r.from == FromDisks {
		b.count()
		b.finish(s)
		return s
	}
	if len(r.many) == 0 {
		b.findThings()
		b.findVolumes()
		b.findArrays()
		b.count()
	}
	if len(r.many) == 0 && !b.crowded {
		b.makeIndex()
		b.findGroups()
		b.readMounts()
		b.readSystems()
		b.findMounts()
		b.findNeeds()
		b.decideRoles()
		b.remarks()
	}
	b.finish(s)
	return s
}

// maxOn is how often a thing can lie on another one: so many keys alone
// fill a survey.
const maxOn = MaxSurvey / 8

// count finds out whether there is more than a survey lists.
func (b *builder) count() {
	on := 0
	for _, t := range b.things {
		on += len(t.on)
	}
	b.crowded = len(b.disks) > maxDisks || len(b.things) > maxThings || on > maxOn
}

// --- disks ---------------------------------------------------------------

var (
	raidModel    = regexp.MustCompile(`(?i)perc|megaraid|smart array|logical volume|raid`)
	raidDriver   = regexp.MustCompile(`^(megaraid.*|hpsa|smartpqi|cciss|aacraid|arcmsr|3w-.*|mpt.*sas)$`)
	virtualMaker = regexp.MustCompile(`(?i)^(qemu|vmware|msft|vbox|xen|google|nutanix|0x1af4)$`)
	virtualModel = regexp.MustCompile(`(?i)qemu|virtual disk|vbox|virtio`)
)

func diskKind(name string, f fields) string {
	vendor, model := clean(f["vendor"], maxIdent), clean(f["model"], maxIdent)
	switch {
	case f["usb"] == "1":
		return DiskUSB
	case vendor == "HC" && model == "Volume":
		return DiskVolume
	case strings.HasPrefix(name, "cciss!"), raidModel.MatchString(model),
		raidDriver.MatchString(f["driver"]) && strings.EqualFold(model, "virtual disk"):
		return DiskRAID
	case strings.HasPrefix(name, "nvme"):
		return DiskNVMe
	case strings.HasPrefix(name, "vd"), strings.HasPrefix(name, "xvd"), virtualMaker.MatchString(vendor), virtualModel.MatchString(model):
		return DiskVirtual
	case f["rotational"] == "1":
		return DiskHDD
	}
	return DiskSSD
}

func (b *builder) findDisks() {
	for _, d := range b.order {
		switch {
		case d.parent != nil:
			d.class = classPart
		case d.f["virtual"] != "1" && d.f["part"] == "":
			d.class = classDisk
			x := &disk{dev: d}
			d.d = x
			if v := d.sig["tableid"]; d.sig["table"] == "gpt" {
				x.Table = value(v)
			}
			x.Name, x.Model, x.Size = clean(d.name, maxName), clean(d.f["model"], maxIdent), d.size
			x.IDs, x.Kind, x.ReadOnly = diskIDs(d.f, x.Table), diskKind(d.name, d.f), d.f["ro"] == "1"
			x.Key = x.key(d.name)
			b.disks = append(b.disks, x)
		}
	}
	// a key is for one disk: those that cannot be told apart get a number
	seen := map[string]int{}
	for _, d := range b.disks {
		if seen[d.Key]++; seen[d.Key] > 1 {
			d.Key += "-" + strconv.Itoa(seen[d.Key])
		}
	}
	if len(b.disks) > maxDisks {
		return
	}
	b.findLinks()
	numbers := map[string]int{}
	for _, d := range b.disks {
		numbers[d.number()]++
	}
	for i, d := range b.disks {
		var as []string
		for j, e := range b.disks {
			if i != j && len(as) < maxAt && sameDisk(&d.Disk, &e.Disk) {
				as = append(as, e.Name)
			}
		}
		number := d.number()
		if d.SeenAs = as; as != nil {
			if numbers[number] == 1 {
				d.sole = number
			}
			d.Unusable = UnusableMultipath
			if d.Name == slices.MinFunc(append(slices.Clone(as), d.Name), natural) {
				b.note(NoteTwice, nil, d, "%s are the same disk under several names", list(append([]string{d.Name}, as...)))
			}
		}
		if t := d.dev.sig["type"]; strings.HasSuffix(t, "_raid_member") && t != "linux_raid_member" {
			d.Unusable = UnusableFirmware
		}
	}
}

// linkForm is a path below /dev/disk as udev has it, without /dev/disk/.
var linkForm = regexp.MustCompile(`^by-(id|path)/[0-9A-Za-z#+.:=@_\\-]{1,200}$`)

// findLinks gives the disks their paths. One that two disks have (two with
// one serial number) leads to whichever came last, and names neither.
func (b *builder) findLinks() {
	has := map[string]int{}
	for _, d := range b.disks {
		for _, l := range strings.Fields(d.dev.f["links"]) {
			if linkForm.MatchString(l) {
				has[l]++
				d.Links = append(d.Links, "/dev/disk/"+l)
			}
		}
	}
	for _, d := range b.disks {
		d.Links = slices.DeleteFunc(d.Links, func(l string) bool { return has[strings.TrimPrefix(l, "/dev/disk/")] > 1 })
		slices.Sort(d.Links)
	}
}

// --- things --------------------------------------------------------------

var (
	dmLayer  = regexp.MustCompile(`_(rimage|rmeta|mimage|mlog|tdata|tmeta|cdata|cmeta|corig|wcorig|iorig|imeta|vdata|vorigin|cvol|pmspare)(_[0-9]+)?$`)
	extended = map[string]bool{"0x5": true, "0xf": true, "0x85": true}
)

// classify says what a device of the kernel's own is (dm, md, bcache).
func (b *builder) classify(d *device) {
	uuid := d.f["dmuuid"]
	switch {
	case d.class != classOther:
	case d.f["md"] != "" || strings.HasPrefix(d.name, "md"):
		d.class = classArray
		if d.f["md"] == "container" {
			d.class = classThrough
		}
		if strings.HasPrefix(d.f["mdmeta"], "external:") {
			b.unusable(d, UnusableFirmware)
		}
	case strings.HasPrefix(uuid, "LVM-"):
		d.class = classVolume
		id, suffix, _ := strings.Cut(strings.TrimPrefix(uuid, "LVM-"), "-")
		d.lv = b.lvs[id]
		if suffix != "" || d.lv != nil && (d.lv.hidden || poolType(d.lv)) || d.lv == nil && dmLayer.MatchString(d.f["dm"]) {
			d.class = classThrough
		}
	case strings.HasPrefix(uuid, "CRYPT-"):
		d.class = classContainer
	case strings.HasPrefix(uuid, "mpath-"):
		d.class = classThrough
		b.unusable(d, UnusableMultipath)
	case strings.HasPrefix(uuid, "part") && strings.Contains(uuid, "-mpath-"):
		d.class = classPart
	case strings.HasPrefix(uuid, "DMRAID-"):
		d.class = classVolume
		b.unusable(d, UnusableFirmware)
	case d.f["dm"] != "" && len(d.slaves) > 0, d.f["bcache"] != "", len(d.slaves) > 0:
		d.class = classVolume
	default:
		d.class = classThrough
	}
}

// unusable marks the disks under a device.
func (b *builder) unusable(d *device, why string) {
	if b.marked[why][d] {
		return
	}
	if b.marked[why] == nil {
		b.marked[why] = map[*device]bool{}
	}
	b.marked[why][d] = true
	if d.d != nil {
		d.d.Unusable = why
	}
	if d.parent != nil {
		b.unusable(d.parent, why)
	}
	for _, s := range d.slaves {
		b.unusable(s, why)
	}
}

func plainID(s string) string { return strings.ReplaceAll(s, "-", "") }

func poolType(lv *rawLV) bool {
	return slices.ContainsFunc(lv.types, func(t string) bool { return strings.HasSuffix(t, "-pool") })
}

func (b *builder) findThings() {
	for _, d := range b.order {
		b.classify(d)
	}
	for _, x := range b.disks {
		d := x.dev
		slices.SortStableFunc(d.parts, func(p, q *device) int { return cmpInt(p.f.num("start"), q.f.num("start")) })
		if d.sig["type"] != "" {
			// a file system over a whole disk can look like a partition
			// that starts with the disk: that is the same thing
			d.parts = slices.DeleteFunc(d.parts, func(p *device) bool {
				if p.f.num("start") != 0 {
					return false
				}
				p.class, p.slaves = classThrough, []*device{d}
				return true
			})
		}
		// the partitions in a set of the firmware are those of the set
		firmware := x.Unusable == UnusableFirmware && d.sig["type"] != ""
		if d.sig["type"] != "" || d.sig["several"] != "" || !slices.ContainsFunc(d.parts, (*device).named) {
			t := b.place(d, KindWholeDisk, x, 0)
			if sample := b.r.samples[d.name]; sample.whole() && d.sig["type"] == "" && d.sig["several"] == "" && d.sig["table"] == "" {
				x.Samples = value(sample.sum)
			}
			if t.Holds == "" {
				// nothing is on it, and that is said of the disk; with an
				// empty partition table it is not blank
				d.t = nil
				x.blank = d.sig["table"] == ""
			} else {
				b.things = append(b.things, t)
			}
		}
		if !firmware {
			b.partitions(d, x)
		}
	}
	for _, d := range b.order {
		b.upper(d)
	}
}

// named says whether a partition is one of its own, and not the frame of
// others.
func (d *device) named() bool { return d.sig["scheme"] != "dos" || !extended[d.sig["parttype"]] }

func cmpInt(a, b int64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// partitions makes the things of a device's partitions.
func (b *builder) partitions(d *device, x *disk) {
	for _, p := range d.parts {
		if p.t != nil || !p.named() {
			continue
		}
		t := b.place(p, KindPartition, x, max(0, times(p.f.num("start"), 512)))
		t.isPart = p.sig["parttype"]
		b.things = append(b.things, t)
	}
}

// place makes the thing of a partition or a whole disk.
func (b *builder) place(d *device, kind string, x *disk, start int64) *thing {
	t := &thing{dev: d, disk: x, sig: d.sig}
	t.Kind, t.Name, t.Size, t.Start = kind, clean(d.name, maxName), d.size, start
	d.t = t
	if v := value(d.sig["part"]); v != "" && d.sig["scheme"] == "gpt" {
		t.Place = append(t.Place, Identity{IDPartition, v})
	}
	if x != nil {
		t.Place = append(t.Place, Identity{IDStart, x.Key + ":" + strconv.FormatInt(start/512, 10)})
	}
	b.content(t)
	return t
}

// content says what is in a thing, from the signature and the samples of
// its device.
func (b *builder) content(t *thing) {
	d, sig := t.dev, t.sig
	t.Used, t.Written = -1, -1
	t.Holds = clean(sig["type"], maxIdent)
	t.Label = clean(unhex(sig["label"]), maxName)
	uuid := strings.ToLower(clean(unhex(sig["uuid"]), maxIdent))
	if placeholder(uuid) {
		uuid = ""
	}
	add := func(kind, v string) {
		if v != "" && id(t.Contents, kind) == "" {
			t.Contents = append(t.Contents, Identity{kind, v})
		}
	}
	switch t.Holds {
	case "":
		t.Label = ""
		sample := b.r.samples[d.name]
		if sig["table"] != "" {
			sample = b.r.beside[d.name]
		}
		switch {
		case !b.r.root:
			t.Holds = HoldsBytes
		case sig["several"] != "":
			t.Holds, t.why = HoldsBytes, NoteBytes
		case sig["table"] != "" && t.Kind != KindWholeDisk:
			// the disk of a virtual machine, or a partitioned array
			t.Holds = clean(sig["table"], maxIdent)
			add(IDFS, value(sig["tableid"]))
		case !sample.whole():
			t.Holds, t.why = HoldsBytes, NoteUnread
		case sample.set != 0:
			// beside a table: a partition that was deleted leaves its bytes
			t.Holds, t.why = HoldsBytes, NoteBytes
		default:
			t.Used = 0
		}
	case "LVM2_member":
		add(IDPV, uuid)
		t.vg = b.pvs[unhex(sig["uuid"])].vg
		add(IDGroup, strings.ToLower(clean(t.vg, maxIdent)))
	case "linux_raid_member":
		add(IDArray, hexOnly(uuid))
	case "crypto_LUKS":
		add(IDLUKS, uuid)
	default:
		add(IDFS, uuid)
		t.fsID = uuid
		if t.Holds == "btrfs" {
			add(IDBtrfsDevice, value(unhex(sig["sub"])))
		}
	}
	if u, ok := b.r.supers[d.name]; ok {
		blocks, free := u.num("blocks"), u.num("free")
		if blocks >= 0 && free >= 0 && free <= blocks {
			t.Used = times(blocks-free, u.num("block"))
			if meta := u.num("meta"); meta > 0 && t.Used > 0 {
				t.Used = max(0, t.Used-meta)
			}
		}
		if at, err := time.Parse("Mon Jan _2 15:04:05 2006", u["written"]); err == nil && b.r.now >= at.Unix() && at.Unix() > 0 {
			t.Written = b.r.now - at.Unix()
		}
	}
	if kib, ok := b.r.space[d.name]; ok && kib >= 0 {
		t.Used = times(kib, 1024)
	}
}

// upper makes the thing of a device over others, after those of what it
// lies on.
func (b *builder) upper(d *device) {
	if d.busy || d.t != nil || d.class == classDisk {
		return
	}
	d.busy = true
	for _, s := range d.slaves {
		b.upper(s)
	}
	kind := ""
	switch d.class {
	case classPart:
		if d.parent != nil {
			b.upper(d.parent)
			if d.parent.d == nil && d.parent.t != nil {
				b.partitions(d.parent, nil)
				for _, p := range d.parent.parts {
					if p.t != nil && p.t.on == nil {
						p.t.on = []*thing{d.parent.t}
					}
				}
			}
			return
		}
		// a partition of a disk with several paths
		kind = KindPartition
	case classVolume:
		kind = KindVolume
		if d.lv != nil && snapshot(d.lv) {
			kind = KindSnapshot
		}
	case classContainer:
		kind = KindContainer
	case classArray:
		kind = KindArray
	default:
		return
	}
	t := &thing{dev: d, sig: d.sig}
	t.Kind, t.Name, t.Size = kind, clean(d.f["dm"], maxName), d.size
	if t.Name == "" {
		t.Name = clean(d.name, maxName)
	}
	switch {
	case d.lv != nil:
		t.Name, t.vg, t.tags = b.lvName(d.lv), d.lv.vg, d.lv.tags
		t.Contents = append(t.Contents, Identity{IDVolume, strings.ToLower(clean(d.lv.id, maxIdent))})
	case strings.HasPrefix(d.f["dmuuid"], "LVM-"):
		// a server without LVM's tools: the kernel's names tell enough
		if vg, lv := lvmIDs(d.f["dmuuid"]); lv != "" {
			t.Contents, t.vg = append(t.Contents, Identity{IDVolume, strings.ToLower(lv)}), vg
			if group, name, ok := lvmNames(d.f["dm"]); ok {
				t.Name = clean(group+"/"+name, maxName)
				if _, known := b.vgs[vg]; !known {
					b.vgs[vg] = rawVG{id: vg, size: -1, free: -1, name: group}
				}
			}
		}
	case strings.HasPrefix(d.f["dmuuid"], "CRYPT-LUKS"):
		if f := strings.SplitN(d.f["dmuuid"], "-", 4); len(f) > 2 && len(f[2]) == 32 && hexOnly(f[2]) != "" {
			u := strings.ToLower(f[2])
			t.Contents = append(t.Contents, Identity{IDLUKS, u[:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:]})
		}
	}
	d.t = t
	t.on = b.under(d)
	for _, o := range b.caches[d.f["bcache"]] {
		if o != d && o.t != nil && o.class != classVolume && o.t.seen != b.walk {
			o.t.seen = b.walk
			t.on = append(t.on, o.t)
		}
	}
	if kind == KindPartition && len(t.on) == 0 {
		t.disk = b.diskUnder(d)
	}
	b.content(t)
	b.things = append(b.things, t)
	if d.lv == nil && t.vg != "" {
		for _, o := range t.on {
			if o.vg == "" {
				o.vg = t.vg
				if o.Holds == "LVM2_member" {
					o.Contents = append(o.Contents, Identity{IDGroup, strings.ToLower(clean(t.vg, maxIdent))})
				}
			}
		}
	}
}

// lvmIDs are the UUIDs of the volume group and the volume in the kernel's
// name LVM-…, with their dashes; empty when it is of another form.
func lvmIDs(uuid string) (vg, lv string) {
	s := strings.TrimPrefix(uuid, "LVM-")
	// LVM makes them of these alone
	other := func(c rune) bool {
		return !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '!' || c == '#')
	}
	if len(s) != 64 || strings.ContainsFunc(s, other) {
		return "", ""
	}
	dashed := func(s string) string {
		return strings.Join([]string{s[:6], s[6:10], s[10:14], s[14:18], s[18:22], s[22:26], s[26:]}, "-")
	}
	return dashed(s[:32]), dashed(s[32:])
}

// lvmNames takes the device mapper's name of a volume apart: a dash in a
// name is doubled there, a single one is between group and volume.
func lvmNames(dm string) (vg, lv string, ok bool) {
	vg, lv, ok = strings.Cut(strings.ReplaceAll(dm, "--", "\x00"), "-")
	undo := func(s string) string { return strings.ReplaceAll(s, "\x00", "-") }
	return undo(vg), undo(lv), ok && vg != "" && lv != ""
}

// under are the things a device lies on.
func (b *builder) under(d *device) []*thing {
	b.walk++
	var out []*thing
	var down func(d *device)
	down = func(d *device) {
		for _, s := range d.slaves {
			if s.seen == b.walk {
				continue
			}
			s.seen = b.walk
			if s.t == nil {
				down(s)
			} else if s.t.seen != b.walk {
				s.t.seen = b.walk
				out = append(out, s.t)
			}
		}
	}
	down(d)
	return out
}

func (b *builder) diskUnder(d *device) *disk {
	b.walk++
	var down func(d *device) *disk
	down = func(d *device) *disk {
		if d.d != nil {
			return d.d
		}
		d.seen = b.walk
		for _, s := range d.slaves {
			if s.seen == b.walk {
				continue
			}
			if x := down(s); x != nil {
				return x
			}
		}
		return nil
	}
	return down(d)
}

func snapshot(lv *rawLV) bool { return lv.origin != "" }

func (b *builder) lvName(lv *rawLV) string {
	return clean(b.vgs[lv.vg].name+"/"+lv.name, maxName)
}

// findVolumes adds the logical volumes that are not active.
func (b *builder) findVolumes() {
	open := map[*rawLV]*thing{}
	for _, t := range b.things {
		if t.dev.lv != nil {
			open[t.dev.lv] = t
		}
	}
	closed := map[*thing]*rawLV{}
	for _, lv := range b.r.lvs {
		if lv.hidden || poolType(lv) || open[lv] != nil {
			continue
		}
		t := &thing{dev: &device{}, vg: lv.vg, tags: lv.tags, why: NoteClosed}
		t.Kind, t.Name, t.Size, t.Used, t.Written, t.Holds = KindVolume, b.lvName(lv), max(0, lv.size), -1, -1, HoldsBytes
		t.Inactive = true
		if snapshot(lv) {
			t.Kind = KindSnapshot
		}
		t.Contents = []Identity{{IDVolume, strings.ToLower(clean(lv.id, maxIdent))}}
		closed[t] = lv
		b.things = append(b.things, t)
		t.sig = fields{}
		if slices.ContainsFunc(lv.types, writesWhenOpened) {
			t.sig["lvtype"] = lv.types[0]
		}
	}
	if len(closed) == 0 || len(b.things) > maxThings {
		return
	}
	x := &lvmLayout{byName: map[string]*rawLV{}, members: map[string][]*thing{}, pvs: map[string][]*thing{}}
	for _, lv := range b.r.lvs {
		x.byName[lv.vg+"/"+lv.name] = lv
	}
	for _, t := range b.things {
		if t.Holds == "LVM2_member" {
			u := unhex(t.sig["uuid"])
			x.members[u] = append(x.members[u], t)
		}
	}
	for _, p := range b.r.pvs {
		if at := p.vg + "/" + p.name; b.pvs[p.id] == p {
			x.pvs[at] = append(x.pvs[at], x.members[p.id]...)
			delete(x.members, p.id)
		}
	}
	for _, t := range b.things {
		if lv := closed[t]; lv != nil {
			t.on = b.pvsOf(lv, x)
		}
	}
}

// lvmLayout finds what the volumes lie on: other volumes by "GROUP/NAME",
// things with physical volumes by "GROUP/DEVICE", and by their UUID.
type lvmLayout struct {
	byName       map[string]*rawLV
	pvs, members map[string][]*thing
}

func writesWhenOpened(t string) bool {
	return strings.HasPrefix(t, "raid") || t == "mirror" || t == "cache" || t == "writecache" || t == "integrity" || t == "snapshot"
}

// pvsOf are the things with the physical volumes of a logical one.
func (b *builder) pvsOf(lv *rawLV, x *lvmLayout) []*thing {
	b.walk++
	var out []*thing
	var down func(lv *rawLV)
	down = func(lv *rawLV) {
		lv.seen = b.walk
		for _, p := range x.parts(lv) {
			if p.lv != nil && p.lv.seen != b.walk {
				down(p.lv)
			}
			for _, t := range p.things {
				if t.seen != b.walk {
					t.seen = b.walk
					out = append(out, t)
				}
			}
		}
	}
	down(lv)
	return out
}

// parts are what a volume lies on, each once.
func (x *lvmLayout) parts(lv *rawLV) []lvPart {
	if lv.found {
		return lv.parts
	}
	lv.found = true
	seen := map[string]bool{"": true}
	// the report names the devices of a pool's data, not of its metadata
	for _, on := range append(slices.Clone(lv.on), lv.pool, lv.origin, lv.name+"_tmeta", lv.name+"_cmeta") {
		if seen[on] {
			continue
		}
		seen[on] = true
		p := lvPart{x.byName[lv.vg+"/"+strings.Trim(on, "[]")], x.pvs[lv.vg+"/"+on]}
		if p.lv != nil || p.things != nil {
			lv.parts = append(lv.parts, p)
		}
	}
	return lv.parts
}

// findArrays says what array each running one is, and adds those that do
// not run.
func (b *builder) findArrays() {
	named := map[string]fields{}
	for _, a := range b.r.arrays {
		named[a.dev] = a.f
	}
	info := map[string]fields{}
	for _, m := range b.r.members {
		if u := hexOnly(m.f["uuid"]); u != "" && info[u] == nil {
			info[u] = m.f
		}
	}
	members := map[string][]*thing{}
	for _, t := range b.things {
		if u := id(t.Contents, IDArray); t.Holds == "linux_raid_member" && u != "" {
			members[u] = append(members[u], t)
		}
	}
	running := map[string]bool{}
	for _, t := range slices.Clone(b.things) {
		if t.Kind != KindArray {
			continue
		}
		f := named[t.dev.name]
		uuid := hexOnly(f["uuid"])
		if uuid == "" {
			for _, o := range t.on {
				if uuid = id(o.Contents, IDArray); uuid != "" {
					break
				}
			}
		}
		g := &group{Group: Group{Kind: GroupArray, Name: t.Name, UUID: uuid, Size: t.Size, Free: -1}, members: append([]*thing{t}, t.on...)}
		g.Name = arrayName(f["name"], t.Name)
		if g.Level = arrayLevel(t.dev.f["md"]); g.Level == "" {
			g.Level = arrayLevel(f["level"])
		}
		if uuid != "" {
			running[uuid] = true
			t.Contents = append([]Identity{{IDArray, uuid}}, t.Contents...)
		}
		g.Missing = int(min(max(0, t.dev.f.num("mdmissing")), math.MaxInt16))
		if g.Missing > 0 && g.Level == "raid1" {
			g.apart = apart(t.on, members[uuid], max(f.num("devices"), info[uuid].num("devices")))
		}
		b.groups = append(b.groups, g)
	}
	for _, m := range slices.Clone(b.things) {
		uuid := id(m.Contents, IDArray)
		if m.Holds != "linux_raid_member" || uuid == "" || running[uuid] {
			continue
		}
		running[uuid] = true
		t := &thing{dev: &device{}, sig: fields{}, why: NoteClosed}
		t.Kind, t.Used, t.Written, t.Holds, t.Inactive = KindArray, -1, -1, HoldsBytes, true
		t.Contents, t.on = []Identity{{IDArray, uuid}}, members[uuid]
		name := info[uuid]["name"]
		if name == "" {
			name = unhex(m.sig["label"])
		}
		t.Name = arrayName(name, "md")
		b.things = append(b.things, t)
		g := &group{Group: Group{Kind: GroupArray, Name: t.Name, UUID: uuid, Size: -1, Free: -1}, members: append([]*thing{t}, t.on...)}
		g.Level = arrayLevel(info[uuid]["level"])
		if n := info[uuid].num("devices"); n > int64(len(t.on)) {
			g.Missing = int(min(n-int64(len(t.on)), math.MaxInt16))
		}
		b.groups = append(b.groups, g)
	}
}

// apart are the names of a mirror's disks where the kernel says that some
// are missing and all are here: they were written to apart from each other,
// or one is still being copied. on are the parts that the array runs with,
// all those that have its UUID, and n is how many it is made of. There are
// none where a part is a partition: such a mirror is not ump's.
func apart(on, all []*thing, n int64) []string {
	var names []string
	for _, t := range slices.Concat(on, all) {
		if t.Kind != KindWholeDisk || t.disk == nil {
			return nil
		}
		if name := bare(t.disk.Name); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if n < 2 || int64(len(names)) < n {
		return nil
	}
	return names
}

// arrayName is the name that an array's members give it, without the host
// it was made on: the kernel's name changes from one start to the next.
func arrayName(name, kernel string) string {
	if i := strings.LastIndexByte(name, ':'); i >= 0 {
		name = name[i+1:]
	}
	if name = clean(name, maxName); name == "" {
		return kernel
	}
	if digits(name) == len(name) {
		return "md" + name
	}
	return name
}

var levelForm = regexp.MustCompile(`^(raid[0-9]{1,2}|linear)$`)

// arrayLevel is an array's level as the kernel names it; empty when it is
// no name of one.
func arrayLevel(s string) string {
	if levelForm.MatchString(s) {
		return s
	}
	return ""
}

// --- groups --------------------------------------------------------------

func (b *builder) findGroups() {
	// volume groups
	inGroup := map[string][]*thing{}
	for _, t := range b.things {
		inGroup[t.vg] = append(inGroup[t.vg], t)
	}
	delete(inGroup, "")
	// without vgs the physical and the logical volumes tell the groups
	for vg := range inGroup {
		if _, known := b.vgs[vg]; !known {
			b.vgs[vg] = rawVG{id: vg, size: -1, free: -1, name: vg}
		}
	}
	ids := slices.Sorted(maps.Keys(b.vgs))
	for _, vg := range ids {
		v := b.vgs[vg]
		b.groups = append(b.groups, &group{Group: Group{Kind: GroupLVM, Name: clean(v.name, maxName), UUID: strings.ToLower(clean(vg, maxIdent)), Size: v.size, Free: v.free,
			Missing: int(min(max(0, v.missing), math.MaxInt16))}, members: inGroup[vg]})
	}
	// file systems over several disks
	bySet := func(kind string, set func(t *thing) string) map[string]*group {
		out := map[string]*group{}
		for _, t := range b.things {
			k := set(t)
			if k == "" {
				continue
			}
			if out[k] == nil {
				out[k] = &group{Group: Group{Kind: kind, Name: t.Label, UUID: k, Size: -1, Free: -1}}
			}
			out[k].members = append(out[k].members, t)
		}
		return out
	}
	btrfs := bySet(GroupBtrfs, func(t *thing) string {
		if t.Holds == "btrfs" {
			return t.fsID
		}
		return ""
	})
	for _, f := range b.r.btrfs {
		g := btrfs[strings.ToLower(f.id)]
		if g == nil {
			continue
		}
		g.Missing = int(min(max(0, f.devices-int64(len(g.members))), math.MaxInt16))
		for _, t := range g.members {
			if t.Used < 0 {
				t.Used = f.used
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(btrfs)) {
		if g := btrfs[k]; len(g.members) > 1 || g.Missing > 0 {
			b.groups = append(b.groups, g)
		}
	}
	zfs := bySet(GroupZFS, func(t *thing) string {
		if t.Holds == "zfs_member" {
			return t.fsID
		}
		return ""
	})
	for _, p := range b.r.pools {
		if g := zfs[strings.ToLower(p.id)]; g != nil {
			g.Name, g.Size, g.Free = clean(p.name, maxName), p.size, p.free
			for _, t := range g.members {
				t.Used, t.Label = p.alloc, g.Name
			}
			if h := strings.ToLower(clean(p.health, 16)); h != "" && h != "online" {
				b.note(NoteMissing, nil, nil, "%s %s is %s", groupNoun(GroupZFS), quote(g.Name), h)
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(zfs)) {
		b.groups = append(b.groups, zfs[k])
	}
	// a cache and what it caches
	cached := bySet(GroupBcache, func(t *thing) string { return hexOnly(t.dev.f["bcache"]) })
	for _, k := range slices.Sorted(maps.Keys(cached)) {
		g := cached[k]
		g.Name = "bcache"
		for _, t := range g.members {
			if t.Kind == KindVolume {
				g.Name, g.Size = t.Name, t.Size
			}
		}
		b.groups = append(b.groups, g)
	}
	osds := bySet(GroupCeph, func(t *thing) string { return value(t.tags["ceph.osd_fsid"]) })
	for _, k := range slices.Sorted(maps.Keys(osds)) {
		g := osds[k]
		g.Name = "osd"
		if n := clean(g.members[0].tags["ceph.osd_id"], maxIdent); n != "" {
			g.Name = "osd." + n
		}
		g.Size = 0
		for _, t := range g.members {
			g.Size += t.Size
			t.Label = clean(g.Name+" "+t.tags["ceph.type"], maxName)
		}
		b.groups = append(b.groups, g)
	}
}

// --- mounts and systems --------------------------------------------------

// byPath finds the device behind a path under /dev.
func (b *builder) byPath(path string) *device {
	name, ok := strings.CutPrefix(path, "/dev/")
	if !ok {
		return nil
	}
	if d := b.devs[strings.ReplaceAll(name, "/", "!")]; d != nil {
		return d
	}
	if n, ok := strings.CutPrefix(name, "mapper/"); ok {
		return b.dm[n]
	}
	if vg, lv, ok := strings.Cut(name, "/"); ok {
		return b.dm[mapperName(vg, lv)]
	}
	return nil
}

func mapperName(vg, lv string) string {
	return strings.ReplaceAll(vg, "-", "--") + "-" + strings.ReplaceAll(lv, "-", "--")
}

// makeIndex is called when all things are known.
func (b *builder) makeIndex() {
	x := index{map[string][]*thing{}, map[string][]*thing{}, map[string][]*thing{}, map[string][]*thing{}, map[string][]*thing{},
		map[string][]*thing{}, map[string]*thing{}, map[string]*rawLV{}}
	add := func(m map[string][]*thing, k string, t *thing) {
		if k != "" {
			m[k] = append(m[k], t)
		}
	}
	for _, t := range b.things {
		label := unhex(t.sig["label"])
		add(x.uuid, strings.ToLower(unhex(t.sig["uuid"])), t)
		add(x.label, label, t)
		add(x.part, strings.ToLower(t.sig["part"]), t)
		add(x.partLabel, unhex(t.sig["partname"]), t)
		add(x.volume, id(t.Contents, IDVolume), t)
		if (t.Holds == "btrfs" || t.Holds == "zfs_member") && t.fsID != "" {
			add(x.set, t.Holds+t.fsID, t)
		}
		if t.Holds == "zfs_member" && x.pool[label] == nil {
			x.pool[label] = t
		}
	}
	for _, lv := range b.r.lvs {
		vg := b.vgs[lv.vg].name
		for _, p := range []string{"/dev/" + vg + "/" + lv.name, "/dev/mapper/" + mapperName(vg, lv.name)} {
			if x.path[p] == nil {
				x.path[p] = lv
			}
		}
	}
	b.named = x
}

// maxFound is the most things that one name in a table of a system stands
// for; the disks of a btrfs come on top (siblings).
const maxFound = 16

// find returns the things that an fstab's or crypttab's source names. A
// path like /dev/sda1 only counts in the system that runs: elsewhere the
// disks may have other names.
func (b *builder) find(s *rawSystem, spec string) []*thing {
	spec = strings.Trim(spec, `"`)
	for _, l := range []struct{ dir, tag string }{{"uuid", "UUID"}, {"label", "LABEL"}, {"partuuid", "PARTUUID"}, {"partlabel", "PARTLABEL"}} {
		if v, ok := strings.CutPrefix(spec, "/dev/disk/by-"+l.dir+"/"); ok {
			spec = l.tag + "=" + unhex(v)
		}
	}
	tag, v, tagged := strings.Cut(spec, "=")
	v = strings.Trim(v, `"`)
	if strings.HasPrefix(spec, "/") {
		tagged = false
	}
	if tagged {
		var out []*thing
		switch tag {
		case "UUID":
			out = b.named.uuid[strings.ToLower(v)]
		case "LABEL":
			out = b.named.label[v]
		case "PARTUUID":
			out = b.named.part[strings.ToLower(v)]
		case "PARTLABEL":
			out = b.named.partLabel[v]
		}
		return out[:min(len(out), maxFound)]
	}
	if d := b.devs[strings.ReplaceAll(s.links[spec], "/", "!")]; d != nil && d.t != nil {
		return []*thing{d.t}
	}
	if b.r.from == FromRunning || strings.Count(spec, "/") > 2 {
		if d := b.byPath(spec); d != nil && d.t != nil {
			return []*thing{d.t}
		}
	}
	// a volume that is not active
	if lv := b.named.path[spec]; lv != nil {
		if ts := b.named.volume[strings.ToLower(clean(lv.id, maxIdent))]; ts != nil {
			return ts[:1]
		}
	}
	return nil
}

const maxAt = 16

// at notes a place where a thing is mounted, given as clean made it.
func (t *thing) at(path string) {
	if len(t.At) == maxAt && path != "/" || !strings.HasPrefix(path, "/") || slices.Contains(t.At, path) {
		return
	}
	if len(t.At) < maxAt {
		t.At = append(t.At, path)
	} else {
		t.At[0] = path
	}
}

// need notes that a thing needs another one.
func (t *thing) need(n *thing) {
	if n == nil || n == t || t.needed[n] {
		return
	}
	if t.needed == nil {
		t.needed = map[*thing]bool{}
	}
	t.needed[n] = true
	t.needs = append(t.needs, n)
}

// siblings are the things with the same file system: the disks of a btrfs
// or of a ZFS pool; else the thing alone.
func (b *builder) siblings(t *thing) []*thing {
	if set := b.named.set[t.Holds+t.fsID]; t.fsID != "" && set != nil {
		return set
	}
	return []*thing{t}
}

func (b *builder) readMounts() {
	byNumber := map[string]*device{}
	for _, d := range b.order {
		byNumber[d.f["dev"]] = d
	}
	source := func(src, dev string) []*thing {
		if pool, _, _ := strings.Cut(src, "/"); pool != "" && !strings.HasPrefix(src, "/") {
			if t := b.named.pool[pool]; t != nil {
				return b.siblings(t)
			}
			return nil
		}
		d := byNumber[dev]
		if d == nil {
			d = b.byPath(src)
		}
		switch {
		case d == nil:
			return nil
		case d.t == nil:
			// a disk with several paths, mounted whole
			return b.under(d)
		}
		return b.siblings(d.t)
	}
	used := map[string]rawUsed{}
	for _, u := range b.r.used {
		if _, twice := used[u.src]; !twice {
			used[u.src] = u
		}
	}
	first := map[string]bool{}
	for _, m := range b.r.mounts {
		ts := source(m.src, m.dev)
		u, ok := used[m.src]
		// what is mounted over it answers in its place
		right := ok && (u.fs == m.src || b.byPath(u.fs) != nil && b.byPath(u.fs) == b.byPath(m.src) || m.dir == "/" && !strings.HasPrefix(u.fs, "/dev/"))
		dir := clean(m.dir, maxPath)
		b.at[folder(dir)] = ts // what is mounted over it is the last
		var log *thing
		if d := b.byPath(m.log); m.log != "" && d != nil {
			log = d.t
		}
		for _, t := range ts {
			t.at(dir)
			if !t.Mounted {
				t.Mounted, t.Written = true, -1
				if before := t.dev.f.num("writes"); before >= 0 && b.r.writes[t.dev.name] > before {
					t.Written = 0
				}
			}
			if (t.Holds == "" || t.Holds == HoldsBytes) && m.typ != "zfs" {
				// without root nobody read the signature
				t.Holds, t.why = clean(m.typ, maxIdent), ""
			}
			if m.dir == "/" {
				t.roots = t.roots || b.r.from == FromRunning
			}
			if right && m.typ != "zfs" && !first[m.src] && u.used >= 0 {
				t.Used = times(u.used, 1024)
			}
			t.need(log)
		}
		first[m.src] = len(ts) > 0
	}
	for _, src := range b.r.swaps {
		if d := b.byPath(src); d != nil && d.t != nil {
			if d.t.Holds == "" || d.t.Holds == HoldsBytes {
				d.t.Holds, d.t.why = "swap", ""
			}
			d.t.Mounted = true
		}
	}
}

// systemNames are the names of systems that their os-release gives longer.
var systemNames = map[string]string{
	"almalinux": "AlmaLinux", "alpine": "Alpine", "amzn": "Amazon Linux", "arch": "Arch Linux", "centos": "CentOS", "debian": "Debian",
	"fedora": "Fedora", "nixos": "NixOS", "ol": "Oracle Linux", "opensuse-leap": "openSUSE Leap", "opensuse-tumbleweed": "openSUSE Tumbleweed",
	"rhel": "Red Hat Enterprise Linux", "rocky": "Rocky Linux", "sles": "SUSE Linux Enterprise", "ubuntu": "Ubuntu",
}

func (b *builder) readSystems() {
	for _, r := range b.r.systems {
		s := &system{raw: r}
		s.ID, s.Version = strings.ToLower(clean(r.f["id"], maxIdent)), clean(r.f["version_id"], maxIdent)
		s.HostName, s.Running = clean(r.f["host"], maxName), b.r.from == FromRunning
		s.Name = systemNames[s.ID]
		if s.Name == "" {
			s.Name = clean(r.f["name"], maxIdent)
		}
		if s.Name == "" {
			s.Name = "an unknown system"
		}
		if s.Version != "" {
			s.Name += " " + s.Version
		}
		if s.Running {
			for _, t := range b.things {
				if t.roots {
					s.root = t
					break
				}
			}
		} else if d := b.devs[r.dev]; d != nil {
			s.root = d.t
		}
		b.systems = append(b.systems, s)
		if s.root != nil {
			for _, t := range b.siblings(s.root) {
				t.roots = true
				t.at("/")
			}
		}
		for _, f := range r.fstab {
			b.walk++
			dir := clean(f.dir, maxPath)
			for _, t := range b.find(r, f.spec) {
				if t.seen == b.walk {
					continue
				}
				for _, x := range b.siblings(t) {
					x.seen = b.walk
					x.at(dir)
				}
			}
		}
		for _, what := range r.cut {
			switch what {
			case "fstab":
				b.note(NoteCut, s.root, nil, "the fstab of %s is longer than is read", s.Name)
			case "folders":
				b.note(NoteCut, s.root, nil, "not all folders of %s were measured", s.Name)
			case "places":
				b.note(NoteCut, s.root, nil, "%s mounts parts of its root in more places than are measured", s.Name)
			}
		}
		if s.root != nil {
			s.root.folders(r)
		}
	}
}

// folders takes the sizes of the folders on a system's root: those where
// data usually is, and the places where more of the root's file system is
// mounted, when they are over their limit, and when asked for the largest
// of the others. The first are data whatever their name is, and whether
// the place is in At or not.
func (t *thing) folders(r *rawSystem) {
	have := map[string]bool{}
	take := func(f rawFolder, data bool) {
		x := Folder{Path: clean(f.path, maxPath), Size: times(f.kib, 1024), Data: data}
		if !have[x.Path] && len(t.Folders) < 2*maxFolders {
			t.Folders = append(t.Folders, x)
			have[x.Path] = true
		}
	}
	for _, f := range r.folders {
		if x := (Folder{Path: f.path, Size: times(f.kib, 1024)}); x.over() {
			take(f, !systemPlace.MatchString(f.path))
		}
	}
	for i, f := range r.dirs {
		if i < maxFolders {
			take(f, false)
		}
	}
	slices.SortStableFunc(t.Folders, func(a, b Folder) int { return cmpInt(b.Size, a.Size) })
}

const maxFolders = 64

// place is a folder where a system's fstab mounts a thing.
type place struct {
	dir string
	t   *thing
}

// places are the lines of a system's fstab that name something.
func (b *builder) places(s *rawSystem) []place {
	var out []place
	for _, f := range s.fstab {
		if dir := strings.TrimSuffix(f.dir, "/"); dir != "" {
			if ts := b.find(s, f.spec); len(ts) > 0 {
				out = append(out, place{dir, ts[0]})
			}
		}
	}
	return out
}

// holder is the thing that has a path of a system: the one mounted at the
// longest part of it, or the root.
func holder(root *thing, places []place, path string) *thing {
	best, found := "", root
	for _, p := range places {
		if rest, under := strings.CutPrefix(path, p.dir); under && (rest == "" || rest[0] == '/') && len(p.dir) > len(best) {
			best, found = p.dir, p.t
		}
	}
	return found
}

// findNeeds finds what things need elsewhere: journals, headers, keys.
func (b *builder) findNeeds() {
	logs := map[string][]*thing{}
	for _, t := range b.things {
		if u := strings.ToLower(unhex(t.sig["loguuid"])); u != "" && t.Holds == "xfs_external_log" {
			logs[u] = append(logs[u], t)
		}
	}
	for _, t := range b.things {
		if j := unhex(t.sig["journal"]); j != "" {
			found := false
			for _, o := range b.named.uuid[strings.ToLower(j)] {
				if o != t && (o.Holds == "jbd" || o.Holds == "xfs_external_log") {
					t.need(o)
					found = true
				}
			}
			if !found {
				b.note(NoteMissing, t, nil, "%s needs its journal on another device, and that is not here", t.called())
			}
		}
		if t.Holds == "xfs" && b.r.supers[t.dev.name]["log"] == "elsewhere" {
			here := logs[strings.ToLower(unhex(t.sig["uuid"]))]
			for _, o := range here {
				t.need(o)
			}
			if here == nil {
				b.note(NoteMissing, t, nil, "%s needs its journal on another device, and that was not found", t.called())
			}
		}
		for _, k := range []string{"ceph.db_uuid", "ceph.wal_uuid"} {
			if u := t.tags[k]; u != "" && t.tags["ceph.type"] == "block" {
				for _, o := range b.named.volume[strings.ToLower(u)] {
					t.need(o)
				}
			}
		}
	}
	// an open container whose header is not on what it lies on
	for _, t := range b.things {
		u := id(t.Contents, IDLUKS)
		if t.Kind != KindContainer || u == "" || slices.ContainsFunc(t.on, func(o *thing) bool { return id(o.Contents, IDLUKS) == u }) {
			continue
		}
		for _, o := range b.things {
			if o != t && o.Holds == "crypto_LUKS" && id(o.Contents, IDLUKS) == u {
				for _, on := range t.on {
					on.need(o)
				}
			}
		}
	}
	for _, s := range b.systems {
		if len(s.raw.crypt) == 0 {
			continue
		}
		// the tables are a server's own and may be as long as they can be:
		// each of their names is looked up once
		places := b.places(s.raw)
		for _, c := range s.raw.crypt {
			key := c.key
			if key == "" || strings.HasPrefix(key, "/dev/") {
				key = s.raw.keys[c.name]
			}
			var needs []*thing
			// a path, with ":DEVICE" after it where it is on another one
			for _, path := range []string{key, c.header} {
				if path, on, other := strings.Cut(path, ":"); other {
					needs = append(needs, b.find(s.raw, on)...)
				} else if strings.HasPrefix(path, "/dev/") {
					needs = append(needs, b.find(s.raw, path)...)
				} else if strings.HasPrefix(path, "/") {
					needs = append(needs, holder(s.root, places, path))
				}
			}
			for _, t := range b.find(s.raw, c.source) {
				for _, n := range needs {
					t.need(n)
				}
			}
		}
	}
}

// --- roles and remarks ---------------------------------------------------

// bootTypes are the types of partitions that the machine starts from, with
// what such a partition holds.
var bootTypes = map[string][]string{
	// the EFI system partition
	"c12a7328-f81f-11d2-ba4b-00a0c93ec93b": {"vfat"}, "0xef": {"vfat"},
	// extended boot
	"bc13c2ff-59e6-4262-a352-b275fd6f7172": {"vfat", "ext2", "ext3", "ext4"},
	// a boot loader's own bytes: GRUB's, PReP's
	"21686148-6449-6e6f-744e-656564454649": {HoldsBytes},
	"9e1a2d38-c612-4316-aa26-8b49521e5a8b": {HoldsBytes}, "0x41": {HoldsBytes},
}

// bootPlace are the places where systems mount such partitions.
var bootPlace = regexp.MustCompile(`^/(boot|efi)([0-9]*$|/|-)`)

// starts says whether a partition is what its type says: one that the
// machine starts from. A type is given once and stays, whatever is put
// into the partition later: with anything else in it, or mounted in
// another place, it is looked at like every other one.
func (t *thing) starts() bool {
	holds, typed := bootTypes[t.isPart]
	return typed && (t.Holds == "" || slices.Contains(holds, t.Holds)) && !slices.ContainsFunc(t.At, func(p string) bool { return !bootPlace.MatchString(p) })
}

var bootPlaces = map[string]bool{"/boot": true, "/boot/efi": true, "/boot/EFI": true, "/efi": true, "/boot/firmware": true}

var lockedTypes = map[string]bool{"crypto_LUKS": true, "BitLocker": true, "DM_integrity": true}

func (b *builder) decideRoles() {
	for _, t := range b.things {
		for _, o := range t.on {
			o.above = append(o.above, t)
		}
	}
	for _, t := range b.things {
		switch {
		case t.roots:
			t.Role = RoleSystem
		case t.Holds == "swap" || t.Holds == "swsuspend":
			t.Role = RoleSwap
		case t.starts() || len(t.At) > 0 && !slices.ContainsFunc(t.At, func(p string) bool { return !bootPlaces[p] }):
			t.Role = RoleBoot
		case len(t.above) > 0:
			t.Role = RoleCarrier
		case !b.r.root && !t.Mounted:
			t.Role, t.why = RoleClosed, ""
		case t.Holds == "":
			t.Role = RoleEmpty
		case t.Holds == "LVM2_member":
			pv, listed := b.pvs[unhex(t.sig["uuid"])]
			switch {
			case t.vg != "":
				t.Role = RoleCarrier
			case strings.HasPrefix(pv.attr, "u"):
				// its group's metadata is gone, its volumes may be whole
				t.Role, t.why = RoleClosed, NoteUnread
			case listed:
				t.Role = RoleEmpty
			default:
				t.Role, t.why = RoleClosed, NoteTool
			}
		case t.Holds == "crypto_LUKS" && b.opened(t):
			// its header alone: what it holds is open on another device
			t.Role = RoleCarrier
		case lockedTypes[t.Holds]:
			t.Role, t.why = RoleClosed, NoteLocked
		case t.Holds == "bcache" || t.Holds == "drbd" || strings.HasSuffix(t.Holds, "_raid_member"):
			t.Role, t.why = RoleClosed, NoteTool
		case t.Holds == HoldsBytes:
			t.Role = RoleClosed
		default:
			t.Role = RoleData
		}
	}
	// a journal belongs to what writes it
	for _, t := range b.things {
		for _, n := range t.needs {
			if (n.Holds == "jbd" || n.Holds == "xfs_external_log") && (t.Role == RoleSystem || t.Role == RoleBoot) {
				n.Role = RoleBoot
			}
		}
	}
}

// opened says whether the container that a LUKS header belongs to is open.
func (b *builder) opened(t *thing) bool {
	u := id(t.Contents, IDLUKS)
	return u != "" && slices.ContainsFunc(b.things, func(o *thing) bool { return o.Kind == KindContainer && id(o.Contents, IDLUKS) == u })
}

// called is the name of a thing in a sentence.
func (t *thing) called() string {
	if t.Kind == KindPartition || t.Kind == KindWholeDisk {
		return t.Name
	}
	return quote(t.Name)
}

func (b *builder) remarks() {
	for _, t := range b.things {
		if t.Role != RoleClosed {
			continue
		}
		switch t.why {
		case NoteLocked:
			b.note(NoteLocked, t, nil, "%s is encrypted and locked", t.called())
		case NoteBytes:
			switch {
			case t.sig["several"] != "":
				b.note(NoteBytes, t, nil, "%s has the signatures of several things", t.called())
			case t.sig["table"] != "":
				b.note(NoteBytes, t, nil, "%s has a partition table without partitions, and bytes beside it that nothing here knows", t.called())
			default:
				b.note(NoteBytes, t, nil, "%s holds bytes that nothing here knows", t.called())
			}
		case NoteUnread:
			if t.Holds == "LVM2_member" {
				b.note(NoteUnread, t, nil, "%s is a part of a volume group whose metadata is missing or damaged", t.called())
			} else {
				b.note(NoteUnread, t, nil, "%s could not be read whole", t.called())
			}
		case NoteClosed:
			switch {
			case t.Kind == KindArray:
				b.note(NoteClosed, t, nil, "the array %s does not run", t.called())
			case t.sig["lvtype"] != "":
				b.note(NoteClosed, t, nil, "%s is a %s volume that is not active: opening it would write", t.called(), clean(t.sig["lvtype"], 16))
			default:
				b.note(NoteClosed, t, nil, "%s is not active", t.called())
			}
		case NoteTool:
			b.note(NoteTool, t, nil, "%s holds %s, and this system cannot look into it", t.called(), clean(t.Holds, 32))
		}
	}
	for _, name := range b.r.unread {
		if d := b.devs[name]; d != nil && d.t != nil {
			b.note(NoteUnread, d.t, nil, "%s could not be mounted: whether a system is on it is not known", d.t.called())
		}
	}
	// a volume that is not active is known from all three together
	failed := slices.ContainsFunc([]string{"pvs", "vgs", "lvs"}, func(k string) bool { status, ran := b.r.ran[k]; return !ran || status != 0 })
	if b.r.root && failed && slices.ContainsFunc(b.things, func(t *thing) bool { return t.Holds == "LVM2_member" || t.vg != "" }) {
		b.note(NoteUnlisted, nil, nil, "the volumes of LVM could not be listed: there may be more that are not active")
	}
	if b.r.root {
		if !b.r.tools["blkid"] {
			b.note(NoteTool, nil, nil, "there is no blkid: what the disks hold could not be told")
		}
		for _, s := range b.systems {
			if s.root != nil && s.root.Used < 0 {
				b.note(NoteUsed, s.root, nil, "how much %s holds is not known", s.Name)
			}
		}
		for _, t := range b.things {
			if t.Role == RoleBoot && t.unsure() {
				b.note(NoteUsed, t, nil, "how much %s holds is not known, and it is large for what a system starts from", t.called())
			}
		}
	}
	for _, g := range b.groups {
		switch {
		case len(g.apart) > 0 && !b.inUse(g.members[0]):
			// (longer than any other note: what a mount does here cannot be undone)
			b.notes = append(b.notes, note{code: NoteApart, text: cut(fmt.Sprintf("the disks of the array %s, %s, are not in step: one ran alone, or was away, or is still being copied. "+
				"Each may hold what the other has not, and the first write copies one over the other: mount nothing of it before you have saved what you need (docs/talos.md)",
				quote(g.Name), list(g.apart)), 2*maxSentence)})
		case g.Missing > 0:
			b.note(NoteMissing, nil, nil, "%s %s misses %s", groupNoun(g.Kind), quote(g.Name), count(g.Missing, "disk"))
		}
	}
	// the same contents twice: a clone, or a mirror that came apart
	seen := map[Identity]*thing{}
	for _, t := range b.things {
		for _, i := range t.Contents {
			o := seen[i]
			if o == nil {
				seen[i] = t
				continue
			}
			if i.Kind == IDArray || i.Kind == IDGroup || i.Kind == IDLUKS && (t.Kind == KindContainer || o.Kind == KindContainer) || t.Holds == "btrfs" && i.Kind == IDFS && id(t.Contents, IDBtrfsDevice) != id(o.Contents, IDBtrfsDevice) ||
				t.Holds == "zfs_member" || t.disk != nil && o.disk != nil && slices.Contains(t.disk.SeenAs, o.disk.Name) || t.Kind == KindSnapshot || o.Kind == KindSnapshot || b.related(t, o) || b.related(o, t) {
				continue
			}
			b.note(NoteClone, t, nil, "%s and %s have the same %s: one is a copy of the other, or both are one", o.called(), t.called(), idNoun(i.Kind))
			break
		}
	}
	for _, d := range b.disks {
		if !d.hidden() {
			continue
		}
		var holds []string
		for _, t := range b.things {
			if t.disk == d && t.Role != RoleEmpty {
				holds = append(holds, t.what())
			}
		}
		if len(holds) > 0 {
			b.note(NoteAside, nil, d, "%s (%s) is never chosen by itself, and holds %s", d.Name, d.aside(), list(holds))
		}
	}
}

// what is what a thing holds, in words.
func (t *thing) what() string {
	switch t.Holds {
	case HoldsBytes:
		return "unknown bytes"
	case "LVM2_member":
		return "a part of a volume group"
	case "linux_raid_member":
		return "a part of an array"
	case "crypto_LUKS":
		return "an encrypted container"
	}
	return t.Holds
}

func (d *Disk) aside() string {
	switch {
	case d.Kind == DiskVolume:
		return "a volume of the provider"
	case d.Kind == DiskUSB:
		return "USB"
	}
	return "read-only"
}

func idNoun(kind string) string {
	switch kind {
	case IDVolume:
		return "volume UUID"
	case IDPV:
		return "LVM UUID"
	}
	return "UUID"
}

// inUse says whether the system that runs has mounted a thing or something
// on it.
func (b *builder) inUse(under *thing) bool {
	return b.r.from == FromRunning && slices.ContainsFunc(b.things, func(t *thing) bool { return t.Mounted && (t == under || b.related(t, under)) })
}

// related says whether a thing lies on another one.
func (b *builder) related(t, under *thing) bool {
	b.walk++
	var down func(t *thing) bool
	down = func(t *thing) bool {
		if t == under {
			return true
		}
		if t.seen == b.walk {
			return false
		}
		t.seen = b.walk
		return slices.ContainsFunc(t.on, down)
	}
	return slices.ContainsFunc(t.on, down)
}

// --- the survey ----------------------------------------------------------

// maxNotes is the most notes of a survey.
const maxNotes = 64

// rank is the place of a note where there are more than a survey has: a
// decision depends on the first ones.
func (n note) rank() int {
	switch n.code {
	case NoteLimit, NoteNotRoot, NoteUnlisted:
		return 0
	case NoteUnread:
		return 1
	}
	return 2
}

// finish gives everything its key and writes the survey.
func (b *builder) finish(s *Survey) {
	s.Systems, s.Disks, s.Things, s.Groups, s.Notes = []System{}, []Disk{}, []Thing{}, []Group{}, []Note{}
	for i, t := range b.things {
		t.Key = "t" + strconv.Itoa(i+1)
	}
	for i, x := range b.systems {
		if x.root != nil {
			x.Root = x.root.Key
		}
		x.finish()
		if i < maxAt {
			s.Systems = append(s.Systems, x.System)
		}
	}
	if len(b.r.many) > 0 || b.crowded {
		for _, n := range b.notes {
			if n.code == NoteLimit || n.code == NoteNotRoot {
				s.Notes = append(s.Notes, Note{Code: n.code, Text: n.text})
			}
		}
		b.tooMany(s, b.r.many)
		return
	}
	keys := func(ts []*thing) []string {
		out := []string{}
		for _, t := range ts {
			if !slices.Contains(out, t.Key) {
				out = append(out, t.Key)
			}
		}
		return out
	}
	for _, t := range b.things {
		for i := range t.Folders {
			t.Folders[i].Data = t.Folders[i].Data || t.data(t.Folders[i])
		}
		x := t.Thing
		x.On = keys(t.on)
		if t.disk != nil {
			x.On = []string{t.disk.Key}
		}
		if len(t.needs) > 0 {
			x.Needs = keys(t.needs)
		}
		s.Things = append(s.Things, x)
	}
	for _, d := range b.disks {
		s.Disks = append(s.Disks, d.Disk)
	}
	x := s.lookup()
	for _, g := range b.groups {
		g.Members, g.Disks = keys(g.members), []string{}
		for _, k := range g.Members {
			for _, d := range x.disks(k) {
				if !slices.Contains(g.Disks, d) {
					g.Disks = append(g.Disks, d)
				}
			}
		}
		slices.SortFunc(g.Disks, func(a, c string) int { return natural(x.disk[a].Name, x.disk[c].Name) })
		s.Groups = append(s.Groups, g.Group)
	}
	x = s.lookup()
	for i, d := range b.disks {
		empty := !slices.ContainsFunc(b.things, func(t *thing) bool { return t.disk == d && t.Role != RoleEmpty })
		if empty && !d.blank && d.Unusable == "" && s.Root {
			switch {
			case len(d.dev.parts) > 0:
				b.note(NoteTable, nil, d, "%s has a partition table, and nothing in its partitions", d.Name)
			case d.dev.sig["table"] != "":
				b.note(NoteTable, nil, d, "%s has a partition table and nothing in it", d.Name)
			default:
				b.note(NoteUnused, nil, d, "%s is an LVM physical volume that no volume group uses", d.Name)
			}
		}
		if d.blank {
			s.Disks[i].Word = Blank
		}
	}
	for _, n := range b.notes {
		if n.code == NoteLimit || n.code == NoteUnlisted {
			s.Notes = append(s.Notes, Note{Code: n.code})
		}
	}
	for i := range s.Disks {
		if s.Disks[i].Word == "" {
			s.Disks[i].Word = s.wordOf(x, func(d *Disk) bool { return d == &s.Disks[i] })
		}
	}
	s.Notes = s.Notes[:0]
	if len(b.notes) > maxNotes {
		// what the whole look could not tell is not cut off, nor what could
		// not be read
		slices.SortStableFunc(b.notes, func(a, c note) int { return a.rank() - c.rank() })
	}
	for i, n := range b.notes {
		if i == maxNotes {
			s.Notes = append(s.Notes, Note{Code: NoteMore, Text: fmt.Sprintf("and %d more", len(b.notes)-i)})
			break
		}
		key := ""
		switch {
		case n.t != nil:
			key = n.t.Key
		case n.d != nil:
			key = n.d.Key
		}
		s.Notes = append(s.Notes, Note{n.code, n.text, key})
	}
}

// tooMany leaves the things out, and the disks when there are too many of
// them, and says how many there are.
func (b *builder) tooMany(s *Survey, many []manyThings) {
	n, text := len(b.things), ""
	if volumes := count2(b.things, KindVolume, KindSnapshot); volumes*10 >= n*9 && volumes > 0 {
		text = count(volumes, "volume")
	} else {
		text = fmt.Sprintf("%d partitions, volumes and arrays", n)
	}
	for _, m := range many {
		if m.n > n {
			n, text = m.n, fmt.Sprintf("%d %s", m.n, m.what)
		}
	}
	if len(b.disks) > maxDisks {
		s.Disks = []Disk{}
		text = count(len(b.disks), "disk")
		n = max(n, len(b.disks))
	} else if len(s.Disks) == 0 {
		for _, d := range b.disks {
			if d.Word = HasData; !s.Root {
				d.Word = NotLooked
			}
			s.Disks = append(s.Disks, d.Disk)
		}
	}
	s.Things, s.Groups, s.TooMany = []Thing{}, []Group{}, n
	for i := range s.Systems {
		s.Systems[i].Root, s.Systems[i].Mounts, s.Systems[i].Scratch, s.Systems[i].ScratchNames = "", nil, nil, nil
	}
	notes := []Note{{Code: NoteTooMany, Text: text + ": too many to list"}}
	for _, x := range s.Notes {
		if x.Code == NoteLimit || x.Code == NoteNotRoot {
			notes = append(notes, x)
		}
	}
	s.Notes = notes
}

func count2(ts []*thing, kinds ...string) int {
	n := 0
	for _, t := range ts {
		if slices.Contains(kinds, t.Kind) {
			n++
		}
	}
	return n
}
