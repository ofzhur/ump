// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// KeepPlanVersion is the version of the installer's plans for keeping the
// data that this package knows.
const KeepPlanVersion = 1

// MaxKeepPlan is the most bytes of such a plan.
const MaxKeepPlan = 128 << 10

// KeepPlan is what the installer is about to do where it keeps the data:
// the file that install.sh writes with --plan. ParseKeepPlan reads it, and
// Decision.Covers compares it with a decision.
type KeepPlan struct {
	// Refused is why the installer makes no plan; empty when it made one.
	Refused string
	// Hash is what the installer takes to confirm the plan: 64
	// hexadecimal digits.
	Hash string

	version int
	unknown []string
	doc     planDoc
}

// planDoc are the parts of a plan that say what is written to, and what is
// mounted where. The CLI reads less of the same file: KeepPlan in
// internal/install.
type planDoc struct {
	Version int    `json:"version"`
	Refused string `json:"refused"`
	Hash    string `json:"hash"`
	Resumed bool   `json:"resumed"`
	Options struct {
		KeepRoot bool `json:"keep_root"`
	} `json:"options"`
	Root struct {
		Device    string `json:"device"`
		Subvolume string `json:"subvolume"`
		UUID      string `json:"uuid"`
		Known     *bool  `json:"known"`
	} `json:"root"`
	Boot struct {
		ESP          string   `json:"esp"`
		Boot         string   `json:"boot"`
		BIOSDisks    []string `json:"bios_disks"`
		BIOSOptional []string `json:"bios_optional"`
		Disk         string   `json:"disk"`
		Disks        []string `json:"disks"`
	} `json:"boot"`
	Format   []planVolume `json:"format"`
	Keep     []planVolume `json:"keep"`
	Volatile []planVolume `json:"volatile"`
	Aside    []planVolume `json:"aside"`
	Entries  []struct {
		Spec       string `json:"spec"`
		Mountpoint string `json:"mountpoint"`
		Device     string `json:"device"`
		Action     string `json:"action"`
	} `json:"entries"`
}

type planVolume struct {
	Device     string `json:"device"`
	Mountpoint string `json:"mountpoint"`
	How        string `json:"how"`
	Subvolume  string `json:"subvolume"`
	UUID       string `json:"uuid"`
	From       string `json:"from"`
}

// planKeys are the keys of a plan that this version knows. "" are those of
// the whole; parts that only tell people something are not looked into.
var planKeys = map[string][]string{
	"": {"version", "refused", "os", "image", "firmware", "arch", "options", "resumed", "shrunk", "old", "root", "candidates", "boot", "format", "keep",
		"volatile", "aside", "unused", "untouched", "dropped", "lost", "crypttab", "packages", "warnings", "entries", "hash"},
	"options":  {"root", "keep_root", "format"},
	"root":     {"device", "subvolume", "filesystem", "was", "uuid", "size_mb", "by", "known", "free_mb"},
	"boot":     {"esp", "boot", "bios_disks", "bios_optional", "disk", "disks"},
	"format":   {"device", "filesystem", "mountpoint", "how", "subvolume", "was", "uuid", "label", "size_mb"},
	"keep":     {"device", "filesystem", "mountpoint", "uuid", "note", "spec"},
	"volatile": {"device", "filesystem", "mountpoint", "name", "source", "options", "how"},
	"aside":    {"device", "filesystem", "from", "mountpoint", "uuid", "how"},
	"crypttab": {"name", "device", "source", "keyfile", "options"},
	"entries":  {"spec", "mountpoint", "type", "options", "device", "action"},
}

var planHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ParseKeepPlan reads the installer's plan. What it does not know of the
// parts that say what is written is no error: Covers names it, and nothing
// is covered then.
func ParseKeepPlan(text []byte) (KeepPlan, error) {
	if len(text) > MaxKeepPlan {
		return KeepPlan{}, fmt.Errorf("disks: the installer's plan is over %d bytes", MaxKeepPlan)
	}
	var head map[string]json.RawMessage
	if err := json.Unmarshal(text, &head); err != nil || head == nil {
		return KeepPlan{}, errors.New("disks: the installer's plan is no JSON")
	}
	var p KeepPlan
	if json.Unmarshal(head["version"], &p.version) != nil || p.version != KeepPlanVersion {
		// another one may mean something else by the same names
		p.unknown = []string{"version " + cut(clean(string(head["version"]), maxQuoted), maxQuoted)}
		return p, nil
	}
	if err := json.Unmarshal(text, &p.doc); err != nil {
		return KeepPlan{}, fmt.Errorf("disks: the installer's plan cannot be read: %s", clean(err.Error(), maxName))
	}
	p.Refused, p.Hash = clean(p.doc.Refused, 8*maxSentence), p.doc.Hash
	if p.Refused == "" && !planHash.MatchString(p.Hash) {
		return KeepPlan{}, errors.New("disks: the installer's plan has no hash to confirm it by")
	}
	look := func(part string, v json.RawMessage) {
		var obj map[string]json.RawMessage
		if json.Unmarshal(v, &obj) != nil {
			return // it was read above, so that it is null
		}
		for k := range obj {
			name := strings.TrimPrefix(part+"."+k, ".")
			if name = cut(clean(name, maxQuoted), maxQuoted); !slices.Contains(planKeys[part], k) && !slices.Contains(p.unknown, name) {
				p.unknown = append(p.unknown, name)
			}
		}
	}
	look("", text)
	for part := range planKeys {
		v := bytes.TrimSpace(head[part])
		if part == "" || len(v) == 0 {
			continue
		}
		if v[0] != '[' {
			look(part, v)
			continue
		}
		var all []json.RawMessage
		if json.Unmarshal(v, &all) == nil {
			for _, o := range all {
				look(part, o)
			}
		}
	}
	for _, f := range p.doc.Format {
		p.word("format.how", f.How, "mkfs", "subvolume")
	}
	for _, a := range p.doc.Aside {
		p.word("aside.how", a.How, "mounted", "moved", "renamed")
	}
	for _, e := range p.doc.Entries {
		p.word("entries.action", e.Action, "root", "boot", "esp", "keep", "text", "aside", "unused", "swap", "drop", "format")
	}
	slices.Sort(p.unknown)
	return p, nil
}

// word notes a word of the plan that is none of those known.
func (p *KeepPlan) word(where, word string, known ...string) {
	if slices.Contains(known, word) {
		return
	}
	if what := where + " " + quote(clean(word, maxQuoted)); !slices.Contains(p.unknown, what) {
		p.unknown = append(p.unknown, what)
	}
}

// Covers compares the decision with what the installer is about to do, by
// its own plan: nothing in the answer means that it writes only to what the
// decision gives up, and mounts what stays where the decision has it. now
// is a look of the same boot as the plan, which says what the names of
// devices in it stand for. It does not rely on Check.
func (d *Decision) Covers(now *Survey, plan KeepPlan) []Difference {
	c := d.compare(now, nil)
	if d.Keep == nil {
		c.differ(DiffPlan, "", "the installer plans to keep the data, and the decision is another one")
		return c.out
	}
	if c.server(); len(c.out) > 0 {
		return c.out
	}
	if len(plan.unknown) > 0 {
		names := plan.unknown
		if len(names) > 4 {
			names = append(slices.Clone(names[:3]), strconv.Itoa(len(names)-3)+" more")
		}
		c.differ(DiffPlan, "", "the installer plans something this ump does not know (%s): nothing was written", list(names))
		return c.out
	}
	if plan.Refused != "" || plan.version != KeepPlanVersion {
		c.differ(DiffPlan, "", "the installer made no plan: nothing was written")
		return c.out
	}
	c.findDisks()
	p := &planned{compare: c, plan: &plan.doc, k: d.Keep, uuid: map[string]string{}}
	p.root()
	p.formatted()
	p.loader()
	p.anew()
	p.mounts()
	return c.out
}

// planned compares a plan.
type planned struct {
	*compare
	plan *planDoc
	k    *Keep
	// uuid is what the plan says is in a device.
	uuid map[string]string
	// rootThing is what the decision calls the old root.
	rootThing *Thing
}

// paths are the names that a thing can have under /dev.
func (t *Thing) path() string {
	switch t.Kind {
	case KindVolume, KindSnapshot:
		vg, lv, _ := strings.Cut(t.Name, "/")
		return "/dev/mapper/" + mapperName(vg, lv)
	case KindContainer:
		return "/dev/mapper/" + t.Name
	}
	return "/dev/" + strings.ReplaceAll(t.Name, "!", "/")
}

// device finds what the plan calls by a name: by this and by the UUID that
// the plan says is there. An array may have had another name when the
// server was looked at: it is found by the UUID alone. Nothing is found
// when several things fit.
func (p *planned) device(path, uuid string) *Thing {
	if uuid = strings.ToLower(uuid); uuid == "" {
		uuid = p.uuid[path]
	}
	holds := func(t *Thing) bool {
		return slices.ContainsFunc(t.Contents, func(i Identity) bool { return (i.Kind == IDFS || i.Kind == IDLUKS) && i.Value == uuid })
	}
	var named, held []*Thing
	for i := range p.now.Things {
		t := &p.now.Things[i]
		if t.path() == path && !(t.Kind == KindArray && t.Inactive) {
			named = append(named, t)
		}
		if uuid != "" && holds(t) && (t.Kind == KindArray || t.Holds == "btrfs") {
			held = append(held, t)
		}
	}
	if len(named) == 1 {
		// what the look could not read has no UUID there, and within one
		// boot only arrays change their names
		if t := named[0]; uuid == "" || holds(t) || t.Kind != KindArray && namesOf(t.Kind, t.Contents).inner.Kind == "" {
			return t
		}
	}
	if strings.HasPrefix(path, "/dev/md") && len(held) == 1 {
		return held[0]
	}
	return nil
}

// called is a device of the plan in a sentence.
func (p *planned) called(path string, t *Thing) string {
	if t != nil {
		return p.x.name(t)
	}
	return bare(clean(path, maxName))
}

func (p *planned) root() {
	r := &p.plan.Root
	for _, all := range [][]planVolume{p.plan.Format, p.plan.Keep, p.plan.Aside} {
		for _, v := range all {
			if v.UUID != "" {
				p.uuid[v.Device] = strings.ToLower(v.UUID)
			}
		}
	}
	if r.UUID != "" {
		p.uuid[r.Device] = strings.ToLower(r.UUID)
	}
	t := p.device(r.Device, "")
	// another disk of the same btrfs names it as well, while the old root
	// is there
	same := t != nil && (p.is(&p.k.Root, t, false) || p.plan.Resumed && p.is(&p.k.Root, t, true))
	if t != nil && !same && p.k.Root.Holds == "btrfs" && t.Holds == "btrfs" {
		i := Identity{IDFS, id(p.k.Root.Contents, IDFS)}
		_, there := p.again(&p.k.Root)
		same = there && !p.copied[i] && id(t.Contents, IDFS) == i.Value
	}
	switch {
	case !same:
		p.differ(DiffPlan, keyOf(t), "the installer would replace the system on %s, and the decision is about the one on %s", p.called(r.Device, t), p.k.Root.Name)
	case r.Subvolume != p.k.Subvol:
		p.differ(DiffPlan, t.Key, "the installer would replace %s, and the decision is about %s", subvolText(r.Subvolume), subvolText(p.k.Subvol))
	case r.Known != nil && !*r.Known:
		p.differ(DiffPlan, t.Key, "the installer finds no old system on %s", p.called(r.Device, t))
	}
	if p.plan.Options.KeepRoot != p.k.KeepRoot {
		if p.k.KeepRoot {
			p.differ(DiffPlan, "", "the installer would not keep the old system's files, and the decision keeps them")
		} else {
			p.differ(DiffPlan, "", "the installer would keep the old system's files, and the decision gives them up")
		}
	}
	if same {
		p.rootThing = t
	}
}

func keyOf(t *Thing) string {
	if t == nil {
		return ""
	}
	return t.Key
}

// formatted compares what the installer makes anew: the root, /boot, and
// what the decision names.
func (p *planned) formatted() {
	seen := map[string]bool{}
	for _, f := range p.plan.Format {
		t, at := p.device(f.Device, f.UUID), folder(unescape(f.Mountpoint))
		name := p.called(f.Device, t)
		if t != nil && seen[t.Key] {
			p.differ(DiffPlan, t.Key, "the installer would format %s twice", name)
			continue
		}
		if t != nil {
			seen[t.Key] = true
			if slices.ContainsFunc(p.x.disks(t.Key), func(k string) bool { return p.use[k] == "" }) {
				p.differ(DiffPlan, t.Key, "the installer would format %s, on a disk that the decision leaves alone", name)
				continue
			}
		}
		if at == "/" {
			switch {
			case p.rootThing == nil || t == nil || t.Key != p.rootThing.Key:
				p.differ(DiffPlan, keyOf(t), "the installer would format %s as the new root, and the decision gives up the one on %s", name, p.k.Root.Name)
			case p.k.KeepRoot:
				p.differ(DiffPlan, t.Key, "the installer would format %s, and the decision keeps the old system's files there", name)
			case f.How == "subvolume" && (f.Subvolume != p.k.Subvol || f.Subvolume == ""):
				p.differ(DiffPlan, t.Key, "the installer would delete %s on %s, and the decision gives up %s", subvolText(f.Subvolume), name, subvolText(p.k.Subvol))
			case f.How == "mkfs" && p.k.Subvol != "":
				p.differ(DiffPlan, t.Key, "the installer would format all of %s, and the decision gives up %s alone", name, subvolText(p.k.Subvol))
			}
			continue
		}
		if f.How != "mkfs" {
			p.differ(DiffPlan, keyOf(t), "the installer would delete %s on %s, which the decision does not give up", subvolText(f.Subvolume), name)
			continue
		}
		it := p.givenUp(t)
		switch {
		case it == nil && t != nil && p.staying(t) != nil:
			p.differ(DiffPlan, t.Key, "the installer would format %s (at %s), which was to stay", name, bare(at))
		case it == nil:
			p.differ(DiffPlan, keyOf(t), "the installer would format %s (at %s), which the decision does not give up", name, bare(at))
		case it.At != at:
			p.differ(DiffPlan, t.Key, "the installer would format %s for %s; when this was decided it was at %s", name, bare(at), bare(it.At))
		}
	}
}

// givenUp is what a thing was when it was decided that it is formatted:
// /boot, or a volume that the decision names. The root is compared by
// itself.
func (p *planned) givenUp(t *Thing) *Item {
	if t == nil {
		return nil
	}
	for i := range p.d.Gone {
		it := &p.d.Gone[i]
		if it.At == "" || it.At == "/" {
			continue
		}
		if p.is(it, t, false) || t.shut() && p.is(it, t, true) || p.plan.Resumed && p.is(it, t, true) {
			return it
		}
	}
	return nil
}

// staying is what a thing is among what stays; nil when it is nothing of
// that.
func (p *planned) staying(t *Thing) *Item {
	for i := range p.d.Stays {
		if it := &p.d.Stays[i]; p.isMount(it, t) {
			return it
		}
	}
	return nil
}

// loader compares where the boot loader goes.
func (p *planned) loader() {
	b := &p.plan.Boot
	if b.ESP != "" {
		t := p.device(b.ESP, "")
		var esp *Item
		if m := p.mountAt(espAt); m != nil {
			esp = p.d.stay(m.ID)
		}
		if t == nil || esp == nil || !p.isMount(esp, t) {
			p.differ(DiffPlan, keyOf(t), "the installer would add the boot loader to %s, which is not the EFI system partition of the decision", p.called(b.ESP, t))
		}
	}
	if b.Boot != "" && !slices.ContainsFunc(p.plan.Format, func(f planVolume) bool { return f.Device == b.Boot }) {
		if t := p.device(b.Boot, ""); p.givenUp(t) == nil {
			p.differ(DiffPlan, keyOf(t), "the installer would put the new /boot on %s, which the decision does not give up", p.called(b.Boot, t))
		}
	}
	disks := slices.Concat(b.BIOSDisks, b.BIOSOptional, b.Disks)
	if b.Disk != "" {
		disks = append(disks, b.Disk)
	}
	for _, path := range disks {
		i := slices.IndexFunc(p.now.Disks, func(d Disk) bool { return "/dev/"+strings.ReplaceAll(d.Name, "!", "/") == path })
		if i >= 0 && p.use[p.now.Disks[i].Key] != "" {
			continue
		}
		name, key := bare(clean(path, maxName)), ""
		if i >= 0 {
			name, key = p.now.Disks[i].called(), p.now.Disks[i].Key
		}
		p.differ(DiffPlan, key, "the installer would write to the disk %s, which the decision leaves alone", name)
	}
}

// anew compares what moves, and what each start of the new system makes
// anew.
func (p *planned) anew() {
	for _, a := range p.plan.Aside {
		if a.How == "mounted" {
			continue
		}
		t := p.device(a.Device, a.UUID)
		if t == nil || p.rootThing == nil || t.Key != p.rootThing.Key || !p.k.KeepRoot {
			p.differ(DiffPlan, keyOf(t), "the installer would move files on %s, which the decision does not say", p.called(a.Device, t))
		}
	}
	if p.k.KeepRoot && !slices.ContainsFunc(p.plan.Aside, func(a planVolume) bool { return a.How == "moved" || a.How == "renamed" }) {
		p.differ(DiffPlan, "", "the installer does not say that it moves the old system's files aside, and the decision keeps them")
	}
	for _, v := range p.plan.Volatile {
		t := p.device(v.Device, v.UUID)
		if t == nil || !slices.ContainsFunc(p.d.Gone, func(it Item) bool { return it.At == "" && !it.perhaps() && p.is(&it, t, true) }) {
			p.differ(DiffPlan, keyOf(t), "the new system would make %s anew at each start, which the decision does not give up", p.called(v.Device, t))
		}
	}
}

func (p *planned) mountAt(at string) *Mount {
	for i := range p.k.Mounts {
		if p.k.Mounts[i].At == at {
			return &p.k.Mounts[i]
		}
	}
	return nil
}

// mounts looks for each thing that the decision mounts in what the
// installer keeps or sets aside.
func (p *planned) mounts() {
	all := slices.Clone(p.plan.Keep)
	for _, a := range p.plan.Aside {
		if a.How == "mounted" {
			all = append(all, a)
		}
	}
	for i := range p.k.Mounts {
		m := &p.k.Mounts[i]
		it := p.d.stay(m.ID)
		if it == nil {
			continue // Validate refuses such a decision
		}
		found := false
		for _, v := range all {
			if v.Mountpoint == "swap" || folder(unescape(v.Mountpoint)) != m.At {
				continue
			}
			if v.Device == "" {
				// inside an encrypted volume that is locked now
				found = found || p.inside(it, v.Mountpoint)
				continue
			}
			t := p.device(v.Device, v.UUID)
			found = found || t != nil && p.isMount(it, t)
		}
		if !found {
			p.differ(DiffPlan, keyOf(p.mountOf(m)), "the installer would not mount %s at %s, where it was to be", it.Name, bare(m.At))
		}
	}
}

// inside says whether an entry of the plan without a device is an item of
// the decision by its UUID, while what that lies in is closed.
func (p *planned) inside(it *Item, at string) bool {
	if !p.unseen(it) {
		return false
	}
	for _, e := range p.plan.Entries {
		if e.Mountpoint != at || e.Action != "keep" || e.Device != "" {
			continue
		}
		tag, v, _ := strings.Cut(e.Spec, "=")
		if v = strings.ToLower(strings.Trim(v, `"`)); tag == "UUID" && v != "" && v == id(it.Contents, IDFS) {
			return true
		}
	}
	return false
}
