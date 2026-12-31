// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These are the looks at a mirror of Talos on vda and vdb, recorded in UMP's
// rescue system: whole; with a disk out of the server (half); with both, after
// each had run alone (alone); as an installation left it that was killed
// before it wrote the image (killed); and as one left an old mirror that was
// killed while it took that away (old-half-gone).

// changedLook is a recorded look with parts of its text replaced, old and new
// in turn; each old one has to be there.
func changedLook(t *testing.T, name string, pairs ...string) *Survey {
	t.Helper()
	out, err := os.ReadFile(filepath.Join("testdata", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(text, pairs[i]) {
			t.Fatalf("%s has no %q", name, pairs[i])
		}
		text = strings.ReplaceAll(text, pairs[i], pairs[i+1])
	}
	s, err := Parse(testMarker, []byte(text))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return s
}

// TestDecideMirror: with Needs.Mirror two disks of one size are taken for
// Talos and said to become a mirror; everything else about them is as
// before.
func TestDecideMirror(t *testing.T) {
	s := server(t, FromRunning, disksOf)
	mirror := Needs{OS: "talos-1.15", Family: "talos", Mirror: true}
	for uses, want := range map[string]string{
		"sda=system sdb=system":                "",
		"sda=system sdb=system nvme0n1=erase":  "",
		"nvme0n1=system":                       "",
		"nvme0n1=system sda=erase":             "",
		"nvme0n1=system sda=system":            "disks[1].use: S4GENA0M100001 has 512110190592 bytes and V1G0AAAA has 4000787030016: a mirror takes two disks of one size (they may differ by 64 MiB)",
		"nvme0n1=system sda=system sdb=system": "disks[2].use: Talos takes one disk, or two as a mirror: S4GENA0M100001, V1G0AAAA and V1G0BBBB are all chosen for it",
		"nvme0n1=erase":                        "disks: choose at least one disk for the new system",
		"":                                     "", // everything is erased, and Talos goes on the first
	} {
		d, p := s.DecideFor(wish(t, s, uses), mirror)
		if got := problems(p); got != want || (d == nil) != (want != "") {
			t.Errorf("%q: the problems are %q, not %q", uses, got, want)
		}
		if want != "" && strings.HasPrefix(want, "disks[") && (len(p.Problems) != 1 || p.Problems[0].Key == "") {
			t.Errorf("%q: the problem names no disk: %+v", uses, p.Problems)
		}
		for _, x := range p.Disks {
			name := ""
			for _, d := range s.Disks {
				if d.Key == x.Key {
					name = d.Name
				}
			}
			other := map[string]string{"sda": "sdb", "sdb": "sda"}[name]
			two := strings.HasPrefix(uses, "sda=system sdb=system") && other != ""
			if two != strings.HasPrefix(x.Text, "erased for the new system, a mirror with "+other+": ") || !two && uses != "nvme0n1=system sda=system" && strings.Contains(x.Text, "mirror with") {
				t.Errorf("%q: of %s is said %q", uses, name, x.Text)
			}
		}
	}

	// the decision is the one that every other system gets, and says nothing
	// of a mirror
	w := wish(t, s, "sda=system sdb=system")
	d, _ := s.DecideFor(w, mirror)
	other, plan := s.DecideFor(w, Needs{OS: "debian-13", Family: "image", Mirror: true})
	if d == nil || other == nil || d.Hash() != other.Hash() {
		t.Error("the decision depends on the mirror")
	}
	for _, x := range plan.Disks {
		if strings.Contains(x.Text, "mirror") {
			t.Errorf("Debian on two disks: %q", x.Text)
		}
	}

	// everything is erased, and there are two disks of one size: Talos goes on
	// the first, and nobody makes a mirror
	two := look(t, FromRescue, "[devices]\ndev sda size=1000000000 vpd=V1G0AAAA\ndev sdb size=1000000000 vpd=V1G0BBBB\n[signatures]\nsig sda status=2\nsig sdb status=2\n")
	if d, plan := two.DecideFor(wish(t, two, ""), mirror); d == nil || len(plan.Disks) != 2 {
		t.Errorf("both disks erased: %+v", plan)
	} else {
		for _, x := range plan.Disks {
			if !strings.HasPrefix(x.Text, "erased for the new system: ") {
				t.Errorf("both disks erased: %q", x.Text)
			}
		}
	}

	// the sizes may differ a little, both have room for Talos, and both need a
	// name of their own
	const text = "[devices]\ndev sda size=%d vpd=V1G0AAAA\ndev sdb size=%d %s\n[signatures]\nsig sda status=2\nsig sdb status=2\n"
	const sectors, room = 1000000000, MirrorRoom / 512
	for _, c := range []struct {
		name, text, want string
	}{
		{"as far apart as they may be", fmt.Sprintf(text, sectors+room, sectors, "vpd=V1G0BBBB"), ""},
		{"the second one larger", fmt.Sprintf(text, sectors, sectors+room, "vpd=V1G0BBBB"), ""},
		{"a sector more", fmt.Sprintf(text, sectors, sectors+room+1, "vpd=V1G0BBBB"),
			"disks[1].use: V1G0AAAA has 512000000000 bytes and V1G0BBBB has 512067109376: a mirror takes two disks of one size (they may differ by 64 MiB)"},
		{"volumes of the provider, that nobody offered", fmt.Sprintf(text, sectors, sectors, "vpd=V1G0BBBB vendor=HC model=Volume"), ""},
		{"a USB disk", fmt.Sprintf(text, sectors, sectors, "vpd=V1G0BBBB usb=1"), "disks[1].use: V1G0BBBB is a USB disk: ump does not write to it"},
		{"just large enough", fmt.Sprintf(text, 19531250, 19531250, "vpd=V1G0BBBB"), ""},
		{"the second one too small", fmt.Sprintf(text, 19531250, 19531249, "vpd=V1G0BBBB"), "disks[1].use: V1G0BBBB has 9 GB, and Talos needs 10"},
		{"both too small", fmt.Sprintf(text, 15625000, 15625000, "vpd=V1G0BBBB"),
			"disks[1].use: V1G0AAAA has 8 GB, and Talos needs 10\ndisks[1].use: V1G0BBBB has 8 GB, and Talos needs 10"},
		{"a WWID and no serial number", fmt.Sprintf(text, sectors, sectors, "wwid=naa.5000cca0000000b2"), ""},
		{"the second one without a serial number", fmt.Sprintf(text, sectors, sectors, ""),
			"disks[1].use: the disk of 512 GB (sdb) has no serial number, and a mirror needs one to know its disks again"},
		{"the first one without a serial number", strings.Replace(fmt.Sprintf(text, sectors, sectors, "vpd=V1G0BBBB"), "vpd=V1G0AAAA", "", 1),
			"disks[1].use: the disk of 512 GB (sda) has no serial number, and a mirror needs one to know its disks again"},
	} {
		s := look(t, FromRescue, c.text)
		d, p := s.DecideFor(wish(t, s, "sda=system sdb=system"), mirror)
		if got := problems(p); got != c.want || (d == nil) != (c.want != "") {
			t.Errorf("%s: the problems are %q, not %q", c.name, got, c.want)
		}
	}
}

// TestMirrorPairs: which disks can be a mirror. What they hold does not
// count.
func TestMirrorPairs(t *testing.T) {
	names := func(s *Survey) string {
		var out []string
		for _, p := range s.MirrorPairs() {
			pair := ""
			for _, key := range p {
				for _, d := range s.Disks {
					if d.Key == key {
						pair += "+" + d.Name
					}
				}
			}
			out = append(out, strings.TrimPrefix(pair, "+"))
		}
		return strings.Join(out, " ")
	}
	const large = " size=1000000000 "
	for _, c := range []struct{ name, devices, want string }{
		{"none", "", ""},
		{"one disk", "dev sda" + large + "vpd=A", ""},
		{"two", "dev sda" + large + "vpd=A\ndev sdb" + large + "vpd=B", "sda+sdb"},
		{"two of three, by their size", "dev nvme0n1 size=2000000000 nvme=C\ndev sda" + large + "vpd=A\ndev sdb size=1000131072 vpd=B", "sda+sdb"},
		{"too far apart", "dev sda" + large + "vpd=A\ndev sdb size=1000131073 vpd=B", ""},
		{"every two of three", "dev sda" + large + "vpd=A\ndev sdb" + large + "vpd=B\ndev sdc" + large + "vpd=C", "sda+sdb sda+sdc sdb+sdc"},
		{"without a serial number", "dev sda" + large + "vpd=A\ndev sdb" + large, ""},
		{"with a WWID alone", "dev sda" + large + "vpd=A\ndev sdb" + large + "wwid=naa.5000cca0000000b2", "sda+sdb"},
		{"too small", "dev sda size=19531248 vpd=A\ndev sdb size=19531250 vpd=B\ndev sdc size=19531250 vpd=C", "sdb+sdc"},
		{"a USB disk", "dev sda" + large + "vpd=A\ndev sdb" + large + "vpd=B usb=1", ""},
		{"a read-only disk", "dev sda" + large + "vpd=A\ndev sdb" + large + "vpd=B ro=1", ""},
		{"a volume of the provider", "dev sda" + large + "vpd=A\ndev sdb" + large + "vpd=B vendor=HC model=Volume", ""},
		{"one disk seen twice", "dev sda" + large + "wwid=naa.5000cca0000000b2\ndev sdb" + large + "wwid=naa.5000cca0000000b2\ndev sdc" + large + "vpd=C", ""},
	} {
		if got := names(look(t, FromRescue, "[devices]\n"+c.devices)); got != c.want {
			t.Errorf("%s: %q, not %q", c.name, got, c.want)
		}
	}
	if got := names(server(t, FromRunning, disksOf)); got != "sda+sdb" {
		t.Errorf("disks with data: %q", got)
	}
	if got := names(recorded(t, "talos-mirror-whole")); got != "vda+vdb" {
		t.Errorf("a mirror: %q", got)
	}
}

// TestMirrorNotes: what is said of an array whose disks are not in step, and
// of one that a disk is missing of.
func TestMirrorNotes(t *testing.T) {
	const (
		apart = `the disks of the array "boot", vda and vdb, are not in step: one ran alone, or was away, or is still being copied. Each may hold what the other has not, ` +
			`and the first write copies one over the other: mount nothing of it before you have saved what you need (docs/talos.md)`
		missing = `the array "boot" misses 1 disk`
	)
	overParts := []string{"slaves=vda,vdb", "slaves=vda9,vdb9", "dev\tvdb\t", "dev\tvda9\tdev=253:9\tsize=25100000\tparent=vda\tpart=9\tstart=2048\ndev\tvdb9\tdev=253:25\tsize=25100000\tparent=vdb\tpart=9\tstart=2048\ndev\tvdb\t",
		"sig\tvda\t", "sig\tvda\tstatus=0\ttable=gpt\tscheme=gpt\nsig\tvda9\t", "sig\tvdb\t", "sig\tvdb\tstatus=0\ttable=gpt\tscheme=gpt\nsig\tvdb9\t", "member\tvda\t", "member\tvda9\t", "member\tvdb\t", "member\tvdb9\t"}
	running := []string{"mode\trescue", "mode\trunning"}
	used := func(mounts string) []string { return append(slices.Clone(running), " mounts\n", " mounts\n"+mounts) }
	for _, c := range []struct {
		name           string
		s              *Survey
		apart, missing string
		lacks          int // Group.Missing
	}{
		{"whole", recorded(t, "talos-mirror-whole"), "", "", 0},
		{"a disk is out of the server", recorded(t, "talos-mirror-half"), "", missing, 1},
		{"both ran alone", recorded(t, "talos-mirror-alone"), apart, "", 1},
		{"it runs with one of the two", changedLook(t, "talos-mirror-alone", "slaves=vda,vdb", "slaves=vda"), apart, "", 1},
		{"only the members say of how many it is", changedLook(t, "talos-mirror-alone", "array\tmd127\tlevel=raid1\tdevices=2\t", "array\tmd127\tlevel=raid1\t"), apart, "", 1},
		{"nobody says of how many it is", changedLook(t, "talos-mirror-alone", "\tdevices=2", ""), "", missing, 1},
		{"one of three is missing", changedLook(t, "talos-mirror-alone", "devices=2", "devices=3"), "", missing, 1},
		{"another level", changedLook(t, "talos-mirror-alone", "raid1", "raid10"), "", missing, 1},
		{"over partitions", changedLook(t, "talos-mirror-alone", overParts...), "", missing, 1},
		// what is mounted in the system that runs was written to long ago
		{"the system that runs is on it", changedLook(t, "talos-mirror-alone", append(used("mount\t259:2\txfs\t/\t/\t/dev/md127p3\t-\n"), "space\tmd127p3\t112272\n", "space\tmd127p3\t112272\nsystem\tmd127p3\tid=debian\tversion_id=13\n")...), "", missing, 1},
		{"it is mounted whole in the system that runs", changedLook(t, "talos-mirror-alone", append(used("mount\t9:127\text4\t/\t/srv\t/dev/md127\t-\n"), "tableid=5c677364-879c-4688-a7a8-523074025c3c\ttable=gpt", "uuid=5c677364-879c-4688-a7a8-523074025c3c\ttype=ext4")...), "", missing, 1},
		{"the system that runs is on another disk", changedLook(t, "talos-mirror-alone", append(used("mount\t253:32\text4\t/\t/\t/dev/vdc\t-\n"), "dev\tvdb\t", "dev\tvdc\tdev=253:32\tsize=25165824\tserial=D3\ndev\tvdb\t", "sig\tvdb\t", "sig\tvdc\tstatus=0\tuuid=c3\ttype=ext4\nsig\tvdb\t")...), apart, "", 1},
		{"somebody mounted it in the rescue system", changedLook(t, "talos-mirror-alone", " mounts\n", " mounts\nmount\t259:2\txfs\t/\t/mnt\t/dev/md127p3\t-\n"), apart, "", 1},
	} {
		if a, m := noted(c.s, NoteApart), noted(c.s, NoteMissing); a != c.apart || m != c.missing {
			t.Errorf("%s: apart %q, missing %q", c.name, a, m)
		}
		if len(c.s.Groups) != 1 || c.s.Groups[0].Missing != c.lacks || c.s.Groups[0].Name != "boot" {
			t.Errorf("%s: %+v", c.name, c.s.Groups)
		}
	}

	// names that are long do not take the sentence's end away
	long := strings.Repeat("x", 60)
	if got := noted(changedLook(t, "talos-mirror-alone", "talos:boot", "talos:"+long), NoteApart); !strings.HasSuffix(got, "(docs/talos.md)") || strings.Contains(got, long) {
		t.Errorf("a long name: %q", got)
	}

	// a system on such an array cannot be replaced with its data kept
	for name, refused := range map[string]bool{"talos-mirror-whole": false, "talos-mirror-alone": true} {
		s := changedLook(t, name, "firmware\tbios", "firmware\tuefi", "space\tmd127p3\t112272\n", "space\tmd127p3\t112272\nsystem\tmd127p3\tid=debian\tversion_id=13\tname=Debian\thost=web-01\n")
		_, p := s.DecideFor(Wish{Way: WayKeep}, Needs{OS: "debian-13", Family: "image"})
		if got := problems(p); strings.Contains(got, `disks of "boot" is missing`) != refused {
			t.Errorf("%s, the way keep: %q", name, got)
		}
	}
}

// TestMirrorKilled: an attempt at a mirror that was killed left disks with
// no table of their own, but parts of an array with the GUID that the attempt
// gave. The next one with the same decision takes them for its own at every
// step, whatever lies in the array, and nobody else's array with them.
func TestMirrorKilled(t *testing.T) {
	const (
		guid   = "0f0e0d0c-1b2a-4394-8877-665544332211"
		second = "0f0e0d0c-1b2a-4394-8877-665544332212" // which the installer gives nothing
		old    = "5e239472-c33a-c7a7-a538-d01fdf3ce1b4" // of the mirror that was there, and is in talos-mirror-whole
	)
	colons := func(guid string) string {
		s := strings.ReplaceAll(guid, "-", "")
		return s[:8] + ":" + s[8:16] + ":" + s[16:24] + ":" + s[24:]
	}
	// the mirror as the installer makes it, from the recorded one of another
	made := []string{old, guid, colons(old), colons(guid), "5c677364-879c-4688-a7a8-523074025c3c", guid,
		"374bebd2-6e0a-4298-bed4-5e4486f735ba", "11111111-6e0a-4298-bed4-5e4486f735ba", "7c3994a7-d567-4ea2-8c39-3f75f8e01ddb", "11111111-d567-4ea2-8c39-3f75f8e01ddb",
		"62e1063c-43da-425e-a06b-6a088a627cbe", "11111111-43da-425e-a06b-6a088a627cbe", "4d260d9b-36ca-46f4-9750-2029b33f1686", "11111111-36ca-46f4-9750-2029b33f1686"}
	const member = "\tdevices=2\tname=talos:boot\tuuid=0f0e0d0c:1b2a4394:88776655:44332211\n"
	of := func(more ...string) []string { return append(append([]string{}, made...), more...) }
	noHalf := []string{"mdmissing=0", "mdmissing=1", "slaves=vda,vdb", "slaves=vda", "member\tvdb\tlevel=raid1" + member, "",
		"sig\tvdb\tstatus=0\tuuid=" + guid + "\tsub=bc431f76-6fb4-9599-748d-e9aed242c214\tlabel=talos:boot\ttype=linux_raid_member\n"}
	states := map[string]*Survey{
		"after the array was made": recorded(t, "talos-mirror-killed"),
		"one half was made": changedLook(t, "talos-mirror-killed", "mdmissing=0", "mdmissing=1", "slaves=vda,vdb", "slaves=vda", "member\tvdb\tlevel=raid1"+member, "",
			"sig\tvdb\tstatus=0\tuuid="+guid+"\tsub=b84ed5f4-b968-357e-9369-34962c148bdc\tlabel=talos:boot\ttype=linux_raid_member\n", "sig\tvdb\tstatus=2\n"),
		"everything is written": changedLook(t, "talos-mirror-whole", made...),
		"the second disk has no part in the array, and no table yet": changedLook(t, "talos-mirror-whole", of(append(noHalf, "sig\tvdb\tstatus=2\n")...)...),
		"the second disk has its table, and no part in the array": changedLook(t, "talos-mirror-whole", of(append(noHalf, "sig\tvdb\tstatus=0\ttableid="+guid+"\ttable=gpt\n"+
			"sig\tvdb1\tstatus=0\tlabel=EFI\tuuid=1234-ABCD\ttype=vfat\tscheme=gpt\tpart=11111111-6e0a-4298-bed4-5e4486f735ba\n",
			"dev\tvdb\t", "dev\tvdb1\tdev=253:17\tsize=4302848\tparent=vdb\tpart=1\tstart=2048\ndev\tvdb\t")...)...),
	}

	// decided when an old mirror lay on both disks, and when nothing did
	blank := changedLook(t, "talos-mirror-killed", "dev\tmd127\tdev=9:127\tsize=25034752\twrites=0\tslaves=vda,vdb\tvirtual=1\tmd=raid1\tmdmeta=1.0\tmdmissing=0\trotational=1\n", "", "sig\tmd127\tstatus=2\n", "",
		"sig\tvda\tstatus=0\tuuid="+guid+"\tsub=ca6ff111-86c8-0a98-75f8-fe09cf775060\tlabel=talos:boot\ttype=linux_raid_member\n", "sig\tvda\tstatus=2\n",
		"sig\tvdb\tstatus=0\tuuid="+guid+"\tsub=b84ed5f4-b968-357e-9369-34962c148bdc\tlabel=talos:boot\ttype=linux_raid_member\n", "sig\tvdb\tstatus=2\n",
		"array\tmd127\tlevel=raid1\tdevices=2\tuuid="+colons(guid)+"\tname=talos:boot\n", "", "member\tvda\tlevel=raid1"+member, "", "member\tvdb\tlevel=raid1"+member, "", "sample\tmd127\t", "sample\tvda\t")
	for from, before := range map[string]*Survey{"an old mirror": recorded(t, "talos-mirror-whole"), "blank disks": blank} {
		d := decided(t, before, "vda=system vdb=system")
		half := &Written{Disks: d.Write, Tables: []string{strings.ToUpper(guid), second}}
		if got := differences(d.Check(before, half)); got != "" {
			t.Errorf("%s, nothing was written: %s", from, got)
		}
		for state, now := range states {
			if got := differences(d.Check(now, half)); got != "" {
				t.Errorf("%s, %s: %s", from, state, got)
			}
			if to, ds := d.Targets(now, half); len(ds) > 0 || len(to.System) != 2 {
				t.Errorf("%s, %s: the disks are %+v, %s", from, state, to, differences(ds))
			}
			// nobody says that it was tried, or the array is somebody else's
			for who, half := range map[string]*Written{"nobody": nil, "another attempt": {Disks: d.Write, Tables: []string{second}}, "an attempt without tables": {Disks: d.Write}} {
				if got := differences(d.Check(now, half)); !strings.Contains(got, "new") {
					t.Errorf("%s, %s, of %s: %q", from, state, who, got)
				}
			}
		}
		// one that began to write to other disks
		if got := differences(d.Check(states["everything is written"], &Written{Disks: d.Write[:1], Tables: half.Tables})); got == "" {
			t.Errorf("%s: a disk that no attempt wrote to is taken for its own", from)
		}
	}

	// A running system is nobody's leftover: it may be the new one, and have
	// data of its own by now.
	d := decided(t, blank, "vda=system vdb=system")
	runs := changedLook(t, "talos-mirror-whole", of("mode\trescue", "mode\trunning", " mounts\n", " mounts\nmount\t259:2\txfs\t/\t/\t/dev/md127p3\t-\n", "space\tmd127p3\t112272\n", "space\tmd127p3\t112272\nsystem\tmd127p3\tid=debian\tversion_id=13\n")...)
	if got := differences(d.Check(runs, &Written{Disks: d.Write, Tables: []string{guid}})); got == "" {
		t.Error("the disks of the system that runs are taken for an attempt's")
	}
}

// TestMirrorForeign: the superblock lies at a disk's end, and stays when a
// person writes something else on the disk after an attempt was killed. That
// is not the attempt's, on the disk and in the array.
func TestMirrorForeign(t *testing.T) {
	const (
		guid  = "0f0e0d0c-1b2a-4394-8877-665544332211"
		other = "aaaaaaaa-1b2a-4394-8877-665544332211"
		md    = "dev\tmd127\tdev=9:127\tsize=25034752\twrites=0\tslaves=vda,vdb\tvirtual=1\tmd=raid1\tmdmeta=1.0\tmdmissing=0\trotational=1\n"
		runs  = "array\tmd127\tlevel=raid1\tdevices=2\tuuid=0f0e0d0c:1b2a4394:88776655:44332211\tname=talos:boot\n"
		sdb   = "sig\tvdb\tstatus=0\tuuid=" + guid + "\tsub=b84ed5f4-b968-357e-9369-34962c148bdc\tlabel=talos:boot\ttype=linux_raid_member\n"
		half  = "member\tvdb\tlevel=raid1\tdevices=2\tname=talos:boot\tuuid=0f0e0d0c:1b2a4394:88776655:44332211\n"
	)
	// a partition of a disk or of the array, with what blkid says of it
	part := func(on, name, sig string) []string {
		dev := "dev\t" + name + "\tdev=259:7\tsize=20480000\tparent=" + on + "\tpart=1\tstart=2048\n"
		return []string{"dev\tvda\t", dev + "dev\tvda\t", "sig\tvda\t", "sig\t" + name + "\tstatus=0\t" + sig + "\nsig\tvda\t"}
	}
	and := func(all ...[]string) []string { return slices.Concat(all...) }
	const (
		mbr   = "label=mine\tuuid=11111111-2222-4333-8444-555555555555\ttype=ext4\tscheme=dos"
		gpt   = "label=mine\tuuid=11111111-2222-4333-8444-555555555555\ttype=ext4\tscheme=gpt\tpart=22222222-2222-4333-8444-555555555555"
		boot  = "label=EFI\tuuid=1234-ABCD\ttype=vfat\tscheme=gpt\tpart=374bebd2-6e0a-4298-bed4-5e4486f735ba"
		stale = "sig\tmd127\tstatus=2\n"
	)
	content := func(sig string) []string { return []string{stale, "sig\tmd127\tstatus=0\t" + sig + "\n"} }
	stopped := []string{md, "", stale, "", runs, "", "sample\tmd127\t", "sample\tvdz\t"}

	// decided when nothing with a name was there, and when the array was there
	// already and is listed
	blank := decided(t, look(t, FromRescue, "[devices]\ndev vda size=25165824 serial=D1\ndev vdb size=25165824 serial=D2\n[signatures]\nsig vda status=2\nsig vdb status=2\n"), "vda=system vdb=system")
	listed := decided(t, recorded(t, "talos-mirror-killed"), "vda=system vdb=system")
	const mine, inIt = `new-thing: "mine" on D1 (ext4, 10 GB) is new. It would be lost`, `new-thing: "mine" (ext4, 10 GB) is new. It would be lost`
	for _, c := range []struct {
		name         string
		changes      []string
		blank, there string // what is said with the one decision, and with the other
	}{
		// a person's
		{"a partition of an MBR table", part("vda", "vda1", mbr), mine, mine},
		{"a partition of a GPT, as an image has that was written on the disk", part("vda", "vda1", gpt), mine, mine},
		{"the array does not run", and(part("vda", "vda1", mbr), stopped), mine, mine},
		{"the array is read from the disk with the image", and(content("tableid="+other+"\ttable=gpt"), part("md127", "md127p1", gpt)), inIt, inIt},
		{"an MBR table is read through the array", and(content("tableid=1234abcd\ttable=dos"), part("md127", "md127p1", mbr)), inIt, inIt},
		{"a file system on the array", content("label=mine\tuuid=11111111-2222-4333-8444-555555555555\ttype=ext4"), "new-thing: md127 (13 GB) is new. It would be lost",
			`other-contents: md127 holds something else than when this was decided: ext4 "mine"; it was bytes nobody can name`},
		{"a foreign one beside its own", and(content("tableid="+guid+"\ttable=gpt"), part("md127", "md127p1", boot), part("vda", "vda1", gpt)), mine, mine},
		{"a copy of it lies in an array of other disks", and(part("vda", "vda1", gpt), []string{"dev\tvdb\t", "dev\tvdc\tdev=253:32\tsize=25165824\tserial=D3\n" +
			"dev\tmd126\tdev=9:126\tsize=25034752\tslaves=vdc\tvirtual=1\tmd=raid1\tmdmeta=1.0\ndev\tmd126p1\tdev=259:8\tsize=20480000\tparent=md126\tpart=1\tstart=2048\ndev\tvdb\t",
			"sig\tvdb\t", "sig\tvdc\tstatus=0\tuuid=" + other + "\ttype=linux_raid_member\nsig\tmd126\tstatus=0\ttableid=" + other + "\ttable=gpt\nsig\tmd126p1\tstatus=0\t" + gpt + "\nsig\tvdb\t"}), mine, mine},
		// the attempt's
		{"nothing more", nil, "", ""},
		{"its own table in the array", and(content("tableid="+guid+"\ttable=gpt"), part("md127", "md127p1", boot)), "", ""},
		{"the kernel shows a partition of the array on the disk as well", and(content("tableid="+guid+"\ttable=gpt"), part("md127", "md127p1", boot), part("vda", "vda1", boot)), "", ""},
		{"both have their table, and the array does not run", and(stopped, part("vda", "vda1", boot), part("vdb", "vdb1", boot),
			[]string{sdb, "sig\tvdb\tstatus=0\ttableid=" + guid + "\ttable=gpt\n", half, ""}), "", ""},
		// nothing says whose they are: a person is asked again
		{"the first disk has its table, and the array does not run", and(stopped, part("vda", "vda1", boot)), `new-thing: "EFI" on D1`, `new-thing: "EFI" on D1`},
	} {
		now := changedLook(t, "talos-mirror-killed", c.changes...)
		for d, want := range map[*Decision]string{blank: c.blank, listed: c.there} {
			half := &Written{Disks: d.Write, Tables: []string{guid, "0f0e0d0c-1b2a-4394-8877-665544332212"}}
			got := differences(d.Check(now, half))
			if want == "" && got != "" || !strings.Contains(got, want) {
				t.Errorf("%s, the array listed %v:\n%s\nnot\n%s", c.name, d == listed, got, want)
			}
			// what is on the disk beside the array is all that is said where
			// that was listed, as for a program that knows of no attempt
			if want == mine && d == listed && !strings.Contains(c.name, "its own") && (got != mine || differences(d.Check(now, nil)) != mine) {
				t.Errorf("%s: more than that is said: %s", c.name, got)
			}
		}
	}
}

// TestMirrorOldGone: an attempt that is killed while it takes an old mirror
// away leaves disks that are neither as they were nor its own: a person has
// to decide again.
func TestMirrorOldGone(t *testing.T) {
	was := changedLook(t, "talos-mirror-whole", "5e239472-c33a-c7a7-a538-d01fdf3ce1b4", "dcb89e17-d612-eaf1-bacb-506b7c650137", "5e239472:c33ac7a7:a538d01f:df3ce1b4", "dcb89e17:d612eaf1:bacb506b:7c650137",
		"5c677364-879c-4688-a7a8-523074025c3c", "c87a9201-ce7d-4eb5-ac50-411e7c5c99c0", "374bebd2-6e0a-4298-bed4-5e4486f735ba", "e90064df-0336-4ecd-9621-c4c1e15c0db9",
		"9bace85c-4691-43d5-8166-1dbf136469b6", "0f7ec060-a371-4aad-a2a3-2840acc8552d", "7c3994a7-d567-4ea2-8c39-3f75f8e01ddb", "ab0085dc-05d8-410d-bda3-ff8f4f154127",
		"bf7bd63a-3116-42dd-9dbf-b14096d839a6", "3e809476-451a-4ee9-841b-fd1e11fd0063", "62e1063c-43da-425e-a06b-6a088a627cbe", "ded337d5-4348-4703-bd88-7cd04c09b5f1",
		"4d260d9b-36ca-46f4-9750-2029b33f1686", "8bb7aac8-d931-483f-a531-639a090551c1")
	d := decided(t, was, "vda=system vdb=system")
	half := &Written{Disks: d.Write, Tables: []string{"0f0e0d0c-1b2a-4394-8877-665544332211", "0f0e0d0c-1b2a-4394-8877-665544332212"}}
	want := "new-thing: vda2 on D1 (bytes nobody can name, 1 MB) is new. It would be lost\nnew-thing: vda4 on D1 (bytes nobody can name, 1 MB) is new. It would be lost"
	if got := differences(d.Check(recorded(t, "talos-mirror-old-half-gone"), half)); got != want {
		t.Errorf("the differences are\n%s\nnot\n%s", got, want)
	}
}
