// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	inst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/provider"
)

// The rescue systems on the way make new host keys at every boot, so the
// first key each of them shows has to prove itself. OpenSSH can keep it
// to itself until then: the first login accepts a new key and writes it
// into a file of that login alone (sshRoute.first), ump checks what came
// with it (the word UMP's rescue system was loaded with, the
// fingerprints the provider reported), and only then the file becomes
// the route's known_hosts, which every later connection of the run must
// match. A login that does not prove itself leaves nothing behind.

// firstLogin is a login to a system whose host key ump does not have
// yet: what its command wrote, its exit status, the host key the system
// showed (nil when ump saw none), and the known_hosts file with it.
type firstLogin struct {
	out  string
	code int
	key  ssh.PublicKey
	file string
}

// drop forgets the host key of the login.
func (l *firstLogin) drop() { os.Remove(l.file) }

// firstLoginLimit is how long a first login and its command may take,
// and maxFirstOutput how much of what each of its streams writes is
// kept. Nobody knows yet which system answers: one that lets ump in and
// never ends the command, or writes without end, fails that login, and
// the wait it is part of goes on to its own end.
var firstLoginLimit = 30 * time.Second

const maxFirstOutput = 16 << 10

// firstOutput keeps what is written to it up to maxFirstOutput; past
// that it drops the rest and calls full.
type firstOutput struct {
	bytes.Buffer
	full func()
}

func (o *firstOutput) Write(p []byte) (int, error) {
	if room := maxFirstOutput - o.Len(); len(p) > room {
		o.Buffer.Write(p[:room])
		o.full()
		return len(p), nil
	}
	return o.Buffer.Write(p)
}

// oneLine is what a system says of itself as a message shows it: on one
// line and without control characters, so that it can neither write a
// line of ump's nor hide one.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }), " ")
}

// needTempDir makes sure, before anything happens to m, that ump can keep
// the host keys of the rescue systems on the way: the first login comes
// when the running system of m is gone already. A file is written too: a
// full file system in memory (a /tmp) still makes directories.
func (a *app) needTempDir(m provider.Machine) error {
	dir, err := a.tempDir()
	if err == nil {
		var f *os.File
		if f, err = os.CreateTemp(dir, "room-"); err == nil {
			_, err = f.Write(make([]byte, 4<<10))
			err = errors.Join(err, f.Close(), os.Remove(f.Name()))
		}
	}
	if err != nil {
		return fmt.Errorf("ump needs a temporary directory for the host keys of the rescue system: %w; nothing was changed on %s", err, m.Name)
	}
	return nil
}

// loginFirst logs in to addr as user with the keys and runs command
// there, taking whatever host key the system shows, for this login alone
// (pinLogin takes it for the run). algorithms are the host key types to
// ask for; none: ssh's own order. A system that does not answer, does
// not let ump in or does not end the command (firstLoginLimit) is no
// error: its exit status is not 0.
func (a *app) loginFirst(ctx context.Context, user, addr string, identities []string, identitiesOnly bool, algorithms []string, timeout time.Duration, command string) (*firstLogin, error) {
	dir, err := a.tempDir()
	if err != nil {
		return nil, err
	}
	// made by ump (0600), and empty: ssh appends to it
	f, err := os.CreateTemp(dir, "known_hosts-first-")
	if err != nil {
		return nil, err
	}
	l := &firstLogin{file: f.Name()}
	if err := f.Close(); err != nil {
		return nil, err
	}
	r := a.route(addr)
	r.knownHosts, r.first, r.algorithms = l.file, true, algorithms
	argv := withSSHOptions(sshArgs(r, user, addr, identities, identitiesOnly, true, []string{command}), batchOptions(timeout)...)
	lctx, cancel := context.WithTimeout(ctx, firstLoginLimit)
	defer cancel()
	out, errb := &firstOutput{full: cancel}, &firstOutput{full: cancel}
	l.code, err = a.sshExec(lctx, argv, nil, out, errb)
	if err := ctx.Err(); err != nil {
		l.drop()
		return nil, err
	}
	if err != nil || lctx.Err() != nil {
		l.code = 255
	}
	if l.code != 0 && a.verbose {
		fmt.Fprintf(a.stderr, "\nssh %s@%s: %s", user, addr, oneLine(errb.String()))
	}
	l.out = out.String()
	data, err := os.ReadFile(l.file)
	if err != nil {
		return nil, err
	}
	if _, _, key, _, _, err := ssh.ParseKnownHosts(data); err == nil {
		l.key = key
	}
	return l, nil
}

// keyAlgorithms are the host key algorithms of the connections that
// take key alone. Those of its type come first: a server has keys of
// several types, and is to show this one. The other usual ones follow
// for a system that has none of that type: ssh then sees its key,
// refuses it and says so (otherSystem), where without a type in common
// it ends without a word, like a connection that was lost.
func keyAlgorithms(key ssh.PublicKey) []string {
	rsa := []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	algorithms := []string{key.Type()}
	if key.Type() == ssh.KeyAlgoRSA {
		algorithms = slices.Clone(rsa)
	}
	for _, alg := range append([]string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521}, rsa...) {
		if !slices.Contains(algorithms, alg) {
			algorithms = append(algorithms, alg)
		}
	}
	return algorithms
}

// pinLogin pins the host key of a first login for the run: ump's
// connections to addr take that key alone from now on. They ask for its
// type first (keyAlgorithms), whatever an ssh configuration prefers: it
// would get a key that is not pinned.
func (a *app) pinLogin(addr string, l *firstLogin) {
	r := a.route(addr)
	if old := r.knownHosts; old != "" && old != l.file {
		// the system before it at this address is gone
		os.Remove(old)
	}
	r.knownHosts, r.algorithms = l.file, keyAlgorithms(l.key)
	a.setRoute(addr, r)
}

// otherSystem is the error of a connection that ssh refused, by what it
// wrote (out), because the system at addr shows another host key than
// the one this run pinned there. nil where that is not why the
// connection ended. ssh names the known_hosts file with the key it
// expected, and only the route's counts. The ssh that goes to a jump
// host writes the same with another file. And out has what the system
// wrote as well, once it was let in: one that says that the check failed
// may have the specification already, but it cannot name the file.
func (a *app) otherSystem(addr, out string) error {
	r := a.route(addr)
	if r.knownHosts == "" || !strings.Contains(out, "Host key verification failed") || !namesFile(out, r.knownHosts) {
		return nil
	}
	return withExit(exitUnreachable, fmt.Errorf("the system on %s %w: nothing was sent to it. The server may have started from its disks again, or somebody on the way answers in its place: look at its console before you run this again", addr, errOtherSystem))
}

// errOtherSystem is in the error of otherSystem, for errors.Is.
var errOtherSystem = errors.New("is not the rescue system this run pinned (it shows another host key)")

// namesFile says whether what ssh wrote names a file of the run's
// directory (tempDir): its name and the directory's, which is random.
// The path as a whole may stand there in another way: ssh escapes
// backslashes (every path on Windows), and what is not ASCII by the
// locale.
func namesFile(out, path string) bool {
	return strings.Contains(out, filepath.Base(filepath.Dir(path))) && strings.Contains(out, filepath.Base(path))
}

// knownHostsValue is a file as ssh's UserKnownHostsFile takes it, which
// is a list of files between spaces.
func knownHostsValue(path string) string {
	if strings.ContainsAny(path, " \t") {
		return `"` + path + `"`
	}
	return path
}

// providerNames are the providers with a rescue system as people know
// them, by type.
var providerNames = map[string]string{
	"hetzner-robot": "Hetzner Robot",
	"hetzner-cloud": "Hetzner Cloud",
	"ovh":           "OVHcloud",
	"linode":        "Linode",
}

// providerName is the provider of m as people know it.
func providerName(m provider.Machine) string {
	return nonEmpty(providerNames[m.Provider], "provider type "+m.Provider)
}

// reportsHostKeys says whether the provider reports the host keys of the
// rescue system of m when it arms it.
func reportsHostKeys(m provider.Machine, prov provider.Provider) bool {
	hr, ok := prov.(provider.RescueHostKeyReporter)
	return ok && hr.ReportsRescueHostKeys(m)
}

// believedNote is what a plan says of the way via for m where it leads
// through a rescue system of the provider whose host key nothing
// reports: the first one that answers is believed. Empty where no such
// system is on the way: the direct way, a rescue system that reports in
// by itself (provider.RescueWaiter), one that takes no key.
func believedNote(m provider.Machine, prov provider.Provider, via string) string {
	if via == "direct" || reportsHostKeys(m, prov) {
		return ""
	}
	if _, ok := prov.(provider.Rescue); !ok {
		return ""
	}
	if _, ok := prov.(provider.RescueWaiter); ok {
		return ""
	}
	if kr, ok := prov.(provider.KeylessRescue); ok && kr.RescueTakesNoKey(m) {
		return ""
	}
	return fmt.Sprintf("host key: %s reports none for its rescue system, so the first one is believed", providerName(m))
}

// noteBelieved prints believedNote.
func (a *app) noteBelieved(m provider.Machine, prov provider.Provider, via string) {
	if n := believedNote(m, prov, via); n != "" {
		fmt.Fprintln(a.stderr, n)
	}
}

// pinProviderRescue logs in to the provider's rescue system for the
// first time, with a command that does nothing, and pins its host key
// for the run: a key the provider reported when it armed the rescue
// system (info), or the first one where it reports none. A system that
// shows another key than the reported ones, or none to compare with
// them, gets nothing else, and the error has exit status 5. reached is
// false when no host key was seen and none was reported: the system did
// not answer.
func (a *app) pinProviderRescue(ctx context.Context, m provider.Machine, prov provider.Provider, info *provider.RescueInfo, user, keyPath string) (reached bool, err error) {
	reported := info.HostKeyFingerprints
	var algorithms []string
	for _, alg := range provider.HostKeyAlgorithms(reported) {
		// OpenSSH knows no DSA any more, and refuses a list with it
		if alg != ssh.InsecureKeyAlgoDSA {
			algorithms = append(algorithms, alg)
		}
	}
	l, err := a.loginFirst(ctx, user, info.Address, []string{keyPath}, true, algorithms, 10*time.Second, "true")
	if err != nil {
		return false, err
	}
	var others []string
	for _, f := range reported {
		others = append(others, strings.TrimSpace(f.Type+" "+f.Fingerprint))
	}
	if l.key == nil {
		l.drop()
		if len(reported) == 0 {
			return false, nil
		}
		return false, withExit(exitUnreachable, fmt.Errorf("the rescue system of %s showed no host key to compare with those %s reported (%s): the connection ended before that, or it has keys of other types only. Nothing was sent to it: run this again, and when it stays so look at the server at its provider (its console)", m.Name, providerName(m), strings.Join(others, ", ")))
	}
	shown := ssh.FingerprintSHA256(l.key)
	switch err := provider.CheckHostKey(reported, l.key); {
	case err == nil:
		fmt.Fprintf(a.stderr, "The rescue system of %s shows a host key that %s reported (%s); it is pinned for this run.\n", m.Name, providerName(m), shown)
	case errors.Is(err, provider.ErrNoHostKeys):
		// the plan said that the provider reports none; one that reports
		// them as a rule did not this time
		if reportsHostKeys(m, prov) {
			fmt.Fprintf(a.stderr, "Warning: %s reported no host key for the rescue system of %s this time: the first one, %s, is believed, and pinned for this run.\n", providerName(m), m.Name, shown)
		}
	default:
		l.drop()
		return false, withExit(exitUnreachable, fmt.Errorf("the rescue system of %s shows the host key %s, and %s reported others (%s): nothing was sent to it. The key it shows is %s, MD5 %s. Either the server started from its disks again, or somebody on the way answers in its place: look at the server at its provider (its console) before you run this again", m.Name, shown, providerName(m), strings.Join(others, ", "), l.key.Type(), ssh.FingerprintLegacyMD5(l.key)))
	}
	a.pinLogin(info.Address, l)
	return true, nil
}

// pinRunning pins the host key of a UMP rescue system that ran before
// this run, as user with the keys that let ump in: an earlier run loaded
// it, so ump has no word to check it by, and the first host key is
// believed. One that is pinned already stays.
func (a *app) pinRunning(ctx context.Context, m provider.Machine, user, addr string, identities []string) error {
	if a.route(addr).knownHosts != "" {
		return nil
	}
	l, err := a.loginFirst(ctx, user, addr, identities, false, nil, 10*time.Second, inst.VersionCommand)
	if err != nil {
		return err
	}
	if version, _ := inst.ParseVersion(l.out); l.code != 0 || version == "" || l.key == nil {
		l.drop()
		return withExit(exitUnreachable, fmt.Errorf("the UMP rescue system on %s answered once, and then let UMP in no more; run this again", addr))
	}
	a.pinLogin(addr, l)
	fmt.Fprintf(a.stderr, "Warning: an earlier run loaded the UMP rescue system of %s, so there is no word to check it by: the first host key, %s, is believed, and pinned for this run.\n", m.Name, ssh.FingerprintSHA256(l.key))
	return nil
}

// waitForImage waits until the UMP rescue system answers at addr,
// returns its version and pins its host key for the run. The old system
// may keep answering for a moment, and the provider's rescue system
// accepts UMP's key too, so the wait is for the version file, not for
// the port. word is what the entry script was given (enterImage): the
// system that shows it is the one that was loaded. One that shows
// another is not, and the wait goes on; one that shows none (an entry
// script that passes none on) is believed, with a warning.
func (a *app) waitForImage(ctx context.Context, addr, keyPath, word string) (string, error) {
	limit := a.waitLimit(imageWaitTimeout)
	fmt.Fprintf(a.stderr, "Waiting for the UMP rescue system on %s (up to %s) ...", addr, fmtWait(limit))
	start := time.Now()
	deadline := start.Add(limit)
	tick := a.waitTicker(start)
	// refused is why a UMP rescue system that answered was not taken
	refused := ""
	for {
		l, err := a.loginFirst(ctx, "root", addr, []string{keyPath}, true, nil, 5*time.Second, inst.VersionCommand)
		if err != nil {
			fmt.Fprintln(a.stderr)
			return "", err
		}
		version, shown := inst.ParseVersion(l.out)
		switch {
		case l.code != 0 || strings.TrimSpace(l.out) == "":
			// not there yet
		case version == "":
			refused = fmt.Sprintf("the system on %s names no version of a UMP rescue system; its host key was not taken", addr)
		case shown != "" && shown != word:
			refused = fmt.Sprintf("the system on %s was not loaded by this run (it shows another word); its host key was not taken", addr)
		case l.key == nil:
			refused = fmt.Sprintf("ssh kept no host key of the system on %s (an ssh_config of yours that names known hosts in another way?), so it could not be pinned", addr)
		default:
			a.pinLogin(addr, l)
			fmt.Fprintf(a.stderr, " up after %s (ump-rescue %s).\n", time.Since(start).Round(time.Second), version)
			key := ssh.FingerprintSHA256(l.key)
			if shown == "" {
				fmt.Fprintf(a.stderr, "Warning: the UMP rescue system on %s shows no word it was loaded with; the entry script of the storage passes no word on, or another system answers in its place: the first host key, %s, is believed, and pinned for this run.\n", addr, key)
			} else {
				fmt.Fprintf(a.stderr, "Its host key %s is pinned for this run: it has the word it was loaded with.\n", key)
			}
			return version, nil
		}
		l.drop()
		if time.Now().After(deadline) {
			fmt.Fprintln(a.stderr)
			if refused != "" {
				return "", withExit(exitUnreachable, fmt.Errorf("the UMP rescue system that this run loaded did not answer within %s: %s", fmtWait(limit), refused))
			}
			return "", withExit(exitUnreachable, fmt.Errorf("the UMP rescue system on %s did not answer within %s; the machine may need a reset (ump server reboot ... --hard) and its console; a slow provider may need a longer wait (wait: 30m in config.yaml, or UMP_WAIT=30m)", addr, fmtWait(limit)))
		}
		if err := sleepCtx(ctx, waitPoll); err != nil {
			fmt.Fprintln(a.stderr)
			return "", err
		}
		tick()
	}
}
