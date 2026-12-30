// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	inst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/profile"
	"github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/disks"
)

// The disks of web-01 in these tests: its system disk, a volume of the
// provider beside it, two disks without any serial number, and one of another
// size. The kernel's name comes before each.
const (
	systemDisk = " size=83886080 rotational=0 vendor=QEMU model=QEMU\\040HARDDISK vpd=SYSTEM01 links=by-id/scsi-0QEMU_QEMU_HARDDISK_SYSTEM01\\040by-path/pci-0000:00:05.0-scsi-0:0:0:0"
	dataDisk   = " size=20971520 rotational=0 vendor=HC model=Volume vpd=103000001 links=by-id/scsi-0HC_Volume_103000001\\040by-path/pci-0000:00:05.0-scsi-0:0:0:1"
	bareDisk   = " size=83886080 links=by-path/pci-0000:00:06.0"
	otherBare  = " size=83886080 links=by-path/pci-0000:00:07.0"
	bigBare    = " size=93886080 links=by-path/pci-0000:00:06.0"
	// the system disk after somebody enlarged it, and two disks of one maker
	// with one serial number
	grownDisk = " size=93886080 rotational=0 vendor=QEMU model=QEMU\\040HARDDISK vpd=SYSTEM01 links=by-id/scsi-0QEMU_QEMU_HARDDISK_SYSTEM01\\040by-path/pci-0000:00:05.0-scsi-0:0:0:0"
	twinOne   = " size=83886080 vpd=SAME0001 links=by-path/pci-0000:00:07.0"
	twinTwo   = " size=83886080 vpd=SAME0001 links=by-path/pci-0000:00:08.0"
	// two disks of one size, as a system without udev shows them: the kernel has the
	// serial number of one alone
	numbered = " size=83886080 vpd=S0000001"
	nameless = " size=83886080"
)

// namesTest is web-01 with the disks that the kernel shows in the running
// system and in the UMP rescue system (names), the lines "dev NAME ...".
type namesTest struct {
	*testEnv
	running, rescue []string
	uptime          int
	// looks are the systems that were asked, each with what the provider
	// had been told by then; fail answers a look in its place
	looks []string
	fail  func(system string) (code int, ok bool)
	// late are the disks that the rescue system shows from its third look on
	late []string
	// live: the running system is the provider's rescue system
	live bool
}

func newNamesTest(t *testing.T, running, rescue []string) *namesTest {
	n := &namesTest{testEnv: newWordsEnv(t), running: running, rescue: rescue, uptime: 100}
	n.disks.answer = func(marker string) (string, string, int) {
		system, lines, said := "running", n.running, 0
		if n.kexeced || n.inImage {
			system, lines = "rescue", n.rescue
		}
		n.looks = append(n.looks, strings.TrimSuffix(system+" "+powered(), " "))
		for _, l := range n.looks {
			if strings.HasPrefix(l, "rescue") {
				said++
			}
		}
		if said > 2 && n.late != nil {
			lines = n.late
		}
		if n.fail != nil {
			if code, ok := n.fail(system); ok {
				return "", "sh: 1: awk: not found\n", code
			}
		}
		return disksAre(marker, n.disks.lines[len(n.disks.lines)-1], n.uptime, system == "rescue" || n.live, lines), "", 0
	}
	return n
}

// disksAre is the answer of the script whose first line is given; memory says
// that it runs in a rescue system.
func disksAre(marker, line string, uptime int, memory bool, lines []string) string {
	_, mode, _ := strings.Cut(line, "mode=")
	mode, _, _ = strings.Cut(mode, ";")
	about := fmt.Sprintf("format 1\nmode %s\nuid 0\narch x86_64\nfirmware uefi\nboot b\nuptime %d\nnow 1000000\nmachine\ntools blkid\n", mode, uptime)
	if memory {
		about += "memory 1\n"
	}
	devices := "dev " + strings.Join(lines, "\ndev ") + "\n"
	if mode == disks.FromRunning {
		devices += marker + " mounts\nswap /dev/sda9\n"
	}
	return marker + " about\n" + strings.ReplaceAll(about, " ", "\t") + marker + " devices\n" + strings.ReplaceAll(strings.ReplaceAll(devices, " ", "\t"), marker+"\t", marker+" ") + marker + " end ok\n"
}

func (n *namesTest) reinstall(more ...string) (string, int) {
	n.t.Helper()
	n.looks = nil
	_, errOut, code := n.run("", false, append([]string{"server", "reinstall", "web-01", "--no-provision", "--account", "one", "--yes"}, more...)...)
	return errOut, code
}

const (
	inRescue     = "Nothing was written to the disks of web-01, which stays in the UMP rescue system (ump ssh web-01 --staging); "
	backByReboot = inRescue + "ump server reboot web-01 --hard starts the old system again\n"
	backByLeave  = inRescue + "ump server unrescue web-01 --reboot starts the old system again\n"
	systemText   = "42.95 GB virtual QEMU HARDDISK, serial number system01"
	dataText     = "10.74 GB volume Volume, serial number 103000001"
	rescuesNames = " (the names are those of the rescue system: ump did not read what they are in the installed system).\n"
	swapped      = "ump: /dev/sda is " + dataText + " in the rescue system, and in the running system it was another disk: " + systemText +
		". That one is /dev/sdb now, and /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_SYSTEM01 in every system: name it so. The kernel gives such names anew at every start. "
	unnoted  = ": another run takes such names as they are there. /dev/sda was " + systemText + ": name it /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_SYSTEM01.\n"
	bareText = "/dev/vda is 42.95 GB virtual (unknown model), no serial number, which cannot be compared for certain with the running system (the two systems show no serial number or WWID that says it; its size and its connection are the same).\n"
)

// TestNamesOfDisks: what a kernel's name in --disks is in the running system,
// it has to be in the rescue system.
func TestNamesOfDisks(t *testing.T) {
	was := []string{"sda" + systemDisk, "sdb" + dataDisk}
	now := []string{"sda" + dataDisk, "sdb" + systemDisk}
	root := func(n *namesTest) { n.directRoot = true }
	for name, c := range map[string]struct {
		running, rescue []string
		setup           func(n *namesTest)
		more            []string
		looks           string
		said            string // a line, or the end of the output with an error
		refused         bool
	}{
		"as they were": {was, was, root, []string{"--disks", "/dev/sda"}, "running, rescue",
			"\n/dev/sda is " + systemText + ", as in the running system.\nInstalling ", false},
		"both, as they were": {was, was, root, []string{"--disks", "/dev/sda,/dev/sdb"}, "running, rescue",
			"\n/dev/sda is " + systemText + ", as in the running system; /dev/sdb is " + dataText + ", as in the running system.\nInstalling ", false},
		"another disk": {was, now, root, []string{"--disks", "/dev/sda"}, "running, rescue", swapped + backByReboot, true},
		"another disk, as a sudo user": {was, now, func(n *namesTest) { n.directSudo = true }, []string{"--disks", "/dev/sda"},
			"running, rescue", swapped + backByReboot, true},
		"another disk, a dry run": {was, now, root, []string{"--disks", "/dev/sda", "--dry-run"}, "running, rescue", swapped + backByReboot, true},
		"as they were, a dry run": {was, was, root, []string{"--disks", "/dev/sda", "--dry-run"}, "running, rescue",
			", as in the running system.\nInstallation plan for ", false},
		// which of the two is the first is another one, and the layout may
		// give them different things
		"two that changed places": {was, now, root, []string{"--disks", "/dev/sda,/dev/sdb"}, "running, rescue",
			"/dev/sdb is " + systemText + " in the rescue system, and in the running system it was another disk: " + dataText +
				". That one is /dev/sda now, and /dev/disk/by-id/scsi-0HC_Volume_103000001 in every system: name it so. The kernel gives such names anew at every start. " + backByReboot, true},
		"another disk, and the one that was meant is not there": {was, []string{"sda" + dataDisk}, root, []string{"--disks", "/dev/sda"}, "running, rescue",
			systemText + ". The rescue system shows no disk of that size with that number; its path was /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_SYSTEM01. The kernel gives such names anew at every start. " + backByReboot, true},
		"not there": {was, was[:1], root, []string{"--disks", "/dev/sda,/dev/sdb"}, "running, rescue",
			"ump: /dev/sdb is not there in the rescue system: in the running system it was " + dataText + ". The rescue system shows no disk of that size with that number; its path was /dev/disk/by-id/scsi-0HC_Volume_103000001. The kernel gives such names anew at every start. " + backByReboot, true},
		"not there, by another name": {was, []string{"sda" + systemDisk, "sdc" + dataDisk}, root, []string{"--disks", "/dev/sdb"}, "running, rescue",
			". That one is /dev/sdc now, and /dev/disk/by-id/scsi-0HC_Volume_103000001 in every system: name it so. ", true},
		"a name that the running system does not have": {was[:1], was, root, []string{"--disks", "/dev/sdb"}, "running, rescue",
			"\n/dev/sdb is " + dataText + ", and the running system had no disk of that name.\nInstalling ", false},

		"no serial number, nothing differs": {[]string{"vda" + bareDisk, "vdb" + otherBare}, []string{"vda" + bareDisk, "vdb" + otherBare}, root, []string{"--disks", "/dev/vda"},
			"running, rescue", "\n" + bareText + "Installing ", false},
		"no serial number, another connection": {[]string{"vda" + bareDisk, "vdb" + otherBare}, []string{"vda" + otherBare, "vdb" + bareDisk}, root, []string{"--disks", "/dev/vda"},
			"running, rescue", ". Nothing says which disk that is now; its path was /dev/disk/by-path/pci-0000:00:06.0. The kernel gives such names anew at every start. " + backByReboot, true},
		"no serial number, another size": {[]string{"vda" + bareDisk}, []string{"vda" + bigBare}, root, []string{"--disks", "/dev/vda"},
			"running, rescue", "ump: /dev/vda is 48.07 GB virtual (unknown model), no serial number in the rescue system, and in the running system it was another disk: 42.95 GB ", true},

		// the installer's shell takes the names apart at blanks and fills in
		// patterns: what it takes is compared
		"a blank after the comma": {was, now, root, []string{"--disks", "/dev/sdx, /dev/sda"}, "running, rescue", swapped + backByReboot, true},
		"a blank between them":    {was, now, root, []string{"--disks", "/dev/sdx /dev/sda"}, "running, rescue", swapped + backByReboot, true},
		"a blank before it":       {was, now, root, []string{"--disks", " /dev/sda"}, "running, rescue", swapped + backByReboot, true},
		"a pattern":               {was, now, root, []string{"--disks", "/dev/sd[a]"}, "running, rescue", swapped + backByReboot, true},
		"a pattern, as they were": {was, was, root, []string{"--disks", "/dev/sd[!b-z]"}, "running, rescue",
			"\n/dev/sda is " + systemText + ", as in the running system.\nInstalling ", false},
		"a pattern that did not mean this one": {[]string{"sda" + systemDisk, "sdc" + dataDisk}, was, root, []string{"--disks", "/dev/sd[ab]"}, "running, rescue",
			"ump: /dev/sdb is " + dataText + " in the rescue system, and the running system had no disk of that name. The kernel gives such names anew at every start. " + backByReboot, true},
		"a disk by its number": {was, now, root, []string{"--disks", "/dev/block/8:0,/dev/disk/by-diskseq/1"}, "running, rescue",
			"\nump could not compare /dev/block/8:0, /dev/disk/by-diskseq/1 with the running system: the kernel gives no disk such a name.\nInstalling ", false},

		// a serial number that two disks have says nothing
		"two with one serial number": {[]string{"sda" + twinOne, "sdb" + twinTwo}, []string{"sda" + twinTwo, "sdb" + twinOne}, root, []string{"--disks", "/dev/sda"}, "running, rescue",
			"in the running system it was another disk: 42.95 GB SSD (unknown model), serial number SAME0001. Nothing says which disk that is now; its path was /dev/disk/by-path/pci-0000:00:07.0. ", true},
		"two with one serial number, and the one that was meant is not there": {[]string{"sda" + twinOne, "sdb" + twinTwo}, []string{"sda" + twinTwo}, root, []string{"--disks", "/dev/sda"},
			"running, rescue", "in the running system it was another disk: ", true},
		"two with one serial number, and one is left, at that place": {[]string{"sda" + twinOne, "sdb" + twinTwo}, []string{"sda" + twinOne}, root, []string{"--disks", "/dev/sda"}, "running, rescue",
			"ump: /dev/sda is 42.95 GB SSD (unknown model), serial number SAME0001 in the rescue system, and in the running system there were more disks with that number: nothing says which of them this is. Where it is the disk that was meant, name it /dev/disk/by-path/pci-0000:00:07.0. ", true},
		"two with one serial number, as they were": {[]string{"sda" + twinOne, "sdb" + twinTwo}, []string{"sda" + twinOne, "sdb" + twinTwo}, root, []string{"--disks", "/dev/sda"}, "running, rescue",
			", which cannot be compared for certain with the running system (another disk has the same serial number; its size and its connection are the same).\nInstalling ", false},

		// a number in one of the systems alone says it all the same where the
		// other one has it under another name
		"no serial number now, and known by another name": {[]string{"sda" + numbered, "sdb" + nameless}, []string{"sda" + nameless, "sdb" + numbered}, root, []string{"--disks", "/dev/sda"},
			"running, rescue", "ump: /dev/sda is 42.95 GB SSD (unknown model), no serial number in the rescue system, and in the running system it was another disk: 42.95 GB SSD (unknown model), serial number S0000001. That one is /dev/sdb now, ", true},
		"no serial number before, and known by another name": {[]string{"sda" + numbered, "sdb" + nameless}, []string{"sda" + nameless, "sdb" + numbered}, root, []string{"--disks", "/dev/sdb"},
			"running, rescue", "ump: /dev/sdb is 42.95 GB SSD (unknown model), serial number S0000001 in the rescue system, and in the running system it was another disk: 42.95 GB SSD (unknown model), no serial number. Nothing says which disk that is now. ", true},
		"no serial number before": {[]string{"sda" + nameless}, []string{"sda" + numbered}, root, []string{"--disks", "/dev/sda"}, "running, rescue",
			"serial number S0000001, which cannot be compared for certain with the running system (the two systems show no serial number or WWID that says it; its size is the same).\nInstalling ", false},
		"another size": {was, []string{"sda" + grownDisk}, root, []string{"--disks", "/dev/sda"}, "running, rescue",
			"ump: /dev/sda is 48.07 GB virtual QEMU HARDDISK, serial number system01 in the rescue system, and in the running system it had another size, 42.95 GB. Where it is the disk that was meant, name it /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_SYSTEM01. ", true},

		// the provider's way leaves the running system aside, but for this
		"through the provider": {was, now, root, []string{"--disks", "/dev/sda", "--via", "provider"}, "running, rescue rescue,reboot:hard", swapped + backByLeave, true},
		"through the provider, as they were": {was, was, root, []string{"--disks", "/dev/sda", "--via", "provider"}, "running, rescue rescue,reboot:hard",
			"\n/dev/sda is " + systemText + ", as in the running system.\nInstalling ", false},
		"through the provider, no login": {was, now, nil, []string{"--disks", "/dev/sda", "--via", "provider"}, "rescue rescue,reboot:hard",
			"\n/dev/sda is " + dataText + rescuesNames + "Installing ", false},
		"no login": {was, now, nil, []string{"--disks", "/dev/sda,/dev/sdb"}, "rescue rescue,reboot:hard",
			"\n/dev/sda is " + dataText + "; /dev/sdb is " + systemText + rescuesNames + "Installing ", false},
		"FreeBSD": {was, now, func(n *namesTest) { n.fb.runs = true }, []string{"--disks", "/dev/sda"}, "rescue rescue,reboot:hard",
			"\n/dev/sda is " + dataText + rescuesNames + "Installing ", false},
		"FreeBSD, through the provider": {was, now, func(n *namesTest) { n.fb.runs = true }, []string{"--disks", "/dev/sda", "--via", "provider"}, "rescue rescue,reboot:hard",
			"\n/dev/sda is " + dataText + rescuesNames + "Installing ", false},
		"in the rescue system already": {was, now, func(n *namesTest) { n.inImage = true }, []string{"--disks", "/dev/sda"}, "rescue",
			"\n/dev/sda is " + dataText + rescuesNames + "Installing ", false},

		// what names a disk in every system is not asked, nor are all disks
		"by-id":              {was, now, root, []string{"--disks", "/dev/disk/by-id/scsi-0HC_Volume_103000001"}, "", "", false},
		"by-path":            {was, now, root, []string{"--disks", "/dev/disk/by-path/pci-0000:00:05.0-scsi-0:0:0:1", "--via", "provider"}, "", "", false},
		"a serial number":    {was, now, root, []string{"--disks", "serial:103000001"}, "", "", false},
		"every disk":         {was, now, root, nil, "", "", false},
		"one name among two": {was, now, root, []string{"--disks", "/dev/disk/by-id/scsi-0HC_Volume_103000001,/dev//sda"}, "running, rescue", swapped + backByReboot, true},
		"a name that nobody has is the installer's": {was, now, root, []string{"--disks", "/dev/sdx"}, "running, rescue", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			n := newNamesTest(t, c.running, c.rescue)
			if c.setup != nil {
				c.setup(n)
			}
			errOut, code := n.reinstall(c.more...)
			if got := strings.Join(n.looks, ", "); got != c.looks {
				t.Errorf("the looks are %q, not %q", got, c.looks)
			}
			for i, l := range n.disks.lines {
				if !strings.Contains(l, "; mode=disks; ") {
					t.Errorf("it asked for more than the disks: %s", l)
				}
				_, limit, _ := strings.Cut(l, "limit=")
				if s, err := strconv.Atoi(limit); strings.HasPrefix(n.looks[i], "running") && (err != nil || s > 7) {
					t.Errorf("the running system has %q seconds for it", limit)
				}
			}
			switch {
			case c.refused && (code != exitGeneric || len(n.installs) != 0 || !strings.Contains(errOut, c.said) || !strings.Contains(errOut, inRescue)):
				t.Errorf("code %d, %d installers, no %q in\n%s", code, len(n.installs), c.said, errOut)
			case !c.refused && (code != 0 || len(n.installs) != 1 || !strings.Contains(errOut, c.said)):
				t.Errorf("code %d, %d installers, no %q in\n%s", code, len(n.installs), c.said, errOut)
			case c.said == "" && (strings.Contains(errOut, "running system it") || strings.Contains(errOut, "as in the running system") || strings.Contains(errOut, "the names are")):
				t.Errorf("it speaks of names:\n%s", errOut)
			}
		})
	}
}

// TestNamesOfDisksOneLine: an installation whose names did not change prints
// one line more than one that names its disks another way, and is the same
// otherwise.
func TestNamesOfDisksOneLine(t *testing.T) {
	n := newNamesTest(t, []string{"sda" + systemDisk}, []string{"sda" + systemDisk})
	n.directRoot = true
	lines := func(disk string) []string {
		errOut, code := n.reinstall("--disks", disk)
		if code != 0 {
			t.Fatalf("code %d\n%s", code, errOut)
		}
		return strings.Split(errOut, "\n")
	}
	const byID = "/dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_SYSTEM01"
	lines(byID) // (the first run makes a key)
	want, got := lines(byID), lines("/dev/sda")
	i := slices.IndexFunc(got, func(l string) bool { return strings.HasPrefix(l, "/dev/sda is ") })
	if i < 0 || !slices.Equal(want, slices.Delete(slices.Clone(got), i, i+1)) {
		t.Errorf("not one line more:\n%s\n---\n%s", strings.Join(want, "\n"), strings.Join(got, "\n"))
	}
}

// TestNamesOfDisksNotRead: a running system that does not say its disks stops
// nothing; a rescue system that does not say them does, where it is known what
// the names were.
func TestNamesOfDisksNotRead(t *testing.T) {
	was, now := []string{"sda" + systemDisk, "sdb" + dataDisk}, []string{"sda" + dataDisk, "sdb" + systemDisk}
	failsIn := func(system string, code int) func(string) (int, bool) {
		return func(s string) (int, bool) { return code, s == system }
	}
	const cannot = "\nWhat /dev/sda is in the running system of web-01 cannot be compared with the rescue system: "
	t.Run("the running system fails", func(t *testing.T) {
		n := newNamesTest(t, was, now)
		n.directRoot, n.fail = true, failsIn("running", 127)
		errOut, code := n.reinstall("--disks", "/dev/sda")
		if code != 0 || len(n.installs) != 1 || !strings.Contains(errOut, cannot+"the look at the disks of web-01 failed (exit status 127)") || !strings.Contains(errOut, "\n/dev/sda is "+dataText+rescuesNames) {
			t.Errorf("code %d\n%s", code, errOut)
		}
	})
	t.Run("the running system is too slow", func(t *testing.T) {
		old := namesWait
		namesWait = 50 * time.Millisecond
		defer func() { namesWait = old }()
		for _, via := range []string{"direct", "provider"} {
			n := newNamesTest(t, was, now)
			n.directRoot = true
			first := true
			n.remoteGate = func(addr string, argv []string) {
				if argv[len(argv)-1] == disks.Command && first {
					first = false
					time.Sleep(2 * namesWait)
				}
			}
			errOut, code := n.reinstall("--disks", "/dev/sda", "--via", via)
			if code != 0 || len(n.installs) != 1 || !strings.Contains(errOut, cannot+"the look at the disks of web-01 did not end within ") {
				t.Errorf("%s: code %d\n%s", via, code, errOut)
			}
		}
	})
	t.Run("too many disks", func(t *testing.T) {
		var many []string
		for i := range 70 {
			many = append(many, fmt.Sprintf("sd%c%c size=100 vpd=S%d00", 'a'+i/26, 'a'+i%26, i))
		}
		n := newNamesTest(t, many, now)
		n.directRoot = true
		if errOut, code := n.reinstall("--disks", "/dev/sda"); code != 0 || !strings.Contains(errOut, cannot+"ump has no list of the disks of web-01 (70 disks).\n") {
			t.Errorf("code %d\n%s", code, errOut)
		}
	})
	t.Run("the rescue system fails", func(t *testing.T) {
		n := newNamesTest(t, was, was)
		n.directRoot, n.fail = true, failsIn("rescue", 127)
		errOut, code := n.reinstall("--disks", "/dev/sda,/dev/sdb")
		if code != exitGeneric || len(n.installs) != 0 || !strings.HasSuffix(errOut, ". Whether /dev/sda, /dev/sdb is the disk that it was in the running system is not known. "+backByReboot) {
			t.Errorf("code %d\n%s", code, errOut)
		}
		// (as ever, where nobody knows what they were)
		n = newNamesTest(t, was, was)
		n.fail = failsIn("rescue", 127)
		errOut, code = n.reinstall("--disks", "/dev/sda")
		if code != 0 || len(n.installs) != 1 || !strings.Contains(errOut, "\nWhich disks /dev/sda are is not known: ") {
			t.Errorf("no login: code %d\n%s", code, errOut)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		n := newNamesTest(t, was, now)
		n.directRoot = true
		n.fail = func(system string) (int, bool) {
			if system == "rescue" {
				n.interrupt()
			}
			return 0, false
		}
		errOut, code := n.reinstall("--disks", "/dev/sda")
		if code != exitAborted || len(n.installs) != 0 || !strings.Contains(errOut, strings.TrimSuffix(backByReboot, "\n")+".\n") {
			t.Errorf("code %d\n%s", code, errOut)
		}
	})
}

// TestNamesOfDisksLate: a rescue system that has just started may show a disk
// late, and the name may be another disk's then.
func TestNamesOfDisksLate(t *testing.T) {
	defer func(d time.Duration) { disksRest = d }(disksRest)
	disksRest = 30*time.Second + 50*time.Millisecond
	was := []string{"sda" + systemDisk, "sdb" + dataDisk}
	const waits = "\nThe rescue system of web-01 has just started, and does not show every disk of --disks yet: ump waits for them (up to "
	for name, c := range map[string]struct {
		late    []string
		refused string
		looks   int
	}{
		"it comes":           {was, "", 3},
		"another one comes":  {[]string{"sda" + systemDisk, "sdb" + bigBare}, "/dev/sdb is 48.07 GB SSD (unknown model), no serial number in the rescue system, and in the running system it was another disk: ", 3},
		"none comes in time": {nil, "/dev/sdb is not there in the rescue system: ", 0},
	} {
		t.Run(name, func(t *testing.T) {
			n := newNamesTest(t, was, was[:1])
			n.directRoot, n.late, n.uptime = true, c.late, 30
			if c.late == nil {
				// its clock goes on
				n.fail = func(system string) (int, bool) {
					if len(n.looks) > 2 {
						n.uptime++
					}
					return 0, false
				}
			}
			errOut, code := n.reinstall("--disks", "/dev/sda,/dev/sdb")
			if strings.Count(errOut, waits) != 1 || (code != 0) != (c.refused != "") || (len(n.installs) == 0) != (c.refused != "") || !strings.Contains(errOut, c.refused) {
				t.Errorf("code %d, %d installers\n%s", code, len(n.installs), errOut)
			}
			if c.looks > 0 && len(n.looks) != c.looks+1 {
				t.Errorf("the looks are %q", n.looks)
			}
		})
	}
}

// TestNamesOfDisksAsked: the look that the question begins with is the one
// that is compared; where there was none, the question says whose the names
// are.
func TestNamesOfDisksAsked(t *testing.T) {
	was, now := []string{"sda" + systemDisk, "sdb" + dataDisk}, []string{"sda" + dataDisk, "sdb" + systemDisk}
	args := []string{"server", "reinstall", "web-01", "--no-provision", "--account", "one", "--disks", "/dev/sda"}
	const words = "; ump does not know"
	const whose = " The names in --disks (/dev/sda) are those of the rescue system: ump does not know what they are in the installed system, where they may be other disks. [y/N]"
	n := newNamesTest(t, was, now)
	n.directRoot = true
	_, errOut, code := n.run("y\n", true, args...)
	if code != exitGeneric || len(n.installs) != 0 || !strings.Contains(errOut, swapped+backByReboot) || strings.Contains(errOut, "The names in --disks") {
		t.Errorf("code %d\n%s", code, errOut)
	}
	if len(n.looks) != 2 || !strings.Contains(n.disks.lines[0], "; mode=running; ") || !strings.Contains(n.disks.lines[1], "; mode=disks; ") {
		t.Errorf("the looks are %q, %q", n.looks, n.disks.lines)
	}
	// with too many disks for a list the look says nothing of the names
	var many []string
	for i := range 72 {
		many = append(many, fmt.Sprintf("sd%c%c size=100 vpd=S%d00", 'a'+i/26, 'a'+i%26, i))
	}
	n = newNamesTest(t, append(many, "sda"+systemDisk), now)
	n.directRoot = true
	if _, errOut, code := n.run("y\n", true, args...); code != 0 || len(n.installs) != 1 || !strings.Contains(errOut, whose) || !strings.Contains(errOut, "ump has no list of the disks of web-01 (73 disks).\n") || !strings.Contains(errOut, "\n/dev/sda is "+dataText+rescuesNames) {
		t.Errorf("73 disks: code %d\n%s", code, errOut)
	}
	for name, setup := range map[string]func(n *namesTest){
		"the provider's rescue system": func(n *namesTest) { n.directRoot, n.live = true, true },
		"no login":                     func(n *namesTest) {},
		"in the rescue system already": func(n *namesTest) { n.inImage = true },
		"FreeBSD":                      func(n *namesTest) { n.fb.runs = true },
	} {
		n := newNamesTest(t, was, now)
		setup(n)
		if _, errOut, code := n.run("n\n", true, args...); code != exitAborted || !strings.Contains(errOut, whose) || strings.Contains(errOut, words) {
			t.Errorf("%s: code %d\n%s", name, code, errOut)
		}
	}
	// by-id, and a dry run, ask as ever
	for _, more := range [][]string{{"--dry-run"}, {"--disks", "/dev/disk/by-id/scsi-0HC_Volume_103000001"}} {
		n := newNamesTest(t, was, now)
		if _, errOut, code := n.run("n\n", true, append(slices.Clone(args), more...)...); code != exitAborted || strings.Contains(errOut, "The names in --disks") {
			t.Errorf("%v: code %d\n%s", more, code, errOut)
		}
	}
}

// TestNamesOfDisksAgain: the same command again finds the server in a rescue
// system, where the name is another disk's. An earlier run left a note there of
// what it was.
func TestNamesOfDisksAgain(t *testing.T) {
	was, now := []string{"sda" + systemDisk, "sdb" + dataDisk}, []string{"sda" + dataDisk, "sdb" + systemDisk}
	// refusedOnce is web-01 after a run that was refused, or with stops, that
	// ended in the provider's rescue system
	refusedOnce := func(t *testing.T, stops bool, more ...string) *namesTest {
		n := newNamesTest(t, was, now)
		n.directRoot = true
		if stops {
			n.entryExit = 1
		}
		errOut, code := n.reinstall(more...)
		if stops && (code == 0 || !strings.Contains(errOut, "download failed")) || !stops && (code != exitGeneric || !strings.Contains(errOut, swapped)) || len(n.installs) != 0 {
			t.Fatalf("code %d, %d installers\n%s", code, len(n.installs), errOut)
		}
		n.entryExit = 0
		if stops {
			n.live, n.running = true, now
		} else {
			// until the provider resets it
			n.inImage = true
			since := powered()
			n.remoteGate = func(string, []string) { n.inImage = n.inImage && powered() == since }
		}
		return n
	}
	still := func(t *testing.T, n *namesTest, errOut string, code int) {
		t.Helper()
		if code != exitGeneric || len(n.installs) != 0 || !strings.Contains(errOut, swapped+inRescue) || strings.Contains(errOut, rescuesNames) {
			t.Errorf("code %d, %d installers\n%s", code, len(n.installs), errOut)
		}
	}
	for name, c := range map[string]struct {
		stops       bool
		first, more []string
		looks       string
	}{
		"refused":                               {false, nil, nil, "rescue"},
		"refused, a dry run":                    {false, nil, []string{"--dry-run"}, "rescue"},
		"refused, now through the provider":     {false, nil, []string{"--via", "provider"}, "rescue, rescue rescue,reboot:hard"},
		"through the provider":                  {false, []string{"--via", "provider"}, []string{"--via", "provider"}, "rescue rescue,reboot:hard, rescue rescue,reboot:hard,rescue,reboot:hard"},
		"in the provider's":                     {true, []string{"--via", "provider"}, []string{"--via", "provider"}, "running rescue,reboot:hard, rescue rescue,reboot:hard,rescue,reboot:hard"},
		"in the provider's, now the direct way": {true, []string{"--via", "provider"}, nil, "running rescue,reboot:hard, rescue rescue,reboot:hard"},
	} {
		t.Run(name, func(t *testing.T) {
			disk := []string{"--disks", "/dev/sda"}
			n := refusedOnce(t, c.stops, append(disk, c.first...)...)
			// and again, and again
			errOut, code := n.reinstall(append(disk, c.more...)...)
			still(t, n, errOut, code)
			if got := strings.Join(n.looks, ", "); got != c.looks {
				t.Errorf("the looks are %q", got)
			}
			n.inImage, n.remoteGate = true, nil
			errOut, code = n.reinstall(disk...)
			still(t, n, errOut, code)
		})
	}
	t.Run("on a terminal", func(t *testing.T) {
		n := refusedOnce(t, false, "--disks", "/dev/sda")
		_, errOut, code := n.run("y\n", true, "server", "reinstall", "web-01", "--no-provision", "--account", "one", "--disks", "/dev/sda")
		if still(t, n, errOut, code); strings.Contains(errOut, "The names in --disks") {
			t.Errorf("the question says that it knows nothing:\n%s", errOut)
		}
		// the look of the question says more than the names need
		n = newNamesTest(t, was, now)
		n.directRoot = true
		_, errOut, code = n.run("y\n", true, "server", "reinstall", "web-01", "--no-provision", "--account", "one", "--disks", "/dev/sda")
		still(t, n, errOut, code)
		if !strings.HasPrefix(n.disks.note, "names ") || strings.Contains(n.disks.note, "sda9") {
			t.Errorf("the note is\n%s", n.disks.note)
		}
		n.inImage = true
		errOut, code = n.reinstall("--disks", "/dev/sda")
		still(t, n, errOut, code)
	})
	t.Run("by the name that it has now", func(t *testing.T) {
		n := refusedOnce(t, false, "--disks", "/dev/sda")
		errOut, code := n.reinstall("--disks", "/dev/sdb")
		if code != 0 || len(n.installs) != 1 || !strings.Contains(errOut, "\n/dev/sdb is "+systemText+rescuesNames) {
			t.Errorf("code %d\n%s", code, errOut)
		}
		n = refusedOnce(t, false, "--disks", "/dev/sda")
		if errOut, code := n.reinstall("--disks", "/dev/sda,/dev/sdb"); code != exitGeneric || !strings.Contains(errOut, swapped+inRescue) {
			t.Errorf("both: code %d\n%s", code, errOut)
		}
	})
	t.Run("after a restart", func(t *testing.T) {
		n := refusedOnce(t, false, "--disks", "/dev/sda")
		n.inImage = false
		fakePower.actions = append(fakePower.actions, "reboot:hard")
		n.running, n.rescue = now, now
		if errOut, code := n.reinstall("--disks", "/dev/sda"); code != 0 || !strings.Contains(errOut, "\n/dev/sda is "+dataText+", as in the running system.\n") {
			t.Errorf("code %d\n%s", code, errOut)
		}
	})
	t.Run("after a dry run that was not refused", func(t *testing.T) {
		n := newNamesTest(t, was, was)
		n.directRoot = true
		n.reinstall("--disks", "/dev/sda", "--dry-run")
		n.inImage = true
		errOut, code := n.reinstall("--disks", "/dev/sda,/dev/sdb")
		if code != 0 || len(n.installs) != 2 || !strings.Contains(errOut, "\n/dev/sda is "+systemText+", as in the running system.\n/dev/sdb is "+dataText+rescuesNames) {
			t.Errorf("code %d\n%s", code, errOut)
		}
	})
	t.Run("no note can be left", func(t *testing.T) {
		n := newNamesTest(t, was, now)
		n.directRoot, n.disks.noNote = true, true
		if errOut, code := n.reinstall("--disks", "/dev/sda"); code != exitGeneric || !strings.Contains(errOut, swapped) ||
			!strings.Contains(errOut, "\nump could not note in the rescue system of web-01 what /dev/sda was before"+unnoted) {
			t.Errorf("code %d\n%s", code, errOut)
		}
	})
	t.Run("ended before the note", func(t *testing.T) {
		const ended = "\nThis run ended before it could note in the UMP rescue system of web-01 what /dev/sda was before" + unnoted
		loads := func(cmd string) bool { return strings.Contains(cmd, "/kexec-into-rescue.sh") }
		for name, c := range map[string]struct {
			via  string
			at   func(n *namesTest, cmd string) bool // where it is interrupted
			lost bool                                // the connection ends with it, as ssh does
			said bool
		}{
			"after the jump":                        {"direct", func(n *namesTest, _ string) bool { return n.kexeced }, false, true},
			"at the jump":                           {"direct", func(_ *namesTest, cmd string) bool { return loads(cmd) }, true, true},
			"in the provider's":                     {"provider", func(_ *namesTest, cmd string) bool { return cmd == inst.RescueProbe }, false, true},
			"before the jump, by a lost connection": {"direct", nil, true, false},
		} {
			n := newNamesTest(t, was, now)
			n.directRoot, n.entryNoMarker = true, c.lost
			n.remoteGate = func(_ string, argv []string) {
				if c.at != nil && c.at(n, argv[len(argv)-1]) {
					n.interrupt()
				}
			}
			errOut, code := n.reinstall("--disks", "/dev/sda", "--via", c.via)
			if code == 0 || len(n.installs) != 0 || strings.Contains(errOut, ended) != c.said {
				t.Errorf("%s: code %d\n%s", name, code, errOut)
			}
		}
	})
	t.Run("the note cannot be asked for", func(t *testing.T) {
		n := refusedOnce(t, false, "--disks", "/dev/sda")
		n.disks.noteGone = true
		if errOut, code := n.reinstall("--disks", "/dev/sda"); code != exitGeneric || len(n.installs) != 0 ||
			!strings.Contains(errOut, "ump: could not ask whether an earlier run noted there what /dev/sda was before: the connection to 203.0.113.10 ended. "+inRescue) {
			t.Errorf("code %d\n%s", code, errOut)
		}
	})
	t.Run("the names of a rescue system", func(t *testing.T) {
		// the person read them in the provider's rescue system
		const before = "ump: /dev/sda is " + dataText + " in the rescue system, and in the rescue system that ran before it was another disk: " + systemText + ". "
		for _, first := range []string{"direct", "provider"} {
			for _, second := range []string{"auto", "provider"} {
				n := newNamesTest(t, was, now)
				n.directRoot, n.live = true, true
				for i, via := range []string{first, second, second} {
					errOut, code := n.reinstall("--disks", "/dev/sda", "--via", via)
					if code != exitGeneric || len(n.installs) != 0 || !strings.Contains(errOut, before) {
						t.Errorf("%s, then %s, try %d: code %d\n%s", first, second, i+1, code, errOut)
					}
					n.inImage = true
					since := powered()
					n.remoteGate = func(string, []string) { n.inImage = n.inImage && powered() == since }
				}
			}
		}
	})
	t.Run("a name that the note does not have", func(t *testing.T) {
		// refused, then by the name that the disk has in the rescue system, and
		// the next start has the names of the first
		n := refusedOnce(t, false, "--disks", "/dev/sda")
		since, second := powered(), "ump: /dev/sdb is "+dataText+" in the rescue system, and in the rescue system that ran before it was another disk: "+systemText+". "
		n.remoteGate = func(string, []string) {
			if powered() != since {
				n.inImage, n.rescue = false, was
			}
		}
		errOut, code := n.reinstall("--disks", "/dev/sdb", "--via", "provider")
		if code != exitGeneric || !strings.Contains(errOut, second) {
			t.Fatalf("code %d\n%s", code, errOut)
		}
		n.inImage, n.remoteGate = true, nil
		if errOut, code := n.reinstall("--disks", "/dev/sdb"); code != exitGeneric || len(n.installs) != 0 || !strings.Contains(errOut, second) {
			t.Errorf("again: code %d\n%s", code, errOut)
		}
		// what the first note had is there still
		n.rescue = now
		if errOut, code := n.reinstall("--disks", "/dev/sda"); code != exitGeneric || len(n.installs) != 0 || !strings.Contains(errOut, swapped) {
			t.Errorf("the first name: code %d\n%s", code, errOut)
		}
	})
	t.Run("in a rescue system that does not say that it is one", func(t *testing.T) {
		n := refusedOnce(t, true, "--disks", "/dev/sda", "--via", "provider")
		n.live = false
		errOut, code := n.reinstall("--disks", "/dev/sda")
		still(t, n, errOut, code)
		// the note says it: a name that it does not have is the rescue system's
		n = refusedOnce(t, true, "--disks", "/dev/sda", "--via", "provider")
		n.live = false
		if errOut, code := n.reinstall("--disks", "/dev/sdb"); code != 0 || !strings.Contains(errOut, "\n/dev/sdb is "+systemText+", as in the rescue system that ran before"+rescuesNames) {
			t.Errorf("another name: code %d\n%s", code, errOut)
		}
	})
	t.Run("what is no note", func(t *testing.T) {
		for _, text := range []string{"x", "names \n", "names 0123456789abcdef0123456789abcdef /dev/sda\n0123456789abcdef0123456789abcdef about\n"} {
			n := newNamesTest(t, was, now)
			n.inImage, n.disks.note = true, text
			if errOut, code := n.reinstall("--disks", "/dev/sda"); code != 0 || !strings.Contains(errOut, "\n/dev/sda is "+dataText+rescuesNames) {
				t.Errorf("%q: code %d\n%s", text, code, errOut)
			}
		}
	})
	// a rescue system that nobody left a note in: its names are not those of
	// the installed system, and it says so
	for name, c := range map[string]struct {
		setup       func(n *namesTest)
		disks, said string
		refused     bool
	}{
		"a rescue system, as it was": {func(n *namesTest) { n.live, n.rescue = true, was }, "/dev/sda",
			"\n/dev/sda is " + systemText + ", as in the rescue system that ran before" + rescuesNames, false},
		"a rescue system, another disk": {func(n *namesTest) { n.live = true }, "/dev/sda",
			"ump: /dev/sda is " + dataText + " in the rescue system, and in the rescue system that ran before it was another disk: " + systemText, true},
		"a rescue system, no such name": {func(n *namesTest) { n.live, n.running, n.rescue = true, was[:1], was }, "/dev/sdb",
			"\n/dev/sdb is " + dataText + ", and the rescue system that ran before had no disk of that name" + rescuesNames, false},
		"ump's own": {func(n *namesTest) { n.inImage = true }, "/dev/sda",
			"\n/dev/sda is " + dataText + ", as in the rescue system that ran before" + rescuesNames, false},
	} {
		for _, via := range []string{"direct", "provider"} {
			if via == "direct" && name == "ump's own" {
				continue
			}
			t.Run(name+", "+via, func(t *testing.T) {
				n := newNamesTest(t, was, now)
				n.directRoot = true
				c.setup(n)
				errOut, code := n.reinstall("--disks", c.disks, "--via", via)
				if (code != 0) != c.refused || (len(n.installs) == 0) != c.refused || !strings.Contains(errOut, c.said) {
					t.Errorf("code %d\n%s", code, errOut)
				}
			})
		}
	}
}

// TestNamesOfDisksSilentServer: a server that answers nothing holds the
// provider's way up for a few seconds, and not once more where the question
// has found that out.
func TestNamesOfDisksSilentServer(t *testing.T) {
	inBubble(func(t *testing.T) {
		tries := 0
		a := &app{stdin: strings.NewReader(""), stdout: io.Discard, stderr: io.Discard, isTTY: func() bool { return true },
			sshExec: func(ctx context.Context, argv []string, _ io.Reader, _, _ io.Writer) (int, error) {
				tries++
				select {
				case <-ctx.Done():
					return -1, ctx.Err()
				case <-time.After(10 * time.Second):
					return 255, nil
				}
			}}
		cmd := &cobra.Command{}
		cmd.SetContext(t.Context())
		p := &installPlan{m: provider.Machine{Name: "web-01", IPv4: "203.0.113.10"}, spec: &profile.Spec{Disks: []string{"/dev/sda"}}, logins: []string{"root", "ump"}}
		start := time.Now()
		if a.askNames(cmd, p); tries == 0 || time.Since(start) > 5*time.Second {
			t.Errorf("%d tries and %s", tries, time.Since(start))
		}
		if words, err := a.diskWords(cmd, p, installOptions{}); words != "" || err != nil {
			t.Errorf("the question begins with %q, %v", words, err)
		}
		tries, start = 0, time.Now()
		if a.askNames(cmd, p); tries != 0 || time.Since(start) != 0 {
			t.Errorf("after the question %d tries and %s", tries, time.Since(start))
		}
	})(t)
}

// TestNamesOfDisksStock: the provider's own installation on the way erases
// the old system, and leaves the disks what they are.
func TestNamesOfDisksStock(t *testing.T) {
	n := newNamesTest(t, []string{"sda" + systemDisk, "sdb" + dataDisk}, []string{"sda" + dataDisk, "sdb" + systemDisk})
	n.account("norescue")
	fakeStock = true
	defer func() { fakeStock = false }()
	n.stockRoot = true
	errOut, code := n.reinstall("--disks", "/dev/sda")
	if code != 0 || strings.Join(n.looks, ", ") != "rescue "+powered() || !strings.Contains(errOut, "\n/dev/sda is "+dataText+rescuesNames) {
		t.Errorf("code %d, looks %q\n%s", code, n.looks, errOut)
	}
}

// TestNamesOfDisksSideBySide: multiinstall compares each server's, and one
// that is refused does not hold up the others.
func TestNamesOfDisksSideBySide(t *testing.T) {
	e := multiEnv(t)
	was, now := []string{"sda" + systemDisk, "sdb" + dataDisk}, []string{"sda" + dataDisk, "sdb" + systemDisk}
	e.onRemote = func(argv []string, stdin string) (string, string, int, bool) {
		if argv[len(argv)-1] != disks.Command {
			return "", "", 0, false
		}
		line, _, _ := strings.Cut(stdin, "\n")
		lines := was
		if e.kexeced && sshAddr(argv) == "203.0.113.11" {
			lines = now
		}
		return disksAre(strings.TrimPrefix(strings.Split(line, ";")[0], "m="), line, 100, e.kexeced, lines), "", 0, true
	}
	plan := writePlan(t, "servers:\n  web-01:\n    disks: [/dev/sda]\n  db-01:\n    disks: [/dev/sda]\n")
	_, errOut, code := e.run("", false, "server", "multiinstall", "--plan", plan, "--yes", "--no-provision", "--account", "one")
	if code != 1 || !slices.Equal(e.installsOn(), []string{"203.0.113.10"}) {
		t.Fatalf("code %d, installers on %v\n%s", code, e.installsOn(), errOut)
	}
	for _, want := range []string{
		"\n[web-01] /dev/sda is " + systemText + ", as in the running system.\n",
		"\n[db-01] " + strings.ReplaceAll(swapped+backByReboot, "web-01", "db-01"),
	} {
		if !strings.Contains(errOut, want) {
			t.Errorf("no %q in\n%s", want, errOut)
		}
	}
	// nothing is looked at before the question, which says what will be
	const says = " The names of disks such as /dev/sda (web-01, db-01) are compared with the running system, where ump gets in there; elsewhere they are those of the rescue system."
	if _, errOut, code := e.run("n\n", true, "server", "multiinstall", "--plan", plan, "--no-provision", "--account", "one"); code != exitAborted || !strings.Contains(errOut, says) {
		t.Errorf("code %d, no %q in\n%s", code, says, errOut)
	}
	if _, errOut, code := e.run("n\n", true, "server", "multiinstall", "web-01", "db-01", "--no-provision", "--account", "one"); code != exitAborted || strings.Contains(errOut, "names of disks") {
		t.Errorf("without names: code %d\n%s", code, errOut)
	}
}

// TestNamesOfDisksNetworkBoot: the rescue system answers at an address of its
// own, and there is no provider that resets the server.
func TestNamesOfDisksNetworkBoot(t *testing.T) {
	e := setupFleetPXE(t)
	e.writeProfiles()
	startFakePXE(t, e, true)
	var at []string
	e.onRemote = func(argv []string, stdin string) (string, string, int, bool) {
		if argv[len(argv)-1] != disks.Command {
			return "", "", 0, false
		}
		at = append(at, sshAddr(argv))
		line, _, _ := strings.Cut(stdin, "\n")
		return disksAre(strings.TrimPrefix(strings.Split(line, ";")[0], "m="), line, 100, true, []string{"sda" + dataDisk}), "", 0, true
	}
	_, errOut, code := e.run("", false, "server", "reinstall", "pxe/web-07", "--yes", "--no-provision", "--disks", "/dev/sda")
	if code != 0 || !slices.Equal(at, []string{"192.0.2.50"}) || !strings.Contains(errOut, "\n/dev/sda is "+dataText+rescuesNames) {
		t.Errorf("code %d, looks at %v\n%s", code, at, errOut)
	}
}
