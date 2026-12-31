// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/provider"
)

// Step names a step of the installation, as a checkpoint records it.
type Step string

// The steps, in the order they run.
const (
	// StepEnterProviderRescue arms the provider's rescue system with the
	// installation's keys, resets the server into it and waits until it
	// lets the installation in.
	StepEnterProviderRescue Step = "enter-provider-rescue"
	// StepLoadImage loads UMP's rescue image on the system the server
	// runs (the provider's rescue system, or the running system) and
	// jumps into it with kexec.
	StepLoadImage Step = "load-image"
	// StepWaitImage waits until UMP's rescue system answers and says its
	// version.
	StepWaitImage Step = "wait-image"
	// StepCheckDisks looks at the disks in UMP's rescue system and
	// compares them with the decision about them; only with a decision
	// (Installation.Disks).
	StepCheckDisks Step = "check-disks"
	// StepRunInstaller runs the installer in UMP's rescue system with
	// the specification: the disks are erased (those of the decision, with
	// Installation.Disks) and the new system is written. With a decision
	// of the way keep no disk is erased: only what it gives up is
	// formatted.
	StepRunInstaller Step = "run-installer"
	// StepBootFromDisks tells the provider to start the server from its
	// disks: its rescue system is disarmed where it is still armed.
	StepBootFromDisks Step = "boot-from-disks"
	// StepReboot reboots the server into the new system.
	StepReboot Step = "reboot"
	// StepVerify waits until the new system lets its administrator in
	// and reads what it runs.
	StepVerify Step = "verify"
	// StepDone: the installation is over; for a RescueEntry, the server
	// left its rescue system (LeaveRescue).
	StepDone Step = "done"
	// StepInRescue: a RescueEntry is in the provider's rescue system
	// (EnterRescue), with its host key pinned; it is not one of the
	// installation's steps.
	StepInRescue Step = "in-rescue"
)

// StepWipe names the wipe of the server's disks (Wipe) in Progress. It
// is no step a checkpoint stands at: the wipe runs at StepInRescue, and
// Checkpoint.Wipe records it.
const StepWipe Step = "wipe"

// StepErase names the erase of disks (Erase) in Progress, as StepWipe does
// the wipe.
const StepErase Step = "erase"

// steps are the steps in order, and in-rescue.
var steps = []Step{StepEnterProviderRescue, StepLoadImage, StepWaitImage, StepCheckDisks, StepRunInstaller, StepBootFromDisks, StepReboot, StepVerify, StepDone, StepInRescue}

// Valid reports whether s is one of the steps.
func (s Step) Valid() bool { return slices.Contains(steps, s) }

// upToInstaller says whether the installer is still to run at s, or runs.
func (s Step) upToInstaller() bool {
	return slices.Contains([]Step{StepEnterProviderRescue, StepLoadImage, StepWaitImage, StepCheckDisks, StepRunInstaller}, s)
}

// Ways into UMP's rescue system (Checkpoint.Way).
const (
	// WayProvider: through the provider's rescue system
	// (EnterProviderRescue).
	WayProvider = "provider"
	// WayDirect: from the system the server runs, which lets the
	// installation in (FromRunningSystem).
	WayDirect = "direct"
)

// The phases of StepEnterProviderRescue (Checkpoint.Phase).
const (
	// PhaseArm: the provider's rescue system is being armed.
	PhaseArm = "arm"
	// PhaseShutdown: the system that the server runs is being shut down
	// (only with a decision of the way keep). It comes after the arm, and
	// before it at a provider that reboots the server as it arms.
	PhaseShutdown = "shutdown"
	// PhaseReset: the server is being reset into it.
	PhaseReset = "reset"
	// PhaseWait: the reset went out; the rescue system is awaited.
	PhaseWait = "wait"
)

// The formats of the checkpoints this version writes; ParseCheckpoint
// reads these only.
const (
	CheckpointFormat = 1
	// CheckpointFormatDisks is the format of an installation with a
	// decision about the disks (Installation.Disks) until its installer is
	// done. It is the same JSON: a version that does not know such a
	// decision refuses the checkpoint by it, since its installer would erase
	// every disk.
	CheckpointFormatDisks = 2
	// CheckpointFormatTalos is the format of an installation of Talos, at
	// every step: a version that does not know it would wait for a login
	// that Talos does not have.
	CheckpointFormatTalos = 3
)

// MaxCheckpointSize is the most a checkpoint takes marshalled: 12 KiB,
// so that a program's own fields fit beside it in its record. A step
// keeps what it learns within it (host keys of 1 KiB at most, facts of 4
// KiB), and one whose checkpoint would be larger fails before it
// records it.
const MaxCheckpointSize = 12 << 10

// Checkpoint is where an installation stands: the step to run next,
// whether that step's side effect may have happened, and what the steps
// learned that the rest needs. It is plain data, JSON when marshalled:
// a program records it before each side effect (Installation.Record)
// and resumes from the record after a restart. It holds no secret: no
// password, no private key, and of what is on the disks only their own
// serial numbers (Disks, Wipe).
type Checkpoint struct {
	// Format is CheckpointFormat, CheckpointFormatDisks or
	// CheckpointFormatTalos.
	Format int `json:"format"`
	// Server is the server the installation is for (Machine.Ref):
	// a step refuses a checkpoint of another.
	Server string `json:"server"`
	// Step is the step to run next; StepDone at the end, and
	// StepInRescue for a RescueEntry in the provider's rescue system.
	Step Step `json:"step"`
	// Started says that the step's side effect may have happened: the
	// checkpoint was recorded right before it. A step that resumes with
	// Started repeats its side effect only where it can tell that it did
	// not take: the jump and the reboot, while the system they leave
	// still answers with its pinned key; the installer, when none runs.
	// Where it cannot tell (the arm, the reset into the provider's rescue
	// system), it does not repeat it: it waits for what the side effect
	// brings, or fails with ErrLookAtServer, and Restart starts the step
	// over.
	Started bool `json:"started,omitempty"`
	// Phase is where StepEnterProviderRescue stands (PhaseArm,
	// PhaseShutdown, PhaseReset, PhaseWait).
	Phase string `json:"phase,omitempty"`
	// Way is how the server goes into UMP's rescue system: WayProvider
	// or WayDirect.
	Way string `json:"way,omitempty"`
	// Address is where the server answers over SSH, and User who logs in
	// there: the provider's rescue system or the running system, then
	// UMP's rescue system (root) once WaitImage reached it. The new
	// system answers at Address as well, as the specification's
	// administrator.
	Address string `json:"address,omitempty"`
	User    string `json:"user,omitempty"`
	// ImageVersion is the version of UMP's rescue system the server
	// runs, once WaitImage read it.
	ImageVersion string `json:"image_version,omitempty"`
	// ImageWord is the SHA-256, in lower-case hex, of the word LoadImage
	// passed to the entry script: UMP's rescue system shows the word at
	// its first login, which proves that it is the system that was loaded
	// (HostKeys.ImageProved). The word itself is kept nowhere. Empty in a
	// checkpoint of a version before the word.
	ImageWord string `json:"image_word,omitempty"`
	// HostKeys are the host keys the installation pinned on its way.
	HostKeys HostKeys `json:"host_keys,omitzero"`
	// Rescue is the provider's rescue system, once
	// EnterProviderRescue began.
	Rescue *Rescue `json:"rescue,omitempty"`
	// DiskBoot says that the provider was switched to boot the server
	// from its disks, which takes a reboot through the provider
	// (provider.DiskBooter).
	DiskBoot bool `json:"disk_boot,omitempty"`
	// Disks are the disks that the installer may write to, once CheckDisks
	// found that they are as they were decided about (Installation.Disks);
	// RunInstaller sends no others. They stay after a failure (Written), and
	// are dropped once the installer is done.
	Disks *CheckedDisks `json:"disks,omitempty"`
	// Run is the installer's run, once RunInstaller started one.
	Run *InstallerRun `json:"run,omitempty"`
	// Wrote says that the installer wrote to the server's disks, or may
	// have: it said that writing begins (recorded when the line is read),
	// its run ended with another status than 2, or nothing says how far it
	// came (UMP's rescue system no longer has the run, the connection of
	// an attached run broke, or Restart started the step over before the
	// run's end was read). It stays: a later run that stops before
	// it writes makes the disks no better. MayHaveWritten reads it; so
	// does an installer's end with status 2, which is a failure then.
	Wrote bool `json:"wrote,omitempty"`
	// Recorded is what the installer recorded of the new system, once
	// RunInstaller read its record: HostKeys.System is pinned from it
	// where it holds host keys.
	Recorded *Recorded `json:"recorded,omitempty"`
	// Talos is what the installation keeps of the machine configuration of
	// Talos; nil for another system.
	Talos *TalosCheckpoint `json:"talos,omitempty"`
	// System is what the new system said of itself, once Verify reached
	// it.
	System *System `json:"system,omitempty"`
	// Wipe is the wipe of the server's disks in the provider's rescue
	// system, once Wipe began.
	Wipe *DiskWipe `json:"wipe,omitempty"`
}

// MaxWipedDisks is the most disks a wipe takes: Wipe refuses a server
// with more (ErrRefused), and a checkpoint holds no more.
const MaxWipedDisks = iinst.MaxWipeDisks

// The outcomes of a disk's wipe (WipedDisk).
const (
	// SignaturesRemoved: wipefs removed the signatures of the disk and
	// its partitions, and lists none afterwards. SignaturesFailed: it
	// failed, or still lists some.
	SignaturesRemoved = iinst.SignaturesRemoved
	SignaturesFailed  = iinst.SignaturesFailed
	// DiscardDone: blkdiscard discarded the disk's blocks.
	// DiscardUnsupported: the disk takes no discard (a hard disk).
	// DiscardMissing: the rescue system has no blkdiscard. DiscardFailed:
	// blkdiscard failed (reported, no failure of the wipe).
	DiscardDone        = iinst.DiscardDone
	DiscardUnsupported = iinst.DiscardUnsupported
	DiscardMissing     = iinst.DiscardMissing
	DiscardFailed      = iinst.DiscardFailed
)

// DiskWipe is the wipe of the server's disks (Checkpoint.Wipe).
type DiskWipe struct {
	// Started says that the wipe may have changed the disks: it is
	// recorded right before the script runs, and stays after a failure
	// or a lost connection. A refusal (ErrRefused) puts back what was
	// recorded before.
	Started bool `json:"started,omitempty"`
	// Done says that the wipe ended and removed the signatures of every
	// disk.
	Done bool `json:"done,omitempty"`
	// Disks are the disks the wipe reported, in its order (NVMe first,
	// then by name), once it ended: done, or failed with signatures left
	// on some (ErrFailed).
	Disks []WipedDisk `json:"disks,omitempty"`
}

// WipedDisk is a disk the wipe took: its path, its size in bytes, its
// model and serial number as the rescue system's lsblk tells them (empty
// where it tells none, and dropped, the last disk's first, where a
// checkpoint would grow past MaxCheckpointSize), and what came of its
// signatures (SignaturesRemoved, SignaturesFailed) and its discard
// (DiscardDone, DiscardUnsupported, DiscardMissing, DiscardFailed).
type WipedDisk struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	Model      string `json:"model,omitempty"`
	Serial     string `json:"serial,omitempty"`
	Signatures string `json:"signatures"`
	Discard    string `json:"discard"`
}

// InstallerRun is a run of the installer in UMP's rescue system
// (Checkpoint.Run).
type InstallerRun struct {
	// ID names the run, a new one per start.
	ID string `json:"id"`
	// Detached says that the runner of UMP's rescue system runs it
	// (ump-install-run), apart from the SSH session: a step that resumes
	// follows it again. Else it ran attached to the session, as the
	// images published before the runner have it.
	Detached bool `json:"detached,omitempty"`
	// Offset is how much of the run's log the steps read, at the end of
	// a line: a step that resumes reads on from there.
	Offset int64 `json:"offset,omitempty"`
	// Ended says that the run is over (its outcome taken): a later call
	// of RunInstaller starts a new run.
	Ended bool `json:"ended,omitempty"`
	// RecordUnread says that the run ended with exit status 0 and its
	// record of the new system could not be read yet: a step that
	// resumes reads it, and runs the installer no more.
	RecordUnread bool `json:"record_unread,omitempty"`
}

// Recorded is the installer's record of the new system
// (/etc/ump/install and its SSH host keys), read in UMP's rescue system
// once the installer was done.
type Recorded struct {
	// HostKeys are the new system's host keys in authorized_keys form,
	// one per type: Ed25519, ECDSA, RSA, in that order. The first is
	// pinned as HostKeys.System. Empty: the installer recorded none, and
	// Verify leaves it to SystemHostKey where set, else takes the first
	// key that lets the administrator in.
	HostKeys []string `json:"host_keys,omitempty"`
	// Facts are the record's /etc/ump/install, by key, kept as
	// System.Facts are; Verify's System.Facts replace them.
	Facts map[string]string `json:"facts,omitempty"`
}

// HostKeys are host keys in authorized_keys form ("ssh-ed25519
// AAAA..."), one per system the installation met: a later step refuses
// a server that shows another key, and one that shows the key of a
// system that should be gone is taken for that system.
type HostKeys struct {
	// Running is the key of the system the server ran before.
	Running string `json:"running,omitempty"`
	// Rescue is the key of the provider's rescue system.
	Rescue string `json:"rescue,omitempty"`
	// Image is the key of UMP's rescue system. ImageProved says that the
	// system that showed it has the word it was loaded with
	// (Checkpoint.ImageWord); else the key is the first that answered, or
	// the one ImageHostKey accepted.
	Image       string `json:"image,omitempty"`
	ImageProved bool   `json:"image_proved,omitempty"`
	// System is the key of the new system.
	System string `json:"system,omitempty"`
}

// Rescue is what the provider said when it armed its rescue system.
type Rescue struct {
	// HostKeyFingerprints are the host keys of the rescue system as the
	// provider reported them; none when it reports none.
	HostKeyFingerprints []provider.HostKeyFingerprint `json:"host_key_fingerprints,omitempty"`
	// RegisteredKeys are the keys the arm registered at the account
	// (RescueInfo.RegisteredKeys), for the caller to remove once the
	// installation is over (provider.KeyRemover).
	RegisteredKeys []string `json:"registered_keys,omitempty"`
	// WasUp says that the server answered over SSH before the reset.
	WasUp bool `json:"was_up,omitempty"`
	// Halted says that the system that the server ran took the command to
	// shut down: the command ended well, or its SSH port refused
	// connections after it. Without it a server that does not answer does
	// not count as down.
	Halted bool `json:"halted,omitempty"`
	// Down says that the system that the server ran was shut down for this
	// entry, or that there was none to shut down (PhaseShutdown): until
	// somebody starts the server again, it runs nothing. A later call looks
	// again before its provider restarts it.
	Down bool `json:"down,omitempty"`
	// Armed says that this checkpoint's arm may have gone out and was not
	// disarmed since: the record before the arm sets it, an arm the
	// provider refused and a disarm clear it. LeaveRescue disarms only
	// then, and an entry that finds such an arm replaces it, since it is
	// its own.
	Armed bool `json:"armed,omitempty"`
	// EarlierHostKeys are the SHA-256 fingerprints of the host keys that the
	// server showed before HostKeys.Running, and of those that
	// RunningHostKey refused; 8 at most. After the reset a system that shows
	// one is not taken for the rescue system: it ran before, and may have
	// started again.
	EarlierHostKeys []string `json:"earlier_host_keys,omitempty"`
}

// System is what the new system says of itself.
type System struct {
	// Name is its PRETTY_NAME (os-release), Root the device of its root
	// file system, and Admin the user Verify logged in as. Talos lets nobody
	// in: its Name is of the installer's record, and Root and Admin are
	// empty.
	Name  string `json:"name"`
	Root  string `json:"root,omitempty"`
	Admin string `json:"admin"`
	// Facts are the installer's record, /etc/ump/install, by key
	// (image_version, image_kernel, interfaces, ...).
	Facts map[string]string `json:"facts,omitempty"`
	// Unconfirmed says why nobody could ask the new system, where the
	// installation ended without an answer (AcceptUnconfirmed); empty for
	// one that answered, also to a later Verify.
	Unconfirmed string `json:"unconfirmed,omitempty"`
}

// ErrCheckpoint is matched (errors.Is) by the error of a step given a
// checkpoint that does not fit: another server's, another step's, or one
// that cannot be read.
var ErrCheckpoint = errors.New("the checkpoint does not fit")

// ParseCheckpoint reads a checkpoint from its JSON and checks it
// (Validate).
func ParseCheckpoint(data []byte) (Checkpoint, error) {
	var cp Checkpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return Checkpoint{}, fmt.Errorf("%w: %v", ErrCheckpoint, err)
	}
	return cp, cp.Validate()
}

// Validate checks a checkpoint: its format, its step, its phase, its
// way, that its host keys are keys and its word's hash is one, its
// checked disks, its installer's run, what it keeps of Talos, and its wipe
// (MaxWipedDisks at most, each disk once, with a path under /dev and
// outcomes it knows).
func (cp Checkpoint) Validate() error {
	switch {
	case cp.Format != CheckpointFormat && cp.Format != CheckpointFormatDisks && cp.Format != CheckpointFormatTalos:
		return fmt.Errorf("%w: format %d, this version reads the formats %d, %d and %d", ErrCheckpoint, cp.Format, CheckpointFormat, CheckpointFormatDisks, CheckpointFormatTalos)
	case cp.Server == "":
		return fmt.Errorf("%w: it names no server", ErrCheckpoint)
	case !cp.Step.Valid():
		return fmt.Errorf("%w: unknown step %q", ErrCheckpoint, cp.Step)
	case cp.Format == CheckpointFormatDisks && !cp.Step.upToInstaller():
		return fmt.Errorf("%w: format %d does not go with step %s", ErrCheckpoint, cp.Format, cp.Step)
	case (cp.Format == CheckpointFormatTalos) != (cp.Talos != nil):
		return fmt.Errorf("%w: format %d and what is kept of Talos belong together", ErrCheckpoint, CheckpointFormatTalos)
	case !slices.Contains([]string{"", PhaseArm, PhaseShutdown, PhaseReset, PhaseWait}, cp.Phase):
		return fmt.Errorf("%w: unknown phase %q", ErrCheckpoint, cp.Phase)
	case cp.Phase != "" && cp.Step != StepEnterProviderRescue:
		return fmt.Errorf("%w: phase %s belongs to step %s, not %s", ErrCheckpoint, cp.Phase, StepEnterProviderRescue, cp.Step)
	case !slices.Contains([]string{"", WayProvider, WayDirect}, cp.Way):
		return fmt.Errorf("%w: unknown way %q", ErrCheckpoint, cp.Way)
	case cp.ImageWord != "" && !iinst.IsWordHash(cp.ImageWord):
		// not shown: a program that kept the word itself here would find it
		// in its errors
		return fmt.Errorf("%w: image_word is no SHA-256 in lower-case hex", ErrCheckpoint)
	}
	for name, k := range map[string]string{"running": cp.HostKeys.Running, "rescue": cp.HostKeys.Rescue, "image": cp.HostKeys.Image, "system": cp.HostKeys.System} {
		if k == "" {
			continue
		}
		if _, err := parseHostKey(k); err != nil {
			return fmt.Errorf("%w: host key %s: %v", ErrCheckpoint, name, err)
		}
	}
	if cp.Disks != nil {
		if err := cp.Disks.validate(); err != nil {
			return fmt.Errorf("%w: checked disks: %v", ErrCheckpoint, err)
		}
	}
	if r := cp.Run; r != nil {
		// the ID goes into a command on the server
		if !iinst.RunID(r.ID) {
			return fmt.Errorf("%w: run %q: letters, digits, dots, hyphens and underscores only", ErrCheckpoint, r.ID)
		}
		if r.Offset < 0 {
			return fmt.Errorf("%w: run %s: offset %d", ErrCheckpoint, r.ID, r.Offset)
		}
	}
	if cp.Recorded != nil {
		for i, k := range cp.Recorded.HostKeys {
			if _, err := parseHostKey(k); err != nil {
				return fmt.Errorf("%w: recorded host key %d: %v", ErrCheckpoint, i+1, err)
			}
		}
	}
	if cp.Talos != nil {
		// (LeaveRescue ends an installation before its installer ran)
		if err := cp.Talos.validate(cp.installed() && cp.Step != StepDone); err != nil {
			return fmt.Errorf("%w: talos: %v", ErrCheckpoint, err)
		}
	}
	if w := cp.Wipe; w != nil {
		switch {
		case w.Done && !w.Started:
			return fmt.Errorf("%w: a wipe done that never started", ErrCheckpoint)
		case len(w.Disks) > MaxWipedDisks:
			return fmt.Errorf("%w: a wipe of %d disks, more than %d", ErrCheckpoint, len(w.Disks), MaxWipedDisks)
		}
		seen := map[string]bool{}
		for _, d := range w.Disks {
			if err := d.disk().Check(); err != nil {
				return fmt.Errorf("%w: wipe: %v", ErrCheckpoint, err)
			}
			if seen[d.Path] {
				return fmt.Errorf("%w: wipe: disk %s twice", ErrCheckpoint, d.Path)
			}
			seen[d.Path] = true
		}
	}
	return nil
}

// disk is the disk as internal/install checks it.
func (d WipedDisk) disk() iinst.WipeDisk {
	return iinst.WipeDisk{Path: d.Path, Size: d.Size, Model: d.Model, Serial: d.Serial, Signatures: d.Signatures, Discard: d.Discard}
}

// Restart starts the checkpoint's step over: its side effect is taken
// not to have happened. Call it only when you know that it did not, or
// that it may run again (a reset that the provider refused, a server
// that a person reset by hand meanwhile). What was written stays written:
// Wrote is left as it is, and set where the installer was started and
// nobody read its end, since it may have written meanwhile.
func (cp *Checkpoint) Restart() {
	if cp.Step == StepRunInstaller && cp.Started {
		cp.Wrote = true
	}
	cp.Started = false
	cp.Phase = ""
}

// to moves the checkpoint to a step, which did not start.
func (cp *Checkpoint) to(step Step) {
	cp.Step, cp.Started, cp.Phase = step, false, ""
	if !step.upToInstaller() && cp.Format == CheckpointFormatDisks {
		cp.Format = CheckpointFormat
	}
}

// decided keeps the checkpoint of an installation with a decision about the
// disks from going on without one, up to the installer: it would erase
// every disk. A run that is done erases nothing more.
func (cp *Checkpoint) decided(with bool) error {
	switch {
	case !cp.Step.upToInstaller():
	case with && cp.Format != CheckpointFormatTalos: // (Talos needs one: Check)
		cp.Format = CheckpointFormatDisks
	case cp.Format == CheckpointFormatDisks && !cp.recordOnly():
		return fmt.Errorf("%w: it is of an installation with a decision about the disks, and the Installation has none (Disks)", ErrCheckpoint)
	}
	return nil
}

// recordOnly says that the installer is done and only its record is still
// to be read.
func (cp *Checkpoint) recordOnly() bool {
	return cp.Step == StepRunInstaller && cp.Started && cp.Run != nil && cp.Run.RecordUnread
}

// hostKeyLine renders a host key as a checkpoint keeps it.
func hostKeyLine(key ssh.PublicKey) string {
	if key == nil {
		return ""
	}
	line := ssh.MarshalAuthorizedKey(key)
	return string(line[:len(line)-1])
}

// parseHostKey reads a host key as a checkpoint keeps it.
func parseHostKey(line string) (ssh.PublicKey, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	return key, err
}
