// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/profile"
)

// ErrChanged is matched, beside ErrRefused, by the error of CheckDisks and
// RunInstaller when the disks are not as they were decided about
// (DisksChanged): somebody has to decide again. That call wrote nothing,
// but an earlier run may have: Checkpoint.MayHaveWritten says so.
var ErrChanged = errors.New("the disks are not as they were decided about")

// DisksChanged is the error of an installation whose decision about the
// disks (Installation.Disks) does not cover what is on them. It matches
// ErrRefused and ErrChanged.
type DisksChanged struct {
	// Server is the server's name.
	Server string
	// Differences are what the decision does not cover, one at least.
	Differences []disks.Difference
	// Survey is the look in which they were seen.
	Survey *disks.Survey
}

// maxDifferences is how many differences an error names.
const maxDifferences = 3

func (e *DisksChanged) Error() string {
	var words []string
	for _, d := range e.Differences[:min(len(e.Differences), maxDifferences)] {
		words = append(words, d.Text)
	}
	if n := len(e.Differences) - len(words); n > 0 {
		words = append(words, fmt.Sprintf("and %d more", n))
	}
	return "the disks of " + e.Server + " are not as they were decided about: " + strings.Join(words, "; ")
}

// Is matches ErrRefused and ErrChanged.
func (e *DisksChanged) Is(target error) bool { return target == ErrRefused || target == ErrChanged }

// CheckedDisks are the disks that CheckDisks found for a decision
// (Checkpoint.Disks). Their names are good for the boot of UMP's rescue
// system in which it looked.
type CheckedDisks struct {
	// Decision is the decision's hash (disks.Decision.Hash): RunInstaller
	// with another decision looks at the disks again.
	Decision string `json:"decision"`
	BootID   string `json:"boot_id"`
	// Targets are the disks of the new system in the order in which the
	// installer takes them, then those that are erased and not used.
	Targets []CheckedDisk `json:"targets"`
	// Plan is, with a decision of the way keep, the hash of the installer's
	// plan that the decision covers: 64 hexadecimal digits, which
	// RunInstaller confirms. Root is the old root as that plan was asked
	// for, and Places are the identities of what it formats
	// (disks.Written.Places). The Targets have no Table then, since no
	// partition table is written.
	Plan   string           `json:"plan,omitempty"`
	Root   string           `json:"root,omitempty"`
	Places []disks.Identity `json:"places,omitempty"`
}

// CheckedDisk is a disk that the installer may write to, with what it
// compares it with right before it writes.
type CheckedDisk struct {
	// Path is /dev/sda; Use is disks.UseSystem or disks.UseErase.
	Path string `json:"path"`
	Use  string `json:"use"`
	// Serial and WWID are empty where the disk has none, and WWID too
	// where the checkpoint would grow past MaxCheckpointSize otherwise.
	// SerialKind is the serial number's kind of identity where that does
	// not follow from the path.
	Serial     string `json:"serial,omitempty"`
	SerialKind string `json:"serial_kind,omitempty"`
	WWID       string `json:"wwid,omitempty"`
	Size       int64  `json:"size"`
	// Table is the GUID of the partition table that the installer makes;
	// empty for a disk that is only erased, which gets none.
	Table string `json:"table,omitempty"`
}

// serialKind is the kind of the serial number that a disk with this path
// has as a rule.
func serialKind(path string) string {
	switch {
	case strings.HasPrefix(path, "/dev/nvme"):
		return disks.IDSerialNVMe
	case strings.HasPrefix(path, "/dev/sd"):
		return disks.IDSerialVPD
	}
	return disks.IDSerialUdev
}

var (
	// diskPath is the form of the paths that the installer takes with
	// --checked, guidForm that of a partition table's GUID and of a boot's
	// id.
	diskPath = regexp.MustCompile(`^/dev/[A-Za-z0-9]{1,32}$`)
	guidForm = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	// planForm is that of the hash of the installer's plan.
	planForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// maxCheckedDisks is the most disks of a decision (a survey lists no more).
const maxCheckedDisks = 64

// validate checks the disks of a checkpoint. An error repeats no serial
// number.
func (c *CheckedDisks) validate() error {
	system, seen := 0, map[string]bool{}
	text := func(s string) bool { return len(s) <= maxField && !strings.ContainsFunc(s, unicode.IsControl) }
	for i, d := range c.Targets {
		switch {
		case !diskPath.MatchString(d.Path) || seen[d.Path]:
			return fmt.Errorf("disk %d has no path of its own", i+1)
		case d.Use != disks.UseSystem && d.Use != disks.UseErase:
			return fmt.Errorf("disk %s: unknown use %q", d.Path, d.Use)
		case d.Size <= 0:
			return fmt.Errorf("disk %s: size %d", d.Path, d.Size)
		case !text(d.Serial) || !text(d.SerialKind) || !text(d.WWID):
			return fmt.Errorf("disk %s: its serial number or WWID is no text", d.Path)
		case c.Plan != "" && (d.Use != disks.UseSystem || d.Table != ""):
			return fmt.Errorf("disk %s: erased, or a new partition table, with a plan that keeps the data", d.Path)
		case c.Plan == "" && (d.Use == disks.UseSystem || d.Table != "") && !guidForm.MatchString(d.Table):
			return fmt.Errorf("disk %s: no GUID of a partition table", d.Path)
		}
		seen[d.Path] = true
		if d.Use == disks.UseSystem {
			system++
		}
	}
	switch {
	case !text(c.Decision):
		return errors.New("no hash of a decision")
	case c.Plan != "" && !planForm.MatchString(c.Plan):
		return errors.New("no hash of a plan")
	case (c.Plan != "") != (c.Root != "") || !text(c.Root):
		return errors.New("a plan and an old root belong together")
	case c.Plan == "" && len(c.Places) > 0:
		return errors.New("places to format without a plan")
	case slices.ContainsFunc(c.Places, func(i disks.Identity) bool {
		return i.Kind == "" || i.Value == "" || !text(i.Kind) || !text(i.Value)
	}):
		return errors.New("a place to format without an identity")
	case !guidForm.MatchString(c.BootID):
		return errors.New("no id of a boot")
	case system == 0:
		return errors.New("no disk for the system")
	case len(c.Targets) > maxCheckedDisks:
		return fmt.Errorf("%d disks, more than %d", len(c.Targets), maxCheckedDisks)
	}
	return nil
}

// Written is what the installation with this checkpoint writes to, for the
// Half of another one with the same decision: a program keeps it from the
// record before the installer starts on, and passes it on once
// MayHaveWritten says that the disks may have been written. It is nil
// without a decision, before CheckDisks passed, and once the installer is
// done.
func (cp *Checkpoint) Written() *disks.Written {
	if cp.Disks == nil {
		return nil
	}
	w := &disks.Written{Disks: []disks.DiskRef{}, Tables: []string{}, Places: slices.Clone(cp.Disks.Places)}
	for _, d := range cp.Disks.Targets {
		kind := d.SerialKind
		if kind == "" {
			kind = serialKind(d.Path)
		}
		w.Disks = append(w.Disks, disks.Target{Path: d.Path, Serial: d.Serial, SerialKind: kind, WWID: d.WWID, Size: d.Size}.Ref(d.Use))
		if d.Table != "" {
			w.Tables = append(w.Tables, d.Table)
		}
	}
	return w
}

// checkDecision checks what belongs to a decision about the disks.
func (in *Installation) checkDecision() error {
	d := in.Disks
	switch {
	case d == nil && in.Half != nil:
		return errors.New("install: Half belongs to a decision about the disks (Disks)")
	case d == nil:
		return nil
	case len(in.Spec.Disks) > 0:
		return errors.New("install: the specification names disks (Spec.Disks), and so does the decision (Disks): leave those of the specification out")
	case d.Way != disks.WayErase && d.Way != disks.WayDisks && d.Way != disks.WayKeep:
		return fmt.Errorf("%w: a decision of the way %q; this version erases everything (%s), or disk by disk (%s), or replaces the old system alone (%s)", ErrNotCovered, clip(d.Way, maxField), disks.WayErase, disks.WayDisks, disks.WayKeep)
	}
	if err := d.Validate(); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	if in.keeps() {
		return in.checkKeep()
	}
	return nil
}

// provedOnly says whether only a proved host key of UMP's rescue system
// counts (RequireProvedImage), and detachedOnly whether the installer runs
// detached only (DetachedOnly): both hold with a decision about the disks.
func (in *Installation) provedOnly() bool   { return in.RequireProvedImage || in.Disks != nil }
func (in *Installation) detachedOnly() bool { return in.DetachedOnly || in.Disks != nil }

// holds is the name of such a field for an error: it holds because the
// caller set it, or because of the decision.
func holds(field string, set bool) string {
	if set {
		return field
	}
	return field + " (it holds with a decision about the disks)"
}

// CheckDisks looks at the server's disks in UMP's rescue system, whose host
// key is pinned, and compares them with the decision
// (Installation.Disks). It writes nothing and may run again. When nothing
// would be lost but what the decision lists, the checkpoint keeps which
// disks the installer may write to (Checkpoint.Disks); else the step fails
// with DisksChanged, and the server stays in UMP's rescue system.
// Installation.Surveyed gets the look either way. Talos takes one disk, or two
// with TalosMirror: with the way erase that is the one that the
// specification's layout names, and the others are erased and not used.
//
// With a decision of the way keep the installer is fetched then, and makes
// its plan, which takes 3 minutes at most and writes nothing to a disk; it
// brings arrays and volume groups up, so a server with closed ones is looked
// at once more. Installation.Planned gets the plan. The step fails with
// DisksChanged where the plan has anything that the decision does not say,
// and with ErrRefused where the installer makes none; else the checkpoint
// keeps the plan's hash (CheckedDisks.Plan). Next: RunInstaller.
func CheckDisks(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepCheckDisks
	if err := in.begin(cp, step); err != nil {
		return err
	}
	switch {
	case in.Disks == nil:
		return fmt.Errorf("%w: it is at step %s, and the Installation has no decision about the disks (Disks)", ErrCheckpoint, step)
	case cp.HostKeys.Image == "":
		return fmt.Errorf("%w: it has no host key of UMP's rescue system", ErrCheckpoint)
	}
	c, err := in.dialPinned(ctx, cp.Address, sshPort, "root", cp.HostKeys.Image)
	if err != nil {
		return fmt.Errorf("UMP's rescue system on %s does not let the installation in: %w", cp.Address, err)
	}
	defer c.Close()
	if err := in.checkProved(cp, c); err != nil {
		return err
	}
	if err := in.checkDisks(ctx, c, cp, step); err != nil {
		return err
	}
	return in.next(ctx, cp, StepRunInstaller)
}

// checkDisks is CheckDisks over a connection; it records nothing.
func (in *Installation) checkDisks(ctx context.Context, c *Client, cp *Checkpoint, step Step) error {
	name := in.Machine.Name
	in.say(step, "Looking at the disks of %s: nothing is written.", name)
	half := in.half(cp)
	s, targets, err := in.compareDisks(ctx, c, half)
	if err != nil {
		return err
	}
	if !guidForm.MatchString(s.Boot) {
		return fmt.Errorf("UMP's rescue system on %s does not say which boot it is", cp.Address)
	}
	out := &CheckedDisks{Decision: in.Disks.Hash(), BootID: s.Boot}
	if in.keeps() {
		return in.checkPlan(ctx, c, cp, step, out, s, targets, half)
	}
	if err := in.shareOut(targets); err != nil {
		return err
	}
	var system, erased []string
	first := ""
	if in.TalosMirror {
		// the array gets the GUID of the first disk, as the installer has it
		first = targets.System[0].Key
	}
	tables := earlierTables(s, half, first)
	for _, t := range targets.System {
		d := checkedDisk(t, disks.UseSystem)
		if d.Table = tables[t.Key]; d.Table == "" {
			d.Table = newGUID()
		}
		out.Targets, system = append(out.Targets, d), append(system, d.Path)
	}
	for _, t := range targets.Erase {
		out.Targets, erased = append(out.Targets, checkedDisk(t, disks.UseErase)), append(erased, t.Path)
	}
	cp.Disks = out
	fitDisks(cp)
	also := ""
	if len(erased) > 0 {
		also = "; erased and not used: " + strings.Join(erased, ", ")
	}
	on := strings.Join(system, ", ")
	if in.TalosMirror {
		on = strings.Join(system, " and ") + " as a mirror"
	}
	in.say(step, "The disks of %s are as they were decided about: %s goes on %s%s.", name, in.Spec.OS, on, also)
	return nil
}

// compareDisks looks at the disks and compares them with the decision:
// what it saw, and the disks to write to.
func (in *Installation) compareDisks(ctx context.Context, c *Client, half *disks.Written) (*disks.Survey, *disks.Targets, error) {
	name := in.Machine.Name
	s, err := Survey(ctx, c, disks.Options{Rescue: true})
	if err != nil {
		return nil, nil, fmt.Errorf("what is on the disks of %s could not be compared with what was decided: %w", name, err)
	}
	if in.Surveyed != nil {
		in.Surveyed(s)
	}
	differences := in.Disks.Check(s, half)
	var targets *disks.Targets
	if len(differences) == 0 {
		targets, differences = in.Disks.Targets(s, half)
	}
	if len(differences) > 0 {
		return nil, nil, &DisksChanged{Server: name, Differences: differences, Survey: s}
	}
	return s, targets, nil
}

// checkPlan is checkDisks from the look on, for the way keep: the
// installer's plan is compared with the decision as well.
func (in *Installation) checkPlan(ctx context.Context, c *Client, cp *Checkpoint, step Step, out *CheckedDisks, s *disks.Survey, targets *disks.Targets, half *disks.Written) error {
	name := in.Machine.Name
	old, ok := in.Disks.Replaced(s, half)
	if !ok {
		return fmt.Errorf("the old root of %s was not found", name)
	}
	plan, err := in.plan(ctx, c, step, old.Root)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(s.Things, func(t disks.Thing) bool { return t.Inactive }) {
		// what is in them could not be seen before the installer brought
		// them up
		if s, targets, err = in.compareDisks(ctx, c, half); err != nil {
			return err
		}
		if s.Boot != out.BootID {
			return fmt.Errorf("UMP's rescue system on %s started again while its disks were looked at", cp.Address)
		}
	}
	if differences := in.Disks.Covers(s, plan); len(differences) > 0 {
		return &DisksChanged{Server: name, Differences: differences, Survey: s}
	}
	now, ok := in.Disks.Replaced(s, half)
	if !ok {
		return fmt.Errorf("the old root of %s was not found", name)
	}
	out.Plan, out.Root, out.Places = plan.Hash, old.Root, now.Places
	for _, t := range targets.System {
		out.Targets = append(out.Targets, checkedDisk(t, disks.UseSystem))
	}
	cp.Disks = out
	fitDisks(cp)
	in.say(step, "The installer's plan for %s is what was decided: it %s, and the rest stays (plan %s).", name, formats(in.Disks), plan.Hash[:12])
	return nil
}

// checkedDisk is the target as a checkpoint keeps it, without a table.
func checkedDisk(t disks.Target, use string) CheckedDisk {
	d := CheckedDisk{Path: t.Path, Use: use, Serial: t.Serial, WWID: t.WWID, Size: t.Size}
	if t.Serial != "" && t.SerialKind != serialKind(t.Path) {
		d.SerialKind = t.SerialKind
	}
	return d
}

// earlierTables are the partition tables that an earlier attempt made, by
// the key of their disk: their GUIDs are given again, so that the disks
// are known again should this attempt end before it makes new tables. An
// attempt at a mirror gave its array the GUID in place of the disk. Each is
// given once, and the disk with the key first, if any, is asked first.
func earlierTables(s *disks.Survey, half *disks.Written, first string) map[string]string {
	tables, given := map[string]string{}, map[string]bool{}
	if half == nil {
		return tables
	}
	// the arrays that whole disks are a part of, by the key of the disk
	arrays := map[string]string{}
	for _, t := range s.Things {
		if t.Kind != disks.KindWholeDisk || t.Holds != "linux_raid_member" {
			continue
		}
		for _, i := range t.Contents {
			for _, k := range t.On {
				if i.Kind == disks.IDArray {
					arrays[k] = i.Value
				}
			}
		}
	}
	find := func(d disks.Disk) {
		for _, g := range half.Tables {
			g = strings.ToLower(g)
			made := g == strings.ToLower(d.Table) || arrays[d.Key] != "" && strings.ReplaceAll(g, "-", "") == arrays[d.Key]
			if made && guidForm.MatchString(g) && !given[g] {
				tables[d.Key], given[g] = g, true
				return
			}
		}
	}
	for _, only := range []bool{true, false} {
		for _, d := range s.Disks {
			if (d.Key == first) == only {
				find(d)
			}
		}
	}
	return tables
}

// half is what earlier attempts left: what the caller says, and what this
// checkpoint's own installer wrote, once one may have written: until then
// its disks are those that it was to write to, and nothing on them is
// anybody's leftover.
func (in *Installation) half(cp *Checkpoint) *disks.Written {
	var own *disks.Written
	if cp.Wrote {
		own = cp.Written()
	}
	var out disks.Written
	for _, w := range []*disks.Written{in.Half, own} {
		if w == nil {
			continue
		}
		// a disk that both name is listed once: of disks without a serial
		// number only so many are taken for the attempt's as it has of a size
		rest := slices.Clone(out.Disks)
		for _, d := range w.Disks {
			same := func(o disks.DiskRef) bool { return o.Size == d.Size && slices.Equal(o.IDs, d.IDs) }
			if i := slices.IndexFunc(rest, same); i >= 0 {
				rest = slices.Delete(rest, i, i+1)
			} else {
				out.Disks = append(out.Disks, d)
			}
		}
		out.Tables = append(out.Tables, w.Tables...)
		out.Places = append(out.Places, w.Places...)
	}
	if len(out.Disks) == 0 {
		return nil
	}
	return &out
}

// roomForRun is what a checkpoint grows by while the installer runs
// (InstallerRun).
const roomForRun = 256

// fitDisks keeps the checkpoint within MaxCheckpointSize: the WWIDs of the
// disks that have a serial number are dropped, the last disk's first, while
// it is larger.
func fitDisks(cp *Checkpoint) {
	targets := cp.Disks.Targets
	for i := len(targets) - 1; i >= 0; i-- {
		if data, err := json.Marshal(cp); err == nil && len(data) <= MaxCheckpointSize-roomForRun {
			return
		}
		if targets[i].Serial != "" {
			targets[i].WWID = ""
		}
	}
}

// newGUID makes a random GUID (version 4) for a partition table.
func newGUID() string {
	var b [16]byte
	rand.Read(b[:]) // it never fails: crypto/rand ends the program instead
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// fill puts the disks into the specification: those for the new system,
// those to be erased, what each has to be, and the GUIDs of the new
// tables.
func (c *CheckedDisks) fill(spec *profile.Spec) {
	spec.Disks, spec.Erase = nil, nil
	spec.Expect = &profile.ExpectSpec{BootID: c.BootID, Disks: []profile.ExpectedDisk{}}
	spec.TableGUIDs = map[string]string{}
	for _, d := range c.Targets {
		spec.Expect.Disks = append(spec.Expect.Disks, profile.ExpectedDisk{Path: d.Path, Size: d.Size, Serial: d.Serial, WWID: d.WWID})
		if d.Use == disks.UseErase {
			spec.Erase = append(spec.Erase, d.Path)
			continue
		}
		spec.Disks = append(spec.Disks, d.Path)
		spec.TableGUIDs[d.Path] = d.Table
	}
}
