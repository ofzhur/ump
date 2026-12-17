// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/profile"
)

// The way keep of a decision: the installer plans first, the plan is
// compared with the decision, and the installer is started with the plan's
// hash, so that it writes what was compared and nothing else.

// planWait is how long the installer may take to plan, which writes
// nothing: it looks for the old system, with the time for fetching the
// installer.
var planWait = 3 * time.Minute

// keeps says whether the decision is one of the way keep.
func (in *Installation) keeps() bool { return in.Disks != nil && in.Disks.Way == disks.WayKeep }

// keepsDirect refuses the direct way for a decision of the way keep.
func (in *Installation) keepsDirect() error {
	if !in.keeps() {
		return nil
	}
	return fmt.Errorf("%w: a decision of the way %s from the running system: the jump into UMP's rescue system ends it without a shutdown, and its disks are to keep their data; Start goes through the provider's rescue system, after a shutdown", ErrNotCovered, disks.WayKeep)
}

// checkKeep refuses a system that cannot be put into the partitions of
// another one.
func (in *Installation) checkKeep() error {
	if why := (disks.Needs{OS: in.Spec.OS, Family: profile.Family(in.Spec.OS)}).NoKeep(); why != "" {
		return fmt.Errorf("%w: %s", ErrNotCovered, why)
	}
	return nil
}

// keepOptions are what the installer is told in both of its runs. root is
// the old root as it is called in this boot.
func (in *Installation) keepOptions(root string) iinst.KeepOptions {
	k := iinst.KeepOptions{Root: root, KeepRoot: in.Disks.Keep.KeepRoot}
	for _, f := range in.Disks.Keep.Format {
		k.Format = append(k.Format, f.At)
	}
	return k
}

// installerArgs are the installer's arguments for what the disks are to
// become: --checked, or the plan that is confirmed.
func (in *Installation) installerArgs(d *CheckedDisks) []string {
	switch {
	case d == nil:
		return nil
	case d.Plan == "":
		return []string{"--checked"}
	}
	return append(in.keepOptions(d.Root).Args(), "--confirm", d.Plan)
}

// plan has the installer plan on UMP's rescue system that c is connected
// to: it finds the old system there, and writes nothing to a disk. Planned
// gets the plan. A refusal of the installer is ErrRefused.
func (in *Installation) plan(ctx context.Context, c *Client, step Step, root string) (disks.KeepPlan, error) {
	name := in.Machine.Name
	none := func(format string, args ...any) (disks.KeepPlan, error) {
		return disks.KeepPlan{}, fmt.Errorf("%w; planning wrote nothing to the disks of %s, which stays in UMP's rescue system", fmt.Errorf(format, args...), name)
	}
	spec, err := in.spec()
	if err != nil {
		return disks.KeepPlan{}, err
	}
	data, err := spec.JSON()
	if err != nil {
		return disks.KeepPlan{}, err
	}
	in.say(step, "Asking the installer what it would write to the disks of %s.", name)
	pctx, cancel := context.WithTimeout(ctx, planWait)
	defer cancel()
	lw := in.lines(step)
	args := append(in.keepOptions(root).Args(), "--plan", iinst.KeepPlanPath)
	status, err := c.Run(pctx, iinst.InstallerCommand(spec.Storage, in.keys(), iinst.KeepPlanFirst, args), bytes.NewReader(data), lw, lw)
	if ctx.Err() != nil {
		return disks.KeepPlan{}, ctx.Err()
	}
	if err == nil {
		// (a command that its time left may still write)
		lw.flush()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return none("%w: the installer made no plan within %s", ErrWaited, inWords(planWait))
	case errors.Is(err, ErrConnectionLost), err == nil && status == 255:
		return none("%w: the connection ended while the installer planned", ErrConnectionLost)
	case err != nil:
		return none("the installer could not be asked for its plan: %w", err)
	case lw.installerResult(status, false) == iinst.InstallerMissing:
		return none("%w: the installer could not be fetched from %s/install/install.sh (exit status %d); the server must reach the storage", ErrFetch, spec.Storage, status)
	case status != 0 && status != 2:
		return none("%w: the installer failed as it planned (exit status %d)%s", ErrRefused, status, lw.last())
	}
	text, err := readPlan(ctx, c)
	if err == nil && in.Planned != nil {
		in.Planned(bytes.Clone(text))
	}
	var p disks.KeepPlan
	if err == nil {
		p, err = disks.ParseKeepPlan(text)
	}
	switch {
	case ctx.Err() != nil:
		return disks.KeepPlan{}, ctx.Err()
	case err == nil && p.Refused != "":
		return none("%w: the installer does not keep the data: %s", ErrRefused, clip(p.Refused, maxShown))
	case status == 2:
		return none("%w: the installer made no plan (exit status 2)%s", ErrRefused, lw.last())
	case errors.Is(err, ErrConnectionLost):
		return none("%w: the connection ended while the installer's plan was read", ErrConnectionLost)
	case errors.Is(err, context.DeadlineExceeded):
		return none("%w: the installer's plan could not be read within %s", ErrWaited, inWords(probeTimeout))
	case err != nil:
		return none("%w: the installer's plan does not read: %w", ErrRefused, err)
	}
	return p, nil
}

// readPlan reads the plan that the installer left. A connection that ends
// meanwhile is ErrConnectionLost.
func readPlan(ctx context.Context, c *Client) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out := &limitedBuffer{max: disks.MaxKeepPlan, full: cancel}
	status, err := c.Run(ctx, iinst.KeepPlanCommand, nil, out, nil)
	switch {
	case out.over():
		return nil, fmt.Errorf("%w (%d bytes)", ErrOutputTooLong, disks.MaxKeepPlan)
	case err != nil:
		return nil, err
	case status == 255:
		return nil, ErrConnectionLost
	case status != 0:
		return nil, fmt.Errorf("reading it ended with exit status %d", status)
	}
	return []byte(out.String()), nil
}

// sameBoot says whether UMP's rescue system still runs the boot in which
// the installer planned: a plan names the devices as that boot has them.
func (r *runner) sameBoot(ctx context.Context) (bool, error) {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out, status, err := r.c.Output(pctx, iinst.BootIDCommand)
	if err == nil && status != 0 {
		err = fmt.Errorf("exit status %d", status)
	}
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, fmt.Errorf("which boot UMP's rescue system on %s is cannot be told: %w", r.cp.Address, err)
	}
	return strings.TrimSpace(out) == r.cp.Disks.BootID, nil
}

// formats are what a decision of the way keep formats, for a line.
func formats(d *disks.Decision) string {
	var out []string
	for _, it := range d.Gone {
		if it.At != "" {
			out = append(out, it.Name+" ("+it.At+")")
		}
	}
	text := "formats " + strings.Join(out, ", ")
	if len(out) == 0 {
		text = "formats nothing"
	}
	if d.Keep.KeepRoot {
		text = "moves the old system aside on " + d.Keep.Root.Name + ", " + text
	}
	return text
}
