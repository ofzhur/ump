// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package disks says what is on a server's disks. Looking writes nothing:
// a shell script (install/survey.sh) runs on the server, in the system that
// runs there or in a rescue system, and this package reads its answer into
// a Survey: the disks, what lies on them, whether that is the system alone
// or data, and what could not be told.
//
// A Decision says what may be lost and what must stay. Survey.Decide makes
// one, Decision.Check compares it with another look, and Decision.Targets
// finds its disks there. All of it is computed, without a clock or a
// network.
//
// There is no SSH in it. A caller runs Command on the server with Script on
// its standard input, reads at most MaxOutput bytes of its standard output
// and gives them to Parse. pkg/install.Survey does that on a connection of
// this module's transport.
package disks

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"time"

	"github.com/ofzhur/ump/install"
)

// Command is what runs on the server, with the script on its standard
// input: as root, or as root through sudo where that asks for no
// password, or as the user that logged in, who sees little. Nothing is
// stored on the server.
const Command = `if [ "$(id -u)" = 0 ]; then exec sh -s; elif sudo -n true </dev/null 2>/dev/null; then exec sudo -n sh -s; else exec sh -s; fi`

const (
	// MaxOutput is how many bytes of the script's output a caller reads:
	// more is an error, and Parse refuses it.
	MaxOutput = 1 << 20
	// MaxSurvey is the most bytes that a Survey has as JSON.
	MaxSurvey = 256 << 10
)

// The time that the script has in all when Options.Limit is 0.
const (
	LimitRunning = 60 * time.Second
	LimitRescue  = 3 * time.Minute
)

// Options says how to look.
type Options struct {
	// Rescue says that the server runs a rescue system which the caller
	// started itself: arrays are started and volumes activated read-only,
	// file systems are mounted read-only without their journal, and all
	// of it is taken back. The script refuses where / is not in memory
	// (ErrNotInMemory), and while ump installs a system there
	// (ErrInstallerRunning); for an installer that starts during the look
	// the caller has to look out itself.
	Rescue bool
	// Folders asks for the sizes of the folders up to two levels deep on
	// the root as well, not only of those where data usually is. Of a
	// btrfs or ZFS root these are the folders of its own subvolume or data
	// set: another one that lies below the root is not in the list.
	Folders bool
	// DisksOnly asks only which disks there are (Survey.Disks: the kernel's
	// names, the sizes, the identities), in the system that runs or in a
	// rescue system: Rescue and Folders say nothing then. It takes a second,
	// and nothing is read of a disk, so that one that does not answer holds
	// nothing up. What is on the disks is not known then: the survey has
	// From FromDisks and Root false, its word is not-looked, and no decision
	// comes from it.
	DisksOnly bool
	// Limit is the time the script may take in all; 0 is LimitRunning,
	// or LimitRescue in the rescue system.
	Limit time.Duration
}

// Time is the time that the script has in all with these options. A caller
// waits a little longer for its end.
func (o Options) Time() time.Duration {
	switch {
	case o.Limit > 0:
		return max(o.Limit, time.Second)
	case o.Rescue && !o.DisksOnly:
		return LimitRescue
	}
	return LimitRunning
}

var markerForm = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewMarker returns a new random marker: the word that starts the lines
// between the sections of the output, which nothing on the server's disks
// can know. Each look has its own.
func NewMarker() string {
	var b [16]byte
	rand.Read(b[:]) // it never fails: crypto/rand ends the program instead
	return hex.EncodeToString(b[:])
}

// Script returns the script for one look. The marker is one of NewMarker;
// with another the script is empty.
func Script(marker string, o Options) string {
	if !markerForm.MatchString(marker) {
		return ""
	}
	mode, folders := FromRunning, 0
	if o.Rescue {
		mode = FromRescue
	}
	if o.Folders {
		folders = 1
	}
	if o.DisksOnly {
		mode, folders = FromDisks, 0
	}
	return fmt.Sprintf("m=%s; mode=%s; folders=%d; limit=%d\n", marker, mode, folders, int(o.Time()/time.Second)) + install.Survey
}
