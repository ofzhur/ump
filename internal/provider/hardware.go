// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// CapHardware is implemented by providers that say what hardware a
// machine has (see HardwareReporter).
const CapHardware Capability = "hardware"

// Hardware sources: where a provider's hardware facts come from.
const (
	// HardwareFromAPI: the provider's API states the machine's hardware
	// (a cloud server's type: its vCPUs, memory and disk).
	HardwareFromAPI = "api"
	// HardwareFromCatalog: the provider's product catalog describes the
	// product the machine is (a dedicated server's model), and the facts
	// are read from that description.
	HardwareFromCatalog = "catalog"
)

// ErrHardwareUnknown is returned by HardwareReporter.Hardware when the
// provider does not say what hardware the machine has: a product its
// catalog no longer lists, such as a server bought at an auction. It
// comes wrapped with the reason; test for it with errors.Is.
var ErrHardwareUnknown = errors.New("the provider does not say what hardware this machine has")

// Hardware is what a provider says about a machine's hardware, without
// logging in to it. Facts the provider does not state are left empty.
//
// Memory and disk sizes are in bytes, converted from the provider's
// figures by the rule each is sold by:
//
//   - Memory is 1024-based. Providers quote RAM in GB that are GiB, so
//     "64 GB DDR4 RAM" is 64 × 2^30 bytes and a cloud server type's
//     4 GB are 4 × 2^30 bytes.
//   - Disk sizes are 1000-based, as drives are sold: "512 GB NVMe SSD"
//     is 512 × 10^9 bytes, "3.84 TB" is 3.84 × 10^12 bytes, and a cloud
//     server's 40 GB disk is 40 × 10^9 bytes. A size is the quoted
//     capacity, not a measurement: the block device the system sees can
//     be a little larger.
//
// Bytes prints in 1024-based units, which is right for memory; a disk
// prints as it is sold with Disk.String ("512 GB nvme").
type Hardware struct {
	// Source is where the facts come from: HardwareFromAPI or
	// HardwareFromCatalog.
	Source string `json:"source" yaml:"source"`
	// Arch is the CPU architecture (amd64, arm64) where known.
	Arch string `json:"arch,omitempty" yaml:"arch,omitempty"`
	// CPU is the processor.
	CPU CPU `json:"cpu" yaml:"cpu"`
	// Memory is the RAM, 1024-based.
	Memory Bytes `json:"memory,omitempty" yaml:"memory,omitempty"`
	// Disks are the local disks, one entry per disk: "2 x 512 GB NVMe
	// SSD" is two.
	Disks []Disk `json:"disks,omitempty" yaml:"disks,omitempty"`
	// Description is the provider's own text the facts were read from
	// (a catalog's lines, a server type's description), for display.
	Description []string `json:"description,omitempty" yaml:"description,omitempty"`
}

// CPU describes a machine's processor.
type CPU struct {
	// Model is the processor model, e.g. "AMD Ryzen 7 3700X".
	Model string `json:"model,omitempty" yaml:"model,omitempty"`
	// Cores is the number of physical cores; for a cloud server the
	// number of vCPUs.
	Cores int `json:"cores,omitempty" yaml:"cores,omitempty"`
	// Threads is the number of hardware threads, where known.
	Threads int `json:"threads,omitempty" yaml:"threads,omitempty"`
	// Type is shared or dedicated for a cloud server's vCPUs; empty for
	// a dedicated server.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
}

// Disk is one local disk.
type Disk struct {
	// Size is the disk's capacity as the provider quotes it, 1000-based.
	Size Bytes `json:"size" yaml:"size"`
	// Type is nvme, ssd or hdd where known.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
}

// String renders the disk as it is sold, in 1000-based units with its
// type: "512 GB nvme", "3.84 TB nvme", "16 TB hdd".
func (d Disk) String() string {
	s := decimalSize(d.Size)
	if d.Type != "" {
		s += " " + d.Type
	}
	return s
}

// decimalSize prints a size in 1000-based units with up to two decimals:
// 512 GB, 1.92 TB.
func decimalSize(b Bytes) string {
	if b < 1000 {
		return strconv.FormatInt(int64(b), 10) + " B"
	}
	v, exp := float64(b), -1
	for v >= 1000 && exp < 4 {
		v /= 1000
		exp++
	}
	s := strconv.FormatFloat(v, 'f', 2, 64)
	s = strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
	return s + " " + string("KMGTP"[exp]) + "B"
}

// Disk types.
const (
	DiskNVMe = "nvme"
	DiskSSD  = "ssd"
	DiskHDD  = "hdd"
)

// HardwareReporter is implemented by providers that can say what
// hardware a machine has. Hardware returns an error that is
// ErrHardwareUnknown (errors.Is) when the provider does not say; other
// errors are the API's (APIError) or a machine reference the provider
// cannot read.
type HardwareReporter interface {
	Provider
	Hardware(ctx context.Context, m Machine) (*Hardware, error)
}
