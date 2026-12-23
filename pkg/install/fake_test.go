// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// plantedPassword is a secret the fakes hand out (the rescue system's
// password a provider issues, a login password): the tests check that
// it appears nowhere the installation writes.
const plantedPassword = "planted-Secret-4711"

// newSigner makes an Ed25519 key.
func newSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newECDSASigner makes an ECDSA P-256 key.
func newECDSASigner(t *testing.T) ssh.Signer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// session is a command a fake server runs: what it reads and writes,
// and how it ends it.
type session struct {
	user    string
	command string
	stdin   io.Reader
	stdout  io.Writer
	stderr  io.Writer
}

// outcome is how a fake command ends: with a status, with a signal, by
// dropping the connection (as a kexec or a reboot does), or by hanging
// with the connection silent.
type outcome struct {
	status int
	signal string
	drop   bool
	hang   bool
	// effect is the side effect the command had, which the server's
	// after hook reports once the outcome took effect
	effect string
}

// fakeServer is an SSH server on 127.0.0.1 whose host key, logins and
// commands are decided per connection.
type fakeServer struct {
	t  *testing.T
	ln net.Listener
	// config makes the server's configuration for a new connection;
	// handle runs a command.
	config func() *ssh.ServerConfig
	handle func(s *session) outcome
	// after is called once a command ended (after its outcome took
	// effect).
	after func(s *session, o outcome)
	// refuse, when set, says which commands the server refuses to run:
	// it answers no to their exec request, and the connection stays up
	refuse func(command string) bool
	mu     sync.Mutex
	conns  []net.Conn
	// done is closed when the server closes
	done chan struct{}
}

func newFakeServer(t *testing.T, config func() *ssh.ServerConfig, handle func(s *session) outcome) *fakeServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServer{t: t, ln: ln, config: config, handle: handle, done: make(chan struct{})}
	t.Cleanup(f.close)
	go f.serve()
	return f
}

func (f *fakeServer) addr() string { return f.ln.Addr().String() }

func (f *fakeServer) close() {
	close(f.done)
	f.ln.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.Close()
	}
}

func (f *fakeServer) serve() {
	for {
		conn, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns = append(f.conns, conn)
		f.mu.Unlock()
		go f.serveConn(conn)
	}
}

func (f *fakeServer) serveConn(conn net.Conn) {
	sc, chans, reqs, err := ssh.NewServerConn(conn, f.config())
	if err != nil {
		conn.Close()
		return
	}
	var hung sync.Once
	silent := make(chan struct{})
	go func() {
		for r := range reqs {
			select {
			case <-silent:
				// a server that hangs answers nothing
				continue
			default:
			}
			if r.WantReply {
				r.Reply(false, nil)
			}
		}
	}()
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				if r.Type != "exec" {
					r.Reply(false, nil)
					continue
				}
				var p struct{ Command string }
				ssh.Unmarshal(r.Payload, &p)
				if f.refuse != nil && f.refuse(p.Command) {
					r.Reply(false, nil)
					continue
				}
				r.Reply(true, nil)
				go func() {
					s := &session{user: sc.User(), command: p.Command, stdin: ch, stdout: ch, stderr: ch.Stderr()}
					o := f.handle(s)
					switch {
					case o.hang:
						hung.Do(func() { close(silent) })
						return
					case o.drop:
						conn.Close()
					case o.signal != "":
						ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
							Signal     string
							CoreDumped bool
							Error      string
							Lang       string
						}{Signal: o.signal}))
						ch.Close()
					default:
						var b [4]byte
						binary.BigEndian.PutUint32(b[:], uint32(o.status))
						ch.SendRequest("exit-status", false, b[:])
						ch.Close()
					}
					if f.after != nil {
						f.after(s, o)
					}
				}()
			}
		}()
	}
}

// The systems of the fake machine.
const (
	stRunning   = "running"
	stDown      = "down"
	stRescue    = "rescue"
	stImage     = "image"
	stInstalled = "installed"
)

// machine is a fake server at a provider: the system it runs (with its
// host key and the keys it takes), its disks, its provider's rescue
// system, and what each of its scripts does. Its provider is
// fakeProvider; the installation reaches it through dial.
type machine struct {
	t   *testing.T
	srv *fakeServer

	mu    sync.Mutex
	state string
	// pending is the system that comes up after a time down (down
	// dials refused): "" boots from what the provider says
	pending   string
	downDials int
	// hostKeys are each system's Ed25519 host keys, and ecdsaKeys its
	// ECDSA ones: every system has keys of both types, as OpenSSH makes
	// them, and shows the one the client asks for first
	hostKeys  map[string]ssh.Signer
	ecdsaKeys map[string]ssh.Signer
	armed     bool
	disks     string
	// keys each system takes, by user (marshalled public keys)
	keys map[string]map[string][]string
	// what the scripts do; entry "marker" says the jump and drops the
	// connection without one (the old system goes on), "sudo" is a sudo
	// that asks a password for the script, "prints" prints the kernel
	// command line on both streams, in parts, and then jumps,
	// "prints-fail" prints it on stderr and fails
	entry        string // "", "noscript", "memory", "fail", "nojump", "lost", "marker", "sudo", "prints", "prints-fail"
	install      string // "", "refuse", "fail", "missing", "lost", "fail4"
	stillRunning bool
	sshReboot    string // "", "fail"
	version      string
	runningOS    string
	// hang: the command of that text is let in and never ends, while
	// the server answers its keepalives
	hang string
	// refuse: the command of that text is refused (its exec request is
	// answered no)
	refuse string
	// noSudo: the running system's sudo asks a password
	noSudo bool
	// runningPort: the running system answers SSH on this port alone,
	// every other system on 22 alone
	runningPort int
	// failUntil: until then every dial fails as one that timed out (a
	// network that does not answer)
	failUntil time.Time
	// the other system that answers after a reset, when set (a reset
	// that did not take: the running system again)
	resetTo string
	// what happened, in order: arm, disarm, reset, entry, install,
	// reboot, disk-boot
	effects []string
	entries []string
	spec    []byte
	// word is the one the entry script was given last, which UMP's rescue
	// system shows at its first login
	word string
	// recorded is the last checkpoint the installation recorded, for the
	// check that a side effect comes after a record that says so
	recorded *Checkpoint
	// effect is called after each side effect, with its name and count
	effect func(name string)
}

func newMachine(t *testing.T) *machine {
	m := &machine{t: t, state: stRunning, disks: "old", version: "2026.12.01", runningOS: "Ubuntu 24.04.3 LTS",
		hostKeys:  map[string]ssh.Signer{},
		ecdsaKeys: map[string]ssh.Signer{},
		keys:      map[string]map[string][]string{stRunning: {}, stRescue: {}, stImage: {}, stInstalled: {}},
	}
	m.newHostKeysLocked(stRunning)
	m.newHostKeysLocked(stInstalled)
	m.srv = newFakeServer(t, m.config, m.handle)
	m.srv.after = m.after
	m.srv.refuse = func(command string) bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.refuse != "" && command == m.refuse
	}
	return m
}

// newHostKeysLocked makes new host keys for a system, as its first boot
// does.
func (m *machine) newHostKeysLocked(state string) {
	m.hostKeys[state] = newSigner(m.t)
	m.ecdsaKeys[state] = newECDSASigner(m.t)
}

const machineIP = "203.0.113.10"

// errDialTimeout is the error of a dial the network does not answer.
var errDialTimeout = errors.New("i/o timeout")

// dial is the installation's Dial: the machine's address reaches the
// fake server while it is up; a machine that is down refuses, and comes
// up after downDials tries. Each system answers on its port alone (22,
// the running system's runningPort where set).
func (m *machine) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != machineIP {
		return nil, fmt.Errorf("dial %s: no route to host", addr)
	}
	m.mu.Lock()
	if time.Now().Before(m.failUntil) {
		m.mu.Unlock()
		return nil, &net.OpError{Op: "dial", Net: network, Err: errDialTimeout}
	}
	if m.state == stDown {
		if m.downDials > 0 {
			m.downDials--
			m.mu.Unlock()
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		m.bootLocked()
	}
	want := "22"
	if m.state == stRunning && m.runningPort != 0 {
		want = fmt.Sprint(m.runningPort)
	}
	m.mu.Unlock()
	if port != want {
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", m.srv.addr())
}

// bootLocked starts what comes up after a time down.
func (m *machine) bootLocked() {
	next := m.pending
	if next == "" {
		switch {
		case m.armed:
			next = stRescue
		case m.disks == "new":
			next = stInstalled
		default:
			next = stRunning
		}
	}
	m.state, m.pending = next, ""
}

// goDown takes the machine down for a few dials, then next comes up.
func (m *machine) goDownLocked(next string, dials int) {
	m.state, m.pending, m.downDials = stDown, next, dials
}

func (m *machine) config() *ssh.ServerConfig {
	m.mu.Lock()
	state := m.state
	key := m.hostKeys[state]
	second := m.ecdsaKeys[state]
	m.mu.Unlock()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(meta ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			for _, want := range m.keys[state][meta.User()] {
				if want == string(k.Marshal()) {
					return nil, nil
				}
			}
			return nil, errors.New("key refused")
		},
	}
	if key == nil {
		key = newSigner(m.t)
	}
	cfg.AddHostKey(key)
	if second != nil {
		cfg.AddHostKey(second)
	}
	return cfg
}

// allow lets the key in to the system as user.
func (m *machine) allowLocked(state, user string, k ssh.PublicKey) {
	if m.keys[state] == nil {
		m.keys[state] = map[string][]string{}
	}
	m.keys[state][user] = append(m.keys[state][user], string(k.Marshal()))
}

// side records a side effect and checks that the installation recorded
// the checkpoint before it, at the step, with Started.
func (m *machine) sideLocked(name string, step Step) {
	m.effects = append(m.effects, name)
	if step != "" && m.recorded != nil && (m.recorded.Step != step || !m.recorded.Started) {
		m.t.Errorf("side effect %s while the last record is at %s, started %v", name, m.recorded.Step, m.recorded.Started)
	}
}

// count is how often a side effect happened.
func (m *machine) count(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.effects {
		if e == name {
			n++
		}
	}
	return n
}

var (
	keyArg  = regexp.MustCompile(`-K '([^']*)'`)
	wordArg = regexp.MustCompile(` -c ump\.nonce=([0-9a-f]{32})( |$)`)
)

func (m *machine) handle(s *session) outcome {
	m.mu.Lock()
	state, hang := m.state, m.hang
	m.mu.Unlock()
	cmd := s.command
	switch {
	case cmd == directProbe:
		uid, sudo, kernel := "0", "sudo", "Linux"
		if s.user != "root" {
			uid = "1000"
		}
		m.mu.Lock()
		if m.noSudo {
			sudo = "-"
		}
		if strings.Contains(m.runningOS, "FreeBSD") && state == stRunning {
			kernel = "FreeBSD"
		}
		m.mu.Unlock()
		fmt.Fprintf(s.stdout, "%s\n%s\n%s\n", uid, sudo, kernel)
		return outcome{}
	case cmd == rescueProbe:
		kernel, name, root := "Linux", "Debian GNU/Linux 12 (bookworm)", "memory"
		if state == stRunning {
			name, root = m.runningOS, "disk ext4 on /dev/sda1"
		}
		if strings.Contains(m.runningOS, "FreeBSD") && state == stRunning {
			kernel, root = "FreeBSD", ""
		}
		fmt.Fprintf(s.stdout, "%s\n0\n%s\n%s\n%s\n", iinst.RescueAnswerHead, name, kernel, root)
		return outcome{}
	case strings.Contains(cmd, "kexec-into-rescue.sh"):
		return m.entryScript(s)
	case hang != "" && cmd == hang:
		// let in, and never ends; the test's end releases it
		<-m.srv.done
		return outcome{status: 1}
	case cmd == iinst.VersionCommand:
		if state != stImage {
			// the command's exit status is its last part's
			fmt.Fprintln(s.stderr, "cat: /etc/ump-rescue-version: No such file or directory")
			return outcome{}
		}
		m.mu.Lock()
		word := m.word
		m.mu.Unlock()
		fmt.Fprintln(s.stdout, m.version)
		if word != "" {
			fmt.Fprintln(s.stdout, "word "+word)
		}
		return outcome{}
	case cmd == installerRunning:
		if m.stillRunning {
			return outcome{}
		}
		return outcome{status: 1}
	case cmd == iinst.RunnerStatusCommand:
		// an image published before the runner: the installer runs
		// attached (installtest plays the runner)
		fmt.Fprintln(s.stdout, "absent")
		return outcome{}
	case cmd == iinst.RecordCommand:
		// an installer that recorded nothing: the new system's key is
		// taken on first use (installtest plays the record)
		return outcome{}
	case strings.Contains(cmd, "/install/install.sh"):
		return m.installer(s)
	case cmd == iinst.RebootCommand:
		if m.sshReboot == "fail" {
			fmt.Fprintln(s.stderr, "Failed to reboot: access denied")
			return outcome{status: 1}
		}
		m.mu.Lock()
		m.sideLocked("reboot", StepReboot)
		m.goDownLocked("", 2)
		m.mu.Unlock()
		return outcome{drop: true, effect: "reboot"}
	case cmd == iinst.SystemQuery:
		if state != stInstalled {
			return outcome{status: 1}
		}
		fmt.Fprintf(s.stdout, "Ubuntu 26.04 LTS\n/dev/mapper/vg0-root\nimage_version=2026.11.01 image_kernel=6.17.0-8-generic interfaces=eth0=52:54:00:12:34:56 \n")
		return outcome{}
	}
	fmt.Fprintf(s.stderr, "sh: unknown command: %s\n", cmd)
	return outcome{status: 127}
}

// unsudo is the command that sudo runs, or the command itself.
func unsudo(command string) string {
	if rest, ok := strings.CutPrefix(command, "sudo -n sh -c '"); ok {
		return strings.ReplaceAll(strings.TrimSuffix(rest, "'"), `'\''`, "'")
	}
	return command
}

// noWords checks that no word given to an entry script appears in text,
// what an installation wrote.
func noWords(t *testing.T, entries []string, text string) {
	t.Helper()
	for _, e := range entries {
		match := wordArg.FindStringSubmatch(unsudo(e))
		if match == nil {
			t.Errorf("an entry script was given no word: %s", e)
			continue
		}
		if strings.Contains(text, match[1]) {
			t.Errorf("the word of an entry script appears in what the installation wrote")
		}
	}
}

func (m *machine) entryScript(s *session) outcome {
	m.mu.Lock()
	m.entries = append(m.entries, s.command)
	mode := m.entry
	m.mu.Unlock()
	switch mode {
	case "noscript":
		fmt.Fprintln(s.stderr, "curl: (22) The requested URL returned error: 403")
		return outcome{status: 22}
	case "memory":
		fmt.Fprint(s.stdout, "==> downloading the rescue image for amd64 from https://ump.example.net/rescue\n==> verifying checksums\n")
		fmt.Fprint(s.stderr, "this machine has 900 MB of memory; the UMP rescue image needs 1400 MB to boot, and with less the jump ends in a kernel panic with nothing to come back to\nstopped before the jump; the running system is untouched (--ignore-memory jumps anyway)\n")
		return outcome{status: 3}
	case "fail":
		fmt.Fprint(s.stdout, "==> downloading the rescue image for amd64 from https://ump.example.net/rescue/v/1999.01.01\n")
		fmt.Fprint(s.stderr, "download failed: https://ump.example.net/rescue/v/1999.01.01/amd64/manifest.json (HTTP 404)\n")
		return outcome{status: 1}
	case "nojump":
		fmt.Fprint(s.stdout, "==> downloading the rescue image for amd64\n==> verifying checksums\n")
		return outcome{}
	case "lost":
		fmt.Fprint(s.stdout, "==> downloading the rescue image for amd64\n")
		return outcome{drop: true}
	case "marker":
		// the script says it jumps, the connection drops, and the old
		// system goes on: the jump did not take
		fmt.Fprint(s.stdout, "==> downloading the rescue image for amd64\n"+iinst.BootMarker+"; reconnect as root@"+machineIP+"\n")
		return outcome{drop: true}
	case "sudo":
		fmt.Fprintln(s.stderr, "sudo: a password is required")
		return outcome{status: 1}
	case "prints", "prints-fail":
		match := wordArg.FindStringSubmatch(unsudo(s.command))
		if match == nil {
			m.t.Errorf("entry script without a word: %s", s.command)
			return outcome{status: 1}
		}
		streams := []io.Writer{s.stdout, s.stderr}
		if mode == "prints-fail" {
			streams = streams[1:]
		}
		for _, w := range streams {
			fmt.Fprintf(w, "==> cmdline: ump.nonce=%s panic=30\nkexec --command-line='ump.nonce=%s", match[1], match[1][:10])
			// the rest in a packet of its own
			time.Sleep(20 * time.Millisecond)
			fmt.Fprintf(w, "%s panic=30'\n", match[1][10:])
		}
		if mode == "prints-fail" {
			fmt.Fprintf(s.stderr, "kexec_load failed: ump.nonce=%s", match[1])
			return outcome{status: 1}
		}
	}
	fmt.Fprint(s.stdout, "==> downloading the rescue image for amd64\n==> verifying checksums\n==> memory: 4096 MB, the image needs 1400 MB\n"+iinst.BootMarker+"; reconnect as root@"+machineIP+"\n")
	m.mu.Lock()
	m.sideLocked("entry", StepLoadImage)
	// the image takes root's keys of the system it starts from and the
	// -K keys, and makes a new host key
	from := m.state
	for _, k := range m.keys[from]["root"] {
		pk, _ := ssh.ParsePublicKey([]byte(k))
		m.allowLocked(stImage, "root", pk)
	}
	command := unsudo(s.command)
	for _, match := range keyArg.FindAllStringSubmatch(command, -1) {
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(match[1]))
		if err != nil {
			m.t.Errorf("entry script: -K %q: %v", match[1], err)
			continue
		}
		m.allowLocked(stImage, "root", pk)
	}
	m.word = ""
	if match := wordArg.FindStringSubmatch(command); match != nil {
		m.word = match[1]
	}
	m.newHostKeysLocked(stImage)
	m.goDownLocked(stImage, 2)
	m.mu.Unlock()
	return outcome{drop: true, effect: "entry"}
}

func (m *machine) installer(s *session) outcome {
	spec, _ := io.ReadAll(s.stdin)
	m.mu.Lock()
	mode := m.install
	m.spec = spec
	m.mu.Unlock()
	switch mode {
	case "missing":
		fmt.Fprintln(s.stderr, "curl: (22) The requested URL returned error: 404")
		return outcome{status: 22}
	case "refuse":
		fmt.Fprint(s.stdout, "==> reading the specification\n")
		fmt.Fprint(s.stderr, "install.sh: no disk matches the layout lvm-raid1 (it needs 2, the machine has 1)\n")
		return outcome{status: 2}
	}
	m.mu.Lock()
	m.sideLocked("install", StepRunInstaller)
	m.mu.Unlock()
	fmt.Fprint(s.stdout, "==> partitioning /dev/nvme0n1\n==> unpacking ubuntu-26.04\n")
	switch mode {
	case "fail":
		fmt.Fprint(s.stderr, "install.sh: mkfs.ext4 /dev/vg0/root failed\n")
		return outcome{status: 1, effect: "install"}
	case "fail4":
		return outcome{status: 4, effect: "install"}
	case "lost":
		return outcome{drop: true, effect: "install"}
	}
	fmt.Fprint(s.stdout, "==> installing the boot loader\n==> done\n")
	var sp profile.Spec
	if err := json.Unmarshal(spec, &sp); err != nil {
		// a specification cut short (the program that sent it died)
		fmt.Fprintf(s.stderr, "install.sh: the specification is no JSON: %v\n", err)
		return outcome{status: 2}
	}
	m.mu.Lock()
	m.disks = "new"
	m.newHostKeysLocked(stInstalled)
	for _, u := range sp.Users {
		for _, line := range u.Keys {
			if pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil {
				m.allowLocked(stInstalled, u.Name, pk)
			}
		}
	}
	m.mu.Unlock()
	return outcome{effect: "install"}
}

// after reports a command's side effect once it took effect.
func (m *machine) after(s *session, o outcome) {
	if o.effect != "" {
		m.fire(o.effect)
	}
}

// fire calls the test's hook of side effects, outside the lock.
func (m *machine) fire(name string) {
	m.mu.Lock()
	f := m.effect
	m.mu.Unlock()
	if f != nil {
		f(name)
	}
}

// fakeProvider is the provider of a machine: its rescue system and its
// reset.
type fakeProvider struct {
	m *machine
	// fingerprints: the arm reports the rescue system's host keys, both
	// of them (MD5, as Robot gives them); wrongKey reports other keys';
	// promises: the provider says it reports them, and its arm does not
	fingerprints bool
	wrongKey     bool
	promises     bool
	// reboots: the arm reboots the server into the rescue system
	reboots bool
	// firstKeyOnly: the rescue system takes the first key alone, as
	// OVHcloud's dedicated servers do
	firstKeyOnly bool
	enableErr    error
	enabledErr   error
	resetErr     error
	resets       int
}

// ReportsRescueHostKeys is provider.RescueHostKeyReporter.
func (p *fakeProvider) ReportsRescueHostKeys(provider.Machine) bool {
	return p.fingerprints || p.promises
}

func (p *fakeProvider) Type() string                        { return "fake" }
func (p *fakeProvider) Account() string                     { return "one" }
func (p *fakeProvider) Capabilities() []provider.Capability { return nil }

func (p *fakeProvider) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	p.m.mu.Lock()
	defer p.m.mu.Unlock()
	if p.enabledErr != nil {
		return false, p.enabledErr
	}
	return p.m.armed, nil
}

func (p *fakeProvider) EnableRescue(ctx context.Context, mm provider.Machine, opts provider.RescueOptions) (*provider.RescueInfo, error) {
	// a request with a context that ended is not sent
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := p.enableRescue(opts)
	if err == nil {
		p.m.fire("arm")
	}
	return info, err
}

func (p *fakeProvider) enableRescue(opts provider.RescueOptions) (*provider.RescueInfo, error) {
	m := p.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.enableErr != nil {
		return &provider.RescueInfo{RegisteredKeys: []string{"aa:bb:cc:dd:ee:ff:00:11:22:33:44:55:66:77:88:99"}}, p.enableErr
	}
	m.sideLocked("arm", StepEnterProviderRescue)
	m.armed = true
	m.newHostKeysLocked(stRescue)
	m.keys[stRescue] = map[string][]string{}
	keys := opts.Keys
	if p.firstKeyOnly && len(keys) > 1 {
		keys = keys[:1]
	}
	for _, k := range keys {
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Data))
		if err != nil {
			m.t.Errorf("EnableRescue: key %q: %v", k.Data, err)
			continue
		}
		if k.Fingerprint != ssh.FingerprintLegacyMD5(pk) {
			m.t.Errorf("EnableRescue: key %s has fingerprint %s", k.Data, k.Fingerprint)
		}
		m.allowLocked(stRescue, "root", pk)
	}
	info := &provider.RescueInfo{Address: machineIP, User: "root", Password: plantedPassword, RegisteredKeys: []string{"12:34:56:78:9a:bc:de:f0:12:34:56:78:9a:bc:de:f0"}, Reboots: p.reboots}
	if p.fingerprints {
		key, second := m.hostKeys[stRescue].PublicKey(), m.ecdsaKeys[stRescue].PublicKey()
		if p.wrongKey {
			key, second = newSigner(m.t).PublicKey(), newECDSASigner(m.t).PublicKey()
		}
		// Robot's order: ECDSA before ED25519
		info.HostKeys = []string{"ECDSA " + ssh.FingerprintLegacyMD5(second), "ED25519 " + ssh.FingerprintLegacyMD5(key)}
		info.HostKeyFingerprints = []provider.HostKeyFingerprint{
			{Type: ssh.KeyAlgoECDSA256, Bits: 256, Fingerprint: ssh.FingerprintLegacyMD5(second), Hash: provider.FingerprintMD5},
			{Type: ssh.KeyAlgoED25519, Bits: 256, Fingerprint: ssh.FingerprintLegacyMD5(key), Hash: provider.FingerprintMD5},
		}
	}
	if p.reboots {
		m.sideLocked("reset", "")
		m.goDownLocked("", 2)
	}
	return info, nil
}

func (p *fakeProvider) DisableRescue(ctx context.Context, mm provider.Machine) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.m.mu.Lock()
	was := p.m.armed
	if was {
		p.m.effects = append(p.m.effects, "disarm")
	}
	p.m.armed = false
	p.m.mu.Unlock()
	if was {
		p.m.fire("disarm")
	}
	return nil
}

func (p *fakeProvider) PowerState(ctx context.Context, m provider.Machine) (provider.PowerState, error) {
	return provider.PowerOn, nil
}

func (p *fakeProvider) Reboot(ctx context.Context, mm provider.Machine, mode provider.RebootMode) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m := p.m
	m.mu.Lock()
	if p.resetErr != nil {
		err := p.resetErr
		m.mu.Unlock()
		return err
	}
	if mode != provider.RebootHard {
		m.t.Errorf("reboot mode %v, want hard", mode)
	}
	p.resets++
	step := StepEnterProviderRescue
	if m.recorded != nil && m.recorded.Step == StepReboot {
		step = StepReboot
	}
	m.sideLocked("reset", step)
	next := p.m.resetTo
	m.goDownLocked(next, 2)
	m.mu.Unlock()
	m.fire("reset")
	return nil
}

func (p *fakeProvider) PowerOn(ctx context.Context, m provider.Machine) error { return nil }
func (p *fakeProvider) PowerOff(ctx context.Context, m provider.Machine, hard bool) error {
	return nil
}

// diskBootProvider is a fakeProvider whose machines boot the provider's
// kernel unless switched (provider.DiskBooter).
type diskBootProvider struct{ *fakeProvider }

func (p diskBootProvider) BootFromDisk(ctx context.Context, m provider.Machine) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.m.mu.Lock()
	defer p.m.mu.Unlock()
	p.m.effects = append(p.m.effects, "disk-boot")
	return nil
}

// rescueOnly is a provider with a rescue system and no reset.
type rescueOnly struct{ p *fakeProvider }

func (r rescueOnly) Type() string                        { return "fake" }
func (r rescueOnly) Account() string                     { return "one" }
func (r rescueOnly) Capabilities() []provider.Capability { return nil }
func (r rescueOnly) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	return r.p.RescueEnabled(ctx, m)
}
func (r rescueOnly) EnableRescue(ctx context.Context, m provider.Machine, o provider.RescueOptions) (*provider.RescueInfo, error) {
	return r.p.EnableRescue(ctx, m, o)
}
func (r rescueOnly) DisableRescue(ctx context.Context, m provider.Machine) error {
	return r.p.DisableRescue(ctx, m)
}

// setup is an installation of the fake machine through its fake
// provider: a key for the installation, a specification whose
// administrator (ump) takes it, short waits, and the progress, output
// and records kept.
type setup struct {
	t        *testing.T
	m        *machine
	p        *fakeProvider
	in       *Installation
	key      ssh.Signer
	progress []string
	output   bytes.Buffer
	records  []Checkpoint
	mu       sync.Mutex
}

func newSetup(t *testing.T) *setup {
	t.Helper()
	m := newMachine(t)
	p := &fakeProvider{m: m, fingerprints: true}
	key := newSigner(t)
	s := &setup{t: t, m: m, p: p, key: key}
	admin := hostKeyLine(key.PublicKey())
	spec := &profile.Spec{
		OS:       "ubuntu-26.04",
		Hostname: "web-01",
		Timezone: "UTC",
		Users:    []profile.User{{Name: "ump", Sudo: true, Keys: []string{admin + " ump"}}},
	}
	s.in = &Installation{
		Provider: p,
		Machine:  provider.Machine{Provider: "fake", Account: "one", ID: "1", Name: "web-01", IPv4: machineIP},
		Spec:     spec,
		Storage:  "https://ump.example.net/dl",
		Private:  []profile.PrivateSpec{{Network: "default", CIDR: "10.0.0.0/24", Address: "10.0.0.5"}},
		Signers:  []ssh.Signer{key},
		Keys:     []provider.PublicKey{{Name: "ops", Data: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFMuCiD2rTA/oSMVg0nhlB+wcM4K0BBRvt44SxPJz6W2 ops@example", Fingerprint: "3a:3c:2c:d8:8f:6e:7f:61:85:3f:61:93:5d:31:55:01"}},
		Dial:     m.dial,
		Waits:    Waits{Rescue: 3 * time.Second, Down: 200 * time.Millisecond, Image: 3 * time.Second, System: 3 * time.Second, Poll: 5 * time.Millisecond},
		Output:   &s.output,
	}
	// the ops key's fingerprint as the provider checks it
	if pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(s.in.Keys[0].Data)); err == nil {
		s.in.Keys[0].Fingerprint = ssh.FingerprintLegacyMD5(pk)
	}
	s.in.Progress = func(step Step, line string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.progress = append(s.progress, string(step)+": "+line)
	}
	s.in.Record = func(ctx context.Context, cp Checkpoint) error {
		// what is recorded is read back as a program would
		data, err := json.Marshal(cp)
		if err != nil {
			return err
		}
		back, err := ParseCheckpoint(data)
		if err != nil {
			t.Errorf("a recorded checkpoint does not read back: %v\n%s", err, data)
			return err
		}
		s.mu.Lock()
		s.records = append(s.records, back)
		s.mu.Unlock()
		m.mu.Lock()
		m.recorded = &back
		m.mu.Unlock()
		return nil
	}
	return s
}

// lines is the progress, one line each.
func (s *setup) lines() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.progress, "\n")
}

// last is the last recorded checkpoint.
func (s *setup) last() Checkpoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.records) == 0 {
		s.t.Fatal("nothing recorded")
	}
	return s.records[len(s.records)-1]
}

// noSecrets checks that the planted password and the words of the entry
// scripts appear nowhere the installation wrote.
func (s *setup) noSecrets(errs ...error) {
	s.t.Helper()
	s.mu.Lock()
	var all strings.Builder
	all.WriteString(strings.Join(s.progress, "\n"))
	all.WriteString(s.output.String())
	for _, cp := range s.records {
		data, _ := json.Marshal(cp)
		all.Write(data)
	}
	s.mu.Unlock()
	for _, err := range errs {
		if err != nil {
			all.WriteString(err.Error())
		}
	}
	if strings.Contains(all.String(), plantedPassword) {
		s.t.Errorf("the planted password appears in what the installation wrote")
	}
	s.m.mu.Lock()
	entries := slices.Clone(s.m.entries)
	s.m.mu.Unlock()
	noWords(s.t, entries, all.String())
}
