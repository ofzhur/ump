// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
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
// catalog no longer lists, such as a server bought at an auction.
var ErrHardwareUnknown = errors.New("the provider does not say what hardware this machine has")

// Hardware is what a provider says about a machine's hardware, without
// logging in to it. Facts the provider does not state are left empty.
type Hardware struct {
	// Source is where the facts come from: HardwareFromAPI or
	// HardwareFromCatalog.
	Source string `json:"source" yaml:"source"`
	// Arch is the CPU architecture (amd64, arm64) where known.
	Arch string `json:"arch,omitempty" yaml:"arch,omitempty"`
	// CPU is the processor.
	CPU CPU `json:"cpu" yaml:"cpu"`
	// Memory is the RAM.
	Memory Bytes `json:"memory,omitempty" yaml:"memory,omitempty"`
	// Disks are the local disks, one entry per disk.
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
	// Size is the disk's capacity as the provider quotes it.
	Size Bytes `json:"size" yaml:"size"`
	// Type is nvme, ssd or hdd where known.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
}

// Disk types.
const (
	DiskNVMe = "nvme"
	DiskSSD  = "ssd"
	DiskHDD  = "hdd"
)

// HardwareReporter is implemented by providers that can say what
// hardware a machine has. Hardware returns ErrHardwareUnknown when the
// provider does not say; other errors are the API's.
type HardwareReporter interface {
	Provider
	Hardware(ctx context.Context, m Machine) (*Hardware, error)
}
