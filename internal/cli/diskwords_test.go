// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ofzhur/ump/internal/pxe"
	"github.com/ofzhur/ump/pkg/disks"
)

// newWordsEnv has the published profiles beside what newDisksEnv has.
func newWordsEnv(t *testing.T) *testEnv {
	e := newDisksEnv(t)
	e.writeProfiles()
	return e
}

// TestReinstallSaysWhatIsOnTheDisks: the question of a reinstall begins
// with what is on the disks, where a look at the running system works.
// Nothing but that look was done before the answer; the kernel's names in
// --disks may be in a note there as well.
func TestReinstallSaysWhatIsOnTheDisks(t *testing.T) {
	const asked = " on fake/1 (web-01, 203.0.113.10) as web-01? Every disk of the server is erased."
	args := []string{"server", "reinstall", "web-01", "--no-provision", "--account", "one"}
	for _, c := range []struct {
		name, running string
		more          []string
		want          string
		asks          []string
	}{
		{"data", "debian-13-running", nil,
			`web-01 has data: Debian 13 with data in /var/lib/docker and /data, and a volume group "data" with 5 volumes, btrfs "media" at "/media/photos" and 1 more, at least 1.6 GB used. Erase all of it? Install `, []string{disks.Command}},
		// --disks leaves the other disks alone
		{"some disks", "debian-13-running", []string{"--disks", "/dev/nvme0n1,/dev/nvme1n1"},
			`and 1 more, at least 1.6 GB used. Install `, []string{disks.Command, "cat " + namesNote}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.directRoot, e.disks.running = true, c.running
			_, errOut, code := e.run("n\n", true, append(args, c.more...)...)
			if code != exitAborted || !strings.Contains(errOut, c.want) || !strings.Contains(errOut, asked) {
				t.Errorf("code %d, no %q in\n%s", code, c.want, errOut)
			}
			var asked []string
			for _, argv := range e.remoteCalls[1:] { // (after the login)
				asked = append(asked, argv[len(argv)-1])
			}
			if len(e.disks.lines) != 1 || !strings.Contains(e.disks.lines[0], "; mode=running; folders=0; limit=") || !slices.Equal(asked, c.asks) || powered() != "" || len(e.keyAdds) != 0 {
				t.Errorf("more than a look before the answer: %q, %q, provider %q, keys %v", e.disks.lines, asked, powered(), e.keyAdds)
			}
			noLocks(t, "declined")
		})
	}

	// the answer is yes: the installation runs as ever
	e := newWordsEnv(t)
	e.directRoot = true
	if _, errOut, code := e.run("y\n", true, args...); code != 0 || !strings.Contains(errOut, "Erase all of it?") || !e.installed {
		t.Errorf("yes: code %d, installed %v\n%s", code, e.installed, errOut)
	}
}

// aside is a look at a server with Debian on nvme0n1, or nothing on it, and
// with volumes of the provider: the lines of each are its devices,
// signatures and how much it holds.
func aside(system bool, volumes ...string) func(marker string) (string, string, int) {
	sections := map[string]string{
		"devices":    "dev nvme0n1 size=1000215216 nvme=S4GENA0M100001\n",
		"mounts":     "",
		"signatures": "",
		"unmounted":  "",
		"systems":    "",
		"samples":    "",
	}
	if system {
		sections["devices"] += "dev nvme0n1p1 size=991209472 parent=nvme0n1 part=1 start=2048 dev=259:3\n"
		sections["mounts"] = "mount 259:3 ext4 / / /dev/nvme0n1p1 -\nused /dev/nvme0n1p1 /dev/nvme0n1p1 3027344\n"
		sections["signatures"] = "sig nvme0n1 table=gpt tableid=11111111-2222-4333-8444-555555555555\nsig nvme0n1p1 type=ext4 uuid=11111111-0000-4000-8000-00000000000b\n"
		sections["systems"] = "system - id=debian version_id=12 name=Debian\\040GNU/Linux host=web-01\nfstab UUID=11111111-0000-4000-8000-00000000000b / ext4 defaults\n"
	} else {
		sections["signatures"] = "sig nvme0n1 status=2\n"
		sections["samples"] = "sample nvme0n1 75497472 75497472 0 3db0cafd8b4f62b468524b2b975318814b193dd89edfa89bfd4ee86c2a39a4af\n"
	}
	for _, v := range volumes {
		for line := range strings.Lines(v) {
			switch kind, _, _ := strings.Cut(line, " "); kind {
			case "dev":
				sections["devices"] += line
			case "sig":
				sections["signatures"] += line
			case "super":
				sections["unmounted"] += line
			case "sample":
				sections["samples"] += line
			}
		}
	}
	return func(marker string) (string, string, int) {
		out := marker + " about\nformat 1\nmode running\nuid 0\narch x86_64\nfirmware uefi\nboot b\nuptime 100\nnow 1000000\nmachine\ntools blkid lvs mdadm btrfs dumpe2fs xfs_db\n"
		for _, name := range []string{"devices", "mounts", "signatures", "unmounted", "systems", "samples"} {
			out += marker + " " + name + "\n" + sections[name]
		}
		var b strings.Builder
		for line := range strings.Lines(out) {
			if !strings.HasPrefix(line, marker) {
				line = strings.ReplaceAll(line, " ", "\t")
			}
			b.WriteString(line)
		}
		return b.String() + marker + " end ok\n", "", 0
	}
}

// customers is a volume of the provider with 412 GB on it.
func customers(name, serial string) string {
	return "dev " + name + " size=1048576000 vendor=HC model=Volume vpd=" + serial + "\n" +
		"sig " + name + " type=ext4 uuid=33333333-0000-4000-8000-0000" + serial + " label=customers\n" +
		"super " + name + " blocks=131072000 free=30486500 block=4096 meta=0\n"
}

// TestReinstallSaysVolumes: a volume of the provider does not count for
// the server's word, and an installation without --disks erases it: the
// question says so.
func TestReinstallSaysVolumes(t *testing.T) {
	const on = `sdb, a volume of the provider (537 GB), holds ext4 "customers", 412 GB used: it is erased too. `
	volume := customers("sdb", "12345670")
	with := func(fields string) string { return strings.Replace(volume, "vendor=HC model=Volume", fields, 1) }
	for name, c := range map[string]struct {
		answer func(string) (string, string, int)
		more   []string
		want   string
	}{
		"an old system and a volume": {aside(true, volume), nil, "web-01 has only its system: Debian 12 only, 3.1 GB used. " + on + "Erase all of it? Install "},
		"a blank disk and a volume":  {aside(false, volume), nil, "web-01: one disk, and it looks empty. " + on + "Erase all of it? Install "},
		"a volume with nothing on it": {aside(true, "dev sdb size=1048576000 vendor=HC model=Volume vpd=12345670\nsig sdb status=2\nsample sdb 75497472 75497472 0 3db0cafd8b4f62b468524b2b975318814b193dd89edfa89bfd4ee86c2a39a4af\n"), nil,
			"3.1 GB used. Erase all of it? Install "},
		"unknown bytes": {aside(false, "dev sdb size=1048576000 vendor=HC model=Volume vpd=12345670\nsig sdb status=2\nsample sdb 75497472 75497472 900 a96dcd07f20ec6b4b9d5b0f0f5a1c3de00112233445566778899aabbccddeeff\n"), nil,
			"sdb, a volume of the provider (537 GB), holds bytes nobody can name: it is erased too. Erase all of it? Install "},
		"a blank server":         {aside(false), nil, "web-01: one disk, and it looks empty. Install "},
		"--disks leaves it":      {aside(true, volume), []string{"--disks", "/dev/nvme0n1"}, "3.1 GB used. Install "},
		"a USB disk":             {aside(true, with("usb=1")), nil, "3.1 GB used. Erase all of it? Install "},
		"a volume nobody writes": {aside(true, with("vendor=HC model=Volume ro=1")), nil, "3.1 GB used. Erase all of it? Install "},
		"five volumes": {aside(true, volume, customers("sdc", "12345671"), customers("sdd", "12345672"), customers("sde", "12345673"), customers("sdf", "12345674")), nil,
			on + strings.Replace(on, "sdb", "sdc", 1) + strings.Replace(on, "sdb", "sdd", 1) + "2 more volumes of the provider hold something: they are erased too. Erase all of it? Install "},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWordsEnv(t)
			e.directRoot, e.disks.answer = true, c.answer
			_, errOut, code := e.run("n\n", true, append([]string{"server", "reinstall", "web-01", "--no-provision", "--account", "one"}, c.more...)...)
			if code != exitAborted || !strings.Contains(errOut, c.want) {
				t.Errorf("code %d, no %q in\n%s", code, c.want, errOut)
			}
			if strings.Contains(errOut, "of the provider") && !strings.Contains(c.want, "of the provider") {
				t.Errorf("it speaks of volumes:\n%s", errOut)
			}
		})
	}
}

// TestReinstallWithoutALook: where nobody is asked or nothing is erased
// there is no look, and one that fails, sees nothing or takes too long
// leaves the question as it is without it.
func TestReinstallWithoutALook(t *testing.T) {
	args := []string{"server", "reinstall", "web-01", "--no-provision", "--account", "one"}
	plain := func(t *testing.T, e *testEnv, looks int, also string, more ...string) {
		t.Helper()
		_, errOut, code := e.run("n\n", true, append(args, more...)...)
		question := ""
		for line := range strings.Lines(errOut) {
			if strings.Contains(line, "[y/N]") {
				question = line
			}
		}
		if code != exitAborted || !strings.HasPrefix(question, "Install ") && !strings.HasPrefix(question, "Bring ") && !strings.HasPrefix(question, "Reinstall ") {
			t.Errorf("code %d, the question is %q\n%s", code, question, errOut)
		}
		if len(e.disks.lines) != looks || !strings.Contains(errOut, also) {
			t.Errorf("%d looks, want %d, and %q in\n%s", len(e.disks.lines), looks, also, errOut)
		}
	}
	root := func(t *testing.T) *testEnv {
		e := newWordsEnv(t)
		e.directRoot = true
		return e
	}
	t.Run("no login", func(t *testing.T) { plain(t, newWordsEnv(t), 0, " no (tried root") })
	t.Run("dry run", func(t *testing.T) { plain(t, root(t), 0, "", "--dry-run") })
	t.Run("keep-data", func(t *testing.T) { plain(t, root(t), 0, "", "--keep-data") })
	t.Run("no root", func(t *testing.T) {
		e := root(t)
		e.disks.running = "debian-13-no-root"
		plain(t, e, 1, "")
	})
	t.Run("not an answer", func(t *testing.T) {
		e := root(t)
		e.disks.answer = func(string) (string, string, int) { return "motd\n", "", 127 }
		plain(t, e, 1, "What is on the disks of web-01 is not known: the look at the disks of web-01 failed (exit status 127)")
	})
	t.Run("FreeBSD", func(t *testing.T) {
		e := root(t)
		e.onRemote = func(argv []string, stdin string) (string, string, int, bool) {
			if strings.HasPrefix(argv[len(argv)-1], "id -u;") {
				return "0\n-\nFreeBSD 15.1-RELEASE\n-\namd64\nFreeBSD\n", "", 0, true
			}
			return "", "", 0, false
		}
		plain(t, e, 0, "yes (FreeBSD 15.1-RELEASE)")
	})
	t.Run("too slow", func(t *testing.T) {
		old := disksWait
		disksWait = 50 * time.Millisecond
		defer func() { disksWait = old }()
		e := root(t)
		e.remoteGate = func(addr string, argv []string) {
			if argv[len(argv)-1] == disks.Command {
				time.Sleep(2 * disksWait)
			}
		}
		plain(t, e, 1, "What is on the disks of web-01 is not known: the look at the disks of web-01 did not end within ")
	})
	t.Run("--yes", func(t *testing.T) {
		e := root(t)
		if _, errOut, code := e.run("", true, append(args, "--yes")...); code != 0 || len(e.disks.lines) != 0 {
			t.Errorf("code %d, %d looks\n%s", code, len(e.disks.lines), errOut)
		}
	})
	t.Run("no terminal", func(t *testing.T) {
		e := root(t)
		if _, errOut, code := e.run("", false, args...); code != exitAborted || len(e.remoteCalls) != 0 || !strings.Contains(errOut, "needs confirmation") {
			t.Errorf("code %d, %d calls\n%s", code, len(e.remoteCalls), errOut)
		}
	})
}

// seenAtBoot are the disks that the last network boot of web-07 reported.
func seenAtBoot(t *testing.T, e *testEnv, seen []pxe.GuardDisk) {
	t.Helper()
	at := e.now.Add(-time.Hour)
	st := &pxe.Status{Daemon: "pxe0", Site: "fra1", Version: "v0.8.0", Started: at, Updated: at,
		Machines: map[string]*pxe.Seen{"0c:c4:7a:aa:bb:01": {Name: "web-07", At: at, Answer: pxe.ModeRescue, Hello: &pxe.Hello{At: at, Rescue: "2026.11.01", GuardDisks: seen}}}}
	if err := pxeStoreOf().PutStatus(context.Background(), st); err != nil {
		t.Fatal(err)
	}
}

// TestUnattendedSaysWhatIsOnTheDisks: the question of an unattended
// installation has the sentence too, and leaves to its own words what it
// may erase.
func TestUnattendedSaysWhatIsOnTheDisks(t *testing.T) {
	e := setupUnattended(t, fleetPXE)
	e.directRoot = true
	_, errOut, code := e.run("n\n", true, "server", "reinstall", "pxe/web-07", "--unattended", "--no-provision")
	if code != exitAborted || !strings.Contains(errOut, "\nweb-07 has data: Debian 13 with data in ") || !strings.Contains(errOut, "at least 1.6 GB used. Erase pxe/web-07 (web-07") || strings.Contains(errOut, "Erase all of it?") {
		t.Errorf("code %d\n%s", code, errOut)
	}
	if armOf(t, "web-07") != nil {
		t.Error("armed without an answer")
	}

	// a volume of the provider is named where the installation may erase it:
	// it was among the disks of the machine's last boot
	system, volume := "serial:S4GENA0M100001", "serial:12345670"
	for name, c := range map[string]struct {
		seen []pxe.GuardDisk
		more []string
		want string
	}{
		"among them":      {[]pxe.GuardDisk{{Path: "/dev/nvme0n1", ID: &system}, {Path: "/dev/sdb", ID: &volume}}, nil, `sdb, a volume of the provider (537 GB), holds ext4 "customers", 412 GB used: it is erased too. Erase pxe/web-07`},
		"not among them":  {[]pxe.GuardDisk{{Path: "/dev/nvme0n1", ID: &system}}, nil, "3.1 GB used. Erase pxe/web-07"},
		"blank ones only": {nil, nil, "3.1 GB used. Erase pxe/web-07"},
		"others by name":  {nil, []string{"--disks", "serial:S4GENA0M100001"}, "3.1 GB used. Erase pxe/web-07"},
	} {
		t.Run(name, func(t *testing.T) {
			e := setupUnattended(t, fleetPXE)
			e.directRoot, e.disks.answer = true, aside(true, customers("sdb", "12345670"))
			if c.seen != nil {
				seenAtBoot(t, e, c.seen)
			}
			_, errOut, code := e.run("n\n", true, append([]string{"server", "reinstall", "pxe/web-07", "--unattended", "--no-provision"}, c.more...)...)
			if code != exitAborted || !strings.Contains(errOut, c.want) || strings.Contains(errOut, "Erase all of it?") {
				t.Errorf("code %d, no %q in\n%s", code, c.want, errOut)
			}
		})
	}
}
