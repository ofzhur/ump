// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/profile"
)

// mirrorCapabilities are those of an installer that makes a mirror for
// Talos.
const mirrorCapabilities = `{"format": 1, "features": ["exact-disks", "writing-begins", "checked", "keep-plan", "talos", "talos-mirror"]}`

// repairDocument is what the installer adds to the machine configuration for
// a mirror, and what a file that was fetched back has.
const repairDocument = "---\napiVersion: v1alpha1\nkind: RAIDArrayConfig\nname: boot\nlevel: raid1\nmetadata: \"1.0\"\nprovisioning:\n  volumeSelector:\n    match: \"'/dev/disk/by-id/a' in disk.symlinks\"\n"

// newMirrorRig is a rig that installs Talos as a mirror on sda and sdb of
// archive, and leaves nvme0n1 with the old system alone, unless its use is
// another one.
func newMirrorRig(t *testing.T, nvme string, opts installtest.Options) *talosRig {
	t.Helper()
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, opts)
	files := talosFiles()
	files["install/capabilities.json"] = mirrorCapabilities
	r.in.Storage, r.in.TalosMirror = talosStorage(t, files), true
	r.in.Disks = decided(t, r.m, map[string]string{"nvme0n1": nvme, "sda": disks.UseSystem, "sdb": disks.UseSystem})
	return r
}

// sent is what the installer got last: the specification and its part talos.
func (r *talosRig) sent() (*profile.Spec, map[string]any) {
	r.t.Helper()
	var spec struct {
		profile.Spec
		Talos map[string]any
	}
	if err := json.Unmarshal(r.m.Spec(), &spec); err != nil {
		r.t.Fatal(err)
	}
	return &spec.Spec, spec.Talos
}

// arrayOn is the UUID of the array that a whole disk of the survey is a
// part of; empty when it is of none.
func arrayOn(s *disks.Survey, name string) string {
	for _, t := range s.Things {
		if t.Kind == disks.KindWholeDisk && t.Name == name && t.Holds == "linux_raid_member" {
			for _, i := range t.Contents {
				if i.Kind == disks.IDArray {
					return i.Value
				}
			}
		}
	}
	return ""
}

func dashless(guid string) string { return strings.ReplaceAll(guid, "-", "") }

// TestMirrorInstall: a whole installation of Talos on two disks, on both
// ways, with the third disk left alone and with it erased.
func TestMirrorInstall(t *testing.T) {
	for _, way := range []string{WayProvider, WayDirect} {
		for _, nvme := range []string{disks.UseLeave, disks.UseErase} {
			t.Run(way+"/"+nvme, func(t *testing.T) {
				r := newMirrorRig(t, nvme, installtest.Options{Provider: "hetzner-robot"})
				before := r.disk("nvme0n1").Table
				cp, err := Start(r.in)
				if way == WayDirect {
					r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
					cp, err = FromRunningSystem(r.in, "root", r.m.HostKey(installtest.SystemRunning))
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := Run(context.Background(), r.in, &cp); err != nil {
					t.Fatalf("%v\n%s", err, r.lines())
				}

				spec, part := r.sent()
				both, erase, also := []string{"/dev/sda", "/dev/sdb"}, []string(nil), ""
				if nvme == disks.UseErase {
					erase, also = []string{"/dev/nvme0n1"}, "; erased and not used: /dev/nvme0n1"
				}
				a, b := spec.TableGUIDs["/dev/sda"], spec.TableGUIDs["/dev/sdb"]
				if !slices.Equal(spec.Disks, both) || !slices.Equal(spec.Erase, erase) || len(spec.TableGUIDs) != 2 || a == "" || b == "" || a == b || spec.Expect == nil || len(spec.Expect.Disks) != 2+len(erase) {
					t.Errorf("the specification has the disks %v, erases %v, gives %v and expects %+v", spec.Disks, spec.Erase, spec.TableGUIDs, spec.Expect)
				}
				if part["mirror"] != true || part["erase_others"] != false {
					t.Errorf("the part talos: mirror %v, erase_others %v", part["mirror"], part["erase_others"])
				}
				now := r.m.Disks()
				for _, name := range []string{"sda", "sdb"} {
					if arrayOn(now, name) != dashless(a) || r.disk(name).Table != "" {
						t.Errorf("%s is a part of %q and has the table %q; the array was to be %s", name, arrayOn(now, name), r.disk(name).Table, a)
					}
				}
				if got := r.disk("nvme0n1").Table; (got == before) != (nvme == disks.UseLeave) {
					t.Errorf("nvme0n1 has the table %q", got)
				}
				if left := r.in.Disks.After(now); len(left) > 0 {
					t.Errorf("afterwards: %+v", left)
				}
				if cp.Step != StepDone || cp.Format != CheckpointFormatTalos || cp.System == nil {
					t.Fatalf("the checkpoint: %+v", cp)
				}
				for k, want := range map[string]string{"disks": "/dev/sda,/dev/sdb", "boot_disk": "/dev/sda", "talos_mirror": dashless(a), "talos_machine": "controlplane"} {
					if got := cp.System.Facts[k]; got != want {
						t.Errorf("the fact %s is %q, not %q", k, got, want)
					}
				}
				if want := "The disks of web-01 are as they were decided about: talos-1.15 goes on /dev/sda and /dev/sdb as a mirror" + also + "."; !strings.Contains(r.lines(), want) {
					t.Errorf("the progress lacks %q:\n%s", want, r.lines())
				}
				r.check()
			})
		}
	}

	// without it nothing of it goes to the installer
	r := newTalosRig(t, "controlplane", installtest.TalosConfirmed, installtest.Options{})
	cp := r.to(StepRunInstaller)
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil {
		t.Fatal(err)
	}
	if _, part := r.sent(); part["platform"] == nil || slices.Contains(slices.Collect(maps.Keys(part)), "mirror") {
		t.Errorf("Talos on one disk: %v", slices.Collect(maps.Keys(part)))
	}
}

// TestMirrorCheck: what Check refuses of a mirror, before anything is
// restarted.
func TestMirrorCheck(t *testing.T) {
	use := func(uses map[string]string) func(*talosRig) {
		return func(r *talosRig) { r.in.Disks = decided(r.t, r.m, uses) }
	}
	with := func(documents string) func(*talosRig) {
		return func(r *talosRig) { r.in.MachineConfig = append(slices.Clone(r.in.MachineConfig), documents...) }
	}
	const (
		foreign = "install: the machine configuration has a RAIDArrayConfig that is not the one of this mirror: take it out, and add it after the first start"
		data    = "---\napiVersion: v1alpha1\nkind: RAIDArrayConfig\nname: data\nlevel: raid1\n"
	)
	for _, c := range []struct {
		name       string
		change     func(*talosRig)
		notCovered bool
		text       string // the whole error; empty: it will do
	}{
		{"two disks", func(*talosRig) {}, false, ""},
		{"the document of an earlier installation", with(repairDocument), false, ""},
		{"another array", with(data), false, foreign},
		{"another array beside it", with(repairDocument + data), false, foreign},
		{"an array without a name", with("---\nkind: RAIDArrayConfig\nlevel: raid1\n"), false, foreign},
		{"one disk", use(map[string]string{"nvme0n1": disks.UseLeave, "sda": disks.UseSystem, "sdb": disks.UseErase}), true, "TalosMirror takes two disks for the system, and the decision has 1"},
		{"three disks", use(map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseSystem, "sdb": disks.UseSystem}), true, "TalosMirror takes two disks for the system, and the decision has 3"},
		{"everything erased", use(nil), true, `TalosMirror with a decision of the way "erase": the way disks names its two disks`},
		{"nobody looked", func(r *talosRig) {
			var err error
			if r.in.Disks, err = disks.Blind(disks.Wish{Way: disks.WayErase, Allow: disks.AllowAnything}, r.m.Disks().Machine); err != nil {
				r.t.Fatal(err)
			}
		}, true, `TalosMirror with a decision of the way "erase": the way disks names its two disks`},
		{"no decision", func(r *talosRig) { r.in.Disks = nil }, true, "TalosMirror takes two disks: say which (Disks)"},
		{"no file", func(r *talosRig) { r.in.MachineConfig = nil }, false, "install: Talos needs a machine configuration (MachineConfig)"},
		{"neither the file nor a decision", func(r *talosRig) { r.in.MachineConfig, r.in.Disks = nil, nil }, false, "install: Talos needs a machine configuration (MachineConfig)"},
		// as v0.14.0 says it, for a program that knows nothing of a mirror
		{"two disks and no mirror", func(r *talosRig) { r.in.TalosMirror = false }, true, "Talos takes one disk: zc1abcde and zc1fghij are both chosen for it"},
		{"no mirror and no decision", func(r *talosRig) { r.in.TalosMirror, r.in.Disks = false, nil }, true, "Talos takes one disk: say which (Disks)"},
		{"an array and no mirror", func(r *talosRig) {
			with(data)(r)
			r.in.TalosMirror = false
			use(map[string]string{"nvme0n1": disks.UseLeave, "sda": disks.UseSystem, "sdb": disks.UseLeave})(r)
		}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newMirrorRig(t, disks.UseLeave, installtest.Options{})
			whole := r.in.MachineConfig
			c.change(r)
			err := r.in.Check()
			_, serr := Start(r.in)
			if fmt.Sprint(err) != fmt.Sprint(serr) {
				t.Errorf("Check says %v, and Start %v", err, serr)
			}
			want := c.text
			if c.notCovered {
				want = ErrNotCovered.Error() + ": " + want
			}
			if (err == nil) != (c.text == "") || err != nil && (err.Error() != want || errors.Is(err, ErrNotCovered) != c.notCovered) {
				t.Errorf("%v, want %q", err, want)
			}
			r.in.MachineConfig = whole
			r.check(err)
		})
	}

	// another system has no such mirror: it has its layout
	r := newDisksRig(t, installtest.Options{})
	r.in.TalosMirror = true
	if err := r.in.Check(); err == nil || errors.Is(err, ErrNotCovered) || err.Error() != "install: a mirror for Talos (TalosMirror) is Talos's, and the specification's OS is "+r.in.Spec.OS {
		t.Errorf("another system: %v", err)
	}

	// once the installer is done, nobody needs the file; the two disks are
	// still the decision's
	m := newMirrorRig(t, disks.UseLeave, installtest.Options{})
	cp := m.to(StepVerify)
	config := m.in.MachineConfig
	m.in.MachineConfig = nil
	if err := Run(context.Background(), m.in, &cp); err != nil || cp.Step != StepDone {
		t.Errorf("after the installer, without the file: %v", err)
	}
	m.in.MachineConfig = config
	m.check()
}

// TestMirrorStorage: an installer that makes no mirror is found out before
// anything is touched, and is good enough for one disk.
func TestMirrorStorage(t *testing.T) {
	for name, capabilities := range map[string]string{
		"it has Talos": `{"format": 1, "features": ["exact-disks", "writing-begins", "checked", "keep-plan", "talos"]}`,
		"it has none":  `{"format": 1, "features": ["exact-disks", "writing-begins", "checked", "keep-plan"]}`,
		"it has it":    mirrorCapabilities,
	} {
		t.Run(name, func(t *testing.T) {
			r := newMirrorRig(t, disks.UseLeave, installtest.Options{})
			files := talosFiles()
			files["install/capabilities.json"] = capabilities
			r.in.Storage = talosStorage(t, files)
			lacks := map[string]string{"it has Talos": "talos-mirror", "it has none": "talos, talos-mirror"}[name]
			err := r.in.CheckStorage(context.Background())
			want := "the installer in the storage is too old for this: publish the installer of this version of ump, or of a newer one (" + r.in.Storage + "/install/capabilities.json lacks " + lacks + ")"
			if lacks == "" && err != nil || lacks != "" && (!errors.Is(err, ErrNotCovered) || errors.Is(err, ErrNotInStorage) || err.Error() != want) {
				t.Errorf("%v, want %s", err, want)
			}
			if lacks != "" {
				cp, serr := Start(r.in)
				if serr != nil {
					t.Fatal(serr)
				}
				if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrNotCovered) || r.effects() != "" {
					t.Errorf("the installation: %v, %s", err, r.effects())
				}
			}
			// a program may ask before anybody chose a disk
			r.in.Disks = nil
			if again := r.in.CheckStorage(context.Background()); fmt.Sprint(again) != fmt.Sprint(err) {
				t.Errorf("without a decision: %v", again)
			}
			r.in.TalosMirror = false
			if err := r.in.CheckStorage(context.Background()); (err == nil) != (name != "it has none") {
				t.Errorf("for one disk: %v", err)
			}
			r.check(err)
		})
	}
}

// TestMirrorVersion: a Talos that does not start from a mirror with a dead
// disk is found out before anything is touched, and is good enough for one
// disk.
func TestMirrorVersion(t *testing.T) {
	const old = ", which does not start from a mirror that has lost a disk: 1.14.5 is the first that does"
	for version, want := range map[string]string{
		`"1.15.0"`: "", `"1.14.5"`: "", `"1.14.10"`: "", `"1.15.0-beta.1"`: "", `"2.0.0"`: "",
		`"1.14.4"`: "has 1.14.4" + old, `"1.13.9"`: "has 1.13.9" + old, `"1.14"`: "has 1.14" + old, `"0.99.99"`: "has 0.99.99" + old,
		`"v1.15.0"`: "names no version", `""`: "names no version", `1.15`: "names no version", `"1.15.0\nmore"`: "names no version",
	} {
		t.Run(version, func(t *testing.T) {
			r := newMirrorRig(t, disks.UseLeave, installtest.Options{})
			files := talosFiles()
			files["install/capabilities.json"] = mirrorCapabilities
			for name, text := range files {
				if strings.HasSuffix(name, "/manifest.json") {
					files[name] = strings.Replace(text, `"version": "1.15.0"`, `"version": `+version, 1)
				}
			}
			r.in.Storage, r.in.Machine.Arch = talosStorage(t, files), "amd64"
			err := r.in.CheckStorage(context.Background())
			// (it has one, which is good enough for one disk)
			if text := "the storage has no Talos 1.15 for amd64 that can be a mirror: " + r.in.Storage + "/os/talos-1.15/amd64/manifest.json " + want; want == "" && err != nil ||
				want != "" && (!errors.Is(err, ErrNotCovered) || !errors.Is(err, ErrNotInStorage) || err.Error() != text) {
				t.Errorf("%v, want %q", err, want)
			}
			if want != "" {
				cp, serr := Start(r.in)
				if serr != nil {
					t.Fatal(serr)
				}
				if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrNotCovered) || r.effects() != "" {
					t.Errorf("the installation: %v, %s", err, r.effects())
				}
			}
			r.in.TalosMirror, r.in.Disks = false, nil
			if err := r.in.CheckStorage(context.Background()); err != nil {
				t.Errorf("for one disk: %v", err)
			}
			r.check(err)
		})
	}
}

// TestMirrorRetry: an installer that was killed half-way left an array over
// two whole disks and no table on them: the same checkpoint goes on, and a
// new installation with Half, but none without it.
func TestMirrorRetry(t *testing.T) {
	failed := func(t *testing.T) (*talosRig, Checkpoint, *disks.Written) {
		r := newMirrorRig(t, disks.UseLeave, installtest.Options{Install: installtest.Fail})
		cp := r.to(StepRunInstaller)
		before := cp.Written()
		err := RunInstaller(context.Background(), r.in, &cp)
		if !errors.Is(err, ErrFailed) || !cp.MayHaveWritten() || !reflect.DeepEqual(cp.Written(), before) || before == nil || len(before.Disks) != 2 || len(before.Tables) != 2 {
			t.Fatalf("%v, %+v", err, before)
		}
		now := r.m.Disks()
		if r.disk("sda").Table != "" || r.disk("sdb").Table != "" || arrayOn(now, "sda") != dashless(before.Tables[0]) || arrayOn(now, "sdb") != dashless(before.Tables[0]) {
			t.Fatalf("the disks after the failure: %+v", now)
		}
		r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
		return r, cp, before
	}
	// again checks that the array keeps its UUID, and that no GUID is given
	// twice
	again := func(t *testing.T, r *talosRig, first string, before *disks.Written) {
		t.Helper()
		spec, _ := r.sent()
		if g := spec.TableGUIDs; spec.Disks[0] != "/dev/"+first || g[spec.Disks[0]] != before.Tables[0] || g[spec.Disks[1]] == g[spec.Disks[0]] || g[spec.Disks[1]] == "" {
			t.Errorf("the disks %v get the GUIDs %v; those of before are %v", spec.Disks, g, before.Tables)
		}
		if got := arrayOn(r.m.Disks(), first); got != dashless(before.Tables[0]) {
			t.Errorf("the array is %s, not %s", got, before.Tables[0])
		}
	}

	t.Run("the same checkpoint", func(t *testing.T) {
		r, cp, before := failed(t)
		if err := RunInstaller(context.Background(), r.in, &cp); err != nil || cp.Step != StepBootFromDisks {
			t.Fatal(err)
		}
		again(t, r, "sda", before)
		r.check()
	})
	t.Run("another installation", func(t *testing.T) {
		r, _, before := failed(t)
		r.m.Record(Checkpoint{Step: StepDone})
		r.m.Reset()
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		if err = Run(context.Background(), r.in, &cp); !errors.Is(err, ErrChanged) || cp.MayHaveWritten() {
			t.Errorf("without Half: %v", err)
		}
		r.in.Half = before
		if err := Run(context.Background(), r.in, &cp); err != nil || cp.Step != StepDone {
			t.Fatalf("with Half: %v", err)
		}
		again(t, r, "sda", before)
		r.check(err)
	})
	t.Run("the second disk has its table already", func(t *testing.T) {
		// killed between the first MiB of the second disk and its superblock:
		// the array runs on with the first disk, and both have one GUID
		r, cp, before := failed(t)
		s := r.m.Disks()
		sdb := r.disk("sdb").Key
		half, array := "", ""
		for _, x := range s.Things {
			switch {
			case x.Kind == disks.KindWholeDisk && x.Name == "sdb":
				half = x.Key
			case x.Kind == disks.KindArray:
				array = x.Key
			}
		}
		s.Things = slices.DeleteFunc(s.Things, func(x disks.Thing) bool { return x.Key == half })
		without := func(keys []string, key string) []string {
			return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return k == key })
		}
		for i := range s.Things {
			if s.Things[i].Key == array {
				s.Things[i].On = without(s.Things[i].On, half)
			}
		}
		for i := range s.Groups {
			g := &s.Groups[i]
			if len(without(g.Members, half)) < len(g.Members) {
				g.Members, g.Disks, g.Missing = without(g.Members, half), without(g.Disks, sdb), 1
			}
		}
		for i := range s.Disks {
			if s.Disks[i].Key == sdb {
				s.Disks[i].Table, s.Disks[i].Word = before.Tables[0], ""
			}
		}
		s.Things = append(s.Things, disks.Thing{Key: "efi", On: []string{sdb}, Kind: disks.KindPartition, Name: "sdb1", Holds: "vfat", Label: "EFI", Start: 1 << 20, Size: 2203058176, Used: -1, Role: disks.RoleBoot,
			Contents: []disks.Identity{{Kind: disks.IDFS, Value: "1234-abcd"}}, Place: []disks.Identity{{Kind: disks.IDPartition, Value: newGUID()}}})
		if err := r.m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		if now := r.m.Disks(); arrayOn(now, "sda") != dashless(before.Tables[0]) || arrayOn(now, "sdb") != "" || r.disk("sdb").Table != before.Tables[0] {
			t.Fatalf("the disks: %+v", now)
		}
		if err := RunInstaller(context.Background(), r.in, &cp); err != nil {
			t.Fatal(err)
		}
		again(t, r, "sda", before)
		r.check()
	})
	t.Run("a person put something on it since", func(t *testing.T) {
		// the superblocks at the ends of the disks are still there
		r, cp, before := failed(t)
		s := r.m.Disks()
		for i := range s.Things {
			if x := &s.Things[i]; x.Kind == disks.KindArray {
				x.Holds, x.Label, x.Used, x.Role = "ext4", "theirs", 1<<30, disks.RoleData
				x.Contents = append(x.Contents, disks.Identity{Kind: disks.IDFS, Value: "11111111-2222-4333-8444-555555555555"})
			}
		}
		if err := r.m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		r.in.Half = before
		var changed *DisksChanged
		if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrChanged) || !errors.As(err, &changed) {
			t.Fatalf("%v", err)
		}
		if now := r.m.Disks(); !slices.ContainsFunc(now.Things, func(x disks.Thing) bool { return x.Label == "theirs" }) {
			t.Error("it is gone")
		}
		r.check()
	})
	t.Run("the kernel names the disks otherwise", func(t *testing.T) {
		// the installer takes nvme10n1 before nvme2n1, and a look lists them
		// the other way round
		r, _, before := failed(t)
		r.in.Half = before
		s := r.m.Disks()
		other := map[string]string{"sda": "nvme2n1", "sdb": "nvme10n1"}
		for i := range s.Disks {
			if n := other[s.Disks[i].Name]; n != "" {
				s.Disks[i].Name, s.Disks[i].Kind = n, disks.DiskNVMe
			}
		}
		for i := range s.Things {
			if n := other[s.Things[i].Name]; n != "" {
				s.Things[i].Name = n
			}
		}
		if err := r.m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		r.m.Record(Checkpoint{Step: StepDone})
		r.m.Reset()
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		if err := Run(context.Background(), r.in, &cp); err != nil {
			t.Fatal(err)
		}
		again(t, r, "nvme10n1", before)
		r.check()
	})
}

// TestEarlierTables: a GUID is given again to the disk that has it, in its
// table or as the UUID of the array over it, and to one disk alone.
func TestEarlierTables(t *testing.T) {
	const x, y, z = "0f0e0d0c-1b2a-4394-8877-665544332211", "0f0e0d0c-1b2a-4394-8877-665544332212", "0f0e0d0c-1b2a-4394-8877-665544332213"
	disk := func(key, table string) disks.Disk { return disks.Disk{Key: key, Name: "sd" + key, Table: table} }
	part := func(key, array string) disks.Thing {
		return disks.Thing{Key: "half-" + key, On: []string{key}, Kind: disks.KindWholeDisk, Holds: "linux_raid_member", Contents: []disks.Identity{{Kind: disks.IDArray, Value: dashless(array)}}}
	}
	over := part("a", x)
	over.Kind = disks.KindPartition
	half := &disks.Written{Tables: []string{strings.ToUpper(x), y}}
	for _, c := range []struct {
		name  string
		s     disks.Survey
		half  *disks.Written
		first string
		want  map[string]string
	}{
		{"nobody tried", disks.Survey{Disks: []disks.Disk{disk("a", x)}}, nil, "", map[string]string{}},
		{"tables", disks.Survey{Disks: []disks.Disk{disk("a", x), disk("b", y), disk("c", z), disk("d", "")}}, half, "", map[string]string{"a": x, "b": y}},
		{"one table twice", disks.Survey{Disks: []disks.Disk{disk("a", x), disk("b", x)}}, half, "", map[string]string{"a": x}},
		{"one table twice, for a mirror", disks.Survey{Disks: []disks.Disk{disk("a", x), disk("b", x)}}, half, "b", map[string]string{"b": x}},
		{"a mirror", disks.Survey{Disks: []disks.Disk{disk("a", ""), disk("b", "")}, Things: []disks.Thing{part("a", x), part("b", x)}}, half, "a", map[string]string{"a": x}},
		{"a mirror whose second disk comes first", disks.Survey{Disks: []disks.Disk{disk("a", ""), disk("b", "")}, Things: []disks.Thing{part("a", x), part("b", x)}}, half, "b", map[string]string{"b": x}},
		{"a mirror whose second disk has its table", disks.Survey{Disks: []disks.Disk{disk("a", x), disk("b", "")}, Things: []disks.Thing{part("b", x)}}, half, "b", map[string]string{"b": x}},
		{"the first disk is blank", disks.Survey{Disks: []disks.Disk{disk("a", ""), disk("b", x)}}, half, "a", map[string]string{"b": x}},
		{"somebody else's mirror", disks.Survey{Disks: []disks.Disk{disk("a", ""), disk("b", "")}, Things: []disks.Thing{part("a", z), part("b", z)}}, half, "a", map[string]string{}},
		{"an array over a partition", disks.Survey{Disks: []disks.Disk{disk("a", z)}, Things: []disks.Thing{over}}, half, "a", map[string]string{}},
	} {
		if got := earlierTables(&c.s, c.half, c.first); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, not %v", c.name, got, c.want)
		}
	}
}

// TestMirrorSpec: the specification of the library for two disks is the one
// of the example that install.sh is tested with.
func TestMirrorSpec(t *testing.T) {
	data, err := os.ReadFile("../../internal/install/testdata/talos-spec-mirror.json")
	if err != nil {
		t.Fatal(err)
	}
	var want, got map[string]any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	in := newMirrorRig(t, disks.UseLeave, installtest.Options{}).in
	in.Storage = "https://storage.example.com/ump"
	spec, err := in.spec()
	if err != nil {
		t.Fatal(err)
	}
	spec.Disks = []string{"/dev/nvme0n1", "/dev/nvme1n1"}
	if data, err = spec.JSON(); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	delete(want, "talos")
	delete(got["profile"].(map[string]any), "description")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the specification:\n%v\nwant\n%v", got, want)
	}
}
