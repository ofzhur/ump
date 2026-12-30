// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestSame: what says that a disk is another one, what says that it is the
// same, and where nothing does.
func TestSame(t *testing.T) {
	const same, other, unknown = "same", "other", "unknown"
	scsi := func(n int) string { return fmt.Sprintf("by-path/pci-0000:00:05.0-scsi-0:0:0:%d", n) }
	for name, c := range map[string]struct{ a, b, want string }{
		"one serial number":                     {"size=100 vpd=S1", "size=100 vpd=S1", same},
		"one serial number at another place":    {"size=100 vpd=S1 links=" + scsi(0), "size=100 vpd=S1 links=" + scsi(1), same},
		"another serial number":                 {"size=100 vpd=S1", "size=100 vpd=S2", other},
		"another serial number, one place":      {"size=100 vpd=S1 links=" + scsi(0), "size=100 vpd=S2 links=" + scsi(0), other},
		"another size":                          {"size=100 vpd=S1", "size=101 vpd=S1", other},
		"one WWID, and one side knows no more":  {"size=100 vpd=S1 wwid=naa.5000cca0000000c3", "size=100 wwid=naa.5000cca0000000c3", same},
		"one serial number and another WWID":    {"size=100 vpd=S1 wwid=naa.5000cca0000000c3", "size=100 vpd=S1 wwid=naa.5000cca0000000c4", other},
		"another namespace":                     {"size=100 nvme=S1 nsid=1", "size=100 nvme=S1 nsid=2", other},
		"nothing known":                         {"size=100", "size=100", unknown},
		"nothing known, and one number of many": {"size=100 nsid=1", "size=100 nsid=1", unknown},
		"nothing known, another size":           {"size=100", "size=200", other},
		"nothing known, one place":              {"size=100 links=" + scsi(0), "size=100 links=" + scsi(0), unknown},
		"nothing known, another place":          {"size=100 links=" + scsi(0), "size=100 links=" + scsi(1), other},
		"a place that one side does not know":   {"size=100", "size=100 links=" + scsi(1), unknown},
		"one name of several for the place":     {"size=100 links=by-path/pci-0000:00:05.0", "size=100 links=by-path/pci-0000:00:05.0\\040by-path/virtio-pci-0000:00:05.0", unknown},
		"a serial number on one side only":      {"size=100", "size=100 vpd=S1", unknown},
		"serial numbers of two kinds":           {"size=100 udev=S1", "size=100 vpd=S2", unknown},
		"a made-up serial number":               {"size=100 vpd=0000000000", "size=100 vpd=0000000000", unknown},
		// udev's program for it is another one in the rescue system
		"udev writes it in two ways":             {"size=100 vpd=S1\\0402 udevscsi=S1_2", "size=100 vpd=S1\\0402 udevscsi=S1\\0402", same},
		"udev has another number, one WWID":      {"size=100 wwid=naa.5000cca0000000c3 udev=S1", "size=100 wwid=naa.5000cca0000000c3 udev=S2", same},
		"another serial number, and one of udev": {"size=100 vpd=S1 udev=S0", "size=100 vpd=S2 udev=S0", other},
		"nothing but udev's":                     {"size=100 udev=S1", "size=100 udev=S1", same},
		"nothing but udev's, another one":        {"size=100 udev=S1", "size=100 udev=S2", other},
	} {
		one := func(f string) *Disk {
			return look(t, FromDisks, "[devices]\ndev sda "+f).Named("/dev/sda")
		}
		a, b := one(c.a), one(c.b)
		for _, pair := range [][2]*Disk{{a, b}, {b, a}} {
			got := unknown
			switch is, known := pair[0].Same(pair[1]); {
			case is && known:
				got = same
			case known:
				got = other
			case is:
				got = "the same, and that is not known"
			}
			if got != c.want {
				t.Errorf("%s: %s, not %s", name, got, c.want)
			}
		}
	}
	// a number that two disks of one look have is neither's: the place decides
	twins := twoDisks(t, "size=100 vpd=S1 links="+scsi(0), "size=100 vpd=S1 links="+scsi(1))
	alone := look(t, FromDisks, "[devices]\ndev sda size=100 vpd=S1 links="+scsi(1)).Named("sda")
	for _, c := range []struct {
		a, b  *Disk
		known bool
	}{{&twins.Disks[0], &twins.Disks[0], false}, {&twins.Disks[0], &twins.Disks[1], true}, {&twins.Disks[0], alone, true}, {alone, &twins.Disks[1], false}} {
		if is, known := c.a.Same(c.b); is || known != c.known {
			t.Errorf("two with one serial number, %q and %q: %v, %v", c.a.Links, c.b.Links, is, known)
		}
	}
	// two drives of a series with one EUI-64, which only the kernel of one system
	// believes: the serial numbers tell them apart, unless they are one too
	const eui = " wwid=eui.0025385a01b00001"
	drives := twoDisks(t, "size=100 nvme=S1 nsid=1"+eui, "size=100 nvme=S2 nsid=1"+eui)
	for what, now := range map[string]*Survey{
		"as before":          drives,
		"left out":           twoDisks(t, "size=100 nvme=S1 nsid=1", "size=100 nvme=S2 nsid=1"),
		"left out of one":    twoDisks(t, "size=100 nvme=S1 nsid=1"+eui, "size=100 nvme=S2 nsid=1"),
		"the other is alone": look(t, FromDisks, "[devices]\ndev sdb size=100 nvme=S2 nsid=1"+eui),
	} {
		for i := range drives.Disks {
			for j := range now.Disks {
				a, b := &drives.Disks[i], &now.Disks[j]
				if is, known := a.Same(b); is != (a.Name == b.Name) || !known {
					t.Errorf("two drives with one EUI-64, %s: %s and %s: %v, %v", what, a.Name, b.Name, is, known)
				}
			}
		}
	}
	drives = twoDisks(t, "size=100 nvme=S1 nsid=1"+eui, "size=100 nvme=S1 nsid=1"+eui)
	if is, known := drives.Disks[0].Same(look(t, FromDisks, "[devices]\ndev sda size=100 nvme=S1 nsid=1"+eui).Named("sda")); is || known {
		t.Errorf("two with one EUI-64 and one serial number: %v, %v", is, known)
	}
	// what was written on it does not make it another disk
	table := func(n int) *Disk {
		return look(t, FromRunning, fmt.Sprintf("[devices]\ndev sda size=100 vpd=S1\n[signatures]\nsig sda table=gpt tableid=aaaaaaaa-0000-4000-8000-00000000000%d", n)).Named("sda")
	}
	if is, known := table(1).Same(table(2)); !is || !known {
		t.Errorf("with a new partition table: %v, %v", is, known)
	}
}

func TestPath(t *testing.T) {
	for name, c := range map[string]struct{ fields, want string }{
		"the serial number before all": {"wwid=naa.5002538e00000c01 vpd=S3YJNX0K1 links=by-id/wwn-0x5002538e00000c01\\040by-path/pci-0000:00:05.0-scsi-0:0:0:0\\040by-id/scsi-35002538e00000c01\\040by-id/scsi-SATA_SSD_S3YJNX0K1\\040by-id/ata-SSD_S3YJNX0K1",
			"/dev/disk/by-id/ata-SSD_S3YJNX0K1"},
		"a serial number with a blank":  {"vpd=WD-X\\040100 links=by-id/ata-A_1\\040by-id/ata-B_WD-X_100", "/dev/disk/by-id/ata-B_WD-X_100"},
		"a WWID, without serial number": {"wwid=naa.5002538e00000c01 links=by-path/pci-0000:00:05.0-scsi-0:0:0:0\\040by-id/wwn-0x5002538e00000c01", "/dev/disk/by-id/wwn-0x5002538e00000c01"},
		"the place alone":               {"links=by-path/virtio-pci-0000:00:05.0\\040by-path/pci-0000:00:05.0", "/dev/disk/by-path/pci-0000:00:05.0"},
		"none":                          {"vpd=S1", ""},
		"what is no link of udev's":     {"links=by-id/$(reboot)\\040by-id/../../sda\\040by-uuid/1\\040/etc/passwd", ""},
	} {
		if got := look(t, FromDisks, "[devices]\ndev sda size=100 "+c.fields).Named("sda").Path(); got != c.want {
			t.Errorf("%s: %q, not %q", name, got, c.want)
		}
	}
	// a link that two disks have leads to one of them, and nobody knows which
	s := twoDisks(t, "size=100 vpd=S1 links=by-id/ata-X_S1\\040by-path/pci-0000:00:05.0-ata-1", "size=100 vpd=S1 links=by-id/ata-X_S1\\040by-path/pci-0000:00:05.0-ata-2")
	for i, want := range []string{"/dev/disk/by-path/pci-0000:00:05.0-ata-1", "/dev/disk/by-path/pci-0000:00:05.0-ata-2"} {
		if got := s.Disks[i].Path(); got != want {
			t.Errorf("of two with one serial number: %q, not %q", got, want)
		}
	}
}

func TestNamed(t *testing.T) {
	s := look(t, FromRunning, "[devices]\ndev sda size=100\ndev cciss!c0d0 size=100")
	for name, want := range map[string]string{"/dev/sda": "sda", "sda": "sda", "/dev/cciss/c0d0": "cciss!c0d0", "/dev/sdb": "", "/dev/sda1": "", "": ""} {
		if d := s.Named(name); (d == nil) != (want == "") || d != nil && d.Name != want {
			t.Errorf("%q is %+v, not %q", name, d, want)
		}
	}
	if (*Survey)(nil).Named("sda") != nil {
		t.Error("a disk of no survey")
	}
}

// TestScriptDisks: asked for the disks alone, the script reads none of them,
// starts nothing and writes nothing, in any system.
func TestScriptDisks(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.write("sys/"+blocks+"sda/device/vpd_pg80", "\x00\x80\x00\x08  S3YJNX0K1")
		m.write("run/udev/data/b8:0", "S:disk/by-id/lvm-pv-uuid-EXAMPLE\nS:disk/by-uuid/x\nS:disk/by-id/ata-EXAMPLE_S3YJNX0K1\nS:disk/by-path/pci-0000:00:05.0-ata-1\nS:disk/by-id/ata-a\\x2fb\nE:ID_SERIAL_SHORT=S3YJNX0K1\n")
		m.write("sys/devices/virtual/block/md0/size", "100\n")
		m.link("sys/class/block/md0", "../../devices/virtual/block/md0")
		// a disk that is opened holds the look for ever here
		m.pipe("dev/sda")
		m.pipe("dev/sdb")
		before := m.files()
		s := m.look(shell, Options{DisksOnly: true, Rescue: true, Folders: true})
		if after := m.files(); !maps.Equal(before, after) {
			t.Errorf("the look wrote files: before\n%v\nafter\n%v", before, after)
		}
		if called := strings.Fields(m.called()); slices.ContainsFunc(called, func(w string) bool {
			return slices.Contains([]string{"blkid", "lvs", "vgs", "pvs", "mdadm", "btrfs", "zpool", "mount", "umount", "blockdev", "df", "du"}, w)
		}) {
			t.Errorf("it called\n%s", m.called())
		}
		if s.From != FromDisks || s.Root || s.Word() != NotLooked || s.Sentence() != "not looked at: only which disks there are" || len(s.Notes)+len(s.Things)+s.TooMany != 0 {
			t.Errorf("the look is\n%s", show(s))
		}
		if s.Boot != "bbbbbbbb-0000-4000-8000-000000000001" || s.Uptime < 1000 || len(s.Disks) != 2 {
			t.Errorf("the look is\n%s", show(s))
		}
		d := diskNamed(t, s, "sda")
		if idText(d.IDs) != "serial-vpd=s3yjnx0k1 serial-udev=s3yjnx0k1" || d.Model != "EXAMPLE SSD" || d.Size != 4<<30 || d.Word != NotLooked {
			t.Errorf("sda is %+v", d)
		}
		if want := []string{"/dev/disk/by-id/ata-EXAMPLE_S3YJNX0K1", `/dev/disk/by-id/ata-a\x2fb`, "/dev/disk/by-path/pci-0000:00:05.0-ata-1"}; !slices.Equal(d.Links, want) {
			t.Errorf("the links of sda are %q", d.Links)
		}
		if d := diskNamed(t, s, "sdb"); d.Links != nil || len(d.IDs) != 0 {
			t.Errorf("sdb is %+v", d)
		}
		if j, err := json.Marshal(s); err != nil || bytes.Contains(j, []byte("by-path")) {
			t.Errorf("the links are in the JSON (%v): %s", err, j)
		}
		// the whole look has them too
		m = newMachine(t)
		m.write("run/udev/data/b8:0", "S:disk/by-path/pci-0000:00:05.0-ata-1\n")
		w := m.look(shell, Options{})
		if d := diskNamed(t, w, "sda"); !slices.Equal(d.Links, []string{"/dev/disk/by-path/pci-0000:00:05.0-ata-1"}) {
			t.Errorf("the links of sda are %q", d.Links)
		}
		if s.InMemory || w.InMemory {
			t.Errorf("its / is on a disk: %v, %v", s.InMemory, w.InMemory)
		}
		// a rescue system says that it is one, also when it is asked as the system
		// that runs
		m.write("proc/self/mountinfo", "20 1 0:5 / /proc rw - proc proc rw\n25 1 0:30 / / rw - tmpfs tmpfs rw\n")
		for _, o := range []Options{{DisksOnly: true}, {}} {
			if !m.look(shell, o).InMemory {
				t.Errorf("%+v: its / is in memory", o)
			}
		}
		// more disks than a survey lists
		for i := range maxDisks {
			m.disk(fmt.Sprintf("sdx%d", i), 8, map[string]string{"dev": fmt.Sprintf("9:%d", i)})
		}
		out := m.run(shell, Options{DisksOnly: true}, nil)
		if s, err := Parse(testMarker, out); err != nil || bytes.Contains(out, []byte("links=")) || len(s.Disks) != 0 || s.TooMany != maxDisks+2 || s.Word() != NotLooked {
			t.Errorf("of %d disks: %v\n%s\n%s", maxDisks+2, err, show(s), out)
		}
	})
}
