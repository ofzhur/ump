// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// wish is the wish for the way disks: "nvme0n1=system sda=erase", and
// leave for all others; "" is the way erase.
func wish(t *testing.T, s *Survey, text string) Wish {
	t.Helper()
	if text == "" {
		return Wish{Way: WayErase}
	}
	w := Wish{Way: WayDisks}
	uses := map[string]string{}
	for _, f := range strings.Fields(text) {
		name, use, _ := strings.Cut(f, "=")
		diskNamed(t, s, name)
		uses[name] = use
	}
	for _, d := range s.Disks {
		use := uses[d.Name]
		if use == "" {
			use = UseLeave
		}
		w.Disks = append(w.Disks, DiskWish{d.Key, use})
	}
	return w
}

// decided makes the decision of a wish, which must be possible, and reads
// it back from its JSON as a program that kept it does.
func decided(t *testing.T, s *Survey, uses string) *Decision {
	t.Helper()
	d, p := s.Decide(wish(t, s, uses))
	if d == nil {
		t.Fatalf("no decision: %+v", p.Problems)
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
	return back
}

func problems(p *Plan) string {
	var out []string
	for _, x := range p.Problems {
		out = append(out, strings.TrimPrefix(x.Field+": "+x.Text, ": "))
	}
	return strings.Join(out, "\n")
}

func differences(ds []Difference) string {
	var out []string
	for _, x := range ds {
		out = append(out, x.Code+": "+x.Text)
	}
	return strings.Join(out, "\n")
}

func itemNamed(t *testing.T, its []Item, name string) Item {
	t.Helper()
	for _, x := range its {
		if x.Name == name || strings.HasPrefix(x.Name, name+" on ") {
			return x
		}
	}
	t.Fatalf("there is no %s in %+v", name, its)
	return Item{}
}

func itemNames(its []Item) string {
	var out []string
	for _, x := range its {
		out = append(out, x.Name)
	}
	return strings.Join(out, ", ")
}

// TestDecide: what goes and what stays, in words.
func TestDecide(t *testing.T) {
	s := look(t, FromRunning, groupOn)
	d, p := s.Decide(wish(t, s, "nvme0n1=system"))
	if d == nil {
		t.Fatal(problems(p))
	}
	if d.Format != 1 || d.Way != WayDisks || d.Allow != AllowListed || len(d.Write) != 1 || d.Write[0].Use != UseSystem || d.Write[0].Key != s.Disks[0].Key || d.Write[0].Model != "EXAMPLE-NVME" {
		t.Errorf("the decision is %+v", d)
	}
	if got := itemNames(d.Gone); got != "nvme0n1p1 on S4GENA0M100001, nvme0n1p3 on S4GENA0M100001" {
		t.Errorf("gone is %s", got)
	}
	if got := itemNames(d.Stays); got != "sda on V1G0AAAA, sdb on V1G0BBBB, data/pg, data/backup, data/media, data/vm1, data/vm2" {
		t.Errorf("what stays is %s", got)
	}
	if got := itemNamed(t, d.Gone, "nvme0n1p3"); got.Text != "Debian 12 on nvme0n1p3 on S4GENA0M100001, 3.1 GB used" || !got.Mounted || !got.System {
		t.Errorf("the root is %+v", got)
	}
	if got := itemNamed(t, d.Stays, "data/pg"); got.Text != "data/pg: xfs at /var/lib/postgresql, 737 GB used" || got.System || len(got.Disks) != 2 || len(got.Under) != 2 {
		t.Errorf("data/pg is %+v", got)
	}
	want := []PlanDisk{{s.Disks[0].Key, UseSystem, "erased for the new system: it has Debian 12"}, {s.Disks[1].Key, UseLeave, "stays as it is: it has data/pg, data/backup and data/media"}, {s.Disks[2].Key, UseLeave, "stays as it is: it has data/pg and data/vm1"}}
	if !slices.Equal(p.Disks, want) {
		t.Errorf("the disks are %+v", p.Disks)
	}
	if len(p.Warnings) > 0 {
		t.Errorf("the warnings are %+v", p.Warnings)
	}

	// the other way round: an old system stays
	_, p = s.Decide(wish(t, s, "sda=system sdb=erase"))
	if len(p.Warnings) != 1 || p.Warnings[0].Text != "An old system stays on S4GENA0M100001 (Debian 12). The server may start that one" || p.Warnings[0].Code != WarnOldSystem {
		t.Errorf("the warnings are %+v", p.Warnings)
	}

	// everything, and what is never chosen by itself
	s = server(t, FromRunning, disksOf, "", "[devices]\ndev sdc size=1000 vendor=HC model=Volume vpd=12345\ndev sdd size=1000 usb=1 udev=STICK\ndev sde size=1000 ro=1 vpd=RO\n"+
		"[signatures]\nsig sdc type=ext4 uuid=dddddddd-0000-4000-8000-000000000001 label=cloud\nsig sdd type=vfat uuid=DDDD-0002\nsig sde type=ext4 uuid=dddddddd-0000-4000-8000-000000000003")
	d, p = s.Decide(Wish{Way: WayErase})
	if d == nil || len(d.Write) != 3 || itemNames(d.Stays) != `"cloud" on 12345, sdd on STICK, sde on RO` {
		t.Fatalf("%s %+v", problems(p), d)
	}
	if got := p.Disks[3].Text + "\n" + p.Disks[4].Text + "\n" + p.Disks[5].Text; got != "a volume of the provider: it stays, unless you choose it. It has ext4 \"cloud\"\na USB disk: it stays. It has vfat\nread-only: it stays. It has ext4" {
		t.Errorf("the hidden disks are\n%s", got)
	}
	if got := p.Warnings; len(got) != 1 || got[0].Code != WarnNameOnly || got[0].Text != "sda3 is encrypted and locked: only its name is known" {
		t.Errorf("the warnings are %+v", got)
	}
	if got := itemNamed(t, d.Gone, "sda2"); got.Text != "sda2 on V1G0AAAA: bytes nobody can name" || got.Closed || got.Holds != HoldsBytes {
		t.Errorf("the unknown bytes are %+v", got)
	}
	if got := itemNamed(t, d.Gone, "sda3"); got.Text != "sda3 on V1G0AAAA: encrypted, locked: cannot tell what is in it" || !got.Closed {
		t.Errorf("the container is %+v", got)
	}
	if d, _ = s.Decide(Wish{Way: WayErase, Volumes: []string{diskNamed(t, s, "sdc").Key}}); d == nil || len(d.Write) != 4 || d.Write[3].Use != UseSystem {
		t.Errorf("with the volume: %+v", d)
	}
}

// TestDecideProblems: what cannot be decided, and the words for it.
func TestDecideProblems(t *testing.T) {
	journal := edit(t, disksOf, "sig sdb1 type=xfs", "sig sdb1 journal=eeeeeeee-0000-4000-8000-000000000001 type=ext4", "sig sda5 type=swap uuid=aaaaaaaa-0000-4000-8000-00000000000e", "sig sda5 type=jbd uuid=eeeeeeee-0000-4000-8000-000000000001")
	header := edit(t, disksOf, "", "[devices]\ndev dm-0 size=599990000 slaves=sdb1 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000c-vault\n[signatures]\nsig dm-0 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001",
		"sig sdb1 type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup", "sig sdb1 status=2")
	array := "[devices]\ndev sda size=1000 vpd=V1\ndev sdb size=1000 vpd=V2\ndev sdc size=1000 vpd=V3\ndev md0 size=1000 slaves=sda,sdb,sdc virtual=1 md=raid5\n[signatures]\nsig sda type=linux_raid_member uuid=aaaaaaaa:bbbbbbbb:cccccccc:dddddddd\n" +
		"sig sdb type=linux_raid_member uuid=aaaaaaaa:bbbbbbbb:cccccccc:dddddddd\nsig sdc type=linux_raid_member uuid=aaaaaaaa:bbbbbbbb:cccccccc:dddddddd\nsig md0 type=ext4 uuid=eeeeeeee-0000-4000-8000-000000000002\n[sets]\narray md0 uuid=aaaaaaaa:bbbbbbbb:cccccccc:dddddddd name=h:store"
	set := func(typ string) string {
		return "[devices]\ndev sda size=1000 vpd=V1\ndev sdb size=1000 vpd=V2\n[signatures]\nsig sda type=" + typ + " uuid=eeeeeeee-0000-4000-8000-000000000003 sub=eeeeeeee-0000-4000-8000-00000000000a label=tank\nsig sdb type=" + typ + " uuid=eeeeeeee-0000-4000-8000-000000000003 sub=eeeeeeee-0000-4000-8000-00000000000b label=tank"
	}
	bcache := "[devices]\ndev sda size=1000 vpd=V1\ndev sdb size=1000 vpd=V2\ndev bcache0 size=900 slaves=sda virtual=1 bcache=eeeeeeee-0000-4000-8000-000000000004\n[signatures]\nsig sda type=bcache uuid=eeeeeeee-0000-4000-8000-000000000005\nsig sdb type=bcache uuid=eeeeeeee-0000-4000-8000-000000000006\nsig bcache0 type=ext4 uuid=eeeeeeee-0000-4000-8000-000000000007"
	bcache = strings.Replace(strings.Replace(bcache, "vpd=V1\n", "vpd=V1 bcache=eeeeeeee-0000-4000-8000-000000000004\n", 1), "vpd=V2\n", "vpd=V2 bcache=eeeeeeee-0000-4000-8000-000000000004\n", 1)
	for name, c := range map[string]struct {
		text, uses string
		want       string
	}{
		"L8: half of a volume group":    {groupOn, "nvme0n1=system sda=erase", `disks[2].use: "data" lies on V1G0AAAA and V1G0BBBB: choose the same for both`},
		"L8: a part of an array":        {array, "sda=system", `disks[1].use: "store" lies on V1, V2 and V3: choose the same for all of them`},
		"L8: half of a btrfs":           {set("btrfs"), "sda=system", `disks[1].use: "tank" lies on V1 and V2: choose the same for both`},
		"L8: half of a ZFS pool":        {set("zfs_member"), "sdb=system", `disks[0].use: "tank" lies on V1 and V2: choose the same for both`},
		"L8: a disk without its cache":  {bcache, "sdb=system", `disks[0].use: "bcache0" lies on V1 and V2: choose the same for both`},
		"L2: the journal of what stays": {journal, "sda=system", `disks[1].use: "backup" on V1G0BBBB needs its journal on V1G0AAAA, which would be erased`},
		"the header of what stays":      {header, "sda=system", `disks[1].use: sdb1 on V1G0BBBB needs the header of its encryption on V1G0AAAA, which would be erased`},
		"nothing for the system":        {groupOn, "nvme0n1=erase", "disks: choose at least one disk for the new system"},
		"an unknown use":                {groupOn, "nvme0n1=format", `disks[0].use: S4GENA0M100001: "format" is no use of a disk: system, erase or leave`},
		"B2: one disk twice": {"[devices]\ndev sda size=1000 wwid=naa.5000cca0000000c3 vpd=L1\ndev sdb size=1000 wwid=naa.5000cca0000000c3 vpd=L1\ndev sdc size=1000 vpd=V1", "sda=system sdb=system",
			"disks[0].use: two of the disks are one disk seen twice (naa.5000cca0000000c3): ump does not install on multipath disks"},
		"B2: one disk twice, and one of them stays": {"[devices]\ndev sda size=1000 wwid=naa.5000cca0000000c3 vpd=L1\ndev sdb size=1000 wwid=naa.5000cca0000000c3 vpd=L1", "sdb=system",
			"disks[1].use: two of the disks are one disk seen twice (naa.5000cca0000000c3): ump does not install on multipath disks"},
		"firmware RAID":    {"[devices]\ndev sda size=1000 vpd=V1\n[signatures]\nsig sda type=isw_raid_member", "sda=system", "disks[0].use: V1 belongs to a set of firmware RAID: ump does not install on these"},
		"a USB disk":       {"[devices]\ndev sda size=1000 vpd=V1\ndev sdb size=1000 usb=1 udev=STICK", "sda=system sdb=erase", "disks[1].use: STICK is a USB disk: ump does not write to it"},
		"a read-only disk": {"[devices]\ndev sda size=1000 vpd=V1\ndev sdb size=1000 ro=1 vpd=RO", "sda=system sdb=erase", "disks[1].use: RO is read-only"},
		"I6: disks without a serial number, with other uses": {"[devices]\ndev vda size=1000\ndev vdb size=1000\n[signatures]\nsig vda status=2\nsig vdb status=2\n[samples]\nsample vda 5120 5120 0 " + zeros + "\nsample vdb 5120 5120 0 " + zeros, "vda=system vdb=erase",
			"disks[0].use: two disks of 512 KB cannot be told apart"},
		"I6: the same, and one stays": {"[devices]\ndev vda size=1000\ndev vdb size=1000\n[signatures]\nsig vda status=2\nsig vdb status=2\n[samples]\nsample vda 5120 5120 0 " + zeros + "\nsample vdb 5120 5120 0 " + zeros, "vda=system",
			"disks[0].use: two disks of 512 KB cannot be told apart"},
	} {
		s := look(t, FromRunning, bySection(c.text))
		d, p := s.Decide(wish(t, s, c.uses))
		if got := problems(p); got != c.want || d != nil {
			t.Errorf("%s: the problems are\n%s\nnot\n%s", name, got, c.want)
		}
	}
	// the same disks for one thing: nothing to refuse
	for name, c := range map[string][2]string{"the group whole": {groupOn, "sda=system sdb=erase"}, "the journal and what needs it": {journal, "sda=system sdb=erase"}, "the journal stays": {journal, "nvme0n1=system"}, "the header stays": {header, "nvme0n1=system"}, "the cache and the disk": {bcache, "sda=system sdb=system"}} {
		s := look(t, FromRunning, bySection(c[0]))
		if _, p := s.Decide(wish(t, s, c[1])); len(p.Problems) > 0 {
			t.Errorf("%s: %s", name, problems(p))
		}
	}

	s := look(t, FromRunning, groupOn)
	all := wish(t, s, "nvme0n1=system")
	usb := server(t, FromRunning, disksOf, "", "[devices]\ndev sdd size=1000 usb=1 udev=STICK\ndev sdc size=1000 vendor=HC model=Volume vpd=12345\n[signatures]\nsig sdc type=LVM2_member uuid=x")
	for name, c := range map[string]struct {
		s    *Survey
		w    Wish
		want string
	}{
		"no way":                     {s, Wish{}, `way: "" is no way: keep, disks, or erase`},
		"the way of another version": {s, Wish{Way: "upgrade"}, `way: "upgrade" is no way: keep, disks, or erase`},
		"a disk is left out":         {s, Wish{Way: WayDisks, Disks: all.Disks[:2]}, "disks: say what happens to V1G0BBBB: system, erase or leave"},
		"no disk at all":             {s, Wish{Way: WayDisks}, "disks: say what happens to S4GENA0M100001: system, erase or leave\ndisks: say what happens to V1G0AAAA: system, erase or leave\ndisks: say what happens to V1G0BBBB: system, erase or leave"},
		"a disk twice":               {s, Wish{Way: WayDisks, Disks: append(slices.Clone(all.Disks), all.Disks[0])}, "disks[3].key: S4GENA0M100001 is named twice"},
		"an unknown disk":            {s, Wish{Way: WayDisks, Disks: append(slices.Clone(all.Disks), DiskWish{"d\x1b[2J", UseSystem})}, `disks[3].key: no disk of the server has the key "d [2J"`},
		"volumes of the way disks":   {s, Wish{Way: WayDisks, Disks: all.Disks, Volumes: []string{"x"}}, "volumes: volumes belong to the way erase: give each disk its use"},
		"disks of the way erase":     {s, Wish{Way: WayErase, Disks: all.Disks}, "disks: uses of single disks belong to the way disks"},
		"an unknown volume":          {s, Wish{Way: WayErase, Volumes: []string{"x"}}, `volumes[0]: no disk of the server has the key "x"`},
		"a disk as a volume":         {s, Wish{Way: WayErase, Volumes: []string{s.Disks[0].Key}}, "volumes[0]: S4GENA0M100001 is no volume of the provider that can be erased"},
		"a USB disk as a volume":     {usb, Wish{Way: WayErase, Volumes: []string{diskNamed(t, usb, "sdd").Key}}, "volumes[0]: STICK is no volume of the provider that can be erased"},
		"without a look's list":      {s, Wish{Way: WayErase, Allow: AllowAnything}, "allow: the server was looked at: what may be lost is what that look lists"},
		"no root":                    {look(t, FromRunning, "[about]\nformat 1\nmode running\nuid 1000\n[devices]\ndev sda size=1000"), Wish{Way: WayErase}, "not looked at: the login is not root and has no sudo"},
		"no look":                    {nil, Wish{Way: WayErase}, "not looked at"},
		"no disk to install on":      {look(t, FromRunning, "[devices]\ndev sda size=1000 usb=1 udev=STICK"), Wish{Way: WayErase}, "there is no disk that the new system could go on"},
	} {
		d, p := c.s.Decide(c.w)
		if got := problems(p); got != c.want || d != nil {
			t.Errorf("%s: the problems are\n%s\nnot\n%s", name, got, c.want)
		}
		if p.Disks == nil || p.Gone == nil || p.Stays == nil || p.Warnings == nil {
			t.Errorf("%s: a list is nil: %+v", name, p)
		}
	}
	// a volume group that reaches a volume of the provider
	v := server(t, FromRunning, disksOf, "", "[devices]\ndev sdc size=1000 vendor=HC model=Volume vpd=12345\n[volumes]\npv p1 g1 a-- /dev/sda5\npv p2 g1 a-- /dev/sdc\nvg g1 100 0 0 big\nran pvs 0\nran vgs 0\nran lvs 0\n[signatures]\nsig sdc type=LVM2_member uuid=p2", "type=swap uuid=aaaaaaaa-0000-4000-8000-00000000000e", "type=LVM2_member uuid=p1")
	_, p := v.Decide(Wish{Way: WayErase})
	if got := problems(p); got != `volumes: "big" lies on V1G0AAAA and 12345: choose the same for both` || p.Problems[0].Key != diskNamed(t, v, "sdc").Key {
		t.Errorf("a group on a volume of the provider: %s", got)
	}
}

// TestDecideTalos: Talos is the image of one whole disk. What it asks of the
// other ways is as ever, and other systems take as many disks as before.
func TestDecideTalos(t *testing.T) {
	s := server(t, FromRunning, disksOf)
	for _, n := range []Needs{{Family: "talos"}, {OS: "talos-1.15"}, {OS: "talos-1.15", Family: "talos"}} {
		for uses, want := range map[string]string{
			"nvme0n1=system":                       "",
			"nvme0n1=system sda=erase sdb=erase":   "",
			"nvme0n1=system sda=system":            "disks[1].use: Talos takes one disk: S4GENA0M100001 and V1G0AAAA are both chosen for it",
			"sda=system sdb=system nvme0n1=erase":  "disks[2].use: Talos takes one disk: V1G0AAAA and V1G0BBBB are both chosen for it",
			"nvme0n1=system sda=system sdb=system": "disks[1].use: Talos takes one disk: S4GENA0M100001, V1G0AAAA and V1G0BBBB are all chosen for it",
			"nvme0n1=erase":                        "disks: choose at least one disk for the new system",
			"":                                     "", // everything is erased, and Talos goes on the first
		} {
			d, p := s.DecideFor(wish(t, s, uses), n)
			if got := problems(p); got != want || (d == nil) != (want != "") {
				t.Errorf("%+v, %q: the problems are %q, not %q", n, uses, got, want)
			}
			if want != "" && len(p.Problems) == 1 && strings.HasPrefix(want, "disks[") && p.Problems[0].Key == "" {
				t.Errorf("%+v, %q: the problem names no disk", n, uses)
			}
		}
	}
	for _, n := range []Needs{{}, {OS: "debian-13", Family: "image"}, {OS: "nixos", Family: "nixos"}} {
		if d, p := s.DecideFor(wish(t, s, "nvme0n1=system sda=system"), n); d == nil {
			t.Errorf("%+v on two disks: %s", n, problems(p))
		}
	}
}

// TestDecideKey is L7: an encrypted volume stays, and its key file does not.
// The name of the file is in no text.
func TestDecideKey(t *testing.T) {
	text := edit(t, disksOf, "sig sdb1 type=xfs uuid=bbbbbbbb-0000-4000-8000-00000000000a label=backup", "sig sdb1 type=crypto_LUKS uuid=bbbbbbbb-0000-4000-8000-00000000000c", "fstab UUID=AAAA-0001 /boot/efi vfat umask=0077", "fstab UUID=AAAA-0001 /boot/efi vfat umask=0077\ncrypt vault UUID=bbbbbbbb-0000-4000-8000-00000000000c /root/secret-of-the-vault.key ~",
		"", "[devices]\ndev dm-0 size=599990000 slaves=sdb1 virtual=1 dm=vault dmuuid=CRYPT-LUKS2-bbbbbbbb00004000800000000000000c-vault\n[signatures]\nsig dm-0 type=ext4 uuid=cccccccc-0000-4000-8000-000000000001")
	text = bySection(text)
	s := look(t, FromRunning, text)
	if needs(s, thingNamed(t, s, "sdb1")) != "nvme0n1p3" {
		t.Fatalf("the volume does not need the root:\n%s", show(s))
	}
	d, p := s.Decide(wish(t, s, "nvme0n1=system"))
	if d == nil {
		t.Fatal(problems(p))
	}
	lost := "sdb1 on V1G0BBBB is encrypted, and its key file is erased: it can never be opened again, unless you have the passphrase"
	if got := itemNamed(t, d.Gone, "sdb1"); got.Text != lost {
		t.Errorf("the volume is %+v", got)
	}
	itemNamed(t, d.Gone, "vault")
	if strings.Contains(itemNames(d.Stays), "vault") || strings.Contains(itemNames(d.Stays), "sdb1") {
		t.Errorf("it stays as well: %s", itemNames(d.Stays))
	}
	if !d.Loses() || len(p.Warnings) == 0 || p.Warnings[0].Code != WarnKey || p.Warnings[0].Text != lost {
		t.Errorf("the warnings are %+v", p.Warnings)
	}
	if got := differences(d.Check(s, nil)); got != "" {
		t.Errorf("what was decided is a difference: %s", got)
	}
	all, _ := json.Marshal([]any{d, p})
	if strings.Contains(string(all), "secret-of") {
		t.Errorf("the name of the key file is in %s", all)
	}
	// decided when nobody knew of the key
	before := decided(t, look(t, FromRunning, strings.Replace(text, "crypt vault UUID=bbbbbbbb-0000-4000-8000-00000000000c /root/secret-of-the-vault.key ~\n", "", 1)), "nvme0n1=system")
	if got := differences(before.Check(s, nil)); got != "needs: sdb1 on V1G0BBBB needs its key file on S4GENA0M100001, which would be erased" {
		t.Errorf("the key is new: %s", got)
	}
}

// TestDecideAstray: what lies in a file, as an encrypted container or the
// volume group of a container host does, goes with the file. Nobody can
// tell where it lies, so nobody promises that it stays.
func TestDecideAstray(t *testing.T) {
	const files = `
[devices]
dev dm-8 dev=254:8 size=2000000 virtual=1 dm=secret dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000f-secret
dev dm-9 dev=254:9 size=4000000 virtual=1 dm=lxd-c1 dmuuid=LVM-llllll1cc0001
dev dm-10 dev=254:10 size=6000000 virtual=1 dm=plain dmuuid=CRYPT-PLAIN-plain
[mounts]
mount 254:8 ext4 / /srv/secret /dev/mapper/secret -
[signatures]
sig dm-8 type=ext4 uuid=ffffffff-0000-4000-8000-000000000001
sig dm-9 type=ext4 uuid=ffffffff-0000-4000-8000-000000000002
sig dm-10 status=2
[volumes]
vg llllll1 4000000000 0 0 lxd
lv llllll1 cc0001 2048000000 linear ~ ~ c1 ~ /dev/loop5(0)
ran pvs 0
ran vgs 0
ran lvs 0
[samples]
sample dm-10 75497472 75497472 700 ` + noise
	s := server(t, FromRunning, disksOf, "", files)
	if s.Word() != HasData || !strings.Contains(s.Sentence(), "Debian 12, and ext4") {
		t.Errorf("the server %s: %s", s.Word(), s.Sentence())
	}
	old := server(t, FromRunning, debianOn, "", files)
	if want := `Debian 12, and ext4 at "/srv/secret" and ext4 on "lxd/c1", at least 3.1 GB used`; old.Word() != HasData || old.Sentence() != want {
		t.Errorf("nothing else is on it, and the server %s: %s", old.Word(), old.Sentence())
	}
	for _, c := range []struct {
		uses string
		warn bool
		now  string
	}{
		{"", false, disksOf},
		{"nvme0n1=system", true, disksOf},
		{"sda=system sdb=erase", true, disksOf},
	} {
		d, p := s.Decide(wish(t, s, c.uses))
		if d == nil {
			t.Fatalf("%q: %s", c.uses, problems(p))
		}
		for _, name := range []string{"secret", "lxd/c1", "plain"} {
			if it := itemNamed(t, d.Gone, name); it.Disks != nil || !strings.HasSuffix(it.Text, "; which disk it lies on is not known: it is lost if that one is erased") {
				t.Errorf("%q: %s is %+v", c.uses, name, it)
			}
			warned := slices.ContainsFunc(p.Warnings, func(n Note) bool {
				return n.Code == WarnDisk && n.Text == "Nobody can tell on which disk "+name+" lies: it is lost if that one is erased"
			})
			if warned != c.warn {
				t.Errorf("%q: the warnings are %+v", c.uses, p.Warnings)
			}
		}
		if !d.Loses() {
			t.Errorf("%q: nothing is lost", c.uses)
		}
		d = decided(t, s, c.uses)
		if got := differences(d.Check(s, nil)); got != "" {
			t.Errorf("%q: the same server: %s", c.uses, got)
		}
		if got := differences(d.Check(server(t, FromRescue, c.now), nil)); got != "" {
			t.Errorf("%q: the rescue system has none of it: %s", c.uses, got)
		}
		if got := differences(d.After(server(t, FromRunning, c.now))); got != "" {
			t.Errorf("%q: after the installation: %s", c.uses, got)
		}
	}
	if d := decided(t, old, ""); !d.Loses() {
		t.Error("a system with containers in files counts as one alone")
	}
	// nobody knew of them when it was decided
	d := decided(t, server(t, FromRunning, disksOf), "sda=system")
	if got := differences(d.Check(s, nil)); got != `new-thing: secret (1 GB) is new, and nobody can tell on which disk it lies. It may be lost
new-thing: lxd/c1 (2 GB) is new, and nobody can tell on which disk it lies. It may be lost
new-thing: plain (3.1 GB) is new, and nobody can tell on which disk it lies. It may be lost` {
		t.Errorf("new ones: %s", got)
	}

	// something that stays needs a volume that lies nowhere
	journal := edit(t, disksOf, "sig sdb1 type=xfs", "sig sdb1 journal=ffffffff-0000-4000-8000-000000000003 type=ext4")
	const log = "[devices]\ndev dm-7 size=200000 virtual=1 dm=log dmuuid=CRYPT-PLAIN-log\n[signatures]\nsig dm-7 type=jbd uuid=ffffffff-0000-4000-8000-000000000003"
	s = server(t, FromRunning, journal, "", log)
	if _, p := s.Decide(wish(t, s, "sda=system")); problems(p) != `disks[2].use: "backup" on V1G0BBBB needs its journal, and nobody can tell on which disk that lies: it may be erased` {
		t.Errorf("the journal: %s", problems(p))
	}
	before := decided(t, server(t, FromRunning, journal), "sda=system")
	if got := differences(before.Check(s, nil)); !strings.Contains(got, `needs: "backup" on V1G0BBBB needs its journal, and nobody can tell on which disk that lies: it may be erased`) {
		t.Errorf("the journal is new: %s", got)
	}
}

// TestDecideTooMany is rule 9: over the limit only everything can be
// erased, and the number is compared.
func TestDecideTooMany(t *testing.T) {
	volumes := func(n int) *Survey {
		var dev, lv strings.Builder
		for i := range n {
			fmt.Fprintf(&lv, "lv sssss1 lv%04d 4194304 linear ~ ~ v%d ~ /dev/sda(%d)\n", i, i, i)
		}
		return look(t, FromRunning, "[devices]\ndev sda size=7814037168 vpd=V1\ndev sdb size=7814037168 vpd=V2\n"+dev.String()+"[signatures]\nsig sda type=LVM2_member uuid=aaaaaa-pv\nsig sdb status=2\n[volumes]\npv aaaaaa-pv sssss1 a-- /dev/sda\nvg sssss1 4000000000000 0 0 data\n"+lv.String()+"ran pvs 0\nran vgs 0\nran lvs 0\n[samples]\nsample sdb 75497472 75497472 0 "+zeros)
	}
	a := volumes(730)
	if a.TooMany == 0 {
		t.Fatal("730 volumes are listed")
	}
	d := decided(t, a, "")
	if len(d.Gone) != 1 || d.Gone[0].Text != "730 volumes: too many to list. All of them would be lost" || d.Gone[0].Count != a.TooMany || len(d.Write) != 2 || !d.Loses() {
		t.Errorf("the decision is %+v", d)
	}
	if got := differences(d.Check(a, nil)); got != "" {
		t.Errorf("the same server: %s", got)
	}
	if got := differences(d.Check(volumes(600), nil)); got != "" {
		t.Errorf("fewer volumes: %s", got)
	}
	if got := differences(d.Check(volumes(5), nil)); got != "" {
		t.Errorf("so few that they are listed: %s", got)
	}
	if got := d.Check(volumes(731), nil); len(got) != 1 || got[0].Code != DiffNewThing || got[0].Text != fmt.Sprintf("%d partitions, volumes and arrays are there now; there were %d when this was decided", a.TooMany+1, a.TooMany) {
		t.Errorf("one more: %s", differences(got))
	}
	if _, p := a.Decide(wish(t, a, "sda=system")); problems(p) != "way: 730 volumes: too many to list. Erase everything, or leave the server alone" {
		t.Errorf("disk by disk: %s", problems(p))
	}
	// listed then, too many now
	few := decided(t, volumes(5), "")
	if got := few.Check(a, nil); len(got) != 1 || got[0].Code != DiffNewThing || got[0].Text != "730 volumes: too many to list. When this was decided, 6 were listed" {
		t.Errorf("many since: %s", differences(got))
	}
	kept := decided(t, volumes(5), "sdb=system")
	if got := kept.Check(a, nil); len(got) == 0 {
		t.Error("what was to stay is not looked for, and nothing says so")
	}

	// fewer than a survey lists, and more than a decision holds
	b := volumes(500)
	if b.TooMany != 0 {
		t.Fatal("500 volumes are not listed")
	}
	d, p := b.Decide(Wish{Way: WayErase})
	if d == nil || len(d.Gone) != 1 || d.Gone[0].Count != len(b.Things) {
		t.Fatalf("%s %+v", problems(p), d)
	}
	if text, _ := json.Marshal(d); len(text) > MaxDecision {
		t.Errorf("the decision has %d bytes", len(text))
	}
	if got := differences(d.Check(b, nil)); got != "" {
		t.Errorf("the same server: %s", got)
	}
	if _, p := b.Decide(wish(t, b, "sdb=system")); problems(p) != "way: 501 partitions, volumes and arrays: too many to list. Erase everything, or leave the server alone" {
		t.Errorf("disk by disk: %s", problems(p))
	}

	// the same for a virtual machine, whose disks have no serial numbers
	for name, c := range map[string]struct {
		n     int
		table bool
		disks int
	}{"over 512, no table": {730, false, 1}, "under 512, no table": {450, false, 1}, "two disks": {450, false, 2}, "with a GPT": {450, true, 1}} {
		vm := func(n, disks int) *Survey {
			text := "[devices]\n"
			sigs, rows := "[signatures]\n", "[volumes]\n"
			for i := range disks {
				dev := "vd" + string(rune('a'+i))
				text += "dev " + dev + " size=4194304000\ndev " + dev + "1 size=4194300000 parent=" + dev + " part=1 start=2048\n"
				table := "table=dos"
				if c.table {
					table = "table=gpt tableid=aaaaaaaa-0000-4000-8000-000000000001"
				}
				sigs += "sig " + dev + " " + table + "\nsig " + dev + "1 type=LVM2_member uuid=aaaaaa-pv" + dev + "\n"
				rows += "pv aaaaaa-pv" + dev + " sssss1 a-- /dev/" + dev + "1\n"
			}
			rows += "vg sssss1 2000000000000 0 0 data\n"
			for i := range n {
				rows += fmt.Sprintf("lv sssss1 lv%04d 4194304 linear ~ ~ volume-with-a-long-name-%d ~ /dev/vda1(%d)\n", i, i, i)
			}
			return look(t, FromRescue, text+sigs+rows+"ran pvs 0\nran vgs 0\nran lvs 0")
		}
		s := vm(c.n, c.disks)
		d, p := s.Decide(Wish{Way: WayErase})
		if d == nil || len(d.Gone) != 1 || d.Gone[0].Count == 0 {
			t.Errorf("a virtual machine, %s: %s %+v", name, problems(p), d)
			continue
		}
		if got := differences(d.Check(s, nil)); got != "" {
			t.Errorf("a virtual machine, %s: the same server: %s", name, got)
		}
		if targets, diffs := d.Targets(s, nil); diffs != nil || len(targets.System) != c.disks {
			t.Errorf("a virtual machine, %s: the targets are %+v %s", name, targets, differences(diffs))
		}
		if got := d.Check(vm(c.n+1, c.disks), nil); len(got) != 1 || got[0].Code != DiffNewThing {
			t.Errorf("a virtual machine, %s: one more: %s", name, differences(got))
		}
		if got := d.Check(vm(c.n, c.disks+1), nil); !c.table && (len(got) == 0 || got[0].Code != DiffNotApart) {
			t.Errorf("a virtual machine, %s: one disk more: %s", name, differences(got))
		}
	}

	var many strings.Builder
	many.WriteString("[devices]\n")
	for i := range 65 {
		fmt.Fprintf(&many, "dev sd%d size=1000 vpd=V%d\n", i, i)
	}
	c := look(t, FromRunning, many.String())
	if _, p := c.Decide(Wish{Way: WayErase}); problems(p) != "65 disks: too many to list: ump installs on a server with at most 64" {
		t.Errorf("65 disks: %s", problems(p))
	}
	blind, _ := Blind(Wish{Way: WayErase, Allow: AllowAnything}, Machine{})
	if got := blind.Check(c, nil); len(got) != 1 || got[0].Code != DiffUnusable {
		t.Errorf("65 disks, decided without a look: %s", differences(got))
	}
}

// TestLoses: what asks for a name to be typed, and runs out.
func TestLoses(t *testing.T) {
	for name, c := range map[string]struct {
		text, uses string
		change     func(s *Survey)
		want       bool
	}{
		"a system alone":                     {debianOn, "", nil, false},
		"a system with much on it":           {debianOn, "", func(s *Survey) { thingNamed(t, s, "nvme0n1p3").Used = 11 << 30 }, true},
		"a system, used size not known":      {debianOn, "", func(s *Survey) { thingNamed(t, s, "nvme0n1p3").Used = -1 }, true},
		"a small boot partition":             {debianOn, "", func(s *Survey) { thingNamed(t, s, "nvme0n1p1").Used = -1 }, false},
		"a boot partition of 11 GiB":         {debianOn, "", func(s *Survey) { x := thingNamed(t, s, "nvme0n1p1"); x.Size, x.Used = 11<<30, -1 }, true},
		"a system beside data that stays":    {disksOf, "nvme0n1=system", nil, false},
		"a system and a container in a file": {debianOn + "[devices]\ndev dm-8 size=2000000 virtual=1 dm=secret dmuuid=CRYPT-LUKS2-aaaaaaaa00004000800000000000000f-secret\n[signatures]\nsig dm-8 type=ext4 uuid=ffffffff-0000-4000-8000-000000000001", "", nil, true},
		"a file system":                      {disksOf, "sdb=system", nil, true},
		"a volume group":                     {groupOn, "sda=system sdb=system", nil, true},
		"a blank disk":                       {"[devices]\ndev sda size=1000 vpd=V1\n[signatures]\nsig sda status=2\n[samples]\nsample sda 5120 5120 0 " + zeros, "", nil, false},
		"unknown bytes":                      {"[devices]\ndev sda size=1000 vpd=V1\n[signatures]\nsig sda status=2\n[samples]\nsample sda 5120 5120 9 " + noise, "", nil, true},
		"a volume group with nothing in it":  {"[devices]\ndev sda size=1000 vpd=V1\n[signatures]\nsig sda type=LVM2_member uuid=p1\n[volumes]\npv p1 g1 a-- /dev/sda\nvg g1 100 0 0 data\nran pvs 0\nran vgs 0\nran lvs 0", "", nil, true},
	} {
		s := look(t, FromRunning, bySection(c.text))
		if c.change != nil {
			c.change(s)
		}
		d := decided(t, s, c.uses)
		if d.Loses() != c.want {
			t.Errorf("%s: %v", name, d.Loses())
		}
		if word := s.Word(); c.uses == "" && d.Loses() != (word == HasData || word == CannotTell) {
			t.Errorf("%s: the server's word is %s", name, word)
		}
	}
}

// TestDiskSentence: what one disk holds, by name of the disk.
func TestDiskSentence(t *testing.T) {
	const volume = "[devices]\ndev sdb size=1048576000 vendor=HC model=Volume vpd=12345670\n"
	for name, c := range map[string]struct{ text, want string }{
		"nothing but the system": {"", ""},
		"empty":                  {volume + "[signatures]\nsig sdb status=2\n[samples]\nsample sdb 75497472 75497472 0 " + zeros, ""},
		"swap":                   {volume + "[signatures]\nsig sdb type=swap uuid=33333333-0000-4000-8000-000000000001", ""},
		"a file system": {volume + "[signatures]\nsig sdb type=ext4 uuid=33333333-0000-4000-8000-000000000001 label=customers\n[unmounted]\nsuper sdb blocks=131072000 free=30486500 block=4096 meta=0",
			`sdb, a volume of the provider (537 GB), holds ext4 "customers", 412 GB used`},
		"one that is mounted": {volume + "[signatures]\nsig sdb type=ext4 uuid=33333333-0000-4000-8000-000000000001\n[mounts]\nmount 8:16 ext4 / /mnt/customers /dev/sdb -\nused /dev/sdb /dev/sdb 402343750",
			`sdb, a volume of the provider (537 GB), holds ext4, 412 GB used`},
		"a label that says something else": {volume + "[signatures]\nsig sdb type=ext4 uuid=33333333-0000-4000-8000-000000000001 label=x\",\\040nothing",
			`sdb, a volume of the provider (537 GB), holds ext4 "x', nothing"`},
		"unknown bytes": {volume + "[signatures]\nsig sdb status=2\n[samples]\nsample sdb 75497472 75497472 900 " + noise,
			"sdb, a volume of the provider (537 GB), holds bytes nobody can name"},
		"locked": {volume + "[signatures]\nsig sdb type=crypto_LUKS uuid=33333333-0000-4000-8000-000000000001",
			"sdb, a volume of the provider (537 GB), holds an encrypted container"},
		"partitions": {volume + "dev sdb1 size=600000 parent=sdb part=1 start=2048\ndev sdb2 size=600000 parent=sdb part=2 start=700000\n[signatures]\nsig sdb table=gpt tableid=33333333-0000-4000-8000-0000000000aa\nsig sdb1 type=xfs uuid=33333333-0000-4000-8000-000000000001 label=a\nsig sdb2 type=crypto_LUKS uuid=33333333-0000-4000-8000-000000000002",
			`sdb, a volume of the provider (537 GB), holds xfs "a" and an encrypted container`},
		"a part of a volume group": {volume + "dev sdc size=1048576000 vendor=HC model=Volume vpd=12345671\ndev dm-0 size=2000000 slaves=sdb virtual=1 dm=pool-db dmuuid=LVM-gggggglv0001\n[signatures]\nsig sdb type=LVM2_member uuid=bbbbbb-pv\nsig sdc type=LVM2_member uuid=cccccc-pv\nsig dm-0 type=ext4 uuid=33333333-0000-4000-8000-000000000001\n" +
			"[volumes]\npv bbbbbb-pv gggggg a-- /dev/sdb\npv cccccc-pv gggggg a-- /dev/sdc\nvg gggggg 1000000000 0 0 pool\nlv gggggg lv0001 1024000000 linear ~ ~ db ~ /dev/sdb(0)\nran pvs 0\nran vgs 0\nran lvs 0",
			`sdb, a volume of the provider (537 GB), holds pool/db`},
		"a volume group without volumes": {volume + "[signatures]\nsig sdb type=LVM2_member uuid=bbbbbb-pv\n[volumes]\npv bbbbbb-pv gggggg a-- /dev/sdb\nvg gggggg 1000000000 0 0 pool\nran pvs 0\nran vgs 0\nran lvs 0",
			"sdb, a volume of the provider (537 GB), holds a part of a volume group"},
		"another system": {strings.ReplaceAll(volume, "vendor=HC model=Volume", "usb=1") + "dev sdb1 size=600000000 parent=sdb part=1 start=2048\n[signatures]\nsig sdb table=gpt tableid=33333333-0000-4000-8000-0000000000aa\nsig sdb1 type=ext4 uuid=33333333-0000-4000-8000-000000000001 label=root",
			`sdb, a USB disk (537 GB), holds ext4 "root"`},
	} {
		s := look(t, FromRunning, bySection(debianOn+c.text))
		got := ""
		for _, d := range s.Disks {
			if d.Name == "sdb" {
				got = s.DiskSentence(d.Key)
			}
		}
		if got != c.want {
			t.Errorf("%s: %q, not %q\n%s", name, got, c.want, show(s))
		}
		// the server's own words say nothing of it
		if s.Word() != OldSystem || s.DiskSentence("none") != "" {
			t.Errorf("%s: the server %s", name, s.Word())
		}
	}
	s := look(t, FromRunning, debianOn)
	if got := s.DiskSentence(s.Disks[0].Key); got != "nvme0n1, a disk (512 GB), holds Debian 12, 3.1 GB used" {
		t.Errorf("the system's disk: %s", got)
	}
	if got := (*Survey)(nil).DiskSentence(s.Disks[0].Key); got != "" {
		t.Errorf("without a look: %s", got)
	}
}

// TestDecisionHash: two decisions with one meaning have one hash.
func TestDecisionHash(t *testing.T) {
	s := look(t, FromRunning, groupOn)
	a := decided(t, s, "sda=system sdb=system")
	b := decided(t, s, "sda=system sdb=system")
	for i := range b.Gone {
		b.Gone[i].Text, b.Gone[i].Name = "other words", "other name"
	}
	slices.Reverse(b.Gone)
	slices.Reverse(b.Stays)
	slices.Reverse(b.Write)
	if a.Hash() != b.Hash() || len(a.Hash()) != 64 {
		t.Error("the hash depends on texts or the order")
	}
	more := look(t, FromRunning, groupOn)
	thingNamed(t, more, "data/pg").Used += 1e9 // from 737 to 738 GB
	if d := decided(t, more, "sda=system sdb=system"); d.Hash() != a.Hash() {
		t.Error("a little more in a volume makes another hash")
	}
	thingNamed(t, more, "data/pg").Used = 1200e9
	if d := decided(t, more, "sda=system sdb=system"); d.Hash() == a.Hash() {
		t.Error("much more in a volume does not")
	}
	seen := map[string]string{a.Hash(): "the first"}
	for name, change := range map[string]func(d *Decision){
		"another way":      func(d *Decision) { d.Way = WayErase },
		"another use":      func(d *Decision) { d.Write[0].Use = UseErase },
		"another machine":  func(d *Decision) { d.Machine.UUID = "x" },
		"another allow":    func(d *Decision) { d.Allow = AllowAnything },
		"one thing less":   func(d *Decision) { d.Gone = d.Gone[1:] },
		"another identity": func(d *Decision) { d.Gone[2].Contents[0].Value = "x" },
		"it stays":         func(d *Decision) { d.Stays, d.Gone = append(d.Stays, d.Gone[0]), d.Gone[1:] },
		"another disk":     func(d *Decision) { d.Write[0].IDs[0].Value = "x" },
		"a closed one":     func(d *Decision) { d.Gone[0].Closed = true },
		"a folder":         func(d *Decision) { d.Gone[0].Folders = []string{"/srv"} },
		"nobody used it": func(d *Decision) {
			i := slices.IndexFunc(d.Gone, func(t Item) bool { return t.Mounted })
			d.Gone[i].Mounted = false
		},
		"another number":    func(d *Decision) { d.Gone[0].Count = 3 },
		"what stays, moved": func(d *Decision) { d.Stays[0].Place[0].Value = "x" },
	} {
		d := decided(t, s, "sda=system sdb=system")
		change(d)
		h := d.Hash()
		if seen[h] != "" {
			t.Errorf("%s has the hash of %s", name, seen[h])
		}
		seen[h] = name
	}
	for _, c := range [][2]int64{{-1, -1}, {0, 0}, {999999999, 0}, {1e9, 1e9}, {1999999999, 1e9}, {2e9, 2e9}, {4999999999, 2e9}, {5e9, 5e9}, {99e9, 50e9}, {740e9, 500e9}, {9e18, 5e18}} {
		if got := step(c[0]); got != c[1] {
			t.Errorf("the step of %d is %d, not %d", c[0], got, c[1])
		}
	}
}

// TestParseDecision: a decision comes from a store that others write to.
func TestParseDecision(t *testing.T) {
	d := decided(t, look(t, FromRunning, groupOn), "sda=system sdb=erase")
	text, _ := json.Marshal(d)
	good := string(text)
	const secret = "hunter2-of-the-owner"
	change := func(old, new string) string {
		if !strings.Contains(good, old) {
			t.Fatalf("%q is not in %s", old, good)
		}
		return strings.Replace(good, old, new, 1)
	}
	key := d.Write[0].Key
	for name, c := range map[string]struct{ text, want string }{
		"nothing":                  {"", "no JSON"},
		"no JSON":                  {secret, "no JSON"},
		"another format":           {change(`"format":1`, `"format":2`), "format 2"},
		"no format":                {change(`"format":1,`, ""), "format 0"},
		"an unknown field":         {change(`"way":`, `"wipe":{"root":"x"},"way":`), "unknown field"},
		"an unknown field inside":  {change(`"use":"system"`, `"use":"system","force":true`), "unknown field"},
		"something after it":       {good + ` {"format":1}`, "no JSON"},
		"the way of later":         {change(`"way":"disks"`, `"way":"upgrade"`), "way"},
		"keep without its part":    {change(`"way":"disks"`, `"way":"keep"`), "way"},
		"an unknown allow":         {change(`"allow":"listed"`, `"allow":"all"`), "allow"},
		"a list without its allow": {change(`"allow":"listed"`, `"allow":"anything"`), "belong together"},
		"an unknown use":           {change(`"use":"erase"`, `"use":"leave"`), "use"},
		"another use of its way":   {change(`"way":"disks"`, `"way":"erase"`), "use"},
		"no disk for a system":     {change(`"use":"system"`, `"use":"erase"`), "no disk for a system"},
		"a key that is none":       {strings.ReplaceAll(good, key, "d0"), "key"},
		"a size of nothing":        {change(`"size":4000787030016`, `"size":0`), "limits"},
		"an unknown kind":          {change(`"kind":"volume"`, `"kind":"tape"`), "unknown kind"},
		"an unknown identity":      {change(`"kind":"lv"`, `"kind":"name"`), "limits"},
		"an identity of nothing":   {change(`"value":"lv0001"`, `"value":""`), "limits"},
		"a used size that is none": {change(`"used":-1`, `"used":-2`), "limits"},
		"control characters":       {change(`"name":"data/pg"`, `"name":"data/pg\u001b[2J"`), "limits"},
		"a long text":              {change(`"name":"data/pg"`, `"name":"`+strings.Repeat("x", 300)+`"`), "limits"},
		"a number of its own":      {change(`"name":"data/pg"`, `"count":5,"name":"data/pg"`), "count"},
		"a thing with no identity": {change(`"gone":[`, `"gone":[{"kind":"volume","role":"data","text":"x","size":1,"used":1},`), "know it by"},
		"over 64 KiB":              {change(`"way":`, strings.Repeat(" ", MaxDecision)+`"way":`), "over 65536"},
	} {
		got, err := ParseDecision([]byte(c.text))
		if err == nil || got != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if strings.Contains(err.Error(), secret) || strings.ContainsRune(err.Error(), 0x1b) || len(err.Error()) > 400 {
			t.Errorf("%s: the error repeats the text: %v", name, err)
		}
	}
	for _, allow := range []string{AllowBlank, AllowOldSystem, AllowAnything} {
		d, err := Blind(Wish{Way: WayErase, Allow: allow}, Machine{Serial: "SN-1"})
		if err != nil {
			t.Fatal(err)
		}
		text, _ := json.Marshal(d)
		if back, err := ParseDecision(text); err != nil || back.Hash() != d.Hash() || back.Allow != allow {
			t.Errorf("%s: %v %+v", allow, err, back)
		}
	}
}

// TestDecisionSecrets: what nobody should read is in no decision and in no
// difference.
func TestDecisionSecrets(t *testing.T) {
	text := edit(t, disksOf, "label=data", `label=da\033]0;owned\007\012ta`, "label=backup", `label=x\342\200\256pukcab`,
		"fstab UUID=AAAA-0001 /boot/efi vfat umask=0077", "fstab UUID=AAAA-0001 /boot/efi vfat umask=0077\nfstab //nas/share /mnt/nas cifs username=root,password=hunter2\ncrypt vault UUID=aaaaaaaa-0000-4000-8000-00000000000c /etc/keys/planted.key ~")
	a := server(t, FromRunning, text)
	b := server(t, FromRunning, text, "uuid=aaaaaaaa-0000-4000-8000-00000000000a", "uuid=aaaaaaaa-0000-4000-8000-0000000000ff", "uuid=bbbbbbbb-0000-4000-8000-00000000000a", "uuid=bbbbbbbb-0000-4000-8000-0000000000ff", "part=bbbbbbbb", "part=cccccccc", "", "[mounts]\nmount 8:1 ext4 / /srv/new /dev/sda1 -")
	for _, uses := range []string{"", "sda=system", "nvme0n1=system", "sdb=erase nvme0n1=system"} {
		d, p := a.Decide(wish(t, a, uses))
		if d == nil {
			t.Fatal(problems(p))
		}
		targets, _ := d.Targets(a, nil)
		diffs := append(d.Check(b, nil), d.After(b)...)
		if uses != "nvme0n1=system" && len(diffs) == 0 {
			t.Errorf("%q: nothing differs", uses)
		}
		out, err := json.Marshal([]any{d, p, diffs, targets})
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"hunter2", "planted", "/etc/keys", "nas"} {
			if strings.Contains(string(out), secret) {
				t.Errorf("%q: %q is in %s", uses, secret, out)
			}
		}
		for _, r := range string(out) {
			if r < 0x20 || r == 0x7f || r == 0x202e {
				t.Errorf("%q: the character %U is in %s", uses, r, out)
			}
		}
		for _, c := range []string{`\u001b`, `\u0007`, `\n`, `\u202e`} {
			if strings.Contains(string(out), c) {
				t.Errorf("%q: %s is in %s", uses, c, out)
			}
		}
	}
}

// --- the property ----------------------------------------------------------

// randomServer makes a server of random parts: partitions, volumes, arrays
// and containers on some disks.
func randomServer(r *rand.Rand, mode string) *Survey {
	s := &Survey{Format: Format, From: mode, Root: true, Boot: "b", Systems: []System{}, Disks: []Disk{}, Things: []Thing{}, Groups: []Group{}, Notes: []Note{}}
	uuid := func() string { return fmt.Sprintf("aaaaaaaa-0000-4000-8000-%012d", r.IntN(40)) }
	holds := []string{"ext4", "xfs", "", HoldsBytes, "swap", "crypto_LUKS", "btrfs"}
	fill := func(t *Thing) {
		t.Holds = holds[r.IntN(len(holds))]
		t.Used, t.Written = -1, -1
		switch t.Holds {
		case "":
			t.Role, t.Used = RoleEmpty, 0
		case HoldsBytes:
			t.Role = RoleClosed
			t.Inactive = t.Kind == KindVolume && r.IntN(2) == 0
		case "swap":
			t.Role = RoleSwap
			t.Contents = append(t.Contents, Identity{IDFS, uuid()})
		case "crypto_LUKS":
			t.Role = RoleClosed
			t.Contents = append(t.Contents, Identity{IDLUKS, uuid()})
		default:
			t.Role, t.Used = RoleData, int64(r.IntN(400))*1e9
			t.Contents = append(t.Contents, Identity{IDFS, uuid()})
			t.Mounted = r.IntN(3) == 0
		}
	}
	key := func() string { return "t" + strconv.Itoa(len(s.Things)+1) }
	for i := range 2 + r.IntN(3) {
		d := Disk{Name: "sd" + string(rune('a'+i)), Size: int64(1+r.IntN(2)) * 4e12, Kind: DiskHDD, IDs: []Identity{}}
		if r.IntN(4) > 0 {
			d.IDs = append(d.IDs, Identity{IDSerialVPD, fmt.Sprintf("v%d", i)})
		}
		if len(d.IDs) > 0 || r.IntN(2) == 0 { // else an MBR, which has no GUID
			d.Table = fmt.Sprintf("bbbbbbbb-0000-4000-8000-%012d", i)
			d.IDs = append(d.IDs, Identity{IDTable, d.Table})
		}
		d.Key = d.key(d.Name)
		s.Disks = append(s.Disks, d)
		for j := range r.IntN(4) {
			t := Thing{Key: key(), On: []string{d.Key}, Kind: KindPartition, Name: d.Name + strconv.Itoa(j+1), Size: 1e12, Start: int64(j) << 30,
				Place: []Identity{{IDPartition, fmt.Sprintf("cccccccc-0000-4000-8000-%06d%06d", i, j)}, {IDStart, d.Key + ":" + strconv.Itoa(j<<21)}}}
			fill(&t)
			if t.Role == RoleEmpty && r.IntN(2) == 0 {
				// a volume group on it
				t.Role, t.Holds, t.Contents = RoleCarrier, "LVM2_member", []Identity{{IDPV, "p" + uuid()}, {IDGroup, "g" + t.Name}}
				s.Things = append(s.Things, t)
				g := Group{Kind: GroupLVM, Name: "vg" + t.Name, UUID: "g" + t.Name, Disks: []string{d.Key}, Members: []string{t.Key}}
				for k := range 1 + r.IntN(3) {
					v := Thing{Key: key(), On: []string{t.Key}, Kind: KindVolume, Name: g.Name + "/v" + strconv.Itoa(k), Size: 1e11, Contents: []Identity{{IDVolume, fmt.Sprintf("l%d%d%d", i, j, k)}}}
					fill(&v)
					g.Members = append(g.Members, v.Key)
					s.Things = append(s.Things, v)
				}
				s.Groups = append(s.Groups, g)
				continue
			}
			s.Things = append(s.Things, t)
		}
	}
	for i := range max(0, r.IntN(4)-1) {
		// in a file: nobody can tell on which disk
		t := Thing{Key: key(), On: []string{}, Kind: KindVolume, Name: "loop" + strconv.Itoa(i), Size: 1e11, Contents: []Identity{{IDVolume, fmt.Sprintf("f%d", i)}}}
		fill(&t)
		s.Things = append(s.Things, t)
	}
	return s
}

// changeServer does one thing to a server that people do.
func changeServer(r *rand.Rand, s *Survey) {
	if len(s.Things) == 0 {
		return
	}
	t := &s.Things[r.IntN(len(s.Things))]
	fresh := fmt.Sprintf("dddddddd-0000-4000-8000-%012d", r.IntN(1e9))
	switch r.IntN(10) {
	case 0: // formatted again
		if t.Role == RoleCarrier {
			return
		}
		t.Holds, t.Role, t.Inactive, t.Used = "ext4", RoleData, false, 1e9
		t.Contents = slices.DeleteFunc(t.Contents, func(i Identity) bool { return i.Kind != IDVolume })
		t.Contents = append(t.Contents, Identity{IDFS, fresh})
	case 1: // raw bytes
		if t.Role == RoleCarrier {
			return
		}
		t.Holds, t.Role, t.Inactive, t.Used = HoldsBytes, RoleClosed, false, -1
		t.Contents = slices.DeleteFunc(t.Contents, func(i Identity) bool { return i.Kind != IDVolume })
	case 2: // closed
		if t.Kind == KindVolume {
			t.Holds, t.Role, t.Inactive, t.Contents = HoldsBytes, RoleClosed, true, t.Contents[:1]
		}
	case 3: // grown
		t.Used += int64(r.IntN(200)) * 1e9
	case 4: // in use
		t.Mounted = true
	case 5: // a new partition
		d := &s.Disks[r.IntN(len(s.Disks))]
		s.Things = append(s.Things, Thing{Key: "t" + strconv.Itoa(len(s.Things)+1), On: []string{d.Key}, Kind: KindPartition, Name: d.Name + "9", Holds: "ext4", Role: RoleData, Size: 1e9, Used: 1e6,
			Contents: []Identity{{IDFS, fresh}}, Place: []Identity{{IDPartition, fresh}, {IDStart, d.Key + ":99999999"}}})
	case 6: // the contents are elsewhere
		o := &s.Things[r.IntN(len(s.Things))]
		if t.Kind == KindPartition && o.Kind == KindPartition && t.Role != RoleCarrier && o.Role != RoleCarrier {
			t.Contents, o.Contents, t.Holds, o.Holds, t.Role, o.Role, t.Used, o.Used = o.Contents, t.Contents, o.Holds, t.Holds, o.Role, t.Role, o.Used, t.Used
		}
	case 7: // another disk in its place
		d := &s.Disks[r.IntN(len(s.Disks))]
		d.IDs = []Identity{{IDSerialVPD, fresh}}
	case 8: // emptied
		if t.Kind == KindPartition && t.Role != RoleCarrier {
			t.Holds, t.Role, t.Contents, t.Used = "", RoleEmpty, nil, 0
		}
	case 9: // a new volume of which nobody can tell where it lies
		s.Things = append(s.Things, Thing{Key: "t" + strconv.Itoa(len(s.Things)+1), On: []string{}, Kind: KindVolume, Name: "new", Holds: "ext4", Role: RoleData, Size: 1e9, Used: 1e6,
			Contents: []Identity{{IDVolume, fresh}, {IDFS, fresh}}})
	}
}

// TestCoversProperty: when a decision has no difference with a server, each
// thing on a disk that it erases, and each of which nobody can tell where it
// lies, is listed as gone, by what is in it, by what it is, or as unknown
// bytes in their place. This says it in other words than Check does.
func TestCoversProperty(t *testing.T) {
	passed, refused := 0, 0
	for seed := range uint64(30000) {
		r := rand.New(rand.NewPCG(seed, 9))
		a, b := randomServer(r, FromRunning), (*Survey)(nil)
		r2 := rand.New(rand.NewPCG(seed, 9))
		b = randomServer(r2, FromRunning)
		for range r.IntN(3) {
			changeServer(r, b)
		}
		if r.IntN(2) == 0 {
			b.From = FromRescue
		}
		w := Wish{Way: WayDisks}
		for _, d := range a.Disks {
			w.Disks = append(w.Disks, DiskWish{d.Key, []string{UseSystem, UseErase, UseLeave}[r.IntN(3)]})
		}
		d, _ := a.Decide(w)
		if d == nil {
			continue
		}
		for _, x := range a.Things {
			if len(x.On) == 0 && x.Role != RoleEmpty && x.Role != RoleSwap && !d.Loses() {
				t.Fatalf("seed %d: %s may be lost, and the decision says that nothing is\n%s", seed, x.Name, show(a))
			}
		}
		if len(d.Check(b, nil)) > 0 {
			refused++
			continue
		}
		passed++
		targets, diffs := d.Targets(b, nil)
		if diffs != nil {
			t.Fatalf("seed %d: Check finds nothing, and Targets %s", seed, differences(diffs))
		}
		writes := map[string]bool{}
		for _, x := range append(targets.System, targets.Erase...) {
			writes[x.Key] = true
		}
		has := func(it Item, i Identity) bool { return slices.Contains(it.Contents, i) }
		var above func(x *Thing) *Thing
		byKey := map[string]*Thing{}
		for i := range b.Things {
			byKey[b.Things[i].Key] = &b.Things[i]
		}
		above = func(x *Thing) *Thing { return byKey[x.On[0]] }
		for i := range b.Things {
			x := &b.Things[i]
			disk := ""
			if len(x.On) > 0 {
				disk = x.On[0]
				if o := above(x); o != nil {
					disk = o.On[0]
				}
			}
			if disk != "" && !writes[disk] || x.Role == RoleSwap || x.Role == RoleEmpty && x.Kind == KindPartition {
				continue
			}
			ok := slices.ContainsFunc(d.Gone, func(it Item) bool {
				if x.Holds == HoldsBytes && !x.Inactive {
					if x.Kind == KindVolume {
						return has(it, x.Contents[0]) && it.Holds == HoldsBytes
					}
					return it.Holds == HoldsBytes && len(it.Place) > 0 && it.Place[0] == x.Place[0]
				}
				return slices.ContainsFunc(x.Contents, func(i Identity) bool {
					// the volume alone says it only where nobody can look into it, or
					// could, or where nothing is in it
					return has(it, i) && (i.Kind != IDVolume || x.Inactive || x.Role == RoleEmpty || it.Closed && it.Holds == HoldsBytes)
				})
			})
			if !ok {
				t.Fatalf("seed %d: %s is on a disk that is erased, and in no list\n%s\n%+v", seed, x.Name, show(b), d.Gone)
			}
		}
		for _, it := range d.Stays {
			if it.Kind != KindPartition || len(it.Contents) == 0 {
				continue
			}
			if !slices.ContainsFunc(b.Things, func(x Thing) bool {
				return len(x.On) > 0 && !writes[x.On[0]] && (slices.ContainsFunc(x.Contents, func(i Identity) bool { return has(it, i) }) || len(x.Place) > 0 && slices.Contains(it.Place, x.Place[0]))
			}) {
				t.Fatalf("seed %d: %s was to stay, and is not there", seed, it.Name)
			}
		}
	}
	if passed < 2000 || refused < 2000 {
		t.Errorf("%d passed and %d were refused: the changes say nothing", passed, refused)
	}
}
