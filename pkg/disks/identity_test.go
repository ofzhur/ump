// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"strings"
	"testing"
)

func idText(ids []Identity) string {
	var out []string
	for _, i := range ids {
		out = append(out, i.Kind+"="+i.Value)
	}
	return strings.Join(out, " ")
}

func TestDiskIdentities(t *testing.T) {
	for _, c := range []struct{ fields, want string }{
		// one NVMe disk as several kernels and udev show it
		{"nvme=S4GENA0M100001 wwid=eui.0025385a01b00001 nsid=1", "wwid-eui=0025385a01b00001 serial-nvme=s4gena0m100001 nsid=1"},
		{"nvme=S4GENA0M100001 wwid=eui.00253850000000010025385a01b00001 nguid=00253850-0000-0001-0025-385a01b00001 eui=00\\04025\\04038\\0405a\\04001\\040b0\\04000\\04001 nsid=1",
			"wwid-nguid=00253850000000010025385a01b00001 wwid-eui=0025385a01b00001 serial-nvme=s4gena0m100001 nsid=1"},
		// the kernel makes a WWID of model and serial number where there is none
		{"nvme=S4GENA0M100001 wwid=nvme.1b36-5334-51454d55-00000001 uuid=00000000-0000-0000-0000-000000000000 nsid=1", "serial-nvme=s4gena0m100001 nsid=1"},
		{"wwid=naa.5002538e00000c01 vpd=\\040\\040S3YJNX0K1\\040\\040 udev=5002538e00000c01 udevscsi=S3YJNX0K1 udevwwn=0x5002538e00000c01",
			"wwid-naa=5002538e00000c01 serial-vpd=s3yjnx0k1 serial-udev=s3yjnx0k1"},
		{"wwid=t10.ATA\\040\\040EXAMPLE\\040S3YJNX0K1 udev=S3YJNX0K1", "serial-udev=s3yjnx0k1"},
		{"wwid=naa.600605b00e1f0000280000000000c101 udev=3600605b00e1f0000280000000000c101", "wwid-naa=600605b00e1f0000280000000000c101"},
		{"serial=vol-0123", "serial-udev=vol-0123"},
		// what firmware writes when it knows nothing
		{"vpd=0000000000 udev=0123456789ABCDEF wwid=naa.0000000000000000", ""},
		{"vpd=123456789012 udev=ffffffff serial=none", ""},
		{"vpd=To\\040be\\040filled\\040by\\040O.E.M. udev=Default\\040string serial=N/A", ""},
	} {
		f := fields{}
		for _, kv := range strings.Fields(c.fields) {
			k, v, _ := strings.Cut(kv, "=")
			f[k] = unescape(v)
		}
		if got := idText(diskIDs(f, "")); got != c.want {
			t.Errorf("%s is\n%s, not\n%s", c.fields, got, c.want)
		}
	}
}

func TestMachinePlaceholders(t *testing.T) {
	s := look(t, FromRunning, "[about]\nmode running\nuid 0\nmachine vendor=Example product=To\\040Be\\040Filled\\040By\\040O.E.M. serial=0 uuid=03000200-0400-0500-0006-000700080009\n[devices]")
	if s.Machine != (Machine{Vendor: "Example"}) {
		t.Errorf("the machine is %+v", s.Machine)
	}
}

// twoDisks is a look with two disks of the given fields.
func twoDisks(t *testing.T, a, b string) *Survey {
	t.Helper()
	return look(t, FromRunning, "[devices]\ndev sda "+a+"\ndev sdb "+b)
}

// TestOneDiskTwice: two paths to one disk are found, and disks that only
// look alike are not taken for one.
func TestOneDiskTwice(t *testing.T) {
	for name, c := range map[string]struct {
		a, b string
		same bool
	}{
		"two paths to one LUN":                  {"size=100 wwid=naa.5000cca0000000c3 vpd=LUN1", "size=100 wwid=naa.5000cca0000000c3 vpd=LUN1", true},
		"one WWID, and a path that hides more":  {"size=100 wwid=naa.5000cca0000000c3 vpd=LUN1", "size=100 wwid=naa.5000cca0000000c3", true},
		"one serial number, no WWID":            {"size=100 vpd=S1", "size=100 vpd=S1", true},
		"one serial number, another size":       {"size=100 vpd=S1", "size=200 vpd=S1", false},
		"one serial number, other WWIDs":        {"size=100 vpd=S1 wwid=naa.5000cca0000000c3", "size=100 vpd=S1 wwid=naa.5000cca0000000c4", false},
		"one serial number, WWIDs of two types": {"size=100 vpd=S1 wwid=naa.5000cca0000000c3", "size=100 vpd=S1 wwid=eui.0025385a01b00001", true},
		"two namespaces of one NVMe disk":       {"size=100 nvme=S1 nsid=1", "size=100 nvme=S1 nsid=2", false},
		"two disks":                             {"size=100 vpd=S1", "size=100 vpd=S2", false},
		"serial numbers of other kinds":         {"size=100 vpd=S1", "size=100 udev=S1", false},
		"made-up serial numbers":                {"size=100 vpd=0123456789", "size=100 vpd=0123456789", false},
		"nothing known":                         {"size=100", "size=100", false},
	} {
		s := twoDisks(t, c.a, c.b)
		for _, d := range s.Disks {
			if (d.Unusable == UnusableMultipath) != c.same || (len(d.SeenAs) == 1) != c.same {
				t.Errorf("%s: %+v", name, d)
			}
		}
		if (noted(s, NoteTwice) != "") != c.same {
			t.Errorf("%s: the notes are %+v", name, s.Notes)
		}
		if s.Disks[0].Key == s.Disks[1].Key {
			t.Errorf("%s: one key for both", name)
		}
	}
}

func TestSameDisk(t *testing.T) {
	one := func(text string) *Survey { return look(t, FromRunning, text) }
	dev := func(f string) *Survey { return one("[devices]\ndev sda " + f) }
	for name, c := range map[string]struct {
		a, b *Survey
		same bool
	}{
		"the same":                           {dev("size=100 vpd=S1 wwid=naa.5000cca0000000c3"), dev("size=100 vpd=S1 wwid=naa.5000cca0000000c3"), true},
		"another size":                       {dev("size=100 vpd=S1"), dev("size=101 vpd=S1"), false},
		"another serial number":              {dev("size=100 vpd=S1"), dev("size=100 vpd=S2"), false},
		"a WWID in another form":             {dev("size=100 vpd=S1 wwid=naa.5000cca0000000c3"), dev("size=100 vpd=S1 wwid=eui.0025385a01b00001"), true},
		"only one look knows the WWID":       {dev("size=100 vpd=S1 wwid=naa.5000cca0000000c3"), dev("size=100 vpd=S1"), true},
		"one kind is equal, another differs": {dev("size=100 vpd=S1 wwid=naa.5000cca0000000c3"), dev("size=100 vpd=S1 wwid=naa.5000cca0000000c4"), false},
		"nothing that both have":             {dev("size=100 vpd=S1"), dev("size=100 udev=S9"), false},
		"another namespace":                  {dev("size=100 nvme=S1 nsid=1"), dev("size=100 nvme=S1 nsid=2"), false},
		"nothing known of it":                {dev("size=100"), dev("size=100"), false},
		"no serial number, one table": {one("[devices]\ndev vda size=100\n[signatures]\nsig vda table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000001"),
			one("[devices]\ndev vdb size=100\n[signatures]\nsig vdb table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000001"), true},
		"no serial number, other tables": {one("[devices]\ndev vda size=100\n[signatures]\nsig vda table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000001"),
			one("[devices]\ndev vda size=100\n[signatures]\nsig vda table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000002"), false},
		"no serial number, the same contents": {one("[devices]\ndev vda size=100\n[signatures]\nsig vda type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000001"),
			one("[devices]\ndev vdb size=100\n[signatures]\nsig vdb type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000001"), true},
		"no serial number, other contents": {one("[devices]\ndev vda size=100\n[signatures]\nsig vda type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000001"),
			one("[devices]\ndev vda size=100\n[signatures]\nsig vda type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000002"), false},
		"a serial number on one side only": {dev("size=100 vpd=S1"), one("[devices]\ndev sda size=100\n[signatures]\nsig sda table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000001"), false},
	} {
		d, ok := c.a.SameDisk(c.a.Disks[0], c.b)
		if ok != c.same || ok && d != &c.b.Disks[0] || !ok && d != nil {
			t.Errorf("%s: %v %+v", name, ok, d)
		}
		if _, back := c.b.SameDisk(c.b.Disks[0], c.a); back != c.same {
			t.Errorf("%s: the other way round it is %v", name, back)
		}
	}

	// more than one that fits is none
	two := twoDisks(t, "size=100 vpd=S1", "size=100 vpd=S1")
	if d, ok := two.SameDisk(two.Disks[0], two); ok || d != nil {
		t.Errorf("one of two that fit is taken: %+v", d)
	}
	if _, ok := two.SameDisk(two.Disks[0], nil); ok {
		t.Error("a disk is found in no survey")
	}
}

// TestClones: a disk that was copied to another one is said to be a copy,
// and the two are not mixed up.
func TestClones(t *testing.T) {
	part := func(d, sn string) (string, string) {
		return "dev " + d + " size=1000215216 vpd=" + sn + "\ndev " + d + "1 size=900000000 parent=" + d + " part=1 start=2048\n",
			"sig " + d + " table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000001\nsig " + d + "1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000002 scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000003\n"
	}
	d1, s1 := part("sda", "S1")
	d2, s2 := part("sdb", "S2")
	s := look(t, FromRunning, "[devices]\n"+d1+d2+"[signatures]\n"+s1+s2)
	if got := noted(s, NoteClone); !strings.HasPrefix(got, "sda1 and sdb1 have the same UUID") {
		t.Errorf("the note is %q", got)
	}
	a, b := diskNamed(t, s, "sda"), diskNamed(t, s, "sdb")
	if a.Key == b.Key || a.Unusable != "" || b.Unusable != "" {
		t.Errorf("the disks are %+v %+v", a, b)
	}
	if found, ok := s.SameDisk(*a, s); !ok || found.Key != a.Key {
		t.Errorf("the disk is not found again beside its copy: %+v", found)
	}
	x, y := thingNamed(t, s, "sda1"), thingNamed(t, s, "sdb1")
	if id(x.Place, IDStart) == id(y.Place, IDStart) {
		t.Error("the two have one place")
	}
}

// TestHashNames: the names of disks change from one boot to the next, also
// of disks that nothing but their name tells apart. The checksum does not.
func TestHashNames(t *testing.T) {
	text := func(a, b string) string {
		return strings.NewReplacer("A", a, "B", b).Replace(`[devices]
dev A size=1000
dev A1 size=900 parent=A part=1 start=64
dev B size=1000
dev B1 size=900 parent=B part=1 start=64
dev C size=2000
[signatures]
sig A table=dos
sig A1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000001 scheme=dos
sig B table=dos
sig B1 type=xfs uuid=aaaaaaaa-0000-4000-8000-000000000002 scheme=dos
`)
	}
	a := look(t, FromRunning, strings.ReplaceAll(text("vda", "vdb"), "C", "vdc"))
	for _, d := range a.Disks {
		if len(d.IDs) != 0 {
			t.Errorf("%s is known by %v", d.Name, d.IDs)
		}
	}
	for _, names := range [][3]string{{"vdb", "vda", "vdc"}, {"sda", "sdb", "sdc"}, {"vdc", "vdb", "vda"}} {
		b := look(t, FromRunning, strings.ReplaceAll(text(names[0], names[1]), "C", names[2]))
		if a.Hash() != b.Hash() {
			t.Errorf("with the names %v it is another checksum", names)
		}
	}
	b := look(t, FromRunning, strings.Replace(strings.ReplaceAll(text("vda", "vdb"), "C", "vdc"), "vda size=1000", "vda size=1001", 1))
	if a.Hash() == b.Hash() {
		t.Error("a disk of another size has the same checksum")
	}
}

// TestShape: servers that look alike have one shape, whatever their serial
// numbers and used sizes are.
func TestShape(t *testing.T) {
	a := look(t, FromRunning, debianOn)
	for name, c := range map[string]struct {
		from, to string
		same     bool
	}{
		"another serial number": {"S4GENA0M100001", "S4GENA0M100002", true},
		"another host name":     {"web-01", "web-02", true},
		"a minor version":       {"version_id=12", "version_id=12.8", true},
		"more used":             {"/dev/nvme0n1p3 3027344", "/dev/nvme0n1p3 5027344", true},
		"a disk a little off":   {"size=1000215216", "size=976773168", true},
		"another version":       {"version_id=12", "version_id=13", false},
		"another disk":          {"size=1000215216", "size=2000409264", false},
		"another kind of disk":  {"nvme=S4GENA0M100001", "usb=1", false},
		"another word":          {"/dev/nvme0n1p3 3027344", "/dev/nvme0n1p3 50273440", false},
	} {
		b := look(t, FromRunning, strings.Replace(debianOn, c.from, c.to, 1))
		if (a.Shape() == b.Shape()) != c.same {
			t.Errorf("%s: %s and %s", name, a.Shape(), b.Shape())
		}
	}
}

func TestBytesText(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 1000: "1 KB", 3100000000: "3.1 GB", 739999999999: "740 GB", 999600000: "1 GB", 4000787030016: "4 TB", -1: "0 B"} {
		if got := bytesText(n); got != want {
			t.Errorf("%d is %q, not %q", n, got, want)
		}
	}
}
