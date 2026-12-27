// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshconn

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"
)

// server is the other end of a connection. It lets everybody in.
type server struct {
	ssh.Conn
	*ears
	chans <-chan ssh.NewChannel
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

// pair is a connection and its other end.
func pair(t *testing.T) (client, server net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if client, err = net.Dial("tcp", ln.Addr().String()); err != nil {
		t.Fatal(err)
	}
	if server, err = ln.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Close() })
	return client, server
}

func newKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// serve gives a connection to a server, and the server once somebody is
// logged in; nil if nobody will be.
func serve(t *testing.T) (net.Conn, <-chan *server) {
	t.Helper()
	return serveAs(t, newKey(t), ssh.ServerConfig{})
}

func serveAs(t *testing.T, key ssh.Signer, cfg ssh.ServerConfig) (net.Conn, <-chan *server) {
	t.Helper()
	client, conn := pair(t)
	cfg.NoClientAuth = true
	cfg.AddHostKey(key)
	in := make(chan *server, 1)
	go func() {
		defer close(in)
		s := &server{ears: &ears{Conn: conn}}
		var reqs <-chan *ssh.Request
		var err error
		if s.Conn, s.chans, reqs, err = ssh.NewServerConn(s.ears, &cfg); err != nil {
			conn.Close()
			return
		}
		go ssh.DiscardRequests(reqs)
		in <- s
	}()
	return client, in
}

// logIn logs in to a server.
func logIn(t *testing.T, cfg ssh.ClientConfig) (*Client, *server) {
	t.Helper()
	conn, in := serve(t)
	cfg.HostKeyCallback = ssh.InsecureIgnoreHostKey()
	c, err := Login(t.Context(), conn, "192.0.2.1:22", &cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c, <-in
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

// TestEnds: Ends waits for f, and a moment longer than the context for one
// that ends with the connection; one that never does stays behind. A panic is
// the caller's.
func TestEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tt := range []struct {
			takes, limit time.Duration
			ended        bool
			want         time.Duration
		}{
			{time.Second, time.Minute, true, time.Second},
			{time.Minute + Grace/2, time.Minute, true, time.Minute + Grace/2},
			{time.Hour, time.Minute, false, time.Minute + Grace},
			{Grace / 2, 0, true, Grace / 2},
			{time.Hour, 0, false, Grace},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), tt.limit)
			began := time.Now()
			ended := Ends(ctx, func() { time.Sleep(tt.takes) })
			if took := time.Since(began); ended != tt.ended || took != tt.want {
				t.Errorf("%s within %s: ended %t after %s, want %t after %s", tt.takes, tt.limit, ended, took, tt.ended, tt.want)
			}
			cancel()
		}
		began := time.Now()
		if Soon(func() { time.Sleep(time.Hour) }) || time.Since(began) != Grace {
			t.Errorf("Soon took %s, want %s", time.Since(began), Grace)
		}
		func() {
			defer func() {
				if got := recover(); got != "broken" {
					t.Errorf("the caller got the panic %v", got)
				}
			}()
			Ends(t.Context(), func() { panic("broken") })
		}()
		time.Sleep(2 * time.Hour) // for those that stayed behind
	})
}

// TestSessionAsEver: however a command ends, a session says of it what it
// says on a connection of x/crypto alone.
func TestSessionAsEver(t *testing.T) {
	type request struct {
		kind    string
		payload []byte
	}
	status := func(n uint32) request {
		return request{"exit-status", ssh.Marshal(struct{ Status uint32 }{n})}
	}
	signal := func(name, message string) request {
		return request{"exit-signal", ssh.Marshal(struct {
			Signal      string
			CoreDumped  bool
			Error, Lang string
		}{name, false, message, "en"})}
	}
	c, srv := logIn(t, ssh.ClientConfig{})
	defer c.Close()
	theirs := &ssh.Client{Conn: c.conn.Conn}
	for name, tt := range map[string]struct {
		ends []request
		want string // a part of the error; "" for none
	}{
		"0":                          {[]request{status(0)}, ""},
		"1":                          {[]request{status(1)}, "exited with status 1"},
		"the highest":                {[]request{status(1<<32 - 1)}, "exited with status 4294967295"},
		"two":                        {[]request{status(3), status(0)}, ""},
		"none":                       {nil, "without exit status or exit signal"},
		"a signal":                   {[]request{signal("KILL", "")}, "exited with status 137 from signal"},
		"a signal with a message":    {[]request{signal("X@example.com", "no")}, "exited with status 128 from signal"},
		"a signal and a status":      {[]request{signal("TERM", ""), status(3)}, "exited with status 3 from signal"},
		"a status with more in it":   {[]request{{"exit-status", []byte{0, 0, 0, 2, 9}}}, "exited with status 2"},
		"a status without a number":  {[]request{{"exit-status", nil}, status(0)}, "malformed exit-status"},
		"a status cut":               {[]request{status(4), {"exit-status", []byte{0, 0, 0}}, status(0)}, "malformed exit-status"},
		"a signal without a name":    {[]request{{"exit-signal", nil}, status(0)}, "ssh: "},
		"a signal cut":               {[]request{{"exit-signal", []byte{0, 0, 0, 4, 'K', 'I'}}, status(0)}, "ssh: "},
		"a signal with more in it":   {[]request{{"exit-signal", append(signal("KILL", "").payload, 1)}, status(0)}, "ssh: "},
		"an unknown request, status": {[]request{{"x@example.com", nil}, status(5)}, "exited with status 5"},
	} {
		run := func(client *ssh.Client) error {
			go func() {
				nc, ok := <-srv.chans
				if !ok {
					return
				}
				ch, reqs, err := nc.Accept()
				if err != nil {
					return
				}
				(<-reqs).Reply(true, nil)
				go ssh.DiscardRequests(reqs)
				for _, r := range tt.ends {
					ch.SendRequest(r.kind, false, r.payload)
				}
				ch.Close()
			}()
			s, err := client.NewSession()
			if err != nil {
				t.Error(err)
				return nil
			}
			defer s.Close()
			return s.Run("true")
		}
		returns(t, name, func() {
			got, want := run(c.Client), run(theirs)
			if fmt.Sprintf("%T %v", got, got) != fmt.Sprintf("%T %v", want, want) {
				t.Errorf("%s: got %T %v, and x/crypto says %T %v", name, got, got, want, want)
			}
			if tt.want == "" && got != nil || tt.want != "" && (got == nil || !strings.Contains(got.Error(), tt.want)) {
				t.Errorf("%s: got %v, want %q", name, got, tt.want)
			}
		})
	}
}

// stuck counts the clients in which x/crypto stands still for good: it waits
// for new keys to answer a server, and reads no more.
func stuck() int {
	buf := make([]byte, 4<<20)
	goroutines := strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n")
	waiting := func(function, state string) int {
		n := 0
		for _, g := range goroutines {
			if first, _, _ := strings.Cut(g, "\n"); strings.Contains(first, "["+state) && strings.Contains(g, "ssh."+function+"(") {
				n++
			}
		}
		return n
	}
	return min(waiting("(*Client).handleChannelOpens", "sync.Cond.Wait"),
		waiting("(*mux).loop", "chan send"), waiting("(*handshakeTransport).readLoop", "chan send"))
}

// TestNoNewKeys: a server that does not answer when x/crypto asks it for new
// keys, and has it answer all the time, brings it to a stop in which it does
// not notice that the connection is closed. The calls here end, and the
// connection is Gone.
func TestNoNewKeys(t *testing.T) {
	before := stuck()
	c, srv := logIn(t, ssh.ClientConfig{Config: ssh.Config{RekeyThreshold: 64 << 10}})
	srv.deaf.Store(true)
	for range 1000 {
		go srv.OpenChannel("x@example.com", make([]byte, 1<<10))
	}
	for give := time.Now().Add(20 * time.Second); stuck() == before; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(give) {
			t.Fatal("x/crypto does not stand still")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	returns(t, "NewSession", func() {
		if Ends(ctx, func() { c.NewSession() }) {
			t.Error("the session was opened, or refused")
		}
	})
	select {
	case <-c.Gone():
		t.Error("the connection is gone before its Close")
	default:
	}
	returns(t, "Close", func() { c.Close() })
	returns(t, "Gone", func() { <-c.Gone() })
}

// countedKey counts the key exchanges in which a server shows it.
type countedKey struct {
	ssh.Signer
	shown atomic.Int64
}

func (k *countedKey) Sign(rand io.Reader, data []byte) (*ssh.Signature, error) {
	k.shown.Add(1)
	return k.Signer.Sign(rand, data)
}

// TestNewKeysAfter: x/crypto does not ask for new keys after 1 GiB, which it
// does by itself with ChaCha20: a server would have to send much more to bring
// it to the stop of TestNoNewKeys.
func TestNewKeysAfter(t *testing.T) {
	if testing.Short() {
		t.Skip("sends 1 GiB")
	}
	key := &countedKey{Signer: newKey(t)}
	conn, in := serveAs(t, key, ssh.ServerConfig{Config: ssh.Config{RekeyThreshold: 1 << 40}})
	c, err := Login(t.Context(), conn, "192.0.2.1:22", &ssh.ClientConfig{
		Config:          ssh.Config{Ciphers: []string{ssh.CipherChaCha20Poly1305}},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	srv := <-in
	piece := make([]byte, 250<<10)
	for sent := 0; sent <= 1<<30+len(piece); sent += len(piece) {
		if _, _, err := srv.SendRequest("x@example.com", false, piece); err != nil {
			t.Fatal(err)
		}
	}
	// (its answer comes after new keys, where it asked for them)
	if _, _, err := srv.SendRequest("x@example.com", true, nil); err != nil {
		t.Fatal(err)
	}
	if n := key.shown.Load(); n != 1 {
		t.Errorf("%d key exchanges, want 1", n)
	}
}

// TestNotGone: a connection that ends as it should is not Gone, whoever
// ended it.
func TestNotGone(t *testing.T) {
	for _, by := range []string{"the client", "the server"} {
		c, srv := logIn(t, ssh.ClientConfig{})
		if by == "the server" {
			srv.Conn.Close()
			returns(t, "Wait", func() { c.Wait() })
		}
		returns(t, "Close", func() { c.Close() })
		returns(t, "Wait", func() { c.Wait() })
		time.Sleep(Grace + 100*time.Millisecond)
		select {
		case <-c.Gone():
			t.Errorf("closed by %s, and gone", by)
		default:
		}
	}
}

// spoiled is a connection that does not do what a connection should.
type spoiled struct {
	net.Conn
	// read is closed once a Read may go on, also after Close.
	read chan struct{}
	// closes gets every Close, which returns once close is closed.
	closes, close chan struct{}
}

func spoil(conn net.Conn) *spoiled {
	return &spoiled{Conn: conn, read: make(chan struct{}), closes: make(chan struct{}, 10), close: make(chan struct{})}
}

func (s *spoiled) Read(b []byte) (int, error) {
	<-s.read
	return s.Conn.Read(b)
}

func (s *spoiled) Close() error {
	s.closes <- struct{}{}
	<-s.close
	return nil
}

func (*spoiled) SetDeadline(time.Time) error { return errors.ErrUnsupported }

// TestLoginEnds: a login ends with its context, also on a connection that
// does not end when it is closed; and the host key is nobody's to check then.
func TestLoginEnds(t *testing.T) {
	conn, _ := serve(t)
	s := spoil(conn)
	defer close(s.close)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var checked atomic.Bool
	returns(t, "Login", func() {
		c, err := Login(ctx, s, "192.0.2.1:22", &ssh.ClientConfig{HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error {
			checked.Store(true)
			return nil
		}})
		if c != nil || err != context.Canceled {
			t.Errorf("got %v, %v, want %v", c, err, context.Canceled)
		}
	})
	<-s.closes    // by Login
	close(s.read) // what stayed behind goes on
	returns(t, "the login", func() { <-s.closes })
	if checked.Load() {
		t.Error("the host key was checked after Login returned")
	}
}

// mute is a connection that takes nothing any more once it is held, and does
// not end then.
type mute struct {
	net.Conn
	held atomic.Bool
	free chan struct{}
}

func (m *mute) Write(b []byte) (int, error) {
	if m.held.Load() {
		<-m.free
	}
	return m.Conn.Write(b)
}

// TestLoginWaitsForCheck: Login does not return while the host key is
// checked, which is not the server's doing, and says then why it failed. It
// waits no longer than Grace for x/crypto after that.
func TestLoginWaitsForCheck(t *testing.T) {
	errNotIt := errors.New("not this key")
	for _, tt := range []struct {
		name  string
		check error
		held  bool
		want  string
	}{
		{"a key that is refused", errNotIt, false, "ssh: handshake failed: not this key"},
		{"a key that is taken", nil, false, "ssh: handshake failed: "},
		{"a connection that does not end", nil, true, "context canceled"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			conn, _ := serve(t)
			m := &mute{Conn: conn, free: make(chan struct{})}
			defer close(m.free)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			checked := false // (the race detector looks as well)
			returns(t, "Login", func() {
				c, err := Login(ctx, m, "192.0.2.1:22", &ssh.ClientConfig{HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error {
					cancel()
					time.Sleep(Grace + 200*time.Millisecond)
					m.held.Store(tt.held)
					checked = true
					return tt.check
				}})
				if c != nil || err == nil || !strings.HasPrefix(err.Error(), tt.want) || tt.check != nil && !errors.Is(err, tt.check) {
					t.Errorf("got %v, %v, want %s", c, err, tt.want)
				}
				if !checked {
					t.Error("Login did not wait for the check")
				}
			})
		})
	}
}

// TestCloseReturns: Close returns on a connection that does not end.
func TestCloseReturns(t *testing.T) {
	conn, _ := serve(t)
	s := spoil(conn)
	close(s.read)
	defer close(s.close)
	c, err := Login(t.Context(), s, "192.0.2.1:22", &ssh.ClientConfig{HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err != nil {
		t.Fatal(err)
	}
	returns(t, "Close", func() { c.Close() })
	returns(t, "Gone", func() { <-c.Gone() })
}

// flood is a server that sends as much as anybody takes, and takes nothing
// until it is told to.
type flood struct {
	net.Conn
	take chan struct{}
}

func (*flood) Read(b []byte) (int, error) { return len(b), nil }

func (f *flood) Write(b []byte) (int, error) {
	<-f.take
	return len(b), nil
}

// TestLine: a server sends no more than maxLogin until somebody is logged in.
// Then it sends as much as it likes, unless it takes no answers: beyond
// maxAhead the rest comes slowly then, and it still comes.
func TestLine(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const piece = 32 << 10
		server := &flood{take: make(chan struct{})}
		l := &line{Conn: server}
		b := make([]byte, piece)
		var came int64
		read := func(most int64) (time.Duration, error) {
			began := time.Now()
			for start := came; came-start < most; {
				n, err := l.Read(b)
				if err != nil {
					return time.Since(began), err
				}
				came += int64(n)
			}
			return time.Since(began), nil
		}
		if _, err := read(maxLogin + piece); err != errMaxLogin || came != maxLogin {
			t.Errorf("nobody is logged in: %d bytes and %v, want %d and %v", came, err, maxLogin, errMaxLogin)
		}
		l.loggedIn.Store(true)
		if took, err := read(1 << 30); took != 0 || err != nil {
			t.Errorf("a server that takes what comes: 1 GiB took %s, %v", took, err)
		}
		var writes sync.WaitGroup
		writes.Go(func() { l.Write([]byte("an answer")) })
		synctest.Wait()
		if took, err := read(maxAhead); took != 0 || err != nil {
			t.Errorf("a server that takes nothing: the first %d bytes took %s, %v", maxAhead, took, err)
		}
		read(piece)
		if took, err := read(10 * tricklePiece); took != 10*trickleEvery || err != nil {
			t.Errorf("a server that takes nothing: %d bytes more took %s, %v, want %s", 10*tricklePiece, took, err, 10*trickleEvery)
		}
		close(server.take)
		writes.Wait()
		if took, err := read(1 << 30); took != 0 || err != nil {
			t.Errorf("a server that takes it at last: 1 GiB took %s, %v", took, err)
		}
	})
}

// TestBounded: no more comes than was agreed.
func TestBounded(t *testing.T) {
	c := Bounded(&flood{}, 100)
	b := make([]byte, 64)
	for _, want := range []int{64, 36} {
		if n, err := c.Read(b); n != want || err != nil {
			t.Errorf("got %d, %v, want %d", n, err, want)
		}
	}
	if n, err := c.Read(b); n != 0 || err != errBounded {
		t.Errorf("got %d, %v, want %v", n, err, errBounded)
	}
}
