// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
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

	// it answers on, on port 22, where it was told
	r = newKeepRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		return 0, c.Line == iinst.HaltCommand(false, false)
	}})
	r.in.RunningPort, r.in.Waits.Shutdown = 2222, 200*time.Millisecond
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	r.notReset(cp, err, "db-01 did not shut down within "+fmtWait(200*time.Millisecond)+". Nothing was written and it was not reset: stop what hangs there, or choose another way")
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

// TestShutdownKnownHostKey: a program that knows the server's host key has
// nobody else shut down in its place, also one that answered before the arm
// already.
func TestShutdownKnownHostKey(t *testing.T) {
	errNotIt := errors.New("not the key of the last look")
	knows := func(keys ...ssh.PublicKey) (ssh.HostKeyCallback, *[]string) {
		var asked []string
		return func(host string, remote net.Addr, key ssh.PublicKey) error {
			if remote == nil {
				return errors.New("no address")
			}
			asked = append(asked, key.Type())
			if slices.ContainsFunc(keys, func(k ssh.PublicKey) bool { return bytes.Equal(k.Marshal(), key.Marshal()) }) {
				return nil
			}
			return errNotIt
		}, &asked
	}
	run := func(r *rig) (Checkpoint, error) {
		cp, err := Start(r.in)
		if err != nil {
			r.t.Fatal(err)
		}
		return cp, Run(context.Background(), r.in, &cp)
	}
	const all, notKnown = "arm,shutdown,reset,entry,install,reboot", "db-01 could not be shut down: what answers there is not known as its system ("

	for i, want := range []string{"ssh-ed25519", "ssh-ed25519 ecdsa-sha2-nistp256"} {
		t.Run("it has the key as "+want, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			var asked *[]string
			r.in.RunningHostKey, asked = knows(r.m.HostKeys(installtest.SystemRunning)[i])
			if _, err := run(r); err != nil || r.effects() != all {
				t.Fatalf("%v, %s\n%s", err, r.effects(), r.lines())
			}
			if got := strings.Join(*asked, " "); got != want {
				t.Errorf("asked about %s", got)
			}
			r.check()
		})
	}
	t.Run("the way is gone between two types", func(t *testing.T) {
		r := newKeepRig(t, installtest.Options{})
		check, _ := knows(r.m.HostKeys(installtest.SystemRunning)[1])
		var fail, failed bool
		r.in.RunningHostKey = func(host string, remote net.Addr, key ssh.PublicKey) error {
			err := check(host, remote, key)
			fail = err != nil && !failed
			return err
		}
		r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if fail {
				fail, failed = false, true
				return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ETIMEDOUT}
			}
			return r.m.Dial(ctx, network, addr)
		}
		if _, err := run(r); err != nil || !failed || r.effects() != all {
			t.Fatalf("%v, failed %v, %s\n%s", err, failed, r.effects(), r.lines())
		}
		r.check()
	})
	t.Run("the way is gone after a key that is refused", func(t *testing.T) {
		r := newKeepRig(t, installtest.Options{})
		r.in.Waits.Down = 100 * time.Millisecond
		var gone bool
		r.in.RunningHostKey = func(string, net.Addr, ssh.PublicKey) error {
			gone = true
			return errNotIt
		}
		r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if gone {
				return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
			}
			return r.m.Dial(ctx, network, addr)
		}
		cp, err := run(r)
		if !errors.Is(err, errNotIt) || !errors.Is(err, syscall.ECONNREFUSED) {
			t.Errorf("%v", err)
		}
		r.notReset(cp, err, "db-01 could not be shut down: the login on port 22 failed (ssh root@"+r.in.address()+":22: dial tcp: connection refused), and a host key that port 22 showed is not known as its system's (host key ssh-ed25519 "+ssh.FingerprintSHA256(r.m.HostKey(installtest.SystemRunning))+": not the key of the last look). Nothing was written and it was not reset: let the installation in on port 22, or switch the server off, and call again. If a rescue system answers on port 22, start the server from its disks first")
	})
	t.Run("another server answers", func(t *testing.T) {
		r := newKeepRig(t, installtest.Options{})
		other, err := installtest.Start(installtest.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		other.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
		var asked *[]string
		r.in.RunningHostKey, asked = knows(r.m.HostKeys(installtest.SystemRunning)...)
		r.in.Dial = other.Dial
		cp, err := run(r)
		if !errors.Is(err, errNotIt) {
			t.Errorf("%v", err)
		}
		r.notReset(cp, err, "db-01 could not be shut down: what answers there is not known as its system (host key ssh-ed25519 "+ssh.FingerprintSHA256(other.HostKey(installtest.SystemRunning))+": not the key of the last look). Nothing was written and it was not reset: look at what answers at "+r.in.address()+". If it is a rescue system, start the server from its disks, or switch it off, and call again")
		if got := strings.Join(*asked, " "); got != "ssh-ed25519 ecdsa-sha2-nistp256" || r.effects() != "arm,disarm" || other.Count("shutdown") != 0 {
			t.Errorf("asked about %s; the side effects: %s, there %d shutdowns", got, r.effects(), other.Count("shutdown"))
		}
	})
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("on port 22 beside the system's own/%v", closed), func(t *testing.T) {
			// another server on 22, and on the system's port nothing, or the
			// system, whose user has no shell
			r := newKeepRig(t, installtest.Options{RunningPort: 2222})
			other, err := installtest.Start(installtest.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			other.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
			r.in.RunningPort, r.in.Waits.Down = 2222, 100*time.Millisecond
			r.in.RunningHostKey, _ = knows(r.m.HostKeys(installtest.SystemRunning)...)
			why := "dial tcp: connection refused"
			if closed {
				why = "it did not say who logged in (exit status 1)"
				r.m.Configure(func(o *installtest.Options) {
					o.Exec = func(c *installtest.Command) (int, bool) {
						fmt.Fprintln(c.Stdout, "This account is closed.")
						return 1, true
					}
				})
			}
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				switch {
				case strings.HasSuffix(addr, ":22"):
					return other.Dial(ctx, network, addr)
				case closed:
					return r.m.Dial(ctx, network, addr)
				}
				return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
			}
			cp, err := run(r)
			if !errors.Is(err, errNotIt) {
				t.Errorf("%v", err)
			}
			r.notReset(cp, err, "db-01 could not be shut down: the login on port 2222 failed ("+why+"), and a host key that port 22 showed is not known as its system's (host key ssh-ed25519 "+ssh.FingerprintSHA256(other.HostKey(installtest.SystemRunning))+": not the key of the last look). Nothing was written and it was not reset: let the installation in on port 2222, or switch the server off, and call again. If a rescue system answers on port 22, start the server from its disks first")
			if r.effects() != "arm,disarm" || other.Count("shutdown") != 0 {
				t.Errorf("the side effects: %s, there %d shutdowns", r.effects(), other.Count("shutdown"))
			}
		})
	}
	for _, types := range []string{"both types", "one type"} {
		t.Run("another server answers since the arm/"+types, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			other, err := installtest.Start(installtest.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			other.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
			there := other.Dial
			if types == "one type" {
				// not that of the key that was read before the arm
				there, _ = keyServer(t, ecSigner(t, elliptic.P256()))
			}
			r.in.RunningHostKey, _ = knows(r.m.HostKeys(installtest.SystemRunning)...)
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if r.count("arm") > 0 {
					return there(ctx, network, addr)
				}
				return r.m.Dial(ctx, network, addr)
			}
			cp, err := run(r)
			if !errors.Is(err, errNotIt) || !strings.HasPrefix(err.Error(), notKnown) {
				t.Fatalf("%v", err)
			}
			r.notReset(cp, err, err.Error())
			if other.Count("shutdown") != 0 {
				t.Error("another server was shut down")
			}
		})
	}
	t.Run("the login is refused", func(t *testing.T) {
		r := newKeepRig(t, installtest.Options{})
		r.in.RunningHostKey, _ = knows(r.m.HostKeys(installtest.SystemRunning)[1])
		key := newSigner(t)
		r.in.Signers, r.in.Keys = []ssh.Signer{key}, nil
		r.in.Spec.Users[0].Keys = []string{hostKeyLine(key.PublicKey())}
		cp, err := run(r)
		if !errors.Is(err, ErrAuth) || !strings.HasPrefix(err.Error(), "db-01 could not be shut down: its system does not let the installation in to do it (") {
			t.Fatalf("%v", err)
		}
		r.notReset(cp, err, err.Error())
	})
}

// keyServer is an SSH server with these host keys that lets everybody in and
// runs nothing. n counts the connections to it.
func keyServer(t *testing.T, keys ...ssh.Signer) (dial func(ctx context.Context, network, addr string) (net.Conn, error), n *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	for _, k := range keys {
		cfg.AddHostKey(k)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				if _, chans, reqs, err := ssh.NewServerConn(conn, cfg); err == nil {
					go ssh.DiscardRequests(reqs)
					for c := range chans {
						c.Reject(ssh.Prohibited, "it runs nothing")
					}
				}
				conn.Close()
			}()
		}
	}()
	n = &atomic.Int32{}
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		n.Add(1)
		return (&net.Dialer{}).DialContext(ctx, network, ln.Addr().String())
	}, n
}

func ecSigner(t *testing.T, curve elliptic.Curve) ssh.Signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestDialRunning: the login finds the one host key that the program knows
// among those that the server has, with a connection for each that is refused
// and one more: a firewall may count them.
func TestDialRunning(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	ed, before := newSigner(t), newSigner(t)
	ec256, ec384 := ecSigner(t, elliptic.P256()), ecSigner(t, elliptic.P384())
	errNotIt := errors.New("not the key of the last look")
	for _, c := range []struct {
		name  string
		has   []ssh.Signer
		shown ssh.Signer // before the login
		knows ssh.Signer // nil: another server's
		asked string
		dials int32
		err   error // else errNotIt where it knows none
	}{
		{"the one that it showed", []ssh.Signer{ed, rs}, ed, ed, "ssh-ed25519", 1, nil},
		{"the last type", []ssh.Signer{ed, rs}, ed, rs, "ssh-ed25519 ssh-rsa", 2, nil},
		{"after two others", []ssh.Signer{rs, ec384, ed}, ed, rs, "ssh-ed25519 ecdsa-sha2-nistp384 ssh-rsa", 3, nil},
		{"the first type", []ssh.Signer{ed, rs}, rs, ed, "ssh-rsa ssh-ed25519", 2, nil},
		{"none", []ssh.Signer{ed, ec256, rs}, ed, nil, "ssh-ed25519 ecdsa-sha2-nistp256 ssh-rsa", 4, nil},
		{"none, and it has one", []ssh.Signer{ed}, ed, nil, "ssh-ed25519", 2, nil},
		{"none, and it has no key of the type that was shown", []ssh.Signer{ec256, rs}, before, nil, "ecdsa-sha2-nistp256", 1, nil},
		{"another one than was shown", []ssh.Signer{ec256}, before, ec256, "ecdsa-sha2-nistp256", 1, errOtherHostKey},
	} {
		t.Run(c.name, func(t *testing.T) {
			dial, dials := keyServer(t, c.has...)
			var asked []string
			e := &RescueEntry{Machine: provider.Machine{IPv4: "203.0.113.10"}, Signers: []ssh.Signer{newSigner(t)}, Dial: dial, runningHostKey: func(_ string, _ net.Addr, key ssh.PublicKey) error {
				asked = append(asked, key.Type())
				if c.knows != nil && bytes.Equal(key.Marshal(), c.knows.PublicKey().Marshal()) {
					return nil
				}
				return errNotIt
			}}
			got, err := e.dialRunning(context.Background(), login{"root", 22}, hostKeyLine(c.shown.PublicKey()))
			if err == nil {
				got.Close()
			}
			want := c.err
			if c.knows == nil {
				want = errNotIt
				if other, ok := err.(*otherServerError); !ok || other.port != 22 || !bytes.Equal(other.key.Marshal(), c.has[0].PublicKey().Marshal()) {
					t.Errorf("the key that was refused: %v", err)
				}
			}
			if !errors.Is(err, want) || (err == nil) != (want == nil) {
				t.Errorf("the login: %v", err)
			}
			if got := strings.Join(asked, " "); got != c.asked || dials.Load() != c.dials {
				t.Errorf("asked about %s over %d connections, not about %s over %d", got, dials.Load(), c.asked, c.dials)
			}
		})
	}
}

// TestShutdownWayOut: the server is in the rescue system of an earlier
// attempt, whose key the program does not know. Somebody starts it from its
// disks, as the error says, and the next call goes on, also while the server
// starts.
func TestShutdownWayOut(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	r.p.Report, r.in.RescueHostKey = installtest.ReportNothing, ssh.InsecureIgnoreHostKey()
	r.in.RunningHostKey = ssh.FixedHostKey(r.m.HostKey(installtest.SystemRunning))
	r.in.Waits.Down = time.Minute
	if _, err := r.m.Arm([]string{hostKeyLine(r.key.PublicKey())}); err != nil {
		t.Fatal(err)
	}
	r.m.Reset()
	r.upWith(installtest.SystemRescue)
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "what answers there is not known as its system (") {
		t.Fatalf("%v", err)
	}
	r.m.PowerOff()
	r.m.Configure(func(o *installtest.Options) { o.BootDials, o.BootTime = 10, time.Hour })
	r.m.PowerOn()
	before := len(r.m.Effects())
	if err := Run(context.Background(), r.in, &cp); err != nil || strings.Join(r.m.Effects()[before:], ",") != "arm,shutdown,reset,entry,install,reboot" {
		t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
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
				} else if shut := r.m.System() == installtest.SystemHalted; shut != strings.Contains(err.Error(), "is shut down") {
					t.Errorf("%s runs: %v", r.m.System(), err)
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
	r.upWith(installtest.SystemRunning)
}

// upWith waits until the server has started this system.
func (r *rig) upWith(system string) {
	r.t.Helper()
	for deadline := time.Now().Add(time.Minute); r.m.System() != system; time.Sleep(5 * time.Millisecond) {
		if conn, err := r.m.Dial(context.Background(), "tcp", r.m.Address()+":22"); err == nil {
			conn.Close()
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s does not start: %s", system, r.m.System())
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

// TestShutdownStillAnswers: the program ends right after the system took the
// command to shut down. The system may answer for as long as a shutdown
// takes, and the next call waits for its end.
func TestShutdownStillAnswers(t *testing.T) {
	for _, report := range []installtest.Report{installtest.ReportMD5, installtest.ReportNothing} {
		for _, shows := range []string{"its host key", "nothing"} {
			t.Run(fmt.Sprintf("%v/%s", report, shows), func(t *testing.T) {
				var halts atomic.Int32
				r := newKeepRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
					if c.Line != iinst.HaltCommand(false, false) {
						return 0, false
					}
					halts.Add(1)
					return 0, true
				}})
				r.p.Report, r.in.RescueHostKey = report, ssh.InsecureIgnoreHostKey()
				r.in.Waits.Down, r.in.Waits.Shutdown = time.Millisecond, time.Minute
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				r.onRecord(func(cp Checkpoint) error {
					if cp.Phase == PhaseShutdown && cp.Rescue.Halted {
						cancel()
					}
					return nil
				})
				cp, err := Start(r.in)
				if err != nil {
					t.Fatal(err)
				}
				if err := Run(ctx, r.in, &cp); !errors.Is(err, context.Canceled) || !cp.Rescue.Halted || cp.Phase != PhaseShutdown {
					t.Fatalf("%v, %+v, %+v", err, cp, cp.Rescue)
				}
				dials := 0
				r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if dials++; dials == 40 {
						r.m.PowerOff() // it is down
					}
					if dials < 40 && shows == "nothing" {
						conn, ended := net.Pipe()
						ended.Close()
						return conn, nil
					}
					return r.m.Dial(ctx, network, addr)
				}
				if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != "arm,power-off,reset,entry,install,reboot" || halts.Load() != 1 {
					t.Errorf("%v, %s, told %d times\n%s", err, r.effects(), halts.Load(), r.lines())
				}
				r.check()
			})
		}
	}
}

// saysArmed is a provider that answers whether its rescue system is armed as
// says does, which gets the truth.
type saysArmed struct {
	*installtest.Provider
	says func(armed bool) bool
}

func (p saysArmed) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	on, err := p.Provider.RescueEnabled(ctx, m)
	return p.says(on), err
}

// atReset calls f once, at the first record of a server that is down and
// waits for its reset.
func (r *rig) atReset(f func() error) {
	var once sync.Once
	r.onRecord(func(cp Checkpoint) (err error) {
		if cp.Phase == PhaseReset && !cp.Started {
			once.Do(func() { err = f() })
		}
		return err
	})
}

// TestShutdownArmGone: the rescue system is not armed any more when a server
// that was shut down waits for its reset, which would start the old system.
// It is armed again first, and what runs there by then is not cut off.
func TestShutdownArmGone(t *testing.T) {
	ended := errors.New("the program ends")
	disarmed := func(r *rig) { r.m.Disarm() }
	for _, c := range []struct {
		name      string
		off, ends bool // the server is off at first; the program ends meanwhile
		meanwhile func(r *rig)
		want      string
	}{
		{"disarmed", false, false, disarmed, "arm,shutdown,disarm,arm,reset,entry,install,reboot"},
		{"disarmed between two calls", false, true, disarmed, "arm,shutdown,disarm,arm,reset,entry,install,reboot"},
		{"the server was off", true, false, disarmed, "arm,disarm,arm,reset,entry,install,reboot"},
		{"the server was off, between two calls", true, true, disarmed, "arm,disarm,arm,reset,entry,install,reboot"},
		{"started into the rescue system", false, false, func(r *rig) {
			r.m.PowerOff()
			r.m.PowerOn()
			r.upWith(installtest.SystemRescue)
		}, "arm,shutdown,power-off,power-on,entry,install,reboot"},
		{"started from its disks", false, false, (*rig).startedAgain, "arm,shutdown,disarm,power-off,power-on,arm,shutdown,reset,entry,install,reboot"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{Off: c.off})
			r.atReset(func() error {
				c.meanwhile(r)
				if c.ends {
					return ended
				}
				return nil
			})
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(context.Background(), r.in, &cp)
			if c.ends {
				if !errors.Is(err, ended) {
					t.Fatalf("%v", err)
				}
				cp = r.last()
				err = Run(context.Background(), r.in, &cp)
			}
			if err != nil || r.effects() != c.want {
				t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
			}
			r.check()
		})
	}
}

// noKeys is a provider that reports the host keys of its rescue systems, but
// for the arm none.
type noKeys struct {
	*installtest.Provider
	arms, none int
}

func (p *noKeys) EnableRescue(ctx context.Context, m provider.Machine, o provider.RescueOptions) (*provider.RescueInfo, error) {
	info, err := p.Provider.EnableRescue(ctx, m, o)
	if p.arms++; info != nil && p.arms == p.none {
		info.HostKeys, info.HostKeyFingerprints = nil, nil
	}
	return info, err
}

// TestShutdownStartsOver: the step starts over with a server that was shut
// down for it. Where the server is down still it needs no other shutdown, also
// where the rescue system is not armed any more. What was started since is
// shut down first, and where nobody can tell nothing is done.
func TestShutdownStartsOver(t *testing.T) {
	lost := func(r *rig) {
		r.p.Fail("Reboot", &provider.APIError{Provider: "installtest", Status: 504, Message: "gateway timeout"})
	}
	const again = ",arm,reset,entry,install,reboot"
	for _, c := range []struct {
		name  string
		setup func(r *rig)
		calls int   // that fail
		is    error // the last one's
		then  func(r *rig)
		want  string
	}{
		{"the reset is lost, and the arm runs out", lost, 2, ErrLookAtServer, func(r *rig) { r.m.Disarm() }, "arm,shutdown,disarm" + again},
		{"the reset is lost, and somebody starts the server", lost, 2, ErrLookAtServer, (*rig).startedAgain, "arm,shutdown,disarm,power-off,power-on,arm,shutdown,reset,entry,install,reboot"},
		{"nothing comes up after an arm that reboots", func(r *rig) {
			r.p.ArmReboots = true
			r.m.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
		}, 1, ErrLookAtServer, func(r *rig) {
			r.m.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
		}, "shutdown,arm,reset,disarm,reset,shutdown,arm,reset,entry,install,reset"},
		{"the second arm reports no host keys", func(r *rig) {
			r.in.Provider = &noKeys{Provider: r.p, none: 2}
			r.atReset(func() error { r.m.Disarm(); return nil })
		}, 1, ErrNoHostKey, func(*rig) {}, "arm,shutdown,disarm,arm,disarm" + again},
		{"an arm that reboots reports no host keys, and the old system starts", func(r *rig) {
			r.p.ArmReboots = true
			r.in.Provider = &noKeys{Provider: r.p, none: 1}
			r.m.Configure(func(o *installtest.Options) { o.BootDials, o.BootTime = 1<<20, time.Hour })
			dial := r.in.Dial
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				c, err := dial(ctx, network, addr)
				if err != nil && r.m.System() == installtest.SystemBooting {
					err = &net.OpError{Op: "dial", Net: network, Err: errors.New("i/o timeout")}
				}
				return c, err
			}
		}, 2, ErrRefused, func(r *rig) {
			r.m.Configure(func(o *installtest.Options) { o.BootTime = time.Millisecond })
			r.upWith(installtest.SystemRunning)
		}, "shutdown,arm,reset,reset,shutdown,arm,reset,entry,install,reset"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			r.in.Waits.Down, r.in.Waits.Rescue = 50*time.Millisecond, 100*time.Millisecond
			c.setup(r)
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			for range c.calls {
				err = Run(context.Background(), r.in, &cp)
			}
			if !errors.Is(err, c.is) {
				t.Fatalf("%v", err)
			}
			c.then(r)
			cp.Restart()
			if cp.Rescue.Down {
				// a way that fails says nothing about the server
				broken, before := r.breakable(), r.effects()
				broken(errNoNetwork)
				if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrWaited) || !cp.Rescue.Down || r.effects() != before {
					t.Errorf("without a way: %v, %+v, %s", err, cp.Rescue, r.effects())
				}
				broken(nil)
			}
			r.in.Waits.Rescue = 5 * time.Second
			r.onRecord(func(cp Checkpoint) error {
				if cp.Step == StepReboot {
					r.in.Waits.Down = time.Minute // the new system may boot by itself
				}
				return nil
			})
			if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != c.want {
				t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
			}
			r.neverCut()
			r.check()
		})
	}
}

// TestShutdownArmFails: the provider refuses what comes before the reset, or
// reports no host keys. The error says so where the server's system is shut
// down by then.
func TestShutdownArmFails(t *testing.T) {
	no := &provider.APIError{Provider: "installtest", Status: 403, Message: "not granted"}
	const shut, refused = "account one: the system of db-01 is shut down, and ", " failed: installtest: not granted (HTTP 403)"
	late := func(r *rig, method string) {
		r.in.Waits.Rescue = 50 * time.Millisecond
		r.m.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
		r.onRecord(func(cp Checkpoint) error {
			if cp.Phase == PhaseWait {
				r.p.Fail(method, no)
			}
			return nil
		})
	}
	for _, c := range []struct {
		name  string
		setup func(r *rig)
		over  bool // the step waits in vain, and starts over
		want  string
	}{
		{"the arm", func(r *rig) { r.p.Fail("EnableRescue", no) }, false, "account one: installtest: not granted (HTTP 403)"},
		{"the second arm", func(r *rig) {
			r.atReset(func() error {
				r.m.Disarm()
				r.p.Fail("EnableRescue", no)
				return nil
			})
		}, false, shut + "arming the rescue system" + refused},
		{"an arm that reboots", func(r *rig) {
			r.p.ArmReboots = true
			r.p.Fail("EnableRescue", no)
		}, false, shut + "arming the rescue system" + refused},
		{"the disarm", func(r *rig) { late(r, "DisableRescue") }, true, shut + "disarming the rescue system" + refused},
		{"switching it off", func(r *rig) {
			r.p.ArmReboots = true
			late(r, "DisableRescue")
		}, true, shut + "switching the rescue system off" + refused},
		{"no host keys", func(r *rig) {
			r.atReset(func() error { r.m.Disarm(); return nil })
			r.in.Provider = &noKeys{Provider: r.p, none: 2}
		}, false, "; the rescue system was disarmed, nothing was reset, and the system of db-01 is shut down"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			r.in.Waits.Down = 50 * time.Millisecond
			c.setup(r)
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(context.Background(), r.in, &cp)
			if c.over {
				if !errors.Is(err, ErrLookAtServer) {
					t.Fatalf("%v", err)
				}
				cp.Restart()
				err = Run(context.Background(), r.in, &cp)
			}
			if err == nil || !strings.HasSuffix(err.Error(), c.want) || strings.HasPrefix(c.want, "account") && err.Error() != c.want {
				t.Errorf("%v\nnot: %s", err, c.want)
			}
			if down := r.m.System() == installtest.SystemHalted; down != strings.Contains(c.want, "is shut down") {
				t.Errorf("%s runs", r.m.System())
			}
			r.check(err)
		})
	}
}

// TestShutdownArmUnknown: a server that was shut down is not reset while its
// provider does not say that the rescue system is armed, and keeps its place.
func TestShutdownArmUnknown(t *testing.T) {
	const all = "arm,shutdown,reset,entry,install,reboot"
	waits := func(r *rig, cp Checkpoint) {
		t.Helper()
		if last := r.last(); r.count("reset") != 0 || r.count("shutdown") != 1 || !r.m.Armed() || cp.Phase != PhaseReset || cp.Started || !cp.Rescue.Down || last.Phase != PhaseReset || last.Started {
			t.Errorf("%s, armed %v, %+v, %+v", r.effects(), r.m.Armed(), cp, cp.Rescue)
		}
	}

	// it does not answer
	away := errors.New("the provider is away")
	r := newKeepRig(t, installtest.Options{})
	r.atReset(func() error { r.p.Fail("RescueEnabled", away); return nil })
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := Run(context.Background(), r.in, &cp)
		if !errors.Is(err, away) || err.Error() != "account one: the system of db-01 is shut down, and it was not reset, since whether the rescue system is still armed cannot be told: the provider is away" {
			t.Errorf("%v", err)
		}
		waits(r, cp)
		r.p.Fail("RescueEnabled", away)
	}
	r.p.RescueEnabled(context.Background(), r.in.Machine) // (takes the error that is left)
	if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != all {
		t.Errorf("it answers again: %v, %s\n%s", err, r.effects(), r.lines())
	}
	r.check()

	// it always says that nothing is armed
	r = newKeepRig(t, installtest.Options{})
	r.in.Provider = saysArmed{r.p, func(bool) bool { return r.count("arm") > 5 }} // (a step that arms on and on ends)
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		err := Run(context.Background(), r.in, &cp)
		if !errors.Is(err, ErrWaited) || errors.Is(err, ErrRefused) || !strings.HasSuffix(err.Error(), "the provider says that its rescue system of db-01 is not armed, also after it was armed again. The system of db-01 is shut down, and it was not reset: look at it at its provider; calling again goes on from here") || r.count("arm") != 2+i {
			t.Errorf("%v, %s", err, r.effects())
		}
		waits(r, cp)
	}
	r.in.Provider = r.p
	if err := Run(context.Background(), r.in, &cp); err != nil || r.count("shutdown") != 1 || r.count("reset") != 1 {
		t.Errorf("it says what is so: %v, %s\n%s", err, r.effects(), r.lines())
	}
	r.check()

	// its answer lags behind the arm
	r = newKeepRig(t, installtest.Options{})
	asked := 0
	r.in.Provider = saysArmed{r.p, func(armed bool) bool {
		if armed {
			asked++
		}
		return asked > 5
	}}
	r.in.Waits.Down = time.Minute
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != all {
		t.Errorf("it lags: %v, %s\n%s", err, r.effects(), r.lines())
	}
	r.check()
}

// TestShutdownKeyOfTheLogin: before the arm nothing showed the key of the
// system that lets the installation in, and the provider reports none. The
// key that the login saw then tells that system from the rescue system, once
// somebody starts it from its disks after the reset.
func TestShutdownKeyOfTheLogin(t *testing.T) {
	ended := errors.New("the program ends")
	for _, c := range []struct {
		name string
		port int // RunningPort; on 2222 the old system runs another SSH server
		ends bool
	}{
		{"nothing answers before the arm", 22, false},
		{"nothing answers before the arm, and the program ends", 22, true},
		{"another key on its port", 2222, false},
		{"another key on its port, and the program ends", 2222, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			guest, err := installtest.Start(installtest.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer guest.Close()
			r.p.Report, r.in.RescueHostKey = installtest.ReportNothing, ssh.InsecureIgnoreHostKey()
			r.in.RunningPort, r.in.Waits.Rescue = c.port, 200*time.Millisecond
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				switch {
				case strings.HasSuffix(addr, ":2222") && r.m.System() == installtest.SystemRunning:
					return guest.Dial(ctx, network, strings.Replace(addr, ":2222", ":22", 1))
				case c.port == 22 && r.count("arm") == 0:
					return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("i/o timeout")}
				}
				return r.m.Dial(ctx, network, addr)
			}
			again := false
			r.onRecord(func(cp Checkpoint) error {
				if cp.Phase != PhaseWait || again {
					return nil
				}
				again = true
				r.m.PowerOff()
				r.m.PowerOn()
				r.upWith(installtest.SystemRunning)
				if c.ends {
					return ended
				}
				return nil
			})
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(context.Background(), r.in, &cp)
			if c.ends {
				if !errors.Is(err, ended) {
					t.Fatalf("%v", err)
				}
				cp = r.last()
				err = Run(context.Background(), r.in, &cp)
			}
			if !errors.Is(err, ErrLookAtServer) || !strings.Contains(err.Error(), "db-01 still runs the system it ran before") || r.effects() != "arm,shutdown,reset,power-off,power-on" {
				t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
			}
			if cp.HostKeys.Running != hostKeyLine(r.m.HostKey(installtest.SystemRunning)) {
				t.Errorf("the key: %s", cp.HostKeys.Running)
			}
			r.check(err)
		})
	}
}

// TestShutdownEarlierKey: the key of the old system was seen, and the call
// that resets the server does not see it: it starts over in the provider's
// rescue system, which shows another one, or somebody switched the server off
// meanwhile. Once the old system starts after that reset, it is not taken for
// the rescue system, whose keys the provider does not report.
func TestShutdownEarlierKey(t *testing.T) {
	ended := errors.New("the program ends")
	restart := func(r *rig, system string) {
		r.m.PowerOff()
		r.m.PowerOn()
		r.upWith(system)
	}
	for _, c := range []struct {
		name  string
		setup func(r *rig)
		is    error // the first call's
		then  func(r *rig, cp *Checkpoint)
		ports []int // RunningPort
	}{
		{"the program ends before the reset", func(r *rig) {
			r.atReset(func() error { return ended })
		}, ended, func(r *rig, cp *Checkpoint) {
			restart(r, installtest.SystemRescue)
		}, []int{22, 2222}},
		{"the rescue system comes late", func(r *rig) {
			r.in.Waits.Rescue = time.Millisecond
			r.m.Configure(func(o *installtest.Options) { o.BootDials, o.BootTime = 1<<20, 200*time.Millisecond })
		}, ErrLookAtServer, func(r *rig, cp *Checkpoint) {
			r.upWith(installtest.SystemRescue)
			cp.Restart()
		}, []int{22, 2222}},
		{"somebody restarts the server while it shuts down", func(r *rig) {
			r.in.Waits.Shutdown = 300 * time.Millisecond
			var once sync.Once
			r.onRecord(func(cp Checkpoint) error {
				if cp.Phase == PhaseShutdown && cp.Rescue.Halted {
					once.Do(func() { restart(r, installtest.SystemRescue) })
				}
				return nil
			})
		}, ErrRefused, func(*rig, *Checkpoint) {}, []int{22, 2222}},
		{"the key is refused, and somebody switches the server off", func(r *rig) {
			r.in.RunningHostKey, r.in.Waits.Down = ssh.FixedHostKey(newSigner(r.t).PublicKey()), 100*time.Millisecond
		}, ErrRefused, func(r *rig, cp *Checkpoint) {
			r.m.PowerOff()
		}, []int{22, 2222, 2200}},
		{"an arm that reboots, and the old system does not come up without it", func(r *rig) {
			r.p.ArmReboots, r.in.Waits.Rescue, r.in.Waits.Shutdown, r.in.Waits.Down = true, 50*time.Millisecond, 100*time.Millisecond, 50*time.Millisecond
			r.m.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = true })
		}, ErrLookAtServer, func(r *rig, cp *Checkpoint) {
			cp.Restart()
			if err := Run(context.Background(), r.in, cp); !errors.Is(err, ErrRefused) || cp.HostKeys.Running != "" || r.effects() != "shutdown,arm,reset,disarm,reset" {
				r.t.Fatalf("%v, %s", err, r.effects())
			}
			r.m.PowerOff()
			r.m.Configure(func(o *installtest.Options) { o.ResetDoesNotTake = false })
		}, []int{22}},
	} {
		for _, port := range c.ports {
			t.Run(fmt.Sprintf("%s/%d", c.name, port), func(t *testing.T) {
				r := newKeepRig(t, installtest.Options{RunningPort: map[int]int{2222: 2222}[port]})
				r.p.Report, r.in.RescueHostKey, r.in.RunningPort = installtest.ReportNothing, ssh.InsecureIgnoreHostKey(), port
				r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if port == 2222 && r.m.System() == installtest.SystemRunning {
						// its SSH server listens on both
						addr = strings.TrimSuffix(strings.TrimSuffix(addr, ":22"), ":2222") + ":2222"
					}
					return r.m.Dial(ctx, network, addr)
				}
				c.setup(r)
				cp, err := Start(r.in)
				if err != nil {
					t.Fatal(err)
				}
				if err := Run(context.Background(), r.in, &cp); !errors.Is(err, c.is) {
					t.Fatalf("%v", err)
				}
				c.then(r, &cp)
				data, err := json.Marshal(cp)
				if err != nil {
					t.Fatal(err)
				}
				if cp, err = ParseCheckpoint(data); err != nil {
					t.Fatal(err)
				}

				r.in.Waits.Rescue = 200 * time.Millisecond
				r.m.Configure(func(o *installtest.Options) { o.BootDials, o.BootTime = 0, 0 })
				resets := r.count("reset")
				var once sync.Once
				r.onRecord(func(cp Checkpoint) error {
					if cp.Phase == PhaseWait {
						once.Do(func() { restart(r, installtest.SystemRunning) })
					}
					return nil
				})
				err = Run(context.Background(), r.in, &cp)
				if !errors.Is(err, ErrLookAtServer) || !strings.Contains(err.Error(), "db-01 still runs the system it ran before") || r.count("reset") != resets+1 || r.count("entry") != 0 {
					t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
				}
			})
		}
	}
}

// TestEarlierHostKeys: each key once, and the first ones stay.
func TestEarlierHostKeys(t *testing.T) {
	cp := Checkpoint{Rescue: &Rescue{}}
	var keys, want []string
	for range 12 {
		key := newSigner(t).PublicKey()
		keys, want = append(keys, hostKeyLine(key)), append(want, ssh.FingerprintSHA256(key))
	}
	for _, key := range keys {
		cp.runs(key)
		cp.runs(key)
		cp.runs(keys[0])
	}
	if got := cp.Rescue.EarlierHostKeys; !slices.Equal(got, want[:8]) || cp.HostKeys.Running != keys[0] {
		t.Errorf("%q of %q", got, want)
	}
}

// TestShutdownStartedIntoRescue: the person's start is the one that the
// rescue system was armed for: there is nothing to reset, where its host key
// proves it. Otherwise the step starts over with what runs there.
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
		want := "arm,shutdown,power-off,power-on,entry,install,reboot"
		if report == installtest.ReportNothing {
			want = "arm,shutdown,power-off,power-on,arm,shutdown,reset,entry,install,reboot"
		}
		if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != want {
			t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
		}
	}
}

// TestShutdownRestartedMeanwhile: somebody restarts the server while its
// system shuts down, which boots the rescue system that is armed. The
// installation goes on there where the provider reported its host keys.
// Otherwise nothing proves what answers, and the old system that comes back
// did not shut down.
func TestShutdownRestartedMeanwhile(t *testing.T) {
	restarted := func(t *testing.T, port int, report installtest.Report, hangs time.Duration, disarmed bool) (*rig, Checkpoint, error) {
		r := newKeepRig(t, installtest.Options{RunningPort: port, ShutdownTime: hangs})
		r.in.RunningPort = port
		r.p.Report = report
		r.in.RescueHostKey = ssh.InsecureIgnoreHostKey()
		r.in.RunningHostKey = ssh.FixedHostKey(r.m.HostKey(installtest.SystemRunning))
		r.in.Waits.Quiet = 5 * time.Second
		if report == installtest.ReportNothing {
			r.in.Waits.Shutdown = 500 * time.Millisecond
		}
		var once sync.Once
		r.onRecord(func(cp Checkpoint) error {
			if cp.Phase == PhaseShutdown && cp.Rescue.Halted {
				once.Do(func() {
					if disarmed {
						r.startedAgain()
						return
					}
					r.m.PowerOff()
					r.m.PowerOn()
					if report == installtest.ReportNothing {
						r.upWith(installtest.SystemRescue)
					}
				})
			}
			return nil
		})
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		return r, cp, Run(context.Background(), r.in, &cp)
	}
	const own = "db-01 took the command to shut down, and another system answers there now: somebody may have restarted it into the provider's rescue system. Nothing was written and it was not reset: start the server from its disks, or switch it off, and call again"
	const beside = "db-01 took the command to shut down, its port 2222 takes no connections any more, and another SSH server answers on port 22. Nothing was written and it was not reset: look at what runs there. If somebody restarted it into the provider's rescue system, start the server from its disks, or switch it off, and call again; else stop what hangs there"
	for _, c := range []struct {
		port  int
		hangs time.Duration
		want  string
	}{{22, 0, own}, {22, -1, own}, {2222, 0, beside}, {2222, -1, beside}} {
		r, _, err := restarted(t, c.port, installtest.ReportMD5, c.hangs, false)
		if err != nil || r.effects() != "arm,shutdown,power-off,power-on,entry,install,reboot" {
			t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
		}
		r.check()

		r, cp, err := restarted(t, c.port, installtest.ReportNothing, c.hangs, false)
		r.notReset(cp, err, c.want)
		if r.m.System() != installtest.SystemRescue {
			t.Errorf("%s runs", r.m.System())
		}

		r, cp, err = restarted(t, c.port, installtest.ReportNothing, c.hangs, true)
		r.notReset(cp, err, "db-01 did not shut down within "+fmtWait(500*time.Millisecond)+". Nothing was written and it was not reset: stop what hangs there, or choose another way")
		if r.m.System() != installtest.SystemRunning {
			t.Errorf("%s runs", r.m.System())
		}
	}
}

// TestShutdownNotTheRescueSystem: where the provider reports no host keys,
// nothing that answers before the reset is taken for its rescue system: not
// the system that was just told to shut down and still answers, and not
// another machine.
func TestShutdownNotTheRescueSystem(t *testing.T) {
	const all = "arm,shutdown,reset,entry,install,reboot"
	setup := func(t *testing.T, opts installtest.Options) (*rig, *installtest.Machine) {
		r := newKeepRig(t, opts)
		r.p.Report = installtest.ReportNothing
		other, err := installtest.Start(installtest.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { other.Close() })
		return r, other
	}
	// first remembers the first key that it is shown, and takes no other
	first := func() ssh.HostKeyCallback {
		var key []byte
		return func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if key == nil {
				key = k.Marshal()
			}
			if !bytes.Equal(key, k.Marshal()) {
				return errors.New("another key than the first one")
			}
			return nil
		}
	}
	for _, known := range []bool{false, true} {
		check := func(r *rig) {
			if known {
				r.in.RunningHostKey = ssh.FixedHostKey(r.m.HostKey(installtest.SystemRunning))
			}
		}
		t.Run(fmt.Sprintf("another machine/%v", known), func(t *testing.T) {
			r, other := setup(t, installtest.Options{})
			check(r)
			other.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
			r.in.RescueHostKey, r.in.Waits.Shutdown = ssh.InsecureIgnoreHostKey(), 500*time.Millisecond
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if r.count("shutdown") > 0 {
					return other.Dial(ctx, network, addr)
				}
				return r.m.Dial(ctx, network, addr)
			}
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(context.Background(), r.in, &cp)
			if err == nil || !strings.HasPrefix(err.Error(), "db-01 took the command to shut down, and another system answers there now") {
				t.Fatalf("%v", err)
			}
			r.notReset(cp, err, err.Error())
			if got := other.Effects(); len(got) != 0 {
				t.Errorf("done to the other machine: %s", got)
			}
		})
		for _, letsIn := range []bool{false, true} {
			t.Run(fmt.Sprintf("a guest on port 22/%v/%v", known, letsIn), func(t *testing.T) {
				r, guest := setup(t, installtest.Options{RunningPort: 2222})
				check(r)
				r.in.RunningPort, r.in.RescueHostKey = 2222, first()
				if letsIn {
					guest.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
				}
				r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if strings.HasSuffix(addr, ":22") && (r.m.System() == installtest.SystemRunning || r.m.System() == installtest.SystemStopping) {
						return guest.Dial(ctx, network, addr)
					}
					return r.m.Dial(ctx, network, addr)
				}
				cp, err := Start(r.in)
				if err != nil {
					t.Fatal(err)
				}
				if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != all || len(guest.Effects()) != 0 {
					t.Errorf("%v, %s, done to the guest: %s\n%s", err, r.effects(), guest.Effects(), r.lines())
				}
				r.check()
			})
		}
	}
	// the system answers for a moment after it took the command, on port 22,
	// where the installation got in beside a RunningPort that lets nobody in
	for _, cut := range []bool{false, true} {
		t.Run(fmt.Sprintf("the old system itself/%v", cut), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			// a call that is cut off by the command leaves nothing that says
			// that the system took it: the next one tells it again
			last := map[bool]int32{false: 1, true: 2}[cut]
			var told atomic.Int32
			r, closed := setup(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
				if c.System != installtest.SystemRunning || c.Line != iinst.HaltCommand(false, false) {
					return 0, false
				}
				told.Add(1)
				if cut {
					cancel()
				}
				return 0, true
			}})
			r.in.RunningPort, r.in.RescueHostKey, r.in.Waits.Shutdown = 2222, ssh.InsecureIgnoreHostKey(), time.Minute
			r.in.RunningHostKey = func(host string, a net.Addr, key ssh.PublicKey) error {
				return ssh.FixedHostKey(r.m.HostKey(installtest.SystemRunning))(host, a, key)
			}
			since := 0
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if strings.HasSuffix(addr, ":2222") && r.m.System() == installtest.SystemRunning {
					return closed.Dial(ctx, network, strings.Replace(addr, ":2222", ":22", 1))
				}
				if told.Load() == last && r.m.System() == installtest.SystemRunning {
					if since++; since == 20 {
						r.m.PowerOff() // it is down now
					}
				}
				return r.m.Dial(ctx, network, addr)
			}
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			err = Run(ctx, r.in, &cp)
			want := "arm,power-off,reset,entry,install,reboot"
			if cut {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("%v, %s", err, r.effects())
				}
				cp, want = r.last(), "arm,disarm,"+want
				err = Run(context.Background(), r.in, &cp)
			}
			if err != nil || r.effects() != want || told.Load() != last {
				t.Errorf("%v, %s, told %d times\n%s", err, r.effects(), told.Load(), r.lines())
			}
			r.check()
		})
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
