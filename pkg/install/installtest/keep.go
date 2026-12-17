// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
)

// LVMSurvey describes the disks of a server whose data a new system can
// keep (SetDisks): Debian 12 as db-01 on the first disk, with /boot and
// /home beside it and its root in the volume group "system", and the group
// "data" over the two others, with PostgreSQL's files, which the system
// mounts, and a volume "backup", which it does not.
func LVMSurvey() *disks.Survey {
	const (
		mib, gib = 1 << 20, 1 << 30
		system   = "jk27gt-ncdt-7tw7-r4ji-hh9t-c0kr-wish0u"
		data     = "clbkec-sz77-vmnb-zorn-ws1a-rqxd-7m7h0z"
	)
	ids := func(kv ...string) []disks.Identity {
		var out []disks.Identity
		for i := 0; i < len(kv); i += 2 {
			out = append(out, disks.Identity{Kind: kv[i], Value: kv[i+1]})
		}
		return out
	}
	s := DefaultSurvey()
	s.Disks = append(s.Disks, disks.Disk{Key: "d3", Name: "sdb", Model: s.Disks[1].Model, Size: s.Disks[1].Size, Kind: disks.DiskHDD,
		IDs: ids(disks.IDNAA, "5000c500a1b2c3d5", disks.IDSerialVPD, "zc1abcdf")})
	first, second := s.Disks[0], s.Disks[1]
	s.Things = []disks.Thing{
		{Key: "esp", On: []string{first.Key}, Kind: disks.KindPartition, Name: "nvme0n1p1", Holds: "vfat", Label: "ESP", Start: mib, Size: 512 * mib, Used: -1, Role: disks.RoleBoot, At: []string{"/boot/efi"},
			Contents: ids(disks.IDFS, "5c1d-7e20"), Place: ids(disks.IDPartition, "3f0c5a10-1b7e-4b52-9d0e-6f6f3a1c0d01")},
		{Key: "boot", On: []string{first.Key}, Kind: disks.KindPartition, Name: "nvme0n1p2", Holds: "ext4", Start: 513 * mib, Size: gib, Used: 210 * mib, At: []string{"/boot"},
			Contents: ids(disks.IDFS, "7f1b0d5c-30de-4c43-8a53-5b5f0f3c6a11"), Place: ids(disks.IDPartition, "3f0c5a10-1b7e-4b52-9d0e-6f6f3a1c0d02")},
		{Key: "pv1", On: []string{first.Key}, Kind: disks.KindPartition, Name: "nvme0n1p3", Holds: "LVM2_member", Start: 1537 * mib, Size: 470 * gib, Used: -1,
			Contents: ids(disks.IDPV, "3tve8m-rwp1-fhso-c5df-q9k6-ndnh-h6mpz8", disks.IDGroup, system), Place: ids(disks.IDPartition, "3f0c5a10-1b7e-4b52-9d0e-6f6f3a1c0d03")},
		{Key: "root", On: []string{"pv1"}, Kind: disks.KindVolume, Name: "system/root", Holds: "ext4", Size: 60 * gib, Used: 9 * gib, At: []string{"/"},
			Contents: ids(disks.IDVolume, "ob3cot-vmym-3bo7-oe4z-clmv-jyh5-iva6qn", disks.IDFS, "0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e001")},
		{Key: "home", On: []string{"pv1"}, Kind: disks.KindVolume, Name: "system/home", Holds: "ext4", Size: 200 * gib, Used: 31 * gib, At: []string{"/home"},
			Contents: ids(disks.IDVolume, "c6oewr-oiic-rzjn-zgcf-frda-urz7-6hnzoy", disks.IDFS, "0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e002")},
		{Key: "pv2", On: []string{second.Key}, Kind: disks.KindWholeDisk, Name: second.Name, Holds: "LVM2_member", Size: second.Size, Used: -1,
			Contents: ids(disks.IDPV, "krgemg-vq3x-tyoo-mtof-ph7x-ldal-rsxmu3", disks.IDGroup, data)},
		{Key: "pv3", On: []string{"d3"}, Kind: disks.KindWholeDisk, Name: "sdb", Holds: "LVM2_member", Size: second.Size, Used: -1,
			Contents: ids(disks.IDPV, "openhk-77ra-nn1s-gqzg-ftvk-vwun-h9jadp", disks.IDGroup, data)},
		{Key: "pg", On: []string{"pv2", "pv3"}, Kind: disks.KindVolume, Name: "data/pg", Holds: "xfs", Label: "pg", Size: 1000 * gib, Used: 412 * gib, At: []string{"/var/lib/postgresql"},
			Contents: ids(disks.IDVolume, "0skjhr-tdzq-x1ro-te8c-c3cl-w3ct-jwlplj", disks.IDFS, "245cb61a-d33c-4314-92c9-dd406ec640c9")},
		{Key: "backup", On: []string{"pv3"}, Kind: disks.KindVolume, Name: "data/backup", Holds: "ext4", Label: "backup", Size: 2000 * gib, Used: 890 * gib,
			Contents: ids(disks.IDVolume, "q1wert-yuio-pasd-fghj-klzx-cvbn-m12345", disks.IDFS, "6d8541aa-1ce1-48f2-b7c2-795b04228387")},
	}
	s.Groups = []disks.Group{
		{Kind: disks.GroupLVM, Name: "system", UUID: system, Size: 470 * gib, Free: 210 * gib, Members: []string{"pv1", "root", "home"}},
		{Kind: disks.GroupLVM, Name: "data", UUID: data, Size: 7450 * gib, Free: 4450 * gib, Members: []string{"pv2", "pv3", "pg", "backup"}},
	}
	s.Systems = []disks.System{{ID: "debian", Version: "12", HostName: "db-01", Root: "root"}}
	return s
}

// words takes a command line apart that iinst.ShellJoin joined.
func words(line string) []string {
	var out []string
	var b strings.Builder
	quoted, word := false, false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\'':
			quoted, word = !quoted, true
		case quoted:
			b.WriteByte(c)
		case c == '\\' && i+1 < len(line):
			i++
			b.WriteByte(line[i])
			word = true
		case c == ' ':
			if word {
				out = append(out, b.String())
			}
			b.Reset()
			word = false
		default:
			b.WriteByte(c)
			word = true
		}
	}
	if word {
		out = append(out, b.String())
	}
	return out
}

// installerArgs are the installer's arguments that the Machine reads.
type installerArgs struct {
	checked, keep, keepRoot bool
	root, plan, confirm     string
	format                  []string
}

// readArgs reads the installer's arguments; why is its refusal of them.
func (o *Options) readArgs(args []string) (a installerArgs, why string) {
	for i := 0; i < len(args); i++ {
		value := func() string {
			if i++; i < len(args) {
				return args[i]
			}
			return ""
		}
		switch arg := args[i]; {
		case arg == "--spec", arg == "--record":
			value()
		case o.OldInstaller && (arg == "--checked" || arg == "--keep-data"):
			return a, "install.sh: unknown argument " + arg
		case arg == "--checked":
			a.checked = true
		case arg == "--keep-data":
			a.keep = true
		case arg == "--keep-root":
			a.keepRoot = true
		case arg == "--root":
			a.root = value()
		case arg == "--format":
			a.format = append(a.format, value())
		case arg == "--plan":
			a.plan = value()
		case arg == "--confirm":
			a.confirm = value()
		default:
			return a, "install.sh: unknown argument " + arg
		}
	}
	switch {
	case a.keep && a.checked:
		return a, "install.sh: --checked and --keep-data contradict each other"
	case a.keep && a.plan == "" && a.confirm == "":
		return a, "install.sh: --keep-data installs a plan that was confirmed: --plan FILE or --dry-run shows it, --confirm HASH installs it"
	case !a.keep && (a.keepRoot || a.root != "" || a.plan != "" || a.confirm != "" || a.format != nil):
		return a, "install.sh: --root, --keep-root, --format, --plan and --confirm belong to --keep-data"
	}
	return a, ""
}

// keepPlan are the parts of the installer's plan for keeping the data that
// the Machine writes by.
type keepPlan struct {
	Refused string `json:"refused"`
	Hash    string `json:"hash"`
	Options struct {
		KeepRoot bool `json:"keep_root"`
	} `json:"options"`
	Root struct {
		Device string `json:"device"`
	} `json:"root"`
	Format []struct {
		Device     string `json:"device"`
		Filesystem string `json:"filesystem"`
	} `json:"format"`
	Entries []struct {
		Device     string `json:"device"`
		Mountpoint string `json:"mountpoint"`
		Action     string `json:"action"`
	} `json:"entries"`

	text []byte
	old  *oldSystem
}

// oldSystem is what the installer knows of the system that it replaces:
// from its files, or from what an attempt that failed saved of them on the
// root (saved is that file system then).
type oldSystem struct {
	name, host, root, saved string
	mounts                  []oldMount
}

type oldMount struct{ at, name string }

// thingNamed is the thing with this name; nil when there is none.
func thingNamed(s *disks.Survey, name string) *disks.Thing {
	for i := range s.Things {
		if s.Things[i].Name == name {
			return &s.Things[i]
		}
	}
	return nil
}

// doubled is a name of LVM as it is in the name of a device.
func doubled(s string) string { return strings.ReplaceAll(s, "-", "--") }

// devicePath is a thing under /dev, as the installer calls it.
func devicePath(t *disks.Thing) string {
	switch t.Kind {
	case disks.KindVolume:
		vg, lv, _ := strings.Cut(t.Name, "/")
		return "/dev/mapper/" + doubled(vg) + "-" + doubled(lv)
	case disks.KindContainer:
		return "/dev/mapper/" + t.Name
	}
	return "/dev/" + t.Name
}

// disksUnder are the paths of the disks that a thing lies on.
func disksUnder(s *disks.Survey, t *disks.Thing) []string {
	var out []string
	var walk func(keys []string)
	walk = func(keys []string) {
		for _, k := range keys {
			for _, d := range s.Disks {
				if path := "/dev/" + d.Name; d.Key == k && !slices.Contains(out, path) {
					out = append(out, path)
				}
			}
			for i := range s.Things {
				if s.Things[i].Key == k {
					walk(s.Things[i].On)
				}
			}
		}
	}
	walk(t.On)
	slices.Sort(out)
	return out
}

// oldSystemsLocked are the systems that the installer finds.
func (m *Machine) oldSystemsLocked() []*oldSystem {
	var out []*oldSystem
	s := m.survey
	if o := m.saved; o != nil {
		if t := thingNamed(s, o.root); t != nil && identity(t.Contents, disks.IDFS) == o.saved {
			out = append(out, o)
		}
	}
	names := map[string]string{}
	for _, t := range s.Things {
		names[t.Key] = t.Name
	}
	for _, x := range s.Systems {
		if names[x.Root] == "" {
			continue
		}
		o := &oldSystem{name: x.Name, host: x.HostName, root: names[x.Root]}
		for _, l := range x.Mounts {
			if l.Thing != "" {
				o.mounts = append(o.mounts, oldMount{l.At, names[l.Thing]})
			}
		}
		out = append(out, o)
	}
	return out
}

// planLocked is the installer's plan for what is on the disks now, in the
// shape in which install.sh writes it, without its hash; a refusal is a
// plan as well. Encrypted volumes that are closed and subvolumes are not
// played.
func (m *Machine) planLocked(a installerArgs, spec installSpec) (map[string]any, *oldSystem) {
	s := m.survey
	refuse := func(format string, args ...any) (map[string]any, *oldSystem) {
		return map[string]any{"version": 1, "refused": fmt.Sprintf(format, args...)}, nil
	}
	olds := m.oldSystemsLocked()
	var root *disks.Thing
	for i := range s.Things {
		t := &s.Things[i]
		if a.root != "" && (devicePath(t) == a.root || a.root == "UUID="+identity(t.Contents, disks.IDFS)) {
			root = t
		}
	}
	switch {
	case m.opts.Install == Refuse:
		return refuse("the old root is read-only (a write-protected disk, or blockdev --setro): nothing can be installed onto it")
	case a.root == "" && len(olds) == 0:
		return refuse("no old system is found (a file system with /etc/fstab and /etc/os-release); --root DEVICE names the root to replace")
	case a.root == "" && len(olds) > 1:
		return refuse("several old systems are found; --root DEVICE names the one to replace")
	case a.root == "":
		root = thingNamed(s, olds[0].root)
	case root == nil:
		return refuse("--root %s: no such device on this machine", a.root)
	}
	by, old, known := "detection", &oldSystem{root: root.Name}, false
	if a.root != "" {
		by = "option"
	}
	for _, o := range olds {
		if o.root == root.Name {
			old, known = o, true
			break
		}
	}

	volume := func(t *disks.Thing, more map[string]any) map[string]any {
		out := map[string]any{"device": devicePath(t), "filesystem": t.Holds, "uuid": identity(t.Contents, disks.IDFS)}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	format, keep, aside, entries := []any{}, []any{}, []any{}, []any{}
	entry := func(t *disks.Thing, at, action string) {
		entries = append(entries, map[string]any{"spec": "UUID=" + identity(t.Contents, disks.IDFS), "mountpoint": at, "type": t.Holds, "options": "defaults", "device": devicePath(t), "action": action})
	}
	made := func(t *disks.Thing, at string) {
		format = append(format, volume(t, map[string]any{"filesystem": "ext4", "mountpoint": at, "how": "mkfs", "subvolume": "", "was": t.Holds, "label": t.Label, "size_mb": t.Size >> 20}))
	}
	entry(root, "/", "root")
	if a.keepRoot {
		aside = append(aside, volume(root, map[string]any{"from": "/", "mountpoint": "/old-root-DATE", "how": "moved"}))
	} else {
		made(root, "/")
	}
	boot, esp, on := "", "", disksUnder(s, root)
	bootDisk := on
	asked := slices.Clone(a.format)
	for _, l := range old.mounts {
		t := thingNamed(s, l.name)
		if t == nil {
			continue // the installer drops what is not there
		}
		named := slices.Contains(asked, l.at)
		asked = slices.DeleteFunc(asked, func(at string) bool { return at == l.at })
		switch {
		case l.at == "/boot/efi" || l.at == "/efi":
			if named {
				return refuse("--format %s: the EFI system partition is never formatted (other systems' boot loaders may be on it)", l.at)
			}
			esp, bootDisk = devicePath(t), disksUnder(s, t)
			keep = append(keep, volume(t, map[string]any{"mountpoint": l.at, "note": "the EFI system partition: not formatted, the new boot loader is added"}))
			entry(t, l.at, "esp")
		case l.at == "/boot":
			boot = devicePath(t)
			made(t, l.at)
			entry(t, l.at, "boot")
		case named:
			made(t, l.at)
			entry(t, l.at, "format")
		case l.at == "/var" || l.at == "/var/lib" || l.at == "/var/cache":
			aside = append(aside, volume(t, map[string]any{"from": l.at, "mountpoint": l.at + ".old", "how": "mounted"}))
			entry(t, l.at, "aside")
		default:
			keep = append(keep, volume(t, map[string]any{"mountpoint": l.at, "note": ""}))
			entry(t, l.at, "keep")
		}
		if l.at == "/boot" || l.at == "/boot/efi" || l.at == "/efi" {
			on = append(on, disksUnder(s, t)...)
		}
	}
	if len(asked) > 0 {
		return refuse("--format %s: the old fstab has no such mountpoint", asked[0])
	}
	slices.Sort(on)
	on = slices.Compact(on)
	firmware, bios := or(s.Firmware, "uefi"), []string{}
	if firmware != "uefi" {
		bios = on
	} else if esp == "" {
		return refuse("this machine boots with UEFI and has no EFI system partition: it cannot be made bootable without repartitioning, which keep-data never does")
	}
	rooted := map[string]any{"device": devicePath(root), "subvolume": "", "filesystem": "ext4", "was": root.Holds, "uuid": identity(root.Contents, disks.IDFS), "size_mb": root.Size >> 20, "by": by}
	if !known {
		rooted["known"] = false
	}
	formats := a.format
	if formats == nil {
		formats = []string{}
	}
	plan := map[string]any{
		"version": 1, "os": spec.OS, "image": map[string]any{"version": "2026.11.01", "sha256": strings.Repeat("6f1ed002", 8)}, "firmware": firmware, "arch": or(s.Arch, "amd64"),
		"options": map[string]any{"root": a.root, "keep_root": a.keepRoot, "format": formats},
		"old":     map[string]any{"system": old.name, "hostname": old.host, "fstab_sha256": ""},
		"root":    rooted, "candidates": []any{},
		"boot":   map[string]any{"esp": esp, "boot": boot, "bios_disks": bios, "bios_optional": []any{}, "disk": bootDisk[0], "disks": on},
		"format": format, "keep": keep, "volatile": []any{}, "aside": aside, "unused": []any{}, "untouched": []any{}, "dropped": []any{}, "lost": []any{},
		"crypttab": []any{}, "packages": []any{}, "warnings": []any{}, "entries": entries,
	}
	if old.saved != "" {
		plan["resumed"] = true
	}
	return plan, old
}

// plan makes the installer's plan and gives it its hash: the same disks and
// the same arguments make the same one. Options.Plan may change it.
func (m *Machine) plan(a installerArgs, spec installSpec) (*keepPlan, error) {
	m.mu.Lock()
	made, old := m.planLocked(a, spec)
	change := m.opts.Plan
	m.mu.Unlock()
	data, err := json.Marshal(made)
	if err != nil {
		return nil, err
	}
	var plain map[string]any
	if err := json.Unmarshal(data, &plain); err != nil {
		return nil, err
	}
	if change != nil {
		change(plain)
	}
	if why, _ := plain["refused"].(string); why != "" {
		plain = map[string]any{"version": 1, "refused": why}
	} else {
		if data, err = json.Marshal(plain); err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		plain["hash"] = hex.EncodeToString(sum[:])
	}
	p := &keepPlan{old: old}
	if p.text, err = json.MarshalIndent(plain, "", "  "); err == nil {
		err = json.Unmarshal(p.text, p)
	}
	return p, err
}

// The installer's lines where it keeps the data.
const (
	lineLooking = "==> keep-data: looking for the old system (read-only: nothing is written)"
	lineRefused = "install.sh: keep-data: refused: "
)

var (
	linesKept       = []string{lineLooking, "==> writing begins", "==> keep-data: writing begins", "==> unpacking the OS image", "==> installing the boot loader", "==> done"}
	linesKeepFailed = []string{lineLooking, "==> writing begins", "==> keep-data: writing begins", "==> unpacking the OS image", "install.sh: the image does not unpack"}
)

// makePlan runs the installer with --plan: it writes the plan, or the
// refusal, to its file, and nothing to a disk.
func (m *Machine) makePlan(c *Command, a installerArgs, spec installSpec) result {
	p, err := m.plan(a, spec)
	if err != nil {
		fmt.Fprintln(c.Stderr, err)
		return result{status: 2}
	}
	m.mu.Lock()
	m.planFile = p.text
	m.mu.Unlock()
	if p.Refused != "" {
		writeLines(c, []string{lineLooking, lineRefused + p.Refused, linesRefused[2]})
		return result{status: 2}
	}
	writeLines(c, []string{lineLooking, "==> plan: " + p.Hash + " (sha256; --confirm takes it)", "==> plan file: " + a.plan, "==> the plan is made: stopping here, no disk was touched; --confirm with its hash installs it"})
	return result{}
}

// confirmed makes the plan again for a run with --confirm; why is the
// refusal of another one than was confirmed.
func (m *Machine) confirmed(a installerArgs, spec installSpec) (p *keepPlan, why string) {
	p, err := m.plan(a, spec)
	switch {
	case err != nil:
		return nil, "install.sh: " + err.Error()
	case p.Refused != "":
		return nil, lineRefused + p.Refused
	case p.Hash != a.confirm:
		return nil, fmt.Sprintf("%sthe plan (above, %s) is not the one that was confirmed (%s): the disks, the options or the image on the storage changed since; look at it again and confirm it", lineRefused, p.Hash, a.confirm)
	}
	return p, ""
}

// keepLocked is what the installer leaves on the disks where it keeps the
// data: new file systems on what its plan formats, the new system on the
// old one's root, and everything else as it was. One that failed (done
// false) leaves no system, and on the root what it saved of the old one.
func (m *Machine) keepLocked(spec installSpec, p *keepPlan, done bool) error {
	const mib = 1 << 20
	s := copied(m.survey)
	find := func(path string) *disks.Thing {
		for i := range s.Things {
			if devicePath(&s.Things[i]) == path {
				return &s.Things[i]
			}
		}
		return nil
	}
	root := find(p.Root.Device)
	if root == nil {
		return fmt.Errorf("the plan's root %s is not there", p.Root.Device)
	}
	for _, f := range p.Format {
		t := find(f.Device)
		if t == nil {
			return fmt.Errorf("the plan formats %s, which is not there", f.Device)
		}
		t.Holds, t.Label, t.Used, t.Folders, t.Role = f.Filesystem, "", 64*mib, nil, ""
		t.Contents = slices.DeleteFunc(t.Contents, func(i disks.Identity) bool { return i.Kind == disks.IDFS || i.Kind == disks.IDBtrfsDevice })
		t.Contents = append(t.Contents, disks.Identity{Kind: disks.IDFS, Value: newUUID()})
	}
	s.Systems = slices.DeleteFunc(s.Systems, func(x disks.System) bool { return x.Root == root.Key })
	for i := range s.Things {
		s.Things[i].At, s.Things[i].Role = nil, ""
	}
	if done {
		id, version, _ := strings.Cut(spec.OS, "-")
		s.Systems = append([]disks.System{{ID: or(id, "linux"), Version: version, HostName: spec.Hostname, Root: root.Key}}, s.Systems...)
		root.Used += 1800 * mib
		for _, e := range p.Entries {
			at := e.Mountpoint
			if e.Action == "aside" {
				at += ".old"
			}
			if t := find(e.Device); t != nil {
				t.At = append(t.At, at)
			}
		}
		m.saved = nil
	} else {
		old := *p.old
		old.saved = identity(root.Contents, disks.IDFS)
		m.saved = &old
	}
	return m.changeLocked(s)
}

// halt shuts the system down that runs the command, which ends well, as
// systemd's does: the system ends its connections and refuses others for
// Options.ShutdownTime, and is silent from then on.
func (m *Machine) halt(c *Command) result {
	m.mu.Lock()
	defer m.unlock()
	m.sideLocked("shutdown")
	for conn := range m.conns {
		if conn != c.conn {
			conn.Close()
			delete(m.conns, conn)
		}
	}
	m.forgetLocked()
	m.system, m.next = SystemStopping, ""
	m.stopping = time.Now()
	return result{last: true}
}

// readPlan prints the plan's file.
func (m *Machine) readPlan(c *Command) result {
	m.mu.Lock()
	text := m.planFile
	m.mu.Unlock()
	if text == nil {
		fmt.Fprintln(c.Stderr, "cat: /run/ump-install/plan.json: No such file or directory")
		return result{status: 1}
	}
	io.WriteString(c.Stdout, string(text))
	return result{}
}
