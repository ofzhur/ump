// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"encoding/json"
	"slices"
	"strings"
)

// KeepPlanPath is where the library has the installer write its plan for
// keeping the data, in the rescue system. The CLI has a place of its own.
const KeepPlanPath = RunDir + "/plan.json"

// KeepPlanFirst makes room for the plan before the installer runs
// (InstallerCommand), as the directory is the runner's, which has not run
// yet; a plan of an earlier run is none of this one's. KeepPlanCommand
// prints the plan.
const (
	KeepPlanFirst   = "mkdir -p -m 700 " + RunDir + " && rm -f " + KeepPlanPath + " && "
	KeepPlanCommand = "cat " + KeepPlanPath
)

// BootIDCommand prints which boot of a machine it runs in, as the look at
// its disks names it.
const BootIDCommand = "cat /proc/sys/kernel/random/boot_id"

// HaltCommand shuts the running system of a server down before its
// provider resets it, for an installation that keeps the volumes that
// system has mounted. The system is halted, not switched off, so that the
// provider's reset finds a machine with its power on. The command's
// connection may end before its status comes (255).
func HaltCommand(freebsd, sudo bool) string {
	command := "systemctl halt || shutdown -H now"
	if freebsd {
		command = "shutdown -h now"
	}
	if sudo {
		return "sudo -n sh -c " + ShellJoin([]string{command})
	}
	return command
}

// KeepOptions are what the installer is told about an installation that
// keeps the data.
type KeepOptions struct {
	// Root is the old root: a device, UUID=..., or one of these with
	// :SUBVOLUME; empty for the one the installer finds.
	Root string
	// KeepRoot keeps the old system's files in /old-root-DATE.
	KeepRoot bool
	// Format are the mountpoints of further volumes to format.
	Format []string
}

// Args are the installer's arguments, the same for its two runs: the one
// that plans (--plan FILE) and the one that installs (--confirm HASH).
func (k KeepOptions) Args() []string {
	args := []string{"--keep-data"}
	if k.Root != "" {
		args = append(args, "--root", k.Root)
	}
	if k.KeepRoot {
		args = append(args, "--keep-root")
	}
	for _, f := range k.Format {
		args = append(args, "--format", f)
	}
	return args
}

// KeepPlan is the installer's plan for keeping the data, as far as the CLI
// reads it: a refusal, or the old root, how it was found, and the hash that
// confirms the plan. The library compares the whole plan with a decision
// and reads it in pkg/disks (planDoc), which depends on no provider and no
// profile: a key that changes in install.sh changes in both.
type KeepPlan struct {
	Refused string `json:"refused"`
	Hash    string `json:"hash"`
	Root    struct {
		Device    string `json:"device"`
		Subvolume string `json:"subvolume"`
		By        string `json:"by"`
		// Known is false where --root names a device on which the
		// installer found no old system it knows; a plan without the
		// field is one of a root it knows.
		Known *bool `json:"known"`
	} `json:"root"`
	// Resumed says that the plan goes on after an installation that
	// failed, from what that one saved of the old system, and Shrunk
	// that it keeps less than the first plan did (the installer says
	// shrunk of a resumed plan alone).
	Resumed    bool `json:"resumed"`
	Shrunk     bool `json:"shrunk"`
	Candidates []struct {
		Device    string `json:"device"`
		Subvolume string `json:"subvolume"`
		System    string `json:"system"`
		Hostname  string `json:"hostname"`
	} `json:"candidates"`
}

// ParseKeepPlan reads the plan file of the installer.
func ParseKeepPlan(data []byte) (*KeepPlan, error) {
	k := &KeepPlan{}
	if err := json.Unmarshal(data, k); err != nil {
		return nil, err
	}
	return k, nil
}

// RootName is the old root as --root names one: the device, with
// :SUBVOLUME on btrfs.
func (k *KeepPlan) RootName() string {
	if k.Root.Subvolume != "" {
		return k.Root.Device + ":" + k.Root.Subvolume
	}
	return k.Root.Device
}

// CandidateNames are the old systems the installer found, each as --root
// names it, with its system and hostname.
func (k *KeepPlan) CandidateNames() []string {
	var out []string
	for _, c := range k.Candidates {
		name := c.Device
		if c.Subvolume != "" {
			name += ":" + c.Subvolume
		}
		if what := strings.Join(slices.DeleteFunc([]string{c.System, c.Hostname}, func(s string) bool { return s == "" }), ", "); what != "" {
			name += " (" + what + ")"
		}
		out = append(out, name)
	}
	return out
}
