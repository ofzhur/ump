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

// output writes a look as the script does. The text has "[SECTION]" lines
// and records whose fields are separated by blanks; "~" is an empty field.
// The section about is added when the text has none.
func output(mode, text string) []byte {
	var b strings.Builder
	if !strings.Contains(text, "[about]") {
		fmt.Fprintf(&b, "%s about\nformat\t1\nmode\t%s\nuid\t0\narch\tx86_64\nfirmware\tuefi\nboot\tb\nuptime\t100\nnow\t1000000\n"+
			"machine\ntools\tblkid\tlvs\tmdadm\tbtrfs\tdumpe2fs\txfs_db\n", testMarker, mode)
	}
	end := "ok"
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 0:
		case len(f) == 1 && strings.HasPrefix(f[0], "["):
			if f[0] == "[limit]" {
				end = "limit"
				continue
			}
			b.WriteString(testMarker + " " + strings.Trim(f[0], "[]") + "\n")
		default:
			for i := range f {
				if f[i] == "~" {
					f[i] = ""
				}
			}
			b.WriteString(strings.Join(f, "\t") + "\n")
		}
	}
	b.WriteString(testMarker + " end " + end + "\n")
	return []byte(b.String())
}

func look(t *testing.T, mode, text string) *Survey {
	t.Helper()
	s, err := Parse(testMarker, output(mode, text))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// thingNamed and diskNamed find by name.
func thingNamed(t *testing.T, s *Survey, name string) *Thing {
	t.Helper()
	for i := range s.Things {
		if s.Things[i].Name == name {
			return &s.Things[i]
		}
	}
	t.Fatalf("there is no %s in\n%s", name, show(s))
	return nil
}

func diskNamed(t *testing.T, s *Survey, name string) *Disk {
	t.Helper()
	for i := range s.Disks {
		if s.Disks[i].Name == name {
			return &s.Disks[i]
		}
	}
	t.Fatalf("there is no disk %s in\n%s", name, show(s))
	return nil
}

func noted(s *Survey, code string) string {
	for _, n := range s.Notes {
		if n.Code == code {
			return n.Text
		}
	}
	return ""
}

// needs are the names of what a thing needs.
func needs(s *Survey, x *Thing) string {
	var out []string
	for _, k := range x.Needs {
		for _, o := range s.Things {
			if o.Key == k {
				out = append(out, o.Name)
			}
		}
	}
	return strings.Join(out, " ")
}

// sectors of 512 bytes
const (
	gb512 = 1000215216 // a disk of 512 GB
	tb4   = 7814037168 // a disk of 4 TB
)

// debianOn is a Debian on one disk, with 3.1 GB used on its root.
const debianOn = `
[devices]
dev nvme0n1 size=1000215216 nvme=S4GENA0M100001 model=EXAMPLE-NVME
dev nvme0n1p1 size=614400 parent=nvme0n1 part=1 start=2048
dev nvme0n1p2 size=8388608 parent=nvme0n1 part=2 start=616448
dev nvme0n1p3 size=991209472 parent=nvme0n1 part=3 start=9005056 dev=259:3
[mounts]
mount 259:3 ext4 / / /dev/nvme0n1p3 -
used /dev/nvme0n1p3 /dev/nvme0n1p3 3027344
swap /dev/nvme0n1p2
[signatures]
sig nvme0n1 table=gpt tableid=11111111-2222-4333-8444-555555555555
sig nvme0n1p1 type=vfat uuid=AAAA-0001 scheme=gpt part=11111111-0000-4000-8000-000000000001 parttype=c12a7328-f81f-11d2-ba4b-00a0c93ec93b
sig nvme0n1p2 type=swap uuid=11111111-0000-4000-8000-00000000000a scheme=gpt part=11111111-0000-4000-8000-000000000002
sig nvme0n1p3 type=ext4 uuid=11111111-0000-4000-8000-00000000000b scheme=gpt part=11111111-0000-4000-8000-000000000003
[systems]
system - id=debian version_id=12 name=Debian\040GNU/Linux host=web-01
fstab UUID=11111111-0000-4000-8000-00000000000b / ext4 defaults
fstab UUID=AAAA-0001 /boot/efi vfat umask=0077
`

// volumeGroup is a group "data" with 5 volumes over two disks.
var volumeGroup = `
dev sda size=7814037168 rotational=1 vendor=ATA model=EXAMPLE-HDD wwid=naa.5000cca0000000a1 vpd=V1G0AAAA
dev sdb size=7814037168 rotational=1 vendor=ATA model=EXAMPLE-HDD wwid=naa.5000cca0000000b2 vpd=V1G0BBBB
`

func withGroup(text string) string {
	volumes := `
[volumes]
pv aaaaaa-pv sssss1 a-- /dev/sda
pv bbbbbb-pv sssss1 a-- /dev/sdb
vg sssss1 8001427603456 4000000000000 0 data
lv sssss1 lv0001 1500000000000 raid1 ~ ~ pg ~ pg_rimage_0(0),pg_rimage_1(0)
lv sssss1 lvr001 1500000000000 linear ~ ~ [pg_rimage_0] ~ /dev/sda(0)
lv sssss1 lvr002 1500000000000 linear ~ ~ [pg_rimage_1] ~ /dev/sdb(0)
lv sssss1 lv0002 100000000000 linear ~ ~ backup ~ /dev/sda(400000)
lv sssss1 lv0003 100000000000 linear ~ ~ media ~ /dev/sda(500000)
lv sssss1 lv0004 100000000000 linear ~ ~ vm1 ~ /dev/sdb(600000)
lv sssss1 lv0005 100000000000 linear ~ ~ vm2 ~ /dev/sdb(700000)
ran pvs 0
ran vgs 0
ran lvs 0
[unmounted]
super dm-1 blocks=1000 free=1000 block=4096 meta=0
super dm-2 blocks=1000 free=1000 block=4096 meta=0
super dm-3 blocks=1000 free=1000 block=4096 meta=0
[samples]
sample dm-4 75497472 75497472 0 ` + zeros + `
`
	text = strings.Replace(text, "[devices]\n", "[devices]"+volumeGroup+
		"dev dm-0 dev=254:0 size=2929687500 slaves=sda,sdb virtual=1 dm=data-pg dmuuid=LVM-sssss1lv0001\n"+
		"dev dm-1 size=195312500 slaves=sda virtual=1 dm=data-backup dmuuid=LVM-sssss1lv0002\n"+
		"dev dm-2 size=195312500 slaves=sda virtual=1 dm=data-media dmuuid=LVM-sssss1lv0003\n"+
		"dev dm-3 size=195312500 slaves=sdb virtual=1 dm=data-vm1 dmuuid=LVM-sssss1lv0004\n"+
		"dev dm-4 size=195312500 slaves=sdb virtual=1 dm=data-vm2 dmuuid=LVM-sssss1lv0005\n", 1)
	text = strings.Replace(text, "[mounts]\n", "[mounts]\nmount 254:0 xfs / /var/lib/postgresql /dev/mapper/data-pg -\nused /dev/mapper/data-pg /dev/mapper/data-pg 719628906\n", 1)
	text = strings.Replace(text, "[signatures]\n", "[signatures]\nsig sda type=LVM2_member uuid=aaaaaa-pv\nsig sdb type=LVM2_member uuid=bbbbbb-pv\n"+
		"sig dm-0 type=xfs uuid=22222222-0000-4000-8000-000000000001 label=pgdata\nsig dm-1 type=ext4 uuid=22222222-0000-4000-8000-000000000002\n"+
		"sig dm-2 type=ext4 uuid=22222222-0000-4000-8000-000000000003\nsig dm-3 type=ext4 uuid=22222222-0000-4000-8000-000000000004\nsig dm-4 status=2\n", 1)
	return strings.Replace(text, "[systems]\n", volumes+"[systems]\n", 1)
}

const zeros = "3db0cafd8b4f62b468524b2b975318814b193dd89edfa89bfd4ee86c2a39a4af"

var cases = []struct {
	name, mode, text string
	word, sentence   string
	check            func(t *testing.T, s *Survey)
}{
	{"a system alone", FromRunning, debianOn, OldSystem, "Debian 12 only, 3.1 GB used", func(t *testing.T, s *Survey) {
		if got := s.Systems[0]; got.Root != thingNamed(t, s, "nvme0n1p3").Key || !got.Running || got.HostName != "web-01" {
			t.Errorf("the system is %+v", got)
		}
		if x := thingNamed(t, s, "nvme0n1p1"); x.Role != RoleBoot || !slices.Equal(x.At, []string{"/boot/efi"}) || x.Mounted {
			t.Errorf("the EFI partition is %+v", x)
		}
		if x := thingNamed(t, s, "nvme0n1p2"); x.Role != RoleSwap || !x.Mounted {
			t.Errorf("swap is %+v", x)
		}
	}},
	{"a system and a volume group", FromRunning, withGroup(strings.Replace(debianOn, "version_id=12", "version_id=13", 1)), HasData,
		`Debian 13, and a volume group "data" with 5 volumes, 740 GB used`, func(t *testing.T, s *Survey) {
			x := thingNamed(t, s, "data/pg")
			if x.Holds != "xfs" || !x.Mounted || x.At[0] != "/var/lib/postgresql" || len(x.On) != 2 || id(x.Contents, IDVolume) != "lv0001" {
				t.Errorf("data/pg is %+v", x)
			}
			if x := thingNamed(t, s, "data/backup"); x.Role != RoleData || len(x.On) != 1 || x.On[0] != thingNamed(t, s, "sda").Key {
				t.Errorf("data/backup is %+v", x)
			}
			if g := s.Groups[0]; g.Kind != GroupLVM || len(g.Disks) != 2 || g.Free != 4000000000000 || len(g.Members) != 7 {
				t.Errorf("the group is %+v", g)
			}
		}},
	{"data on the root", FromRunning, debianOn + `
[folders]
folder /srv 4
folder /home 65536
folder /var/lib/postgresql 2048
folder /opt 66000
dir /var 3000000
`, HasData, "Debian 12 with data in /opt and /var/lib/postgresql, 3.1 GB used", func(t *testing.T, s *Survey) {
		x := thingNamed(t, s, "nvme0n1p3")
		if len(x.Folders) != 3 || x.Folders[0] != (Folder{"/var", 3000000 << 10, false}) || x.Folders[1] != (Folder{"/opt", 66000 << 10, true}) {
			t.Errorf("the folders are %+v", x.Folders)
		}
	}},
	{"a folder that took too long", FromRunning, debianOn + "[folders]\nfolder /var/lib/docker -1\n", HasData,
		"Debian 12 with data in /var/lib/docker, 3.1 GB used", nil},
	{"a system that holds much", FromRunning, strings.Replace(debianOn, "/dev/nvme0n1p3 3027344", "/dev/nvme0n1p3 10485761", 1), HasData, "Debian 12, 11 GB used", nil},
	{"a system that holds 10 GiB", FromRunning, strings.Replace(debianOn, "/dev/nvme0n1p3 3027344", "/dev/nvme0n1p3 10485760", 1), OldSystem, "Debian 12 only, 11 GB used", nil},
	{"how much a system holds is not known", FromRunning, strings.Replace(debianOn, "used /dev/nvme0n1p3 /dev/nvme0n1p3 3027344\n", "", 1), CannotTell,
		"Debian 12: cannot tell how much it holds", func(t *testing.T, s *Survey) {
			if noted(s, NoteUsed) == "" {
				t.Error("there is no note about it")
			}
		}},
	{"the look ran out of time", FromRunning, debianOn + "[limit]", CannotTell, "Debian 12, 3.1 GB used: cannot tell what else, the look did not end in its time", nil},
	{"three empty disks", FromRescue, `
[devices]
dev nvme0n1 size=1000215216 nvme=S4GENA0M100001
dev nvme1n1 size=1000215216 nvme=S4GENA0M100002
dev nvme2n1 size=1000215216 nvme=S4GENA0M100003
[signatures]
sig nvme0n1 status=2
sig nvme1n1 status=2
sig nvme2n1 status=2
[samples]
sample nvme0n1 75497472 75497472 0 ` + zeros + `
sample nvme1n1 75497472 75497472 0 ` + zeros + `
sample nvme2n1 75497472 75497472 0 ` + zeros, Blank, "3 disks, all look empty", func(t *testing.T, s *Survey) {
		if len(s.Things) != 0 || s.Disks[0].Samples != zeros || s.Disks[0].Word != Blank {
			t.Errorf("the survey is\n%s", show(s))
		}
	}},
	{"one empty disk and what is never chosen", FromRescue, `
[devices]
dev sda size=1000215216 vpd=S1
dev sdb size=41943040 vendor=HC model=Volume vpd=12345670
dev sdc size=41943040 usb=1 udev=STICK1
dev sdd size=41943040 ro=1 vpd=S2
[signatures]
sig sda status=2
sig sdb type=ext4 uuid=33333333-0000-4000-8000-000000000001
sig sdc type=vfat uuid=BBBB-0001
sig sdd type=xfs uuid=33333333-0000-4000-8000-000000000002
[samples]
sample sda 75497472 75497472 0 ` + zeros, Blank, "one disk, and it looks empty", func(t *testing.T, s *Survey) {
		if d := diskNamed(t, s, "sdb"); d.Kind != DiskVolume || d.Word != HasData {
			t.Errorf("the volume is %+v", d)
		}
		n := 0
		for _, x := range s.Notes {
			if x.Code == NoteAside {
				n++
			}
		}
		if n != 3 {
			t.Errorf("%d notes about disks that are never chosen: %+v", n, s.Notes)
		}
	}},
	{"nothing but a volume of the provider", FromRescue, `
[devices]
dev sdb size=41943040 vendor=HC model=Volume vpd=12345670
[signatures]
sig sdb type=ext4 uuid=33333333-0000-4000-8000-000000000001`, CannotTell, "no disk but volumes, USB or read-only disks", nil},
	{"no disk", FromRescue, "[devices]", CannotTell, "no disk was found", nil},
	{"an empty partition table", FromRescue, `
[devices]
dev sda size=1000215216 vpd=S1
[signatures]
sig sda table=gpt tableid=44444444-0000-4000-8000-000000000001
[samples]
beside sda 75497472 75497472 0`, CannotTell, "1 disk with partitions and nothing in them", func(t *testing.T, s *Survey) {
		if noted(s, NoteTable) != "sda has a partition table and nothing in it" || s.Disks[0].Samples != "" {
			t.Errorf("the disk is %+v, the notes %+v", s.Disks[0], s.Notes)
		}
	}},
	{"partitions without anything in them", FromRescue, `
[devices]
dev sda size=1000215216 vpd=S1
dev sda1 size=2048 parent=sda part=1 start=2048
[signatures]
sig sda table=gpt tableid=44444444-0000-4000-8000-000000000001
sig sda1 status=2 scheme=gpt
[samples]
sample sda1 1048576 1048576 0 ~`, CannotTell, "1 disk with partitions and nothing in them", func(t *testing.T, s *Survey) {
		if noted(s, NoteTable) != "sda has a partition table, and nothing in its partitions" {
			t.Errorf("the notes are %+v", s.Notes)
		}
	}},
	{"a system, and a disk whose partition was deleted", FromRunning, strings.NewReplacer("[mounts]", "dev sdb size=7814037168 vpd=S2\n[mounts]",
		"[systems]", "sig sdb table=gpt tableid=44444444-0000-4000-8000-000000000001\n[samples]\nbeside sdb 75497472 75497472 8437\n[systems]").Replace(debianOn),
		CannotTell, "Debian 12, and one disk with unknown bytes, at least 3.1 GB used: cannot tell what is in it", func(t *testing.T, s *Survey) {
			if noted(s, NoteBytes) != "sdb has a partition table without partitions, and bytes beside it that nothing here knows" {
				t.Errorf("the notes are %+v", s.Notes)
			}
			if x := thingNamed(t, s, "sdb"); x.Role != RoleClosed || x.Kind != KindWholeDisk {
				t.Errorf("the disk holds %+v", x)
			}
		}},
	{"a system, and an extended partition alone", FromRunning, strings.NewReplacer("[mounts]", "dev sdb size=7814037168 vpd=S2\ndev sdb1 size=2 parent=sdb part=1 start=2048\n[mounts]",
		"[systems]", "sig sdb table=dos tableid=1234abcd\nsig sdb1 table=dos scheme=dos parttype=0x5\n[systems]").Replace(debianOn),
		CannotTell, "Debian 12, and one disk with unknown bytes, at least 3.1 GB used: cannot tell what is in it", nil},
	{"one encrypted disk", FromRescue, `
[devices]
dev sda size=1000215216 vpd=S1
[signatures]
sig sda type=crypto_LUKS uuid=44444444-0000-4000-8000-000000000002`, CannotTell, "one encrypted disk, locked: cannot tell what is in it", func(t *testing.T, s *Survey) {
		if x := thingNamed(t, s, "sda"); x.Kind != KindWholeDisk || x.Role != RoleClosed || id(x.Contents, IDLUKS) != "44444444-0000-4000-8000-000000000002" {
			t.Errorf("the container is %+v", x)
		}
	}},
	{"an encrypted system", FromRunning, `
[devices]
dev sda size=1000215216 vpd=S1
dev sda1 size=2097152 parent=sda part=1 start=2048
dev sda2 size=900000000 parent=sda part=2 start=2099200
dev sdb size=1000215216 vpd=S2
dev sdc size=1000215216 vpd=S3
dev sdc1 size=2048 parent=sdc part=1 start=2048
dev dm-0 dev=254:0 size=899000000 slaves=sda2 virtual=1 dm=cryptroot dmuuid=CRYPT-LUKS2-44444444000040008000000000000003-cryptroot
dev dm-1 dev=254:1 size=999000000 slaves=sdb virtual=1 dm=vault dmuuid=CRYPT-LUKS2-44444444000040008000000000000004-vault
[mounts]
mount 254:0 ext4 / / /dev/mapper/cryptroot -
used /dev/mapper/cryptroot /dev/mapper/cryptroot 2000000
mount 254:1 xfs / /srv/vault /dev/mapper/vault -
used /dev/mapper/vault /dev/mapper/vault 100000000
[signatures]
sig sda table=gpt tableid=44444444-0000-4000-8000-000000000005
sig sda1 type=ext2 uuid=44444444-0000-4000-8000-000000000006 scheme=gpt part=44444444-0000-4000-8000-000000000007
sig sda2 type=crypto_LUKS uuid=44444444-0000-4000-8000-000000000003 scheme=gpt part=44444444-0000-4000-8000-000000000008
sig sdb status=2
sig sdc table=gpt tableid=44444444-0000-4000-8000-000000000009
sig sdc1 type=crypto_LUKS uuid=44444444-0000-4000-8000-000000000004 scheme=gpt part=44444444-0000-4000-8000-00000000000a
sig dm-0 type=ext4 uuid=44444444-0000-4000-8000-00000000000b
sig dm-1 type=xfs uuid=44444444-0000-4000-8000-00000000000c
[systems]
system - id=ubuntu version_id=24.04 name=Ubuntu host=vault-01
fstab UUID=44444444-0000-4000-8000-000000000006 /boot ext2 defaults
crypt cryptroot UUID=44444444-0000-4000-8000-000000000003 ~ ~
crypt vault /dev/disk/by-id/ata-S2 /etc/cryptsetup-keys.d/vault.key /dev/disk/by-partuuid/44444444-0000-4000-8000-00000000000a
link /dev/disk/by-id/ata-S2 sdb
`, HasData, `Ubuntu 24.04, and xfs at "/srv/vault", 104 GB used`, func(t *testing.T, s *Survey) {
		x := thingNamed(t, s, "cryptroot")
		if x.Kind != KindContainer || x.Role != RoleSystem || id(x.Contents, IDLUKS) != id(thingNamed(t, s, "sda2").Contents, IDLUKS) {
			t.Errorf("the root is %+v", x)
		}
		// its key is in the system that goes, its header on a third disk
		if got := needs(s, thingNamed(t, s, "sdb")); got != "sdc1 cryptroot" {
			t.Errorf("the encrypted disk needs %q", got)
		}
		if x := thingNamed(t, s, "sdc1"); x.Role != RoleCarrier {
			t.Errorf("the header of an open container is %+v", x)
		}
	}},
	{"btrfs over two disks, as a system", FromRunning, `
[devices]
dev sda size=1000215216 vpd=S1
dev sda1 dev=8:1 size=900000000 parent=sda part=1 start=2048
dev sdb size=1000215216 vpd=S2
dev sdb1 dev=8:17 size=900000000 parent=sdb part=1 start=2048
[mounts]
mount 0:30 btrfs /@ / /dev/sda1 -
mount 0:30 btrfs /@home /home /dev/sda1 -
used /dev/sda1 /dev/sda1 4000000
[signatures]
sig sda table=gpt tableid=55555555-0000-4000-8000-000000000001
sig sda1 type=btrfs uuid=55555555-0000-4000-8000-000000000002 sub=55555555-0000-4000-8000-000000000003
sig sdb table=gpt tableid=55555555-0000-4000-8000-000000000004
sig sdb1 type=btrfs uuid=55555555-0000-4000-8000-000000000002 sub=55555555-0000-4000-8000-000000000005
[sets]
btrfs 55555555-0000-4000-8000-000000000002 2 2 4000000000
[systems]
system - id=opensuse-leap version_id=15.6 name=openSUSE\040Leap host=leap
[folders]
folder /home 70000
`, HasData, "openSUSE Leap 15.6 with data in /home, 4.1 GB used", func(t *testing.T, s *Survey) {
		if len(s.Groups) != 1 || s.Groups[0].Kind != GroupBtrfs || len(s.Groups[0].Disks) != 2 {
			t.Errorf("the groups are %+v", s.Groups)
		}
		for _, n := range []string{"sda1", "sdb1"} {
			if x := thingNamed(t, s, n); x.Role != RoleSystem || !x.Mounted {
				t.Errorf("%s is %+v", n, x)
			}
		}
	}},
	{"snapshots have the file system of their origin", FromRunning, `
[devices]
dev vda size=1000215216 serial=V1
dev dm-0 size=20971520 slaves=vda virtual=1 dm=fast-pool_tmeta dmuuid=LVM-ttttt1pppppp-tmeta
dev dm-1 size=20971520 slaves=vda virtual=1 dm=fast-pool_tdata dmuuid=LVM-ttttt1qqqqqq-tdata
dev dm-2 size=20971520 slaves=dm-0,dm-1 virtual=1 dm=fast-pool-tpool dmuuid=LVM-ttttt1oooooo-tpool
dev dm-3 size=20971520 slaves=dm-2 virtual=1 dm=fast-root dmuuid=LVM-ttttt1vvvvvv
dev dm-4 size=20971520 slaves=dm-2 virtual=1 dm=fast-before dmuuid=LVM-ttttt1wwwwww
[signatures]
sig vda type=LVM2_member uuid=tttttt-pv
sig dm-0 status=2
sig dm-1 status=2
sig dm-2 status=2
sig dm-3 type=ext4 uuid=66666666-0000-4000-8000-000000000001
sig dm-4 type=ext4 uuid=66666666-0000-4000-8000-000000000001
[volumes]
pv tttttt-pv ttttt1 a-- /dev/vda
vg ttttt1 100000000000 1000000000 0 fast
lv ttttt1 oooooo 10000000000 thin-pool ~ ~ pool ~ pool_tdata(0)
lv ttttt1 pppppp 10000000000 linear ~ ~ [pool_tmeta] ~ /dev/vda(900)
lv ttttt1 qqqqqq 10000000000 linear ~ ~ [pool_tdata] ~ /dev/vda(1)
lv ttttt1 vvvvvv 10000000000 thin pool ~ root ~ ~
lv ttttt1 wwwwww 10000000000 thin pool root before ~ ~
lv ttttt1 xxxxxx 10000000000 thin pool root older ~ ~
ran pvs 0
ran vgs 0
ran lvs 0
`, HasData, `a volume group "fast" with 3 volumes`, func(t *testing.T, s *Survey) {
		if noted(s, NoteClone) != "" {
			t.Errorf("a snapshot is taken for a clone: %+v", s.Notes)
		}
		x := thingNamed(t, s, "fast/before")
		if x.Kind != KindSnapshot || x.On[0] != thingNamed(t, s, "vda").Key || len(x.On) != 1 {
			t.Errorf("the snapshot is %+v", x)
		}
		if x := thingNamed(t, s, "fast/older"); x.Kind != KindSnapshot || x.Role != RoleClosed || len(x.On) != 1 {
			t.Errorf("the closed snapshot is %+v", x)
		}
		if len(s.Things) != 4 {
			t.Errorf("the pool's own volumes are listed:\n%s", show(s))
		}
	}},
	{"bcache", FromRunning, `
[devices]
dev sda size=7814037168 vpd=S1 bcache=77777777-0000-4000-8000-000000000001
dev nvme0n1 size=1000215216 nvme=S2 bcache=77777777-0000-4000-8000-000000000001
dev bcache0 dev=252:0 size=7814037152 slaves=sda,nvme0n1 virtual=1 bcache=77777777-0000-4000-8000-000000000001
[mounts]
mount 252:0 xfs / /srv /dev/bcache0 -
used /dev/bcache0 /dev/bcache0 1000000000
[signatures]
sig sda type=bcache uuid=77777777-0000-4000-8000-000000000002
sig nvme0n1 type=bcache uuid=77777777-0000-4000-8000-000000000003
sig bcache0 type=xfs uuid=77777777-0000-4000-8000-000000000004
[systems]
system - id=debian version_id=13
`, HasData, `Debian 13, and a cache set "bcache0", 1 TB used`, func(t *testing.T, s *Survey) {
		if len(s.Groups) != 1 || s.Groups[0].Kind != GroupBcache || len(s.Groups[0].Disks) != 2 || len(s.Groups[0].Members) != 3 {
			t.Errorf("the groups are %+v", s.Groups)
		}
		if x := thingNamed(t, s, "bcache0"); x.Kind != KindVolume || len(x.On) != 2 || x.Role != RoleData {
			t.Errorf("bcache0 is %+v", x)
		}
	}},
	{"a ZFS pool", FromRunning, `
[devices]
dev sda size=7814037168 vpd=S1
dev sda1 size=7814000000 parent=sda part=1 start=2048
dev sda9 size=16384 parent=sda part=9 start=7814002048
dev sdb size=7814037168 vpd=S2
dev sdb1 size=7814000000 parent=sdb part=1 start=2048
dev sdb9 size=16384 parent=sdb part=9 start=7814002048
[mounts]
mount 0:40 zfs / /tank tank -
mount 0:41 zfs / /tank/mail tank/mail -
used tank tank 128
[signatures]
sig sda table=gpt tableid=88888888-0000-4000-8000-000000000001
sig sda1 type=zfs_member label=tank uuid=8437205619342087651 sub=111
sig sda9 status=2
sig sdb table=gpt tableid=88888888-0000-4000-8000-000000000002
sig sdb1 type=zfs_member label=tank uuid=8437205619342087651 sub=222
sig sdb9 status=2
[sets]
pool tank 8437205619342087651 4000000000000 900000000000 3100000000000 ONLINE
[systems]
system - id=debian version_id=13
[samples]
sample sda9 8388608 8388608 0 ` + zeros + `
sample sdb9 8388608 8388608 0 ` + zeros, HasData, `Debian 13, and a ZFS pool "tank" over 2 disks, 900 GB used`, func(t *testing.T, s *Survey) {
		x := thingNamed(t, s, "sda1")
		if x.Role != RoleData || !slices.Contains(x.At, "/tank/mail") || x.Used != 900000000000 {
			t.Errorf("the pool's member is %+v", x)
		}
		if len(s.Groups) != 1 || s.Groups[0].Name != "tank" || s.Groups[0].Free != 3100000000000 || noted(s, NoteMissing) != "" {
			t.Errorf("the groups are %+v, the notes %+v", s.Groups, s.Notes)
		}
	}},
	{"a ZFS pool that is not whole", FromRunning, `
[devices]
dev sda size=7814037168 vpd=S1
[signatures]
sig sda type=zfs_member label=tank uuid=8437205619342087651 sub=111
[sets]
pool tank 8437205619342087651 4000000000000 900000000000 3100000000000 DEGRADED
`, HasData, `a ZFS pool "tank" over 1 disk, 900 GB used`, func(t *testing.T, s *Survey) {
		if noted(s, NoteMissing) != `the ZFS pool "tank" is degraded` {
			t.Errorf("the notes are %+v", s.Notes)
		}
	}},
	{"Windows", FromRescue, `
[devices]
dev sda size=1000215216 vpd=S1
dev sda1 size=204800 parent=sda part=1 start=2048
dev sda2 size=32768 parent=sda part=2 start=206848
dev sda3 size=900000000 parent=sda part=3 start=239616
dev sda4 size=1000000 parent=sda part=4 start=900239616
[signatures]
sig sda table=gpt tableid=99999999-0000-4000-8000-000000000001
sig sda1 type=vfat uuid=CCCC-0001 scheme=gpt parttype=c12a7328-f81f-11d2-ba4b-00a0c93ec93b
sig sda2 status=2 scheme=gpt parttype=e3c9e316-0b5c-4db8-817d-f92df00215ae partname=Microsoft\134x20reserved
sig sda3 type=ntfs uuid=1A2B3C4D5E6F7788 label=System scheme=gpt parttype=ebd0a0a2-b9e5-4433-87c0-68b6b72699c7
sig sda4 type=BitLocker scheme=gpt parttype=ebd0a0a2-b9e5-4433-87c0-68b6b72699c7
[samples]
sample sda2 16777216 16777216 0 ` + zeros, HasData, `a Windows file system "System" and one encrypted partition, locked`, nil},
	{"a Ceph OSD with its database elsewhere", FromRunning, `
[devices]
dev sda size=7814037168 vpd=S1
dev nvme0n1 size=1000215216 nvme=S2
dev dm-0 size=7814029312 slaves=sda virtual=1 dm=ceph--1-osd--block--1 dmuuid=LVM-uuuuu1blk001
dev dm-1 size=80000000 slaves=nvme0n1 virtual=1 dm=ceph--2-osd--db--1 dmuuid=LVM-uuuuu2dbv001
[signatures]
sig sda type=LVM2_member uuid=osdpv1
sig nvme0n1 type=LVM2_member uuid=osdpv2
sig dm-0 type=ceph_bluestore
sig dm-1 status=2
[volumes]
pv osdpv1 uuuuu1 a-- /dev/sda
pv osdpv2 uuuuu2 a-- /dev/nvme0n1
vg uuuuu1 4000000000000 0 0 ceph-1
vg uuuuu2 500000000000 100000000000 0 ceph-2
lv uuuuu1 blk001 4000000000000 linear ~ ~ osd-block-1 ceph.osd_id=3,ceph.osd_fsid=f51d,ceph.type=block,ceph.block_uuid=blk001,ceph.db_uuid=dbv001 /dev/sda(0)
lv uuuuu2 dbv001 40960000000 linear ~ ~ osd-db-1 ceph.osd_id=3,ceph.osd_fsid=f51d,ceph.type=db,ceph.db_uuid=dbv001 /dev/nvme0n1(0)
ran pvs 0
ran vgs 0
ran lvs 0
[samples]
sample dm-1 75497472 75497472 4000 ` + zeros, HasData, `a volume group "ceph-1" with 1 volume, a volume group "ceph-2" with 1 volume and 1 more`, func(t *testing.T, s *Survey) {
		if got := needs(s, thingNamed(t, s, "ceph-1/osd-block-1")); got != "ceph-2/osd-db-1" {
			t.Errorf("the OSD needs %q", got)
		}
		g := s.Groups[len(s.Groups)-1]
		if g.Kind != GroupCeph || g.Name != "osd.3" || len(g.Disks) != 2 || len(g.Members) != 2 {
			t.Errorf("the OSD is %+v", g)
		}
	}},
	{"a journal on another disk", FromRescue, `
[devices]
dev sda size=7814037168 vpd=S1
dev sdb size=7814037168 vpd=S2
dev sdc size=7814037168 vpd=S3
dev nvme0n1 size=1000215216 nvme=S4
dev nvme0n1p1 size=2000000 parent=nvme0n1 part=1 start=2048
dev nvme0n1p2 size=2000000 parent=nvme0n1 part=2 start=2002048
[signatures]
sig sda type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000001 journal=aaaaaaaa-0000-4000-8000-000000000002
sig sdb type=xfs uuid=aaaaaaaa-0000-4000-8000-000000000003
sig sdc type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000004 journal=aaaaaaaa-0000-4000-8000-000000000005
sig nvme0n1 table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000006
sig nvme0n1p1 type=jbd uuid=aaaaaaaa-0000-4000-8000-000000000002 loguuid=aaaaaaaa-0000-4000-8000-000000000002
sig nvme0n1p2 type=xfs_external_log loguuid=aaaaaaaa-0000-4000-8000-000000000003
[unmounted]
super sda blocks=1000000 free=900000 block=4096 meta=9600000 written=Thu\040Jan\040\0401\04000:00:00\0401970
super sdb blocks=1000000 free=900000 block=4096 meta=0 log=elsewhere
`, HasData, `ext4 on "sda", xfs on "sdb" and 1 more, at least 810 MB used`, func(t *testing.T, s *Survey) {
		if got := needs(s, thingNamed(t, s, "sda")); got != "nvme0n1p1" {
			t.Errorf("the ext4 needs %q", got)
		}
		if got := needs(s, thingNamed(t, s, "sdb")); got != "nvme0n1p2" {
			t.Errorf("the xfs needs %q", got)
		}
		if got := noted(s, NoteMissing); !strings.HasPrefix(got, "sdc needs its journal") {
			t.Errorf("the note about the missing journal is %q", got)
		}
	}},
	{"half of two groups is missing", FromRescue, `
[devices]
dev sda size=7814037168 vpd=S1
dev sdb size=7814037168 vpd=S2
[signatures]
sig sda type=LVM2_member uuid=halfpv
sig sdb type=linux_raid_member uuid=bbbbbbbb-0000-4000-8000-000000000001 label=db-01:data
[volumes]
pv halfpv hhhhh1 a-- /dev/sda
vg hhhhh1 8000000000000 0 1 data
lv hhhhh1 halflv 8000000000000 striped ~ ~ big ~ /dev/sda(0),[unknown](0)
ran pvs 0
ran vgs 0
ran lvs 0
[sets]
member sdb level=raid5 devices=3 uuid=bbbbbbbb:00004000:80000000:00000001 name=db-01:data
`, HasData, `an array "data" and a volume group "data" with 1 volume`, func(t *testing.T, s *Survey) {
		missing := map[string]int{}
		for _, g := range s.Groups {
			missing[g.Kind] = g.Missing
		}
		if missing[GroupLVM] != 1 || missing[GroupArray] != 2 {
			t.Errorf("missing are %v", missing)
		}
	}},
	{"firmware RAID", FromRunning, `
[devices]
dev sda size=1000215216 vpd=S1
dev sdb size=1000215216 vpd=S2
dev md127 size=0 slaves=sda,sdb virtual=1 md=container mdmeta=external:imsm
dev md126 dev=9:126 size=1000000000 slaves=sda,sdb virtual=1 md=raid1 mdmeta=external:/md127/0
dev md126p1 dev=259:0 size=900000000 parent=md126 part=1 start=2048
[mounts]
mount 259:0 ext4 / / /dev/md126p1 -
used /dev/md126p1 /dev/md126p1 2000000
[signatures]
sig sda type=isw_raid_member
sig sdb type=isw_raid_member
sig md126 table=dos tableid=12341234
sig md126p1 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001
[systems]
system - id=debian version_id=12
`, OldSystem, "Debian 12 only, 2 GB used", func(t *testing.T, s *Survey) {
		for _, d := range s.Disks {
			if d.Unusable != UnusableFirmware {
				t.Errorf("%s is %+v", d.Name, d)
			}
		}
		if x := thingNamed(t, s, "md126p1"); x.Role != RoleSystem || x.On[0] != thingNamed(t, s, "md126").Key {
			t.Errorf("the root is %+v", x)
		}
	}},
	{"a disk over several paths", FromRunning, `
[devices]
dev sda size=1000215216 wwid=naa.5000cca0000000c3 vpd=LUN1
dev sdb size=1000215216 wwid=naa.5000cca0000000c3 vpd=LUN1
dev dm-0 size=1000215216 slaves=sda,sdb virtual=1 dm=mpatha dmuuid=mpath-35000cca0000000c3
dev dm-1 dev=254:1 size=900000000 slaves=dm-0 virtual=1 dm=mpatha-part1 dmuuid=part1-mpath-35000cca0000000c3
[mounts]
mount 254:1 ext4 / / /dev/mapper/mpatha-part1 -
used /dev/mapper/mpatha-part1 /dev/mapper/mpatha-part1 2000000
[signatures]
sig sda type=mpath_member
sig sdb type=mpath_member
sig dm-0 table=gpt tableid=cccccccc-0000-4000-8000-000000000002
sig dm-1 type=ext4 uuid=cccccccc-0000-4000-8000-000000000003
[systems]
system - id=debian version_id=12
`, OldSystem, "Debian 12 only, 2 GB used", func(t *testing.T, s *Survey) {
		for _, d := range s.Disks {
			if d.Unusable != UnusableMultipath || len(d.SeenAs) != 1 {
				t.Errorf("%s is %+v", d.Name, d)
			}
		}
	}},
	{"a server without any tool", FromRunning, `
[about]
format 1
mode running
uid 0
uptime 5
machine
tools
[devices]
dev sda size=1000215216 vpd=S1
dev sda1 dev=8:1 size=900000000 parent=sda part=1 start=2048
dev sdb size=1000215216 vpd=S2
[mounts]
mount 8:1 ext4 / / /dev/sda1 -
used /dev/sda1 /dev/sda1 2000000
[signatures]
sig sda status=0
sig sda1 status=0
sig sdb status=0
[systems]
system - id=alpine version_id=3.22.0
`, CannotTell, "Alpine 3.22.0, and one disk with unknown bytes, at least 2 GB used: cannot tell what is in it", func(t *testing.T, s *Survey) {
		if noted(s, NoteTool) == "" {
			t.Error("nothing is said about blkid")
		}
	}},
	{"volumes that could not be listed", FromRunning, `
[devices]
dev sda size=1000215216 vpd=S1
dev sda1 size=900000000 parent=sda part=1 start=2048
dev dm-0 dev=254:0 size=20000000 slaves=sda1 virtual=1 dm=vg0-root dmuuid=LVM-` + strings.Repeat("a", 32) + strings.Repeat("b", 32) + `
[mounts]
mount 254:0 ext4 / / /dev/mapper/vg0-root -
used /dev/mapper/vg0-root /dev/mapper/vg0-root 2000000
[signatures]
sig sda table=dos
sig sda1 type=LVM2_member uuid=dddddd scheme=dos parttype=0x8e
sig dm-0 type=ext4 uuid=dddddddd-0000-4000-8000-000000000001
[volumes]
ran lvs 124
[systems]
system - id=debian version_id=12
`, CannotTell, "Debian 12, 2 GB used: cannot tell what else, the volumes of LVM could not be listed", func(t *testing.T, s *Survey) {
		if x := thingNamed(t, s, "vg0/root"); id(x.Contents, IDVolume) != "bbbbbb-bbbb-bbbb-bbbb-bbbb-bbbb-bbbbbb" {
			t.Errorf("the root is %+v", x)
		}
	}},
	{"a running array that a partition table lies on", FromRescue, `
[devices]
dev sda size=1000215216 vpd=S1
dev sdb size=1000215216 vpd=S2
dev md0 size=1000000000 slaves=sda,sdb virtual=1 md=raid1 mdmissing=0
dev md0p1 size=900000000 parent=md0 part=1 start=2048
[signatures]
sig sda type=linux_raid_member uuid=eeeeeeee-0000-4000-8000-000000000001 label=h:0
sig sdb type=linux_raid_member uuid=eeeeeeee-0000-4000-8000-000000000001 label=h:0
sig md0 table=gpt tableid=eeeeeeee-0000-4000-8000-000000000002
sig md0p1 type=ext4 uuid=eeeeeeee-0000-4000-8000-000000000003 label=old
[systems]
system md0p1 id=debian version_id=11 host=old-01
space md0p1 1500000
`, OldSystem, "Debian 11 only, 1.5 GB used", func(t *testing.T, s *Survey) {
		if x := thingNamed(t, s, "md0p1"); x.Role != RoleSystem || s.Systems[0].Root != x.Key || s.Systems[0].Running {
			t.Errorf("the root is %+v", x)
		}
	}},
}

func TestCases(t *testing.T) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := look(t, c.mode, c.text)
			if s.Word() != c.word || s.Sentence() != c.sentence {
				t.Errorf("it says\n%s: %s\nnot\n%s: %s\n%s", s.Word(), s.Sentence(), c.word, c.sentence, show(s))
			}
			if c.check != nil {
				c.check(t, s)
			}
			for _, x := range s.Things {
				if len(x.On) == 0 {
					t.Errorf("%s lies on nothing", x.Name)
				}
			}
			// it goes through JSON unchanged
			j, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			var back Survey
			if err := json.Unmarshal(j, &back); err != nil {
				t.Fatal(err)
			}
			if back.Word() != s.Word() || back.Sentence() != s.Sentence() || back.Shape() != s.Shape() || back.Hash() != s.Hash() {
				t.Error("the survey says something else after it was JSON")
			}
		})
	}
}

// onADisk is the Debian with a second disk beside its own, and with what
// the sections say of that.
func onADisk(devices, signatures, rest string) string {
	text := strings.Replace(debianOn, "[mounts]\n", devices+"\n[mounts]\n", 1)
	return strings.Replace(text, "[systems]\n", signatures+"\n"+rest+"\n[systems]\n", 1)
}

// TestUnusedVolume: a physical volume that no group uses is empty. One that
// says a group uses it, where nothing was found of that group, is not: its
// metadata is damaged, and the volumes may be whole.
func TestUnusedVolume(t *testing.T) {
	const volumes = "[volumes]\npv aaaaaa-pv ~ ATTR /dev/sda\nran pvs 0\nran vgs 0\nran lvs 0\n"
	const unused, gone = "sda is an LVM physical volume that no volume group uses", "sda is a part of a volume group whose metadata is missing or damaged"
	for attr, c := range map[string]struct{ word, sentence, alone, code, note, role string }{
		"---": {OldSystem, "Debian 12 only, 3.1 GB used", "1 disk with an LVM physical volume that no volume group uses", NoteUnused, unused, RoleEmpty},
		"a--": {OldSystem, "Debian 12 only, 3.1 GB used", "1 disk with an LVM physical volume that no volume group uses", NoteUnused, unused, RoleEmpty},
		"u--": {CannotTell, "Debian 12, and one closed disk, at least 3.1 GB used: cannot tell what is in it", "one closed disk: cannot tell what is in it", NoteUnread, gone, RoleClosed},
	} {
		disk, sig, rows := "dev sda size=7814037168 vpd=S1", "sig sda type=LVM2_member uuid=aaaaaa-pv", strings.Replace(volumes, "ATTR", attr, 1)
		s := look(t, FromRunning, onADisk(disk, sig, rows))
		if s.Word() != c.word || s.Sentence() != c.sentence || noted(s, c.code) != c.note || thingNamed(t, s, "sda").Role != c.role || diskNamed(t, s, "sda").Word != CannotTell || noted(s, NoteTable) != "" {
			t.Errorf("%s beside a system: %s\n%s", attr, s.Word(), show(s))
		}
		s = look(t, FromRescue, "[devices]\n"+disk+"\n[signatures]\n"+sig+"\n"+rows)
		if s.Word() != CannotTell || s.Sentence() != c.alone {
			t.Errorf("%s alone: %s: %s", attr, s.Word(), s.Sentence())
		}
	}
	// in a partition it is the table that has nothing in it
	s := look(t, FromRescue, "[devices]\ndev sda size=100000 vpd=S1\ndev sda1 size=90000 parent=sda part=1 start=2048\ndev sdb size=100000 vpd=S2\n"+
		"[signatures]\nsig sda table=gpt\nsig sda1 type=LVM2_member uuid=aaaaaa-pv\nsig sdb type=LVM2_member uuid=bbbbbb-pv\n"+
		"[volumes]\npv aaaaaa-pv ~ --- /dev/sda1\npv bbbbbb-pv ~ --- /dev/sdb\nran pvs 0\nran vgs 0\nran lvs 0")
	if noted(s, NoteTable) != "sda has a partition table, and nothing in its partitions" || noted(s, NoteUnused) != "sdb is an LVM physical volume that no volume group uses" ||
		s.Sentence() != "2 disks with partitions or LVM physical volumes and nothing in them" {
		t.Errorf("a partition and a disk: %s\n%s", s.Word(), show(s))
	}
}

// TestUnlisted: a volume that is not active is known from three reports
// together. When one of them fails, it may lie on no disk that is known,
// and the server has more than the old system all the same.
func TestUnlisted(t *testing.T) {
	const pv, vg = "pv aaaaaa-pv sssss1 a-- /dev/sda\n", "vg sssss1 4000000000000 0 0 data\n"
	const lv = "lv sssss1 lv0001 1500000000000 linear ~ ~ pg ~ /dev/sda(0)\n"
	for name, c := range map[string]struct{ rows, word string }{
		"all three":             {pv + vg + lv + "ran pvs 0\nran vgs 0\nran lvs 0", HasData},
		"pvs was cut off":       {vg + lv + "ran pvs 137\nran vgs 0\nran lvs 0", CannotTell},
		"pvs had no time":       {vg + lv + "ran pvs 124\nran vgs 0\nran lvs 0", CannotTell},
		"pvs was not there":     {vg + lv + "ran vgs 0\nran lvs 0", CannotTell},
		"vgs and pvs failed":    {lv + "ran pvs 5\nran vgs 5\nran lvs 0", CannotTell},
		"lvs was cut off":       {"ran pvs 0\nran vgs 0\nran lvs 137", CannotTell},
		"pvs missed some lines": {vg + lv + "ran pvs 1\nran vgs 0\nran lvs 0", CannotTell},
	} {
		// the volume has no signature of its own, and its disk none that blkid knows
		s := look(t, FromRunning, onADisk("dev sda size=7814037168 vpd=S1", "sig sda type=LVM2_member uuid=aaaaaa-pv", "[volumes]\n"+c.rows))
		if s.Word() != c.word || (noted(s, NoteUnlisted) == "") != (c.word == HasData) {
			t.Errorf("%s: %s\n%s", name, s.Word(), show(s))
		}
		// and where only the volume says that there is LVM
		s = look(t, FromRunning, onADisk("dev sda size=7814037168 vpd=S1", "sig sda type=swap", "[volumes]\n"+c.rows))
		if c.word != HasData && name != "lvs was cut off" && s.Word() != CannotTell {
			t.Errorf("%s, without a signature: %s\n%s", name, s.Word(), show(s))
		}
	}
}

// TestBootPartitions: the type of a partition is given once. Data that was
// put into one that the machine started from is data.
func TestBootPartitions(t *testing.T) {
	const efi, bios, prep, extended = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b", "21686148-6449-6e6f-744e-656564454649", "0x41", "bc13c2ff-59e6-4262-a352-b275fd6f7172"
	const large = 900000000 // sectors
	for name, c := range map[string]struct {
		typ, sig, fstab, more string
		sectors               int64
		role, word            string
	}{
		"ext4 with a database":            {efi, "type=ext4", "/srv/pg", "[unmounted]\nsuper sda1 blocks=2000000 free=779296 block=4096 meta=0", large, RoleData, HasData},
		"ext4 that nobody mounts":         {efi, "type=ext4", "", "", large, RoleData, HasData},
		"xfs that nobody mounts":          {efi, "type=xfs", "", "", large, RoleData, HasData},
		"an encrypted container":          {efi, "type=crypto_LUKS", "", "", large, RoleClosed, CannotTell},
		"unknown bytes":                   {efi, "status=2", "", "[samples]\nsample sda1 75497472 75497472 100 abcd", large, RoleClosed, CannotTell},
		"an EFI partition":                {efi, "type=vfat", "", "", 614400, RoleBoot, OldSystem},
		"a second one, mounted":           {efi, "type=vfat", "/boot/efi2", "", 614400, RoleBoot, OldSystem},
		"a second one beside":             {efi, "type=vfat", "/efi-b", "", 614400, RoleBoot, OldSystem},
		"one of a disk with a dos table":  {"0xef", "type=vfat", "", "", 614400, RoleBoot, OldSystem},
		"one without a file system":       {efi, "status=2", "", "[samples]\nsample sda1 75497472 75497472 0 " + zeros, 614400, RoleBoot, OldSystem},
		"vfat with pictures":              {efi, "type=vfat", "/srv/pictures", "", 614400, RoleData, HasData},
		"vfat as large as a disk":         {efi, "type=vfat", "", "", large, RoleBoot, CannotTell},
		"the same, and it is known":       {efi, "type=vfat", "", "[systems]\nspace sda1 1000", large, RoleBoot, OldSystem},
		"a member of an array":            {efi, "type=linux_raid_member uuid=u", "", "", 614400, RoleClosed, CannotTell},
		"extended boot with ext4":         {extended, "type=ext4", "/boot", "", 2000000, RoleBoot, OldSystem},
		"extended boot with xfs":          {extended, "type=xfs", "", "", 2000000, RoleData, HasData},
		"GRUB's own":                      {bios, "status=2", "", "[samples]\nsample sda1 1048576 1048576 400000 abcd", 2048, RoleBoot, OldSystem},
		"GRUB's own, and it was not read": {bios, "status=2", "", "", 2048, RoleBoot, OldSystem},
		"PReP's":                          {prep, "status=2", "", "[samples]\nsample sda1 8388608 8388608 400000 abcd", 16384, RoleBoot, OldSystem},
		"a file system in GRUB's":         {bios, "type=ext4", "", "", 2048, RoleData, HasData},
		"much in GRUB's":                  {bios, "status=2", "", "[samples]\nsample sda1 75497472 75497472 100 abcd", large, RoleBoot, CannotTell},
	} {
		more := c.more
		text := onADisk(fmt.Sprintf("dev sda size=1000215216 vpd=S1\ndev sda1 size=%d parent=sda part=1 start=2048", c.sectors),
			"sig sda table=gpt tableid=22222222-0000-4000-8000-000000000001\nsig sda1 "+c.sig+" scheme=gpt part=22222222-0000-4000-8000-000000000002 parttype="+c.typ, "")
		if c.fstab != "" {
			text += "fstab PARTUUID=22222222-0000-4000-8000-000000000002 " + c.fstab + " auto defaults\n"
		}
		if record, ok := strings.CutPrefix(more, "[systems]\n"); ok {
			text, more = text+record, ""
		}
		s := look(t, FromRunning, text+more)
		if x := thingNamed(t, s, "sda1"); x.Role != c.role || s.Word() != c.word {
			t.Errorf("%s: %s, and the server %s\n%s", name, x.Role, s.Word(), show(s))
		}
		if c.role == RoleBoot && c.word == CannotTell && (!strings.HasPrefix(noted(s, NoteUsed), "how much sda1 holds is not known") || !strings.HasSuffix(s.Sentence(), "3.1 GB used: cannot tell how much more")) {
			t.Errorf("%s: %s\n%s", name, s.Sentence(), noted(s, NoteUsed))
		}
	}
}

// TestPlaces: every place where more of the root's file system is mounted
// and that the script names counts, whatever it is called and however many
// there are. A thing has room for 16 places only.
func TestPlaces(t *testing.T) {
	last := ""
	for i := range 20 {
		last += fmt.Sprintf("folder /mnt/m%d %d\n", i, map[bool]int{true: 5 << 20, false: 8}[i == 19])
	}
	for name, c := range map[string]struct{ records, word, folder string }{
		"a letter that is not ASCII": {"folder /b\\303\\274ro -1", HasData, "/b\u00fcro"},
		"a space":                    {"folder /my\\040shop -1", HasData, "/my shop"},
		"below a known folder":       {"folder /srv/b\\303\\274ro -1", HasData, "/srv/b\u00fcro"},
		"the last of twenty":         {last, HasData, "/mnt/m19"},
		"more than are measured":     {"folder /mnt/m65 -1\ncut places", HasData, "/mnt/m65"},
		"little in it":               {"folder /mnt/a 8", OldSystem, ""},
		"a place of the system's":    {"folder /var/log -1\nfolder /usr/local 9000000", OldSystem, ""},
		"not one, but a large one":   {"dir /mnt/a 5000000\ncut folders", OldSystem, ""},
	} {
		s := look(t, FromRunning, debianOn+"[folders]\n"+c.records)
		folder := ""
		for _, f := range thingNamed(t, s, "nvme0n1p3").Folders {
			if f.Data {
				folder += f.Path
			}
		}
		if s.Word() != c.word || folder != c.folder || strings.Contains(c.records, "cut ") != (noted(s, NoteCut) != "") {
			t.Errorf("%s: %s, with data in %q\n%s", name, s.Word(), folder, show(s))
		}
	}
}

// TestKeyFiles: what a key file or a header lies on is the thing that is
// mounted at the longest part of its path.
func TestKeyFiles(t *testing.T) {
	text := "[devices]\ndev sda size=1000000 vpd=S1\n"
	sigs := "[signatures]\nsig sda table=gpt\n"
	for i, typ := range []string{"ext4", "ext4", "ext4", "crypto_LUKS", "crypto_LUKS", "crypto_LUKS", "crypto_LUKS", "crypto_LUKS"} {
		text += fmt.Sprintf("dev sda%d size=1000 parent=sda part=%d start=%d\n", i+1, i+1, 2048*(i+1))
		sigs += fmt.Sprintf("sig sda%d type=%s uuid=u%d\n", i+1, typ, i+1)
	}
	s := look(t, FromRescue, text+sigs+`[systems]
system sda1 id=debian
fstab UUID=u1 / ext4 defaults
fstab UUID=u9 /keys/deep ext4 defaults
fstab UUID=u2 /keys/ ext4 defaults
fstab UUID=u3 /keys/more ext4 defaults
crypt c4 UUID=u4 /keys/deep/4 ~
crypt c5 UUID=u5 /keys/more/5 /keysmith/5
crypt c6 UUID=u6 /keys/more ~
crypt c7 UUID=u7 /k:UUID=u3 ~
crypt c8 UUID=u8 ~ ~
key c8 /keys/8
`)
	for name, want := range map[string]string{"sda4": "sda2", "sda5": "sda3 sda1", "sda6": "sda3", "sda7": "sda3", "sda8": "sda2"} {
		if got := needs(s, thingNamed(t, s, name)); got != want {
			t.Errorf("%s needs %q, not %q", name, got, want)
		}
	}
}
