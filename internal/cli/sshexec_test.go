package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestRunSSHInteractiveReturns: an interactive session is a child
// process, so ump gets its exit status back and goes on (releases the
// lock, pushes the home) instead of being replaced by ssh.
func TestRunSSHInteractiveReturns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh stands in for ssh")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	code, err := runSSH([]string{"ssh", "root@203.0.113.10"}, true)
	if err != nil || code != 3 {
		t.Errorf("runSSH = %d, %v; want 3", code, err)
	}
}

// stillTerminal is a terminal that stands still once, at its first
// output.
type stillTerminal struct {
	shown bytes.Buffer
	still func()
}

func (w *stillTerminal) Write(p []byte) (int, error) {
	if w.still != nil {
		w.still()
		w.still = nil
	}
	return w.shown.Write(p)
}

// TestExecSSHWaitsForOutput: without a deadline all that ssh wrote
// arrives, also when ssh ended long before the terminal took it: the
// installer's last line says what it did.
func TestExecSSHWaitsForOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh stands in for ssh")
	}
	dir := t.TempDir()
	// the last line comes once the first one is being written
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\necho '==> machine'\nuntil [ -e \""+dir+"/still\" ]; do sleep 0.1; done\necho '==> staged: FreeBSD'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	w := &stillTerminal{still: func() {
		if err := os.WriteFile(filepath.Join(dir, "still"), nil, 0o600); err != nil {
			t.Error(err)
		}
		time.Sleep(sshEndWait + time.Second)
	}}
	code, err := execSSH(context.Background(), []string{"ssh"}, nil, w, w)
	if want := "==> machine\n==> staged: FreeBSD\n"; code != 0 || err != nil || w.shown.String() != want {
		t.Errorf("code %d, %v, output %q, want %q", code, err, w.shown.String(), want)
	}
}
