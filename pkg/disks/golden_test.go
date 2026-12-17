// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write the expected surveys of testdata anew")

// testMarker is the marker of every recorded look.
const testMarker = "0123456789abcdef0123456789abcdef"

// recorded reads a look that install/survey.sh made: in virtual machines
// with disks made for it, whose serial numbers are invented.
func recorded(t *testing.T, name string) *Survey {
	t.Helper()
	out, err := os.ReadFile(filepath.Join("testdata", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Parse(testMarker, out)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return s
}

// show writes a survey as a person would check it, with the names of disks
// and things in place of their keys.
func show(s *Survey) string {
	var b strings.Builder
	p := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	names := map[string]string{}
	for _, d := range s.Disks {
		names[d.Key] = d.Name
	}
	for _, x := range s.Things {
		names[x.Key] = x.Name
	}
	called := func(keys []string) string {
		var out []string
		for _, k := range keys {
			if names[k] == "" {
				k = "?" + k
			}
			out = append(out, names[k])
		}
		return strings.Join(out, ",")
	}
	ids := func(ids []Identity) string {
		var out []string
		for _, i := range ids {
			if i.Kind == IDStart {
				key, sector, _ := strings.Cut(i.Value, ":")
				i.Value = names[key] + ":" + sector
			}
			out = append(out, i.Kind+"="+i.Value)
		}
		if out == nil {
			return "-"
		}
		return strings.Join(out, " ")
	}
	p("word      %s", s.Word())
	p("sentence  %s", s.Sentence())
	p("look      %s, root %v, %s, %s, up %d", s.From, s.Root, s.Arch, s.Firmware, s.Uptime)
	if s.TooMany > 0 {
		p("too many  %d", s.TooMany)
	}
	for _, y := range s.Systems {
		p("system    %s (%s %s) host %s root %s running %v", y.Name, y.ID, y.Version, y.HostName, names[y.Root], y.Running)
		if y.Subvol != "" {
			p("            its root is the subvolume %s", y.Subvol)
		}
		for _, l := range y.Mounts {
			line := "            mounts " + names[l.Thing] + l.Names + " at " + l.At + " as " + l.Type
			if l.Subvol != "" {
				line += " subvolume " + l.Subvol
			}
			if l.Asks {
				line += " asks"
			}
			if l.Mounted {
				line += " now"
			}
			p("%s", line)
		}
		if y.Scratch != nil {
			p("            makes anew %s", called(y.Scratch))
		}
		for _, n := range y.ScratchNames {
			p("            makes anew %q, whatever that is", n)
		}
	}
	for _, d := range s.Disks {
		line := fmt.Sprintf("disk      %s: %s, %s %d %q %s", d.Name, d.Word, d.Kind, d.Size, d.Model, ids(d.IDs))
		if d.ReadOnly {
			line += " read-only"
		}
		if d.SeenAs != nil {
			line += " seen as " + strings.Join(d.SeenAs, ",")
		}
		if d.Unusable != "" {
			line += " unusable: " + d.Unusable
		}
		if d.Samples != "" {
			line += " samples " + d.Samples[:8]
		}
		p("%s", line)
	}
	for _, x := range s.Things {
		line := fmt.Sprintf("thing     %s: %s on %s, %s holds %q, %d used %d", x.Name, x.Kind, called(x.On), x.Role, x.Holds, x.Size, x.Used)
		if x.Label != "" {
			line += fmt.Sprintf(" label %q", x.Label)
		}
		if x.At != nil {
			line += " at " + strings.Join(x.At, ",")
		}
		if x.Mounted {
			line += " mounted"
		}
		if x.Written >= 0 {
			line += fmt.Sprintf(" written %d", x.Written)
		}
		if x.Needs != nil {
			line += " needs " + called(x.Needs)
		}
		p("%s", line)
		p("            %s | %s", ids(x.Contents), ids(x.Place))
		for _, f := range x.Folders {
			if f.Data {
				p("            data in %s %d", f.Path, f.Size)
			}
		}
	}
	for _, g := range s.Groups {
		p("group     %s %s %s, %d free %d, on %s, with %s, missing %d", strings.TrimSpace(g.Kind+" "+g.Level), g.Name, g.UUID, g.Size, g.Free, called(g.Disks), called(g.Members), g.Missing)
	}
	for _, n := range s.Notes {
		p("note      %s: %s [%s]", n.Code, n.Text, names[n.Key])
	}
	return b.String()
}

// TestRecorded reads the looks of real systems: what they say is written
// beside them in .want.
func TestRecorded(t *testing.T) {
	files, err := filepath.Glob("testdata/*.txt")
	if err != nil || len(files) == 0 {
		t.Fatal("no recorded looks", err)
	}
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".txt")
		t.Run(name, func(t *testing.T) {
			got := show(recorded(t, name))
			path := strings.TrimSuffix(f, ".txt") + ".want"
			if *update {
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			g, w := strings.Split(got, "\n"), strings.Split(string(want), "\n")
			for i := range max(len(g), len(w)) {
				a, b := "", ""
				if i < len(g) {
					a = g[i]
				}
				if i < len(w) {
					b = w[i]
				}
				if a != b {
					t.Fatalf("line %d is\n%s\nnot\n%s\n(go test ./pkg/disks -run TestRecorded -update writes them anew)", i+1, a, b)
				}
			}
		})
	}
}

// TestSameMachine: a machine seen from its own system and from the rescue
// system has the same disks, under the same keys, and the same things.
func TestSameMachine(t *testing.T) {
	running, rescue := recorded(t, "debian-13-running"), recorded(t, "debian-13-rescue")
	if len(running.Disks) != 6 || len(rescue.Disks) != 6 {
		t.Fatalf("%d and %d disks", len(running.Disks), len(rescue.Disks))
	}
	for _, d := range running.Disks {
		o, ok := running.SameDisk(d, rescue)
		if !ok {
			t.Errorf("%s is not found in the look from the rescue system", d.Name)
			continue
		}
		if o.Key != d.Key || !slices.Equal(o.IDs, d.IDs) || o.Word != d.Word {
			t.Errorf("%s is\n%+v\n%+v", d.Name, d, *o)
		}
		if back, ok := rescue.SameDisk(*o, running); !ok || back.Key != d.Key {
			t.Errorf("%s: not the same the other way round", d.Name)
		}
	}
	identity := func(x Thing) string {
		for _, kind := range []string{IDVolume, IDArray, IDLUKS, IDPartition, IDStart} {
			if v := id(append(slices.Clone(x.Contents), x.Place...), kind); v != "" && x.Kind != KindPartition || v != "" && kind == IDPartition {
				return kind + "=" + v
			}
		}
		return "none"
	}
	there := map[string]Thing{}
	for _, x := range rescue.Things {
		there[identity(x)] = x
	}
	for _, x := range running.Things {
		o, ok := there[identity(x)]
		switch {
		case !ok:
			t.Errorf("%s (%s) is not in the look from the rescue system", x.Name, identity(x))
		case o.Kind != x.Kind || o.Size != x.Size || o.Start != x.Start || !slices.Equal(o.Place, x.Place):
			t.Errorf("%s is\n%+v\n%+v", x.Name, x, o)
		case o.Role != RoleClosed && x.Role != RoleClosed && (o.Holds != x.Holds || !slices.Equal(o.Contents, x.Contents)):
			t.Errorf("%s holds\n%+v\n%+v", x.Name, x, o)
		}
	}
	if len(there) != len(running.Things) {
		t.Errorf("%d things in the rescue system, %d in the running one", len(there), len(running.Things))
	}
	if running.Shape() != rescue.Shape() || running.Word() != rescue.Word() {
		t.Error("the two looks say something else about the server")
	}
}

// TestHash: the checksum stays the same when only what may change did.
func TestHash(t *testing.T) {
	a, b := recorded(t, "debian-13-running"), recorded(t, "debian-13-running")
	for i := range b.Disks {
		b.Disks[i].Name = fmt.Sprint("sd", string(rune('z'-i)))
	}
	for i := range b.Things {
		b.Things[i].Used, b.Things[i].At, b.Things[i].Mounted, b.Things[i].Written = 1, nil, false, 5
	}
	b.Uptime, b.Boot = 1, "another"
	slices.Reverse(b.Things)
	if a.Hash() != b.Hash() || len(a.Hash()) != 64 {
		t.Error("the checksum depends on names, mounts or used sizes")
	}
	b.Things[0].Size++
	if a.Hash() == b.Hash() {
		t.Error("a thing with another size has the same checksum")
	}
}
