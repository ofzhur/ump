// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package installtest plays a server for the tests of programs that use
// ump's installation library (pkg/install), and for its own: Machine is
// an SSH server on 127.0.0.1 that plays the server's running system, its
// provider's rescue system, UMP's rescue system (with the installer's
// runner) and the system the installer puts on its disks, each with its
// own host keys and keys it lets in; its provider's rescue system
// answers pkg/install's wipe of the disks as Options.Wipe says, and plays its
// erase of disks (Options.Erase). Each of them
// answers a look at the disks (pkg/install's Survey), which SetDisks
// describes and an installation changes. The installer also plans for a
// system that replaces another one and keeps the data, and installs the
// plan that is confirmed; LVMSurvey describes disks for that. It installs
// Talos as well, which then answers on port 50000 (Options.Talos). Provider
// wraps a Machine as its provider. Neither needs a testing.T: Start,
// then Close.
//
//	m, err := installtest.Start(installtest.Options{})
//	defer m.Close()
//	p := installtest.NewProvider(m)
//	entry := &install.RescueEntry{Provider: p, Machine: m.Listed(), Signers: []ssh.Signer{key}, Dial: m.Dial}
//
// A program's own fake of the provider (a fake API) drives the Machine
// from outside instead: Arm, Disarm, Reset, PowerOn, PowerOff.
package installtest

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// The systems a Machine runs (Machine.System).
const (
	// SystemOff: the machine is switched off.
	SystemOff = "off"
	// SystemBooting: the machine boots; it answers no SSH yet.
	SystemBooting = "booting"
	// SystemStopping: the system shuts down after the command to halt it;
	// it refuses connections (Options.ShutdownTime).
	SystemStopping = "stopping"
	// SystemHalted: the system is shut down, and the machine has its power
	// on; nothing answers.
	SystemHalted = "halted"
	// SystemRunning is the system on its disks before the installation.
	SystemRunning = "running"
	// SystemRescue is the provider's rescue system.
	SystemRescue = "rescue"
	// SystemImage is UMP's rescue system.
	SystemImage = "image"
	// SystemInstalled is the system the installer put on its disks.
	SystemInstalled = "installed"
)

// PlantedPassword is the password Provider's rescue system hands out
// (RescueInfo.Password), as providers do: a test checks that it appears
// nowhere a program writes.
const PlantedPassword = "planted-Rescue-Secret-4711"

// Outcome is how the entry script or the installer ends
// (Options.Entry, Options.Install).
type Outcome string

const (
	// Succeed: the entry script jumps into UMP's rescue system; the
	// installer installs (exit status 0).
	Succeed Outcome = ""
	// Refuse: the entry script stops before the jump, the machine having
	// too little memory (exit status 3); the installer refuses the
	// specification before it writes (exit status 2), and makes no plan for
	// keeping the data. Nothing is changed.
	Refuse Outcome = "refuse"
	// Fail: the entry script fails (exit status 1); the installer says
	// that writing begins and fails after it wrote the disks (exit status
	// 1), which then boot nothing. Where it keeps the data it made its plan
	// before, and a later run goes on from what it saved of the old system.
	Fail Outcome = "fail"
	// FetchFail: the script or the installer cannot be fetched from the
	// storage (curl's exit status 22).
	FetchFail Outcome = "fetch-fail"
	// LoseConnection: the connection drops while the entry script runs
	// (no jump); an installer run over SSH ends with it, after it wrote
	// the disks, and a detached run loses every connection half-way and
	// goes on.
	LoseConnection Outcome = "lose-connection"
)

// Root is what the provider's rescue system says of its root file system
// (Options.RescueRoot).
type Root int

const (
	// RootInMemory: it is in memory, as in most rescue systems. The zero
	// value.
	RootInMemory Root = iota
	// RootOnDisk: it is on a disk of its own, as in the rescue mode of
	// OVHcloud's instances. Provider says so of the machine while it runs
	// that rescue system (provider.DiskRescue).
	RootOnDisk
	// RootUnknown: it does not say, as a system without awk.
	RootUnknown
)

// Options make a Machine. The zero value is a machine that runs, whose
// scripts all succeed.
type Options struct {
	// Provider, Account, ID and Name are the machine as its provider
	// lists it (Listed): installtest, one, 1 and web-01 when empty.
	Provider, Account, ID, Name string
	// Address is its public IPv4 address, which Dial routes to the
	// machine; 203.0.113.10 when empty.
	Address string
	// RunningPort is the SSH port of the running system; 22 when zero.
	// Every other system answers on 22.
	RunningPort int
	// Off: the machine starts switched off.
	Off bool
	// RunningOS is the PRETTY_NAME of the running system; Ubuntu 24.04.3
	// LTS when empty.
	RunningOS string
	// ImageVersion is the version of UMP's rescue system; 2026.12.01
	// when empty.
	ImageVersion string
	// NoRunner: UMP's rescue system has no runner for the installer, as
	// images published before it have none.
	NoRunner bool
	// NoWord: the entry script passes no word on to UMP's rescue system,
	// which shows none at its first login, so that nothing proves its host
	// key (install.HostKeys.ImageProved).
	NoWord bool
	// OtherWord: UMP's rescue system shows another word than the one the
	// entry script was given, as a system somebody else loaded does.
	OtherWord bool
	// Entry and Install are the outcomes of the entry script and of the
	// installer.
	Entry, Install Outcome
	// RunTime is how long a detached run of the installer takes; 300
	// milliseconds when zero.
	RunTime time.Duration
	// OldInstaller: the installer is one that does not know --checked or
	// --keep-data, as those published before them, whatever the storage
	// says of it: it refuses the argument (exit status 2).
	OldInstaller bool
	// Plan, when set, changes the installer's plan for keeping the data
	// before it is hashed, in every run that makes one: with --plan, and
	// again with --confirm, which refuses another plan than the one that
	// was confirmed. plan is the JSON that install.sh writes with --plan, as
	// encoding/json reads it, without its hash; "refused" makes it the
	// installer's refusal.
	Plan func(plan map[string]any)
	// OldSystemStarts: the machine starts the system it ran before also
	// when another one is installed: the firmware starts from a disk that
	// was left alone.
	OldSystemStarts bool
	// NoRecordKeys: the installer's record holds no host keys.
	NoRecordKeys bool
	// ResetDoesNotTake: a reset leaves the system that runs as it is.
	ResetDoesNotTake bool
	// RescueDoesNotStart: a boot starts the system on the disks although the
	// provider's rescue system is armed, which stays armed.
	RescueDoesNotStart bool
	// RescueRoot is what the provider's rescue system says of its root file
	// system.
	RescueRoot Root
	// ShutdownTime is how long a system takes to shut down, in which it
	// refuses connections, before the machine is silent; 100 milliseconds
	// when zero. Below zero it never gets there: something hangs.
	ShutdownTime time.Duration
	// BootDials is how many dials a boot refuses before the system
	// answers; 2 when zero. BootTime ends a boot as well, when nobody
	// dials; 1 second when zero.
	BootDials int
	BootTime  time.Duration
	// Wipe is how the provider's rescue system answers the wipe script
	// (pkg/install's Wipe), which it knows by the script's first line;
	// the zero value reports DefaultDisks wiped, with exit status 0.
	Wipe WipeAnswer
	// Erase is how the provider's rescue system plays an erase of disks
	// (pkg/install's Erase and StopErase). With the zero value it erases
	// what the program names, and the call after the one that started it
	// finds it over.
	Erase EraseAnswer
	// Talos is the cluster whose machine the server becomes when the
	// installer puts Talos on it, and what answers there afterwards. Without
	// it nothing does.
	Talos *Talos
	// Exec, when set, is asked first for every command a system runs:
	// handled says that it answered, status is the command's exit status,
	// and a status below 0 drops the connection. It answers what the
	// Machine does not know, such as a program's own script in the
	// provider's rescue system.
	Exec func(c *Command) (status int, handled bool)
	// Effect, when set, is called after each side effect took effect,
	// with its name (Effects).
	Effect func(name string)
}

// WipeAnswer is how the provider's rescue system answers the wipe
// script (Options.Wipe).
type WipeAnswer struct {
	// Disks are the disks it reports, in order: a line for people and one
	// for the library each; nil is DefaultDisks.
	Disks []WipedDisk
	// Status is the script's exit status: 0, every disk's signatures
	// removed; 1, some left (the Disks whose Signatures is "failed"); 2,
	// refused before anything changed: no disk is reported, and the
	// machine stays as it is. Another status ends the script as well.
	Status int
	// Reason is the script's last line, on stderr: why it refused or
	// failed. Empty: a refusal says that / is on one of the disks.
	Reason string
	// Drop drops the connection half-way through the disks' lines, as a
	// network that fails during the wipe: the disks are wiped all the
	// same.
	Drop bool
}

// WipedDisk is a disk the wipe script reports (WipeAnswer.Disks):
// Signatures is "removed" or "failed", Discard "done", "unsupported",
// "missing" or "failed".
type WipedDisk struct {
	Path       string
	Size       int64
	Model      string
	Serial     string
	Signatures string
	Discard    string
}

// DefaultDisks are the disks of a Machine: an NVMe SSD, discarded, and
// a hard disk, which takes no discard.
func DefaultDisks() []WipedDisk {
	return []WipedDisk{
		{Path: "/dev/nvme0n1", Size: 512110190592, Model: "SAMSUNG MZVL2512HCJQ-00B00", Serial: "S675NX0T123456", Signatures: iinst.SignaturesRemoved, Discard: iinst.DiscardDone},
		{Path: "/dev/sda", Size: 4000787030016, Model: "ST4000NM0035-1V4107", Serial: "ZC1ABCDE", Signatures: iinst.SignaturesRemoved, Discard: iinst.DiscardUnsupported},
	}
}

// Command is a command a system of the Machine runs (Options.Exec).
type Command struct {
	// System is the system that runs it, User who logged in.
	System, User string
	// Line is the command line.
	Line string
	// Stdin is what the client sends; Stdout and Stderr go back to it.
	Stdin          io.Reader
	Stdout, Stderr io.Writer

	conn net.Conn // that it came over
}

// hostKeys are a system's host keys: Ed25519 and ECDSA, as OpenSSH makes
// both; a system shows the one the client asks for first.
type hostKeys struct{ ed, ec ssh.Signer }

// runState is a detached run of the installer.
type runState struct {
	id     string
	log    []byte
	exited bool
	status int
}

// record is the installer's record of the new system.
type record struct {
	keys  []string
	facts map[string]string
}

// Machine is a fake server, Start makes one. Its methods are safe for
// concurrent use.
type Machine struct {
	ln   net.Listener // SSH
	api  net.Listener // Talos's port 50000
	done chan struct{}

	mu   sync.Mutex
	opts Options
	// system is what runs; next what a boot brings up ("": nothing),
	// with the dials it refuses until then and when it began; stopping is
	// when a shutdown began
	system, next string
	bootDials    int
	bootStart    time.Time
	stopping     time.Time
	keys         map[string]hostKeys
	users        map[string]map[string][]string
	// rescueKeys and rescueUsers are those of the rescue system that booted
	// last: another arm changes the next one's alone
	rescueKeys  *hostKeys
	rescueUsers map[string][]string
	armed       bool
	disks       string // old, new, broken, wiped
	// erases is the erase that was started last since the rescue system runs,
	// eraseTurn how often one began or was stopped, and erased are the disks whose
	// partitions an erase took away
	erases    *eraseRun
	eraseTurn int64
	erased    map[string]bool
	// survey is what is on the disks (SetDisks), boot the ID of this boot
	survey   *disks.Survey
	boot     string
	conns    map[net.Conn]bool
	cutUntil time.Time
	closed   bool
	// UMP's rescue system: its installer, the run, the record, the plan for
	// keeping the data, the files (in RAM)
	installer bool
	files     map[string][]byte
	planFile  []byte
	run       *runState
	runs      int
	attached  bool
	rec       *record
	spec      []byte
	entries   []string
	// word is the one the entry script was given last
	word    string
	effects []string
	fire    []string
	// inst is what the installer put on the disks, saved what one that
	// failed left of the old system whose data it was to keep
	inst  *installed
	saved *oldSystem
	// last is the program's last record (Record), problems what came
	// without one ahead of it
	last     *lastRecord
	problems []string
}

// lastRecord is what Record keeps of a program's checkpoint.
type lastRecord struct {
	Step    string `json:"step"`
	Started bool   `json:"started"`
	Wipe    *struct {
		Started bool `json:"started"`
	} `json:"wipe"`
}

// Start starts a Machine.
func Start(opts Options) (*Machine, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("installtest: listening: %w", err)
	}
	api, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("installtest: listening: %w", err)
	}
	m := &Machine{
		ln: ln, api: api, done: make(chan struct{}), opts: opts,
		system: SystemRunning, disks: "old",
		keys:   map[string]hostKeys{},
		users:  map[string]map[string][]string{},
		conns:  map[net.Conn]bool{},
		files:  map[string][]byte{},
		erased: map[string]bool{},
	}
	for _, s := range []string{SystemRunning, SystemInstalled} {
		if m.keys[s], err = newHostKeys(); err != nil {
			m.stopListening()
			return nil, err
		}
	}
	m.boot = newUUID()
	if err := m.SetDisks(DefaultSurvey()); err != nil {
		m.stopListening()
		return nil, err
	}
	if opts.Off {
		m.system = SystemOff
	}
	go m.serve()
	go m.serveTalos()
	return m, nil
}

func (m *Machine) stopListening() error { return errors.Join(m.ln.Close(), m.api.Close()) }

// Close stops the Machine: its listeners, its connections and a run.
func (m *Machine) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	close(m.done)
	m.dropLocked()
	return m.stopListening()
}

// newHostKeys makes a system's host keys.
func newHostKeys() (hostKeys, error) {
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return hostKeys{}, err
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return hostKeys{}, err
	}
	ed, err := ssh.NewSignerFromKey(edKey)
	if err != nil {
		return hostKeys{}, err
	}
	ec, err := ssh.NewSignerFromKey(ecKey)
	if err != nil {
		return hostKeys{}, err
	}
	return hostKeys{ed: ed, ec: ec}, nil
}

// Configure changes the Machine's options, the knobs a test turns
// meanwhile.
func (m *Machine) Configure(f func(o *Options)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f(&m.opts)
}

// Address is the machine's public address.
func (m *Machine) Address() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addressLocked()
}

func (m *Machine) addressLocked() string { return or(m.opts.Address, "203.0.113.10") }

// Listed is the machine as its provider lists it.
func (m *Machine) Listed() provider.Machine {
	m.mu.Lock()
	defer m.mu.Unlock()
	o := m.opts
	return provider.Machine{Provider: or(o.Provider, "installtest"), Account: or(o.Account, "one"), ID: or(o.ID, "1"), Name: or(o.Name, "web-01"), IPv4: m.addressLocked()}
}

// or returns s, or def when s is empty.
func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// System says what the machine runs: the system that answers, or why none
// does (SystemOff, SystemBooting, SystemStopping, SystemHalted).
func (m *Machine) System() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.settleLocked()
	return m.system
}

// Power is the machine's power state.
func (m *Machine) Power() provider.PowerState {
	if m.System() == SystemOff {
		return provider.PowerOff
	}
	return provider.PowerOn
}

// HostKey is the Ed25519 host key of a system: the rescue system's for
// its next boot while it is armed, else of its last boot, as UMP's rescue
// system's; nil for a system that has none yet.
func (m *Machine) HostKey(system string) ssh.PublicKey {
	keys := m.HostKeys(system)
	if len(keys) == 0 {
		return nil
	}
	return keys[0]
}

// HostKeys are the host keys of a system: Ed25519, then ECDSA.
func (m *Machine) HostKeys(system string) []ssh.PublicKey {
	m.mu.Lock()
	defer m.mu.Unlock()
	k, ok := m.keys[system]
	if !ok {
		return nil
	}
	return []ssh.PublicKey{k.ed.PublicKey(), k.ec.PublicKey()}
}

// Allow lets a key in to a system as user, the running system's root
// for one. The rescue system lets it in where it runs and at its next boot,
// until another arm.
func (m *Machine) Allow(system, user string, key ssh.PublicKey) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.allowLocked(system, user, key)
	if system == SystemRescue && m.rescueUsers != nil {
		allow(m.rescueUsers, user, key)
	}
}

func (m *Machine) allowLocked(system, user string, key ssh.PublicKey) {
	if m.users[system] == nil {
		m.users[system] = map[string][]string{}
	}
	allow(m.users[system], user, key)
}

// allow adds a key to those of user.
func allow(users map[string][]string, user string, key ssh.PublicKey) {
	if !slices.Contains(users[user], string(key.Marshal())) {
		users[user] = append(users[user], string(key.Marshal()))
	}
}

// Effects are the side effects so far, in order: arm, disarm, reset,
// power-on, power-off, shutdown (over SSH), entry (the jump into UMP's
// rescue system), install (the installer writes the disks; its plan is
// none), reboot (over SSH), wipe (the wipe script, unless it refused) and
// erase (one that began).
func (m *Machine) Effects() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.effects)
}

// Count is how often a side effect happened.
func (m *Machine) Count(name string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, e := range m.effects {
		if e == name {
			n++
		}
	}
	return n
}

// Spec is the specification the installer got last.
func (m *Machine) Spec() []byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.spec)
}

// Entries are the entry scripts' command lines, in order.
func (m *Machine) Entries() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.entries)
}

// Record gives the Machine the program's last record of its checkpoint:
// any value whose JSON has the checkpoint's step and started (a
// pkg/install Checkpoint). From then on, a side effect that comes
// without a record ahead of it, at its step and started, is listed in
// Problems: the arm, the shutdown and the reset at enter-provider-rescue,
// the jump at load-image, the installer at run-installer, the reboot (and
// a reset) at reboot, a reset at boot-from-disks (Provider.ArmReboots), and
// the wipe and the erase at in-rescue with the wipe started. A
// reset while the record is at in-rescue or done is the program's own, and
// not checked.
func (m *Machine) Record(cp any) {
	data, err := json.Marshal(cp)
	var last lastRecord
	if err == nil {
		err = json.Unmarshal(data, &last)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		m.problems = append(m.problems, fmt.Sprintf("a record that does not read: %v", err))
		return
	}
	m.last = &last
}

// Problems are the side effects that came without a record ahead of
// them (Record).
func (m *Machine) Problems() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.problems)
}

// sideLocked notes a side effect, checks it against the last record and
// has Options.Effect called once the lock is let go (unlock).
func (m *Machine) sideLocked(name string) {
	m.effects = append(m.effects, name)
	m.fire = append(m.fire, name)
	if m.last == nil {
		return
	}
	steps := map[string][]string{
		"arm":      {"enter-provider-rescue"},
		"shutdown": {"enter-provider-rescue"},
		"reset":    {"enter-provider-rescue", "boot-from-disks", "reboot"},
		"entry":    {"load-image"},
		"install":  {"run-installer"},
		"reboot":   {"reboot"},
	}[name]
	if name == "wipe" || name == "erase" {
		if m.last.Step != "in-rescue" || m.last.Wipe == nil || !m.last.Wipe.Started {
			m.problems = append(m.problems, fmt.Sprintf("%s while the last record is at %s, without the wipe started", name, m.last.Step))
		}
		return
	}
	if steps == nil || name == "reset" && (m.last.Step == "in-rescue" || m.last.Step == "done") {
		return
	}
	if !slices.Contains(steps, m.last.Step) || !m.last.Started {
		m.problems = append(m.problems, fmt.Sprintf("%s while the last record is at %s, started %v", name, m.last.Step, m.last.Started))
	}
}

// unlock lets the lock go and calls Options.Effect for the side effects
// noted meanwhile.
func (m *Machine) unlock() {
	fire, effect := m.fire, m.opts.Effect
	m.fire = nil
	m.mu.Unlock()
	if effect != nil {
		for _, name := range fire {
			effect(name)
		}
	}
}

// Arm arms the provider's rescue system for the next boot, with keys
// (authorized_keys lines) for root, and returns the host keys it will
// show (Ed25519, then ECDSA), for a fake provider to report. A rescue
// system that runs keeps its own.
func (m *Machine) Arm(keys []string) ([]ssh.PublicKey, error) {
	var parsed []ssh.PublicKey
	for _, k := range keys {
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k))
		if err != nil {
			return nil, fmt.Errorf("installtest: key %q: %w", k, err)
		}
		parsed = append(parsed, pk)
	}
	hk, err := newHostKeys()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.unlock()
	m.sideLocked("arm")
	m.armed = true
	m.keys[SystemRescue] = hk
	m.users[SystemRescue] = map[string][]string{}
	for _, pk := range parsed {
		m.allowLocked(SystemRescue, "root", pk)
	}
	return []ssh.PublicKey{hk.ed.PublicKey(), hk.ec.PublicKey()}, nil
}

// Disarm disarms the provider's rescue system.
func (m *Machine) Disarm() {
	m.mu.Lock()
	defer m.unlock()
	if m.armed {
		m.sideLocked("disarm")
		m.armed = false
		if m.rescueKeys != nil {
			m.keys[SystemRescue], m.users[SystemRescue] = *m.rescueKeys, m.rescueUsers
		}
	}
}

// Armed says whether the provider's rescue system is armed for the
// next boot.
func (m *Machine) Armed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.armed
}

// Reset resets the machine, also one that is off: it boots the armed
// rescue system once (the arm is used up), else its disks, also with
// RescueDoesNotStart; with ResetDoesNotTake nothing changes.
func (m *Machine) Reset() {
	m.mu.Lock()
	defer m.unlock()
	m.sideLocked("reset")
	if m.opts.ResetDoesNotTake {
		return
	}
	m.bootLocked()
}

// PowerOn switches a machine that is off on: it boots as Reset does.
func (m *Machine) PowerOn() {
	m.mu.Lock()
	defer m.unlock()
	if m.system != SystemOff {
		return
	}
	m.sideLocked("power-on")
	m.bootLocked()
}

// PowerOff switches the machine off; what runs in RAM is gone.
func (m *Machine) PowerOff() {
	m.mu.Lock()
	defer m.unlock()
	if m.system == SystemOff {
		return
	}
	m.sideLocked("power-off")
	m.dropLocked()
	m.forgetLocked()
	m.system, m.next = SystemOff, ""
}

// Cut drops every connection and lets no dial through for d, as a
// network that fails for a while; the machine runs on.
func (m *Machine) Cut(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cutUntil = time.Now().Add(d)
	m.dropLocked()
}

// bootLocked boots the machine: the armed rescue system (the arm is used
// up), else what is on the disks: the running system, the installed one,
// or nothing after an installer that failed.
func (m *Machine) bootLocked() {
	next := ""
	switch {
	case m.armed && !m.opts.RescueDoesNotStart:
		next, m.armed = SystemRescue, false
		hk := m.keys[SystemRescue]
		m.rescueKeys, m.rescueUsers = &hk, m.users[SystemRescue]
	case m.disks == "old", m.disks == "new" && m.opts.OldSystemStarts:
		next = SystemRunning
	case m.disks == "new" && m.inst.spec.isTalos() && m.opts.Talos != nil && m.opts.Talos.Answer == TalosNoTable:
	case m.disks == "new":
		next = SystemInstalled
	}
	m.goDownLocked(next)
}

// goDownLocked ends what runs and begins the boot of next.
func (m *Machine) goDownLocked(next string) {
	m.dropLocked()
	m.forgetLocked()
	m.system, m.next = SystemBooting, next
	m.bootDials = m.opts.BootDials
	if m.bootDials <= 0 {
		m.bootDials = 2
	}
	m.bootStart = time.Now()
	m.boot = newUUID()
}

// forgetLocked forgets what UMP's rescue system holds in RAM, and the
// provider's.
func (m *Machine) forgetLocked() {
	m.erases, m.eraseTurn = nil, 0
	m.installer, m.run, m.rec, m.attached, m.planFile = false, nil, nil, false, nil
	clear(m.files)
	m.runs++
}

// settleLocked ends a boot whose dials were refused, or whose time
// passed, and a shutdown whose time passed.
func (m *Machine) settleLocked() {
	if m.system == SystemStopping && m.opts.ShutdownTime >= 0 && time.Since(m.stopping) >= max(m.opts.ShutdownTime, 100*time.Millisecond) {
		m.system = SystemHalted
	}
	if m.system != SystemBooting || m.next == "" {
		return
	}
	bootTime := m.opts.BootTime
	if bootTime <= 0 {
		bootTime = time.Second
	}
	if m.bootDials <= 0 || time.Since(m.bootStart) >= bootTime {
		m.system, m.next = m.next, ""
	}
}

// dropLocked closes every connection.
func (m *Machine) dropLocked() {
	for c := range m.conns {
		c.Close()
	}
	clear(m.conns)
}

// Dial routes the machine's address to its SSH server while a system
// answers there: port 22, the running system's RunningPort, and port 50000
// alone of an installed Talos. Other addresses have no route; a machine that
// boots or shuts down refuses, and one that is halted or off does not answer
// (a timeout).
func (m *Machine) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	m.mu.Lock()
	if err != nil || host != m.addressLocked() {
		m.mu.Unlock()
		return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("no route to host")}
	}
	refused := &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	m.settleLocked()
	switch {
	case m.closed:
		m.mu.Unlock()
		return nil, refused
	case time.Now().Before(m.cutUntil):
		m.mu.Unlock()
		return nil, &net.OpError{Op: "dial", Net: network, Err: errDialTimeout}
	case m.system == SystemBooting:
		m.settleLocked()
		if m.system == SystemBooting {
			if m.bootDials > 0 {
				m.bootDials--
			}
			m.mu.Unlock()
			return nil, refused
		}
	case m.system == SystemStopping:
		m.mu.Unlock()
		return nil, refused
	case m.system == SystemOff, m.system == SystemHalted:
		m.mu.Unlock()
		return nil, &net.OpError{Op: "dial", Net: network, Err: errDialTimeout}
	}
	ln, want := m.ln, 22
	if m.system == SystemRunning && m.opts.RunningPort != 0 {
		want = m.opts.RunningPort
	}
	if t := m.talosLocked(); t != nil {
		if ln, want = m.api, iinst.TalosPort; t.Answer == TalosSilent {
			want = 0
		}
	}
	m.mu.Unlock()
	if port != strconv.Itoa(want) {
		return nil, refused
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", ln.Addr().String())
}

// errDialTimeout is the error of a dial the network does not answer.
var errDialTimeout = timeoutError{}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// serve takes the connections, each to the system that runs then.
func (m *Machine) serve() {
	for {
		conn, err := m.ln.Accept()
		if err != nil {
			return
		}
		m.mu.Lock()
		system := m.system
		if m.closed || !answering(system) {
			m.mu.Unlock()
			conn.Close()
			continue
		}
		m.conns[conn] = true
		cfg := m.configLocked(system)
		m.mu.Unlock()
		go m.serveConn(conn, system, cfg)
	}
}

// answering says whether a system takes connections.
func answering(system string) bool {
	switch system {
	case SystemOff, SystemBooting, SystemStopping, SystemHalted:
		return false
	}
	return true
}

// configLocked is the server's configuration for a connection to a
// system: its host keys, and the keys it lets in.
func (m *Machine) configLocked(system string) *ssh.ServerConfig {
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(meta ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			users := m.users[system]
			if system == SystemRescue && m.rescueKeys != nil {
				users = m.rescueUsers
			}
			if slices.Contains(users[meta.User()], string(k.Marshal())) {
				return nil, nil
			}
			return nil, errors.New("key refused")
		},
	}
	hk, ok := m.keys[system]
	if !ok {
		hk, _ = newHostKeys()
		m.keys[system] = hk
	}
	if system == SystemRescue && m.rescueKeys != nil {
		hk = *m.rescueKeys
	}
	cfg.AddHostKey(hk.ed)
	cfg.AddHostKey(hk.ec)
	return cfg
}

// result is how a command ends: its exit status, or a dropped
// connection. last ends the connection after the status.
type result struct {
	status     int
	drop, last bool
}

func (m *Machine) serveConn(conn net.Conn, system string, cfg *ssh.ServerConfig) {
	defer func() {
		m.mu.Lock()
		delete(m.conns, conn)
		m.mu.Unlock()
		conn.Close()
	}()
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	go func() {
		for r := range reqs {
			if r.WantReply {
				r.Reply(false, nil)
			}
		}
	}()
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				if r.Type != "exec" {
					r.Reply(false, nil)
					continue
				}
				var p struct{ Command string }
				ssh.Unmarshal(r.Payload, &p)
				r.Reply(true, nil)
				go func() {
					c := &Command{System: system, User: sc.User(), Line: p.Command, Stdin: ch, Stdout: ch, Stderr: ch.Stderr(), conn: conn}
					res := m.exec(c)
					if res.drop {
						conn.Close()
						return
					}
					var b [4]byte
					binary.BigEndian.PutUint32(b[:], uint32(res.status))
					ch.SendRequest("exit-status", false, b[:])
					ch.Close()
					if res.last {
						// the client reads the status, and hangs up itself
						gone := make(chan struct{})
						go func() { sc.Wait(); close(gone) }()
						select {
						case <-gone:
						case <-time.After(100 * time.Millisecond):
						}
						conn.Close()
					}
				}()
			}
		}()
	}
}

// exec runs a command in a system.
func (m *Machine) exec(c *Command) result {
	m.mu.Lock()
	hook := m.opts.Exec
	m.mu.Unlock()
	var script []byte
	if c.Line == iinst.WipeCommand || c.Line == disks.Command {
		// a script on stdin: read whole, for the hook and for the answer
		script, _ = io.ReadAll(io.LimitReader(c.Stdin, 1<<20))
		c.Stdin = bytes.NewReader(script)
	}
	if hook != nil {
		if status, ok := hook(c); ok {
			return result{status: status, drop: status < 0}
		}
	}
	cmd, image := c.Line, c.System == SystemImage
	switch {
	case cmd == disks.Command:
		return m.lookAt(c)
	case cmd == iinst.BootIDCommand:
		m.mu.Lock()
		fmt.Fprintln(c.Stdout, m.boot)
		m.mu.Unlock()
		return result{}
	case cmd == iinst.HaltCommand(false, c.User != "root"):
		return m.halt(c)
	case cmd == iinst.KeepPlanCommand && image:
		return m.readPlan(c)
	case cmd == iinst.WipeCommand && c.System == SystemRescue && bytes.HasPrefix(script, []byte(iinst.WipeHead+"\n")):
		return m.wipe(c)
	case cmd == iinst.EraseCommand && c.System == SystemRescue && bytes.HasPrefix(script, []byte(iinst.EraseHead+"\n")):
		return m.erase(c, string(script))
	case cmd == iinst.RescueProbe, cmd == iinst.DirectProbe:
		uid := "0"
		if c.User != "root" {
			uid = "1000"
		}
		if cmd == iinst.DirectProbe {
			fmt.Fprintf(c.Stdout, "%s\nsudo\nLinux\n", uid)
			return result{}
		}
		fmt.Fprintf(c.Stdout, "%s\n%s\n%s\nLinux\n%s", iinst.RescueAnswerHead, uid, m.prettyName(c.System), m.root(c.System))
		return result{}
	case strings.Contains(cmd, "kexec-into-rescue.sh"):
		return m.entry(c)
	case cmd == iinst.VersionCommand:
		if !image {
			// the command's exit status is its last part's
			fmt.Fprintln(c.Stderr, "cat: /etc/ump-rescue-version: No such file or directory")
			return result{}
		}
		m.mu.Lock()
		v, word := or(m.opts.ImageVersion, "2026.12.01"), m.word
		if m.opts.OtherWord {
			word = iinst.NewWord()
		}
		if m.opts.NoWord {
			word = ""
		}
		m.mu.Unlock()
		fmt.Fprintln(c.Stdout, v)
		if word != "" {
			fmt.Fprintln(c.Stdout, "word "+word)
		}
		return result{}
	case cmd == iinst.RunnerStatusCommand:
		fmt.Fprintln(c.Stdout, m.runnerState(image))
		return result{}
	case cmd == iinst.InstallerRunning:
		m.mu.Lock()
		running := image && (m.attached || m.run != nil && !m.run.exited)
		m.mu.Unlock()
		if running {
			return result{}
		}
		return result{status: 1}
	case cmd == iinst.RecordCommand && image:
		m.mu.Lock()
		rec, noKeys := m.rec, m.opts.NoRecordKeys
		m.mu.Unlock()
		if rec != nil {
			if !noKeys {
				for _, k := range rec.keys {
					fmt.Fprintf(c.Stdout, "key %s\n", k)
				}
			}
			for _, k := range sortedKeys(rec.facts) {
				fmt.Fprintf(c.Stdout, "fact %s=%s\n", k, rec.facts[k])
			}
		}
		return result{}
	case image && (cmd == iinst.TalosClean || cmd == iinst.TalosCleanSent):
		return m.clean(cmd == iinst.TalosClean)
	case strings.HasPrefix(cmd, iinst.RunnerPath+" start ") && image && m.hasRunner():
		return m.start(c)
	case strings.HasPrefix(cmd, iinst.RunnerPath+" log ") && image && m.hasRunner():
		return m.log(c)
	case strings.Contains(cmd, "cat > "+iinst.SpecPath) && strings.Contains(cmd, `bash "$f"`) && image:
		return m.installAttached(c)
	case strings.Contains(cmd, "cat > "+iinst.SpecPath) && image:
		return m.prepare(c)
	case strings.HasPrefix(cmd, "f="+iinst.InstallerPath+"; ") && image:
		return m.fetch(c)
	case cmd == iinst.RebootCommand:
		m.mu.Lock()
		m.sideLocked("reboot")
		m.bootLocked()
		m.unlock()
		return result{drop: true}
	case cmd == iinst.SystemQuery:
		m.mu.Lock()
		facts := m.installedFacts()
		m.mu.Unlock()
		if c.System != SystemInstalled || facts == nil {
			return result{status: 1}
		}
		var line strings.Builder
		for _, k := range sortedKeys(facts) {
			fmt.Fprintf(&line, "%s=%s ", k, facts[k])
		}
		fmt.Fprintf(c.Stdout, "%s\n%s\n%s\n", m.prettyName(SystemInstalled), facts["root"], line.String())
		return result{}
	}
	fmt.Fprintf(c.Stderr, "sh: 1: %s: not found\n", strings.Fields(cmd + " ?")[0])
	return result{status: 127}
}

// installed holds what the installer put on the disks: the
// specification it installed, and its facts.
type installed struct {
	spec  installSpec
	facts map[string]string
}

// hasRunner says whether UMP's rescue system has the runner.
func (m *Machine) hasRunner() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.opts.NoRunner
}

// runnerState is the answer to RunnerStatusCommand.
func (m *Machine) runnerState(image bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case !image || m.opts.NoRunner:
		return "absent"
	case m.run == nil:
		return "none"
	case !m.run.exited:
		return "running " + m.run.id
	}
	return fmt.Sprintf("exited %s %d", m.run.id, m.run.status)
}

// diskRescue says whether the provider's rescue system runs from a disk.
func (m *Machine) diskRescue() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opts.RescueRoot == RootOnDisk
}

// root is the line in which a system says what its / is on, as the last
// part of iinst.RescueProbe writes it.
func (m *Machine) root(system string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case system == SystemImage, system == SystemRescue && m.opts.RescueRoot == RootInMemory:
		return "memory\n"
	case system == SystemRescue && m.opts.RescueRoot == RootUnknown:
		return ""
	}
	return "disk ext4 on /dev/sda1\n"
}

// prettyName is the PRETTY_NAME of a system.
func (m *Machine) prettyName(system string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch system {
	case SystemRunning:
		return or(m.opts.RunningOS, "Ubuntu 24.04.3 LTS")
	case SystemRescue:
		return "Debian GNU/Linux 12 (bookworm)"
	case SystemImage:
		return "Debian GNU/Linux 13 (trixie)"
	}
	if m.inst == nil {
		return ""
	}
	os := m.inst.spec.OS
	if v, ok := strings.CutPrefix(os, "ubuntu-"); ok {
		return "Ubuntu " + v + " LTS"
	}
	if v, ok := strings.CutPrefix(os, "debian-"); ok {
		return "Debian GNU/Linux " + v
	}
	return os
}

var (
	keyArg  = regexp.MustCompile(`-K '([^']*)'`)
	wordArg = regexp.MustCompile(` -c ump\.nonce=([0-9a-f]{32})( |$)`)
)

// entry runs the entry script: as its outcome says, it jumps into UMP's
// rescue system, which takes root's keys of the system it starts from
// and the -K keys, has the word of -c on its kernel command line, and
// makes new host keys.
func (m *Machine) entry(c *Command) result {
	m.mu.Lock()
	m.entries = append(m.entries, c.Line)
	mode := m.opts.Entry
	m.mu.Unlock()
	switch mode {
	case FetchFail:
		fmt.Fprintln(c.Stderr, "curl: (22) The requested URL returned error: 403")
		return result{status: 22}
	case Refuse:
		fmt.Fprint(c.Stdout, "==> downloading the rescue image for amd64\n==> verifying checksums\n")
		fmt.Fprint(c.Stderr, "this machine has 900 MB of memory; the UMP rescue image needs 1400 MB to boot\nstopped before the jump; the running system is untouched (--ignore-memory jumps anyway)\n")
		return result{status: 3}
	case Fail:
		fmt.Fprint(c.Stdout, "==> downloading the rescue image for amd64\n")
		fmt.Fprint(c.Stderr, "download failed: manifest.json (HTTP 404)\n")
		return result{status: 1}
	case LoseConnection:
		fmt.Fprint(c.Stdout, "==> downloading the rescue image for amd64\n")
		return result{drop: true}
	}
	hk, err := newHostKeys()
	if err != nil {
		fmt.Fprintln(c.Stderr, err)
		return result{status: 1}
	}
	m.mu.Lock()
	address := m.addressLocked()
	m.mu.Unlock()
	fmt.Fprint(c.Stdout, "==> downloading the rescue image for amd64\n==> verifying checksums\n==> memory: 4096 MB, the image needs 1400 MB\n"+iinst.BootMarker+"; reconnect as root@"+address+"\n")
	command := c.Line
	if rest, ok := strings.CutPrefix(command, "sudo -n sh -c '"); ok {
		command = strings.ReplaceAll(strings.TrimSuffix(rest, "'"), `'\''`, "'")
	}
	m.mu.Lock()
	defer m.unlock()
	m.sideLocked("entry")
	keys := slices.Clone(m.users[c.System]["root"])
	m.users[SystemImage] = map[string][]string{"root": keys}
	for _, match := range keyArg.FindAllStringSubmatch(command, -1) {
		if pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(match[1])); err == nil {
			m.allowLocked(SystemImage, "root", pk)
		}
	}
	m.word = ""
	if match := wordArg.FindStringSubmatch(command); match != nil {
		m.word = match[1]
	}
	m.goDownLocked(SystemImage)
	m.keys[SystemImage] = hk
	return result{drop: true}
}

// installSpec is what the fake reads of the installer's specification.
type installSpec struct {
	OS       string `json:"os"`
	Hostname string `json:"hostname"`
	Users    []struct {
		Name string   `json:"name"`
		Sudo bool     `json:"sudo"`
		Keys []string `json:"keys"`
	} `json:"users"`
	Disks      []string            `json:"disks"`
	Erase      []string            `json:"erase"`
	Expect     *profile.ExpectSpec `json:"expect"`
	TableGUIDs map[string]string   `json:"table_guids"`
	Talos      json.RawMessage     `json:"talos"`
}

// admin is the specification's administrator: the first user with sudo,
// else root.
func (s installSpec) admin() string {
	for _, u := range s.Users {
		if u.Sudo {
			return u.Name
		}
	}
	return "root"
}

// installLocked puts the new system on the disks, as the installer
// does: its users and keys, new host keys, and the record. keep is the plan
// of an installer that keeps the data, else nil.
func (m *Machine) installLocked(spec installSpec, keep *keepPlan) error {
	hk, err := newHostKeys()
	if err != nil {
		return err
	}
	root := "/dev/mapper/vg0-root"
	if keep != nil {
		root, err = keep.Root.Device, m.keepLocked(spec, keep, true)
	} else {
		err = m.writeLocked(spec, true)
	}
	if err != nil {
		return err
	}
	m.disks = "new"
	m.keys[SystemInstalled] = hk
	m.users[SystemInstalled] = map[string][]string{}
	for _, u := range spec.Users {
		for _, line := range u.Keys {
			if pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line)); err == nil {
				m.allowLocked(SystemInstalled, u.Name, pk)
			}
		}
	}
	facts := map[string]string{
		"os": spec.OS, "hostname": spec.Hostname, "admin": spec.admin(),
		"image_version": "2026.11.01", "image_kernel": "6.17.0-8-generic",
		"root": root, "interfaces": "eth0=52:54:00:12:34:56",
	}
	if spec.isTalos() {
		// no users, no SSH, and nothing of it can be read afterwards
		facts = talosFacts(spec, m.arrayLocked(spec))
		m.inst, m.rec = &installed{spec: spec, facts: facts}, &record{facts: facts}
		return nil
	}
	m.inst = &installed{spec: spec, facts: facts}
	comment := " root@" + or(spec.Hostname, "localhost")
	m.rec = &record{keys: []string{
		strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hk.ed.PublicKey()))) + comment,
		strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hk.ec.PublicKey()))) + comment,
	}, facts: facts}
	return nil
}

// installedFacts are the facts of the installed system, nil when there
// is none.
func (m *Machine) installedFacts() map[string]string {
	if m.inst == nil || m.disks != "new" {
		return nil
	}
	return m.inst.facts
}

// The installer's lines, by its outcome.
var (
	linesDone    = []string{"==> writing begins", "==> wiping the disks", "==> partitioning /dev/nvme0n1", "==> unpacking the OS image", "==> installing the boot loader", "==> done"}
	linesFailed  = []string{"==> writing begins", "==> wiping the disks", "==> partitioning /dev/nvme0n1", "==> unpacking the OS image", "install.sh: mkfs.ext4 /dev/vg0/root failed"}
	linesRefused = []string{"==> reading the specification", "install.sh: no disk matches the layout lvm-raid1 (it needs 2, the machine has 1)", "install.sh: nothing was written to the disks"}
)

// failLocked leaves the disks as an installer that failed after it began to
// write: nothing starts from them.
func (m *Machine) failLocked(spec installSpec, keep *keepPlan) {
	m.disks = "broken"
	write := func() error { return m.writeLocked(spec, false) }
	if keep != nil {
		write = func() error { return m.keepLocked(spec, keep, false) }
	}
	if err := write(); err != nil {
		m.problems = append(m.problems, err.Error())
	}
}

// installAttached runs the installer attached to the session, as UMP's
// rescue system without the runner does: the specification on stdin.
func (m *Machine) installAttached(c *Command) result {
	data, _ := io.ReadAll(c.Stdin)
	var spec installSpec
	json.Unmarshal(data, &spec)
	_, line, _ := strings.Cut(c.Line, `; bash "$f" `)
	m.mu.Lock()
	m.spec, m.files[iinst.SpecPath] = data, data
	mode := m.opts.Install
	args, why := m.opts.readArgs(words(line))
	if strings.Contains(c.Line, "rm -f "+iinst.KeepPlanPath) {
		m.planFile = nil
	}
	m.mu.Unlock()
	switch {
	case mode == FetchFail:
		fmt.Fprintln(c.Stderr, "curl: (22) The requested URL returned error: 404")
		return result{status: 22}
	case why != "":
		writeLines(c, []string{why, linesRefused[2]})
		return result{status: 2}
	case args.plan != "":
		return m.makePlan(c, args, spec)
	case mode == Refuse:
		writeLines(c, linesRefused)
		return result{status: 2}
	}
	var keep *keepPlan
	if args.keep {
		keep, why = m.confirmed(args, spec)
	}
	m.mu.Lock()
	if !args.keep {
		why = m.refusedLocked(spec, args.checked)
	}
	if why != "" {
		m.mu.Unlock()
		writeLines(c, []string{why, linesRefused[2]})
		return result{status: 2}
	}
	done, failed := linesOf(spec, keep)
	m.sideLocked("install")
	m.attached = true
	m.unlock()
	defer func() {
		m.mu.Lock()
		m.attached = false
		m.mu.Unlock()
	}()
	switch mode {
	case Fail:
		writeLines(c, failed)
		m.mu.Lock()
		m.failLocked(spec, keep)
		m.mu.Unlock()
		return result{status: 1}
	case LoseConnection:
		writeLines(c, done[:4])
		m.mu.Lock()
		m.failLocked(spec, keep)
		m.mu.Unlock()
		return result{drop: true}
	}
	writeLines(c, done)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.installLocked(spec, keep); err != nil {
		fmt.Fprintln(c.Stderr, err)
		return result{status: 1}
	}
	return result{}
}

// writeLines writes the installer's lines: "==> " lines to stdout, its
// errors to stderr.
func writeLines(c *Command, lines []string) {
	for _, l := range lines {
		if strings.HasPrefix(l, "==> ") {
			fmt.Fprintln(c.Stdout, l)
		} else {
			fmt.Fprintln(c.Stderr, l)
		}
	}
}

// prepare takes the specification, and fetches the installer where the same
// command does, for the runner's start.
func (m *Machine) prepare(c *Command) result {
	data, _ := io.ReadAll(c.Stdin)
	m.mu.Lock()
	m.spec, m.files[iinst.SpecPath] = data, data
	m.mu.Unlock()
	if !strings.Contains(c.Line, iinst.InstallerPath) {
		return result{}
	}
	return m.fetch(c)
}

// fetch fetches the installer.
func (m *Machine) fetch(c *Command) result {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.opts.Install == FetchFail {
		fmt.Fprintln(c.Stderr, "curl: (22) The requested URL returned error: 404")
		return result{status: 22}
	}
	m.installer = true
	return result{}
}

// start is the runner's start: it runs the installer apart from the
// session, for RunTime, while its log grows.
func (m *Machine) start(c *Command) result {
	f := words(c.Line)
	if len(f) < 3 || !iinst.RunID(f[2]) {
		fmt.Fprintln(c.Stderr, "usage: ump-install-run start ID [ARGS] | status | log OFFSET")
		return result{status: 2}
	}
	id := f[2]
	var spec installSpec
	var keep *keepPlan
	m.mu.Lock()
	json.Unmarshal(m.spec, &spec)
	args, why := m.opts.readArgs(f[3:])
	mode := m.opts.Install
	m.mu.Unlock()
	if why == "" && args.keep && mode != Refuse {
		keep, why = m.confirmed(args, spec)
	}
	m.mu.Lock()
	defer m.unlock()
	switch {
	case m.run != nil && !m.run.exited:
		fmt.Fprintf(c.Stdout, "running %s\n", m.run.id)
		return result{status: iinst.RunnerBusy}
	case !m.installer:
		fmt.Fprintf(c.Stderr, "ump-install-run: no installer at %s\n", iinst.InstallerPath)
		return result{status: 1}
	}
	if p, _ := spec.talosPart(false); p != nil {
		m.files[configFile] = p.MachineConfig
	}
	lines := linesRefused
	if why == "" && !args.keep && mode != Refuse {
		why = m.refusedLocked(spec, args.checked)
	}
	if why != "" {
		mode, lines = Refuse, []string{linesRefused[0], why, linesRefused[2]}
	}
	if mode != Refuse {
		m.sideLocked("install")
	}
	r := &runState{id: id}
	m.run = r
	runTime := m.opts.RunTime
	if runTime <= 0 {
		runTime = 300 * time.Millisecond
	}
	go m.play(r, m.runs, mode, lines, spec, keep, runTime)
	fmt.Fprintf(c.Stdout, "started %s\n", id)
	return result{}
}

// play plays a detached run: its lines over runTime, then its end; refused
// are the lines of one that refuses, keep is the plan of one that keeps the
// data.
func (m *Machine) play(r *runState, gen int, mode Outcome, refused []string, spec installSpec, keep *keepPlan, runTime time.Duration) {
	lines, failed := linesOf(spec, keep)
	status := 0
	switch mode {
	case Refuse:
		lines, status = refused, 2
	case Fail:
		lines, status = failed, 1
	}
	pause := runTime / time.Duration(len(lines)+1)
	for i, l := range lines {
		select {
		case <-m.done:
			return
		case <-time.After(pause):
		}
		m.mu.Lock()
		if m.runs != gen {
			m.mu.Unlock()
			return
		}
		r.log = append(r.log, l+"\n"...)
		if mode == LoseConnection && i == len(lines)/2 {
			// the network drops every connection; the run goes on
			m.dropLocked()
		}
		m.mu.Unlock()
	}
	select {
	case <-m.done:
		return
	case <-time.After(pause):
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.runs != gen {
		return
	}
	switch mode {
	case Refuse:
	case Fail:
		m.failLocked(spec, keep)
	default:
		if err := m.installLocked(spec, keep); err != nil {
			r.log = append(r.log, "install.sh: "+err.Error()+"\n"...)
			status = 1
		}
	}
	r.exited, r.status = true, status
}

// log is the runner's log command: the run's output from an offset,
// MaxLogChunk at most.
func (m *Machine) log(c *Command) result {
	f := strings.Fields(c.Line)
	off, err := strconv.ParseInt(f[len(f)-1], 10, 64)
	if err != nil || off < 0 {
		fmt.Fprintln(c.Stderr, "usage: ump-install-run log OFFSET")
		return result{status: 2}
	}
	m.mu.Lock()
	var out []byte
	if m.run != nil && off < int64(len(m.run.log)) {
		out = bytes.Clone(m.run.log[off:min(int64(len(m.run.log)), off+iinst.MaxLogChunk)])
	}
	m.mu.Unlock()
	c.Stdout.Write(out)
	return result{}
}

// wipe answers the wipe script as Options.Wipe says: a refusal changes
// nothing; else the disks are wiped (nothing boots from them any more),
// and their lines come, or the connection drops half-way.
func (m *Machine) wipe(c *Command) result {
	m.mu.Lock()
	a := m.opts.Wipe
	m.mu.Unlock()
	disks := a.Disks
	if disks == nil {
		disks = DefaultDisks()
	}
	if a.Status == iinst.WipeRefused {
		fmt.Fprintln(c.Stderr, "ump-wipe: refused: "+or(a.Reason, "/ is on one of the disks (/dev/sda2): the provider's rescue system must run from memory")+"; nothing was changed")
		return result{status: a.Status}
	}
	m.mu.Lock()
	m.sideLocked("wipe")
	m.disks = "wiped"
	var failed []string
	for _, d := range disks {
		if d.Signatures == iinst.SignaturesFailed {
			failed = append(failed, d.Path)
		}
	}
	if err := m.wipedLocked(failed); err != nil {
		m.problems = append(m.problems, err.Error())
	}
	m.unlock()
	fmt.Fprintln(c.Stdout, iinst.WipeCountLine(len(disks)))
	for i, d := range disks {
		if a.Drop && i == len(disks)/2 {
			return result{drop: true}
		}
		wd := iinst.WipeDisk{Path: d.Path, Size: d.Size, Model: d.Model, Serial: d.Serial, Signatures: d.Signatures, Discard: d.Discard}
		fmt.Fprintln(c.Stdout, iinst.WipedLine(wd))
		fmt.Fprintln(c.Stdout, iinst.WipeDiskLine(wd))
	}
	if a.Reason != "" {
		fmt.Fprintln(c.Stderr, "ump-wipe: "+a.Reason)
	}
	return result{status: a.Status}
}

// sortedKeys are a map's keys in order.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
