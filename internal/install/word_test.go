// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWord(t *testing.T) {
	w := NewWord()
	if !isWord(w) || len(w) != 32 || NewWord() == w {
		t.Errorf("NewWord() = %q", w)
	}
	// printf %s 00000000000000000000000000000000 | sha256sum
	if got := WordHash(strings.Repeat("0", 32)); got != "84e0c0eafaa95a34c293f278ac52e45ce537bab5e752a00e6959a13ae103b65a" || !IsWordHash(got) {
		t.Errorf("WordHash = %q", got)
	}
	for _, s := range []string{"", w, strings.Repeat("g", 64), strings.Repeat("A", 64), strings.Repeat("0", 63)} {
		if IsWordHash(s) {
			t.Errorf("IsWordHash(%q)", s)
		}
	}
	cmd := EntryCommand("https://s.example/rescue", "web-01", nil, WordCmdline(w), false)
	if !strings.HasSuffix(cmd, ` -H web-01 -c ump.nonce=`+w) {
		t.Errorf("EntryCommand: %s", cmd)
	}
	if sudo := EntryCommand("https://s.example/rescue", "web-01", nil, WordCmdline(w), true); !strings.HasSuffix(sudo, ` -H web-01 -c ump.nonce=`+w+`'`) {
		t.Errorf("EntryCommand with sudo: %s", sudo)
	}
}

func TestParseVersion(t *testing.T) {
	const w = "0123456789abcdef0123456789abcdef"
	for _, c := range []struct{ out, version, word string }{
		{"2026.12.01\nword " + w + "\n", "2026.12.01", w},
		{"2026.12.01\n", "2026.12.01", ""},
		{"2026.12.01", "2026.12.01", ""},
		{"", "", ""},
		// a system that is no UMP rescue system, with the parameter
		{"word " + w + "\n", "", w},
		// no word: what is there is no version either
		{"2026.12.01\nword " + w[1:] + "\n", "", ""},
		{"2026.12.01\nword " + strings.ToUpper(w) + "\n", "", ""},
		{"2026.12.01\n" + w + "\n", "", ""},
		// a system that puts text of its own into ump's messages
		{"2026.12.01).\nIts host key SHA256:x is pinned.\n\x1b[8m\n", "", ""},
		{"2026.12.01\x1b[8m\nword " + w + "\n", "", w},
		{strings.Repeat("1", 64) + "\n", strings.Repeat("1", 64), ""},
		{strings.Repeat("1", 65) + "\n", "", ""},
	} {
		if version, word := ParseVersion(c.out); version != c.version || word != c.word {
			t.Errorf("ParseVersion(%q) = %q, %q", c.out, version, word)
		}
	}
}

// TestVersionCommandRuns runs the command in a shell, with files in
// place of the rescue system's: it shows the word of the kernel command
// line, and nothing else of it.
func TestVersionCommandRuns(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	const w = "0123456789abcdef0123456789abcdef"
	dir := t.TempDir()
	version, cmdline := filepath.Join(dir, "version"), filepath.Join(dir, "cmdline")
	command := strings.NewReplacer("/etc/ump-rescue-version", version, "/proc/cmdline", cmdline).Replace(VersionCommand)
	if strings.Count(command, dir) != 2 {
		t.Fatalf("the command: %s", command)
	}
	run := func() string {
		out, err := exec.Command(sh, "-c", command).Output()
		if err != nil {
			t.Errorf("exit status: %v", err)
		}
		return string(out)
	}
	for _, c := range []struct{ cmdline, want string }{
		{"console=ttyS0 ump.hostname=web-01 ump.authorized_keys=c3NoLWVk panic=30 ump.nonce=" + w + "\n", "2026.12.01\nword " + w + "\n"},
		{"ump.nonce=" + w + " panic=30\n", "2026.12.01\nword " + w + "\n"},
		{"console=ttyS0 panic=30\n", "2026.12.01\n"},
		{"ump.nonce=" + w + "0 xump.nonce=" + w + " umpxnonce=" + w + " ump.nonce=\n", "2026.12.01\n"},
		// one word at most
		{"ump.nonce=" + w + " ump.nonce=" + strings.Repeat("f", 32) + "\n", "2026.12.01\nword " + w + "\n"},
	} {
		for path, text := range map[string]string{version: "2026.12.01\n", cmdline: c.cmdline} {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := run(); got != c.want {
			t.Errorf("%q: %q, want %q", c.cmdline, got, c.want)
		}
	}
	// no UMP rescue system: no version
	if err := os.Remove(version); err != nil {
		t.Fatal(err)
	}
	if v, _ := ParseVersion(run()); v != "" {
		t.Errorf("without the file: version %q", v)
	}
}

func TestWordFilter(t *testing.T) {
	const w = "0011223344556677001122334455ffff"
	text := "==> cmdline: a=1 ump.nonce=" + w + " panic=30\n" + w + w + "0011 0011223 ump.nonce=" + w
	want := strings.ReplaceAll(text, w, "…")
	for size := 1; size <= len(text); size++ {
		var out strings.Builder
		f := NewWordFilter(&out, w)
		for rest := text; rest != ""; {
			n := min(size, len(rest))
			if got, err := f.Write([]byte(rest[:n])); got != n || err != nil {
				t.Fatalf("Write: %d, %v", got, err)
			}
			rest = rest[n:]
		}
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if out.String() != want {
			t.Errorf("in parts of %d: %q, want %q", size, out.String(), want)
		}
	}
	// the beginning of a word that does not go on comes with the flush,
	// and a line comes at once
	var out strings.Builder
	f := NewWordFilter(&out, w)
	f.Write([]byte("==> done\n001122"))
	if out.String() != "==> done\n" {
		t.Errorf("before the flush: %q", out.String())
	}
	f.Flush()
	if out.String() != "==> done\n001122" {
		t.Errorf("after the flush: %q", out.String())
	}
}

// TestVersionCommandInBootTest: the boot test of the rescue image reads
// the word back with the command ump runs.
func TestVersionCommandInBootTest(t *testing.T) {
	b, err := os.ReadFile("../../images/rescue/test-boot.sh")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\n"+VersionCommand+"\n") {
		t.Errorf("images/rescue/test-boot.sh lacks %s", VersionCommand)
	}
}
