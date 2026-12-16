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
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// transportServer is an SSH server that takes the user's key, a
// password or a keyboard-interactive login, as the test lets it, and
// runs a few commands: echo, cat, exit N, a signal, a dropped
// connection, a hang.
type transportServer struct {
	*fakeServer
	host ssh.Signer
	// allowed are the logins it takes: "key", "password", "keyboard"
	allowed map[string]bool
	userKey ssh.PublicKey
	// prompts are what the keyboard-interactive login asked
	prompts []string
}

func newTransportServer(t *testing.T, userKey ssh.PublicKey, allowed ...string) *transportServer {
	ts := &transportServer{host: newSigner(t), allowed: map[string]bool{}, userKey: userKey}
	for _, a := range allowed {
		ts.allowed[a] = true
	}
	ts.fakeServer = newFakeServer(t, ts.config, ts.handle)
	return ts
}

func (ts *transportServer) config() *ssh.ServerConfig {
	cfg := &ssh.ServerConfig{}
	if ts.allowed["key"] {
		cfg.PublicKeyCallback = func(meta ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if meta.User() == "root" && bytes.Equal(k.Marshal(), ts.userKey.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("no")
		}
	}
	if ts.allowed["password"] {
		cfg.PasswordCallback = func(meta ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if meta.User() == "root" && string(pw) == plantedPassword {
				return nil, nil
			}
			return nil, errors.New("no")
		}
	}
	if ts.allowed["keyboard"] {
		cfg.KeyboardInteractiveCallback = func(meta ssh.ConnMetadata, client ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			answers, err := client("", "", []string{"Password: "}, []bool{false})
			if err != nil {
				return nil, err
			}
			ts.prompts = append(ts.prompts, "Password: ")
			if meta.User() == "root" && len(answers) == 1 && answers[0] == plantedPassword {
				return nil, nil
			}
			return nil, errors.New("no")
		}
	}
	cfg.AddHostKey(ts.host)
	return cfg
}

func (ts *transportServer) handle(s *session) outcome {
	switch {
	case strings.HasPrefix(s.command, "echo "):
		fmt.Fprintln(s.stdout, strings.TrimPrefix(s.command, "echo "))
		fmt.Fprintln(s.stderr, "to stderr")
		return outcome{}
	case s.command == "cat":
		io.Copy(s.stdout, s.stdin)
		return outcome{}
	case s.command == "head -c 1":
		// reads one byte of its input and ends: the rest is not its
		// concern
		b := make([]byte, 1)
		s.stdin.Read(b)
		s.stdout.Write(b)
		return outcome{}
	case strings.HasPrefix(s.command, "exit "):
		var n int
		fmt.Sscanf(s.command, "exit %d", &n)
		return outcome{status: n}
	case s.command == "kill":
		return outcome{signal: "KILL"}
	case s.command == "kexec":
		fmt.Fprintln(s.stdout, "==> booting")
		return outcome{drop: true}
	case s.command == "hang":
		fmt.Fprintln(s.stdout, "==> booting")
		return outcome{hang: true}
	case s.command == "sleep":
		time.Sleep(2 * time.Second)
		return outcome{}
	case s.command == "flood":
		// four times what Output keeps, without a newline
		chunk := bytes.Repeat([]byte("9"), 64<<10)
		for i := 0; i < 4*MaxOutput/len(chunk); i++ {
			if _, err := s.stdout.Write(chunk); err != nil {
				break
			}
		}
		return outcome{}
	}
	return outcome{status: 127}
}

func (ts *transportServer) target(t Target) Target {
	t.Address = ts.addr()
	if t.HostKeyCallback == nil {
		t.HostKeyCallback = ssh.FixedHostKey(ts.host.PublicKey())
	}
	return t
}

func TestDialWithAKey(t *testing.T) {
	key := newSigner(t)
	ts := newTransportServer(t, key.PublicKey(), "key")
	c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}}))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !bytes.Equal(c.HostKey().Marshal(), ts.host.PublicKey().Marshal()) {
		t.Errorf("HostKey is not the server's")
	}
	var out, errOut bytes.Buffer
	status, err := c.Run(context.Background(), "echo hello", nil, &out, &errOut)
	if err != nil || status != 0 || out.String() != "hello\n" || errOut.String() != "to stderr\n" {
		t.Errorf("echo: %d, %v, %q, %q", status, err, out.String(), errOut.String())
	}
}

func TestDialWithAPassword(t *testing.T) {
	key := newSigner(t)
	for _, way := range []string{"password", "keyboard"} {
		t.Run(way, func(t *testing.T) {
			ts := newTransportServer(t, key.PublicKey(), way)
			// the key is tried first and refused, then the password
			c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{newSigner(t)}, Password: plantedPassword}))
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			out, status, err := c.Output(context.Background(), "echo in")
			if err != nil || status != 0 || out != "in\n" {
				t.Errorf("echo: %d, %v, %q", status, err, out)
			}
			if way == "keyboard" && len(ts.prompts) != 1 {
				t.Errorf("prompts: %v", ts.prompts)
			}
		})
	}
	// key and password both allowed: the key goes first
	ts := newTransportServer(t, key.PublicKey(), "key", "password")
	c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}, Password: plantedPassword}))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestDialRefused(t *testing.T) {
	key := newSigner(t)
	ts := newTransportServer(t, key.PublicKey(), "key", "password", "keyboard")
	_, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{newSigner(t)}, Password: "wrong-" + plantedPassword}))
	if !errors.Is(err, ErrAuth) || !strings.Contains(err.Error(), "tried a key and a password") {
		t.Errorf("a wrong key and password: %v", err)
	}
	if strings.Contains(err.Error(), plantedPassword) {
		t.Errorf("the error holds the password: %v", err)
	}
	// nothing to log in with
	_, err = Dial(context.Background(), ts.target(Target{}))
	if !errors.Is(err, ErrAuth) || !strings.Contains(err.Error(), "no key and no password") {
		t.Errorf("nothing to log in with: %v", err)
	}
	// nobody listens: no ErrAuth
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	_, err = Dial(context.Background(), Target{Address: addr, Signers: []ssh.Signer{key}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
	if err == nil || errors.Is(err, ErrAuth) {
		t.Errorf("nobody listens: %v", err)
	}
}

func TestHostKeyCallback(t *testing.T) {
	key := newSigner(t)
	ts := newTransportServer(t, key.PublicKey(), "password")
	// no callback: no connection
	_, err := Dial(context.Background(), Target{Address: ts.addr(), Password: plantedPassword})
	if err == nil || !strings.Contains(err.Error(), "no host key callback") {
		t.Errorf("no callback: %v", err)
	}
	// another key than the server's: refused before the password goes
	errOther := errors.New("not the key we know")
	_, err = Dial(context.Background(), ts.target(Target{Password: plantedPassword, HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return errOther }}))
	if !errors.Is(err, errOther) || errors.Is(err, ErrAuth) {
		t.Errorf("refused host key: %v", err)
	}
	_, err = Dial(context.Background(), ts.target(Target{Password: plantedPassword, HostKeyCallback: ssh.FixedHostKey(newSigner(t).PublicKey())}))
	if err == nil {
		t.Errorf("another fixed key: no error")
	}
	// a server on another port, given in the address
	c, err := Dial(context.Background(), ts.target(Target{Password: plantedPassword}))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

func TestRunExitStatus(t *testing.T) {
	key := newSigner(t)
	ts := newTransportServer(t, key.PublicKey(), "key")
	c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}}))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	for cmd, want := range map[string]int{"exit 0": 0, "exit 1": 1, "exit 2": 2, "exit 255": 255, "kill": 137, "nonsense": 127} {
		status, err := c.Run(ctx, cmd, nil, nil, nil)
		if err != nil || status != want {
			t.Errorf("%s: %d, %v, want %d", cmd, status, err, want)
		}
	}
	// stdin goes to the command, and ends
	var out bytes.Buffer
	status, err := c.Run(ctx, "cat", strings.NewReader("the spec\n"), &out, nil)
	if err != nil || status != 0 || out.String() != "the spec\n" {
		t.Errorf("cat: %d, %v, %q", status, err, out.String())
	}
	// input the command does not read is no error of it
	big := strings.Repeat("x", 1<<20)
	out.Reset()
	status, err = c.Run(ctx, "head -c 1", strings.NewReader(big), &out, nil)
	if err != nil || status != 0 || out.String() != "x" {
		t.Errorf("head -c 1: %d, %v, %q", status, err, out.String())
	}
}

func TestRunLostConnection(t *testing.T) {
	key := newSigner(t)
	ts := newTransportServer(t, key.PublicKey(), "key")
	// the connection drops with the command, as a kexec cuts it
	c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}}))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	status, err := c.Run(context.Background(), "kexec", nil, &out, nil)
	if !errors.Is(err, ErrConnectionLost) || status != -1 || out.String() != "==> booting\n" {
		t.Errorf("dropped: %d, %v, %q", status, err, out.String())
	}
	c.Close()
	// the server stops answering: the keepalives find it out
	c, err = Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}, KeepAlive: 20 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	status, err = c.Run(context.Background(), "hang", nil, nil, nil)
	if !errors.Is(err, ErrConnectionLost) || status != -1 || !strings.Contains(err.Error(), "stopped answering") {
		t.Errorf("hung: %d, %v", status, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("the keepalives took %s", time.Since(start))
	}
	// a command that ends with 255 is a status, not a lost connection
	c2, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}}))
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if status, err := c2.Run(context.Background(), "exit 255", nil, nil, nil); status != 255 || err != nil {
		t.Errorf("exit 255: %d, %v", status, err)
	}
}

func TestRunContext(t *testing.T) {
	key := newSigner(t)
	ts := newTransportServer(t, key.PublicKey(), "key")
	c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}}))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	status, err := c.Run(ctx, "sleep", nil, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || status != -1 {
		t.Errorf("cancelled: %d, %v", status, err)
	}
	// a cancelled context ends the dial too
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := Dial(ctx, ts.target(Target{Signers: []ssh.Signer{key}})); !errors.Is(err, context.Canceled) {
		t.Errorf("dial with a cancelled context: %v", err)
	}
}

func TestDialTimeout(t *testing.T) {
	// a server that takes the connection and says nothing
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	start := time.Now()
	_, err = Dial(context.Background(), Target{Address: ln.Addr().String(), Password: "x", HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 100 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Errorf("silent server: %v after %s", err, time.Since(start))
	}
}

func TestAddress(t *testing.T) {
	for in, want := range map[string]string{"203.0.113.10": "203.0.113.10:22", "203.0.113.10:2222": "203.0.113.10:2222", "2001:db8::1": "[2001:db8::1]:22", "[2001:db8::1]:2222": "[2001:db8::1]:2222", "web-01.example.net": "web-01.example.net:22"} {
		if got := address(in); got != want {
			t.Errorf("address(%q) = %q, want %q", in, got, want)
		}
	}
}

// noDeadline is a connection that takes no deadline, as the channel of
// a jump host's x/crypto/ssh client.
type noDeadline struct{ net.Conn }

func (noDeadline) SetDeadline(time.Time) error      { return errors.New("deadline not supported") }
func (noDeadline) SetReadDeadline(time.Time) error  { return errors.New("deadline not supported") }
func (noDeadline) SetWriteDeadline(time.Time) error { return errors.New("deadline not supported") }

// silentListener takes connections and says nothing.
func silentListener(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
		}
	}()
	return ln.Addr().String()
}

// TestDialWithoutDeadlines: the timeout and the context end the login
// also on a connection that takes no deadline.
func TestDialWithoutDeadlines(t *testing.T) {
	addr := silentListener(t)
	dial := func(ctx context.Context, network, a string) (net.Conn, error) {
		var d net.Dialer
		c, err := d.DialContext(ctx, network, a)
		if err != nil {
			return nil, err
		}
		return noDeadline{c}, nil
	}
	start := time.Now()
	_, err := Dial(context.Background(), Target{Address: addr, Password: "x", HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 300 * time.Millisecond, Dial: dial})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Errorf("timeout: %v after %s", err, time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start = time.Now()
	_, err = Dial(ctx, Target{Address: addr, Password: "x", HostKeyCallback: ssh.InsecureIgnoreHostKey(), Dial: dial})
	if !errors.Is(err, context.Canceled) || time.Since(start) > 3*time.Second {
		t.Errorf("cancelled: %v after %s", err, time.Since(start))
	}
}

// stallingServer lets the key in and answers keepalives, and never
// answers the opening of a session (stall "open") or the start of a
// command in it (stall "exec"), or refuses them: it rejects the session
// (stall "reject"), or answers no to the start of the command (stall
// "refuse").
func stallingServer(t *testing.T, key ssh.PublicKey, host ssh.Signer, stall string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		ln.Close()
	})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
					if bytes.Equal(k.Marshal(), key.Marshal()) {
						return nil, nil
					}
					return nil, errors.New("no")
				}}
				cfg.AddHostKey(host)
				_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				go func() {
					for r := range reqs {
						if r.WantReply {
							r.Reply(false, nil)
						}
					}
				}()
				for nc := range chans {
					switch stall {
					case "open":
						continue
					case "reject":
						nc.Reject(ssh.Prohibited, "no more sessions")
						continue
					}
					ch, creqs, err := nc.Accept()
					if err != nil {
						continue
					}
					go func() {
						for r := range creqs {
							if stall == "refuse" {
								r.Reply(false, nil)
								ch.Close()
							}
							// else the requests of the session are never answered
						}
					}()
				}
				<-done
			}()
		}
	}()
	return ln.Addr().String()
}

// TestRunWhileOpening: the context ends Run also while the server has
// not opened the session or started the command, which closes the
// connection.
func TestRunWhileOpening(t *testing.T) {
	key, host := newSigner(t), newSigner(t)
	for _, stall := range []string{"open", "exec"} {
		t.Run(stall, func(t *testing.T) {
			addr := stallingServer(t, key.PublicKey(), host, stall)
			c, err := Dial(context.Background(), Target{Address: addr, Signers: []ssh.Signer{key}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()), KeepAlive: 100 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			start := time.Now()
			out, status, err := c.Output(ctx, "cat /etc/ump-rescue-version")
			if !errors.Is(err, context.DeadlineExceeded) || status != -1 || out != "" || time.Since(start) > 3*time.Second {
				t.Errorf("%d, %v after %s", status, err, time.Since(start))
			}
			// the connection is closed: the next command says so
			if _, err := c.Run(context.Background(), "echo again", nil, nil, nil); !errors.Is(err, ErrConnectionLost) {
				t.Errorf("after: %v", err)
			}
		})
	}
}

// TestRunRefused: a server that is up and refuses the session or the
// command is no lost connection: the command did not run, and the error
// does not repeat it.
func TestRunRefused(t *testing.T) {
	key, host := newSigner(t), newSigner(t)
	for stall, want := range map[string]string{"reject": `the server refused the session: ssh: rejected: administratively prohibited ("no more sessions")`, "refuse": "the server refused to run the command"} {
		t.Run(stall, func(t *testing.T) {
			addr := stallingServer(t, key.PublicKey(), host, stall)
			c, err := Dial(context.Background(), Target{Address: addr, Signers: []ssh.Signer{key}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey())})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			for i := 0; i < 2; i++ {
				status, err := c.Run(context.Background(), "systemctl reboot "+plantedPassword, nil, nil, nil)
				if status != -1 || err == nil || errors.Is(err, ErrConnectionLost) || err.Error() != want {
					t.Errorf("%d: %d, %v, want %q", i, status, err, want)
				}
				if err != nil && strings.Contains(err.Error(), plantedPassword) {
					t.Errorf("the error repeats the command: %v", err)
				}
			}
		})
	}
}

// TestOutputLimit: Output keeps MaxOutput of a command's output, and
// leaves a command that writes more.
func TestOutputLimit(t *testing.T) {
	key := newSigner(t)
	ts := newTransportServer(t, key.PublicKey(), "key")
	c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}}))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	out, status, err := c.Output(context.Background(), "flood")
	if !errors.Is(err, ErrOutputTooLong) || status != -1 || len(out) != MaxOutput {
		t.Errorf("flood: %d bytes, %d, %v", len(out), status, err)
	}
	// the connection goes on
	if out, status, err := c.Output(context.Background(), "echo on"); err != nil || status != 0 || out != "on\n" {
		t.Errorf("after: %q, %d, %v", out, status, err)
	}
}
