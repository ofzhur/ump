// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// rig is a server that installtest plays, with its provider, an entry
// into its provider's rescue system and an installation of it: waits for a
// system to come up that no machine runs out of, the others short, and the
// progress, the output and the records kept.
type rig struct {
	t        *testing.T
	m        *installtest.Machine
	p        *installtest.Provider
	key      ssh.Signer
	e        *RescueEntry
	in       *Installation
	mu       sync.Mutex
	progress []string
	records  []Checkpoint
	output   bytes.Buffer
}

func newRig(t *testing.T, opts installtest.Options) *rig {
	t.Helper()
	m, err := installtest.Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	key := newSigner(t)
	r := &rig{t: t, m: m, p: installtest.NewProvider(m), key: key}
	// a key of the operators' the account does not have yet
	ops := newSigner(t)
	keys := []provider.PublicKey{{Name: "ops", Data: hostKeyLine(ops.PublicKey()) + " ops@example", Fingerprint: ssh.FingerprintLegacyMD5(ops.PublicKey())}}
	waits := Waits{Rescue: time.Minute, Down: 300 * time.Millisecond, Image: time.Minute, System: time.Minute, Poll: 5 * time.Millisecond}
	progress := func(step Step, line string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.progress = append(r.progress, string(step)+": "+line)
	}
	record := func(ctx context.Context, cp Checkpoint) error {
		// what is recorded is read back as a program would
		data, err := json.Marshal(cp)
		if err != nil {
			return err
		}
		if len(data) > MaxCheckpointSize {
			t.Errorf("a checkpoint of %d bytes", len(data))
		}
		back, err := ParseCheckpoint(data)
		if err != nil {
			t.Errorf("a recorded checkpoint does not read back: %v\n%s", err, data)
			return err
		}
		r.mu.Lock()
		r.records = append(r.records, back)
		r.mu.Unlock()
		m.Record(back)
		return nil
	}
	r.e = &RescueEntry{
		Provider: r.p, Machine: m.Listed(), Signers: []ssh.Signer{key}, Keys: keys,
		Dial: m.Dial, Waits: waits, Record: record, Progress: progress,
	}
	r.in = &Installation{
		Provider: r.p,
		Machine:  m.Listed(),
		Spec: &profile.Spec{
			OS: "ubuntu-26.04", Hostname: "web-01", Timezone: "UTC",
			Users: []profile.User{{Name: "ump", Sudo: true, Keys: []string{hostKeyLine(key.PublicKey()) + " ump"}}},
		},
		Storage: "https://ump.example.net/dl",
		Signers: []ssh.Signer{key},
		Keys:    keys,
		Dial:    m.Dial,
		Waits:   waits,
		Output:  &r.output,
		Record:  record, Progress: progress,
	}
	return r
}

// lines is the progress, one line each.
func (r *rig) lines() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.progress, "\n")
}

// last is the last recorded checkpoint.
func (r *rig) last() Checkpoint {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.records) == 0 {
		r.t.Fatal("nothing recorded")
	}
	return r.records[len(r.records)-1]
}

// count is how often the machine had the side effect.
func (r *rig) count(name string) int { return r.m.Count(name) }

// effects are the machine's side effects, joined.
func (r *rig) effects() string { return strings.Join(r.m.Effects(), ",") }

// check checks that no side effect came without its record ahead of it,
// and that the provider's password and the words of the entry scripts
// appear nowhere the program wrote.
func (r *rig) check(errs ...error) {
	r.t.Helper()
	if p := r.m.Problems(); len(p) > 0 {
		r.t.Errorf("side effects without a record ahead of them: %q", p)
	}
	r.mu.Lock()
	var all strings.Builder
	all.WriteString(strings.Join(r.progress, "\n"))
	all.WriteString(r.output.String())
	for _, cp := range r.records {
		data, _ := json.Marshal(cp)
		all.Write(data)
	}
	r.mu.Unlock()
	for _, err := range errs {
		if err != nil {
			all.WriteString(err.Error())
		}
	}
	if strings.Contains(all.String(), installtest.PlantedPassword) {
		r.t.Errorf("the provider's password appears in what the program wrote")
	}
	noWords(r.t, r.m.Entries(), all.String())
}

// enter enters the provider's rescue system.
func (r *rig) enter() Checkpoint {
	r.t.Helper()
	cp, err := StartRescue(r.e)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := EnterRescue(context.Background(), r.e, &cp); err != nil {
		r.t.Fatalf("%v\n%s", err, r.lines())
	}
	return cp
}

// isKey says whether line is one of keys.
func isKey(line string, keys []ssh.PublicKey) bool {
	for _, k := range keys {
		if line == hostKeyLine(k) {
			return true
		}
	}
	return false
}

func TestEnterRescue(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		report  installtest.Report
		hostKey bool
	}{
		{"robot", installtest.ReportMD5, false},
		{"sha256", installtest.ReportSHA256, false},
		{"cloud", installtest.ReportNothing, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, installtest.Options{})
			r.p.Report = c.report
			if c.hostKey {
				r.e.RescueHostKey = func(_ string, _ net.Addr, key ssh.PublicKey) error {
					if isKey(hostKeyLine(key), r.m.HostKeys(installtest.SystemRescue)) {
						return nil
					}
					return errors.New("not the rescue system's key")
				}
			}
			cp, err := StartRescue(r.e)
			if err != nil {
				t.Fatal(err)
			}
			if cp.Step != StepEnterProviderRescue || cp.Way != WayProvider || cp.Address != "203.0.113.10" || cp.User != "root" || len(r.p.Calls()) != 0 {
				t.Fatalf("StartRescue: %+v, %v", cp, r.p.Calls())
			}
			if err := EnterRescue(ctx, r.e, &cp); err != nil {
				t.Fatalf("%v\n%s", err, r.lines())
			}
			if cp.Step != StepInRescue || cp.Started || cp.Phase != "" || !isKey(cp.HostKeys.Rescue, r.m.HostKeys(installtest.SystemRescue)) || !isKey(cp.HostKeys.Running, r.m.HostKeys(installtest.SystemRunning)) {
				t.Errorf("checkpoint: %+v", cp)
			}
			if cp.Rescue == nil || !cp.Rescue.Armed || !cp.Rescue.WasUp || len(cp.Rescue.RegisteredKeys) != 2 {
				t.Errorf("rescue: %+v", cp.Rescue)
			}
			if got := r.effects(); got != "arm,reset" {
				t.Errorf("effects: %s", got)
			}
			if last := r.last(); last.Step != StepInRescue || last.HostKeys.Rescue != cp.HostKeys.Rescue {
				t.Errorf("the last record: %+v", last)
			}
			// at in-rescue it returns at once
			records := len(r.records)
			if err := EnterRescue(ctx, r.e, &cp); err != nil || len(r.records) != records || r.effects() != "arm,reset" {
				t.Errorf("again: %v", err)
			}
			r.check()
		})
	}

	// no way to check the host key: refused before the arm
	r := newRig(t, installtest.Options{})
	r.p.Report = installtest.ReportNothing
	if _, err := StartRescue(r.e); !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "the entry has no RescueHostKey") {
		t.Errorf("without RescueHostKey: %v", err)
	}
	cp := Checkpoint{Format: CheckpointFormat, Server: r.e.Machine.Ref(), Step: StepEnterProviderRescue, Way: WayProvider, Address: "203.0.113.10", User: "root"}
	if err := EnterRescue(ctx, r.e, &cp); !errors.Is(err, ErrNoHostKey) || len(r.p.Calls()) != 0 || len(r.m.Effects()) != 0 {
		t.Errorf("EnterRescue without RescueHostKey: %v, %v", err, r.p.Calls())
	}

	// the provider reports keys the rescue system does not show: refused
	r = newRig(t, installtest.Options{})
	r.p.Report = installtest.ReportWrongKeys
	r.e.Waits.Rescue = 300 * time.Millisecond
	cp, err := StartRescue(r.e)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnterRescue(ctx, r.e, &cp); !errors.Is(err, ErrWaited) || cp.HostKeys.Rescue != "" || cp.Step != StepEnterProviderRescue {
		t.Errorf("wrong keys: %v, %+v", err, cp)
	}

	// Check
	for name, e := range map[string]RescueEntry{
		"no provider": {Machine: r.e.Machine, Signers: r.e.Signers},
		"no signer":   {Provider: r.p, Machine: r.e.Machine},
		"a bad key":   {Provider: r.p, Machine: r.e.Machine, Signers: r.e.Signers, Keys: []provider.PublicKey{{Name: "bad", Data: "ssh-ed25519 nope"}}},
		"no address":  {Provider: r.p, Machine: provider.Machine{Provider: "installtest", ID: "1"}, Signers: r.e.Signers},
	} {
		if err := e.Check(); err == nil {
			t.Errorf("Check, %s: no error", name)
		}
	}
	// a checkpoint of another server, or of the direct way
	other := cp
	other.Server = "installtest/one/other"
	if err := EnterRescue(ctx, r.e, &other); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("another server: %v", err)
	}
	other = cp
	other.Way = WayDirect
	if err := LeaveRescue(ctx, r.e, &other); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("the direct way: %v", err)
	}
}

func TestArmedBefore(t *testing.T) {
	ctx := context.Background()
	// refused: nothing changes, and LeaveRescue leaves the arm
	r := newRig(t, installtest.Options{})
	if _, err := r.m.Arm(nil); err != nil {
		t.Fatal(err)
	}
	cp, err := StartRescue(r.e)
	if err != nil {
		t.Fatal(err)
	}
	err = EnterRescue(ctx, r.e, &cp)
	if !errors.Is(err, ErrArmedBefore) || !strings.Contains(err.Error(), "it stays armed and nothing was changed") || !r.m.Armed() || r.effects() != "arm" || len(r.records) != 0 {
		t.Fatalf("armed before: %v, %s, %d records", err, r.effects(), len(r.records))
	}
	if !slices.Equal(r.p.Calls(), []string{"RescueEnabled"}) {
		t.Errorf("calls: %v", r.p.Calls())
	}
	if err := LeaveRescue(ctx, r.e, &cp); err != nil || cp.Step != StepDone || !r.m.Armed() || r.effects() != "arm" {
		t.Errorf("LeaveRescue after ErrArmedBefore: %v, %+v, %s", err, cp, r.effects())
	}
	if err := LeaveRescue(ctx, r.e, &cp); err != nil || !r.m.Armed() || slices.Contains(r.p.Calls(), "DisableRescue") {
		t.Errorf("LeaveRescue again: %v, %v", err, r.p.Calls())
	}
	r.check(err)

	// replaced: disarmed and armed with the entry's keys
	r = newRig(t, installtest.Options{})
	r.e.ArmedBefore = ReplaceArmed
	if _, err := r.m.Arm(nil); err != nil {
		t.Fatal(err)
	}
	cp = r.enter()
	if got := r.effects(); got != "arm,disarm,arm,reset" || cp.Step != StepInRescue {
		t.Errorf("replaced: %s, %+v", got, cp)
	}
	if !strings.Contains(r.lines(), "The rescue system of web-01 was armed before; it is disarmed, to arm it with the entry's keys.") {
		t.Errorf("progress:\n%s", r.lines())
	}
	r.check()
}

func TestEntryRefusals(t *testing.T) {
	ctx := context.Background()
	for _, status := range []int{429, 403, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			refusal := &provider.APIError{Provider: "installtest", Status: status, Message: "refused"}
			if status == 500 {
				// the provider's own failure, as Robot answers a reset that
				// failed at Hetzner
				refusal.Code, refusal.Message = "RESET_FAILED", "the reset failed; try again"
			}
			// at the arm: nothing armed, and calling again is safe
			r := newRig(t, installtest.Options{})
			r.p.Fail("EnableRescue", refusal)
			cp, err := StartRescue(r.e)
			if err != nil {
				t.Fatal(err)
			}
			first := EnterRescue(ctx, r.e, &cp)
			var apiErr *provider.APIError
			if !errors.As(first, &apiErr) || apiErr.Status != status || cp.Started || cp.Rescue.Armed || r.m.Armed() || len(r.m.Effects()) != 0 {
				t.Fatalf("a refused arm: %v, %+v, %s", first, cp, r.effects())
			}
			if last := r.last(); last.Started || last.Rescue.Armed || len(last.Rescue.RegisteredKeys) != 2 {
				t.Errorf("the record after a refused arm: %+v", last.Rescue)
			}
			if err := EnterRescue(ctx, r.e, &cp); err != nil || r.effects() != "arm,reset" || len(cp.Rescue.RegisteredKeys) != 2 {
				t.Errorf("again: %v, %s, %+v", err, r.effects(), cp.Rescue)
			}
			r.check(first)

			// at the reset: nothing reset, and calling again resets once
			r = newRig(t, installtest.Options{})
			r.p.Fail("Reboot", refusal)
			cp, err = StartRescue(r.e)
			if err != nil {
				t.Fatal(err)
			}
			first = EnterRescue(ctx, r.e, &cp)
			if !errors.As(first, &apiErr) || cp.Phase != PhaseReset || cp.Started || !cp.Rescue.Armed || r.effects() != "arm" {
				t.Fatalf("a refused reset: %v, %+v, %s", first, cp, r.effects())
			}
			if err := EnterRescue(ctx, r.e, &cp); err != nil || r.effects() != "arm,reset" {
				t.Errorf("again: %v, %s", err, r.effects())
			}
			r.check(first)
		})
	}
	// a switched-off server whose reset failed at the provider (500):
	// nothing was reset, and calling again resets it once
	t.Run("500 off", func(t *testing.T) {
		r := newRig(t, installtest.Options{Off: true})
		r.p.Fail("Reboot", &provider.APIError{Provider: "installtest", Status: 500, Code: "RESET_FAILED", Message: "the reset failed; try again"})
		cp, err := StartRescue(r.e)
		if err != nil {
			t.Fatal(err)
		}
		first := EnterRescue(ctx, r.e, &cp)
		if first == nil || cp.Phase != PhaseReset || cp.Started || r.effects() != "arm" || r.m.System() != installtest.SystemOff {
			t.Fatalf("a failed reset: %v, %+v, %s", first, cp, r.effects())
		}
		if err := EnterRescue(ctx, r.e, &cp); err != nil || cp.Step != StepInRescue || r.effects() != "arm,reset" {
			t.Errorf("again: %v, %s", err, r.effects())
		}
		if strings.Contains(r.lines(), "the reset is not sent again") {
			t.Errorf("progress:\n%s", r.lines())
		}
		r.check(first)

		// an installation the same
		r = newRig(t, installtest.Options{Off: true})
		r.p.Fail("Reboot", &provider.APIError{Provider: "installtest", Status: 500, Code: "RESET_FAILED", Message: "the reset failed; try again"})
		cp, err = Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		first = EnterProviderRescue(ctx, r.in, &cp)
		if first == nil || cp.Phase != PhaseReset || cp.Started || r.effects() != "arm" {
			t.Fatalf("an installation's failed reset: %v, %+v, %s", first, cp, r.effects())
		}
		if err := EnterProviderRescue(ctx, r.in, &cp); err != nil || cp.Step != StepLoadImage || r.effects() != "arm,reset" {
			t.Errorf("an installation again: %v, %s", err, r.effects())
		}
		r.check(first)
	})
	// an installation keeps its record of a refused arm: it looks before
	// it arms again
	r := newRig(t, installtest.Options{})
	r.p.Fail("EnableRescue", &provider.APIError{Provider: "installtest", Status: 429, Message: "rate limit"})
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	first := EnterProviderRescue(ctx, r.in, &cp)
	if first == nil || cp.Rescue.Armed || !cp.Started {
		t.Errorf("an installation's refused arm: %v, %+v", first, cp)
	}
	if err := EnterProviderRescue(ctx, r.in, &cp); err != nil || r.effects() != "arm,reset" || cp.Step != StepLoadImage {
		t.Errorf("an installation again: %v, %s", err, r.effects())
	}
	r.check(first)
}

// tookThenFailed is a provider whose next arm or reset takes effect and
// then fails with an error: an answer of success whose body broke off,
// or a gateway's error after the provider did it.
type tookThenFailed struct {
	*installtest.Provider
	enable, reboot error
}

func (p *tookThenFailed) EnableRescue(ctx context.Context, m provider.Machine, opts provider.RescueOptions) (*provider.RescueInfo, error) {
	info, err := p.Provider.EnableRescue(ctx, m, opts)
	if err == nil && p.enable != nil {
		err, p.enable = p.enable, nil
	}
	return info, err
}

func (p *tookThenFailed) Reboot(ctx context.Context, m provider.Machine, mode provider.RebootMode) error {
	err := p.Provider.Reboot(ctx, m, mode)
	if err == nil && p.reboot != nil {
		err, p.reboot = p.reboot, nil
	}
	return err
}

// TestEntryAnswerLost: an arm or a reset that took, whose answer was a
// success that did not read (200) or a gateway's error (502), is no
// refusal: the arm stays the checkpoint's own, and the reset is not sent
// again.
func TestEntryAnswerLost(t *testing.T) {
	ctx := context.Background()
	for _, status := range []int{200, 502} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			lost := &provider.APIError{Provider: "installtest", Status: status, Message: "unexpected response: unexpected EOF"}
			// at the arm
			r := newRig(t, installtest.Options{})
			r.e.Provider = &tookThenFailed{Provider: r.p, enable: lost}
			cp, err := StartRescue(r.e)
			if err != nil {
				t.Fatal(err)
			}
			first := EnterRescue(ctx, r.e, &cp)
			if first == nil || !r.m.Armed() || !cp.Started || !cp.Rescue.Armed {
				t.Fatalf("an arm whose answer was lost: %v, %+v", first, cp)
			}
			if last := r.last(); !last.Started || !last.Rescue.Armed {
				t.Errorf("the record after the arm: %+v, %+v", last, last.Rescue)
			}
			// calling again: this checkpoint's arm may have gone out, which is
			// no one else's
			again := EnterRescue(ctx, r.e, &cp)
			if !errors.Is(again, ErrLookAtServer) || errors.Is(again, ErrArmedBefore) || r.effects() != "arm" {
				t.Errorf("again: %v, %s", again, r.effects())
			}
			// LeaveRescue disarms it
			if err := LeaveRescue(ctx, r.e, &cp); err != nil || r.m.Armed() || r.effects() != "arm,disarm" || cp.Rescue.Armed {
				t.Errorf("LeaveRescue: %v, %s, %+v", err, r.effects(), cp.Rescue)
			}
			r.check(first, again)

			// at the reset: not sent again
			r = newRig(t, installtest.Options{})
			r.e.Provider = &tookThenFailed{Provider: r.p, reboot: lost}
			cp, err = StartRescue(r.e)
			if err != nil {
				t.Fatal(err)
			}
			first = EnterRescue(ctx, r.e, &cp)
			if first == nil || cp.Phase != PhaseReset || !cp.Started || r.effects() != "arm,reset" {
				t.Fatalf("a reset whose answer was lost: %v, %+v, %s", first, cp, r.effects())
			}
			if err := EnterRescue(ctx, r.e, &cp); err != nil || cp.Step != StepInRescue || r.count("reset") != 1 {
				t.Errorf("again: %v, %s", err, r.effects())
			}
			if !strings.Contains(r.lines(), "An earlier run may have reset web-01 already; the reset is not sent again.") {
				t.Errorf("progress:\n%s", r.lines())
			}
			r.check(first)
		})
	}
	// what counts as a refusal
	for status, want := range map[int]bool{0: false, 200: false, 201: false, 403: true, 409: true, 422: true, 429: true, 500: true, 502: false, 503: true, 504: false} {
		if got := refused(fmt.Errorf("account one: %w", &provider.APIError{Status: status})); got != want {
			t.Errorf("status %d: refused %v", status, got)
		}
	}
	if refused(&provider.AcceptedError{Provider: "installtest", Action: "reboot", Err: &provider.APIError{Status: 429}}) {
		t.Errorf("an accepted action: refused")
	}
}

func TestRescueTarget(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		if c.System == installtest.SystemRescue && c.Line == "hostname" {
			fmt.Fprintln(c.Stdout, "rescue")
			return 0, true
		}
		return 0, false
	}})
	cp := r.enter()
	target, err := cp.RescueTarget(r.key)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := parseHostKey(cp.HostKeys.Rescue)
	if target.Address != "203.0.113.10:22" || target.User != "root" || !slices.Equal(target.HostKeyAlgorithms, []string{key.Type()}) {
		t.Errorf("target: %+v", target)
	}
	target.Dial = r.m.Dial
	c, err := Dial(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	out, status, err := c.Output(ctx, "hostname")
	c.Close()
	if err != nil || status != 0 || out != "rescue\n" {
		t.Errorf("a command in the rescue system: %q %d %v", out, status, err)
	}
	// another key pinned: refused
	other := cp
	other.HostKeys.Rescue = hostKeyLine(newSigner(t).PublicKey())
	target, err = other.RescueTarget(r.key)
	if err != nil {
		t.Fatal(err)
	}
	target.Dial = r.m.Dial
	if c, err := Dial(ctx, target); err == nil {
		c.Close()
		t.Errorf("a login with another key pinned")
	}
	// an RSA key: its SHA-2 signatures only
	n, _ := new(big.Int).SetString("c"+strings.Repeat("3", 511), 16)
	rsaKey, err := ssh.NewPublicKey(&rsa.PublicKey{N: n, E: 65537})
	if err != nil {
		t.Fatal(err)
	}
	other = cp
	other.HostKeys.Rescue = hostKeyLine(rsaKey)
	target, err = other.RescueTarget(r.key)
	if err != nil || !slices.Equal(target.HostKeyAlgorithms, []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}) {
		t.Errorf("RSA: %+v, %v", target, err)
	}
	if target.HostKeyCallback("x", nil, rsaKey) != nil || target.HostKeyCallback("x", nil, key) == nil {
		t.Errorf("the RSA key's callback")
	}
	// at another step
	other = cp
	other.Step = StepDone
	if _, err := other.RescueTarget(r.key); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("at done: %v", err)
	}
}

func TestLeaveRescue(t *testing.T) {
	ctx := context.Background()
	// the arm went out, the reset not: disarmed
	r := newRig(t, installtest.Options{})
	r.p.Fail("Reboot", &provider.APIError{Provider: "installtest", Status: 403, Message: "read only"})
	cp, err := StartRescue(r.e)
	if err != nil {
		t.Fatal(err)
	}
	if err := EnterRescue(ctx, r.e, &cp); err == nil || !r.m.Armed() {
		t.Fatalf("the reset was not refused: %v", err)
	}
	if err := LeaveRescue(ctx, r.e, &cp); err != nil || r.m.Armed() || r.effects() != "arm,disarm" || cp.Step != StepDone || cp.Rescue.Armed {
		t.Errorf("LeaveRescue: %v, %s, %+v", err, r.effects(), cp)
	}
	if last := r.last(); last.Step != StepDone || last.Rescue.Armed {
		t.Errorf("the last record: %+v", last)
	}
	// again: nothing more
	calls := len(r.p.Calls())
	if err := LeaveRescue(ctx, r.e, &cp); err != nil || len(r.p.Calls()) != calls || r.effects() != "arm,disarm" {
		t.Errorf("LeaveRescue again: %v, %v", err, r.p.Calls())
	}

	// in the rescue system, its arm used up by the boot: nothing to disarm,
	// and nothing reset or powered
	r = newRig(t, installtest.Options{})
	cp = r.enter()
	if err := LeaveRescue(ctx, r.e, &cp); err != nil || r.effects() != "arm,reset" || slices.Contains(r.p.Calls(), "DisableRescue") || r.m.System() != installtest.SystemRescue {
		t.Errorf("LeaveRescue in the rescue system: %v, %s, %v", err, r.effects(), r.p.Calls())
	}
	r.check()
	// someone arms it meanwhile: not disarmed
	if _, err := r.m.Arm(nil); err != nil {
		t.Fatal(err)
	}
	if err := LeaveRescue(ctx, r.e, &cp); err != nil || !r.m.Armed() {
		t.Errorf("LeaveRescue with someone else's arm: %v", err)
	}
}

// TestEntryResume kills the program at every record and every side
// effect of EnterRescue and LeaveRescue, and resumes from its last
// record: the arm and the reset go out once, and after a restart the
// entry replaces its own arm.
func TestEntryResume(t *testing.T) {
	full := func(ctx context.Context, e *RescueEntry, cp *Checkpoint) error {
		if err := EnterRescue(ctx, e, cp); err != nil {
			return err
		}
		return LeaveRescue(ctx, e, cp)
	}
	r := newRig(t, installtest.Options{})
	var fired atomic.Int32
	r.m.Configure(func(o *installtest.Options) { o.Effect = func(string) { fired.Add(1) } })
	cp, err := StartRescue(r.e)
	if err != nil {
		t.Fatal(err)
	}
	if err := full(context.Background(), r.e, &cp); err != nil {
		t.Fatal(err)
	}
	ticks := int(fired.Load()) + len(r.records)
	for kill := 1; kill <= ticks; kill++ {
		t.Run(fmt.Sprint(kill), func(t *testing.T) {
			r := newRig(t, installtest.Options{})
			// a reset recorded and never sent is waited for this long
			r.e.Waits.Rescue = time.Second
			ctx, die := context.WithCancel(context.Background())
			defer die()
			saved, first := killAt(t, r, kill, die, func(record func(context.Context, Checkpoint) error) {
				r.e.Record = record
			}, func() error {
				cp, err := StartRescue(r.e)
				if err != nil {
					return err
				}
				return full(ctx, r.e, &cp)
			})
			if first == nil {
				if kill != ticks {
					t.Fatalf("the run did not die at %d", kill)
				}
				return
			}
			resumed, err := ParseCheckpoint(saved)
			if err != nil {
				t.Fatal(err)
			}
			at := fmt.Sprintf("%s/%s/%v", resumed.Step, resumed.Phase, resumed.Started)
			err = full(context.Background(), r.e, &resumed)
			restarted := false
			if errors.Is(err, ErrLookAtServer) {
				t.Logf("resumed at %s: %v; started over", at, err)
				restarted = true
				resumed.Restart()
				err = full(context.Background(), r.e, &resumed)
			}
			if err != nil {
				t.Fatalf("resumed at %s: %v\n%s", at, err, r.lines())
			}
			arms := 1
			if restarted {
				arms = 2
			}
			if resumed.Step != StepDone || r.count("arm") != arms || r.count("reset") != 1 || r.count("disarm") != arms-1 || r.m.Armed() {
				t.Errorf("resumed at %s: %+v, effects %s", at, resumed, r.effects())
			}
			r.check(first)
		})
	}
}

// killAt runs run with the rig's records and side effects counted, and
// kills it (die, and every record after fails) at the kill-th; set puts
// the record function in place. It returns the last record that went
// through, and run's error. The rig's hooks are back as they were
// afterwards.
func killAt(t *testing.T, r *rig, kill int, die func(), set func(func(context.Context, Checkpoint) error), run func() error) ([]byte, error) {
	t.Helper()
	var mu sync.Mutex
	n, dead := 0, false
	var saved []byte
	tick := func() {
		mu.Lock()
		defer mu.Unlock()
		n++
		if n == kill {
			dead = true
			die()
		}
	}
	record := r.in.Record
	set(func(ctx context.Context, cp Checkpoint) error {
		mu.Lock()
		if dead {
			mu.Unlock()
			return errors.New("dead")
		}
		mu.Unlock()
		if err := record(ctx, cp); err != nil {
			return err
		}
		data, _ := json.Marshal(cp)
		mu.Lock()
		saved = data
		mu.Unlock()
		tick()
		return nil
	})
	r.m.Configure(func(o *installtest.Options) { o.Effect = func(string) { tick() } })
	err := run()
	r.m.Configure(func(o *installtest.Options) { o.Effect = nil })
	set(record)
	mu.Lock()
	defer mu.Unlock()
	return saved, err
}

// rsaHostKey is an RSA public key of bits, made without generating
// primes: a host key as a checkpoint keeps it.
func rsaHostKey(t *testing.T, bits int) ssh.PublicKey {
	t.Helper()
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), uint(bits)))
	if err != nil {
		t.Fatal(err)
	}
	n.SetBit(n, bits-1, 1)
	n.SetBit(n, 0, 1)
	key, err := ssh.NewPublicKey(&rsa.PublicKey{N: n, E: 65537})
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// sanity: the probes installtest answers are the library's.
func TestProbesShared(t *testing.T) {
	if rescueProbe != iinst.RescueProbe || directProbe != iinst.DirectProbe || installerRunning != iinst.InstallerRunning {
		t.Errorf("the probes differ from internal/install's")
	}
}
