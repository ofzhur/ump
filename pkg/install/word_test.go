// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// word is the word the machine's entry script was given in its nth run,
// the last for -1.
func (r *rig) word(n int) string {
	r.t.Helper()
	entries := r.m.Entries()
	if n < 0 {
		n += len(entries)
	}
	if n < 0 || n >= len(entries) {
		r.t.Fatalf("no entry script ran: %v", entries)
	}
	match := wordArg.FindStringSubmatch(unsudo(entries[n]))
	if match == nil {
		r.t.Fatalf("an entry script was given no word: %s", entries[n])
	}
	return match[1]
}

// warned says whether Progress has the warning of a believed host key.
func (r *rig) warned() bool {
	return strings.Contains(r.lines(), "wait-image: warning: ")
}

// TestImageProved: the first login to UMP's rescue system shows the word
// the entry script was given, over the connection whose host key was
// checked: its key is proved, and the checkpoint keeps the word's hash
// alone.
func TestImageProved(t *testing.T) {
	ctx := context.Background()
	for _, require := range []bool{false, true} {
		r := newRig(t, installtest.Options{})
		r.in.RequireProvedImage = require
		cp := r.to(StepWaitImage)
		if cp.ImageWord != iinst.WordHash(r.word(0)) || cp.HostKeys.ImageProved {
			t.Errorf("after the jump: %+v", cp)
		}
		// the hash is recorded before the script runs
		started := false
		for _, rec := range r.records {
			if rec.Step == StepLoadImage && rec.Started {
				started = true
				if rec.ImageWord != cp.ImageWord {
					t.Errorf("recorded before the script: %+v", rec)
				}
			}
		}
		if !started {
			t.Errorf("no record before the script")
		}
		if err := WaitImage(ctx, r.in, &cp); err != nil {
			t.Fatalf("%v\n%s", err, r.lines())
		}
		key := r.m.HostKey(installtest.SystemImage)
		if !cp.HostKeys.ImageProved || cp.HostKeys.Image != hostKeyLine(key) || cp.ImageVersion != "2026.12.01" || !r.last().HostKeys.ImageProved {
			t.Errorf("after the first login: %+v", cp)
		}
		if !strings.Contains(r.lines(), "its host key "+ssh.FingerprintSHA256(key)+" is pinned: it has the word it was loaded with.") || r.warned() {
			t.Errorf("progress:\n%s", r.lines())
		}
		if err := Run(ctx, r.in, &cp); err != nil || cp.Step != StepDone {
			t.Errorf("the rest: %v, %+v", err, cp)
		}
		r.check()
	}
}

// TestImageForeign: a UMP rescue system that shows another word is not
// the one this installation loaded: its key is not taken, whatever its
// version, and the wait goes on until the right one answers, or runs
// out.
func TestImageForeign(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{OtherWord: true})
	r.in.RescueVersion = "2026.12.01"
	// the other system also runs another version: no reason to give up
	r.m.Configure(func(o *installtest.Options) { o.ImageVersion = "2026.01.01" })
	cp := r.to(StepWaitImage)
	done := make(chan error, 1)
	asked := make(chan struct{})
	var once sync.Once
	var tries int
	r.m.Configure(func(o *installtest.Options) {
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line == iinst.VersionCommand {
				if tries++; tries == 3 {
					once.Do(func() { close(asked) })
				}
			}
			return 0, false
		}
	})
	go func() { done <- WaitImage(ctx, r.in, &cp) }()
	<-asked
	r.m.Configure(func(o *installtest.Options) { o.OtherWord, o.ImageVersion, o.Exec = false, "", nil })
	if err := <-done; err != nil || !cp.HostKeys.ImageProved || cp.Step != StepRunInstaller {
		t.Errorf("another word, then the right one: %v, %+v", err, cp)
	}
	r.check()

	// nothing else answers
	r = newRig(t, installtest.Options{OtherWord: true})
	r.in.Waits.Image = 300 * time.Millisecond
	cp = r.to(StepWaitImage)
	err := WaitImage(ctx, r.in, &cp)
	if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "the system on 203.0.113.10 was not loaded by this installation (it shows another word); its host key was not taken") {
		t.Errorf("another word alone: %v", err)
	}
	if cp.HostKeys.Image != "" || cp.HostKeys.ImageProved || cp.Step != StepWaitImage || len(r.m.Spec()) != 0 {
		t.Errorf("another word alone: %+v", cp)
	}
	r.check(err)
}

// TestImageSilent: a UMP rescue system that shows no word, as one that
// an entry script which passes none on loads, is believed with a
// warning, or refused with RequireProvedImage.
func TestImageSilent(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{NoWord: true})
	cp := r.to(StepWaitImage)
	if err := WaitImage(ctx, r.in, &cp); err != nil {
		t.Fatal(err)
	}
	if cp.HostKeys.ImageProved || cp.HostKeys.Image != hostKeyLine(r.m.HostKey(installtest.SystemImage)) {
		t.Errorf("no word: %+v", cp)
	}
	if !strings.Contains(r.lines(), "wait-image: warning: UMP's rescue system on 203.0.113.10 shows no word it was loaded with; the entry script of the storage passes no word on: the first host key is believed.") || strings.Contains(r.lines(), "it has the word") {
		t.Errorf("progress:\n%s", r.lines())
	}
	// a program that asks for a proof from here on: nothing is sent to a
	// system whose key was believed
	r.in.RequireProvedImage = true
	err := RunInstaller(ctx, r.in, &cp)
	if !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "start the installation over") || cp.Started || cp.Run != nil || len(r.m.Spec()) != 0 || r.count("install") != 0 {
		t.Errorf("a believed key at run-installer: %v, %+v", err, cp)
	}
	r.in.RequireProvedImage = false
	if err := Run(ctx, r.in, &cp); err != nil {
		t.Errorf("the rest: %v", err)
	}
	r.check(err)

	r = newRig(t, installtest.Options{NoWord: true})
	r.in.RequireProvedImage = true
	cp = r.to(StepWaitImage)
	err = WaitImage(ctx, r.in, &cp)
	if !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "the system on 203.0.113.10 shows no word it was loaded with (the entry script of the storage passes no word on)") || !strings.HasSuffix(err.Error(), "start the installation over") {
		t.Errorf("no word, a proof required: %v", err)
	}
	if cp.Step != StepWaitImage || cp.HostKeys.Image != "" || len(r.m.Spec()) != 0 || r.warned() {
		t.Errorf("no word, a proof required: %+v\n%s", cp, r.lines())
	}
	// the step may run again: the system that was loaded answers now
	r.m.Configure(func(o *installtest.Options) { o.NoWord = false })
	if err := Run(ctx, r.in, &cp); err != nil || !cp.HostKeys.ImageProved {
		t.Errorf("a word afterwards: %v, %+v", err, cp)
	}
	r.check(err)

	// the installer attached to the session is refused alike
	r = newRig(t, installtest.Options{NoWord: true, NoRunner: true})
	cp = r.to(StepRunInstaller)
	r.in.RequireProvedImage = true
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrNoHostKey) || cp.Started || len(r.m.Spec()) != 0 {
		t.Errorf("a believed key, attached: %v, %+v", err, cp)
	}
}

// TestImageHostKeyAfterwards: a key that was believed, and then a program
// that requires a proof and has a check of its own: the check is asked
// about the pinned key before anything is sent.
func TestImageHostKeyAfterwards(t *testing.T) {
	ctx := context.Background()
	unknown := errors.New("not a key I know")
	for _, noRunner := range []bool{false, true} {
		for _, accept := range []bool{false, true} {
			r := newRig(t, installtest.Options{NoWord: true, NoRunner: noRunner})
			cp := r.to(StepRunInstaller)
			if cp.HostKeys.ImageProved || !r.warned() {
				t.Fatalf("the key was not believed: %+v", cp)
			}
			asked := 0
			r.in.RequireProvedImage = true
			r.in.ImageHostKey = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
				asked++
				if hostname != "203.0.113.10:22" || remote == nil || hostKeyLine(key) != cp.HostKeys.Image {
					t.Errorf("asked about %s, %v, %s", hostname, remote, hostKeyLine(key))
				}
				if accept {
					return nil
				}
				return unknown
			}
			err := RunInstaller(ctx, r.in, &cp)
			if asked != 1 {
				t.Errorf("asked %d times", asked)
			}
			if accept {
				if err != nil || r.count("install") != 1 {
					t.Errorf("accepted: %v", err)
				}
				continue
			}
			if !errors.Is(err, ErrNoHostKey) || !errors.Is(err, unknown) || cp.Started || cp.Run != nil || len(r.m.Spec()) != 0 || r.count("install") != 0 {
				t.Errorf("refused: %v, %+v", err, cp)
			}
		}
	}
}

// TestRequireProvedFollows: a run of the installer that goes on is
// followed, also where a proof is required meanwhile: nothing is sent.
// One whose start never reached the server is not started.
func TestRequireProvedFollows(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{NoWord: true, RunTime: 600 * time.Millisecond})
	r.in.Waits.Installer = 50 * time.Millisecond
	cp := r.to(StepRunInstaller)
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrWaited) {
		t.Fatalf("the first call: %v", err)
	}
	r.in.RequireProvedImage, r.in.Waits.Installer = true, 0
	r.in.ImageHostKey = func(string, net.Addr, ssh.PublicKey) error { return errors.New("no key at all") }
	if err := RunInstaller(ctx, r.in, &cp); err != nil || r.count("install") != 1 {
		t.Errorf("following: %v", err)
	}
	r.check()

	r = newRig(t, installtest.Options{NoWord: true})
	cp = r.to(StepRunInstaller)
	cp.Started, cp.Run = true, &InstallerRun{ID: "never-started", Detached: true}
	r.in.RequireProvedImage = true
	if err := RunInstaller(ctx, r.in, &cp); !errors.Is(err, ErrNoHostKey) || len(r.m.Spec()) != 0 {
		t.Errorf("a start that never reached the server: %v", err)
	}
}

// TestImageHostKeyAndWord: ImageHostKey decides as before, and a word
// that is there is checked beside it.
func TestImageHostKeyAndWord(t *testing.T) {
	ctx := context.Background()
	refused := errors.New("not a key I know")
	for _, c := range []struct {
		name   string
		opts   installtest.Options
		accept bool
		want   string // of the error; empty: the key is taken
		proved bool
	}{
		{"the word", installtest.Options{}, true, "", true},
		{"no word", installtest.Options{NoWord: true}, true, "", false},
		{"another word", installtest.Options{OtherWord: true}, true, "it shows another word", false},
		{"the word, refused", installtest.Options{}, false, refused.Error(), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, c.opts)
			r.in.Waits.Image = 2 * time.Second
			if c.want != "" {
				r.in.Waits.Image = 200 * time.Millisecond
			}
			// the callback is a check: no proof is missing
			r.in.RequireProvedImage = true
			r.in.ImageHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) error {
				if c.accept && isKey(hostKeyLine(key), r.m.HostKeys(installtest.SystemImage)) {
					return nil
				}
				return refused
			}
			cp := r.to(StepWaitImage)
			err := WaitImage(ctx, r.in, &cp)
			if c.want != "" {
				if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), c.want) || cp.HostKeys.Image != "" {
					t.Errorf("%v, %+v", err, cp)
				}
				r.check(err)
				return
			}
			if err != nil || cp.HostKeys.ImageProved != c.proved || r.warned() {
				t.Fatalf("%v, %+v\n%s", err, cp.HostKeys, r.lines())
			}
			if err := Run(ctx, r.in, &cp); err != nil {
				t.Errorf("the rest: %v", err)
			}
			r.check()
		})
	}
}

// TestWordResumes: a program that dies between the jump and the first
// login resumes with the hash it recorded, and one that runs the script
// again passes a new word.
func TestWordResumes(t *testing.T) {
	ctx := context.Background()
	// the jump went out, and its record is the one before it
	r := newRig(t, installtest.Options{})
	r.in.RequireProvedImage = true
	cp := r.to(StepWaitImage)
	var before *Checkpoint
	for i, rec := range r.records {
		if rec.Step == StepLoadImage && rec.Started {
			before = &r.records[i]
		}
	}
	if before == nil {
		t.Fatal("no record before the jump")
	}
	resumed := *before
	if err := LoadImage(ctx, r.in, &resumed); err != nil || resumed.Step != StepWaitImage || resumed.ImageWord != cp.ImageWord || r.count("entry") != 1 {
		t.Fatalf("resumed after the jump: %v, %+v", err, resumed)
	}
	if err := Run(ctx, r.in, &resumed); err != nil || !resumed.HostKeys.ImageProved {
		t.Errorf("the rest: %v, %+v", err, resumed)
	}
	r.check()

	// the connection was lost before the jump: the script runs again
	r = newRig(t, installtest.Options{Entry: installtest.LoseConnection})
	r.in.RequireProvedImage = true
	cp = r.to(StepLoadImage)
	lost := LoadImage(ctx, r.in, &cp)
	if !errors.Is(lost, ErrConnectionLost) || cp.ImageWord != iinst.WordHash(r.word(0)) {
		t.Fatalf("a lost connection: %v, %+v", lost, cp)
	}
	r.m.Configure(func(o *installtest.Options) { o.Entry = installtest.Succeed })
	if err := Run(ctx, r.in, &cp); err != nil || !cp.HostKeys.ImageProved {
		t.Fatalf("the script run twice: %v, %+v\n%s", err, cp, r.lines())
	}
	if r.word(0) == r.word(1) || cp.ImageWord != iinst.WordHash(r.word(1)) {
		t.Errorf("the second run of the script has no word of its own")
	}
	r.check(lost)
}

// TestCheckpointBeforeTheWord: a checkpoint that an earlier version of
// the library recorded at wait-image has no word, and goes on as where
// the system shows none.
func TestCheckpointBeforeTheWord(t *testing.T) {
	ctx := context.Background()
	for _, require := range []bool{false, true} {
		r := newRig(t, installtest.Options{})
		r.in.RequireProvedImage = require
		cp := r.to(StepWaitImage)
		data, err := json.Marshal(cp)
		if err != nil {
			t.Fatal(err)
		}
		old := strings.Replace(string(data), `,"image_word":"`+cp.ImageWord+`"`, "", 1)
		if old == string(data) {
			t.Fatalf("the checkpoint: %s", data)
		}
		back, err := ParseCheckpoint([]byte(old))
		if err != nil {
			t.Fatal(err)
		}
		err = WaitImage(ctx, r.in, &back)
		if require {
			if !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "a version of this library that passed no word") || back.HostKeys.Image != "" {
				t.Errorf("a proof required: %v", err)
			}
			continue
		}
		if err != nil || back.HostKeys.Image == "" || back.HostKeys.ImageProved || !strings.Contains(r.lines(), "wait-image: warning: UMP's rescue system on 203.0.113.10 shows no word it was loaded with; the checkpoint is of a version of this library that passed no word to the entry script: the first host key is believed.") {
			t.Errorf("%v, %+v\n%s", err, back, r.lines())
		}
	}
	// what is kept as the hash is one
	for _, word := range []string{"0123456789abcdef0123456789abcdef", strings.Repeat("A", 64), strings.Repeat("0", 65)} {
		_, err := ParseCheckpoint([]byte(`{"format":1,"server":"a/1","step":"wait-image","image_word":"` + word + `"}`))
		if !errors.Is(err, ErrCheckpoint) || !strings.Contains(err.Error(), "image_word is no SHA-256") || strings.Contains(err.Error(), word) {
			t.Errorf("image_word %s: %v", word, err)
		}
	}
}

// TestWordIsHidden: an entry script that prints the kernel command line
// it was given, in parts and on both streams, shows the word in no
// Output, Progress or error: noSecrets looks for it.
func TestWordIsHidden(t *testing.T) {
	ctx := context.Background()
	s := newSetup(t)
	s.m.entry = "prints"
	cp := toStep(t, s, StepRunInstaller)
	if !cp.HostKeys.ImageProved {
		t.Errorf("the word was not checked: %+v", cp)
	}
	// twice on each stream; the streams' parts may come mixed
	out := s.output.String()
	if strings.Count(out, "ump.nonce=") != 4 || strings.Count(out, "…") != 4 {
		t.Errorf("output: %q", out)
	}
	if !strings.Contains(s.lines(), "load-image: ==> cmdline: ump.nonce=… panic=30") {
		t.Errorf("progress:\n%s", s.lines())
	}
	s.noSecrets()

	s = newSetup(t)
	s.m.entry = "prints-fail"
	cp = toStep(t, s, StepLoadImage)
	err := LoadImage(ctx, s.in, &cp)
	if !errors.Is(err, ErrFailed) || !strings.HasSuffix(err.Error(), "kexec_load failed: ump.nonce=…") {
		t.Errorf("a script that fails: %v", err)
	}
	s.noSecrets(err)
}

// impostor is somebody on the network path: an SSH server that lets
// everybody in and answers as UMP's rescue system does, with a host key
// of its own. It keeps everything that is sent to it.
type impostor struct {
	srv *fakeServer
	mu  sync.Mutex
	got []string
	// word it shows; empty: none
	word string
}

func newImpostor(t *testing.T, word string) *impostor {
	i := &impostor{word: word}
	key := newSigner(t)
	i.srv = newFakeServer(t, func() *ssh.ServerConfig {
		cfg := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
		cfg.AddHostKey(key)
		return cfg
	}, func(s *session) outcome {
		i.note(s.command)
		if s.command != iinst.VersionCommand {
			// whatever it is, it is taken
			data, _ := io.ReadAll(s.stdin)
			i.note(string(data))
			return outcome{}
		}
		fmt.Fprintln(s.stdout, "2026.12.01")
		if i.word != "" {
			fmt.Fprintln(s.stdout, "word "+i.word)
		}
		return outcome{}
	})
	return i
}

func (i *impostor) note(s string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.got = append(i.got, s)
}

// commands are what it was sent.
func (i *impostor) commands() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]string(nil), i.got...)
}

// between puts the impostor between the program and the machine: the
// dials go to it while on says so.
func (i *impostor) between(r *rig, on func() bool) {
	r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if on() {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", i.srv.addr())
		}
		return r.m.Dial(ctx, network, addr)
	}
}

// TestManInTheMiddle: somebody on the network path who answers at the
// server's address after the jump, as a UMP rescue system, gets the
// command that asks for the version and the word, and nothing else.
func TestManInTheMiddle(t *testing.T) {
	ctx := context.Background()
	only := func(i *impostor) {
		t.Helper()
		got := i.commands()
		if len(got) == 0 {
			t.Errorf("nobody asked the impostor")
		}
		for _, c := range got {
			if c != iinst.VersionCommand {
				t.Errorf("sent to the impostor: %q", c)
			}
		}
	}

	// it cannot know the word, and shows none: refused at once where a
	// proof is required, and the installation goes on once it is gone
	r := newRig(t, installtest.Options{})
	r.in.RequireProvedImage = true
	cp := r.to(StepWaitImage)
	i := newImpostor(t, "")
	there := true
	i.between(r, func() bool { return there })
	err := Run(ctx, r.in, &cp)
	if !errors.Is(err, ErrNoHostKey) || cp.Step != StepWaitImage || cp.HostKeys.Image != "" {
		t.Errorf("an impostor without a word: %v, %+v", err, cp)
	}
	only(i)
	there = false
	if err := Run(ctx, r.in, &cp); err != nil || !cp.HostKeys.ImageProved || cp.HostKeys.Image != hostKeyLine(r.m.HostKey(installtest.SystemImage)) {
		t.Errorf("once it is gone: %v, %+v", err, cp)
	}
	only(i)
	r.check(err)

	// it makes a word up: it is waited past, with and without
	// RequireProvedImage
	for _, require := range []bool{false, true} {
		r := newRig(t, installtest.Options{})
		r.in.RequireProvedImage = require
		cp := r.to(StepWaitImage)
		i := newImpostor(t, iinst.NewWord())
		i.between(r, func() bool { return len(i.commands()) < 3 })
		if err := Run(ctx, r.in, &cp); err != nil || !cp.HostKeys.ImageProved || cp.HostKeys.Image != hostKeyLine(r.m.HostKey(installtest.SystemImage)) {
			t.Errorf("an impostor with another word: %v, %+v\n%s", err, cp, r.lines())
		}
		only(i)
		r.check()
	}

	// it comes back once the key is pinned: the installer's step sends it
	// nothing
	r = newRig(t, installtest.Options{})
	cp = r.to(StepRunInstaller)
	i = newImpostor(t, "")
	i.between(r, func() bool { return true })
	if err := RunInstaller(ctx, r.in, &cp); err == nil || !errors.Is(err, errOtherHostKey) || len(i.commands()) != 0 {
		t.Errorf("an impostor at run-installer: %v, %q", err, i.commands())
	}
}
