// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/profile"
)

// SetDisks says what is on the machine's disks, in the shape of a look at
// them: every system of the Machine answers package disks's script
// (pkg/install's Survey) from it, and the installer writes to it. A
// machine nobody set the disks of has DefaultSurvey's. A test changes the
// disks between two looks by setting them again:
//
//	s := m.Disks()
//	s.Things = append(s.Things, disks.Thing{Key: "new", On: []string{s.Disks[1].Key}, ...})
//	err := m.SetDisks(s)
//
// The keys bind things to disks, groups and systems; a look makes its own.
// Disks take the identities that it has (IDs), things their kind, name,
// place, size, contents, label and use; what has a place (At) is mounted
// there by the first system, whose name is made of its ID and Version.
// What a look finds out by itself may be left out: words, roles, notes,
// and whether something is mounted. There may be partitions, whole disks,
// arrays, volumes of LVM and opened containers; volumes and arrays that are
// not active (Thing.Inactive); file systems, swap, encrypted containers and
// unknown bytes in them. The description is refused where a look at it
// would say something else, and changes nothing then: snapshots, thin
// pools, caches, subvolumes of a btrfs, and things that need others
// elsewhere (Thing.Needs) are not played.
func (m *Machine) SetDisks(s *disks.Survey) error {
	seen, err := see(s, newUUID())
	if err == nil {
		err = missed(s, seen)
	}
	if err != nil {
		return fmt.Errorf("installtest: the description of the disks: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.survey = seen
	return nil
}

// Disks is what a look at the machine's disks in a rescue system says now:
// as they were set, and as an installation, a wipe or LoseDisk left them.
// The caller may change it.
func (m *Machine) Disks() *disks.Survey {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := copied(m.survey)
	s.Boot = m.boot
	return s
}

// LoseDisk takes a disk out of the machine, by the kernel's name (sda): what
// lies on it is gone. A volume that lies on others as well is not active any
// more, and an array runs on without it.
func (m *Machine) LoseDisk(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := slices.IndexFunc(m.survey.Disks, func(d disks.Disk) bool { return d.Name == name })
	if i < 0 {
		return fmt.Errorf("installtest: the machine has no disk %s", name)
	}
	s := copied(m.survey)
	clearDisks(s, map[string]bool{s.Disks[i].Key: true})
	s.Disks = slices.Delete(s.Disks, i, i+1)
	return m.changeLocked(s)
}

// changeLocked takes s as what is on the disks now.
func (m *Machine) changeLocked(s *disks.Survey) error {
	seen, err := see(s, newUUID())
	if err != nil {
		return fmt.Errorf("installtest: the disks: %w", err)
	}
	m.survey = seen
	return nil
}

// DefaultSurvey describes the disks of a Machine: DefaultDisks, Ubuntu
// 24.04 on the first, and nothing on the second.
func DefaultSurvey() *disks.Survey {
	d := DefaultDisks()
	s := &disks.Survey{
		Machine: disks.Machine{Vendor: "FUJITSU", Product: "D3643-H1", Serial: "YLXB001234", UUID: "e7f3a1c2-5b8d-4a91-8f1e-2d3c4b5a6978"},
		Disks: []disks.Disk{
			{Key: "d1", Name: "nvme0n1", Model: d[0].Model, Size: d[0].Size, Kind: disks.DiskNVMe, Table: "0c3b1d5e-6f70-4812-93a4-b5c6d7e8f901",
				IDs: []disks.Identity{{Kind: disks.IDEUI, Value: "0025388b01b2c3d4"}, {Kind: disks.IDSerialNVMe, Value: strings.ToLower(d[0].Serial)}}},
			{Key: "d2", Name: "sda", Model: d[1].Model, Size: d[1].Size, Kind: disks.DiskHDD,
				IDs: []disks.Identity{{Kind: disks.IDNAA, Value: "5000c500a1b2c3d4"}, {Kind: disks.IDSerialVPD, Value: strings.ToLower(d[1].Serial)}}},
		},
	}
	newSystem(s, &s.Disks[0], "old", disks.System{ID: "ubuntu", Version: "24.04", HostName: "web-01"})
	return s
}

// newSystem puts partitions on a disk that has a table and nothing else: one
// to start from, and one with the root of the system, or with nobody's files
// where it has no ID.
func newSystem(s *disks.Survey, d *disks.Disk, key string, system disks.System) {
	const mib = 1 << 20
	part := func(n int) string {
		if strings.HasPrefix(d.Name, "nvme") {
			return fmt.Sprintf("%sp%d", d.Name, n)
		}
		return fmt.Sprintf("%s%d", d.Name, n)
	}
	fat := strings.ToLower(newUUID())
	boot := disks.Thing{Key: key + "-boot", On: []string{d.Key}, Kind: disks.KindPartition, Name: part(1), Holds: "vfat", Label: "ESP", Start: mib, Size: 512 * mib, Used: -1, Role: disks.RoleBoot,
		Contents: []disks.Identity{{Kind: disks.IDFS, Value: fat[:4] + "-" + fat[4:8]}}, Place: []disks.Identity{{Kind: disks.IDPartition, Value: newUUID()}}}
	root := disks.Thing{Key: key + "-root", On: []string{d.Key}, Kind: disks.KindPartition, Name: part(2), Holds: "ext4", Start: 513 * mib, Size: d.Size/mib*mib - 514*mib, Used: 64 * mib,
		Contents: []disks.Identity{{Kind: disks.IDFS, Value: newUUID()}}, Place: []disks.Identity{{Kind: disks.IDPartition, Value: newUUID()}}}
	if system.ID != "" {
		boot.At, root.At, root.Used = []string{"/boot/efi"}, []string{"/"}, 1800*mib
		system.Root = root.Key
		s.Systems = append([]disks.System{system}, s.Systems...)
	}
	s.Things = append(s.Things, boot, root)
}

// clearDisks takes everything off the disks with these keys, their
// partition tables too.
func clearDisks(s *disks.Survey, gone map[string]bool) {
	for i := range s.Disks {
		if d := &s.Disks[i]; gone[d.Key] {
			d.Table, d.Samples, d.Word = "", "", ""
			d.IDs = slices.DeleteFunc(d.IDs, func(i disks.Identity) bool { return i.Kind == disks.IDTable })
		}
	}
	lost := func(k string) bool { return gone[k] }
	for changed := true; changed; {
		changed = false
		s.Things = slices.DeleteFunc(s.Things, func(t disks.Thing) bool {
			if !gone[t.Key] && !slices.ContainsFunc(t.On, func(k string) bool { return !gone[k] }) {
				gone[t.Key], changed = true, true
			}
			return gone[t.Key]
		})
	}
	for i := range s.Things {
		t := &s.Things[i]
		if !slices.ContainsFunc(t.On, lost) {
			continue
		}
		t.On = slices.DeleteFunc(t.On, lost)
		if t.Kind == disks.KindVolume {
			// the rest of a volume: LVM knows it, and does not start it
			t.Inactive, t.Holds, t.Label, t.At, t.Used, t.Folders = true, disks.HoldsBytes, "", nil, -1, nil
			t.Contents = slices.DeleteFunc(t.Contents, func(i disks.Identity) bool { return i.Kind != disks.IDVolume })
		}
	}
	s.Groups = slices.DeleteFunc(s.Groups, func(g disks.Group) bool {
		return !slices.ContainsFunc(g.Members, func(k string) bool { return !gone[k] })
	})
	for i := range s.Groups {
		g := &s.Groups[i]
		members := len(g.Members)
		if g.Members = slices.DeleteFunc(g.Members, lost); g.Kind != disks.GroupLVM {
			g.Missing += members - len(g.Members)
		} else if members > len(g.Members) {
			g.Missing++
		}
	}
	s.Systems = slices.DeleteFunc(s.Systems, func(x disks.System) bool { return gone[x.Root] })
	if len(s.Systems) == 0 {
		for i := range s.Things {
			s.Things[i].At, s.Things[i].Folders = nil, nil
		}
	}
}

// copied is a copy of a description that shares nothing with it.
func copied(s *disks.Survey) *disks.Survey {
	data, err := json.Marshal(s)
	var out disks.Survey
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		panic("installtest: copying a description of disks: " + err.Error())
	}
	return &out
}

// newUUID makes a random UUID.
func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// lookLine is the first line of the script of a look.
var lookLine = regexp.MustCompile(`^m=([0-9a-f]{32}); mode=(running|rescue|disks); folders=([01]); limit=[0-9]+\n$`)

// lookAt answers the script of a look at the disks. Told that it runs in a
// rescue system, the script refuses a system whose root is on a disk.
func (m *Machine) lookAt(c *Command) result {
	in := bufio.NewReader(c.Stdin)
	first, _ := in.ReadString('\n')
	io.Copy(io.Discard, in)
	args := lookLine.FindStringSubmatch(first)
	if args == nil {
		fmt.Fprintln(c.Stderr, "sh: 1: Syntax error")
		return result{status: 2}
	}
	onDisk := c.System != SystemRescue && c.System != SystemImage
	if onDisk && args[2] == disks.FromRescue {
		fmt.Fprintf(c.Stdout, "%s about\nrefused not-in-memory\n%s end ok\n", args[1], args[1])
		return result{}
	}
	m.mu.Lock()
	s, boot := m.survey, m.boot
	m.mu.Unlock()
	if !onDisk && args[2] == disks.FromRunning {
		// nothing of the disks is mounted in a rescue system
		s = copied(s)
		for i := range s.Things {
			s.Things[i].At = nil
		}
		s.Systems = nil
	}
	out, err := render(s, args[1], args[2], boot, args[3] == "1", !onDisk && args[2] != disks.FromRescue)
	if err != nil {
		fmt.Fprintln(c.Stderr, err)
		return result{status: 1}
	}
	io.WriteString(c.Stdout, out)
	return result{}
}

// refusedLocked is why the installer refuses the disks of the
// specification, as install.sh words it; empty when it does not. checked is
// its argument --checked.
func (m *Machine) refusedLocked(spec installSpec, checked bool) string {
	const other = "install.sh: the machine is not the one that was checked: "
	if _, why := spec.talosPart(checked); why != "" {
		return why
	}
	switch {
	case !checked && (spec.Expect != nil || spec.Erase != nil || spec.TableGUIDs != nil):
		return "install.sh: expect, erase and table_guids of the specification belong to --checked"
	case !checked:
		return ""
	case spec.Expect == nil:
		return "install.sh: --checked: the specification has no expect: it says what the disks are"
	case len(spec.Disks) == 0:
		return "install.sh: --checked: the specification names no disks"
	case spec.Expect.BootID != m.boot:
		return other + "it has started again since"
	}
	for _, path := range slices.Concat(spec.Disks, spec.Erase) {
		if !slices.ContainsFunc(spec.Expect.Disks, func(e profile.ExpectedDisk) bool { return e.Path == path }) {
			return "install.sh: --checked: expect.disks names other disks than disks and erase do"
		}
	}
	for _, e := range spec.Expect.Disks {
		i := slices.IndexFunc(m.survey.Disks, func(d disks.Disk) bool { return "/dev/"+d.Name == e.Path })
		if i < 0 {
			return other + e.Path + " is not there now"
		}
		d := m.survey.Disks[i]
		if d.Size != e.Size {
			return fmt.Sprintf("%s%s has %d bytes now, not %d", other, e.Path, d.Size, e.Size)
		}
		for _, x := range []struct {
			what, value, name string
			kinds             []string
		}{
			{"serial number", e.Serial, e.Serial, []string{disks.IDSerialNVMe, disks.IDSerialVPD, disks.IDSerialUdev}},
			{"WWID", e.WWID[strings.IndexByte(e.WWID, '.')+1:], e.WWID, []string{disks.IDNAA, disks.IDEUI, disks.IDNGUID, disks.IDUUID}},
		} {
			now, same := "no "+x.what, x.value == ""
			for _, i := range d.IDs {
				if slices.Contains(x.kinds, i.Kind) {
					now, same = "the "+x.what+" "+i.Value, same || strings.EqualFold(i.Value, x.value)
				}
			}
			if !same {
				return fmt.Sprintf("%s%s has %s now, not %s", other, e.Path, now, x.name)
			}
		}
	}
	return ""
}

// writeLocked is what the installer leaves on the disks: new partition
// tables on those of the specification (every disk, when it names none),
// with the new system on the first; nothing on those that are erased only.
// One that failed (done false) leaves the tables, and no system. Of Talos a
// look sees partitions that are nobody's.
func (m *Machine) writeLocked(spec installSpec, done bool) error {
	s := copied(m.survey)
	gone, system := map[string]bool{}, []string{}
	for _, d := range s.Disks {
		path := "/dev/" + d.Name
		every := len(spec.Disks) == 0 && !d.ReadOnly && d.Kind != disks.DiskUSB
		if every || slices.Contains(spec.Disks, path) {
			gone[d.Key], system = true, append(system, d.Key)
		} else if slices.Contains(spec.Erase, path) {
			gone[d.Key] = true
		}
	}
	clearDisks(s, gone)
	id, version, _ := strings.Cut(spec.OS, "-")
	for n, key := range system {
		d := &s.Disks[slices.IndexFunc(s.Disks, func(d disks.Disk) bool { return d.Key == key })]
		d.Table = or(strings.ToLower(spec.TableGUIDs["/dev/"+d.Name]), newUUID())
		var what disks.System
		if done && n == 0 && !spec.isTalos() {
			what = disks.System{ID: or(id, "linux"), Version: version, HostName: spec.Hostname}
		}
		newSystem(s, d, fmt.Sprintf("new-%d", n+1), what)
	}
	return m.changeLocked(s)
}

// wipedLocked takes everything off the disks that the wipe cleaned: all but
// those it failed on.
func (m *Machine) wipedLocked(failed []string) error {
	s := copied(m.survey)
	gone := map[string]bool{}
	for _, d := range s.Disks {
		if !slices.Contains(failed, "/dev/"+d.Name) {
			gone[d.Key] = true
		}
	}
	clearDisks(s, gone)
	return m.changeLocked(s)
}
