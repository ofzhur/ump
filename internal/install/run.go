// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"fmt"
	"strconv"
	"strings"

	scripts "github.com/ofzhur/ump/install"
	"github.com/ofzhur/ump/internal/provider"
)

// The probes the installation library (pkg/install) sends, here so that
// its fakes (pkg/install/installtest) answer them without importing it.
const (
	// DirectProbe asks the running system on the direct way who logged
	// in, whether sudo asks no password and its kernel, a line each.
	DirectProbe = `id -u; sudo -n true 2>/dev/null && echo sudo || echo -; uname -s`
	// InstallerRunning ends with 0 when an installer runs on the server,
	// over SSH or by the runner (both run InstallerPath), or the one that
	// a server started from the network runs (images/pxe). The brackets
	// keep the pattern from matching the command itself. install/survey.sh
	// asks the same.
	InstallerRunning = `pgrep -f '[/](tmp/ump-install|run/ump-pxe/install)[.]sh' >/dev/null`
	// RescueAnswerHead is the line before the answer to RescueProbe. A
	// system may write something of its own first: Debian's bash reads
	// root's .bashrc for a command over SSH too.
	RescueAnswerHead = "ump-rescue-probe"
)

// RescueProbe asks the system that answers in the place of the provider's
// rescue system who logged in, what it is, its kernel and what its / is on,
// a line each after RescueAnswerHead (ParseRescueProbe). It changes nothing
// there. FreeBSD's csh, a tcsh, would read the function as commands, line
// after line: it is ended before that, by $tcsh, which it sets. ($version,
// which it sets too, may be a variable of anybody's in another shell.)
var RescueProbe = `echo ` + RescueAnswerHead + `; id -u; { sed -n 's/^PRETTY_NAME=//p' /etc/os-release 2>/dev/null | tr -d '"'; echo; } | head -n 1; uname -s
test -z "$tcsh" || exec true
` + shellFunction(scripts.Survey, "root_on") + `root_on 0 2>/dev/null || true`

// shellFunction is the text of the function name in script: from the line
// that starts it to the brace at the start of a line that ends it.
func shellFunction(script, name string) string {
	_, body, ok := strings.Cut(script, "\n"+name+"() {\n")
	body, _, ends := strings.Cut(body, "\n}\n")
	if !ok || !ends {
		panic("install/survey.sh has no function " + name)
	}
	return name + "() {\n" + body + "\n}\n"
}

// RootPlace is what a system says of its root file system.
type RootPlace int

const (
	// RootUnsure: whether it is on a disk cannot be seen from there, or
	// the system did not say (it has no awk).
	RootUnsure RootPlace = iota
	// RootMemory: it is in memory, or comes over the network, as that of
	// a rescue system.
	RootMemory
	// RootDisk: it is on a disk, as that of an installed system.
	RootDisk
)

// RescueAnswer is the answer to RescueProbe.
type RescueAnswer struct {
	// UID is who logged in, a number; empty when what came is no answer.
	// Name is the system's name and Kernel its kernel, empty when it did
	// not say.
	UID, Name, Kernel string
	Root              RootPlace
	// On says what / is on, where Root is RootDisk or RootUnsure: "ext4 on
	// /dev/sda1". It is what the system wrote.
	On string
}

// ParseRescueProbe reads the answer to RescueProbe. What the system wrote
// before RescueAnswerHead is none of it.
func ParseRescueProbe(out string) RescueAnswer {
	_, out, _ = strings.Cut(out, RescueAnswerHead+"\n")
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	for len(lines) < 4 {
		lines = append(lines, "")
	}
	for i, line := range lines {
		lines[i] = strings.TrimSpace(line)
	}
	if _, err := strconv.ParseUint(lines[0], 10, 32); err != nil {
		return RescueAnswer{On: "it does not say"}
	}
	a := RescueAnswer{UID: lines[0], Name: lines[1], Kernel: lines[2]}
	word, on, _ := strings.Cut(lines[3], " ")
	switch word {
	case "memory":
		a.Root = RootMemory
	case "disk":
		a.Root, a.On = RootDisk, on
	case "unsure":
		a.On = on
	}
	if a.Root != RootMemory && a.On == "" {
		a.On = "it does not say"
	}
	return a
}

// The installer's run detached from the SSH session, in UMP's rescue
// system: ump-install-run (images/rescue/overlay/usr/local/sbin) runs
// the installer in a transient systemd unit and keeps its output and
// its exit status in RunDir, so that a program that lost the session
// reads them again.
const (
	// RunnerPath is the runner in UMP's rescue system; images published
	// before it have none.
	RunnerPath = "/usr/local/sbin/ump-install-run"
	// RunDir holds the run: its ID, its log, its exit status and the
	// installer's record, in RAM.
	RunDir = "/run/ump-install"
	// RecordDir is where the installer records the new system
	// (install.sh --record): /etc/ump/install as install, and the SSH
	// host keys, ssh_host_*_key.pub. Attached runs record there too.
	RecordDir = RunDir + "/record"
	// RunnerBusy is the exit status of the runner's start while another
	// run is under way; it prints "running ID" of that run.
	RunnerBusy = 3
	// MaxLogChunk is the most the runner's log command prints at once.
	MaxLogChunk = 64 << 10
)

// RunnerStatusCommand asks UMP's rescue system whether it has the runner,
// and where its run stands: "absent" (no runner), else the runner's
// status, "none", "running ID" or "exited ID STATUS" (ParseRunState).
const RunnerStatusCommand = `if [ -x ` + RunnerPath + ` ]; then ` + RunnerPath + ` status; else echo absent; fi`

// RecordCommand prints the installer's record in RecordDir: a line
// "key LINE" per host key file, the first line of each (4 KiB of it at
// most), and a line "fact KEY=VALUE" per line of install (32 KiB of it
// at most); nothing when there is no record (ParseRecord). It prints
// MaxRecordOutput at most, less than a client of the installation
// library keeps of a command's output.
const RecordCommand = `d=` + RecordDir + `; { for f in "$d"/ssh_host_*_key.pub; do [ -f "$f" ] && printf 'key %s\n' "$(head -c 4096 "$f" | head -n 1)"; done; [ -f "$d/install" ] && head -c 32768 "$d/install" | sed 's/^/fact /'; } | head -c ` + maxRecordOutput + `; exit 0`

// MaxRecordOutput is the most RecordCommand prints: 60 KiB.
const MaxRecordOutput = 60 << 10

// maxRecordOutput is MaxRecordOutput for the shell.
const maxRecordOutput = "61440"

// RecordArgs are the installer's arguments that make it record the new
// system in RecordDir.
func RecordArgs() []string { return []string{"--record", RecordDir} }

// fetchTo is a shell command that fetches url to $f, which setup sets,
// as FetchAndRun does, without running it: it ends with the fetch's
// exit status when every try failed, else with 0.
func fetchTo(setup, url string) string {
	src := ShellJoin([]string{url})
	return fmt.Sprintf(`%s; i=0; until if command -v curl >/dev/null; then curl -fsSL --connect-timeout 10 %s -o "$f"; else wget -q -T 10 -O "$f" %s; fi; do r=$?; i=$((i+1)); [ $i -lt 6 ] || exit $r; sleep 5; done`, setup, src, src)
}

// PrepareCommand is what runs in the UMP rescue system before the
// runner's start: the keys go into root's authorized_keys (as
// InstallerCommand puts them), the specification is written from stdin
// to SpecPath (writeSpec), and the installer is fetched from the storage to
// InstallerPath, not run. It ends with the fetch's exit status when the
// fetch failed.
func PrepareCommand(storage string, keys []provider.PublicKey) string {
	return UploadCommand(keys) + " && " + FetchCommand(storage)
}

// UploadCommand is the part of PrepareCommand that takes the specification
// from stdin, and FetchCommand the rest of it. Talos's installation runs
// them one after the other: whoever is to remove the file again has to know
// that nothing writes it any more.
func UploadCommand(keys []provider.PublicKey) string { return EnsureKeysCommand(keys) + writeSpec }

// FetchCommand is the other part (UploadCommand).
func FetchCommand(storage string) string {
	return fetchTo("f="+InstallerPath, storage+"/install/install.sh")
}

// RunnerStartCommand starts the installer's run id with args (beyond
// --spec and --record, which the runner gives) in UMP's rescue system.
// It prints "started ID"; while another run is under way it exits with
// RunnerBusy and prints "running OTHER".
func RunnerStartCommand(id string, args []string) string {
	return ShellJoin(append([]string{RunnerPath, "start", id}, args...))
}

// RunnerLogCommand prints the run's log from byte offset, MaxLogChunk
// at most.
func RunnerLogCommand(offset int64) string {
	return RunnerPath + " log " + strconv.FormatInt(offset, 10)
}

// RunState is where the runner's run stands (RunnerStatusCommand).
type RunState struct {
	// Runner says that UMP's rescue system has the runner.
	Runner bool
	// ID is the run's ID; empty when there is none.
	ID string
	// Running says that the run goes on; else it ended with Status.
	Running bool
	Status  int
}

// ParseRunState reads the answer to RunnerStatusCommand; ok is false
// when it is none of its forms.
func ParseRunState(out string) (RunState, bool) {
	f := strings.Fields(strings.TrimSpace(out))
	switch {
	case len(f) == 1 && f[0] == "absent":
		return RunState{}, true
	case len(f) == 1 && f[0] == "none":
		return RunState{Runner: true}, true
	case len(f) == 2 && f[0] == "running" && RunID(f[1]):
		return RunState{Runner: true, ID: f[1], Running: true}, true
	case len(f) == 3 && f[0] == "exited" && RunID(f[1]):
		status, err := strconv.Atoi(f[2])
		if err != nil || status < 0 || status > 255 {
			return RunState{}, false
		}
		return RunState{Runner: true, ID: f[1], Status: status}, true
	}
	return RunState{}, false
}

// String renders the state as the runner says it.
func (s RunState) String() string {
	switch {
	case !s.Runner:
		return "absent"
	case s.ID == "":
		return "none"
	case s.Running:
		return "running " + s.ID
	}
	return fmt.Sprintf("exited %s %d", s.ID, s.Status)
}

// RunID says whether s can name a run: letters, digits, '.', '_' and
// '-', 64 at most, as the runner takes them.
func RunID(s string) bool {
	if s == "" || len(s) > 64 || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// ParseRecord reads the answer to RecordCommand: the host keys' lines as
// the record has them, in its order, and the facts of install by key.
func ParseRecord(out string) (keys []string, facts map[string]string) {
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, "\r")
		switch {
		case strings.HasPrefix(l, "key "):
			if k := strings.TrimSpace(strings.TrimPrefix(l, "key ")); k != "" {
				keys = append(keys, k)
			}
		case strings.HasPrefix(l, "fact "):
			if k, v, ok := strings.Cut(strings.TrimPrefix(l, "fact "), "="); ok && strings.TrimSpace(k) != "" {
				if facts == nil {
					facts = map[string]string{}
				}
				facts[strings.TrimSpace(k)] = v
			}
		}
	}
	return keys, facts
}
