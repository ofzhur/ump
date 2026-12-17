// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package profile

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// imageDisks is a profile's own layout with an image part, as the
// published profile has it.
const imageDisks = "{parts: [{type: image, target: [first], size: all}]}"

// TestTalosProfile: the published profile is Talos's system and a layout
// of its own, and nothing else, and the specification says that ump sets
// nothing beside them. It needs no layouts.yaml.
func TestTalosProfile(t *testing.T) {
	p, err := Parse(repoFile(t, "talos-1.14.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if Family(p.OS) != "talos" || p.OS != "talos-1.14" || p.Timezone != "" || p.Disks.Name != "" {
		t.Errorf("profile %+v", p)
	}
	sets := repoSets(t)
	sets.Layouts = nil
	spec, err := sets.Resolve(p, func(ref string) ([]string, error) {
		t.Errorf("the key %q was asked for; Talos has no users", ref)
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := &Layout{
		Name:  "inline",
		Parts: []Part{{Type: "image", Target: []string{"first"}, Size: "all"}},
	}
	if !reflect.DeepEqual(spec.Layout, want) || !spec.Layout.IsImage() || spec.Layout.IsZFS() {
		t.Errorf("layout %+v", spec.Layout)
	}
	data, err := spec.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"os": "talos-1.14", "timezone": "UTC", "users": []any{}, "userdata": []any{},
		"kernel":   map[string]any{"mitigations": true, "ipv6": true},
		"firewall": map[string]any{"policy": "accept", "allow": []any{}},
		"network":  map[string]any{"rename": false},
	} {
		if !reflect.DeepEqual(got[key], want) {
			t.Errorf("specification: %s is %v, want %v", key, got[key], want)
		}
	}
	if spec.Admin() != "" || p.Admin(sets.Users) != "" {
		t.Errorf("an administrator: %q", spec.Admin())
	}
	if networks, err := sets.ResolvePrivate(p); err != nil || len(networks) != 0 {
		t.Errorf("private networks %v, %v", networks, err)
	}
	if !slices.Equal(Needs("talos"), []string{"machine-config"}) || Needs("image") != nil || Needs("nixos") != nil || Needs("freebsd") != nil {
		t.Errorf("needs: talos %v, image %v", Needs("talos"), Needs("image"))
	}
}

// TestTalosFields: each field that Talos has no place for is refused with
// its sentence, whether it holds much or little, and network.private is
// taken as everywhere.
func TestTalosFields(t *testing.T) {
	const (
		users    = "users: Talos has no users and no SSH; its API takes certificates of the machine configuration (talosctl)"
		userdata = "userdata: Talos runs no scripts; what it should do is in the machine configuration (--machine-config)"
		firewall = "firewall: Talos's firewall is in its machine configuration (NetworkDefaultActionConfig, NetworkRuleConfig)"
		kernel   = "Talos's kernel arguments are part of its image"
	)
	for _, tt := range []struct{ field, yaml, want string }{
		{"users", "users: [ump]", users},
		{"users", "users: [{name: ops, sudo: true, keys: [ump]}]", users},
		{"userdata", "userdata: [ubuntu]", userdata},
		{"userdata", "userdata: [{name: web, script: x}]", userdata},
		{"firewall", "firewall: default", firewall},
		{"firewall", "firewall: {policy: accept}", firewall},
		{"timezone", "timezone: Europe/Berlin", "timezone: Talos has none"},
		{"timezone", "timezone: UTC", "timezone: Talos has none"},
		{"kernel.mitigations", "kernel: {mitigations: false}", "kernel.mitigations: " + kernel},
		{"kernel.mitigations", "kernel: {mitigations: true}", "kernel.mitigations: " + kernel},
		{"kernel.ipv6", "kernel: {ipv6: true}", "kernel.ipv6: " + kernel},
		{"kernel.extra", "kernel: {extra: console=ttyS0}", "kernel.extra: " + kernel},
		{"network.rename", "network: {rename: false}", "network.rename: Talos names its interfaces itself"},
		{"network.rename", "network: {rename: true}", "network.rename: Talos names its interfaces itself"},
	} {
		p, err := Parse([]byte("name: t\nos: talos-1.14\ndisks: " + imageDisks + "\n" + tt.yaml + "\n"))
		if err != nil {
			t.Fatalf("%s: %v", tt.yaml, err)
		}
		want := "profile t: " + tt.want
		if err := p.Validate(); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", tt.yaml, err, want)
		}
		if _, err := p.Resolve(nil, nil, nil, nil, fakeResolver); err == nil || err.Error() != want {
			t.Errorf("%s, resolved: %v, want %q", tt.yaml, err, want)
		}
		// the flag that sets the field says the same
		if TalosRefuses(tt.field) != tt.want {
			t.Errorf("TalosRefuses(%q) = %q, want %q", tt.field, TalosRefuses(tt.field), tt.want)
		}
	}
	if got := TalosRefuses("network.private"); got != "" {
		t.Errorf("network.private is refused: %s", got)
	}
	// what is there and says nothing is not there: ump writes some of it
	// itself (Set)
	p, err := Parse([]byte("name: t\nos: talos-1.14\ndisks: " + imageDisks + "\nusers: []\nuserdata: []\nfirewall: \"\"\ntimezone: \"\"\nkernel: {extra: \"\"}\nnetwork: {private: [default]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Resolve(nil, nil, nil, nil, fakeResolver); err != nil {
		t.Errorf("empty fields: %v", err)
	}
	if networks, err := repoSets(t).ResolvePrivate(p); err != nil || len(networks) != 1 {
		t.Errorf("network.private default: %v, %v", networks, err)
	}
	if p.Network.Private = (PrivateNetworks{"Not A Name"}); p.Validate() == nil {
		t.Error("a private network that is no name is taken")
	}
}

// TestTalosLayouts: Talos takes a layout with an image part and no other,
// and no other system takes that one: the profile's own, or an entry of a
// person's layouts.yaml, whatever its name. The name talos is one like
// the others.
func TestTalosLayouts(t *testing.T) {
	layouts := repoSets(t).Layouts
	own, err := ParseLayouts([]byte(`layouts:
  node-disk:
    description: the second NVMe disk
    parts:
      - {type: image, target: ["nvme1n1$"], size: all}
  talos:
    parts:
      - {type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /}
`))
	if err != nil {
		t.Fatal(err)
	}
	for name, l := range own {
		if layouts[name] != nil {
			t.Fatalf("the published layouts have %s", name)
		}
		layouts[name] = l
	}
	with := func(os, disks string) error {
		p, err := Parse([]byte("name: t\nos: " + os + "\ndisks: " + disks + "\n"))
		if err != nil {
			t.Fatalf("%s: %v", disks, err)
		}
		if Family(os) != "talos" {
			p.Users = []UserRef{{User: &User{Name: "root", Keys: []string{"ump"}}}}
		}
		_, err = p.Resolve(layouts, nil, nil, nil, fakeResolver)
		return err
	}
	const refused = " is for systems that ump partitions: Talos partitions its disk itself; its layout is one image part (docs/talos.md)"
	for _, name := range []string{"lvm-linear", "lvm-raid1", "zfs", "zfs-mirror", "talos"} {
		want := "profile t: layout " + name + refused
		if err := with("talos-1.14", name); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	const inline = "{parts: [{type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /}]}"
	want := "profile t: layout inline" + refused
	if err := with("talos-1.14", inline); err == nil || err.Error() != want {
		t.Errorf("inline: %v, want %q", err, want)
	}
	for _, ok := range []string{"node-disk", imageDisks, `{parts: [{type: image, target: ["nvme1n1$"], size: all, filesystem: ""}]}`} {
		if err := with("talos-1.14", ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	if err := with("talos-1.14", "none-of-them"); err == nil || !strings.Contains(err.Error(), `layout "none-of-them" is not in layouts.yaml`) {
		t.Errorf("an unknown layout: %v", err)
	}
	for _, os := range []string{"ubuntu-26.04", "nixos-25.11", "freebsd-15.1"} {
		for disks, name := range map[string]string{"node-disk": "node-disk", imageDisks: "inline"} {
			want := "profile t: layout " + name + " is Talos's own disk image, which only Talos takes; ump partitions the disks for " + os + " by a layout that says how"
			if err := with(os, disks); err == nil || err.Error() != want {
				t.Errorf("%s with %s: %v, want %q", os, disks, err, want)
			}
		}
	}
	if err := with("ubuntu-26.04", "talos"); err != nil {
		t.Errorf("a layout that partitions, with the name talos: %v", err)
	}
}

// TestImageLayoutRules: an image part stands alone, on the whole of one
// disk, and has nothing that the image brings itself.
func TestImageLayoutRules(t *testing.T) {
	parse := func(parts string) *Layout {
		t.Helper()
		var l Layout
		if err := yaml.Unmarshal([]byte("parts: ["+parts+"]"), &l); err != nil {
			t.Fatalf("%s: %v", parts, err)
		}
		l.Name = "own"
		return &l
	}
	const alone = "an image part is the whole disk: it stands alone in its layout"
	for _, tt := range []struct{ parts, want string }{
		{`{type: image, target: [first], size: all}, {type: slice, target: [".*"], size: rest, filesystem: ext4, mountpoint: /}`, "layout own, part 1 (image): " + alone},
		{`{type: slice, target: [first], size: 1M, filesystem: bios}, {type: image, target: [first], size: all}`, "layout own, part 2 (image): " + alone},
		{`{type: image, target: [first], size: all}, {type: image, target: [sdb], size: all}`, "layout own, part 1 (image): " + alone},
		{`{type: image, target: [first], size: rest}`, `size "rest": an image part is the whole disk, size: all`},
		{`{type: image, target: [first], size: 100G}`, `size "100G"`},
		{`{type: image, target: [first]}`, `size ""`},
		{`{type: image, size: all}`, "0 targets: an image goes on one disk"},
		{`{type: image, target: [first, sdb], size: all}`, "2 targets: an image goes on one disk"},
		{`{type: image, target: [""], size: all}`, `target "" is neither first nor a regular expression`},
		{`{type: image, target: ["sd["], size: all}`, `target "sd[" is neither first nor a regular expression`},
		{`{type: image, target: [first], size: all, filesystem: xfs}`, "no filesystem: the image brings its own partitions"},
		{`{type: image, target: [first], size: all, mountpoint: /}`, "no mountpoint:"},
		{`{type: image, target: [first], size: all, raid: 1}`, "no raid:"},
		{`{type: image, target: [first], size: all, raid: 0}`, "no raid:"},
		{`{type: image, target: [first], size: all, index: 1}`, "no index:"},
		{`{type: image, target: [first], size: all, label: x}`, "no label:"},
		{`{type: image, target: [first], size: all, vg: vg0}`, "no vg:"},
		{`{type: image, target: [first], size: all, name: root}`, "no name:"},
	} {
		if err := parse(tt.parts).Validate(); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v, want %q", tt.parts, err, tt.want)
		}
	}
	if err := parse(`{type: disk-image, target: [first], size: all, filesystem: none}`).Validate(); err == nil || !strings.Contains(err.Error(), "(slice, md, lvm, zfs, image)") {
		t.Errorf("an unknown type: %v", err)
	}
	l := parse(`{type: image, target: [first], size: all}`)
	l.Name = KeepDataLayout
	if l.Validate() == nil {
		t.Error("an image layout named keep-data is taken")
	}
}

// TestTalosSet: --set and a profile made from the published one stay
// profiles for Talos, without a time zone that ump filled in; and one
// that is turned into another system gets that system's defaults.
func TestTalosSet(t *testing.T) {
	p, err := Parse(repoFile(t, "talos-1.14.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range []string{`disks={parts: [{type: image, target: [sdb], size: all}]}`, `disks.parts[0].target=[sdb]`} {
		q, err := p.Set([]string{set})
		if err != nil {
			t.Fatal(err)
		}
		if spec, err := q.Resolve(nil, nil, nil, nil, fakeResolver); err != nil || spec.Layout.Parts[0].Target[0] != "sdb" {
			t.Errorf("after --set %s: %+v, %v", set, spec, err)
		}
	}
	q, err := p.Set([]string{"kernel.ipv6=true"})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Validate(); err == nil || !strings.HasSuffix(err.Error(), TalosRefuses("kernel.ipv6")) {
		t.Errorf("after --set kernel.ipv6: %v", err)
	}
	if q, err = p.Set([]string{"os=ubuntu-26.04"}); err != nil || q.Timezone != "UTC" {
		t.Errorf("after --set os: %+v, %v", q, err)
	}
}
