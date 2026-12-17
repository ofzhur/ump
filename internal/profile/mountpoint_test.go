// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package profile

import (
	"fmt"
	"strings"
	"testing"
)

// TestLayoutMountpoints: a part with a file system that is made to be
// mounted needs a mountpoint, on a partition, an array and a volume; the
// installer has nowhere to put it, and found that out after the wipe.
func TestLayoutMountpoints(t *testing.T) {
	check := func(parts string) error {
		t.Helper()
		layouts, err := ParseLayouts([]byte("layouts:\n  own:\n    parts:\n" + parts))
		if err != nil {
			t.Fatalf("%v:\n%s", err, parts)
		}
		return layouts["own"].Validate()
	}
	const root = "      - {type: slice, target: [first], size: 20G, filesystem: ext4, mountpoint: /}\n"
	const group = root + "      - {type: slice, target: [first], size: 100G, filesystem: lvm, vg: data}\n"
	for fs, article := range map[string]string{"ext4": "an", "xfs": "an", "btrfs": "a", "vfat": "a"} {
		for _, c := range []struct{ before, part, kind string }{
			{root, "type: slice, target: [first], size: rest", "part 2 (slice)"},
			{root, "type: md, target: [\".*\"], raid: 1, size: rest", "part 2 (md)"},
			{group, "type: lvm, vg: data, name: files, size: rest", "part 3 (lvm)"},
		} {
			want := fmt.Sprintf("layout own, %s: %s %s part needs a mountpoint", c.kind, article, fs)
			if err := check(c.before + "      - {" + c.part + ", filesystem: " + fs + "}\n"); err == nil || err.Error() != want {
				t.Errorf("%s: %v, want %q", fs, err, want)
			}
			if err := check(c.before + "      - {" + c.part + ", filesystem: " + fs + ", mountpoint: /srv}\n"); err != nil {
				t.Errorf("%s at /srv: %v", fs, err)
			}
		}
	}
	// the uses of a part that have none
	for _, part := range []string{
		"type: slice, target: [first], size: 1M, filesystem: bios",
		"type: slice, target: [first], size: 4G, filesystem: swap",
		"type: slice, target: [first], size: rest, filesystem: none",
		"type: slice, target: [first], size: rest, filesystem: lvm, vg: data",
		"type: md, target: [\".*\"], raid: 1, size: rest, filesystem: none",
	} {
		if err := check(root + "      - {" + part + "}\n"); err != nil {
			t.Errorf("%s: %v", part, err)
		}
	}
	// beside a zfs part such a partition has no place at all
	if err := check("      - {type: slice, target: [first], size: 1G, filesystem: ext4}\n      - {type: zfs, target: [first], size: rest, mountpoint: /}\n"); err == nil || !strings.Contains(err.Error(), "beside a zfs part a layout has efi, bios and swap slices only") {
		t.Errorf("beside a zfs part: %v", err)
	}
	// every published layout passes
	layouts, err := ParseLayouts(repoFile(t, "layouts.yaml"))
	if err != nil || len(layouts) == 0 {
		t.Fatalf("%d published layouts: %v", len(layouts), err)
	}
	for name, l := range layouts {
		if err := l.Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
