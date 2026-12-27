// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package linode

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func lishKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// fakeLish is a gateway on the other end of the returned connection. It
// lets every key in, hands the sessions to open and their requests to
// request, and does nothing by itself where one of them is nil.
func fakeLish(t *testing.T, open func(ssh.NewChannel) (ssh.Channel, <-chan *ssh.Request, error), request func(*ssh.Request, ssh.Channel)) net.Conn {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); conn.Close() })
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	cfg.AddHostKey(lishKey(t))
	if open == nil {
		return client
	}
	go func() {
		_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		for nc := range chans {
			ch, creqs, err := open(nc)
			if err != nil {
				continue
			}
			go func() {
				for r := range creqs {
					request(r, ch)
				}
			}()
		}
	}()
	return client
}

// inTime ends the test when f does not return.
func inTime(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("it does not return")
	}
}

// TestLishSilent: a gateway that does not answer, or answers with nonsense,
// holds nobody who opens the console once the time for it is over.
func TestLishSilent(t *testing.T) {
	for _, at := range []string{"the login", "the session", "pty-req", "exec", "exec, with nonsense"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			ctx, late := context.WithCancel(t.Context())
			defer late()
			open := func(nc ssh.NewChannel) (ssh.Channel, <-chan *ssh.Request, error) {
				if at == "the session" {
					late()
					return nil, nil, errors.New("no answer")
				}
				return nc.Accept()
			}
			if at == "the login" {
				open = nil
				late()
			}
			conn := fakeLish(t, open, func(r *ssh.Request, ch ssh.Channel) {
				if !strings.HasPrefix(at, r.Type) {
					r.Reply(true, nil)
					return
				}
				if strings.HasSuffix(at, "nonsense") {
					ch.SendRequest("exit-status", false, nil)
					for range 100 {
						ch.SendRequest("x@example.com", false, nil)
					}
				}
				late()
			})
			inTime(t, func() {
				con, err := openLish(ctx, conn, "lish-de-fra-2.example.com:22", "jdoe", "web-01", lishKey(t))
				if con != nil || err == nil {
					t.Errorf("got %v, %v", con, err)
					return
				}
				want := "Lish: context canceled"
				if at == "the login" {
					want = "Lish gateway lish-de-fra-2.example.com:22: "
				}
				if !strings.HasPrefix(err.Error(), want) {
					t.Errorf("got %q, want %q", err, want)
				}
			})
		})
	}
}

// TestLishConsole: the console takes what is typed and gives what is printed,
// also after the time to open it.
func TestLishConsole(t *testing.T) {
	ctx, late := context.WithCancel(t.Context())
	defer late()
	asked := make(chan string, 1)
	conn := fakeLish(t, ssh.NewChannel.Accept, func(r *ssh.Request, ch ssh.Channel) {
		r.Reply(true, nil)
		if r.Type == "exec" {
			var exec struct{ Command string }
			ssh.Unmarshal(r.Payload, &exec)
			asked <- exec.Command
			go io.Copy(ch, ch)
		}
	})
	inTime(t, func() {
		con, err := openLish(ctx, conn, "lish-de-fra-2.example.com:22", "jdoe", "web-01", lishKey(t))
		if err != nil {
			t.Error(err)
			return
		}
		late()
		if got := <-asked; got != "web-01" {
			t.Errorf("the console of %q, want web-01", got)
		}
		if _, err := io.WriteString(con, "typed"); err != nil {
			t.Error(err)
		}
		echo := make([]byte, 5)
		if _, err := io.ReadFull(con, echo); err != nil || string(echo) != "typed" {
			t.Errorf("got %q, %v", echo, err)
		}
		if err := con.Close(); err != nil {
			t.Error(err)
		}
		if _, err := con.Read(echo); err == nil {
			t.Error("the console is open after its Close")
		}
	})
}

// deafConsole shows a prompt and takes nothing that is typed until it is
// closed.
type deafConsole struct {
	io.Reader
	typed  func()
	closed chan struct{}
	once   sync.Once
}

func (c *deafConsole) Write([]byte) (int, error) {
	c.typed()
	<-c.closed
	return 0, net.ErrClosed
}

func (c *deafConsole) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

// TestSetupConsoleEnds: neither a console that takes nothing nor one that
// does not open holds the setup longer than its time, and a console without
// a shell is told as ever.
func TestSetupConsoleEnds(t *testing.T) {
	oldPoll, oldConsole := rescuePoll, rescueConsole
	rescuePoll = 3 * time.Millisecond
	defer func() { rescuePoll, rescueConsole = oldPoll, oldConsole }()

	prints := func(s string, typed func()) consoleDialer {
		return func(context.Context, string, string, string, ssh.Signer) (io.ReadWriteCloser, error) {
			r, w := io.Pipe()
			go io.WriteString(w, s)
			return &deafConsole{Reader: r, typed: typed, closed: make(chan struct{})}, nil
		}
	}
	opensNever := func(ctx context.Context, _, _, _ string, _ ssh.Signer) (io.ReadWriteCloser, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	for _, tt := range []struct {
		name string
		dial consoleDialer
		want string
	}{
		// (the time is long enough for a slow machine to read the output)
		{"a console that takes nothing", prints("root@finnix:~# ", func() {}), "Lish console of web-01: context deadline exceeded"},
		{"a console that does not open", opensNever, "Lish console of web-01: context deadline exceeded"},
		{"a console without a shell", prints("Booting", func() {}), `gave no shell on the console within 1s (last output: "Booting")`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rescueConsole = time.Second
			inTime(t, func() {
				err := setupConsole(t.Context(), tt.dial, "de-fra-2", "jdoe", "web-01", nil, []string{"key"})
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Errorf("got %v, want %s", err, tt.want)
				}
			})
		})
	}
	t.Run("the context", func(t *testing.T) {
		rescueConsole = time.Hour
		ctx, late := context.WithCancel(t.Context())
		defer late()
		inTime(t, func() {
			if err := setupConsole(ctx, prints("root@finnix:~# ", late), "de-fra-2", "jdoe", "web-01", nil, []string{"key"}); err != context.Canceled {
				t.Errorf("got %v, want %v", err, context.Canceled)
			}
		})
	})
}
