// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	iprov "github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/provider"
)

// An installation that keeps the data of the system that runs has its
// volumes mounted until the provider resets the server. A reset would cut
// that system off as a power failure does, so it is shut down before it,
// and a server whose system does not shut down is not reset. That nothing
// answers is not enough to say that it is down: the command may never have
// arrived, and the network between may fail. It took the command
// (Rescue.Halted), and nothing answers after that.

// running is the system that the server runs, once it let the entry in.
type running struct {
	c             *Client
	user          string
	port          int
	freebsd, sudo bool
	// key is the host key that it shows first.
	key string
	// version is that of UMP's rescue system, where that is what runs.
	version string
}

// errNotRoot is matched by the error of a user that cannot shut the system
// down.
var errNotRoot = errors.New("not root, and no sudo that asks no password")

// rescueReboots says whether the provider reboots the machine as it arms
// its rescue system (provider.RescueRebooter).
func (e *RescueEntry) rescueReboots() bool {
	rr, ok := e.Provider.(iprov.RescueRebooter)
	return ok && rr.RescueReboots(e.Machine)
}

// shutDown shuts the system that the server runs down (PhaseShutdown) and
// waits until it is down, Waits.Shutdown at most. The system is halted, not
// switched off, so that the provider's reset finds a server with its power
// on. A server that is off already, and one that runs UMP's rescue system,
// have none to shut down. Where the system lets nobody in, or does not go
// down, the step fails with ErrRefused: the rescue system is disarmed, and
// nothing is reset. The checkpoint is recorded before the shutdown; a step
// that resumes after that record waits on, and starts over where a system
// still answers. Next: PhaseReset, or PhaseArm where the arm reboots the
// server.
func (e *RescueEntry) shutDown(ctx context.Context, cp *Checkpoint, rs provider.Rescue, pw provider.Power) error {
	const step = StepEnterProviderRescue
	m, w := e.Machine, e.Waits.withDefaults()
	if cp.Rescue == nil {
		return fmt.Errorf("%w: phase %s without the rescue system's arm", ErrCheckpoint, PhaseShutdown)
	}
	if cp.Started {
		return e.shutDownBefore(ctx, cp, rs, pw)
	}
	if e.look(ctx).seen != sightOpen {
		// (a server that is off may still have its connections refused)
		off, err := e.isOff(ctx, pw)
		if err != nil {
			return err
		}
		if off {
			e.say(step, "%s is off: there is no system to shut down.", m.Name)
			return e.isDown(ctx, cp)
		}
	}
	r, err := e.enterRunning(ctx, cp, w)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return e.stays(ctx, cp, rs, e.notLetIn(err), err)
	}
	defer r.c.Close()
	if r.version != "" {
		return e.nothingToShutDown(ctx, cp, r)
	}
	if err := e.started(ctx, cp); err != nil {
		return err
	}
	e.say(step, "Shutting the system of %s down as %s before the reset (up to %s): its disks keep their data.", m.Name, r.user, fmtWait(w.Shutdown))
	if err := e.halt(ctx, cp, r); ctx.Err() != nil {
		return ctx.Err()
	} else if err != nil {
		return e.stays(ctx, cp, rs, e.haltFailed(err), err)
	}
	if cp.Rescue.Halted {
		if err := e.record(ctx, cp); err != nil {
			return err
		}
	}
	r.c.Close()
	return e.awaitDown(ctx, cp, rs, pw, w, r.port)
}

// isOff asks the provider whether the server is off.
func (e *RescueEntry) isOff(ctx context.Context, pw provider.Power) (bool, error) {
	m := e.Machine
	state, err := pw.PowerState(ctx, m)
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil {
		return false, fmt.Errorf("account %s: %s does not answer, and whether it is on cannot be told: %w", m.Account, m.Name, err)
	}
	return state == provider.PowerOff, nil
}

// nothingToShutDown moves on from UMP's rescue system, which mounts nothing.
func (e *RescueEntry) nothingToShutDown(ctx context.Context, cp *Checkpoint, r *running) error {
	e.say(StepEnterProviderRescue, "%s runs UMP's rescue system %s: there is no system to shut down.", e.Machine.Name, clip(r.version, maxField))
	return e.isDown(ctx, cp)
}

// notLetIn words the error of enterOnce.
func (e *RescueEntry) notLetIn(err error) string {
	if other, ok := err.(*otherServerError); ok {
		return fmt.Sprintf("%s could not be shut down: what answers there is not known as its system (%v). Nothing was written and it was not reset: look at what answers at %s. If it is a rescue system, start the server from its disks, or switch it off, and call again", e.Machine.Name, other, e.address())
	}
	if met := (*metOtherError)(nil); errors.As(err, &met) {
		return fmt.Sprintf("%s could not be shut down: the login on port %d failed (%v), and a host key that port %d showed is not known as its system's (%v). Nothing was written and it was not reset: let %s in on port %d, or switch the server off, and call again. If a rescue system answers on port %d, start the server from its disks first", e.Machine.Name, e.runningPort(), met.error, met.other.port, met.other, e.subject(), e.runningPort(), met.other.port)
	}
	return fmt.Sprintf("%s could not be shut down: its system does not let %s in to do it (%v). Nothing was written and it was not reset: let %s in there, switch it off yourself, or choose another way", e.Machine.Name, e.subject(), err, e.subject())
}

func (e *RescueEntry) haltFailed(err error) string {
	return fmt.Sprintf("the shutdown of %s failed (%v). Nothing was written and it was not reset: look at it there, or choose another way", e.Machine.Name, err)
}

// shutDownBefore goes on after the record that the system is being shut
// down: whether the command went out is not known, nor what happened since.
func (e *RescueEntry) shutDownBefore(ctx context.Context, cp *Checkpoint, rs provider.Rescue, pw provider.Power) error {
	const step = StepEnterProviderRescue
	m, w := e.Machine, e.Waits.withDefaults()
	e.say(step, "An earlier run may have shut %s down already; looking whether its system still answers (up to %s).", m.Name, fmtWait(w.Shutdown))
	if off, _ := e.isOff(ctx, pw); off {
		e.say(step, "%s is off.", m.Name)
		return e.isDown(ctx, cp)
	}
	st, v, err := e.lookAgain(ctx, cp, w, w.Shutdown)
	switch {
	case err != nil:
		return err
	case st == stateDown && cp.Rescue.Halted:
		e.say(step, "%s is down.", m.Name)
		return e.isDown(ctx, cp)
	case v.seen != sightOpen:
		return e.notDown(ctx, cp, rs, pw, w, v, e.runningPort(), nil)
	}
	return e.startedSince(ctx, cp, st)
}

// awaitDown waits until the system that was told to shut down is down: until
// it took the command and nothing answered for Waits.Quiet after that,
// Waits.Shutdown at most. Where nothing says that it took the command, it
// is told again as soon as it lets the entry in. port is the one it was
// told on. Somebody may restart the server meanwhile, into the rescue system
// that is armed: where its key proves that, the server needs no reset.
func (e *RescueEntry) awaitDown(ctx context.Context, cp *Checkpoint, rs provider.Rescue, pw provider.Power, w Waits, port int) error {
	const step = StepEnterProviderRescue
	m := e.Machine
	start := time.Now()
	deadline := start.Add(w.Shutdown)
	ways := e.logins()
	var quiet time.Time
	var why error // nobody could tell it again, or that failed
	for {
		// (from before the look: one takes seconds where nothing answers)
		now := time.Now()
		v := e.look(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if v.seen != sightSilent {
			quiet = time.Time{}
		}
		switch {
		case v.seen == sightOpen && !cp.Rescue.Halted && len(ways.left) > 0:
			var r *running
			if r, why = e.enterOnce(ctx, cp, ways); why != nil {
				break
			}
			if r.version != "" {
				r.c.Close()
				return e.nothingToShutDown(ctx, cp, r)
			}
			e.say(step, "The system of %s still runs; shutting it down as %s.", m.Name, r.user)
			port = r.port
			if why = e.halt(ctx, cp, r); why != nil {
				why, ways.left = &haltError{why}, nil // it may be on its way down, and say so
			}
			r.c.Close()
			if cp.Rescue.Halted {
				if err := e.record(ctx, cp); err != nil {
					return err
				}
			}
		case v.seen == sightOpen:
			if st, known := e.whichRuns(ctx, cp, v); known && st == stateRescue {
				return e.startedSince(ctx, cp, st)
			}
		case v.seen == sightRefused:
			if err := e.sawRefusal(ctx, cp, v, port); err != nil {
				return err
			}
		case v.seen == sightSilent && quiet.IsZero():
			quiet = now
		case v.seen == sightSilent && cp.Rescue.Halted && now.Sub(quiet) >= w.Quiet:
			e.say(step, "%s is down after %s.", m.Name, time.Since(start).Round(time.Second))
			return e.isDown(ctx, cp)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) && (quiet.IsZero() || !cp.Rescue.Halted) {
			return e.notDown(ctx, cp, rs, pw, w, v, port, why)
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
}

// sawRefusal records that the system took the command to shut down, where
// the port that it was told on refuses connections since: its SSH server
// ended, and its kernel still runs.
func (e *RescueEntry) sawRefusal(ctx context.Context, cp *Checkpoint, v view, port int) error {
	if cp.Rescue.Halted || !slices.Contains(v.refused, port) {
		return nil
	}
	cp.Rescue.Halted = true
	return e.record(ctx, cp)
}

// haltError is the error of a shutdown command that failed.
type haltError struct{ error }

func (e *haltError) Unwrap() error { return e.error }

// notDown ends the wait for a system that did not shut down, or of which
// nobody can say whether it did: v is the last look, port the one that it
// was told on, and why is what kept the entry from telling it again. Only a
// provider that says that the server is off helps then.
func (e *RescueEntry) notDown(ctx context.Context, cp *Checkpoint, rs provider.Rescue, pw provider.Power, w Waits, v view, port int, why error) error {
	m := e.Machine
	if off, _ := e.isOff(ctx, pw); off {
		e.say(StepEnterProviderRescue, "%s is off.", m.Name)
		return e.isDown(ctx, cp)
	}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case v.seen == sightUnsure:
		// the step goes on from here once there is a way again
		return fmt.Errorf("%w: whether %s shut down within %s cannot be told: there is no way to it from here (%w). It was not reset; calling again goes on from here", ErrWaited, m.Name, inWords(w.Shutdown), v.err)
	case v.seen == sightSilent:
		return e.stays(ctx, cp, rs, fmt.Sprintf("%s does not answer any more, and nothing says that its system took the command to shut down. Nothing was written and it was not reset: look at it at its provider and switch it off yourself, or choose another way", m.Name))
	case !cp.Rescue.Halted && errors.As(why, new(*haltError)):
		return e.stays(ctx, cp, rs, e.haltFailed(why), why)
	case !cp.Rescue.Halted && v.seen == sightOpen && why != nil:
		return e.stays(ctx, cp, rs, e.notLetIn(why), why)
	}
	switch at := e.showsAnother(ctx, cp, v, port); {
	case ctx.Err() != nil:
		return ctx.Err()
	case at == port:
		return e.stays(ctx, cp, rs, fmt.Sprintf("%s took the command to shut down, and another system answers there now: somebody may have restarted it into the provider's rescue system. Nothing was written and it was not reset: start the server from its disks, or switch it off, and call again", m.Name))
	case at != 0:
		// what answers there may have done so before
		return e.stays(ctx, cp, rs, fmt.Sprintf("%s took the command to shut down, its port %d takes no connections any more, and another SSH server answers on port %d. Nothing was written and it was not reset: look at what runs there. If somebody restarted it into the provider's rescue system, start the server from its disks, or switch it off, and call again; else stop what hangs there", m.Name, port, at))
	}
	return e.stays(ctx, cp, rs, fmt.Sprintf("%s did not shut down within %s. Nothing was written and it was not reset: stop what hangs there, or choose another way", m.Name, inWords(w.Shutdown)))
}

// showsAnother is the port where another host key answers than that of the
// system that took the command to shut down on port: that port, or 22, where
// a rescue system answers. 0 where there is none.
func (e *RescueEntry) showsAnother(ctx context.Context, cp *Checkpoint, v view, port int) int {
	if !slices.Contains(v.open, port) {
		port = sshPort
	}
	if !cp.Rescue.Halted || cp.HostKeys.Running == "" || !slices.Contains(v.open, port) {
		return 0
	}
	key := hostKeyLine(e.scanHostKey(ctx, e.address(), port, hostKeyPreference))
	if key == "" || key == cp.HostKeys.Running {
		return 0
	}
	return port
}

// isDown records that the server runs no system any more, and moves on to
// what restarts it.
func (e *RescueEntry) isDown(ctx context.Context, cp *Checkpoint) error {
	cp.Rescue.Down = true
	cp.Phase, cp.Started = PhaseReset, false
	if e.rescueReboots() {
		cp.Phase = PhaseArm
	}
	return e.record(ctx, cp)
}

// switchOff disarms the rescue system of a provider that reboots the server
// as it arms it: there it is a mode that the server is in, and switching it
// off starts the server from its disks (OVHcloud's instances). So the old
// system runs by the time of the arm, whatever was shut down before, and the
// step starts over once it answers: it is shut down like any other. What
// ran before has another host key, and is waited for until it is gone, for
// it has nothing to shut down. Where nothing comes up within Waits.Shutdown
// the step starts over as well, and says so there. The checkpoint is
// recorded before, for a call that goes on from it looks for a system to
// shut down.
func (e *RescueEntry) switchOff(ctx context.Context, cp *Checkpoint, rs provider.Rescue) error {
	const step = StepEnterProviderRescue
	m, w := e.Machine, e.Waits.withDefaults()
	ran := hostKeyLine(e.scanHostKey(ctx, e.address(), sshPort, hostKeyPreference))
	before, running := *cp.Rescue, cp.HostKeys.Running
	cp.Restart()
	if running != ran {
		cp.Rescue.earlier(running)
	}
	cp.HostKeys.Running, cp.Rescue.Down, cp.Rescue.Halted = "", false, false
	if err := e.started(ctx, cp); err != nil {
		return err
	}
	e.say(step, "The provider's rescue system of %s is on already; switching it off, which starts %s from its disks.", m.Name, m.Name)
	if err := rs.DisableRescue(ctx, m); err != nil {
		err = e.providerFailed(before.shut() && refused(err), "switching the rescue system off", err)
		if refused(err) {
			// nothing was started: what is down is down still
			*cp.Rescue, cp.HostKeys.Running = before, running
			cp.Phase, cp.Started = PhaseArm, false
			err = errors.Join(err, e.record(ctx, cp))
		}
		return err
	}
	cp.Started, cp.Rescue.Armed = false, false
	e.say(step, "Waiting for the system on the disks of %s, to shut it down (up to %s).", m.Name, fmtWait(w.Shutdown))
	for deadline := time.Now().Add(w.Shutdown); ; {
		still, up := false, false
		for _, port := range e.runningPorts() {
			key := hostKeyLine(e.scanHostKey(ctx, e.address(), port, hostKeyPreference))
			still, up = still || key != "" && key == ran, up || key != "" && key != ran
		}
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case up:
		case time.Now().Before(deadline):
			if err := sleep(ctx, w.Poll); err != nil {
				return err
			}
			continue
		case still:
			return errors.Join(fmt.Errorf("%w: %w: the provider switched its rescue system of %s off, and %s still runs what it ran before after %s. It was not reset: look at it at its provider, then call again", ErrWaited, ErrLookAtServer, m.Name, m.Name, inWords(w.Shutdown)), e.record(ctx, cp))
		}
		if on, err := rs.RescueEnabled(ctx, m); err == nil && on {
			return errors.Join(fmt.Errorf("%w: the provider's rescue system of %s is on still after it was switched off. The server was not reset: look at it at its provider, then call again", ErrLookAtServer, m.Name), e.record(ctx, cp))
		}
		return e.record(ctx, cp)
	}
}

// What a server runs that was down when an earlier call ended.
type state int

const (
	// stateDown: nothing, as before.
	stateDown state = iota
	// stateRescue: the provider's rescue system, which is armed: the server
	// was started since.
	stateRescue
	// stateRuns: a system that nobody shut down.
	stateRuns
)

// downStill looks again at a server that was down when an earlier call
// ended, or whose rescue system is not armed any more, before the provider
// restarts it: somebody may have started it since, and a system that runs is
// shut down before that. Then the step starts over, with the key that this
// system shows. Where the provider's rescue system runs already, no reset is
// needed. A checkpoint that came here with a decision of another way has
// nothing shut down.
func (e *RescueEntry) downStill(ctx context.Context, cp *Checkpoint, pw provider.Power) error {
	const step = StepEnterProviderRescue
	m, w := e.Machine, e.Waits.withDefaults()
	if cp.Rescue == nil || !cp.Rescue.Down {
		e.say(step, "The system of %s was not shut down yet: the step starts over.", m.Name)
		cp.Restart()
		return e.record(ctx, cp)
	}
	e.say(step, "%s was shut down; looking whether it is down still (up to %s).", m.Name, fmtWait(w.Down))
	if off, _ := e.isOff(ctx, pw); off {
		return nil
	}
	st, _, err := e.lookAgain(ctx, cp, w, w.Down)
	if err != nil || st == stateDown {
		return err
	}
	return e.startedSince(ctx, cp, st)
}

// startedSince goes on with a server that runs something since an earlier
// call shut it down, or may have.
func (e *RescueEntry) startedSince(ctx context.Context, cp *Checkpoint, st state) error {
	const step = StepEnterProviderRescue
	switch {
	case st == stateRescue && cp.Phase == PhaseArm:
		// an arm of this checkpoint went out, and its answer is lost: the
		// next one brings it
		return nil
	case st == stateRescue:
		e.say(step, "%s runs the provider's rescue system already: it needs no reset.", e.Machine.Name)
		cp.Rescue.Down = true
		cp.Phase, cp.Started = PhaseWait, true
	default:
		// also the rescue system is armed again: the start used it up, or
		// whoever started the server disarmed it
		e.say(step, "The system of %s runs: the step starts over, and shuts it down first.", e.Machine.Name)
		cp.Restart()
		cp.Rescue.Down, cp.Rescue.Halted = false, false
	}
	return e.record(ctx, cp)
}

// lookAgain says what the server runs now, with the last look at it. It is
// down where nothing answers for Waits.Down: one that starts is silent for a
// while too. One that refuses connections may be on its way down or up, and
// one that took the command to shut down may answer until it is down: that
// may take the time given.
func (e *RescueEntry) lookAgain(ctx context.Context, cp *Checkpoint, w Waits, given time.Duration) (state, view, error) {
	hold, start := max(w.Down, w.Quiet), time.Now()
	var quiet time.Time
	for {
		now := time.Now()
		v := e.look(ctx)
		if ctx.Err() != nil {
			return stateRuns, v, ctx.Err()
		}
		limit := hold
		switch v.seen {
		case sightSilent:
			if quiet.IsZero() {
				quiet = now
			} else if now.Sub(quiet) >= hold {
				return stateDown, v, nil
			}
		case sightOpen:
			st, known := e.whichRuns(ctx, cp, v)
			if ctx.Err() != nil {
				return stateRuns, v, ctx.Err()
			}
			if st == stateRuns && cp.Phase == PhaseShutdown && cp.Rescue.Halted {
				known, limit = false, given
			}
			if known {
				return st, v, nil
			}
		case sightRefused:
			limit = given
			if cp.Phase == PhaseShutdown {
				if err := e.sawRefusal(ctx, cp, v, e.runningPort()); err != nil {
					return stateRuns, v, err
				}
			}
		}
		if v.seen != sightSilent {
			quiet = time.Time{}
			if time.Since(start) >= limit {
				if v.seen == sightUnsure {
					return stateRuns, v, fmt.Errorf("%w: whether %s is down cannot be told: there is no way to it from here (%w). It was not reset; calling again goes on from here", ErrWaited, e.Machine.Name, v.err)
				}
				return stateRuns, v, nil
			}
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return stateRuns, v, err
		}
	}
}

// whichRuns says whether a server that takes connections runs the
// provider's rescue system that this checkpoint armed, or another one, as
// far as that is known by now. Its host key proves it, where the provider
// reported that. RescueHostKey is not asked before the reset: what it takes
// (any key, maybe) may be the system that is going down, or another machine,
// and the installation would end that one without a shutdown.
func (e *RescueEntry) whichRuns(ctx context.Context, cp *Checkpoint, v view) (st state, known bool) {
	check, algorithms := e.providerHostKeys(cp.Rescue)
	if !cp.Rescue.Armed || check == nil || len(cp.Rescue.HostKeyFingerprints) == 0 || !slices.Contains(v.open, sshPort) {
		return stateRuns, true // (a rescue system answers on 22)
	}
	check = refusing(map[string]string{sysRunning: cp.HostKeys.Running}, nil, check)
	out, status, key, err := e.probe(ctx, time.Now().Add(probeTimeout), nonEmpty(cp.Address, e.address()), nonEmpty(cp.User, "root"), check, algorithms, rescueProbe, new(lastAnswer))
	if errors.As(err, new(*errGoneSystem)) {
		return stateRuns, true
	}
	a := iinst.ParseRescueProbe(out)
	if key == nil || err != nil || status != 0 || a.UID != "0" || a.Kernel == "" || a.Kernel == "FreeBSD" {
		return stateRuns, false // it may still start
	}
	if a.Root == iinst.RootDisk {
		// (a provider that runs its rescue system from a disk reports no
		// host keys: provider.DiskRescue)
		return stateRuns, true
	}
	return stateRescue, true
}

// stays is the error of a server that was not shut down, so that it is not
// reset: ErrRefused, with this text. The rescue system that was armed for
// the reset is disarmed, and the step starts over. A host key that is not
// known as the server's is no longer that of the system that runs, for the
// next call may come before the server's own system shows its key. It is
// kept as an earlier one: it may be the server's all the same.
func (e *RescueEntry) stays(ctx context.Context, cp *Checkpoint, rs provider.Rescue, text string, as ...error) error {
	m := e.Machine
	var derr error
	if cp.Rescue.Armed && !e.rescueReboots() {
		if derr = rs.DisableRescue(ctx, m); derr != nil {
			derr = fmt.Errorf("account %s: disarming the rescue system of %s again: %w", m.Account, m.Name, derr)
		} else {
			cp.Rescue.Armed = false
		}
	}
	for _, err := range as {
		if other := (*otherServerError)(nil); errors.As(err, &other) {
			line := hostKeyLine(other.key)
			cp.Rescue.earlier(line)
			// (not a metOtherError: the server may have a known key as well)
			if err == other && line == cp.HostKeys.Running {
				cp.HostKeys.Running = ""
			}
		}
	}
	cp.Restart()
	return errors.Join(&worded{text, append([]error{ErrRefused}, as...)}, derr, e.record(ctx, cp))
}

// halt shuts the system down over its connection, after the record. With
// Rescue.Halted the system said that it does. Without, and without an
// error, nobody can tell: the connection ended first, or the command did
// not end.
func (e *RescueEntry) halt(ctx context.Context, cp *Checkpoint, r *running) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	lw := &lineWriter{}
	status, err := r.c.Run(ctx, iinst.HaltCommand(r.freebsd, r.sudo), nil, lw, lw)
	switch {
	case err == nil && status == 0:
		cp.Rescue.Halted = true
		return nil
	case err == nil && status == 255, errors.Is(err, ErrConnectionLost), ctx.Err() != nil:
		return nil
	case err == nil:
		lw.flush()
		return fmt.Errorf("exit status %d%s", status, lw.last())
	}
	return err
}

// logins are who may log in to shut the system down: RunningUser on
// RunningPort, and root on port 22, which is who a rescue system lets in
// that the server runs since an earlier attempt.
func (e *RescueEntry) logins() *logins {
	first, root := login{nonEmpty(e.runningUser, "root"), e.runningPort()}, login{"root", sshPort}
	if first == root {
		return &logins{left: []login{root}}
	}
	return &logins{left: []login{first, root}}
}

type login struct {
	user string
	port int
}

// logins are what enterOnce tries: left are those that may get in later, and
// other is the last host key that RunningHostKey refused at one of them.
type logins struct {
	left  []login
	other *otherServerError
}

// enterRunning logs in to the system that the server runs. A failure that
// may pass is tried again for Waits.Down.
func (e *RescueEntry) enterRunning(ctx context.Context, cp *Checkpoint, w Waits) (*running, error) {
	deadline := time.Now().Add(w.Down)
	for ways := e.logins(); ; {
		r, err := e.enterOnce(ctx, cp, ways)
		if err == nil || len(ways.left) == 0 || time.Now().After(deadline) {
			return r, err
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return nil, err
		}
	}
}

// enterOnce tries each login that is left once. The error is that of the
// first one, with a host key that RunningHostKey refused beside it
// (metOtherError) where the first may pass. None is left once the first one
// is refused for good, for servers shut out who is refused often. The key of
// the system that lets the entry in is kept, to tell it from what runs after
// the reset: also instead of one that another port showed before the arm,
// for the rescue system answers on 22.
func (e *RescueEntry) enterOnce(ctx context.Context, cp *Checkpoint, ways *logins) (*running, error) {
	final := func(err error) bool {
		return errors.Is(err, ErrAuth) || errors.Is(err, errOtherHostKey) || errors.Is(err, errNotRoot) || errors.As(err, new(*otherServerError))
	}
	var first error
	var left []login
	for i, l := range ways.left {
		r, err := e.enterAs(ctx, cp, l)
		if err == nil {
			if r.key != "" && (cp.HostKeys.Running == "" || l.port != e.runningPort()) {
				cp.runs(r.key)
			}
			return r, nil
		}
		errors.As(err, &ways.other)
		if met := (*metOtherError)(nil); errors.As(err, &met) {
			err = met.error
		}
		if i == 0 {
			first = err
		}
		if !final(err) {
			left = append(left, l)
		}
	}
	ways.left = left
	switch {
	case final(first):
		ways.left = nil
	case ways.other != nil:
		first = &metOtherError{first, ways.other}
	}
	return nil, first
}

// enterAs logs in, with the host key read before the arm pinned, or the one
// shown now where none was read there. It asks what runs there, and whether
// the user can shut it down.
func (e *RescueEntry) enterAs(ctx context.Context, cp *Checkpoint, l login) (*running, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var key ssh.PublicKey
	if cp.HostKeys.Running != "" && l.port == e.runningPort() {
		key, _ = parseHostKey(cp.HostKeys.Running)
	} else if key = e.scanHostKey(ctx, e.address(), l.port, hostKeyPreference); key == nil {
		if err := e.knock(ctx, e.address(), l.port); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%s shows no host key", hostPort(e.address(), l.port))
	}
	c, err := e.dialRunning(ctx, l, hostKeyLine(key))
	if err != nil {
		return nil, err
	}
	r := &running{c: c, user: l.user, port: l.port}
	if keepable(key) {
		r.key = hostKeyLine(key)
	}
	out, status, err := c.Output(ctx, iinst.VersionCommand)
	if err == nil && status == 0 {
		if r.version, _ = iinst.ParseVersion(out); r.version != "" {
			return r, nil
		}
	}
	out, status, err = c.Output(ctx, directProbe)
	uid, sudo, kernel := readDirect(out)
	switch {
	case err == nil && (status != 0 || uid == "" || strings.Trim(uid, "0123456789") != ""):
		err = fmt.Errorf("it did not say who logged in (exit status %d)", status)
	case err == nil && uid != "0" && !sudo:
		err = fmt.Errorf("%s is %w", l.user, errNotRoot)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	r.freebsd, r.sudo = kernel == "FreeBSD", uid != "0"
	return r, nil
}

// dialRunning logs in to the system that the server runs, which showed the
// host key at line before. Where RunningHostKey refuses that key, the server
// may have the one that the program knows as well, of another type: it is
// asked for all the other types at once, less each that is refused, since a
// firewall may count the connections. The check is part of the login, so
// that the system that is told to shut down is the one that was checked. One
// that shows another key than before is not logged in to, whether
// RunningHostKey takes that key or not: the key at line tells the old system
// from what runs after the reset.
func (e *RescueEntry) dialRunning(ctx context.Context, l login, line string) (*Client, error) {
	check, ask := pinned(line), algorithmsFor(line)
	if e.runningHostKey == nil {
		return e.dial(ctx, e.address(), l.port, l.user, check, ask)
	}
	for _, a := range hostKeyPreference {
		if !slices.Contains(ask, a) {
			ask = append(ask, a)
		}
	}
	var refused *otherServerError // the key at line
	for {
		taken := false
		c, err := e.dial(ctx, e.address(), l.port, l.user, func(host string, remote net.Addr, key ssh.PublicKey) error {
			if err := e.runningHostKey(host, remote, key); err != nil {
				return &otherServerError{key, l.port, err}
			}
			taken = true
			if refused != nil {
				return nil
			}
			return check(host, remote, key)
		}, ask)
		var other *otherServerError
		switch {
		case err == nil || taken:
			return c, err
		case errors.As(err, &other):
			if refused == nil {
				refused = other
			}
			types := algorithmsFor(hostKeyLine(other.key))
			ask = slices.DeleteFunc(ask, func(a string) bool { return slices.Contains(types, a) })
			if hostKeyLine(refused.key) == line && len(ask) > 0 {
				continue
			}
		case refused == nil:
			return nil, err
		case !errors.As(err, new(*ssh.AlgorithmNegotiationError)):
			return nil, &metOtherError{err, refused}
		}
		return nil, refused // (it has no key of the types that are left)
	}
}

// otherServerError is the error of a host key that RunningHostKey refused,
// which a port showed: what answers is not the system that the program knows.
type otherServerError struct {
	key  ssh.PublicKey
	port int
	err  error
}

func (e *otherServerError) Error() string {
	return fmt.Sprintf("host key %s %s: %v", e.key.Type(), ssh.FingerprintSHA256(e.key), e.err)
}

func (e *otherServerError) Unwrap() error { return e.err }

// metOtherError is the error of a login that may get in later, with a host
// key that RunningHostKey refused beside it.
type metOtherError struct {
	error
	other *otherServerError
}

func (e *metOtherError) Unwrap() []error { return []error{e.error, e.other} }

// A sight is what connections to the SSH ports of the system that the
// server runs come to; of several ports the highest one counts.
type sight int

const (
	// sightSilent: nothing answers.
	sightSilent sight = iota
	// sightUnsure: no connection got as far as the server: this machine has
	// no network, or a host on the way there failed.
	sightUnsure
	// sightRefused: a kernel runs there, and refuses the connection.
	sightRefused
	// sightOpen: an SSH port takes connections.
	sightOpen
)

// view is one look at these ports: open and refused are those that did, and
// err is why nothing is sure.
type view struct {
	seen          sight
	open, refused []int
	err           error
}

func (e *RescueEntry) look(ctx context.Context) view {
	var v view
	for _, port := range e.runningPorts() {
		err := e.knock(ctx, e.address(), port)
		s := sightOf(err, e.address())
		v.seen = max(v.seen, s)
		switch s {
		case sightOpen:
			v.open = append(v.open, port)
		case sightRefused:
			v.refused = append(v.refused, port)
		case sightUnsure:
			v.err = err
		}
	}
	return v
}

func (e *RescueEntry) runningPorts() []int {
	if p := e.runningPort(); p != sshPort {
		return []int{p, sshPort}
	}
	return []int{sshPort}
}

// sightOf reads the error of a connection to the server at host. A jump
// host and other systems word it in their own way. An error that names
// another address is of a host on the way there, as is one of a name that
// has no address.
func sightOf(err error, host string) sight {
	if err == nil {
		return sightOpen
	}
	if errors.As(err, new(*net.DNSError)) || elsewhere(err, host) {
		return sightUnsure
	}
	says := func(words ...string) bool {
		text := strings.ToLower(err.Error())
		return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(text, w) })
	}
	var ne net.Error
	switch {
	case errors.As(err, &ne) && ne.Timeout(), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.EHOSTDOWN),
		says("timed out", "timeout", "no route to host", "host is down", "host is unreachable", "unreachable host"):
		return sightSilent
	case errors.Is(err, syscall.ECONNREFUSED), says("refused"):
		return sightRefused
	}
	return sightUnsure
}

// elsewhere says whether the error of a connection to host is of one to
// another address.
func elsewhere(err error, host string) bool {
	want, perr := netip.ParseAddr(host)
	var op *net.OpError
	for ; perr == nil && errors.As(err, &op); err = op.Err {
		if op.Addr == nil {
			continue
		}
		if got, aerr := netip.ParseAddrPort(op.Addr.String()); aerr == nil && got.Addr().Unmap().WithZone("") != want.Unmap().WithZone("") {
			return true
		}
	}
	return false
}

// inWords is a wait for a sentence: 5 minutes.
func inWords(d time.Duration) string {
	n := int(d / time.Minute)
	switch {
	case d <= 0 || d%time.Minute != 0:
		return fmtWait(d)
	case n == 1:
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", n)
}
