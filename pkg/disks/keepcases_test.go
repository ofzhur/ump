// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The machines that images/test-keep-plan.sh makes the installer's plans
// for, with the plan of each. Here the survey of the same machine is made,
// from what install/survey.sh would print.
const keepCases = "../../images/testdata/keep-data"

// lsdev is a device as lsblk shows it.
type lsdev struct {
	Name, KName, Path, Type, FSType, UUID, Label, PartUUID, PartLabel, PartType, PTType, Tran string
	Size, Start                                                                               int64
	RO, RM                                                                                    bool
	Children                                                                                  []*lsdev
}

type keepCase struct {
	name string
	dir  string
	efi  bool
	plan []byte // as install.sh writes it with --plan
	doc  struct {
		Refused string
		Resumed bool
		Options struct {
			Keep_Root bool
			Format    []string
		}
		Root struct{ Device, Subvolume, UUID string }
	}
	order  []*lsdev
	dev    map[string]*lsdev
	parent map[string][]string
}

func readCase(t *testing.T, dir string) *keepCase {
	t.Helper()
	read := func(name string) string {
		text, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	c := &keepCase{name: filepath.Base(dir), dir: dir, efi: true, dev: map[string]*lsdev{}, parent: map[string][]string{}}
	for _, l := range strings.Split(read("case"), "\n") {
		if strings.HasPrefix(l, "efi=0") {
			c.efi = false
		}
	}
	_, plan, ok := strings.Cut(read("expected"), "--- the plan (--plan)\n")
	if !ok {
		t.Fatalf("%s: there is no plan", c.name)
	}
	c.plan = []byte(plan)
	if err := json.Unmarshal(c.plan, &c.doc); err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	var ls struct{ Blockdevices []*lsdev }
	if err := json.Unmarshal([]byte(read("lsblk.json")), &ls); err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	byPath := map[string]*lsdev{}
	var walk func(d *lsdev, parent string)
	walk = func(d *lsdev, parent string) {
		// a volume on an array is there once for each disk of the array,
		// here under other names of the kernel
		if o := byPath[d.Path]; o != nil {
			d = o
		}
		byPath[d.Path] = d
		if c.dev[d.KName] == nil {
			c.dev[d.KName] = d
			c.order = append(c.order, d)
		}
		if parent != "" && !slices.Contains(c.parent[d.KName], parent) {
			c.parent[d.KName] = append(c.parent[d.KName], parent)
		}
		for _, o := range d.Children {
			walk(o, d.KName)
		}
	}
	for _, d := range ls.Blockdevices {
		if d.Type != "loop" && d.Type != "rom" {
			walk(d, "")
		}
	}
	return c
}

// octal writes a value as the script does.
func octal(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if c := s[i]; c > 0x20 && c < 0x7f && c != '\\' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, `\%03o`, c)
		}
	}
	return b.String()
}

// tree is where a case has the files of a device.
func (c *keepCase) tree(d *lsdev) string { return filepath.Join(c.dir, "fs", d.Path) }

func lines(path string) []string {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(text), "\n"), "\n")
}

// look is the survey of a case: from the rescue system, or from the system
// that the plan replaces. before has the old system where an installation
// that was interrupted had begun.
func (c *keepCase) look(t *testing.T, from string, before bool) *Survey {
	t.Helper()
	var dev, sig, mounts, volumes, sets, systems strings.Builder
	row := func(b *strings.Builder, fields ...string) {
		out := []string{}
		for _, f := range fields {
			if k, v, pair := strings.Cut(f, "="); pair && v == "" && k != "" {
				continue // a value that is not there
			}
			out = append(out, f)
		}
		b.WriteString(strings.Join(out, "\t") + "\n")
	}
	// what an interrupted installation had written already: the old system's
	// files, and what its plan says was in the things that it formatted
	begun := filepath.Join(c.dir, "ram")
	if lines(filepath.Join(begun, "plan.json")) == nil {
		begun = filepath.Join(c.dir, "fs", c.doc.Root.Device, ".ump-keep-data")
	}
	var was struct {
		Format []struct{ Device, Mountpoint, Was, UUID, Label string }
	}
	if text, err := os.ReadFile(filepath.Join(begun, "plan.json")); err != nil || !before {
		begun = ""
	} else if err := json.Unmarshal(text, &was); err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	number := map[string]string{}
	groups := map[string]bool{}
	next := map[string]int64{}
	members := map[string][]string{}
	for i, now := range c.order {
		d := new(*now)
		for _, f := range was.Format {
			if begun != "" && f.Device == d.Path {
				d.FSType, d.UUID, d.Label = cmp.Or(f.Was, d.FSType), cmp.Or(f.UUID, d.UUID), f.Label
				for _, l := range lines(filepath.Join(begun, "etc/fstab")) {
					if e := strings.Fields(l); len(e) > 3 && e[1] == f.Mountpoint && strings.HasPrefix(e[0], "LABEL=") {
						d.Label = e[0][6:]
					}
				}
			}
		}
		number[d.KName] = fmt.Sprintf("8:%d", i)
		f := []string{"dev", d.KName, "dev=" + number[d.KName], fmt.Sprintf("size=%d", d.Size/512)}
		on := c.parent[d.KName]
		s := []string{"sig", d.KName}
		if d.RO {
			f = append(f, "ro=1")
		}
		switch {
		case d.Type == "disk":
			kind := "vpd="
			if strings.HasPrefix(d.KName, "nvme") {
				kind = "nvme="
			}
			f = append(f, "model=EXAMPLE", kind+"SERIAL-"+strings.ToUpper(d.KName))
			if d.Tran == "usb" || d.RM {
				f = append(f, "usb=1")
			}
			if d.PTType != "" {
				s = append(s, "table="+d.PTType)
				if d.PTType == "gpt" {
					s = append(s, fmt.Sprintf("tableid=00000000-0000-4000-8000-%012d", i))
				}
			}
		case d.Type == "part":
			start := d.Start
			if start == 0 {
				start = max(2048, next[on[0]])
			}
			next[on[0]] = start + d.Size/512
			f = append(f, "parent="+on[0], "part="+strings.TrimLeft(d.KName, "abcdefghijklmnopqrstuvwxyz"), fmt.Sprintf("start=%d", start))
			s = append(s, "scheme="+d.PTType, "part="+d.PartUUID, "partname="+octal(d.PartLabel), "parttype="+d.PartType)
		case d.Type == "lvm":
			vg, lv := lvmSplit(d.Name)
			if !groups[vg] {
				groups[vg] = true
				row(&volumes, "vg", vg+"-uuid", "1000000000000", "0", "0", vg)
			}
			row(&volumes, "lv", vg+"-uuid", lv+"-uuid", fmt.Sprint(d.Size), "linear", "", "", lv, "", "/dev/"+on[0]+"(0)")
			f = append(f, "slaves="+strings.Join(on, ","), "virtual=1", "dm="+d.Name, "dmuuid=LVM-"+strings.ReplaceAll(vg+"-uuid"+lv+"-uuid", "-", ""))
			for _, o := range on {
				if !slices.Contains(members[vg], o) {
					members[vg] = append(members[vg], o)
				}
			}
		case d.Type == "crypt":
			u := strings.ReplaceAll(c.dev[on[0]].UUID, "-", "")
			f = append(f, "slaves="+strings.Join(on, ","), "virtual=1", "dm="+d.Name, "dmuuid=CRYPT-LUKS2-"+u+"-"+d.Name)
		default: // an array
			f = append(f, "slaves="+strings.Join(on, ","), "virtual=1", "md="+d.Type, "mdmeta=1.2", "mdmissing=0")
			row(&sets, "array", d.KName, "level="+d.Type, "uuid="+c.dev[on[0]].UUID, "name="+octal(c.dev[on[0]].Label))
		}
		if d.FSType == "" {
			s = append(s, "status=2")
		} else {
			s = append(s, "type="+d.FSType, "uuid="+octal(d.UUID), "label="+octal(d.Label))
		}
		if d.FSType == "linux_raid_member" {
			row(&sets, "member", d.KName, "uuid="+d.UUID, "name="+octal(d.Label), "level=raid1", "devices=2")
		}
		row(&dev, f...)
		row(&sig, s...)
	}
	for vg, on := range members {
		for _, o := range on {
			row(&volumes, "pv", c.dev[o].UUID, vg+"-uuid", "a--", "/dev/"+o)
		}
	}
	for _, k := range []string{"pvs", "vgs", "lvs"} {
		row(&volumes, "ran", k, "0")
	}

	found := func(d *lsdev) (string, string, bool) {
		at := []string{"", "@", "root", "@rootfs"}
		if def := lines(c.tree(d) + ".default"); len(def) == 1 {
			at = append([]string{def[0]}, at...)
		}
		// the plan's own, where no look searches
		if d.Path == c.doc.Root.Device && from == FromRunning {
			at = []string{c.doc.Root.Subvolume}
		}
		if begun != "" && d.Path == c.doc.Root.Device {
			return begun, c.doc.Root.Subvolume, true
		}
		for _, sub := range at {
			if base := filepath.Join(c.tree(d), sub); lines(filepath.Join(base, "etc/os-release")) != nil && lines(filepath.Join(base, "etc/fstab")) != nil {
				return base, sub, true
			}
		}
		return "", "", false
	}
	for _, d := range c.order {
		base, sub, ok := found(d)
		if !ok || from == FromRunning && d.Path != c.doc.Root.Device {
			continue
		}
		s := []string{"system", d.KName, "host=old"}
		if from == FromRunning {
			s[1] = "-"
			row(&mounts, "mount", number[d.KName], d.FSType, "/"+sub, "/", d.Path, "-")
		}
		for _, l := range lines(filepath.Join(base, "etc/os-release")) {
			k, v, _ := strings.Cut(l, "=")
			if k == "ID" || k == "VERSION_ID" || k == "NAME" {
				s = append(s, strings.ToLower(k)+"="+octal(strings.Trim(v, `"`)))
			}
		}
		if sub != "" {
			s = append(s, "sub="+octal("/"+sub))
		}
		row(&systems, s...)
		for _, l := range lines(filepath.Join(base, "etc/fstab")) {
			if f := strings.Fields(l); len(f) >= 4 && !strings.HasPrefix(f[0], "#") {
				row(&systems, "fstab", strings.ReplaceAll(f[0], `"`, ""), f[1], f[2], f[3])
			}
		}
		for _, l := range lines(filepath.Join(base, "etc/crypttab")) {
			if f := strings.Fields(l); len(f) >= 2 && !strings.HasPrefix(f[0], "#") {
				key := ""
				if len(f) > 2 && strings.HasPrefix(f[2], "/") {
					key = f[2]
				}
				systems.WriteString("crypt\t" + f[0] + "\t" + f[1] + "\t" + key + "\t\n")
			}
		}
		for _, l := range lines(filepath.Join(c.dir, "links")) {
			if f := strings.Fields(l); len(f) == 2 && strings.Count(f[0], "/") > 2 {
				for _, o := range c.order {
					if o.Path == f[1] || "/dev/"+o.KName == f[1] {
						row(&systems, "link", f[0], o.KName)
					}
				}
			}
		}
	}
	if from == FromRunning {
		// the old system has its arrays by the names that it gave them
		for _, l := range lines(filepath.Join(c.dir, "fs", c.doc.Root.Device, "etc/mdadm/mdadm.conf")) {
			f := strings.Fields(l)
			for _, o := range c.order {
				if m := c.parent[o.KName]; strings.HasPrefix(l, "ARRAY /dev/md/") && strings.HasPrefix(o.Type, "raid") &&
					strings.Contains(strings.ReplaceAll(l, ":", ""), strings.ReplaceAll(c.dev[m[0]].UUID, "-", "")) {
					row(&systems, "link", f[1], o.KName)
				}
			}
		}
	}
	firmware := "bios"
	if c.efi {
		firmware = "uefi"
	}
	text := testMarker + " about\nformat\t1\nmode\t" + from + "\nuid\t0\narch\tx86_64\nfirmware\t" + firmware +
		"\nboot\tb\nuptime\t100\nnow\t1000000\nmachine\ntools\tblkid\tlvs\tmdadm\tbtrfs\tdumpe2fs\txfs_db\n"
	for _, s := range []struct {
		name string
		b    *strings.Builder
	}{{"devices", &dev}, {"mounts", &mounts}, {"signatures", &sig}, {"volumes", &volumes}, {"sets", &sets}, {"systems", &systems}} {
		text += testMarker + " " + s.name + "\n" + s.b.String()
	}
	out, err := Parse(testMarker, []byte(text+testMarker+" end ok\n"))
	if err != nil {
		t.Fatalf("%s: %v\n%s", c.name, err, text)
	}
	return out
}

// lvmSplit takes a name of the device mapper apart.
func lvmSplit(name string) (vg, lv string) {
	name = strings.ReplaceAll(name, "--", "\x00")
	vg, lv, _ = strings.Cut(name, "-")
	return strings.ReplaceAll(vg, "\x00", "-"), strings.ReplaceAll(lv, "\x00", "-")
}

// wish is what a person would have asked for to get the plan.
func (c *keepCase) wish(t *testing.T, s *Survey) Wish {
	t.Helper()
	w := &KeepWish{KeepRoot: c.doc.Options.Keep_Root}
	var y *System
	for i := range s.Systems {
		for _, x := range s.Things {
			if x.Key == s.Systems[i].Root && x.path() == c.doc.Root.Device {
				y, w.Root = &s.Systems[i], x.Key
			}
		}
	}
	if y == nil {
		return Wish{Way: WayKeep, Keep: w}
	}
	for _, at := range c.doc.Options.Format {
		for _, l := range y.Mounts {
			if l.At == folder(at) && at != "/" {
				w.Format = append(w.Format, l.Thing)
			}
		}
	}
	return Wish{Way: WayKeep, Keep: w}
}

// otherwise are the machines where a decision is refused, or does not allow
// the plan, with words of the reason. Where a survey knows less than the
// installer it says so before the server is restarted.
var otherwise = map[string]string{
	// a rescue system gives disks other names than the old system did
	"crypttab-swap-data rescue":        "makes /dev/vda4 anew at each start, and which device that is cannot be told from here",
	"crypttab-swap-kernel-name rescue": "makes /dev/vda4 anew at each start, and which device that is cannot be told from here",
	"luks-data rescue":                 "makes /dev/nvme0n1p6 anew at each start, and which device that is cannot be told from here",
	"kernel-name-boot-proven rescue":   "/dev/vda2 at /boot, and which device that is cannot be told from here",
	"md-named rescue":                  "/dev/md/boot at /boot, and which device that is cannot be told from here",
	// the installer does not mount this one for the same reason
	"kernel-names-shifted-data running": "would not mount sdb1 on SERIAL-SDB at /data",
	// a person named another snapshot than the one that the survey found
	"btrfs-subvolume-option rescue": `would replace the subvolume "@snapshots/2/snapshot", and the decision is about the subvolume "@"`,
	// a root that no system was found on
	"no-system-root running":     "no old system was found",
	"no-system-root rescue":      "no old system was found",
	"resume-broken-root running": "finds no old system on vg0/root",
	"resume-broken-root rescue":  "finds no old system on vg0/root",
}

// accepted are the machines for which the installer makes a plan.
func accepted(t *testing.T) []*keepCase {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(keepCases, "*", "lsblk.json"))
	if err != nil || len(dirs) < 100 {
		t.Fatal("the recorded machines are not there", err)
	}
	var out []*keepCase
	for _, d := range dirs {
		if c := readCase(t, filepath.Dir(d)); c.doc.Refused == "" {
			out = append(out, c)
		}
	}
	if len(out) < 50 {
		t.Fatalf("%d machines with a plan", len(out))
	}
	return out
}

func parsePlan(t *testing.T, text []byte) KeepPlan {
	t.Helper()
	p, err := ParseKeepPlan(text)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// TestKeepCases: for every recorded machine for which the installer makes a
// plan, a decision made from a look at the same machine allows the plan.
func TestKeepCases(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range accepted(t) {
		for _, from := range []string{FromRunning, FromRescue} {
			name := c.name + " " + from
			t.Run(name, func(t *testing.T) {
				s := c.look(t, from, true)
				want := otherwise[name]
				seen[name] = true
				d, p := s.Decide(c.wish(t, s))
				if d == nil {
					if want == "" || !strings.Contains(problems(p), want) {
						t.Fatalf("there is no decision: %s\n%s", problems(p), show(s))
					}
					return
				}
				// as it comes back from whoever keeps it
				text, err := json.Marshal(d)
				if err != nil {
					t.Fatal(err)
				}
				if d, err = ParseDecision(text); err != nil {
					t.Fatalf("the decision cannot be read again: %v\n%s", err, text)
				}
				now := c.look(t, FromRescue, false)
				got := differences(d.Covers(now, parsePlan(t, c.plan)))
				if got != "" && (want == "" || !strings.Contains(got, want)) || got == "" && want != "" {
					t.Errorf("want %q, got:\n%s\n%s\n%+v", want, got, show(now), d.Keep)
				}
				if c.doc.Resumed || want != "" {
					return
				}
				// the installer is told the root that it finds by itself
				r, ok := d.Replaced(now, nil)
				root, sub, _ := strings.Cut(r.Root, ":")
				if !ok || root != c.doc.Root.Device && root != "UUID="+strings.ToLower(c.doc.Root.UUID) || sub != c.doc.Root.Subvolume {
					t.Errorf("the root is %s, not %+v", r.Root, c.doc.Root)
				}
				if got := differences(d.Check(now, nil)); got != "" {
					t.Errorf("the disks are not as they were decided on:\n%s\n%s\n%+v", got, show(now), d)
				}
			})
		}
	}
	for name := range otherwise {
		if !seen[name] {
			t.Errorf("%s: there is no such machine", name)
		}
	}
}

// TestKeepCasesRefused: a plan that the installer refused to make covers
// nothing.
func TestKeepCasesRefused(t *testing.T) {
	ok := accepted(t)[0]
	s := ok.look(t, FromRunning, true)
	d, p := s.Decide(ok.wish(t, s))
	if d == nil {
		t.Fatal(problems(p))
	}
	plan := parsePlan(t, []byte(`{"version":1,"refused":"no old system is found"}`))
	if plan.Refused != "no old system is found" {
		t.Errorf("refused: %q", plan.Refused)
	}
	if got := differences(d.Covers(s, plan)); !strings.Contains(got, "made no plan") {
		t.Errorf("got %q", got)
	}
}

// TestKeepCasesChanged: with one thing in the plan changed, no decision
// allows it.
func TestKeepCasesChanged(t *testing.T) {
	type doc = map[string]any
	list := func(p doc, key string) []any { l, _ := p[key].([]any); return l }
	for _, c := range accepted(t) {
		if otherwise[c.name+" "+FromRunning] != "" {
			continue
		}
		s := c.look(t, FromRunning, true)
		d, p := s.Decide(c.wish(t, s))
		if d == nil {
			t.Errorf("%s: %s", c.name, problems(p))
			continue
		}
		now := c.look(t, FromRescue, false)
		root := c.dev[kname(c, c.doc.Root.Device)]
		// something that the decision keeps, and something that it does not
		// know
		var kept, other *lsdev
		for _, o := range c.order {
			if o.FSType == "" || o.FSType == "linux_raid_member" || o.FSType == "LVM2_member" || o.Path == root.Path || o.UUID == root.UUID {
				continue
			}
			for _, m := range d.Keep.Mounts {
				if m.At != espAt && strings.EqualFold(m.ID.Value, o.UUID) {
					kept = o
				}
			}
			if strings.Contains(string(c.plan), `"`+o.Path+`"`) {
				other = o
			}
		}
		clone := *c
		clone.dev, clone.parent = map[string]*lsdev{}, map[string][]string{}
		for k, v := range c.dev {
			clone.dev[k] = v
		}
		for k, v := range c.parent {
			clone.parent[k] = v
		}
		twin := *root
		twin.Type, twin.KName, twin.Name, twin.Path = "part", "sdx1", "sdx1", "/dev/sdx1"
		twin.PartUUID, twin.PTType, twin.Start = "99999999-0000-4000-8000-000000000001", "gpt", 2048
		clone.dev["sdx"] = &lsdev{Name: "sdx", KName: "sdx", Path: "/dev/sdx", Type: "disk", PTType: "gpt", Size: root.Size + 1<<30}
		clone.dev["sdx1"] = &twin
		clone.parent["sdx1"] = []string{"sdx"}
		clone.order = append(slices.Clone(c.order), clone.dev["sdx"], &twin)
		cloned := clone.look(t, FromRescue, false)
		if r, ok := d.Replaced(cloned, nil); ok && root.UUID != "" && !strings.HasPrefix(r.Root, root.Path) {
			t.Errorf("%s: beside a copy of it the root is %s", c.name, r.Root)
		}
		// the same once the root holds something else: a copy on its own disk
		// has the last of its old contents
		on := root.KName
		for len(c.parent[on]) > 0 {
			on = c.parent[on][0]
		}
		made, rest := *root, twin
		made.UUID = newRoot
		rest.KName, rest.Name, rest.Path, rest.Start = on+"p99", on+"p99", "/dev/"+on+"p99", 900000000
		last := *c
		last.dev, last.parent, last.order = maps.Clone(c.dev), maps.Clone(c.parent), append(slices.Clone(c.order), &rest)
		last.dev[root.KName], last.order[slices.Index(c.order, root)] = &made, &made
		last.dev[rest.KName], last.parent[rest.KName] = &rest, []string{on}
		formatted := last.look(t, FromRescue, false)
		if root.UUID != "" {
			if got := differences(d.Check(formatted, nil)); !strings.Contains(got, DiffOtherContents+": ") {
				t.Errorf("%s: of a root that holds something else, beside a copy of it, Check says %q", c.name, got)
			}
			if r, ok := d.Replaced(formatted, nil); !ok || !strings.HasPrefix(r.Root, "UUID="+newRoot) {
				t.Errorf("%s: beside the last copy of it the root is %v, %s", c.name, ok, r.Root)
			}
		}

		format := func(dev *lsdev, at string) any {
			return doc{"device": dev.Path, "filesystem": "ext4", "mountpoint": at, "how": "mkfs", "was": dev.FSType, "uuid": dev.UUID, "label": "", "size_mb": 1}
		}
		changes := map[string]struct {
			now  *Survey
			make func(p doc) bool
		}{
			"another root": {now, func(p doc) bool {
				if other == nil {
					return false
				}
				r := p["root"].(doc)
				r["device"], r["uuid"] = other.Path, other.UUID
				return true
			}},
			"another root formatted": {now, func(p doc) bool {
				f := list(p, "format")
				if other == nil || len(f) == 0 {
					return false
				}
				f[0].(doc)["device"], f[0].(doc)["uuid"] = other.Path, other.UUID
				return true
			}},
			"a copy of the root": {cloned, func(p doc) bool {
				p["root"].(doc)["device"] = twin.Path
				for _, f := range list(p, "format") {
					if f.(doc)["device"] == root.Path {
						f.(doc)["device"] = twin.Path
					}
				}
				return true
			}},
			"the last copy of the root": {formatted, func(p doc) bool {
				p["root"].(doc)["device"] = rest.Path
				for _, f := range list(p, "format") {
					if f.(doc)["device"] == root.Path {
						f.(doc)["device"] = rest.Path
					}
				}
				return root.UUID != ""
			}},
			"one more format": {now, func(p doc) bool {
				if kept == nil {
					return false
				}
				p["format"] = append(list(p, "format"), format(kept, "/srv/else"))
				return true
			}},
			"what is kept formatted in its place": {now, func(p doc) bool {
				for i, k := range list(p, "keep") {
					if kept != nil && k.(doc)["device"] == kept.Path {
						p["format"] = append(list(p, "format"), format(kept, k.(doc)["mountpoint"].(string)))
						p["keep"] = slices.Delete(list(p, "keep"), i, i+1)
						return true
					}
				}
				return false
			}},
			"a subvolume more": {now, func(p doc) bool {
				p["format"] = append(list(p, "format"), doc{"device": root.Path, "filesystem": "btrfs", "mountpoint": "/home", "how": "subvolume", "subvolume": "@home", "size_mb": 1})
				return true
			}},
			"what is kept not mounted": {now, func(p doc) bool {
				for i, k := range list(p, "keep") {
					if kept != nil && k.(doc)["device"] == kept.Path {
						p["keep"] = slices.Delete(list(p, "keep"), i, i+1)
						return true
					}
				}
				return false
			}},
			"what is kept mounted elsewhere": {now, func(p doc) bool {
				for _, k := range list(p, "keep") {
					if kept != nil && k.(doc)["device"] == kept.Path {
						k.(doc)["mountpoint"] = "/srv/else"
						return true
					}
				}
				return false
			}},
			"what is kept made anew at each start": {now, func(p doc) bool {
				if kept == nil {
					return false
				}
				p["volatile"] = append(list(p, "volatile"), doc{"device": kept.Path, "filesystem": "swap", "mountpoint": "-", "name": "x", "source": "/dev/x", "options": "swap", "how": "swap"})
				return true
			}},
			"the old system's files": {now, func(p doc) bool {
				o := p["options"].(doc)
				o["keep_root"] = o["keep_root"] != true
				return true
			}},
			"files moved on another": {now, func(p doc) bool {
				if other == nil {
					return false
				}
				p["aside"] = append(list(p, "aside"), doc{"device": other.Path, "filesystem": other.FSType, "from": "/", "mountpoint": "/old-root-DATE", "how": "moved"})
				return true
			}},
			"the boot loader elsewhere": {now, func(p doc) bool {
				if other == nil {
					return false
				}
				b := p["boot"].(doc)
				if c.efi && b["esp"] != other.Path {
					b["esp"] = other.Path
				} else {
					b["bios_disks"] = append(list(b, "bios_disks"), "/dev/sdy")
				}
				return true
			}},
			"a key": {now, func(p doc) bool {
				p["boot"].(doc)["firmware_update"] = "/dev/sda"
				return true
			}},
			"a part":    {now, func(p doc) bool { p["wipe"] = []any{"/dev/sda"}; return true }},
			"a version": {now, func(p doc) bool { p["version"] = 2; return true }},
			"a word": {now, func(p doc) bool {
				l := list(p, "format")
				if len(l) == 0 {
					return false
				}
				l[0].(doc)["how"] = "wipefs"
				return true
			}},
		}
		for name, x := range changes {
			var p doc
			if err := json.Unmarshal(c.plan, &p); err != nil {
				t.Fatal(err)
			}
			if !x.make(p) {
				continue
			}
			text, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			got := d.Covers(x.now, parsePlan(t, text))
			if len(got) == 0 {
				t.Errorf("%s: %s: the decision allows it\n%s\n%s", c.name, name, text, show(x.now))
			}
			for _, o := range got {
				if o.Code != DiffPlan {
					t.Errorf("%s: %s: code %s: %s", c.name, name, o.Code, o.Text)
				}
			}
		}
		// beside a copy, the old root itself is still the one
		if got := differences(d.Covers(cloned, parsePlan(t, c.plan))); got != "" {
			t.Errorf("%s: with a copy of the root beside it: %s", c.name, got)
		}
	}
}

func kname(c *keepCase, path string) string {
	for _, o := range c.order {
		if o.Path == path {
			return o.KName
		}
	}
	return ""
}

// TestKeepCaseSecrets: the plan, which is handed on and which the installer
// prints, has none of the secrets in the tables of the old system, also
// where it refuses. The new tables have them.
func TestKeepCaseSecrets(t *testing.T) {
	secret := regexp.MustCompile(`planted-[0-9a-z]+`)
	// of the entries that the new system does not mount
	gone := []string{"planted-old", "planted-pass", "planted-gone"}
	for name, n := range map[string]int{"secrets": 20, "secrets-format": 1} {
		c := readCase(t, filepath.Join(keepCases, name))
		expected, err := os.ReadFile(filepath.Join(c.dir, "expected"))
		if err != nil {
			t.Fatal(err)
		}
		said, tables, _ := strings.Cut(string(expected), "--- /etc/fstab\n")
		tables, _, _ = strings.Cut(tables, "--- the plan (--plan)\n")
		if words := secret.FindAllString(said+string(c.plan), -1); words != nil {
			t.Errorf("%s: the installer says %v", name, words)
		}
		var planted []string
		for _, f := range []string{"etc/fstab", "etc/crypttab"} {
			planted = append(planted, secret.FindAllString(strings.Join(lines(filepath.Join(c.tree(c.dev["vda2"]), f)), "\n"), -1)...)
		}
		if len(planted) != n {
			t.Errorf("%s has %d secrets, not %d: %v", name, len(planted), n, planted)
		}
		for _, word := range planted {
			if c.doc.Refused == "" && strings.Contains(tables, word) == slices.Contains(gone, word) {
				t.Errorf("%s: %s is in the new tables, or is not, against what becomes of its entry", name, word)
			}
		}
	}
}
