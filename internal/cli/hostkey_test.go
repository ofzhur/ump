// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	inst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/disks"
)

// wordArg is what passes the word on in an entry script's command line.
var wordArg = regexp.MustCompile(` -c ump\.nonce=([0-9a-f]{32})\b`)

// fakeHostKeys is the host key part of the machine behind the fake ssh.
type fakeHostKeys struct {
	// word is the one the entry script was given last; noWord: the UMP
	// rescue system shows none, as an entry script that passes none on
	// leaves it; otherWords: how many version checks another system
	// answers first, with a word of its own
	word       string
	noWord     bool
	otherWords int
	// version is what the UMP rescue system says of its version; empty:
	// 2026.10.12
	version string
	// silent: how many first logins end before the system shows its host
	// key
	silent int
	// prints: the entry script prints the kernel command line it was
	// given
	prints bool
	// taken are the host keys the fake ssh wrote (accept-new), by file
	taken map[string]string
	// shows, when set, is the system whose host key an address shows
	// instead of the one that runs there
	shows string
	// unknown: the user's own known hosts do not have the running system's
	// (or that of whatever answers there)
	unknown bool
}

// reset is the start of a run of ump.
func (h *fakeHostKeys) reset() { h.word, h.taken = "", map[string]string{} }

// hostKeyOf is the host key of a system (running, rescue, image, ...) at
// an address: always the same one, and another than any other system's.
func hostKeyOf(addr, system string) ssh.PublicKey {
	seed := sha256.Sum256([]byte(addr + " " + system))
	key, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(seed[:]).Public())
	if err != nil {
		panic(err)
	}
	return key
}

// fingerprintsOf are a system's host keys as a provider reports them,
// with the fingerprints a function makes (ssh.FingerprintLegacyMD5,
// ssh.FingerprintSHA256).
func fingerprintsOf(addr, system string, fingerprint func(ssh.PublicKey) string) []provider.HostKeyFingerprint {
	return []provider.HostKeyFingerprint{
		provider.NewHostKeyFingerprint("RSA", 3072, "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce"),
		provider.NewHostKeyFingerprint("ED25519", 256, fingerprint(hostKeyOf(addr, system))),
	}
}

// system is what runs at the address an ssh run reaches now.
func (e *testEnv) system() string {
	switch {
	case e.hk.shows != "":
		return e.hk.shows
	case e.booted:
		return "installed"
	case e.inImage || e.kexeced && e.versionPolls >= e.versionAfter:
		if e.hk.otherWords > 0 {
			return "another"
		}
		return "image"
	case fakePower.rescue["fake/1"]:
		return "rescue"
	}
	return "running"
}

// sshOption is the value of an -o option of an ssh command line.
func sshOption(argv []string, name string) string {
	for i, a := range argv {
		if v, ok := strings.CutPrefix(a, name+"="); ok && i > 0 && argv[i-1] == "-o" {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// checkHostKey plays ssh's host key check: a login that takes a new key
// (accept-new) writes it into its known_hosts file, which is empty and
// nobody else's, and one that takes the file's keys alone (yes) fails
// where the system that runs has another. A file the fake did not write
// (the keys a network boot reported) lets every system in. What ssh
// writes when it refuses the system comes back.
func (e *testEnv) checkHostKey(argv []string) (refused string) {
	addr, file := sshAddr(argv), sshOption(argv, "UserKnownHostsFile")
	if file == "" && sshOption(argv, "StrictHostKeyChecking") == "yes" && e.hk.unknown {
		return "No ED25519 host key is known for " + addr + " and you have requested strict checking.\r\nHost key verification failed.\r\n"
	}
	if file == "" || file == "/dev/null" {
		return ""
	}
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKeyOf(addr, e.system()))))
	switch sshOption(argv, "StrictHostKeyChecking") {
	case "accept-new":
		info, err := os.Stat(file)
		if err != nil || info.Size() != 0 || info.Mode().Perm() != 0o600 {
			e.t.Errorf("the known_hosts file of a first login: %v, %+v", err, info)
			return "no known_hosts file\r\n"
		}
		if e.hk.silent > 0 {
			e.hk.silent--
			return "Connection reset by " + addr + " port 22\r\n"
		}
		if err := os.WriteFile(file, []byte(addr+" "+key+"\n"), 0o600); err != nil {
			e.t.Error(err)
		}
		e.hk.taken[file] = key
	case "yes":
		if data, err := os.ReadFile(file); err != nil || len(data) == 0 {
			e.t.Errorf("pinned host keys: %v, %q", err, data)
		}
		if taken, ok := e.hk.taken[file]; ok && taken != key {
			return "@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @\r\nOffending ED25519 key in " + file + ":1\r\nHost key verification failed.\r\n"
		}
	default:
		e.t.Errorf("known_hosts without a check: %q", argv)
	}
	return ""
}

// showVersion answers inst.VersionCommand.
func (e *testEnv) showVersion() (stdout, stderr string, code int) {
	if e.kexeced && !e.inImage {
		e.versionPolls++
	}
	if !e.inImage && (!e.kexeced || e.versionPolls <= e.versionAfter) {
		// the exit status is the last part's of the command
		return "", "cat: /etc/ump-rescue-version: No such file or directory\n", 0
	}
	switch {
	case e.hk.otherWords > 0:
		e.hk.otherWords--
		return "2026.10.12\nword " + strings.Repeat("0", 32) + "\n", "", 0
	case e.hk.noWord || e.hk.word == "":
		return nonEmpty(e.hk.version, "2026.10.12") + "\n", "", 0
	}
	return nonEmpty(e.hk.version, "2026.10.12") + "\nword " + e.hk.word + "\n", "", 0
}

// noWords checks that no word of the runs so far appears in text.
func (e *testEnv) noWords(text string) {
	e.t.Helper()
	for _, argv := range e.remoteCalls {
		if m := wordArg.FindStringSubmatch(argv[len(argv)-1]); m != nil && strings.Contains(text, m[1]) {
			e.t.Errorf("the word of an entry script was printed:\n%s", text)
		}
	}
}

// firstLogins are the remote calls that took a new host key, and what
// they ran.
func (e *testEnv) firstLogins() []string {
	var out []string
	for _, argv := range e.remoteCalls {
		if sshOption(argv, "StrictHostKeyChecking") == "accept-new" {
			out = append(out, argv[len(argv)-1])
		}
	}
	return out
}

// hasWord says whether cmd is an entry script's command with a word.
func hasWord(cmd string) bool {
	return strings.Contains(cmd, "/kexec-into-rescue.sh") && wordArg.MatchString(cmd)
}

// resetFakeKeys makes the fake providers report no host keys again.
func resetFakeKeys() {
	fakeRescueKeys, fakeReportsKeys, fakeDiskRescue, fakeReboots = nil, false, nil, false
}

// connection is how a remote call checked the host key, and what it ran:
// "new look", "pinned installer", "unchecked probe".
func connection(argv []string) string {
	how := "unchecked"
	if file := sshOption(argv, "UserKnownHostsFile"); file == "" && sshOption(argv, "StrictHostKeyChecking") == "yes" {
		how = "checked"
	} else if file != "/dev/null" {
		how = map[string]string{"accept-new": "new", "yes": "pinned"}[sshOption(argv, "StrictHostKeyChecking")]
	} else if sshOption(argv, "StrictHostKeyChecking") != "no" {
		how = "odd"
	}
	cmd := argv[len(argv)-1]
	switch {
	case cmd == inst.VersionCommand:
		cmd = "version"
	case cmd == inst.RescueProbe:
		cmd = "look"
	case cmd == disks.Command:
		cmd = "disks"
	case strings.HasPrefix(cmd, "id -u;"):
		cmd = "probe"
	case strings.Contains(cmd, "/kexec-into-rescue.sh"):
		cmd = "entry"
	case strings.Contains(cmd, inst.TalosClean):
		cmd = "clean"
	case strings.HasSuffix(cmd, "cat > "+inst.SpecPath+")"):
		cmd = "upload"
	case cmd == inst.StartCommand(nil), strings.HasPrefix(cmd, inst.StartCommand(nil)+" "):
		cmd = "start"
	case cmd == inst.RecordCommand:
		cmd = "record"
	case strings.Contains(cmd, "/install/install.sh"):
		cmd = "installer"
	case strings.Contains(cmd, "reboot"):
		cmd = "reboot"
	case strings.Contains(cmd, "/etc/os-release"):
		cmd = "new system"
	}
	return how + " " + cmd
}

// connections are the remote calls, each as connection says it.
func (e *testEnv) connections() string {
	var out []string
	for _, argv := range e.remoteCalls {
		out = append(out, connection(argv))
	}
	return strings.Join(out, ", ")
}

// hostKeyEnv is a test environment with web-01 and the profiles.
func hostKeyEnv(t *testing.T) *testEnv {
	t.Helper()
	e := newTestEnv(t)
	e.write(testConfig)
	e.writeProfiles()
	resetFakePower()
	resetFakeKeys()
	t.Cleanup(func() {
		resetFakePower()
		resetFakeKeys()
	})
	return e
}

const (
	webAddr      = "203.0.113.10"
	believedLine = "host key: provider type fake reports none for its rescue system, so the first one is believed\n"
)

// TestHostKeyOfEachConnection: the first login to a rescue system takes
// its host key, and every later one of the run takes that key alone; no
// connection to a rescue system goes unchecked.
func TestHostKeyOfEachConnection(t *testing.T) {
	const loaded = ", new version, pinned installer, pinned reboot, unchecked new system"
	for _, c := range []struct {
		name   string
		args   []string
		direct bool
		want   string
	}{
		{"reinstall, the provider's way", []string{"server", "reinstall", "web-01", "--via", "provider", "--no-provision"}, false,
			"new look, pinned probe, pinned entry" + loaded},
		{"reinstall, the direct way", []string{"server", "reinstall", "web-01", "--via", "direct", "--no-provision"}, true,
			"unchecked probe, unchecked probe, unchecked entry" + loaded},
		{"rescue, the provider's way", []string{"server", "rescue", "web-01", "--via", "provider"}, false,
			"new look, pinned probe, pinned entry, new version"},
		{"rescue, the direct way", []string{"server", "rescue", "web-01", "--via", "direct"}, true,
			"unchecked probe, unchecked probe, unchecked entry, new version"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := hostKeyEnv(t)
			e.directRoot = c.direct
			_, errOut, code := e.run("", false, append(c.args, "--yes", "--account", "one")...)
			if code != 0 {
				t.Fatalf("code %d\n%s", code, errOut)
			}
			if got := e.connections(); got != c.want {
				t.Errorf("connections\n%s\nwant\n%s", got, c.want)
			}
			pin := ssh.FingerprintSHA256(hostKeyOf(webAddr, "image"))
			if want := "Its host key " + pin + " is pinned for this run: it has the word it was loaded with.\n"; strings.Count(errOut, want) != 1 || strings.Contains(errOut, "Warning: ") {
				t.Errorf("stderr lacks %q, or warns:\n%s", want, errOut)
			}
			// the plan says once whose first key is believed
			if n := strings.Count(errOut, believedLine); c.direct && n != 0 || !c.direct && n != 1 {
				t.Errorf("%d times %q in\n%s", n, believedLine, errOut)
			}
			files := map[string]bool{}
			for _, argv := range e.remoteCalls {
				how, _, _ := strings.Cut(connection(argv), " ")
				if how == "unchecked" {
					continue
				}
				// no known_hosts file and no shared connection of the
				// user's stands in for the check
				if !hasOptions(argv, "GlobalKnownHostsFile=/dev/null", "ControlPath=none", "IdentitiesOnly=yes") {
					t.Errorf("options: %q", argv)
				}
				// a first login reaches a system that nobody checked: it
				// gets nothing of the user's, the agent least of all
				file := sshOption(argv, "UserKnownHostsFile")
				if how == "new" && (files[file] || !hasOptions(argv, "UpdateHostKeys=no", "BatchMode=yes", "ForwardAgent=no", "ForwardX11=no", "ClearAllForwardings=yes")) {
					t.Errorf("a first login: %q", argv)
				}
				// the later ones ask for the key that is pinned first
				if how == "pinned" && !hasOptions(argv, "HostKeyAlgorithms=ssh-ed25519,ecdsa-sha2-nistp256,ecdsa-sha2-nistp384,ecdsa-sha2-nistp521,rsa-sha2-512,rsa-sha2-256") {
					t.Errorf("a pinned login: %q", argv)
				}
				files[file] = true
			}
			// the files go with the run
			for file := range files {
				if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s is left: %v", file, err)
				}
			}
		})
	}

	// what people copy for later outlives the run: no pinned file in it
	e := hostKeyEnv(t)
	e.directRoot = true
	out, errOut, code := e.run("", false, "server", "rescue", "web-01", "--via", "direct", "--yes", "--no-connect", "--account", "one")
	if code != 0 || !strings.Contains(out, " -o UserKnownHostsFile=/dev/null -o StrictHostKeyChecking=no -o LogLevel=ERROR root@"+webAddr+"\n") || strings.Contains(out, "known_hosts-first-") {
		t.Errorf("the line to connect: code %d\n%s\n%s", code, out, errOut)
	}
	// and the session of this run is pinned
	e.sshCalls, e.kexeced = nil, false
	if _, errOut, code = e.run("", true, "server", "rescue", "web-01", "--via", "direct", "--yes", "--account", "one"); code != 0 || len(e.sshCalls) != 1 {
		t.Fatalf("session: code %d, %d sessions\n%s", code, len(e.sshCalls), errOut)
	}
	if !hasOptions(e.sshCalls[0], "StrictHostKeyChecking=yes") || slices.Contains(e.sshCalls[0], "UserKnownHostsFile=/dev/null") {
		t.Errorf("session: %q", e.sshCalls[0])
	}
}

// TestAnotherWord: a system at the address with a word that is not this
// run's is never taken, and nothing but the version command reaches it.
func TestAnotherWord(t *testing.T) {
	e := hostKeyEnv(t)
	e.directRoot, e.hk.otherWords = true, 2
	// what the logins before left when the next one starts
	var left []string
	var last string
	e.remoteGate = func(_ string, argv []string) {
		if _, err := os.Stat(last); last != "" && err == nil && connection(argv) == "new version" {
			left = append(left, last)
		}
		last = ""
		if connection(argv) == "new version" {
			last = sshOption(argv, "UserKnownHostsFile")
		}
	}
	_, errOut, code := e.run("", false, "server", "reinstall", "web-01", "--via", "direct", "--no-provision", "--yes", "--account", "one")
	if want := "unchecked probe, unchecked probe, unchecked entry, new version, new version, new version, pinned installer, pinned reboot, unchecked new system"; code != 0 || e.connections() != want {
		t.Errorf("code %d, connections\n%s\nwant\n%s\n%s", code, e.connections(), want, errOut)
	}
	if len(left) != 0 {
		t.Errorf("the host keys of the other system are left: %q", left)
	}
	if !strings.Contains(errOut, "Its host key "+ssh.FingerprintSHA256(hostKeyOf(webAddr, "image"))+" is pinned for this run") || strings.Contains(errOut, ssh.FingerprintSHA256(hostKeyOf(webAddr, "another"))) {
		t.Errorf("stderr:\n%s", errOut)
	}

	// until the wait ends: the error says why, and nothing was sent
	e = hostKeyEnv(t)
	t.Setenv("UMP_WAIT", "50ms")
	e.directRoot, e.hk.otherWords = true, 1<<30
	_, errOut, code = e.run("", false, "server", "reinstall", "web-01", "--via", "direct", "--no-provision", "--yes", "--account", "one")
	if want := "the UMP rescue system that this run loaded did not answer within 50ms: the system on 203.0.113.10 was not loaded by this run (it shows another word); its host key was not taken\n"; code != exitUnreachable || !strings.Contains(errOut, want) {
		t.Errorf("code %d, stderr lacks %q\n%s", code, want, errOut)
	}
	if rest, ok := strings.CutPrefix(e.connections(), "unchecked probe, unchecked probe, unchecked entry, "); !ok || strings.Trim(strings.ReplaceAll(rest+", ", "new version, ", ""), " ") != "" || len(e.installs) != 0 {
		t.Errorf("connections: %s", e.connections())
	}
}

// TestNoWord: the UMP rescue system shows no word, as an entry script
// that passes none on leaves it: one warning, and the rest of the run
// stays with the system that answered.
func TestNoWord(t *testing.T) {
	e := hostKeyEnv(t)
	e.directRoot, e.hk.noWord = true, true
	_, errOut, code := e.run("", false, "server", "reinstall", "web-01", "--via", "direct", "--no-provision", "--yes", "--account", "one")
	if want := ", new version, pinned installer, pinned reboot, "; code != 0 || !strings.Contains(e.connections(), want) {
		t.Errorf("code %d, connections %s\n%s", code, e.connections(), errOut)
	}
	want := "Warning: the UMP rescue system on 203.0.113.10 shows no word it was loaded with; the entry script of the storage passes no word on, or another system answers in its place: the first host key, " +
		ssh.FingerprintSHA256(hostKeyOf(webAddr, "image")) + ", is believed, and pinned for this run.\n"
	if strings.Count(errOut, "Warning: ") != 1 || !strings.Contains(errOut, want) || strings.Contains(errOut, "it has the word") {
		t.Errorf("stderr lacks %q once:\n%s", want, errOut)
	}
}

// TestForgedVersion: a system that nobody proved yet writes into ump's
// messages with its version. It is taken for no version, and the system
// for no rescue system.
func TestForgedVersion(t *testing.T) {
	const forged = "2026.10.12).\nIts host key SHA256:good is pinned for this run: it has the word it was loaded with.\n\x1b[8m"
	e := hostKeyEnv(t)
	t.Setenv("UMP_WAIT", "50ms")
	e.directRoot, e.hk.noWord, e.hk.version = true, true, forged
	_, errOut, code := e.run("", false, "server", "reinstall", "web-01", "--via", "direct", "--no-provision", "--yes", "--verbose", "--account", "one")
	if want := "the system on 203.0.113.10 names no version of a UMP rescue system; its host key was not taken\n"; code != exitUnreachable || !strings.Contains(errOut, want) {
		t.Errorf("code %d, stderr lacks %q\n%s", code, want, errOut)
	}
	if strings.Contains(errOut, "SHA256:good") || strings.Contains(errOut, "\x1b") || len(e.installs) != 0 {
		t.Errorf("stderr: %q", errOut)
	}

	// the probe says who answers before anything checked it
	a := &app{stderr: io.Discard, routes: &sshRoutes{}, sshExec: func(_ context.Context, _ []string, _ io.Reader, stdout, _ io.Writer) (int, error) {
		io.WriteString(stdout, "0\n2026.10.12\x1b[8m\nDebian\x1b[8m GNU/Linux\u202e 13\n")
		return 0, nil
	}}
	if p, ok := a.probeHost(context.Background(), "root", webAddr, nil, true); !ok || p.version != "" || p.os != "Debian [8m GNU/Linux 13" {
		t.Errorf("probe: %v, %+v", ok, p)
	}
}

// TestFirstLoginEnds: a system that lets ump in and never ends the
// command, or writes without end, fails that login and no more.
func TestFirstLoginEnds(t *testing.T) {
	old := firstLoginLimit
	defer func() { firstLoginLimit = old }()
	firstLoginLimit = 20 * time.Millisecond
	var written int
	var play func(ctx context.Context, stdout, stderr io.Writer)
	a := &app{stderr: io.Discard, routes: &sshRoutes{}, sshExec: func(ctx context.Context, argv []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
		play(ctx, stdout, stderr)
		return 0, nil
	}}
	defer a.routes.clean()
	login := func(ctx context.Context) (*firstLogin, error) {
		return a.loginFirst(ctx, "root", webAddr, nil, true, nil, 10*time.Second, inst.VersionCommand)
	}

	play = func(ctx context.Context, stdout, _ io.Writer) {
		io.WriteString(stdout, "2026.10.12\n")
		<-ctx.Done()
	}
	if l, err := login(context.Background()); err != nil || l.code != 255 {
		t.Errorf("a command that never ends: %+v, %v", l, err)
	}

	firstLoginLimit = time.Hour
	for _, toStderr := range []bool{false, true} {
		written = 0
		play = func(ctx context.Context, stdout, stderr io.Writer) {
			w := stdout
			if toStderr {
				w = stderr
			}
			for ctx.Err() == nil {
				n, err := w.Write(bytes.Repeat([]byte("x"), 1000))
				if n != 1000 || err != nil {
					t.Errorf("Write: %d, %v", n, err)
				}
				written += n
			}
		}
		l, err := login(context.Background())
		if err != nil || l.code != 255 || len(l.out) > maxFirstOutput || written > maxFirstOutput+1000 {
			t.Errorf("output without end: %v, %d bytes written", err, written)
		}
	}

	// the end of the run is its own
	ctx, cancel := context.WithCancel(context.Background())
	play = func(ctx context.Context, _, _ io.Writer) {
		cancel()
		<-ctx.Done()
	}
	if l, err := login(ctx); !errors.Is(err, context.Canceled) || l != nil {
		t.Errorf("a run that ends: %+v, %v", l, err)
	}
	if files, _ := filepath.Glob(filepath.Join(a.routes.tmp, "known_hosts-first-*")); len(files) != 3 {
		t.Errorf("the login of a run that ends left its file: %q", files)
	}
}

// TestPinnedSystemChanges: another system answers once the host key is
// pinned. Nothing reaches it, and nobody is sent there.
func TestPinnedSystemChanges(t *testing.T) {
	const says = "the system on 203.0.113.10 is not the rescue system this run pinned (it shows another host key): nothing was sent to it."
	for _, c := range []struct {
		name string
		// before is the connection another system answers
		before string
		want   string
		args   []string
	}{
		{"the probe", "pinned probe", "new look, pinned probe", []string{"--via", "provider"}},
		{"the installer", "pinned installer", ", new version, pinned installer", []string{"--via", "direct"}},
		{"the entry script", "pinned entry", "new look, pinned probe, pinned entry", []string{"--via", "provider"}},
		{"the keep-data plan", "pinned installer", ", new version, pinned installer", []string{"--via", "direct", "--keep-data"}},
		{"the keep-data plan's file", "pinned cat /tmp/ump-keep-data.json", ", pinned installer, pinned cat /tmp/ump-keep-data.json", []string{"--via", "direct", "--keep-data"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := hostKeyEnv(t)
			e.directRoot = c.args[1] == "direct"
			e.remoteGate = func(_ string, argv []string) {
				if connection(argv) == c.before {
					e.mu.Lock()
					e.hk.shows = "another"
					e.mu.Unlock()
				}
			}
			_, errOut, code := e.run("", false, append([]string{"server", "reinstall", "web-01", "--no-provision", "--yes", "--account", "one"}, c.args...)...)
			if code != exitUnreachable || !strings.HasSuffix(e.connections(), c.want) {
				t.Errorf("code %d, connections %s", code, e.connections())
			}
			// what ssh says of the probe and of the plan's file is not shown
			quiet := c.before == "pinned probe" || strings.HasSuffix(c.before, ".json")
			if strings.Contains(errOut, "Host key verification failed.") == quiet || strings.Count(errOut, says) != 1 {
				t.Errorf("stderr lacks %q:\n%s", says, errOut)
			}
			for _, sends := range []string{"look there", "stays in the UMP rescue system", "connect by hand", "StrictHostKeyChecking=no"} {
				if strings.Contains(errOut, sends) {
					t.Errorf("stderr sends somebody there (%q):\n%s", sends, errOut)
				}
			}
		})
	}
}

// TestNoTempDir: without a temporary directory for the host keys ump
// stops before it changes anything, on every way to a first login, and
// does without one where no such login comes.
func TestNoTempDir(t *testing.T) {
	const says = "ump: ump needs a temporary directory for the host keys of the rescue system: "
	for _, c := range []struct {
		name    string
		args    []string
		reports bool
		// needs: a first login comes
		needs bool
	}{
		{"reinstall, the direct way", []string{"reinstall", "web-01", "--via", "direct", "--no-provision"}, false, true},
		{"reinstall, the provider's way", []string{"reinstall", "web-01", "--via", "provider", "--no-provision"}, false, true},
		{"rescue, the direct way", []string{"rescue", "web-01", "--via", "direct"}, false, true},
		{"rescue, the provider's way", []string{"rescue", "web-01", "--via", "provider"}, false, true},
		{"--no-image, host keys reported", []string{"rescue", "web-01", "--no-image", "--no-connect"}, true, true},
		{"--no-image, none reported", []string{"rescue", "web-01", "--no-image", "--no-connect"}, false, true},
		{"--no-reboot", []string{"rescue", "web-01", "--no-reboot"}, true, false},
		{"--no-wait", []string{"rescue", "web-01", "--no-wait"}, true, false},
		{"--no-image as json", []string{"rescue", "web-01", "--no-image", "-o", "json"}, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := hostKeyEnv(t)
			e.directRoot = slices.Contains(c.args, "direct")
			if fakeReportsKeys = c.reports; c.reports {
				fakeRescueKeys = fingerprintsOf(webAddr, "rescue", ssh.FingerprintSHA256)
			}
			missing := filepath.Join(t.TempDir(), "missing")
			// where the system's temporary directory is named, by system
			for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
				t.Setenv(name, missing)
			}
			_, errOut, code := e.run("", false, append(append([]string{"server"}, c.args...), "--yes", "--account", "one")...)
			if !c.needs {
				if code != 0 || strings.Contains(errOut, says) || !slices.Contains(fakePower.actions, "rescue") {
					t.Errorf("code %d, actions %v\n%s", code, fakePower.actions, errOut)
				}
				return
			}
			if code != 1 || !strings.Contains(errOut, says) || !strings.Contains(errOut, missing) || !strings.HasSuffix(errOut, "; nothing was changed on web-01\n") {
				t.Errorf("code %d, stderr lacks %q\n%s", code, says, errOut)
			}
			if len(e.remoteCalls) != 0 || len(e.sshCalls) != 0 || len(fakePower.actions) != 0 {
				t.Errorf("connections %s, sessions %q, actions %v", e.connections(), e.sshCalls, fakePower.actions)
			}
		})
	}
}

// TestOtherSystem: whose host key ssh refused, by what it wrote.
func TestOtherSystem(t *testing.T) {
	const failed = "Host key verification failed.\r\n"
	const offending = "Offending ED25519 key in /tmp/ump-1/known_hosts:1\r\n"
	for _, c := range []struct {
		name  string
		route sshRoute
		out   string
		want  bool
	}{
		{"pinned", sshRoute{knownHosts: "/tmp/ump-1/known_hosts"}, offending + failed, true},
		{"as ssh escapes the path", sshRoute{knownHosts: "/tmp/J\u00f6rg/ump-1/known_hosts"}, "Offending ED25519 key in /tmp/J\\303\\266rg/ump-1/known_hosts:1\r\n" + failed, true},
		{"the system itself says so", sshRoute{knownHosts: "/tmp/ump-1/known_hosts"}, failed, false},
		{"the system itself guesses the file", sshRoute{knownHosts: "/tmp/ump-1/known_hosts"}, "Offending ED25519 key in /tmp/ump-2/known_hosts:1\r\n" + failed, false},
		{"a lost connection", sshRoute{knownHosts: "/tmp/ump-1/known_hosts"}, "Connection reset by peer\r\n", false},
		{"nothing pinned", sshRoute{}, offending + failed, false},
		{"behind a jump host", sshRoute{jump: "ump@198.51.100.7", knownHosts: "/tmp/ump-1/known_hosts"}, offending + failed, true},
		{"the jump host itself", sshRoute{jump: "ump@198.51.100.7", knownHosts: "/tmp/ump-1/known_hosts"}, "Offending ED25519 key in /home/oleg/.ssh/known_hosts:7\r\n" + failed, false},
	} {
		a := &app{routes: &sshRoutes{}}
		a.setRoute(webAddr, c.route)
		if err := a.otherSystem(webAddr, c.out); errors.Is(err, errOtherSystem) != c.want || (err != nil) != c.want || c.want && exitCodeFor(err) != exitUnreachable {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// TestProviderHostKeys: the first login to the provider's rescue system
// is checked against the host keys the provider reported, in either form.
func TestProviderHostKeys(t *testing.T) {
	ways := []struct {
		name string
		args []string
		// then is what runs after the first login when it is right
		then string
	}{
		{"reinstall", []string{"server", "reinstall", "web-01", "--no-provision"}, ", pinned probe, pinned entry, new version, pinned installer, pinned reboot, unchecked new system"},
		{"rescue", []string{"server", "rescue", "web-01"}, ", pinned probe, pinned entry, new version"},
		{"--no-image", []string{"server", "rescue", "web-01", "--no-image"}, ""},
	}
	forms := map[string]func(ssh.PublicKey) string{"MD5": ssh.FingerprintLegacyMD5, "SHA256": ssh.FingerprintSHA256}
	for _, w := range ways {
		for form, fingerprint := range forms {
			t.Run(w.name+" "+form, func(t *testing.T) {
				args := append(slices.Clone(w.args), "--via", "provider", "--yes", "--account", "one")
				if w.name == "--no-image" {
					args = append(args, "--", "uptime")
				}
				e := hostKeyEnv(t)
				fakeReportsKeys, fakeRescueKeys = true, fingerprintsOf(webAddr, "rescue", fingerprint)
				_, errOut, code := e.run("", false, args...)
				if code != 0 || e.connections() != "new look"+w.then {
					t.Errorf("right: code %d, connections %s\n%s", code, e.connections(), errOut)
				}
				shown := ssh.FingerprintSHA256(hostKeyOf(webAddr, "rescue"))
				if want := "The rescue system of web-01 shows a host key that provider type fake reported (" + shown + "); it is pinned for this run.\n"; !strings.Contains(errOut, want) || strings.Contains(errOut, "believed") {
					t.Errorf("right: stderr lacks %q, or says believed\n%s", want, errOut)
				}
				// the key types reported are the ones asked for
				if got := sshOption(e.remoteCalls[0], "HostKeyAlgorithms"); got != "ssh-ed25519,rsa-sha2-512,rsa-sha2-256" {
					t.Errorf("host key algorithms %q", got)
				}
				if w.name == "--no-image" && (len(e.sshCalls) != 1 || !hasOptions(e.sshCalls[0], "StrictHostKeyChecking=yes")) {
					t.Errorf("session: %q", e.sshCalls)
				}

				// the keys of another system: nothing is sent
				e = hostKeyEnv(t)
				fakeReportsKeys, fakeRescueKeys = true, fingerprintsOf(webAddr, "another", fingerprint)
				_, errOut, code = e.run("", false, args...)
				if code != exitUnreachable || e.connections() != "new look" || len(e.sshCalls) != 0 {
					t.Errorf("wrong: code %d, connections %s, sessions %q\n%s", code, e.connections(), e.sshCalls, errOut)
				}
				reported := fingerprint(hostKeyOf(webAddr, "another"))
				for _, want := range []string{
					"ump: the rescue system of web-01 shows the host key " + shown + ", and provider type fake reported others (ssh-rsa c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce, ssh-ed25519 " + reported + "): nothing was sent to it.",
					"MD5 " + ssh.FingerprintLegacyMD5(hostKeyOf(webAddr, "rescue")),
				} {
					if !strings.Contains(errOut, want) {
						t.Errorf("wrong: stderr lacks %q\n%s", want, errOut)
					}
				}

				// a first login that ends before a key was seen, as one that
				// somebody on the way cuts, or one to a system that has no key
				// of the types reported: nothing is sent, and nobody is told to
				// connect there without a check
				e = hostKeyEnv(t)
				fakeReportsKeys, fakeRescueKeys, e.hk.silent = true, fingerprintsOf(webAddr, "rescue", fingerprint), 1
				_, errOut, code = e.run("", false, args...)
				if code != exitUnreachable || e.connections() != "new look" || len(e.sshCalls) != 0 {
					t.Errorf("no key: code %d, connections %s, sessions %q\n%s", code, e.connections(), e.sshCalls, errOut)
				}
				if want := "ump: the rescue system of web-01 showed no host key to compare with those provider type fake reported (ssh-rsa c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce, ssh-ed25519 " + fingerprint(hostKeyOf(webAddr, "rescue")) + "): "; !strings.Contains(errOut, want) || strings.Contains(errOut, "StrictHostKeyChecking=no") {
					t.Errorf("no key: stderr lacks %q, or has a line to connect\n%s", want, errOut)
				}
			})
		}
	}

	// a provider that reports them as a rule, and none this time
	want := "Warning: provider type fake reported no host key for the rescue system of web-01 this time: the first one, " + ssh.FingerprintSHA256(hostKeyOf(webAddr, "rescue")) + ", is believed, and pinned for this run.\n"
	for _, w := range []struct {
		args []string
		then string
	}{
		{nil, ", pinned probe, pinned entry, new version"},
		{[]string{"--no-image", "--", "uptime"}, ""},
	} {
		args := append([]string{"server", "rescue", "web-01", "--via", "provider", "--yes", "--account", "one"}, w.args...)
		e := hostKeyEnv(t)
		fakeReportsKeys = true
		_, errOut, code := e.run("", false, args...)
		if code != 0 || strings.Count(errOut, want) != 1 || strings.Contains(errOut, believedLine) || e.connections() != "new look"+w.then {
			t.Errorf("none this time, %q: code %d, connections %s, stderr lacks %q\n%s", w.args, code, e.connections(), want, errOut)
		}
		if w.args != nil && (len(e.sshCalls) != 1 || !hasOptions(e.sshCalls[0], "StrictHostKeyChecking=yes")) {
			t.Errorf("none this time, session: %q", e.sshCalls)
		}

		// and no key seen either
		e = hostKeyEnv(t)
		fakeReportsKeys, e.hk.silent = true, 1
		if _, errOut, code = e.run("", false, args...); code != exitUnreachable || len(e.sshCalls) != 0 || e.connections() != "new look" || !strings.Contains(errOut, "ended the first login before it showed a host key") {
			t.Errorf("none this time, no key, %q: code %d, connections %s, sessions %q\n%s", w.args, code, e.connections(), e.sshCalls, errOut)
		}
	}
}

// TestProviderRescueOnDisk: what answers after the provider's reset is asked
// what its / is on before its host key is pinned and before anything else
// goes there. One that runs from a disk is the server's own system.
func TestProviderRescueOnDisk(t *testing.T) {
	const (
		onDisk = "disk ext4 on /dev/sda1\n"
		says   = "The system that answers on " + webAddr + " runs from a disk, and a rescue system does not. It may be the one from before the reset, which has yet to go down: looking again (up to "
		warns  = "Warning: whether the system that answers on " + webAddr + " runs from a disk, as the server's own does, cannot be told ("
	)
	ways := []struct {
		name string
		args []string
		// then is what runs after the first login when it is right
		then string
	}{
		{"reinstall", []string{"server", "reinstall", "web-01", "--no-provision"}, ", pinned probe, pinned entry, new version, pinned installer, pinned reboot, unchecked new system"},
		{"rescue", []string{"server", "rescue", "web-01"}, ", pinned probe, pinned entry, new version"},
		{"--no-image", []string{"server", "rescue", "web-01", "--no-image"}, ""},
	}
	for _, w := range ways {
		for _, reports := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, host keys reported %v", w.name, reports), inBubble(func(t *testing.T) {
				args := append(slices.Clone(w.args), "--via", "provider", "--yes", "--account", "one")
				if w.name == "--no-image" {
					args = append(args, "--", "wipefs", "-a", "/dev/sda")
				}
				run := func(roots ...string) (*testEnv, string, int) {
					e := hostKeyEnv(t)
					ownWaits()
					e.rescueRoots = roots
					if fakeReportsKeys = reports; reports {
						fakeRescueKeys = fingerprintsOf(webAddr, "rescue", ssh.FingerprintSHA256)
					}
					_, errOut, code := e.run("", false, args...)
					return e, errOut, code
				}
				// refused says what is wrong with a run that took no system
				refused := func(e *testEnv, errOut string, code int) {
					t.Helper()
					if left := strings.Trim(strings.ReplaceAll(e.connections(), "new look", ""), ", "); code != exitUnreachable || left != "" || len(e.sshCalls) != 0 || strings.Contains(errOut, "pinned for this run") {
						t.Errorf("code %d, connections %s, sessions %q\n%s", code, e.connections(), e.sshCalls, errOut)
					}
					armed := " and run this again. The provider's rescue system may still be armed for the next boot: if you do not run this again, ump server unrescue web-01 disarms it"
					if strings.Contains(errOut, armed) == fakeReboots || strings.Contains(errOut, "unrescue") == fakeReboots {
						t.Errorf("an arm that reboots %v: %s", fakeReboots, errOut)
					}
					want := "after the reset a system that runs from a disk answers on " + webAddr + " (Debian GNU/Linux 12 (bookworm), ext4 on /dev/sda1), not the provider's rescue system: web-01 may have started from its disks again. Its host key was not pinned, and nothing was changed there. Look at the server at its provider (ump server describe web-01, its console) and run this again"
					if !strings.Contains(errOut, want) || strings.Count(errOut, says) != 1 {
						t.Errorf("stderr lacks %q, or does not say once %q\n%s", want, says, errOut)
					}
				}

				// it stays the server's own system
				e, errOut, code := run(onDisk)
				refused(e, errOut, code)

				// it was the one from before the reset
				e, errOut, code = run(onDisk, onDisk, "memory\n")
				if code != 0 || e.connections() != "new look, new look, new look"+w.then || strings.Count(errOut, says) != 1 || strings.Contains(errOut, warns) {
					t.Errorf("then the rescue system: code %d, connections %s\n%s", code, e.connections(), errOut)
				}

				// one that cannot tell is taken, with a warning where nothing
				// proved its key
				for root, why := range map[string]string{"": "it does not say", "unsure aufs on none\n": "aufs on none"} {
					e, errOut, code = run(root)
					if code != 0 || e.connections() != "new look"+w.then || strings.Contains(errOut, warns+why+"), and provider type fake reported no host key") != !reports || strings.Contains(errOut, says) {
						t.Errorf("cannot tell (%s): code %d, connections %s\n%s", why, code, e.connections(), errOut)
					}
				}

				// a rescue system that runs from a disk of its own, as the
				// provider says: the one that answers after that is taken
				asked := 0
				diskRescue := func(answer func() (bool, error)) (*testEnv, string, int) {
					asked = 0
					e := hostKeyEnv(t)
					ownWaits()
					e.rescueRoots = []string{onDisk}
					if fakeReportsKeys = reports; reports {
						fakeRescueKeys = fingerprintsOf(webAddr, "rescue", ssh.FingerprintSHA256)
					}
					fakeDiskRescue = func() (bool, error) { asked++; return answer() }
					_, errOut, code := e.run("", false, args...)
					return e, errOut, code
				}
				e, errOut, code = diskRescue(func() (bool, error) { return true, nil })
				if code != 0 || asked != 1 || e.connections() != "new look, new look"+w.then || strings.Contains(errOut, says) || strings.Contains(errOut, warns) {
					t.Errorf("a disk of its own: code %d, asked %d, connections %s\n%s", code, asked, e.connections(), errOut)
				}
				e, errOut, code = diskRescue(func() (bool, error) { return false, nil })
				refused(e, errOut, code)
				// (its rescue mode is a reboot by the provider: none is armed)
				fakeReboots = true
				e.rescueRoots = []string{onDisk}
				e.remoteCalls = nil
				_, errOut, code = e.run("", false, args...)
				refused(e, errOut, code)
				e, errOut, code = diskRescue(func() (bool, error) { return false, errors.New("no answer") })
				refused(e, errOut, code)
				if !strings.Contains(errOut, "(account one: whether web-01 runs the provider's rescue system cannot be told: no answer)") {
					t.Errorf("no answer: %s", errOut)
				}
			}))
		}
	}
}

// TestProviderRescueNoAnswer: a system that shows a host key which nothing
// proves, and does not say what it is, is looked at again before its key is
// pinned: the next login may get into the server's own system. What a system
// writes before its answer does not hide it. One that takes no key gets the
// terminal of --no-image at once; on the way into UMP's rescue system it is
// looked at again, as its keys may not be in place yet.
func TestProviderRescueNoAnswer(t *testing.T) {
	type answer struct {
		out, errOut string
		code        int
		// last: every login after it ends before the host key
		last bool
	}
	const (
		system = inst.RescueAnswerHead + "\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\n"
		bashrc = "Welcome\nto\nweb-01\n"
		onDisk = "ump: after the reset a system that runs from a disk answers on " + webAddr + " (Debian GNU/Linux 12 (bookworm), ext4 on /dev/sda1), not the provider's rescue system: web-01 may have started from its disks again. Its host key was not pinned, and nothing was changed there."
		noWord = "ump: after the reset the system that answers on " + webAddr + " did not say what it runs from (%s), and provider type fake reported no host key: it may be the one on the disks of web-01, not the provider's rescue system. Its host key was not pinned, and nothing was changed there."
		again  = "did not say what it runs from (%s): looking again (up to "
		noKey  = "The system that answers on " + webAddr + " does not take UMP's key yet: looking again (up to "
	)
	cut := "the login failed, or took longer than " + fmtWait(firstLoginLimit)
	disk, memory := answer{out: system + "disk ext4 on /dev/sda1\n"}, answer{out: system + "memory\n"}
	denied := answer{errOut: "root@" + webAddr + ": Permission denied (publickey,password).\n", code: 255}
	dropped := denied
	dropped.last = true
	noKeyTaken := "ump: the system that answers on " + webAddr + " did not accept UMP's key, so it was not asked what it runs from: it may be the one on the disks of web-01, not the provider's rescue system. Compare its host key " + ssh.FingerprintSHA256(hostKeyOf(webAddr, "rescue")) + " with the one on the server's console, and only when that shows the rescue system connect by hand (ssh "
	for name, c := range map[string]struct {
		// answers are those to each look, the last one from then on
		answers []answer
		reports bool
		// refused is the error of a system that is not taken; said is what
		// else ump writes
		refused, said string
		// looks are how often one that is taken was looked at; terminal is
		// the same where --no-image takes one that takes no key
		looks, terminal int
	}{
		"the connection is cut, then a disk":     {answers: []answer{{code: 255}, disk}, refused: onDisk, said: fmt.Sprintf(again, cut)},
		"cut after a part of it, then a disk":    {answers: []answer{{out: system, code: 255}, disk}, refused: onDisk, said: fmt.Sprintf(again, cut)},
		"the shell refuses the text":             {answers: []answer{{errOut: "syntax error\n", code: 127}}, refused: fmt.Sprintf(noWord, "exit status 127"), said: fmt.Sprintf(again, "exit status 127")},
		"something else, without an error":       {answers: []answer{{out: bashrc}}, refused: fmt.Sprintf(noWord, "it wrote something else"), said: fmt.Sprintf(again, "it wrote something else")},
		"the connection is cut, then in memory":  {answers: []answer{{code: 255}, memory}, looks: 2, said: fmt.Sprintf(again, cut)},
		"cut, with a key the provider reported":  {answers: []answer{{code: 255}}, reports: true, looks: 1, said: "shows a host key that provider type fake reported"},
		"a disk, after lines of its own":         {answers: []answer{{out: bashrc + disk.out}}, refused: onDisk},
		"a disk, after a line that does not end": {answers: []answer{{out: "> " + disk.out}}, refused: onDisk},
		"FreeBSD, after lines of its own":        {answers: []answer{{out: bashrc + inst.RescueAnswerHead + "\n0\n\nFreeBSD\n"}}, refused: "ump: after the reset FreeBSD answers at " + webAddr},
		"in memory, after lines of its own":      {answers: []answer{{out: bashrc + memory.out}}, looks: 1},
		"no key is taken":                        {answers: []answer{denied}, terminal: 1, said: noKey, refused: noKeyTaken},
		// as OpenSSH does after some logins that it denied
		"no key is taken, then cut before the host key":           {answers: []answer{denied, dropped}, terminal: 1, said: noKey, refused: noKeyTaken},
		"no key is taken, then cut, with a key that was reported": {answers: []answer{denied, dropped}, reports: true, terminal: 1, said: noKey, refused: "ump: the rescue system of web-01 did not accept UMP's key; connect by hand (ssh "},
		"no key is taken, the host key reported":                  {answers: []answer{denied}, reports: true, terminal: 1, said: noKey, refused: "ump: the rescue system of web-01 did not accept UMP's key; connect by hand (ssh "},
		"no key at first, then in memory":                         {answers: []answer{denied, memory}, terminal: 1, looks: 2, said: noKey},
		"no key at first, then with one reported":                 {answers: []answer{denied, memory}, reports: true, terminal: 1, looks: 2, said: noKey},
		"no key at first, then a disk":                            {answers: []answer{denied, disk}, terminal: 1, refused: onDisk, said: noKey},
		"a disk, which takes the key no more then":                {answers: []answer{disk, denied}, refused: onDisk, said: "runs from a disk, and a rescue system does not."},
	} {
		for way, w := range map[string]struct {
			args []string
			// then is what runs after the first login when it is right
			then string
		}{
			"reinstall":  {[]string{"server", "reinstall", "web-01", "--no-provision"}, ", pinned probe, pinned entry, new version, pinned installer, pinned reboot, unchecked new system"},
			"rescue":     {[]string{"server", "rescue", "web-01"}, ", pinned probe, pinned entry, new version"},
			"--no-image": {[]string{"server", "rescue", "web-01", "--no-image"}, ""},
		} {
			t.Run(name+", "+way, inBubble(func(t *testing.T) {
				args := append(slices.Clone(w.args), "--via", "provider", "--yes", "--account", "one")
				if way == "--no-image" {
					args = append(args, "--", "wipefs", "-a", "/dev/sda")
				}
				e := hostKeyEnv(t)
				ownWaits()
				if fakeReportsKeys = c.reports; c.reports {
					fakeRescueKeys = fingerprintsOf(webAddr, "rescue", ssh.FingerprintSHA256)
				}
				answers := c.answers
				e.onRemote = func(argv []string, _ string) (string, string, int, bool) {
					if argv[len(argv)-1] != inst.RescueProbe {
						return "", "", 0, false
					}
					a := answers[0]
					if len(answers) > 1 {
						answers = answers[1:]
					}
					if a.last {
						e.hk.silent = 1 << 30
					}
					return a.out, a.errOut, a.code, true
				}
				_, errOut, code := e.run("", false, args...)
				looks := strings.TrimSuffix(strings.Repeat("new look, ", c.looks), ", ")
				switch {
				case c.terminal != 0 && way == "--no-image":
					looks = strings.TrimSuffix(strings.Repeat("new look, ", c.terminal), ", ")
					note := "The system that answers on " + webAddr + " does not take UMP's key, so it was not asked whether it is the rescue system. Its host key is " + ssh.FingerprintSHA256(hostKeyOf(webAddr, "rescue")) + ".\n"
					if code != 0 || e.connections() != looks || len(e.sshCalls) != 1 || !hasOptions(e.sshCalls[0], "StrictHostKeyChecking=yes") || strings.Contains(errOut, note) == c.reports || strings.Contains(errOut, noKey) {
						t.Errorf("code %d, connections %s, sessions %q\n%s", code, e.connections(), e.sshCalls, errOut)
					}
					return
				case c.refused != "":
					if left := strings.Trim(strings.ReplaceAll(e.connections(), "new look", ""), ", "); code != exitUnreachable || left != "" || len(e.sshCalls) != 0 || !strings.Contains(errOut, c.refused) {
						t.Errorf("code %d, connections %s, sessions %q, stderr lacks %q\n%s", code, e.connections(), e.sshCalls, c.refused, errOut)
					}
				case code != 0 || e.connections() != looks+w.then:
					t.Errorf("code %d, connections %s\n%s", code, e.connections(), errOut)
				}
				if n := strings.Count(errOut, "looking again"); !strings.Contains(errOut, c.said) || n > 1 || strings.Contains(errOut, "cannot be told") {
					t.Errorf("looking again said %d times, stderr lacks %q\n%s", n, c.said, errOut)
				}
			}))
		}
	}
}

// TestProviderRescueUpAndDown: a server that goes down and comes up again is
// looked at anew, and what was seen before that is not forgotten; one that
// does so without end ends the wait all the same.
func TestProviderRescueUpAndDown(t *testing.T) {
	type answer struct {
		out  string
		code int
		// key: the system shows a host key; denied: and takes no key of ump's
		key, denied bool
		// down: the port does not answer once after it
		down bool
		// other: it is another system, with another host key
		other bool
	}
	const system = inst.RescueAnswerHead + "\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\n"
	disk, memory := answer{out: system + "disk ext4 on /dev/sda1\n", key: true}, answer{out: system + "memory\n", key: true}
	unsure := answer{out: system, key: true}
	cut, mute, denied := answer{code: 255}, answer{code: 127, key: true}, answer{code: 255, key: true, denied: true}
	down := func(a answer) answer { a.down = true; return a }
	other := func(a answer) answer { a.other = true; return a }
	const onDisk, noWord = "after the reset a system that runs from a disk answers on " + webAddr, "did not say what it runs from (exit status 127)"
	noReply := errors.New("no reply")
	for name, c := range map[string]struct {
		answers []answer // the last one from then on
		// err is in the error, which has exit status 5; own: the server runs
		// its own system
		err string
		own bool
		// key is whether a system is taken, taken what it says of its /, tells
		// that it says something (else it took no key), and looks how often it
		// was looked at
		key   bool
		taken inst.RootPlace
		tells bool
		looks int
		// rescues is what the provider says in turn when it is asked whether
		// its rescue system runs, from a disk of its own; nothing: it does not
		rescues []error
		// reports: the provider reported the host key
		reports bool
		// long: it ends with the wait for SSH, and not 90 seconds after the
		// server came up last
		long bool
	}{
		"a disk, down, then in memory":            {answers: []answer{disk, down(disk), memory}, key: true, taken: inst.RootMemory, tells: true, looks: 3},
		"a disk, down, then cut before the key":   {answers: []answer{down(disk), cut}, err: onDisk},
		"a disk that stays":                       {answers: []answer{down(disk), disk}, err: onDisk, own: true},
		"a disk, up and down without end":         {answers: []answer{down(disk)}, err: onDisk, own: true, long: true},
		"no answer, up and down without end":      {answers: []answer{down(mute)}, err: noWord, long: true},
		"no key taken, up and down without end":   {answers: []answer{down(denied)}, key: true, long: true},
		"no key taken, then cut before the key":   {answers: []answer{denied, cut}, key: true},
		"no key taken, cut without end":           {answers: []answer{denied, down(cut)}, key: true, long: true},
		"a disk, down, no key, then cut":          {answers: []answer{down(disk), denied, cut}, key: true},
		"a disk, then no key, down, then cut":     {answers: []answer{disk, down(denied), cut}, err: onDisk},
		"no key, then a disk, down, then cut":     {answers: []answer{denied, down(disk), cut}, err: onDisk},
		"a disk, down, then no key taken":         {answers: []answer{down(disk), denied}, key: true},
		"a disk, down, no key, then in memory":    {answers: []answer{down(disk), denied, down(denied), memory}, key: true, taken: inst.RootMemory, tells: true, looks: 4},
		"a disk, then no key, and it stays there": {answers: []answer{disk, denied}, err: onDisk, own: true},
		"a disk, then no answer of the same one":  {answers: []answer{disk, mute}, err: onDisk, own: true},
		"a disk, then failed logins of the same":  {answers: []answer{disk, {code: 255, key: true}, cut}, err: onDisk, own: true},
		"a disk, down, then no answer":            {answers: []answer{down(disk), mute}, err: noWord},
		"a disk, then no answer of another one":   {answers: []answer{disk, other(mute)}, err: noWord},
		"a disk, then another one takes no key":   {answers: []answer{disk, other(denied)}, key: true},
		"no answer, then a disk, then no answer":  {answers: []answer{mute, disk, mute}, err: onDisk, own: true},
		"a disk, then the same one cannot tell":   {answers: []answer{disk, unsure}, err: onDisk, own: true},
		"a disk, cut, then the same cannot tell":  {answers: []answer{disk, cut, mute, unsure}, err: onDisk, own: true},
		"a disk, then the same, key reported":     {answers: []answer{disk, unsure}, reports: true, err: onDisk, own: true},
		"a disk, then no answer, key reported":    {answers: []answer{disk, mute}, reports: true, err: onDisk, own: true},
		"a disk, asked in vain, cannot tell":      {answers: []answer{disk, unsure}, rescues: []error{noReply}, err: "no reply"},
		"a disk, then another one cannot tell":    {answers: []answer{disk, other(unsure)}, key: true, tells: true, looks: 2},
		"a disk, down, then it cannot tell":       {answers: []answer{down(disk), unsure}, key: true, tells: true, looks: 2},
		"a disk, asked in vain, then a rescue":    {answers: []answer{disk, disk, unsure}, rescues: []error{noReply, nil}, key: true, tells: true, looks: 3},
		"a disk, the provider's, then no answer":  {answers: []answer{disk, disk, mute}, rescues: []error{noReply, nil}, err: noWord},
		"a disk, the provider's, then no key":     {answers: []answer{disk, disk, denied}, rescues: []error{noReply, nil}, key: true},
	} {
		t.Run(name, inBubble(func(t *testing.T) {
			resetFakePower()
			resetFakeKeys()
			e := newTestEnv(t)
			ownWaits()
			t.Setenv("UMP_WAIT", "5m")
			if rescues := c.rescues; rescues != nil {
				fakeDiskRescue = func() (bool, error) {
					err := rescues[0]
					if len(rescues) > 1 {
						rescues = rescues[1:]
					}
					return err == nil, err
				}
			}
			info := &provider.RescueInfo{Address: webAddr, User: "root"}
			if c.reports {
				info.HostKeyFingerprints = fingerprintsOf(webAddr, e.system(), ssh.FingerprintSHA256)
			}
			began := time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			answers, looks, fails := c.answers, 0, false
			var errOut strings.Builder
			a := &app{stdout: io.Discard, stderr: &errOut, routes: &sshRoutes{},
				probe: func(context.Context, string) bool { up := !fails; fails = false; return up },
				sshExec: func(_ context.Context, argv []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
					w := answers[0]
					if len(answers) > 1 {
						answers = answers[1:]
					}
					looks++
					fails = w.down
					if e.hk.shows = ""; w.other {
						e.hk.shows = "another"
					}
					if w.key {
						e.hk.taken = map[string]string{}
						e.checkHostKey(argv)
					}
					if w.denied {
						io.WriteString(stderr, "root@"+webAddr+": Permission denied (publickey).\n")
					}
					io.WriteString(stdout, w.out)
					return w.code, nil
				}}
			defer a.routes.clean()
			m := provider.Machine{Provider: "fake", ID: "1", Name: "web-01", IPv4: webAddr}
			l, err := a.pinProviderRescue(ctx, m, &fakeProvider{}, info, "root", "key", true)
			if ctx.Err() != nil {
				t.Fatalf("it did not end: %d looks", looks)
			}
			if c.err != "" {
				if l != nil || err == nil || exitCodeFor(err) != exitUnreachable || !strings.Contains(err.Error(), c.err) || errors.As(err, new(startedOwn)) != c.own || a.route(webAddr).knownHosts != "" {
					t.Errorf("%+v, %v", l, err)
				}
			} else if err != nil || (l != nil) != c.key || c.key && (inst.ParseRescueProbe(l.out).Root != c.taken || l.denied == c.tells || a.route(webAddr).knownHosts == "") || c.looks != 0 && looks != c.looks {
				t.Errorf("%+v, %v, %d looks", l, err, looks)
			}
			if took := time.Since(began); (took > 3*time.Minute) != c.long || took > 8*time.Minute {
				t.Errorf("it took %s", took)
			}
			if n := strings.Count(errOut.String(), "looking again"); n != 1 {
				t.Errorf("looking again said %d times\n%s", n, errOut.String())
			}
			// only the host key that was pinned is still there
			files, _ := filepath.Glob(filepath.Join(a.routes.tmp, "known_hosts-*"))
			if pinned := a.route(webAddr).knownHosts; pinned == "" && len(files) != 0 || pinned != "" && !slices.Equal(files, []string{pinned}) {
				t.Errorf("pinned %q, left %q", pinned, files)
			}
		}))
	}
}

// TestProviderRescuePenalties: an OpenSSH that counts the logins it denies
// against ump's address (PerSourcePenalties) does not come to drop its
// connections: the login after the keys are in place gets in.
func TestProviderRescuePenalties(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := newTestEnv(t)
		ownWaits()
		waitDownTime = time.Hour
		var until time.Time
		penalty := func(seconds int) {
			if now := time.Now(); until.Before(now) {
				until = now
			}
			until = until.Add(time.Duration(seconds) * time.Second)
		}
		looks, dropped := 0, 0
		a := &app{stdout: io.Discard, stderr: io.Discard, routes: &sshRoutes{},
			probe: func(context.Context, string) bool { penalty(1); return true },
			sshExec: func(_ context.Context, argv []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
				looks++
				if time.Until(until) > 15*time.Second {
					dropped++
					return 255, nil
				}
				e.hk.taken = map[string]string{}
				e.checkHostKey(argv)
				if looks < 10 {
					penalty(5)
					io.WriteString(stderr, "root@"+webAddr+": Permission denied (publickey).\n")
					return 255, nil
				}
				io.WriteString(stdout, inst.RescueAnswerHead+"\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\nmemory\n")
				return 0, nil
			}}
		defer a.routes.clean()
		m := provider.Machine{Provider: "fake", ID: "1", Name: "web-01", IPv4: webAddr}
		l, err := a.pinProviderRescue(context.Background(), m, &fakeProvider{}, &provider.RescueInfo{Address: webAddr, User: "root"}, "root", "key", true)
		if err != nil || l == nil || l.denied || looks != 10 || dropped != 0 {
			t.Errorf("%+v, %v, %d looks, %d of them dropped", l, err, looks, dropped)
		}
	})
}

// TestProviderRescueStaysDown: a system that is not taken goes down, and
// nothing comes up. The error says so by its type, but for an interrupt.
func TestProviderRescueStaysDown(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprintf("interrupted %v", interrupted), inBubble(func(t *testing.T) {
			resetFakePower()
			resetFakeKeys()
			e := newTestEnv(t)
			ownWaits()
			t.Setenv("UMP_WAIT", "5m")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			probes := 0
			a := &app{stdout: io.Discard, stderr: io.Discard, routes: &sshRoutes{},
				probe: func(context.Context, string) bool {
					if probes++; probes == 2 && interrupted {
						cancel()
					}
					return false
				},
				sshExec: func(_ context.Context, argv []string, _ io.Reader, stdout, _ io.Writer) (int, error) {
					e.hk.taken = map[string]string{}
					e.checkHostKey(argv)
					io.WriteString(stdout, inst.RescueAnswerHead+"\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\ndisk ext4 on /dev/sda1\n")
					return 0, nil
				}}
			defer a.routes.clean()
			m := provider.Machine{Provider: "fake", ID: "1", Name: "web-01", IPv4: webAddr}
			l, err := a.pinProviderRescue(ctx, m, &fakeProvider{}, &provider.RescueInfo{Address: webAddr, User: "root"}, "root", "key", true)
			if l != nil || err == nil || errors.As(err, new(staysDown)) == interrupted || errors.Is(err, context.Canceled) != interrupted || !interrupted && exitCodeFor(err) != exitUnreachable {
				t.Errorf("%+v, %v", l, err)
			}
		}))
	}
}

// TestAlreadyRunning: an earlier run loaded UMP's rescue system, so
// nothing proves its host key: a warning, and the key is pinned.
func TestAlreadyRunning(t *testing.T) {
	e := hostKeyEnv(t)
	e.inImage = true
	_, errOut, code := e.run("", false, "server", "reinstall", "web-01", "--no-provision", "--yes", "--account", "one")
	if code != 0 || e.connections() != "unchecked probe, new version, pinned installer, pinned reboot, unchecked new system" {
		t.Errorf("code %d, connections %s\n%s", code, e.connections(), errOut)
	}
	if want := "Warning: an earlier run loaded the UMP rescue system of web-01, so there is no word to check it by: the first host key, " + ssh.FingerprintSHA256(hostKeyOf(webAddr, "image")) + ", is believed, and pinned for this run.\n"; strings.Count(errOut, "Warning: ") != 1 || !strings.Contains(errOut, want) {
		t.Errorf("stderr lacks %q once\n%s", want, errOut)
	}
}

// TestWordIsNotPrinted: an entry script that prints the kernel's command
// line shows no word (testEnv.run looks for it in every output).
func TestWordIsNotPrinted(t *testing.T) {
	e := hostKeyEnv(t)
	e.directRoot, e.hk.prints = true, true
	for range 2 {
		e.kexeced = false
		_, errOut, code := e.run("", false, "server", "rescue", "web-01", "--via", "direct", "--yes", "--verbose", "--account", "one")
		if code != 0 || !strings.Contains(errOut, "==> cmdline: ump.nonce=\u2026 panic=30\n") {
			t.Errorf("code %d\n%s", code, errOut)
		}
	}
	// a new word for each run of the script
	var words []string
	for _, argv := range e.remoteCalls {
		if m := wordArg.FindStringSubmatch(argv[len(argv)-1]); m != nil {
			words = append(words, m[1])
		}
	}
	if len(words) != 2 || words[0] == words[1] {
		t.Errorf("%d words, the same: %v", len(words), len(words) == 2 && words[0] == words[1])
	}
}

// TestHostKeyThroughJumpHost: a pinned route keeps its jump host.
func TestHostKeyThroughJumpHost(t *testing.T) {
	e := setupFleetPXE(t)
	e.writeProfiles()
	e.directRoot, e.hk.otherWords = true, 1
	_, errOut, code := e.run("", false, "server", "reinstall", "pxe/web-07", "--via", "direct", "--no-provision", "--yes")
	if want := "unchecked probe, unchecked probe, unchecked entry, new version, new version, pinned installer, pinned reboot, "; code != 0 || !strings.Contains(e.connections(), want) {
		t.Errorf("code %d, connections %s\n%s", code, e.connections(), errOut)
	}
	for _, argv := range e.remoteCalls {
		if !slices.Contains(argv, "-W") && !hasOptions(argv, "ProxyJump=ump@198.51.100.7") {
			t.Errorf("no jump: %q", argv)
		}
	}
	if strings.Contains(errOut, "host key: ") {
		t.Errorf("PXE's rescue system reports its host keys:\n%s", errOut)
	}
}

// TestBelievedOnce: the plan of an installation of several servers says
// once per provider that its rescue systems' first host keys are
// believed.
func TestBelievedOnce(t *testing.T) {
	e := hostKeyEnv(t)
	for _, c := range []struct {
		args []string
		want int
	}{
		{nil, 1},
		{[]string{"--via", "provider"}, 1},
		{[]string{"--via", "direct"}, 0},
	} {
		// without --yes: the plan, and nothing else
		_, errOut, code := e.run("", false, append([]string{"server", "multiinstall", "web-01", "db-01", "--no-provision", "--account", "one"}, c.args...)...)
		if code != exitAborted || strings.Count(errOut, believedLine) != c.want || len(e.remoteCalls) != 0 {
			t.Errorf("%v: code %d, not %d times %q:\n%s", c.args, code, c.want, believedLine, errOut)
		}
	}
}

// TestBelievedNote: which plans say it, and how the providers are named.
func TestBelievedNote(t *testing.T) {
	resetFakeKeys()
	defer resetFakeKeys()
	m := provider.Machine{Provider: "hetzner-cloud", ID: "1", Name: "web-01"}
	p := &fakeProvider{}
	const cloud = "host key: Hetzner Cloud reports none for its rescue system, so the first one is believed"
	for via, want := range map[string]string{"": cloud, "auto": cloud, "provider": cloud, "direct": ""} {
		if got := believedNote(m, p, via); got != want {
			t.Errorf("--via %q: %q, want %q", via, got, want)
		}
	}
	fakeKeyless = true
	if got := believedNote(m, p, "auto"); got != "" {
		t.Errorf("a rescue system that takes no key: %q", got)
	}
	fakeKeyless = false
	fakeReportsKeys = true
	if got := believedNote(m, p, "auto"); got != "" {
		t.Errorf("a provider that reports them: %q", got)
	}
	if got := believedNote(m, struct{ provider.Provider }{p}, "auto"); got != "" {
		t.Errorf("a provider without a rescue system: %q", got)
	}
}

// TestHetznerHostKeys: the texts with the providers they are about.
// Hetzner Robot gives MD5 fingerprints for its older systems.
func TestHetznerHostKeys(t *testing.T) {
	resetFakePower()
	resetFakeKeys()
	defer resetFakeKeys()
	e := newTestEnv(t)
	m := provider.Machine{Provider: "hetzner-robot", ID: "1", Name: "web-01", IPv4: webAddr}
	for _, right := range []bool{true, false} {
		fakeReportsKeys = true
		system := map[bool]string{true: "running", false: "another"}[right]
		info := &provider.RescueInfo{Address: webAddr, User: "root", HostKeyFingerprints: fingerprintsOf(webAddr, system, ssh.FingerprintLegacyMD5)}
		var errOut strings.Builder
		a := &app{stdout: io.Discard, stderr: &errOut, routes: &sshRoutes{},
			sshExec: func(_ context.Context, argv []string, _ io.Reader, _, _ io.Writer) (int, error) {
				e.hk.taken = map[string]string{}
				if cmd := argv[len(argv)-1]; cmd != inst.RescueProbe || e.checkHostKey(argv) != "" {
					t.Errorf("ran %q", argv)
				}
				return 0, nil
			}}
		l, err := a.pinProviderRescue(context.Background(), m, &fakeProvider{}, info, "root", "key", false)
		pinned := a.route(webAddr).knownHosts
		shown := ssh.FingerprintSHA256(hostKeyOf(webAddr, "running"))
		if right {
			if l == nil || err != nil || pinned == "" || errOut.String() != "The rescue system of web-01 shows a host key that Hetzner Robot reported ("+shown+"); it is pinned for this run.\n" {
				t.Errorf("right: %v, %v, pinned %q, %q", l, err, pinned, errOut.String())
			}
		} else if l != nil || pinned != "" || exitCodeFor(err) != exitUnreachable ||
			!strings.HasPrefix(err.Error(), "the rescue system of web-01 shows the host key "+shown+", and Hetzner Robot reported others (") || !strings.Contains(err.Error(), "): nothing was sent to it") {
			t.Errorf("wrong: %v, pinned %q, %v", l, pinned, err)
		}
		a.routes.clean()
	}
}

// sshdFor is an SSH server on this machine's loopback for the real ssh:
// it lets key in, and answers every command with the version command's
// output. Its host keys can be exchanged, as by another system at the
// address.
type sshdFor struct {
	addr string
	port string
	out  string

	mu       sync.Mutex
	hostKeys []ssh.Signer
	ran      []string
	// hangs: it never ends a command, and keeps its connections open
	// when the other side is gone
	hangs bool
	// agents: how many sessions asked for the forwarding of the client's
	// agent
	agents int
}

func newSSHD(t *testing.T, key ssh.PublicKey, out string, hostKeys ...ssh.Signer) *sshdFor {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	s := &sshdFor{out: out, hostKeys: hostKeys}
	s.addr, s.port, _ = net.SplitHostPort(l.Addr().String())
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(c, key)
		}
	}()
	return s
}

// staysOpen is a connection that the SSH server does not close.
type staysOpen struct{ net.Conn }

func (staysOpen) Close() error { return nil }

func (s *sshdFor) serve(c net.Conn, key ssh.PublicKey) {
	s.mu.Lock()
	hangs := s.hangs
	s.mu.Unlock()
	if hangs {
		c = staysOpen{c}
	}
	defer c.Close()
	conf := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if !bytes.Equal(k.Marshal(), key.Marshal()) {
			return nil, errors.New("another key")
		}
		return nil, nil
	}}
	s.mu.Lock()
	for _, k := range s.hostKeys {
		conf.AddHostKey(k)
	}
	s.mu.Unlock()
	conn, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			return
		}
		for r := range reqs {
			if r.Type == "auth-agent-req@openssh.com" {
				s.mu.Lock()
				s.agents++
				s.mu.Unlock()
			}
			if r.Type != "exec" {
				r.Reply(false, nil)
				continue
			}
			var cmd struct{ Command string }
			ssh.Unmarshal(r.Payload, &cmd)
			s.mu.Lock()
			s.ran = append(s.ran, cmd.Command)
			s.mu.Unlock()
			r.Reply(true, nil)
			if hangs {
				continue
			}
			io.WriteString(ch, s.out)
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
			ch.Close()
		}
	}
}

// commands are the commands the server ran since the last call.
func (s *sshdFor) commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ran := s.ran
	s.ran = nil
	return ran
}

// hang makes it end no command from now on.
func (s *sshdFor) hang() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hangs = true
}

// become exchanges its host keys.
func (s *sshdFor) become(hostKeys ...ssh.Signer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hostKeys = hostKeys
}

// sshJump is a jump host on the loopback: it lets key in and forwards.
// hop is how ProxyJump names it, ended gets a value for each connection
// that ended, and with other set it shows another host key.
type sshJump struct {
	hop   string
	ended chan struct{}
	other atomic.Bool
}

func newSSHJump(t *testing.T, key ssh.PublicKey) *sshJump {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	j := &sshJump{hop: "ump@" + l.Addr().String(), ended: make(chan struct{}, 100)}
	host, other := newED25519Signer(t), newED25519Signer(t)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			conf := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
				if !bytes.Equal(k.Marshal(), key.Marshal()) {
					return nil, errors.New("another key")
				}
				return nil, nil
			}}
			if j.other.Load() {
				conf.AddHostKey(other)
			} else {
				conf.AddHostKey(host)
			}
			go j.serve(c, conf)
		}
	}()
	return j
}

func (j *sshJump) serve(c net.Conn, conf *ssh.ServerConfig) {
	defer c.Close()
	conn, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	go func() {
		conn.Wait()
		j.ended <- struct{}{}
	}()
	for nc := range chans {
		var to struct {
			Host       string
			Port       uint32
			OriginHost string
			OriginPort uint32
		}
		if err := ssh.Unmarshal(nc.ExtraData(), &to); err != nil || nc.ChannelType() != "direct-tcpip" {
			nc.Reject(ssh.UnknownChannelType, "")
			continue
		}
		out, err := net.Dial("tcp", net.JoinHostPort(to.Host, strconv.Itoa(int(to.Port))))
		if err != nil {
			nc.Reject(ssh.ConnectionFailed, "")
			continue
		}
		ch, reqs, err := nc.Accept()
		if err != nil {
			out.Close()
			return
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			io.Copy(out, ch)
			out.(*net.TCPConn).CloseWrite()
		}()
		go func() {
			io.Copy(ch, out)
			ch.Close()
			out.Close()
		}()
	}
}

// newSigner is key as an SSH server and ssh take it.
func newSigner(t *testing.T, key crypto.Signer) ssh.Signer {
	t.Helper()
	s, err := ssh.NewSignerFromSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// newED25519Signer is a new Ed25519 key.
func newED25519Signer(t *testing.T) ssh.Signer {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return newSigner(t, key)
}

// newRSASigner is a new RSA key.
func newRSASigner(t *testing.T) ssh.Signer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return newSigner(t, key)
}

// sshEnv is an app that runs OpenSSH itself, as ump does (execSSH),
// against servers on the loopback: with a key and a configuration of the
// test's, and no agent, key or known_hosts file of whoever runs it.
type sshEnv struct {
	t       *testing.T
	a       *app
	errOut  strings.Builder
	key     ssh.PublicKey
	keyFile string
	dir     string
	// port is the machine's, for every address
	port string
}

// newSSHEnv keeps its files, and ump's, in a directory of that name.
func newSSHEnv(t *testing.T, name string) *sshEnv {
	t.Helper()
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("no ssh")
	}
	e := &sshEnv{t: t, dir: filepath.Join(t.TempDir(), name)}
	if err := os.Mkdir(e.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", e.dir)
	// ssh writes a path by the locale
	t.Setenv("LC_ALL", "C")
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	e.key, e.keyFile = newSigner(t, key).PublicKey(), filepath.Join(e.dir, "key")
	if err := os.WriteFile(e.keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	e.configure("IdentityAgent none\n")
	e.a = &app{stdout: io.Discard, stderr: &e.errOut, verbose: true, routes: &sshRoutes{}}
	e.a.sshExec = func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		argv = append([]string{"ssh", "-F", filepath.Join(e.dir, "config"), "-o", "Port=" + e.port}, argv[1:]...)
		return execSSH(ctx, argv, stdin, stdout, stderr)
	}
	t.Cleanup(e.a.routes.clean)
	return e
}

// configure writes the ssh_config.
func (e *sshEnv) configure(text string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(e.dir, "config"), []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// run is a later connection of the run to addr: its exit status and what
// ssh wrote.
func (e *sshEnv) run(addr string) (int, string) {
	e.t.Helper()
	var out, msg bytes.Buffer
	code, err := e.a.sshExec(context.Background(), withSSHOptions(e.a.sshTo("root", addr, []string{e.keyFile}, true, true, []string{"uptime"}), batchOptions(30*time.Second)...), nil, &out, &msg)
	if err != nil {
		e.t.Fatal(err)
	}
	return code, msg.String()
}

// TestFirstLoginWithSSH runs OpenSSH itself, against a server on the
// loopback: what ump relies on is how ssh takes the options.
func TestFirstLoginWithSSH(t *testing.T) {
	// a temporary directory whose name ssh takes in quotes, and escapes
	// in what it writes
	e := newSSHEnv(t, "with sp\u00e4ce")
	a, errOut, keyFile := e.a, &e.errOut, e.keyFile
	rsaKey, host := newRSASigner(t), newED25519Signer(t)
	word := inst.NewWord()
	srv := newSSHD(t, e.key, "2026.10.12\nword "+word+"\n", rsaKey, host)
	e.port = srv.port
	ctx := context.Background()

	// the host key of the types asked for, and it alone
	for _, c := range []struct {
		algorithms []string
		want       ssh.Signer
	}{
		{[]string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}, rsaKey},
		{[]string{ssh.KeyAlgoED25519}, host},
	} {
		l, err := a.loginFirst(ctx, "root", srv.addr, []string{keyFile}, true, c.algorithms, 30*time.Second, "true")
		if err != nil || l.code != 0 || l.denied || l.key == nil || !bytes.Equal(l.key.Marshal(), c.want.PublicKey().Marshal()) {
			t.Fatalf("%v: %v, %+v\n%s", c.algorithms, err, l, errOut.String())
		}
		l.drop()
	}
	// a system that does not take the key, as ssh says it
	e.port = newSSHD(t, host.PublicKey(), "", host).port
	if l, err := a.loginFirst(ctx, "root", srv.addr, []string{keyFile}, true, nil, 30*time.Second, "true"); err != nil || l.code != 255 || !l.denied || l.key == nil {
		t.Errorf("the key is not taken: %v, %+v\n%s", err, l, errOut.String())
	}
	e.port = srv.port

	// a login that is not pinned leaves nothing: the next one takes
	// whatever key the server has then
	if r := a.route(srv.addr); r.knownHosts != "" {
		t.Errorf("route %+v", r)
	}
	srv.commands()
	if _, _, err := a.waitForImage(ctx, provider.Machine{Name: "web-01"}, srv.addr, keyFile, word, false); err != nil {
		t.Fatalf("%v\n%s", err, errOut.String())
	}
	if got := srv.commands(); !slices.Equal(got, []string{inst.VersionCommand}) {
		t.Errorf("the first login ran %q", got)
	}
	if code, msg := e.run(srv.addr); code != 0 || !slices.Equal(srv.commands(), []string{"uptime"}) {
		t.Errorf("pinned: exit %d, %s", code, msg)
	}

	// another system at the address gets nothing, and ump reads that from
	// what ssh says, also where it has no key of the pinned one's type
	for name, other := range map[string]ssh.Signer{"another host key": newED25519Signer(t), "a host key of another type": rsaKey} {
		srv.become(other)
		if code, msg := e.run(srv.addr); code != 255 || len(srv.commands()) != 0 || !errors.Is(a.otherSystem(srv.addr, msg), errOtherSystem) {
			t.Errorf("%s: exit %d, %s", name, code, msg)
		}
	}

	// an ssh configuration that prefers another type of host key than the
	// first login asked for, and forwards the agent of whoever runs ump.
	// The agent's socket has a short name: a long path is none for one
	t.Chdir(e.dir)
	l, err := net.Listen("unix", "agent")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go agent.ServeAgent(agent.NewKeyring(), c)
		}
	}()
	e.configure("IdentityAgent agent\nForwardAgent yes\nHostKeyAlgorithms rsa-sha2-512,rsa-sha2-256,ssh-ed25519\n")
	agents := func() int {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return srv.agents
	}
	srv.become(rsaKey, host)
	a.unpin(srv.addr)
	m := provider.Machine{Provider: "hetzner-robot", ID: "1", Name: "web-01"}
	info := &provider.RescueInfo{Address: srv.addr, HostKeyFingerprints: []provider.HostKeyFingerprint{
		provider.NewHostKeyFingerprint("RSA", 2048, ssh.FingerprintSHA256(rsaKey.PublicKey())),
		provider.NewHostKeyFingerprint("ED25519", 256, ssh.FingerprintSHA256(host.PublicKey())),
	}}
	if l, err := a.pinProviderRescue(ctx, m, &fakeProvider{}, info, "root", keyFile, false); err != nil || l == nil {
		t.Fatalf("with a configuration: %v, %v\n%s", l, err, errOut.String())
	}
	if n := agents(); n != 0 {
		t.Errorf("the first login forwarded the agent")
	}
	if code, msg := e.run(srv.addr); code != 0 {
		t.Errorf("pinned, with a configuration: exit %d, %s", code, msg)
	}
	if n := agents(); n != 1 {
		t.Errorf("the configuration forwards no agent: %d", n)
	}
}

// jumpConfig lets ssh into the jump host of a test. ssh starts a second
// one for it, with the same configuration and none of the options.
func (e *sshEnv) jumpConfig() {
	e.configure("IdentityAgent none\nBatchMode yes\nIdentitiesOnly yes\nIdentityFile " + e.keyFile + "\nStrictHostKeyChecking accept-new\nUserKnownHostsFile " + filepath.Join(e.dir, "known_hosts") + "\nGlobalKnownHostsFile /dev/null\n")
}

// TestJumpHostWithSSH: whose host key ssh refused, with the machine
// behind a jump host.
func TestJumpHostWithSSH(t *testing.T) {
	e := newSSHEnv(t, "tmp")
	e.jumpConfig()
	jump, rsaKey, host, word := newSSHJump(t, e.key), newRSASigner(t), newED25519Signer(t), inst.NewWord()
	srv := newSSHD(t, e.key, "2026.10.12\nword "+word+"\n", rsaKey, host)
	e.port = srv.port
	e.a.setRoute(srv.addr, sshRoute{jump: jump.hop})
	if _, _, err := e.a.waitForImage(context.Background(), provider.Machine{Name: "web-01"}, srv.addr, e.keyFile, word, false); err != nil {
		t.Fatalf("%v\n%s", err, e.errOut.String())
	}
	if code, msg := e.run(srv.addr); code != 0 || !slices.Equal(srv.commands(), []string{inst.VersionCommand, "uptime"}) {
		t.Errorf("pinned: exit %d, %s", code, msg)
	}
	for name, other := range map[string]ssh.Signer{"another host key": newED25519Signer(t), "a host key of another type": rsaKey} {
		srv.become(other)
		if code, msg := e.run(srv.addr); code != 255 || len(srv.commands()) != 0 || !errors.Is(e.a.otherSystem(srv.addr, msg), errOtherSystem) {
			t.Errorf("%s: exit %d, %s", name, code, msg)
		}
	}
	// the jump host itself is another: that says nothing of the machine
	srv.become(rsaKey, host)
	jump.other.Store(true)
	if code, msg := e.run(srv.addr); code != 255 || !strings.Contains(msg, "Host key verification failed") || e.a.otherSystem(srv.addr, msg) != nil {
		t.Errorf("another jump host: exit %d, %s", code, msg)
	}
}

// TestFirstLoginEndsWithSSH: the limit of a first login ends it where
// the system lets ump in, never ends the command and keeps the
// connection open. Behind a jump host a second ssh holds that
// connection, and ump's stderr with it: it ends too.
func TestFirstLoginEndsWithSSH(t *testing.T) {
	old := firstLoginLimit
	defer func() { firstLoginLimit = old }()
	for _, jumps := range []bool{false, true} {
		e := newSSHEnv(t, "tmp")
		e.jumpConfig()
		jump := newSSHJump(t, e.key)
		srv := newSSHD(t, e.key, "", newED25519Signer(t))
		srv.hang()
		e.port = srv.port
		if jumps {
			e.a.setRoute(srv.addr, sshRoute{jump: jump.hop})
		}
		// a machine under load may need longer than the first limits to
		// come to the command
		reached := false
		for firstLoginLimit = 2 * time.Second; !reached && firstLoginLimit < 5*time.Minute; firstLoginLimit *= 2 {
			done := make(chan error, 1)
			go func() {
				l, err := e.a.loginFirst(context.Background(), "root", srv.addr, []string{e.keyFile}, true, nil, time.Minute, inst.VersionCommand)
				if err == nil && (l.code != 255 || l.denied) {
					err = fmt.Errorf("exit status %d, denied %v", l.code, l.denied)
				}
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("jump host %v: %v", jumps, err)
				}
			case <-time.After(firstLoginLimit + time.Minute):
				t.Fatalf("jump host %v: the login goes on after its limit", jumps)
			}
			reached = len(srv.commands()) > 0
		}
		if !reached {
			t.Fatalf("jump host %v: no login came to the command\n%s", jumps, e.errOut.String())
		}
		if jumps {
			select {
			case <-jump.ended:
			case <-time.After(time.Minute):
				t.Error("the ssh to the jump host is left")
			}
		}
	}
}
