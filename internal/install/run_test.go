// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/ofzhur/ump/internal/provider"
)

func TestParseRunState(t *testing.T) {
	for out, want := range map[string]RunState{
		"absent\n":          {},
		"none\n":            {Runner: true},
		"running a1b2\n":    {Runner: true, ID: "a1b2", Running: true},
		"exited a1b2 0\n":   {Runner: true, ID: "a1b2"},
		"exited a1b2 2":     {Runner: true, ID: "a1b2", Status: 2},
		"exited x.y_z 255 ": {Runner: true, ID: "x.y_z", Status: 255},
	} {
		got, ok := ParseRunState(out)
		if !ok || got != want {
			t.Errorf("%q: %+v %v", out, got, ok)
		}
		if ok && got.String() != strings.TrimSpace(strings.ReplaceAll(out, "exited x.y_z 255 ", "exited x.y_z 255")) {
			t.Errorf("%q: String %q", out, got.String())
		}
	}
	for _, out := range []string{"", "running", "running a b", "exited a", "exited a 256", "exited a -1", "running a/b", "busy"} {
		if _, ok := ParseRunState(out); ok {
			t.Errorf("%q read", out)
		}
	}
}

func TestRunID(t *testing.T) {
	for _, id := range []string{"a", "0123abcdef", "run-1.2_3", strings.Repeat("x", 64)} {
		if !RunID(id) {
			t.Errorf("%q refused", id)
		}
	}
	for _, id := range []string{"", ".", "..", "a b", "a/b", "a;b", "$(x)", strings.Repeat("x", 65), "ü"} {
		if RunID(id) {
			t.Errorf("%q taken", id)
		}
	}
}

func TestParseRecord(t *testing.T) {
	out := "key ssh-ed25519 AAAA root@web\nkey  \nkey ecdsa-sha2-nistp256 BBBB\nfact os=ubuntu-26.04\nfact hostname=web-01\nfact interfaces=eth0=52:54:00:12:34:56\nfact novalue\nfact =x\nother\n"
	keys, facts := ParseRecord(out)
	if !reflect.DeepEqual(keys, []string{"ssh-ed25519 AAAA root@web", "ecdsa-sha2-nistp256 BBBB"}) {
		t.Errorf("keys: %q", keys)
	}
	if !reflect.DeepEqual(facts, map[string]string{"os": "ubuntu-26.04", "hostname": "web-01", "interfaces": "eth0=52:54:00:12:34:56"}) {
		t.Errorf("facts: %q", facts)
	}
	if keys, facts := ParseRecord(""); keys != nil || facts != nil {
		t.Errorf("nothing: %q %q", keys, facts)
	}
}

func TestRunnerCommands(t *testing.T) {
	keys := []provider.PublicKey{{Name: "ump", Data: "ssh-ed25519 AAAA ump"}}
	prepare := PrepareCommand("https://ump.example.net/dl", keys)
	if !strings.HasPrefix(prepare, EnsureKeysCommand(keys)+"cat > "+SpecPath+" && f="+InstallerPath+"; ") ||
		!strings.Contains(prepare, "https://ump.example.net/dl/install/install.sh") || strings.Contains(prepare, `bash "$f"`) {
		t.Errorf("PrepareCommand: %s", prepare)
	}
	// the installer over SSH keeps its strings: the fetch, then the run
	installer := InstallerCommand("https://ump.example.net/dl", keys, "", RecordArgs())
	if !strings.HasPrefix(installer, prepare+`; bash "$f" --spec `+SpecPath+" --record "+RecordDir) {
		t.Errorf("InstallerCommand: %s", installer)
	}
	if got := RunnerStartCommand("a1", []string{"--force", "two words"}); got != RunnerPath+" start a1 --force 'two words'" {
		t.Errorf("RunnerStartCommand: %s", got)
	}
	if got := RunnerLogCommand(4096); got != RunnerPath+" log 4096" {
		t.Errorf("RunnerLogCommand: %s", got)
	}
}

// TestRecordCommand runs the record command on a record in a directory
// of the test's.
func TestRecordCommand(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "install"), []byte("os=ubuntu-26.04\nhostname=web-01\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "ssh_host_ed25519_key.pub"), []byte("ssh-ed25519 AAAA root@web\nsecond line\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "ssh_host_rsa_key.pub"), []byte("ssh-rsa BBBB root@web\n"), 0o644)
	cmd := strings.Replace(RecordCommand, "d="+RecordDir, "d="+dir, 1)
	out, err := exec.Command(sh, "-c", cmd).Output()
	if err != nil {
		t.Fatal(err)
	}
	keys, facts := ParseRecord(string(out))
	if !reflect.DeepEqual(keys, []string{"ssh-ed25519 AAAA root@web", "ssh-rsa BBBB root@web"}) || facts["hostname"] != "web-01" || len(facts) != 2 {
		t.Errorf("record: %q", out)
	}
	// no record: nothing, and exit status 0
	cmd = strings.Replace(RecordCommand, "d="+RecordDir, "d="+filepath.Join(dir, "none"), 1)
	if out, err := exec.Command(sh, "-c", cmd).Output(); err != nil || len(out) != 0 {
		t.Errorf("no record: %q %v", out, err)
	}

	// a record larger than a client keeps: the keys first, each on its
	// line, and MaxRecordOutput at most
	if strconv.Itoa(MaxRecordOutput) != maxRecordOutput {
		t.Fatalf("MaxRecordOutput %d, in the command %s", MaxRecordOutput, maxRecordOutput)
	}
	big := t.TempDir()
	var install strings.Builder
	for i := 0; install.Len() < 1<<20; i++ {
		fmt.Fprintf(&install, "k%d=%s\n", i, strings.Repeat("v", i%3))
	}
	os.WriteFile(filepath.Join(big, "install"), []byte(install.String()), 0o644)
	// no newline at the end, and one line longer than kept
	os.WriteFile(filepath.Join(big, "ssh_host_ecdsa_key.pub"), []byte("ecdsa-sha2-nistp256 CCCC root@web"), 0o644)
	os.WriteFile(filepath.Join(big, "ssh_host_ed25519_key.pub"), []byte("ssh-ed25519 AAAA root@web\n"), 0o644)
	os.WriteFile(filepath.Join(big, "ssh_host_rsa_key.pub"), []byte("ssh-rsa "+strings.Repeat("B", 1<<20)+"\n"), 0o644)
	cmd = strings.Replace(RecordCommand, "d="+RecordDir, "d="+big, 1)
	out, err = exec.Command(sh, "-c", cmd).Output()
	if err != nil || len(out) > MaxRecordOutput {
		t.Fatalf("a large record: %d bytes, %v", len(out), err)
	}
	keys, facts = ParseRecord(string(out))
	if len(keys) != 3 || keys[0] != "ecdsa-sha2-nistp256 CCCC root@web" || keys[1] != "ssh-ed25519 AAAA root@web" || len(keys[2]) != 4096 || facts["k0"] != "" || facts["k1"] != "v" || len(facts) < 1000 {
		t.Errorf("a large record: %d keys, %d facts", len(keys), len(facts))
	}
}

// TestRunnerStatusCommand: without the runner, absent.
func TestRunnerStatusCommand(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	if _, err := os.Stat(RunnerPath); err == nil {
		t.Skip("this machine has the runner")
	}
	out, err := exec.Command(sh, "-c", RunnerStatusCommand).Output()
	if st, ok := ParseRunState(string(out)); err != nil || !ok || st.Runner {
		t.Errorf("without the runner: %q %v", out, err)
	}
}
