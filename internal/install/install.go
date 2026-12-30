// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package install is what ump's CLI and its installation library
// (pkg/install) share: the shell commands ump runs on a server on the way
// to a new system, what their exit statuses and output mean, and the
// provider calls around them. The CLI runs the commands with OpenSSH, the
// library over its own SSH transport; both read the outcomes here, so
// that they agree on what a status means. The wipe of a server's disks
// (WipeScript) is the library's alone, here so that its fakes answer it.
package install

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ofzhur/ump/internal/provider"
)

// BootMarker is the line the entry script prints right before it jumps
// into the UMP rescue system.
const BootMarker = "==> booting into the UMP rescue system"

// SpecPath is where the installer's specification is put in the rescue
// system, and InstallerPath where the installer is fetched to.
const (
	SpecPath      = "/tmp/ump-install.json"
	InstallerPath = "/tmp/ump-install.sh"
)

// RebootCommand reboots the UMP rescue system into what is on the disks.
const RebootCommand = "systemctl reboot"

// SystemQuery asks an installed system what it runs: its PRETTY_NAME,
// the device of its root file system and /etc/ump/install on one line.
// findmnt is Linux's; FreeBSD's mount -p prints the mounted file systems
// as fstab has them.
const SystemQuery = `sed -n 's/^PRETTY_NAME=//p' /etc/os-release | tr -d '"'; { findmnt -no SOURCE / 2>/dev/null || mount -p 2>/dev/null | awk '$2 == "/" {print $1}'; }; cat /etc/ump/install 2>/dev/null | tr '\n' ' '`

// ShellJoin renders argv for a shell, quoting what needs it.
func ShellJoin(argv []string) string {
	parts := make([]string, len(argv))
	for i, a := range argv {
		if a == "" || strings.ContainsAny(a, " \t'\"$`\\|&;<>()*?[]#~") {
			parts[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

// FetchAndRun is a shell command that fetches a script from the storage
// (with curl, or wget where there is no curl) to path on the machine and
// runs it with args. A failed fetch is tried again for half a minute: a
// rescue system that has just come up answers SSH before its resolver
// reaches a DNS server. The fetch's own exit status is the command's
// when every try failed.
func FetchAndRun(url, path string, args []string) string {
	return fetchRun("f="+path, url, args)
}

// fetchRun is FetchAndRun with the file the script goes to set by setup,
// a shell command that sets $f.
func fetchRun(setup, url string, args []string) string {
	return fetchTo(setup, url) + `; bash "$f" ` + ShellJoin(args)
}

// entrySetup puts the entry script into a new directory of its own
// (mktemp -d: the user's alone), not at a fixed path in /tmp: the
// running system it runs on may have other users, and one of them could
// make that file first, keep it writable and change the script between
// the fetch and bash, which runs it as root.
const entrySetup = `d=$(mktemp -d) || exit 1; f="$d/kexec-into-rescue.sh"`

// EntryCommand is what runs on a machine to load the UMP rescue image:
// the entry script, fetched from the image's base URL, with the base
// URL, the hostname and the keys to carry over; through sudo for a user
// that is not root. cmdline is EntryScriptCommand's.
func EntryCommand(url, hostname string, keys []provider.PublicKey, cmdline string, sudo bool) string {
	return EntryScriptCommand(url+"/kexec-into-rescue.sh", url, hostname, keys, cmdline, sudo)
}

// EntryScriptCommand is EntryCommand with the entry script fetched from
// script: a version of the image (<base>/v/<version>) is loaded by the
// script of the base URL, the only place the storage has it. The script
// is fetched into a new private directory, and the command ends with its
// exit status. cmdline is what the script appends to the kernel command
// line of the rescue system (WordCmdline); empty: nothing.
func EntryScriptCommand(script, url, hostname string, keys []provider.PublicKey, cmdline string, sudo bool) string {
	args := []string{"-u", url}
	if hostname != "" {
		args = append(args, "-H", hostname)
	}
	for _, k := range keys {
		args = append(args, "-K", k.Data)
	}
	if cmdline != "" {
		args = append(args, "-c", cmdline)
	}
	cmd := fetchRun(entrySetup, script, args)
	if sudo {
		return "sudo -n sh -c " + ShellJoin([]string{cmd})
	}
	return cmd
}

// EnsureKeysCommand is a shell command prefix that adds the keys to
// root's authorized_keys on the machine, those that are not there yet;
// empty without keys.
func EnsureKeysCommand(keys []provider.PublicKey) string {
	if len(keys) == 0 {
		return ""
	}
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, ShellJoin([]string{k.Data}))
	}
	return `mkdir -p -m 700 /root/.ssh && touch /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys && for k in ` + strings.Join(parts, " ") + `; do grep -qxF "$k" /root/.ssh/authorized_keys || echo "$k" >> /root/.ssh/authorized_keys; done; `
}

// InstallerCommand is what runs in the UMP rescue system to install: the
// keys go into root's authorized_keys (so that the rescue system stays
// reachable with them while the installation runs), first runs (a shell
// command ending in "; " or " && ", or empty), the specification is
// written from stdin to SpecPath (writeSpec), and the installer is fetched
// from the storage and run with --spec and args.
func InstallerCommand(storage string, keys []provider.PublicKey, first string, args []string) string {
	installer := storage + "/install/install.sh"
	return EnsureKeysCommand(keys) + first + writeSpec + " && " + FetchAndRun(installer, InstallerPath, append([]string{"--spec", SpecPath}, args...))
}

// StartCommand runs the installer that FetchCommand fetched, with --spec and
// args: the last part of InstallerCommand, whose first ones have commands of
// their own for Talos (SendTalos).
func StartCommand(args []string) string {
	return "bash " + InstallerPath + " " + ShellJoin(append([]string{"--spec", SpecPath}, args...))
}

// RescueHostname is the hostname the rescue system gets: the server's
// name when it is a valid hostname (lower-cased), otherwise nothing,
// which leaves the name of the system the jump started from.
func RescueHostname(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if provider.CheckHostname(n) != nil {
		return ""
	}
	return n
}

// EntryResult is what came of the entry script (EntryCommand).
type EntryResult int

const (
	// EntryJumped: the script reported the jump; the connection then
	// drops with the old kernel.
	EntryJumped EntryResult = iota
	// EntryLost: the connection ended (status 255) before the script
	// reported the jump.
	EntryLost
	// EntryNoScript: no line of the script came: the server could not
	// fetch it from the image's base URL.
	EntryNoScript
	// EntryNoMemory: the script stopped before the jump (status 3)
	// because the machine has too little memory for the image; nothing
	// was changed.
	EntryNoMemory
	// EntryFailed: the script failed (another status).
	EntryFailed
	// EntryNoJump: the script ended with status 0 without the jump.
	EntryNoJump
)

// Entry reads the outcome of the entry script from its output and exit
// status.
func Entry(out string, status int) EntryResult {
	return EntryOutcome(strings.Contains(out, BootMarker), strings.Contains(out, "==> "), status)
}

// EntryOutcome is Entry from what the output held: the jump's marker
// (BootMarker), and a "==> " line of the script's progress. A reader
// that does not keep the whole output (pkg/install) gives these.
func EntryOutcome(jumped, progressed bool, status int) EntryResult {
	switch {
	case jumped:
		return EntryJumped
	case status == 255:
		return EntryLost
	case !progressed:
		return EntryNoScript
	case status == 3:
		return EntryNoMemory
	case status != 0:
		return EntryFailed
	}
	return EntryNoJump
}

// InstallerResult is what came of the installer (InstallerCommand).
type InstallerResult int

const (
	// InstallerDone: the installer ended with status 0.
	InstallerDone InstallerResult = iota
	// InstallerLost: the connection ended during the installation
	// (status 255); the server is in the rescue system, and the disks
	// may be written.
	InstallerLost
	// InstallerMissing: no line of the installer came and its status is
	// none of its own: the rescue system could not fetch it from the
	// storage. Nothing was changed.
	InstallerMissing
	// InstallerRefused: the installer stopped before anything was
	// written to the disks (status 2, and no line of its said that writing
	// begins): it refused the specification or the machine, or could not
	// fetch the manifest or the image.
	InstallerRefused
	// InstallerFailed: the installation failed after writing had begun
	// (status 1), or may have (another status after the installer's own
	// lines, or a 2 after the line that says that writing begins).
	InstallerFailed
)

// WritingBegins says whether a line of the installer's output means that
// it writes to the disks from there on: the line every way has, the one
// keep-data has beside it, and the one before the wipe, which an
// installer from before the first has alone. The line is compared whole.
func WritingBegins(line string) bool {
	switch strings.TrimRight(line, "\r\n") {
	case "==> writing begins", "==> keep-data: writing begins", "==> wiping the disks":
		return true
	}
	return false
}

// NothingWritten says whether a line of the installer's output is the
// one it adds after its reason when it stops before it writes: it is no
// reason itself. (An older installer has it with keep-data's name, for
// keep-data alone.)
func NothingWritten(line string) bool {
	switch strings.TrimRight(line, "\r\n") {
	case "install.sh: nothing was written to the disks", "install.sh: keep-data: nothing was written to the disks":
		return true
	}
	return false
}

// WritingBegan is WritingBegins for an output: one of its lines says so.
func WritingBegan(out string) bool {
	for line := range strings.Lines(out) {
		if WritingBegins(line) {
			return true
		}
	}
	return false
}

// InstallerRan says that the output is the installer's: a line of its
// progress, or one of its errors.
func InstallerRan(out string) bool {
	return strings.Contains(out, "==> ") || strings.Contains(out, "install.sh:")
}

// Installer reads the outcome of the installer from its output and exit
// status: 0 is done, 2 nothing written, 1 a failure after writing had
// begun, 255 a connection that ended, and any other status without a
// line of the installer a fetch that failed. The status alone is not
// believed: an installer of a storage of one's own may be an older one,
// which ended with 2 after the wipe too, where a command did.
func Installer(out string, status int) InstallerResult {
	return InstallerOutcome(InstallerRan(out), WritingBegan(out), status)
}

// InstallerOutcome is Installer from whether the output was the
// installer's (InstallerRan) and said that writing begins
// (WritingBegins). A reader that does not keep the whole output
// (pkg/install) gives these.
func InstallerOutcome(ran, wrote bool, status int) InstallerResult {
	switch {
	case status == 255:
		return InstallerLost
	case status != 0 && !ran && status != 1 && status != 2:
		return InstallerMissing
	case status == 2 && !wrote:
		return InstallerRefused
	case status != 0:
		return InstallerFailed
	}
	return InstallerDone
}

// System is what an installed system says of itself (SystemQuery): its
// name (PRETTY_NAME of os-release), the device of its root file system,
// and the facts of /etc/ump/install, key=value pairs on one line.
type System struct {
	Name    string
	Root    string
	Details string
}

// ParseSystem reads the answer to SystemQuery; ok is false when it names
// no system.
func ParseSystem(out string) (System, bool) {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	var s System
	if len(lines) > 0 {
		s.Name = strings.TrimSpace(lines[0])
	}
	if len(lines) > 1 {
		s.Root = strings.TrimSpace(lines[1])
	}
	if len(lines) > 2 {
		s.Details = strings.TrimSpace(lines[2])
	}
	return s, s.Name != ""
}

// Facts are the key=value pairs of System.Details, by key.
func (s System) Facts() map[string]string {
	facts := map[string]string{}
	for _, f := range strings.Fields(s.Details) {
		if k, v, ok := strings.Cut(f, "="); ok {
			facts[k] = v
		}
	}
	return facts
}

// BootFromDisks tells the provider of m to start the server from its
// disks at its next boot: a rescue system that stays the boot option
// until told otherwise is turned off (provider.Rescue), and a provider
// that boots its own kernel or boot loader by default is switched to the
// disks' (provider.DiskBooter); that switch takes effect with the
// provider's reboot alone, which diskBoot says. lead says what the disks
// hold, for the errors.
func BootFromDisks(ctx context.Context, m provider.Machine, prov provider.Provider, lead string) (diskBoot bool, err error) {
	if rs, ok := prov.(provider.Rescue); ok {
		if on, err := rs.RescueEnabled(ctx, m); err == nil && on {
			if err := rs.DisableRescue(ctx, m); err != nil {
				return false, fmt.Errorf("account %s: %s, but the provider's rescue system could not be disabled, and would boot again: %w", m.Account, lead, err)
			}
		}
	}
	db, diskBoot := prov.(provider.DiskBooter)
	if diskBoot {
		if err := db.BootFromDisk(ctx, m); err != nil {
			return true, fmt.Errorf("account %s: %s, but the provider could not be switched to boot it from its disks: %w", m.Account, lead, err)
		}
	}
	return diskBoot, nil
}

// PreflightTimeout is how long Preflight waits for the provider.
const PreflightTimeout = 5 * time.Second

// Preflight asks the provider of m what stands in the way of a rescue
// system or an installation (provider.Preflight), within
// PreflightTimeout: a warning each, none when nothing does or the
// provider cannot tell.
func Preflight(ctx context.Context, m provider.Machine, prov provider.Provider) ([]string, error) {
	pf, ok := prov.(provider.Preflight)
	if !ok {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, PreflightTimeout)
	defer cancel()
	return pf.Preflight(ctx, m)
}
