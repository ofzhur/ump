// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/disks"
)

// seenAs is a survey as text, without what each look makes anew.
func seenAs(s *disks.Survey) string {
	names := map[string]string{}
	for _, d := range s.Disks {
		names[d.Key] = d.Name
	}
	for _, t := range s.Things {
		names[t.Key] = t.Name
	}
	list := func(keys []string) []string {
		out := []string{}
		for _, k := range keys {
			out = append(out, names[k])
		}
		return out
	}
	var lines []string
	for _, d := range s.Disks {
		lines = append(lines, fmt.Sprintf("disk %s %q %v %d %s %v %q %s %q", d.Name, d.Model, d.IDs, d.Size, d.Kind, d.ReadOnly, d.Unusable, d.Word, d.Table))
	}
	for _, t := range s.Things {
		lines = append(lines, fmt.Sprintf("thing %s %s %v %v %v %q %q %d %d %d %v %s %v %v", t.Kind, t.Name, list(t.On), t.Contents, t.Place, t.Holds, t.Label, t.Start, t.Size, t.Used, t.At, t.Role, t.Inactive, t.Folders))
	}
	for _, g := range s.Groups {
		members := list(g.Members)
		slices.Sort(members)
		lines = append(lines, fmt.Sprintf("group %s %q %s %q %d %v %v %d", g.Kind, g.Name, g.UUID, g.Level, g.Free, list(g.Disks), members, g.Missing))
	}
	for _, x := range s.Systems {
		lines = append(lines, fmt.Sprintf("system %q %s %s on %q", x.Name, x.ID, x.HostName, names[x.Root]))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// TestRecordedDisks: a look that was recorded on a real machine describes
// the disks of this one, and a look at them says the same; what is not
// played is refused, and changes nothing.
func TestRecordedDisks(t *testing.T) {
	m, err := Start(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	// (the others are of servers that could not tell all of it)
	for _, name := range []string{"debian-13-rescue.txt", "debian-10.txt", "centos-7.txt", "rocky-8.txt", "mixed-closed.txt"} {
		text, err := os.ReadFile("../../disks/testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		s, err := disks.Parse("0123456789abcdef0123456789abcdef", text)
		if err != nil {
			t.Fatal(err)
		}
		before := seenAs(m.Disks())
		err = m.SetDisks(s)
		if name == "mixed-closed.txt" {
			if err == nil || seenAs(m.Disks()) != before {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, want := seenAs(m.Disks()), seenAs(s); got != want {
			t.Errorf("%s: the look says\n%s\nnot\n%s", name, got, want)
		}
		if again := m.Disks(); m.SetDisks(again) != nil || seenAs(m.Disks()) != seenAs(again) {
			t.Errorf("%s: the look described again is another one", name)
		}
	}
}

// storage is a machine with a system on one disk, an array over two others
// with a group on it, a volume over two disks, and an encrypted partition.
func storage() *disks.Survey {
	const gib = 1 << 30
	ids := func(kv ...string) []disks.Identity {
		var out []disks.Identity
		for i := 0; i < len(kv); i += 2 {
			out = append(out, disks.Identity{Kind: kv[i], Value: kv[i+1]})
		}
		return out
	}
	s := DefaultSurvey()
	s.Disks = s.Disks[:1]
	for i, n := range []string{"sda", "sdb", "sdc", "sdd"} {
		s.Disks = append(s.Disks, disks.Disk{Key: n, Name: n, Model: "ST4000NM0035", Size: 4000 * gib, Kind: disks.DiskHDD, IDs: ids(disks.IDSerialVPD, fmt.Sprintf("zc10000%d", i))})
	}
	s.Disks[4].Table = "11111111-2222-4333-8444-555555555555"
	const (
		array = "0d5487682ecbd893363f5be6a2f6f11e"
		vg1   = "jk27gt-ncdt-7tw7-r4ji-hh9t-c0kr-wish0u"
		vg2   = "clbkec-sz77-vmnb-zorn-ws1a-rqxd-7m7h0z"
	)
	s.Things = append(s.Things,
		disks.Thing{Key: "a", On: []string{"sda"}, Kind: disks.KindWholeDisk, Name: "sda", Holds: "linux_raid_member", Label: "db-01:data", Size: 4000 * gib, Contents: ids(disks.IDArray, array)},
		disks.Thing{Key: "b", On: []string{"sdb"}, Kind: disks.KindWholeDisk, Name: "sdb", Holds: "linux_raid_member", Label: "db-01:data", Size: 4000 * gib, Contents: ids(disks.IDArray, array)},
		disks.Thing{Key: "md", On: []string{"a", "b"}, Kind: disks.KindArray, Name: "md0", Holds: "LVM2_member", Size: 3999 * gib, Contents: ids(disks.IDArray, array, disks.IDPV, "3tve8m-rwp1-fhso-c5df-q9k6-ndnh-h6mpz8", disks.IDGroup, vg1)},
		disks.Thing{Key: "pg", On: []string{"md"}, Kind: disks.KindVolume, Name: "data/pg-main", Holds: "ext4", Label: "pg", Size: 500 * gib, Used: 410 * gib, At: []string{"/var/lib/postgresql"},
			Contents: ids(disks.IDVolume, "ob3cot-vmym-3bo7-oe4z-clmv-jyh5-iva6qn", disks.IDFS, "245cb61a-d33c-4314-92c9-dd406ec640c9")},
		disks.Thing{Key: "c", On: []string{"sdc"}, Kind: disks.KindWholeDisk, Name: "sdc", Holds: "LVM2_member", Size: 4000 * gib, Contents: ids(disks.IDPV, "krgemg-vq3x-tyoo-mtof-ph7x-ldal-rsxmu3", disks.IDGroup, vg2)},
		disks.Thing{Key: "p1", On: []string{"sdd"}, Kind: disks.KindPartition, Name: "sdd1", Holds: "LVM2_member", Start: 1 << 20, Size: 3000 * gib, Contents: ids(disks.IDPV, "openhk-77ra-nn1s-gqzg-ftvk-vwun-h9jadp", disks.IDGroup, vg2)},
		disks.Thing{Key: "wide", On: []string{"c", "p1"}, Kind: disks.KindVolume, Name: "big/all", Holds: "xfs", Size: 6000 * gib, Used: 7 * gib,
			Contents: ids(disks.IDVolume, "0skjhr-tdzq-x1ro-te8c-c3cl-w3ct-jwlplj", disks.IDFS, "6d8541aa-1ce1-48f2-b7c2-795b04228387")},
		disks.Thing{Key: "shut", On: []string{"c"}, Kind: disks.KindVolume, Name: "big/old", Holds: disks.HoldsBytes, Size: 10 * gib, Used: -1, Inactive: true, Contents: ids(disks.IDVolume, "c6oewr-oiic-rzjn-zgcf-frda-urz7-6hnzoy")},
		disks.Thing{Key: "p2", On: []string{"sdd"}, Kind: disks.KindPartition, Name: "sdd2", Holds: "crypto_LUKS", Start: 3100 * gib, Size: 100 * gib, Contents: ids(disks.IDLUKS, "37182b38-a1f3-4159-be5f-c12a8207c8f6"), Place: ids(disks.IDPartition, "e0ca7296-0041-4723-93f8-89b1976077a5")},
		disks.Thing{Key: "open", On: []string{"p2"}, Kind: disks.KindContainer, Name: "vault", Holds: "ext4", Size: 100 * gib, Used: gib, Contents: ids(disks.IDLUKS, "37182b38-a1f3-4159-be5f-c12a8207c8f6", disks.IDFS, "5b0e4a51-2a3f-4f0b-9c73-0f5c1a2b3c4d")},
		disks.Thing{Key: "p3", On: []string{"sdd"}, Kind: disks.KindPartition, Name: "sdd3", Start: 3300 * gib, Size: gib},
		disks.Thing{Key: "p4", On: []string{"sdd"}, Kind: disks.KindPartition, Name: "sdd4", Holds: disks.HoldsBytes, Start: 3400 * gib, Size: gib, Used: -1},
	)
	s.Groups = []disks.Group{
		{Kind: disks.GroupArray, Name: "data", UUID: array, Level: "raid1", Size: 3999 * gib, Free: -1, Members: []string{"md", "a", "b"}},
		{Kind: disks.GroupLVM, Name: "data", UUID: vg1, Size: 3999 * gib, Free: 3499 * gib, Members: []string{"md", "pg"}},
		{Kind: disks.GroupLVM, Name: "big", UUID: vg2, Size: 7000 * gib, Free: 990 * gib, Members: []string{"c", "p1", "wide", "shut"}},
	}
	return s
}

// TestDescribedDisks: arrays, groups, containers and closed volumes are seen
// as they are described, and what a disk takes with it when it is lost.
func TestDescribedDisks(t *testing.T) {
	m, err := Start(Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.SetDisks(storage()); err != nil {
		t.Fatal(err)
	}
	s := m.Disks()
	words := map[string]string{}
	for _, d := range s.Disks {
		words[d.Name] = d.Word
	}
	if want := map[string]string{"nvme0n1": disks.OldSystem, "sda": disks.HasData, "sdb": disks.HasData, "sdc": disks.HasData, "sdd": disks.HasData}; !reflect.DeepEqual(words, want) {
		t.Errorf("the disks say %v, not %v", words, want)
	}
	has := func(s *disks.Survey, name string) *disks.Thing {
		for i := range s.Things {
			if s.Things[i].Name == name {
				return &s.Things[i]
			}
		}
		return nil
	}
	if err := m.LoseDisk("sdb"); err != nil {
		t.Fatal(err)
	}
	if s = m.Disks(); has(s, "data/pg-main") == nil || has(s, "sdb") != nil || len(s.Disks) != 4 {
		t.Errorf("without one disk of the mirror:\n%s", seenAs(s))
	}
	if err := m.LoseDisk("sdd"); err != nil {
		t.Fatal(err)
	}
	s = m.Disks()
	if v := has(s, "big/all"); v == nil || !v.Inactive || has(s, "vault") != nil || has(s, "big/old") == nil {
		t.Errorf("without a disk of the group:\n%s", seenAs(s))
	}
	if i := slices.IndexFunc(s.Groups, func(g disks.Group) bool { return g.Name == "big" }); i < 0 || s.Groups[i].Missing != 1 {
		t.Errorf("the group misses nothing: %+v", s.Groups)
	}
	if err := m.LoseDisk("sdb"); err == nil {
		t.Error("a disk is lost twice")
	}

	for name, change := range map[string]func(s *disks.Survey){
		"a role that it has not":     func(s *disks.Survey) { s.Things[0].Role = disks.RoleData },
		"a word that it has not":     func(s *disks.Survey) { s.Disks[0].Word = disks.Blank },
		"a disk with no such name":   func(s *disks.Survey) { s.Things[0].On = []string{"nobody"} },
		"a need":                     func(s *disks.Survey) { s.Things[0].Needs = []string{s.Things[1].Key} },
		"a snapshot":                 func(s *disks.Survey) { s.Things[5].Kind = disks.KindSnapshot },
		"a place without a system":   func(s *disks.Survey) { s.Systems = nil },
		"the same name twice":        func(s *disks.Survey) { s.Disks[1].Name = s.Disks[2].Name },
		"a volume without its group": func(s *disks.Survey) { s.Groups = s.Groups[:1] },
	} {
		s, before := storage(), seenAs(m.Disks())
		change(s)
		if err := m.SetDisks(s); err == nil || seenAs(m.Disks()) != before {
			t.Errorf("%s: %v", name, err)
		}
	}
}
