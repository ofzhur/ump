// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// talosStorage is a storage with the repository's profiles and layouts,
// the unlisted talos-1.14 among them, as images/upload.sh publishes them.
func talosStorage(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(filepath.Join("..", "..", "profiles", filepath.Base(r.URL.Path)))
		if err != nil || !strings.HasPrefix(r.URL.Path, "/profiles/") {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// nodeDisk is a layout of a person's own with an image part, as an entry
// of layouts.yaml.
const nodeDisk = `
  node-disk:
    description: Talos on the second NVMe disk
    parts:
      - {type: image, target: ["nvme1n1$"], size: all}
`

// addLayout puts an entry at the end of the local layouts.yaml.
func addLayout(t *testing.T, entry string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ump", "profiles", "layouts.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(entry); err != nil {
		t.Fatal(err)
	}
}

// TestTalosNotInstalledYet: the profile is read and checked, and no way
// of installing goes on with it: exit status 2, and neither the server
// nor its provider was asked for anything.
func TestTalosNotInstalledYet(t *testing.T) {
	e := newTestEnv(t)
	resetFakePower()
	e.write(testConfig + "storage: " + talosStorage(t).URL + "\n")
	const refusal = "this version of ump does not install Talos yet (talos-1.14). web-01 was not touched\n"
	for _, args := range [][]string{
		{"server", "reinstall", "web-01", "--profile", "talos-1.14", "--account", "one", "--yes"},
		{"server", "reinstall", "web-01", "--profile", "talos-1.14", "--account", "one", "--dry-run"},
		{"server", "reinstall", "web-01", "--profile", "talos-1.14", "--account", "one", "--yes", "-o", "json"},
		{"server", "multiinstall", "web-01", "--profile", "talos-1.14", "--account", "one", "--yes"},
	} {
		_, errOut, code := e.run("", false, args...)
		if code != 2 || !strings.HasSuffix(errOut, refusal) {
			t.Errorf("%v: code %d\n%s", args, code, errOut)
		}
	}
	if len(e.remoteCalls) != 0 || len(fakePower.actions) != 0 {
		t.Errorf("remote calls %v, provider actions %v", e.remoteCalls, fakePower.actions)
	}

	// a flag that sets what Talos has no place for is refused with the
	// field's sentence, and so is a layout that partitions, and another
	// system with a layout of the one image part: the published profile's
	// own, or one of a person's layouts.yaml
	addLayout(t, nodeDisk)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--profile", "talos-1.14", "--timezone", "Europe/Berlin"}, "timezone: Talos has none"},
		{[]string{"--profile", "talos-1.14", "--ipv6"}, "kernel.ipv6: Talos's kernel arguments are part of its image"},
		{[]string{"--profile", "talos-1.14", "--mitigations"}, "kernel.mitigations: Talos's kernel arguments are part of its image"},
		{[]string{"--profile", "talos-1.14", "--firewall", "web"}, "firewall: Talos's firewall is in its machine configuration (NetworkDefaultActionConfig, NetworkRuleConfig)"},
		{[]string{"--profile", "talos-1.14", "--user", "ump"}, "users: Talos has no users and no SSH; its API takes certificates of the machine configuration (talosctl)"},
		{[]string{"--profile", "talos-1.14", "--userdata", "ubuntu"}, "userdata: Talos runs no scripts; what it should do is in the machine configuration (--machine-config)"},
		{[]string{"--profile", "talos-1.14", "--layout", "lvm-linear"}, "layout lvm-linear is for systems that ump partitions: Talos partitions its disk itself; its layout is one image part (docs/talos.md)"},
		{[]string{"--os", "talos-1.14"}, "users: Talos has no users and no SSH"},
		{[]string{"--layout", "node-disk"}, "layout node-disk is Talos's own disk image, which only Talos takes; ump partitions the disks for ubuntu-26.04 by a layout that says how"},
		{[]string{"--profile", "talos-1.14", "--os", "ubuntu-26.04", "--user", "ump"}, "layout inline is Talos's own disk image, which only Talos takes; ump partitions the disks for ubuntu-26.04 by a layout that says how"},
		// Talos with it is what the published profile is
		{[]string{"--profile", "talos-1.14", "--layout", "node-disk"}, "this version of ump does not install Talos yet (talos-1.14)"},
	} {
		args := append([]string{"server", "reinstall", "web-01", "--account", "one", "--yes"}, c.args...)
		if _, errOut, code := e.run("", false, args...); code == 0 || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: code %d, want %q\n%s", c.args, code, c.want, errOut)
		}
	}
	if len(e.remoteCalls) != 0 || len(fakePower.actions) != 0 {
		t.Errorf("after the flags: remote calls %v, provider actions %v", e.remoteCalls, fakePower.actions)
	}
}

// TestTalosProfileCommands: a profile of one's own made from the
// published one is checked like every other, with the layout it carries
// or with a named one of the person's. The published layouts have none
// for Talos.
func TestTalosProfileCommands(t *testing.T) {
	e := newTestEnv(t)
	e.write(testConfig + "storage: " + talosStorage(t).URL + "\n")
	out, errOut, code := e.run("", false, "config", "disk-layout", "list")
	if code != 0 || !strings.Contains(out, "\nlvm-linear ") || strings.Contains(out, "image") || strings.Contains(out, "alos") {
		t.Errorf("layouts: code %d, %q\n%s", code, errOut, out)
	}
	// not listed, not downloaded: the storage has it under its name
	if out, _, code := e.run("", false, "config", "os", "list"); code != 0 || strings.Contains(out, "talos") {
		t.Errorf("list: code %d\n%s", code, out)
	}
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ump", "profiles")
	data, err := os.ReadFile(filepath.Join("..", "..", "profiles", "talos-1.14.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "node.yaml"), []byte(strings.Replace(string(data), "\nname: talos-1.14\n", "\nname: node\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	e.editorHook = func(string) error { return nil }
	if out, errOut, code := e.run("", true, "config", "os", "edit", "node"); code != 0 || !strings.Contains(out, "Profile node is valid (talos-1.14, layout inline).\n") {
		t.Errorf("edit: code %d, %q\n%s", code, errOut, out)
	}
	e.editorHook = func(path string) error {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString("timezone: UTC\n")
		return err
	}
	if _, errOut, code := e.run("", true, "config", "os", "edit", "node"); code != 1 || !strings.Contains(errOut, "it is not valid: profile node: timezone: Talos has none") {
		t.Errorf("edit with a time zone: code %d, %q", code, errOut)
	}
	if out, errOut, code := e.run("", false, "config", "os", "list"); code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), " node talos-1.14 (inline) ") {
		t.Errorf("list with the profile: code %d, %q\n%s", code, errOut, out)
	}
	// a named one: it is listed, an edit of it and of another layout is
	// saved, and a profile names it
	addLayout(t, nodeDisk)
	if out, errOut, code := e.run("", false, "config", "disk-layout", "list"); code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), " node-disk 1 (image) ok Talos on the second NVMe disk ") {
		t.Errorf("layouts with one of one's own: code %d, %q\n%s", code, errOut, out)
	}
	for _, name := range []string{"node-disk", "lvm-linear"} {
		e.editorHook = func(path string) error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(path, []byte(strings.Replace(string(data), "description: ", "description: edited, ", 1)), 0)
		}
		if out, errOut, code := e.run("", true, "config", "disk-layout", "edit", name); code != 0 {
			t.Errorf("edit of %s: code %d, %q\n%s", name, code, errOut, out)
		}
		if out, _, code := e.run("", false, "config", "disk-layout", "get", name); code != 0 || !strings.Contains(out, "description: edited, ") {
			t.Errorf("%s after its edit: code %d\n%s", name, code, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "named.yaml"), []byte("os: talos-1.14\ndisks: node-disk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.editorHook = func(string) error { return nil }
	if out, errOut, code := e.run("", true, "config", "os", "edit", "named"); code != 0 || !strings.Contains(out, "Profile named is valid (talos-1.14, layout node-disk).\n") {
		t.Errorf("a profile with the named layout: code %d, %q\n%s", code, errOut, out)
	}
}
