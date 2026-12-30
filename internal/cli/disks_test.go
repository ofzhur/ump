// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"

	"github.com/ofzhur/ump/internal/backend"
	inst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/state"
	"github.com/ofzhur/ump/pkg/disks"
)

// fakeDisks is how the fake machine answers the script of ump server
// disks: with a look of the testdata of pkg/disks (running, or rescue
// for mode=rescue, and for mode=disks once the machine is in the UMP rescue
// system; debian-13 when they are empty), or with answer when that is set.
// lines are the first lines of the scripts it got.
type fakeDisks struct {
	running, rescue string
	answer          func(marker string) (stdout, stderr string, code int)
	lines           []string
	// note is what is in namesNote on the machine, from the start of it that
	// noted says (what the provider was told by then); noNote makes writing
	// it fail, and noteGone the connection that asks for it
	note, noted      string
	noNote, noteGone bool
}

// recordedDisksMarker is the marker of the looks in pkg/disks/testdata.
const recordedDisksMarker = "0123456789abcdef0123456789abcdef"

func recordedDisks(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "pkg", "disks", "testdata", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (e *testEnv) remoteDisks(argv []string, cmd string) (stdout, stderr string, code int, ok bool) {
	stdin := e.remoteStdin[len(e.remoteStdin)-1]
	if e.onRemote != nil {
		if stdout, stderr, code, ok = e.onRemote(argv, stdin); ok {
			return stdout, stderr, code, true
		}
	}
	switch cmd {
	case disks.Command:
	case "umask 077; cat >" + namesNote:
		if e.disks.noNote {
			return "", "sh: 1: cannot create " + namesNote + ": No space left on device\n", 2, true
		}
		e.disks.note, e.disks.noted = stdin, powered()
		return "", "", 0, true
	case "cat " + namesNote:
		switch {
		case e.disks.noteGone:
			return "", "Connection reset by peer\n", 255, true
		case e.disks.note == "" || e.disks.noted != powered():
			return "", "cat: " + namesNote + ": No such file or directory\n", 1, true
		}
		return e.disks.note, "", 0, true
	default:
		return "", "", 0, false
	}
	line, _, _ := strings.Cut(stdin, "\n")
	e.disks.lines = append(e.disks.lines, line)
	marker := strings.TrimPrefix(strings.Split(line, ";")[0], "m=")
	if e.disks.answer != nil {
		stdout, stderr, code = e.disks.answer(marker)
		return stdout, stderr, code, true
	}
	name := nonEmpty(e.disks.running, "debian-13-running")
	if strings.Contains(line, "mode=rescue") || strings.Contains(line, "mode=disks") && (e.kexeced || e.inImage) {
		name = nonEmpty(e.disks.rescue, "debian-13-rescue")
	}
	return strings.ReplaceAll(recordedDisks(e.t, name), recordedDisksMarker, marker), "", 0, true
}

func newDisksEnv(t *testing.T) *testEnv {
	e := newTestEnv(t)
	e.write(testConfig)
	resetFakePower()
	resetFakeKeys()
	t.Cleanup(func() {
		resetFakePower()
		resetFakeKeys()
	})
	return e
}

// powered are the actions the fake provider was asked for.
func powered() string { return strings.Join(fakePower.actions, ",") }

// TestServerDisks: the look runs in the system that answers, and neither
// the provider nor anything on the server is asked for more than that.
func TestServerDisks(t *testing.T) {
	e := newDisksEnv(t)
	e.directRoot = true
	out, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one")
	if code != 0 {
		t.Fatalf("code %d: %s", code, errOut)
	}
	want := `web-01 has data: Debian 13 with data in /var/lib/docker and /data, and a volume group "data" with 5 volumes, btrfs "media" at "/media/photos" and 1 more, at least 1.6 GB used. Up 2 minutes.

DISK      KIND     SIZE      SERIAL           ON IT
nvme0n1   NVMe     8.59 GB   S4GENA0M100001   Debian 13 (mirror with nvme1n1), 876.24 MB used
nvme1n1   NVMe     8.59 GB   S4GENA0M100002   Debian 13 (mirror with nvme0n1), 876.24 MB used
sda       HDD      4.29 GB   V1G0BBBB         volume group "data"
sdb       HDD      4.29 GB   V1G0AAAA         volume group "data"
sdc       SSD      4.29 GB   S3YJNX0K1        btrfs "media"; ext4 "oldsrv"
sdd       volume   4.29 GB   12345678         empty
`
	if !strings.HasPrefix(out, want) {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	for _, line := range []string{
		"THING         ON                 KIND      SIZE        USED        MOUNTED               WRITTEN",
		"data/pg       sda, sdb           xfs       1.07 GB     262.89 MB   /var/lib/postgresql   -",
		"data/backup   sdb                ext4      1.07 GB     314.86 MB   -                     2 hours ago",
		"data/vault    sdb                LUKS      314.57 MB   -           -                     -",
		"md0           nvme0n1, nvme1n1   ext4      7.2 GB      876.24 MB   /                     less than a minute ago",
		"FOLDER                   ON    SIZE",
		"/var/lib/docker          md0   20.98 MB",
		`Cannot tell: "data/vault" is encrypted and locked.`,
		`Cannot tell: "data/vm1" is not active.`,
	} {
		if !slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool { return l == line }) {
			t.Errorf("no line %q in\n%s", line, out)
		}
	}
	if len(e.disks.lines) != 1 || !strings.HasSuffix(e.disks.lines[0], "; mode=running; folders=0; limit=60") {
		t.Errorf("the script began with %q", e.disks.lines)
	}
	if powered() != "" || len(e.keyAdds) != 0 || len(e.remoteCalls) != 2 {
		t.Errorf("more than a look: provider %q, keys %v, %q", powered(), e.keyAdds, e.remoteCalls)
	}
	if !strings.Contains(strings.Join(e.remoteCalls[1], " "), "-o BatchMode=yes") {
		t.Errorf("the look may ask: %q", e.remoteCalls[1][:len(e.remoteCalls[1])-1])
	}

	// an administrator with sudo, and the folders
	e.directRoot, e.directSudo = false, true
	if _, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one", "--folders"); code != 0 || !strings.Contains(errOut, "as ump with sudo") {
		t.Errorf("sudo: code %d, %s", code, errOut)
	}
	if last := e.remoteCalls[len(e.remoteCalls)-1]; !slices.Contains(last, "ump@203.0.113.10") || !strings.Contains(e.disks.lines[1], "folders=1") {
		t.Errorf("sudo: %q, %q", last[:len(last)-1], e.disks.lines[1])
	}
}

// TestServerDisksFormats: json is the survey as the library has it, and
// yaml has the same names.
func TestServerDisksFormats(t *testing.T) {
	e := newDisksEnv(t)
	e.directRoot = true
	want, err := disks.Parse(recordedDisksMarker, []byte(recordedDisks(t, "debian-13-running")))
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one", "-o", "json")
	var got disks.Survey
	if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || !reflect.DeepEqual(&got, want) {
		t.Errorf("json: code %d, %v, %s\n%s", code, err, errOut, out)
	}
	out, _, code = e.run("", false, "server", "disks", "web-01", "--account", "one", "-o", "yaml")
	var doc any
	if err := yaml.Unmarshal([]byte(out), &doc); code != 0 || err != nil {
		t.Fatalf("yaml: code %d, %v\n%s", code, err, out)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	got = disks.Survey{}
	if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(&got, want) || !strings.Contains(out, "size: 8589934592\n") {
		t.Errorf("yaml: %v\n%s", err, out)
	}
	for _, f := range []string{"wide", "name", "xml"} {
		if _, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one", "-o", f); code != exitUsage || !strings.Contains(errOut, "use one of table, json, yaml") {
			t.Errorf("-o %s: code %d, %q", f, code, errOut)
		}
	}
}

// TestServerDisksWithoutRoot: a login without sudo sees little, which is
// said with the way to see more; a server nobody gets into, and one that
// runs FreeBSD, are errors.
func TestServerDisksWithoutRoot(t *testing.T) {
	e := newDisksEnv(t)
	e.disks.running = "debian-13-no-root"
	e.onRemote = func(argv []string, stdin string) (string, string, int, bool) {
		if strings.HasPrefix(argv[len(argv)-1], "id -u;") && slices.Contains(argv, "ump@203.0.113.10") {
			return "1000\n-\nDebian GNU/Linux 13 (trixie)\n-\n", "", 0, true
		}
		return "", "", 0, false
	}
	out, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one")
	if code != 0 || !strings.HasPrefix(out, "web-01: not looked at: the login is not root and has no sudo.") || !strings.Contains(errOut, "ump server disks web-01 --rescue looks from the UMP rescue system") {
		t.Errorf("no sudo: code %d\n%s\n%s", code, out, errOut)
	}
	if strings.Contains(out, "empty") {
		t.Errorf("a disk that was not read is called empty:\n%s", out)
	}

	e.onRemote = nil
	if out, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one"); code != exitUnreachable || out != "" || !strings.Contains(errOut, "no access to 203.0.113.10 over SSH (tried root, ump") || !strings.Contains(errOut, "--rescue") {
		t.Errorf("no login: code %d, %q, %s", code, out, errOut)
	}

	e.onRemote = func(argv []string, stdin string) (string, string, int, bool) {
		if strings.HasPrefix(argv[len(argv)-1], "id -u;") {
			return "0\n-\nFreeBSD 15.0-RELEASE\n-\namd64\nFreeBSD\n", "", 0, true
		}
		return "", "", 0, false
	}
	if _, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one"); code != exitGeneric || !strings.Contains(errOut, "web-01 runs FreeBSD") {
		t.Errorf("FreeBSD: code %d, %s", code, errOut)
	}
	if powered() != "" {
		t.Errorf("the provider was asked for %q", powered())
	}
}

// TestServerDisksFails: what goes wrong with the look is said, without a
// word of the server's answer but what ssh itself says.
func TestServerDisksFails(t *testing.T) {
	const planted = "planted-Secret-4711"
	for name, tc := range map[string]struct {
		answer func(marker string) (string, string, int)
		code   int
		want   string
	}{
		"connection lost": {func(m string) (string, string, int) {
			return m + " about\n" + planted + "\n", "Connection reset by 203.0.113.10 port 22\n", 255
		}, exitUnreachable, "ended during the look at its disks: Connection reset by 203.0.113.10 port 22"},
		"words for the terminal": {func(m string) (string, string, int) {
			return m + " about\n", "\x1b]52;c;cGxhbnRlZA==\a\x1b[2J\x1b[Hdb-01: one disk, and it looks empty. " + planted + "\n", 255
		}, exitUnreachable, "ended during the look at its disks: exit status 255"},
		"words for the terminal in ssh's name": {func(m string) (string, string, int) {
			return m + " about\n", "Connection closed\x1b[2J\x1b[H\r\u202e\xff by 203.0.113.10" + strings.Repeat(".", 300) + planted + "\n", 255
		}, exitUnreachable, "ended during the look at its disks: Connection closed[2J[H by 203.0.113.10....."},
		"too long": {func(m string) (string, string, int) {
			return m + " about\n" + strings.Repeat(planted+"\n", 1<<16), "", 0
		}, exitGeneric, "wrote more than 1048576 bytes"},
		"no shell": {func(m string) (string, string, int) {
			return planted, planted, 127
		}, exitGeneric, "failed (exit status 127)"},
		"cut": {func(m string) (string, string, int) {
			text := strings.ReplaceAll(recordedDisks(t, "debian-13-running"), recordedDisksMarker, m)
			return text[:len(text)/2], "", 0
		}, exitGeneric, "the look at the disks of web-01 failed"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newDisksEnv(t)
			e.directRoot = true
			e.disks.answer = tc.answer
			out, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one")
			if code != tc.code || out != "" || !strings.Contains(errOut, tc.want) || strings.Contains(errOut, planted) || strings.ContainsAny(errOut, "\x1b\a\r\u202e") {
				t.Errorf("code %d, %q, %s", code, out, errOut)
			}
		})
	}
}

// TestServerDisksRescue: the server goes into the rescue system and back,
// through its provider or straight from the running system, after a
// question, and no key is added to the running system.
func TestServerDisksRescue(t *testing.T) {
	e := newDisksEnv(t)
	ask := "Look at the disks of fake/1 (web-01, 203.0.113.10) from the UMP rescue system? The server restarts twice"
	if _, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one", "--rescue"); code != exitAborted || !strings.Contains(errOut, "pass --yes") || powered() != "" {
		t.Errorf("no terminal: code %d, %q, %s", code, powered(), errOut)
	}
	if _, errOut, code := e.run("n\n", true, "server", "disks", "web-01", "--account", "one", "--rescue"); code != exitAborted || !strings.Contains(errOut, ask) || !strings.Contains(errOut, "A running Linux is not shut down for it") || strings.Count(errOut, believedLine) != 1 || strings.Index(errOut, believedLine) > strings.Index(errOut, ask) || powered() != "" || len(e.disks.lines) != 0 {
		t.Errorf("no: code %d, %q, %s", code, powered(), errOut)
	}

	// through the provider's rescue system, which is disarmed again
	out, errOut, code := e.run("y\n", true, "server", "disks", "web-01", "--account", "one", "--rescue")
	if code != 0 || powered() != "rescue,reboot:hard,unrescue,reboot:hard" || fakePower.rescue["fake/1"] {
		t.Fatalf("provider: code %d, %q, %s", code, powered(), errOut)
	}
	if !strings.HasPrefix(out, "web-01 has data: Debian 13 with data in /var/lib/docker and /data, and a volume group") || strings.Contains(out, " Up ") ||
		!strings.Contains(out, "/srv/vm1 (fstab)") {
		t.Errorf("provider:\n%s", out)
	}
	if !strings.HasSuffix(e.disks.lines[0], "; mode=rescue; folders=0; limit=180") || !strings.Contains(errOut, "web-01 restarts into its own system.") {
		t.Errorf("provider: %q\n%s", e.disks.lines, errOut)
	}

	// from the running system, which takes one of the user's keys alone
	resetFakePower()
	e.disks.lines = nil
	e.directRoot, e.umpKeyDenied = true, true
	out, errOut, code = e.run("", false, "server", "disks", "web-01", "--account", "one", "--rescue", "--yes", "-o", "json")
	var s disks.Survey
	if err := json.Unmarshal([]byte(out), &s); code != 0 || err != nil || s.From != disks.FromRescue || powered() != "reboot:hard" {
		t.Errorf("direct: code %d, %v, %q\n%s", code, err, powered(), errOut)
	}
	if len(e.keyAdds) != 0 || !strings.Contains(errOut, "Waiting for SSH on 203.0.113.10") {
		t.Errorf("direct: keys added %v\n%s", e.keyAdds, errOut)
	}
	noLocks(t, "after the look")
}

// TestServerDisksInRescue: a server that is in the UMP rescue system
// already is looked at there and left there, with or without --rescue,
// unless somebody works on it.
func TestServerDisksInRescue(t *testing.T) {
	e := newDisksEnv(t)
	e.inImage = true
	for i, args := range [][]string{nil, {"--rescue"}} {
		_, errOut, code := e.run("", false, append([]string{"server", "disks", "web-01", "--account", "one"}, args...)...)
		if code != 0 || powered() != "" || !strings.Contains(e.disks.lines[i], "mode=rescue") ||
			!strings.Contains(errOut, "web-01 was in the UMP rescue system 2026.10.12 already and stays there. ump server reboot web-01 --hard starts the old system again.") {
			t.Errorf("%v: code %d, %q, %s", args, code, powered(), errOut)
		}
	}
	store := &state.Store{Backend: &backend.Local{Dir: filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ump")}}
	unlock, err := store.Lock(t.Context(), "fake/1", "reinstall")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one"); code != exitAborted || !strings.Contains(errOut, "is locked by") || len(e.disks.lines) != 2 {
		t.Errorf("locked: code %d, %d looks, %s", code, len(e.disks.lines), errOut)
	}
}

// TestServerDisksRescueFails: a look that fails starts the old system
// again; one that is interrupted, and a restart that fails, say how to.
func TestServerDisksRescueFails(t *testing.T) {
	run := func(e *testEnv) (string, string, int) {
		return e.run("", false, "server", "disks", "web-01", "--account", "one", "--rescue", "--yes")
	}
	e := newDisksEnv(t)
	e.disks.answer = func(string) (string, string, int) { return "", "", 1 }
	if out, errOut, code := run(e); code != exitGeneric || out != "" || powered() != "rescue,reboot:hard,unrescue,reboot:hard" || !strings.Contains(errOut, "the look at the disks of web-01 failed") {
		t.Errorf("look: code %d, %q, %s", code, powered(), errOut)
	}

	e = newDisksEnv(t)
	e.disks.answer = func(string) (string, string, int) { e.interrupt(); return "", "", -1 }
	if _, errOut, code := run(e); code != exitAborted || powered() != "rescue,reboot:hard" || !strings.HasSuffix(errOut, "Nothing was written to the disks of web-01, which stays in the UMP rescue system (ump ssh web-01 --staging); ump server unrescue web-01 --reboot starts the old system again.\nump: interrupted\n") {
		t.Errorf("interrupt: code %d, %q, %s", code, powered(), errOut)
	}

	// the survey is printed all the same
	e = newDisksEnv(t)
	e.directRoot = true
	fakePower.rebootErr = os.ErrDeadlineExceeded
	if out, errOut, code := run(e); code == 0 || !strings.HasPrefix(out, "web-01 has data: ") || !strings.Contains(errOut, "web-01 is in the rescue system still, but the reboot failed") || !strings.Contains(errOut, "ump server reboot web-01 --hard starts the old system again") {
		t.Errorf("restart: code %d, %q\n%s\n%s", code, powered(), out, errOut)
	}

	// the only way in would erase the disks
	e = newDisksEnv(t)
	fakeKeyless, fakeStock = true, true
	t.Cleanup(func() { fakeKeyless, fakeStock = false, false })
	if _, errOut, code := run(e); code != exitUnreachable || powered() != "" || !strings.Contains(errOut, "which erases the disks. Let UMP in there") || strings.Contains(errOut, "--keep-data") {
		t.Errorf("stock: code %d, %q\n%s", code, powered(), errOut)
	}
}

// TestServerDisksNotThere: the way into the UMP rescue system fails. The
// old system of a server that its provider has reset by then is started
// again, whatever the provider says of its boot option. One that has not
// left its system is not restarted, nor one that may have jumped.
func TestServerDisksNotThere(t *testing.T) {
	const notLooked, left = ". No disk of web-01 was looked at", "Where it has left its own system, "
	kexec := func(argv []string) bool { return strings.Contains(argv[len(argv)-1], "/kexec-into-rescue.sh") }
	for name, tc := range map[string]struct {
		set     func(t *testing.T, e *testEnv)
		code    int
		powered string
		end     string
		not     string
	}{
		"the image does not load": {func(t *testing.T, e *testEnv) { e.entryExit = 1 }, exitGeneric, "rescue,reboot:hard,unrescue,reboot:hard",
			"ump: loading the rescue image on 203.0.113.10 failed (exit status 1)" + notLooked + "\n", left},
		"and the boot cleared the option": {func(t *testing.T, e *testEnv) { e.entryExit, fakePower.clears = 1, true }, exitGeneric, "rescue,reboot:hard,reboot:hard",
			"ump: loading the rescue image on 203.0.113.10 failed (exit status 1)" + notLooked + "\n", left},
		"and the provider does not say": {func(t *testing.T, e *testEnv) {
			e.entryExit, fakeRescueErr = 1, os.ErrDeadlineExceeded
			t.Cleanup(func() { fakeRescueErr = nil })
		}, exitGeneric, "rescue,reboot:hard,unrescue,reboot:hard", notLooked + "\n", left},
		"too little memory": {func(t *testing.T, e *testEnv) { e.entryExit, fakePower.clears = 3, true }, exitGeneric, "rescue,reboot:hard,reboot:hard",
			"ump: the rescue image does not fit the memory of 203.0.113.10 (see above)" + notLooked + "\n", "nothing was changed there"},
		"the rescue system takes no key": {func(t *testing.T, e *testEnv) { e.rescueNoKey, fakePower.clears = true, true }, exitUnreachable, "rescue,reboot:hard,reboot:hard", notLooked + "\n", left},
		"it takes no key, and drops ump then": {func(t *testing.T, e *testEnv) {
			e.rescueNoKey, fakePower.clears = true, true
			fakeReportsKeys, fakeRescueKeys = true, fingerprintsOf(webAddr, "rescue", ssh.FingerprintSHA256)
			e.onRemote = func(argv []string, _ string) (string, string, int, bool) {
				if argv[len(argv)-1] == inst.RescueProbe {
					e.hk.silent = 1 << 30
				}
				return "", "", 0, false
			}
		}, exitUnreachable, "rescue,reboot:hard,reboot:hard", " && bash /tmp/kexec-into-rescue.sh -u https://ump.zhurko.de/dl/rescue" + notLooked + "\n", left},
		"a system on a disk goes down, and nothing comes up": {func(t *testing.T, e *testEnv) {
			fakePower.clears = true
			t.Setenv("UMP_WAIT", "50ms")
			e.onRemote = func(argv []string, _ string) (string, string, int, bool) {
				if argv[len(argv)-1] != inst.RescueProbe {
					return "", "", 0, false
				}
				e.haltedAt = len(fakePower.actions) + 1
				return inst.RescueAnswerHead + "\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\ndisk ext4 on /dev/sda1\n", "", 0, true
			}
		}, exitUnreachable, "rescue,reboot:hard,reboot:hard", "(wait: 30m in config.yaml, or UMP_WAIT=30m)" + notLooked + "\n", left},
		// the server's own system runs again: nothing is to be started
		"the server's own system": {func(t *testing.T, e *testEnv) { e.rescueRoots = []string{"disk ext4 on /dev/sda1\n"} }, exitUnreachable, "rescue,reboot:hard",
			"and run this again. The provider's rescue system may still be armed for the next boot: if you do not run this again, ump server unrescue web-01 disarms it" + notLooked + "\n", left},
		"a system that does not answer": {func(t *testing.T, e *testEnv) {
			e.onRemote = func(argv []string, _ string) (string, string, int, bool) {
				return "", "", 1, argv[len(argv)-1] == inst.RescueProbe
			}
		}, exitUnreachable, "rescue,reboot:hard", notLooked + ". " + left + "ump server unrescue web-01 --reboot starts the old system again\n", "restarts into its own system"},
		"the image does not come up": {func(t *testing.T, e *testEnv) {
			e.versionAfter, fakePower.clears = 1<<30, true
			t.Setenv("UMP_WAIT", "50ms")
		}, exitUnreachable, "rescue,reboot:hard,reboot:hard", notLooked + "\n", left},
		"the restart fails": {func(t *testing.T, e *testEnv) {
			e.entryExit = 1
			e.onRemote = func(argv []string, _ string) (string, string, int, bool) {
				if kexec(argv) {
					fakePower.rebootErr = os.ErrDeadlineExceeded
				}
				return "", "", 0, false
			}
		}, exitGeneric, "rescue,reboot:hard,unrescue,reboot:hard", "but the reboot failed: i/o timeout. ump server reboot web-01 --hard starts the old system again\n", left},
		"an interrupt": {func(t *testing.T, e *testEnv) {
			e.onRemote = func(argv []string, _ string) (string, string, int, bool) {
				if !kexec(argv) {
					return "", "", 0, false
				}
				e.interrupt()
				return "", "", -1, true
			}
		}, exitAborted, "rescue,reboot:hard", "No disk of web-01 was looked at. " + left + "ump server unrescue web-01 --reboot starts the old system again.\nump: interrupted\n", "restarts into its own system"},
		// a system that may be the server's own again is not reset
		"another host key than the provider reported": {func(t *testing.T, e *testEnv) {
			fakeReportsKeys, fakeRescueKeys = true, fingerprintsOf(webAddr, "another", ssh.FingerprintSHA256)
		}, exitUnreachable, "rescue,reboot:hard", notLooked + ". " + left + "ump server unrescue web-01 --reboot starts the old system again\n", "restarts into its own system"},
		"another system after the first login": {func(t *testing.T, e *testEnv) {
			e.onRemote = func(argv []string, _ string) (string, string, int, bool) {
				if !kexec(argv) {
					return "", "", 0, false
				}
				return "", "No ED25519 host key is known for 203.0.113.10 and you have requested strict checking.\nOffending key in " + sshOption(argv, "UserKnownHostsFile") + ":1\nHost key verification failed.\n", 255, true
			}
		}, exitUnreachable, "rescue,reboot:hard", notLooked + ". " + left + "ump server unrescue web-01 --reboot starts the old system again\n", "restarts into its own system"},
		"the rescue system cannot be enabled": {func(t *testing.T, e *testEnv) {
			fakeRescueFails = true
			t.Cleanup(func() { fakeRescueFails = false })
		}, exitProvider, "", "no rescue system today\n", "No disk of"},
		"the provider does not reset it": {func(t *testing.T, e *testEnv) { fakePower.rebootErr = os.ErrDeadlineExceeded }, exitGeneric, "rescue,reboot:hard",
			notLooked + ". " + left + "ump server unrescue web-01 --reboot starts the old system again\n", "restarts into its own system"},
		// from the running system
		"no jump": {func(t *testing.T, e *testEnv) { e.directRoot, e.entryExit = true, 1 }, exitGeneric, "",
			"ump: loading the rescue image on 203.0.113.10 failed (exit status 1)\n", "No disk of"},
		"no jump for want of memory": {func(t *testing.T, e *testEnv) { e.directRoot, e.entryExit = true, 3 }, exitGeneric, "", "nothing was changed there\n", "No disk of"},
		"a jump into nowhere": {func(t *testing.T, e *testEnv) {
			e.directRoot, e.versionAfter = true, 1<<30
			t.Setenv("UMP_WAIT", "50ms")
		}, exitUnreachable, "", notLooked + ". " + left + "ump server reboot web-01 --hard starts the old system again\n", "restarts into its own system"},
	} {
		t.Run(name, inBubble(func(t *testing.T) {
			e := newDisksEnv(t)
			ownWaits()
			tc.set(t, e)
			out, errOut, code := e.run("", false, "server", "disks", "web-01", "--account", "one", "--rescue", "--yes")
			if code != tc.code || out != "" || powered() != tc.powered || !strings.HasSuffix(errOut, tc.end) || strings.Contains(errOut, tc.not) || len(e.disks.lines) != 0 {
				t.Errorf("code %d, %q\n%s", code, powered(), errOut)
			}
			noLocks(t, name)
		}))
	}
}

// TestServerDisksInstallerRunning: the script finds an installer in the
// rescue system. The server is not looked at, and above all not restarted.
func TestServerDisksInstallerRunning(t *testing.T) {
	for name, tc := range map[string]struct {
		there   bool
		args    []string
		powered string
	}{
		"in the rescue system already":              {true, nil, ""},
		"the same, asked for":                       {true, []string{"--rescue", "--yes"}, ""},
		"it began when the server had just come up": {false, []string{"--rescue", "--yes"}, "rescue,reboot:hard"},
	} {
		e := newDisksEnv(t)
		e.inImage = tc.there
		e.disks.answer = func(m string) (string, string, int) {
			return m + " about\nformat\t1\nmode\trescue\nuid\t0\nrefused installer-running\n" + m + " end ok\n", "", 0
		}
		out, errOut, code := e.run("", false, append([]string{"server", "disks", "web-01", "--account", "one"}, tc.args...)...)
		if code != exitAborted || out != "" || powered() != tc.powered || !strings.Contains(errOut, "the disks of web-01 are in use: ump is installing a system on the server at this moment") || strings.Contains(errOut, "starts the old system again") {
			t.Errorf("%s: code %d, %q\n%s", name, code, powered(), errOut)
		}
	}
}

// TestServerDisksManual: a server without a provider's rescue system is
// looked at from the running system, and not taken out of it.
func TestServerDisksManual(t *testing.T) {
	e := newTestEnv(t)
	e.write("accounts: {}\n")
	if _, errOut, code := e.run("", false, "server", "add", "rack-07", "--ipv4", "203.0.113.10"); code != 0 {
		t.Fatal(errOut)
	}
	e.directRoot = true
	if _, errOut, code := e.run("", false, "server", "disks", "rack-07"); code != 0 {
		t.Errorf("running: code %d, %s", code, errOut)
	}
	if _, errOut, code := e.run("", false, "server", "disks", "rack-07", "--rescue", "--yes"); code != exitAborted || !strings.Contains(errOut, "ump server rescue rack-07 --force --no-connect takes that risk") || len(e.entryCommands()) != 0 {
		t.Errorf("--rescue: code %d, %s", code, errOut)
	}
	e.directRoot = false
	if _, errOut, code := e.run("", false, "server", "disks", "rack-07", "--rescue", "--yes"); code != exitUnreachable || !strings.Contains(errOut, "has no rescue system") {
		t.Errorf("--rescue without a login: code %d, %s", code, errOut)
	}
	if _, errOut, code := e.run("", false, "server", "disks", "rack-07"); code != exitUnreachable || !strings.Contains(errOut, "Let UMP in there as root") || strings.Contains(errOut, "--rescue") {
		t.Errorf("without a login: code %d, %s", code, errOut)
	}
}

// TestDisksTable: the table's words for what servers have: several names
// of one disk, USB and read-only disks, a look that could not tell, empty
// disks, and more than is listed.
func TestDisksTable(t *testing.T) {
	table := func(s *disks.Survey) string {
		var b strings.Builder
		if err := printDisks(&b, "db-01", s); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	mixed, err := disks.Parse(recordedDisksMarker, []byte(recordedDisks(t, "mixed-closed")))
	if err != nil {
		t.Fatal(err)
	}
	got := table(mixed)
	for _, want := range []string{
		`sdk    HDD              2.15 GB   LUN00017   xfs "lun"; the same disk as sdl; multipath`,
		`sdm    HDD, read-only   2.15 GB   EX0000RO   empty`,
		`sdn    HDD              2.15 GB   EX0000BAD   unknown bytes`,
		`vda    virtual          2.15 GB   vol-0017`,
		`Note: sdo (USB) is never chosen by itself, and holds vfat.`,
		`Cannot tell: sdn could not be read whole.`,
	} {
		if !strings.Contains(strings.Join(strings.Fields(got), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if unused, err := disks.Parse(recordedDisksMarker, []byte(strings.NewReplacer("|", "\t", "M ", recordedDisksMarker+" ").Replace(`M about
mode|rescue
uid|0
tools|blkid|lvs
M devices
dev|sdb|size=7814037168
M signatures
sig|sdb|type=LVM2_member|uuid=p1
M volumes
pv|p1||---|/dev/sdb
ran|pvs|0
ran|vgs|0
ran|lvs|0
M end ok
`))); err != nil {
		t.Error(err)
	} else if got := table(unused); got != "db-01 may have data: 1 disk with an LVM physical volume that no volume group uses.\n\nDISK   KIND   SIZE   SERIAL   ON IT\nsdb    SSD    4 TB   -        unused LVM physical volume\n\nNote: sdb is an LVM physical volume that no volume group uses.\n" {
		t.Errorf("an unused physical volume:\n%s", got)
	}
	blank := disks.Disk{Key: "d1", Name: "sda", Kind: disks.DiskHDD, Size: 4e12, Word: disks.Blank}
	s := &disks.Survey{Format: disks.Format, From: disks.FromRescue, Root: true, Uptime: 60, Disks: []disks.Disk{blank}}
	if got := table(s); got != "db-01: one disk, and it looks empty.\n\nDISK   KIND   SIZE   SERIAL   ON IT\nsda    HDD    4 TB   -        empty\n" {
		t.Errorf("blank:\n%s", got)
	}
	many := &disks.Survey{Format: disks.Format, From: disks.FromRunning, Root: true, Uptime: 86400, Disks: []disks.Disk{{Key: "d1", Name: "sda", Kind: disks.DiskHDD, Size: 4e12, Word: disks.HasData}}, TooMany: 730,
		Notes: []disks.Note{{Code: disks.NoteTooMany, Text: "730 volumes: too many to list"}}}
	if got := table(many); got != "db-01 has data: 730 volumes: too many to list. Up 1 day.\n\nDISK   KIND   SIZE   SERIAL   ON IT\nsda    HDD    4 TB   -        too much to list\n" {
		t.Errorf("many:\n%s", got)
	}
	for seconds, want := range map[int64]string{0: "less than a minute", 60: "1 minute", 7199: "1 hour", 7200: "2 hours", 214 * 86400: "214 days"} {
		if got := span(seconds); got != want {
			t.Errorf("span(%d) = %q", seconds, got)
		}
	}
}
