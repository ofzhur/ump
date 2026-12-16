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
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/provider"
)

// wiped are the disks as a checkpoint keeps them.
func wiped(disks []installtest.WipedDisk) []WipedDisk {
	out := make([]WipedDisk, len(disks))
	for i, d := range disks {
		out[i] = WipedDisk(d)
	}
	return out
}

// wipeRecords are the records of the rig made from index from on, with
// their wipe part.
func (r *rig) wipeRecords(from int) []*DiskWipe {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*DiskWipe
	for _, cp := range r.records[from:] {
		out = append(out, cp.Wipe)
	}
	return out
}

func TestWipe(t *testing.T) {
	ctx := context.Background()
	var script, user string
	r := newRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		if c.Line == iinst.WipeCommand && c.System == installtest.SystemRescue {
			data, _ := io.ReadAll(c.Stdin)
			script, user = string(data), c.User
		}
		return 0, false
	}})
	cp := r.enter()
	before := len(r.records)
	if err := Wipe(ctx, r.e, &cp); err != nil {
		t.Fatalf("%v\n%s", err, r.lines())
	}
	disks := wiped(installtest.DefaultDisks())
	if cp.Step != StepInRescue || cp.Wipe == nil || !cp.Wipe.Started || !cp.Wipe.Done || !reflect.DeepEqual(cp.Wipe.Disks, disks) {
		t.Errorf("checkpoint: %+v %+v", cp, cp.Wipe)
	}
	// recorded before the script ran, and with its result after
	if recs := r.wipeRecords(before); len(recs) != 2 || !reflect.DeepEqual(recs[0], &DiskWipe{Started: true}) || !reflect.DeepEqual(recs[1], cp.Wipe) {
		t.Errorf("records: %+v", recs)
	}
	if script != iinst.WipeScript(iinst.SysRoot) || user != "root" {
		t.Errorf("the script run as %s:\n%s", user, script)
	}
	if r.count("wipe") != 1 || r.m.System() != installtest.SystemRescue {
		t.Errorf("effects: %s", r.effects())
	}
	lines := r.lines()
	for _, want := range []string{
		"wipe: Wiping every disk of web-01 in the provider's rescue system on 203.0.113.10.",
		"wipe: ==> wiped /dev/nvme0n1 476.9G SAMSUNG MZVL2512HCJQ-00B00: signatures removed; discarded",
		"wipe: ==> wiped /dev/sda 3.6T ST4000NM0035-1V4107: signatures removed; not discarded (the disk does not support it)",
	} {
		if !strings.Contains(lines, want+"\n") && !strings.HasSuffix(lines, want) {
			t.Errorf("progress lacks %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "ump-wipe-disk") {
		t.Errorf("the lines for the library in the progress:\n%s", lines)
	}
	r.check()

	// called again: it runs again
	if err := Wipe(ctx, r.e, &cp); err != nil || r.count("wipe") != 2 || !cp.Wipe.Done || !strings.Contains(r.lines(), "wipe: The disks of web-01 were wiped before; the wipe runs again.") {
		t.Errorf("again: %v, %s", err, r.effects())
	}
	// then the entry leaves the rescue system as it does after its own
	// commands
	if err := LeaveRescue(ctx, r.e, &cp); err != nil || cp.Step != StepDone || !cp.Wipe.Done {
		t.Errorf("LeaveRescue: %v %+v", err, cp)
	}
	r.check()
}

func TestWipeRefused(t *testing.T) {
	ctx := context.Background()
	for _, reason := range []string{
		"not root (uid 1000): the wipe runs as root",
		"wipefs is missing",
		"no disk found",
		"65 disks, more than the 64 a wipe takes",
		"/ is on one of the disks (/dev/sda2): the provider's rescue system must run from memory",
		"/ is the ZFS dataset rpool/ROOT/pve-1: the provider's rescue system must run from memory",
		"findmnt is missing, so whether / is on a disk cannot be told",
	} {
		t.Run(reason, func(t *testing.T) {
			r := newRig(t, installtest.Options{Wipe: installtest.WipeAnswer{Status: 2, Reason: reason}})
			cp := r.enter()
			err := Wipe(ctx, r.e, &cp)
			// the error names the wipe, and no installer
			if !errors.Is(err, ErrRefused) || err.Error() != "refused on the server: the wipe refused the disks of web-01 (exit status 2): "+reason+"; nothing was changed, the server stays in the provider's rescue system" {
				t.Errorf("%v", err)
			}
			if cp.Wipe != nil || r.last().Wipe != nil || r.count("wipe") != 0 {
				t.Errorf("after the refusal: %+v, %s", cp.Wipe, r.effects())
			}
			r.check(err)
		})
	}

	// a refusal after an earlier wipe that may have begun keeps its
	// record: the disks may be partly wiped
	r := newRig(t, installtest.Options{Wipe: installtest.WipeAnswer{Drop: true}})
	cp := r.enter()
	if err := Wipe(ctx, r.e, &cp); !errors.Is(err, ErrConnectionLost) {
		t.Fatalf("%v", err)
	}
	r.m.Configure(func(o *installtest.Options) { o.Wipe = installtest.WipeAnswer{Status: 2} })
	err := Wipe(ctx, r.e, &cp)
	if !errors.Is(err, ErrRefused) || cp.Wipe == nil || !cp.Wipe.Started || cp.Wipe.Done || r.last().Wipe == nil || !r.last().Wipe.Started {
		t.Errorf("a refusal after a wipe began: %v %+v", err, cp.Wipe)
	}
	r.check(err)
}

func TestWipeFailed(t *testing.T) {
	ctx := context.Background()
	disks := installtest.DefaultDisks()
	disks[1].Signatures = "failed"
	r := newRig(t, installtest.Options{Wipe: installtest.WipeAnswer{Disks: disks, Status: 1, Reason: "wipefs -af /dev/sda failed: wipefs: error: /dev/sda: probing initialization failed: Device or resource busy"}})
	cp := r.enter()
	err := Wipe(ctx, r.e, &cp)
	if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "wipefs left signatures on /dev/sda of web-01 (exit status 1): wipefs -af /dev/sda failed: wipefs: error: /dev/sda: probing initialization failed: Device or resource busy; the other disks are wiped") {
		t.Errorf("%v", err)
	}
	if cp.Wipe == nil || !cp.Wipe.Started || cp.Wipe.Done || !reflect.DeepEqual(cp.Wipe.Disks, wiped(disks)) || !reflect.DeepEqual(r.last().Wipe, cp.Wipe) {
		t.Errorf("checkpoint: %+v", cp.Wipe)
	}
	if !strings.Contains(r.lines(), "wipe: ==> wiped /dev/sda 3.6T ST4000NM0035-1V4107: signatures left; not discarded (the disk does not support it)") {
		t.Errorf("progress:\n%s", r.lines())
	}
	r.check(err)

	// signatures left on every disk: no other disk is said to be wiped
	disks = installtest.DefaultDisks()
	disks[0].Signatures, disks[1].Signatures = "failed", "failed"
	r = newRig(t, installtest.Options{Wipe: installtest.WipeAnswer{Disks: disks, Status: 1, Reason: "wipefs -af /dev/sda failed: wipefs: error: /dev/sda: probing initialization failed: Device or resource busy"}})
	cp = r.enter()
	err = Wipe(ctx, r.e, &cp)
	if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "wipefs left signatures on /dev/nvme0n1, /dev/sda of web-01 (exit status 1): wipefs -af /dev/sda failed: wipefs: error: /dev/sda: probing initialization failed: Device or resource busy; the server stays in the provider's rescue system") || strings.Contains(err.Error(), "other disks") {
		t.Errorf("every disk failed: %v", err)
	}
	if cp.Wipe == nil || cp.Wipe.Done || !reflect.DeepEqual(cp.Wipe.Disks, wiped(disks)) || !reflect.DeepEqual(r.last().Wipe, cp.Wipe) {
		t.Errorf("every disk failed, checkpoint: %+v", cp.Wipe)
	}
	r.check(err)

	// the reason is the line about the disk whose signatures were left,
	// not the discards that failed after it
	disks = installtest.DefaultDisks()
	disks[0].Signatures, disks[0].Discard, disks[1].Discard = "failed", "failed", "failed"
	r = newRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		if c.Line != iinst.WipeCommand || c.System != installtest.SystemRescue {
			return 0, false
		}
		fmt.Fprintln(c.Stdout, iinst.WipeCountLine(len(disks)))
		for _, d := range disks {
			fmt.Fprintln(c.Stdout, iinst.WipeDiskLine(iinst.WipeDisk(d)))
		}
		for _, l := range []string{
			"wipefs -af /dev/nvme0n1 failed: wipefs: error: /dev/nvme0n1: probing initialization failed: Input/output error",
			"blkdiscard /dev/nvme0n1 failed: blkdiscard: cannot open /dev/nvme0n1: Input/output error",
			"blkdiscard /dev/sda failed: blkdiscard: /dev/sda: BLKDISCARD ioctl failed: Input/output error",
			"wipefs left signatures on 1 of the 2 disks",
		} {
			fmt.Fprintln(c.Stderr, "ump-wipe: "+l)
		}
		return 1, true
	}})
	cp = r.enter()
	err = Wipe(ctx, r.e, &cp)
	if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "wipefs left signatures on /dev/nvme0n1 of web-01 (exit status 1): wipefs -af /dev/nvme0n1 failed: wipefs: error: /dev/nvme0n1: probing initialization failed: Input/output error; the other disks are wiped") {
		t.Errorf("the reason after discards that failed: %v", err)
	}
	if cp.Wipe == nil || !reflect.DeepEqual(cp.Wipe.Disks, wiped(disks)) {
		t.Errorf("checkpoint: %+v", cp.Wipe)
	}
	r.check(err)
	// the lines the library takes the reason from are the script's
	for _, p := range wipeFailures {
		if !strings.Contains(iinst.WipeScript(iinst.SysRoot), `say "`+strings.TrimPrefix(p, "ump-wipe: ")) {
			t.Errorf("the script has no line %q", p)
		}
	}

	// a discard that failed is reported, and no failure
	disks = installtest.DefaultDisks()
	disks[0].Discard = "failed"
	r = newRig(t, installtest.Options{Wipe: installtest.WipeAnswer{Disks: disks}})
	cp = r.enter()
	if err := Wipe(ctx, r.e, &cp); err != nil || !cp.Wipe.Done || cp.Wipe.Disks[0].Discard != DiscardFailed || !strings.Contains(r.lines(), "signatures removed; the discard failed") {
		t.Errorf("a failed discard: %v %+v", err, cp.Wipe)
	}

	// what the library cannot read, or that does not fit its status:
	// failed, the record left at started
	for name, answer := range map[string]func(c *installtest.Command) int{
		"a disk missing": func(c *installtest.Command) int {
			fmt.Fprintln(c.Stdout, iinst.WipeCountLine(2))
			fmt.Fprintln(c.Stdout, iinst.WipeDiskLine(iinst.WipeDisk{Path: "/dev/sda", Signatures: "removed", Discard: "done"}))
			return 0
		},
		"no line": func(c *installtest.Command) int { return 0 },
		"a line that does not read": func(c *installtest.Command) int {
			fmt.Fprintln(c.Stdout, iinst.WipeCountLine(1))
			fmt.Fprintln(c.Stdout, "ump-wipe-disk\t/dev/sda\tbig\tremoved\tdone\t\t")
			return 0
		},
		"too many lines": func(c *installtest.Command) int {
			fmt.Fprintln(c.Stdout, iinst.WipeCountLine(64))
			for i := 0; i < 70; i++ {
				fmt.Fprintln(c.Stdout, iinst.WipeDiskLine(iinst.WipeDisk{Path: fmt.Sprintf("/dev/vd%d", i), Signatures: "removed", Discard: "done"}))
			}
			return 0
		},
		"status 0, signatures left": func(c *installtest.Command) int {
			fmt.Fprintln(c.Stdout, iinst.WipeCountLine(1))
			fmt.Fprintln(c.Stdout, iinst.WipeDiskLine(iinst.WipeDisk{Path: "/dev/sda", Signatures: "failed", Discard: "done"}))
			return 0
		},
		"status 1, none left": func(c *installtest.Command) int {
			fmt.Fprintln(c.Stdout, iinst.WipeCountLine(1))
			fmt.Fprintln(c.Stdout, iinst.WipeDiskLine(iinst.WipeDisk{Path: "/dev/sda", Signatures: "removed", Discard: "done"}))
			return 1
		},
		"status 2 after it began": func(c *installtest.Command) int {
			fmt.Fprintln(c.Stdout, iinst.WipeCountLine(1))
			return 2
		},
		"killed": func(c *installtest.Command) int {
			fmt.Fprintln(c.Stdout, iinst.WipeCountLine(1))
			fmt.Fprintln(c.Stderr, "Killed")
			return 137
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
				if c.Line == iinst.WipeCommand && c.System == installtest.SystemRescue {
					return answer(c), true
				}
				return 0, false
			}})
			cp := r.enter()
			err := Wipe(ctx, r.e, &cp)
			if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "the disks may be partly wiped") {
				t.Errorf("%v", err)
			}
			if !reflect.DeepEqual(cp.Wipe, &DiskWipe{Started: true}) || !reflect.DeepEqual(r.last().Wipe, cp.Wipe) {
				t.Errorf("checkpoint: %+v", cp.Wipe)
			}
			r.check(err)
		})
	}

	// a disk path no checkpoint could keep as it is (not UTF-8, or one
	// that JSON escapes, which would read back otherwise or grow past
	// MaxCheckpointSize): failed, the record left at started and read
	// back
	for name, path := range map[string]string{"not UTF-8": "/dev/\xffa", "JSON escapes": "/dev/" + strings.Repeat("<", 33)} {
		t.Run(name, func(t *testing.T) {
			disks := installtest.DefaultDisks()
			disks[1].Path = path
			r := newRig(t, installtest.Options{Wipe: installtest.WipeAnswer{Disks: disks}})
			cp := r.enter()
			err := Wipe(ctx, r.e, &cp)
			if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "its output cannot be read") || !strings.Contains(err.Error(), "no path of a disk under /dev") || !utf8.ValidString(err.Error()) {
				t.Errorf("%v", err)
			}
			if !reflect.DeepEqual(cp.Wipe, &DiskWipe{Started: true}) || !reflect.DeepEqual(r.last().Wipe, cp.Wipe) {
				t.Errorf("checkpoint: %+v", cp.Wipe)
			}
			// the record reads back, and the program leaves the rescue
			// system with it
			data, _ := json.Marshal(r.last())
			back, perr := ParseCheckpoint(data)
			if perr != nil || !reflect.DeepEqual(back.Wipe, cp.Wipe) {
				t.Fatalf("the record read back: %v %+v", perr, back.Wipe)
			}
			if err := LeaveRescue(ctx, r.e, &back); err != nil || back.Step != StepDone {
				t.Errorf("LeaveRescue: %v %+v", err, back)
			}
			r.check(err)
		})
	}
}

// TestWipeConnectionLost: a connection that ends during the wipe leaves
// the record at started; calling again wipes again.
func TestWipeConnectionLost(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{Wipe: installtest.WipeAnswer{Drop: true}})
	cp := r.enter()
	err := Wipe(ctx, r.e, &cp)
	if !errors.Is(err, ErrConnectionLost) || !strings.Contains(err.Error(), "they may be partly wiped, and calling again wipes them again") {
		t.Fatalf("%v", err)
	}
	if !reflect.DeepEqual(cp.Wipe, &DiskWipe{Started: true}) || !reflect.DeepEqual(r.last().Wipe, cp.Wipe) || r.count("wipe") != 1 {
		t.Errorf("checkpoint: %+v", cp.Wipe)
	}
	// a program that restarts reads its record and calls again
	data, _ := json.Marshal(r.last())
	resumed, err := ParseCheckpoint(data)
	if err != nil {
		t.Fatal(err)
	}
	r.m.Configure(func(o *installtest.Options) { o.Wipe.Drop = false })
	if err := Wipe(ctx, r.e, &resumed); err != nil || !resumed.Wipe.Done || len(resumed.Wipe.Disks) != 2 || r.count("wipe") != 2 {
		t.Errorf("resumed: %v %+v", err, resumed.Wipe)
	}
	if !strings.Contains(r.lines(), "wipe: An earlier wipe of web-01's disks may have begun; the wipe runs again, from the start.") {
		t.Errorf("progress:\n%s", r.lines())
	}
	r.check(err)
}

// TestWipeResume kills the program at each record and side effect of
// the wipe, and resumes from its last record: the wipe runs again where
// it may have begun, and ends done.
func TestWipeResume(t *testing.T) {
	r := newRig(t, installtest.Options{})
	cp := r.enter()
	from := len(r.records)
	wipes := r.count("wipe")
	if err := Wipe(context.Background(), r.e, &cp); err != nil {
		t.Fatal(err)
	}
	ticks := len(r.records) - from + r.count("wipe") - wipes
	for kill := 1; kill <= ticks; kill++ {
		t.Run(fmt.Sprint(kill), func(t *testing.T) {
			r := newRig(t, installtest.Options{})
			in := r.enter()
			ctx, die := context.WithCancel(context.Background())
			defer die()
			saved, first := killAt(t, r, kill, die, func(record func(context.Context, Checkpoint) error) {
				r.e.Record = record
			}, func() error {
				cp := in
				return Wipe(ctx, r.e, &cp)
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
			if resumed.Wipe == nil || !resumed.Wipe.Started || resumed.Wipe.Done {
				t.Fatalf("the record at %d: %+v", kill, resumed.Wipe)
			}
			if err := Wipe(context.Background(), r.e, &resumed); err != nil || !resumed.Wipe.Done || r.count("wipe") < 1 || r.count("wipe") > 2 {
				t.Errorf("resumed at %d: %v %+v, %s", kill, err, resumed.Wipe, r.effects())
			}
			r.check(first)
		})
	}
}

func TestWipeRefusesCheckpoint(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, installtest.Options{})
	cp := r.enter()
	before := len(r.records)
	for name, change := range map[string]func(cp *Checkpoint){
		"another server":          func(cp *Checkpoint) { cp.Server = "installtest/two/2" },
		"the direct way":          func(cp *Checkpoint) { cp.Way = WayDirect },
		"not in the rescue":       func(cp *Checkpoint) { cp.Step = StepEnterProviderRescue },
		"left the rescue":         func(cp *Checkpoint) { cp.Step = StepDone },
		"no pinned host key":      func(cp *Checkpoint) { cp.HostKeys.Rescue = "" },
		"no address":              func(cp *Checkpoint) { cp.Address = "" },
		"a wipe done not started": func(cp *Checkpoint) { cp.Wipe = &DiskWipe{Done: true} },
		"a disk of another kind": func(cp *Checkpoint) {
			cp.Wipe = &DiskWipe{Started: true, Disks: []WipedDisk{{Path: "/dev/sda", Signatures: SignaturesRemoved, Discard: "maybe"}}}
		},
		"a disk path not UTF-8": func(cp *Checkpoint) {
			cp.Wipe = &DiskWipe{Started: true, Disks: []WipedDisk{{Path: "/dev/\xffa", Signatures: SignaturesRemoved, Discard: DiscardDone}}}
		},
		"a disk path JSON escapes": func(cp *Checkpoint) {
			cp.Wipe = &DiskWipe{Started: true, Disks: []WipedDisk{{Path: "/dev/sd<a", Signatures: SignaturesRemoved, Discard: DiscardDone}}}
		},
		"too many disks": func(cp *Checkpoint) {
			cp.Wipe = &DiskWipe{Started: true}
			for i := 0; i <= MaxWipedDisks; i++ {
				cp.Wipe.Disks = append(cp.Wipe.Disks, WipedDisk{Path: fmt.Sprintf("/dev/vd%d", i), Signatures: SignaturesRemoved, Discard: DiscardDone})
			}
		},
		"step wipe": func(cp *Checkpoint) { cp.Step = StepWipe },
	} {
		other := cp
		change(&other)
		if err := Wipe(ctx, r.e, &other); !errors.Is(err, ErrCheckpoint) {
			t.Errorf("%s: %v", name, err)
		}
		if other.Wipe != nil {
			// the wipe's part alone: Validate refuses it, and so does
			// ParseCheckpoint
			if err := other.Validate(); !errors.Is(err, ErrCheckpoint) {
				t.Errorf("%s: Validate: %v", name, err)
			}
			if data, err := json.Marshal(other); err == nil {
				if _, err := ParseCheckpoint(data); !errors.Is(err, ErrCheckpoint) {
					t.Errorf("%s: ParseCheckpoint: %v", name, err)
				}
			}
		}
	}
	if len(r.records) != before || r.count("wipe") != 0 {
		t.Errorf("a refused checkpoint changed something: %d records, %s", len(r.records)-before, r.effects())
	}
	if StepWipe.Valid() {
		t.Errorf("wipe is a step of the installation")
	}

	// another host key: the login fails before anything is recorded or
	// run
	other := cp
	other.HostKeys.Rescue = hostKeyLine(newSigner(t).PublicKey())
	err := Wipe(ctx, r.e, &other)
	if !errors.Is(err, errOtherHostKey) || !strings.Contains(err.Error(), "does not let the wipe in; nothing was changed") || len(r.records) != before || r.count("wipe") != 0 {
		t.Errorf("another host key: %v", err)
	}
	// another key to log in with: refused
	e := *r.e
	e.Signers = []ssh.Signer{newSigner(t)}
	if err := Wipe(ctx, &e, &cp); !errors.Is(err, ErrAuth) || r.count("wipe") != 0 {
		t.Errorf("another key: %v", err)
	}
	e.Signers = nil
	if err := Wipe(ctx, &e, &cp); err == nil || r.count("wipe") != 0 {
		t.Errorf("no key: %v", err)
	}
	r.check()
}

// TestWipeCheckpoint: the wipe's part of a checkpoint reads back as it
// was written, and the largest fits within MaxCheckpointSize, the
// models and serial numbers dropped where they would not.
func TestWipeCheckpoint(t *testing.T) {
	cp := Checkpoint{
		Format: CheckpointFormat, Server: "hetzner-robot/one/321", Step: StepInRescue, Way: WayProvider,
		Address: "203.0.113.10", User: "root",
		HostKeys: HostKeys{Rescue: hostKeyLine(newSigner(t).PublicKey())},
		Wipe: &DiskWipe{Started: true, Done: true, Disks: []WipedDisk{
			{Path: "/dev/nvme0n1", Size: 512110190592, Model: "SAMSUNG MZVL2512HCJQ-00B00", Serial: "S675NX0T123456", Signatures: SignaturesRemoved, Discard: DiscardDone},
			{Path: "/dev/sda", Size: 4000787030016, Signatures: SignaturesRemoved, Discard: DiscardUnsupported},
		}},
	}
	data, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"wipe":{"started":true,"done":true,"disks":[{"path":"/dev/nvme0n1","size":512110190592,"model":"SAMSUNG MZVL2512HCJQ-00B00","serial":"S675NX0T123456","signatures":"removed","discard":"done"},{"path":"/dev/sda","size":4000787030016,"signatures":"removed","discard":"unsupported"}]}`) {
		t.Errorf("JSON: %s", data)
	}
	back, err := ParseCheckpoint(data)
	if err != nil || !reflect.DeepEqual(back, cp) {
		t.Errorf("round trip: %v\n%+v", err, back)
	}
	// without the wipe, as before
	cp.Wipe = nil
	data, _ = json.Marshal(cp)
	if strings.Contains(string(data), "wipe") {
		t.Errorf("JSON: %s", data)
	}

	// the largest entry's checkpoint, and 64 disks with the longest
	// models and serial numbers
	bits := 4096
	for keepable(rsaHostKey(t, bits+64)) {
		bits += 64
	}
	long := hostKeyLine(rsaHostKey(t, bits))
	var fps []provider.HostKeyFingerprint
	var registered []string
	for i := 0; i < 4; i++ {
		fps = append(fps, provider.HostKeyFingerprint{Type: ssh.KeyAlgoRSA, Bits: 16384, Fingerprint: "SHA256:" + strings.Repeat("x", 43), Hash: provider.FingerprintSHA256})
	}
	for i := 0; i < 8; i++ {
		registered = append(registered, strings.Repeat("ab:", 15)+"ab")
	}
	big := Checkpoint{
		Format: CheckpointFormat, Server: "hetzner-robot/" + strings.Repeat("a", 64) + "/" + strings.Repeat("n", 253),
		Step: StepInRescue, Way: WayProvider, Address: "2001:0db8:0000:0000:0000:0000:0000:0001", User: "root",
		HostKeys: HostKeys{Running: long, Rescue: long},
		Rescue:   &Rescue{HostKeyFingerprints: fps, RegisteredKeys: registered, WasUp: true, Armed: true},
		Wipe:     &DiskWipe{Started: true, Done: true},
	}
	for i := 0; i < MaxWipedDisks; i++ {
		big.Wipe.Disks = append(big.Wipe.Disks, WipedDisk{
			Path: "/dev/" + strings.Repeat("n", 26) + fmt.Sprintf("%02dn1", i), Size: 15362991415296,
			Model: strings.Repeat("M", iinst.MaxWipeField), Serial: strings.Repeat("S", iinst.MaxWipeField),
			Signatures: SignaturesRemoved, Discard: DiscardUnsupported,
		})
	}
	fitWipe(&big)
	data, _ = json.Marshal(big)
	if len(data) > MaxCheckpointSize {
		t.Errorf("the largest wipe takes %d bytes, more than %d", len(data), MaxCheckpointSize)
	}
	if _, err := ParseCheckpoint(data); err != nil {
		t.Error(err)
	}
	if d := big.Wipe.Disks; d[0].Model == "" || d[len(d)-1].Model != "" {
		t.Errorf("the models kept: the first %q, the last %q", d[0].Model, d[len(d)-1].Model)
	}
	t.Logf("the largest wipe: %d bytes", len(data))
	// a common one keeps them all
	common := cp
	common.Wipe = &DiskWipe{Started: true, Done: true, Disks: wiped(installtest.DefaultDisks())}
	fitWipe(&common)
	if !reflect.DeepEqual(common.Wipe.Disks, wiped(installtest.DefaultDisks())) {
		t.Errorf("a common wipe: %+v", common.Wipe.Disks)
	}
}
