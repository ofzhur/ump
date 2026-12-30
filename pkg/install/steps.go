// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	iprov "github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/provider"
)

// The probes the steps send (internal/install, where the fakes find
// them too).
const (
	// directProbe asks the running system on the direct way who logged
	// in, whether sudo asks no password and its kernel, a line each.
	directProbe = iinst.DirectProbe
	// installerRunning ends with 0 when an installer runs on the server.
	installerRunning = iinst.InstallerRunning
)

// rescueProbe asks the system that answers in the place of the provider's
// rescue system who logged in, what it is, its kernel and what its / is
// on, a line each.
var rescueProbe = iinst.RescueProbe

// probeTimeout bounds one try of a wait, a login and the short command
// after it (the probe of a rescue system, the version file, the new
// system's query), and the short commands of a step (whether an
// installer runs, the reboot): a server that lets the installation in
// and never ends the command fails the try, and the wait goes on to its
// end.
var probeTimeout = 30 * time.Second

// clock is the time of the wait for the provider's rescue system
// (awaitRescue). A test in which that wait is to run out has one that is past
// its end once the server was looked at.
var clock = time.Now

// lastTry is the least that a try of a wait gets, however little of the wait
// is left: enough for a login that Dial gives up on, 10 seconds, and for the
// answer after it, so that a server far away or slow to let anybody in answers
// the last try as well as the ones before.
const lastTry = 15 * time.Second

// tryTimeout is how long one try of a wait that ends at deadline may
// take: probeTimeout, or the time left when that is less, lastTry at least.
func tryTimeout(deadline time.Time) time.Duration {
	return min(probeTimeout, max(time.Until(deadline), lastTry))
}

// The bounds of what the installation keeps of what a server says of
// itself, in the checkpoint and the messages.
const (
	// maxField is the longest name of a system or of its root device
	// kept.
	maxField = 256
	// maxFacts is how many facts of /etc/ump/install are kept.
	maxFacts = 64
)

// The systems a step may meet, by the field of HostKeys that holds their
// key.
const (
	sysRunning = "the system the server ran before"
	sysRescue  = "the provider's rescue system"
	sysImage   = "UMP's rescue system"
)

// ErrOldSystem is matched, beside ErrWaited, by the error of Verify when
// the installation is done and the server answers with the host key of the
// system it ran before: an old system on a disk that was left alone may
// start before the new one. Somebody chooses the disk that the server
// starts from, at its provider or in its firmware.
var ErrOldSystem = errors.New("the server started the system it ran before")

// EnterProviderRescue brings the server into the provider's rescue
// system: it arms the rescue system with the installation's keys (Keys
// and the Signers' public halves), resets the server through the
// provider, waits until the system that ran before is gone and the
// rescue system lets the installation in as root, and pins the rescue
// system's host key. The host key is checked against the fingerprints
// the provider reported (provider.HostKeyCallback), else with
// RescueHostKey; a provider that reports none is refused before the arm
// when there is no RescueHostKey (ErrNoHostKey). Before the key is pinned
// the system that shows it is asked what its / is on. One that runs from a
// disk is the server's own, not the rescue system: its key is not pinned,
// nothing is changed there, and at the end of Waits.Rescue the step fails
// with ErrWaited, ErrLookAtServer and ErrOwnSystem, also where the later
// tries only failed, or it could not tell any more. A provider that runs its
// rescue system from a disk says so (provider.DiskRescue). Any other system
// that cannot tell is taken, with a warning in Progress where the provider
// did not report its key. The checkpoint is recorded before the arm and
// before the reset; a step that resumes after the record before the reset
// does not reset again, and one that resumes after the record before the arm
// and finds the rescue system armed does not arm it again (the arm may have
// rebooted the server): it fails, and Checkpoint.Restart arms afresh. With a
// decision about the disks, the storage is asked first whether its installer
// is new enough (CheckStorage). With one of the way keep, the system that the
// server runs is shut down between the arm and the reset (PhaseShutdown):
// RunningUser logs in there, with the host key read before the arm pinned,
// or the one shown at the login where none was read. Where it lets nobody
// in, or is not down after Waits.Shutdown, the step fails with ErrRefused,
// the rescue system is disarmed, and the server is not reset.
// Next: LoadImage.
func EnterProviderRescue(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepEnterProviderRescue
	if err := in.begin(cp, step); err != nil {
		return err
	}
	if cp.Way != WayProvider {
		return fmt.Errorf("%w: the way is %q, not %s", ErrCheckpoint, cp.Way, WayProvider)
	}
	if in.Disks != nil && !cp.Started && cp.Phase == "" {
		if err := in.CheckStorage(ctx); err != nil {
			return err
		}
	}
	return in.RescueEntry().enter(ctx, cp, StepLoadImage)
}

// probe logs in to addr as user with the host key check and runs
// command there, the whole bounded as one try of a wait that ends at
// deadline (tryTimeout): what the command wrote, its status and the
// host key the server showed, which is nil when the login failed; err is
// the login's or the command's. last learns of the system from it.
func (in *Installation) probe(ctx context.Context, deadline time.Time, addr, user string, check ssh.HostKeyCallback, algorithms []string, command string, last *lastAnswer) (string, int, ssh.PublicKey, error) {
	return in.RescueEntry().probe(ctx, deadline, addr, user, check, algorithms, command, last)
}

// reach logs in to the system pinned at line, at addr and port, when a
// step resumes after its record and before UMP's rescue system is
// rebooted, and says whether that system is gone:
// it shows another host key, or nothing answers there for w.Down. A
// failure that may pass (a login that timed out, a network that failed)
// is tried again for that long, so that the step takes its side effect
// for done only on a definite answer. A system that shows its key and
// refuses the login is not gone.
func (in *Installation) reach(ctx context.Context, addr string, port int, user, line string, w Waits) (c *Client, gone bool, err error) {
	deadline := time.Now().Add(w.Down)
	for {
		c, err := in.dialPinned(ctx, addr, port, user, line)
		switch {
		case err == nil:
			return c, false, nil
		case ctx.Err() != nil:
			return nil, false, ctx.Err()
		case errors.Is(err, errOtherHostKey):
			return nil, true, err
		case errors.Is(err, ErrAuth):
			return nil, false, err
		case time.Now().After(deadline):
			return nil, true, err
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return nil, false, err
		}
	}
}

// LoadImage loads UMP's rescue image on the system the server runs now
// (the provider's rescue system, or the running system on the direct
// way), as the checkpoint's user with its host key pinned: the entry
// script, fetched from the image's base URL, downloads the image, checks
// it and the machine's memory, carries the network configuration, the
// hostname and the installation's keys over and jumps into it with kexec
// (through sudo for a user that is not root). On the provider's way the
// system is asked first whether it runs from a disk: it is the server's own
// one then, whatever key was pinned, and the image is not loaded there
// (ErrLookAtServer, ErrOwnSystem). Where it does not say, the step fails
// before it changes anything, and may run again (ErrNoAnswer). On the direct
// way the running system is asked first whether the user is root, or has a
// sudo that asks no password, and whether it runs FreeBSD, from which no
// kexec leads: it is refused before anything is changed when it cannot
// jump. The checkpoint is recorded before the script runs; a step that
// resumes after that record takes the jump for done once the system is
// gone (it shows another host key, or nothing answers for Waits.Down), and
// runs the script again while it still lets the installation in. Each run
// of the script passes a new random word on to the kernel command line of
// UMP's rescue system, and the checkpoint keeps its SHA-256
// (Checkpoint.ImageWord): WaitImage knows the system by it. A machine with
// too little memory for the image is refused by the script before the jump
// (ErrNoMemory). On the direct way and with a decision about the disks,
// the storage is asked first whether its installer is new enough
// (CheckStorage). Next: WaitImage.
func LoadImage(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepLoadImage
	if err := in.begin(cp, step); err != nil {
		return err
	}
	current := cp.HostKeys.Rescue
	if cp.Way == WayDirect {
		if err := in.keepsDirect(); err != nil {
			return err
		}
		current = cp.HostKeys.Running
	}
	if current == "" {
		return fmt.Errorf("%w: it has no host key of the system on %s to load the image from", ErrCheckpoint, cp.Address)
	}
	if in.Disks != nil && cp.Way == WayDirect && !cp.Started {
		if err := in.CheckStorage(ctx); err != nil {
			return err
		}
	}
	port := in.loadPort(cp)
	var c *Client
	var err error
	if cp.Started {
		var gone bool
		c, gone, err = in.reach(ctx, cp.Address, port, cp.User, current, in.Waits.withDefaults())
		if gone {
			in.say(step, "The system on %s is gone: the jump of an earlier run went out; waiting for UMP's rescue system.", cp.Address)
			return in.next(ctx, cp, StepWaitImage)
		}
	} else {
		c, err = in.dialPinned(ctx, cp.Address, port, cp.User, current)
	}
	if err != nil {
		return fmt.Errorf("the system on %s does not let the installation in as %s: %w", cp.Address, cp.User, err)
	}
	defer c.Close()
	may := in.isRescue
	if cp.Way == WayDirect {
		may = in.canJump
	}
	if err := may(ctx, c, cp); err != nil {
		return err
	}
	script, image := in.imageURLs()
	word := iinst.NewWord()
	cp.ImageWord = iinst.WordHash(word)
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	in.say(step, "Loading UMP's rescue image from %s on %s.", image, in.Machine.Name)
	lw := in.lines(step)
	// the command's two streams are written at the same time, and each
	// has a filter of its own
	stdout, stderr := iinst.NewWordFilter(lw, word), iinst.NewWordFilter(lw, word)
	command := iinst.EntryScriptCommand(script, image, iinst.RescueHostname(in.Machine.Name), in.keys(), iinst.WordCmdline(word), cp.User != "root")
	status, err := c.Run(ctx, command, nil, stdout, stderr)
	if ctx.Err() == nil {
		// (else a Write may still be under way: Client.Run)
		stdout.Flush()
		stderr.Flush()
	}
	lw.flush()
	if err != nil {
		if !errors.Is(err, ErrConnectionLost) {
			return err
		}
		status = 255
	}
	var failed error
	switch lw.entry(status) {
	case iinst.EntryJumped:
		in.say(step, "%s jumps into UMP's rescue system.", in.Machine.Name)
		return in.next(ctx, cp, StepWaitImage)
	case iinst.EntryLost:
		return fmt.Errorf("%w: the connection to %s ended before the rescue image was loaded", ErrConnectionLost, cp.Address)
	case iinst.EntryNoScript:
		failed = fmt.Errorf("%w: %s could not fetch the entry script from %s (exit status %d)%s; the server must reach the image's base URL", ErrFetch, cp.Address, script, status, lw.last())
	case iinst.EntryNoMemory:
		failed = fmt.Errorf("%w: the rescue image does not fit the memory of %s%s; nothing was changed there", ErrNoMemory, cp.Address, lw.reason("stopped before the jump"))
	case iinst.EntryFailed:
		failed = fmt.Errorf("%w: loading the rescue image on %s failed (exit status %d)%s", ErrFailed, cp.Address, status, lw.last())
	default:
		failed = fmt.Errorf("%w: the entry script on %s ended without booting the rescue image", ErrFailed, cp.Address)
	}
	// nothing jumped: the step may run again
	cp.Started = false
	return errors.Join(failed, in.record(ctx, cp))
}

// isRescue asks the system from which the image is to be loaded on the
// provider's way what its / is on: one that runs from a disk is not the
// provider's rescue system (awaitRescue), and the jump would end it with its
// file systems mounted. EnterProviderRescue pins no such system, but a
// checkpoint of an ump before that may hold its key. One that cannot tell is
// taken, as there. Nothing is changed.
func (in *Installation) isRescue(ctx context.Context, c *Client, cp *Checkpoint) error {
	a, err := askRoot(ctx, c)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &worded{fmt.Sprintf("the provider's rescue system on %s did not say what it runs from; nothing was changed: %v. Calling again goes on from here", cp.Address, err), []error{ErrNoAnswer, err}}
	}
	if a.Place != RootOnDisk {
		return nil
	}
	// (a system that ended before the provider's answer runs nothing more
	// over this connection)
	own, asked := in.RescueEntry().ownDisk(ctx)
	switch {
	case own:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case asked != nil:
		return fmt.Errorf("the image was not loaded on %s, and nothing was changed: %w. Calling again goes on from here", cp.Address, newOnDisk(a, asked))
	}
	return fmt.Errorf("%w: the image was not loaded on %s, and nothing was changed: the pinned host key is not that of the provider's rescue system: %w. %s may have started from its disks again: look at it at its provider (its console), then start the installation over from its beginning", ErrLookAtServer, cp.Address, newOnDisk(a, nil), in.Machine.Name)
}

// canJump asks the running system on the direct way whether the jump
// can start there: the user is root, or has a sudo that asks no password
// (the entry script runs through it), and the system is no FreeBSD, from
// which no kexec leads into UMP's rescue system. Nothing is changed.
func (in *Installation) canJump(ctx context.Context, c *Client, cp *Checkpoint) error {
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	out, status, err := c.Output(pctx, directProbe)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("the running system on %s did not say whether the jump can start there: %w", cp.Address, err)
	}
	uid, sudo, kernel := readDirect(out)
	switch {
	case status != 0 || uid == "":
		return fmt.Errorf("the running system on %s did not say whether the jump can start there (exit status %d); nothing was changed", cp.Address, status)
	case kernel == "FreeBSD":
		return fmt.Errorf("the running system on %s is FreeBSD, and no kexec leads from it into UMP's rescue system; nothing was changed (Start goes through the provider's rescue system)", cp.Address)
	case cp.User == "root" && uid != "0":
		return fmt.Errorf("the running system on %s lets the installation in as root, whose uid is %s, not 0; nothing was changed", cp.Address, clip(uid, maxField))
	case cp.User != "root" && !sudo:
		return fmt.Errorf("the running system on %s lets the installation in as %s, who is not root and has no sudo that asks no password; nothing was changed", cp.Address, cp.User)
	}
	return nil
}

// readDirect reads the answer to directProbe: who logged in, whether sudo
// asks no password, and the kernel.
func readDirect(out string) (uid string, sudo bool, kernel string) {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	return strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]) == "sudo", strings.TrimSpace(lines[2])
}

// WaitImage waits until UMP's rescue system answers as root and says its
// version (/etc/ump-rescue-version), and pins its host key: a server
// that shows the key of the system it ran before, or of the provider's
// rescue system, is not there yet. The system that shows the word
// LoadImage passed on is the one that was loaded, and its key is proved
// (HostKeys.ImageProved). One that shows another word is not this
// installation's: its key is not taken, and the wait goes on. One that
// shows no word has the key ImageHostKey accepts, else the first that
// answers, which is believed with a warning in Progress, or refused with
// RequireProvedImage or a decision about the disks (ErrNoHostKey). With
// RescueVersion, a rescue system of another version is refused. When the
// wait runs out and the server still shows the key of the system LoadImage
// loaded from (asked for a key of that key's type, since a system with keys
// of several types shows the one asked for first), the jump did not take:
// the checkpoint goes back to StepLoadImage, so that a resume loads the
// image again.
// Next: RunInstaller; with a decision about the disks, CheckDisks.
func WaitImage(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepWaitImage
	if err := in.begin(cp, step); err != nil {
		return err
	}
	w := in.Waits.withDefaults()
	check, algorithms := in.ImageHostKey, []string(nil)
	if cp.HostKeys.Image != "" {
		check, algorithms = pinned(cp.HostKeys.Image), algorithmsFor(cp.HostKeys.Image)
	}
	check = refusing(map[string]string{sysRunning: cp.HostKeys.Running, sysRescue: cp.HostKeys.Rescue}, cp.Rescue, check)
	// the system LoadImage loaded from
	from, fromLine := sysRescue, cp.HostKeys.Rescue
	if cp.Way == WayDirect {
		from, fromLine = sysRunning, cp.HostKeys.Running
	}
	in.say(step, "Waiting for UMP's rescue system on %s (up to %s).", cp.Address, fmtWait(w.Image))
	start := time.Now()
	deadline := start.Add(w.Image)
	var last lastAnswer
	for {
		out, status, key, err := in.probe(ctx, deadline, cp.Address, "root", check, algorithms, iinst.VersionCommand, &last)
		if key != nil {
			version, word := iinst.ParseVersion(out)
			proof := cp.proof(word)
			switch {
			case err != nil:
				// the command failed: tried again
			case status != 0 || version == "":
				err = last.is(fmt.Errorf("%s answers, but runs no UMP rescue system", cp.Address))
			case proof == imageForeign:
				err = last.is(fmt.Errorf("the system on %s was not loaded by this installation (it shows another word); its host key was not taken", cp.Address))
			case in.RescueVersion != "" && version != in.RescueVersion:
				return fmt.Errorf("UMP's rescue system on %s is version %s, not %s", cp.Address, version, in.RescueVersion)
			case proof == imageSilent && in.ImageHostKey == nil && in.provedOnly():
				return fmt.Errorf("%w: the system on %s shows no word it was loaded with (%s), and %s believes no first host key; nothing was sent there: start the installation over", ErrNoHostKey, cp.Address, cp.unproved(), holds("RequireProvedImage", in.RequireProvedImage))
			default:
				cp.ImageVersion, cp.HostKeys.Image, cp.HostKeys.ImageProved, cp.User = version, hostKeyLine(key), proof == imageProved, "root"
				why := ""
				if proof == imageProved {
					why = ": it has the word it was loaded with"
				}
				in.say(step, "UMP's rescue system on %s is up after %s (ump-rescue %s); its host key %s is pinned%s.", cp.Address, time.Since(start).Round(time.Second), version, ssh.FingerprintSHA256(key), why)
				if proof == imageSilent && in.ImageHostKey == nil {
					in.say(step, "warning: UMP's rescue system on %s shows no word it was loaded with; %s: the first host key is believed.", cp.Address, cp.unproved())
				}
				if in.Disks != nil {
					return in.next(ctx, cp, StepCheckDisks)
				}
				return in.next(ctx, cp, StepRunInstaller)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			// (what it runs now: the next step must not go back on an answer
			// from before a jump that took meanwhile)
			var gs *errGoneSystem
			still := errors.As(err, &gs) && gs.system == from || in.stillShows(ctx, cp.Address, in.loadPort(cp), fromLine)
			err = last.or(err)
			if still {
				// the jump did not take: a resume loads the image again
				cp.Step, cp.Started = StepLoadImage, false
				return errors.Join(fmt.Errorf("%w: UMP's rescue system on %s did not answer within %s, and %s still answers there: the jump did not take; the checkpoint is back at %s, which loads the image again: %w", ErrWaited, cp.Address, fmtWait(w.Image), from, StepLoadImage, err), in.record(ctx, cp))
			}
			return fmt.Errorf("%w: UMP's rescue system on %s did not answer within %s; the machine may need a reset and a look at its console: %w", ErrWaited, cp.Address, fmtWait(w.Image), err)
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
}

// stillShows says whether the server at addr and port shows the host
// key at line when asked for a key of its type. A system with keys of
// several types shows the one asked for first, which may not be the key
// a caller recorded (an ECDSA key read with x/crypto/ssh's default
// order): asked for the recorded key's type, it shows that one.
func (in *Installation) stillShows(ctx context.Context, addr string, port int, line string) bool {
	want, err := parseHostKey(line)
	if err != nil {
		return false
	}
	key := in.scanHostKey(ctx, addr, port, algorithmsFor(line))
	return key != nil && bytes.Equal(key.Marshal(), want.Marshal())
}

// BootFromDisks tells the provider to start the server from its disks
// at its next boot: its rescue system is disarmed where it is still
// armed (provider.Rescue), and a provider that boots its own kernel by
// default is switched to the disks (provider.DiskBooter), which takes a
// reboot through the provider (Checkpoint.DiskBoot). It may run again.
// Next: Reboot.
func BootFromDisks(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepBootFromDisks
	if err := in.begin(cp, step); err != nil {
		return err
	}
	m := in.Machine
	if err := in.started(ctx, cp); err != nil {
		return err
	}
	_, rescue := in.Provider.(provider.Rescue)
	_, diskBooter := in.Provider.(provider.DiskBooter)
	if rescue || diskBooter {
		in.say(step, "Telling the provider to start %s from its disks.", m.Name)
	}
	diskBoot, err := iinst.BootFromDisks(ctx, m, in.Provider, in.Spec.OS+" is installed")
	cp.DiskBoot = diskBoot
	if err != nil {
		return err
	}
	if cp.Rescue != nil && rescue {
		// disarmed where it was still armed
		cp.Rescue.Armed = false
	}
	return in.next(ctx, cp, StepReboot)
}

// Reboot reboots the server from UMP's rescue system into the new
// system: over SSH, or through the provider's reset where the provider
// was switched to boot from the disks or the reboot over SSH failed (or
// did not end within half a minute, or nothing answered for Waits.Down).
// Where the server runs a system on its disks already, it is not rebooted,
// for that one has them mounted: a provider may start it as its rescue system
// is disarmed (OVHcloud's instances), or somebody else. Its host key tells
// (startedFromDisks), within Waits.Down. A provider that was switched to boot
// from the disks reboots the server all the same. The checkpoint is recorded
// right before either reboot; a step that resumes after that record takes the
// reboot for done once UMP's rescue system is gone (the server shows another
// host key, or nothing answers for Waits.Down), and reboots again while it
// still answers with its pinned key, which says that the reboot did not take.
// Next: Verify.
func Reboot(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepReboot
	if err := in.begin(cp, step); err != nil {
		return err
	}
	m := in.Machine
	if cp.Started {
		// an earlier run's reboot may have gone out: it did not take while
		// UMP's rescue system still answers with its key
		gone := cp.HostKeys.Image == ""
		if !gone {
			c, g, err := in.reach(ctx, cp.Address, sshPort, "root", cp.HostKeys.Image, in.Waits.withDefaults())
			if err != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			if c != nil {
				c.Close()
			}
			gone = g
		}
		if gone {
			in.say(step, "UMP's rescue system on %s is gone: the reboot of an earlier run went out.", cp.Address)
			return in.next(ctx, cp, StepVerify)
		}
		in.say(step, "UMP's rescue system on %s still answers: the reboot of an earlier run did not take.", cp.Address)
	}
	in.say(step, "Rebooting %s into %s.", m.Name, in.Spec.OS)
	lead := m.Name + " is installed"
	byProvider := cp.DiskBoot
	if !byProvider {
		rebooted := false
		if cp.HostKeys.Image != "" {
			c, _, err := in.reach(ctx, cp.Address, sshPort, "root", cp.HostKeys.Image, in.Waits.withDefaults())
			switch {
			case c != nil:
				if err := in.started(ctx, cp); err != nil {
					c.Close()
					return err
				}
				// a reboot that does not end within the bound is not taken
				// for one: the provider resets the server
				rctx, cancel := context.WithTimeout(ctx, probeTimeout)
				status, rerr := c.Run(rctx, iinst.RebootCommand, nil, nil, nil)
				cancel()
				c.Close()
				rebooted = rerr == nil && (status == 0 || status == 255) || errors.Is(rerr, ErrConnectionLost)
			case in.startedFromDisks(ctx, cp, err) && ctx.Err() == nil:
				in.say(step, "Another system than UMP's rescue system answers on %s: %s was started already.", cp.Address, m.Name)
				return in.next(ctx, cp, StepVerify)
			}
		}
		if !rebooted {
			if err := ctx.Err(); err != nil {
				return err
			}
			in.say(step, "The reboot over SSH failed; the provider resets %s.", m.Name)
			byProvider = true
		}
	}
	if byProvider {
		pw, ok := in.Provider.(provider.Power)
		if !ok {
			cp.Started = false
			return errors.Join(fmt.Errorf("%s, but could not be rebooted over SSH, and provider type %s cannot reboot it; reboot it yourself", lead, m.Provider), in.record(ctx, cp))
		}
		if err := in.started(ctx, cp); err != nil {
			return err
		}
		if err := pw.Reboot(ctx, m, provider.RebootHard); err != nil && !errors.Is(err, provider.ErrActionAccepted) {
			err = fmt.Errorf("account %s: %s, but the reboot failed: %w", m.Account, lead, err)
			if refused(err) {
				cp.Started = false
				err = errors.Join(err, in.record(ctx, cp))
			}
			return err
		}
	}
	return in.next(ctx, cp, StepVerify)
}

// startedFromDisks says whether the server runs a system on its disks where
// UMP's rescue system does not answer any more, with err: the new system,
// whose host key the installer recorded, or the old one, which started again.
// The provider's rescue system is none: somebody may have reset the server
// into it, and some providers boot it until it is disarmed (OVHcloud's
// dedicated servers). It shows the key that it had, one that the provider
// reported, or one that nobody knows. Where the key of the new system or of
// the old one is not known either, a key that nobody knows is taken for theirs
// only if the disks keep their data. Talos has no SSH: it is known by the
// certificate of its cluster.
func (in *Installation) startedFromDisks(ctx context.Context, cp *Checkpoint, err error) bool {
	if cp.Talos != nil {
		if cas, err := cp.Talos.certificates(); err == nil {
			if a, _ := iinst.TryTalos(ctx, in.dialTalos(cp.Address), cas, time.Now().Add(iinst.TalosTry)); a == iinst.TalosConfirmed {
				return true
			}
		}
	}
	system, running := cp.HostKeys.System, cp.HostKeys.Running
	if !errors.Is(err, errOtherHostKey) && !errors.As(err, new(*ssh.AlgorithmNegotiationError)) {
		// nothing answers there: the old system may on its own port
		return in.runningPort() != sshPort && in.stillShows(ctx, cp.Address, in.runningPort(), running)
	}
	var key ssh.PublicKey
	if system != "" {
		key = in.scanHostKey(ctx, cp.Address, sshPort, algorithmsFor(system))
	}
	if key == nil {
		key = in.scanHostKey(ctx, cp.Address, sshPort, hostKeyPreference)
	}
	if key == nil {
		return true
	}
	var r Rescue
	if cp.Rescue != nil {
		r = *cp.Rescue
	}
	switch line := hostKeyLine(key); {
	case line == cp.HostKeys.Rescue, len(r.HostKeyFingerprints) > 0 && iprov.CheckHostKey(r.HostKeyFingerprints, key) == nil:
		return false
	case line == system, line == running, slices.Contains(r.EarlierHostKeys, ssh.FingerprintSHA256(key)), in.stillShows(ctx, cp.Address, in.runningPort(), running):
		return true
	}
	return in.keeps() && (system == "" || running == "")
}

// Verify waits until the new system lets the specification's
// administrator in with the installation's keys and reads what it runs:
// its name, its root device and the installer's record /etc/ump/install
// (Checkpoint.System), and pins its host key. A server that shows the
// key of a system that should be gone (UMP's rescue system, the
// provider's, the one it ran before) is not there yet. The host key the
// installer recorded (HostKeys.System from Checkpoint.Recorded) is
// pinned, and a server that shows another until the wait ends fails;
// without a recorded key, SystemHostKey checks it, else the first other
// key that lets the administrator in is taken. Its facts replace
// Recorded.Facts. When the wait runs out and UMP's rescue system still
// answers the last try, the reboot did not take: the checkpoint goes back
// to StepReboot, so that a resume reboots again. Where the system that the
// server ran before answers then, the error matches ErrOldSystem. Next:
// done.
//
// Talos has no SSH and no users. It is asked on port 50000 for its
// certificate, over a connection of Dial, and is there once one of the
// authorities of its machine configuration signed that and the server
// proved that it has the key. A Talos without a configuration is
// ErrTalosOpen at once. A worker shows no certificate before it reached its
// control plane: when the wait runs out, the error matches ErrUnconfirmed
// beside ErrWaited, and the checkpoint stays at StepVerify. A server on
// which SSH answers then runs another system, and is ErrWaited alone, or
// ErrOldSystem. A worker that AcceptUnconfirmed took is done, and Verify takes
// its checkpoint once more: when it answers, System.Unconfirmed is empty, and
// until then nothing changes.
func Verify(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepVerify
	if cp.Step == StepDone && cp.System != nil && cp.System.Unconfirmed != "" {
		return in.confirmAgain(ctx, cp)
	}
	if err := in.begin(cp, step); err != nil {
		return err
	}
	if cp.Talos != nil {
		return in.verifyTalos(ctx, cp)
	}
	m := in.Machine
	w := in.Waits.withDefaults()
	admin := in.Spec.Admin()
	check, algorithms := in.SystemHostKey, []string(nil)
	if cp.HostKeys.System != "" {
		check, algorithms = pinned(cp.HostKeys.System), algorithmsFor(cp.HostKeys.System)
	}
	check = refusing(map[string]string{sysRunning: cp.HostKeys.Running, sysRescue: cp.HostKeys.Rescue, sysImage: cp.HostKeys.Image}, cp.Rescue, check)
	in.say(step, "Waiting for %s on %s to let %s in (up to %s).", in.Spec.OS, cp.Address, admin, fmtWait(w.System))
	start := time.Now()
	deadline := start.Add(w.System)
	var last lastAnswer
	for {
		out, status, key, err := in.probe(ctx, deadline, cp.Address, admin, check, algorithms, iinst.SystemQuery, &last)
		if key != nil {
			s, ok := iinst.ParseSystem(out)
			switch {
			case err != nil:
				// the query failed: tried again
			case status != 0 || !ok:
				err = fmt.Errorf("%s lets %s in, but names no system", cp.Address, admin)
			default:
				cp.System = &System{Name: clip(s.Name, maxField), Root: clip(s.Root, maxField), Admin: admin, Facts: keptFacts(s.Facts())}
				cp.HostKeys.System = hostKeyLine(key)
				if cp.Recorded != nil && cp.System.Facts != nil {
					// the new system's facts replace the record's
					cp.Recorded.Facts = nil
				}
				in.say(step, "%s is up after %s: %s, hostname %s, root on %s; its host key is %s.", m.Name, time.Since(start).Round(time.Second), cp.System.Name, in.Spec.Hostname, nonEmpty(cp.System.Root, "?"), ssh.FingerprintSHA256(key))
				return in.next(ctx, cp, StepDone)
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			// (what it runs now, as in WaitImage: the next step must not
			// reset a server that boots the new system since)
			var gs *errGoneSystem
			still := errors.As(err, &gs) && gs.system == sysImage
			err = last.or(err)
			if still {
				// the reboot did not take: a resume reboots again
				cp.Step, cp.Started = StepReboot, false
				return errors.Join(fmt.Errorf("%w: %s did not let %s in with the installation's keys within %s, and UMP's rescue system still answers there: the reboot did not take; the checkpoint is back at %s, which reboots it again: %w", ErrWaited, cp.Address, admin, fmtWait(w.System), StepReboot, err), in.record(ctx, cp))
			}
			if errors.As(err, &gs) && gs.system == sysRunning || in.stillShows(ctx, cp.Address, in.runningPort(), cp.HostKeys.Running) {
				return in.oldSystem()
			}
			if errors.Is(err, errOtherHostKey) && cp.Recorded != nil && slices.Contains(cp.Recorded.HostKeys, cp.HostKeys.System) {
				return fmt.Errorf("%w: %s did not let %s in within %s: the server shows a host key the installer did not record: %w", ErrWaited, cp.Address, admin, fmtWait(w.System), err)
			}
			return fmt.Errorf("%w: %s did not let %s in with the installation's keys within %s; the new system may not have booted, look at the server's console: %w", ErrWaited, cp.Address, admin, fmtWait(w.System), err)
		}
		if err := sleep(ctx, w.Poll); err != nil {
			return err
		}
	}
}

// oldSystem is the error of a server that started the system it ran before.
func (in *Installation) oldSystem() error {
	return &worded{"the new system is installed, but " + in.Machine.Name + " started the system it ran before: an old system on a disk that stays may start first", []error{ErrOldSystem, ErrWaited}}
}

// systemFacts are the facts of /etc/ump/install as a checkpoint keeps
// them: maxFacts at most, in the order of their keys, each key and
// value cut to maxShown; nil when there are none.
func systemFacts(facts map[string]string) map[string]string {
	if len(facts) == 0 {
		return nil
	}
	keys := slices.Sorted(maps.Keys(facts))
	if len(keys) > maxFacts {
		keys = keys[:maxFacts]
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[clip(k, maxShown)] = clip(facts[k], maxShown)
	}
	return out
}

// lines is the writer of a script's output: everything to Output, the
// "==> " lines to Progress.
func (in *Installation) lines(step Step) *lineWriter {
	return &lineWriter{out: in.Output, progress: func(l string) {
		if in.Progress != nil {
			in.Progress(step, l)
		}
	}}
}

// reason is the last line that was not progress and does not start
// with skip, as ": LINE"; empty when there is none.
func (w *lineWriter) reason(skip string) string {
	for i := len(w.tail) - 1; i >= 0; i-- {
		if !strings.HasPrefix(w.tail[i], skip) {
			return ": " + w.tail[i]
		}
	}
	return ""
}

// nonEmpty returns s, or def when s is empty.
func nonEmpty(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
