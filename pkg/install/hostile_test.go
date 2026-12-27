// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// The tests of servers that do what no SSH server does, to hold a program
// that uses the library for good. The end of the time that a call has is the
// server's to choose (late), so that no test depends on how fast it runs.

// hostileServer lets every key in and has exec deal with the exec requests of
// a session, the answer included. Everything else it does as a server does.
func hostileServer(t *testing.T, exec func(r *ssh.Request, ch ssh.Channel, conn *hostileConn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(newSigner(t))
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { conn.Close() })
			go func() {
				defer conn.Close()
				hc := &hostileConn{ears: &ears{Conn: conn}}
				var chans <-chan ssh.NewChannel
				var reqs <-chan *ssh.Request
				var err error
				if hc.Conn, chans, reqs, err = ssh.NewServerConn(hc.ears, cfg); err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, creqs, err := nc.Accept()
					if err != nil {
						return
					}
					go func() {
						for r := range creqs {
							if r.Type == "exec" {
								go exec(r, ch, hc)
							} else {
								r.Reply(false, nil)
							}
						}
					}()
				}
			}()
		}
	}()
	return ln.Addr().String()
}

// hostileConn is a hostileServer's side of a connection.
type hostileConn struct {
	ssh.Conn
	*ears
}

// ears is a connection whose owner takes what comes and hears nothing of it,
// once it is deaf.
type ears struct {
	net.Conn
	deaf atomic.Bool
}

func (e *ears) Read(b []byte) (int, error) {
	for {
		n, err := e.Conn.Read(b)
		if err != nil || !e.deaf.Load() {
			return n, err
		}
	}
}

func (c *hostileConn) Close() error { return c.ears.Close() }

// nonsense sends an end of the command that says nothing, and more requests
// than x/crypto keeps for somebody who does not read them. It returns once
// they were read, or nobody reads any more.
func (c *hostileConn) nonsense(ch ssh.Channel, end string) {
	ch.SendRequest(end, false, nil)
	for range 100 {
		ch.SendRequest("x@example.com", false, nil)
	}
	read := make(chan struct{})
	go func() {
		c.SendRequest("x@example.com", true, nil)
		close(read)
	}()
	select {
	case <-read:
	case <-time.After(200 * time.Millisecond):
	}
}

// enterHostile logs in to a hostileServer, with what target says.
func enterHostile(t *testing.T, addr string, target Target) *Client {
	t.Helper()
	target.Address, target.Signers, target.HostKeyCallback = addr, []ssh.Signer{newSigner(t)}, ssh.InsecureIgnoreHostKey()
	c, err := Dial(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { go c.Close() })
	return c
}

// returns ends the test when f does not return.
func returns(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s does not return", what)
	}
}

// overIn fails unless a command ended with its context.
func overIn(t *testing.T, status int, err error) {
	t.Helper()
	if status != -1 || !errors.Is(err, context.Canceled) || err.Error() != context.Canceled.Error() {
		t.Errorf("got %d, %v, want -1, %v", status, err, context.Canceled)
	}
}

// inSSH counts the goroutines of x/crypto, of both sides.
func inSSH() int {
	buf := make([]byte, 4<<20)
	n := 0
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "golang.org/x/crypto/ssh.") {
			n++
		}
	}
	return n
}

// TestHostileNonsense: a server that sends an end which cannot be read, and
// more requests than x/crypto keeps, holds no command when its time is over,
// whether it answered the command before or not, and nothing of the connection
// stays behind. Its nonsense is an error as ever where the command ends.
func TestHostileNonsense(t *testing.T) {
	for _, end := range []string{"exit-status", "exit-signal"} {
		for _, when := range []string{"before the answer", "after the answer"} {
			t.Run(end+", "+when, func(t *testing.T) {
				before := inSSH()
				ctx, late := context.WithCancel(t.Context())
				defer late()
				addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
					if when == "after the answer" {
						r.Reply(true, nil)
					}
					conn.nonsense(ch, end)
					late()
				})
				c := enterHostile(t, addr, Target{KeepAlive: -1})
				returns(t, "Run", func() {
					status, err := c.Run(ctx, "true", nil, nil, nil)
					overIn(t, status, err)
				})
				returns(t, "Close", func() { c.Close() })
				for give := time.Now().Add(10 * time.Second); inSSH() > before; time.Sleep(10 * time.Millisecond) {
					if time.Now().After(give) {
						t.Fatalf("%d goroutines of the connection stay behind", inSSH()-before)
					}
				}
			})
		}
		t.Run(end+", and the command ends", func(t *testing.T) {
			addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
				r.Reply(true, nil)
				ch.Write([]byte("said"))
				conn.nonsense(ch, end)
				ch.Close()
			})
			c := enterHostile(t, addr, Target{KeepAlive: -1})
			returns(t, "Output", func() {
				out, status, err := c.Output(t.Context(), "true")
				if out != "said" || status != -1 || err == nil || errors.Is(err, ErrConnectionLost) || !strings.HasPrefix(err.Error(), "ssh: ") {
					t.Errorf("got %q, %d, %v", out, status, err)
				}
			})
		})
	}
}

// wire is a connection between the library and a server that a test spoils.
type wire struct {
	net.Conn
	// blocked: the server takes nothing any more, until the connection is
	// closed.
	blocked atomic.Bool
	closed  chan struct{}
	once    sync.Once
	// stuck: nothing comes from it any more, not even that it was closed. So
	// x/crypto looks from outside where a server brought it to a stop.
	stuck atomic.Bool
	freed chan struct{}
}

func newWire(t *testing.T) *wire {
	w := &wire{closed: make(chan struct{}), freed: make(chan struct{})}
	t.Cleanup(func() { close(w.freed) })
	return w
}

func (w *wire) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, network, addr)
	w.Conn = conn
	return w, err
}

func (w *wire) Read(b []byte) (int, error) {
	n, err := w.Conn.Read(b)
	if w.stuck.Load() {
		<-w.freed
		return 0, io.EOF
	}
	return n, err
}

func (w *wire) Write(b []byte) (int, error) {
	if w.blocked.Load() {
		<-w.closed
		return 0, net.ErrClosed
	}
	return w.Conn.Write(b)
}

func (w *wire) Close() error {
	w.once.Do(func() { close(w.closed) })
	return w.Conn.Close()
}

// TestHostileTakesNothing: a server that takes nothing any more, neither the
// input of the command nor the end of its session, holds no command when its
// time is over.
func TestHostileTakesNothing(t *testing.T) {
	for name, stdin := range map[string]io.Reader{
		"without input": nil,
		"with input":    endless{},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, late := context.WithCancel(t.Context())
			defer late()
			w, out := newWire(t), &listener{got: make(chan struct{})}
			addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
				r.Reply(true, nil)
				ch.Write([]byte("x"))
				<-out.got
				if stdin != nil {
					io.ReadFull(ch, make([]byte, 64<<10))
				}
				w.blocked.Store(true)
				late()
			})
			c := enterHostile(t, addr, Target{KeepAlive: -1, Dial: w.dial})
			returns(t, "Run", func() {
				status, err := c.Run(ctx, "true", stdin, out, nil)
				overIn(t, status, err)
			})
			returns(t, "Close", func() { c.Close() })
		})
	}
}

// listener is an output that says when the first of it came: the command runs.
type listener struct {
	once sync.Once
	got  chan struct{}
}

func (l *listener) Write(b []byte) (int, error) {
	l.once.Do(func() { close(l.got) })
	return len(b), nil
}

// endless is an input without an end.
type endless struct{}

func (endless) Read(b []byte) (int, error) { return len(b), nil }

// TestHostileStuck: where x/crypto itself does not notice that the connection
// was closed, a call ends all the same: with its context, or after Close and
// after the keepalives gave the server up.
func TestHostileStuck(t *testing.T) {
	key := newSigner(t)
	t.Run("the login", func(t *testing.T) {
		t.Parallel()
		w := newWire(t)
		w.stuck.Store(true)
		addr := hostileServer(t, nil)
		ctx, late := context.WithCancel(t.Context())
		returns(t, "Dial", func() {
			_, err := Dial(ctx, Target{Address: addr, Signers: []ssh.Signer{key}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
				defer late()
				return w.dial(ctx, network, addr)
			}})
			if want := "ssh root@" + addr + ": context canceled"; err == nil || !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("got %v, want %s", err, want)
			}
		})
	})
	for _, at := range []string{"before the answer", "after the answer"} {
		for _, by := range []string{"the context", "Close", "the keepalives"} {
			t.Run(at+", "+by, func(t *testing.T) {
				t.Parallel()
				ctx, late := context.WithCancel(t.Context())
				defer late()
				w, out := newWire(t), &listener{got: make(chan struct{})}
				var c *Client
				addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
					if at == "after the answer" {
						r.Reply(true, nil)
						ch.Write([]byte("x"))
						<-out.got
					}
					w.stuck.Store(true)
					ch.Write([]byte("x")) // (for the read under way)
					switch by {
					case "the context":
						late()
					case "Close":
						c.Close()
					}
				})
				target := Target{KeepAlive: -1, Dial: w.dial}
				if by == "the keepalives" {
					target.KeepAlive = 50 * time.Millisecond
				}
				c = enterHostile(t, addr, target)
				returns(t, "Run", func() {
					status, err := c.Run(ctx, "true", nil, out, nil)
					switch by {
					case "the context":
						overIn(t, status, err)
					case "Close":
						if status != -1 || err != ErrConnectionLost {
							t.Errorf("got %d, %v", status, err)
						}
					default:
						if status != -1 || !errors.Is(err, ErrConnectionLost) || !strings.HasSuffix(err.Error(), ": the server stopped answering") {
							t.Errorf("got %d, %v", status, err)
						}
					}
				})
				returns(t, "Close", func() { c.Close() })
				returns(t, "the next Run", func() {
					status, err := c.Run(t.Context(), "true", nil, nil, nil)
					if status != -1 || !errors.Is(err, ErrConnectionLost) {
						t.Errorf("after Close: got %d, %v", status, err)
					}
				})
			})
		}
	}
}

// lateWriter counts what is written to it after its command is over.
type lateWriter struct {
	listener
	over atomic.Bool
	late atomic.Int64
}

func (w *lateWriter) Write(b []byte) (int, error) {
	if w.over.Load() {
		w.late.Add(1)
	}
	return w.listener.Write(b)
}

// TestHostileWritesOn: a server that does not end the session, and goes on
// with its output, writes nothing to the caller once Run returned.
func TestHostileWritesOn(t *testing.T) {
	sent := make(chan struct{})
	returned := make(chan struct{})
	addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
		r.Reply(true, nil)
		conn.deaf.Store(true)
		for after := 0; after < 50; {
			ch.Write([]byte("out"))
			ch.Stderr().Write([]byte("err"))
			select {
			case <-returned:
				after++
			default:
			}
			time.Sleep(time.Millisecond)
		}
		close(sent)
	})
	c := enterHostile(t, addr, Target{KeepAlive: -1})
	ctx, late := context.WithCancel(t.Context())
	defer late()
	stdout, stderr := &lateWriter{listener: listener{got: make(chan struct{})}}, &lateWriter{listener: listener{got: make(chan struct{})}}
	go func() {
		<-stdout.got
		<-stderr.got
		late()
	}()
	returns(t, "Run", func() {
		status, err := c.Run(ctx, "true", nil, stdout, stderr)
		stdout.over.Store(true)
		stderr.over.Store(true)
		close(returned)
		overIn(t, status, err)
	})
	returns(t, "the server", func() { <-sent })
	time.Sleep(50 * time.Millisecond) // for the last of it to come
	if n := stdout.late.Load() + stderr.late.Load(); n != 0 {
		t.Errorf("%d writes after Run returned", n)
	}
}

// heldWriter holds its first Write until it may go on.
type heldWriter struct {
	listener
	goOn   chan struct{}
	writes atomic.Int64
}

func (w *heldWriter) Write(b []byte) (int, error) {
	w.writes.Add(1)
	w.listener.Write(b)
	<-w.goOn
	return len(b), nil
}

// TestHeldWrite: a caller that does not take the output holds Run no longer
// than a server, and gets nothing more once Run returned.
func TestHeldWrite(t *testing.T) {
	returned, sent := make(chan struct{}), make(chan struct{})
	addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
		r.Reply(true, nil)
		conn.deaf.Store(true)
		ch.Write([]byte("out"))
		<-returned
		for range 50 {
			ch.Write([]byte("out"))
			ch.Stderr().Write([]byte("err"))
			time.Sleep(time.Millisecond)
		}
		close(sent)
	})
	c := enterHostile(t, addr, Target{KeepAlive: -1})
	ctx, late := context.WithCancel(t.Context())
	defer late()
	stdout := &heldWriter{listener: listener{got: make(chan struct{})}, goOn: make(chan struct{})}
	stderr := &lateWriter{listener: listener{got: make(chan struct{})}}
	go func() {
		<-stdout.got
		late()
	}()
	returns(t, "Run", func() {
		status, err := c.Run(ctx, "true", nil, stdout, stderr)
		stderr.over.Store(true)
		close(returned)
		overIn(t, status, err)
	})
	returns(t, "the server", func() { <-sent })
	time.Sleep(50 * time.Millisecond) // for the last of it to come
	close(stdout.goOn)
	time.Sleep(50 * time.Millisecond)
	if n := stdout.writes.Load(); n != 1 {
		t.Errorf("%d writes to stdout, want the first alone", n)
	}
	if n := stderr.late.Load(); n != 0 {
		t.Errorf("%d writes to stderr after Run returned", n)
	}
}

// TestHeldWriteOfAGoneConnection: the context ends Run also where x/crypto did
// not notice that the connection was closed, and the caller does not take what
// came before.
func TestHeldWriteOfAGoneConnection(t *testing.T) {
	w := newWire(t)
	stdout := &heldWriter{listener: listener{got: make(chan struct{})}, goOn: make(chan struct{})}
	addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
		r.Reply(true, nil)
		ch.Write([]byte("out"))
		<-stdout.got
		w.stuck.Store(true)
		ch.Write([]byte("out")) // (for the read under way)
	})
	c := enterHostile(t, addr, Target{KeepAlive: 50 * time.Millisecond, Dial: w.dial})
	ctx, late := context.WithCancel(t.Context())
	defer late()
	go func() {
		<-c.client.Gone()
		time.Sleep(100 * time.Millisecond) // for Run to see it before
		late()
	}()
	returns(t, "Run", func() {
		status, err := c.Run(ctx, "true", nil, stdout, nil)
		overIn(t, status, err)
	})
	close(stdout.goOn)
	time.Sleep(50 * time.Millisecond)
	if n := stdout.writes.Load(); n != 1 {
		t.Errorf("%d writes to stdout, want the first alone", n)
	}
}

// turningKey is the host key of a server that shows another one once it
// turned.
type turningKey struct {
	ssh.Signer
	next   ssh.Signer
	turned atomic.Bool
}

func (k *turningKey) key() ssh.Signer {
	if k.turned.Load() {
		return k.next
	}
	return k.Signer
}

func (k *turningKey) PublicKey() ssh.PublicKey { return k.key().PublicKey() }

func (k *turningKey) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	return k.key().Sign(rand, data)
}

// TestHostileHostKey: HostKey is the first host key that a server shows, also
// where it shows another one with new keys while Dial logs in. That one is
// checked as well.
func TestHostileHostKey(t *testing.T) {
	key := &turningKey{Signer: newSigner(t), next: newSigner(t)}
	first, next := ssh.FingerprintSHA256(key.PublicKey()), ssh.FingerprintSHA256(key.next.PublicKey())
	again := make(chan struct{})
	srv := newFakeServer(t, func() *ssh.ServerConfig {
		cfg := &ssh.ServerConfig{Config: ssh.Config{RekeyThreshold: 1 << 10}}
		cfg.AddHostKey(key)
		var login ssh.ServerPreAuthConn
		cfg.PreAuthConnCallback = func(conn ssh.ServerPreAuthConn) { login = conn }
		cfg.PublicKeyCallback = func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			// new keys are due after the second banner, and the answer goes
			// with them
			key.turned.Store(true)
			for range 3 {
				login.SendAuthBanner(strings.Repeat("x", 1<<10))
			}
			<-again
			return nil, nil
		}
		return cfg
	}, nil)
	var checked []string // (one check at a time, both before Dial returns)
	returns(t, "Dial", func() {
		c, err := Dial(t.Context(), Target{Address: srv.addr(), Signers: []ssh.Signer{newSigner(t)}, HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if checked = append(checked, ssh.FingerprintSHA256(key)); len(checked) == 2 {
				close(again)
			}
			return nil
		}})
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		if want := []string{first, next}; !slices.Equal(checked, want) {
			t.Errorf("checked %q, want %q", checked, want)
		}
		if got := ssh.FingerprintSHA256(c.HostKey()); got != first {
			t.Errorf("HostKey is %s, want %s", got, first)
		}
	})
}

// slowWriter takes its time for the first write.
type slowWriter struct {
	buf   bytes.Buffer
	takes time.Duration
	once  sync.Once
}

func (w *slowWriter) Write(b []byte) (int, error) {
	w.once.Do(func() { time.Sleep(w.takes) })
	return w.buf.Write(b)
}

// TestClosedWithOutput: what a server said before the connection was closed
// reaches a caller that takes it slowly, longer after that than anybody waits
// for x/crypto.
func TestClosedWithOutput(t *testing.T) {
	const most = 1 << 20
	var c *Client
	addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
		r.Reply(true, nil)
		ch.Write(bytes.Repeat([]byte("x"), most))
		conn.SendRequest("x@example.com", true, nil) // (all of it was read)
		c.Close()
	})
	c = enterHostile(t, addr, Target{KeepAlive: -1})
	out := &slowWriter{takes: 2 * time.Second}
	returns(t, "Run", func() {
		status, err := c.Run(t.Context(), "true", nil, out, nil)
		if status != -1 || err != ErrConnectionLost || out.buf.Len() != most {
			t.Errorf("got %d, %v, and %d bytes, want %d", status, err, out.buf.Len(), most)
		}
	})
}

// counted counts what comes on a connection.
type counted struct {
	net.Conn
	came *atomic.Int64
}

func (c counted) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.came.Add(int64(n))
	return n, err
}

// TestHostileTry: a server that sends without an end in a try of a wait has
// its connection closed after maxTry.
func TestHostileTry(t *testing.T) {
	addr := hostileServer(t, func(r *ssh.Request, ch ssh.Channel, conn *hostileConn) {
		r.Reply(true, nil)
		for {
			if _, _, err := conn.SendRequest("x@example.com", false, make([]byte, 100<<10)); err != nil {
				return
			}
		}
	})
	var came atomic.Int64
	e := &RescueEntry{Signers: []ssh.Signer{newSigner(t)}, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		conn, err := new(net.Dialer).DialContext(ctx, network, addr)
		return counted{conn, &came}, err
	}}
	returns(t, "the try", func() {
		_, _, _, err := e.probe(t.Context(), time.Now().Add(time.Hour), "192.0.2.1", "root", ssh.InsecureIgnoreHostKey(), nil, "true", new(lastAnswer))
		if !errors.Is(err, ErrConnectionLost) || came.Load() != maxTry {
			t.Errorf("got %v after %d bytes, want %v after %d", err, came.Load(), ErrConnectionLost, maxTry)
		}
	})
}
