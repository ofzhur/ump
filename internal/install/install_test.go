// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/internal/provider"
)

func TestEntry(t *testing.T) {
	for _, c := range []struct {
		out    string
		status int
		want   EntryResult
	}{
		{"==> downloading\n" + BootMarker + "; reconnect as root@203.0.113.10\n", 255, EntryJumped},
		{"==> downloading\n" + BootMarker + "\n", 0, EntryJumped},
		{"==> downloading\n", 255, EntryLost},
		{"", 255, EntryLost},
		{"curl: (22) The requested URL returned error: 403\n", 22, EntryNoScript},
		{"", 1, EntryNoScript},
		{"==> downloading\nthis machine has 900 MB of memory\n", 3, EntryNoMemory},
		{"==> downloading\ndownload failed\n", 1, EntryFailed},
		{"==> downloading\n==> verifying checksums\n", 0, EntryNoJump},
		{"", 0, EntryNoScript},
	} {
		if got := Entry(c.out, c.status); got != c.want {
			t.Errorf("Entry(%q, %d) = %d, want %d", c.out, c.status, got, c.want)
		}
	}
}

func TestInstaller(t *testing.T) {
	for _, c := range []struct {
		out    string
		status int
		want   InstallerResult
	}{
		{"==> partitioning\n==> done\n", 0, InstallerDone},
		{"", 0, InstallerDone},
		{"==> partitioning\n", 255, InstallerLost},
		{"", 255, InstallerLost},
		{"curl: (22) 404\n", 22, InstallerMissing},
		{"", 6, InstallerMissing},
		{"install.sh: no disk matches\n", 2, InstallerRefused},
		{"", 2, InstallerRefused},
		{"==> releasing the disks\ninstall.sh: a swap file is still active\n", 2, InstallerRefused},
		// an older installer: tar's own status after the wipe
		{"==> releasing the disks\n==> wiping the disks\ntar: Error is not recoverable: exiting now\n", 2, InstallerFailed},
		{"==> writing begins\r\n", 2, InstallerFailed},
		{"==> keep-data: writing begins\n", 2, InstallerFailed},
		{"==> partitioning\ninstall.sh: mkfs failed\n", 1, InstallerFailed},
		{"", 1, InstallerFailed},
		{"==> partitioning\n", 4, InstallerFailed},
		{"install.sh: something\n", 9, InstallerFailed},
	} {
		if got := Installer(c.out, c.status); got != c.want {
			t.Errorf("Installer(%q, %d) = %d, want %d", c.out, c.status, got, c.want)
		}
	}
}

// TestWritingBegins: the lines that say that the installer writes, whole
// and from their start alone; a specification can put the words elsewhere
// (a hostname, a script's name).
func TestWritingBegins(t *testing.T) {
	for line, want := range map[string]bool{
		"==> writing begins":               true,
		"==> writing begins\n":             true,
		"==> writing begins\r":             true,
		"==> keep-data: writing begins":    true,
		"==> wiping the disks":             true,
		"":                                 false,
		"==> ":                             false,
		"writing begins":                   false,
		" ==> writing begins":              false,
		"==> writing begins soon":          false,
		"==> userdata: ==> writing begins": false,
		"==> releasing the disks":          false,
		"==> keep-data: the old system":    false,
		"install.sh: nothing was written to the disks":   false,
		"install.sh: ==> wiping the disks":               false,
		"==> wiping the disks, says the userdata's name": false,
	} {
		if got := WritingBegins(line); got != want {
			t.Errorf("WritingBegins(%q) = %v", line, got)
		}
	}
	for out, want := range map[string]bool{
		"": false,
		"==> releasing the disks\ninstall.sh: no\n":                     false,
		"==> releasing the disks\n==> wiping the disks":                 true,
		"==> releasing the disks\n==> writing begins\n==> partitioning": true,
		"==> writing begins soon\n":                                     false,
	} {
		if got := WritingBegan(out); got != want {
			t.Errorf("WritingBegan(%q) = %v", out, got)
		}
	}
}

// TestCapabilities: what the installer can do is said twice, in the
// header of install.sh and in the file beside it on the storage, in the
// same words; and the lines WritingBegins knows are its own.
func TestCapabilities(t *testing.T) {
	script, err := os.ReadFile("../../install/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("../../install/capabilities.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Format   int      `json:"format"`
		Features []string `json:"features"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatal(err)
	}
	if file.Format != 1 || !slices.Equal(file.Features, []string{"exact-disks", "writing-begins", "checked", "keep-plan", "talos", "talos-mirror"}) {
		t.Errorf("install/capabilities.json: %+v", file)
	}
	var header []string
	for line := range strings.Lines(string(script)) {
		if !strings.HasPrefix(line, "#") {
			break
		}
		if f, ok := strings.CutPrefix(line, "# Features: "); ok {
			if header != nil {
				t.Errorf("install/install.sh names its features twice")
			}
			header = strings.Fields(f)
		}
	}
	if !slices.Equal(header, file.Features) {
		t.Errorf("install/install.sh: features %q, install/capabilities.json %q", header, file.Features)
	}
	if said := "install.sh: nothing was written to the disks"; !strings.Contains(string(script), `echo "`+said+`" >&2`) || !NothingWritten(said) || NothingWritten("install.sh: no disk matches") {
		t.Errorf("install/install.sh does not say %q, or NothingWritten does not know it", said)
	}
	for _, line := range []string{`log "writing begins"`, `log "keep-data: writing begins"`, `log "wiping the disks"`} {
		said, _ := strconv.Unquote(strings.TrimPrefix(line, "log "))
		if !strings.Contains(string(script), line) || !WritingBegins("==> "+said) {
			t.Errorf("install/install.sh does not say %s, or WritingBegins does not know it", line)
		}
	}
}

func TestCommands(t *testing.T) {
	keys := []provider.PublicKey{{Data: "ssh-ed25519 AAAA ump"}, {Data: "ssh-ed25519 BBBB it's me"}}
	entry := EntryCommand("https://ump.example.net/dl/rescue", "web-01", keys, "", false)
	want := `d=$(mktemp -d) || exit 1; f="$d/kexec-into-rescue.sh"; i=0; until if command -v curl >/dev/null; then curl -fsSL --connect-timeout 10 https://ump.example.net/dl/rescue/kexec-into-rescue.sh -o "$f"; else wget -q -T 10 -O "$f" https://ump.example.net/dl/rescue/kexec-into-rescue.sh; fi; do r=$?; i=$((i+1)); [ $i -lt 6 ] || exit $r; sleep 5; done; bash "$f" -u https://ump.example.net/dl/rescue -H web-01 -K 'ssh-ed25519 AAAA ump' -K 'ssh-ed25519 BBBB it'\''s me'`
	if entry != want {
		t.Errorf("EntryCommand:\n%s\nwant\n%s", entry, want)
	}
	if sudo := EntryCommand("https://ump.example.net/dl/rescue", "", nil, "", true); !strings.HasPrefix(sudo, `sudo -n sh -c 'd=$(mktemp -d) || exit 1; f="$d/kexec-into-rescue.sh"; `) || strings.Contains(sudo, " -H ") {
		t.Errorf("EntryCommand with sudo: %s", sudo)
	}
	versioned := EntryScriptCommand("https://s.example/rescue/kexec-into-rescue.sh", "https://s.example/rescue/v/2026.12.01", "", nil, "", false)
	if !strings.Contains(versioned, "curl -fsSL --connect-timeout 10 https://s.example/rescue/kexec-into-rescue.sh -o") || !strings.HasSuffix(versioned, `bash "$f" -u https://s.example/rescue/v/2026.12.01`) {
		t.Errorf("EntryScriptCommand: %s", versioned)
	}
	installer := InstallerCommand("https://ump.example.net/dl", keys[:1], "", []string{"--dry-run"})
	if !strings.HasPrefix(installer, "mkdir -p -m 700 /root/.ssh && ") || !strings.Contains(installer, "for k in 'ssh-ed25519 AAAA ump'; do") || !strings.Contains(installer, "; rm -f /tmp/ump-install.json && (umask 077; cat > /tmp/ump-install.json) && f=/tmp/ump-install.sh; ") || !strings.Contains(installer, "https://ump.example.net/dl/install/install.sh -o") || !strings.HasSuffix(installer, `bash "$f" --spec /tmp/ump-install.json --dry-run`) {
		t.Errorf("InstallerCommand: %s", installer)
	}
	if got := InstallerCommand("https://s", nil, "true && ", nil); !strings.HasPrefix(got, "true && rm -f /tmp/ump-install.json && (umask 077; cat > /tmp/ump-install.json) && ") {
		t.Errorf("InstallerCommand without keys: %s", got)
	}
	if EnsureKeysCommand(nil) != "" {
		t.Errorf("EnsureKeysCommand(nil) is not empty")
	}
	if got := ShellJoin([]string{"ssh", "-o", "a b", "x'y", "", "root@h"}); got != `ssh -o 'a b' 'x'\''y' '' root@h` {
		t.Errorf("ShellJoin = %q", got)
	}
}

// TestEntryScriptCommandRuns runs the entry command in a shell, with a
// curl that writes a script and a sudo that runs what follows it: the
// script is fetched into a new directory of its own each time, not a
// fixed path, and the command ends with the script's exit status.
func TestEntryScriptCommandRuns(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tool := range []string{"bash", "mktemp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	tmp := filepath.Join(dir, "tmp")
	for _, d := range []string{bin, tmp} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tools := map[string]string{
		// the script says where it is and with which arguments, and stops
		// before the jump as one that finds too little memory does
		"curl": "#!/bin/sh\nwhile [ $# -gt 0 ]; do case \"$1\" in -o) out=\"$2\"; shift 2 ;; *) shift ;; esac; done\nprintf '%s\\n' 'echo \"at $0 with $*\"; exit 3' > \"$out\"\n",
		"sudo": "#!/bin/sh\n[ \"$1\" = -n ] && shift\nexec \"$@\"\n",
	}
	for name, script := range tools {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	keys := []provider.PublicKey{{Data: "ssh-ed25519 AAAA it's me"}}
	var seen []string
	for _, sudo := range []bool{false, true, false} {
		cmd := exec.Command(sh, "-c", EntryScriptCommand("https://s.example/rescue/kexec-into-rescue.sh", "https://s.example/rescue", "web-01", keys, "", sudo))
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "TMPDIR="+tmp)
		out, err := cmd.Output()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Fatalf("sudo %v: %v, %s", sudo, err, out)
		}
		line := strings.TrimSpace(string(out))
		at, args, ok := strings.Cut(strings.TrimPrefix(line, "at "), " with ")
		if !ok || args != "-u https://s.example/rescue -H web-01 -K ssh-ed25519 AAAA it's me" || filepath.Base(at) != "kexec-into-rescue.sh" || filepath.Dir(filepath.Dir(at)) != tmp {
			t.Fatalf("sudo %v: %q", sudo, line)
		}
		info, err := os.Stat(filepath.Dir(at))
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("sudo %v: the script's directory: %v, %v", sudo, info.Mode(), err)
		}
		for _, s := range seen {
			if s == at {
				t.Errorf("the script went to %s twice", at)
			}
		}
		seen = append(seen, at)
	}
}

func TestRescueHostname(t *testing.T) {
	for in, want := range map[string]string{"web-01": "web-01", " Web-01 ": "web-01", "web_01": "", "": "", "db.example.net": "db.example.net", "-x": ""} {
		if got := RescueHostname(in); got != want {
			t.Errorf("RescueHostname(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseSystem(t *testing.T) {
	s, ok := ParseSystem("Ubuntu 26.04 LTS\n/dev/mapper/vg0-root\nimage_version=2026.11.01 image_kernel=6.17.0 interfaces=eth0=52:54:00:12:34:56,eth1=52:54:00:12:34:57 \n")
	if !ok || s.Name != "Ubuntu 26.04 LTS" || s.Root != "/dev/mapper/vg0-root" {
		t.Errorf("ParseSystem: %+v, %v", s, ok)
	}
	f := s.Facts()
	if f["image_version"] != "2026.11.01" || f["image_kernel"] != "6.17.0" || f["interfaces"] != "eth0=52:54:00:12:34:56,eth1=52:54:00:12:34:57" || len(f) != 3 {
		t.Errorf("Facts: %v", f)
	}
	if _, ok := ParseSystem("\n/dev/sda1\n"); ok {
		t.Errorf("no name: ok")
	}
	if s, ok := ParseSystem("FreeBSD 15.1-RELEASE\n"); !ok || s.Root != "" || len(s.Facts()) != 0 {
		t.Errorf("name only: %+v, %v", s, ok)
	}
}

// bootProvider is a provider whose rescue system and disk boot answer as
// the test says.
type bootProvider struct {
	armed      bool
	disableErr error
	calls      []string
}

func (p *bootProvider) Type() string                        { return "fake" }
func (p *bootProvider) Account() string                     { return "one" }
func (p *bootProvider) Capabilities() []provider.Capability { return nil }
func (p *bootProvider) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	p.calls = append(p.calls, "enabled?")
	return p.armed, nil
}
func (p *bootProvider) EnableRescue(ctx context.Context, m provider.Machine, o provider.RescueOptions) (*provider.RescueInfo, error) {
	return nil, errors.New("no")
}
func (p *bootProvider) DisableRescue(ctx context.Context, m provider.Machine) error {
	p.calls = append(p.calls, "disable")
	return p.disableErr
}

type diskProvider struct {
	*bootProvider
	err error
}

func (p diskProvider) BootFromDisk(ctx context.Context, m provider.Machine) error {
	p.calls = append(p.calls, "disk")
	return p.err
}

func TestBootFromDisks(t *testing.T) {
	ctx := context.Background()
	m := provider.Machine{Provider: "fake", Account: "one", ID: "1"}
	p := &bootProvider{armed: true}
	if disk, err := BootFromDisks(ctx, m, p, "ubuntu is installed"); err != nil || disk || strings.Join(p.calls, ",") != "enabled?,disable" {
		t.Errorf("armed: %v, %v, %v", disk, err, p.calls)
	}
	p = &bootProvider{}
	if disk, err := BootFromDisks(ctx, m, p, "x"); err != nil || disk || strings.Join(p.calls, ",") != "enabled?" {
		t.Errorf("not armed: %v, %v, %v", disk, err, p.calls)
	}
	p = &bootProvider{armed: true, disableErr: errors.New("busy")}
	if _, err := BootFromDisks(ctx, m, p, "ubuntu is installed"); err == nil || err.Error() != "account one: ubuntu is installed, but the provider's rescue system could not be disabled, and would boot again: busy" {
		t.Errorf("disable fails: %v", err)
	}
	dp := diskProvider{bootProvider: &bootProvider{}}
	if disk, err := BootFromDisks(ctx, m, dp, "x"); err != nil || !disk || strings.Join(dp.calls, ",") != "enabled?,disk" {
		t.Errorf("disk booter: %v, %v, %v", disk, err, dp.calls)
	}
	dp = diskProvider{bootProvider: &bootProvider{}, err: errors.New("no")}
	if disk, err := BootFromDisks(ctx, m, dp, "ubuntu is installed"); err == nil || !disk || !strings.Contains(err.Error(), "but the provider could not be switched to boot it from its disks: no") {
		t.Errorf("disk booter fails: %v, %v", disk, err)
	}
}

// slowPreflight answers only when its context ends.
type slowPreflight struct{ bootProvider }

func (p *slowPreflight) Preflight(ctx context.Context, m provider.Machine) ([]string, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPreflight(t *testing.T) {
	m := provider.Machine{ID: "1"}
	if w, err := Preflight(context.Background(), m, &bootProvider{}); w != nil || err != nil {
		t.Errorf("no preflight: %v, %v", w, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Preflight(ctx, m, &slowPreflight{}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > PreflightTimeout {
		t.Errorf("slow preflight: %v after %s", err, time.Since(start))
	}
}
