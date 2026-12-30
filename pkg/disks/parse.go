// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrNotInMemory is returned by Parse when the script was told that it
	// runs in a rescue system and / is on a disk: it did nothing.
	ErrNotInMemory = errors.New("the system's root is not in memory: this is no rescue system, and nothing was looked at")
	// ErrNotLinux is returned by Parse when the server runs another system
	// than Linux: the script did nothing.
	ErrNotLinux = errors.New("the server does not run Linux: its disks can be looked at from a rescue system")
	// ErrInstallerRunning is returned by Parse when the script was told
	// that it runs in a rescue system and ump installs a system there at
	// that moment: it did nothing, as the disks are the installer's.
	ErrInstallerRunning = errors.New("ump is installing a system on the server at this moment: nothing was looked at")
)

// The longest texts of a Survey, in characters.
const (
	maxName  = 128
	maxIdent = 64
	maxPath  = 256
)

// fields are the key=value fields of a record, unescaped but not cleaned.
type fields map[string]string

// num is the number in a field; -1 when it holds none.
func (f fields) num(k string) int64 { return number(f[k]) }

// number reads a number of a report; -1 when it is none.
func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return -1
	}
	return n
}

// times multiplies two sizes; -1 when one is unknown or the result is no
// size.
func times(a, b int64) int64 {
	if a < 0 || b < 0 || b != 0 && a > math.MaxInt64/b {
		return -1
	}
	return a * b
}

// What the script writes at most. Its output comes from a server that may
// be anybody's: with more than that it is an error before anything is made
// of it, so that a small answer cannot keep a program busy.
const (
	// maxDevices is above the 1200 partitions, volumes and arrays that the
	// script lists, and the disks under them.
	maxDevices = 4096
	// maxRows is four times those: the rows of one report of LVM.
	maxRows = 4800
	// maxLinks is how often a device can lie on another one.
	maxLinks = 1 << 16
)

// most says how many records of a type there can be, for those of which
// there can be more than one: for the types of a system, how many of each
// system.
var most = map[string]int{
	"many": 4, "dev": maxDevices, "sig": maxDevices, "super": maxDevices, "sample": maxDevices, "beside": maxDevices, "writes": maxDevices,
	"mount": 4 * maxDevices, "used": maxDevices, "swap": 64,
	"pv": maxRows, "vg": maxRows, "lv": maxRows, "ran": 3,
	"array": maxDevices, "member": maxDevices, "btrfs": maxDevices, "pool": 1024,
	"system": maxDevices, "unread": maxDevices, "space": maxDevices,
	"fstab": 256, "crypt": 64, "key": 64, "link": 128, "folder": 256, "dir": 64, "cut": 3,
}

// deviceName is the form of the kernel's names of devices.
var deviceName = regexp.MustCompile(`^[0-9A-Za-z!._-]{1,32}$`)

// raw is the script's output as records.
type raw struct {
	from     string
	root     bool
	arch     string
	firmware string
	boot     string
	uptime   int64
	now      int64
	memory   bool
	machine  fields
	tools    map[string]bool
	many     []manyThings

	devs    []rawDev
	index   map[string]int // into devs, by name
	mounts  []rawMount
	swaps   []string
	used    []rawUsed
	pvs     []rawPV
	vgs     []rawVG
	lvs     []*rawLV
	lvAt    map[string]*rawLV // by UUID
	ran     map[string]int64
	arrays  []rawNamed
	members []rawNamed
	btrfs   []rawBtrfs
	pools   []rawPool
	supers  map[string]fields
	systems []*rawSystem
	unread  []string
	space   map[string]int64 // KiB used, by device
	samples map[string]rawSample
	beside  map[string]rawSample // of disks with a table and no partitions: what lies beside it
	writes  map[string]int64
	limit   bool
}

// manyThings is a number of things that were not listed one by one.
type manyThings struct {
	what string
	n    int
}

type rawDev struct {
	name   string
	f      fields
	sig    fields
	signed bool // signatures has a record of it
}

type rawMount struct{ dev, typ, root, dir, src, log string }

type rawUsed struct {
	src, fs string
	used    int64
}

// rawPV is a physical volume. Its attributes start with "u" when it says
// that a volume group uses it, and that group was not found.
type rawPV struct{ id, vg, attr, name string }

type rawVG struct {
	id         string
	size, free int64
	missing    int64
	name       string
}

type rawLV struct {
	vg, id       string
	size         int64
	types        []string
	pool, origin string
	name         string
	hidden       bool
	tags         fields
	on           []string
	parts        []lvPart // what on, pool and origin name (builder.lvParts)
	found        bool     // parts are known
	seen         int      // as device.seen
}

// lvPart is what a logical volume lies on: another one, or the things with
// physical volumes.
type lvPart struct {
	lv     *rawLV
	things []*thing
}

type rawNamed struct {
	dev string
	f   fields
}

type rawBtrfs struct {
	id            string
	devices, here int64
	used          int64
}

type rawPool struct {
	name, id          string
	size, alloc, free int64
	health            string
}

type rawSystem struct {
	dev     string
	f       fields
	fstab   []rawFstab
	crypt   []rawCrypt
	keys    map[string]string
	links   map[string]string
	folders []rawFolder // where data usually is
	dirs    []rawFolder // all, two levels deep
	cut     []string
}

type rawFstab struct{ spec, dir, typ, opts string }
type rawCrypt struct{ name, source, key, header string }
type rawFolder struct {
	path string
	kib  int64
}

type rawSample struct {
	want, read, set int64
	sum             string
}

const (
	// sampled is how much is read of a device that is larger.
	sampled = 72 << 20
	// zeroSum is the checksum of that many zeros, noSum that of nothing.
	zeroSum = "3db0cafd8b4f62b468524b2b975318814b193dd89edfa89bfd4ee86c2a39a4af"
	noSum   = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// whole says whether everything was read that was to be read. The checksum
// comes from a reading of its own: where it says something else than the
// numbers, one of the two cannot be true.
func (s rawSample) whole() bool {
	return s.want > 0 && s.read == s.want && s.sum != noSum && (s.set != 0 || s.want != sampled || s.sum == "" || s.sum == zeroSum)
}

// record says how many fields a record has after its type (at least, and
// at most) and takes them.
type record struct {
	min, max int
	take     func(r *raw, f []string)
}

const anyNumber = 1 << 10

// keyed splits key=value fields.
func keyed(f []string) fields {
	m := make(fields, len(f))
	for _, s := range f {
		if k, v, ok := strings.Cut(s, "="); ok {
			if _, twice := m[k]; !twice {
				m[k] = v
			}
		}
	}
	return m
}

func one(take func(r *raw, v string)) record {
	return record{1, 1, func(r *raw, f []string) { take(r, f[0]) }}
}

// folderRecords are the records with sizes of folders: of the system that
// the section systems named last.
var folderRecords = map[string]record{
	"folder": {2, 2, func(r *raw, f []string) {
		if s := r.system(); s != nil {
			s.folders = append(s.folders, rawFolder{f[0], number(f[1])})
		}
	}},
	"dir": {2, 2, func(r *raw, f []string) {
		if s := r.system(); s != nil {
			s.dirs = append(s.dirs, rawFolder{f[0], number(f[1])})
		}
	}},
	"cut": one(func(r *raw, v string) {
		if s := r.system(); s != nil {
			s.cut = append(s.cut, v)
		}
	}),
}

func (r *raw) system() *rawSystem {
	if len(r.systems) == 0 {
		return nil
	}
	return r.systems[len(r.systems)-1]
}

func many(what string) record {
	return one(func(r *raw, v string) {
		if n := number(v); n > 0 {
			r.many = append(r.many, manyThings{what, int(min(n, math.MaxInt32))})
		}
	})
}

// sections are the sections of the output and the records each may hold.
var sections = map[string]map[string]record{
	"about": {
		"format": one(func(r *raw, v string) {}),
		"mode":   one(func(r *raw, v string) { r.from = v }),
		"uid":    one(func(r *raw, v string) { r.root = v == "0" }),
		"arch":   one(func(r *raw, v string) { r.arch = v }),
		"firmware": one(func(r *raw, v string) {
			r.firmware = v
		}),
		"boot":    one(func(r *raw, v string) { r.boot = v }),
		"uptime":  one(func(r *raw, v string) { r.uptime = max(0, number(v)) }),
		"now":     one(func(r *raw, v string) { r.now = number(v) }),
		"memory":  one(func(r *raw, v string) { r.memory = v == "1" }),
		"machine": {0, anyNumber, func(r *raw, f []string) { r.machine = keyed(f) }},
		"tools": {0, anyNumber, func(r *raw, f []string) {
			for _, t := range f {
				r.tools[t] = true
			}
		}},
	},
	"devices": {
		"many": many("volumes, arrays and partitions"),
		"dev": {1, anyNumber, func(r *raw, f []string) {
			r.index[f[0]] = len(r.devs)
			r.devs = append(r.devs, rawDev{name: f[0], f: keyed(f[1:])})
		}},
	},
	"mounts": {
		"mount": {6, 6, func(r *raw, f []string) {
			m := rawMount{f[0], f[1], f[2], f[3], f[4], f[5]}
			if m.log == "-" {
				m.log = ""
			}
			r.mounts = append(r.mounts, m)
		}},
		"swap": one(func(r *raw, v string) { r.swaps = append(r.swaps, v) }),
		"used": {3, 3, func(r *raw, f []string) { r.used = append(r.used, rawUsed{f[0], f[1], number(f[2])}) }},
	},
	"signatures": {
		"sig": {1, anyNumber, func(r *raw, f []string) {
			if i, ok := r.index[f[0]]; ok {
				r.devs[i].sig, r.devs[i].signed = keyed(f[1:]), true
			}
		}},
	},
	"volumes": {
		"pv": {4, 4, func(r *raw, f []string) { r.pvs = append(r.pvs, rawPV{f[0], f[1], f[2], f[3]}) }},
		"vg": {5, 5, func(r *raw, f []string) {
			r.vgs = append(r.vgs, rawVG{f[0], number(f[1]), number(f[2]), number(f[3]), f[4]})
		}},
		"lv":   {9, 9, func(r *raw, f []string) { r.addLV(f) }},
		"ran":  {2, 2, func(r *raw, f []string) { r.ran[f[0]] = number(f[1]) }},
		"many": many("volumes"),
	},
	"sets": {
		"array":  {1, anyNumber, func(r *raw, f []string) { r.arrays = append(r.arrays, rawNamed{f[0], keyed(f[1:])}) }},
		"member": {1, anyNumber, func(r *raw, f []string) { r.members = append(r.members, rawNamed{f[0], keyed(f[1:])}) }},
		"btrfs": {4, 4, func(r *raw, f []string) {
			r.btrfs = append(r.btrfs, rawBtrfs{f[0], number(f[1]), number(f[2]), number(f[3])})
		}},
		"pool": {6, 6, func(r *raw, f []string) {
			r.pools = append(r.pools, rawPool{f[0], f[1], number(f[2]), number(f[3]), number(f[4]), f[5]})
		}},
	},
	"unmounted": {
		"super": {1, anyNumber, func(r *raw, f []string) { r.supers[f[0]] = keyed(f[1:]) }},
	},
	"systems": {
		"system": {1, anyNumber, func(r *raw, f []string) {
			r.systems = append(r.systems, &rawSystem{dev: f[0], f: keyed(f[1:]), keys: map[string]string{}, links: map[string]string{}})
		}},
		"fstab": {4, 4, func(r *raw, f []string) {
			if s := r.system(); s != nil {
				s.fstab = append(s.fstab, rawFstab{f[0], f[1], f[2], f[3]})
			}
		}},
		"crypt": {4, 4, func(r *raw, f []string) {
			if s := r.system(); s != nil {
				s.crypt = append(s.crypt, rawCrypt{f[0], f[1], f[2], f[3]})
			}
		}},
		"key": {2, 2, func(r *raw, f []string) {
			if s := r.system(); s != nil {
				s.keys[f[0]] = f[1]
			}
		}},
		"link": {2, 2, func(r *raw, f []string) {
			if s := r.system(); s != nil {
				s.links[f[0]] = f[1]
			}
		}},
		"unread": one(func(r *raw, v string) { r.unread = append(r.unread, v) }),
		"space":  {2, 2, func(r *raw, f []string) { r.space[f[0]] = number(f[1]) }},
		"folder": folderRecords["folder"],
		"dir":    folderRecords["dir"],
		"cut":    folderRecords["cut"],
	},
	"samples": {
		"sample": {5, 5, func(r *raw, f []string) {
			r.samples[f[0]] = rawSample{number(f[1]), number(f[2]), number(f[3]), f[4]}
		}},
		"beside": {4, 4, func(r *raw, f []string) {
			r.beside[f[0]] = rawSample{want: number(f[1]), read: number(f[2]), set: number(f[3])}
		}},
	},
	"folders": folderRecords,
	"writes": {
		"writes": {2, 2, func(r *raw, f []string) { r.writes[f[0]] = number(f[1]) }},
	},
}

// addLV takes a row of the volumes. One with several segments has several
// rows.
func (r *raw) addLV(f []string) {
	on := strings.FieldsFunc(f[8], func(c rune) bool { return c == ',' })
	for i := range on {
		if at := strings.LastIndexByte(on[i], '('); at > 0 {
			on[i] = on[i][:at]
		}
	}
	if lv := r.lvAt[f[1]]; lv != nil {
		lv.types = append(lv.types, f[3])
		lv.on = append(lv.on, on...)
		return
	}
	lv := &rawLV{vg: f[0], id: f[1], size: number(f[2]), types: []string{f[3]}, on: on, tags: fields{}}
	for _, t := range strings.Split(f[7], ",") {
		if k, v, ok := strings.Cut(t, "="); ok {
			lv.tags[k] = v
		}
	}
	bare := func(s string) string { return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]") }
	lv.pool, lv.origin, lv.name = bare(f[4]), bare(f[5]), bare(f[6])
	lv.hidden = strings.HasPrefix(f[6], "[")
	r.lvs, r.lvAt[lv.id] = append(r.lvs, lv), lv
}

// readRaw reads the output into records. Lines before the first section (a
// login script's greeting) are passed over; after it everything must be as
// the script writes it. An error names the section and the line's number,
// never its text.
func readRaw(marker string, out []byte) (*raw, error) {
	if !markerForm.MatchString(marker) {
		return nil, errors.New("disks: the marker is not one of NewMarker")
	}
	if len(out) > MaxOutput {
		return nil, fmt.Errorf("disks: the look's output is over %d bytes", MaxOutput)
	}
	r := &raw{index: map[string]int{}, tools: map[string]bool{}, lvAt: map[string]*rawLV{}, ran: map[string]int64{}, supers: map[string]fields{},
		space: map[string]int64{}, samples: map[string]rawSample{}, beside: map[string]rawSample{}, writes: map[string]int64{}, now: -1}
	prefix := []byte(marker + " ")
	section, refused := "", ""
	var records map[string]record
	seen, counts, links := map[string]bool{}, map[string]int{}, 0
	for n := 1; len(out) > 0; n++ {
		var line []byte
		line, out, _ = bytes.Cut(out, []byte("\n"))
		if name, ok := bytes.CutPrefix(line, prefix); ok {
			switch s := string(name); {
			case s == "end ok" || s == "end limit":
				switch refused {
				case "not-in-memory":
					return nil, ErrNotInMemory
				case "not-linux":
					return nil, ErrNotLinux
				case "installer-running":
					return nil, ErrInstallerRunning
				}
				if !seen["about"] || !seen["devices"] {
					return nil, fmt.Errorf("disks: line %d: the output ends without its first sections", n)
				}
				r.limit = s == "end limit"
				return r, nil
			case sections[s] == nil:
				return nil, fmt.Errorf("disks: line %d: an unknown section after %s", n, orNone(section))
			case seen[s]:
				return nil, fmt.Errorf("disks: line %d: the section %s a second time", n, s)
			default:
				section, records, seen[s] = s, sections[s], true
			}
			continue
		}
		if section == "" {
			continue
		}
		if why, ok := bytes.CutPrefix(line, []byte("refused ")); ok && section == "about" {
			refused = string(why)
			if refused != "not-in-memory" && refused != "not-linux" && refused != "installer-running" {
				return nil, fmt.Errorf("disks: section about, line %d: refused for an unknown reason", n)
			}
			continue
		}
		f := strings.Split(string(line), "\t")
		typ := f[0]
		rec, ok := records[typ]
		counts[typ]++
		switch f = f[1:]; {
		case !ok:
			return nil, fmt.Errorf("disks: section %s, line %d: an unknown record", section, n)
		case len(f) < rec.min || len(f) > rec.max:
			return nil, fmt.Errorf("disks: section %s, line %d: a record with %d fields", section, n, len(f))
		case counts[typ] > max(1, most[typ]):
			return nil, fmt.Errorf("disks: section %s, line %d: more records of one kind than there can be", section, n)
		}
		for i := range f {
			f[i] = unescape(f[i])
		}
		switch typ {
		case "dev":
			if !deviceName.MatchString(f[0]) {
				return nil, fmt.Errorf("disks: section %s, line %d: no name of a device", section, n)
			}
		case "system":
			for _, t := range []string{"fstab", "crypt", "key", "link", "folder", "dir", "cut"} {
				delete(counts, t)
			}
		}
		rec.take(r, f)
		if typ == "dev" {
			if links += strings.Count(r.devs[len(r.devs)-1].f["slaves"], ",") + 1; links > maxLinks {
				return nil, fmt.Errorf("disks: section %s, line %d: more devices on others than there can be", section, n)
			}
		}
	}
	return nil, fmt.Errorf("disks: the output ends in the section %s, before its end", orNone(section))
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// unescape takes the \ooo of a value back. A backslash without three octal
// digits stays.
func unescape(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b = append(b, byte(n))
				i += 3
				continue
			}
		}
		b = append(b, s[i])
	}
	return string(b)
}

// unhex takes back the \xNN that blkid writes in the names it reads from a
// disk.
func unhex(s string) string {
	if !strings.Contains(s, `\x`) {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if n, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b = append(b, byte(n))
				i += 3
				continue
			}
		}
		b = append(b, s[i])
	}
	return string(b)
}

// clean makes a text from a server fit to be shown and kept: valid UTF-8 in
// one line, without control characters and without characters that only
// change how others are shown (bidirectional marks, zero-width ones), at
// most limit characters.
func clean(s string, limit int) string {
	if len(s) > 4*limit+4 {
		s = s[:4*limit+4]
		for len(s) > 0 && !utf8.RuneStart(s[len(s)-1]) {
			s = s[:len(s)-1]
		}
	}
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(c rune) rune {
		switch {
		case unicode.IsControl(c):
			return ' '
		case unicode.Is(unicode.Cf, c), c == '\u2028', c == '\u2029':
			return -1
		}
		return c
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > limit {
		s = strings.TrimSpace(string([]rune(s)[:limit]))
	}
	return s
}
