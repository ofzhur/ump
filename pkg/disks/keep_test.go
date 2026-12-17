// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// keepOn is a Debian on a disk of its own, with PostgreSQL and a virtual
// machine on the volume group "data" over two others.
var keepOn = withGroup(debianOn) + `
fstab UUID=22222222-0000-4000-8000-000000000001 /var/lib/postgresql xfs noatime
fstab /dev/data/vm1 /srv/vm1 ext4 defaults
[folders]
folder /home 600000
folder /var/lib/docker 8300000
`

const (
	pgUUID  = "22222222-0000-4000-8000-000000000001"
	vm1UUID = "22222222-0000-4000-8000-000000000004"
	oldRoot = "11111111-0000-4000-8000-00000000000b"
	newRoot = "99999999-0000-4000-8000-0000000000aa"
)

// keeps makes a decision of the way keep, and reads it back.
func keeps(t *testing.T, s *Survey, w KeepWish) (*Decision, *Plan) {
	t.Helper()
	d, p := s.Decide(Wish{Way: WayKeep, Keep: &w})
	if d == nil {
		t.Fatalf("no decision: %s\n%s", problems(p), show(s))
	}
	text, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseDecision(text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if back.Hash() != d.Hash() {
		t.Error("the decision that was read back has another hash")
	}
	return back, p
}

func warnings(p *Plan) string {
	var out []string
	for _, n := range p.Warnings {
		out = append(out, n.Code+": "+n.Text)
	}
	return strings.Join(out, "\n")
}

func mountsOf(d *Decision) string {
	var out []string
	for _, m := range d.Keep.Mounts {
		was, needs := "", ""
		if m.Was != "" {
			was = " was " + m.Was
		}
		if m.Needs != "" {
			needs = " needs " + m.Needs
		}
		out = append(out, fmt.Sprintf("%s=%s at %s%s%s", m.ID.Kind, m.ID.Value, m.At, was, needs))
	}
	return strings.Join(out, "\n")
}

// TestKeep: the old root goes, everything else stays, and what a person
// reads about it.
func TestKeep(t *testing.T) {
	s := server(t, FromRunning, keepOn)
	d, p := keeps(t, s, KeepWish{})
	if d.Way != WayKeep || d.Allow != AllowListed || d.Keep.KeepRoot || d.Keep.Subvol != "" || len(d.Keep.Format) > 0 {
		t.Errorf("the decision is %+v", d)
	}
	if len(d.Write) != 1 || d.Write[0].Key != diskNamed(t, s, "nvme0n1").Key || d.Write[0].Use != UseSystem {
		t.Errorf("it writes to %+v", d.Write)
	}
	if got := itemNames(d.Gone); got != "nvme0n1p3 on S4GENA0M100001" {
		t.Errorf("gone is %s", got)
	}
	root := d.Gone[0]
	if root.At != "/" || root.Used != 3027344<<10 || !slices.Equal(root.Folders, []string{"/var/lib/docker", "/home"}) || id(root.Contents, IDFS) != oldRoot || d.Keep.Root.Text != root.Text {
		t.Errorf("the root is %+v", root)
	}
	if got := itemNames(d.Stays); got != "nvme0n1p1 on S4GENA0M100001, sda on V1G0AAAA, sdb on V1G0BBBB, data/pg, data/backup, data/media, data/vm1, data/vm2" {
		t.Errorf("what stays is %s", got)
	}
	if got, want := mountsOf(d), "fs=aaaa-0001 at /boot/efi\nfs="+pgUUID+" at /var/lib/postgresql\nfs="+vm1UUID+" at /srv/vm1"; got != want {
		t.Errorf("the mounts are\n%s\nnot\n%s", got, want)
	}
	want := []string{
		"the old root is formatted, the new boot loader is added to the EFI system partition",
		"stays as it is: it has data/pg, data/backup and data/media",
		"stays as it is: it has data/pg and data/vm1",
	}
	for i, x := range p.Disks {
		if x.Text != want[i] {
			t.Errorf("disk %d: %s\nnot: %s", i, x.Text, want[i])
		}
	}
	if got, want := warnings(p), "no-backup: Keeping data is no backup\nlost: /var/lib/docker (8.5 GB) is on the old root and is lost with it\nlost: /home (614 MB) is on the old root and is lost with it"; got != want {
		t.Errorf("the warnings are\n%s\nnot\n%s", got, want)
	}

	// the same from the rescue system, where nothing is mounted
	rescue := edit(t, keepOn, "mount 259:3 ext4 / / /dev/nvme0n1p3 -\n", "", "mount 254:0 xfs / /var/lib/postgresql /dev/mapper/data-pg -\n", "", "system - id", "system nvme0n1p3 id")
	other, _ := keeps(t, server(t, FromRescue, rescue), KeepWish{})
	if got := mountsOf(other); got != mountsOf(d) {
		t.Errorf("from the rescue system the mounts are\n%s", got)
	}
}

// together is a Debian on one disk with its data: the old root in the group
// with the data, /var on a volume of its own, an encrypted volume with its
// key on the old root, and one that asks for a passphrase.
const together = `
[devices]
dev sda size=7814037168 vpd=V1 model=EXAMPLE dev=8:0
dev sda1 size=1048576 parent=sda part=1 start=2048 dev=8:1
dev sda2 size=2097152 parent=sda part=2 start=1050624 dev=8:2
dev sda3 size=600000000 parent=sda part=3 start=3147776 dev=8:3
dev sda4 size=600000000 parent=sda part=4 start=603147776 dev=8:4
dev sda5 size=600000000 parent=sda part=5 start=1203147776 dev=8:5
dev sda6 size=16777216 parent=sda part=6 start=1803147776 dev=8:6
dev dm-0 dev=254:0 size=83886080 slaves=sda3 virtual=1 dm=data-root dmuuid=LVM-g1lv1
dev dm-1 dev=254:1 size=83886080 slaves=sda3 virtual=1 dm=data-var dmuuid=LVM-g1lv2
dev dm-2 dev=254:2 size=83886080 slaves=sda3 virtual=1 dm=data-pg dmuuid=LVM-g1lv3
dev dm-3 dev=254:3 size=599990000 slaves=sda4 virtual=1 dm=safe dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-safe
[mounts]
mount 254:0 ext4 / / /dev/mapper/data-root -
mount 254:1 ext4 / /var /dev/mapper/data-var -
mount 254:2 xfs / /srv/pg /dev/mapper/data-pg -
mount 254:3 ext4 / /srv/safe /dev/mapper/safe -
used /dev/mapper/data-root /dev/mapper/data-root 3027344
used /dev/mapper/data-pg /dev/mapper/data-pg 719628906
[signatures]
sig sda table=gpt tableid=aaaaaaaa-2222-4333-8444-555555555555
sig sda1 type=vfat uuid=AAAA-0001 scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000001 parttype=c12a7328-f81f-11d2-ba4b-00a0c93ec93b
sig sda2 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000002
sig sda3 type=LVM2_member uuid=pv1 scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000003
sig sda4 type=crypto_LUKS uuid=aaaaaaaa-0000-4000-8000-00000000000c scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000004
sig sda5 type=crypto_LUKS uuid=aaaaaaaa-0000-4000-8000-00000000000d scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000005
sig sda6 status=2 scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000006
sig dm-0 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001
sig dm-1 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000002
sig dm-2 type=xfs uuid=bbbbbbbb-0000-4000-8000-000000000003
sig dm-3 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000004
[volumes]
pv pv1 g1 a-- /dev/sda3
vg g1 307200000000 100000000000 0 data
lv g1 lv1 42949672960 linear ~ ~ root ~ /dev/sda3(0)
lv g1 lv2 42949672960 linear ~ ~ var ~ /dev/sda3(10240)
lv g1 lv3 42949672960 linear ~ ~ pg ~ /dev/sda3(20480)
ran pvs 0
ran vgs 0
ran lvs 0
[systems]
system - id=debian version_id=12 name=Debian\040GNU/Linux host=db-01
fstab /dev/mapper/data-root / ext4 defaults
fstab UUID=aaaaaaaa-0000-4000-8000-00000000000a /boot ext4 defaults
fstab UUID=AAAA-0001 /boot/efi vfat umask=0077
fstab /dev/data/var /var ext4 defaults
fstab UUID=bbbbbbbb-0000-4000-8000-000000000003 /srv/pg xfs defaults
fstab /dev/mapper/safe /srv/safe ext4 defaults
fstab /dev/mapper/vault /srv/vault ext4 defaults
crypt safe UUID=aaaaaaaa-0000-4000-8000-00000000000c /etc/keys/safe.key ~
key safe dm-0
crypt vault UUID=aaaaaaaa-0000-4000-8000-00000000000d ~ ~
crypt cswap PARTUUID=aaaaaaaa-0000-4000-8000-000000000006 /dev/urandom ~
[samples]
sample sda6 75497472 75497472 700 ` + noise + `
`

// unmounted makes a rescue system's look of together: nothing is mounted, and
// nobody opens what is encrypted.
var unmounted = []string{"mount 254:0 ext4 / / /dev/mapper/data-root -\n", "", "mount 254:1 ext4 / /var /dev/mapper/data-var -\n", "", "mount 254:2 xfs / /srv/pg /dev/mapper/data-pg -\n", "",
	"mount 254:3 ext4 / /srv/safe /dev/mapper/safe -\n", "", "system - id", "system dm-0 id",
	"dev dm-3 dev=254:3 size=599990000 slaves=sda4 virtual=1 dm=safe dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-safe\n", "", "sig dm-3 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000004\n", ""}

// TestKeepTogether: what goes and what stays on one disk.
func TestKeepTogether(t *testing.T) {
	s := server(t, FromRunning, together)
	d, p := keeps(t, s, KeepWish{})
	if got := itemNames(d.Gone); got != "sda2 on V1, sda6 on V1, data/root" {
		t.Errorf("gone is %s", got)
	}
	if x := itemNamed(t, d.Gone, "sda6"); x.Text != "sda6 on V1: encrypted with a new key at each start, as swap or /tmp: nothing in it outlasts one" || x.Role != RoleSwap {
		t.Errorf("the swap is %+v", x)
	}
	if got, want := mountsOf(d), "fs=aaaa-0001 at /boot/efi\nfs=bbbbbbbb-0000-4000-8000-000000000002 at /var.old was /var\nfs=bbbbbbbb-0000-4000-8000-000000000003 at /srv/pg\n"+
		"fs=bbbbbbbb-0000-4000-8000-000000000004 at /srv/safe\nluks=aaaaaaaa-0000-4000-8000-00000000000d at /srv/vault needs unlock"; got != want {
		t.Errorf("the mounts are\n%s\nnot\n%s", got, want)
	}
	if got, want := p.Disks[0].Text, `the old root is formatted, the old /boot is formatted, the new boot loader is added to the EFI system partition; partitions, "data" and its other volumes stay and are mounted where they were`; got != want {
		t.Errorf("the disk: %s\nnot: %s", got, want)
	}
	if got, want := warnings(p), "no-backup: Keeping data is no backup\n"+
		"moved: /var is on a volume of its own: it stays and is found at /var.old\n"+
		"locked: sda5 on V1 is encrypted, and the old system asks for its passphrase: it stays locked, and is mounted at /srv/vault once somebody opens it\n"+
		"key-kept: the key file of sda4 on V1 is on the old root: it comes along"; got != want {
		t.Errorf("the warnings are\n%s\nnot\n%s", got, want)
	}

	// with one more volume formatted, and with the old files kept
	d, p = keeps(t, s, KeepWish{KeepRoot: true, Format: []string{thingNamed(t, s, "data/pg").Key}})
	if got := itemNames(d.Gone); got != "sda2 on V1, sda6 on V1, data/pg" {
		t.Errorf("gone is %s", got)
	}
	if len(d.Keep.Format) != 1 || d.Keep.Format[0].At != "/srv/pg" || !d.Keep.KeepRoot {
		t.Errorf("the decision is %+v", d.Keep)
	}
	if x := itemNamed(t, d.Stays, "data/root"); x.At != "/" || !strings.HasSuffix(x.Text, "; its files go to /old-root-DATE") {
		t.Errorf("the root is %+v", x)
	}
	if got := p.Disks[0].Text; !strings.HasPrefix(got, "the old system moves to /old-root-DATE, and the new one is put beside it, the old /boot is formatted, data/pg is formatted, ") {
		t.Errorf("the disk: %s", got)
	}
	if got := warnings(p); !strings.Contains(got, "room: The old system's files stay in the root, and the new system needs its own size and 1.1 GB of its room; 40 GB are free") || strings.Contains(got, "is lost with it") {
		t.Errorf("the warnings are\n%s", got)
	}
}

// TestKeepNeeds: what the system that is to be installed has to say about
// it.
func TestKeepNeeds(t *testing.T) {
	s := server(t, FromRunning, together)
	for _, c := range []struct {
		n    Needs
		want string
	}{
		{Needs{OS: "nixos", Family: "nixos"}, "way: NixOS cannot be put into existing partitions yet: choose disk by disk"},
		{Needs{Family: "nixos"}, "way: NixOS cannot be put into existing partitions yet: choose disk by disk"},
		{Needs{OS: "talos", Family: "talos"}, "way: Talos cannot be put into existing partitions yet: choose disk by disk"},
		{Needs{OS: "freebsd-15.0", Family: "freebsd"}, "way: FreeBSD cannot be put into existing partitions yet: choose disk by disk"},
		{Needs{OS: "archlinux", Family: "image"}, "way: Arch Linux cannot be put into existing partitions yet: choose disk by disk"},
		{Needs{OS: "cachyos-server", Family: "image"}, "way: CachyOS cannot be put into existing partitions yet: choose disk by disk"},
		{Needs{Family: "plan9"}, "way: plan9 cannot be put into existing partitions yet: choose disk by disk"},
		{Needs{OS: "debian-13", Family: "image"}, ""},
		{Needs{}, ""},
	} {
		d, p := s.DecideFor(Wish{Way: WayKeep}, c.n)
		if got := problems(p); got != c.want || (d == nil) != (c.want != "") {
			t.Errorf("%+v: %s", c.n, got)
		}
		if d, p := s.DecideFor(Wish{Way: WayErase}, c.n); d == nil {
			t.Errorf("%+v: erasing everything: %s", c.n, problems(p))
		}
	}
	for _, c := range []struct {
		n    Needs
		keep bool
		want string
	}{
		{Needs{Unpacked: 2e9}, true, "room: The old system's files stay in the root, and the new system needs 3.1 GB of its room; 40 GB are free"},
		{Needs{Unpacked: 41e9}, true, "room: The old system's files stay in the root, and the new system needs 42 GB of its room: only 40 GB are free, and the installer refuses that"},
		{Needs{Unpacked: 41e9}, false, "room: The old root has 43 GB, and the new system needs 82 GB: the installer refuses that"},
		{Needs{Unpacked: 2e9}, false, ""},
	} {
		_, p := s.DecideFor(Wish{Way: WayKeep, Keep: &KeepWish{KeepRoot: c.keep}}, c.n)
		got := ""
		for _, n := range p.Warnings {
			if n.Code == WarnRoom {
				got = n.Code + ": " + n.Text
			}
		}
		if got != c.want {
			t.Errorf("%+v: %s\nnot: %s", c.n, got, c.want)
		}
	}
}

// TestKeepProblems: where the data cannot be kept, and the words for it.
func TestKeepProblems(t *testing.T) {
	another := `[devices]
dev sdc size=1000215216 vpd=V3
dev sdc1 size=900000000 parent=sdc part=1 start=2048
[signatures]
sig sdc table=gpt tableid=cccccccc-2222-4333-8444-555555555555
sig sdc1 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001 scheme=gpt part=cccccccc-0000-4000-8000-000000000001
[systems]
system sdc1 id=ubuntu version_id=24.04 name=Ubuntu host=old
fstab UUID=cccccccc-0000-4000-8000-000000000001 / ext4 defaults
`
	for name, c := range map[string]struct {
		base  string
		pairs []string
		wish  func(s *Survey) KeepWish
		want  string
	}{
		"no system": {"[devices]\ndev sda size=1000 vpd=V1\n[signatures]\nsig sda type=xfs uuid=x", nil, nil, "way: no old system was found"},
		"a root that is none": {together, nil, func(s *Survey) KeepWish { return KeepWish{Root: thingNamed(t, s, "data/pg").Key} },
			"keep.root: no old system was found on data/pg"},
		"an unknown root": {together, nil, func(s *Survey) KeepWish { return KeepWish{Root: "nothing"} },
			`keep.root: nothing on the server has the key "nothing"`},
		"a disk of the group is missing": {keepOn, []string{"4000000000000 0 data", "4000000000000 1 data", "pv bbbbbb-pv sssss1 a-- /dev/sdb\n", "", "dev sdb size=7814037168 rotational=1 vendor=ATA model=EXAMPLE-HDD wwid=naa.5000cca0000000b2 vpd=V1G0BBBB\n", "", "sig sdb type=LVM2_member uuid=bbbbbb-pv\n", "", "slaves=sda,sdb", "slaves=sda", "dev dm-3 size=195312500 slaves=sdb virtual=1 dm=data-vm1 dmuuid=LVM-sssss1lv0004\ndev dm-4 size=195312500 slaves=sdb virtual=1 dm=data-vm2 dmuuid=LVM-sssss1lv0005\n", ""}, nil,
			`way: 1 of 2 disks of "data" is missing`},
		"no EFI system partition": {keepOn, []string{"sig nvme0n1p1 type=vfat", "sig nvme0n1p1 type=ext4", "parttype=c12a7328-f81f-11d2-ba4b-00a0c93ec93b", "", "fstab UUID=AAAA-0001 /boot/efi vfat umask=0077\n", ""}, nil,
			"way: the server starts with UEFI, and no EFI system partition was found: the new system could not start without other partitions"},
		"an encrypted root": {together, []string{"sig sda3 type=LVM2_member uuid=pv1", "sig sda3 type=crypto_LUKS uuid=eeeeeeee-0000-4000-8000-000000000001",
			"dev dm-0 dev=254:0 size=83886080 slaves=sda3 virtual=1 dm=data-root dmuuid=LVM-g1lv1", "dev dm-0 dev=254:0 size=83886080 slaves=sda3 virtual=1 dm=data-root dmuuid=CRYPT-LUKS2-eeeeeeee000040008000000000000001-data-root"}, nil,
			"way: the old root is encrypted: ump cannot replace such a system and keep the rest yet. Choose disk by disk"},
		"a root on zfs": {together, []string{"sig dm-0 type=ext4", "sig dm-0 type=f2fs"}, nil,
			"way: the old root is on f2fs: ump replaces a system on ext4, xfs or btrfs only. Choose disk by disk"},
		"an encrypted /boot": {together, []string{"fstab UUID=aaaaaaaa-0000-4000-8000-00000000000a /boot ext4", "fstab /dev/mapper/safe /boot ext4", "fstab /dev/mapper/safe /srv/safe ext4 defaults\n", ""}, nil,
			"way: the old /boot (safe) is encrypted: ump cannot replace such a system and keep the rest"},
		"/boot in two places": {together, []string{"/dev/data/var /var ext4", "UUID=aaaaaaaa-0000-4000-8000-00000000000a /srv/boot ext4"}, nil,
			"way: the old fstab has /boot twice, or sda2 on V1 in another place as well: it cannot be formatted"},
		"the EFI system partition is an ext4": {together, []string{"UUID=AAAA-0001 /boot/efi vfat", "UUID=bbbbbbbb-0000-4000-8000-000000000002 /boot/efi ext4", "fstab /dev/data/var /var ext4 defaults\n", ""}, nil,
			"way: the old system has data/var at /boot/efi, which is no EFI system partition"},
		"a name that fits two": {together, []string{"sig dm-1 type=ext4", "sig dm-1 label=pg type=ext4", "sig dm-2 type=xfs", "sig dm-2 label=pg type=xfs", "fstab UUID=bbbbbbbb-0000-4000-8000-000000000003 /srv/pg", "fstab LABEL=pg /srv/pg"}, nil,
			"way: the old fstab's name for /srv/pg fits several partitions or volumes: the installer does not guess which one is meant. Name it by its UUID there"},
		"the EFI system partition is to be formatted": {together, nil, func(s *Survey) KeepWish { return KeepWish{Format: []string{thingNamed(t, s, "sda1").Key}} },
			"keep.format[0]: sda1 on V1 is an EFI system partition, which ump never formats"},
		"the root is to be formatted": {together, nil, func(s *Survey) KeepWish { return KeepWish{Format: []string{thingNamed(t, s, "data/root").Key}} },
			"keep.format[0]: data/root is the old root: it is formatted unless its files are kept"},
		"an encrypted volume is to be formatted": {together, nil, func(s *Survey) KeepWish {
			return KeepWish{Format: []string{thingNamed(t, s, "safe").Key, thingNamed(t, s, "sda5").Key}}
		}, "keep.format[0]: safe is encrypted or not active: ump does not format it\nkeep.format[1]: sda5 on V1 is encrypted or not active: ump does not format it"},
		"a volume twice": {together, nil, func(s *Survey) KeepWish {
			k := thingNamed(t, s, "data/pg").Key
			return KeepWish{Format: []string{k, k, "nothing"}}
		}, "keep.format[1]: data/pg is named twice\n" + `keep.format[2]: nothing on the server has the key "nothing"`},
		"a volume that the old system does not mount": {keepOn, nil, func(s *Survey) KeepWish { return KeepWish{Format: []string{thingNamed(t, s, "data/media").Key}} },
			"keep.format[0]: the old system does not mount data/media: ump formats only what it mounts"},
		"BIOS, and no place for the boot loader": {"[about]\nformat 1\nmode running\nuid 0\narch x86_64\nfirmware bios\nboot b\ntools blkid lvs\n" + together, nil, nil,
			"way: the server starts with BIOS, and V1 has no place for the boot loader: it takes another partition table. Choose disk by disk"},
		"BIOS on arm64": {"[about]\nformat 1\nmode running\nuid 0\narch aarch64\nfirmware bios\nboot b\ntools blkid lvs\n" + together, nil, nil,
			"way: the server does not start with UEFI: a new system for arm64 could not be started"},
		"the root's own file system at two places": {together, []string{"/dev/data/var /var ext4", "/dev/data/root /srv/more ext4"}, nil,
			"way: the old fstab has the root's own file system at /srv/more as well: ump does not replace such a system"},
		"a USB disk": {together, []string{"dev sda size=7814037168 vpd=V1", "dev sda size=7814037168 usb=1 vpd=V1"}, func(s *Survey) KeepWish { return KeepWish{Root: thingNamed(t, s, "data/root").Key} },
			"way: V1 is a USB disk: ump does not write to it"},
	} {
		t.Run(name, func(t *testing.T) {
			s := server(t, FromRunning, c.base, c.pairs...)
			w := KeepWish{}
			if c.wish != nil {
				w = c.wish(s)
			}
			d, p := s.Decide(Wish{Way: WayKeep, Keep: &w})
			if got := problems(p); got != c.want || d != nil {
				t.Errorf("the problems are\n%s\nnot\n%s\n%s", got, c.want, show(s))
			}
		})
	}

	// two systems, which only a rescue system sees
	s := server(t, FromRescue, together, append(slices.Clone(unmounted), "", another)...)
	if d, p := s.Decide(Wish{Way: WayKeep}); d != nil || problems(p) != "keep.root: two old systems: pick the one to replace" {
		t.Errorf("two systems: %s", problems(p))
	}
	d, p := keeps(t, s, KeepWish{Root: thingNamed(t, s, "data/root").Key})
	if got := warnings(p); d.Keep.Root.Name != "data/root" || !strings.Contains(got, "old-system: Another old system stays on sdc1 on V3 (Ubuntu 24.04). The server may start that one") {
		t.Errorf("one of two: %s\n%s", d.Keep.Root.Name, got)
	}
	// a copy of the old root, whose fstab names the one it was made of
	s = server(t, FromRescue, together, append(slices.Clone(unmounted), "", strings.Replace(another, "UUID=cccccccc-0000-4000-8000-000000000001 / ext4", "/dev/mapper/data-root / ext4", 1))...)
	if d, _ = keeps(t, s, KeepWish{}); d.Keep.Root.Name != "data/root" {
		t.Errorf("beside a copy: %s", d.Keep.Root.Name)
	}

	s = server(t, FromRunning, together)
	for _, c := range []struct {
		w    Wish
		want string
	}{
		{Wish{Way: WayKeep, Volumes: []string{"x"}}, "disks: uses of single disks belong to the way disks, and volumes to erase to the way erase"},
		{Wish{Way: WayErase, Keep: &KeepWish{}}, "keep: an old root and volumes to format belong to the way keep"},
	} {
		if d, p := s.Decide(c.w); d != nil || problems(p) != c.want {
			t.Errorf("%+v: %s", c.w, problems(p))
		}
	}
	// what the look could not read
	for text, want := range map[string]string{
		"[about]\nformat 1\nmode running\nuid 0\narch x86_64\nfirmware uefi\nboot b\ntools blkid\n" + edit(t, together, "system - id=debian version_id=12 name=Debian\\040GNU/Linux host=db-01\n", ""): "no old system was found",
		"[about]\nformat 1\nmode running\nuid 1000\n[devices]\ndev sda size=1000": "not looked at: the login is not root and has no sudo",
	} {
		_, p := look(t, FromRunning, bySection(text)).Decide(Wish{Way: WayKeep})
		if got := problems(p); !strings.Contains(got, want) {
			t.Errorf("%s\nnot: %s", got, want)
		}
	}
}

// TestKeepCheck: the same table as for the other ways, for what this one
// replaces.
func TestKeepCheck(t *testing.T) {
	begun := &Written{Places: []Identity{{IDVolume, "lv1"}, {IDPartition, "aaaaaaaa-0000-4000-8000-000000000002"}}}
	for name, c := range map[string]struct {
		wish func(s *Survey) KeepWish
		now  []string
		half *Written
		want string
	}{
		"nothing changed": {nil, nil, nil, ""},
		"the old root holds something else": {nil, []string{"sig dm-0 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001", "sig dm-0 type=xfs uuid=ffffffff-0000-4000-8000-000000000001", "fstab /dev/mapper/data-root / ext4", "fstab /dev/mapper/data-root / xfs"}, nil,
			"other-contents: data/root holds something else than when this was decided: xfs; it was ext4"},
		"the old root was formatted by an earlier attempt": {nil, []string{"sig dm-0 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001", "sig dm-0 type=ext4 uuid=ffffffff-0000-4000-8000-000000000001",
			"sig sda2 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a", "sig sda2 type=ext4 uuid=ffffffff-0000-4000-8000-000000000002", "fstab UUID=aaaaaaaa-0000-4000-8000-00000000000a /boot", "fstab UUID=ffffffff-0000-4000-8000-000000000002 /boot"}, begun, ""},
		"the same, and nobody said so": {nil, []string{"sig sda2 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a", "sig sda2 type=ext4 uuid=ffffffff-0000-4000-8000-000000000002"}, nil,
			"other-contents: sda2 holds something else than when this was decided: ext4; it was ext4"},
		"the old root is gone": {nil, []string{"lv g1 lv1 42949672960 linear ~ ~ root ~ /dev/sda3(0)\n", "", "dev dm-0 dev=254:0 size=83886080 slaves=sda3 virtual=1 dm=data-root dmuuid=LVM-g1lv1\n", "", "sig dm-0 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001\n", "", "system dm-0 id", "system sda2 id", "key safe dm-0\n", "", "crypt safe UUID=aaaaaaaa-0000-4000-8000-00000000000c /etc/keys/safe.key ~\n", ""}, nil,
			"missing: data/root was to be replaced, and it is not there"},
		"the old root grew": {nil, []string{"", "[unmounted]\nsuper dm-0 blocks=10485760 free=2000000 block=4096 meta=0"}, nil,
			"grew: data/root holds 35 GB now; it was 3.1 GB"},
		"the old root grew, and its files are kept": {func(*Survey) KeepWish { return KeepWish{KeepRoot: true} }, []string{"", "[unmounted]\nsuper dm-0 blocks=10485760 free=2000000 block=4096 meta=0"}, nil, ""},
		"data came onto the old root": {nil, []string{"", "[folders]\nfolder /var/lib/mysql 5000000"}, nil,
			"new-thing: /var/lib/mysql (5.1 GB) on data/root is new. It would be lost"},
		"a volume that stays is gone": {nil, []string{"lv g1 lv3 42949672960 linear ~ ~ pg ~ /dev/sda3(20480)\n", "", "dev dm-2 dev=254:2 size=83886080 slaves=sda3 virtual=1 dm=data-pg dmuuid=LVM-g1lv3\n", "", "sig dm-2 type=xfs uuid=bbbbbbbb-0000-4000-8000-000000000003\n", ""}, nil,
			"missing: data/pg was to stay, and it is not there"},
		"a volume more":              {nil, []string{"", "[devices]\ndev dm-9 size=2000000 slaves=sda3 virtual=1 dm=data-new dmuuid=LVM-g1lv9\n[volumes]\nlv g1 lv9 1024000000 linear ~ ~ new ~ /dev/sda3(90480)\n[signatures]\nsig dm-9 type=ext4 uuid=dddddddd-0000-4000-8000-000000000009"}, nil, ""},
		"the disk has another table": {nil, []string{"tableid=aaaaaaaa-2222-4333-8444-555555555555", "tableid=ffffffff-2222-4333-8444-555555555555"}, nil, ""},
		"what is formatted as well holds more": {func(s *Survey) KeepWish { return KeepWish{Format: []string{thingNamed(t, s, "data/var").Key}} },
			[]string{"sig dm-1 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000002", "sig dm-1 type=btrfs uuid=bbbbbbbb-0000-4000-8000-0000000000f2"}, nil,
			"other-contents: data/var holds something else than when this was decided: btrfs; it was ext4"},
	} {
		t.Run(name, func(t *testing.T) {
			s := server(t, FromRunning, together)
			w := KeepWish{}
			if c.wish != nil {
				w = c.wish(s)
			}
			d, _ := keeps(t, s, w)
			now := server(t, FromRescue, together, append(slices.Clone(unmounted), c.now...)...)
			if got := differences(d.Check(now, c.half)); got != c.want {
				t.Errorf("the differences are\n%s\nnot\n%s\nin\n%s", got, c.want, show(now))
			}
		})
	}
}

// TestKeepAstray: what lies in a file may lie in one on the old root, so
// nobody promises that it stays.
func TestKeepAstray(t *testing.T) {
	const files = `
[devices]
dev dm-8 dev=254:8 size=2000000 virtual=1 dm=secret dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000f-secret
dev dm-9 dev=254:9 size=4000000 virtual=1 dm=swapfile dmuuid=CRYPT-PLAIN-swapfile
[mounts]
mount 254:8 ext4 / /srv/secret /dev/mapper/secret -
[signatures]
sig dm-8 type=ext4 uuid=ffffffff-0000-4000-8000-000000000001
sig dm-9 type=swap uuid=ffffffff-0000-4000-8000-000000000002
[systems]
fstab /dev/mapper/secret /srv/secret ext4 defaults
`
	s := server(t, FromRunning, together, "", files)
	for _, w := range []KeepWish{{}, {KeepRoot: true}} {
		d, p := keeps(t, s, w)
		it := itemNamed(t, d.Gone, "secret")
		if it.Disks != nil || it.At != "" || !strings.HasSuffix(it.Text, "; where it lies is not known: it is lost if that is replaced or formatted") {
			t.Errorf("%+v: the container is %+v", w, it)
		}
		if strings.Contains(mountsOf(d), "/srv/secret") || strings.Contains(itemNames(d.Stays), "secret") || !d.Loses() {
			t.Errorf("%+v: the container counts as one that stays: %s\n%s", w, itemNames(d.Stays), mountsOf(d))
		}
		got := warnings(p)
		for _, want := range []string{"not-mounted: the old system has secret at /srv/secret, and nobody can tell where that lies: whether the new system mounts it is not checked",
			"disk: Nobody can tell where secret lies: it is lost if that is replaced or formatted"} {
			if strings.Count(got, want) != 1 {
				t.Errorf("%+v: the warnings are\n%s\nwithout\n%s", w, got, want)
			}
		}
		if strings.Contains(got, "swapfile") {
			t.Errorf("%+v: the swap is warned about:\n%s", w, got)
		}
		for name, now := range map[string]*Survey{"the same server": s, "the rescue system has none of it": server(t, FromRescue, together, unmounted...)} {
			if got := differences(d.Check(now, nil)); got != "" {
				t.Errorf("%+v: %s: %s", w, name, got)
			}
		}
		if got := differences(d.After(server(t, FromRescue, together, unmounted...))); got != "" {
			t.Errorf("%+v: after the installation: %s", w, got)
		}
		// something else is in it by now
		other := server(t, FromRunning, together, "", strings.Replace(files, "type=ext4 uuid=ffffffff", "type=xfs uuid=eeeeeeee", 1))
		if got := differences(d.Check(other, nil)); got != "other-contents: secret holds something else than when this was decided: xfs; it was ext4" {
			t.Errorf("%+v: other contents: %s", w, got)
		}
	}

	// nobody knew of it when it was decided
	d, _ := keeps(t, server(t, FromRunning, together), KeepWish{})
	if got := differences(d.Check(s, nil)); got != "new-thing: secret (1 GB) is new, and nobody can tell where it lies. It may be lost" {
		t.Errorf("a new one: %s", got)
	}

	// something that stays needs a volume that lies nowhere
	journal := edit(t, together, "sig dm-1 type=ext4", "sig dm-1 journal=ffffffff-0000-4000-8000-000000000003 type=ext4")
	const log = "[devices]\ndev dm-7 size=200000 virtual=1 dm=log dmuuid=CRYPT-PLAIN-log\n[signatures]\nsig dm-7 type=jbd uuid=ffffffff-0000-4000-8000-000000000003"
	s = server(t, FromRunning, journal, "", log)
	if d, p := s.Decide(Wish{Way: WayKeep}); d != nil || problems(p) != "way: data/var needs its journal, and nobody can tell where that lies: it may be lost" {
		t.Errorf("the journal: %s", problems(p))
	}
	d, _ = keeps(t, server(t, FromRunning, journal), KeepWish{})
	if got := differences(d.Check(s, nil)); !strings.Contains(got, "needs: data/var needs its journal, and nobody can tell where that lies: it may be lost") {
		t.Errorf("the journal is new: %s", got)
	}
}

// TestKeepAfter: what the new system that answered has of what was to stay.
func TestKeepAfter(t *testing.T) {
	d, _ := keeps(t, server(t, FromRunning, together), KeepWish{})
	ready := []string{"bbbbbbbb-0000-4000-8000-000000000001", newRoot, "aaaaaaaa-0000-4000-8000-00000000000a", "99999999-0000-4000-8000-0000000000bb",
		"/ /var /dev/mapper/data-var -", "/ /var.old /dev/mapper/data-var -", "fstab /dev/data/var /var ", "fstab /dev/data/var /var.old ", "version_id=12", "version_id=13",
		"[signatures]", "mount 8:1 vfat / /boot/efi /dev/sda1 -\n[signatures]"}
	for name, c := range map[string]struct {
		now  []string
		mode string
		want string
	}{
		"everything is there": {nil, FromRunning, ""},
		"a volume is not mounted": {[]string{"mount 254:2 xfs / /srv/pg /dev/mapper/data-pg -\n", ""}, FromRunning,
			"not-mounted: data/pg is there and unchanged, but not mounted at /srv/pg"},
		"the rescue system mounts nothing": {[]string{"mount 254:2 xfs / /srv/pg /dev/mapper/data-pg -\n", "", "system - id", "system dm-0 id"}, FromRescue, ""},
		"a volume is gone": {[]string{"mount 254:2 xfs / /srv/pg /dev/mapper/data-pg -\n", "", "uuid=bbbbbbbb-0000-4000-8000-000000000003", "uuid=ffffffff-0000-4000-8000-000000000003",
			"lv g1 lv3 ", "lv g1 lv7 ", "LVM-g1lv3", "LVM-g1lv7"}, FromRunning, "missing: data/pg was to stay, and it is not there"},
	} {
		t.Run(name, func(t *testing.T) {
			now := server(t, c.mode, together, append(slices.Clone(ready), c.now...)...)
			if got := differences(d.After(now)); got != c.want {
				t.Errorf("the differences are\n%s\nnot\n%s\nin\n%s", got, c.want, show(now))
			}
		})
	}
}

// TestKeepDecisionRead: a decision of the way keep that somebody changed.
func TestKeepDecisionRead(t *testing.T) {
	s := server(t, FromRunning, together)
	d, _ := keeps(t, s, KeepWish{Format: []string{thingNamed(t, s, "data/pg").Key}})
	text, _ := json.Marshal(d)
	for name, c := range map[string]struct {
		change func(d *Decision)
		want   string
	}{
		"another way":                  {func(d *Decision) { d.Way = WayErase }, "do not belong together"},
		"a disk that is erased":        {func(d *Decision) { d.Write[0].Use = UseErase }, "use is none of its way"},
		"another root":                 {func(d *Decision) { d.Keep.Root = d.Stays[0] }, "keep.root"},
		"a root that is not listed":    {func(d *Decision) { d.Gone = d.Gone[:1] }, "keep."},
		"the files of the root stay":   {func(d *Decision) { d.Keep.KeepRoot = true }, "keep.root is not in the list where it belongs"},
		"a subvolume of an ext4":       {func(d *Decision) { d.Keep.Subvol = "@" }, "keep.subvol"},
		"a format that stays":          {func(d *Decision) { d.Keep.Format = append(d.Keep.Format, d.Stays[0]) }, "keep.format[1]"},
		"a format without a place":     {func(d *Decision) { d.Keep.Format[0].At = "" }, "keep.format[0]"},
		"a mount of nothing":           {func(d *Decision) { d.Keep.Mounts[0].ID.Value = "x" }, "keep.mounts[0] is nothing that stays"},
		"a mount at no place":          {func(d *Decision) { d.Keep.Mounts[0].At = "srv" }, "keep.mounts[0]"},
		"a mount that needs something": {func(d *Decision) { d.Keep.Mounts[0].Needs = "luck" }, "keep.mounts[0]"},
		"an identity of a disk":        {func(d *Decision) { d.Keep.Mounts[0].ID.Kind = IDSerialVPD }, "keep.mounts[0].id"},
	} {
		var x Decision
		if err := json.Unmarshal(text, &x); err != nil {
			t.Fatal(err)
		}
		c.change(&x)
		if err := x.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// every part of it counts for the hash
	seen := map[string]string{d.Hash(): "nothing"}
	for name, change := range map[string]func(d *Decision){
		"the root's files": func(d *Decision) { d.Keep.KeepRoot = true },
		"the subvolume":    func(d *Decision) { d.Keep.Subvol = "@" },
		"a format less":    func(d *Decision) { d.Keep.Format = nil },
		"a mount less":     func(d *Decision) { d.Keep.Mounts = d.Keep.Mounts[1:] },
		"another place":    func(d *Decision) { d.Keep.Mounts[0].At = "/srv/x" },
		"another need":     func(d *Decision) { d.Keep.Mounts[0].Needs = NeedsUnlock },
	} {
		var x Decision
		if err := json.Unmarshal(text, &x); err != nil {
			t.Fatal(err)
		}
		change(&x)
		if was := seen[x.Hash()]; was != "" {
			t.Errorf("%s has the hash of %s", name, was)
		}
		seen[x.Hash()] = name
	}
}

// TestKeepPlanRead: what is no plan, and what a plan of a later installer
// has that this version does not know.
func TestKeepPlanRead(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for name, c := range map[string][2]string{
		"nothing":         {"", "no JSON"},
		"a list":          {"[]", "no JSON"},
		"null":            {"null", "no JSON"},
		"no hash":         {`{"version":1}`, "no hash"},
		"a hash of words": {`{"version":1,"hash":"; rm -rf /"}`, "no hash"},
		"another shape":   {`{"version":1,"hash":"` + hash + `","format":{}}`, "cannot be read"},
		"too long":        {`{"version":1,"hash":"` + hash + `","lost":"` + strings.Repeat("x", MaxKeepPlan) + `"}`, "over 131072 bytes"},
	} {
		if _, err := ParseKeepPlan([]byte(c[0])); err == nil || !strings.Contains(err.Error(), c[1]) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d, _ := keeps(t, server(t, FromRunning, together), KeepWish{})
	now := server(t, FromRescue, together)
	for text, want := range map[string]string{
		`{"version":2,"hash":"x"}`:                                          "plan: the installer plans something this ump does not know (version 2): nothing was written",
		`{"hash":"` + hash + `"}`:                                           "plan: the installer plans something this ump does not know (version ): nothing was written",
		`{"version":1,"hash":"` + hash + `","erase":["/dev/sda"]}`:          "plan: the installer plans something this ump does not know (erase): nothing was written",
		`{"version":1,"hash":"` + hash + `","boot":{"nvram":true}}`:         "plan: the installer plans something this ump does not know (boot.nvram): nothing was written",
		`{"version":1,"hash":"` + hash + `","format":[{"how":"wipe"}]}`:     `plan: the installer plans something this ump does not know (format.how "wipe"): nothing was written`,
		`{"version":1,"refused":"no old system is found"}`:                  "plan: the installer made no plan: nothing was written",
		`{"version":1,"hash":"` + hash + `","a":1,"b":1,"c":1,"d":1,"e":1}`: "plan: the installer plans something this ump does not know (a, b, c and 2 more): nothing was written",
	} {
		if got := differences(d.Covers(now, parsePlan(t, []byte(text)))); got != want {
			t.Errorf("%s\n%s\nnot\n%s", text, got, want)
		}
	}
	other := decided(t, server(t, FromRunning, together), "")
	if got := differences(other.Covers(now, parsePlan(t, []byte(`{"version":1,"hash":"`+hash+`"}`)))); got != "plan: the installer plans to keep the data, and the decision is another one" {
		t.Errorf("a decision of another way: %s", got)
	}
}

// TestReplaced: how the installer is told which root it replaces, and what
// stays of each thing that it formats.
func TestReplaced(t *testing.T) {
	s := server(t, FromRunning, together)
	now := server(t, FromRescue, together, unmounted...)
	places := func(r Replaced) string {
		var out []string
		for _, i := range r.Places {
			out = append(out, i.Kind+"="+i.Value)
		}
		return strings.Join(out, " ")
	}
	const boot = "part=aaaaaaaa-0000-4000-8000-000000000002 start=d9b090fdf54:1050624"
	pg := thingNamed(t, s, "data/pg").Key
	for _, c := range []struct {
		name   string
		wish   KeepWish
		change []string
		half   *Written
		root   string
		places string
	}{
		{"as it is", KeepWish{}, nil, nil, "UUID=bbbbbbbb-0000-4000-8000-000000000001", "lv=lv1 " + boot},
		{"another volume", KeepWish{Format: []string{pg}}, nil, nil, "UUID=bbbbbbbb-0000-4000-8000-000000000001", "lv=lv1 " + boot + " lv=lv3"},
		{"beside the old system", KeepWish{KeepRoot: true}, nil, nil, "UUID=bbbbbbbb-0000-4000-8000-000000000001", boot},
		{"formatted by an attempt that failed", KeepWish{}, []string{"sig dm-0 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001", "sig dm-0 type=ext4 uuid=" + newRoot, "system dm-0 id=debian version_id=12 name=Debian\\040GNU/Linux host=db-01\n", ""},
			&Written{Places: []Identity{{IDVolume, "lv1"}}}, "UUID=" + newRoot, "lv=lv1 " + boot},
		{"its UUID there twice", KeepWish{}, []string{"sig dm-1 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000002", "sig dm-1 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001"}, nil, "/dev/mapper/data-root", "lv=lv1 " + boot},
	} {
		d, _ := keeps(t, s, c.wish)
		at := now
		if c.change != nil {
			at = server(t, FromRescue, together, append(slices.Clone(unmounted), c.change...)...)
		}
		r, ok := d.Replaced(at, c.half)
		if !ok || r.Root != c.root || places(r) != c.places {
			t.Errorf("%s: %v, %s, %s", c.name, ok, r.Root, places(r))
		}
	}

	// nothing is found without the root, and for another way
	d, _ := keeps(t, s, KeepWish{})
	if r, ok := d.Replaced(&Survey{Format: s.Format, Machine: s.Machine, From: FromRescue}, nil); ok || r.Root != "" {
		t.Errorf("without the root: %+v", r)
	}
	other, p := s.Decide(Wish{Way: WayErase})
	if other == nil {
		t.Fatal(problems(p))
	}
	if r, ok := other.Replaced(now, nil); ok {
		t.Errorf("another way: %+v", r)
	}
}

// copied is together with a second volume that has the contents of the old
// root: one of them is a snapshot of the other. root and other are what
// device-mapper, LVM and the kernel call each.
func copied(text, root, other string) string {
	r, o := strings.Fields(root), strings.Fields(other) // NAME UUID DM-NUMBER ORIGIN
	dev := func(v []string) string {
		return "dev dm-" + v[2] + " dev=254:" + v[2] + " size=83886080 slaves=sda3 virtual=1 dm=data-" + v[0] + " dmuuid=LVM-g1" + v[1] + "\n"
	}
	lv := func(v []string, at string) string {
		return "lv g1 " + v[1] + " 42949672960 linear ~ " + v[3] + " " + v[0] + " ~ /dev/sda3(" + at + ")\n"
	}
	sig := func(v []string) string {
		return "sig dm-" + v[2] + " type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001\n"
	}
	first, second := r, o
	if o[2] < r[2] {
		first, second = o, r
	}
	return strings.NewReplacer(
		"dev dm-0 dev=254:0 size=83886080 slaves=sda3 virtual=1 dm=data-root dmuuid=LVM-g1lv1\n", dev(first)+dev(second),
		"sig dm-0 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001\n", sig(first)+sig(second),
		"lv g1 lv1 42949672960 linear ~ ~ root ~ /dev/sda3(0)\n", lv(r, "0")+lv(o, "60480"),
		"mount 254:0 ", "mount 254:"+r[2]+" ", "system dm-0 ", "system dm-"+r[2]+" ", "key safe dm-0\n", "key safe dm-"+r[2]+"\n",
	).Replace(text)
}

// planText is the installer's plan for together, with the new root on dev,
// which holds the file system uuid.
func planText(dev, uuid string) string {
	return `{"version": 1, "hash": "` + strings.Repeat("a", 64) + `", "options": {"root": "", "keep_root": false, "format": []},
		"root": {"device": "` + dev + `", "subvolume": "", "filesystem": "ext4", "was": "ext4", "uuid": "` + uuid + `"},
		"boot": {"esp": "/dev/sda1", "boot": "/dev/sda2", "bios_disks": [], "bios_optional": [], "disk": "/dev/sda", "disks": ["/dev/sda"]},
		"format": [{"device": "` + dev + `", "filesystem": "ext4", "mountpoint": "/", "how": "mkfs", "uuid": "` + uuid + `"},
			{"device": "/dev/sda2", "filesystem": "ext4", "mountpoint": "/boot", "how": "mkfs", "uuid": "aaaaaaaa-0000-4000-8000-00000000000a"}],
		"keep": [{"device": "/dev/sda1", "mountpoint": "/boot/efi", "uuid": "AAAA-0001"}, {"device": "/dev/mapper/data-pg", "mountpoint": "/srv/pg", "uuid": "bbbbbbbb-0000-4000-8000-000000000003"},
			{"device": "/dev/sda4", "mountpoint": "/srv/safe", "uuid": ""}, {"device": "/dev/sda5", "mountpoint": "/srv/vault", "uuid": ""}],
		"volatile": [{"device": "/dev/sda6", "name": "cswap", "how": "swap"}],
		"aside": [{"device": "/dev/mapper/data-var", "from": "/var", "mountpoint": "/var.old", "uuid": "bbbbbbbb-0000-4000-8000-000000000002", "how": "mounted"}]}`
}

func planOnto(t *testing.T, dev, uuid string) KeepPlan {
	t.Helper()
	return parsePlan(t, []byte(planText(dev, uuid)))
}

// TestKeepSnapshot: a volume and its snapshot hold the same file system.
// The old root is the one that was decided about, whichever of the two it
// is and the kernel finds first.
func TestKeepSnapshot(t *testing.T) {
	plan := func(dev string) KeepPlan { return planOnto(t, dev, "bbbbbbbb-0000-4000-8000-000000000001") }
	for name, c := range map[string]struct{ root, other, lv string }{
		"a snapshot of the root, before it":  {"root lv1 9 ~", "before lv8 0 root", "lv1"},
		"a snapshot of the root, after it":   {"root lv1 0 ~", "before lv8 9 root", "lv1"},
		"the root is a snapshot, and second": {"root lv8 9 broken", "broken lv1 0 ~", "lv8"},
		"the root is a snapshot, and first":  {"root lv8 0 broken", "broken lv1 9 ~", "lv8"},
	} {
		t.Run(name, func(t *testing.T) {
			other := "data/" + strings.Fields(c.other)[0]
			now := server(t, FromRescue, copied(edit(t, together, unmounted...), c.root, c.other))
			decided := map[string]*Survey{"with it": server(t, FromRunning, copied(together, c.root, c.other))}
			if c.lv == "lv1" {
				decided["before it was made"] = server(t, FromRunning, together)
			}
			for when, s := range decided {
				d, _ := keeps(t, s, KeepWish{})
				if got := itemNames(d.Gone); !strings.Contains(got, "data/root") || strings.Contains(got, other) {
					t.Errorf("%s: gone is %s", when, got)
				}
				if got := differences(d.Check(now, nil)); got != "" {
					t.Errorf("%s: the differences are\n%s", when, got)
				}
				r, ok := d.Replaced(now, nil)
				if !ok || r.Root != "/dev/mapper/data-root" || len(r.Places) != 3 || r.Places[0] != (Identity{IDVolume, c.lv}) { // and those of /boot
					t.Errorf("%s: replaced is %v, %+v", when, ok, r)
				}
				if got := differences(d.Covers(now, plan("/dev/mapper/data-root"))); got != "" {
					t.Errorf("%s: the plan for the root is not covered:\n%s", when, got)
				}
				want := "plan: the installer would replace the system on " + other + ", and the decision is about the one on data/root\n" +
					"plan: the installer would format " + other + " as the new root, and the decision gives up the one on data/root"
				if got := differences(d.Covers(now, plan("/dev/mapper/data-"+strings.Fields(c.other)[0]))); got != want {
					t.Errorf("%s: of the plan for the other one it says\n%s\nnot\n%s", when, got, want)
				}
			}
		})
	}

	// the root is gone, and its copy is no root
	d, _ := keeps(t, server(t, FromRunning, copied(together, "root lv1 9 ~", "before lv8 0 root")), KeepWish{})
	gone := server(t, FromRescue, copied(edit(t, together, unmounted...), "root lv1 9 ~", "before lv8 0 root"),
		"dev dm-9 dev=254:9 size=83886080 slaves=sda3 virtual=1 dm=data-root dmuuid=LVM-g1lv1\n", "", "sig dm-9 type=ext4 uuid=bbbbbbbb-0000-4000-8000-000000000001\n", "",
		"lv g1 lv1 42949672960 linear ~ ~ root ~ /dev/sda3(0)\n", "", "system dm-9 id", "system dm-0 id", "key safe dm-9\n", "key safe dm-0\n")
	if got := differences(d.Check(gone, nil)); !strings.Contains(got, "missing: data/root was to be replaced, and it is not there") {
		t.Errorf("without the root the differences are\n%s", got)
	}
	if r, ok := d.Replaced(gone, nil); ok {
		t.Errorf("without the root replaced is %+v", r)
	}

	// what stays locked has the UUID of the encryption alone
	locked := func(kind, name, lv string) Thing {
		return Thing{Key: name, Kind: kind, Name: name, Role: RoleClosed, Holds: "crypto_LUKS", Contents: []Identity{{IDVolume, lv}, {IDLUKS, "aaaaaaaa-0000-4000-8000-00000000000e"}}}
	}
	copy, vault := locked(KindSnapshot, "data/copy", "lv8"), locked(KindVolume, "data/vault", "lv5")
	s := &Survey{Things: []Thing{copy, vault}}
	mount := Mount{ID: Identity{IDVolume, "lv5"}, At: "/srv/vault", Needs: NeedsUnlock}
	of := &Decision{Way: WayKeep, Stays: []Item{{Kind: vault.Kind, Name: vault.Name, Contents: vault.Contents, Holds: vault.Holds}}, Keep: &Keep{Mounts: []Mount{mount}}}
	if t2 := of.compare(s, nil).mountOf(&mount); t2 == nil || t2.Key != vault.Key {
		t.Errorf("the locked volume is found as %+v", t2)
	}
}

// TestKeepCopyLast: a copy or a snapshot of the old root, made after the
// decision, is the last one of what the root held once that was formatted.
// It does not stand for the root: that is the volume that was decided about.
func TestKeepCopyLast(t *testing.T) {
	const old = "bbbbbbbb-0000-4000-8000-000000000001"
	d, _ := keeps(t, server(t, FromRunning, together), KeepWish{})
	begun := &Written{Places: []Identity{{IDVolume, "lv1"}, {IDPartition, "aaaaaaaa-0000-4000-8000-000000000002"}}}
	for name, c := range map[string]struct{ root, other, dm string }{
		"a copy, before it":      {"root lv1 9 ~", "safe2 lv8 0 ~", "dm-9"},
		"a copy, after it":       {"root lv1 0 ~", "safe2 lv8 9 ~", "dm-0"},
		"a snapshot, before it":  {"root lv1 9 ~", "safe2 lv8 0 root", "dm-9"},
		"a snapshot, after it":   {"root lv1 0 ~", "safe2 lv8 9 root", "dm-0"},
		"the copy has its place": {"safe2 lv1 0 ~", "root lv8 9 ~", "dm-0"},
	} {
		t.Run(name, func(t *testing.T) {
			text := copied(edit(t, together, unmounted...), c.root, c.other)
			now := server(t, FromRescue, text, "sig "+c.dm+" type=ext4 uuid="+old, "sig "+c.dm+" type=ext4 uuid="+newRoot)
			own, other := "data-"+strings.Fields(c.root)[0], "data-"+strings.Fields(c.other)[0]
			for half, want := range map[*Written]string{
				nil:   "other-contents: " + strings.Replace(own, "-", "/", 1) + " holds something else than when this was decided: ext4; it was ext4",
				begun: "",
			} {
				if got := differences(d.Check(now, half)); got != want {
					t.Errorf("begun %v: the differences are\n%s\nnot\n%s", half != nil, got, want)
				}
				if r, ok := d.Replaced(now, half); !ok || r.Root != "UUID="+newRoot || len(r.Places) != 3 || r.Places[0] != (Identity{IDVolume, "lv1"}) { // and those of /boot
					t.Errorf("begun %v: replaced is %v, %+v", half != nil, ok, r)
				}
			}
			got := differences(d.Covers(now, planOnto(t, "/dev/mapper/"+other, old)))
			if !strings.Contains(got, "as the new root, and the decision gives up the one on data/root") {
				t.Errorf("of the plan for the copy it says\n%s", got)
			}
		})
	}
}

// TestKeepElsewhere: a volume that is formatted as well was moved to another
// partition since the decision. It is the same one on a disk that the
// decision writes to, and nothing of a disk that the decision leaves alone
// is formatted.
func TestKeepElsewhere(t *testing.T) {
	const web = "eeeeeeee-0000-4000-8000-000000000001"
	disk := func(name, serial, dev, table string) string {
		return "[devices]\ndev " + name + " size=1000215216 vpd=" + serial + " dev=" + dev + "\n[signatures]\nsig " + name + " table=gpt tableid=eeeeeeee-2222-4333-8444-" + table + "\n"
	}
	part := func(name, of, n, start, dev, guid string) string {
		return "[devices]\ndev " + name + " size=20971520 parent=" + of + " part=" + n + " start=" + start + " dev=" + dev + "\n[signatures]\nsig " + name + " type=ext4 uuid=" + web + " scheme=gpt part=eeeeeeee-0000-4000-8000-" + guid + "\n"
	}
	twoDisks := together + disk("sdb", "V2", "8:16", "0000000000b0") + disk("sdc", "V3", "8:32", "0000000000c0")
	mounted := "[mounts]\nmount 8:17 ext4 / /srv/web /dev/sdb1 -\n[systems]\nfstab UUID=" + web + " /srv/web ext4 defaults\n"
	s := server(t, FromRunning, twoDisks+part("sdb1", "sdb", "1", "2048", "8:17", "0000000000b1")+mounted)
	d, _ := keeps(t, s, KeepWish{Format: []string{thingNamed(t, s, "sdb1").Key}})

	plan := func(dev string) KeepPlan {
		return parsePlan(t, []byte(strings.NewReplacer(
			`"format": [{`, `"format": [{"device": "`+dev+`", "filesystem": "ext4", "mountpoint": "/srv/web", "how": "mkfs", "uuid": "`+web+`"}, {`,
		).Replace(planText("/dev/mapper/data-root", "bbbbbbbb-0000-4000-8000-000000000001"))))
	}
	for name, c := range map[string]struct{ part, dev, want string }{
		"where it was":       {part("sdb1", "sdb", "1", "2048", "8:17", "0000000000b1"), "/dev/sdb1", ""},
		"on the same disk":   {part("sdb2", "sdb", "2", "40962048", "8:18", "0000000000b2"), "/dev/sdb2", ""},
		"on the other disk":  {part("sdc1", "sdc", "1", "2048", "8:33", "0000000000c1"), "/dev/sdc1", "plan: the installer would format sdc1 on V3, on a disk that the decision leaves alone"},
		"a copy of it stays": {part("sdb1", "sdb", "1", "2048", "8:17", "0000000000b1") + part("sdb2", "sdb", "2", "40962048", "8:18", "0000000000b2"), "/dev/sdb2", "plan: the installer would format sdb2 on V2 (at /srv/web), which the decision does not give up"},
	} {
		now := server(t, FromRescue, edit(t, twoDisks, unmounted...)+c.part+"[systems]\nfstab UUID="+web+" /srv/web ext4 defaults\n")
		if got := differences(d.Covers(now, plan(c.dev))); got != c.want {
			t.Errorf("%s: the differences are\n%s\nnot\n%s\n%s", name, got, c.want, show(now))
		}
	}
}

// TestCoversLoader: a decision whose EFI system partition is nothing that
// stays, which Validate refuses, covers no boot loader.
func TestCoversLoader(t *testing.T) {
	for _, c := range accepted(t) {
		if !c.efi {
			continue
		}
		s := c.look(t, FromRescue, true)
		d, _ := s.Decide(c.wish(t, s))
		if d == nil {
			continue
		}
		i := slices.IndexFunc(d.Keep.Mounts, func(m Mount) bool { return m.At == espAt })
		if i < 0 {
			continue
		}
		p := parsePlan(t, c.plan)
		if got := differences(d.Covers(s, p)); got != "" {
			continue
		}
		d.Keep.Mounts[i].ID.Value = "nothing"
		if got := differences(d.Covers(s, p)); !strings.Contains(got, "which is not the EFI system partition of the decision") {
			t.Errorf("%s: the differences are\n%s", c.name, got)
		}
		if d.Validate() == nil {
			t.Errorf("%s: Validate takes the decision", c.name)
		}
		return
	}
	t.Error("no case has an EFI system partition")
}

// TestNoKeep: the systems that cannot replace another one in its partitions.
func TestNoKeep(t *testing.T) {
	for os, want := range map[string]string{"ubuntu-26.04": "", "debian-13": "", "nixos-25.11": "NixOS", "talos-1.12": "Talos", "freebsd-15.1": "FreeBSD", "archlinux": "Arch Linux", "cachyos": "CachyOS"} {
		if want != "" {
			want += " cannot be put into existing partitions yet: choose disk by disk"
		}
		if got := (Needs{OS: os}).NoKeep(); got != want {
			t.Errorf("%s: %q", os, got)
		}
	}
}
