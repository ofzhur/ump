// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package install is ump's installation as a Go library: it puts an
// operating system on a server's disks the way `ump server reinstall`
// does, for programs other than the ump CLI (a Kubernetes controller that
// installs servers), without OpenSSH, a configuration directory, a home
// or ump's state.
//
// The installation runs in steps, each an exported function that takes
// the Installation (what the caller gives: the provider and the machine,
// the resolved specification, the storage, the keys) and a Checkpoint
// (where it stands). A step records the checkpoint through the
// Installation's Record before each side effect, so that a program that
// restarts resumes from the record:
//
//	in := &install.Installation{Provider: p, Machine: m, Spec: spec, Signers: []ssh.Signer{key}, Record: save}
//	cp, err := install.Start(in)        // checks what this version covers, the provider's way included
//	err = install.Run(ctx, in, &cp)     // EnterProviderRescue ... Verify
//
// The library asks no questions: a program asks for the confirmation
// before Run (Start changes nothing), because the installation erases
// every disk of the server. With a decision about the disks
// (Installation.Disks, of package disks) it writes to the disks of the
// decision only, and only while nothing would be lost but what the
// decision lists: CheckDisks looks at the disks again right before the
// installer runs. The server fetches the rescue image, the
// installer and the OS image from the storage itself, so it must reach
// the storage.
//
// A RescueEntry enters the provider's rescue system without an
// installation (StartRescue, EnterRescue), for a program's own commands
// there (Checkpoint.RescueTarget) or a wipe of every disk (Wipe), and
// leaves it (LeaveRescue). The package installtest plays a server and
// its provider for a program's tests. See docs/library.md.
package install

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	iprof "github.com/ofzhur/ump/internal/profile"
	iprov "github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// Installation is what the caller gives an installation: the server, the
// specification, where the server fetches from, the keys, and how to
// report and record. The steps do not change it.
type Installation struct {
	// Provider is the account of the server's provider, and Machine the
	// server as the provider listed it. The way through the provider's
	// rescue system needs provider.Rescue and provider.Power.
	Provider provider.Provider
	Machine  provider.Machine

	// Spec is the resolved specification (profile.Profile.Resolve) with
	// the machine's part filled in: Hostname, and Disks and
	// Network.Uplink where the caller knows them. The installation
	// sends a copy with Storage set to the Installation's Storage and
	// the private networks set to Private, and with Erase, Expect and
	// TableGUIDs as CheckDisks found them (empty without Disks).
	Spec *profile.Spec
	// Disks is the decision about the server's disks: what may be lost
	// there (disks.Survey.Decide, or disks.Blind). With it,
	//
	//   - the disks for the system are the decision's, and Spec.Disks is
	//     empty;
	//   - CheckDisks runs before RunInstaller: it looks at the disks in
	//     UMP's rescue system, and unless everything that would be lost is
	//     listed in the decision, the installation ends there with
	//     DisksChanged (ErrChanged), and nothing is written;
	//   - the installer compares the disks once more right before it writes
	//     (its argument --checked). The storage must hold an installer that
	//     can: CheckStorage;
	//   - DetachedOnly and RequireProvedImage hold.
	//
	// The way keep (disks.WayKeep) replaces the old system and leaves the
	// rest, as `ump server reinstall --keep-data` does. The layout of Spec is
	// not applied then, only the kind of its root file system; the running
	// system is shut down before the provider resets the server
	// (PhaseShutdown); and the installer makes a plan first, which CheckDisks
	// compares with the decision, and writes only what that plan says
	// (--confirm). It goes through the provider's rescue system alone, and
	// Check refuses a system that cannot be put into existing partitions
	// (disks.Needs.NoKeep).
	//
	// Nil: RunInstaller erases the disks that Spec names, or every disk,
	// whatever is on them. The names are those of UMP's rescue system, where
	// /dev/sda can be another disk than in the system that ran before, and
	// nothing compares them: Spec takes a path under /dev/disk/by-id
	// (disks.Disk.Path) for a disk that was chosen earlier.
	Disks *disks.Decision
	// MachineConfig is the machine configuration of Talos, as the person
	// gave it (`talosctl gen config` makes one), and required for Talos
	// alone. The installation adds the host name of Spec where the file has
	// none, the resolvers of Spec's uplink, and the server's network where
	// the file sets none up. The file holds the keys of a cluster: it goes to
	// UMP's rescue system over the connection whose host key is pinned, and
	// nowhere else. A checkpoint keeps its SHA-256 (Checkpoint.Talos), and
	// once the installer is done the steps need the file no more.
	MachineConfig MachineConfig
	// NetworkFromConfig says that the network that MachineConfig sets up is
	// the server's. Without it Check refuses one that would leave the server
	// without its address (ErrMachineConfigNetwork). A file that sets up none
	// gets the server's either way. Only with Talos; at Hetzner Cloud it says
	// nothing, since Talos asks the provider there.
	NetworkFromConfig bool
	// ProviderID is the provider ID that the machine's node gets in its
	// cluster (spec.providerID of the Node): what a program knows it by, as
	// Cluster API does. The installation puts it into MachineConfig as it
	// is, so the node is registered with it. A file that has the same one
	// keeps it, and Check refuses another one there: a node's ID cannot be
	// changed. Check also refuses an ID that is blank, has more than 512
	// characters, or one that cannot be printed. Empty: nothing is added.
	// Only with Talos.
	ProviderID string
	// TalosMirror makes the two disks that the decision (Disks, of the way
	// disks) has for the system a mirror: each gets all of Talos, and either
	// may die. Without it two disks are refused. The storage must hold an
	// installer that can, and Talos 1.14.5 or newer: CheckStorage. The machine
	// configuration may have no software RAID (RAIDArrayConfig) but the one
	// that the installer adds, "boot". Only with Talos.
	TalosMirror bool
	// Half is what an earlier installation with the same decision wrote
	// to (Checkpoint.Written), where it may have written
	// (Checkpoint.MayHaveWritten): what it left on those disks may be
	// lost too. An installation that goes on with its own checkpoint needs
	// none. An attempt with Half that wrote nothing leaves it as it is: the
	// next one needs the same Half.
	Half *disks.Written
	// Surveyed, when set, receives each look at the disks in UMP's rescue
	// system (CheckDisks), before its outcome is recorded: also the one
	// that ends the installation.
	Surveyed func(*disks.Survey)
	// Planned, when set, receives the installer's plan for keeping the data
	// as the installer wrote it (JSON, disks.ParseKeepPlan; disks.MaxKeepPlan
	// bytes at most), before it is compared with the decision: also one that
	// ends the installation. It holds no secret.
	Planned func([]byte)
	// Storage is the base URL the server fetches the installer and the
	// OS image from; profile.DefaultStorage when empty. It takes no user
	// or password.
	Storage string
	// StorageClient asks the storage from this program (CheckStorage, with
	// Disks only); nil is http.DefaultClient. The server fetches by
	// itself.
	StorageClient *http.Client
	// RescueImage is the base URL of UMP's rescue image, which holds
	// kexec-into-rescue.sh; Storage + "/rescue" when empty.
	RescueImage string
	// RescueVersion pins the version of UMP's rescue image: the server
	// loads RescueImage + "/v/" + RescueVersion, and WaitImage refuses a
	// rescue system of another version. Empty: the current one.
	RescueVersion string
	// Private are the server's addresses in its private networks, in
	// order (profile.PrivateSpec); none, and the new system has no
	// private network.
	Private []profile.PrivateSpec

	// Signers are the private keys the installation logs in with: to
	// the provider's rescue system, to UMP's and to the new system, as
	// root and then as the specification's administrator, whose keys
	// must hold one of them (Talos has no users). Required.
	Signers []ssh.Signer
	// Keys are more public keys that open the rescue systems on the way
	// for root: the provider's rescue system is armed with the public
	// halves of Signers first, which the installation gets in with (a
	// provider that takes one key takes the first), then with Keys, and
	// UMP's takes them over. Keys the provider does not have yet are
	// registered at the account (Checkpoint.Rescue.RegisteredKeys names
	// them).
	Keys []provider.PublicKey

	// RescueHostKey checks the host key of the provider's rescue system
	// where the provider reports none (Hetzner Cloud, OVHcloud): without
	// it such a provider's way is refused before anything is armed
	// (ErrNoHostKey). Where the provider reports them (Hetzner Robot),
	// they are checked (provider.HostKeyCallback) and RescueHostKey is
	// never asked: an arm for which such a provider reports none is
	// disarmed again, and the step fails with ErrNoHostKey. With a decision
	// of the way keep it should refuse the keys that the program knows as
	// the server's own: after the reset the server may start its old system
	// again. Where the server was off at first, only what its / is on tells
	// that one from the rescue system, and not every system can say that
	// (EnterProviderRescue). It is asked at every try of the wait, before it
	// is known what answers: one that keeps the first key it sees may keep
	// the old system's, and refuse the rescue system's.
	RescueHostKey ssh.HostKeyCallback
	// ImageHostKey checks the host key of UMP's rescue system, and
	// SystemHostKey that of the new system. Both make new keys at their
	// first boot and nothing reports them before. UMP's rescue system
	// proves its key instead: LoadImage passes a random word to the entry
	// script over the connection whose host key is pinned, and the system
	// that shows the word at its first login is the one that was loaded;
	// its key is pinned for the rest of the installation
	// (Checkpoint.HostKeys, ImageProved). A system that shows another
	// word is refused, with ImageHostKey too. One that shows none (an
	// entry script that passes none on) has the key ImageHostKey accepts,
	// else the first that answers, with a warning in Progress, or none at
	// all with RequireProvedImage. The new system's key is pinned from
	// the installer's record (Checkpoint.Recorded), and SystemHostKey is
	// not asked then; a record without keys leaves it to SystemHostKey,
	// else the first key that answers is taken. A key of a system that
	// should be gone (the running system, the provider's rescue system,
	// UMP's once the new system is awaited) is refused either way.
	ImageHostKey  ssh.HostKeyCallback
	SystemHostKey ssh.HostKeyCallback
	// RequireProvedImage goes on only with a host key of UMP's rescue
	// system that is proved, or that ImageHostKey accepted: the first key
	// that answers is not believed. WaitImage then refuses a rescue
	// system that shows no word (ErrNoHostKey), and RunInstaller a
	// checkpoint whose key was pinned without one, before anything of the
	// specification is sent.
	RequireProvedImage bool

	// DetachedOnly runs the installer detached from the SSH session only
	// (RunInstaller): an image of UMP's rescue system without the
	// installer's runner, as images published before it are, is refused
	// with ErrNotCovered before anything is written, instead of running
	// the installer attached. A program that must not hold a connection
	// for the installer's whole run sets it, and pins RescueVersion to an
	// image that has the runner.
	DetachedOnly bool

	// KeepData and Unattended ask for what this version does not cover:
	// keep-data without a decision about the disks (with one it is the way
	// keep, see Disks), and an installation that the machine runs by itself
	// at its next boot (`ump server reinstall --unattended`). Start refuses
	// either with ErrNotCovered.
	KeepData   bool
	Unattended bool

	// Progress, when set, receives what the installation does: ump's
	// own messages and the "==> " lines of the entry script and the
	// installer, one line each, with the step.
	Progress func(step Step, line string)
	// Output, when set, receives everything the entry script and the
	// installer write, as it comes.
	Output io.Writer
	// Record, when set, records the checkpoint: a step calls it right
	// before each side effect, and when it is done. When it fails, the
	// step stops before the side effect and returns its error.
	Record func(ctx context.Context, cp Checkpoint) error

	// Dial opens the TCP connections to the server; nil is a
	// net.Dialer. With a decision of the way keep its errors say whether a
	// system that was told to shut down is down: a timeout and "no route to
	// host" count as silence and a refusal as a kernel that runs, while any
	// other error, and a net.OpError or net.DNSError of another address
	// than the server's (a jump host's), say nothing about the server. Every
	// wait tells by them whether a system that answered is gone.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// RunningPort is the SSH port of the system the server runs before
	// the installation; 22 when zero. It is dialled for that system
	// alone: the running system on the direct way, and its host key read
	// before the reset on the provider's way. The provider's rescue
	// system, UMP's and the new system answer on 22.
	RunningPort int
	// RunningUser is who logs in to that system on RunningPort to shut it
	// down, with one of the Signers: root when empty, or a user whose sudo
	// asks no password. Only with a decision of the way keep; on the direct
	// way FromRunningSystem is told the user.
	RunningUser string
	// RunningHostKey checks the host key of the system that is shut down
	// before the reset, for a program that knows the server's key from
	// before: whoever else answers at its address is told nothing, and the
	// server is not reset (ErrRefused, and the callback's error). A key that
	// it refuses is not the end where the server has another one, of
	// another type, that it takes. It gets plain keys, never a certificate:
	// where Client.HostKey is an *ssh.Certificate, its Key is the one. It
	// is asked about whatever runs there, also UMP's rescue system of an
	// earlier installation, whose key Checkpoint.HostKeys has, and the
	// provider's. Without it the installation takes the key that it read
	// before the arm, or shown at that login. Only with a decision of the
	// way keep.
	RunningHostKey ssh.HostKeyCallback
	// Waits are how long the steps wait; zero values are the defaults.
	Waits Waits
}

// Waits are how long the steps wait for the server. A wait asks the server
// again and again, and its last try has 15 seconds at least, for a login over
// a slow connection. So a step may return later than its wait says, by a pause
// (Poll), that try (a second one, where the provider says only then that its
// rescue system runs from a disk: provider.DiskRescue) and a last look at the
// server of 5 seconds. For Talos a try takes no longer than the wait has
// left, and the last look is up to three of 5 seconds. The context ends each
// of these at once. Only RunInstaller for Talos goes on a little when it ends:
// it takes the machine configuration out of UMP's rescue system first.
type Waits struct {
	// Rescue is how long the provider's rescue system has to let the
	// installation in after the reset; 15 minutes.
	Rescue time.Duration
	// Down is how long a system that answered before a reset may take to
	// stop answering; 90 seconds. The host key tells the systems apart
	// as well, so the wait goes on after it. A step that resumes after
	// its record tries as long to reach the system its side effect may
	// have ended before it takes that system for gone. Reboot tries as long
	// to reach UMP's rescue system, and has the provider reset a server that
	// answers nothing until then: where the provider starts the server
	// itself as its rescue system is disarmed (OVHcloud's instances), the
	// new system has to boot within it. The provider has as long to say that
	// the rescue system is armed, before a server that was shut down is
	// reset.
	Down time.Duration
	// Shutdown is how long the system that the server runs may take to shut
	// down, where that comes before the reset (PhaseShutdown); 5 minutes.
	// It is no wait to cut into short calls, as Installer is: a system that
	// is not down by then is ErrRefused, the rescue system is disarmed, and
	// the server may still go down later. Then nothing answers there, and
	// the next call refuses it as well until somebody switches it off or
	// resets it. The system on the disks has as long to come up where the
	// step switched the rescue system of a provider.RescueRebooter off,
	// before it is shut down.
	Shutdown time.Duration
	// Quiet is how long nothing may answer before a system that took the
	// command to shut down counts as down; 10 seconds. It takes its network
	// down on the way, and unmounts its file systems after that.
	Quiet time.Duration
	// Image is how long UMP's rescue system has to answer after the
	// jump; 15 minutes.
	Image time.Duration
	// System is how long the new system has to let its administrator in
	// after the reboot, or Talos to show the certificate of its cluster;
	// 15 minutes.
	System time.Duration
	// Installer is how long one call of RunInstaller follows the
	// installer's run where it runs detached: when it runs out, the step
	// returns ErrWaited with how far it read recorded, and the installer
	// goes on. Zero follows the run to its end. It never cuts an
	// attached run, whose end would stop the installer.
	Installer time.Duration
	// Poll is the pause between two tries; 2 seconds.
	Poll time.Duration
}

func (w Waits) withDefaults() Waits {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&w.Rescue, 15*time.Minute)
	def(&w.Down, 90*time.Second)
	def(&w.Shutdown, 5*time.Minute)
	def(&w.Quiet, 10*time.Second)
	def(&w.Image, 15*time.Minute)
	def(&w.System, 15*time.Minute)
	def(&w.Poll, 2*time.Second)
	return w
}

var (
	// ErrNotCovered is matched by the error of an installation this
	// version of the library does not cover: FreeBSD (installed in two
	// steps), a layout with an image part for another system than Talos,
	// keep-data without a decision, unattended installations, a provider
	// whose stock installation is the only way in, a network boot (PXE), a
	// rescue system set up with a private key file (Linode's, through the
	// Lish console), and an image of UMP's rescue system without the
	// installer's runner where DetachedOnly is set. For Talos also a
	// decision about the disks that is missing, or has two disks for the
	// system without TalosMirror, or any other number with it, a network in
	// the machine configuration that leaves the server
	// without its address, and a storage that does not have the version for
	// the machine (CheckStorage). With a decision about
	// the disks (Installation.Disks) also one whose way this version does
	// not know, an installer in the storage that is too old for it
	// (CheckStorage), and with the way keep a system that cannot be put into
	// existing partitions and the direct way.
	ErrNotCovered = errors.New("not covered by this version of the installation library")
	// ErrWaited is matched by the error of a step whose wait ran out:
	// what it waited for did not come.
	ErrWaited = errors.New("waited in vain")
	// ErrNoMemory is matched when the server has too little memory for
	// UMP's rescue image: the entry script stopped before the jump, and
	// nothing was changed there.
	ErrNoMemory = errors.New("too little memory for the rescue image")
	// ErrFetch is matched when the server could not fetch from the
	// storage (the entry script, the installer): it must reach the
	// storage. Nothing was changed there.
	ErrFetch = errors.New("the server could not fetch from the storage")
	// ErrRefused is matched when the installer stopped before anything
	// was written to the disks (its exit status 2): it refused the
	// specification or the machine, or could not fetch the OS image's
	// manifest or the image; the server stays in UMP's rescue system. An
	// exit status 2 after it said that it writes, or after a run that
	// wrote (Checkpoint.Wrote), matches ErrFailed. It is matched too
	// when the wipe refused the disks before it changed anything (Wipe);
	// the server stays in the provider's rescue system. And it is matched
	// when the disks are not as they were decided about (ErrChanged): that
	// call wrote nothing, but an earlier run may have:
	// Checkpoint.MayHaveWritten says so. And when the installer makes no
	// plan that keeps the data, and when the system that the server runs
	// did not shut down, or lets nobody in to do it: the server was not
	// reset then, except where the provider rebooted it as it armed its
	// rescue system and does not implement provider.RescueRebooter (the
	// error says so). Its text names no program: the error says which one
	// refused.
	ErrRefused = errors.New("refused on the server")
	// ErrFailed is matched when a script on the server failed: the entry
	// script (also when it could not fetch UMP's rescue image), or a step
	// of the installer after writing had begun (the disks may be
	// half-written; the server stays in UMP's rescue system). The
	// error carries the script's last line, where it wrote one. It is
	// matched too when UMP's rescue system no longer has the installer's
	// run this checkpoint started (the disks may be written), and when
	// the wipe (Wipe) left signatures on a disk, which the error names,
	// or ended with another exit status, or in a way its output does not
	// account for (the disks may be partly wiped).
	ErrFailed = errors.New("failed on the server")
	// ErrStillRunning is matched when RunInstaller finds an installer
	// running in UMP's rescue system that is not this checkpoint's run to
	// follow: another run of the runner, or an installer an earlier call
	// ran attached.
	ErrStillRunning = errors.New("an installer is still running")
	// ErrNoHostKey is matched when the provider reports no host keys for
	// its rescue system and the Installation or RescueEntry has no
	// RescueHostKey: Start and StartRescue refuse such a provider's way
	// before anything is armed. It is matched too when a provider that
	// reports them reported none for an arm: the rescue system is
	// disarmed again. And it is matched when UMP's rescue system shows no
	// word to prove its host key by and RequireProvedImage is set: nothing
	// of the specification was sent there.
	ErrNoHostKey = errors.New("no way to check the rescue system's host key")
	// ErrLookAtServer is matched when a step finds the server where it
	// cannot go on by itself, and running the step again would repeat a
	// side effect that may have happened: the arm of an earlier run may
	// have gone out, or the server still runs, or runs again, the system
	// it ran before after the reset: one with that host key, FreeBSD, or
	// one that runs from a disk (ErrOwnSystem for these two). LoadImage
	// meets such a one only with a checkpoint of a version that did not ask,
	// and the program then starts over with a new checkpoint. A person looks
	// at the server (at its provider, its console); then the program starts
	// the step over (Checkpoint.Restart). Retrying without the restart fails
	// the same way.
	ErrLookAtServer = errors.New("a person must look at the server, then start over")
	// ErrOwnSystem is matched, beside ErrLookAtServer, when the server runs
	// its own system from its disks where the provider's rescue system should
	// run: what answers there said that its / is on a disk, or it is FreeBSD.
	// EnterProviderRescue and EnterRescue end so (with ErrWaited, but for
	// FreeBSD), and LoadImage. Its host key was not pinned by that call, and
	// nothing was changed there: LeaveRescue is enough to give up, and a reset
	// would cut that system off. It is not matched where the server shows the
	// host key of the system that it ran before: that one is not logged in to,
	// and may be a rescue system (AskRoot asks it). Nor where the host key is
	// none of those that the provider reported (provider.ErrHostKeyMismatch,
	// beside ErrWaited alone): that may be the server's own system too. Nor
	// where the provider could not say whether its rescue system runs from a
	// disk (ErrNoAnswer).
	ErrOwnSystem = errors.New("the server runs its own system from its disks")
	// ErrNoAnswer is matched when it is not known what the system that
	// answers runs from, and so whether it is the provider's rescue system:
	// the question failed or brought no answer, or the system runs from a
	// disk and the provider could not say whether its rescue system does
	// (provider.DiskRescue). Nothing was changed there, and the same call may
	// be made again. LoadImage and AskRoot end so, and EnterProviderRescue and
	// EnterRescue beside ErrWaited, where that was the last they met.
	ErrNoAnswer = errors.New("the system did not say what it runs from")
)

// Check checks an installation before anything is done: what it needs,
// and what this version does not cover (ErrNotCovered) of the
// specification and the machine. It does not judge the way through the
// provider's rescue system, which FromRunningSystem does not need:
// Start does. It asks no provider and connects to nothing. For Talos it looks
// for the machine configuration (ErrNeedsMachineConfig) and then for a
// decision about the disks after everything else: a program that has
// neither yet learns so that the rest is right.
func (in *Installation) Check() error { return in.check(false) }

// check is Check. installed says that the installer is done, so that what it
// alone needs may be missing.
func (in *Installation) check(installed bool) error {
	m := in.Machine
	spec := in.Spec
	switch {
	case in.Provider == nil:
		return errors.New("install: no provider")
	case m.ID == "":
		return errors.New("install: no machine")
	case m.IPv4 == "" && m.IPv6 == "":
		return fmt.Errorf("install: %s has no public address", m.Ref())
	case m.IPv4 == "" && net.ParseIP(m.IPv6) == nil:
		return fmt.Errorf("install: %s has no IPv4 and its IPv6 %s is no single address to reach it at", m.Ref(), m.IPv6)
	case spec == nil:
		return errors.New("install: no specification")
	case spec.OS == "":
		return errors.New("install: the specification names no OS")
	case spec.Hostname == "":
		return errors.New("install: the specification has no hostname")
	case len(in.Signers) == 0:
		return errors.New("install: no key to log in with (Signers)")
	}
	// the installer writes the hostname and the private addresses line by
	// line into the new system's files, and checks neither
	if err := iprov.CheckHostname(spec.Hostname); err != nil {
		return fmt.Errorf("install: the specification's hostname: %v", err)
	}
	if err := checkPrivate(in.Private); err != nil {
		return err
	}
	if profile.Family(spec.OS) == "freebsd" || spec.Layout != nil && spec.Layout.IsZFS() {
		return fmt.Errorf("%w: FreeBSD (%s) installs in two steps, through the UMP FreeBSD rescue system the first step writes to the disks; ump server reinstall does that", ErrNotCovered, spec.OS)
	}
	switch {
	case in.isTalos():
	case spec.Layout != nil && spec.Layout.IsImage():
		return fmt.Errorf("%w: %s with a layout that takes a finished image, as Talos alone is installed", ErrNotCovered, spec.OS)
	case len(in.MachineConfig) > 0 || in.NetworkFromConfig:
		return fmt.Errorf("install: a machine configuration (MachineConfig, NetworkFromConfig) is Talos's, and the specification's OS is %s", spec.OS)
	case in.ProviderID != "":
		return fmt.Errorf("install: a provider ID (ProviderID) goes into the machine configuration of Talos, and the specification's OS is %s", spec.OS)
	case in.TalosMirror:
		return fmt.Errorf("install: a mirror for Talos (TalosMirror) is Talos's, and the specification's OS is %s", spec.OS)
	}
	if in.KeepData || spec.Layout != nil && spec.Layout.Name == iprof.KeepDataLayout {
		if in.isTalos() {
			return in.checkKeep()
		}
		return fmt.Errorf("%w: keep-data without a decision about the disks: the way %s of one (Disks) keeps the old system's data, and so does ump server reinstall --keep-data", ErrNotCovered, disks.WayKeep)
	}
	if in.Unattended {
		return fmt.Errorf("%w: an unattended installation, which the machine runs by itself at its next boot; ump server reinstall --unattended does that", ErrNotCovered)
	}
	if m.Jump != "" && in.Dial == nil {
		return fmt.Errorf("%w: %s is reached through the jump host %s; give a Dial that reaches it", ErrNotCovered, m.Ref(), m.Jump)
	}
	if _, err := storageURL(in.Storage); err != nil {
		return err
	}
	if in.RescueImage != "" {
		if _, err := storageURL(in.RescueImage); err != nil {
			return fmt.Errorf("rescue image: %w", err)
		}
	}
	if in.RescueVersion != "" && !iinst.VersionName(in.RescueVersion) {
		return fmt.Errorf("install: rescue image version %q: letters, digits, dots, hyphens and underscores only", in.RescueVersion)
	}
	if !in.isTalos() { // (which has no users)
		admin := spec.Admin()
		if admin == "" {
			return errors.New("install: the specification has no administrator (a user with sudo, or root) to log in as afterwards")
		}
		if !in.opensAdmin(admin) {
			return fmt.Errorf("install: the administrator %s of the specification has none of the installation's keys (Signers), so the new system could not be checked", admin)
		}
	}
	if err := in.checkDecision(); err != nil {
		return err
	}
	if _, err := in.spec(); err != nil {
		return err
	}
	for _, k := range in.Keys {
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Data)); err != nil {
			return fmt.Errorf("install: key %q: %v", k.Name, err)
		}
	}
	if in.isTalos() {
		return in.checkTalos(installed)
	}
	return nil
}

// checkPrivate checks the server's addresses in its private networks: a
// network name, an IPv4 network, and an IPv4 address in it.
func checkPrivate(private []profile.PrivateSpec) error {
	for i, p := range private {
		if !iprof.IsNetworkName(p.Network) {
			return fmt.Errorf("install: private network %d: %q is no network name (lower-case letters, digits, '.', '_' and '-')", i+1, p.Network)
		}
		prefix, err := netip.ParsePrefix(p.CIDR)
		if err != nil || !prefix.Addr().Is4() {
			return fmt.Errorf("install: private network %s: cidr %q is no IPv4 network like 10.0.0.0/24", p.Network, p.CIDR)
		}
		addr, err := netip.ParseAddr(p.Address)
		if err != nil || !addr.Is4() || !prefix.Contains(addr) {
			return fmt.Errorf("install: private network %s: address %q is no IPv4 address in %s", p.Network, p.Address, prefix)
		}
	}
	return nil
}

// storageURL checks a base URL: http or https, a host, and no user,
// password, query or fragment (not even a bare '?' or '#', which would
// turn what is appended into one); it returns it without a trailing
// slash. Its errors show the scheme, the host and the path at most, so
// that a credential in the URL never reaches one.
func storageURL(s string) (string, error) {
	if s == "" {
		s = profile.DefaultStorage
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", errors.New("install: the storage URL cannot be read")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		// what is read as the scheme may be a user's name (user:password@host
		// without a scheme): the error names no part of the URL
		return "", errors.New("install: the storage URL is no http or https URL")
	}
	shown := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()
	switch {
	case u.User != nil:
		return "", fmt.Errorf("install: storage URL %s: it holds a user or a password; the server fetches without credentials", shown)
	case u.Host == "":
		return "", fmt.Errorf("install: storage URL %s: http or https with a host", shown)
	case strings.ContainsAny(s, "?#"):
		return "", fmt.Errorf("install: storage URL %s: no query or fragment", shown)
	}
	return strings.TrimRight(s, "/"), nil
}

// opensAdmin says whether a key of the specification's administrator
// is one of the signers'.
func (in *Installation) opensAdmin(admin string) bool {
	for _, u := range in.Spec.Users {
		if u.Name != admin {
			continue
		}
		for _, line := range u.Keys {
			k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
			if err != nil {
				continue
			}
			for _, s := range in.Signers {
				if bytes.Equal(k.Marshal(), s.PublicKey().Marshal()) {
					return true
				}
			}
		}
	}
	return false
}

// spec is the specification the installer gets: a copy with the
// storage and the private networks. What belongs to a decision about the
// disks is not the caller's to set: RunInstaller fills it in
// (CheckedDisks.fill).
func (in *Installation) spec() (*profile.Spec, error) {
	storage, err := storageURL(in.Storage)
	if err != nil {
		return nil, err
	}
	s := *in.Spec
	s.Storage = storage
	s.Erase, s.Expect, s.TableGUIDs = nil, nil, nil
	s.Network.Private, s.Network.PrivateNetworks = nil, nil
	if len(in.Private) > 0 {
		s.Network.PrivateNetworks = append([]profile.PrivateSpec(nil), in.Private...)
		first := s.Network.PrivateNetworks[0]
		s.Network.Private = &first
	}
	if err := s.ValidateUplink(); err != nil {
		return nil, fmt.Errorf("install: %w", err)
	}
	return &s, nil
}

// imageURLs are where the server fetches the entry script and UMP's
// rescue image from.
func (in *Installation) imageURLs() (script, image string) {
	base := strings.TrimRight(in.RescueImage, "/")
	if base == "" {
		storage, _ := storageURL(in.Storage)
		base = storage + "/rescue"
	}
	image = base
	if in.RescueVersion != "" {
		image = base + "/v/" + in.RescueVersion
	}
	return base + "/kexec-into-rescue.sh", image
}

// keys are the public keys for the rescue systems (RescueEntry.keys).
func (in *Installation) keys() []provider.PublicKey {
	return rescueSystemKeys(in.Signers, in.Keys)
}

// rescueSystemKeys are the public keys for the rescue systems: the
// signers' public halves first, which the installation gets in with, as
// the CLI puts UMP's own key first (a provider that takes one key,
// OVHcloud's dedicated servers, takes the first), then keys, each once.
// A signer's key that is among keys keeps the name keys gives it.
func rescueSystemKeys(signers []ssh.Signer, given []provider.PublicKey) []provider.PublicKey {
	byKey := map[string]int{}
	for i, k := range given {
		if pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Data)); err == nil {
			if _, ok := byKey[string(pk.Marshal())]; !ok {
				byKey[string(pk.Marshal())] = i
			}
		}
	}
	var keys []provider.PublicKey
	have := map[string]bool{}
	used := map[int]bool{}
	for _, s := range signers {
		pk := s.PublicKey()
		if have[string(pk.Marshal())] {
			continue
		}
		have[string(pk.Marshal())] = true
		if i, ok := byKey[string(pk.Marshal())]; ok {
			keys = append(keys, given[i])
			used[i] = true
			continue
		}
		fp := ssh.FingerprintLegacyMD5(pk)
		sum := md5.Sum(pk.Marshal())
		keys = append(keys, provider.PublicKey{Name: "ump-install-" + hex.EncodeToString(sum[:4]), Data: hostKeyLine(pk), Fingerprint: fp})
	}
	for i, k := range given {
		if used[i] {
			continue
		}
		keys = append(keys, k)
	}
	return keys
}

// address is where the server answers before the installation, as ump
// reaches it: its IPv4, else its IPv6.
func (in *Installation) address() string { return in.RescueEntry().address() }

// sshPort is the SSH port of every system the installation boots: the
// provider's rescue system, UMP's and the new system.
const sshPort = 22

// runningPort is the SSH port of the system the server runs before the
// installation: RunningPort, 22 when zero.
func (in *Installation) runningPort() int { return in.RescueEntry().runningPort() }

// loadPort is the SSH port of the system LoadImage loads the image from:
// the running system's on the direct way, else the provider's rescue
// system's.
func (in *Installation) loadPort(cp *Checkpoint) int {
	if cp.Way == WayDirect {
		return in.runningPort()
	}
	return sshPort
}

// hostPort is addr with the port.
func hostPort(addr string, port int) string {
	return net.JoinHostPort(addr, strconv.Itoa(port))
}

// say reports a message of the installation's own.
func (in *Installation) say(step Step, format string, args ...any) {
	in.RescueEntry().say(step, format, args...)
}

// record records the checkpoint (RescueEntry.record).
func (in *Installation) record(ctx context.Context, cp *Checkpoint) error {
	return in.RescueEntry().record(ctx, cp)
}

// dial logs in to the server at addr and port as user with the signers
// (RescueEntry.dial).
func (in *Installation) dial(ctx context.Context, addr string, port int, user string, check ssh.HostKeyCallback, algorithms []string) (*Client, error) {
	return in.RescueEntry().dial(ctx, addr, port, user, check, algorithms)
}

// dialPinned logs in to the server at addr and port as user, with the
// host key pinned at line and asked for by its type.
func (in *Installation) dialPinned(ctx context.Context, addr string, port int, user, line string) (*Client, error) {
	return in.dial(ctx, addr, port, user, pinned(line), algorithmsFor(line))
}

// hostKeyPreference is the order of the host key algorithms the
// installation asks a server for where it pins no key: Ed25519 first,
// in the order provider.HostKeyAlgorithms gives them, so that a system
// with keys of several types shows the same key each time
// (x/crypto/ssh's own order puts ECDSA and RSA first). The insecure
// one comes last, as x/crypto/ssh offers it too. There is no DSA:
// x/crypto/ssh does not know it any more, and where nothing else is asked
// for it fails by itself, so that dialRunning would not learn that the
// server has no such key.
var hostKeyPreference = []string{
	ssh.KeyAlgoED25519,
	ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
	ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256,
	ssh.KeyAlgoRSA,
}

// algorithmsFor are the host key algorithms that ask a server for a
// key of the type of the key at line: the server shows the pinned key,
// not another of its keys. nil when the line is no key.
func algorithmsFor(line string) []string {
	key, err := parseHostKey(line)
	if err != nil {
		return nil
	}
	if key.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
	}
	return []string{key.Type()}
}

// errScanned ends the handshake of scanHostKey once the key is seen.
var errScanned = errors.New("host key read")

// scanHostKey reads the host key the server at addr and port shows,
// without logging in (RescueEntry.scanHostKey).
func (in *Installation) scanHostKey(ctx context.Context, addr string, port int, algorithms []string) ssh.PublicKey {
	return in.RescueEntry().scanHostKey(ctx, addr, port, algorithms)
}

// errOtherHostKey is the error of a pinned host key check that saw
// another key: the system the key was pinned for does not answer there.
var errOtherHostKey = errors.New("the server shows another host key than the one pinned")

// pinned is a host key callback that accepts only the key line; another
// key is errOtherHostKey.
func pinned(line string) ssh.HostKeyCallback {
	key, err := parseHostKey(line)
	if err != nil {
		return func(string, net.Addr, ssh.PublicKey) error {
			return fmt.Errorf("%w: the pinned host key cannot be read", ErrCheckpoint)
		}
	}
	want := key.Marshal()
	return func(_ string, _ net.Addr, k ssh.PublicKey) error {
		if !bytes.Equal(k.Marshal(), want) {
			return fmt.Errorf("%w (%s %s, pinned %s)", errOtherHostKey, k.Type(), ssh.FingerprintSHA256(k), ssh.FingerprintSHA256(key))
		}
		return nil
	}
}

// errGoneSystem is the error of a host key that belongs to a system that
// should be gone.
type errGoneSystem struct{ system, key string }

func (e *errGoneSystem) Error() string {
	return fmt.Sprintf("the server shows the host key of %s (%s), which should be gone", e.system, e.key)
}

// maxHostKeyLine is the longest host key a checkpoint keeps, in
// authorized_keys form: 1 KiB, an RSA key of about 5800 bits. Ed25519,
// ECDSA and RSA keys up to 4096 bits take far less.
const maxHostKeyLine = 1 << 10

// keepable says whether a checkpoint keeps the host key.
func keepable(key ssh.PublicKey) bool {
	return len(hostKeyLine(key)) <= maxHostKeyLine
}

// refusing wraps a host key check so that it refuses the keys of the
// systems named (by their key lines), any key the provider reported for
// its rescue system and any that the server showed earlier (rescue:
// Checkpoint.Rescue), and a key too long for a checkpoint (keepable),
// before it asks check; a nil check accepts every other key.
func refusing(keys map[string]string, rescue *Rescue, check ssh.HostKeyCallback) ssh.HostKeyCallback {
	gone := map[string]string{}
	for system, line := range keys {
		if k, err := parseHostKey(line); err == nil {
			gone[string(k.Marshal())] = system
		}
	}
	var reported []provider.HostKeyFingerprint
	var earlier []string
	if rescue != nil {
		reported, earlier = rescue.HostKeyFingerprints, rescue.EarlierHostKeys
	}
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if !keepable(key) {
			return fmt.Errorf("the server shows a host key of %d bytes (%s), more than a checkpoint keeps (%d)", len(hostKeyLine(key)), key.Type(), maxHostKeyLine)
		}
		if system, ok := gone[string(key.Marshal())]; ok {
			return &errGoneSystem{system: system, key: ssh.FingerprintSHA256(key)}
		}
		if len(reported) > 0 && iprov.CheckHostKey(reported, key) == nil {
			return &errGoneSystem{system: sysRescue, key: ssh.FingerprintSHA256(key)}
		}
		if fp := ssh.FingerprintSHA256(key); slices.Contains(earlier, fp) {
			return &errGoneSystem{system: sysRunning, key: fp}
		}
		if check == nil {
			return nil
		}
		return check(hostname, remote, key)
	}
}

// The bounds of what the installation keeps of a script's output: a
// server that writes without end costs it no more memory than this.
const (
	// maxLine is how much of a line is read; the rest of a longer line
	// is dropped up to its end.
	maxLine = 64 << 10
	// maxShown is how much of a line goes to Progress and into an
	// error.
	maxShown = 1 << 10
)

// lineWriter passes what is written to it on line by line: to out as it
// comes, each "==> " line to progress, and keeps the last lines that are
// not progress, for an error (the installer's "nothing was written to
// the disks" comes after its reason, and is none). It keeps no more of
// the output than that: whether a line held the jump's marker (marker), a "==> " line
// (progressed) or an error of the installer ("install.sh:", installer),
// and whether one said that the installer writes (writing).
type lineWriter struct {
	out      io.Writer
	progress func(string)
	// take, when set, is offered each line first: a line it takes (the
	// wipe's lines for the library) goes nowhere else
	take func(string) bool
	// mu: the command's stdout and stderr are written at the same time
	mu      sync.Mutex
	partial []byte
	tail    []string
	// what the lines held
	marker, progressed, installer, writing bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.out != nil {
		w.out.Write(p)
	}
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			w.add(p)
			break
		}
		w.add(p[:i])
		w.line(string(w.partial))
		w.partial = w.partial[:0]
		p = p[i+1:]
	}
	return n, nil
}

// add adds b to the line, up to maxLine; the rest is dropped.
func (w *lineWriter) add(b []byte) {
	if room := maxLine - len(w.partial); len(b) > room {
		b = b[:room]
	}
	w.partial = append(w.partial, b...)
}

func (w *lineWriter) line(l string) {
	l = strings.TrimRight(l, "\r")
	if w.take != nil && w.take(l) {
		return
	}
	w.marker = w.marker || strings.Contains(l, iinst.BootMarker)
	w.progressed = w.progressed || strings.Contains(l, "==> ")
	w.installer = w.installer || strings.Contains(l, "install.sh:")
	w.writing = w.writing || iinst.WritingBegins(l)
	l = clip(l, maxShown)
	if strings.HasPrefix(l, "==> ") {
		if w.progress != nil {
			w.progress(l)
		}
		return
	}
	if strings.TrimSpace(l) == "" || iinst.NothingWritten(l) {
		return
	}
	w.tail = append(w.tail, l)
	if len(w.tail) > 3 {
		w.tail = w.tail[1:]
	}
}

// flush passes on a last line without a newline.
func (w *lineWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 {
		w.line(string(w.partial))
		w.partial = nil
	}
}

// entry is what came of the entry script, from its lines and its exit
// status (internal/install.Entry).
func (w *lineWriter) entry(status int) iinst.EntryResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	return iinst.EntryOutcome(w.marker, w.progressed, status)
}

// installerResult is what came of the installer, from its lines, its
// exit status (internal/install.Installer), and whether an earlier run
// wrote to the disks already.
func (w *lineWriter) installerResult(status int, wrote bool) iinst.InstallerResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	return iinst.InstallerOutcome(w.progressed || w.installer, wrote || w.writing, status)
}

// saidWriting says whether a line so far said that the installer writes
// to the disks from there on (internal/install.WritingBegins).
func (w *lineWriter) saidWriting() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writing
}

// clip cuts s to n bytes at most, at a character's start, and marks the
// cut with "...".
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "..."
}

// last is the last line that was not progress, as ": LINE" for an
// error; empty when there is none.
func (w *lineWriter) last() string {
	if len(w.tail) == 0 {
		return ""
	}
	return ": " + w.tail[len(w.tail)-1]
}

// Warnings are what the server's provider says stands in the way of the
// installation (provider.Preflight: a firewall at the provider that
// lets no DNS answers in, so the rescue system cannot fetch from the
// storage), a sentence each, for the caller to show before it asks for
// the confirmation; none when nothing does. The provider is asked for a
// few seconds at most.
func Warnings(ctx context.Context, in *Installation) ([]string, error) {
	return iinst.Preflight(ctx, in.Machine, in.Provider)
}

// Start checks the installation (Check) and the way through the
// provider's rescue system: a rescue system that takes the keys, a
// reset, and a way to check the rescue system's host key (ErrNotCovered,
// ErrNoHostKey). It returns the checkpoint it starts from:
// StepEnterProviderRescue. It asks the provider nothing and changes
// nothing.
func Start(in *Installation) (Checkpoint, error) {
	if err := in.Check(); err != nil {
		return Checkpoint{}, err
	}
	if _, _, err := in.RescueEntry().providerWay(); err != nil {
		return Checkpoint{}, err
	}
	cp := Checkpoint{Format: CheckpointFormat, Server: in.Machine.Ref(), Step: StepEnterProviderRescue, Way: WayProvider, Address: in.address(), User: "root"}
	err := in.first(&cp)
	return cp, err
}

// FromRunningSystem checks the installation (Check) and returns the
// checkpoint of the direct way: the system the server runs lets the
// installation in as user (root, or a user whose sudo asks no
// password) with one of its Signers on RunningPort, and shows hostKey,
// which the caller knows (a key it recorded, of any type); LoadImage
// jumps from there into UMP's rescue system, without the provider's
// rescue system, once the running system said that it can (root or such
// a sudo, and no FreeBSD). If the jump fails, only the provider's
// console brings the server back. It changes nothing. A decision of the way
// keep is refused (ErrNotCovered): the jump ends the running system without
// a shutdown.
func FromRunningSystem(in *Installation, user string, hostKey ssh.PublicKey) (Checkpoint, error) {
	if err := in.Check(); err != nil {
		return Checkpoint{}, err
	}
	if hostKey == nil {
		return Checkpoint{}, errors.New("install: the running system's host key is needed for the direct way")
	}
	if !keepable(hostKey) {
		return Checkpoint{}, fmt.Errorf("install: the running system's host key takes %d bytes, more than a checkpoint keeps (%d)", len(hostKeyLine(hostKey)), maxHostKeyLine)
	}
	if err := in.keepsDirect(); err != nil {
		return Checkpoint{}, err
	}
	if user == "" {
		user = "root"
	}
	cp := Checkpoint{Format: CheckpointFormat, Server: in.Machine.Ref(), Step: StepLoadImage, Way: WayDirect, Address: in.address(), User: user, HostKeys: HostKeys{Running: hostKeyLine(hostKey)}}
	err := in.first(&cp)
	return cp, err
}

// first finishes the first checkpoint of the installation.
func (in *Installation) first(cp *Checkpoint) error {
	if in.isTalos() {
		cp.Format, cp.Talos = CheckpointFormatTalos, &TalosCheckpoint{Config: in.configSum()}
	}
	return cp.decided(in.Disks != nil)
}

// Run runs the installation's steps from the checkpoint's to the end,
// and stops at the first that fails: the checkpoint then says where it
// stands, and Run with it resumes there. A Talos worker that nobody can ask
// when Verify's wait is over is taken as it is (AcceptUnconfirmed), and
// Run returns nil: System.Unconfirmed says so.
func Run(ctx context.Context, in *Installation, cp *Checkpoint) error {
	for cp.Step != StepDone {
		var run func(context.Context, *Installation, *Checkpoint) error
		switch cp.Step {
		case StepEnterProviderRescue:
			run = EnterProviderRescue
		case StepLoadImage:
			run = LoadImage
		case StepWaitImage:
			run = WaitImage
		case StepCheckDisks:
			run = CheckDisks
		case StepRunInstaller:
			run = RunInstaller
		case StepBootFromDisks:
			run = BootFromDisks
		case StepReboot:
			run = Reboot
		case StepVerify:
			run = Verify
		default:
			return fmt.Errorf("%w: unknown step %q", ErrCheckpoint, cp.Step)
		}
		err := run(ctx, in, cp)
		if errors.Is(err, ErrUnconfirmed) {
			err = AcceptUnconfirmed(ctx, in, cp)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// begin checks that the checkpoint is the installation's, at step.
func (in *Installation) begin(cp *Checkpoint, step Step) error {
	if err := cp.Validate(); err != nil {
		return err
	}
	if cp.Server != in.Machine.Ref() {
		return fmt.Errorf("%w: it is of %s, the installation of %s", ErrCheckpoint, cp.Server, in.Machine.Ref())
	}
	if cp.Step != step {
		return fmt.Errorf("%w: it is at step %s, not %s", ErrCheckpoint, cp.Step, step)
	}
	if cp.Address == "" {
		return fmt.Errorf("%w: it has no address", ErrCheckpoint)
	}
	if err := in.check(cp.installed()); err != nil {
		return err
	}
	if err := in.sameTalos(cp); err != nil {
		return err
	}
	return cp.decided(in.Disks != nil)
}

// next moves the checkpoint to the next step and records it.
func (in *Installation) next(ctx context.Context, cp *Checkpoint, step Step) error {
	cp.to(step)
	return in.record(ctx, cp)
}

// started records that the step's side effect is about to happen.
func (in *Installation) started(ctx context.Context, cp *Checkpoint) error {
	cp.Started = true
	return in.record(ctx, cp)
}

// sleep waits for d, or until the context ends.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// fmtWait renders a wait for people: 15m, 1h30m, 45s.
func fmtWait(d time.Duration) string {
	if d < time.Second {
		return d.String()
	}
	d = d.Round(time.Second)
	h, m, s := int(d/time.Hour), int(d%time.Hour/time.Minute), int(d%time.Minute/time.Second)
	var out string
	if h > 0 {
		out += fmt.Sprintf("%dh", h)
	}
	if m > 0 {
		out += fmt.Sprintf("%dm", m)
	}
	if s > 0 || out == "" {
		out += fmt.Sprintf("%ds", s)
	}
	return out
}
