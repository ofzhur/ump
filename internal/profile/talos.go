// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package profile

import (
	"fmt"
	"regexp"
	"strings"
)

// NeedsMachineConfig is what a catalogue's entry needs (Published.Needs)
// whose system installs only with a machine configuration, a file that
// each installation brings: Talos.
const NeedsMachineConfig = "machine-config"

// Needs are what each installation of a system must bring beside the
// profile, for the family Family says; nothing for most.
func Needs(family string) []string {
	if family == "talos" {
		return []string{NeedsMachineConfig}
	}
	return nil
}

// talosRefuses are the fields of a profile that Talos has no place for,
// each with the sentence that refuses it. Talos is configured by its
// machine configuration and by nothing else, so a field that was dropped
// in silence would look applied.
var talosRefuses = map[string]string{
	"users":              "users: Talos has no users and no SSH; its API takes certificates of the machine configuration (talosctl)",
	"userdata":           "userdata: Talos runs no scripts; what it should do is in the machine configuration (--machine-config)",
	"firewall":           "firewall: Talos's firewall is in its machine configuration (NetworkDefaultActionConfig, NetworkRuleConfig)",
	"timezone":           "timezone: Talos has none",
	"kernel.mitigations": "kernel.mitigations: Talos's kernel arguments are part of its image",
	"kernel.ipv6":        "kernel.ipv6: Talos's kernel arguments are part of its image",
	"kernel.extra":       "kernel.extra: Talos's kernel arguments are part of its image",
	"network.rename":     "network.rename: Talos names its interfaces itself",
}

// TalosRefuses is the sentence with which a field of a profile (users,
// kernel.ipv6, ...) is refused for Talos, the same for the flag that sets
// the field; empty for a field Talos takes.
func TalosRefuses(field string) string { return talosRefuses[field] }

// validateTalos checks a profile for Talos: the layout is Talos's own
// disk image, and no field is there that Talos would not see.
func (p *Profile) validateTalos() error {
	for _, f := range []struct {
		field string
		set   bool
	}{
		{"users", len(p.Users) > 0},
		{"userdata", len(p.Userdata) > 0},
		{"firewall", !p.Firewall.IsZero()},
		{"timezone", p.Timezone != ""},
		{"kernel.mitigations", p.Kernel.Mitigations != nil},
		{"kernel.ipv6", p.Kernel.IPv6 != nil},
		{"kernel.extra", strings.TrimSpace(p.Kernel.Extra) != ""},
		{"network.rename", p.Network.Rename != nil},
	} {
		if f.set {
			return fmt.Errorf("profile %s: %s", p.Name, TalosRefuses(f.field))
		}
	}
	if l := p.Disks.Layout; l != nil {
		if !l.IsImage() {
			return p.notTalosLayout(l)
		}
		if err := l.Validate(); err != nil {
			return fmt.Errorf("profile %s: %w", p.Name, err)
		}
	}
	if err := p.Network.Private.Validate(); err != nil {
		return fmt.Errorf("profile %s: %w", p.Name, err)
	}
	return nil
}

// notTalosLayout refuses a layout that partitions. It names no layout to
// take instead: none is published, the published profile has its own.
func (p *Profile) notTalosLayout(l *Layout) error {
	return fmt.Errorf("profile %s: layout %s is for systems that ump partitions: Talos partitions its disk itself; its layout is one image part (docs/talos.md)", p.Name, l.Name)
}

// resolveTalos is Resolve for Talos, whose profile is its system and its
// disk. What the specification has beside them says that ump sets
// nothing: no users and no userdata, a firewall that is open, and the
// kernel's own switches as they are.
func (p *Profile) resolveTalos(layouts map[string]*Layout) (*Spec, error) {
	layout, err := p.layout(layouts)
	if err != nil {
		return nil, err
	}
	if !layout.IsImage() {
		return nil, p.notTalosLayout(layout)
	}
	return &Spec{
		OS:       p.OS,
		Timezone: "UTC",
		Kernel:   KernelSpec{Mitigations: true, IPv6: true},
		Layout:   layout,
		Users:    []User{},
		Userdata: []Userdata{},
		Firewall: Firewall{Policy: "accept", Allow: []Allow{}},
		Profile:  ProfileInfo{Name: p.Name, Description: p.Description},
	}, nil
}

// IsImage reports whether the layout has an image part: one disk gets
// the disk image of the system, which brings its own partitions. Such a
// layout is Talos's; the other systems take none.
func (l *Layout) IsImage() bool {
	for _, p := range l.Parts {
		if p.Type == "image" {
			return true
		}
	}
	return false
}

// validateImage checks a layout with an image part: that part alone, on
// the whole of one disk. Which disk a regular expression finds is known
// on the server only; here it is one target, so that nobody writes a
// list and expects the image on each.
func (l *Layout) validateImage() error {
	for i, p := range l.Parts {
		if p.Type != "image" {
			continue
		}
		at := fmt.Sprintf("layout %s, part %d (%s)", l.Name, i+1, p.Type)
		if len(l.Parts) > 1 {
			return fmt.Errorf("%s: an image part is the whole disk: it stands alone in its layout", at)
		}
		if p.Size != "all" {
			return fmt.Errorf("%s: size %q: an image part is the whole disk, size: all", at, p.Size)
		}
		if len(p.Target) != 1 {
			return fmt.Errorf("%s: %d targets: an image goes on one disk, so it has one (first, or a regular expression on the disk path that finds one disk)", at, len(p.Target))
		}
		if t := p.Target[0]; t != "first" {
			if _, err := regexp.Compile(t); err != nil || t == "" {
				return fmt.Errorf("%s: target %q is neither first nor a regular expression on the disk path", at, t)
			}
		}
		for _, f := range []struct {
			name string
			set  bool
		}{
			{"filesystem", p.Filesystem != ""},
			{"mountpoint", p.Mountpoint != ""},
			{"raid", p.Raid != nil},
			{"index", p.Index != 0},
			{"label", p.Label != ""},
			{"vg", p.VG != ""},
			{"name", p.Name != ""},
		} {
			if f.set {
				return fmt.Errorf("%s: an image part has target and size alone, no %s: the image brings its own partitions and file systems", at, f.name)
			}
		}
	}
	return nil
}
