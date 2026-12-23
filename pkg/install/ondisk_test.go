// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
)

// commands keeps what is run on a rig's machine, each as "SYSTEM probe" or
// "SYSTEM COMMAND".
type commands struct {
	mu  sync.Mutex
	ran []string
	// hook, when set, is called before each one is answered
	hook func(c *installtest.Command)
	// left are the commands until the wait for the rescue system is over
	// (endAfter)
	left int
	over bool
}

// endAfter makes the next wait for the rescue system run out once that many
// commands were run on the machine, however fast the one is that runs the
// test; 0: it does not run out. Any command counts, not the probe alone:
// where the program asks something else, the test fails at once and not after
// the whole wait.
func (l *commands) endAfter(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.left, l.over = n, false
}

// clock is the time of that wait (the package's clock).
func (l *commands) clock() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.over {
		return time.Now().Add(time.Hour)
	}
	return time.Now()
}

// exec is an Options.Exec that answers nothing by itself.
func (l *commands) exec(c *installtest.Command) (int, bool) {
	l.mu.Lock()
	if l.left--; l.left == 0 {
		l.over = true
	}
	line := c.Line
	if line == iinst.RescueProbe {
		line = "probe"
	}
	l.ran = append(l.ran, c.System+" "+line)
	hook := l.hook
	l.mu.Unlock()
	if hook != nil {
		hook(c)
	}
	return 0, false
}

// take returns the different commands since the last call.
func (l *commands) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	ran := slices.Compact(l.ran)
	l.ran = nil
	return ran
}

// newOffRig is a rig whose provider reports no host keys, with a
// RescueHostKey that takes any key. The server was off, so that nobody
// knows the host key of its own system, which lets root in with the key as
// the rescue system does. The wait for the rescue system runs out where
// endAfter says so.
func newOffRig(t *testing.T, opts installtest.Options) (*rig, *commands) {
	ran := &commands{}
	opts.Off, opts.Exec = true, ran.exec
	r := newRig(t, opts)
	old := clock
	clock = ran.clock
	t.Cleanup(func() { clock = old })
	r.p.Report = installtest.ReportNothing
	r.e.RescueHostKey, r.in.RescueHostKey = ssh.InsecureIgnoreHostKey(), ssh.InsecureIgnoreHostKey()
	r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
	return r, ran
}

// entering is a way to enter the provider's rescue system, and the step
// after it.
type entering struct {
	start func(r *rig) (Checkpoint, error)
	enter func(r *rig, cp *Checkpoint) error
	then  Step
}

// entered enters the provider's rescue system: as an entry does, or as the
// first step of an installation.
var entered = map[string]entering{
	"an entry": {
		func(r *rig) (Checkpoint, error) { return StartRescue(r.e) },
		func(r *rig, cp *Checkpoint) error { return EnterRescue(context.Background(), r.e, cp) },
		StepInRescue,
	},
	"an installation": {
		func(r *rig) (Checkpoint, error) { return Start(r.in) },
		func(r *rig, cp *Checkpoint) error { return EnterProviderRescue(context.Background(), r.in, cp) },
		StepLoadImage,
	},
}

// TestRescueOnDisk: after the reset the server starts its own system from
// its disks, which lets root in with a host key that nobody knows. It is not
// taken for the rescue system: its key is not pinned, and all that it is
// asked is the probe. So it is where the call resumes from the record.
func TestRescueOnDisk(t *testing.T) {
	for name, way := range entered {
		t.Run(name, func(t *testing.T) {
			r, ran := newOffRig(t, installtest.Options{RescueDoesNotStart: true})
			cp, err := way.start(r)
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range []string{"first", "resumed"} {
				ran.endAfter(3)
				err = way.enter(r, &cp)
				if !errors.Is(err, ErrWaited) || !errors.Is(err, ErrLookAtServer) || !errors.Is(err, ErrOwnSystem) || strings.Contains(err.Error(), "Checkpoint") {
					t.Errorf("%s: %v", call, err)
				}
				for _, want := range []string{"runs from a disk (ext4 on /dev/sda1)", "Ubuntu 24.04.3 LTS", "Its host key was not pinned and nothing was changed there", "look at the server at its provider (its console), then start over, which arms the rescue system and resets the server again"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s: the error lacks %q: %v", call, want, err)
					}
				}
				if cp.HostKeys.Rescue != "" || cp.Step != StepEnterProviderRescue || cp.Phase != PhaseWait {
					t.Errorf("%s: %+v", call, cp)
				}
				if got := ran.take(); !slices.Equal(got, []string{"running probe"}) {
					t.Errorf("%s: it ran %q", call, got)
				}
				if got := r.effects(); got != "arm,reset" {
					t.Errorf("%s: effects %s", call, got)
				}
				// a program goes on from what was recorded last
				cp = r.last()
			}
			// said once in each call
			if n := strings.Count(r.lines(), "runs from a disk (ext4 on /dev/sda1), so it is not taken for the provider's rescue system: its host key is not pinned"); n != 2 || strings.Contains(r.lines(), "Warning") {
				t.Errorf("said %d times\n%s", n, r.lines())
			}
			r.check(err)

			// once the server starts the rescue system, the step started over
			// goes on
			r.m.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
			ran.endAfter(0)
			cp.Restart()
			if err := way.enter(r, &cp); err != nil || cp.Step != way.then || cp.HostKeys.Rescue != hostKeyLine(r.m.HostKey(installtest.SystemRescue)) {
				t.Errorf("started over: %v, %+v\n%s", err, cp, r.lines())
			}
		})
	}
}

// TestRescueOnDiskAtFirst: the system from before the reset answers for a
// while, and the rescue system after it: that one is pinned, on a first call
// and on one that resumes in the wait.
func TestRescueOnDiskAtFirst(t *testing.T) {
	for name, way := range entered {
		for _, resumed := range []bool{false, true} {
			r, ran := newOffRig(t, installtest.Options{RescueDoesNotStart: true})
			cp, err := way.start(r)
			if err != nil {
				t.Fatal(err)
			}
			if resumed {
				ran.endAfter(1)
				if err := way.enter(r, &cp); !errors.Is(err, ErrWaited) {
					t.Fatal(err)
				}
				cp = r.last()
				ran.endAfter(0)
				ran.take()
			}
			probes := 0
			ran.mu.Lock()
			ran.hook = func(c *installtest.Command) {
				if probes++; probes == 3 {
					r.m.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
					go r.m.Reset()
				}
			}
			ran.mu.Unlock()
			if err := way.enter(r, &cp); err != nil || cp.Step != way.then || cp.HostKeys.Rescue != hostKeyLine(r.m.HostKey(installtest.SystemRescue)) {
				t.Errorf("%s, resumed %v: %v, %+v\n%s", name, resumed, err, cp, r.lines())
			}
			if got := ran.take(); !slices.Equal(got, []string{"running probe", "rescue probe"}) {
				t.Errorf("%s, resumed %v: it ran %q", name, resumed, got)
			}
		}
	}
}

// TestRescueNoAnswer: what a system writes before its answer to the probe,
// as root's .bashrc does, does not hide that it runs from a disk. One that
// brings no answer is asked again.
func TestRescueNoAnswer(t *testing.T) {
	for name, way := range entered {
		r, ran := newOffRig(t, installtest.Options{RescueDoesNotStart: true})
		ran.endAfter(2)
		ran.hook = func(c *installtest.Command) { io.WriteString(c.Stdout, "Welcome\nto\nweb-01\n") }
		cp, err := way.start(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := way.enter(r, &cp); !errors.Is(err, ErrWaited) || !errors.Is(err, ErrLookAtServer) || !strings.Contains(err.Error(), "runs from a disk (ext4 on /dev/sda1)") || cp.HostKeys.Rescue != "" {
			t.Errorf("%s, lines before the answer: %v, %+v", name, err, cp)
		}

		probes := 0
		r, _ = newOffRig(t, installtest.Options{})
		r.m.Configure(func(o *installtest.Options) {
			o.Exec = func(c *installtest.Command) (int, bool) {
				if c.Line != iinst.RescueProbe || probes == 2 {
					return 0, false
				}
				probes++
				io.WriteString(c.Stdout, "Welcome\n")
				return 0, true
			}
		})
		if cp, err = way.start(r); err != nil {
			t.Fatal(err)
		}
		if err := way.enter(r, &cp); err != nil || probes != 2 || cp.Step != way.then || cp.HostKeys.Rescue == "" {
			t.Errorf("%s, no answer at first: %v, %d probes, %+v\n%s", name, err, probes, cp, r.lines())
		}
	}
}

// wrapper is a program's own provider around another one, which hides its
// optional interfaces.
type wrapper struct{ known }

type known interface {
	provider.Provider
	provider.Rescue
	provider.Power
}

// TestRescueRoots: the rescue systems of the providers as they say what
// their / is on. One that cannot tell is taken, with a warning where nothing
// but RescueHostKey stands for its key. One that runs from a disk of its own
// is taken on the word of its provider alone.
func TestRescueRoots(t *testing.T) {
	const warning = "Warning: whether the system that answers at 203.0.113.10 runs from a disk, as the server's own does, cannot be told (it does not say), and the provider reported no host key of its rescue system"
	for name, c := range map[string]struct {
		root    installtest.Root
		report  installtest.Report
		reboots bool
		hidden  bool // the program's wrapper hides provider.DiskRescue
		fails   bool // the provider does not answer at first
		warns   bool
		refused bool
		asked   int
	}{
		"Hetzner Robot":                      {report: installtest.ReportMD5},
		"Hetzner Robot, cannot tell":         {report: installtest.ReportMD5, root: installtest.RootUnknown},
		"Hetzner Cloud":                      {report: installtest.ReportNothing},
		"Hetzner Cloud, cannot tell":         {report: installtest.ReportNothing, root: installtest.RootUnknown, warns: true},
		"OVHcloud, a dedicated server":       {report: installtest.ReportNothing},
		"OVHcloud, an instance":              {report: installtest.ReportNothing, root: installtest.RootOnDisk, reboots: true, asked: 1},
		"OVHcloud, an instance, asked twice": {report: installtest.ReportNothing, root: installtest.RootOnDisk, reboots: true, fails: true, asked: 2},
		"OVHcloud, an instance, hidden":      {report: installtest.ReportNothing, root: installtest.RootOnDisk, reboots: true, hidden: true, refused: true},
	} {
		for way, w := range entered {
			r, ran := newOffRig(t, installtest.Options{RescueRoot: c.root})
			r.p.Report, r.p.ArmReboots = c.report, c.reboots
			if c.fails {
				r.p.Fail("InDiskRescue", errors.New("no answer"))
			}
			if c.hidden {
				r.e.Provider = wrapper{r.p}
				r.in.Provider = r.e.Provider
				ran.endAfter(2)
			}
			cp, err := w.start(r)
			if err != nil {
				t.Fatal(err)
			}
			err = w.enter(r, &cp)
			if c.refused {
				if !errors.Is(err, ErrLookAtServer) || cp.HostKeys.Rescue != "" {
					t.Errorf("%s, %s: %v, %+v", name, way, err, cp)
				}
				continue
			}
			if err != nil || cp.Step != w.then || cp.HostKeys.Rescue == "" {
				t.Errorf("%s, %s: %v, %+v\n%s", name, way, err, cp, r.lines())
			}
			if strings.Contains(r.lines(), warning) != c.warns || strings.Contains(r.lines(), "Warning") != c.warns {
				t.Errorf("%s, %s: said\n%s", name, way, r.lines())
			}
			asked := 0
			for _, call := range r.p.Calls() {
				if call == "InDiskRescue" {
					asked++
				}
			}
			if asked != c.asked {
				t.Errorf("%s, %s: the provider was asked %d times", name, way, asked)
			}
			r.check()
		}
	}
}

// TestDiskRescueStartsMeanwhile: the provider says that its rescue system
// runs from a disk now, and what answered before that was the last of the
// server's own system: only the one that answers afterwards is pinned.
func TestDiskRescueStartsMeanwhile(t *testing.T) {
	r, ran := newOffRig(t, installtest.Options{RescueRoot: installtest.RootOnDisk, RescueDoesNotStart: true, BootTime: time.Millisecond})
	r.e.Provider = slowDisk{r.p, func() {
		// after the answer of the server's own system, and before the
		// provider's
		r.m.Configure(func(o *installtest.Options) { o.RescueDoesNotStart = false })
		r.m.Reset()
		for r.m.System() != installtest.SystemRescue {
			time.Sleep(time.Millisecond)
		}
	}}
	cp, err := StartRescue(r.e)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnterRescue(context.Background(), r.e, &cp); err != nil || cp.HostKeys.Rescue != hostKeyLine(r.m.HostKey(installtest.SystemRescue)) {
		t.Errorf("%v, %+v\n%s", err, cp, r.lines())
	}
	if got := ran.take(); !slices.Equal(got, []string{"running probe", "rescue probe"}) {
		t.Errorf("it ran %q", got)
	}
}

// slowDisk is a provider whose answer to InDiskRescue comes after wait.
type slowDisk struct {
	*installtest.Provider
	wait func()
}

func (p slowDisk) InDiskRescue(ctx context.Context, m provider.Machine) (bool, error) {
	p.wait()
	return p.Provider.InDiskRescue(ctx, m)
}

// TestLoadImageOnDisk: a checkpoint of an ump that did not look may hold the
// host key of the server's own system as that of the rescue system. The
// image is not loaded there, whether the step starts or resumes, and the
// record stays as it was.
func TestLoadImageOnDisk(t *testing.T) {
	ctx := context.Background()
	at := func(r *rig, system string, started bool) Checkpoint {
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		cp.Step, cp.Started, cp.Rescue = StepLoadImage, started, &Rescue{Armed: true}
		cp.HostKeys.Rescue = hostKeyLine(r.m.HostKey(system))
		return cp
	}
	for _, started := range []bool{false, true} {
		r, ran := newOffRig(t, installtest.Options{RescueDoesNotStart: true})
		r.m.Reset()
		cp := at(r, installtest.SystemRunning, started)
		for r.m.System() != installtest.SystemRunning {
			if c, err := r.m.Dial(ctx, "tcp", "203.0.113.10:22"); err == nil {
				c.Close()
			}
		}
		before := cp
		err := LoadImage(ctx, r.in, &cp)
		if !errors.Is(err, ErrLookAtServer) || !errors.Is(err, ErrOwnSystem) || errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "the image was not loaded on 203.0.113.10, and nothing was changed") || !strings.Contains(err.Error(), "ext4 on /dev/sda1") || !strings.Contains(err.Error(), "then start the installation over from its beginning") {
			t.Errorf("started %v: %v", started, err)
		}
		if got := ran.take(); !slices.Equal(got, []string{"running probe"}) {
			t.Errorf("started %v: it ran %q", started, got)
		}
		if cp.Step != before.Step || cp.Started != before.Started || cp.ImageWord != "" || len(r.records) != 0 || r.count("entry") != 0 {
			t.Errorf("started %v: %+v, %d records, %s", started, cp, len(r.records), r.effects())
		}
	}

	// one that does not answer is not jumped out of either; the next call
	// asks again
	for want, answer := range map[string]func(c *installtest.Command) int{
		"the probe ended with exit status 1": func(c *installtest.Command) int { return 1 },
		"the probe brought no answer":        func(c *installtest.Command) int { io.WriteString(c.Stdout, "Welcome\n"); return 0 },
	} {
		r, _ := newOffRig(t, installtest.Options{})
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		if err := EnterProviderRescue(ctx, r.in, &cp); err != nil {
			t.Fatal(err)
		}
		exec := func(c *installtest.Command) (int, bool) {
			if c.Line == iinst.RescueProbe {
				return answer(c), true
			}
			return 0, false
		}
		r.m.Configure(func(o *installtest.Options) { o.Exec = exec })
		if err := LoadImage(ctx, r.in, &cp); !errors.Is(err, ErrNoAnswer) || errors.Is(err, ErrLookAtServer) || !strings.Contains(err.Error(), "did not say what it runs from; nothing was changed: "+want+". Calling again goes on from here") || r.count("entry") != 0 || cp.Step != StepLoadImage || cp.Started {
			t.Errorf("%s: %v, %+v, %s", want, err, cp, r.effects())
		}
		r.m.Configure(func(o *installtest.Options) { o.Exec = nil })
		if err := LoadImage(ctx, r.in, &cp); err != nil || cp.Step != StepWaitImage || r.count("entry") != 1 {
			t.Errorf("%s, asked again: %v, %+v, %s", want, err, cp, r.effects())
		}
	}

	// the rescue systems that are ones: in memory, one that cannot tell, and
	// one on a disk of its own, for which the provider answers at the second
	// call
	for _, root := range []installtest.Root{installtest.RootInMemory, installtest.RootUnknown, installtest.RootOnDisk} {
		r, _ := newOffRig(t, installtest.Options{RescueRoot: root})
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		if err := EnterProviderRescue(ctx, r.in, &cp); err != nil {
			t.Fatal(err)
		}
		if root == installtest.RootOnDisk {
			r.p.Fail("InDiskRescue", errors.New("no answer"))
			if err := LoadImage(ctx, r.in, &cp); !errors.Is(err, ErrNoAnswer) || errors.Is(err, ErrLookAtServer) || errors.Is(err, ErrOwnSystem) || !strings.Contains(err.Error(), "no answer. Calling again goes on from here") || r.count("entry") != 0 || cp.Step != StepLoadImage || cp.Started {
				t.Errorf("no answer: %v, %+v, %s", err, cp, r.effects())
			}
		}
		if err := LoadImage(ctx, r.in, &cp); err != nil || cp.Step != StepWaitImage || r.count("entry") != 1 {
			t.Errorf("root %d: %v, %+v, %s", root, err, cp, r.effects())
		}
		r.check()
	}
}

// TestShutdownRescueOnDisk: where the data is kept, a system that shows the
// host key the provider reported and runs from a disk counts as the server's
// own, which is shut down before the reset. One that cannot tell does not:
// its key proves it.
func TestShutdownRescueOnDisk(t *testing.T) {
	for root, want := range map[installtest.Root]string{
		installtest.RootUnknown: "arm,shutdown,power-off,power-on,entry,install,reboot",
		installtest.RootOnDisk:  "arm,shutdown,power-off,power-on,arm,shutdown,reset,entry,install,reboot",
	} {
		r := newKeepRig(t, installtest.Options{RescueRoot: root})
		r.in.Waits.Shutdown = time.Minute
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
		r.in.Waits.Down = time.Minute // it boots, however long that takes
		if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != want {
			t.Errorf("root %d: %v, %s\n%s", root, err, r.effects(), r.lines())
		}
		r.check()
	}
}
