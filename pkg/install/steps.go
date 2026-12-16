// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	iprov "github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/provider"
)

// rescueProbe asks the provider's rescue system who logged in, what it
// is and its kernel, a line each.
const rescueProbe = `id -u; { sed -n 's/^PRETTY_NAME=//p' /etc/os-release 2>/dev/null | tr -d '"'; echo; } | head -n 1; uname -s`

// directProbe asks the running system on the direct way who logged in,
// whether sudo asks no password and its kernel, a line each.
const directProbe = `id -u; sudo -n true 2>/dev/null && echo sudo || echo -; uname -s`

// installerRunning ends with 0 when an installer runs on the server.
// The brackets keep the pattern from matching the command itself.
const installerRunning = `pgrep -f '[/]tmp/ump-install[.]sh' >/dev/null`

// probeTimeout bounds one try of a wait, a login and the short command
// after it (the probe of a rescue system, the version file, the new
// system's query), and the short commands of a step (whether an
// installer runs, the reboot): a server that lets the installation in
// and never ends the command fails the try, and the wait goes on to its
// end.
var probeTimeout = 30 * time.Second

// tryTimeout is how long one try of a wait that ends at deadline may
// take: probeTimeout, or the time left when that is less, a second at
// least.
func tryTimeout(deadline time.Time) time.Duration {
	return min(probeTimeout, max(time.Until(deadline), time.Second))
}

// The bounds of what the installation keeps of what a server says of
// itself, in the checkpoint and the messages.
const (
	// maxVersion is the longest version of UMP's rescue system taken.
	maxVersion = 64
	// maxField is the longest name of a system or of its root device
	// kept.
	maxField = 256
	// maxFacts is how many facts of /etc/ump/install are kept.
	maxFacts = 64
)

// The systems a step may meet, by the field of HostKeys that holds their
// key.
const (
	sysRunning = "the system the server ran before"
	sysRescue  = "the provider's rescue system"
	sysImage   = "UMP's rescue system"
)

// EnterProviderRescue brings the server into the provider's rescue
// system: it arms the rescue system with the installation's keys (Keys
// and the Signers' public halves), resets the server through the
// provider, waits until the system that ran before is gone and the
// rescue system lets the installation in as root, and pins the rescue
// system's host key. The host key is checked against the fingerprints
// the provider reported (provider.HostKeyCallback), else with
// RescueHostKey; a provider that reports none is refused before the arm
// when there is no RescueHostKey (ErrNoHostKey). The checkpoint is
// recorded before the arm and before the reset; a step that resumes
// after the record before the reset does not reset again, and one that
// resumes after the record before the arm and finds the rescue system
// armed does not arm it again (the arm may have rebooted the server):
// it fails, and Checkpoint.Restart arms afresh. Next: LoadImage.
func EnterProviderRescue(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepEnterProviderRescue
	if err := in.begin(cp, step); err != nil {
		return err
	}
	if cp.Way != WayProvider {
		return fmt.Errorf("%w: the way is %q, not %s", ErrCheckpoint, cp.Way, WayProvider)
	}
	rs, pw, err := in.providerWay()
	if err != nil {
		return err
	}
	sent := false
	for cp.Phase != PhaseWait {
		switch cp.Phase {
		case "", PhaseArm:
			if sent, err = in.arm(ctx, cp, rs); err != nil {
				return err
			}
		case PhaseReset:
			if sent, err = in.reset(ctx, cp, pw); err != nil {
				return err
			}
		}
	}
	return in.awaitRescue(ctx, cp, sent)
}

// providerWay is the provider as the way through its rescue system
// needs it: a rescue system that takes the keys, a reset, and a way to
// check the rescue system's host key (the fingerprints the provider
// reports, else RescueHostKey). It asks the provider nothing.
func (in *Installation) providerWay() (provider.Rescue, provider.Power, error) {
	prov, m := in.Provider, in.Machine
	if _, ok := prov.(iprov.RescueWaiter); ok {
		return nil, nil, fmt.Errorf("%w: %s boots UMP's rescue system over the network (provider type %s); ump server reinstall does that", ErrNotCovered, m.Ref(), m.Provider)
	}
	rs, hasRescue := prov.(provider.Rescue)
	_, stock := prov.(iprov.StockInstaller)
	keyless := false
	if kr, ok := prov.(provider.KeylessRescue); ok && kr.RescueTakesNoKey(m) {
		keyless = true
	}
	switch {
	case (!hasRescue || keyless) && stock:
		return nil, nil, fmt.Errorf("%w: the way into %s is the provider's stock installation, which erases it first (its rescue system takes no SSH key, or there is none); ump server reinstall does that, and FromRunningSystem goes from a running system that lets the installation in", ErrNotCovered, m.Ref())
	case !hasRescue:
		return nil, nil, fmt.Errorf("provider type %s has no rescue system; FromRunningSystem goes from a running system that lets the installation in", m.Provider)
	case keyless:
		return nil, nil, fmt.Errorf("the provider's rescue system of %s takes no SSH key (the password goes by mail); FromRunningSystem goes from a running system that lets the installation in", m.Ref())
	}
	if ir, ok := prov.(iprov.IdentityRescue); ok && ir.RescueNeedsIdentity(m) {
		return nil, nil, fmt.Errorf("%w: the provider's rescue system of %s is set up through a console with a private key file (Linode's Lish), which the library does not take; ump server reinstall does that, and FromRunningSystem goes from a running system that lets the installation in", ErrNotCovered, m.Ref())
	}
	pw, ok := prov.(provider.Power)
	if !ok {
		return nil, nil, fmt.Errorf("provider type %s cannot reset %s into its rescue system", m.Provider, m.Ref())
	}
	if in.RescueHostKey == nil && !in.reportsRescueHostKeys() {
		return nil, nil, fmt.Errorf("%w: provider type %s reports no host keys for the rescue system of %s, and the installation has no RescueHostKey to check one with; nothing was armed", ErrNoHostKey, m.Provider, m.Name)
	}
	return rs, pw, nil
}

// arm arms the provider's rescue system (PhaseArm): first the host key
// of the system that runs, which the reset ends; a rescue system armed
// before (by hand, or by an earlier run that was started over) is
// disarmed, since its host keys are not known here. A step that resumes
// after the record before the arm and finds the rescue system armed
// fails instead: that arm may have gone out, and at a provider that
// reboots into its rescue system as it arms it, a reboot with it. Then
// PhaseReset, or PhaseWait where the provider reboots the server
// itself, which rebooted says.
func (in *Installation) arm(ctx context.Context, cp *Checkpoint, rs provider.Rescue) (rebooted bool, err error) {
	const step = StepEnterProviderRescue
	m := in.Machine
	resumed := cp.Phase == PhaseArm && cp.Started
	if cp.Phase == "" || cp.Rescue == nil {
		key := in.scanHostKey(ctx, in.address(), in.runningPort(), hostKeyPreference)
		if key != nil {
			cp.HostKeys.Running = hostKeyLine(key)
		}
		cp.Rescue = &Rescue{WasUp: key != nil || in.answers(ctx, in.address(), in.runningPort()), RegisteredKeys: rescueKeys(cp.Rescue)}
	}
	on, err := rs.RescueEnabled(ctx, m)
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case resumed && err != nil:
		return false, fmt.Errorf("account %s: whether the arm of an earlier run went out cannot be told: %w", m.Account, err)
	case resumed && on:
		return false, fmt.Errorf("%w: the arm of an earlier run may have gone out: the rescue system of %s is armed, and a provider that reboots into its rescue system as it arms it (OVHcloud's instances) may have rebooted %s with it; it is not armed again: look at the server, then start the step over (Checkpoint.Restart), which disarms the rescue system and arms it afresh", ErrLookAtServer, m.Name, m.Name)
	case err == nil && on:
		in.say(step, "The rescue system of %s was armed before; it is disarmed, to arm it with the installation's keys.", m.Name)
		if err := rs.DisableRescue(ctx, m); err != nil {
			return false, fmt.Errorf("account %s: %w", m.Account, err)
		}
	}
	cp.Phase = PhaseArm
	if err := in.started(ctx, cp); err != nil {
		return false, err
	}
	in.say(step, "Arming the provider's rescue system of %s.", m.Name)
	info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: in.keys()})
	if info != nil {
		for _, fp := range info.RegisteredKeys {
			if !slices.Contains(cp.Rescue.RegisteredKeys, fp) {
				cp.Rescue.RegisteredKeys = append(cp.Rescue.RegisteredKeys, fp)
			}
		}
	}
	if err != nil {
		// the keys it registered, for the caller to remove
		return false, errors.Join(fmt.Errorf("account %s: %w", m.Account, err), in.record(ctx, cp))
	}
	cp.Rescue.HostKeyFingerprints = info.HostKeyFingerprints
	cp.Address = nonEmpty(info.Address, in.address())
	cp.User = nonEmpty(info.User, "root")
	if check, _ := in.providerHostKeys(cp.Rescue); check == nil {
		// the provider reports the rescue system's host keys, and this
		// arm reported none: nothing could check the key (RescueHostKey
		// is not taken in their place), so the rescue system is disarmed
		// again
		derr := rs.DisableRescue(ctx, m)
		if derr != nil {
			derr = fmt.Errorf("account %s: disarming the rescue system again: %w", m.Account, derr)
		}
		what := "the rescue system was disarmed, nothing was reset"
		if info.Reboots || info.Ready {
			what = fmt.Sprintf("the provider rebooted %s into its rescue system as it armed it, and the rescue system was disarmed again, which at some providers reboots it once more", m.Name)
		}
		cp.Restart()
		return false, errors.Join(fmt.Errorf("%w: %s; %s", ErrNoHostKey, in.noReportedKeys(), what), derr, in.record(ctx, cp))
	}
	if info.Reboots || info.Ready {
		in.say(step, "The provider reboots %s into its rescue system itself.", m.Name)
		if info.Ready {
			// it rebooted and answers already: there is no going down to see
			cp.Rescue.WasUp = false
		}
		cp.Phase, cp.Started = PhaseWait, true
		return info.Reboots && !info.Ready, in.record(ctx, cp)
	}
	cp.Phase, cp.Started = PhaseReset, false
	return false, in.record(ctx, cp)
}

// noReportedKeys says why the host key of the provider's rescue system
// cannot be checked, where providerHostKeys gave no check.
func (in *Installation) noReportedKeys() string {
	m := in.Machine
	if in.reportsRescueHostKeys() {
		return fmt.Sprintf("provider type %s reports the host keys of its rescue systems, and reported none for the rescue system of %s, so its key cannot be checked (RescueHostKey is not taken in their place)", m.Provider, m.Name)
	}
	return fmt.Sprintf("provider type %s reported no host keys for the rescue system of %s, and the installation has no RescueHostKey to check one with", m.Provider, m.Name)
}

// rescueKeys are the keys an earlier arm registered, which a step
// started over keeps for the caller.
func rescueKeys(r *Rescue) []string {
	if r == nil {
		return nil
	}
	return r.RegisteredKeys
}

// reset resets the server into the armed rescue system (PhaseReset)
// and says whether it sent the reset: not when the provider rebooted
// it itself, nor when an earlier run may have sent it (Started). Then
// PhaseWait.
func (in *Installation) reset(ctx context.Context, cp *Checkpoint, pw provider.Power) (bool, error) {
	const step = StepEnterProviderRescue
	m := in.Machine
	sent := false
	if cp.Started {
		in.say(step, "An earlier run may have reset %s already; the reset is not sent again.", m.Name)
	} else {
		if err := in.started(ctx, cp); err != nil {
			return false, err
		}
		in.say(step, "Resetting %s into the provider's rescue system.", m.Name)
		if err := pw.Reboot(ctx, m, provider.RebootHard); err != nil {
			if !errors.Is(err, provider.ErrActionAccepted) {
				err = fmt.Errorf("account %s: the rescue system is armed, but the reset failed: %w", m.Account, err)
				if refused(err) {
					// the provider refused it: nothing was reset
					cp.Started = false
					err = errors.Join(err, in.record(ctx, cp))
				}
				return false, err
			}
			in.say(step, "The provider accepted the reset of %s, but following it failed (%v); waiting for the rescue system all the same.", m.Name, err)
		}
		sent = true
	}
	cp.Phase, cp.Started = PhaseWait, true
	return sent, in.record(ctx, cp)
}

// refused says whether a provider's error is its refusal, which leaves
// the server as it was: an answer of the API that is an error, not a
// request that got none.
func refused(err error) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) && apiErr.Status != 0 && !errors.Is(err, provider.ErrActionAccepted)
}

// awaitRescue waits for the provider's rescue system (PhaseWait): until
// the system that ran before is down where the reset was sent now, then
// until the rescue system lets the installation in, with its host key
// checked. Then LoadImage.
func (in *Installation) awaitRescue(ctx context.Context, cp *Checkpoint, sent bool) error {
	const step = StepEnterProviderRescue
	m := in.Machine
	w := in.Waits.withDefaults()
	check, algorithms := in.providerHostKeys(cp.Rescue)
	if check == nil {
		return fmt.Errorf("%w: %s", ErrNoHostKey, in.noReportedKeys())
	}
	check = refusing(map[string]string{sysRunning: cp.HostKeys.Running}, nil, check)
	if sent && cp.Rescue != nil && cp.Rescue.WasUp {
		if err := in.waitDown(ctx, step, cp.Address, in.runningPort(), w); err != nil {
			return err
		}
	}
	in.say(step, "Waiting for the provider's rescue system of %s on %s (up to %s).", m.Name, cp.Address, fmtWait(w.Rescue))
	start := time.Now()
	deadline := start.Add(w.Rescue)
	for {
		out, status, key, err := in.probe(ctx, deadline, cp.Address, cp.User, check, algorithms, rescueProbe)
		if key != nil {
			// it let the installation in
			lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
			for len(lines) < 3 {
				lines = append(lines, "")
			}
			switch {
			case err != nil:
				// the probe failed: tried again
			case status != 0:
				err = fmt.Errorf("the rescue system's probe ended with exit status %d", status)
			case strings.TrimSpace(lines[2]) == "FreeBSD":
				return fmt.Errorf("%w: after the reset FreeBSD answers at %s, not the provider's rescue system: %s started from its disks again; look at it at its provider, then start the step over (Checkpoint.Restart)", ErrLookAtServer, cp.Address, m.Name)
			case strings.TrimSpace(lines[0]) != "0":
				return fmt.Errorf("the provider's rescue system of %s lets the installation in as %s, who is not root", m.Name, cp.User)
			default:
				cp.HostKeys.Rescue = hostKeyLine(key)
				in.say(step, "The provider's rescue system of %s answers after %s (%s); its host key %s is pinned.", m.Name, time.Since(start).Round(time.Second), nonEmpty(clip(strings.TrimSpace(lines[1]), maxField), "unknown system"), ssh.FingerprintSHA256(key))
				return in.next(ctx, cp, StepLoadImage)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			if cp.HostKeys.Running != "" && errors.As(err, new(*errGoneSystem)) {
				return fmt.Errorf("%w: %w: %s still runs the system it ran before after %s: the reset may not have gone out; look at the server, then start the step over (Checkpoint.Restart) to arm and reset again: %w", ErrWaited, ErrLookAtServer, m.Name, fmtWait(w.Rescue), err)
			}
			return fmt.Errorf("%w: the provider's rescue system of %s did not let the installation in as %s within %s: %w", ErrWaited, m.Name, cp.User, fmtWait(w.Rescue), err)
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
}

// probe logs in to addr as user with the host key check and runs
// command there, the whole bounded as one try of a wait that ends at
// deadline (tryTimeout): what the command wrote, its status and the
// host key the server showed, which is nil when the login failed; err is
// the login's or the command's.
func (in *Installation) probe(ctx context.Context, deadline time.Time, addr, user string, check ssh.HostKeyCallback, algorithms []string, command string) (string, int, ssh.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, tryTimeout(deadline))
	defer cancel()
	c, err := in.dial(ctx, addr, sshPort, user, check, algorithms)
	if err != nil {
		return "", -1, nil, err
	}
	defer c.Close()
	out, status, err := c.Output(ctx, command)
	return out, status, c.HostKey(), err
}

// reach logs in to the system pinned at line, at addr and port, when a
// step resumes after its record, and says whether that system is gone:
// it shows another host key, or nothing answers there for w.Down. A
// failure that may pass (a login that timed out, a network that failed)
// is tried again for that long, so that the step takes its side effect
// for done only on a definite answer. A system that shows its key and
// refuses the login is not gone.
func (in *Installation) reach(ctx context.Context, addr string, port int, user, line string, w Waits) (c *Client, gone bool, err error) {
	deadline := time.Now().Add(w.Down)
	for {
		c, err := in.dialPinned(ctx, addr, port, user, line)
		switch {
		case err == nil:
			return c, false, nil
		case ctx.Err() != nil:
			return nil, false, ctx.Err()
		case errors.Is(err, errOtherHostKey):
			return nil, true, err
		case errors.Is(err, ErrAuth):
			return nil, false, err
		case time.Now().After(deadline):
			return nil, true, err
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return nil, false, err
		}
	}
}

// waitDown waits until the SSH port of addr takes no connection, w.Down
// at most: a system that answered before a reset may answer for a
// moment after. A system that answers longer is told apart by its host
// key.
func (in *Installation) waitDown(ctx context.Context, step Step, addr string, port int, w Waits) error {
	in.say(step, "Waiting for SSH on %s to go down (up to %s).", addr, fmtWait(w.Down))
	deadline := time.Now().Add(w.Down)
	for in.answers(ctx, addr, port) {
		if time.Now().After(deadline) {
			in.say(step, "SSH on %s still answers after %s; its host key tells the systems apart.", addr, fmtWait(w.Down))
			return nil
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// LoadImage loads UMP's rescue image on the system the server runs now
// (the provider's rescue system, or the running system on the direct
// way), as the checkpoint's user with its host key pinned: the entry
// script, fetched from the image's base URL, downloads the image, checks
// it and the machine's memory, carries the network configuration, the
// hostname and the installation's keys over and jumps into it with kexec
// (through sudo for a user that is not root). On the direct way the
// running system is asked first whether the user is root, or has a sudo
// that asks no password, and whether it runs FreeBSD, from which no
// kexec leads: it is refused before anything is changed when it cannot
// jump. The checkpoint is recorded before the script runs; a step that
// resumes after that record takes the jump for done once the system is
// gone (it shows another host key, or nothing answers for Waits.Down),
// and runs the script again while it still lets the installation in. A
// machine with too little memory for the image is refused by the script
// before the jump (ErrNoMemory). Next: WaitImage.
func LoadImage(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepLoadImage
	if err := in.begin(cp, step); err != nil {
		return err
	}
	current := cp.HostKeys.Rescue
	if cp.Way == WayDirect {
		current = cp.HostKeys.Running
	}
	if current == "" {
		return fmt.Errorf("%w: it has no host key of the system on %s to load the image from", ErrCheckpoint, cp.Address)
	}
	port := in.loadPort(cp)
	var c *Client
	var err error
	if cp.Started {
		var gone bool
		c, gone, err = in.reach(ctx, cp.Address, port, cp.User, current, in.Waits.withDefaults())
		if gone {
			in.say(step, "The system on %s is gone: the jump of an earlier run went out; waiting for UMP's rescue system.", cp.Address)
			return in.next(ctx, cp, StepWaitImage)
		}
	} else {
		c, err = in.dialPinned(ctx, cp.Address, port, cp.User, current)
	}
	if err != nil {
		return fmt.Errorf("the system on %s does not let the installation in as %s: %w", cp.Address, cp.User, err)
	}
	defer c.Close()
	if cp.Way == WayDirect {
		if err := in.canJump(ctx, c, cp); err != nil {
			return err
		}
	}
	script, image := in.imageURLs()
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	in.say(step, "Loading UMP's rescue image from %s on %s.", image, in.Machine.Name)
	lw := in.lines(step)
	command := iinst.EntryScriptCommand(script, image, iinst.RescueHostname(in.Machine.Name), in.keys(), cp.User != "root")
	status, err := c.Run(ctx, command, nil, lw, lw)
	lw.flush()
	if err != nil {
		if !errors.Is(err, ErrConnectionLost) {
			return err
		}
		status = 255
	}
	var failed error
	switch lw.entry(status) {
	case iinst.EntryJumped:
		in.say(step, "%s jumps into UMP's rescue system.", in.Machine.Name)
		return in.next(ctx, cp, StepWaitImage)
	case iinst.EntryLost:
		return fmt.Errorf("%w: the connection to %s ended before the rescue image was loaded", ErrConnectionLost, cp.Address)
	case iinst.EntryNoScript:
		failed = fmt.Errorf("%w: %s could not fetch the entry script from %s (exit status %d)%s; the server must reach the image's base URL", ErrFetch, cp.Address, script, status, lw.last())
	case iinst.EntryNoMemory:
		failed = fmt.Errorf("%w: the rescue image does not fit the memory of %s%s; nothing was changed there", ErrNoMemory, cp.Address, lw.reason("stopped before the jump"))
	case iinst.EntryFailed:
		failed = fmt.Errorf("%w: loading the rescue image on %s failed (exit status %d)%s", ErrFailed, cp.Address, status, lw.last())
	default:
		failed = fmt.Errorf("%w: the entry script on %s ended without booting the rescue image", ErrFailed, cp.Address)
	}
	// nothing jumped: the step may run again
	cp.Started = false
	return errors.Join(failed, in.record(ctx, cp))
}

// canJump asks the running system on the direct way whether the jump
// can start there: the user is root, or has a sudo that asks no password
// (the entry script runs through it), and the system is no FreeBSD, from
// which no kexec leads into UMP's rescue system. Nothing is changed.
func (in *Installation) canJump(ctx context.Context, c *Client, cp *Checkpoint) error {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	out, status, err := c.Output(pctx, directProbe)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the running system on %s did not say whether the jump can start there: %w", cp.Address, err)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	uid, sudo, kernel := strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]) == "sudo", strings.TrimSpace(lines[2])
	switch {
	case status != 0 || uid == "":
		return fmt.Errorf("the running system on %s did not say whether the jump can start there (exit status %d); nothing was changed", cp.Address, status)
	case kernel == "FreeBSD":
		return fmt.Errorf("the running system on %s is FreeBSD, and no kexec leads from it into UMP's rescue system; nothing was changed (Start goes through the provider's rescue system)", cp.Address)
	case cp.User == "root" && uid != "0":
		return fmt.Errorf("the running system on %s lets the installation in as root, whose uid is %s, not 0; nothing was changed", cp.Address, clip(uid, maxField))
	case cp.User != "root" && !sudo:
		return fmt.Errorf("the running system on %s lets the installation in as %s, who is not root and has no sudo that asks no password; nothing was changed", cp.Address, cp.User)
	}
	return nil
}

// WaitImage waits until UMP's rescue system answers as root and says its
// version (/etc/ump-rescue-version), and pins its host key: a server
// that shows the key of the system it ran before, or of the provider's
// rescue system, is not there yet. Without ImageHostKey the first other
// key that answers with the version is taken. With RescueVersion, a
// rescue system of another version is refused. When the wait runs out
// and the server still shows the key of the system LoadImage loaded
// from (asked for a key of that key's type, since a system with keys of
// several types shows the one asked for first), the jump did not take:
// the checkpoint goes back to StepLoadImage, so that a resume loads the
// image again. Next: RunInstaller.
func WaitImage(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepWaitImage
	if err := in.begin(cp, step); err != nil {
		return err
	}
	w := in.Waits.withDefaults()
	check, algorithms := in.ImageHostKey, []string(nil)
	if cp.HostKeys.Image != "" {
		check, algorithms = pinned(cp.HostKeys.Image), algorithmsFor(cp.HostKeys.Image)
	}
	check = refusing(map[string]string{sysRunning: cp.HostKeys.Running, sysRescue: cp.HostKeys.Rescue}, cp.Rescue, check)
	// the system LoadImage loaded from
	from, fromLine := sysRescue, cp.HostKeys.Rescue
	if cp.Way == WayDirect {
		from, fromLine = sysRunning, cp.HostKeys.Running
	}
	in.say(step, "Waiting for UMP's rescue system on %s (up to %s).", cp.Address, fmtWait(w.Image))
	start := time.Now()
	deadline := start.Add(w.Image)
	for {
		out, status, key, err := in.probe(ctx, deadline, cp.Address, "root", check, algorithms, iinst.VersionCommand)
		if key != nil {
			version := strings.TrimSpace(out)
			switch {
			case err != nil:
				// the command failed: tried again
			case status != 0 || !versionName(version) || len(version) > maxVersion:
				err = fmt.Errorf("%s answers, but runs no UMP rescue system", cp.Address)
			case in.RescueVersion != "" && version != in.RescueVersion:
				return fmt.Errorf("UMP's rescue system on %s is version %s, not %s", cp.Address, version, in.RescueVersion)
			default:
				cp.ImageVersion, cp.HostKeys.Image, cp.User = version, hostKeyLine(key), "root"
				in.say(step, "UMP's rescue system on %s is up after %s (ump-rescue %s); its host key %s is pinned.", cp.Address, time.Since(start).Round(time.Second), version, ssh.FingerprintSHA256(key))
				return in.next(ctx, cp, StepRunInstaller)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			var gs *errGoneSystem
			if errors.As(err, &gs) && gs.system == from || in.stillShows(ctx, cp.Address, in.loadPort(cp), fromLine) {
				// the jump did not take: a resume loads the image again
				cp.Step, cp.Started = StepLoadImage, false
				return errors.Join(fmt.Errorf("%w: UMP's rescue system on %s did not answer within %s, and %s still answers there: the jump did not take; the checkpoint is back at %s, which loads the image again: %w", ErrWaited, cp.Address, fmtWait(w.Image), from, StepLoadImage, err), in.record(ctx, cp))
			}
			return fmt.Errorf("%w: UMP's rescue system on %s did not answer within %s; the machine may need a reset and a look at its console: %w", ErrWaited, cp.Address, fmtWait(w.Image), err)
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
}

// stillShows says whether the server at addr and port shows the host
// key at line when asked for a key of its type. A system with keys of
// several types shows the one asked for first, which may not be the key
// a caller recorded (an ECDSA key read with x/crypto/ssh's default
// order): asked for the recorded key's type, it shows that one.
func (in *Installation) stillShows(ctx context.Context, addr string, port int, line string) bool {
	want, err := parseHostKey(line)
	if err != nil {
		return false
	}
	key := in.scanHostKey(ctx, addr, port, algorithmsFor(line))
	return key != nil && bytes.Equal(key.Marshal(), want.Marshal())
}

// RunInstaller runs the installer in UMP's rescue system, as root with
// its host key pinned: the installation's keys go into root's
// authorized_keys there, the specification (with the storage and the
// private networks) is written from stdin, and the installer is fetched
// from the storage and run with it. It erases every disk the
// specification names (every disk, when it names none). Its "==> "
// lines go to Progress. The installer's exit status says what came of
// it: 0 done, 2 refused with nothing changed (ErrRefused), 1 a failed
// step (ErrFailed), and a connection that ended ErrConnectionLost; a
// rescue system that could not fetch it fails with ErrFetch. The
// checkpoint is recorded before the installer runs; a step that resumes
// refuses while an installer still runs there (ErrStillRunning) and
// otherwise runs it again, which starts over. Next: BootFromDisks.
func RunInstaller(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepRunInstaller
	if err := in.begin(cp, step); err != nil {
		return err
	}
	if cp.HostKeys.Image == "" {
		return fmt.Errorf("%w: it has no host key of UMP's rescue system", ErrCheckpoint)
	}
	spec, err := in.spec()
	if err != nil {
		return err
	}
	data, err := spec.JSON()
	if err != nil {
		return err
	}
	c, err := in.dialPinned(ctx, cp.Address, sshPort, "root", cp.HostKeys.Image)
	if err != nil {
		return fmt.Errorf("UMP's rescue system on %s does not let the installation in: %w", cp.Address, err)
	}
	defer c.Close()
	if cp.Started {
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		status, err := c.Run(pctx, installerRunning, nil, nil, nil)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("whether an installer of an earlier run still runs in UMP's rescue system on %s cannot be told: %w", cp.Address, err)
		}
		if status == 0 {
			return fmt.Errorf("%w in UMP's rescue system on %s, an earlier run's: resume once it ended", ErrStillRunning, cp.Address)
		}
		in.say(step, "The installer of an earlier run on %s is over; it runs again, from the start.", cp.Address)
	}
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	in.say(step, "Installing %s on %s as %s.", spec.OS, in.Machine.Name, spec.Hostname)
	lw := in.lines(step)
	status, err := c.Run(ctx, iinst.InstallerCommand(spec.Storage, in.keys(), "", nil), bytes.NewReader(data), lw, lw)
	lw.flush()
	if err != nil {
		if !errors.Is(err, ErrConnectionLost) {
			return err
		}
		status = 255
	}
	var failed error
	switch lw.installerResult(status) {
	case iinst.InstallerDone:
		in.say(step, "%s is installed on %s.", spec.OS, in.Machine.Name)
		return in.next(ctx, cp, StepBootFromDisks)
	case iinst.InstallerLost:
		return fmt.Errorf("%w: the connection to %s ended during the installation; the server is in UMP's rescue system, and its disks may be written", ErrConnectionLost, cp.Address)
	case iinst.InstallerFailed:
		return fmt.Errorf("%w: the installation on %s failed (exit status %d)%s; the server stays in UMP's rescue system", ErrFailed, in.Machine.Name, status, lw.last())
	case iinst.InstallerMissing:
		failed = fmt.Errorf("%w: %s could not fetch the installer from %s/install/install.sh (exit status %d); the server must reach the storage", ErrFetch, cp.Address, spec.Storage, status)
	default:
		failed = fmt.Errorf("%w: the installer refused the specification or the machine (exit status 2)%s; nothing was changed, the server stays in UMP's rescue system", ErrRefused, lw.last())
	}
	// nothing was written: the step may run again
	cp.Started = false
	return errors.Join(failed, in.record(ctx, cp))
}

// BootFromDisks tells the provider to start the server from its disks
// at its next boot: its rescue system is disarmed where it is still
// armed (provider.Rescue), and a provider that boots its own kernel by
// default is switched to the disks (provider.DiskBooter), which takes a
// reboot through the provider (Checkpoint.DiskBoot). It may run again.
// Next: Reboot.
func BootFromDisks(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepBootFromDisks
	if err := in.begin(cp, step); err != nil {
		return err
	}
	m := in.Machine
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	_, rescue := in.Provider.(provider.Rescue)
	_, diskBooter := in.Provider.(provider.DiskBooter)
	if rescue || diskBooter {
		in.say(step, "Telling the provider to start %s from its disks.", m.Name)
	}
	diskBoot, err := iinst.BootFromDisks(ctx, m, in.Provider, in.Spec.OS+" is installed")
	cp.DiskBoot = diskBoot
	if err != nil {
		return err
	}
	return in.next(ctx, cp, StepReboot)
}

// Reboot reboots the server from UMP's rescue system into the new
// system: over SSH, or through the provider's reset where the provider
// was switched to boot from the disks or the reboot over SSH failed (or
// did not end within half a minute). The checkpoint is recorded before;
// a step that resumes after that record takes the reboot for done once
// UMP's rescue system is gone (the server shows another host key, or
// nothing answers for Waits.Down), and reboots again while it still
// answers with its pinned key, which says that the reboot did not take.
// Next: Verify.
func Reboot(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepReboot
	if err := in.begin(cp, step); err != nil {
		return err
	}
	m := in.Machine
	if cp.Started {
		// an earlier run's reboot may have gone out: it did not take while
		// UMP's rescue system still answers with its key
		gone := cp.HostKeys.Image == ""
		if !gone {
			c, g, err := in.reach(ctx, cp.Address, sshPort, "root", cp.HostKeys.Image, in.Waits.withDefaults())
			if err != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			if c != nil {
				c.Close()
			}
			gone = g
		}
		if gone {
			in.say(step, "UMP's rescue system on %s is gone: the reboot of an earlier run went out.", cp.Address)
			return in.next(ctx, cp, StepVerify)
		}
		in.say(step, "UMP's rescue system on %s still answers: the reboot of an earlier run did not take.", cp.Address)
	}
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	in.say(step, "Rebooting %s into %s.", m.Name, in.Spec.OS)
	lead := m.Name + " is installed"
	byProvider := cp.DiskBoot
	if !byProvider {
		rebooted := false
		if cp.HostKeys.Image != "" {
			if c, err := in.dialPinned(ctx, cp.Address, sshPort, "root", cp.HostKeys.Image); err == nil {
				// a reboot that does not end within the bound is not taken
				// for one: the provider resets the server
				rctx, cancel := context.WithTimeout(ctx, probeTimeout)
				status, rerr := c.Run(rctx, iinst.RebootCommand, nil, nil, nil)
				cancel()
				c.Close()
				rebooted = rerr == nil && (status == 0 || status == 255) || errors.Is(rerr, ErrConnectionLost)
			}
		}
		if !rebooted {
			if err := ctx.Err(); err != nil {
				return err
			}
			in.say(step, "The reboot over SSH failed; the provider resets %s.", m.Name)
			byProvider = true
		}
	}
	if byProvider {
		pw, ok := in.Provider.(provider.Power)
		if !ok {
			cp.Started = false
			return errors.Join(fmt.Errorf("%s, but could not be rebooted over SSH, and provider type %s cannot reboot it; reboot it yourself", lead, m.Provider), in.record(ctx, cp))
		}
		if err := pw.Reboot(ctx, m, provider.RebootHard); err != nil && !errors.Is(err, provider.ErrActionAccepted) {
			err = fmt.Errorf("account %s: %s, but the reboot failed: %w", m.Account, lead, err)
			if refused(err) {
				cp.Started = false
				err = errors.Join(err, in.record(ctx, cp))
			}
			return err
		}
	}
	return in.next(ctx, cp, StepVerify)
}

// Verify waits until the new system lets the specification's
// administrator in with the installation's keys and reads what it runs:
// its name, its root device and the installer's record /etc/ump/install
// (Checkpoint.System), and pins its host key. A server that shows the
// key of a system that should be gone (UMP's rescue system, the
// provider's, the one it ran before) is not there yet. Without
// SystemHostKey the first other key that lets the administrator in is
// taken. When the wait runs out and UMP's rescue system still answers,
// the reboot did not take: the checkpoint goes back to StepReboot, so
// that a resume reboots again. Next: done.
func Verify(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepVerify
	if err := in.begin(cp, step); err != nil {
		return err
	}
	m := in.Machine
	w := in.Waits.withDefaults()
	admin := in.Spec.Admin()
	check, algorithms := in.SystemHostKey, []string(nil)
	if cp.HostKeys.System != "" {
		check, algorithms = pinned(cp.HostKeys.System), algorithmsFor(cp.HostKeys.System)
	}
	check = refusing(map[string]string{sysRunning: cp.HostKeys.Running, sysRescue: cp.HostKeys.Rescue, sysImage: cp.HostKeys.Image}, cp.Rescue, check)
	in.say(step, "Waiting for %s on %s to let %s in (up to %s).", in.Spec.OS, cp.Address, admin, fmtWait(w.System))
	start := time.Now()
	deadline := start.Add(w.System)
	for {
		out, status, key, err := in.probe(ctx, deadline, cp.Address, admin, check, algorithms, iinst.SystemQuery)
		if key != nil {
			s, ok := iinst.ParseSystem(out)
			switch {
			case err != nil:
				// the query failed: tried again
			case status != 0 || !ok:
				err = fmt.Errorf("%s lets %s in, but names no system", cp.Address, admin)
			default:
				cp.System = &System{Name: clip(s.Name, maxField), Root: clip(s.Root, maxField), Admin: admin, Facts: systemFacts(s.Facts())}
				cp.HostKeys.System = hostKeyLine(key)
				in.say(step, "%s is up after %s: %s, hostname %s, root on %s; its host key is %s.", m.Name, time.Since(start).Round(time.Second), cp.System.Name, in.Spec.Hostname, nonEmpty(cp.System.Root, "?"), ssh.FingerprintSHA256(key))
				return in.next(ctx, cp, StepDone)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			var gs *errGoneSystem
			if errors.As(err, &gs) && gs.system == sysImage {
				// the reboot did not take: a resume reboots again
				cp.Step, cp.Started = StepReboot, false
				return errors.Join(fmt.Errorf("%w: %s did not let %s in with the installation's keys within %s, and UMP's rescue system still answers there: the reboot did not take; the checkpoint is back at %s, which reboots it again: %w", ErrWaited, cp.Address, admin, fmtWait(w.System), StepReboot, err), in.record(ctx, cp))
			}
			return fmt.Errorf("%w: %s did not let %s in with the installation's keys within %s; the new system may not have booted, look at the server's console: %w", ErrWaited, cp.Address, admin, fmtWait(w.System), err)
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
}

// systemFacts are the facts of /etc/ump/install as a checkpoint keeps
// them: maxFacts at most, in the order of their keys, each key and
// value cut to maxShown; nil when there are none.
func systemFacts(facts map[string]string) map[string]string {
	if len(facts) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(facts))
	if len(keys) > maxFacts {
		keys = keys[:maxFacts]
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[clip(k, maxShown)] = clip(facts[k], maxShown)
	}
	return out
}

// lines is the writer of a script's output: everything to Output, the
// "==> " lines to Progress.
func (in *Installation) lines(step Step) *lineWriter {
	return &lineWriter{out: in.Output, progress: func(l string) {
		if in.Progress != nil {
			in.Progress(step, l)
		}
	}}
}

// reason is the last line that was not progress and does not start
// with skip, as ": LINE"; empty when there is none.
func (w *lineWriter) reason(skip string) string {
	for i := len(w.tail) - 1; i >= 0; i-- {
		if !strings.HasPrefix(w.tail[i], skip) {
			return ": " + w.tail[i]
		}
	}
	return ""
}

// nonEmpty returns s, or def when s is empty.
func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
