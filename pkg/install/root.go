// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"errors"
	"fmt"

	iinst "github.com/ofzhur/ump/internal/install"
)

// RootPlace is where a system has its root file system, as it says itself
// (AskRoot).
type RootPlace int

const (
	// RootUnknown: the system cannot tell. The steps take such a one for the
	// provider's rescue system, unless it is FreeBSD, or said before in the
	// same wait that it runs from a disk.
	RootUnknown RootPlace = iota
	// RootInMemory: in memory, or over the network, as that of a rescue
	// system.
	RootInMemory
	// RootOnDisk: on a disk, as that of an installed system. The rescue mode
	// of OVHcloud's instances runs from a disk too: there the provider says
	// which one runs (provider.DiskRescue).
	RootOnDisk
)

// RootAnswer is what a system says of itself (AskRoot).
type RootAnswer struct {
	Place RootPlace
	// On says what / is on: "ext4 on /dev/sda1" with RootOnDisk, and with
	// RootUnknown what keeps the system from telling. Empty with
	// RootInMemory.
	On string
	// System is its name (PRETTY_NAME in /etc/os-release), empty when it did
	// not say, and Kernel its kernel: Linux, or FreeBSD, which is no rescue
	// system of a provider and tells nothing of its /.
	System, Kernel string
}

// AskRoot asks the system that c is connected to what its / is on, with the
// question by which the steps tell the provider's rescue system from the
// server's own one. It has half a minute, whatever the login before it took
// (Dial, Target.Timeout), and changes nothing there. Every user can ask it.
// Where the system brought no answer the error matches ErrNoAnswer, and its
// cause (ErrConnectionLost, say): it may be asked again. A context that ends
// first gives the context's error.
func AskRoot(ctx context.Context, c *Client) (RootAnswer, error) {
	a, err := askRoot(ctx, c)
	switch {
	case err == nil:
		return a, nil
	case ctx.Err() != nil:
		return RootAnswer{}, ctx.Err()
	}
	return RootAnswer{}, fmt.Errorf("%w: %w", ErrNoAnswer, err)
}

// askRoot is AskRoot, with the cause alone as its error.
func askRoot(ctx context.Context, c *Client) (RootAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	_, a, err := readRoot(c.Output(ctx, rescueProbe))
	return a, err
}

// readRoot reads what came of rescueProbe: also who logged in.
func readRoot(out string, status int, err error) (uid string, _ RootAnswer, _ error) {
	a := iinst.ParseRescueProbe(out)
	switch {
	case err != nil:
		return "", RootAnswer{}, err
	case status != 0:
		return "", RootAnswer{}, fmt.Errorf("the probe ended with exit status %d", status)
	case a.UID == "":
		return "", RootAnswer{}, errors.New("the probe brought no answer")
	}
	r := RootAnswer{On: told(a.On), System: told(a.Name), Kernel: told(a.Kernel)}
	switch a.Root {
	case iinst.RootMemory:
		r.Place = RootInMemory
	case iinst.RootDisk:
		r.Place = RootOnDisk
	}
	return a.UID, r, nil
}
