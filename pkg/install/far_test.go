// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
)

// farServer is a server far away, in a bubble of testing/synctest: its
// connections are in memory and take their time, and no test waits for it.
type farServer struct {
	t *testing.T
	// rtt is the way there and back, login what the server takes to let
	// somebody in on top.
	rtt, login time.Duration
	// runs is what runs there so long after the start.
	runs  func(at time.Duration) farSystem
	began time.Time
	done  chan struct{}

	mu  sync.Mutex
	ran []string // the commands
}

// farSystem is what a farServer runs.
type farSystem struct {
	// dial, when set, is what a connection comes to: errSilent, or the error.
	dial error
	// drops: the connection ends before a host key is shown; stalls: the
	// login never ends; denies: it is refused; hangs: the command never ends.
	drops, stalls, denies, hangs bool
	key                          ssh.Signer
	// says is what it answers to a command, with this exit status, and takes
	// how long that takes.
	says   string
	status int
	takes  time.Duration
}

// errSilent: nothing answers a connection.
var errSilent = errors.New("silent")

func newFarServer(t *testing.T, rtt, login time.Duration, runs func(at time.Duration) farSystem) *farServer {
	f := &farServer{t: t, rtt: rtt, login: login, runs: runs, began: time.Now(), done: make(chan struct{})}
	t.Cleanup(func() {
		close(f.done)
		time.Sleep(time.Minute) // the last connections end, in the bubble's time
	})
	return f
}

func (f *farServer) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	s := f.runs(time.Since(f.began))
	if s.dial == errSilent {
		<-ctx.Done()
		return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
	}
	if err := sleep(ctx, f.rtt); err != nil {
		return nil, err
	}
	if s.dial != nil {
		return nil, &net.OpError{Op: "dial", Net: network, Err: s.dial}
	}
	there, back := make(chan parcel, 1<<10), make(chan parcel, 1<<10)
	near := &farConn{way: f.rtt / 2, in: back, out: there, closed: make(chan struct{})}
	far := &farConn{way: f.rtt / 2, in: there, out: back, closed: make(chan struct{})}
	if s.drops {
		far.Close()
		return near, nil
	}
	srv := &fakeServer{t: f.t, handle: func(c *session) outcome { return f.answer(s, c) }, config: func() *ssh.ServerConfig {
		cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			wait := f.login
			if s.stalls {
				wait = time.Hour
			}
			select {
			case <-time.After(wait):
			case <-far.closed:
			case <-near.closed:
			}
			if s.denies || s.stalls {
				return nil, errors.New("key refused")
			}
			return nil, nil
		}}
		cfg.AddHostKey(s.key)
		return cfg
	}}
	go srv.serveConn(far)
	return near, nil
}

func (f *farServer) answer(s farSystem, c *session) outcome {
	f.mu.Lock()
	f.ran = append(f.ran, c.command)
	f.mu.Unlock()
	wait := s.takes
	if s.hangs {
		wait = time.Hour
	}
	select {
	case <-time.After(wait):
	case <-f.done:
		return outcome{drop: true}
	}
	io.WriteString(c.stdout, s.says)
	return outcome{status: s.status}
}

// commands are the different commands that it ran.
func (f *farServer) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Compact(slices.Clone(f.ran))
}

// farConn is an end of a connection in memory: what one end writes arrives at
// the other one after way. It takes no deadline: Dial closes it.
type farConn struct {
	way    time.Duration
	in     <-chan parcel
	out    chan<- parcel
	rest   []byte
	ended  bool
	once   sync.Once
	closed chan struct{}
}

// parcel is what one write sent; nil: the end of the connection.
type parcel struct {
	data    []byte
	arrives time.Time
}

func (c *farConn) Read(p []byte) (int, error) {
	if c.ended {
		return 0, io.EOF
	}
	if len(c.rest) == 0 {
		select {
		case <-c.closed:
			return 0, net.ErrClosed
		case got := <-c.in:
			select {
			case <-c.closed:
				return 0, net.ErrClosed
			case <-time.After(time.Until(got.arrives)):
			}
			if got.data == nil {
				c.ended = true
				return 0, io.EOF
			}
			c.rest = got.data
		}
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

func (c *farConn) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	case c.out <- parcel{append(make([]byte, 0, len(p)), p...), time.Now().Add(c.way)}:
		return len(p), nil
	}
}

func (c *farConn) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.out <- parcel{arrives: time.Now().Add(c.way)}
	})
	return nil
}

func (*farConn) LocalAddr() net.Addr              { return &net.TCPAddr{} }
func (*farConn) RemoteAddr() net.Addr             { return &net.TCPAddr{} }
func (*farConn) SetDeadline(time.Time) error      { return nil }
func (*farConn) SetReadDeadline(time.Time) error  { return nil }
func (*farConn) SetWriteDeadline(time.Time) error { return nil }

// system says what the probe of a rescue system brings from one whose / is
// on root, in the words of the probe.
func (s farSystem) system(root string) farSystem {
	s.says = iinst.RescueAnswerHead + "\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\n" + root + "\n"
	return s
}

const diskRoot = "disk ext4 on /dev/sda1"

// farWaits are those of these tests.
var farWaits = Waits{Rescue: 20 * time.Second, Down: 5 * time.Second, Image: 20 * time.Second, System: 20 * time.Second, Poll: 2 * time.Second}

// inTime checks how long a wait of 20 seconds took, by what Waits says.
func (f *farServer) inTime(t *testing.T) {
	t.Helper()
	if took := time.Since(f.began); took <= 20*time.Second || took > (20+2+15+5)*time.Second {
		t.Errorf("it took %s", took)
	}
}

// newFarRig is a rig whose provider reports no host keys and whose server is
// a farServer, for a wait that begins: the reset went out.
func newFarRig(t *testing.T) *rig {
	r := newRig(t, installtest.Options{})
	r.p.Report = installtest.ReportNothing
	r.e.RescueHostKey, r.in.RescueHostKey = ssh.InsecureIgnoreHostKey(), ssh.InsecureIgnoreHostKey()
	r.e.Waits, r.in.Waits = farWaits, farWaits
	return r
}

// reaches lets the rig's entry and installation reach f, and nobody else.
func (r *rig) reaches(f *farServer) { r.e.Dial, r.in.Dial = f.dial, f.dial }

// waiting is a checkpoint at the wait for the rescue system.
func (way entering) waiting(t *testing.T, r *rig, running ssh.PublicKey) Checkpoint {
	cp, err := way.start(r)
	if err != nil {
		t.Fatal(err)
	}
	cp.Phase, cp.Started, cp.Rescue = PhaseWait, true, &Rescue{Armed: true}
	cp.HostKeys.Running = hostKeyLine(running)
	return cp
}

// TestRescueFarAway: a login over a slow connection, to a server that takes
// seconds to let anybody in, has the time also in the last try of a wait. So
// a system on a disk is known for one at the end, and a rescue system that
// comes up late is taken.
func TestRescueFarAway(t *testing.T) {
	for name, way := range entered {
		for _, rtt := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 300 * time.Millisecond} {
			// (with the slowest of these the answer comes after 10.2 seconds)
			for _, login := range []time.Duration{0, 7500 * time.Millisecond} {
				t.Run(fmt.Sprintf("%s, %s, login %s", name, rtt, login), func(t *testing.T) {
					r, r2, key := newFarRig(t), newFarRig(t), newSigner(t)
					synctest.Test(t, func(t *testing.T) {
						f := newFarServer(t, rtt, login, func(time.Duration) farSystem { return farSystem{key: key}.system(diskRoot) })
						r.reaches(f)
						cp := way.waiting(t, r, newSigner(t).PublicKey())
						err := way.enter(r, &cp)
						if !errors.Is(err, ErrWaited) || !errors.Is(err, ErrLookAtServer) || !errors.Is(err, ErrOwnSystem) || cp.HostKeys.Rescue != "" {
							t.Errorf("a system on a disk: %v", err)
						}
						f.inTime(t)

						f = newFarServer(t, rtt, login, func(at time.Duration) farSystem {
							if at < 19*time.Second {
								return farSystem{dial: syscall.ECONNREFUSED}
							}
							return farSystem{key: key}.system("memory")
						})
						r2.reaches(f)
						cp = way.waiting(t, r2, newSigner(t).PublicKey())
						if err := way.enter(r2, &cp); err != nil || cp.Step != way.then || cp.HostKeys.Rescue != hostKeyLine(key.PublicKey()) {
							t.Errorf("a rescue system that comes late: %v after %s", err, time.Since(f.began))
						}
					})
				})
			}
		}
	}
}

// saysDisk is a provider with a rescue system that may run from a disk of its
// own: says is its answer whether that one runs.
type saysDisk struct {
	*installtest.Provider
	says func() (bool, error)
}

func (p saysDisk) InDiskRescue(context.Context, provider.Machine) (bool, error) { return p.says() }

// TestRescueLastAnswer: what a system said, or its host key, holds to the end
// of the wait where the later tries only fail; a later answer goes before it,
// and a system that went down since, or in whose place another one answers, is
// no longer there.
func TestRescueLastAnswer(t *testing.T) {
	own, other, before := newSigner(t), newSigner(t), newSigner(t)
	disk := farSystem{key: own}.system(diskRoot)
	gone := farSystem{key: before}
	with := func(s farSystem, f func(s *farSystem)) farSystem { f(&s); return s }
	stalls := func(s farSystem) farSystem { return with(s, func(s *farSystem) { s.stalls = true }) }
	drops := farSystem{drops: true}
	refused, silent := farSystem{dial: syscall.ECONNREFUSED}, farSystem{dial: errSilent}
	const (
		onDisk = "runs from a disk (ext4 on /dev/sda1)"
		oldOne = "still runs the system it ran before"
		waited = "did not let"
	)
	for name, c := range map[string]struct {
		// runs are what runs there in turn, each for 6 seconds, the last one
		// to the end
		runs []farSystem
		disk func() (bool, error) // the provider's answer (provider.DiskRescue)
		want string
		is   []error // beside ErrWaited
	}{
		"a disk, then the login never ends":          {runs: []farSystem{disk, stalls(disk)}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, then it takes no key":               {runs: []farSystem{disk, with(disk, func(s *farSystem) { s.denies = true })}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, then no answer":                     {runs: []farSystem{disk, with(disk, func(s *farSystem) { s.says = "" })}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, then the answer never ends":         {runs: []farSystem{disk, with(disk, func(s *farSystem) { s.hangs = true })}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"cut, then the answer never ends":            {runs: []farSystem{drops, drops, drops, with(disk, func(s *farSystem) { s.hangs = true })}, want: "the system did not say what it runs from: context deadline exceeded", is: []error{ErrNoAnswer}},
		"a disk, then cut before the key":            {runs: []farSystem{disk, drops}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, then no way there from here":        {runs: []farSystem{disk, {dial: syscall.ENETUNREACH}}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, then down, refusing":                {runs: []farSystem{disk, refused}, want: "connection refused"},
		"a disk, then down, silent":                  {runs: []farSystem{disk, silent}, want: waited},
		"a disk, down, then cut before the key":      {runs: []farSystem{disk, refused, drops}, want: waited},
		"a disk, down, then it again":                {runs: []farSystem{disk, refused, disk}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, then another one takes no key":      {runs: []farSystem{disk, {key: other, denies: true}}, want: waited, is: []error{ErrAuth}},
		"a disk, then another one, never let in":     {runs: []farSystem{disk, stalls(farSystem{key: other})}, want: waited},
		"the one before, then cut before the key":    {runs: []farSystem{gone, drops}, want: oldOne, is: []error{ErrLookAtServer}},
		"the one before, then down":                  {runs: []farSystem{gone, silent}, want: waited},
		"a disk, then the one before, then cut":      {runs: []farSystem{disk, gone, drops}, want: oldOne, is: []error{ErrLookAtServer}},
		"the one before, then a disk, then cut":      {runs: []farSystem{gone, disk, drops}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"no answer":                                  {runs: []farSystem{with(disk, func(s *farSystem) { s.says = "Welcome\n" })}, want: "the system did not say what it runs from: the probe brought no answer", is: []error{ErrNoAnswer}},
		"no answer, an exit status":                  {runs: []farSystem{with(disk, func(s *farSystem) { s.status = 1 })}, want: "the system did not say what it runs from: the probe ended with exit status 1", is: []error{ErrNoAnswer}},
		"a disk, the provider says it is no rescue":  {runs: []farSystem{disk, drops}, disk: func() (bool, error) { return false, nil }, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, the provider says nothing":          {runs: []farSystem{disk, drops}, disk: func() (bool, error) { return false, errors.New("no reply") }, want: "no reply", is: []error{ErrLookAtServer, ErrNoAnswer}},
		"a disk, then the provider's rescue, cut":    {runs: []farSystem{disk, drops}, disk: func() (bool, error) { time.Sleep(6 * time.Second); return true, nil }, want: waited},
		"a disk, asked in vain, then the rescue one": {runs: []farSystem{disk, disk, drops}, disk: onceFails(), want: waited},
		"a disk, then the same one cannot tell":      {runs: []farSystem{disk, disk.system("")}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, cut, then the same cannot tell":     {runs: []farSystem{disk, drops, disk.system("unsure aufs on none")}, want: onDisk, is: []error{ErrLookAtServer, ErrOwnSystem}},
		"a disk, asked in vain, then it cannot tell": {runs: []farSystem{disk, disk.system("")}, disk: func() (bool, error) { return false, errors.New("no reply") }, want: "no reply", is: []error{ErrLookAtServer, ErrNoAnswer}},
	} {
		for way, w := range entered {
			t.Run(name+", "+way, func(t *testing.T) {
				r := newFarRig(t)
				if c.disk != nil {
					p := saysDisk{r.p, c.disk}
					r.e.Provider, r.in.Provider = p, p
				}
				synctest.Test(t, func(t *testing.T) {
					f := newFarServer(t, 100*time.Millisecond, 0, func(at time.Duration) farSystem {
						return c.runs[min(int(at/(6*time.Second)), len(c.runs)-1)]
					})
					r.reaches(f)
					cp := w.waiting(t, r, before.PublicKey())
					err := w.enter(r, &cp)
					if err == nil || !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "Checkpoint") {
						t.Fatalf("%v, want %q", err, c.want)
					}
					for _, is := range []error{ErrLookAtServer, ErrOwnSystem, ErrNoAnswer, ErrAuth} {
						if errors.Is(err, is) != slices.Contains(c.is, is) {
							t.Errorf("matches %q: %v: %v", is, errors.Is(err, is), err)
						}
					}
					if cp.HostKeys.Rescue != "" || cp.Phase != PhaseWait || slices.ContainsFunc(f.commands(), func(c string) bool { return c != rescueProbe }) {
						t.Errorf("%+v, it ran %q", cp, f.commands())
					}
					f.inTime(t)
				})
			})
		}
	}
}

// TestRescueCannotTell: a system that cannot tell what it runs from is taken
// after one that runs from a disk as well, where it is not known for that one:
// another host key, a server that went down since, or a provider that says
// that its rescue system runs. And so is one that says something else then.
func TestRescueCannotTell(t *testing.T) {
	own, other := newSigner(t), newSigner(t)
	disk, unsure := farSystem{key: own}.system(diskRoot), farSystem{key: own}.system("")
	for name, c := range map[string]struct {
		runs []farSystem // each for 6 seconds, the last one to the end
		disk func() (bool, error)
	}{
		"another one":                         {runs: []farSystem{disk, {key: other, says: unsure.says}}},
		"it went down":                        {runs: []farSystem{disk, {dial: syscall.ECONNREFUSED}, unsure}},
		"the provider's rescue system":        {runs: []farSystem{disk, unsure}, disk: func() (bool, error) { time.Sleep(6 * time.Second); return true, nil }},
		"the provider's, as it says only now": {runs: []farSystem{disk, unsure}, disk: onceFails()},
		"it says that it runs in memory":      {runs: []farSystem{disk, disk.system("memory")}},
	} {
		for way, w := range entered {
			t.Run(name+", "+way, func(t *testing.T) {
				r := newFarRig(t)
				if c.disk != nil {
					p := saysDisk{r.p, c.disk}
					r.e.Provider, r.in.Provider = p, p
				}
				synctest.Test(t, func(t *testing.T) {
					f := newFarServer(t, 100*time.Millisecond, 0, func(at time.Duration) farSystem {
						return c.runs[min(int(at/(6*time.Second)), len(c.runs)-1)]
					})
					r.reaches(f)
					cp := w.waiting(t, r, newSigner(t).PublicKey())
					last := c.runs[len(c.runs)-1].key
					if err := w.enter(r, &cp); err != nil || cp.Step != w.then || cp.HostKeys.Rescue != hostKeyLine(last.PublicKey()) {
						t.Errorf("%v, at %s after %s", err, cp.Step, time.Since(f.began))
					}
				})
			})
		}
	}
}

// onceFails is a provider that says nothing at first, and then that its
// rescue system runs, some seconds later.
func onceFails() func() (bool, error) {
	asked := 0
	return func() (bool, error) {
		if asked++; asked%2 == 1 {
			return false, errors.New("no reply")
		}
		time.Sleep(12 * time.Second)
		return true, nil
	}
}

// TestLaterWaitsLastAnswer: the waits for UMP's rescue system and for the new
// system keep the last answer as well, and have as much time for their last
// try. The step that they go back to is decided by what the last try met
// alone: a jump or a reboot may have taken since the answer that is kept.
func TestLaterWaitsLastAnswer(t *testing.T) {
	image, rescue := newSigner(t), newSigner(t)
	at := func(r *rig, step Step) Checkpoint {
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		cp.Step, cp.ImageWord = step, iinst.WordHash(iinst.NewWord())
		cp.HostKeys.Rescue = hostKeyLine(rescue.PublicKey())
		if step == StepVerify {
			cp.HostKeys.Image = hostKeyLine(image.PublicKey())
		}
		return cp
	}
	foreign := farSystem{key: image, says: "2026.12.01\nword " + iinst.NewWord() + "\n"}
	const word, imageKey = "it shows another word", "the new system may not have booted, look at the server's console: the server shows the host key of UMP's rescue system"
	for name, c := range map[string]struct {
		step Step
		runs []farSystem
		want string
		then Step
	}{
		"another word, then cut":            {StepWaitImage, []farSystem{foreign, {drops: true}}, word, StepWaitImage},
		"another word, then never let in":   {StepWaitImage, []farSystem{foreign, {key: image, stalls: true}}, word, StepWaitImage},
		"another word, then down":           {StepWaitImage, []farSystem{foreign, {dial: errSilent}}, "i/o timeout", StepWaitImage},
		"the provider's, then cut":          {StepWaitImage, []farSystem{{key: rescue}, {drops: true}}, "the host key of the provider's rescue system", StepWaitImage},
		"the provider's to the end":         {StepWaitImage, []farSystem{{key: rescue}}, "the jump did not take", StepLoadImage},
		"UMP's rescue system, then cut":     {StepVerify, []farSystem{{key: image}, {drops: true}}, imageKey, StepVerify},
		"UMP's rescue system, then no way":  {StepVerify, []farSystem{{key: image}, {dial: syscall.ENETUNREACH}}, imageKey, StepVerify},
		"cut, then UMP's rescue system":     {StepVerify, []farSystem{{drops: true}, {key: image}}, "the reboot did not take", StepReboot},
		"UMP's rescue system to the end":    {StepVerify, []farSystem{{key: image}}, "the reboot did not take", StepReboot},
		"UMP's rescue system, then down":    {StepVerify, []farSystem{{key: image}, {dial: errSilent}}, "the new system may not have booted", StepVerify},
		"UMP's rescue system, then another": {StepVerify, []farSystem{{key: image}, {key: newSigner(t), stalls: true}}, "the new system may not have booted", StepVerify},
		"the new system, which hangs":       {StepVerify, []farSystem{{key: newSigner(t), hangs: true}}, "the new system may not have booted", StepVerify},
		"UMP's rescue system, which hangs":  {StepWaitImage, []farSystem{{key: image, hangs: true}}, "did not answer within 20s", StepWaitImage},
		"cut, then a system that hangs":     {StepWaitImage, []farSystem{{drops: true}, {drops: true}, {key: image, hangs: true}}, "did not answer within 20s", StepWaitImage},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFarRig(t)
			synctest.Test(t, func(t *testing.T) {
				f := newFarServer(t, 300*time.Millisecond, 0, func(at time.Duration) farSystem {
					return c.runs[min(int(at/(8*time.Second)), len(c.runs)-1)]
				})
				r.reaches(f)
				cp := at(r, c.step)
				run := WaitImage
				if c.step == StepVerify {
					run = Verify
				}
				err := run(context.Background(), r.in, &cp)
				if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), c.want) && !(c.want == "i/o timeout" && errors.Is(err, context.DeadlineExceeded)) || cp.Step != c.then {
					t.Errorf("%v, at %s, want %q at %s", err, cp.Step, c.want, c.then)
				}
				f.inTime(t)
			})
		})
	}
}

// TestVerifyRepeatsNoReboot: a reboot that took is not sent again where a
// program waits in short calls, the first try still met UMP's rescue system,
// and the ones after it say nothing of the server: something on the way takes
// the connections and cuts them until the new system is up, or the way there
// is gone for as long.
func TestVerifyRepeatsNoReboot(t *testing.T) {
	for name, meanwhile := range map[string]farSystem{
		"cut":    {drops: true},
		"no way": {dial: syscall.ENETUNREACH},
	} {
		t.Run(name, func(t *testing.T) {
			image, system := newSigner(t), newSigner(t)
			r := newFarRig(t)
			r.in.Waits = Waits{System: 30 * time.Second, Poll: 2 * time.Second}
			synctest.Test(t, func(t *testing.T) {
				f := newFarServer(t, 50*time.Millisecond, 0, func(at time.Duration) farSystem {
					switch {
					case at < 2*time.Second:
						return farSystem{key: image}
					case at < 200*time.Second:
						return meanwhile
					}
					return farSystem{key: system, says: "Debian GNU/Linux 12 (bookworm)\n/dev/sda2\n"}
				})
				r.reaches(f)
				cp, err := Start(r.in)
				if err != nil {
					t.Fatal(err)
				}
				cp.Step, cp.HostKeys.Image, cp.HostKeys.System = StepVerify, hostKeyLine(image.PublicKey()), hostKeyLine(system.PublicKey())
				for range 10 {
					if err = Run(context.Background(), r.in, &cp); err == nil {
						break
					}
					if !errors.Is(err, ErrWaited) || cp.Step != StepVerify {
						t.Errorf("at %s after %s: %v", cp.Step, time.Since(f.began), err)
					}
				}
				if calls := r.p.Calls(); err != nil || cp.Step != StepDone || len(calls) != 0 {
					t.Errorf("%v, at %s, the provider was asked for %q", err, cp.Step, calls)
				}
			})
		})
	}
}

// TestAskRoot: a system says over a slow connection what it runs from, in
// one question that has its own time, whatever the login took.
func TestAskRoot(t *testing.T) {
	key, host := newSigner(t), newSigner(t)
	ask := func(t *testing.T, ctx context.Context, s farSystem) (RootAnswer, error, time.Duration) {
		s.key = host
		f := newFarServer(t, 300*time.Millisecond, 5*time.Second, func(time.Duration) farSystem { return s })
		c, err := Dial(ctx, Target{Address: "203.0.113.10", User: "admin", Signers: []ssh.Signer{key}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()), Dial: f.dial})
		if err != nil {
			return RootAnswer{}, err, 0
		}
		defer c.Close()
		began := time.Now()
		a, err := AskRoot(ctx, c)
		if got := f.commands(); len(got) != 0 && !slices.Equal(got, []string{iinst.RescueProbe}) {
			t.Errorf("it ran %q", got)
		}
		return a, err, time.Since(began)
	}
	const debian = "Debian GNU/Linux 12 (bookworm)"
	slow := farSystem{takes: 25 * time.Second}
	for name, c := range map[string]struct {
		system farSystem
		want   RootAnswer
		is     []error
		err    string
	}{
		"in memory":          {system: farSystem{}.system("memory"), want: RootAnswer{Place: RootInMemory, System: debian, Kernel: "Linux"}},
		"on a disk":          {system: farSystem{}.system(diskRoot), want: RootAnswer{Place: RootOnDisk, On: "ext4 on /dev/sda1", System: debian, Kernel: "Linux"}},
		"cannot tell":        {system: farSystem{}.system("unsure overlay that writes nowhere"), want: RootAnswer{On: "overlay that writes nowhere", System: debian, Kernel: "Linux"}},
		"does not say why":   {system: farSystem{}.system(""), want: RootAnswer{On: "it does not say", System: debian, Kernel: "Linux"}},
		"FreeBSD":            {system: farSystem{says: iinst.RescueAnswerHead + "\n1001\n\nFreeBSD\n"}, want: RootAnswer{On: "it does not say", Kernel: "FreeBSD"}},
		"slow":               {system: slow.system(diskRoot), want: RootAnswer{Place: RootOnDisk, On: "ext4 on /dev/sda1", System: debian, Kernel: "Linux"}},
		"control characters": {system: farSystem{}.system("disk ext4\x1b[31m on /dev/sda1"), want: RootAnswer{Place: RootOnDisk, On: "ext4 [31m on /dev/sda1", System: debian, Kernel: "Linux"}},
		"no answer":          {system: farSystem{says: "Welcome\n"}, is: []error{ErrNoAnswer}, err: "the system did not say what it runs from: the probe brought no answer"},
		"an exit status":     {system: farSystem{status: 126}, is: []error{ErrNoAnswer}, err: "the system did not say what it runs from: the probe ended with exit status 126"},
		"never ends":         {system: farSystem{hangs: true}, is: []error{ErrNoAnswer, context.DeadlineExceeded}},
		"lets nobody in":     {system: farSystem{denies: true}, is: []error{ErrAuth}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, err, took := ask(t, context.Background(), c.system)
				if a != c.want || (err != nil) != (c.is != nil) || c.err != "" && err.Error() != c.err || took > probeTimeout {
					t.Errorf("%+v, %v after %s", a, err, took)
				}
				for _, is := range []error{ErrNoAnswer, ErrAuth, context.DeadlineExceeded} {
					if errors.Is(err, is) != slices.Contains(c.is, is) {
						t.Errorf("matches %q: %v: %v", is, errors.Is(err, is), err)
					}
				}
			})
		})
	}

	// the program's own end is not the system's
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err, _ := ask(t, ctx, farSystem{hangs: true}); err != context.DeadlineExceeded {
			t.Errorf("the context ends: %v", err)
		}
	})
}
