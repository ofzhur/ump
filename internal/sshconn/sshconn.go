// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package sshconn is golang.org/x/crypto/ssh for servers that nobody
// can trust: a server that was broken into, or one that is broken. Such
// a server can bring x/crypto to a stop from which it does not come back,
// also not when the connection is closed, and whoever waits for it then
// waits for good. The calls here end all the same, and all of ump that
// talks SSH through x/crypto logs in with Login.
//
// What can stay behind of a connection until the program ends, since
// only x/crypto could end it:
//
//   - when x/crypto asks for new keys (newKeysAfter), and the server does
//     not answer that, but has x/crypto answer it more than 64 times: the
//     goroutines of the connection, and output that nobody read any more,
//     which can take more than 90 MiB in packets of one byte. Only then the
//     connection is Gone;
//   - when the server breaks the protocol, or takes no answer until the
//     connection is closed, while 16 of its packets wait: four goroutines
//     and these packets, which are up to 256 KiB each. Every session on
//     the connection ends.
package sshconn

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"
)

// Grace is how long what waits for a server gets to end by itself once
// its connection is closed, or its time is over.
const Grace = time.Second

// Ends runs f, which waits for a server, and says whether f ended: it
// waits no longer than Grace after ctx ended. An f that did not end
// stays behind and may go on, so what it writes is nobody else's then. A
// panic of f is the caller's.
func Ends(ctx context.Context, f func()) bool {
	done := make(chan struct{})
	var panicked any
	go func() {
		defer close(done)
		defer func() { panicked = recover() }()
		f()
	}()
	select {
	case <-done:
	case <-ctx.Done():
		late := time.NewTimer(Grace)
		defer late.Stop()
		select {
		case <-done:
		case <-late.C:
			return false
		}
	}
	if panicked != nil {
		panic(panicked)
	}
	return true
}

// over is a context that ended.
var over = func() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}()

// Soon is Ends for an f that has no more time than Grace.
func Soon(f func()) bool { return Ends(over, f) }

// Client is an ssh.Client, made by Login. Its Close returns within Grace.
type Client struct {
	*ssh.Client
	conn *conn
}

// Gone is closed when the connection was closed and x/crypto did not
// notice that within Grace: what waits for the server then waits for
// good. In a connection that ended as it should, a session ends by
// itself, once its output was read, and none is opened any more (by
// x/crypto from v0.59.0 on).
func (c *Client) Gone() <-chan struct{} { return c.conn.gone }

// newKeysAfter is how much goes over a connection until x/crypto asks for
// new keys: as much as it takes with AES by itself. With ChaCha20 it asks
// after 1 GiB, which a server that wants to bring it to a stop there has
// soon sent. A server that wants new keys before asks for them itself.
const newKeysAfter = 64 << 30

// Login makes the SSH connection on nc and logs in, as
// ssh.NewClientConn does. When ctx ends first, nc is closed, and Login
// returns, within Grace, the error that came of it, or ctx's. The
// callback for the host key is not called any more once Login returned an
// error; Login waits for one that runs, and says then what came of it.
func Login(ctx context.Context, nc net.Conn, addr string, config *ssh.ClientConfig) (*Client, error) {
	// the deadline ends the login where the connection takes one, its
	// close on any connection (a jump host's channel takes no deadline)
	if deadline, ok := ctx.Deadline(); ok {
		nc.SetDeadline(deadline)
	}
	stop := context.AfterFunc(ctx, func() {
		nc.SetDeadline(time.Unix(1, 0))
		nc.Close()
	})
	var checking sync.Mutex
	returned := false
	cfg := *config
	if cfg.RekeyThreshold == 0 {
		cfg.RekeyThreshold = newKeysAfter
	}
	if check := config.HostKeyCallback; check != nil {
		cfg.HostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			checking.Lock()
			defer checking.Unlock()
			if returned {
				return errors.New("the login is over")
			}
			return check(hostname, remote, key)
		}
	}
	// over ends the checks, waits for one that runs, and says whether one did
	over := func() bool {
		runs := !checking.TryLock()
		if runs {
			checking.Lock()
		}
		returned = true
		checking.Unlock()
		return runs
	}
	l := &line{Conn: nc}
	var c *Client
	var err error
	done := make(chan struct{})
	ended := Ends(ctx, func() {
		defer close(done)
		sc, chans, reqs, failed := ssh.NewClientConn(l, addr, &cfg)
		if failed != nil {
			err = failed
			return
		}
		l.loggedIn.Store(true)
		c = newClient(sc, chans, reqs)
	})
	if !ended && !(over() && Soon(func() { <-done })) {
		return nil, ctx.Err() // (c and err belong to what stays behind)
	}
	if !stop() && err == nil {
		c.Close()
		err = ctx.Err()
	}
	if err != nil {
		over()
		return nil, err
	}
	nc.SetDeadline(time.Time{})
	return c, nil
}

// newClient is ssh.NewClient on a conn.
func newClient(sc ssh.Conn, chans <-chan ssh.NewChannel, reqs <-chan *ssh.Request) *Client {
	c := &conn{Conn: sc, ended: make(chan struct{}), gone: make(chan struct{})}
	go func() {
		// x/crypto closes reqs once it read all that came, and ended
		// every session
		ssh.DiscardRequests(reqs)
		close(c.ended)
	}()
	none := make(chan *ssh.Request)
	close(none)
	return &Client{Client: ssh.NewClient(c, chans, none), conn: c}
}

// conn is a connection of x/crypto that a server cannot bring to a stop
// with the requests of a session, and whose Close returns.
type conn struct {
	ssh.Conn
	ended chan struct{}
	gone  chan struct{}
	once  sync.Once
}

// Close closes the connection. (On a jump host's channel that waits for
// the jump host.)
func (c *conn) Close() error {
	c.once.Do(func() {
		time.AfterFunc(Grace, func() {
			select {
			case <-c.ended:
			default:
				close(c.gone)
			}
		})
	})
	var err error
	if !Soon(func() { err = c.Conn.Close() }) {
		return nil
	}
	return err
}

// OpenChannel opens a channel whose requests are read as long as the
// channel is there.
//
// ssh.Session does not do that: it stops at an exit status or an exit
// signal that it cannot read. 16 more requests, and x/crypto reads
// nothing of the connection any more, also not that it ended.
func (c *conn) OpenChannel(kind string, data []byte) (ssh.Channel, <-chan *ssh.Request, error) {
	ch, requests, err := c.Conn.OpenChannel(kind, data)
	if err != nil {
		return nil, nil, err
	}
	heard := make(chan *ssh.Request)
	go func() {
		defer close(heard)
		for r := range requests {
			heard <- r
			if unreadable(r) {
				ssh.DiscardRequests(requests)
			}
		}
	}()
	return ch, heard, nil
}

// unreadable says whether ssh.Session reads no request after r.
func unreadable(r *ssh.Request) bool {
	switch r.Type {
	case "exit-status":
		return len(r.Payload) < 4
	case "exit-signal":
		var signal struct {
			Signal      string
			CoreDumped  bool
			Error, Lang string
		}
		return ssh.Unmarshal(r.Payload, &signal) != nil
	}
	return false
}

// The bounds of what x/crypto holds of what a server sent. SSH's window
// bounds output that nobody has read, but x/crypto keeps each packet by
// itself: the window's 2 MiB in packets of one byte take more than 90
// MiB.
const (
	// maxLogin is how much a server may send until somebody is logged in:
	// keys, methods and a banner. An ordinary one sends a few KiB. Who waits
	// for a server logs in again and again, and what came of each login can
	// stay behind.
	maxLogin = 256 << 10
	// maxAhead is how much a server may send while it takes nothing of
	// what x/crypto answers, before the rest is only read at a trickle:
	// more than the window, so that a server that sends its output in
	// usual pieces does not come to it.
	maxAhead = 3 << 20
	// tricklePiece is read every trickleEvery then.
	tricklePiece = 4 << 10
	trickleEvery = 100 * time.Millisecond
)

var (
	errMaxLogin = errors.New("the server sent more than a login takes")
	errBounded  = errors.New("the server sent more than it was asked for")
)

// Bounded is nc for a login and a short command: a server that sends more
// than most bytes on it is read no further, and the connection ends.
func Bounded(nc net.Conn, most int64) net.Conn { return &bounded{nc, most} }

type bounded struct {
	net.Conn
	left int64
}

func (c *bounded) Read(b []byte) (int, error) {
	if c.left <= 0 {
		return 0, errBounded
	}
	n, err := c.Conn.Read(b[:min(int64(len(b)), c.left)])
	c.left -= int64(n)
	return n, err
}

// line is the network connection below an SSH connection. A server that
// takes no answers has x/crypto hold what it sends: whoever reads the
// output waits in turn to say so to the server. A line slows such a server
// down, and never stops it: it may be one that takes no more input before
// its output was read. Keepalives end the connection to one that is not.
type line struct {
	net.Conn
	loggedIn atomic.Bool
	came     atomic.Int64
	// writing says that a Write is under way, and before how much came
	// before it.
	writing atomic.Bool
	before  atomic.Int64
}

func (l *line) Read(b []byte) (int, error) {
	if l.loggedIn.Load() {
		if l.writing.Load() && l.came.Load()-l.before.Load() > maxAhead {
			time.Sleep(trickleEvery)
			b = b[:min(len(b), tricklePiece)]
		}
	} else if l.came.Load() >= maxLogin {
		return 0, errMaxLogin
	}
	n, err := l.Conn.Read(b)
	l.came.Add(int64(n))
	return n, err
}

// Write is called by one goroutine at a time.
func (l *line) Write(b []byte) (int, error) {
	l.before.Store(l.came.Load())
	l.writing.Store(true)
	defer l.writing.Store(false)
	return l.Conn.Write(b)
}
