// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// disksOf is a server with a system on nvme0n1 and data on sda and sdb:
// on sda a file system, unknown bytes, a locked container, an empty
// partition and swap.
const disksOf = debianOn + `
[devices]
dev sda size=7814037168 rotational=1 model=EXAMPLE-HDD wwid=naa.5000cca0000000a1 vpd=V1G0AAAA dev=8:0
dev sda1 size=600000000 parent=sda part=1 start=2048 dev=8:1
dev sda2 size=600000000 parent=sda part=2 start=600002048 dev=8:2
dev sda3 size=600000000 parent=sda part=3 start=1200002048 dev=8:3
dev sda4 size=600000000 parent=sda part=4 start=1800002048 dev=8:4
dev sda5 size=600000000 parent=sda part=5 start=2400002048 dev=8:5
dev sdb size=7814037168 rotational=1 model=EXAMPLE-HDD wwid=naa.5000cca0000000b2 vpd=V1G0BBBB dev=8:16
dev sdb1 size=600000000 parent=sdb part=1 start=2048 dev=8:17
[signatures]
sig sda table=gpt tableid=aaaaaaaa-2222-4333-8444-555555555555
sig sda1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a label=data scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000001
sig sda2 status=2 scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000002
sig sda3 type=crypto_LUKS uuid=aaaaaaaa-0000-4000-8000-00000000000c scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000003
sig sda4 status=2 scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000004
sig sda5 type=swap uuid=aaaaaaaa-0000-4000-8000-00000000000e scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000005
sig sdb table=gpt tableid=bbbbbbbb-2222-4333-8444-555555555555
sig sdb1 type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup scheme=gpt part=bbbbbbbb-0000-4000-8000-000000000001
[unmounted]
super sda1 blocks=70000000 free=60000000 block=4096 meta=0
super sdb1 blocks=70000000 free=60000000 block=4096 meta=0
[samples]
sample sda2 75497472 75497472 700 ` + noise + `
sample sda4 75497472 75497472 0 ` + zeros + `
`

const noise = "a96dcd07f20ec6b4b9d5b0f0f5a1c3de00112233445566778899aabbccddeeff"

// bySection puts the records of sections that are there several times
// together.
func bySection(text string) string {
	lines, order, at := map[string][]string{}, []string{}, ""
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "[") {
			if at = l; lines[at] == nil {
				lines[at] = []string{}
				order = append(order, at)
			}
		} else if l != "" {
			lines[at] = append(lines[at], l)
		}
	}
	all := []string{"[about]", "[devices]", "[mounts]", "[signatures]", "[volumes]", "[sets]", "[unmounted]", "[systems]", "[samples]", "[folders]", "[writes]", "[limit]"}
	slices.SortStableFunc(order, func(a, b string) int { return slices.Index(all, a) - slices.Index(all, b) })
	var b strings.Builder
	for _, s := range order {
		b.WriteString(s + "\n" + strings.Join(lines[s], "\n") + "\n")
	}
	return b.String()
}

// edit changes a look: pairs of what is replaced and by what. A text that
// is not there fails the test; an empty one adds at the end.
func edit(t *testing.T, text string, pairs ...string) string {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i] == "" {
			text += "\n" + pairs[i+1]
			continue
		}
		if !strings.Contains(text, pairs[i]) {
			t.Fatalf("%q is not in the look", pairs[i])
		}
		text = strings.ReplaceAll(text, pairs[i], pairs[i+1])
	}
	return text
}

func server(t *testing.T, mode, text string, pairs ...string) *Survey {
	t.Helper()
	return look(t, mode, bySection(edit(t, text, pairs...)))
}

// TestCheck is rule 4's table and what goes with it: the decision is made
// from a look, and compared with another one.
func TestCheck(t *testing.T) {
	const sda = "sda=system"
	for name, c := range map[string]struct {
		uses string
		then []string // changes to disksOf at the decision
		now  []string // further changes since
		mode string   // of the second look: rescue unless said
		want string
	}{
		"nothing changed":                     {sda, nil, nil, "", ""},
		"nothing changed, everything erased":  {"", nil, nil, "", ""},
		"the same contents at another place":  {sda, nil, []string{"start=2048 dev=8:1\n", "start=4096 dev=8:1\n", "part=aaaaaaaa-0000-4000-8000-000000000001", "part=aaaaaaaa-0000-4000-8000-0000000000f1"}, "", ""},
		"the same contents on the other disk": {"sda=system sdb=erase", nil, []string{"uuid=aaaaaaaa-0000-4000-8000-00000000000a label=data", "status=2", "uuid=bbbbbbbb-0000-4000-8000-00000000000a", "uuid=aaaaaaaa-0000-4000-8000-00000000000a", "type=xfs", "type=ext4", "sig sda1 type=ext4", "sig sda1", "", "[samples]\nsample sda1 75497472 75497472 0 " + zeros}, "", ""},
		"the place is blank":                  {sda, nil, []string{"sig sda1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a label=data", "sig sda1 status=2", "", "[samples]\nsample sda1 75497472 75497472 0 " + zeros}, "", ""},
		"the thing is not there": {sda, nil, []string{"dev sda1 size=600000000 parent=sda part=1 start=2048 dev=8:1\n", "",
			"sig sda1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a label=data scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000001\n", ""}, "", ""},
		"other contents at the same place": {sda, nil, []string{"type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a label=data", "type=xfs uuid=aaaaaaaa-0000-4000-8000-0000000000ff label=new"}, "",
			`other-contents: sda1 holds something else than when this was decided: xfs "new"; it was ext4`},
		"another file system of the same kind": {sda, nil, []string{"uuid=aaaaaaaa-0000-4000-8000-00000000000a", "uuid=aaaaaaaa-0000-4000-8000-0000000000ff"}, "",
			`other-contents: sda1 holds something else than when this was decided: ext4 "data"; it was ext4`},
		"L1: a database writes to the raw partition that held ext4": {sda, nil, []string{"sig sda1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a label=data", "sig sda1 status=2", "", "[samples]\nsample sda1 75497472 75497472 700 " + noise}, "",
			"other-contents: sda1 holds something else than when this was decided: bytes nobody can name; it was ext4"},
		"other unknown bytes at the same place": {sda, nil, []string{"700 " + noise, "900 " + noise}, "", ""},
		"a file system where unknown bytes were": {sda, nil, []string{"sig sda2 status=2", "sig sda2 type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000ff"}, "",
			"other-contents: sda2 holds something else than when this was decided: ext4; it was bytes nobody can name"},
		"unknown bytes where nothing was": {sda, nil, []string{"sample sda4 75497472 75497472 0 " + zeros, "sample sda4 75497472 75497472 700 " + noise}, "",
			"new-thing: sda4 on V1G0AAAA (bytes nobody can name, 307 GB) is new. It would be lost"},
		"a file system where swap was": {sda, nil, []string{"type=swap uuid=aaaaaaaa-0000-4000-8000-00000000000e", "type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000e"}, "",
			`new-thing: sda5 on V1G0AAAA (ext4, 307 GB) is new. It would be lost`},
		"new swap and a new empty partition": {sda, nil, []string{"", "[devices]\ndev sda6 size=600000 parent=sda part=6 start=3000002048\ndev sda7 size=600000 parent=sda part=7 start=3100002048\n[signatures]\nsig sda6 type=swap uuid=aaaaaaaa-0000-4000-8000-0000000000f6 scheme=gpt\nsig sda7 status=2 scheme=gpt\n[samples]\nsample sda7 75497472 75497472 0 " + zeros}, "", ""},
		"a new partition with a file system": {sda, nil, []string{"", "[devices]\ndev sda6 size=78125000 parent=sda part=6 start=3000002048\n[signatures]\nsig sda6 type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000f6 label=mail scheme=gpt"}, "",
			`new-thing: "mail" on V1G0AAAA (ext4, 40 GB) is new. It would be lost`},
		"a new partition on a disk that stays": {sda, nil, []string{"", "[devices]\ndev sdb2 size=600000 parent=sdb part=2 start=3000002048\n[signatures]\nsig sdb2 type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000f6 scheme=gpt"}, "", ""},

		"a locked container is open now": {sda, nil, []string{"", "[devices]\ndev dm-0 size=599990000 slaves=sda3 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-vault\n[signatures]\nsig dm-0 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001"}, "", ""},
		"an open container is locked now": {sda, []string{"", "[devices]\ndev dm-0 size=599990000 slaves=sda3 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-vault\n[signatures]\nsig dm-0 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001"},
			[]string{"dev dm-0 size=599990000 slaves=sda3 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-vault\n", "", "sig dm-0 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001", ""}, "", ""},
		"an open container holds something else": {sda, []string{"", "[devices]\ndev dm-0 size=599990000 slaves=sda3 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-vault\n[signatures]\nsig dm-0 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001"},
			[]string{"sig dm-0 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001", "sig dm-0 type=xfs uuid=cccccccc-0000-4000-8000-000000000002"}, "",
			"other-contents: vault holds something else than when this was decided: xfs; it was ext4"},
		"another container in the same place": {sda, nil, []string{"uuid=aaaaaaaa-0000-4000-8000-00000000000c", "uuid=aaaaaaaa-0000-4000-8000-0000000000fc"}, "",
			"other-contents: sda3 holds something else than when this was decided: an encrypted container; it was an encrypted container"},

		"L6: a volume is in use now": {sda, nil, []string{"", "[mounts]\nmount 8:1 ext4 / /srv/new /dev/sda1 -\nused /dev/sda1 /dev/sda1 40000000"}, FromRunning,
			"in-use: sda1 is mounted now; nobody used it when this was decided"},
		"a rescue system that mounts it does not use it": {sda, nil, []string{"", "[mounts]\nmount 8:1 ext4 / /mnt /dev/sda1 -"}, FromRescue, ""},

		"names changed from one boot to the next": {sda, nil, []string{"sda", "sdX", "sdb", "sda", "sdX", "sdb"}, "", ""},
		"a disk was replaced by a blank one": {sda, nil, []string{"dev sda1 size=600000000 parent=sda part=1 start=2048 dev=8:1\n", "", "naa.5000cca0000000a1", "naa.5000cca0000000c9", "V1G0AAAA", "V1G0CCCC"}, "",
			"disk-gone: the disk V1G0AAAA (EXAMPLE-HDD, 4 TB) is not there any more"},
		"a disk was replaced by one with the same made-up serial number and another size": {sda, nil, []string{"dev sda size=7814037168", "dev sda size=7814037160"}, "",
			"disk-gone: the disk V1G0AAAA (EXAMPLE-HDD, 4 TB) is not there any more"},
		"a disk that stays was replaced": {sda, nil, []string{"naa.5000cca0000000b2", "naa.5000cca0000000c9", "V1G0BBBB", "V1G0CCCC", "uuid=bbbbbbbb-0000-4000-8000-00000000000a", "uuid=cccccccc-0000-4000-8000-00000000000a", "part=bbbbbbbb", "part=cccccccc"}, "",
			`missing: "backup" on V1G0BBBB was to stay, and it is not there`},
		"a disk was added": {"", nil, []string{"", "[devices]\ndev sdc size=7814037168 vpd=V1G0DDDD\n[signatures]\nsig sdc type=ext4 uuid=dddddddd-0000-4000-8000-00000000000a"}, "", ""},
		"a disk has two paths now": {sda, nil, []string{"", "[devices]\ndev sdc size=7814037168 wwid=naa.5000cca0000000a1 vpd=V1G0AAAA\n[signatures]\nsig sdc table=gpt tableid=aaaaaaaa-2222-4333-8444-555555555555"}, "",
			"unusable: two of the disks are one disk seen twice (naa.5000cca0000000a1): ump does not install on multipath disks"},
		"a disk is read-only now": {sda, nil, []string{"model=EXAMPLE-HDD wwid=naa.5000cca0000000a1", "ro=1 wwid=naa.5000cca0000000a1"}, "", "unusable: V1G0AAAA is read-only"},

		"what was to stay is not there": {sda, nil, []string{"sig sdb1 type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup scheme=gpt part=bbbbbbbb-0000-4000-8000-000000000001\n", "", "dev sdb1 size=600000000 parent=sdb part=1 start=2048 dev=8:17\n", ""}, "",
			`missing: "backup" on V1G0BBBB was to stay, and it is not there`},
		"what was to stay was formatted: it is nobody's loss here": {sda, nil, []string{"uuid=bbbbbbbb-0000-4000-8000-00000000000a", "uuid=bbbbbbbb-0000-4000-8000-0000000000ff"}, "", ""},
		"what was to stay lies on a disk that goes": {sda, nil, []string{"uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup", "uuid=bbbbbbbb-0000-4000-8000-0000000000ff", "type=swap uuid=aaaaaaaa-0000-4000-8000-00000000000e", "type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup"}, "",
			`new-thing: "backup" (xfs, 307 GB) was to stay, and lies on V1G0AAAA now. It would be lost`},
		"the kept file system has its journal on the disk that goes by now": {sda, nil, []string{"sig sdb1 type=xfs", "sig sdb1 journal=aaaaaaaa-0000-4000-8000-0000000000ee type=ext4", "type=swap uuid=aaaaaaaa-0000-4000-8000-00000000000e", "type=jbd uuid=aaaaaaaa-0000-4000-8000-0000000000ee"}, "",
			"new-thing: sda5 on V1G0AAAA (jbd, 307 GB) is new. It would be lost\n" + `needs: "backup" on V1G0BBBB needs its journal on V1G0AAAA, which would be erased`},

		"a partition could not be read": {sda, nil, []string{"sig sda1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a label=data", "sig sda1 status=2", "", "[samples]\nsample sda1 75497472 4096 0 " + zeros}, "",
			"unread: sda1 could not be read: V1G0AAAA may be failing"},
		"the look did not end": {sda, nil, []string{"", "[limit]"}, "", "unread: the look did not end in its time, so there may be more than it saw"},
	} {
		t.Run(name, func(t *testing.T) {
			text := edit(t, disksOf, c.then...)
			d := decided(t, server(t, FromRunning, text), c.uses)
			mode := c.mode
			if mode == "" {
				mode = FromRescue
			}
			now := server(t, mode, text, c.now...)
			if got := differences(d.Check(now, nil)); got != c.want {
				t.Errorf("the differences are\n%s\nnot\n%s\nin\n%s", got, c.want, show(now))
			}
		})
	}
}

// TestGrowth: a listed thing may hold more than it did, within limits.
func TestGrowth(t *testing.T) {
	const gb = int64(1e9)
	for _, c := range []struct {
		name      string
		then, now int64
		want      string
	}{
		{"the same", 280 * gb, 280 * gb, ""},
		{"less", 280 * gb, 3 * gb, ""},
		{"more than a quarter, 5 GB", 8 * gb, 13 * gb, ""},
		{"more than a quarter, and a byte over 5 GB", 8 * gb, 13*gb + 1, "grew: sda1 holds 13 GB now; it was 8 GB"},
		{"a quarter", 80 * gb, 100 * gb, ""},
		{"a byte over a quarter", 80 * gb, 100*gb + 1, "grew: sda1 holds 100 GB now; it was 80 GB"},
		{"100 GB of a large one", 10000 * gb, 10100 * gb, ""},
		{"a byte over 100 GB", 10000 * gb, 10100*gb + 1, "grew: sda1 holds 10 TB now; it was 10 TB"},
		{"L4: 10 TB, and 2 TB more since", 10000 * gb, 12000 * gb, "grew: sda1 holds 12 TB now; it was 10 TB"},
		{"not known when it was decided", -1, 900 * gb, ""},
		{"not known now", 280 * gb, -1, ""},
		{"nothing then", 0, 5 * gb, ""},
		{"nothing then, much now", 0, 380 * gb, "grew: sda1 holds 380 GB now; it was 0 B"},
	} {
		a, b := server(t, FromRunning, disksOf), server(t, FromRunning, disksOf)
		thingNamed(t, a, "sda1").Used, thingNamed(t, b, "sda1").Used = c.then, c.now
		if got := differences(decided(t, a, "sda=system").Check(b, nil)); got != c.want {
			t.Errorf("%s: the differences are %q, not %q", c.name, got, c.want)
		}
	}
}

// TestCheckFolders: a folder with data on a root that goes was not there
// when it was decided.
func TestCheckFolders(t *testing.T) {
	a := server(t, FromRunning, debianOn)
	d := decided(t, a, "")
	b := server(t, FromRunning, debianOn)
	root := thingNamed(t, b, "nvme0n1p3")
	root.Folders = []Folder{{Path: "/srv", Size: 94e6, Data: true}, {Path: "/usr", Size: 1e9}, {Path: "/var/lib/docker", Size: -1, Data: true}}
	want := "new-thing: /srv (94 MB) on nvme0n1p3 is new. It would be lost\nnew-thing: /var/lib/docker (size not known) on nvme0n1p3 is new. It would be lost"
	if got := differences(d.Check(b, nil)); got != want {
		t.Errorf("the differences are %s", got)
	}
	if d := decided(t, b, ""); differences(d.Check(b, nil)) != "" || !d.Loses() {
		t.Error("the folders of the decision count as new, or as nothing")
	}
	if d.Loses() {
		t.Error("a system alone counts as something known")
	}
}

// groupOn is a server with a volume group "data" over sda and sdb.
var groupOn = withGroup(debianOn)

// TestCheckGroups: volumes, and groups that stay whole or go whole.
func TestCheckGroups(t *testing.T) {
	const both = "sda=system sdb=system"
	mail := []string{"[devices]\n", "[devices]\ndev dm-5 size=78125000 slaves=sda virtual=1 dm=data-mail dmuuid=LVM-sssss1lv0006\n",
		"[signatures]\n", "[signatures]\nsig dm-5 type=ext4 uuid=22222222-0000-4000-8000-000000000006\n", "[volumes]\n", "[volumes]\nlv sssss1 lv0006 40000000000 linear ~ ~ mail ~ /dev/sda(900000)\n"}
	for name, c := range map[string]struct {
		uses string
		now  []string
		mode string
		want string
	}{
		"nothing changed":         {both, nil, "", ""},
		"a new volume":            {both, mail, "", "new-thing: data/mail (40 GB) is new. It would be lost"},
		"a new volume that stays": {"nvme0n1=system", mail, "", ""},
		"a new volume that is not active": {both, []string{"[volumes]\n", "[volumes]\nlv sssss1 lv0006 40000000000 linear ~ ~ mail ~ /dev/sda(900000)\n"}, "",
			"new-thing: data/mail (40 GB) is new. It would be lost"},
		"a snapshot goes with its origin": {both, []string{"[devices]\n", "[devices]\ndev dm-5 size=195312500 slaves=sda virtual=1 dm=data-snap dmuuid=LVM-sssss1lv0006\n",
			"[signatures]\n", "[signatures]\nsig dm-5 type=ext4 uuid=22222222-0000-4000-8000-000000000002\n", "[volumes]\n", "[volumes]\nlv sssss1 lv0006 100000000000 linear ~ backup snap ~ /dev/sda(900000)\n"}, "", ""},
		"a volume that was read is closed now": {both, []string{"dev dm-0 dev=254:0 size=2929687500 slaves=sda,sdb virtual=1 dm=data-pg dmuuid=LVM-sssss1lv0001\n", "", "sig dm-0 type=xfs uuid=22222222-0000-4000-8000-000000000001 label=pgdata\n", "",
			"mount 254:0 xfs / /var/lib/postgresql /dev/mapper/data-pg -\nused /dev/mapper/data-pg /dev/mapper/data-pg 719628906\n", ""}, "", ""},
		"an empty volume is closed now": {both, []string{"dev dm-4 size=195312500 slaves=sdb virtual=1 dm=data-vm2 dmuuid=LVM-sssss1lv0005\n", "", "sig dm-4 status=2\n", ""}, "", ""},
		"a volume was formatted again": {both, []string{"uuid=22222222-0000-4000-8000-000000000002", "uuid=22222222-0000-4000-8000-0000000000ff"}, "",
			"other-contents: data/backup holds something else than when this was decided: ext4; it was ext4"},
		"L1: a volume that held a file system holds raw bytes": {both, []string{"sig dm-1 type=ext4 uuid=22222222-0000-4000-8000-000000000002", "sig dm-1 status=2", "[samples]\n", "[samples]\nsample dm-1 75497472 75497472 700 " + noise + "\n"}, "",
			"other-contents: data/backup holds something else than when this was decided: bytes nobody can name; it was ext4"},
		"L6: a volume is in use now": {both, []string{"[mounts]\n", "[mounts]\nmount 254:1 ext4 / /backup /dev/mapper/data-backup -\n", "dev dm-1 size", "dev dm-1 dev=254:1 size"}, FromRunning,
			"in-use: data/backup is mounted now; nobody used it when this was decided"},
		"L8: the group reaches a disk that stays by now": {"nvme0n1=system", []string{"dev nvme0n1p3 ", "dev nvme0n1p4 size=614400 parent=nvme0n1 part=4 start=999000000\ndev nvme0n1p3 ", "[signatures]\n", "[signatures]\nsig nvme0n1p4 type=LVM2_member uuid=cccccc-pv scheme=gpt\n",
			"[volumes]\n", "[volumes]\npv cccccc-pv sssss1 a-- /dev/nvme0n1p4\n"}, "",
			"new-thing: nvme0n1p4 on S4GENA0M100001 (a part of a volume group, 315 MB) is new. It would be lost\n" +
				`needs: "data" needs its part on S4GENA0M100001, which would be erased, and its part on V1G0AAAA and V1G0BBBB stays`},
		"L8: the group that goes has a part on a new disk": {both, []string{"[devices]\n", "[devices]\ndev sdc size=7814037168 vpd=V1G0DDDD\n", "[signatures]\n", "[signatures]\nsig sdc type=LVM2_member uuid=cccccc-pv\n",
			"[volumes]\n", "[volumes]\npv cccccc-pv sssss1 a-- /dev/sdc\n"}, "",
			`needs: "data" needs its part on V1G0AAAA and V1G0BBBB, which would be erased, and its part on V1G0DDDD stays`},
		"a disk of the group that stays is lost": {"nvme0n1=system", []string{"dev sdb size=7814037168 rotational=1 vendor=ATA model=EXAMPLE-HDD wwid=naa.5000cca0000000b2 vpd=V1G0BBBB\n", "", "sig sdb type=LVM2_member uuid=bbbbbb-pv\n", "", "/dev/sdb", "[unknown]", "slaves=sda,sdb", "slaves=sda", "slaves=sdb", "slaves=sda"}, "",
			"missing: sdb on V1G0BBBB was to stay, and it is not there"},
		"the volumes cannot be listed any more": {both, []string{"ran lvs 0", "ran lvs 5"}, "",
			"unread: the volumes of LVM on V1G0AAAA could not be listed: there may be more than were decided about\nunread: the volumes of LVM on V1G0BBBB could not be listed: there may be more than were decided about"},
	} {
		t.Run(name, func(t *testing.T) {
			d := decided(t, look(t, FromRunning, groupOn), c.uses)
			mode := c.mode
			if mode == "" {
				mode = FromRescue
			}
			now := look(t, mode, edit(t, groupOn, c.now...))
			if got := differences(d.Check(now, nil)); got != c.want {
				t.Errorf("the differences are\n%s\nnot\n%s\nin\n%s", got, c.want, show(now))
			}
		})
	}

	// decided where the volumes could not be listed: what is found later goes
	// with the group, and the decision says so
	a := look(t, FromRunning, edit(t, groupOn, "ran lvs 0", "ran lvs 5", "lv sssss1 lv0002 100000000000 linear ~ ~ backup ~ /dev/sda(400000)\n", ""))
	d, p := a.Decide(wish(t, a, both))
	if d == nil || !strings.Contains(itemNamed(t, d.Gone, "sda").Text, "could not be listed") || !slices.ContainsFunc(p.Warnings, func(n Note) bool { return n.Code == NoteUnlisted }) {
		t.Fatalf("the plan is %+v", p)
	}
	if got := differences(d.Check(look(t, FromRescue, edit(t, groupOn, mail...)), nil)); got != "" {
		t.Errorf("the differences are %s", got)
	}
}

// TestCheckAstray: things of which nobody can tell on which disk they lie.
// They are not passed over while anything is written to.
func TestCheckAstray(t *testing.T) {
	const both = "sda=system sdb=system"
	const pvs = "pv aaaaaa-pv sssss1 a-- /dev/sda\npv bbbbbb-pv sssss1 a-- /dev/sdb\n"
	noPVs := []string{pvs, "", "ran pvs 0", "ran pvs 5"}
	const mail = "lv sssss1 lv0006 40000000000 raid1 ~ ~ mail ~ mail_rimage_0(0)\n"
	// the rescue system opened none of the volumes
	closed := func(text string) string {
		var out []string
		for _, l := range strings.Split(text, "\n") {
			if f := strings.Fields(l); len(f) < 2 || !strings.HasPrefix(f[1], "dm-") && !strings.Contains(l, "/dev/mapper/") {
				out = append(out, l)
			}
		}
		return strings.Join(out, "\n")
	}
	const unlisted = "unread: the volumes of LVM on V1G0AAAA could not be listed: there may be more than were decided about\nunread: the volumes of LVM on V1G0BBBB could not be listed: there may be more than were decided about"
	for name, c := range map[string]struct {
		uses, now, want string
	}{
		"pvs failed":                         {both, edit(t, groupOn, noPVs...), unlisted},
		"pvs failed, all volumes closed":     {both, edit(t, closed(groupOn), noPVs...), unlisted},
		"pvs failed, and the group stays":    {"nvme0n1=system", edit(t, closed(groupOn), noPVs...), ""},
		"pvs failed, and a volume is new":    {both, edit(t, groupOn, append(noPVs, "[volumes]\n", "[volumes]\n"+mail)...), unlisted + "\nnew-thing: data/mail (40 GB) is new. It would be lost"},
		"the same, and all are closed":       {both, edit(t, closed(groupOn), append(noPVs, "[volumes]\n", "[volumes]\n"+mail)...), unlisted + "\nnew-thing: data/mail (40 GB) is new, and nobody can tell on which disk it lies. It may be lost"},
		"pvs missed a disk and says no word": {both, edit(t, closed(groupOn), "pv bbbbbb-pv sssss1 a-- /dev/sdb\n", ""), "unread: the volumes of LVM on V1G0BBBB could not be listed: there may be more than were decided about"},
		"a new volume on a disk that is not here": {both, edit(t, groupOn, "[volumes]\n", "[volumes]\nlv sssss1 lv0006 40000000000 linear ~ ~ mail ~ [unknown](0)\n"),
			"new-thing: data/mail (40 GB) is new. It would be lost"},
		"the same, and its group stays": {"nvme0n1=system", edit(t, groupOn, "[volumes]\n", "[volumes]\nlv sssss1 lv0006 40000000000 linear ~ ~ mail ~ [unknown](0)\n"), ""},
	} {
		d := decided(t, look(t, FromRunning, groupOn), c.uses)
		now := look(t, FromRescue, c.now)
		if got := differences(d.Check(now, nil)); got != c.want {
			t.Errorf("%s: the differences are\n%s\nnot\n%s\nin\n%s", name, got, c.want, show(now))
		}
	}

	// without vgs a group is still one
	s := look(t, FromRunning, edit(t, groupOn, "vg sssss1 8001427603456 4000000000000 0 data\n", "", "ran vgs 0", "ran vgs 124"))
	if _, p := s.Decide(wish(t, s, "sda=system")); problems(p) != `disks[2].use: "sssss1" lies on V1G0AAAA and V1G0BBBB: choose the same for both` {
		t.Errorf("without vgs: %s", problems(p))
	}

	// the word of a server that nobody could look at before
	old := edit(t, debianOn, "mount 259:3 ext4 / / /dev/nvme0n1p3 -\nused /dev/nvme0n1p3 /dev/nvme0n1p3 3027344\nswap /dev/nvme0n1p2\n", "", "system - ", "system nvme0n1p3 ", "", "space nvme0n1p3 3027344")
	d, err := Blind(Wish{Way: WayErase, Allow: AllowOldSystem}, Machine{})
	if err != nil {
		t.Fatal(err)
	}
	if got := differences(d.Check(look(t, FromRescue, old), nil)); got != "" {
		t.Errorf("an old system: %s", got)
	}
	const secret = "[devices]\ndev dm-9 size=2000000 virtual=1 dm=secret dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000f-secret\n[signatures]\nsig dm-9 type=ext4 uuid=ffffffff-0000-4000-8000-000000000001\n"
	if got := differences(d.Check(look(t, FromRescue, bySection(old+"\n"+secret)), nil)); got != `not-blank: the server was to be installed only if it is blank or has an old system and nothing else, and it has data: Debian 12, and ext4 on "secret", at least 3.1 GB used` {
		t.Errorf("an old system, and a file system that lies nowhere: %s", got)
	}
}

// TestCheckManyNotes: a survey has 64 notes at most, and what the look could
// not list is not among those that are cut off.
func TestCheckManyNotes(t *testing.T) {
	devices, signatures, volumes := "", "", ""
	for i := range 70 {
		devices += fmt.Sprintf("dev dm-%d size=2000000 slaves=sda virtual=1 dm=data-v%d dmuuid=LVM-sssss1lw%04d\n", 10+i, i, i)
		signatures += fmt.Sprintf("sig dm-%d type=crypto_LUKS uuid=33333333-0000-4000-8000-%012d\n", 10+i, i)
		volumes += fmt.Sprintf("lv sssss1 lw%04d 1024000000 linear ~ ~ v%d ~ /dev/sda(%d)\n", i, i, 900000+i)
	}
	text := edit(t, groupOn, "[devices]\n", "[devices]\n"+devices, "[signatures]\n", "[signatures]\n"+signatures, "[volumes]\n", "[volumes]\n"+volumes)
	const both = "sda=system sdb=system"
	failed := look(t, FromRescue, edit(t, text, "ran lvs 0", "ran lvs 5"))
	if len(failed.Notes) != maxNotes+1 || noted(failed, NoteMore) == "" || noted(failed, NoteUnlisted) == "" {
		t.Fatalf("the notes are %+v", failed.Notes)
	}
	const unlisted = "unread: the volumes of LVM on V1G0AAAA could not be listed: there may be more than were decided about\nunread: the volumes of LVM on V1G0BBBB could not be listed: there may be more than were decided about"
	d := decided(t, look(t, FromRunning, text), both)
	if got := differences(d.Check(failed, nil)); got != unlisted {
		t.Errorf("the differences are %s", got)
	}
	// many closed volumes alone stop nothing
	if got := differences(d.Check(look(t, FromRescue, text), nil)); got != "" {
		t.Errorf("nothing changed, and the differences are %s", got)
	}
	d, p := failed.Decide(wish(t, failed, both))
	if d == nil {
		t.Fatal(problems(p))
	}
	if it := itemNamed(t, d.Gone, "sda"); !it.Closed || !strings.HasSuffix(it.Text, "could not be listed, there may be more") || !slices.ContainsFunc(p.Warnings, func(n Note) bool { return n.Code == NoteUnlisted }) {
		t.Errorf("the item is %+v, the warnings are %+v", it, p.Warnings)
	}
}

// TestCheckClones is L3: an identity that is there twice counts together
// with its disk.
func TestCheckClones(t *testing.T) {
	part := func(disk, sn, fs string) string {
		return "[devices]\ndev " + disk + " size=1000215216 vpd=" + sn + "\ndev " + disk + "1 size=900000000 parent=" + disk + " part=1 start=2048\n[signatures]\nsig " + disk + " table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000001\n" +
			"sig " + disk + "1 type=ext4 uuid=" + fs + " scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000003\n"
	}
	const x, y = "aaaaaaaa-0000-4000-8000-000000000002", "aaaaaaaa-0000-4000-8000-0000000000ff"
	both := look(t, FromRunning, bySection(part("sda", "S1", x)+part("sdb", "S2", x)))
	one := look(t, FromRunning, bySection(part("sda", "S1", x)+"[devices]\ndev sdb size=1000215216 vpd=S2\n"))
	for name, c := range map[string]struct {
		then *Survey
		uses string
		now  string
		want string
	}{
		"erase the original, keep the copy":   {both, "sda=system", part("sda", "S1", x) + part("sdb", "S2", x), ""},
		"the names are swapped":               {both, "sda=system", part("sdb", "S1", x) + part("sda", "S2", x), ""},
		"the copy that stays is gone":         {both, "sda=system", part("sda", "S1", x), "missing: sdb1 on S2 was to stay, and it is not there"},
		"the original is gone, the copy here": {both, "sda=system", part("sda", "S2", x), "disk-gone: the disk S1 (512 GB) is not there any more"},
		"erase both":                          {both, "", part("sda", "S1", x) + part("sdb", "S2", x), ""},
		"erase both, and one holds another":   {both, "", part("sda", "S1", x) + part("sdb", "S2", y), "other-contents: sdb1 holds something else than when this was decided: ext4; it was ext4"},
		"copied since it was decided":         {one, "sda=system sdb=erase", part("sda", "S1", x) + part("sdb", "S2", x), "new-thing: sdb1 on S2 (ext4, 461 GB) is new. It would be lost"},
	} {
		d := decided(t, c.then, c.uses)
		now := look(t, FromRescue, bySection(c.now))
		if got := differences(d.Check(now, nil)); got != c.want {
			t.Errorf("%s: the differences are\n%s\nnot\n%s", name, got, c.want)
		}
	}

	// copies on disks that nothing tells apart
	blind := func(uses string) (*Survey, *Plan) {
		s := look(t, FromRunning, bySection(strings.ReplaceAll(part("vda", "", x)+part("vdb", "", x), "vpd=", "")))
		_, p := s.Decide(wish(t, s, uses))
		return s, p
	}
	if _, p := blind("vda=system"); problems(p) != "disks[0].use: two disks of 512 GB cannot be told apart" {
		t.Errorf("the problems are %s", problems(p))
	}
	if s, p := blind("vda=system vdb=system"); len(p.Problems) > 0 || differences(decided(t, s, "").Check(s, nil)) != "" {
		t.Errorf("both are erased, and the problems are %s", problems(p))
	}
}

// TestCheckMachine is I5: the disks are in another machine.
func TestCheckMachine(t *testing.T) {
	s := server(t, FromRunning, disksOf)
	s.Machine = Machine{Vendor: "Example", Serial: "SN-1", UUID: "4c4c4544-0000-1000-8000-000000000001"}
	d := decided(t, s, "")
	for _, c := range []struct {
		m    Machine
		want string
	}{
		{s.Machine, ""},
		{Machine{Serial: "sn-1", UUID: "4C4C4544-0000-1000-8000-000000000001"}, ""},
		{Machine{}, ""},
		{Machine{UUID: "4c4c4544-0000-1000-8000-000000000002"}, "other-machine: this is another machine than the one that was decided about"},
		{Machine{Serial: "SN-2", UUID: s.Machine.UUID}, "other-machine: this is another machine than the one that was decided about"},
	} {
		now := server(t, FromRescue, disksOf)
		now.Machine = c.m
		if got := differences(d.Check(now, nil)); got != c.want {
			t.Errorf("%+v: the differences are %q", c.m, got)
		}
		if targets, diffs := d.Targets(now, nil); differences(diffs) != c.want || (targets == nil) != (c.want != "") {
			t.Errorf("%+v: the targets are %+v", c.m, targets)
		}
	}
}

// TestCheckIdentities are I1 to I4 and I6: what a disk is known by.
func TestCheckIdentities(t *testing.T) {
	disk := func(name, fields, fs string) string {
		return "[devices]\ndev " + name + " " + fields + "\n[signatures]\nsig " + name + " type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000" + fs + "\n"
	}
	blank := func(name, fields string) string {
		return "[devices]\ndev " + name + " " + fields + "\n[signatures]\nsig " + name + " status=2\n[samples]\nsample " + name + " 75497472 75497472 0 " + zeros + "\n"
	}
	for name, c := range map[string]struct {
		then, uses, now, want string
		paths                 string
	}{
		"I1: the names change from boot to boot": {disk("nvme0n1", "size=1000 nvme=S1", "01") + disk("nvme1n1", "size=1000 nvme=S2", "02"), "nvme0n1=system",
			disk("nvme1n1", "size=1000 nvme=S1", "01") + disk("nvme0n1", "size=1000 nvme=S2", "02"), "", "/dev/nvme1n1"},
		"I2: the WWID has another form in the rescue system's kernel": {disk("nvme0n1", "size=1000 nvme=S1 wwid=eui.0025388b91d0aaaa", "01"), "nvme0n1=system",
			disk("nvme0n1", "size=1000 nvme=S1 wwid=uuid.12345678-0000-4000-8000-00000000000a", "01"), "", "/dev/nvme0n1"},
		"I3: two serial numbers of one disk": {disk("sda", "size=1000 vpd=V1 udev=ST4000_V1", "01"), "sda=system", disk("sda", "size=1000 vpd=V1", "01"), "", "/dev/sda"},
		"I3: only serial numbers of other kinds": {disk("sda", "size=1000 vpd=V1", "01"), "sda=system", disk("sda", "size=1000 udev=V1", "01"),
			"disk-gone: the disk V1 (512 KB) is not there any more", ""},
		"I4: a replaced disk with the same contents": {disk("sda", "size=1000 vpd=V1", "01"), "sda=system", disk("sda", "size=1000 vpd=V2", "01"),
			"disk-gone: the disk V1 (512 KB) is not there any more", ""},
		"I4: a volume of the provider is attached": {disk("sda", "size=1000 vpd=V1", "01"), "", disk("sda", "size=1000 vpd=V1", "01") + disk("sdb", "size=1000 vpd=V9 vendor=HC model=Volume", "02"), "", "/dev/sda"},
		"I6: no serial numbers, known by the contents": {disk("vda", "size=1000", "01") + disk("vdb", "size=1000", "02"), "vda=system",
			disk("vdb", "size=1000", "01") + disk("vda", "size=1000", "02"), "", "/dev/vdb"},
		"I6: no serial numbers, two blank disks with one use": {blank("vda", "size=1000") + blank("vdb", "size=1000"), "vda=system vdb=system",
			blank("vdc", "size=1000") + blank("vdb", "size=1000"), "", "/dev/vdb /dev/vdc"},
		"I6: no serial numbers, and a third blank disk since": {blank("vda", "size=1000") + blank("vdb", "size=1000"), "vda=system vdb=system",
			blank("vda", "size=1000") + blank("vdb", "size=1000") + blank("vdc", "size=1000"), "not-apart: 3 disks of 512 KB cannot be told apart", ""},
		"I6: no serial numbers, one of two blank disks is lost": {blank("vda", "size=1000") + blank("vdb", "size=1000"), "vda=system vdb=system",
			blank("vda", "size=1000"), "disk-gone: 1 of 2 disks of 512 KB are not there any more", ""},
		"I6: no serial number, and other contents": {disk("vda", "size=1000", "01"), "vda=system", disk("vda", "size=1000", "02"),
			"disk-gone: a disk (512 KB) is not there any more", ""},
		"I6: no serial number, and blank by now": {disk("vda", "size=1000", "01"), "vda=system", blank("vda", "size=1000"), "", "/dev/vda"},
	} {
		d := decided(t, look(t, FromRunning, bySection(c.then)), c.uses)
		now := look(t, FromRescue, bySection(c.now))
		if got := differences(d.Check(now, nil)); got != c.want {
			t.Errorf("%s: the differences are\n%s\nnot\n%s", name, got, c.want)
		}
		targets, diffs := d.Targets(now, nil)
		if differences(diffs) != c.want {
			t.Errorf("%s: Targets says %s", name, differences(diffs))
		}
		if c.want == "" {
			var paths []string
			for _, x := range targets.System {
				paths = append(paths, x.Path)
			}
			if got := strings.Join(paths, " "); got != c.paths {
				t.Errorf("%s: the targets are %s", name, got)
			}
		}
	}
}

// TestCheckNameless: disks without a serial number, a WWID and a GUID, on
// which nothing has an identity that a decision lists: unknown bytes, or
// swap. Such a disk is found again while it is the only one that fits.
func TestCheckNameless(t *testing.T) {
	whole := func(sectors int, sig, sample string) func(string) string {
		return func(disk string) string {
			text := fmt.Sprintf("[devices]\ndev %s size=%d\n[signatures]\nsig %s %s\n", disk, sectors, disk, sig)
			if sample != "" {
				text += "[samples]\nsample " + disk + " " + sample + "\n"
			}
			return text
		}
	}
	const swap = "type=swap uuid=aaaaaaaa-0000-4000-8000-00000000000e"
	raw, blank := whole(41943040, "status=2", "75497472 75497472 700 "+noise), whole(41943040, "status=2", "75497472 75497472 0 "+zeros)
	unread, swaps := whole(41943040, "status=2", "75497472 4096 0 "+zeros), whole(41943040, swap, "")
	// an MBR has no GUID
	parts := func(second bool) func(string) string {
		return func(disk string) string {
			text := fmt.Sprintf("[devices]\ndev %[1]s size=41943040\ndev %[1]s1 size=20000000 parent=%[1]s part=1 start=2048\n[signatures]\nsig %[1]s table=dos tableid=1234abcd\nsig %[1]s1 status=2 scheme=dos\n"+
				"[samples]\nsample %[1]s1 75497472 75497472 700 %[2]s\n", disk, noise)
			if second {
				text += fmt.Sprintf("[devices]\ndev %[1]s2 size=20000000 parent=%[1]s part=2 start=20002048\n[signatures]\nsig %[1]s2 %[2]s scheme=dos\n", disk, swap)
			}
			return text
		}
	}
	swapPart := func(disk string) string {
		return fmt.Sprintf("[devices]\ndev %[1]s size=8388608\ndev %[1]s1 size=8000000 parent=%[1]s part=1 start=2048\n[signatures]\nsig %[1]s table=dos\nsig %[1]s1 %[2]s scheme=dos\n", disk, swap)
	}
	system := func(disk string) string {
		return fmt.Sprintf("[devices]\ndev %[1]s size=41943040\ndev %[1]s1 size=40000000 parent=%[1]s part=1 start=2048\n[signatures]\nsig %[1]s table=gpt tableid=aaaaaaaa-2222-4333-8444-555555555555\n"+
			"sig %[1]s1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a scheme=gpt part=aaaaaaaa-0000-4000-8000-000000000001\n", disk)
	}
	ext4 := whole(41943040, "type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000ff", "")
	const apart, lost = "not-apart: two disks of 21 GB cannot be told apart", "disk-gone: a disk (21 GB) is not there any more"
	for name, c := range map[string]struct {
		then, uses, now string // now is then, when empty
		want, paths     string
	}{
		"unknown bytes, everything erased":                   {raw("vda"), "", "", "", "/dev/vda"},
		"unknown bytes, chosen":                              {raw("vda"), "vda=system", "", "", "/dev/vda"},
		"unknown bytes in an MBR partition":                  {parts(false)("vda"), "", "", "", "/dev/vda"},
		"the same beside swap":                               {parts(true)("vda"), "", "", "", "/dev/vda"},
		"a disk that cannot be read":                         {unread("vda"), "", "", "", "/dev/vda"},
		"swap alone":                                         {swaps("vda"), "", "", "", "/dev/vda"},
		"a system, and a disk with swap":                     {system("vda") + whole(8388608, swap, "")("vdb"), "", "", "", "/dev/vda /dev/vdb"},
		"a system, and swap in an MBR partition":             {system("vda") + swapPart("vdb"), "", "", "", "/dev/vda /dev/vdb"},
		"the names have changed":                             {system("vda") + raw("vdb"), "vdb=system", system("vdb") + raw("vda"), "", "/dev/vda"},
		"unknown bytes and a blank disk, one use":            {raw("vda") + blank("vdb"), "", "", "", "/dev/vda /dev/vdb"},
		"the blank disk stays":                               {raw("vda") + blank("vdb"), "vda=system", "", "", "/dev/vda"},
		"the blank disk stays, and the names have changed":   {raw("vda") + blank("vdb"), "vda=system", raw("vdb") + blank("vda"), "", "/dev/vdb"},
		"the blank disk goes":                                {raw("vda") + blank("vdb"), "vdb=system", "", "", "/dev/vdb"},
		"two disks with unknown bytes, one use":              {raw("vda") + raw("vdb"), "", "", "", "/dev/vda /dev/vdb"},
		"blank by now":                                       {raw("vda"), "", blank("vda"), "", "/dev/vda"},
		"another disk with unknown bytes since":              {raw("vda"), "", raw("vda") + raw("vdb"), apart, ""},
		"a file system where unknown bytes were":             {raw("vda"), "", ext4("vda"), lost, ""},
		"unknown bytes where a file system was":              {ext4("vda"), "", raw("vda"), lost, ""},
		"unknown bytes where nothing was":                    {blank("vda"), "", raw("vda"), lost, ""},
		"a partition with unknown bytes, then the whole one": {parts(false)("vda"), "", raw("vda"), "new-thing: vda (bytes nobody can name, 21 GB) is new. It would be lost", ""},
	} {
		d := decided(t, look(t, FromRunning, bySection(c.then)), c.uses)
		if c.now == "" {
			c.now = c.then
		}
		now := look(t, FromRescue, bySection(c.now))
		if got := differences(d.Check(now, nil)); got != c.want {
			t.Errorf("%s: the differences are\n%s\nnot\n%s", name, got, c.want)
		}
		if c.want != "" {
			continue
		}
		targets, diffs := d.Targets(now, nil)
		if targets == nil {
			t.Errorf("%s: Targets says %s", name, differences(diffs))
			continue
		}
		var paths []string
		for _, x := range targets.System {
			paths = append(paths, x.Path)
		}
		if got := strings.Join(paths, " "); got != c.paths {
			t.Errorf("%s: the targets are %s, not %s", name, got, c.paths)
		}
	}

	// what nothing tells apart has one use; swap is nothing that a disk is
	// known by
	for name, c := range map[string]struct{ text, uses string }{
		"two disks with unknown bytes":            {raw("vda") + raw("vdb"), "vda=system vdb=erase"},
		"the same, and one stays":                 {raw("vda") + raw("vdb"), "vda=system"},
		"a disk with swap, and a blank one":       {swaps("vda") + blank("vdb"), "vda=system"},
		"a blank disk, and one with swap":         {blank("vda") + swaps("vdb"), "vda=system"},
		"a whole disk, and a partition in an MBR": {raw("vda") + parts(true)("vdb"), "vda=system"},
	} {
		s := look(t, FromRunning, bySection(c.text))
		if d, p := s.Decide(wish(t, s, c.uses)); d != nil || !strings.HasSuffix(problems(p), "use: two disks of 21 GB cannot be told apart") {
			t.Errorf("%s: the problems are %q", name, problems(p))
		}
	}
}

func TestTargets(t *testing.T) {
	s := look(t, FromRescue, "[devices]\ndev sdab size=10 vpd=S3\ndev sdb size=20 vpd=S2 wwid=naa.5000cca0000000b2\ndev nvme1n1 size=30 nvme=N2\ndev sdc size=40\ndev nvme0n1 size=50 nvme=N1 nguid=0025385a01b000010025385a01b00001\n"+
		"[signatures]\nsig sdab status=2\nsig sdb status=2\nsig nvme1n1 status=2\nsig nvme0n1 status=2\nsig sdc status=2\n[samples]\nsample sdab 5120 5120 0 "+zeros+"\nsample sdb 5120 5120 0 "+zeros+"\nsample nvme1n1 5120 5120 0 "+zeros+"\nsample nvme0n1 5120 5120 0 "+zeros+"\nsample sdc 5120 5120 0 "+zeros)
	got, diffs := decided(t, s, "sdab=system nvme1n1=system sdb=system nvme0n1=system sdc=erase").Targets(s, nil)
	if diffs != nil {
		t.Fatal(differences(diffs))
	}
	want := []Target{
		{Path: "/dev/nvme0n1", Serial: "n1", SerialKind: IDSerialNVMe, WWID: "eui.0025385a01b000010025385a01b00001", Size: 25600},
		{Path: "/dev/nvme1n1", Serial: "n2", SerialKind: IDSerialNVMe, Size: 15360},
		{Path: "/dev/sdab", Serial: "s3", SerialKind: IDSerialVPD, Size: 5120},
		{Path: "/dev/sdb", Serial: "s2", SerialKind: IDSerialVPD, WWID: "naa.5000cca0000000b2", Size: 10240},
	}
	for i := range want {
		want[i].Key = diskNamed(t, s, strings.TrimPrefix(want[i].Path, "/dev/")).Key
	}
	if !slices.Equal(got.System, want) || len(got.Erase) != 1 || got.Erase[0].Path != "/dev/sdc" || got.Erase[0].Serial != "" {
		t.Errorf("the targets are %+v", got)
	}

	// a disk whose name is no plain path
	s = look(t, FromRescue, "[devices]\ndev cciss!c0d0 size=10 vpd=S3\n[signatures]\nsig cciss!c0d0 status=2")
	if _, diffs := decided(t, s, "").Targets(s, nil); differences(diffs) != `unusable: S3 is called "cciss!c0d0": ump does not install on such disks` {
		t.Errorf("the differences are %s", differences(diffs))
	}
}

// TestCheckHalf is rule 10: an installation that failed after it began to
// write is tried again.
func TestCheckHalf(t *testing.T) {
	const given = "dddddddd-0000-4000-8000-000000000001"
	a := server(t, FromRunning, disksOf)
	half := func(d *Decision, tables ...string) *Written { return &Written{Disks: d.Write, Tables: tables} }
	// what the installer left: a new table, the parts of the new system
	newOn := func(disk, table string) []string {
		return []string{"[devices]\ndev " + disk + " size=7814037168 rotational=1 model=EXAMPLE-HDD wwid=naa.5000cca0000000a1 vpd=V1G0AAAA dev=8:0\ndev " + disk + "1 size=600000 parent=" + disk + " part=1 start=2048 dev=8:1\n" +
			"dev " + disk + "2 size=600000000 parent=" + disk + " part=2 start=700000 dev=8:2\n" +
			"[signatures]\nsig " + disk + " table=gpt tableid=" + table + "\nsig " + disk + "1 type=vfat uuid=DDDD-0001 scheme=gpt part=dddddddd-0000-4000-8000-00000000000a\n" +
			"sig " + disk + "2 type=ext4 uuid=dddddddd-0000-4000-8000-00000000000b scheme=gpt part=dddddddd-0000-4000-8000-00000000000c\n"}
	}
	// the server without sda
	var rest []string
	for _, l := range strings.Split(disksOf, "\n") {
		if !strings.Contains(l, " sda") {
			rest = append(rest, l)
		}
	}
	without := strings.Join(rest, "\n")
	bytes := "[devices]\ndev sda size=7814037168 vpd=V1G0AAAA\n[signatures]\nsig sda status=2\n[samples]\nsample sda 75497472 75497472 900 " + noise
	const ext4 = `other-contents: sda1 holds something else than when this was decided: vfat; it was ext4` + "\n" + `new-thing: sda2 on V1G0AAAA (ext4, 307 GB) is new. It would be lost`

	for name, c := range map[string]struct {
		mode, now string
		half      bool
		want      string
	}{
		"with the table that the installation gave it": {FromRescue, without + newOn("sda", given)[0], true, ""},
		"the same, and nobody says that it was tried":  {FromRescue, without + newOn("sda", given)[0], false, ext4},
		"L11: somebody gave it another table":          {FromRescue, without + newOn("sda", "dddddddd-0000-4000-8000-0000000000ff")[0], true, ext4},
		"it was erased, and has no table yet":          {FromRescue, without + bytes, true, ""},
		"it has no table, and nobody says it was tried": {FromRescue, without + bytes, false,
			"new-thing: sda on V1G0AAAA (bytes nobody can name, 4 TB) is new. It would be lost"},
		"L11: no table, and a file system over the whole disk": {FromRescue, without + strings.Replace(bytes, "sig sda status=2", "sig sda type=ext4 uuid=eeeeeeee-0000-4000-8000-00000000000a", 1), true,
			"new-thing: sda on V1G0AAAA (ext4, 4 TB) is new. It would be lost"},
		"L11: the system that runs starts from it": {FromRunning, strings.Replace(strings.Replace(without+newOn("sda", given)[0], "mount 259:3 ext4 / / /dev/nvme0n1p3 -", "mount 8:2 ext4 / / /dev/sda2 -", 1), "UUID=11111111-0000-4000-8000-00000000000b", "UUID=dddddddd-0000-4000-8000-00000000000b", 1), true, ext4},
		"L11: somebody mounted it":                 {FromRunning, without + newOn("sda", given)[0] + "[mounts]\nmount 8:2 ext4 / /srv /dev/sda2 -", true, ext4},
		"not written yet: checked as always":       {FromRescue, disksOf, true, ""},
		"not written yet, and something is new": {FromRescue, strings.Replace(disksOf, "type=ext4 uuid=aaaaaaaa-0000-4000-8000-00000000000a", "type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000ff", 1), true,
			`other-contents: sda1 holds something else than when this was decided: ext4 "data"; it was ext4`},
		"the disk that stays is checked as always": {FromRescue, strings.Replace(strings.Replace(without, "bbbbbbbb-0000-4000-8000-000000000001", "cccccccc-0000-4000-8000-000000000001", 1), "bbbbbbbb-0000-4000-8000-00000000000a", "cccccccc-0000-4000-8000-00000000000a", 1) + newOn("sda", given)[0], true,
			`missing: "backup" on V1G0BBBB was to stay, and it is not there`},
	} {
		d := decided(t, a, "sda=system")
		var h *Written
		if c.half {
			h = half(d, given)
		}
		now := look(t, c.mode, bySection(c.now))
		if got := differences(d.Check(now, h)); got != c.want {
			t.Errorf("%s: the differences are\n%s\nnot\n%s", name, got, c.want)
		}
	}

	// what is kept of a target is enough to find its disk again
	first := decided(t, a, "sda=system sdb=erase")
	targets, diffs := first.Targets(server(t, FromRescue, disksOf), nil)
	if diffs != nil || len(targets.System) != 1 || len(targets.Erase) != 1 {
		t.Fatalf("no targets: %s", differences(diffs))
	}
	refs := &Written{Disks: []DiskRef{targets.System[0].Ref(UseSystem), targets.Erase[0].Ref(UseErase)}, Tables: []string{given}}
	if got := differences(first.Check(server(t, FromRescue, without+newOn("sda", given)[0]), refs)); got != "" {
		t.Errorf("by its targets, tried again: %s", got)
	}

	// the same for a decision without a look, and for disks without a name
	for _, allow := range []string{AllowBlank, AllowOldSystem} {
		d, err := Blind(Wish{Way: WayErase, Allow: allow}, Machine{})
		if err != nil {
			t.Fatal(err)
		}
		now := look(t, FromRescue, bySection(strings.TrimPrefix(newOn("sda", given)[0], "\n")))
		h := &Written{Disks: []DiskRef{{Key: "d0000000000", IDs: []Identity{{IDSerialVPD, "v1g0aaaa"}}, Size: 7814037168 * 512}}, Tables: []string{given}}
		if got := differences(d.Check(now, h)); got != "" {
			t.Errorf("%s, tried again: %s", allow, got)
		}
		if got := d.Check(now, nil); len(got) != 1 || got[0].Code != DiffNotBlank {
			t.Errorf("%s, nobody says it was tried: %s", allow, differences(got))
		}
	}
	plain := func(fields string) *Survey {
		return look(t, FromRescue, "[devices]\ndev vda size=1000\ndev vda1 size=100 parent=vda part=1 start=8\n[signatures]\nsig vda table=gpt tableid="+fields)
	}
	d := decided(t, plain("aaaaaaaa-0000-4000-8000-000000000001\nsig vda1 type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000002 scheme=gpt"), "")
	after := plain(given + "\nsig vda1 type=ext4 uuid=dddddddd-0000-4000-8000-000000000002 scheme=gpt")
	if got := differences(d.Check(after, half(d, given))); got != "" {
		t.Errorf("a disk without a serial number, tried again: %s", got)
	}
	if targets, diffs = d.Targets(after, half(d, given)); targets == nil || len(targets.System) != 1 {
		t.Errorf("it is no target: %s", differences(diffs))
	}
	if got := differences(d.Check(after, half(d, "dddddddd-0000-4000-8000-0000000000ee"))); got != "disk-gone: a disk (512 KB) is not there any more" {
		t.Errorf("with another table: %s", got)
	}

	// disks that nothing tells apart: the attempt wrote to one of them, so
	// another one of the same size is not half-written
	vda := "[devices]\ndev vda size=1000\ndev vda1 size=100 parent=vda part=1 start=8\n[signatures]\nsig vda table=gpt tableid=" + given + "\nsig vda1 type=ext4 uuid=dddddddd-0000-4000-8000-000000000002 scheme=gpt\n"
	raw := func(disk string) string {
		return "[devices]\ndev " + disk + " size=1000\n[signatures]\nsig " + disk + " status=2\n[samples]\nsample " + disk + " 75497472 75497472 900 " + noise + "\n"
	}
	wrote := func(disks int) *Written {
		h := &Written{Tables: []string{given}}
		for i := range disks {
			h.Disks = append(h.Disks, DiskRef{Key: "d000000000" + string(rune('0'+i)), IDs: []Identity{}, Size: 512000})
		}
		return h
	}
	blank, err := Blind(Wish{Way: WayErase, Allow: AllowBlank}, Machine{})
	if err != nil {
		t.Fatal(err)
	}
	const refused = "not-blank: the server was to be installed only if it is blank, and nobody can tell what is on it: "
	for name, c := range map[string]struct {
		now   string
		wrote int
		want  string
	}{
		"its own disk":                  {vda, 1, ""},
		"its own disk, erased only":     {raw("vda"), 1, ""},
		"a second disk":                 {vda + raw("vdb"), 1, refused},
		"two disks, erased only":        {raw("vda") + raw("vdb"), 1, refused},
		"both are its own":              {vda + raw("vdb"), 2, ""},
		"both are its own, erased only": {raw("vda") + raw("vdb"), 2, ""},
		"a third one":                   {vda + raw("vdb") + raw("vdc"), 2, refused},
	} {
		got := differences(blank.Check(look(t, FromRescue, bySection(c.now)), wrote(c.wrote)))
		if c.want == "" && got != "" || !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: %q, not %q", name, got, c.want)
		}
	}
	// with a list, the other disk is neither taken for the first one nor
	// written to
	both := look(t, FromRescue, bySection(vda+raw("vdb")))
	if got := differences(d.Check(both, wrote(1))); got != "" {
		t.Errorf("a second disk beside the listed one: %s", got)
	}
	if targets, diffs = d.Targets(both, wrote(1)); targets == nil || len(targets.System) != 1 || targets.System[0].Path != "/dev/vda" || len(targets.Erase) != 0 {
		t.Errorf("a second disk beside the listed one: the targets are %+v %s", targets, differences(diffs))
	}
	if targets, diffs = d.Targets(look(t, FromRescue, bySection(raw("vda")+raw("vdb"))), wrote(1)); targets != nil || len(diffs) != 1 {
		t.Errorf("two disks, and one of them was the listed one: the targets are %+v %s", targets, differences(diffs))
	}

	// decided with unknown bytes, which another disk may hold by now: that
	// one is never taken for the listed one
	empty := func(disk string) string {
		return strings.Replace(raw(disk), "900 "+noise, "0 "+zeros, 1)
	}
	const apart = "not-apart: two disks of 512 KB cannot be told apart"
	for name, c := range map[string]struct {
		then, uses, now string
		mode            string
		want, paths     string
	}{
		"its table":                          {raw("vda"), "", vda, FromRescue, "", "/dev/vda"},
		"its table, and the disk that stays": {raw("vda") + empty("vdb"), "vda=system", vda + empty("vdb"), FromRescue, "", "/dev/vda"},
		"its table, and a new disk":          {raw("vda"), "", vda + raw("vdb"), FromRescue, apart, ""},
		"it runs, and there is a new disk":   {raw("vda"), "", vda + raw("vdb") + "[mounts]\nmount 8:2 ext4 / / /dev/vda1 -", FromRunning, apart, ""},
		"erased":                             {raw("vda"), "", raw("vda"), FromRescue, "", "/dev/vda"},
		"emptied":                            {raw("vda"), "", empty("vda"), FromRescue, "", "/dev/vda"},
		"emptied, and a new disk":            {raw("vda"), "", empty("vda") + raw("vdb"), FromRescue, apart, ""},
		"emptied, and a new empty disk":      {raw("vda"), "", empty("vda") + empty("vdb"), FromRescue, apart, ""},
		"two, one emptied, and a new disk": {raw("vda") + raw("vdb"), "", vda + empty("vdb") + raw("vdc"), FromRescue,
			"not-apart: 3 disks of 512 KB cannot be told apart", ""},
		"two, one not reached": {raw("vda") + raw("vdb"), "", vda + raw("vdb"), FromRescue, "", "/dev/vda /dev/vdb"},
	} {
		d := decided(t, look(t, FromRunning, bySection(c.then)), c.uses)
		now := look(t, c.mode, bySection(c.now))
		if got := differences(d.Check(now, half(d, given))); got != c.want {
			t.Errorf("unknown bytes, %s: the differences are\n%s\nnot\n%s", name, got, c.want)
		}
		targets, diffs := d.Targets(now, half(d, given))
		if c.want != "" {
			if targets != nil || differences(diffs) != c.want {
				t.Errorf("unknown bytes, %s: the targets are %+v %s", name, targets, differences(diffs))
			}
			continue
		}
		var paths []string
		for _, x := range targets.System {
			paths = append(paths, x.Path)
		}
		if got := strings.Join(paths, " "); got != c.paths {
			t.Errorf("unknown bytes, %s: the targets are %s, not %s", name, got, c.paths)
		}
	}
}

// TestCheckBlind are the decisions about servers that nobody could look at.
func TestCheckBlind(t *testing.T) {
	blank := look(t, FromRescue, "[devices]\ndev sda size=1000 vpd=V1\ndev sdb size=1000 vpd=V2 vendor=HC model=Volume\n[signatures]\nsig sda status=2\nsig sdb type=ext4 uuid=aaaaaaaa-0000-4000-8000-000000000001\n[samples]\nsample sda 75497472 75497472 0 "+zeros)
	old, data := look(t, FromRescue, edit(t, debianOn, "mount 259:3 ext4 / / /dev/nvme0n1p3 -\nused /dev/nvme0n1p3 /dev/nvme0n1p3 3027344\nswap /dev/nvme0n1p2\n", "", "system - ", "system nvme0n1p3 ", "", "space nvme0n1p3 3027344")), server(t, FromRunning, disksOf)
	if blank.Word() != Blank || old.Word() != OldSystem || data.Word() != HasData {
		t.Fatalf("the words are %s, %s, %s", blank.Word(), old.Word(), data.Word())
	}
	unknown := look(t, FromRescue, "[devices]\ndev sda size=1000 vpd=V1\n[signatures]\nsig sda status=2\n[samples]\nsample sda 75497472 75497472 900 "+noise)
	twice := look(t, FromRescue, "[devices]\ndev sda size=1000 vpd=V1\ndev sdb size=1000 vpd=V1\n[signatures]\nsig sda status=2\nsig sdb status=2\n[samples]\nsample sda 75497472 75497472 0 "+zeros+"\nsample sdb 75497472 75497472 0 "+zeros)
	noRoot := look(t, FromRunning, "[about]\nformat 1\nmode running\nuid 1000\n[devices]\ndev sda size=1000")
	for _, c := range []struct {
		allow string
		now   *Survey
		want  string
	}{
		{AllowBlank, blank, ""},
		{AllowBlank, old, "not-blank: the server was to be installed only if it is blank, and it has an old system: Debian 12 only, 3.1 GB used"},
		{AllowBlank, data, `not-blank: the server was to be installed only if it is blank, and it has data: Debian 12, and ext4 "data" and xfs "backup", at least 85 GB used`},
		{AllowBlank, unknown, "not-blank: the server was to be installed only if it is blank, and nobody can tell what is on it: one disk with unknown bytes: cannot tell what is in it"},
		{AllowOldSystem, blank, ""},
		{AllowOldSystem, old, ""},
		{AllowOldSystem, data, `not-blank: the server was to be installed only if it is blank or has an old system and nothing else, and it has data: Debian 12, and ext4 "data" and xfs "backup", at least 85 GB used`},
		{AllowAnything, data, ""},
		{AllowAnything, unknown, ""},
		{AllowAnything, twice, "unusable: two of the disks are one disk seen twice (V1): ump does not install on multipath disks"},
		{AllowAnything, noRoot, "unread: not looked at: the login is not root and has no sudo"},
		{AllowAnything, nil, "unread: not looked at"},
	} {
		d, err := Blind(Wish{Way: WayErase, Allow: c.allow}, Machine{UUID: "4c4c4544-0000-1000-8000-000000000001"})
		if err != nil {
			t.Fatal(err)
		}
		if got := differences(d.Check(c.now, nil)); got != c.want {
			t.Errorf("%s: the differences are\n%s\nnot\n%s", c.allow, got, c.want)
		}
		if d.Loses() != (c.allow == AllowAnything) {
			t.Errorf("%s: it loses something: %v", c.allow, d.Loses())
		}
	}
	// the provider's volume is no target
	d, _ := Blind(Wish{Way: WayErase, Allow: AllowAnything}, Machine{})
	if got, _ := d.Targets(blank, nil); len(got.System) != 1 || got.System[0].Path != "/dev/sda" {
		t.Errorf("the targets are %+v", got)
	}
	if got := d.Check(&Survey{Format: 1, Root: true, Machine: Machine{}}, nil); len(got) != 1 || got[0].Code != DiffDiskGone {
		t.Errorf("a server without disks: %s", differences(got))
	}
	for _, w := range []Wish{{Way: WayDisks, Allow: AllowBlank}, {Way: WayErase}, {Way: WayErase, Allow: AllowListed}, {Way: WayErase, Allow: AllowBlank, Volumes: []string{"d1"}}} {
		if d, err := Blind(w, Machine{}); err == nil || d != nil {
			t.Errorf("%+v was decided without a look", w)
		}
	}
}

// TestAfter: what was to stay, looked for after the installation.
func TestAfter(t *testing.T) {
	s := look(t, FromRunning, groupOn)
	d := decided(t, s, "nvme0n1=system")
	// the new system on nvme0n1, which opens no volume
	after := look(t, FromRunning, edit(t, groupOn, "11111111-2222-4333-8444-555555555555", "dddddddd-2222-4333-8444-555555555555", "11111111-0000-4000-8000", "dddddddd-0000-4000-8000",
		"dev dm-0 dev=254:0 size=2929687500 slaves=sda,sdb virtual=1 dm=data-pg dmuuid=LVM-sssss1lv0001\n", "", "sig dm-0 type=xfs uuid=22222222-0000-4000-8000-000000000001 label=pgdata\n", "",
		"mount 254:0 xfs / /var/lib/postgresql /dev/mapper/data-pg -\nused /dev/mapper/data-pg /dev/mapper/data-pg 719628906\n", ""))
	if got := differences(d.After(after)); got != "" {
		t.Errorf("after the installation: %s", got)
	}
	gone := look(t, FromRunning, edit(t, groupOn, "dev dm-1 size=195312500 slaves=sda virtual=1 dm=data-backup dmuuid=LVM-sssss1lv0002\n", "", "sig dm-1 type=ext4 uuid=22222222-0000-4000-8000-000000000002\n", "", "lv sssss1 lv0002 100000000000 linear ~ ~ backup ~ /dev/sda(400000)\n", ""))
	if got := differences(d.After(gone)); got != "missing: data/backup was to stay, and it is not there" {
		t.Errorf("a volume is lost: %s", got)
	}
	if got := d.After(nil); len(got) != 1 || got[0].Code != DiffUnread {
		t.Errorf("nobody looked: %s", differences(got))
	}

	// a volume in a container that the new system does not open
	const open = "dev dm-9 size=599990000 slaves=sda3 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-vault\n"
	const sig = "sig dm-9 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001\n"
	v := decided(t, server(t, FromRunning, disksOf+"[devices]\n"+open+"[signatures]\n"+sig), "nvme0n1=system")
	if itemNamed(t, v.Stays, "vault").Under == nil {
		t.Error("nothing says what the volume lies in")
	}
	if got := differences(v.After(server(t, FromRunning, disksOf))); got != "" {
		t.Errorf("the container is locked: %s", got)
	}
	if got := differences(v.Check(server(t, FromRescue, disksOf), nil)); got != "" {
		t.Errorf("the container is locked in the rescue system: %s", got)
	}
	// things in what no rescue system opens: a mirror of LVM, a cache, and
	// devices that only a program of the running system makes
	const mirror = `[devices]
dev sda size=7814037168 vpd=V1G0AAAA
dev sdb size=7814037168 vpd=V1G0BBBB
dev nvme0n1 size=1000215216 nvme=S4GENA0M100001
[signatures]
sig sda type=LVM2_member uuid=aaaaaa-pv
sig sdb type=LVM2_member uuid=bbbbbb-pv
sig nvme0n1 type=ext4 uuid=11111111-0000-4000-8000-00000000000b
[volumes]
pv aaaaaa-pv sssss1 a-- /dev/sda
pv bbbbbb-pv sssss1 a-- /dev/sdb
vg sssss1 8001427603456 4000000000000 0 data
lv sssss1 lv0001 1500000000000 raid1 ~ ~ secret ~ secret_rimage_0(0),secret_rimage_1(0)
lv sssss1 lvr001 1500000000000 linear ~ ~ [secret_rimage_0] ~ /dev/sda(0)
lv sssss1 lvr002 1500000000000 linear ~ ~ [secret_rimage_1] ~ /dev/sdb(0)
ran pvs 0
ran vgs 0
ran lvs 0
`
	const vault = `[devices]
dev dm-0 size=2929687500 slaves=sda,sdb virtual=1 dm=data-secret dmuuid=LVM-sssss1lv0001
dev dm-1 size=2929680000 slaves=dm-0 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-vault
[signatures]
sig dm-0 type=crypto_LUKS uuid=aaaaaaaa-0000-4000-8000-00000000000c
sig dm-1 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001
`
	const cache = `[devices]
dev sda size=7814037168 vpd=V1G0AAAA CACHE
dev sdb size=7814037168 vpd=V1G0BBBB CACHE
dev nvme0n1 size=1000215216 nvme=S4GENA0M100001
[signatures]
sig sda type=bcache uuid=eeeeeeee-0000-4000-8000-000000000005
sig sdb type=bcache uuid=eeeeeeee-0000-4000-8000-000000000006
sig nvme0n1 type=ext4 uuid=11111111-0000-4000-8000-00000000000b
`
	const cached = "[devices]\ndev bcache0 size=7814037000 slaves=sda virtual=1 CACHE\n[signatures]\nsig bcache0 type=xfs uuid=eeeeeeee-0000-4000-8000-000000000007\n"
	const set = "bcache=eeeeeeee-0000-4000-8000-000000000004"
	// the data of a container on sdb1, whose header is elsewhere
	bare := edit(t, disksOf, "type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup", "status=2", "", "[samples]\nsample sdb1 75497472 75497472 700 "+noise+"\n")
	const detached = "[devices]\ndev dm-5 size=599990000 slaves=sdb1 virtual=1 dm=far dmuuid=CRYPT-LUKS2-aaaaaaaa0000400080000000000000%s-far\n"
	const plain = "[signatures]\nsig dm-5 type=ext4 uuid=cccccccc-0000-4000-8000-000000000006\n"
	const inner = "[devices]\ndev dm-6 size=100000000 slaves=dm-5 virtual=1 dm=in-lv dmuuid=LVM-sssss2lv0001\n[signatures]\nsig dm-5 type=LVM2_member uuid=cccccc-pv\nsig dm-6 type=ext4 uuid=cccccccc-0000-4000-8000-000000000007\n" +
		"[volumes]\npv cccccc-pv sssss2 a-- /dev/mapper/far\nvg sssss2 300000000000 0 0 in\nlv sssss2 lv0001 51200000000 linear ~ ~ lv ~ /dev/mapper/far(0)\nran pvs 0\nran vgs 0\nran lvs 0\n"
	if s := server(t, FromRunning, bare+fmt.Sprintf(detached+plain, "0c")); needs(s, thingNamed(t, s, "sdb1")) != "sda3" {
		t.Fatal("sdb1 does not need its header on sda3")
	}
	for name, c := range map[string]struct {
		rescue, running string
		kept            string
		without         []string // the disks under it are gone
		want            string
	}{
		"LUKS in a mirror": {mirror, mirror + vault, "vault", []string{"dev sda size=7814037168 vpd=V1G0AAAA\n", "", "dev sdb size=7814037168 vpd=V1G0BBBB\n", "", "sig sda type=LVM2_member uuid=aaaaaa-pv\n", "", "sig sdb type=LVM2_member uuid=bbbbbb-pv\n", "",
			mirror[strings.Index(mirror, "pv aaaaaa"):strings.Index(mirror, "ran pvs")], ""},
			"missing: sda on V1G0AAAA was to stay, and it is not there\nmissing: sdb on V1G0BBBB was to stay, and it is not there\nmissing: data/secret was to stay, and it is not there\nmissing: vault was to stay, and it is not there"},
		"a cache": {strings.ReplaceAll(cache, " CACHE", ""), strings.ReplaceAll(cache+cached, "CACHE", set), "bcache0", []string{"dev sda size=7814037168 vpd=V1G0AAAA\n", "", "dev sdb size=7814037168 vpd=V1G0BBBB\n", "", "sig sda type=bcache uuid=eeeeeeee-0000-4000-8000-000000000005\n", "", "sig sdb type=bcache uuid=eeeeeeee-0000-4000-8000-000000000006\n", ""},
			"missing: sda on V1G0AAAA was to stay, and it is not there\nmissing: sdb on V1G0BBBB was to stay, and it is not there\nmissing: bcache0 was to stay, and it is not there"},
		"a partition in a volume": {strings.Replace(disksOf, "type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup", "status=0 table=gpt tableid=bbbbbbbb-0000-4000-8000-0000000000aa", 1) + "[samples]\nsample sdb1 75497472 75497472 1 " + noise,
			strings.Replace(disksOf, "type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup", "status=0 table=gpt tableid=bbbbbbbb-0000-4000-8000-0000000000aa", 1) + "[samples]\nsample sdb1 75497472 75497472 1 " + noise +
				"\n[devices]\ndev dm-4 size=1000000 slaves=sdb1 virtual=1 dm=sdb1p1 dmuuid=part1-of\n[signatures]\nsig dm-4 type=ext4 uuid=cccccccc-0000-4000-8000-000000000004", "sdb1p1",
			[]string{"tableid=bbbbbbbb-0000-4000-8000-0000000000aa", "tableid=bbbbbbbb-0000-4000-8000-0000000000bb"}, "missing: sdb1p1 was to stay, and it is not there"},
		"encrypted without a header": {disksOf, disksOf + "\n[devices]\ndev dm-4 size=599990000 slaves=sda2 virtual=1 dm=raw dmuuid=CRYPT-PLAIN-raw\n[signatures]\nsig dm-4 type=ext4 uuid=cccccccc-0000-4000-8000-000000000005", "raw",
			[]string{"part=aaaaaaaa-0000-4000-8000-000000000002", "part=aaaaaaaa-0000-4000-8000-0000000000f2"}, "missing: sda2 on V1G0AAAA was to stay, and it is not there\nmissing: raw was to stay, and it is not there"},
		"LUKS with its header on another disk, which is formatted": {bare, bare + fmt.Sprintf(detached+plain, "0c"), "far",
			[]string{"type=crypto_LUKS uuid=aaaaaaaa-0000-4000-8000-00000000000c", "type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000fc"}, "missing: far was to stay, and it is not there"},
		"LUKS with its header on another disk": {bare, bare + fmt.Sprintf(detached+plain, "0c"), "far",
			[]string{"part=bbbbbbbb-0000-4000-8000-000000000001", "part=bbbbbbbb-0000-4000-8000-0000000000f1"}, "missing: sdb1 on V1G0BBBB was to stay, and it is not there\nmissing: far was to stay, and it is not there"},
		"a volume in LUKS with its header on another disk, which is formatted": {bare, bare + fmt.Sprintf(detached+inner, "0c"), "in/lv",
			[]string{"type=crypto_LUKS uuid=aaaaaaaa-0000-4000-8000-00000000000c", "type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000fc"}, "missing: far was to stay, and it is not there\nmissing: in/lv was to stay, and it is not there"},
		"a volume in LUKS with its header in a file": {bare, bare + fmt.Sprintf(detached+inner, "0f"), "in/lv",
			[]string{"part=bbbbbbbb-0000-4000-8000-000000000001", "part=bbbbbbbb-0000-4000-8000-0000000000f1"},
			"missing: sdb1 on V1G0BBBB was to stay, and it is not there\nmissing: far was to stay, and it is not there\nmissing: in/lv was to stay, and it is not there"},
		"LUKS with its header in a file": {bare, bare + fmt.Sprintf(detached+plain, "0f"), "far",
			[]string{"part=bbbbbbbb-0000-4000-8000-000000000001", "part=bbbbbbbb-0000-4000-8000-0000000000f1"}, "missing: sdb1 on V1G0BBBB was to stay, and it is not there\nmissing: far was to stay, and it is not there"},
	} {
		d := decided(t, server(t, FromRunning, c.running), "nvme0n1=system")
		itemNamed(t, d.Stays, c.kept)
		if got := differences(d.Check(server(t, FromRunning, c.running), nil)); got != "" {
			t.Errorf("%s: the same server: %s", name, got)
		}
		now := server(t, FromRescue, c.rescue)
		if got := differences(d.Check(now, nil)); got != "" {
			t.Errorf("%s, in the rescue system: %s\n%s", name, got, show(now))
		}
		if got := differences(d.After(now)); got != "" {
			t.Errorf("%s, after the installation: %s", name, got)
		}
		now = server(t, FromRescue, c.rescue, c.without...)
		if got := differences(d.Check(now, nil)); got != c.want {
			t.Errorf("%s, and what it lay in is gone: %s", name, got)
		}
	}

	// while the container is open, all of it can be seen
	opened := fmt.Sprintf(detached+inner, "0f")
	if got := differences(decided(t, server(t, FromRunning, bare+opened), "nvme0n1=system").After(server(t, FromRunning, bare+opened, "dev dm-6 size=100000000 slaves=dm-5 virtual=1 dm=in-lv dmuuid=LVM-sssss2lv0001\n", "",
		"sig dm-6 type=ext4 uuid=cccccccc-0000-4000-8000-000000000007\n", "", "lv sssss2 lv0001 51200000000 linear ~ ~ lv ~ /dev/mapper/far(0)\n", ""))); got != "missing: in/lv was to stay, and it is not there" {
		t.Errorf("a volume in an open container is lost: %s", got)
	}

	other := strings.Replace(disksOf, "type=crypto_LUKS uuid=aaaaaaaa-0000-4000-8000-00000000000c", "type=ext4 uuid=aaaaaaaa-0000-4000-8000-0000000000cc", 1)
	if got := differences(v.After(server(t, FromRunning, other))); got != "missing: vault was to stay, and it is not there" {
		t.Errorf("the container is gone: %s", got)
	}
}
