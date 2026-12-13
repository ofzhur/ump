// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"testing"
)

func TestDiskString(t *testing.T) {
	for _, c := range []struct {
		disk Disk
		want string
	}{
		{Disk{Size: 512_000_000_000, Type: DiskNVMe}, "512 GB nvme"},
		{Disk{Size: 1_920_000_000_000, Type: DiskNVMe}, "1.92 TB nvme"},
		{Disk{Size: 3_840_000_000_000, Type: DiskSSD}, "3.84 TB ssd"},
		{Disk{Size: 16_000_000_000_000, Type: DiskHDD}, "16 TB hdd"},
		{Disk{Size: 40_000_000_000}, "40 GB"},
		{Disk{Size: 1_500_000_000_000}, "1.5 TB"},
		{Disk{Size: 512_110_190_592}, "512.11 GB"},
		{Disk{Size: 999}, "999 B"},
		{Disk{Size: 2_000}, "2 KB"},
		{Disk{Size: 3_000_000_000_000_000}, "3 PB"},
	} {
		if got := c.disk.String(); got != c.want {
			t.Errorf("%d %s: got %q, want %q", c.disk.Size, c.disk.Type, got, c.want)
		}
	}
}

// TestHardwareJSON: sizes are plain numbers of bytes, unknown facts are
// left out.
func TestHardwareJSON(t *testing.T) {
	hw := Hardware{
		Source: HardwareFromCatalog,
		Arch:   "amd64",
		CPU:    CPU{Model: "AMD Ryzen 5 3600", Cores: 6},
		Memory: 64 << 30,
		Disks:  []Disk{{Size: 512_000_000_000, Type: DiskNVMe}},
	}
	data, err := json.Marshal(hw)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"source":"catalog","arch":"amd64","cpu":{"model":"AMD Ryzen 5 3600","cores":6},"memory":68719476736,"disks":[{"size":512000000000,"type":"nvme"}]}`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
}
