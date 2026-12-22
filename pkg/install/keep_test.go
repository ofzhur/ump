// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/profile"
)

// kept is a decision of the way keep about the disks as they are now.
func kept(t *testing.T, m *installtest.Machine, w disks.KeepWish) *disks.Decision {
	t.Helper()
	d, plan := m.Disks().Decide(disks.Wish{Way: disks.WayKeep, Keep: &w})
	if d == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	return d
}

// newKeepRig is a rig with the disks of installtest.LVMSurvey, a running
// system that lets the installation in as root, a storage whose installer
// makes plans, and the decision to keep everything but the old system.
func newKeepRig(t *testing.T, opts installtest.Options) *rig {
	t.Helper()
	opts.Name = or(opts.Name, "db-01")
	r := newRig(t, opts)
	if err := r.m.SetDisks(installtest.LVMSurvey()); err != nil {
		t.Fatal(err)
	}
	r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
	r.in.Storage, _ = storageWith(t, http.StatusOK, capabilities(t))
	r.in.Waits.Shutdown, r.in.Waits.Quiet = 5*time.Second, 25*time.Millisecond
	r.in.Disks = kept(t, r.m, disks.KeepWish{})
	return r
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// thing is something on the machine's disks as a look says it now.
func (r *rig) thing(name string) disks.Thing {
	r.t.Helper()
	for _, t := range r.m.Disks().Things {
		if t.Name == name {
			return t
		}
	}
	r.t.Fatalf("nothing is called %s", name)
	return disks.Thing{}
}

// fs is the UUID of the file system in a thing.
func (r *rig) fs(name string) string {
	for _, i := range r.thing(name).Contents {
		if i.Kind == disks.IDFS {
			return i.Value
		}
	}
	return ""
}

// volumes are the file systems of the machine by their things' names.
func (r *rig) volumes() map[string]string {
	out := map[string]string{}
	for _, t := range r.m.Disks().Things {
		if u := r.fs(t.Name); u != "" {
			out[t.Name] = u
		}
	}
	return out
}

// made are the names of the things whose file system is another one than
// before.
func (r *rig) made(before map[string]string) string {
	var out []string
	for name, u := range r.volumes() {
		if before[name] != u {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// allMade are the things that an installation with the decision of
// newKeepRig formats.
const allMade = "nvme0n1p2 system/root"

// TestKeepData: a whole installation that replaces the system and keeps the
// rest, with a volume group beside it. The system is shut down before the
// reset, the plan is made and confirmed, and what stays is mounted where it
// was.
func TestKeepData(t *testing.T) {
	for _, c := range []struct {
		name  string
		opts  installtest.Options
		wish  disks.KeepWish
		user  string
		made  string
		args  string
		after map[string]string
	}{
		{name: "the root", made: allMade, args: "--keep-data --root UUID=0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e001"},
		{name: "beside the old system", wish: disks.KeepWish{KeepRoot: true}, made: "nvme0n1p2", args: "--keep-data --root UUID=0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e001 --keep-root"},
		{name: "another volume", wish: disks.KeepWish{Format: []string{"system/home"}}, made: "nvme0n1p2 system/home system/root", args: "--keep-data --root UUID=0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e001 --format /home"},
		{name: "as another user", opts: installtest.Options{RunningPort: 2222}, user: "admin", made: allMade, args: "--keep-data --root UUID=0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e001"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, c.opts)
			s := r.m.Disks()
			for i, name := range c.wish.Format {
				c.wish.Format[i] = r.thing(name).Key
			}
			var err error
			r.in.Disks = kept(t, r.m, c.wish)
			r.in.RunningPort, r.in.RunningUser = c.opts.RunningPort, c.user
			if c.user != "" {
				r.m.Allow(installtest.SystemRunning, c.user, r.key.PublicKey())
			}
			var plans [][]byte
			r.in.Planned = func(p []byte) { plans = append(plans, p) }
			var lines []string
			r.m.Configure(func(o *installtest.Options) {
				o.Exec = func(c *installtest.Command) (int, bool) {
					if strings.Contains(c.Line, "--keep-data") {
						_, args, _ := strings.Cut(c.Line, "--keep-data")
						lines = append(lines, "--keep-data"+args)
					}
					return 0, false
				}
			})
			before := r.volumes()
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			if err := Run(context.Background(), r.in, &cp); err != nil {
				t.Fatalf("%v\n%s", err, r.lines())
			}
			if got := r.effects(); got != "arm,shutdown,reset,entry,install,reboot" {
				t.Errorf("the side effects: %s", got)
			}
			if got := r.made(before); got != c.made {
				t.Errorf("formatted: %s, not %s", got, c.made)
			}
			if left := r.in.Disks.After(r.m.Disks()); len(left) > 0 {
				t.Errorf("afterwards: %+v", left)
			}
			// the disks that are not written to are as they were
			for _, name := range []string{"sda", "sdb"} {
				i := slices.IndexFunc(s.Disks, func(d disks.Disk) bool { return d.Name == name })
				if d := r.disk(name); d.Table != s.Disks[i].Table || d.Word != disks.HasData {
					t.Errorf("%s: %+v", name, d)
				}
			}

			// the plan, and the same arguments with its hash
			if len(plans) != 1 || len(lines) != 2 {
				t.Fatalf("%d plans, the installer ran with %q", len(plans), lines)
			}
			p, err := disks.ParseKeepPlan(plans[0])
			if err != nil {
				t.Fatal(err)
			}
			if lines[0] != c.args+" --plan /run/ump-install/plan.json" || lines[1] != c.args+" --confirm "+p.Hash {
				t.Errorf("the installer ran with %q", lines)
			}
			var at *CheckedDisks
			for _, cp := range r.records {
				if cp.Step == StepRunInstaller {
					at = cp.Disks
					break
				}
			}
			if at == nil || at.Plan != p.Hash || "--root "+at.Root != strings.Join(strings.Fields(c.args)[1:3], " ") || len(at.Targets) != 1 || at.Targets[0].Path != "/dev/nvme0n1" || at.Targets[0].Table != "" {
				t.Errorf("the checked disks: %+v", at)
			}
			var spec profile.Spec
			if err := json.Unmarshal(r.m.Spec(), &spec); err != nil || spec.Disks != nil || spec.Erase != nil || spec.Expect != nil || spec.TableGUIDs != nil {
				t.Errorf("the specification names disks: %s", r.m.Spec())
			}
			r.check()
		})
	}
}

// keepChanged runs the installation up to the check of the disks, and changes the
// machine then.
func keepChanged(t *testing.T, r *rig, change func(s *disks.Survey)) (*Checkpoint, error) {
	t.Helper()
	cp := r.to(StepCheckDisks)
	s := r.m.Disks()
	change(s)
	if err := r.m.SetDisks(s); err != nil {
		t.Fatal(err)
	}
	return &cp, CheckDisks(context.Background(), r.in, &cp)
}

// TestKeepDataAdded: a volume that came after the decision stays like
// everything else, and the installation goes on.
func TestKeepDataAdded(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	cp, err := keepChanged(t, r, func(s *disks.Survey) {
		i := slices.IndexFunc(s.Groups, func(g disks.Group) bool { return g.Name == "data" })
		pv := s.Things[slices.IndexFunc(s.Things, func(t disks.Thing) bool { return t.Name == "sda" })]
		s.Things = append(s.Things, disks.Thing{Key: "new", On: []string{pv.Key}, Kind: disks.KindVolume, Name: "data/new", Holds: "ext4", Label: "new", Size: 100 << 30, Used: 41 << 30,
			Contents: []disks.Identity{{Kind: disks.IDVolume, Value: "a1wert-yuio-pasd-fghj-klzx-cvbn-m12345"}, {Kind: disks.IDFS, Value: "0a1b2c3d-4e5f-4061-8273-94a5b6c7d8e9"}}})
		s.Groups[i].Members = append(s.Groups[i].Members, "new")
	})
	if err != nil {
		t.Fatal(err)
	}
	before := r.volumes()
	if err := Run(context.Background(), r.in, cp); err != nil {
		t.Fatalf("%v\n%s", err, r.lines())
	}
	if got := r.made(before); got != allMade || r.thing("data/new").Used != 41<<30 {
		t.Errorf("formatted: %s", got)
	}
	r.check()
}

// TestKeepDataChanged: what the decision does not say ends the installation
// before anything is written, with the server in UMP's rescue system.
func TestKeepDataChanged(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(s *disks.Survey)
		code   string
		plans  int
		want   string
	}{
		{"the data is gone", func(s *disks.Survey) {
			s.Things = slices.DeleteFunc(s.Things, func(t disks.Thing) bool { return t.Name == "data/pg" })
		}, disks.DiffMissing, 0, "pg"},
		{"the root holds another system", func(s *disks.Survey) {
			for i := range s.Things {
				if t := &s.Things[i]; t.Name == "system/root" {
					t.Contents = []disks.Identity{t.Contents[0], {Kind: disks.IDFS, Value: "0a1b2c3d-4e5f-4061-8273-94a5b6c7d8e9"}}
				}
			}
		}, disks.DiffOtherContents, 0, "system/root"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			plans := 0
			r.in.Planned = func([]byte) { plans++ }
			cp, err := keepChanged(t, r, c.change)
			var changed *DisksChanged
			if !errors.As(err, &changed) || !errors.Is(err, ErrRefused) || !slices.ContainsFunc(changed.Differences, func(d disks.Difference) bool { return d.Code == c.code }) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%v", err)
			}
			if cp.Step != StepCheckDisks || cp.Disks != nil || cp.MayHaveWritten() || plans != c.plans || r.count("install") != 0 || r.m.System() != installtest.SystemImage {
				t.Errorf("%+v, %d plans, %s", cp, plans, r.effects())
			}
			r.check(err)
		})
	}
}

// planList is a list of the installer's plan.
func planList(p map[string]any, key string) []any {
	list, _ := p[key].([]any)
	return list
}

// planned finds the entry of a list of the plan with this mountpoint.
func planned(p map[string]any, key, at string) map[string]any {
	for _, v := range planList(p, key) {
		if m, _ := v.(map[string]any); m["mountpoint"] == at {
			return m
		}
	}
	return nil
}

// formatData makes the installer's plan format PostgreSQL's volume, which
// was to stay.
func formatData(p map[string]any) {
	v := planned(p, "keep", "/var/lib/postgresql")
	if v == nil {
		return
	}
	p["keep"] = slices.DeleteFunc(planList(p, "keep"), func(x any) bool { m, _ := x.(map[string]any); return m["mountpoint"] == "/var/lib/postgresql" })
	p["format"] = append(planList(p, "format"), map[string]any{"device": v["device"], "filesystem": "ext4", "mountpoint": "/var/lib/postgresql", "how": "mkfs", "subvolume": "", "was": "xfs", "uuid": v["uuid"], "label": "", "size_mb": 1024000})
}

// TestKeepPlanNotCovered: a plan of the installer that writes to more than
// the decision gives up, or mounts less, or says something new is not
// confirmed.
func TestKeepPlanNotCovered(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(p map[string]any)
		want   string
	}{
		{"it formats a volume that was to stay", formatData, "the installer would format data/pg"},
		{"it does not mount the data", func(p map[string]any) {
			p["keep"] = slices.DeleteFunc(planList(p, "keep"), func(x any) bool { m, _ := x.(map[string]any); return m["mountpoint"] == "/var/lib/postgresql" })
		}, "the installer would not mount data/pg"},
		{"it writes to another disk", func(p map[string]any) { p["boot"].(map[string]any)["bios_disks"] = []any{"/dev/sda"} }, "the installer would write to the disk "},
		{"it knows more than this version", func(p map[string]any) { p["shredded"] = []any{"/dev/sda"} }, "shredded"},
		{"it is of a later version", func(p map[string]any) { p["version"] = 2 }, "version 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{Plan: c.change})
			planned := 0
			r.in.Planned = func([]byte) { planned++ }
			before := r.m.Disks()
			cp := r.to(StepCheckDisks)
			err := CheckDisks(context.Background(), r.in, &cp)
			var changed *DisksChanged
			if !errors.As(err, &changed) || !errors.Is(err, ErrRefused) || changed.Differences[0].Code != disks.DiffPlan || !strings.Contains(err.Error(), c.want) || planned != 1 {
				t.Fatalf("%v, %d plans", err, planned)
			}
			if cp.Step != StepCheckDisks || cp.Disks != nil || cp.MayHaveWritten() {
				t.Errorf("the checkpoint: %+v", cp)
			}
			r.untouched(before)
			r.check(err)
		})
	}
}

// TestKeepNoPlan: an installer that makes no plan, or none that reads.
func TestKeepNoPlan(t *testing.T) {
	answer := func(line string, status int, out, errs string) func(c *installtest.Command) (int, bool) {
		return func(c *installtest.Command) (int, bool) {
			if !strings.Contains(c.Line, line) {
				return 0, false
			}
			fmt.Fprint(c.Stdout, out)
			fmt.Fprint(c.Stderr, errs)
			return status, true
		}
	}
	const read = "cat /run/ump-install/plan.json"
	end := make(chan struct{})
	defer close(end)
	hang := func(c *installtest.Command) (int, bool) {
		if !strings.Contains(c.Line, read) {
			return 0, false
		}
		<-end
		return 0, true
	}
	defer func(d time.Duration) { probeTimeout = d }(probeTimeout)
	long := probeTimeout
	for _, c := range []struct {
		name  string
		opts  installtest.Options
		is    error
		want  string
		plans int
	}{
		{"it refuses the machine", installtest.Options{Plan: func(p map[string]any) { p["refused"] = "the disks are in use: /dev/dm-1" }}, ErrRefused, "the installer does not keep the data: the disks are in use: /dev/dm-1", 1},
		{"it refuses the old root", installtest.Options{Install: installtest.Refuse}, ErrRefused, "the old root is read-only", 1},
		{"it is not there", installtest.Options{Install: installtest.FetchFail}, ErrFetch, "/install/install.sh (exit status 22)", 0},
		{"it is an old one", installtest.Options{OldInstaller: true}, ErrRefused, "unknown argument --keep-data", 0},
		{"it fails", installtest.Options{Exec: answer("--plan", 1, "==> reading the specification\n", "install.sh: jq: Killed\n")}, ErrRefused, "the installer failed as it planned (exit status 1): install.sh: jq: Killed", 0},
		{"the connection ends", installtest.Options{Exec: answer("--plan", -1, "==> reading the specification\n", "")}, ErrConnectionLost, "while the installer planned", 0},
		{"no JSON", installtest.Options{Exec: answer(read, 0, "bash: no\n", "")}, ErrRefused, "the installer's plan does not read", 1},
		{"no hash", installtest.Options{Exec: answer(read, 0, `{"version":1}`, "")}, ErrRefused, "no hash", 1},
		{"no file", installtest.Options{Exec: answer(read, 1, "", "cat: no\n")}, ErrRefused, "exit status 1", 0},
		{"too long", installtest.Options{Exec: answer(read, 0, strings.Repeat(" ", disks.MaxKeepPlan+1), "")}, ErrOutputTooLong, "131072 bytes", 0},
		{"the connection ends at the read", installtest.Options{Exec: answer(read, -1, `{"version":`, "")}, ErrConnectionLost, "while the installer's plan was read", 0},
		{"the read ends with 255", installtest.Options{Exec: answer(read, 255, "", "")}, ErrConnectionLost, "while the installer's plan was read", 0},
		{"the read hangs", installtest.Options{Exec: hang}, ErrWaited, "the installer's plan could not be read within 50ms", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, c.opts)
			plans := 0
			r.in.Planned = func([]byte) { plans++ }
			before := r.m.Disks()
			cp := r.to(StepCheckDisks)
			progress := r.in.Progress
			if c.is == ErrWaited {
				// only the read has little time: the installer is asked
				// for its plan right after this line
				r.in.Progress = func(step Step, line string) {
					if strings.HasPrefix(line, "Asking the installer what it would write") {
						probeTimeout = 50 * time.Millisecond
					}
					progress(step, line)
				}
			}
			err := CheckDisks(context.Background(), r.in, &cp)
			probeTimeout, r.in.Progress = long, progress
			if refused := c.is != ErrConnectionLost && c.is != ErrWaited && c.is != ErrFetch; errors.Is(err, ErrRefused) != refused {
				t.Errorf("a refusal: %t, %v", !refused, err)
			}
			if !errors.Is(err, c.is) || errors.Is(err, ErrFailed) || errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), c.want) || !strings.HasSuffix(err.Error(), "planning wrote nothing to the disks of db-01, which stays in UMP's rescue system") || plans != c.plans {
				t.Errorf("%v, %d plans", err, plans)
			}
			if cp.Step != StepCheckDisks || cp.Disks != nil || cp.MayHaveWritten() {
				t.Errorf("the checkpoint: %+v", cp)
			}
			r.untouched(before)
			r.check(err)

			// it may be asked again
			r.m.Configure(func(o *installtest.Options) {
				o.Plan, o.Install, o.Exec, o.OldInstaller = nil, installtest.Succeed, nil, false
			})
			if err := Run(context.Background(), r.in, &cp); err != nil {
				t.Errorf("again: %v", err)
			}
		})
	}
}

// TestKeepPlanTakesTooLong: the installer has a limited time for its plan.
func TestKeepPlanTakesTooLong(t *testing.T) {
	defer func(d time.Duration) { planWait = d }(planWait)
	if inWords(planWait) != "3 minutes" {
		t.Errorf("a plan may take %s", planWait)
	}
	end := make(chan struct{})
	defer close(end)
	r := newKeepRig(t, installtest.Options{Exec: func(c *installtest.Command) (int, bool) {
		if !strings.Contains(c.Line, "--plan") {
			return 0, false
		}
		<-end
		return 0, true
	}})
	cp := r.to(StepCheckDisks)
	planWait = 50 * time.Millisecond
	err := CheckDisks(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrWaited) || errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "the installer made no plan within ") || cp.Step != StepCheckDisks || cp.Disks != nil {
		t.Errorf("%v, %+v", err, cp)
	}
	planWait = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := CheckDisks(ctx, r.in, &cp); !errors.Is(err, context.Canceled) || errors.Is(err, ErrWaited) {
		t.Errorf("a caller that gives up: %v", err)
	}
}

// TestKeepAnotherPlan: the plan that is made at the start is not the one
// that was confirmed: the installer writes nothing, and calling again
// compares the new one.
func TestKeepAnotherPlan(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	before := r.m.Disks()
	cp := r.to(StepRunInstaller)
	confirmed := cp.Disks.Plan
	r.m.Configure(func(o *installtest.Options) {
		o.Plan = func(p map[string]any) { p["warnings"] = []any{"the image on the storage is another one"} }
	})
	err := RunInstaller(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrRefused) || errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "is not the one that was confirmed ("+confirmed+")") {
		t.Errorf("another plan: %v", err)
	}
	if cp.Started || cp.MayHaveWritten() || cp.Step != StepRunInstaller || cp.Disks == nil {
		t.Errorf("the checkpoint: %+v", cp)
	}
	r.untouched(before)
	r.check(err)

	// the next one formats what was to stay
	r.m.Configure(func(o *installtest.Options) { o.Plan = formatData })
	if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrChanged) || cp.MayHaveWritten() {
		t.Errorf("a plan that formats the data: %v", err)
	}
	r.untouched(before)
	r.m.Configure(func(o *installtest.Options) { o.Plan = nil })
	if err := Run(context.Background(), r.in, &cp); err != nil || r.count("install") != 1 {
		t.Errorf("compared again: %v\n%s", err, r.lines())
	}
}

// TestKeepStartedAgain: UMP's rescue system started again after the plan:
// what the plan calls the devices may be others now, so a new one is made
// and compared.
func TestKeepStartedAgain(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	cp := r.to(StepRunInstaller)
	first := *cp.Disks
	looks, plans := 0, 0
	r.in.Surveyed = func(*disks.Survey) { looks++ }
	r.in.Planned = func([]byte) { plans++ }
	var boot atomic.Value
	boot.Store("b8502415-fd9f-4ff1-bf90-89d3075889da")
	r.m.Configure(func(o *installtest.Options) {
		o.Exec = func(c *installtest.Command) (int, bool) {
			if c.Line != "cat /proc/sys/kernel/random/boot_id" {
				return 0, false
			}
			fmt.Fprintln(c.Stdout, boot.Load())
			return 0, true
		}
	})
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil || looks != 1 || plans != 1 || cp.Step != StepBootFromDisks {
		t.Errorf("%v, %d looks, %d plans\n%s", err, looks, plans, r.lines())
	}
	if first.BootID == "" {
		t.Errorf("the checked disks: %+v", first)
	}

	// a system that does not say which boot it is installs nothing
	r = newKeepRig(t, installtest.Options{})
	cp = r.to(StepRunInstaller)
	before := r.m.Disks()
	r.m.Configure(func(o *installtest.Options) {
		o.Exec = func(c *installtest.Command) (int, bool) { return 1, strings.HasSuffix(c.Line, "boot_id") }
	})
	if err := RunInstaller(context.Background(), r.in, &cp); err == nil || !strings.Contains(err.Error(), "which boot UMP's rescue system") || cp.MayHaveWritten() {
		t.Errorf("no id of the boot: %v, %+v", err, cp)
	}
	r.untouched(before)
}

// TestKeepFailed: an installer that fails while it writes leaves what it
// saved of the old system. Calling again, and a new installation with the
// same decision that is told what was begun, go on from there, and what was
// to stay is as it was.
func TestKeepFailed(t *testing.T) {
	failed := func(t *testing.T, how installtest.Outcome) (*rig, Checkpoint, *disks.Written, map[string]string) {
		t.Helper()
		r := newKeepRig(t, installtest.Options{Install: how})
		before := r.volumes()
		cp := r.to(StepRunInstaller)
		w := cp.Written()
		err := RunInstaller(context.Background(), r.in, &cp)
		if !errors.Is(err, ErrFailed) || !cp.MayHaveWritten() || !strings.Contains(err.Error(), "; the old system may be gone or moved aside, and what was to stay holds its data: calling again goes on from what the installer saved of the old system") {
			t.Fatalf("%v, %+v", err, cp)
		}
		if w == nil || len(w.Places) == 0 || len(w.Tables) != 0 || len(w.Disks) != 1 {
			t.Fatalf("what it writes: %+v", w)
		}
		if got := r.made(before); got != allMade || len(r.m.Disks().Systems) != 0 {
			t.Fatalf("the disks after the failure: %s, %+v", got, r.m.Disks().Systems)
		}
		r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
		return r, cp, w, before
	}

	// the same checkpoint
	r, cp, _, before := failed(t, installtest.Fail)
	looks, plans := 0, 0
	r.in.Surveyed = func(*disks.Survey) { looks++ }
	r.in.Planned = func(p []byte) {
		plans++
		if !strings.Contains(string(p), `"resumed": true`) {
			t.Errorf("the plan starts over:\n%s", p)
		}
	}
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil || looks != 1 || plans != 1 {
		t.Fatalf("again: %v, %d looks, %d plans\n%s", err, looks, plans, r.lines())
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.made(before) != allMade || len(r.in.Disks.After(r.m.Disks())) > 0 {
		t.Errorf("the rest: %v, %s, %+v", err, r.made(before), r.in.Disks.After(r.m.Disks()))
	}
	r.check()

	// a new installation, with the server in UMP's rescue system
	r, _, w, before := failed(t, installtest.Fail)
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err = Run(context.Background(), r.in, &cp); !errors.Is(err, ErrChanged) || cp.MayHaveWritten() {
		t.Errorf("without Half: %v", err)
	}
	r.in.Half = w
	if cp, err = Start(r.in); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.made(before) != allMade || len(r.in.Disks.After(r.m.Disks())) > 0 {
		t.Errorf("with Half: %v\n%s", err, r.lines())
	}
	if got := r.count("shutdown"); got != 1 {
		t.Errorf("UMP's rescue system was shut down: %s", r.effects())
	}
	r.check()
}

// TestKeepFailedCopy: somebody copied the old root after the decision, and
// the first attempt fails once the root is formatted: the copy has the last
// of the old system then. The next attempt goes on with the root, and the
// copy is as it was.
func TestKeepFailedCopy(t *testing.T) {
	for _, another := range []bool{false, true} {
		r := newKeepRig(t, installtest.Options{Install: installtest.Fail})
		old := r.fs("system/root")
		// (without a /boot of its own, the root is all that is formatted)
		s := r.m.Disks()
		s.Things = slices.DeleteFunc(s.Things, func(t disks.Thing) bool { return t.Name == "nvme0n1p2" })
		if err := r.m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		r.in.Disks = kept(t, r.m, disks.KeepWish{})
		s = r.m.Disks()
		s.Things = append(s.Things, disks.Thing{Key: "safe", On: []string{r.thing("nvme0n1p3").Key}, Kind: disks.KindVolume, Name: "system/safe", Holds: "ext4", Size: 60 << 30, Used: 9 << 30,
			Contents: []disks.Identity{{Kind: disks.IDVolume, Value: "a1wert-yuio-pasd-fghj-klzx-cvbn-m12345"}, {Kind: disks.IDFS, Value: old}}})
		i := slices.IndexFunc(s.Groups, func(g disks.Group) bool { return g.Name == "system" })
		s.Groups[i].Members = append(s.Groups[i].Members, "safe")
		if err := r.m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		before := r.volumes()
		cp, err := Start(r.in)
		if err != nil {
			t.Fatal(err)
		}
		if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrFailed) || r.made(before) != "system/root" {
			t.Fatalf("the first attempt: %v, %s", err, r.made(before))
		}

		// the copy has the old system's files, its fstab with them
		s = r.m.Disks()
		at := map[string]string{"system/safe": "/", "nvme0n1p1": "/boot/efi", "system/home": "/home", "data/pg": "/var/lib/postgresql"}
		for i := range s.Things {
			if p := at[s.Things[i].Name]; p != "" {
				s.Things[i].At, s.Things[i].Role = []string{p}, ""
			}
		}
		s.Systems = []disks.System{{ID: "debian", Version: "12", HostName: "db-01", Root: r.thing("system/safe").Key}}
		if err := r.m.SetDisks(s); err != nil {
			t.Fatal(err)
		}
		r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
		if another {
			r.in.Half = cp.Written()
			if cp, err = Start(r.in); err != nil {
				t.Fatal(err)
			}
		}
		if err := Run(context.Background(), r.in, &cp); err != nil {
			t.Errorf("another checkpoint %v: %v\n%s", another, err, r.lines())
		}
		if got := r.made(before); got != "system/root" || r.fs("system/safe") != old {
			t.Errorf("another checkpoint %v: formatted: %s", another, got)
		}
		r.check()
	}
}

// TestKeepAnotherDecision: RunInstaller with another decision than the one that
// was compared makes a new plan.
func TestKeepAnotherDecision(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	before := r.volumes()
	home := r.thing("system/home").Key
	other := kept(t, r.m, disks.KeepWish{Format: []string{home}})
	cp := r.to(StepRunInstaller)
	first := cp.Disks.Plan
	plans := 0
	r.in.Planned = func([]byte) { plans++ }
	r.in.Disks = other
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil || plans != 1 {
		t.Fatalf("%v, %d plans", err, plans)
	}
	if got := r.made(before); got != "nvme0n1p2 system/home system/root" {
		t.Errorf("formatted: %s", got)
	}
	for _, c := range r.records {
		if c.Started && c.Step == StepRunInstaller && c.Disks.Plan == first {
			t.Errorf("the first plan was confirmed: %+v", c.Disks)
		}
	}

	// and the other way round: a plan is none of --checked's
	r = newKeepRig(t, installtest.Options{})
	cp = r.to(StepRunInstaller)
	r.in.Disks = decided(t, r.m, nil)
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil || r.disk("sda").Table == "" {
		t.Errorf("everything: %v, %+v", err, r.disk("sda"))
	}
	r.check()
}

// TestKeepNotCovered: what the way keep does not do, refused before the
// first side effect.
func TestKeepNotCovered(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	for _, os := range []string{"nixos-25.11", "archlinux", "cachyos", "talos-1.12", "freebsd-14.3"} {
		in, spec := *r.in, *r.in.Spec
		in.Spec, spec.OS = &spec, os
		if _, err := Start(&in); !errors.Is(err, ErrNotCovered) {
			t.Errorf("%s: %v", os, err)
		}
	}
	// a jump from the running system ends it without a shutdown
	if _, err := FromRunningSystem(r.in, "root", r.m.HostKey(installtest.SystemRunning)); !errors.Is(err, ErrNotCovered) || !strings.Contains(err.Error(), "without a shutdown") {
		t.Errorf("from the running system: %v", err)
	}
	direct := Checkpoint{Format: CheckpointFormat, Server: r.in.Machine.Ref(), Step: StepLoadImage, Way: WayDirect, Address: r.in.Machine.IPv4, User: "root", HostKeys: HostKeys{Running: hostKeyLine(r.m.HostKey(installtest.SystemRunning))}}
	if err := LoadImage(context.Background(), r.in, &direct); !errors.Is(err, ErrNotCovered) {
		t.Errorf("a checkpoint of the direct way: %v", err)
	}
	// the installer in the storage does not say that it makes plans
	r.in.Storage, _ = storageWith(t, http.StatusOK, `{"format": 1, "features": ["exact-disks", "writing-begins", "checked"]}`)
	want := "publish the installer of this version of ump, or of a newer one (" + r.in.Storage + "/install/capabilities.json lacks keep-plan)"
	if err := r.in.CheckStorage(context.Background()); !errors.Is(err, ErrNotCovered) || !strings.Contains(err.Error(), want) {
		t.Errorf("an older installer: %v", err)
	}
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrNotCovered) {
		t.Errorf("an older installer: %v", err)
	}
	// the other ways do not need it
	r.in.Disks = decided(t, r.m, nil)
	if err := r.in.CheckStorage(context.Background()); err != nil {
		t.Errorf("another way: %v", err)
	}
	if r.effects() != "" || len(r.p.Calls()) > 0 {
		t.Errorf("something happened: %s, %q", r.effects(), r.p.Calls())
	}
}

// TestKeepInactive: volumes that nobody started are looked at once more when
// the installer brought them up.
func TestKeepInactive(t *testing.T) {
	r := newKeepRig(t, installtest.Options{})
	r.in.Disks = kept(t, r.m, disks.KeepWish{})
	cp := r.to(StepCheckDisks)
	whole := r.m.Disks()
	s := r.m.Disks()
	for i := range s.Things {
		if x := &s.Things[i]; x.Name == "data/backup" {
			x.Inactive, x.Holds, x.Label, x.Role, x.Used = true, disks.HoldsBytes, "", "", -1
			x.Contents = slices.DeleteFunc(x.Contents, func(i disks.Identity) bool { return i.Kind != disks.IDVolume })
		}
	}
	if err := r.m.SetDisks(s); err != nil {
		t.Fatal(err)
	}
	r.m.Configure(func(o *installtest.Options) {
		o.Plan = func(map[string]any) {
			// the installer starts every group
			if err := r.m.SetDisks(whole); err != nil {
				t.Error(err)
			}
		}
	})
	looks := 0
	r.in.Surveyed = func(*disks.Survey) { looks++ }
	if err := CheckDisks(context.Background(), r.in, &cp); err != nil || looks != 2 || cp.Disks == nil || cp.Disks.Plan == "" {
		t.Errorf("%v, %d looks", err, looks)
	}
}

// TestCheckedPlanJSON: what no CheckDisks writes about a plan is refused.
func TestCheckedPlanJSON(t *testing.T) {
	const boot, hash = "b8502415-fd9f-4ff1-bf90-89d3075889da", "a09cd2395f213c7427b184e9450cbaa32184c0b0c9e09210b83d0300eba08fe4"
	good := func() Checkpoint {
		return Checkpoint{Format: CheckpointFormat, Server: "fake/1", Step: StepRunInstaller, Disks: &CheckedDisks{Decision: "abc", BootID: boot, Plan: hash, Root: "UUID=0d9d2f9c-4f5b-4a35-9f5d-52a7a3f2e001:@",
			Places:  []disks.Identity{{Kind: disks.IDVolume, Value: "ob3cot-vmym-3bo7-oe4z-clmv-jyh5-iva6qn"}},
			Targets: []CheckedDisk{{Path: "/dev/nvme0n1", Use: disks.UseSystem, Serial: "s675nx0t123456", Size: 512110190592}}}}
	}
	cp := good()
	data, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseCheckpoint(data)
	if err != nil || back.Disks.Plan != hash || back.Disks.Root != cp.Disks.Root || !slices.Equal(back.Written().Places, cp.Disks.Places) || len(back.Written().Tables) != 0 {
		t.Fatalf("%v, %+v", err, back.Disks)
	}
	for name, change := range map[string]func(d *CheckedDisks){
		"a hash that is none":      func(d *CheckedDisks) { d.Plan = "abc" },
		"a plan without its root":  func(d *CheckedDisks) { d.Root = "" },
		"a root without a plan":    func(d *CheckedDisks) { d.Plan, d.Places, d.Targets[0].Table = "", nil, boot },
		"places without a plan":    func(d *CheckedDisks) { d.Plan, d.Root, d.Targets[0].Table = "", "", boot },
		"a root with a line break": func(d *CheckedDisks) { d.Root = "UUID=x\n--force" },
		"a new partition table":    func(d *CheckedDisks) { d.Targets[0].Table = boot },
		"an erased disk":           func(d *CheckedDisks) { d.Targets[0].Use = disks.UseErase },
		"a place without a value":  func(d *CheckedDisks) { d.Places[0].Value = "" },
	} {
		cp := good()
		change(cp.Disks)
		data, _ := json.Marshal(cp)
		if _, err := ParseCheckpoint(data); !errors.Is(err, ErrCheckpoint) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestRebootWhatRuns: where another system than UMP's rescue system answers
// at the reboot, its host key says whether the server started from its disks.
// The provider's rescue system is reset, also one that was armed anew and
// whose key nobody reported; the new system and the old one are left alone,
// the old one also where it answers on a port of its own.
func TestRebootWhatRuns(t *testing.T) {
	const rescue, old, installed = installtest.SystemRescue, installtest.SystemRunning, installtest.SystemInstalled
	keep, erase, noKeys := newKeepRig, newDisksRig, func(t *testing.T, opts installtest.Options) *rig {
		r := newKeepRig(t, opts)
		r.p.Report, r.in.RescueHostKey = installtest.ReportNothing, ssh.InsecureIgnoreHostKey()
		return r
	}
	for _, c := range []struct {
		name  string
		rig   func(*testing.T, installtest.Options) *rig
		opts  installtest.Options
		port  int // Installation.RunningPort
		setup func(r *rig, cp *Checkpoint)
		runs  string // once somebody started the server
		reset bool
		is    error
	}{
		{"the new system", keep, installtest.Options{}, 0, nil, installed, false, nil},
		{"the new system, its host key not recorded", keep, installtest.Options{NoRecordKeys: true}, 0, nil, installed, false, nil},
		{"the provider's rescue system", keep, installtest.Options{}, 0, nil, rescue, true, nil},
		{"the provider's rescue system with the key it had", noKeys, installtest.Options{NoRecordKeys: true}, 0, func(r *rig, cp *Checkpoint) {
			cp.HostKeys.Rescue = hostKeyLine(r.m.HostKey(rescue))
		}, rescue, true, nil},
		{"the provider's rescue system, no host key of the old system known", erase, installtest.Options{Off: true}, 0, nil, rescue, true, nil},
		{"some system, no host key of the old system known", keep, installtest.Options{}, 0, func(_ *rig, cp *Checkpoint) {
			cp.HostKeys.Running = ""
		}, rescue, false, ErrWaited},
		{"the old system", keep, installtest.Options{}, 0, nil, old, false, ErrOldSystem},
		{"the old system by an earlier host key", erase, installtest.Options{}, 0, func(_ *rig, cp *Checkpoint) {
			cp.runs(hostKeyLine(newSigner(t).PublicKey()))
		}, old, false, ErrOldSystem},
		{"the old system on another port", keep, installtest.Options{RunningPort: 2222}, 2222, func(r *rig, _ *Checkpoint) {
			r.in.Waits.Down = 200 * time.Millisecond
		}, old, false, ErrOldSystem},
		{"the old system on another port, and something else on 22", keep, installtest.Options{RunningPort: 2222}, 2222, func(r *rig, _ *Checkpoint) {
			other, dial := newRig(t, installtest.Options{}), r.in.Dial
			r.in.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
				if r.m.System() == old && strings.HasSuffix(addr, ":22") {
					return other.m.Dial(ctx, network, addr)
				}
				return dial(ctx, network, addr)
			}
		}, old, false, ErrOldSystem},
		{"the old system on 22, not on its port", keep, installtest.Options{}, 2222, nil, old, false, ErrOldSystem},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := c.rig(t, c.opts)
			r.in.RunningPort = c.port
			cp := r.to(StepReboot)
			if (cp.HostKeys.System == "") != c.opts.NoRecordKeys || (cp.HostKeys.Running == "") != c.opts.Off {
				t.Fatalf("host keys: %+v", cp.HostKeys)
			}
			// somebody starts the server
			r.m.Record(Checkpoint{Step: StepReboot, Started: true})
			switch c.runs {
			case rescue:
				if _, err := r.m.Arm([]string{hostKeyLine(r.key.PublicKey())}); err != nil {
					t.Fatal(err)
				}
			case old:
				r.m.Configure(func(o *installtest.Options) { o.OldSystemStarts = true })
			}
			r.m.Reset()
			r.upWith(c.runs)
			want := r.effects()
			if c.reset {
				want += ",reset"
			}
			r.in.Waits.Down = time.Minute
			if c.setup != nil {
				c.setup(r, &cp)
			}
			if c.is != nil {
				r.in.Waits.System = 400 * time.Millisecond
			}
			err := Run(context.Background(), r.in, &cp)
			if !errors.Is(err, c.is) || (cp.Step == StepDone) != (c.is == nil) {
				t.Errorf("%v, step %s\n%s", err, cp.Step, r.lines())
			}
			if got := r.effects(); got != want {
				t.Errorf("effects: %s\nnot: %s\n%s", got, want, r.lines())
			}
		})
	}
}

// TestRebootEndsInTheWait: a call that ends while the step waits for UMP's
// rescue system, which does not answer any more, or while it asks what runs
// there instead, recorded no reboot: nothing went out. The next call has the
// provider reset the server.
func TestRebootEndsInTheWait(t *testing.T) {
	for _, c := range []struct {
		name  string
		runs  string
		dials int32 // the one the call ends at
	}{
		{"nothing answers", installtest.SystemImage, 1},
		{"the provider's rescue system answers", installtest.SystemRescue, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newKeepRig(t, installtest.Options{})
			cp := r.to(StepReboot)
			if c.runs == installtest.SystemRescue {
				r.m.Record(Checkpoint{Step: StepEnterProviderRescue, Started: true}) // as an arm has
				if _, err := r.m.Arm([]string{hostKeyLine(r.key.PublicKey())}); err != nil {
					t.Fatal(err)
				}
				r.m.Reset()
				r.upWith(c.runs)
			}
			ctx, end := context.WithCancel(context.Background())
			defer end()
			var dials atomic.Int32
			dial := r.in.Dial
			r.in.Dial = func(dctx context.Context, network, addr string) (net.Conn, error) {
				n := dials.Add(1)
				if n == c.dials {
					end()
				}
				if n == c.dials || r.m.System() == installtest.SystemImage {
					return nil, errNoNetwork
				}
				return dial(dctx, network, addr)
			}
			r.in.Waits.Down = time.Minute
			before := r.effects()
			if err := Reboot(ctx, r.in, &cp); !errors.Is(err, context.Canceled) || cp.Step != StepReboot || cp.Started || r.last().Started || r.effects() != before {
				t.Fatalf("%v, step %s, started %v, %s", err, cp.Step, cp.Started, r.effects())
			}
			r.in.Waits.Down = 50 * time.Millisecond
			cp = r.last()
			if err := Run(context.Background(), r.in, &cp); err != nil || r.effects() != before+",reset" {
				t.Errorf("%v, %s\n%s", err, r.effects(), r.lines())
			}
			r.check()
		})
	}
}
