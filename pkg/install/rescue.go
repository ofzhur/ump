// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	iprov "github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/internal/sshconn"
	"github.com/ofzhur/ump/pkg/provider"
)

// The provider's rescue system on its own: a program enters it with a
// RescueEntry (StartRescue, EnterRescue), runs its own commands there as
// root (Checkpoint.RescueTarget) and leaves it (LeaveRescue), without an
// installation. An installation enters it the same way
// (EnterProviderRescue, Installation.RescueEntry).

// ArmedRule says what an entry does with a rescue system that someone
// else armed before it (RescueEntry.ArmedBefore).
type ArmedRule int

const (
	// RefuseArmed: the step fails with ErrArmedBefore before anything
	// changes, and the arm stays. The zero value.
	RefuseArmed ArmedRule = iota
	// ReplaceArmed: the rescue system is disarmed and armed with the
	// entry's keys, as an installation does.
	ReplaceArmed
)

// ErrArmedBefore is matched by the error of EnterRescue when the
// provider's rescue system was armed before, by hand or by another
// program, and the entry's ArmedBefore is RefuseArmed: nothing was
// changed, and the arm stays.
var ErrArmedBefore = errors.New("the provider's rescue system was armed before")

// RescueEntry is what a program gives to enter the provider's rescue
// system of a server and leave it again: the server, the keys root logs
// in with, and how to report and record. It has no specification and no
// password. The steps do not change it.
type RescueEntry struct {
	// Provider is the account of the server's provider, and Machine the
	// server as the provider listed it; the provider needs
	// provider.Rescue and provider.Power.
	Provider provider.Provider
	Machine  provider.Machine
	// Signers are the private keys root logs in with: the rescue system
	// is armed with their public halves first. Required.
	Signers []ssh.Signer
	// Keys are more public keys the rescue system is armed with, after
	// the Signers'. Keys the account does not have yet are registered
	// there (Checkpoint.Rescue.RegisteredKeys names them).
	Keys []provider.PublicKey
	// RescueHostKey checks the host key of the rescue system where the
	// provider reports none (Hetzner Cloud, OVHcloud), as
	// Installation.RescueHostKey does.
	RescueHostKey ssh.HostKeyCallback
	// ArmedBefore says what the entry does with a rescue system someone
	// else armed: RefuseArmed (the zero value) or ReplaceArmed. An arm
	// of this checkpoint's own is replaced either way.
	ArmedBefore ArmedRule
	// Dial opens the TCP connections to the server; nil is a
	// net.Dialer. Its errors say whether a system is down, as those of
	// Installation.Dial do.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// RunningPort is the SSH port of the system the server runs before
	// the reset, whose host key is read then; 22 when zero.
	RunningPort int
	// Waits are how long the steps wait: Rescue, Down and Poll.
	Waits Waits
	// Record, when set, records the checkpoint right before each side
	// effect and when a step is done, as Installation.Record does.
	Record func(ctx context.Context, cp Checkpoint) error
	// Progress, when set, receives what the entry does, a line each.
	Progress func(step Step, line string)

	// inst says that an installation enters (Installation.RescueEntry),
	// which its messages name
	inst bool
	// keeps says that the disks of the system that runs are to keep their
	// data, so that it is shut down before the reset (shutDown),
	// runningUser who logs in there (Installation.RunningUser), and
	// runningHostKey the check of its key (Installation.RunningHostKey)
	keeps          bool
	runningUser    string
	runningHostKey ssh.HostKeyCallback
}

// RescueEntry returns the entry of the installation into the provider's
// rescue system, as EnterProviderRescue makes it: its provider, machine,
// keys, waits and callbacks, with ReplaceArmed. An installation that
// gives up before run-installer calls LeaveRescue with it, then resets
// the server; but not one that runs its own system again (after an error
// that matches ErrLookAtServer a person looks): the reset would cut that
// system off.
func (in *Installation) RescueEntry() *RescueEntry {
	return &RescueEntry{
		Provider: in.Provider, Machine: in.Machine, Signers: in.Signers, Keys: in.Keys,
		RescueHostKey: in.RescueHostKey, ArmedBefore: ReplaceArmed, Dial: in.Dial, RunningPort: in.RunningPort,
		Waits: in.Waits, Record: in.Record, Progress: in.Progress, inst: true,
		keeps: in.keeps(), runningUser: in.RunningUser, runningHostKey: in.RunningHostKey,
	}
}

// subject names who logs in, for the messages: the installation, or the
// entry.
func (e *RescueEntry) subject() string {
	if e.inst {
		return "the installation"
	}
	return "the entry"
}

// Check checks an entry before anything is done: a provider, a machine
// with an address, a signer, Keys that parse, and the way through the
// provider's rescue system (a rescue system that takes the keys, a
// reset, a way to check its host key: ErrNotCovered, ErrNoHostKey). It
// asks no provider and connects to nothing.
func (e *RescueEntry) Check() error {
	m := e.Machine
	switch {
	case e.Provider == nil:
		return errors.New("install: no provider")
	case m.ID == "":
		return errors.New("install: no machine")
	case m.IPv4 == "" && m.IPv6 == "":
		return fmt.Errorf("install: %s has no public address", m.Ref())
	case m.IPv4 == "" && net.ParseIP(m.IPv6) == nil:
		return fmt.Errorf("install: %s has no IPv4 and its IPv6 %s is no single address to reach it at", m.Ref(), m.IPv6)
	case len(e.Signers) == 0:
		return errors.New("install: no key to log in with (Signers)")
	case m.Jump != "" && e.Dial == nil:
		return fmt.Errorf("%w: %s is reached through the jump host %s; give a Dial that reaches it", ErrNotCovered, m.Ref(), m.Jump)
	}
	for _, k := range e.Keys {
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Data)); err != nil {
			return fmt.Errorf("install: key %q: %v", k.Name, err)
		}
	}
	_, _, err := e.providerWay()
	return err
}

// StartRescue checks the entry (Check) and returns the checkpoint it
// starts from: StepEnterProviderRescue, the provider's way, the
// machine's address, root. It asks the provider nothing and changes
// nothing.
func StartRescue(e *RescueEntry) (Checkpoint, error) {
	if err := e.Check(); err != nil {
		return Checkpoint{}, err
	}
	return Checkpoint{Format: CheckpointFormat, Server: e.Machine.Ref(), Step: StepEnterProviderRescue, Way: WayProvider, Address: e.address(), User: "root"}, nil
}

// EnterRescue brings the server into the provider's rescue system as
// EnterProviderRescue does: it reads the running system's host key,
// arms the rescue system with the entry's keys, resets the server
// through the provider, waits until the system that ran before is gone
// and the rescue system lets root in, with its host key checked against
// the fingerprints the provider reported (else RescueHostKey), and pins
// that key (HostKeys.Rescue). A system that runs from a disk is not taken
// for the rescue system, as EnterProviderRescue says. The checkpoint is
// recorded before the arm and before the reset; a resume sends neither
// twice. A rescue system someone else armed before is refused
// (ErrArmedBefore) or replaced, as ArmedBefore says. It ends at
// StepInRescue; called there, it returns at once. The provider's password
// for its rescue system is never kept.
func EnterRescue(ctx context.Context, e *RescueEntry, cp *Checkpoint) error {
	if err := e.fits(cp); err != nil {
		return err
	}
	switch {
	case cp.Step == StepInRescue:
		return nil
	case cp.Step != StepEnterProviderRescue:
		return fmt.Errorf("%w: it is at step %s, not %s", ErrCheckpoint, cp.Step, StepEnterProviderRescue)
	case cp.Address == "":
		return fmt.Errorf("%w: it has no address", ErrCheckpoint)
	}
	if err := e.Check(); err != nil {
		return err
	}
	return e.enter(ctx, cp, StepInRescue)
}

// fits checks that the checkpoint is one of the provider's way of the
// entry's server.
func (e *RescueEntry) fits(cp *Checkpoint) error {
	if err := cp.Validate(); err != nil {
		return err
	}
	if cp.Server != e.Machine.Ref() {
		return fmt.Errorf("%w: it is of %s, the entry of %s", ErrCheckpoint, cp.Server, e.Machine.Ref())
	}
	if cp.Way != WayProvider {
		return fmt.Errorf("%w: the way is %q, not %s", ErrCheckpoint, cp.Way, WayProvider)
	}
	return nil
}

// LeaveRescue leaves the provider's rescue system: it takes a checkpoint
// of the provider's way at any step, disarms the rescue system where
// this checkpoint's arm may have gone out (Rescue.Armed) and the
// provider says it is still armed, and records the checkpoint at
// StepDone with Rescue.Armed false. It never disarms a rescue system
// someone else armed, and it neither resets nor powers the server: the
// program boots it back from its disks or switches it off. It may run
// again.
func LeaveRescue(ctx context.Context, e *RescueEntry, cp *Checkpoint) error {
	if err := e.fits(cp); err != nil {
		return err
	}
	m := e.Machine
	if cp.Rescue != nil && cp.Rescue.Armed {
		rs, ok := e.Provider.(provider.Rescue)
		if !ok {
			return fmt.Errorf("provider type %s has no rescue system to disarm", m.Provider)
		}
		on, err := rs.RescueEnabled(ctx, m)
		if err != nil {
			return fmt.Errorf("account %s: whether the rescue system of %s is still armed cannot be told: %w", m.Account, m.Name, err)
		}
		if on {
			e.say(StepDone, "Disarming the provider's rescue system of %s.", m.Name)
			if err := rs.DisableRescue(ctx, m); err != nil {
				return fmt.Errorf("account %s: disarming the rescue system of %s: %w", m.Account, m.Name, err)
			}
		}
		cp.Rescue.Armed = false
	}
	cp.to(StepDone)
	return e.record(ctx, cp)
}

// RescueTarget is the login to the provider's rescue system that the
// checkpoint pinned (EnterRescue): its address (port 22) and user, the
// signers, a host key callback that takes only HostKeys.Rescue, and the
// host key algorithms of that key's type (rsa-sha2-512 and rsa-sha2-256
// for an RSA key). The program sets Dial where it needs one and runs its
// own commands: Dial(ctx, target), then Client.Run. At any step but
// StepInRescue it fails with ErrCheckpoint.
func (cp Checkpoint) RescueTarget(signers ...ssh.Signer) (Target, error) {
	if cp.Step != StepInRescue {
		return Target{}, fmt.Errorf("%w: it is at step %s, not %s", ErrCheckpoint, cp.Step, StepInRescue)
	}
	if cp.Address == "" || cp.HostKeys.Rescue == "" {
		return Target{}, fmt.Errorf("%w: it has no address or no host key of the rescue system", ErrCheckpoint)
	}
	key, err := parseHostKey(cp.HostKeys.Rescue)
	if err != nil {
		return Target{}, fmt.Errorf("%w: host key rescue: %v", ErrCheckpoint, err)
	}
	algorithms := []string{key.Type()}
	if key.Type() == ssh.KeyAlgoRSA {
		algorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return Target{
		Address:           hostPort(cp.Address, sshPort),
		User:              nonEmpty(cp.User, "root"),
		Signers:           signers,
		HostKeyCallback:   pinned(cp.HostKeys.Rescue),
		HostKeyAlgorithms: algorithms,
	}, nil
}

// enter runs the provider's way into its rescue system from the
// checkpoint's phase: the arm, the shutdown of the running system where its
// data is kept, the reset, the wait; then the checkpoint moves to then
// (StepLoadImage for an installation, StepInRescue for an entry). Where the
// provider reboots the server as it arms, the shutdown comes first. What
// restarts a server that an earlier call found down looks at it again
// first (downStill). A server that was shut down is reset only while the
// provider says that its rescue system is armed (armedStill): where it is
// not, it is armed again, once in a call.
func (e *RescueEntry) enter(ctx context.Context, cp *Checkpoint, then Step) error {
	rs, pw, err := e.providerWay()
	if err != nil {
		return err
	}
	sent, again := false, false
	// look says that an earlier call found the server down, looked that this
	// one did so again (downStill)
	look, looked := e.keeps, false
	var armed time.Time // the last arm of this call
	for cp.Phase != PhaseWait {
		if look && (cp.Phase == PhaseReset && !cp.Started || cp.Phase == PhaseArm && e.rescueReboots()) {
			if err = e.downStill(ctx, cp, pw); err != nil {
				return err
			}
			look, looked = false, true
			continue
		}
		if cp.Phase == "" || cp.Phase == PhaseShutdown {
			look, looked = false, false
		}
		switch cp.Phase {
		case "", PhaseArm:
			if cp.Phase == "" && e.keeps && e.rescueReboots() {
				if err = e.lookBefore(ctx, cp); err != nil {
					return err
				}
				cp.Phase, cp.Started = PhaseShutdown, false
				if cp.Rescue.Down {
					cp.Phase = PhaseArm
				}
				continue
			}
			if sent, err = e.arm(ctx, cp, rs); err != nil {
				return err
			}
			armed = time.Now()
		case PhaseShutdown:
			if err = e.shutDown(ctx, cp, rs, pw); err != nil {
				return err
			}
		case PhaseReset:
			if e.keeps && !cp.Started {
				on, err := e.armedStill(ctx, rs, armed)
				switch {
				case err != nil:
					return err
				case !on && again:
					return fmt.Errorf("%w: the provider says that its rescue system of %s is not armed, also after it was armed again. The system of %s is shut down, and it was not reset: look at it at its provider; calling again goes on from here", ErrWaited, e.Machine.Name, e.Machine.Name)
				case !on:
					again = true
					e.say(StepEnterProviderRescue, "The provider says that its rescue system of %s is not armed any more.", e.Machine.Name)
					if !looked { // a start uses the arm up
						if err := e.downStill(ctx, cp, pw); err != nil {
							return err
						}
					}
					if cp.Phase == PhaseReset {
						cp.Phase, cp.Rescue.Armed = PhaseArm, false
					}
					continue
				}
			}
			if sent, err = e.reset(ctx, cp, pw); err != nil {
				return err
			}
		}
	}
	return e.awaitRescue(ctx, cp, sent, then)
}

// armedStill asks the provider whether its rescue system is armed still,
// right before the reset: without the arm the reset starts the old system. A
// start uses the arm up, somebody may have disarmed it, and it may run out
// (Hetzner's does after an hour). An answer may lag behind the arm of this
// call: it is waited for, Waits.Down from then at most.
func (e *RescueEntry) armedStill(ctx context.Context, rs provider.Rescue, armed time.Time) (bool, error) {
	m, w := e.Machine, e.Waits.withDefaults()
	for {
		on, err := rs.RescueEnabled(ctx, m)
		switch {
		case ctx.Err() != nil:
			return false, ctx.Err()
		case err != nil:
			return false, fmt.Errorf("account %s: the system of %s is shut down, and it was not reset, since whether the rescue system is still armed cannot be told: %w", m.Account, m.Name, err)
		case on || time.Since(armed) >= w.Down:
			return on, nil
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return false, err
		}
	}
}

// providerWay is the provider as the way through its rescue system
// needs it: a rescue system that takes the keys, a reset, and a way to
// check the rescue system's host key (the fingerprints the provider
// reports, else RescueHostKey). It asks the provider nothing.
func (e *RescueEntry) providerWay() (provider.Rescue, provider.Power, error) {
	prov, m := e.Provider, e.Machine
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
	if e.RescueHostKey == nil && !e.reportsRescueHostKeys() {
		return nil, nil, fmt.Errorf("%w: provider type %s reports no host keys for the rescue system of %s, and %s has no RescueHostKey to check one with; nothing was armed", ErrNoHostKey, m.Provider, m.Name, e.subject())
	}
	return rs, pw, nil
}

// arm arms the provider's rescue system (PhaseArm): first the host key
// of the system that runs, which the reset ends. A rescue system armed
// before is the arm of this checkpoint (Rescue.Armed: an earlier run
// that was started over), which is disarmed, or someone else's, which
// ArmedBefore refuses (ErrArmedBefore, nothing changed) or disarms,
// since its host keys are not known here. A step that resumes after the
// record before the arm and finds the rescue system armed fails instead:
// that arm may have gone out, and at a provider that reboots into its
// rescue system as it arms it, a reboot with it. Then PhaseReset
// (PhaseShutdown first, where the data of the running system is kept), or
// PhaseWait where the provider reboots the server itself, which rebooted
// says; or the step starts over, where such a provider restarted a server
// whose data is kept as it disarmed it (switchOff).
func (e *RescueEntry) arm(ctx context.Context, cp *Checkpoint, rs provider.Rescue) (rebooted bool, err error) {
	const step = StepEnterProviderRescue
	m := e.Machine
	resumed := cp.Phase == PhaseArm && cp.Started
	own := cp.Rescue != nil && cp.Rescue.Armed
	if cp.Phase == "" || cp.Rescue == nil {
		if err := e.lookBefore(ctx, cp); err != nil {
			return false, err
		}
	}
	refuse := !own && e.ArmedBefore == RefuseArmed
	on, err := rs.RescueEnabled(ctx, m)
	switch {
	case ctx.Err() != nil:
		return false, ctx.Err()
	case resumed && err != nil:
		return false, fmt.Errorf("account %s: whether the arm of an earlier run went out cannot be told: %w", m.Account, err)
	case resumed && on:
		return false, fmt.Errorf("%w: the arm of an earlier run may have gone out: the rescue system of %s is armed, and a provider that reboots into its rescue system as it arms it (OVHcloud's instances) may have rebooted %s with it; it is not armed again: look at the server, then start over, which disarms the rescue system and arms it afresh", ErrLookAtServer, m.Name, m.Name)
	case refuse && err != nil:
		return false, fmt.Errorf("account %s: whether the rescue system of %s is armed already cannot be told; nothing was changed: %w", m.Account, m.Name, err)
	case refuse && on:
		return false, fmt.Errorf("%w: the rescue system of %s is armed already, by hand or by another program; it stays armed and nothing was changed: disarm it at the provider, or wait for whoever armed it, then call again", ErrArmedBefore, m.Name)
	case err == nil && on:
		if e.keeps && e.rescueReboots() {
			return false, e.switchOff(ctx, cp, rs)
		}
		e.say(step, "The rescue system of %s was armed before; it is disarmed, to arm it with %s's keys.", m.Name, e.subject())
		if err := rs.DisableRescue(ctx, m); err != nil {
			return false, e.providerFailed(cp.Rescue.shut(), "disarming the rescue system", err)
		}
		cp.Rescue.Armed = false
	}
	cp.Phase = PhaseArm
	cp.Rescue.Armed = true
	if err := e.started(ctx, cp); err != nil {
		return false, err
	}
	e.say(step, "Arming the provider's rescue system of %s.", m.Name)
	info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: e.keys()})
	if info != nil {
		// the keys it registered, also when it failed; never its password
		// or its note
		for _, fp := range info.RegisteredKeys {
			if !slices.Contains(cp.Rescue.RegisteredKeys, fp) {
				cp.Rescue.RegisteredKeys = append(cp.Rescue.RegisteredKeys, fp)
			}
		}
	}
	if err != nil {
		if refused(err) {
			// the provider refused the arm (a rate limit, a token that may
			// only read): nothing was armed. An entry may arm again; an
			// installation keeps its record as it was, and looks before it
			// arms again.
			cp.Rescue.Armed = false
			if !e.inst {
				cp.Started = false
			}
		}
		// the keys it registered, for the caller to remove
		return false, errors.Join(e.providerFailed(cp.Rescue.shut(), "arming the rescue system", err), e.record(ctx, cp))
	}
	cp.Rescue.HostKeyFingerprints = info.HostKeyFingerprints
	cp.Address = nonEmpty(info.Address, e.address())
	cp.User = nonEmpty(info.User, "root")
	if check, _ := e.providerHostKeys(cp.Rescue); check == nil {
		// the provider reports the rescue system's host keys, and this
		// arm reported none: nothing could check the key (RescueHostKey
		// is not taken in their place), so the rescue system is disarmed
		// again
		derr := rs.DisableRescue(ctx, m)
		if derr != nil {
			derr = fmt.Errorf("account %s: disarming the rescue system again: %w", m.Account, derr)
		} else {
			cp.Rescue.Armed = false
		}
		what := "the rescue system was disarmed, nothing was reset"
		switch {
		case info.Reboots || info.Ready:
			what = fmt.Sprintf("the provider rebooted %s into its rescue system as it armed it, and the rescue system was disarmed again, which at some providers reboots it once more", m.Name)
			cp.Rescue.Down = false
		case cp.Rescue.shut():
			what += ", and the system of " + m.Name + " is shut down"
		}
		cp.Restart()
		return false, errors.Join(fmt.Errorf("%w: %s; %s", ErrNoHostKey, e.noReportedKeys(), what), derr, e.record(ctx, cp))
	}
	if e.keeps && !cp.Rescue.Down && (info.Reboots || info.Ready) {
		cp.Restart()
		return false, errors.Join(&worded{fmt.Sprintf("the provider rebooted %s into its rescue system as it armed it, before the system that ran there was shut down (provider type %s does not say so beforehand: provider.RescueRebooter). Nothing was written", m.Name, m.Provider), []error{ErrRefused}}, e.record(ctx, cp))
	}
	if info.Reboots || info.Ready {
		e.say(step, "The provider reboots %s into its rescue system itself.", m.Name)
		if info.Ready {
			// it rebooted and answers already: there is no going down to see
			cp.Rescue.WasUp = false
		}
		cp.Phase, cp.Started = PhaseWait, true
		return info.Reboots && !info.Ready, e.record(ctx, cp)
	}
	cp.Phase, cp.Started = PhaseReset, false
	if e.keeps && !cp.Rescue.Down {
		cp.Phase = PhaseShutdown
	}
	return false, e.record(ctx, cp)
}

// lookBefore notes the host key of the system that runs, which the reset
// ends, and whether it answers; a new Rescue takes over what an earlier
// arm of this checkpoint left. A server that was shut down for that one
// needs no shutdown again where nothing answers still.
func (e *RescueEntry) lookBefore(ctx context.Context, cp *Checkpoint) error {
	var was Rescue
	if cp.Rescue != nil {
		was = *cp.Rescue
	}
	key := e.scanHostKey(ctx, e.address(), e.runningPort(), hostKeyPreference)
	cp.Rescue = &Rescue{WasUp: key != nil || e.answers(ctx, e.address(), e.runningPort()), RegisteredKeys: was.RegisteredKeys, Armed: was.Armed, EarlierHostKeys: was.EarlierHostKeys}
	if key != nil && keepable(key) {
		cp.runs(hostKeyLine(key))
	}
	if !e.keeps || !was.Down {
		return nil
	}
	w := e.Waits.withDefaults()
	e.say(StepEnterProviderRescue, "%s was shut down; looking whether it is down still (up to %s).", e.Machine.Name, fmtWait(w.Down))
	st, _, err := e.lookAgain(ctx, cp, w, w.Down)
	cp.Rescue.Down = err != nil || st == stateDown
	cp.Rescue.Halted = cp.Rescue.Down && was.Halted
	return err
}

// runs notes the host key, at line, of the system that the server runs now.
// The one before stays in EarlierHostKeys.
func (cp *Checkpoint) runs(line string) {
	if line != cp.HostKeys.Running {
		cp.Rescue.earlier(cp.HostKeys.Running)
	}
	cp.HostKeys.Running = line
}

// maxEarlierHostKeys is how many EarlierHostKeys a checkpoint holds.
const maxEarlierHostKeys = 8

// earlier adds the host key at line to EarlierHostKeys. The first ones stay:
// each start of a rescue system brings another one, and the server's own
// comes before them.
func (r *Rescue) earlier(line string) {
	key, err := parseHostKey(line)
	if err != nil || len(r.EarlierHostKeys) >= maxEarlierHostKeys {
		return
	}
	if fp := ssh.FingerprintSHA256(key); !slices.Contains(r.EarlierHostKeys, fp) {
		r.EarlierHostKeys = append(r.EarlierHostKeys, fp)
	}
}

// shut says that the server's system took the command to shut down, and is
// down. Down alone may be a server that was off, or in UMP's rescue system.
func (r *Rescue) shut() bool { return r.Down && r.Halted }

// providerFailed is the error of a call to the provider. Where the server's
// system is shut down it says so, for the server may stay down.
func (e *RescueEntry) providerFailed(shut bool, what string, err error) error {
	if shut {
		return fmt.Errorf("account %s: the system of %s is shut down, and %s failed: %w", e.Machine.Account, e.Machine.Name, what, err)
	}
	return fmt.Errorf("account %s: %w", e.Machine.Account, err)
}

// noReportedKeys says why the host key of the provider's rescue system
// cannot be checked, where providerHostKeys gave no check.
func (e *RescueEntry) noReportedKeys() string {
	m := e.Machine
	if e.reportsRescueHostKeys() {
		return fmt.Sprintf("provider type %s reports the host keys of its rescue systems, and reported none for the rescue system of %s, so its key cannot be checked (RescueHostKey is not taken in their place)", m.Provider, m.Name)
	}
	return fmt.Sprintf("provider type %s reported no host keys for the rescue system of %s, and %s has no RescueHostKey to check one with", m.Provider, m.Name, e.subject())
}

// reset resets the server into the armed rescue system (PhaseReset)
// and says whether it sent the reset: not when the provider rebooted
// it itself, nor when an earlier run may have sent it (Started). Then
// PhaseWait.
func (e *RescueEntry) reset(ctx context.Context, cp *Checkpoint, pw provider.Power) (bool, error) {
	const step = StepEnterProviderRescue
	m := e.Machine
	sent := false
	if cp.Started {
		e.say(step, "An earlier run may have reset %s already; the reset is not sent again.", m.Name)
	} else {
		if err := e.started(ctx, cp); err != nil {
			return false, err
		}
		e.say(step, "Resetting %s into the provider's rescue system.", m.Name)
		if err := pw.Reboot(ctx, m, provider.RebootHard); err != nil {
			if !errors.Is(err, provider.ErrActionAccepted) {
				was := "is armed"
				if cp.Rescue != nil && cp.Rescue.Down {
					was = "is armed and the system of " + m.Name + " is shut down"
				}
				err = fmt.Errorf("account %s: the rescue system %s, but the reset failed: %w", m.Account, was, err)
				if refused(err) {
					// the provider refused it: nothing was reset
					cp.Started = false
					err = errors.Join(err, e.record(ctx, cp))
				}
				return false, err
			}
			e.say(step, "The provider accepted the reset of %s, but following it failed (%v); waiting for the rescue system all the same.", m.Name, err)
		}
		sent = true
	}
	cp.Phase, cp.Started = PhaseWait, true
	return sent, e.record(ctx, cp)
}

// refused says whether a provider's error is its refusal, which leaves
// the server as it was: an answer of the API with an error status, a
// client error (4xx: a rate limit, a token that may only read, a
// conflict) or a server error (5xx: the provider's own failure, such as
// Robot's 500 for a reset that failed, or 503 for a service that could
// not take it). A request that got no answer, an answer of success that
// did not read (2xx) and a gateway's error (502, 504) are none: the
// request may have been carried out.
func refused(err error) bool {
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || errors.Is(err, provider.ErrActionAccepted) {
		return false
	}
	return apiErr.Status >= 400 && apiErr.Status != http.StatusBadGateway && apiErr.Status != http.StatusGatewayTimeout
}

// onDiskError is the error of a system that answers in the place of the
// provider's rescue system and runs from a disk: name is what it calls
// itself, on what its / is on. asked is the error of the question whether
// the provider runs its rescue system from a disk (ownDisk): it is not known
// then whether the system is the server's own.
type onDiskError struct {
	name, on string
	asked    error
}

func newOnDisk(a RootAnswer, asked error) *onDiskError {
	return &onDiskError{name: nonEmpty(a.System, "unknown system"), on: a.On, asked: asked}
}

// told is what a system says of itself as a message shows it.
func told(s string) string { return strings.TrimSpace(clip(strings.Map(shown, s), maxField)) }

func (e *onDiskError) Error() string {
	s := fmt.Sprintf("the system that answers (%s) runs from a disk (%s), as the server's own does, and a rescue system does not", e.name, e.on)
	if e.asked != nil {
		s += "; " + e.asked.Error()
	}
	return s
}

func (e *onDiskError) Unwrap() error { return e.asked }

func (e *onDiskError) Is(target error) bool {
	if e.asked != nil {
		return target == ErrNoAnswer
	}
	return target == ErrOwnSystem
}

// lastAnswer is what a wait knows of the system that answers in the place of
// the awaited one: that it runs from a disk, that it is one from before, or
// what else it is. A later try that only fails or runs out of time says
// nothing against that, so that the end of the wait can still say it, nor does
// a system that cannot tell any more what it runs from (onDisk). A later
// answer replaces it. And it holds for that system alone, which is gone once
// it went down. The wait tells that by the connections, which the server
// refuses then or does not take within a try (sightOf), and by the host key:
// another system shows another one.
type lastAnswer struct {
	mu  sync.Mutex // (a host key is checked in a goroutine of the connection)
	key string     // the host key that was shown last
	err error
}

// is takes in the answer of the system that let the last try in, and returns
// it. Without err the system is no longer known for another one.
func (l *lastAnswer) is(err error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.err = err
	return err
}

// or returns the answer, and err, what came of the last try, where there is
// none.
func (l *lastAnswer) or(err error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return l.err
	}
	return err
}

// onDisk is the answer where the system that let the last try in is known for
// one that runs from a disk, else nil.
func (l *lastAnswer) onDisk() *onDiskError {
	var e *onDiskError
	errors.As(l.or(nil), &e)
	return e
}

// dial is the dialer of a try to the server at addr.
func (l *lastAnswer) dial(dial dialer, addr string) dialer {
	return func(ctx context.Context, network, to string) (net.Conn, error) {
		conn, err := dial(ctx, network, to)
		if s := sightOf(err, addr); s == sightSilent || s == sightRefused {
			l.is(nil)
		}
		return conn, err
	}
}

// check is the host key check of a try.
func (l *lastAnswer) check(check ssh.HostKeyCallback) ssh.HostKeyCallback {
	return func(host string, remote net.Addr, key ssh.PublicKey) error {
		err := check(host, remote, key)
		l.mu.Lock()
		defer l.mu.Unlock()
		if k := string(key.Marshal()); k != l.key {
			l.key, l.err = k, nil
		}
		if errors.As(err, new(*errGoneSystem)) || errors.Is(err, errOtherHostKey) || errors.Is(err, iprov.ErrHostKeyMismatch) {
			l.err = err
		}
		return err
	}
}

// ownDisk asks the provider whether the server runs now a rescue system that
// runs from a disk of its own (provider.DiskRescue: OVHcloud's instances).
// Such a system looks like the server's own from inside. A provider that has
// none is not asked.
func (e *RescueEntry) ownDisk(ctx context.Context) (bool, error) {
	dr, ok := e.Provider.(iprov.DiskRescue)
	if !ok {
		return false, nil
	}
	on, err := dr.InDiskRescue(ctx, e.Machine)
	if err != nil {
		return false, fmt.Errorf("account %s: whether %s runs the provider's rescue system cannot be told: %w", e.Machine.Account, e.Machine.Name, err)
	}
	return on, nil
}

// awaitRescue waits for the provider's rescue system (PhaseWait): until
// the system that ran before is down where the reset was sent now, then
// until the rescue system lets root in, with its host key checked. Then
// the step then.
//
// A host key that RescueHostKey takes says nothing of the system that shows
// it, and the reset may have started the server's own one from its disks,
// whose file systems are mounted. So the system is asked what its / is on
// before its key is pinned. One that runs from a disk is not the rescue
// system: it may be the one from before the reset, which has yet to go down,
// so the wait goes on to its end, which names it unless it went down since
// (lastAnswer). One that cannot tell is taken, for it may well be the rescue
// system, and Progress says so where nothing else proved its key; but not one
// that said before that it runs from a disk.
func (e *RescueEntry) awaitRescue(ctx context.Context, cp *Checkpoint, sent bool, then Step) error {
	const step = StepEnterProviderRescue
	m := e.Machine
	w := e.Waits.withDefaults()
	check, algorithms := e.providerHostKeys(cp.Rescue)
	if check == nil {
		return fmt.Errorf("%w: %s", ErrNoHostKey, e.noReportedKeys())
	}
	var earlier Rescue // (without the fingerprints of the one that is awaited)
	if cp.Rescue != nil {
		earlier.EarlierHostKeys = cp.Rescue.EarlierHostKeys
	}
	check = refusing(map[string]string{sysRunning: cp.HostKeys.Running}, &earlier, check)
	if sent && cp.Rescue != nil && cp.Rescue.WasUp {
		if err := e.waitDown(ctx, step, cp.Address, e.runningPort(), w); err != nil {
			return err
		}
	}
	e.say(step, "Waiting for the provider's rescue system of %s on %s (up to %s).", m.Name, cp.Address, fmtWait(w.Rescue))
	start := clock()
	deadline := start.Add(w.Rescue)
	// own: the provider said that its rescue system runs, from a disk of its
	// own. Only a system that answers after that is the rescue system: the
	// answer before may have been the last one of the server's own.
	own := false
	proved := cp.Rescue != nil && len(cp.Rescue.HostKeyFingerprints) > 0
	said := ""
	var last lastAnswer
	for {
		out, status, key, err := e.probe(ctx, deadline, cp.Address, cp.User, check, algorithms, rescueProbe, &last)
		if key != nil {
			// it let the entry in
			var uid string
			var a RootAnswer
			uid, a, err = readRoot(out, status, err)
			if od := last.onDisk(); err == nil && a.Place == RootUnknown && od != nil {
				a.Place, a.On, a.System = RootOnDisk, od.on, od.name
			}
			switch {
			case err != nil:
				// tried again
				err = fmt.Errorf("%w: %w", ErrNoAnswer, err)
			case a.Kernel == "FreeBSD":
				return fmt.Errorf("%w: %w", ErrLookAtServer, &worded{fmt.Sprintf("after the reset FreeBSD answers at %s, not the provider's rescue system: %s started from its disks again; look at it at its provider, then start over", cp.Address, m.Name), []error{ErrOwnSystem}})
			case a.Place == RootOnDisk && !own:
				var asked error
				if own, asked = e.ownDisk(ctx); own {
					last.is(nil)
					continue
				}
				od := newOnDisk(a, asked)
				if od.on != said && ctx.Err() == nil {
					said = od.on
					e.say(step, "The system that answers at %s (%s) runs from a disk (%s), so it is not taken for the provider's rescue system: its host key is not pinned, and nothing is changed there. Waiting on.", cp.Address, od.name, od.on)
				}
				err = last.is(od)
			case uid != "0":
				return fmt.Errorf("the provider's rescue system of %s lets %s in as %s, who is not root", m.Name, e.subject(), cp.User)
			default:
				if a.Place == RootUnknown && !proved {
					e.say(step, "Warning: whether the system that answers at %s runs from a disk, as the server's own does, cannot be told (%s), and the provider reported no host key of its rescue system: it is taken for the rescue system because its host key %s was accepted. Compare that key with the one on the server's console at its provider to be sure.", cp.Address, a.On, ssh.FingerprintSHA256(key))
				}
				cp.HostKeys.Rescue = hostKeyLine(key)
				e.say(step, "The provider's rescue system of %s answers after %s (%s); its host key %s is pinned.", m.Name, clock().Sub(start).Round(time.Second), nonEmpty(a.System, "unknown system"), ssh.FingerprintSHA256(key))
				return e.next(ctx, cp, then)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if clock().After(deadline) {
			err = last.or(err)
			if errors.As(err, new(*errGoneSystem)) {
				return fmt.Errorf("%w: %w: %s still runs the system it ran before after %s: the reset may not have gone out; look at the server, then start over, which arms the rescue system and resets the server again: %w", ErrWaited, ErrLookAtServer, m.Name, fmtWait(w.Rescue), err)
			}
			if errors.As(err, new(*onDiskError)) {
				return fmt.Errorf("%w: %w: after %s no rescue system of the provider answers at %s, and a system that runs from a disk does: %s may have started from its disks again. Its host key was not pinned and nothing was changed there: look at the server at its provider (its console), then start over, which arms the rescue system and resets the server again: %w", ErrWaited, ErrLookAtServer, fmtWait(w.Rescue), cp.Address, m.Name, err)
			}
			if cp.Rescue != nil && cp.Rescue.Down && !e.answers(ctx, cp.Address, sshPort) {
				return fmt.Errorf("%w: %w: %s was shut down for the reset, and nothing answers there after %s: the reset may not have gone out; look at the server, then start over, which arms the rescue system and resets the server again: %w", ErrWaited, ErrLookAtServer, m.Name, fmtWait(w.Rescue), err)
			}
			return fmt.Errorf("%w: the provider's rescue system of %s did not let %s in as %s within %s: %w", ErrWaited, m.Name, e.subject(), cp.User, fmtWait(w.Rescue), err)
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
}

// maxTry is how much a server may send in one try of a wait: a login and
// the few lines that a probe asks for. A server that breaks the protocol can
// leave behind what it sent, and a wait has hundreds of tries.
const maxTry = 512 << 10

// probe logs in to addr as user with the host key check and runs
// command there, the whole bounded as one try of a wait that ends at
// deadline (tryTimeout): what the command wrote, its status and the
// host key the server showed, which is nil when the login failed; err is
// the login's or the command's. last learns of the system from it.
func (e *RescueEntry) probe(ctx context.Context, deadline time.Time, addr, user string, check ssh.HostKeyCallback, algorithms []string, command string, last *lastAnswer) (string, int, ssh.PublicKey, error) {
	ctx, cancel := context.WithTimeout(ctx, tryTimeout(deadline))
	defer cancel()
	try := *e
	dial := last.dial(e.dialer(), addr)
	try.Dial = func(ctx context.Context, network, to string) (net.Conn, error) {
		conn, err := dial(ctx, network, to)
		if err != nil {
			return nil, err
		}
		return sshconn.Bounded(conn, maxTry), nil
	}
	c, err := try.dial(ctx, addr, sshPort, user, last.check(check), algorithms)
	if err != nil {
		return "", -1, nil, err
	}
	defer c.Close()
	out, status, err := c.Output(ctx, command)
	return out, status, c.HostKey(), err
}

// waitDown waits until the SSH port of addr takes no connection, w.Down
// at most: a system that answered before a reset may answer for a
// moment after. A system that answers longer is told apart by its host
// key.
func (e *RescueEntry) waitDown(ctx context.Context, step Step, addr string, port int, w Waits) error {
	e.say(step, "Waiting for SSH on %s to go down (up to %s).", addr, fmtWait(w.Down))
	deadline := time.Now().Add(w.Down)
	for e.answers(ctx, addr, port) {
		if time.Now().After(deadline) {
			e.say(step, "SSH on %s still answers after %s; its host key tells the systems apart.", addr, fmtWait(w.Down))
			return nil
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// keys are the public keys for the rescue systems: the signers' public
// halves first, which the entry gets in with, as the CLI puts UMP's own
// key first (a provider that takes one key, OVHcloud's dedicated
// servers, takes the first), then Keys, each once. A signer's key that
// is among Keys keeps the name Keys gives it.
func (e *RescueEntry) keys() []provider.PublicKey {
	return rescueSystemKeys(e.Signers, e.Keys)
}

// address is where the server answers before the entry, as ump reaches
// it: its IPv4, else its IPv6.
func (e *RescueEntry) address() string {
	if e.Machine.IPv4 != "" {
		return e.Machine.IPv4
	}
	return e.Machine.IPv6
}

// runningPort is the SSH port of the system the server runs before the
// entry: RunningPort, 22 when zero.
func (e *RescueEntry) runningPort() int {
	if e.RunningPort != 0 {
		return e.RunningPort
	}
	return sshPort
}

// say reports a message of the entry's own.
func (e *RescueEntry) say(step Step, format string, args ...any) {
	if e.Progress != nil {
		e.Progress(step, fmt.Sprintf(format, args...))
	}
}

// record records the checkpoint; one larger than MaxCheckpointSize is
// refused.
func (e *RescueEntry) record(ctx context.Context, cp *Checkpoint) error {
	if e.Record == nil {
		return nil
	}
	if data, err := json.Marshal(cp); err != nil {
		return fmt.Errorf("recording the checkpoint: %w", err)
	} else if len(data) > MaxCheckpointSize {
		return fmt.Errorf("recording the checkpoint: it takes %d bytes, more than MaxCheckpointSize (%d)", len(data), MaxCheckpointSize)
	}
	if err := e.Record(ctx, *cp); err != nil {
		return fmt.Errorf("recording the checkpoint: %w", err)
	}
	return nil
}

// next moves the checkpoint to the next step and records it.
func (e *RescueEntry) next(ctx context.Context, cp *Checkpoint, step Step) error {
	cp.to(step)
	return e.record(ctx, cp)
}

// started records that the step's side effect is about to happen.
func (e *RescueEntry) started(ctx context.Context, cp *Checkpoint) error {
	cp.Started = true
	return e.record(ctx, cp)
}

// dial logs in to the server at addr and port as user with the signers,
// asking for a host key of the algorithms given, else in the order of
// hostKeyPreference.
func (e *RescueEntry) dial(ctx context.Context, addr string, port int, user string, check ssh.HostKeyCallback, algorithms []string) (*Client, error) {
	if len(algorithms) == 0 {
		algorithms = hostKeyPreference
	}
	return Dial(ctx, Target{
		Address:           hostPort(addr, port),
		User:              user,
		Signers:           e.Signers,
		HostKeyCallback:   check,
		HostKeyAlgorithms: algorithms,
		Dial:              e.Dial,
	})
}

// answers reports whether the port of addr takes a connection.
func (e *RescueEntry) answers(ctx context.Context, addr string, port int) bool {
	return e.knock(ctx, addr, port) == nil
}

// knock connects to the port of addr and hangs up: nil when it took the
// connection.
func (e *RescueEntry) knock(ctx context.Context, addr string, port int) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := e.dialer()(ctx, "tcp", hostPort(addr, port))
	if err != nil {
		return err
	}
	sshconn.Soon(func() { conn.Close() }) // (a jump host may not answer)
	return nil
}

// dialer opens a TCP connection, as the Dial of an entry does.
type dialer = func(ctx context.Context, network, addr string) (net.Conn, error)

// dialer is Dial, or a net.Dialer.
func (e *RescueEntry) dialer() dialer {
	if e.Dial != nil {
		return e.Dial
	}
	return new(net.Dialer).DialContext
}

// scanHostKey reads the host key the server at addr and port shows,
// without logging in, asking for the algorithms given in their order;
// nil when nothing answers.
func (e *RescueEntry) scanHostKey(ctx context.Context, addr string, port int, algorithms []string) ssh.PublicKey {
	var key ssh.PublicKey
	_, err := Dial(ctx, Target{
		Address: hostPort(addr, port),
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			key = k
			return errScanned
		},
		HostKeyAlgorithms: algorithms,
		Timeout:           5 * time.Second,
		Dial:              e.Dial,
	})
	if !errors.Is(err, errScanned) {
		return nil
	}
	return key
}

// providerHostKeys is the check of the provider's rescue system's host
// key: against the fingerprints it reported, else RescueHostKey where
// the provider reports none at all; nil when there is neither, and when
// a provider that reports them reported none for this rescue system
// (RescueHostKey is not asked in its place).
func (e *RescueEntry) providerHostKeys(r *Rescue) (ssh.HostKeyCallback, []string) {
	if r != nil && len(r.HostKeyFingerprints) > 0 {
		return iprov.HostKeyCallback(r.HostKeyFingerprints), iprov.HostKeyAlgorithms(r.HostKeyFingerprints)
	}
	if e.reportsRescueHostKeys() {
		return nil, nil
	}
	return e.RescueHostKey, nil
}

// reportsRescueHostKeys says whether the provider reports the host keys
// of the machine's rescue system (provider.RescueHostKeyReporter).
func (e *RescueEntry) reportsRescueHostKeys() bool {
	hr, ok := e.Provider.(iprov.RescueHostKeyReporter)
	return ok && hr.ReportsRescueHostKeys(e.Machine)
}
