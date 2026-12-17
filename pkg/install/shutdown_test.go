// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
)

// notReset checks that the server was not shut down for good and not reset:
// the rescue system is not armed, the step starts over, and the error is a
// refusal.
func (r *rig) notReset(cp Checkpoint, err error, want string) {
	r.t.Helper()
	if !errors.Is(err, ErrRefused) || errors.Is(err, ErrFailed) || err.Error() != want {
		r.t.Errorf("the error: %v\nnot: %s", err, want)
	}
	if r.count("reset") != 0 || r.count("entry") != 0 || r.count("install") != 0 || r.m.Armed() {
		r.t.Errorf("the side effects: %s, armed %v", r.effects(), r.m.Armed())
	}
	if last := r.last(); last.Step != StepEnterProviderRescue || last.Phase != "" || last.Started || last.Rescue == nil || last.Rescue.Armed || last.MayHaveWritten() || cp.Phase != "" || cp.Started {
		r.t.Errorf("the last record: %+v, %+v", last, last.Rescue)
	}
	r.check(err)
}

// TestShutdownHangs: a system that does not go down is not reset, and the
// rescue system is disarmed. Once somebody switched it off it needs no
// shutdown.
func TestShutdownHangs(t *testing.T) {
	if w := (Waits{Poll: time.Millisecond}).withDefaults(); inWords(w.Shutdown) != "5 minutes" || w.Quiet != 10*time.Second {
		t.Errorf("a shutdown may take %s, and is over after %s of silence", w.Shutdown, w.Quiet)
	}
	for d, want := range map[time.Duration]string{time.Minute: "1 minute", 10 * time.Minute: "10 minutes", 90 * time.Second: "1m30s", 0: fmtWait(0)} {
		if got := inWords(d); got != want {
			t.Errorf("%s in words: %s", d, got)
		}
	}
	r := newKeepRig(t, installtest.Options{ShutdownTime: -1})
	r.in.Waits.Shutdown = 200 * time.Millisecond
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	r.notReset(cp, err, "db-01 did not shut down within "+fmtWait(200*time.Millisecond)+". Nothing was written and it was not reset: stop what hangs there, or choose another way")
	if got := r.effects(); got != "arm,shutdown,disarm" {
		t.Errorf("the side effects: %s", got)
	}

	r.m.PowerOff()
	if err := Run(context.Background(), r.in, &cp); err != nil {
		t.Fatalf("switched off: %v\n%s", err, r.lines())
	}
	if got := r.effects(); got != "arm,shutdown,disarm,power-off,arm,reset,entry,install,reboot" {
		t.Errorf("the side effects: %s", got)
	}
	r.check()
}

// TestShutdownNotLetIn: a running system that does not let the installation
// in as somebody who can shut it down is not reset.
func TestShutdownNotLetIn(t *testing.T) {
	probe := func(answer string) func(c *installtest.Command) (int, bool) {
		return func(c *installtest.Command) (int, bool) {
			if c.System != installtest.SystemRunning || c.Line != iinst.DirectProbe {
				return 0, false
			}
			io.WriteString(c.Stdout, answer)
			return 0, true
		}
	}
	const hint = "). Nothing was written and it was not reset: let the installation in there, switch it off yourself, or choose another way"
	for _, c := range []struct {
		name   string
		change func(r *rig)
		is     error
		want   string
	}{
		{"a key that it does not know", func(r *rig) {
			key := newSigner(r.t)
			r.in.Signers, r.in.Keys = []ssh.Signer{key}, nil
			r.in.Spec.Users[0].Keys = []string{hostKeyLine(key.PublicKey())}
		}, ErrAuth, ""},
		{"a user without sudo", func(r *rig) {
			r.in.RunningUser = "admin"
			r.in.RunningPort = 2222
			r.m.Configure(func(o *installtest.Options) { o.RunningPort, o.Exec = 2222, probe("1000\n\nLinux\n") })
			r.m.Allow(installtest.SystemRunning, "admin", r.key.PublicKey())
		}, errNotRoot, "admin is not root, and no sudo that asks no password"},
		{"somebody who does not say who it is", func(r *rig) {
			r.m.Configure(func(o *installtest.Options) { o.Exec = probe("This account is closed.\n") })
		}, nil, "it did not say who logged in (exit status 0)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			c.change(r)
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(context.Background(), r.in, &cp)
			if err == nil || c.is != nil && !errors.Is(err, c.is) || !strings.HasPrefix(err.Error(), "db-01 could not be shut down: its system does not let the installation in to do it (") || !strings.Contains(err.Error(), c.want) || !strings.HasSuffix(err.Error(), hint) {
				t.Fatalf("%v", err)
			}
			r.notReset(cp, err, err.Error())
			if got := r.effects(); got != "arm,disarm" {
				t.Errorf("the side effects: %s", got)
			}
		})
	}
}

// TestShutdownOtherSystem: the system that answers after the arm is not the
// one that answered before it: nobody logs in there.
func TestShutdownOtherSystem(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	other, err := installtest.Start(installtest.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
	r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if r.count("arm") > 0 {
			return other.Dial(ctx, network, addr)
		}
		return r.m.Dial(ctx, network, addr)
	}
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err = Run(context.Background(), r.in, &cp); !errors.Is(err, errOtherHostKey) {
		t.Errorf("%v", err)
	}
	r.notReset(cp, err, err.Error())
	if n := other.Count("shutdown"); n != 0 {
		t.Error("another server was shut down")
	}
}

// TestShutdownFails: the command that shuts the system down fails.
func TestShutdownFails(t *testing.T) {
	r := newKeepRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		if c.Line != iinst.HaltCommand(false, false) {
			return 0, false
		}
		fmt.Fprintln(c.Stderr, "Failed to halt system via logind: There's already a shutdown in progress")
		return 1, true
	}})
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	r.notReset(cp, err, "the shutdown of db-01 failed (exit status 1: Failed to halt system via logind: There's already a shutdown in progress). Nothing was written and it was not reset: look at it there, or choose another way")
}

// TestShutdownNotNeeded: a server that is off, and the ways that do not
// keep the data.
func TestShutdownNotNeeded(t *testing.T) {
	r := newKeepRig(t, installtest.Options{Off: true})
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != "arm,reset,entry,install,reboot" || !strings.Contains(r.lines(), "db-01 is off: there is no system to shut down.") {
		t.Errorf("a server that is off: %v, %s", err, r.effects())
	}
	r.check()

	r = newKeepRig(t, installtest.Options{})
	r.in.Disks = decided(t, r.m, nil)
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != "arm,reset,entry,install,reboot" {
		t.Errorf("another way: %v, %s", err, r.effects())
	}
	r.check()
}

// TestShutdownSilent: a server that has its power on and does not answer is
// not reset: nobody knows what it does.
func TestShutdownSilent(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	var silent atomic.Bool
	silent.Store(true)
	r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if silent.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("i/o timeout")}
		}
		return r.m.Dial(ctx, network, addr)
	}
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	if err == nil || !strings.Contains(err.Error(), "does not let the installation in to do it (") {
		t.Fatalf("%v", err)
	}
	r.notReset(cp, err, err.Error())

	// its provider does not say whether it is on: asked again later
	down := errors.New("the provider is away")
	r.p.Fail("PowerState", down)
	err = Run(context.Background(), r.in, &cp)
	if !errors.Is(err, down) || errors.Is(err, ErrRefused) || cp.Phase != PhaseShutdown || cp.Started || r.count("reset") != 0 {
		t.Errorf("no word about the power: %v, %+v", err, cp)
	}
	silent.Store(false)
	if err := Run(context.Background(), r.in, &cp); err != nil || r.count("shutdown") != 1 {
		t.Errorf("it answers again: %v, %s", err, r.effects())
	}
	r.check()
}

// wrapped is a provider behind a program's own, which passes these
// interfaces on and does not know provider.RescueRebooter.
type wrapped struct{ passedOn }

type passedOn interface {
	provider.Rescue
	provider.Power
	provider.RescueHostKeyReporter
}

// TestShutdownBeforeTheArm: where the provider reboots the server as it arms
// its rescue system, the shutdown comes before the arm.
func TestShutdownBeforeTheArm(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	r.p.ArmReboots = true
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnterProviderRescue(context.Background(), r.in, &cp); err != nil || r.effects() != "shutdown,arm,reset" || slices.Contains(r.p.Calls(), "Reboot") {
		t.Errorf("%v, %s, %q\n%s", err, r.effects(), r.p.Calls(), r.lines())
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.entered() != "shutdown,arm,reset,entry" {
		t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
	}
	r.check()

	// it hangs: nothing is armed
	r = newKeepRig(t, installtest.Options{ShutdownTime: -1})
	r.p.ArmReboots, r.in.Waits.Shutdown = true, 100*time.Millisecond
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	if err = Run(context.Background(), r.in, &cp); !errors.Is(err, ErrRefused) || r.effects() != "shutdown" {
		t.Errorf("it hangs: %v, %s", err, r.effects())
	}
	r.check(err)

	// the provider does not say that it reboots: nothing is written
	r = newKeepRig(t, installtest.Options{})
	r.p.ArmReboots = true
	r.in.Provider = wrapped{r.p}
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "before the system that ran there was shut down (provider type installtest does not say so beforehand: provider.RescueRebooter). Nothing was written") || cp.Step != StepEnterProviderRescue || cp.MayHaveWritten() || r.count("install") != 0 {
		t.Errorf("no word about the reboot: %v, %s", err, r.effects())
	}
	r.check(err)
}

// rescueOn is a rig whose provider keeps a server in its rescue system until
// that is switched off, as OVHcloud its instances, after an installation
// that ended in UMP's rescue system as how says.
func rescueOn(t *testing.T, how installtest.Outcome) (*rig, Checkpoint) {
	t.Helper()
	r := newKeepRig(t, installtest.Options{Install: how})
	r.p.ArmReboots, r.p.Report = true, installtest.ReportNothing
	r.in.RescueHostKey = ssh.InsecureIgnoreHostKey()
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err == nil || r.m.System() != installtest.SystemImage {
		t.Fatalf("the first installation: %v, %s", err, r.m.System())
	}
	if on, err := r.p.RescueEnabled(context.Background(), r.in.Machine); err != nil || !on {
		t.Fatalf("the provider's rescue system is off: %v", err)
	}
	r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
	return r, cp
}

// TestShutdownRescueOn: a new installation finds the server in the rescue
// system of a provider that reboots it as it switches that on and off. The
// old system runs once it is off, and is shut down before the arm.
func TestShutdownRescueOn(t *testing.T) {
	const first, twice = "shutdown,arm,reset,entry", ",reset,shutdown,arm,reset,entry,install"
	busy := &provider.APIError{Provider: "installtest", Status: 409, Message: "the instance is busy"}
	for _, c := range []struct {
		name  string
		opts  func(o *installtest.Options)
		fail  string // the method that fails once
		err   error
		phase string // where the step is then
	}{
		{name: "at once"},
		{name: "the old system starts slowly", opts: func(o *installtest.Options) { o.BootTime, o.BootDials = 700*time.Millisecond, 1<<20 }},
		{name: "the arm is refused as long as the server is busy", fail: "EnableRescue", err: busy, phase: PhaseArm},
		{name: "switching it off is refused", fail: "DisableRescue", err: busy, phase: PhaseArm},
		{name: "nobody knows whether it was switched off", fail: "DisableRescue", err: fmt.Errorf("no answer: %w", provider.ErrActionAccepted)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := rescueOn(t, installtest.Refuse)
			if c.opts != nil {
				r.m.Configure(c.opts)
			}
			before := r.volumes()
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			if c.fail != "" {
				r.p.Fail(c.fail, c.err)
				if err := Run(context.Background(), r.in, &cp); !errors.Is(err, c.err) || errors.Is(err, ErrRefused) || cp.Step != StepEnterProviderRescue || cp.Phase != c.phase || cp.Rescue.Down != (c.phase != "") {
					t.Fatalf("%v, %+v, %+v", err, cp, cp.Rescue)
				}
			}
			if err := Run(context.Background(), r.in, &cp); err != nil || !strings.HasPrefix(r.effects(), first+twice) || r.made(before) != allMade {
				t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
			}
			r.neverCut()
			r.check()
		})
	}
}

// TestShutdownRescueStaysOn: a provider that says it switched its rescue
// system off, and did not restart the server, or has it on still. What
// runs there has nothing to shut down, and what comes after it would be cut
// off by the arm.
func TestShutdownRescueStaysOn(t *testing.T) {
	r, _ := rescueOn(t, installtest.Refuse)
	r.in.Waits.Shutdown = 100 * time.Millisecond
	r.m.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrWaited) || !errors.Is(err, ErrLookAtServer) || errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "switched its rescue system of db-01 off, and db-01 still runs what it ran before after "+fmtWait(100*time.Millisecond)) {
		t.Errorf("%v", err)
	}
	if cp.Phase != "" || cp.Started || cp.Rescue.Down || cp.Rescue.Armed || r.count("arm") != 1 {
		t.Errorf("%+v, %+v, %s", cp, cp.Rescue, r.effects())
	}
	r.check(err)

	r, _ = rescueOn(t, installtest.Refuse)
	r.in.Provider = staysOn{r.p}
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrLookAtServer) || !strings.Contains(err.Error(), "the provider's rescue system of db-01 is on still after it was switched off") || cp.Phase != "" || cp.Started || r.count("arm") != 1 || r.count("reset") != 2 {
		t.Errorf("%v, %+v, %s", err, cp, r.effects())
	}
	r.check(err)
}

// staysOn is a provider that says that its rescue system is on, whatever was
// done.
type staysOn struct{ *installtest.Provider }

func (staysOn) RescueEnabled(context.Context, provider.Machine) (bool, error) { return true, nil }

// TestShutdownRescueOnHalfWritten: the same after an attempt that formatted
// the old root: no system comes up, and somebody has to switch the server
// off.
func TestShutdownRescueOnHalfWritten(t *testing.T) {
	r, failed := rescueOn(t, installtest.Fail)
	r.in.Waits.Shutdown, r.in.Half = 100*time.Millisecond, failed.Written()
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err = Run(context.Background(), r.in, &cp)
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "switch it off yourself") || r.count("arm") != 1 || r.count("shutdown") != 1 || cp.Rescue.Down {
			t.Fatalf("%v, %+v, %s", err, cp, r.effects())
		}
	}
	r.m.PowerOff()
	if err := Run(context.Background(), r.in, &cp); err != nil || !strings.HasPrefix(r.effects(), "shutdown,arm,reset,entry,install,reset,power-off,arm,reset,entry,install") {
		t.Errorf("switched off: %v, %s\n%s", err, r.effects(), r.lines())
	}
	r.check()
}

// TestShutdownCanceled: a caller that gives up while the server goes down
// finds it at the same phase, and goes on from there.
func TestShutdownCanceled(t *testing.T) {
	r := newKeepRig(t, installtest.Options{ShutdownTime: -1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.m.Configure(func(o *installtest.Options) {
		o.Effect = func(name string) {
			if name == "shutdown" {
				cancel()
			}
		}
	})
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, r.in, &cp); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRefused) {
		t.Errorf("%v", err)
	}
	if cp.Phase != PhaseShutdown || !cp.Started || !cp.Rescue.Armed || cp.Rescue.Down || r.effects() != "arm,shutdown" {
		t.Errorf("%+v, %+v, %s", cp, cp.Rescue, r.effects())
	}
	// it still hangs
	r.in.Waits.Shutdown = 100 * time.Millisecond
	again := cp
	rescue := *cp.Rescue
	again.Rescue = &rescue
	if err := Run(context.Background(), r.in, &again); !errors.Is(err, ErrRefused) || r.count("shutdown") != 1 || r.count("reset") != 0 {
		t.Errorf("it hangs: %v, %s", err, r.effects())
	}

	// a checkpoint at the phase without the arm
	cp.Rescue = nil
	if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("without the arm: %v", err)
	}
}

// The errors of a dial that got nowhere near the server.
var (
	errNoNetwork = &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ENETUNREACH}
	errJumpHost  = errors.New("the jump host: ssh: handshake failed: EOF")
)

// breakable makes the way to the server fail with the error that the
// returned function sets; nil mends it. Connections that are open end.
func (r *rig) breakable() func(error) {
	var mu sync.Mutex
	var broken error
	var conns []net.Conn
	dial := r.in.Dial
	r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		err := broken
		mu.Unlock()
		if err != nil {
			return nil, err
		}
		c, err := dial(ctx, network, addr)
		if err == nil {
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
		return c, err
	}
	return func(err error) {
		mu.Lock()
		defer mu.Unlock()
		if broken = err; err != nil {
			for _, c := range conns {
				c.Close()
			}
			conns = nil
		}
	}
}

// onRecord calls f after each record; the step gets its error.
func (r *rig) onRecord(f func(cp Checkpoint) error) {
	record := r.in.Record
	r.in.Record = func(ctx context.Context, cp Checkpoint) error {
		if err := record(ctx, cp); err != nil {
			return err
		}
		return f(cp)
	}
}

// startedAgain is a person who starts the server from its disks.
func (r *rig) startedAgain() {
	r.t.Helper()
	r.m.Disarm()
	r.m.PowerOff()
	r.m.PowerOn()
	for deadline := time.Now().Add(10 * time.Second); r.m.System() != installtest.SystemRunning; time.Sleep(5 * time.Millisecond) {
		if conn, err := r.m.Dial(context.Background(), "tcp", r.m.Address()+":22"); err == nil {
			conn.Close()
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("the old system does not start: %s", r.m.System())
		}
	}
}

// shutFirst checks that the old system, which runs, is shut down before
// anything restarts the server, after the side effects that were there.
func (r *rig) shutFirst(before int) {
	r.t.Helper()
	since := r.m.Effects()[before:]
	if down, reset := slices.Index(since, "shutdown"), slices.Index(since, "reset"); down < 0 || reset < down {
		r.t.Errorf("a system that runs was reset before it was shut down: %q, then %q", r.m.Effects()[:before], since)
	}
}

// entered are the side effects up to the jump into UMP's rescue system.
func (r *rig) entered() string {
	e := r.m.Effects()
	return strings.Join(e[:slices.Index(e, "entry")+1], ",")
}

// neverCut checks that no reset of this installation found the old system
// running: it runs at first, and after a start without an arm, until it is
// shut down or the server is switched off.
func (r *rig) neverCut() {
	r.t.Helper()
	runs, armed := true, false
	for i, e := range r.m.Effects() {
		switch e {
		case "arm", "disarm":
			armed = e == "arm"
		case "shutdown", "power-off":
			runs = false
		case "reset", "power-on":
			if runs && e == "reset" {
				r.t.Errorf("the reset at %d cut the old system off: %s", i, r.effects())
			}
			runs, armed = !armed, false
		case "install":
			return
		}
	}
}

// TestShutdownNoWay: a way to the server that fails says nothing about its
// system: as long as nobody can tell whether it took the command, or
// whether it is down, it is not reset, and the step goes on once there is a
// way again.
func TestShutdownNoWay(t *testing.T) {
	for name, way := range map[string]error{"no network": errNoNetwork, "no jump host": errJumpHost} {
		for at, opts := range map[string]installtest.Options{
			"before the command": {}, "after it": {}, "after it, and it hangs": {ShutdownTime: -1},
		} {
			t.Run(name+" "+at, func(t *testing.T) {
				r := newKeepRig(t, opts)
				r.in.Waits.Shutdown = 150 * time.Millisecond
				broken := r.breakable()
				if at == "before the command" {
					// the record is made, and the command goes nowhere
					var once sync.Once
					r.onRecord(func(cp Checkpoint) error {
						if cp.Phase == PhaseShutdown && cp.Started {
							once.Do(func() { broken(way) })
						}
						return nil
					})
				} else {
					r.m.Configure(func(o *installtest.Options) {
						o.Effect = func(effect string) {
							if effect == "shutdown" {
								broken(way)
							}
						}
					})
				}
				cp, err := Start(r.in)
				if err != nil {
					t.Fatal(err)
				}
				for range 2 {
					err = Run(context.Background(), r.in, &cp)
					if !errors.Is(err, ErrWaited) || errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "there is no way to it from here (") || cp.Phase != PhaseShutdown || !cp.Started || cp.Rescue.Down || r.count("reset") != 0 || !r.m.Armed() {
						t.Fatalf("%v, %+v, %s\n%s", err, cp, r.effects(), r.lines())
					}
				}

				broken(nil)
				r.in.Waits.Shutdown = 5 * time.Second
				if opts.ShutdownTime < 0 {
					r.in.Waits.Shutdown = 150 * time.Millisecond
				}
				before := len(r.m.Effects())
				err = Run(context.Background(), r.in, &cp)
				switch at {
				case "before the command":
					if err != nil || r.effects() != "arm,disarm,arm,shutdown,reset,entry,install,reboot" {
						t.Errorf("with a way again: %v, %s\n%s", err, r.effects(), r.lines())
					}
				case "after it":
					// it went down while nobody could see it
					r.notReset(cp, err, "db-01 does not answer any more, and nothing says that its system took the command to shut down. Nothing was written and it was not reset: look at it at its provider and switch it off yourself, or choose another way")
					r.m.PowerOff()
					if err := Run(context.Background(), r.in, &cp); err != nil || r.count("shutdown") != 1 {
						t.Errorf("switched off: %v, %s", err, r.m.Effects()[before:])
					}
				default:
					r.notReset(cp, err, "db-01 did not shut down within 150ms. Nothing was written and it was not reset: stop what hangs there, or choose another way")
				}
			})
		}
	}
}

// TestShutdownNoWayForAMoment: the same within one wait, whose way fails
// for longer than a system that is down has to be silent.
func TestShutdownNoWayForAMoment(t *testing.T) {
	timeout := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("no route to host")}
	for _, c := range []struct {
		name  string
		way   error
		hangs bool // else the command never arrives
	}{
		{"no network, and the system hangs", errNoNetwork, true},
		{"no jump host, and the system hangs", errJumpHost, true},
		{"nothing answers, and the command is lost", timeout, false},
		{"no network, and the command is lost", errNoNetwork, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{ShutdownTime: time.Duration(map[bool]int{true: -1}[c.hangs])})
			broken := r.breakable()
			var once sync.Once
			fail := func() {
				once.Do(func() {
					broken(c.way)
					time.AfterFunc(150*time.Millisecond, func() { broken(nil) })
				})
			}
			if c.hangs {
				r.in.Waits.Shutdown = 500 * time.Millisecond
				r.m.Configure(func(o *installtest.Options) { o.Effect = func(string) { fail() } })
			} else {
				r.onRecord(func(cp Checkpoint) error {
					if cp.Phase == PhaseShutdown && cp.Started {
						fail()
					}
					return nil
				})
			}
			r.m.Configure(func(o *installtest.Options) {
				if o.Effect != nil {
					effect := o.Effect
					o.Effect = func(name string) {
						if name == "shutdown" {
							effect(name)
						}
					}
				}
			})
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(context.Background(), r.in, &cp)
			if c.hangs {
				r.notReset(cp, err, "db-01 did not shut down within 500ms. Nothing was written and it was not reset: stop what hangs there, or choose another way")
			} else if err != nil || r.effects() != "arm,shutdown,reset,entry,install,reboot" {
				t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
			}
			r.check(err)
		})
	}
}

// TestShutdownStatusLost: the connection ends before the command's status
// comes. That its SSH server refuses connections then says that the system
// took it.
func TestShutdownStatusLost(t *testing.T) {
	r := newKeepRig(t, installtest.Options{ShutdownTime: 500 * time.Millisecond})
	broken := r.breakable()
	r.m.Configure(func(o *installtest.Options) {
		o.Effect = func(name string) {
			if name == "shutdown" {
				broken(errNoNetwork)
				broken(nil)
			}
		}
	})
	var halted []bool
	r.onRecord(func(cp Checkpoint) error {
		if cp.Phase == PhaseShutdown {
			halted = append(halted, cp.Rescue.Halted)
		}
		return nil
	})
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != "arm,shutdown,reset,entry,install,reboot" || !slices.Equal(halted, []bool{false, false, true}) {
		t.Errorf("%v, %s, %v\n%s", err, r.effects(), halted, r.lines())
	}
	r.check()
}

// TestShutdownStartedAgain: the provider refuses what restarts the server,
// or the program ends before it, and a person starts the old system again.
// It is shut down again before anything restarts the server.
func TestShutdownStartedAgain(t *testing.T) {
	refusal := &provider.APIError{Provider: "installtest", Status: 429, Message: "rate limit"}
	ended := errors.New("the program ends")
	for _, reboots := range []bool{false, true} {
		for _, at := range []string{"refused", "down", "halted"} {
			t.Run(fmt.Sprintf("%v/%s", reboots, at), func(t *testing.T) {
				r := newKeepRig(t, installtest.Options{})
				r.p.ArmReboots = reboots
				call, phase, ends := "Reboot", PhaseReset, true
				if reboots {
					call, phase = "EnableRescue", PhaseArm
				}
				switch at {
				case "refused":
					r.p.Fail(call, refusal)
				case "halted":
					phase = PhaseShutdown
				}
				r.onRecord(func(cp Checkpoint) error {
					if ends && at != "refused" && cp.Rescue != nil && (cp.Rescue.Down || cp.Rescue.Halted && at == "halted") {
						return ended
					}
					return nil
				})
				cp, err := Start(r.in)
				if err != nil {
					t.Fatal(err)
				}
				err = Run(context.Background(), r.in, &cp)
				saved := r.last()
				if err == nil || saved.Phase != phase || !saved.Rescue.Halted || saved.Rescue.Down != (at != "halted") || r.count("reset") != 0 {
					t.Fatalf("%v, %+v, %+v, %s", err, saved, saved.Rescue, r.effects())
				}
				ends = false

				r.startedAgain()
				before := len(r.m.Effects())
				if err := Run(context.Background(), r.in, &saved); err != nil || r.count("shutdown") != 2 {
					t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
				}
				r.shutFirst(before)
				r.check()

				// nobody started it: it is not shut down again
				r = newKeepRig(t, installtest.Options{})
				r.p.ArmReboots = reboots
				r.p.Fail(call, refusal)
				if cp, err = Start(r.in); err != nil {
					t.Fatal(err)
				}
				if err := Run(context.Background(), r.in, &cp); err == nil {
					t.Error("the provider refused nothing")
				}
				want := "arm,shutdown,reset,entry"
				if reboots {
					want = "shutdown,arm,reset,entry"
				}
				if err := Run(context.Background(), r.in, &cp); err != nil || r.entered() != want {
					t.Errorf("down still: %v, %s\n%s", err, r.effects(), r.lines())
				}
			})
		}
	}
}

// TestShutdownStartedIntoRescue: the person's start is the one that the
// rescue system was armed for: there is nothing to reset.
func TestShutdownStartedIntoRescue(t *testing.T) {
	for _, report := range []installtest.Report{installtest.ReportMD5, installtest.ReportNothing} {
		r := newKeepRig(t, installtest.Options{})
		r.p.Report = report
		r.in.RescueHostKey = ssh.InsecureIgnoreHostKey()
		r.p.Fail("Reboot", &provider.APIError{Provider: "installtest", Status: 429, Message: "rate limit"})
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		if err := Run(context.Background(), r.in, &cp); err == nil || cp.Phase != PhaseReset {
			t.Fatalf("%v, %+v", err, cp)
		}
		r.m.PowerOff()
		r.m.PowerOn()
		if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != "arm,shutdown,power-off,power-on,entry,install,reboot" {
			t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
		}
	}
}

// TestShutdownStillDown: before a server that was down is restarted, a way
// that fails for a moment does not count as silence, and the step keeps its
// place.
func TestShutdownStillDown(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	broken := r.breakable()
	r.p.Fail("Reboot", errors.New("no answer"))
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	r.in.Waits.Rescue = 200 * time.Millisecond
	if err := Run(context.Background(), r.in, &cp); err == nil || cp.Phase != PhaseReset || !cp.Started {
		t.Fatalf("%v, %+v", err, cp)
	}
	// nobody knows whether the reset went out: a person looks at the server,
	// and the rescue system is armed still
	if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrLookAtServer) {
		t.Fatal(err)
	}
	cp.Restart()
	broken(errNoNetwork)
	if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "whether db-01 is down cannot be told") || !cp.Rescue.Down || r.count("reset") != 0 || r.count("arm") != 1 {
		t.Errorf("without a way: %v, %+v, %s", err, cp.Rescue, r.effects())
	}
	broken(nil)
	r.in.Waits.Rescue = 5 * time.Second
	if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != "arm,shutdown,disarm,arm,reset,entry,install,reboot" {
		t.Errorf("with a way again: %v, %s\n%s", err, r.effects(), r.lines())
	}

	// the same for a system that was started meanwhile
	r = newKeepRig(t, installtest.Options{})
	broken = r.breakable()
	r.p.Fail("Reboot", &provider.APIError{Provider: "installtest", Status: 503, Message: "maintenance"})
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err == nil || !cp.Rescue.Down {
		t.Fatalf("%v, %+v", err, cp)
	}
	r.startedAgain()
	before := len(r.m.Effects())
	broken(errJumpHost)
	if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrWaited) || cp.Phase != PhaseReset || cp.Started || len(r.m.Effects()) != before {
		t.Errorf("started, without a way: %v, %+v", err, cp)
	}
	broken(nil)
	if err := Run(context.Background(), r.in, &cp); err != nil {
		t.Errorf("started, with a way again: %v\n%s", err, r.lines())
	}
	r.shutFirst(before)
}

// TestShutdownOtherDecision: a checkpoint that waits for its reset with a
// decision of another way goes on with one that keeps the data: nobody shut
// the system down yet.
func TestShutdownOtherDecision(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	keep := r.in.Disks
	r.in.Disks = decided(t, r.m, nil)
	r.p.Fail("Reboot", &provider.APIError{Provider: "installtest", Status: 429, Message: "rate limit"})
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err == nil || cp.Phase != PhaseReset || r.effects() != "arm" {
		t.Fatalf("%v, %+v, %s", err, cp, r.effects())
	}
	r.in.Disks = keep
	if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != "arm,disarm,arm,shutdown,reset,entry,install,reboot" {
		t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
	}
}

// TestSight: what the error of a connection says about the server.
func TestSight(t *testing.T) {
	op := func(err error, addr string) error {
		o := &net.OpError{Op: "dial", Net: "tcp", Err: err}
		if addr != "" {
			o.Addr = net.TCPAddrFromAddrPort(netip.MustParseAddrPort(addr))
		}
		return o
	}
	const server, jump = "203.0.113.10:22", "198.51.100.7:22"
	for _, c := range []struct {
		err  error
		want sight
	}{
		{nil, sightOpen},
		{op(syscall.ECONNREFUSED, server), sightRefused},
		{op(syscall.ECONNREFUSED, ""), sightRefused},
		{errors.New("ssh: rejected: connect failed (Connection refused)"), sightRefused},
		{op(os.ErrDeadlineExceeded, server), sightSilent},
		{op(context.DeadlineExceeded, server), sightSilent},
		{context.DeadlineExceeded, sightSilent},
		{op(syscall.EHOSTUNREACH, server), sightSilent},
		{op(syscall.EHOSTDOWN, server), sightSilent},
		{errors.New("ssh: rejected: connect failed (No route to host)"), sightSilent},
		{errors.New("ssh: rejected: connect failed (Connection timed out)"), sightSilent},
		{op(syscall.ENETUNREACH, server), sightUnsure},
		{op(syscall.ENETDOWN, server), sightUnsure},
		{errors.New("ssh: rejected: connect failed (Network is unreachable)"), sightUnsure},
		{errJumpHost, sightUnsure},
		{context.Canceled, sightUnsure},
		{&net.DNSError{Err: "i/o timeout", Name: "jump.example.net", IsTimeout: true}, sightUnsure},
		// the jump host, not the server
		{op(syscall.ECONNREFUSED, jump), sightUnsure},
		{op(os.ErrDeadlineExceeded, jump), sightUnsure},
		{fmt.Errorf("the jump host: %w", op(syscall.ECONNREFUSED, jump)), sightUnsure},
		{&net.OpError{Op: "socks connect", Net: "tcp", Addr: net.TCPAddrFromAddrPort(netip.MustParseAddrPort(server)), Err: op(syscall.ECONNREFUSED, jump)}, sightUnsure},
	} {
		if got := sightOf(c.err, "203.0.113.10"); got != c.want {
			t.Errorf("%v: %d, not %d", c.err, got, c.want)
		}
	}
	if got := sightOf(op(syscall.ECONNREFUSED, "[2001:db8::10]:22"), "2001:0db8::10"); got != sightRefused {
		t.Errorf("an IPv6 address: %d", got)
	}
}

// TestKeepResume kills the program at every record and every side effect of
// an installation that keeps the data, and resumes from its last record:
// the jump and the installer go out once, no reset cuts the old system off,
// and what stays is as it was.
func TestKeepResume(t *testing.T) {
	for _, reboots := range []bool{false, true} {
		rig := func(t *testing.T) *rig {
			r := newKeepRig(t, installtest.Options{})
			if reboots {
				// as OVHcloud's instances
				r.p.ArmReboots, r.p.Report = true, installtest.ReportNothing
				r.in.RescueHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) error {
					if !slices.ContainsFunc(r.m.HostKeys(installtest.SystemRescue), func(k ssh.PublicKey) bool { return bytes.Equal(k.Marshal(), key.Marshal()) }) {
						return errors.New("not the rescue system's key")
					}
					return nil
				}
			}
			return r
		}
		r := rig(t)
		var fired atomic.Int32
		r.m.Configure(func(o *installtest.Options) { o.Effect = func(string) { fired.Add(1) } })
		if cp := r.to(StepVerify); Run(context.Background(), r.in, &cp) != nil {
			t.Fatal(r.lines())
		}
		ticks := int(fired.Load()) + len(r.records)
		phases, again := map[string]bool{}, false
		for kill := 1; kill < ticks; kill++ {
			t.Run(fmt.Sprintf("%v/%d", reboots, kill), func(t *testing.T) {
				r := rig(t)
				r.in.Waits.Rescue, r.in.Waits.Shutdown = time.Second, 2*time.Second
				before := r.volumes()
				ctx, die := context.WithCancel(context.Background())
				defer die()
				saved, first := killAt(t, r, kill, die, func(record func(context.Context, Checkpoint) error) {
					r.in.Record = record
				}, func() error {
					cp, err := Start(r.in)
					if err != nil {
						return err
					}
					return Run(ctx, r.in, &cp)
				})
				if first == nil {
					t.Fatalf("the run did not die at %d", kill)
				}
				resumed, err := ParseCheckpoint(saved)
				if err != nil {
					t.Fatal(err)
				}
				at := fmt.Sprintf("%s/%s/%v", resumed.Step, resumed.Phase, resumed.Started)
				phases[at] = true
				err = Run(context.Background(), r.in, &resumed)
				if errors.Is(err, ErrLookAtServer) && resumed.Step == StepEnterProviderRescue {
					resumed.Restart()
					err = Run(context.Background(), r.in, &resumed)
				}
				if errors.Is(err, ErrRefused) && at == "enter-provider-rescue/shutdown/true" && r.m.System() == installtest.SystemHalted {
					// it went down before anybody saw it take the command: a
					// person has to say that it is off
					r.m.PowerOff()
					err = Run(context.Background(), r.in, &resumed)
				}
				if err != nil || resumed.Step != StepDone || r.count("entry") != 1 || r.count("install") != 1 {
					t.Fatalf("resumed at %s: %v, %s\n%s", at, err, r.effects(), r.lines())
				}
				r.neverCut()
				if reboots {
					// where an arm that nobody saw the end of went out, the
					// rescue system is on: it is halted and switched off, which
					// starts the old system, and that is shut down once more
					switch in := strings.Replace(r.entered(), "power-off,", "", 1); in {
					case "shutdown,arm,reset,entry":
					case "shutdown,arm,reset,shutdown,reset,shutdown,arm,reset,entry":
						again = again || at == "enter-provider-rescue/arm/true"
					default:
						t.Errorf("resumed at %s: %s", at, r.effects())
					}
				} else if r.count("shutdown") != 1 || r.count("reset") != 1 || r.count("reboot") != 1 {
					t.Errorf("resumed at %s: %s", at, r.effects())
				}
				if left := r.in.Disks.After(r.m.Disks()); len(left) > 0 || r.made(before) != allMade {
					t.Errorf("resumed at %s: %+v, formatted %s", at, left, r.made(before))
				}
				r.check(first)
			})
		}
		for _, at := range []string{"enter-provider-rescue/shutdown/true", "check-disks//false", "run-installer//true"} {
			if !phases[at] {
				t.Errorf("nothing died at %s: %v", at, phases)
			}
		}
		if again != reboots {
			t.Errorf("an arm that nobody saw the end of was armed again: %v", again)
		}
	}
}
