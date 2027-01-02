// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/pkg/install/installtest"
)

// second is an empty disk of the size of the one in aside, a volume of it.
const second = "dev nvme1n1 size=1000215216 nvme=S4GENA0M100002\nsig nvme1n1 status=2\nsample nvme1n1 75497472 75497472 0 3db0cafd8b4f62b468524b2b975318814b193dd89edfa89bfd4ee86c2a39a4af\n"

// another is second as the disk nvmeNn1.
func another(n int) string {
	return strings.NewReplacer("nvme1n1", fmt.Sprintf("nvme%dn1", n), "M100002", fmt.Sprintf("M10000%d", n+1)).Replace(second)
}

// storage has e use a talosStorage without what is gone.
func (e *testEnv) storage(gone ...string) {
	e.write(testConfig + "storage: " + talosStorage(e.t, gone...).URL + "\n")
}

// addArray adds a RAIDArrayConfig of the name to a machine configuration.
func addArray(file, name string) {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	fmt.Fprintf(f, "---\napiVersion: v1alpha1\nkind: RAIDArrayConfig\nname: %s\nlevel: raid1\nmetadata: \"1.0\"\nprovisioning:\n  volumeSelector:\n    match: \"'/dev/disk/by-id/ata-EXAMPLE_1' in disk.symlinks\"\n", name)
}

const (
	kernelsTwo = "/dev/nvme0n1 (476G SSD EXAMPLE-1) and /dev/nvme1n1 (476G SSD EXAMPLE-1), both erased whole, as a mirror of 512 GB\n"
	mirrorSays = " both disks. Nothing tells you when one dies: [UU] in \"talosctl -n 203.0.113.10 read /proc/mdstat\" means both (docs/talos.md).\n"
)

// TestTalosMirror: the two disks that a person is told of are those that the
// installer gets, in the same order, and it is told to make a mirror of them,
// whichever way they were named.
func TestTalosMirror(t *testing.T) {
	const (
		back  = "Its disks " + secondByID + " and " + nvmeByID + " are erased and become a mirror; the other disks stay as they are."
		all   = "Every disk of the server is erased; Talos goes on " + secondByID + " and " + nvmeByID + " as a mirror."
		plan  = "\n==> system disks: " + secondByID + " (476G SSD EXAMPLE-1) and " + nvmeByID + " (476G SSD EXAMPLE-1), both erased whole, "
		done  = "\n==> installed: talos-1.15 1.15.0 as web-01 on " + secondByID + " and " + nvmeByID + ", mirrored; reboot to start it\n"
		named = secondByID + "," + nvmeByID
	)
	for _, c := range []struct {
		name  string
		stdin string
		more  []string
		all   bool
		says  []string
		not   string
	}{
		{"asked", "y\n", nil, false, []string{" as web-01? " + back + " Control plane of ", plan, done,
			"\nweb-01 runs Talos 1.15.0: its certificate is the cluster's.\nTalos runs from" + mirrorSays + "The first control plane of a new cluster needs, "}, ""},
		{"--yes", "", []string{"--yes"}, false, []string{plan, done, "\nTalos runs from" + mirrorSays}, ""},
		{"a dry run", "y\n", []string{"--dry-run"}, false, []string{plan, "\n==> dry run: stopping here, no disk was touched\n"}, "both disks. "},
		{"a dry run, --yes", "", []string{"--dry-run", "--yes"}, false, []string{plan, "\n==> dry run: stopping here, no disk was touched\n"}, "both disks. "},
		{"every disk", "y\n", []string{"--erase-all"}, true, []string{" as web-01? " + all + " Control plane of ", plan, done, "\nTalos runs from" + mirrorSays}, ""},
		{"--no-reboot", "", []string{"--no-reboot", "--yes"}, false, []string{plan, done, "Installed; web-01 stays in the UMP rescue system, a reboot starts Talos 1.15.0.\nTalos is on" + mirrorSays}, "runs from"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			e.disks.answer = aside(true, second, customers("sdb", "12345670"))
			_, errOut, code := e.check(c.stdin, true, file, reinstallTalos(file, append(c.more, "--disks", named)...)...)
			if code != 0 || strings.Contains(errOut, "Which disk") || c.not != "" && strings.Contains(errOut, c.not) {
				t.Errorf("code %d\n%s", code, errOut)
			}
			lacks(t, "stderr", errOut, c.says...)
			if s, _ := e.sent(); !slices.Equal(s.Disks, []string{secondByID, nvmeByID}) || s.Talos.Mirror != true || s.Talos.EraseOthers != c.all {
				t.Errorf("the installer got the disks %v, mirror %v, erase_others %v", s.Disks, s.Talos.Mirror, s.Talos.EraseOthers)
			}
			if !slices.Contains(c.more, "--dry-run") {
				e.recorded(c.name)
			}
		})
	}

	// a file that has the mirror's own array from an earlier installation: the
	// installer looks whether it is this one's
	e, file := newTalosEnv(t, "controlplane")
	addArray(file, "boot")
	_, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes", "--disks", named)...)
	if s, config := e.sent(); code != 0 || s.Talos.Mirror != true || strings.Count(config, "kind: RAIDArrayConfig") != 1 {
		t.Errorf("the mirror's own array: code %d, mirror %v\n%s", code, s.Talos.Mirror, errOut)
	}

	// a worker that nobody can ask yet: Talos is on the disks, and nobody knows
	// that it runs
	e, file = newTalosEnv(t, "worker")
	t.Setenv("UMP_WAIT", "150ms")
	e.talos.answer = installtest.TalosSilent
	_, errOut, code = e.check("", false, file, reinstallTalos(file, "--yes", "--disks", named)...)
	if code != 0 || !strings.HasSuffix(errOut, "reaches its control plane at https://192.0.2.10:6443.\nTalos is on"+mirrorSays) {
		t.Errorf("a worker that is not confirmed: code %d\n%s", code, errOut)
	}
}

// TestTalosMirrorChoice: the question in the rescue system offers two disks of
// one size as a mirror, by an answer of its own; a number alone is one disk as
// before. Where the storage makes no mirror, or says nothing about it, the
// question is the old one.
func TestTalosMirrorChoice(t *testing.T) {
	const (
		asked    = "Which disk is Talos installed on? What you choose is erased, and the others stay as they are.\n"
		askedOne = "Which disk is Talos installed on? It is erased, and the others stay as they are.\n"
		first    = "  1) /dev/nvme0n1  512.11 GB NVMe   unknown model, serial number S4GENA0M100001: holds Debian 12, 3.1 GB used\n"
		both     = "both are erased with all that is on them, each gets all of Talos, and one may die\n"
		menu     = "  1+2) a mirror of 1 and 2: " + both + first + "  2) /dev/nvme1n1  512.11 GB NVMe   unknown model, serial number S4GENA0M100002: looks empty\n"
		quit     = "  q) quit\nChoice: "
		again    = "Please enter 1+2, a number between 1 and 2, or q to quit.\n"
		tooOld   = "\nThe installer in the storage makes no mirror for Talos yet: publish the installer of this version of ump.\n" + askedOne + first
		back     = "Nothing was written to the disks of web-01, which stays in the UMP rescue system (ump ssh web-01 --staging); "
		noPair   = "\nNo two of these disks are offered as a mirror: that takes two of one size (within 64 MiB) and of 10 GB or more, each with a serial number of its own, and no volume of the provider.\n" + askedOne + first
	)
	equal := func(e *testEnv, _ string) { e.disks.answer = aside(true, second) }
	disks := func(also ...string) func(*testEnv, string) {
		return func(e *testEnv, _ string) { e.disks.answer = aside(true, also...) }
	}
	for _, c := range []struct {
		name  string
		setup func(e *testEnv, file string)
		stdin string
		more  []string
		disks []string
		code  int
		says  string
		not   string // empty: "mirror of"
	}{
		{"both", equal, "y\n1+2\n", nil, []string{"/dev/nvme0n1", "/dev/nvme1n1"}, 0, "\n" + asked + menu + quit + "Installing talos-1.15 ", askedOne},
		{"both, not at once", equal, "y\n\n2+1\n1+3\n 1+2 \n", nil, []string{"/dev/nvme0n1", "/dev/nvme1n1"}, 0, quit + again + "Choice: " + again + "Choice: " + again + "Choice: Installing ", askedOne},
		{"the first", equal, "y\n1\n", nil, []string{"/dev/nvme0n1"}, 0, asked + menu + quit, askedOne},
		{"the second", equal, "y\n2\n", nil, []string{"/dev/nvme1n1"}, 0, asked + menu + quit, askedOne},
		{"the second by its name", equal, "y\n/dev/nvme1n1\n", nil, []string{"/dev/nvme1n1"}, 0, asked + menu + quit, askedOne},
		{"none", equal, "y\nq\n", nil, nil, exitAborted, quit + back, askedOne},
		{"both, a dry run", equal, "y\n1+2\n", []string{"--dry-run"}, []string{"/dev/nvme0n1", "/dev/nvme1n1"}, 0, "\n==> system disks: " + kernelsTwo + "==> dry run: stopping here, no disk was touched\n", askedOne},
		{"a volume that stands first", disks(customers("nvme0n0", "12345670"), second), "y\n2+3\n", nil, []string{"/dev/nvme0n1", "/dev/nvme1n1"}, 0, "\n" + asked + "  2+3) a mirror of 2 and 3: ", askedOne},
		{"three of one size", disks(second, another(2)), "y\n1+3\n", nil, []string{"/dev/nvme0n1", "/dev/nvme2n1"}, 0,
			"\n" + asked + "  1+2) a mirror of 1 and 2: " + both + "  1+3) a mirror of 1 and 3: " + both + "  2+3) a mirror of 2 and 3: " + both + first, askedOne},
		{"four of one size", disks(second, another(2), another(3)), "y\n1+2\n4\n", nil, []string{"/dev/nvme3n1"}, 0,
			"\nTwo disks of one size can be a mirror: --disks A,B names them. To make one, answer q and run this again with the paths of both under /dev/disk/by-id.\n" + askedOne + first, asked},
		// (half of an answer is no disk)
		{"both, half typed at first", equal, "y\n+2\n+1\n1+\n1+2\n", nil, []string{"/dev/nvme0n1", "/dev/nvme1n1"}, 0, quit + again + "Choice: " + again + "Choice: " + again + "Choice: Installing ", askedOne},

		// no two could be one, and the question before the restart spoke of two
		{"two sizes", disks(strings.Replace(second, "size=1000215216", "size=1000346289", 1)), "y\n1+2\n1\n", nil, []string{"/dev/nvme0n1"}, 0, noPair, ""},
		{"one without a serial number", disks(strings.Replace(second, " nvme=S4GENA0M100002", "", 1)), "y\n1\n", nil, []string{"/dev/nvme0n1"}, 0, noPair, ""},
		{"a disk and a volume", disks(customers("sdb", "12345670")), "y\n1\n", nil, []string{"/dev/nvme0n1"}, 0, noPair, ""},
		{"one disk alone", disks(), "y\n", nil, nil, 0, "\nTalos goes on the one disk of web-01: ", "No two of these"},
		{"two sizes, an older installer", func(e *testEnv, _ string) {
			e.storage(noMirror)
			e.disks.answer = aside(true, customers("sdb", "12345670"))
		}, "y\n1\n", nil, []string{"/dev/nvme0n1"}, 0, "\n" + askedOne + first, "mirror"},
		// two could, and the storage or the file cannot
		{"an older installer", func(e *testEnv, _ string) { e.storage(noMirror); equal(e, "") }, "y\n1+2\n2\n", nil, []string{"/dev/nvme1n1"}, 0, tooOld, ""},
		{"an older installer, four of one size", func(e *testEnv, _ string) {
			e.storage(noMirror)
			e.disks.answer = aside(true, second, another(2), another(3))
		}, "y\n1\n", nil, []string{"/dev/nvme0n1"}, 0, tooOld, "--disks A,B"},
		{"an older Talos", func(e *testEnv, _ string) { equal(e, "") }, "y\n1\n", []string{"--profile", "talos-1.14"}, []string{"/dev/nvme0n1"}, 0,
			" has 1.14.0, which does not start from a mirror that has lost a disk: 1.14.5 is the first that does.\n" + askedOne + first, "The installer in the storage"},
		{"a storage that stops answering", func(e *testEnv, _ string) { equal(e, ""); e.fails(2, 3) }, "y\n1\n", nil, []string{"/dev/nvme0n1"}, 0,
			"/install/capabilities.json: HTTP 503.\n" + askedOne + first, "The installer in the storage"},
		{"a storage that did not answer once", func(e *testEnv, _ string) { equal(e, ""); e.fails(2) }, "y\n1+2\n", nil, []string{"/dev/nvme0n1", "/dev/nvme1n1"}, 0,
			"\n" + asked + menu + quit, "No mirror is offered"},
		{"an array of the file's own", func(e *testEnv, file string) { equal(e, ""); addArray(file, "data") }, "y\n1\n", nil, []string{"/dev/nvme0n1"}, 0,
			"\nNo mirror is offered: the machine configuration has a RAIDArrayConfig that is not the one of this mirror: take it out, and add it after the first start.\n" + askedOne + first, ""},

		// nobody is asked: the installer refuses to choose, as before
		{"--yes", equal, "", []string{"--yes"}, nil, 0, "", "mirror"},
		{"--erase-all", equal, "y\n", []string{"--erase-all"}, nil, 0, "Every disk of the server is erased; Talos goes on the first of 10 GB or more. ", "mirror"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			c.setup(e, file)
			_, errOut, code := e.check(c.stdin, true, file, reinstallTalos(file, c.more...)...)
			if c.not == "" {
				c.not = "mirror of"
			}
			if code != c.code || !strings.Contains(errOut, c.says) || strings.Contains(errOut, c.not) {
				t.Errorf("code %d, want %d, %q and no %q\n%s", code, c.code, c.says, c.not, errOut)
			}
			s, _ := e.sent()
			if len(s.Disks)+len(c.disks) > 0 && !slices.Equal(s.Disks, c.disks) || (s.Talos.Mirror == true) != (len(c.disks) == 2) || s.Talos.Mirror == false {
				t.Errorf("the installer got the disks %v, mirror %v, want %v", s.Disks, s.Talos.Mirror, c.disks)
			}
			if runs := strings.Contains(errOut, "\nTalos runs from"+mirrorSays); runs != (len(c.disks) == 2 && !slices.Contains(c.more, "--dry-run")) {
				t.Errorf("of the mirror that runs is said: %v\n%s", runs, errOut)
			}
		})
	}

	// (a storage that ends the command does so before the server restarts)
	e, file := newTalosEnv(t, "controlplane")
	e.fails(1)
	if _, errOut, code := e.check("y\n", true, file, reinstallTalos(file)...); code != exitGeneric || !strings.Contains(errOut, ": HTTP 503. web-01 was not touched\n") || len(e.remoteCalls) != 0 {
		t.Errorf("a storage that does not answer: code %d\n%s", code, errOut)
	}
}

// TestTalosMirrorAnswers: Talos is on both disks, and the installation ends
// with an error. How both are looked for is said there too, but where the Talos
// at the address is not this one: it would tell of other disks.
func TestTalosMirrorAnswers(t *testing.T) {
	const recorded = "web-01 is recorded with talos-1.15, which is on both its disks.\n"
	for _, c := range []struct {
		name   string
		answer installtest.TalosAnswer
		after  string // of the system that answers over SSH
		stop   bool
		code   int
		says   string
		both   bool
	}{
		{"nothing", installtest.TalosSilent, "", false, exitUnreachable, "\nTalos is on" + mirrorSays + recorded + "ump: Talos does not answer on port 50000 of 203.0.113.10 within ", true},
		{"the rescue system still", installtest.TalosSilent, "memory", false, exitUnreachable, "\nTalos is on" + mirrorSays + recorded + "ump: web-01 is installed, but a rescue system still answers at ", true},
		{"Ctrl-C", installtest.TalosSilent, "", true, exitAborted, "\nTalos is on" + mirrorSays + recorded, true},
		{"another cluster", installtest.TalosOtherCluster, "", false, exitGeneric, "\n" + recorded + "ump: another cluster's Talos answers at 203.0.113.10\n", false},
		{"a Talos without a configuration", installtest.TalosOpen, "", false, exitGeneric, "\n" + recorded + "ump: web-01 runs Talos without a configuration", false},
		{"the old system", installtest.TalosSilent, "/dev/sdb1", false, exitUnreachable, "\nump: the new system is installed, but web-01 runs another one: ", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			e.talos.answer, e.talos.after = c.answer, c.after
			if c.stop {
				e.talos.asked = e.interruptNow
			} else if c.answer != installtest.TalosOpen {
				t.Setenv("UMP_WAIT", "150ms")
			}
			_, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes", "--disks", nvmeByID+","+secondByID)...)
			if code != c.code || !strings.Contains(errOut, c.says) || strings.Contains(errOut, "both disks. ") != c.both {
				t.Errorf("code %d, want %d and %q\n%s", code, c.code, c.says, errOut)
			}
			if c.after != "/dev/sdb1" {
				e.recorded(c.name)
			}
		})
	}

	// the reboot itself fails
	e, file := newTalosEnv(t, "controlplane")
	defer func() { fakePower.rebootErr = nil }()
	e.onRemote = func(argv []string, stdin string) (string, string, int, bool) {
		if connection(argv) == "pinned reboot" {
			fakePower.rebootErr = errors.New("the reset button is stuck")
			return "", "Failed to reboot\n", 1, true
		}
		return e.talos.remote(argv, stdin)
	}
	_, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes", "--disks", nvmeByID+","+secondByID)...)
	if code != exitGeneric || !strings.HasSuffix(errOut, "\nTalos is on"+mirrorSays+recorded+"ump: account one: web-01 is installed, but the reboot failed: the reset button is stuck\n") {
		t.Errorf("a reboot that fails: code %d\n%s", code, errOut)
	}
}

// fails has e's storage answer what its installer can do with an error, at
// these times.
func (e *testEnv) fails(times ...int) {
	_, storage, _ := strings.Cut(e.read(), "\nstorage: ")
	to, err := url.Parse(strings.TrimSpace(storage))
	if err != nil {
		e.t.Fatal(err)
	}
	proxy, asked := httputil.NewSingleHostReverseProxy(to), 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/install/capabilities.json" {
			if asked++; slices.Contains(times, asked) {
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	e.t.Cleanup(srv.Close)
	e.write(testConfig + "storage: " + srv.URL + "\n")
}

// TestTalosMirrorOnSeveral: a mirror on some of the servers of a
// multiinstall, whose question tells them from those with one disk.
func TestTalosMirrorOnSeveral(t *testing.T) {
	const pair = nvmeByID + "," + secondByID
	three := "servers:\n  web-01:\n    profile: %s\n  db-01:\n    profile: talos-1.15\n    machine-config: FILE\n    disks: [" + nvmeByID + ", " + secondByID + "]\n    via: direct\n"
	for _, c := range []struct {
		name  string
		plan  string // of web-01's part, after its profile
		args  []string
		says  []string
		sends map[string]string
	}{
		{"on both", "", []string{"web-01", "db-01", "--profile", "talos-1.15", "--machine-config", "FILE", "--via", "direct", "--disks", pair},
			[]string{"\nweb-01: Its disks " + nvmeByID + " and " + secondByID + " are erased and become a mirror; the other disks stay as they are.\n",
				"\ndb-01: Its disks " + nvmeByID + " and " + secondByID + " are erased and become a mirror; the other disks stay as they are.\n",
				"\nInstall on these 2 servers? Two disks of each are erased; the others stay as they are. [y/N]: ",
				"\n[db-01] ==> system disks: " + nvmeByID + " (476G SSD EXAMPLE-1) and " + secondByID + " (476G SSD EXAMPLE-1), both erased whole, ",
				"\n[web-01] Talos runs from" + mirrorSays, "\n[db-01] Talos runs from both disks. Nothing tells you when one dies: [UU] in \"talosctl -n 203.0.113.11 read "},
			map[string]string{"203.0.113.10": pair, "203.0.113.11": pair}},
		{"on both, with every disk", "", []string{"web-01", "db-01", "--profile", "talos-1.15", "--machine-config", "FILE", "--via", "direct", "--disks", pair, "--erase-all"},
			[]string{"\nweb-01: Every disk of the server is erased; Talos goes on " + nvmeByID + " and " + secondByID + " as a mirror.\n", "\nInstall on these 2 servers? Every disk of each is erased. [y/N]: "},
			map[string]string{"203.0.113.10": pair, "203.0.113.11": pair}},
		{"beside one disk", "talos-1.15\n    machine-config: FILE\n    disks: [" + secondByID + "]\n    via: direct", nil,
			[]string{"\nweb-01: Its disk " + secondByID + " is erased; the other disks stay as they are.\n",
				"\nInstall on these 2 servers? One disk each is erased on web-01, and two each on db-01; the others stay as they are. [y/N]: "},
			map[string]string{"203.0.113.10": secondByID, "203.0.113.11": pair}},
		{"beside another system", "debian-13", nil,
			[]string{"\nInstall on these 2 servers? Every disk of each is erased, but for db-01 (Talos), where two disks are and the others stay as they are. "}, map[string]string{"203.0.113.11": pair}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			e.directRoot, e.machines = true, map[string]*fakeMachine{}
			args := []string{"server", "multiinstall", "--account", "one"}
			if c.plan != "" {
				args = append(args, "--plan", writePlan(t, strings.ReplaceAll(fmt.Sprintf(three, c.plan), "FILE", file)))
			}
			if c.plan == "debian-13" {
				e.talos.other = "203.0.113.10"
			}
			for _, a := range c.args {
				args = append(args, strings.Replace(a, "FILE", file, 1))
			}
			_, errOut, code := e.check("y\n", true, file, args...)
			if code != 0 || strings.Contains(errOut, "Which disk") {
				t.Errorf("code %d\n%s", code, errOut)
			}
			lacks(t, "stderr", errOut, c.says...)
			sends := map[string]string{}
			for i, argv := range e.remoteCalls {
				if connection(argv) != "pinned upload" {
					continue
				}
				var s sentTalos
				if err := json.Unmarshal([]byte(e.remoteStdin[i]), &s); err != nil {
					t.Fatal(err)
				}
				sends[sshAddr(argv)] = strings.Join(s.Disks, ",")
				if (s.Talos.Mirror == true) != (len(s.Disks) == 2) || s.Talos.EraseOthers != slices.Contains(c.args, "--erase-all") {
					t.Errorf("%s: %v, mirror %v, erase_others %v", sshAddr(argv), s.Disks, s.Talos.Mirror, s.Talos.EraseOthers)
				}
			}
			if fmt.Sprint(sends) != fmt.Sprint(c.sends) {
				t.Errorf("the installers got %v, want %v", sends, c.sends)
			}
		})
	}

	// the reason of one that ended with an error says which disks hold Talos,
	// also where the state cannot be written
	for _, broken := range []bool{false, true} {
		e, file := newTalosEnv(t, "controlplane")
		e.directRoot, e.machines = true, map[string]*fakeMachine{}
		t.Setenv("UMP_WAIT", "300ms")
		e.talos.answers["203.0.113.10"], e.talos.answers["203.0.113.11"] = installtest.TalosOtherCluster, installtest.TalosOtherCluster
		want := "recorded"
		if broken {
			want = "not recorded; record it (see above)"
			e.talos.asked = func() { e.writeState("servers: [") }
		}
		plan := strings.ReplaceAll(fmt.Sprintf(three, "talos-1.15\n    machine-config: FILE\n    disks: ["+secondByID+"]\n    via: direct"), "FILE", file)
		out, errOut, code := e.check("", false, file, "server", "multiinstall", "--account", "one", "--yes", "--plan", writePlan(t, plan))
		if code != exitGeneric {
			t.Errorf("code %d\n%s", code, errOut)
		}
		expectRows(t, out, [][]string{{"SERVER", "HOSTNAME", "INSTALLED", "PROVISIONED", "REASON"},
			{"web-01", "web-01", "no", "-", "another cluster's Talos answers at 203.0.113.10; talos-1.15 is on its disk and " + want},
			{"db-01", "db-01", "no", "-", "another cluster's Talos answers at 203.0.113.11; talos-1.15 is on both its disks and " + want}})
	}
}

// TestSomeDisksWords: the question about servers with one disk for Talos, with
// a mirror, and with another system, which loses every disk or keeps its data.
func TestSomeDisksWords(t *testing.T) {
	const (
		some  = "\nInstall on these 3 servers? Every disk of each is erased, but for "
		talos = "db-01 (Talos), where one disk is and the others stay as they are, and cache-01 (Talos), where two disks are and the others stay as they are"
	)
	for name, c := range map[string]struct{ first, want string }{
		"erased":    {"    profile: debian-13\n", some + talos + ". "},
		"kept":      {"    profile: debian-13\n    keep-data: true\n", some + talos + ", and 203.0.113.10 (keep-data): there the running system is shut down "},
		"all Talos": {"    profile: talos-1.15\n    machine-config: FILE\n", "\nInstall on these 3 servers? One disk each is erased on 203.0.113.10, db-01, and two each on cache-01; the others stay as they are. [y/N]: "},
	} {
		t.Run(name, func(t *testing.T) {
			e, file := newTalosEnv(t, "worker")
			_, storage, _ := strings.Cut(e.read(), "\nstorage: ")
			e.write(strings.Replace(testConfig, "password: wrong", "password: s3cret\n    variant: b", 1) + "storage: " + storage)
			node := "    profile: talos-1.15\n    machine-config: FILE\n"
			plan := "servers:\n  203.0.113.10:\n" + c.first + "  db-01:\n" + node + "  cache-01:\n" + node + "    disks: [" + nvmeByID + ", " + secondByID + "]\n"
			_, errOut, code := e.check("n\n", true, file, "server", "multiinstall", "--plan", writePlan(t, strings.ReplaceAll(plan, "FILE", file)))
			if code != exitAborted || !strings.Contains(errOut, c.want) || len(e.installs) != 0 {
				t.Errorf("code %d, want %q\n%s", code, c.want, errOut)
			}
		})
	}
}
