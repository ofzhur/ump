// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/provider"
)

// newKey makes an Ed25519 key to log in with.
func newKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// line is a key's authorized_keys line.
func line(k ssh.PublicKey) string { return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))) }

func start(t *testing.T, opts Options) *Machine {
	t.Helper()
	m, err := Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

// login logs in to the machine's port as user, with the host key check;
// it tries for a few seconds while the machine boots.
func login(t *testing.T, m *Machine, port int, user string, key ssh.Signer, check ssh.HostKeyCallback, algorithms ...string) (*ssh.Client, error) {
	t.Helper()
	addr := net.JoinHostPort(m.Address(), fmt.Sprint(port))
	cfg := &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(key)}, HostKeyCallback: check, HostKeyAlgorithms: algorithms, Timeout: time.Second}
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var conn net.Conn
		conn, err = m.Dial(context.Background(), "tcp", addr)
		if err != nil {
			continue
		}
		c, chans, reqs, cerr := ssh.NewClientConn(conn, addr, cfg)
		if cerr != nil {
			conn.Close()
			return nil, cerr
		}
		return ssh.NewClient(c, chans, reqs), nil
	}
	return nil, err
}

// run runs a command and returns its output and exit status.
func run(t *testing.T, c *ssh.Client, cmd string, stdin []byte) (string, int) {
	t.Helper()
	s, err := c.NewSession()
	if err != nil {
		// the connection is gone
		return "", -1
	}
	defer s.Close()
	// stdout and stderr each into its own buffer: a bytes.Buffer takes
	// one writer at a time
	var out, errOut bytes.Buffer
	s.Stdout, s.Stderr = &out, &errOut
	if stdin != nil {
		s.Stdin = bytes.NewReader(stdin)
	}
	err = s.Run(cmd)
	var exit *ssh.ExitError
	switch {
	case err == nil:
		return out.String() + errOut.String(), 0
	case errors.As(err, &exit):
		return out.String() + errOut.String(), exit.ExitStatus()
	}
	return out.String() + errOut.String(), -1
}

func TestBoots(t *testing.T) {
	m := start(t, Options{})
	key := newKey(t)
	if m.System() != SystemRunning || m.Power() != provider.PowerOn {
		t.Fatalf("a new machine: %s %s", m.System(), m.Power())
	}
	// the running system lets root in with the key it was given
	m.Allow(SystemRunning, "root", key.PublicKey())
	c, err := login(t, m, 22, "root", key, ssh.FixedHostKey(m.HostKey(SystemRunning)), ssh.KeyAlgoED25519)
	if err != nil {
		t.Fatal(err)
	}
	if out, status := run(t, c, iinst.RescueProbe, nil); status != 0 || out != iinst.RescueAnswerHead+"\n0\nUbuntu 24.04.3 LTS\nLinux\ndisk ext4 on /dev/sda1\n" {
		t.Errorf("the probe: %q %d", out, status)
	}
	// a reset with the rescue system armed boots it once, with new host
	// keys and the armed key
	keys, err := m.Arm([]string{line(key.PublicKey()) + " root@example"})
	if err != nil || len(keys) != 2 || !m.Armed() {
		t.Fatalf("Arm: %v %v", keys, err)
	}
	m.Reset()
	if _, status := run(t, c, "true", nil); status == 0 {
		t.Errorf("the connection to the running system outlived the reset")
	}
	if m.System() != SystemBooting || m.Armed() {
		t.Errorf("after the reset: %s, armed %v", m.System(), m.Armed())
	}
	c, err = login(t, m, 22, "root", key, ssh.FixedHostKey(keys[0]), ssh.KeyAlgoED25519)
	if err != nil {
		t.Fatal(err)
	}
	if m.System() != SystemRescue || !bytes.Equal(m.HostKey(SystemRescue).Marshal(), keys[0].Marshal()) {
		t.Errorf("the rescue system: %s", m.System())
	}
	if out, status := run(t, c, iinst.RescueProbe, nil); status != 0 || out != iinst.RescueAnswerHead+"\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\nmemory\n" {
		t.Errorf("the rescue system's probe: %q %d", out, status)
	}
	// another arm is for the next boot, and what runs keeps its key
	other := newKey(t)
	next, err := m.Arm([]string{line(other.PublicKey())})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := login(t, m, 22, "root", key, ssh.FixedHostKey(keys[0]), ssh.KeyAlgoED25519); err != nil {
		t.Errorf("the rescue system that runs, after another arm: %v", err)
	}
	m.Reset()
	if _, err := login(t, m, 22, "root", other, ssh.FixedHostKey(next[0]), ssh.KeyAlgoED25519); err != nil {
		t.Errorf("the rescue system of the second arm: %v", err)
	}
	// the arm was used up: the next reset boots the disks
	m.Reset()
	if _, err := login(t, m, 22, "root", key, ssh.FixedHostKey(m.HostKey(SystemRunning)), ssh.KeyAlgoED25519); err != nil {
		t.Errorf("the running system after the second reset: %v", err)
	}
	// off and on
	m.PowerOff()
	if m.Power() != provider.PowerOff {
		t.Errorf("power after PowerOff: %s", m.Power())
	}
	if _, err := m.Dial(context.Background(), "tcp", m.Address()+":22"); err == nil {
		t.Errorf("a machine that is off answers")
	}
	m.PowerOn()
	if _, err := login(t, m, 22, "root", key, ssh.FixedHostKey(m.HostKey(SystemRunning)), ssh.KeyAlgoED25519); err != nil {
		t.Errorf("the running system after PowerOn: %v", err)
	}
	want := []string{"arm", "reset", "arm", "reset", "reset", "power-off", "power-on"}
	if got := m.Effects(); !slices.Equal(got, want) {
		t.Errorf("effects: %v, want %v", got, want)
	}
	// a reset that does not take leaves the running system
	m.Configure(func(o *Options) { o.ResetDoesNotTake = true })
	m.Reset()
	if m.System() != SystemRunning {
		t.Errorf("a reset that does not take: %s", m.System())
	}
}

// TestRescueSystemThatRuns: HostKey and Allow reach the rescue system that
// runs once nothing is armed for the next boot, also after an arm that was
// taken back.
func TestRescueSystemThatRuns(t *testing.T) {
	m := start(t, Options{})
	key, later, disarmed := newKey(t), newKey(t), newKey(t)
	keys, err := m.Arm([]string{line(key.PublicKey())})
	if err != nil {
		t.Fatal(err)
	}
	m.Reset()
	in := func(key ssh.Signer, host ssh.PublicKey) error {
		t.Helper()
		c, err := login(t, m, 22, "root", key, ssh.FixedHostKey(host), ssh.KeyAlgoED25519)
		if err == nil {
			c.Close()
		}
		return err
	}
	if err := in(key, m.HostKey(SystemRescue)); err != nil {
		t.Fatal(err)
	}
	next, err := m.Arm([]string{line(key.PublicKey())})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(m.HostKey(SystemRescue).Marshal(), next[0].Marshal()) {
		t.Error("while it is armed, HostKey is not the next boot's")
	}
	m.Allow(SystemRescue, "root", later.PublicKey())
	if err := in(later, keys[0]); err != nil {
		t.Errorf("a key that was let in while it is armed again: %v", err)
	}
	m.Disarm()
	if !bytes.Equal(m.HostKey(SystemRescue).Marshal(), keys[0].Marshal()) {
		t.Error("once it is disarmed, HostKey is not that of the system that runs")
	}
	m.Allow(SystemRescue, "root", disarmed.PublicKey())
	for name, key := range map[string]ssh.Signer{"the arm's key": key, "one let in before": later, "one let in now": disarmed} {
		if err := in(key, m.HostKey(SystemRescue)); err != nil {
			t.Errorf("disarmed, %s: %v", name, err)
		}
	}
}

func TestDialRouting(t *testing.T) {
	m := start(t, Options{RunningPort: 2222, Address: "198.51.100.7"})
	ctx := context.Background()
	if _, err := m.Dial(ctx, "tcp", "192.0.2.1:22"); err == nil || !strings.Contains(err.Error(), "no route") {
		t.Errorf("another address: %v", err)
	}
	if _, err := m.Dial(ctx, "tcp", "198.51.100.7:22"); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("port 22 of the running system on 2222: %v", err)
	}
	conn, err := m.Dial(ctx, "tcp", "198.51.100.7:2222")
	if err != nil {
		t.Fatalf("the running port: %v", err)
	}
	conn.Close()
	// the rescue system answers on 22
	if _, err := m.Arm(nil); err != nil {
		t.Fatal(err)
	}
	m.Reset()
	for i := 0; i < 2; i++ {
		if _, err := m.Dial(ctx, "tcp", "198.51.100.7:22"); err == nil {
			t.Errorf("dial %d of a boot answered", i+1)
		}
	}
	conn, err = m.Dial(ctx, "tcp", "198.51.100.7:22")
	if err != nil {
		t.Fatalf("the rescue system after the boot's dials: %v", err)
	}
	conn.Close()
	if _, err := m.Dial(ctx, "tcp", "198.51.100.7:2222"); err == nil {
		t.Errorf("the running port answers in the rescue system")
	}
	// a cut network lets no dial through for a while
	m.Cut(100 * time.Millisecond)
	if _, err := m.Dial(ctx, "tcp", "198.51.100.7:22"); err == nil {
		t.Errorf("a dial through a cut network")
	}
	time.Sleep(150 * time.Millisecond)
	if conn, err := m.Dial(ctx, "tcp", "198.51.100.7:22"); err != nil {
		t.Errorf("after the cut: %v", err)
	} else {
		conn.Close()
	}
}

// TestFakeISP drives the Machine from outside, as a program's own fake
// of its provider's API does: it arms the rescue system, reports its
// host keys as Robot does, resets the machine, and the program's own
// script runs in the rescue system (Exec).
func TestFakeISP(t *testing.T) {
	m := start(t, Options{Exec: func(c *Command) (int, bool) {
		if c.System != SystemRescue || !strings.HasPrefix(c.Line, "acquire ") {
			return 0, false
		}
		in, _ := io.ReadAll(c.Stdin)
		fmt.Fprintf(c.Stdout, "acquired %s with %d bytes\n", strings.TrimPrefix(c.Line, "acquire "), len(in))
		return 0, true
	}})
	key := newKey(t)
	// the ISP arms and reports the fingerprints of the keys the rescue
	// system will show
	keys, err := m.Arm([]string{line(key.PublicKey())})
	if err != nil {
		t.Fatal(err)
	}
	reported := []provider.HostKeyFingerprint{
		{Type: keys[1].Type(), Bits: 256, Fingerprint: ssh.FingerprintLegacyMD5(keys[1]), Hash: provider.FingerprintMD5},
		{Type: keys[0].Type(), Bits: 256, Fingerprint: ssh.FingerprintLegacyMD5(keys[0]), Hash: provider.FingerprintMD5},
	}
	m.Reset()
	c, err := login(t, m, 22, "root", key, provider.HostKeyCallback(reported), provider.HostKeyAlgorithms(reported)...)
	if err != nil {
		t.Fatal(err)
	}
	if out, status := run(t, c, "acquire web-01", []byte("spec")); status != 0 || out != "acquired web-01 with 4 bytes\n" {
		t.Errorf("the program's script: %q %d", out, status)
	}
	if out, status := run(t, c, "unknown-command", nil); status != 127 || !strings.Contains(out, "not found") {
		t.Errorf("a command nobody answers: %q %d", out, status)
	}
	// another key is not let in
	if _, err := login(t, m, 22, "root", newKey(t), provider.HostKeyCallback(reported)); err == nil {
		t.Errorf("another key was let in")
	}
	// the ISP disarms: nothing more boots into the rescue system
	if _, err := m.Arm(nil); err != nil {
		t.Fatal(err)
	}
	m.Disarm()
	if m.Armed() {
		t.Errorf("armed after Disarm")
	}
	if got := m.Effects(); !slices.Equal(got, []string{"arm", "reset", "arm", "disarm"}) {
		t.Errorf("effects: %v", got)
	}
}

// image brings the machine into UMP's rescue system as the entry script
// does, and returns a connection to it.
func image(t *testing.T, m *Machine, key ssh.Signer) *ssh.Client {
	t.Helper()
	if _, err := m.Arm([]string{line(key.PublicKey())}); err != nil {
		t.Fatal(err)
	}
	m.Reset()
	c, err := login(t, m, 22, "root", key, ssh.InsecureIgnoreHostKey())
	if err != nil {
		t.Fatal(err)
	}
	if out, status := run(t, c, "f=$(mktemp -d)/kexec-into-rescue.sh; bash \"$f\" --storage https://example.net/dl", nil); status != -1 || !strings.Contains(out, iinst.BootMarker) {
		t.Fatalf("the entry script: %q %d", out, status)
	}
	c, err = login(t, m, 22, "root", key, ssh.InsecureIgnoreHostKey())
	if err != nil {
		t.Fatal(err)
	}
	if m.System() != SystemImage {
		t.Fatalf("after the entry: %s", m.System())
	}
	return c
}

func TestRunner(t *testing.T) {
	m := start(t, Options{RunTime: 200 * time.Millisecond})
	key := newKey(t)
	c := image(t, m, key)
	if out, _ := run(t, c, iinst.VersionCommand, nil); out != "2026.12.01\n" {
		t.Errorf("the version: %q", out)
	}
	if out, _ := run(t, c, iinst.RunnerStatusCommand, nil); out != "none\n" {
		t.Errorf("the status before a run: %q", out)
	}
	spec := []byte(`{"os":"ubuntu-26.04","hostname":"web-01","users":[{"name":"ump","sudo":true,"keys":["` + line(key.PublicKey()) + `"]}]}`)
	if out, status := run(t, c, iinst.PrepareCommand("https://example.net/dl", nil), spec); status != 0 {
		t.Fatalf("prepare: %q %d", out, status)
	}
	if out, status := run(t, c, iinst.RunnerStartCommand("one", nil), nil); status != 0 || out != "started one\n" {
		t.Fatalf("start: %q %d", out, status)
	}
	if out, status := run(t, c, iinst.RunnerStartCommand("two", nil), nil); status != iinst.RunnerBusy || out != "running one\n" {
		t.Errorf("a second start: %q %d", out, status)
	}
	if _, status := run(t, c, iinst.InstallerRunning, nil); status != 0 {
		t.Errorf("the installer does not run")
	}
	for {
		out, _ := run(t, c, iinst.RunnerStatusCommand, nil)
		if out == "exited one 0\n" {
			break
		}
		if out != "running one\n" {
			t.Fatalf("the status: %q", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
	log, _ := run(t, c, iinst.RunnerLogCommand(0), nil)
	if log != strings.Join(linesDone, "\n")+"\n" {
		t.Errorf("the log: %q", log)
	}
	if rest, _ := run(t, c, iinst.RunnerLogCommand(int64(len(linesDone[0])+1)), nil); rest != log[len(linesDone[0])+1:] {
		t.Errorf("the log from an offset: %q", rest)
	}
	rec, _ := run(t, c, iinst.RecordCommand, nil)
	keys, facts := iinst.ParseRecord(rec)
	if len(keys) != 2 || !strings.HasPrefix(keys[0], line(m.HostKey(SystemInstalled))) || facts["hostname"] != "web-01" || facts["admin"] != "ump" {
		t.Errorf("the record: %q", rec)
	}
	if string(m.Spec()) != string(spec) {
		t.Errorf("the spec: %s", m.Spec())
	}
	// the installed system lets the administrator in
	if _, status := run(t, c, iinst.RebootCommand, nil); status != -1 {
		t.Errorf("the reboot kept the connection")
	}
	ic, err := login(t, m, 22, "ump", key, ssh.FixedHostKey(m.HostKey(SystemInstalled)), ssh.KeyAlgoED25519)
	if err != nil {
		t.Fatal(err)
	}
	if out, status := run(t, ic, iinst.SystemQuery, nil); status != 0 || !strings.HasPrefix(out, "Ubuntu 26.04 LTS\n/dev/mapper/vg0-root\n") {
		t.Errorf("the system query: %q %d", out, status)
	}
	if got := strings.Join(m.Effects(), ","); got != "arm,reset,entry,install,reboot" {
		t.Errorf("effects: %s", got)
	}
}

// TestWordOfTheEntry: UMP's rescue system answers with the word the
// entry script was given, with none, or with another, as the options
// say.
func TestWordOfTheEntry(t *testing.T) {
	m := start(t, Options{})
	key := newKey(t)
	m.Allow(SystemRunning, "root", key.PublicKey())
	c, err := login(t, m, 22, "root", key, ssh.FixedHostKey(m.HostKey(SystemRunning)), ssh.KeyAlgoED25519)
	if err != nil {
		t.Fatal(err)
	}
	// no UMP rescue system: cat's error alone, and the exit status says
	// nothing
	if out, status := run(t, c, iinst.VersionCommand, nil); out != "cat: /etc/ump-rescue-version: No such file or directory\n" || status != 0 {
		t.Errorf("the running system: %q %d", out, status)
	}
	word := iinst.NewWord()
	keys := []provider.PublicKey{{Data: line(key.PublicKey())}}
	run(t, c, iinst.EntryCommand("https://example.net/rescue", "web-01", keys, iinst.WordCmdline(word), true), nil)
	for m.System() != SystemImage {
		time.Sleep(5 * time.Millisecond)
	}
	if c, err = login(t, m, 22, "root", key, ssh.FixedHostKey(m.HostKey(SystemImage)), ssh.KeyAlgoED25519); err != nil {
		t.Fatal(err)
	}
	for _, o := range []struct {
		none, other bool
		want        func(word string) bool
	}{
		{false, false, func(w string) bool { return w == word }},
		{true, false, func(w string) bool { return w == "" }},
		{false, true, func(w string) bool { return w != "" && w != word }},
	} {
		m.Configure(func(opts *Options) { opts.NoWord, opts.OtherWord = o.none, o.other })
		out, _ := run(t, c, iinst.VersionCommand, nil)
		if version, got := iinst.ParseVersion(out); version != "2026.12.01" || !o.want(got) {
			t.Errorf("%+v: %q", o, out)
		}
	}
}

func TestNoRunner(t *testing.T) {
	m := start(t, Options{NoRunner: true, ImageVersion: "2026.10.01"})
	c := image(t, m, newKey(t))
	if out, _ := run(t, c, iinst.RunnerStatusCommand, nil); out != "absent\n" {
		t.Errorf("the status without the runner: %q", out)
	}
	if out, _ := run(t, c, iinst.VersionCommand, nil); out != "2026.10.01\n" {
		t.Errorf("the version: %q", out)
	}
	if _, status := run(t, c, iinst.RunnerStartCommand("one", nil), nil); status != 127 {
		t.Errorf("a start without the runner: %d", status)
	}
}

func TestProblems(t *testing.T) {
	m := start(t, Options{})
	type cp struct {
		Step    string `json:"step"`
		Started bool   `json:"started"`
		Other   string `json:"other"`
	}
	// no record yet: nothing is checked
	if _, err := m.Arm(nil); err != nil {
		t.Fatal(err)
	}
	m.Disarm()
	m.Record(cp{Step: "enter-provider-rescue"})
	if _, err := m.Arm(nil); err != nil {
		t.Fatal(err)
	}
	m.Record(cp{Step: "enter-provider-rescue", Started: true})
	m.Reset()
	m.Record(cp{Step: "in-rescue"})
	m.Reset()
	m.Record(cp{Step: "load-image", Started: true})
	m.Reset()
	got := m.Problems()
	want := []string{"arm while the last record is at enter-provider-rescue, started false", "reset while the last record is at load-image, started true"}
	if !slices.Equal(got, want) {
		t.Errorf("problems: %q, want %q", got, want)
	}
}

// TestWipe: the provider's rescue system answers the wipe script, known
// by its first line, as Options.Wipe says.
func TestWipe(t *testing.T) {
	key := newKey(t)
	rescue := func(m *Machine) *ssh.Client {
		t.Helper()
		if _, err := m.Arm([]string{line(key.PublicKey())}); err != nil {
			t.Fatal(err)
		}
		m.Reset()
		c, err := login(t, m, 22, "root", key, ssh.InsecureIgnoreHostKey())
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	type cp struct {
		Step string `json:"step"`
		Wipe *struct {
			Started bool `json:"started"`
		} `json:"wipe,omitempty"`
	}
	script := []byte(iinst.WipeScript(iinst.SysRoot))

	m := start(t, Options{})
	c := rescue(m)
	m.Record(cp{Step: "in-rescue", Wipe: &struct {
		Started bool `json:"started"`
	}{true}})
	out, status := run(t, c, iinst.WipeCommand, script)
	disks, err := iinst.ParseWipe(out)
	if status != 0 || err != nil || len(disks) != 2 || disks[0].Path != "/dev/nvme0n1" || !strings.Contains(out, iinst.WipedLine(disks[1])+"\n") || m.Count("wipe") != 1 || len(m.Problems()) > 0 {
		t.Errorf("the wipe: %d %v\n%s\n%q", status, err, out, m.Problems())
	}
	// another script on stdin is no wipe; a wipe without its record ahead
	// is a problem
	if out, status := run(t, c, iinst.WipeCommand, []byte("# another script\nwipefs -a /dev/sda\n")); status != 127 || !strings.Contains(out, "not found") || m.Count("wipe") != 1 {
		t.Errorf("another script: %d %s", status, out)
	}
	m.Record(cp{Step: "in-rescue"})
	run(t, c, iinst.WipeCommand, script)
	if got := m.Problems(); !slices.Equal(got, []string{"wipe while the last record is at in-rescue, without the wipe started"}) {
		t.Errorf("problems: %q", got)
	}
	// the disks are wiped: nothing boots from them
	m.Disarm()
	m.Reset()
	if _, err := m.Dial(context.Background(), "tcp", net.JoinHostPort(m.Address(), "22")); err == nil || m.System() != SystemBooting {
		t.Errorf("a boot from wiped disks: %s", m.System())
	}

	// refused: nothing changes
	m = start(t, Options{Wipe: WipeAnswer{Status: 2, Reason: "no disk found"}})
	c = rescue(m)
	if out, status := run(t, c, iinst.WipeCommand, script); status != 2 || out != "ump-wipe: refused: no disk found; nothing was changed\n" || m.Count("wipe") != 0 {
		t.Errorf("refused: %d %q", status, out)
	}
	// failed, with the disks given
	disks = nil
	m = start(t, Options{Wipe: WipeAnswer{Status: 1, Reason: "wipefs -af /dev/vdb failed", Disks: []WipedDisk{
		{Path: "/dev/vda", Size: 40 << 30, Signatures: "removed", Discard: "done"},
		{Path: "/dev/vdb", Size: 10 << 30, Model: "Volume", Signatures: "failed", Discard: "done"},
	}}})
	c = rescue(m)
	out, status = run(t, c, iinst.WipeCommand, script)
	disks, err = iinst.ParseWipe(out)
	if status != 1 || err != nil || len(disks) != 2 || disks[1].Signatures != "failed" || !strings.Contains(out, "==> wiped /dev/vdb 10G Volume: signatures left; discarded\n") || !strings.Contains(out, "ump-wipe: wipefs -af /dev/vdb failed\n") {
		t.Errorf("failed: %d %v\n%s", status, err, out)
	}
	// the connection drops half-way
	m = start(t, Options{Wipe: WipeAnswer{Drop: true}})
	c = rescue(m)
	if out, status := run(t, c, iinst.WipeCommand, script); status != -1 || m.Count("wipe") != 1 || strings.Count(out, "==> wiped") != 1 {
		t.Errorf("dropped: %d %q", status, out)
	}
}

func TestProvider(t *testing.T) {
	ctx := context.Background()
	key := newKey(t)
	keys := []provider.PublicKey{{Name: "ump", Data: line(key.PublicKey())}}
	for _, report := range []Report{ReportMD5, ReportSHA256, ReportUnreadable, ReportWrongKeys, ReportNothing} {
		t.Run(fmt.Sprint(report), func(t *testing.T) {
			m := start(t, Options{})
			p := NewProvider(m)
			p.Report = report
			info, err := p.EnableRescue(ctx, m.Listed(), provider.RescueOptions{Keys: keys})
			if err != nil {
				t.Fatal(err)
			}
			if info.Password != PlantedPassword || len(info.RegisteredKeys) != 1 || p.ReportsRescueHostKeys(m.Listed()) != (report != ReportNothing) {
				t.Errorf("info: %+v", info)
			}
			m.Reset()
			check := provider.HostKeyCallback(info.HostKeyFingerprints)
			_, err = login(t, m, 22, "root", key, check, provider.HostKeyAlgorithms(info.HostKeyFingerprints)...)
			if ok := report == ReportMD5 || report == ReportSHA256; (err == nil) != ok {
				t.Errorf("the login with the reported fingerprints: %v", err)
			}
			if report == ReportMD5 && (info.HostKeyFingerprints[0].Type != ssh.KeyAlgoECDSA256 || info.HostKeyFingerprints[1].Type != ssh.KeyAlgoED25519) {
				t.Errorf("Robot's order: %+v", info.HostKeyFingerprints)
			}
		})
	}

	m := start(t, Options{})
	p := NewProvider(m)
	// a refused arm registers the keys and hands out the password, and
	// arms nothing
	p.Fail("EnableRescue", &provider.APIError{Provider: "installtest", Status: 429, Message: "rate limit"})
	info, err := p.EnableRescue(ctx, m.Listed(), provider.RescueOptions{Keys: keys})
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 429 || info == nil || info.Password != PlantedPassword || len(info.RegisteredKeys) != 1 || m.Armed() {
		t.Errorf("a refused arm: %+v %v", info, err)
	}
	if len(p.AccountKeys()) != 1 {
		t.Errorf("the account's keys: %v", p.AccountKeys())
	}
	// the next arm registers nothing new
	info, err = p.EnableRescue(ctx, m.Listed(), provider.RescueOptions{Keys: keys})
	if err != nil || len(info.RegisteredKeys) != 0 || !m.Armed() {
		t.Errorf("the second arm: %+v %v", info, err)
	}
	// an accepted reset that could not be followed took effect
	p.Fail("Reboot", fmt.Errorf("%w: the action's status could not be read", provider.ErrActionAccepted))
	if err := p.Reboot(ctx, m.Listed(), provider.RebootHard); !errors.Is(err, provider.ErrActionAccepted) || m.System() != SystemBooting {
		t.Errorf("an accepted reset: %v, %s", err, m.System())
	}
	// a 403 refuses the disarm
	if _, err := p.EnableRescue(ctx, m.Listed(), provider.RescueOptions{Keys: keys}); err != nil {
		t.Fatal(err)
	}
	p.Fail("DisableRescue", &provider.APIError{Provider: "installtest", Status: 403, Message: "read only"})
	if err := p.DisableRescue(ctx, m.Listed()); !errors.As(err, &apiErr) || !m.Armed() {
		t.Errorf("a refused disarm: %v", err)
	}
	if err := p.DisableRescue(ctx, m.Listed()); err != nil || m.Armed() {
		t.Errorf("the disarm: %v", err)
	}
	if err := p.RemoveKey(ctx, keys[0]); err != nil || len(p.AccountKeys()) != 0 {
		t.Errorf("RemoveKey: %v %v", err, p.AccountKeys())
	}
	// a key registered without an arm: refused, registered, found under
	// the name it has, also by the next arm
	p.Fail("RegisterKey", &provider.APIError{Provider: "installtest", Status: 403, Message: "read only"})
	if reg, err := p.RegisterKey(ctx, keys[0]); !errors.As(err, &apiErr) || reg != (provider.RegisteredKey{}) || len(p.AccountKeys()) != 0 {
		t.Errorf("a refused registration: %+v %v %v", reg, err, p.AccountKeys())
	}
	want := provider.RegisteredKey{Name: "ump", Fingerprint: ssh.FingerprintLegacyMD5(key.PublicKey()), Created: true}
	if reg, err := p.RegisterKey(ctx, keys[0]); err != nil || reg != want {
		t.Errorf("RegisterKey: %+v %v; want %+v", reg, err, want)
	}
	want.Created = false
	if reg, err := p.RegisterKey(ctx, provider.PublicKey{Name: "other", Fingerprint: want.Fingerprint}); err != nil || reg != want {
		t.Errorf("RegisterKey of a key the account has: %+v %v; want %+v", reg, err, want)
	}
	if reg, err := p.RegisterKey(ctx, provider.PublicKey{Name: "other", Fingerprint: strings.ToUpper(want.Fingerprint)}); err != nil || reg != want {
		t.Errorf("RegisterKey with the fingerprint in upper case: %+v %v; want %+v", reg, err, want)
	}
	if info, err := p.EnableRescue(ctx, m.Listed(), provider.RescueOptions{Keys: keys}); err != nil || len(info.RegisteredKeys) != 0 {
		t.Errorf("an arm with a registered key: %+v %v", info, err)
	}
	// refused as at Hetzner: a fingerprint that is not MD5 before the
	// provider is asked, a missing key without its data by the provider
	calls := len(p.Calls())
	for _, fp := range []string{ssh.FingerprintSHA256(key.PublicKey()), "nonsense"} {
		bad := provider.PublicKey{Name: "bad", Fingerprint: fp, Data: keys[0].Data}
		if reg, err := p.RegisterKey(ctx, bad); err == nil || reg != (provider.RegisteredKey{}) {
			t.Errorf("RegisterKey with the fingerprint %s: %+v %v", fp, reg, err)
		}
		if err := p.RemoveKey(ctx, bad); err == nil {
			t.Errorf("RemoveKey with the fingerprint %s: no error", fp)
		}
	}
	if got := p.Calls(); len(got) != calls {
		t.Errorf("calls for fingerprints that are not MD5: %v", got[calls:])
	}
	missing := provider.PublicKey{Name: "missing", Fingerprint: ssh.FingerprintLegacyMD5(newKey(t).PublicKey())}
	if reg, err := p.RegisterKey(ctx, missing); !errors.As(err, &apiErr) || apiErr.Status != 422 || reg != (provider.RegisteredKey{}) {
		t.Errorf("RegisterKey of a missing key without its data: %+v %v", reg, err)
	}
	if got := p.AccountKeys(); len(got) != 1 || got[0] != want.Fingerprint {
		t.Errorf("the account's keys after refusals: %v", got)
	}
	if err := p.RemoveKey(ctx, provider.PublicKey{Fingerprint: strings.ToUpper(want.Fingerprint)}); err != nil || len(p.AccountKeys()) != 0 {
		t.Errorf("RemoveKey with the fingerprint in upper case: %v %v", err, p.AccountKeys())
	}
	if err := p.DisableRescue(ctx, m.Listed()); err != nil {
		t.Error(err)
	}
	if on, err := p.RescueEnabled(ctx, m.Listed()); on || err != nil {
		t.Errorf("RescueEnabled: %v %v", on, err)
	}
	if !slices.Contains(p.Calls(), "Reboot") {
		t.Errorf("calls: %v", p.Calls())
	}
}

func TestImportBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	for _, pkg := range []string{"github.com/ofzhur/ump/pkg/install", "github.com/ofzhur/ump/pkg/install/installtest"} {
		out, err := exec.Command(gobin, "list", "-deps", pkg).Output()
		if err != nil {
			t.Fatalf("go list: %v", err)
		}
		for _, d := range strings.Fields(string(out)) {
			switch {
			case strings.HasPrefix(d, "github.com/ofzhur/ump/internal/cli"),
				strings.HasPrefix(d, "github.com/ofzhur/ump/internal/config"),
				strings.HasPrefix(d, "github.com/ofzhur/ump/internal/state"),
				strings.HasPrefix(d, "github.com/spf13/"),
				d == "os/exec":
				t.Errorf("%s compiles in %s", pkg, d)
			case pkg != "github.com/ofzhur/ump/pkg/install" && d == "github.com/ofzhur/ump/pkg/install":
				t.Errorf("%s compiles in pkg/install, whose tests use it", pkg)
			}
		}
	}
}
