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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/internal/sshconn"
)

// The SSH transport: ump's library talks to servers with
// golang.org/x/crypto/ssh, never with an ssh program, so that it runs
// where there is none (a container image without OpenSSH).

var (
	// ErrConnectionLost is returned by Client.Run when the connection
	// ended before the command's exit status came: a kexec or a reboot
	// that cut it, a network that failed, a server that stopped
	// answering keepalives. The command may have run, in part or whole.
	ErrConnectionLost = errors.New("the connection ended before the command did")
	// ErrAuth is returned by Dial when the server refused the login with
	// every way given (the keys, the password).
	ErrAuth = errors.New("the server refused the login")
	// ErrOutputTooLong is returned by Client.Output when the command
	// wrote more than MaxOutput to its stdout: the session is closed
	// there, and what came before is returned.
	ErrOutputTooLong = errors.New("the command wrote more than the output limit")
)

// MaxOutput is how much of a command's stdout Client.Output keeps: 64
// KiB.
const MaxOutput = 64 << 10

// Target says where Dial connects and how it logs in.
type Target struct {
	// Address is the server: a host or an IP address, with ":port"
	// where the port is not 22.
	Address string
	// User is the login name; root when empty.
	User string
	// Signers are the private keys offered, in order.
	Signers []ssh.Signer
	// Password is tried after the keys: as a password, and as the
	// answer to every prompt of a keyboard-interactive login. It is
	// never logged nor put into an error.
	Password string
	// HostKeyCallback checks the server's host key; Dial refuses to
	// connect without one. ssh.InsecureIgnoreHostKey accepts any key,
	// and then a password goes to whoever answers. A server that shows
	// another key later, when keys are exchanged again, has it checked as
	// well, in a goroutine of the connection; an error ends the connection.
	HostKeyCallback ssh.HostKeyCallback
	// HostKeyAlgorithms asks the server for a host key of these types,
	// in order (provider.HostKeyAlgorithms); nil is x/crypto/ssh's
	// default.
	HostKeyAlgorithms []string
	// Timeout bounds the connection and the login; 10 seconds when
	// zero. When it runs out, or the context ends, during the login, the
	// connection is closed, so that it ends also on a connection that
	// takes no deadline (one through a jump host's x/crypto/ssh client).
	Timeout time.Duration
	// KeepAlive is how often the connection is checked once it is up: a
	// keepalive request that goes unanswered for three intervals ends
	// it, and a command running then ends with ErrConnectionLost. 5
	// seconds when zero; negative sends none.
	KeepAlive time.Duration
	// Dial opens the TCP connection; nil is a net.Dialer. A program
	// that reaches servers through a proxy or a jump host dials there.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Client is an SSH connection to a server, made by Dial.
type Client struct {
	client  *sshconn.Client
	hostKey ssh.PublicKey
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	lost    bool
}

// address returns host:port, with port 22 unless the address names
// one.
func address(addr string) string {
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), "22")
}

// authMethods are the ways to log in, in the order they are tried: the
// keys, then the password, then keyboard-interactive answered with the
// password.
func (t Target) authMethods() []ssh.AuthMethod {
	var methods []ssh.AuthMethod
	if len(t.Signers) > 0 {
		methods = append(methods, ssh.PublicKeys(t.Signers...))
	}
	if t.Password != "" {
		pw := t.Password
		methods = append(methods, ssh.Password(pw), ssh.KeyboardInteractive(func(name, instruction string, questions []string, echos []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = pw
			}
			return answers, nil
		}))
	}
	return methods
}

// ways names the ways a target logs in, for an error.
func (t Target) ways() string {
	var ways []string
	if len(t.Signers) == 1 {
		ways = append(ways, "a key")
	} else if len(t.Signers) > 1 {
		ways = append(ways, fmt.Sprintf("%d keys", len(t.Signers)))
	}
	if t.Password != "" {
		ways = append(ways, "a password")
	}
	if len(ways) == 0 {
		return "no key and no password"
	}
	return strings.Join(ways, " and ")
}

// Dial connects to the server and logs in. The host key is checked
// before anything is sent that logs in; an error from the
// HostKeyCallback comes back wrapped (errors.Is finds it), a login the
// server refused matches ErrAuth. Dial returns within a second after the
// Timeout or the context ended, whatever the server does; it waits longer
// only for the Target's own Dial and HostKeyCallback.
func Dial(ctx context.Context, t Target) (*Client, error) {
	if t.HostKeyCallback == nil {
		return nil, errors.New("install: no host key callback: the server's host key must be checked (ssh.InsecureIgnoreHostKey accepts any)")
	}
	user := t.User
	if user == "" {
		user = "root"
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	addr := address(t.Address)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	dial := t.Dial
	if dial == nil {
		var d net.Dialer
		dial = d.DialContext
	}
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("ssh %s@%s: %w", user, addr, err)
	}
	var seen ssh.PublicKey
	check := t.HostKeyCallback
	cfg := &ssh.ClientConfig{
		User: user,
		Auth: t.authMethods(),
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			if err := check(hostname, remote, key); err != nil {
				return err
			}
			if seen == nil {
				// (another one can come while Dial reads this one)
				seen = key
			}
			return nil
		},
		HostKeyAlgorithms: t.HostKeyAlgorithms,
	}
	// the handshake and the login end with the context as well
	client, err := sshconn.Login(ctx, conn, addr, cfg)
	if err != nil {
		cerr := ctx.Err()
		if d, ok := ctx.Deadline(); cerr == nil && ok && !time.Now().Before(d) {
			// the connection's deadline, which is the context's, came
			// before the context's own timer
			cerr = context.DeadlineExceeded
		}
		if cerr != nil && !errors.Is(err, cerr) {
			err = fmt.Errorf("%w (%v)", cerr, err)
		}
		if seen != nil && strings.Contains(err.Error(), "unable to authenticate") {
			return nil, fmt.Errorf("ssh %s@%s: %w (tried %s): %v", user, addr, ErrAuth, t.ways(), err)
		}
		return nil, fmt.Errorf("ssh %s@%s: %w", user, addr, err)
	}
	c := &Client{client: client, hostKey: seen, done: make(chan struct{})}
	keepAlive := t.KeepAlive
	if keepAlive == 0 {
		keepAlive = 5 * time.Second
	}
	if keepAlive > 0 {
		go c.keepAlive(keepAlive)
	}
	return c, nil
}

// keepAlive sends a keepalive request every interval and ends the
// connection when one goes unanswered for three intervals.
func (c *Client) keepAlive(interval time.Duration) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-tick.C:
		}
		reply := make(chan error, 1)
		go func() {
			_, _, err := c.client.SendRequest("keepalive@openssh.com", true, nil)
			reply <- err
		}()
		select {
		case <-c.done:
			return
		case err := <-reply:
			if err != nil {
				c.drop()
				return
			}
		case <-time.After(3 * interval):
			c.drop()
			return
		}
	}
}

// drop ends a connection that was lost.
func (c *Client) drop() {
	c.mu.Lock()
	c.lost = true
	c.mu.Unlock()
	c.client.Close()
}

// HostKey is the host key the server showed first, which the
// HostKeyCallback accepted.
func (c *Client) HostKey() ssh.PublicKey { return c.hostKey }

// Close ends the connection. It returns within a second.
func (c *Client) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.client.Close()
}

// Run runs a command on the server and returns its exit status: the
// command's stdin is read from stdin (nil: none), its output goes to
// stdout and stderr (nil: discarded). A command that ends with a
// status other than 0 is no error; a command a signal ended has
// 128 plus the signal's number, as a shell says. When the connection
// ends before the exit status came, Run returns ErrConnectionLost
// (wrapped) and the status -1. A server that is up and refuses the
// session or the command (sshd's MaxSessions, a refused exec request)
// gives a plain error and the status -1: the command did not run, and
// the error does not repeat it. When the context ends first, Run
// returns the context's error and the status -1: a command that runs
// is left (its session closed); while the server has not yet opened
// the session or started the command, the connection is closed, since
// nothing else ends that wait.
//
// Run returns at the latest a second or two after the context ended,
// whatever the server does. It writes nothing to stdout and stderr once
// it returned; only a Write that takes longer than that second is still
// under way then. stdin may still be read.
func (c *Client) Run(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if err := ctx.Err(); err != nil {
		return -1, err
	}
	out, errOut := &outlet{to: stdout}, &outlet{to: stderr}
	s, in, err := c.start(ctx, command, stdin != nil, out, errOut)
	defer leave(s, out, errOut)
	if err != nil {
		return -1, err
	}
	if in != nil {
		go func() {
			io.Copy(in, stdin)
			in.Close()
		}()
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case err = <-done:
	case <-c.client.Gone():
		// as wherever the connection ends: no Write is under way then
		if !sshconn.Ends(ctx, func() { out.close(); errOut.close() }) {
			return -1, ctx.Err()
		}
		return -1, c.failed(nil)
	case <-ctx.Done():
		return -1, ctx.Err()
	}
	var exit *ssh.ExitError
	var missing *ssh.ExitMissingError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		return exit.ExitStatus(), nil
	case errors.As(err, &missing), errors.Is(err, io.EOF):
		return -1, c.failed(nil)
	}
	return -1, err
}

// outlet is a writer of Run's caller until Run returns; nil takes
// everything.
type outlet struct {
	mu   sync.Mutex // held for a Write
	to   io.Writer
	shut atomic.Bool
}

// Write drops what comes too late: a server that sends on is read all
// the same, so that x/crypto does not hold it.
func (o *outlet) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.to == nil || o.shut.Load() {
		return len(p), nil
	}
	return o.to.Write(p)
}

// close ends the outlet once a Write that is under way is over.
func (o *outlet) close() {
	o.shut.Store(true)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.to = nil
}

// leave closes a command's session, if there is one, and its outlets. It
// waits a second at most, for a server that does not take the session's
// end and for a Write that is under way.
func leave(s *ssh.Session, outlets ...*outlet) {
	for _, o := range outlets {
		o.shut.Store(true)
	}
	sshconn.Soon(func() {
		var over sync.WaitGroup
		if s != nil {
			over.Go(func() { s.Close() })
		}
		for _, o := range outlets {
			o.close()
		}
		over.Wait()
	})
}

// start opens a session and starts the command in it, with a pipe to
// its stdin when withStdin; the context ends the wait for the server's
// answers by closing the connection.
func (c *Client) start(ctx context.Context, command string, withStdin bool, stdout, stderr io.Writer) (*ssh.Session, io.WriteCloser, error) {
	type started struct {
		s   *ssh.Session
		in  io.WriteCloser
		err error
	}
	done := make(chan started, 1)
	go func() {
		s, err := c.client.NewSession()
		if err != nil {
			var refusal *ssh.OpenChannelError
			if errors.As(err, &refusal) {
				// the server answered: it is up, and refused the session
				done <- started{err: fmt.Errorf("the server refused the session: %s", clip(refusal.Error(), maxShown))}
				return
			}
			done <- started{err: c.failed(err)}
			return
		}
		s.Stdout, s.Stderr = stdout, stderr
		var in io.WriteCloser
		if withStdin {
			// copied apart from the session: input the command does not
			// read is no error of the command
			if in, err = s.StdinPipe(); err != nil {
				s.Close()
				done <- started{err: c.failed(err)}
				return
			}
		}
		if err := s.Start(command); err != nil {
			s.Close()
			if c.execRefused(err, command) {
				done <- started{err: errors.New("the server refused to run the command")}
				return
			}
			done <- started{err: c.failed(err)}
			return
		}
		done <- started{s: s, in: in}
	}()
	select {
	case st := <-done:
		return st.s, st.in, st.err
	case <-c.client.Gone():
		return nil, nil, c.failed(nil)
	case <-ctx.Done():
		// the session's opening and the command's start have no context:
		// the connection's end is what stops them, if anything does
		sshconn.Soon(func() {
			c.Close()
			if st := <-done; st.s != nil {
				st.s.Close()
			}
		})
		return nil, nil, ctx.Err()
	}
}

// execRefused says whether the error of a command's start is the
// server's refusal of the exec request: it answered no, so the
// connection is up and the command did not run. x/crypto/ssh tells that
// answer by its error alone, which names the command (the error
// returned for it does not); a connection that ended before the answer
// is io.EOF or the transport's error instead.
func (c *Client) execRefused(err error, command string) bool {
	c.mu.Lock()
	lost := c.lost
	c.mu.Unlock()
	return !lost && err.Error() == fmt.Sprintf("ssh: command %v failed", command)
}

// failed is the error of a session that broke: the lost connection,
// saying why when the keepalives found it out.
func (c *Client) failed(err error) error {
	c.mu.Lock()
	lost := c.lost
	c.mu.Unlock()
	switch {
	case lost:
		return fmt.Errorf("%w: the server stopped answering", ErrConnectionLost)
	case err != nil && !errors.Is(err, io.EOF):
		return fmt.Errorf("%w: %v", ErrConnectionLost, err)
	}
	return ErrConnectionLost
}

// Output runs a command without input and returns what it wrote to
// stdout, its exit status and Run's error. It keeps MaxOutput of the
// output at most: a command that writes more is left (its session
// closed), and Output returns what came before, the status -1 and
// ErrOutputTooLong.
func (c *Client) Output(ctx context.Context, command string) (string, int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &limitedBuffer{max: MaxOutput, full: cancel}
	status, err := c.Run(ctx, command, nil, out, nil)
	if out.over() {
		return out.String(), -1, fmt.Errorf("%w (%d bytes)", ErrOutputTooLong, MaxOutput)
	}
	return out.String(), status, err
}

// limitedBuffer keeps what is written to it up to max bytes; past them
// it drops the rest and calls full, once.
type limitedBuffer struct {
	mu   sync.Mutex
	b    strings.Builder
	max  int
	full func()
	cut  bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cut {
		return len(p), nil
	}
	if room := l.max - l.b.Len(); len(p) > room {
		l.b.Write(p[:room])
		l.cut = true
		l.full()
		return len(p), nil
	}
	l.b.Write(p)
	return len(p), nil
}

func (l *limitedBuffer) over() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cut
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}
