// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package profile

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// unlisted are profiles of profiles/ that the index leaves out on
// purpose, each with why. images/upload.sh still publishes their files,
// so a name finds them; they are not listed, and the CLI does not take
// them for published ones.
var unlisted = map[string]string{
	"talos-1.14": "ump does not install Talos yet, and the index must not offer what cannot be installed",
}

// repoSets are the repository's files of named entries, as Storage.Sets
// gives a storage's.
func repoSets(t *testing.T) *Sets {
	t.Helper()
	var s Sets
	var err error
	if s.Layouts, err = ParseLayouts(repoFile(t, LayoutsFile)); err != nil {
		t.Fatal(err)
	}
	if s.Firewalls, err = ParseFirewalls(repoFile(t, FirewallsFile)); err != nil {
		t.Fatal(err)
	}
	if s.Networks, err = ParseNetworks(repoFile(t, NetworksFile)); err != nil {
		t.Fatal(err)
	}
	if s.Users, err = ParseUsers(repoFile(t, UsersFile)); err != nil {
		t.Fatal(err)
	}
	if s.Userdata, err = ParseUserdata(repoFile(t, UserdataFile)); err != nil {
		t.Fatal(err)
	}
	return &s
}

// TestRepositoryIndex: profiles/index.json, which upload.sh publishes
// and ump builds in, lists every profile of profiles/ (or the profile is
// left out on purpose, in unlisted), says of each what its file says,
// and names the files of named entries.
func TestRepositoryIndex(t *testing.T) {
	c, err := ParseCatalogue(repoFile(t, IndexFile))
	if err != nil {
		t.Fatalf("profiles/index.json: %v", err)
	}
	builtin := Builtin()
	if !builtin.Builtin || c.Builtin {
		t.Errorf("Builtin flags: built in %v, read %v", builtin.Builtin, c.Builtin)
	}
	builtin.Builtin = false
	if !reflect.DeepEqual(builtin, c) {
		t.Errorf("the built-in catalogue is not profiles/index.json:\n%+v\n%+v", builtin, c)
	}
	if !slices.Equal(c.Sets, SetFiles()) {
		t.Errorf("index sets %v, want %v", c.Sets, SetFiles())
	}
	files, err := filepath.Glob(filepath.Join("..", "..", "profiles", "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no published files: %v", err)
	}
	onDisk := map[string]bool{}
	for _, path := range files {
		file := filepath.Base(path)
		if slices.Contains(SetFiles(), file) {
			continue
		}
		name := strings.TrimSuffix(file, ".yaml")
		onDisk[name] = true
		_, listed := c.Lookup(name)
		why, left := unlisted[name]
		switch {
		case listed && left:
			t.Errorf("profiles/%s is in index.json and in unlisted; take it out of one", file)
		case !listed && !left:
			t.Errorf("profiles/%s is not in profiles/index.json: add it there (its name, os, family, archs and description), or to unlisted in this test with why it is left out", file)
		case left && strings.TrimSpace(why) == "":
			t.Errorf("unlisted %s: say why it is left out", name)
		}
	}
	for _, f := range SetFiles() {
		if _, err := os.Stat(filepath.Join("..", "..", "profiles", f)); err != nil {
			t.Errorf("profiles/%s: %v", f, err)
		}
	}
	for name := range unlisted {
		if !onDisk[name] {
			t.Errorf("unlisted %s has no file in profiles/", name)
		}
	}
	for _, e := range c.Profiles {
		if !onDisk[e.Name] {
			t.Errorf("index.json lists %s, and profiles/%s.yaml is not there", e.Name, e.Name)
			continue
		}
		p, err := Parse(repoFile(t, e.Name+".yaml"))
		if err != nil {
			t.Errorf("profiles/%s.yaml: %v", e.Name, err)
			continue
		}
		if p.Name != e.Name || p.OS != e.OS || p.Description != e.Description || e.Family != Family(p.OS) {
			t.Errorf("index.json says of %s: name %q, os %q, family %q, description %q;\nits file says name %q, os %q (family %q), description %q",
				e.Name, e.Name, e.OS, e.Family, e.Description, p.Name, p.OS, Family(p.OS), p.Description)
		}
		if !slices.Equal(e.Needs, Needs(e.Family)) {
			t.Errorf("index.json says that %s needs %q; its family %s needs %q", e.Name, e.Needs, e.Family, Needs(e.Family))
		}
		if len(e.Archs) == 0 {
			t.Errorf("index.json: %s has no architectures", e.Name)
		}
		for _, a := range e.Archs {
			if a != "amd64" && a != "arm64" {
				t.Errorf("index.json: %s: architecture %q is not amd64 or arm64", e.Name, a)
			}
		}
	}
	// Arch Linux and CachyOS are built for x86_64 only (images/arch)
	for _, name := range []string{"archlinux", "cachyos"} {
		if e, ok := c.Lookup(name); ok && !slices.Equal(e.Archs, []string{"amd64"}) {
			t.Errorf("index.json: %s on %v; it is built for amd64 only", name, e.Archs)
		}
	}
}

// TestPublishedProfilesResolve: every published profile, in the index
// or unlisted, parses and resolves with the published named entries, as
// published and with a key resolver that knows only ump, as a library
// user has it. Resolve does not read the private networks:
// network.private none changes what ResolvePrivate gives, not the
// specification.
func TestPublishedProfilesResolve(t *testing.T) {
	sets := repoSets(t)
	for n, l := range sets.Layouts {
		if err := l.Validate(); err != nil {
			t.Errorf("layout %s: %v", n, err)
		}
	}
	for n, f := range sets.Firewalls {
		if err := f.Validate(); err != nil {
			t.Errorf("firewall %s: %v", n, err)
		}
	}
	for n, net := range sets.Networks {
		if err := net.Validate(); err != nil {
			t.Errorf("network %s: %v", n, err)
		}
	}
	for n, u := range sets.Users {
		if err := u.Validate(); err != nil {
			t.Errorf("user %s: %v", n, err)
		}
	}
	for n, u := range sets.Userdata {
		if err := u.Validate(); err != nil {
			t.Errorf("userdata %s: %v", n, err)
		}
	}
	onlyUmp := func(ref string) ([]string, error) {
		if ref == "ump" {
			return fakeResolver(ref)
		}
		return nil, nil
	}
	// the listed profiles and the unlisted ones: upload.sh publishes both
	// (TestRepositoryIndex makes every profile one or the other)
	for _, name := range append(Builtin().Names(), slices.Sorted(maps.Keys(unlisted))...) {
		p, err := Parse(repoFile(t, name+".yaml"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		spec, err := sets.Resolve(p, fakeResolver)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if Family(p.OS) == "talos" {
			// no users, no keys and no private network: TestTalosProfile
			continue
		}
		if spec.OS != p.OS || spec.Admin() == "" || spec.Profile.Name != name || spec.Network.Private != nil || spec.Network.PrivateNetworks != nil {
			t.Errorf("%s: os %s, admin %q, profile %+v, network %+v", name, spec.OS, spec.Admin(), spec.Profile, spec.Network)
		}
		data, err := spec.JSON()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		networks, err := sets.ResolvePrivate(p)
		if err != nil || len(networks) == 0 {
			t.Errorf("%s: private networks %v, %v", name, networks, err)
		}
		q, err := p.Set([]string{"network.private=" + NoPrivateNetwork})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if networks, err := sets.ResolvePrivate(q); err != nil || len(networks) != 0 {
			t.Errorf("%s with network.private none: %v, %v", name, networks, err)
		}
		if none, err := sets.Resolve(q, fakeResolver); err != nil {
			t.Errorf("%s with network.private none: %v", name, err)
		} else if same, err := none.JSON(); err != nil || string(same) != string(data) {
			t.Errorf("%s: network.private none changes the specification:\n%s\n%s", name, data, same)
		}
		spec, err = sets.Resolve(q, onlyUmp)
		if err != nil {
			t.Errorf("%s with the key ump alone: %v", name, err)
			continue
		}
		if len(spec.Users) != 1 || len(spec.Users[0].Keys) != 1 {
			t.Errorf("%s with the key ump alone: users %+v", name, spec.Users)
		}
	}
}

// TestPublishedLayoutsForOlderVersions: the published layouts.yaml has
// only part types that ump v0.11.0 knows. Every version in use downloads
// that file, and v0.11.0 checks each layout in it when a person saves an
// edit of any one: one part of a type it does not know, and no edit is
// saved any more. A layout with a newer type goes into the profile that
// needs it, as Talos's does.
func TestPublishedLayoutsForOlderVersions(t *testing.T) {
	known := []string{"slice", "md", "lvm", "zfs"}
	layouts := repoSets(t).Layouts
	if len(layouts) == 0 {
		t.Fatal("no layouts in layouts.yaml")
	}
	for name, l := range layouts {
		for i, p := range l.Parts {
			if !slices.Contains(known, p.Type) {
				t.Errorf("layouts.yaml: layout %s, part %d has the type %q, which v0.11.0 does not know (%s): put the layout into the profile that needs it", name, i+1, p.Type, strings.Join(known, ", "))
			}
		}
	}
}

func TestParseCatalogue(t *testing.T) {
	c, err := ParseCatalogue([]byte(`{"profiles": [{"name": "web", "os": "ubuntu-26.04", "family": "image", "archs": ["amd64", "riscv64"], "description": "Web", "needs": ["machine-config", "word-of-a-later-ump"], "since": "later"}],
		"sets": ["layouts.yaml"], "format": 2}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(c.Names(), []string{"web"}) || c.Builtin {
		t.Errorf("catalogue %+v", c)
	}
	if e, ok := c.Lookup("web"); !ok || e.OS != "ubuntu-26.04" || !slices.Equal(e.Archs, []string{"amd64", "riscv64"}) || !slices.Equal(e.Needs, []string{NeedsMachineConfig, "word-of-a-later-ump"}) {
		t.Errorf("lookup: %+v %v", e, ok)
	}
	if _, ok := c.Lookup("db"); ok {
		t.Error("lookup of a name it does not have")
	}
	// an index may list no profile, and need not name the files
	if c, err := ParseCatalogue([]byte(`{"profiles": []}`)); err != nil || len(c.Profiles) != 0 || len(c.Sets) != 0 {
		t.Errorf("an empty index: %+v, %v", c, err)
	}
	for _, bad := range []struct{ data, want string }{
		{``, "not a JSON object"},
		{`null`, "not a JSON object"},
		{`<html>`, "not a JSON object"},
		{`{"profiles": [}`, "not a profile index"},
		{`{"profiles": []} {}`, "more after the JSON object"},
		{`{"profiles": "web"}`, "not a profile index"},
		{`{}`, "not a profile index: no list profiles"},
		{`{"message": "Access Denied"}`, "not a profile index: no list profiles"},
		{`{"profile": [{"name": "web", "os": "ubuntu-26.04"}]}`, "not a profile index: no list profiles"},
		{`{"profiles": null, "sets": ["layouts.yaml"]}`, "not a profile index: no list profiles"},
		{`{"profiles": [{"name": "../x", "os": "ubuntu-26.04"}]}`, `"../x" is not a profile name`},
		{`{"profiles": [{"name": "Web", "os": "ubuntu-26.04"}]}`, `"Web" is not a profile name`},
		{`{"profiles": [{"name": "layouts", "os": "ubuntu-26.04"}]}`, `"layouts" is not a profile name`},
		{`{"profiles": [{"os": "ubuntu-26.04"}]}`, `profile 1: "" is not a profile name`},
		{`{"profiles": [{"name": "web", "os": "ubuntu-26.04"}, {"name": "web", "os": "debian-13"}]}`, "profile web is listed twice"},
		{`{"profiles": [{"name": "web", "os": ""}]}`, `profile web: os "" is not an image name`},
		{`{"profiles": [{"name": "web", "os": "a/b"}]}`, `os "a/b" is not an image name`},
		{`{"profiles": [{"name": "web", "os": "ubuntu-26.04", "archs": ["x86 64"]}]}`, `"x86 64" is not an architecture`},
		{`{"profiles": [{"name": "web", "os": "ubuntu-26.04", "needs": ["a file"]}]}`, `needs "a file" is not a word like machine-config`},
		{`{"profiles": [{"name": "web", "os": "ubuntu-26.04", "needs": "machine-config"}]}`, "not a profile index"},
		{`{"profiles": [{"name": "web", "os": "ubuntu-26.04", "description": "one\ntwo"}]}`, "more than one line"},
		{`{"profiles": [], "sets": ["../layouts.yaml"]}`, `"../layouts.yaml" is not a file name`},
		{`{"profiles": [], "sets": ["layouts.json"]}`, `"layouts.json" is not a file name`},
	} {
		if _, err := ParseCatalogue([]byte(bad.data)); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Errorf("%s: %v, want %q", bad.data, err, bad.want)
		}
	}
}

// TestBuiltinIsACopy: what a caller does to the catalogue Builtin gave
// does not reach the next one, nor the CLI's list.
func TestBuiltinIsACopy(t *testing.T) {
	a := Builtin()
	want := Builtin()
	a.Profiles[0].Name = "changed"
	a.Profiles[0].Archs[0] = "changed"
	a.Sets[0] = "changed"
	a.Profiles = a.Profiles[:1]
	if b := Builtin(); !reflect.DeepEqual(b, want) {
		t.Errorf("Builtin changed by a caller: %+v", b)
	}
}

func TestIsProfileName(t *testing.T) {
	for _, ok := range []string{"ubuntu-26.04", "web", "db_1", "0x", "index"} {
		if !IsProfileName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "Web", "-web", ".web", "a/b", `a\b`, "../web", "web.yaml/x", "a b", "layouts", "firewalls", "networks", "users", "userdata"} {
		if IsProfileName(bad) {
			t.Errorf("%q taken", bad)
		}
	}
}
