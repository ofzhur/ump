// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ofzhur/ump/install"
	iinst "github.com/ofzhur/ump/internal/install"
)

// shell finds one of the script's shells; nil when it is not installed
// here.
func shell(name string) []string {
	p, err := exec.LookPath(name)
	if err != nil {
		return nil
	}
	switch name {
	case "bash":
		if v, _ := exec.Command(p, "-c", "echo $((BASH_VERSINFO[0] >= 4))").Output(); string(v) != "1\n" {
			return nil
		}
		return []string{p, "--posix", "-s"}
	case "busybox":
		return []string{p, "ash", "-s"}
	}
	return []string{p, "-s"}
}

// each runs a test with every shell that the script is written for. One
// that is missing here is a test that was skipped.
func each(t *testing.T, f func(t *testing.T, shell []string)) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("there is no shell")
	}
	t.Parallel()
	for _, name := range []string{"dash", "bash", "busybox"} {
		t.Run(name, func(t *testing.T) {
			sh := shell(name)
			if sh == nil {
				t.Skipf("%s is not installed here (bash: 4 or later)", name)
			}
			t.Parallel()
			f(t, sh)
		})
	}
}

// tools are the programs that the script finds here. It finds no others:
// everything that looks at disks is a stand-in.
var tools = []string{"awk", "cat", "cut", "date", "dd", "du", "head", "mktemp", "od", "readlink", "rm", "rmdir", "sed", "sh",
	"sha256sum", "sleep", "sort", "tr", "true", "wc"}

// standIn is the file that every stand-in is a link to. It runs the text
// that the machine has for the name it was called by: macOS looks at each
// program that is new to it before it starts it, and that takes a second
// or more, with hundreds of them most of the time that these tests take.
var standIn string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "ump-disks-")
	if err == nil {
		standIn = filepath.Join(dir, "stand-in")
		err = os.WriteFile(standIn, []byte("#!/bin/sh\n. \"${0%/bin/*}/texts/${0##*/}\"\n"), 0o755)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// machine is a made-up server: a tree of files in place of /sys, /proc,
// /dev, /run and the root, and programs that only write down how they were
// called.
type machine struct {
	t    *testing.T
	root string
	// still stops the clock that the script reads its time from: only
	// the programs move it
	still bool
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &machine{t: t, root: root}
	for _, p := range tools {
		if path, err := exec.LookPath(p); err == nil {
			m.link("bin/"+p, path)
		}
	}
	m.program("id", "echo 0")
	m.program("uname", `case $1 in -s) echo Linux ;; -m) echo x86_64 ;; -n) echo web-01 ;; esac`)
	m.program("df", `echo "Filesystem 1024-blocks Used Available Capacity Mounted on"; echo "/dev/sda1 40000000 3000000 37000000 8% /"`)
	m.program("blkid", `
case $1 in -V) echo "blkid from util-linux 2.41"; exit ;; esac
case $4 in
*/sda) printf 'ID_PART_TABLE_UUID=aaaaaaaa-0000-4000-8000-000000000001\nID_PART_TABLE_TYPE=gpt\n' ;;
*/sda1) printf 'ID_FS_LABEL=root\nID_FS_LABEL_ENC=root\nID_FS_UUID_ENC=aaaaaaaa-0000-4000-8000-000000000002\nID_FS_TYPE=ext4\nID_PART_ENTRY_SCHEME=gpt\nID_PART_ENTRY_UUID=aaaaaaaa-0000-4000-8000-000000000003\n' ;;
*) exit 2 ;;
esac`)
	// what takes long on a machine under load is not ended: see withTimeout
	m.quiet("timeout", "[ \"$1\" != -s ] || shift 2\nshift\nexec \"$@\"")
	m.uptime(0)
	if err := os.MkdirAll(m.path("tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	m.write("proc/swaps", "Filename Type Size Used Priority\n")
	m.write("proc/mounts", "")
	m.write("proc/sys/kernel/random/boot_id", "bbbbbbbb-0000-4000-8000-000000000001\n")
	m.write("proc/self/mountinfo", "20 1 0:5 / /proc rw - proc proc rw\n25 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n")
	m.disk("sda", 8<<20, map[string]string{"dev": "8:0", "device/model": "EXAMPLE SSD  ", "device/vendor": "ATA     ", "queue/rotational": "0"})
	m.part("sda", 1, 2048, 8<<20-4096, "8:1")
	m.disk("sdb", 6<<11, map[string]string{"dev": "8:16", "device/model": "EXAMPLE-HDD", "queue/rotational": "1"})
	m.write("etc/os-release", "PRETTY_NAME=\"Debian GNU/Linux 12\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"12\"\nID=debian\n")
	m.write("etc/fstab", "UUID=aaaaaaaa-0000-4000-8000-000000000002 / ext4 errors=remount-ro 0 1\n")
	return m
}

func (m *machine) path(name string) string { return filepath.Join(m.root, filepath.FromSlash(name)) }

func (m *machine) write(name, text string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.path(name)), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(m.path(name), []byte(text), 0o644); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) link(name, to string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.path(name)), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.Symlink(to, m.path(name)); err != nil {
		m.t.Fatal(err)
	}
}

// withTimeout gives the machine the timeout of this one, for tests of what
// hangs. Whether it is one that the script can use, it says at once: where
// a program takes a second to start, "timeout 1 true" ends too late.
func (m *machine) withTimeout() {
	m.t.Helper()
	m.quiet("timeout", "[ \"$*\" != \"1 true\" ] || exit 0\nexec '"+m.timeout()+"' \"$@\"")
}

// timeIsOver is withTimeout, and stops the clock: it moves once, by the
// whole limit, when timeout has ended a program. So the look's time is over
// then, however fast the rest of it is here, and however slowly the program
// that hangs was started. The status for that is 137 with GNU's timeout,
// which its own KILL ends too, and 124 with that of Ubuntu 26.04 (uutils).
func (m *machine) timeIsOver(limit time.Duration) {
	m.t.Helper()
	m.still = true
	m.quiet("timeout", fmt.Sprintf("[ \"$*\" != \"1 true\" ] || exit 0\n'%s' \"$@\"\ns=$?\ncase $s in 124 | 137) echo %.2f 1 >'%s' ;; esac\nexit $s",
		m.timeout(), 1000+limit.Seconds(), m.path("proc/uptime")))
}

func (m *machine) timeout() string {
	m.t.Helper()
	path, err := exec.LookPath("timeout")
	if err != nil {
		m.t.Skip("timeout is not installed")
	}
	return path
}

// uptime sets the clock that the script reads its time from.
func (m *machine) uptime(since time.Duration) {
	m.t.Helper()
	m.write("proc/uptime.new", fmt.Sprintf("%.2f 2000.00\n", 1000+since.Seconds()))
	if err := os.Rename(m.path("proc/uptime.new"), m.path("proc/uptime")); err != nil {
		m.t.Fatal(err)
	}
}

// real is a stand-in that does what the program itself does after what the
// text says.
func (m *machine) real(name, text string) {
	m.t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		m.t.Skip(name, "is not installed")
	}
	m.program(name, text+"\nexec '"+path+"' \"$@\"")
}

// put writes one byte that is not zero into a device.
func (m *machine) put(device string, at int64) {
	m.t.Helper()
	f, err := os.OpenFile(m.path("dev/"+device), os.O_WRONLY, 0)
	if err != nil {
		m.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte{1}, at); err != nil {
		m.t.Fatal(err)
	}
}

// pipe puts a named pipe in place of a file. Who opens it waits for ever.
func (m *machine) pipe(name string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(m.path(name)), 0o755); err != nil {
		m.t.Fatal(err)
	}
	os.Remove(m.path(name))
	if out, err := exec.Command("mkfifo", m.path(name)).CombinedOutput(); err != nil {
		m.t.Fatalf("%v\n%s", err, out)
	}
}

// program is a stand-in that writes its name and arguments to the log and
// then does what the text says.
func (m *machine) program(name, text string) {
	m.t.Helper()
	m.quiet(name, "echo \""+name+" $*\" >>\""+m.path("log")+"\"\n"+text)
}

// quiet is a stand-in that is not in the log.
func (m *machine) quiet(name, text string) {
	m.t.Helper()
	os.Remove(m.path("bin/" + name))
	m.write("texts/"+name, text+"\n")
	m.link("bin/"+name, standIn)
}

func (m *machine) block(name, at string, sectors int64, attrs map[string]string) {
	m.t.Helper()
	m.write("sys/"+at+"/size", strconv.FormatInt(sectors, 10)+"\n")
	m.write("sys/"+at+"/stat", " 1 2 3 4 5 6 7 8 9 10 11\n")
	for k, v := range attrs {
		m.write("sys/"+at+"/"+k, v+"\n")
	}
	m.link("sys/class/block/"+name, "../../"+at)
	// the disk's bytes: zeros that take no room
	m.write("dev/"+name, "")
	if err := os.Truncate(m.path("dev/"+name), sectors*512); err != nil {
		m.t.Fatal(err)
	}
}

// blocks is where the disks are in /sys.
const blocks = "devices/pci0000:00/ata1/host0/target0:0:0/0:0:0:0/block/"

func (m *machine) disk(name string, sectors int64, attrs map[string]string) {
	m.t.Helper()
	m.block(name, blocks+name, sectors, attrs)
}

func (m *machine) part(disk string, n int, start, sectors int64, dev string) {
	m.t.Helper()
	name := disk + strconv.Itoa(n)
	m.block(name, blocks+disk+"/"+name, sectors,
		map[string]string{"partition": strconv.Itoa(n), "start": strconv.FormatInt(start, 10), "dev": dev})
}

// kernelPaths are the places of the kernel's files in the script's code.
var kernelPaths = regexp.MustCompile(`([ "(<>=])/(sys|proc|run)/`)

// script is the script with the machine in place of this one.
func (m *machine) script(o Options) string {
	m.t.Helper()
	text := Script(testMarker, o)
	for _, r := range []struct {
		from, to string
		n        int
	}{
		{"PATH=/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/sbin:/usr/local/bin:$PATH", "PATH='" + m.path("bin") + "'", 1},
		{"D=/dev/", "D=" + m.root + "/dev/", 2},
		{"in_r=$1\n", "in_r=${1:-" + m.root + "}\n", 1},
		{`du $sz -k -d 2 "$1/"`, `du $sz -k -d 2 "${1:-` + m.root + `}/"`, 1},
		{`-v n="${#1}"`, `-v n="${#1}" -v under=` + m.root, 1},
		{`p = substr($0, index($0, "\t") + 1 + n)`, `p = substr($0, index($0, "\t") + 1 + (n ? n : length(under)))`, 1},
	} {
		if n := strings.Count(text, r.from); n != r.n {
			m.t.Fatalf("the script has %q %d times, not %d", r.from, n, r.n)
		}
		text = strings.ReplaceAll(text, r.from, r.to)
	}
	return kernelPaths.ReplaceAllString(text, "${1}"+m.root+"/$2/")
}

// ownTools says whether a shell runs programs of its own in place of those
// in PATH, as Debian's busybox does.
func ownTools(shell []string) bool {
	if filepath.Base(shell[0]) != "busybox" {
		return false
	}
	cmd := exec.Command(shell[0], "ash", "-c", "command -v df")
	cmd.Env = []string{"PATH=/nonexistent"}
	return cmd.Run() == nil
}

// withStandIns makes a shell that has programs of its own run those of the
// machine, and no others.
func (m *machine) withStandIns(script string) string {
	m.t.Helper()
	files, err := os.ReadDir(m.path("bin"))
	if err != nil {
		m.t.Fatal(err)
	}
	functions := ""
	for _, f := range files {
		functions += fmt.Sprintf("%s() { '%s' \"$@\"; }\n", f.Name(), m.path("bin/"+f.Name()))
	}
	for _, x := range [][2]string{
		{"export PATH\n", "export PATH\n" + functions},
		{`has() { command -v "$1" >/dev/null 2>&1; }`, `has() { [ -e "$PATH/$1" ]; }`},
	} {
		if n := strings.Count(script, x[0]); n != 1 {
			m.t.Fatalf("the script has %q %d times", x[0], n)
		}
		script = strings.Replace(script, x[0], x[1], 1)
	}
	return script
}

// run runs the script in a shell. stop is called with the shell's process
// while it runs, and with a channel that is closed when it has ended.
func (m *machine) run(shell []string, o Options, stop func(p *os.Process, ended <-chan struct{})) []byte {
	m.t.Helper()
	os.Remove(m.path("log"))
	cmd := exec.Command(shell[0], shell[1:]...)
	cmd.Dir = m.root
	cmd.Env = []string{"PATH=" + m.path("bin"), "TMPDIR=" + m.path("tmp")}
	text := m.script(o)
	if ownTools(shell) {
		text = m.withStandIns(text)
	}
	cmd.Stdin = strings.NewReader(text)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	cmd.WaitDelay = 5 * time.Second
	start, done, ticked := time.Now(), make(chan struct{}), make(chan struct{})
	m.uptime(0)
	go func() {
		defer close(ticked)
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
				if !m.still {
					m.uptime(time.Since(start))
				}
			}
		}
	}()
	defer func() {
		close(done)
		<-ticked
	}()
	if err := cmd.Start(); err != nil {
		m.t.Fatal(err)
	}
	var err error
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		err = cmd.Wait()
	}()
	if stop != nil {
		stop(cmd.Process, ended)
	}
	<-ended
	if err != nil && stop == nil {
		m.t.Errorf("the script ended with %v", err)
	}
	if errs.Len() > 0 {
		m.t.Errorf("the script writes to its standard error:\n%s", errs.String())
	}
	return out.Bytes()
}

// until waits until something is so, and says whether it came to that. How
// long it takes is no matter: it ends with the script, or a little before
// the time of all tests does.
func (m *machine) until(ended <-chan struct{}, so func() bool) bool {
	over, some := m.t.Deadline()
	for !so() {
		select {
		case <-ended:
			return so()
		case <-time.After(20 * time.Millisecond):
			if some && time.Until(over) < 10*time.Second {
				return false
			}
		}
	}
	return true
}

// held is the text of a stand-in that waits for the test to let it go on,
// or for the end of the test.
func (m *machine) held() string {
	return "while [ -d '" + m.root + "' ] && [ ! -e '" + m.path("go") + "' ]; do sleep 0.1; done"
}

func (m *machine) called() string {
	out, err := os.ReadFile(m.path("log"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		m.t.Fatal(err)
	}
	return string(out)
}

// look runs the script to its end. No test depends on how fast that is
// here: the time is an hour where the options do not say it.
func (m *machine) look(shell []string, o Options) *Survey {
	m.t.Helper()
	if o.Limit == 0 {
		o.Limit = time.Hour
	}
	out := m.run(shell, o, nil)
	for i, c := range out {
		if (c < 0x20 && c != '\n' && c != '\t') || c > 0x7e {
			m.t.Fatalf("byte %d of the output is %#x", i, c)
		}
	}
	s, err := Parse(testMarker, out)
	if err != nil {
		m.t.Fatalf("%v\n%s", err, out[:min(len(out), 20000)])
	}
	fit(m.t, s)
	return s
}

// writers are the calls that change something on a disk, or in what the
// kernel makes of one.
var writers = regexp.MustCompile(`(?m)^(mount|umount|mdadm (--assemble|--stop|--run|--create)|lvchange|vgchange|blockdev --set|cryptsetup).*`)

func hasFolder(x *Thing, path string) bool {
	return slices.ContainsFunc(x.Folders, func(f Folder) bool { return f.Path == path })
}

// files are the machine's files with their times, without those that the
// tests write themselves.
func (m *machine) files() map[string]time.Time {
	m.t.Helper()
	out := map[string]time.Time{}
	err := filepath.WalkDir(m.root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch rel, _ := filepath.Rel(m.root, path); rel {
		case ".", "log", "bin", "texts":
		case "proc":
			return filepath.SkipDir
		default:
			out[rel] = info.ModTime()
		}
		return nil
	})
	if err != nil {
		m.t.Fatal(err)
	}
	return out
}

func TestScriptRunning(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.write("etc/crypttab", "# a comment\nvault UUID=aaaaaaaa-0000-4000-8000-000000000009 none luks\n")
		m.write("var/lib/postgresql/data", strings.Repeat("x", 3<<20))
		m.write("srv/small", "x")
		m.write("sys/"+blocks+"sda/device/vpd_pg80", "\x00\x80\x00\x08  S3YJNX0K1")
		m.write("run/udev/data/b8:0", "S:disk/by-id/x\nE:ID_SERIAL=EXAMPLE_S3YJNX0K1\nE:ID_SERIAL_SHORT=S3YJNX0K1\n")
		// none of these may be called in the running system
		for _, p := range []string{"mount", "umount", "blockdev", "lvchange", "vgchange", "cryptsetup", "udevadm", "mdadm"} {
			m.program(p, "exit 1")
		}
		for _, p := range []string{"lvs", "vgs", "pvs"} {
			m.program(p, "exit 0")
		}
		before := m.files()
		s := m.look(shell, Options{Folders: true})
		// a file that came and went changes the time of its folder
		if after := m.files(); !maps.Equal(before, after) {
			t.Errorf("the look wrote files: before\n%v\nafter\n%v", before, after)
		}
		if s.Word() != HasData || s.Sentence() != "Debian 12 with data in /var/lib/postgresql, 3.1 GB used" {
			t.Errorf("%s: %s\n%s", s.Word(), s.Sentence(), show(s))
		}
		if s.Uptime < 1000 || s.Boot != "bbbbbbbb-0000-4000-8000-000000000001" || s.Arch != "amd64" || s.Firmware != "bios" || !s.Root {
			t.Errorf("the look is\n%s", show(s))
		}
		if d := diskNamed(t, s, "sda"); d.Model != "EXAMPLE SSD" || idText(d.IDs) != "serial-vpd=s3yjnx0k1 serial-udev=s3yjnx0k1 table=aaaaaaaa-0000-4000-8000-000000000001" {
			t.Errorf("sda is %+v", d)
		}
		if d := diskNamed(t, s, "sdb"); d.Word != Blank {
			t.Errorf("sdb is %+v", d)
		}
		if x := thingNamed(t, s, "sda1"); x.Role != RoleSystem || !hasFolder(x, "/var/lib") || !hasFolder(x, "/srv") {
			t.Errorf("the root is %+v", x)
		}
		called := m.called()
		if w := writers.FindString(called); w != "" {
			t.Errorf("the look called %q", w)
		}
		for _, line := range strings.Split(called, "\n") {
			if f := strings.Fields(line); len(f) > 0 && slices.Contains([]string{"lvs", "vgs", "pvs"}, f[0]) && !slices.Contains(f, "--readonly") {
				t.Errorf("without --readonly: %s", line)
			}
		}
	})
}

// TestScriptSamples: one byte is enough, and what cannot be read is not
// taken for zeros. Without sha256sum the samples are counted the long way.
func TestScriptSamples(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		for _, summed := range []bool{true, false} {
			m := newMachine(t)
			if !summed {
				os.Remove(m.path("bin/sha256sum"))
			}
			size := int64(200 << 20)
			want := map[string]string{"sdb": Blank, "sde": Blank, "sdf": CannotTell, "sdg": CannotTell}
			m.disk("sde", 100, nil)
			m.disk("sdf", 100, nil)
			m.put("sdf", 99*512)
			// shorter than it says: the end cannot be read
			m.disk("sdg", 200, nil)
			if err := os.Truncate(m.path("dev/sdg"), 199*512); err != nil {
				t.Fatal(err)
			}
			if summed {
				for i, at := range []int64{-1, size - 4<<20} {
					name := "sdh" + string(rune('a'+i))
					m.disk(name, size/512, nil)
					want[name] = Blank
					if at >= 0 {
						m.put(name, at)
						want[name] = CannotTell
					}
				}
			}
			s := m.look(shell, Options{})
			for name, word := range want {
				d := diskNamed(t, s, name)
				if d.Word != word {
					t.Errorf("sums %v: %s is %s", summed, name, d.Word)
				}
				if (d.Samples != "") != (summed && name != "sdg") {
					t.Errorf("sums %v: the checksum of %s is %q", summed, name, d.Samples)
				}
			}
		}
	})
}

// TestScriptNames: what a server calls its file systems, hosts and folders
// comes out as one value, and what is too long is cut.
func TestScriptNames(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.program("blkid", `
case $1 in -V) echo "blkid from util-linux 2.41"; exit ;; esac
case $4 in
*/sda1) printf 'ID_FS_LABEL_ENC=a\\x0a`+testMarker+`\\x20end\\x20ok<b>\nID_FS_TYPE=xfs\nID_FS_UUID_ENC=caf\303\251\t\\\n' ;;
*/sdb) printf 'ID_FS_TYPE=ext4\nID_FS_LABEL_ENC='; head -c 10000000 /dev/zero | tr '\000' x; echo ;;
*) exit 2 ;;
esac`)
		m.program("uname", `case $1 in -s) echo Linux ;; -m) echo x86_64 ;; -n) head -c 100000 /dev/zero | tr '\000' h ;; esac`)
		m.write("etc/os-release", "ID=debian\nVERSION_ID=`reboot` $(reboot)\nNAME=\""+strings.Repeat("n", 100000)+"\"\n")
		m.write("proc/self/mountinfo", "25 1 8:1 / / rw - ext4 /dev/sda1 rw\n26 25 8:16 / /srv/a\\040b\\012"+testMarker+"\\040end\\040ok rw - ext4 /dev/sdb rw\n")
		m.write("srv/"+testMarker+" end ok/"+strings.Repeat("d", 200)+"/x", strings.Repeat("x", 2<<20))
		s := m.look(shell, Options{Folders: true})
		x := thingNamed(t, s, "sda1")
		if x.Label != "a "+testMarker+" end ok<b>" {
			t.Errorf("the label is %q", x.Label)
		}
		if id(x.Contents, IDFS) != "caf\u00e9 \\" {
			t.Errorf("the UUID is %+v", x.Contents)
		}
		if !hasFolder(x, "/srv/"+testMarker+" end ok") {
			t.Errorf("the folder is missing in %+v", x.Folders)
		}
		x = thingNamed(t, s, "sdb")
		if len(x.Label) != maxName || !slices.Equal(x.At, []string{"/srv/a b " + testMarker + " end ok"}) {
			t.Errorf("sdb is %+v", x)
		}
		if y := s.Systems[0]; len(y.HostName) != maxName || y.Version != "`reboot` $(reboot)" {
			t.Errorf("the system is %+v", y)
		}
	})
}

// TestScriptSecrets: passwords in an fstab, a crypttab or a volume's tags
// do not leave the server, nor do options that nothing here knows.
func TestScriptSecrets(t *testing.T) {
	const secret = "PLANTEDWORD"
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.write("etc/fstab", `
UUID=aaaaaaaa-0000-4000-8000-000000000002 / ext4 defaults,noatime 0 1
//nas/share /mnt/a cifs username=x,password=`+secret+`,rw 0 0
//user:`+secret+`@nas/share /mnt/b cifs credentials=/etc/`+secret+`,uid=0 0 0
user:`+secret+`@nas.example.net:/srv /mnt/c fuse.sshfs pass=`+secret+`,`+secret+` 0 0
user@host:`+secret+`@nas.example.net:/srv /mnt/d fuse.sshfs _netdev,invented=`+secret+` 0 0
# `+secret+`
`+secret+`
/dev/sdb	/srv/data	ext4	rw,noatime,x-systemd.automount,password=`+secret+`	0	2
`)
		m.write("etc/crypttab", "vault UUID=aaaaaaaa-0000-4000-8000-000000000009 none luks,password="+secret+",header=/boot/vault.header\n"+secret+"\n")
		m.program("lvs", `echo "  g1|v1|100|linear|||data|ceph.osd_id=1,ceph.cephx_lockbox_secret=`+secret+`,`+secret+`|/dev/sdb(0)"`)
		m.program("vgs", `echo "  g1|100|0|0|vg1"`)
		m.program("pvs", `echo "  p1|g1|a--|/dev/sdb"`)
		m.write("srv/"+secret+"/x", strings.Repeat("x", 2<<20))
		out := m.run(shell, Options{}, nil)
		if i := bytes.Index(out, []byte(secret)); i >= 0 {
			t.Errorf("it is in the output: %q", out[max(0, i-60):min(len(out), i+40)])
		}
		s, err := Parse(testMarker, out)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(show(s), secret) {
			t.Errorf("it is in the survey:\n%s", show(s))
		}
		for _, want := range []string{"fstab\tUUID=aaaaaaaa-0000-4000-8000-000000000002\t/\text4\tdefaults,noatime\n",
			"fstab\t//nas/share\t/mnt/a\tcifs\t\\342\\200\\246,\\342\\200\\246,rw\n", "fstab\t//\\342\\200\\246@nas/share\t/mnt/b\tcifs\t\\342\\200\\246,uid=0\n",
			"fstab\t\\342\\200\\246@nas.example.net:/srv\t/mnt/c\tfuse.sshfs\t\\342\\200\\246,\\342\\200\\246\n",
			"fstab\t\\342\\200\\246@nas.example.net:/srv\t/mnt/d\tfuse.sshfs\t_netdev,\\342\\200\\246\n",
			"fstab\t/dev/sdb\t/srv/data\text4\trw,noatime,x-systemd.automount,\\342\\200\\246\n", "crypt\tvault\tUUID=aaaaaaaa-0000-4000-8000-000000000009\t\t/boot/vault.header\n",
			"\tceph.osd_id=1\t/dev/sdb(0)\n"} {
			if !bytes.Contains(out, []byte(want)) {
				t.Errorf("the output lacks %q", want)
			}
		}
		if !hasFolder(thingNamed(t, s, "sda1"), "/srv") {
			t.Error("/srv is missing")
		}
	})
}

// TestScriptLongFstab: an fstab of 5 MB is read in part, and that is said.
func TestScriptLongFstab(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		for _, line := range []string{"/dev/sdb /srv/x ext4 password=PLANTEDWORD 0 0\n", strings.Repeat("y", 1000) + " "} {
			m.write("etc/fstab", "/dev/sda1 / ext4 defaults 0 0\n"+strings.Repeat(line, 5<<20/len(line)))
			s := m.look(shell, Options{})
			if noted(s, NoteCut) != "the fstab of Debian 12 is longer than is read" || s.Word() != OldSystem {
				t.Errorf("%s\n%s", s.Word(), show(s))
			}
			if strings.Contains(show(s), "PLANTED") {
				t.Error("an option is in the survey")
			}
		}
	})
}

// TestScriptHangs: every program that hangs is ended, and the look ends
// with "limit".
func TestScriptHangs(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		for _, program := range []string{"blkid", "lvs", "df", "du", "dd", "mdadm"} {
			t.Run(program, func(t *testing.T) {
				m := newMachine(t)
				m.timeIsOver(2 * time.Second)
				m.write("srv/x", "x")
				m.write("sys/devices/virtual/block/md0/size", "100\n")
				m.link("sys/class/block/md0", "../../devices/virtual/block/md0")
				m.program(program, "case $1 in -V) echo util-linux; exit ;; esac\nexec sleep 1000")
				out := m.run(shell, Options{Limit: 2 * time.Second}, nil)
				if !bytes.HasSuffix(out, []byte("\n"+testMarker+" end limit\n")) {
					t.Fatalf("the output ends with %q", out[max(0, len(out)-100):])
				}
				s, err := Parse(testMarker, out)
				if err != nil {
					t.Fatal(err)
				}
				if noted(s, NoteLimit) == "" || s.Word() == Blank || s.Word() == OldSystem {
					t.Errorf("%s\n%s", s.Word(), show(s))
				}
				// the others say nothing about the bytes of a disk
				if d := diskNamed(t, s, "sdb"); d.Word == Blank && (program == "dd" || program == "blkid") {
					t.Errorf("%s was not read and is %s", d.Name, d.Word)
				}
			})
		}
	})
}

// rescue makes the machine one that runs from memory, with an old system
// on its first disk.
func (m *machine) rescue(mountinfo string) {
	m.t.Helper()
	for _, p := range []string{"cp", "mkdir"} {
		if path, err := exec.LookPath(p); err == nil {
			m.link("bin/"+p, path)
		}
	}
	m.write("proc/self/mountinfo", mountinfo)
	m.program("udevadm", "exit 0")
	m.program("blockdev", `
f="`+m.root+`/ro-$(echo "$2" | tr / _)"
case $1 in
--getro) if [ -e "$f" ]; then echo 1; else echo 0; fi ;;
--setro) : >"$f" ;;
--setrw) rm -f "$f" ;;
esac`)
	// what is mounted is a copy of the folder old
	m.program("mount", `for d; do :; done; rmdir "$d" && cp -R "`+m.root+`/old" "$d"`)
	m.program("umount", `rm -rf "$1"; mkdir "$1"`)
	m.write("old/etc/os-release", "ID=debian\nVERSION_ID=11\n")
	m.write("old/etc/hostname", "old-01\n")
	m.write("old/etc/fstab", "UUID=aaaaaaaa-0000-4000-8000-000000000002 / ext4 defaults 0 1\n/dev/sdb /srv ext4 defaults 0 0\n")
	m.write("old/usr/lib/modules/6.1.0/modules.dep", "")
	m.link("old/lib", "usr/lib")
	// a link out of the old system leads to a place in it
	m.link("old/var/lib/mysql", "/data/mysql")
	m.write("old/data/mysql/ibdata1", strings.Repeat("x", 3<<20))
	m.program("lvs", `
case "$*" in
*vg_uuid,lv_uuid,lv_attr*) cat "`+m.path("volumes")+`" ;;
*) echo "  VG1|LV1|100|linear|||plain||/dev/sdb(0)"; echo "  VG1|LV2|100|raid1|||mirror||mirror_rimage_0(0)" ;;
esac`)
	m.write("volumes", `  VG1|LV1|-wi-------|linear|data|plain||||
  VG1|LV2|rwi-------|raid1|data|mirror||||
  VG1|LV3|Vwi-------|thin|data|thin|pool|||
  VG1|LV4|twi-------|thin-pool|data|pool||[pool_tdata]|[pool_tmeta]|
  VG1|LV5|Twi-------|linear|data|[pool_tdata]||||
  VG1|LV6|ewi-------|linear|data|[pool_tmeta]||||
`)
	m.program("pvs", `echo "  p1|VG1|a--|/dev/sdb"`)
	m.program("vgs", `echo "  VG1|100|0|0|data"`)
	m.program("lvchange", "exit 0")
	m.program("mdadm", `case $1 in --assemble) mkdir -p "`+m.path("sys/class/block/md7")+`" ;; esac`)
}

const inMemory = "20 1 0:5 / /proc rw - proc proc rw\n25 1 0:30 / / rw - overlay overlay rw,lowerdir=/ro,upperdir=/rw/upper,workdir=/rw/work\n26 25 7:0 / /ro ro - squashfs /dev/loop0 ro\n"

// takenBack are the calls that take back what the look did in rescue.
func (m *machine) takenBack() []string {
	return []string{"\numount ", "\nblockdev --setrw " + m.root + "/dev/sda1\n", "\nlvchange -an data/plain data/thin\n", "\nmdadm --stop /dev/md7\n"}
}

func TestScriptRescue(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.rescue(inMemory)
		s := m.look(shell, Options{Rescue: true})
		if s.From != FromRescue || s.Word() != HasData || len(s.Systems) != 1 || s.Systems[0].HostName != "old-01" || s.Systems[0].Running {
			t.Errorf("%s\n%s", s.Word(), show(s))
		}
		if x := thingNamed(t, s, "sda1"); !hasFolder(x, "/var/lib/mysql") || !hasFolder(x, "/data") || len(x.Folders) != 2 {
			t.Errorf("the folders are %+v", x.Folders)
		}
		called := m.called()
		for _, want := range append(m.takenBack(),
			"mdadm --assemble --scan --readonly\n",
			`lvchange -ay -K --config activation { read_only_volume_list = [ "data/plain" ] monitoring = 0 } data/plain data/thin`+"\n",
			"blockdev --setro /dev/data/thin\n",
			"blockdev --setro "+m.root+"/dev/sda1\n",
			"mount -t ext4 -o ro,noload,nodev,nosuid,noexec "+m.root+"/dev/sda1 ",
		) {
			if !strings.Contains(called, want) {
				t.Errorf("it did not call %q in\n%s", want, called)
			}
		}
		if strings.Index(called, "blockdev --setro "+m.root+"/dev/sda1") > strings.Index(called, "mount -t") {
			t.Error("the device was mounted before it was set read-only")
		}
		if n := strings.Count(called, "\nmount "); n != 1 || n != strings.Count(called, "\numount ") {
			t.Errorf("%d times mounted:\n%s", n, called)
		}
		if strings.Contains(called, "data/mirror") {
			t.Error("a mirrored volume was activated")
		}
	})
}

// TestScriptRescueStopped: a look that is cut off takes back what it did,
// also what a program does that still runs then.
func TestScriptRescueStopped(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		for _, c := range []struct {
			sig syscall.Signal
			at  string
		}{
			{syscall.SIGTERM, "df "}, {syscall.SIGHUP, "df "}, {syscall.SIGINT, "df "},
			{syscall.SIGTERM, "mdadm --assemble "}, {syscall.SIGTERM, "lvchange -ay "},
		} {
			t.Run(c.sig.String()+" at "+c.at, func(t *testing.T) {
				m := newMachine(t)
				m.rescue(inMemory)
				back := m.takenBack()
				switch c.at {
				case "df ":
					m.program("df", m.held())
				case "mdadm --assemble ":
					// (with an array that stays closed, whose name is in a file)
					m.arrays(m.held()+`; mkdir -p "`+m.path("sys/class/block/md7")+`"`, member{"sdb", `echo "    Feature Map : 0x200"`})
					back = back[3:]
				case "lvchange -ay ":
					m.program("lvchange", "case $1 in -ay) "+m.held()+" ;; esac")
					back = back[2:]
				}
				out := m.run(shell, Options{Rescue: true}, func(p *os.Process, ended <-chan struct{}) {
					if !m.until(ended, func() bool { return strings.Contains(m.called(), "\n"+c.at) }) {
						t.Error("it did not come so far")
					}
					if err := p.Signal(c.sig); err != nil {
						t.Error(err)
					}
					m.write("go", "")
				})
				if _, err := Parse(testMarker, out); err == nil {
					t.Error("a look that was cut off is whole")
				}
				called := m.called()
				for _, want := range back {
					if !strings.Contains(called, want) {
						t.Errorf("it did not call %q in\n%s", want, called)
					}
				}
				if strings.Contains(called, "\nmount ") != (c.at == "df ") {
					t.Errorf("it went on:\n%s", called)
				}
				if m.left() != 0 {
					t.Error("a file is left")
				}
			})
		}
	})
}

// member is a disk of an array: what the shell does in place of "mdadm
// --examine" on it.
type member struct{ name, says string }

// arrays gives the machine an mdadm that finds an array on each of these
// disks, with the number of its place. assemble is what it does when it is
// to start them; what its configuration file has is in the file given.
func (m *machine) arrays(assemble string, members ...member) {
	m.t.Helper()
	scan, says := "", ""
	for i, x := range members {
		if i%2 == 0 {
			scan += fmt.Sprintf("ARRAY /dev/md/n%d level=raid5 metadata=1.2 num-devices=3 UUID=%08[1]x:0:0:0 name=old:n%[1]d\n   devices=%[2]s\n", i, m.path("dev/"+x.name))
		} else {
			scan += fmt.Sprintf("ARRAY metadata=imsm UUID=%08x:0:0:0\n   spares=1   devices=%s,%s\nARRAY /dev/md/n%[1]d container=%08[1]x:0:0:0 member=0 UUID=ffffffff:0:0:0\n",
				i, m.path("dev/none"), m.path("dev/"+x.name))
		}
		says += "*/" + x.name + ") " + x.says + " ;;\n"
	}
	m.write("scan", scan)
	m.program("mdadm", `case "$1 $2" in
"--examine --scan") cat "`+m.path("scan")+`" ;;
"--examine --export") echo MD_LEVEL=raid5; echo MD_DEVICES=3; echo MD_UUID=aaaaaaaa:aaaaaaaa:aaaaaaaa:aaaaaaaa; echo MD_NAME=old:n0 ;;
"--examine "*)
	printf '%s:\n          Magic : a92b4efc\n    Feature Map : 0x1\n           Name : old:0x400\n' "$2"
	case $2 in
	`+says+`
	esac ;;
"--assemble "*)
	[ "$3" != --config ] || cat "$4" >"`+m.path("given")+`"
	`+assemble+` ;;
esac`)
}

// left is how many files of its own the look has not removed.
func (m *machine) left() int {
	m.t.Helper()
	files, err := os.ReadDir(m.path("tmp"))
	if err != nil {
		m.t.Fatal(err)
	}
	return len(files)
}

// TestScriptRescueArrays: an array that would write to its disks when it is
// started, for reading too, is not started, and the look says so.
func TestScriptRescueArrays(t *testing.T) {
	members := []member{
		{"journal", `echo "    Feature Map : 0x200"`},
		{"ppl-firmware", `echo "     RWH Policy : PPL distributed"`},
		{"ppl", `echo "    Feature Map : 0x401"`},
		{"migration", `echo "  Migrate State : general migration"`},
		{"ppls", `echo "    Feature Map : 0x1800"`},
		{"killed", "exit 137"},
		{"reshape", `echo "  Reshape pos'n : 51200 (50.00 MiB 52.43 MB)"`},
		{"ended", "exit 124"},
		// from here on they are started
		{"other-features", `echo "    Feature Map : 0x1009"`},
		{"rebuild", `echo "  Migrate State : rebuild"`},
		{"plain", ""},
		{"empty", "exit 1"},
	}
	const closed = 8
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.rescue(inMemory)
		m.arrays("", members...)
		// two that udev has made of what it found, and not started. (What lies
		// on them keeps them from being set back)
		for _, n := range []int{0, closed} {
			at := "devices/virtual/block/md" + strconv.Itoa(n)
			m.write("sys/"+at+"/size", "0\n")
			m.write("sys/"+at+"/md/metadata_version", "1.2\n")
			m.write("sys/"+at+"/md/array_state", "inactive\n")
			m.write("sys/"+at+"/slaves/"+members[n].name, "")
			m.write("sys/"+at+"/holders/dm-0", "")
			m.link("sys/class/block/md"+strconv.Itoa(n), "../../"+at)
		}
		m.program("blkid", `case "$*" in -V) echo "util-linux 2.41" ;; *sdb) echo ID_FS_TYPE=linux_raid_member; echo ID_FS_UUID_ENC=aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa ;; *) exit 2 ;; esac`)
		s := m.look(shell, Options{Rescue: true})
		want := ""
		for i := range closed {
			want += fmt.Sprintf("ARRAY <ignore> UUID=%08x:0:0:0\n", i)
		}
		if got, err := os.ReadFile(m.path("given")); err != nil || string(got) != want {
			t.Errorf("mdadm leaves out\n%s(%v), not\n%s", got, err, want)
		}
		called := m.called()
		if n := len(regexp.MustCompile(`(?m)^mdadm --assemble --scan --config \S+ --readonly( --run)?$`).FindAllString(called, -1)); n != 2 || strings.Count(called, "mdadm --assemble") != 2 {
			t.Errorf("it called\n%s", called)
		}
		for n, want := range map[string]string{"md0": "inactive\n", "md" + strconv.Itoa(closed): "readonly\n"} {
			if got, err := os.ReadFile(m.path("sys/class/block/" + n + "/md/array_state")); err != nil || string(got) != want {
				t.Errorf("%s is %q (%v), not %q", n, got, err, want)
			}
		}
		if !slices.ContainsFunc(s.Notes, func(n Note) bool { return n.Code == NoteClosed && n.Text == `the array "n0" does not run` }) {
			t.Errorf("it does not say that the array does not run\n%s", show(s))
		}
		if m.left() != 0 {
			t.Error("a file is left")
		}

		// where nobody can say which arrays there are, none is started
		m = newMachine(t)
		m.rescue(inMemory)
		m.program("mdadm", "exit 137")
		m.look(shell, Options{Rescue: true})
		if called := m.called(); !strings.Contains(called, "mdadm --examine --scan --verbose\n") || strings.Contains(called, "--assemble") {
			t.Errorf("it called\n%s", called)
		}
	})
}

// TestScriptRescueVolumes: a volume that would write to its disks when it
// is activated, for reading too, or make another one do so, is not
// activated.
func TestScriptRescueVolumes(t *testing.T) {
	const pool = "p|twi-------|thin-pool|G|pool||[pool_tdata]|[pool_tmeta]|\nd|Twi-------|linear|G|[pool_tdata]||||\nm|ewi-------|striped|G|[pool_tmeta]||||\n"
	const thin = "t|Vwi-------|thin|G|thin|pool|||\n"
	const child = "t|Vwi-------|thin|G|thin|pool|||first\n"
	// each in a group of its own, with the name of the case
	cases := []struct{ name, volumes, activated string }{
		{"plain", "1|-wi-------|linear|G|a||||\n1|-wi-------|striped|G|a||||\n", "a"},
		{"raid-in-part", "1|-wi-------|linear|G|a||||\n1|-wi-------|raid1|G|a||||\n", ""},
		{"snapshots", "1|owi-------|linear|G|a||||\n", ""},
		{"moved", "1|-wI-------|linear|G|a||||\n", ""},
		{"thin", thin + pool, "thin"},
		{"thin-raid", thin + strings.Replace(pool, "linear", "raid1", 1), ""},
		{"thin-raid-meta", thin + strings.Replace(pool, "striped", "raid1", 1), ""},
		{"thin-cache", thin + strings.Replace(pool, "Twi-------|linear", "Cwi-------|cache", 1), ""},
		{"thin-moved", thin + strings.Replace(pool, "Twi", "TwI", 1), ""},
		{"thin-no-pool", thin, ""},
		{"thin-snapshot", child + "f|Vwi-------|thin|G|first|pool|||\n" + pool, "thin first"},
		{"thin-of-plain", child + "f|ori-------|linear|G|first||||\n" + pool, "thin"},
		{"thin-of-raid", child + "f|ori-------|raid1|G|first||||\n" + pool, ""},
		{"thin-of-gone", child + pool, "thin"},
	}
	rows, want := "", ""
	for _, c := range cases {
		for _, row := range strings.SplitAfter(strings.TrimSuffix(c.volumes, "\n"), "\n") {
			rows += "  " + c.name + "|" + c.name + strings.Replace(row, "|G|", "|"+c.name+"|", 1)
		}
		rows += "\n"
		for _, x := range strings.Fields(c.activated) {
			want += " " + c.name + "/" + x
		}
	}
	many := func(row string) string {
		out := "  VG|LV|-wi-------|linear|data|plain||||\n"
		for i := range 600 {
			out += fmt.Sprintf(row, i)
		}
		return out
	}
	each(t, func(t *testing.T, shell []string) {
		for _, c := range []struct{ rows, want string }{
			{rows, want},
			// over 512 nothing is looked into; those in brackets do not count
			{many("  VG|LV%d|ewi-------|linear|data|[x%[1]d]||||\n"), " data/plain"},
			{many("  VG|LV%d|-wi-------|linear|data|x%[1]d||||\n"), ""},
		} {
			m := newMachine(t)
			m.rescue(inMemory)
			m.write("volumes", c.rows)
			m.look(shell, Options{Rescue: true})
			got := ""
			if x := regexp.MustCompile(`(?m)^lvchange -ay .* monitoring = 0 }(.*)$`).FindStringSubmatch(m.called()); x != nil {
				got = x[1]
			}
			if got != c.want {
				t.Errorf("activated:%s\nand not:%s", got, c.want)
			}
		}
	})
}

// The mounts of the providers' rescue systems, with other addresses. Those of
// Hetzner Cloud (2026) are as a server had them; the others are from what
// mount and df printed there and people published. What stands in the options
// of the overlay is not published for Hetzner's dedicated servers: those here
// are as on its Cloud.
const (
	// Hetzner Cloud (December 2026)
	hetznerCloudRescue = "22 31 0:20 / /proc rw,nosuid,nodev,noexec,relatime shared:2 - proc proc rw\n" +
		"23 31 0:21 / /sys rw,nosuid,nodev,noexec,relatime shared:3 - sysfs sys rw\n" +
		"24 31 0:7 / /dev rw,relatime shared:7 - devtmpfs udev rw,size=1949280k,nr_inodes=487320,mode=755\n" +
		"26 31 0:23 / /root/.oldroot/nfs ro,noatime shared:10 - nfs [2001:db8::1]:/nfs ro,vers=3,rsize=8192,wsize=8192,namlen=255,hard,nocto,nolock,proto=tcp6\n" +
		"31 2 0:25 / / rw,relatime shared:1 - overlay overlay rw,lowerdir=/nfsroot,upperdir=/ramfs/root,workdir=/ramfs/work,uuid=on\n" +
		"27 24 0:28 / /dev/shm rw,nosuid,nodev shared:8 - tmpfs tmpfs rw\n" +
		"32 31 0:30 / /run rw,nosuid,nodev shared:11 - tmpfs tmpfs rw,size=785952k,nr_inodes=819200,mode=755\n" +
		"33 23 0:31 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime shared:4 - cgroup2 cgroup2 rw,nsdelegate,memory_recursiveprot\n" +
		"40 31 0:35 / /tmp rw,nosuid,nodev shared:17 - tmpfs tmpfs rw,nr_inodes=1048576\n" +
		"82 32 0:37 / /run/credentials/systemd-journald.service ro,nosuid,nodev,noexec,relatime,nosymfollow shared:18 - tmpfs tmpfs rw,size=1024k,nr_inodes=1024,mode=700,noswap\n"
	// Hetzner, dedicated servers (2019)
	hetznerRescue = "22 28 0:6 / /dev rw,relatime - devtmpfs udev rw\n" +
		"24 28 0:19 / /root/.oldroot/nfs ro,noatime - nfs 192.0.2.1:/nfs ro,vers=3,nolock,addr=192.0.2.1\n" +
		"28 1 0:20 / / rw,relatime - overlay overlay rw,lowerdir=/nfsroot,upperdir=/ramfs/root,workdir=/ramfs/work\n" +
		"30 22 0:21 / /dev/shm rw,nosuid,nodev - tmpfs tmpfs rw\n" +
		"31 28 0:22 / /run rw,nosuid,nodev - tmpfs tmpfs rw,mode=755\n" +
		"32 31 0:23 / /run/lock rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,size=5120k\n" +
		"33 28 0:24 / /sys/fs/cgroup ro,nosuid,nodev,noexec - tmpfs tmpfs ro,mode=755\n" +
		"34 31 0:25 / /run/user/0 rw,nosuid,nodev,relatime - tmpfs tmpfs rw,mode=700\n"
	// Hetzner, dedicated servers (2013 to 2015)
	hetznerOldRescue = "24 28 0:19 / /root/.oldroot/nfs ro,noatime - nfs 192.0.2.1:/nfs ro,vers=3,nolock,addr=192.0.2.1\n" +
		"28 1 0:20 / / rw,relatime - aufs aufs rw,si=1\n"
	// OVHcloud, dedicated servers: in 2013, then rescue-pro (2016 to 2022),
	// then rescue-customer (2022), whose / is the initramfs, by the command
	// line of its kernel
	ovhOldRescue = "18 1 0:16 / / rw,relatime - tmpfs none rw\n" +
		"20 18 0:18 / /nfs ro,relatime - nfs 192.0.2.1:/home/pub/rescue ro,vers=3,nolock,addr=192.0.2.1\n"
	ovhProRescue = "18 1 0:16 / / rw,relatime - aufs aufs rw,si=1\n" +
		"20 18 0:18 / /nfs ro,relatime - nfs 192.0.2.1:/home/pub/rescue ro,vers=3\n" +
		"21 18 0:17 / /rw rw,relatime - tmpfs tmpfs rw\n"
	ovhRescue = "1 1 0:2 / / rw - rootfs none rw\n" +
		"23 1 0:6 / /dev rw,nosuid - devtmpfs devtmpfs rw\n"
	// Linode (2026): a live system, whose medium is a CD
	linodeRescue = "22 28 0:23 / /run rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,mode=755\n" +
		"25 22 11:0 / /run/live/medium ro,noatime - iso9660 /dev/sr0 ro\n" +
		"26 22 7:0 / /run/live/rootfs/filesystem.squashfs ro,noatime - squashfs /dev/loop0 ro\n" +
		"27 22 0:25 / /run/live/overlay rw,noatime - tmpfs tmpfs rw,mode=755\n" +
		"28 1 0:26 / / rw,noatime - overlay overlay rw,lowerdir=/run/live/rootfs/filesystem.squashfs/,upperdir=/run/live/overlay/rw,workdir=/run/live/overlay/work\n"
	// the server's own disks, as a person mounts them there
	raidBeside = "90 28 9:2 / /mnt rw,relatime - ext4 /dev/md2 rw\n"
)

// newNix is the mount of the new system's /nix while ump installs a NixOS, in
// its own rescue system.
const newNix = "27 25 8:3 /nix /nix rw,relatime - ext4 /dev/sda3 rw\n"

// TestScriptNoRescue: told that it runs in a rescue system, the script
// does nothing where / is not in memory, as far as it can see. The probe of
// a provider's rescue system (iinst.RescueProbe) says of the same mounts the
// same: it has the function from the script.
func TestScriptNoRescue(t *testing.T) {
	const proc = "20 1 0:5 / /proc rw - proc proc rw\n"
	each(t, func(t *testing.T, shell []string) {
		for name, c := range map[string]struct {
			mountinfo string
			// says is what the probe says of /; empty: memory
			says string
		}{
			"a disk":                   {"25 1 8:1 / / rw - ext4 /dev/sda1 rw\n", "disk ext4 on /dev/sda1"},
			"a disk without its name":  {"25 1 8:1 / / rw - ext4 /dev/root rw\n", "disk ext4 on /dev/root"},
			"LVM":                      {"25 1 253:0 / / rw,relatime shared:1 - xfs /dev/mapper/vg0-root rw\n", "disk xfs on /dev/mapper/vg0-root"},
			"LVM, a group called live": {"25 1 253:0 / / rw,relatime shared:1 - ext4 /dev/mapper/live-root rw\n", "disk ext4 on /dev/mapper/live-root"},
			"LVM, live beside":         {"25 1 0:30 / / rw - overlay overlay rw,lowerdir=/a,upperdir=/rw/upper\n26 25 253:1 / /mnt rw - ext4 /dev/mapper/live-rw2 rw\n", "unsure overlay that hides where it writes to, beside /mnt, ext4 on /dev/mapper/live-rw2"},
			"btrfs":                    {"25 1 0:30 /@ / rw - btrfs /dev/sda1 rw,subvol=/@\n", "disk btrfs on /dev/sda1"},
			"ZFS":                      {"25 1 0:30 / / rw - zfs rpool/ROOT/debian rw\n", "disk zfs on rpool/ROOT/debian"},
			"an overlay over a disk":   {"25 1 0:30 / / rw - overlay overlay rw,lowerdir=/a,upperdir=/media/disk/upper\n26 25 8:1 / /media/disk rw - ext4 /dev/sda1 rw\n", "disk overlay with /media/disk, ext4 on /dev/sda1"},
			"an overlay without upper": {"25 1 0:30 / / ro - overlay overlay ro,lowerdir=/a:/b\n", "unsure overlay that writes nowhere"},
			// ump's own rescue system hides the folder from its mounts
			"ump's image":             {"image 25 1 0:30 / / rw - overlay overlay rw,lowerdir=/a,upperdir=/rw/upper\n26 25 8:1 / /mnt rw - ext4 /dev/sda1 rw\n", ""},
			"ump's image on a disk":   {"image 25 1 8:1 / / rw - ext4 /dev/sda1 rw\n", "disk ext4 on /dev/sda1"},
			"ump's image over a disk": {"image 25 1 0:30 / / rw - overlay overlay rw,lowerdir=/a,upperdir=/media/disk/upper\n26 25 8:1 / /media/disk rw - ext4 /dev/sda1 rw\n", "disk overlay with /media/disk, ext4 on /dev/sda1"},
			// the installer of a NixOS has the new /nix there, also when it was
			// killed and unmounted nothing
			"ump's image, a NixOS installed": {"image 25 1 0:30 / / rw - overlay overlay rw,lowerdir=/a,upperdir=/rw/upper\n" + newNix, ""},
			"nothing known":                  {"", "unsure no / among its mounts"},
			"NFS":                            {"25 1 0:30 / / rw - nfs 192.0.2.1:/nfsroot rw\n", ""},
			"NFS 4, a disk beside":           {"25 1 0:30 / / rw - nfs4 192.0.2.1:/nfsroot rw\n26 25 8:1 / /mnt rw - ext4 /dev/sda1 rw\n", ""},
			"a rootfs under the disk":        {"1 1 0:2 / / rw - rootfs rootfs rw\n25 1 8:1 / / rw - ext4 /dev/sda1 rw\n", "disk ext4 on /dev/sda1"},

			// the providers' rescue systems, at the first login and with the
			// server's disks mounted
			"Hetzner Cloud":                          {hetznerCloudRescue, ""},
			"Hetzner Cloud, a disk mounted":          {hetznerCloudRescue + "90 31 8:1 / /mnt rw,relatime - ext4 /dev/sda1 rw\n", "unsure overlay that hides where it writes to, beside /mnt, ext4 on /dev/sda1"},
			"Hetzner":                                {hetznerRescue, ""},
			"Hetzner, a RAID mounted":                {hetznerRescue + raidBeside, "unsure overlay that hides where it writes to, beside /mnt, ext4 on /dev/md2"},
			"Hetzner, until 2015":                    {hetznerOldRescue, "unsure aufs on aufs"},
			"OVHcloud, 2013":                         {ovhOldRescue, ""},
			"OVHcloud, 2013, a RAID mounted":         {ovhOldRescue + raidBeside, ""},
			"OVHcloud, rescue-pro":                   {ovhProRescue, "unsure aufs on aufs"},
			"OVHcloud, rescue-customer":              {ovhRescue, ""},
			"OVHcloud, rescue-customer, with a RAID": {ovhRescue + raidBeside, ""},
			"Linode":                                 {linodeRescue, ""},
			"Linode, its medium on a disk":           {strings.Replace(linodeRescue, "11:0 / /run/live/medium ro,noatime - iso9660 /dev/sr0", "8:112 / /run/live/medium ro,noatime - iso9660 /dev/sdh", 1), ""},
			"Linode, a RAID mounted":                 {linodeRescue + raidBeside, ""},

			"a live CD":               {"25 1 0:30 / / rw - overlay overlay rw,lowerdir=/ro,upperdir=/rw/upper\n28 25 8:112 / /cdrom ro - iso9660 /dev/sdh ro\n29 25 11:0 / /media ro - udf /dev/sr0 ro\n", ""},
			"a live system of dracut": {"25 1 253:0 / / rw - ext4 /dev/mapper/live-rw rw\n", "unsure ext4 on /dev/mapper/live-rw"},
			"a squashfs":              {"25 1 7:0 / / ro - squashfs /dev/loop0 ro\n", "unsure squashfs on /dev/loop0"},
			"a memory disk":           {"25 1 1:0 / / rw - ext2 /dev/root rw\n", "unsure ext2 on /dev/root"},
			"a network disk":          {"25 1 43:0 / / rw - ext4 /dev/nbd0 rw\n", "unsure ext4 on /dev/nbd0"},
			"an overlay over a 9p":    {"25 1 0:30 / / rw - overlay overlay rw,lowerdir=/a,upperdir=/host/upper\n26 25 0:31 / /host rw - 9p host rw\n", "unsure overlay that writes to /host, 9p on host"},

			// a server's own system that writes to memory, and reads its
			// disk all the same
			"overlayroot":            {"25 1 0:30 / / rw - overlay overlayroot rw,lowerdir=/media/root-ro,upperdir=/media/root-rw/overlay,workdir=/media/root-rw/overlay-workdir\n26 25 8:1 / /media/root-ro ro - ext4 /dev/sda1 ro\n27 25 0:31 / /media/root-rw rw - tmpfs tmpfs-root rw\n", "disk overlay with /media/root-ro, ext4 on /dev/sda1"},
			"ostree":                 {"25 1 0:30 / / ro - overlay composefs ro,lowerdir+=/run/ostree/.private/cfsroot-lower,datadir+=/sysroot/ostree/repo/objects,redirect_dir=on,metacopy=on\n26 25 8:4 / /sysroot ro - xfs /dev/sda4 rw\n", "disk overlay with /sysroot, xfs on /dev/sda4"},
			"ostree, an older mount": {"25 1 0:30 / / ro - overlay overlay ro,lowerdir=/run/ostree/.private/cfsroot-lower::/sysroot/ostree/repo/objects,redirect_dir=on,metacopy=on\n26 25 8:4 / /sysroot ro - xfs /dev/sda4 rw\n", "disk overlay with /sysroot, xfs on /dev/sda4"},
			"systemd.volatile=yes":   {"25 1 0:30 / / rw - tmpfs tmpfs rw\n26 25 8:1 /usr /usr ro - ext4 /dev/sda1 ro\n", "disk tmpfs with /usr, ext4 on /dev/sda1"},
			"NixOS, / in memory":     {"25 1 0:30 / / rw - tmpfs none rw\n26 25 259:2 /nix /nix rw - ext4 /dev/nvme0n1p2 rw\n", "disk tmpfs with /nix, ext4 on /dev/nvme0n1p2"},
		} {
			refused := c.says != ""
			m := newMachine(t)
			mountinfo, image := strings.CutPrefix(c.mountinfo, "image ")
			m.rescue(proc + mountinfo)
			if image {
				m.write("etc/ump-rescue-version", "v0.0.0-test\n")
			}
			out := m.run(shell, Options{Rescue: true}, nil)
			_, err := Parse(testMarker, out)
			if errors.Is(err, ErrNotInMemory) != refused || !refused && err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if w := writers.FindString(m.called()); refused && w != "" {
				t.Errorf("%s: it called %q", name, w)
			}
			if image {
				continue
			}
			lines := m.probe(shell, "")
			if len(lines) != 5 || lines[0] != iinst.RescueAnswerHead || lines[4] != cmp.Or(c.says, "memory") {
				t.Errorf("%s: the probe says %q", name, lines)
			}
		}
	})
}

// probe runs iinst.RescueProbe on the machine as an SSH server does, with env
// added to its environment, and returns its lines. It finds the programs in
// path; "" is that of this test.
func (m *machine) probe(shell []string, path string, env ...string) []string {
	m.t.Helper()
	args := append(slices.Clone(shell[1:len(shell)-1]), "-c", kernelPaths.ReplaceAllString(iinst.RescueProbe, "${1}"+m.root+"/$2/"))
	cmd := exec.Command(shell[0], args...)
	cmd.Env = append([]string{"PATH=" + cmp.Or(path, os.Getenv("PATH"))}, env...)
	var errs bytes.Buffer
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil || errs.Len() != 0 {
		m.t.Errorf("the probe: %v, %s", err, errs.String())
	}
	return strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
}

// TestProbeVariables: a variable that root sets, in .bashrc or in
// /etc/environment, does not end the probe before it says what / is on.
func TestProbeVariables(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.rescue("25 1 9:2 / / rw - ext4 /dev/md2 rw\n")
		if a := iinst.ParseRescueProbe(strings.Join(m.probe(shell, "", "version=3", "shell=/bin/bash", "image=1"), "\n")); a.Root != iinst.RootDisk || a.On != "ext4 on /dev/md2" {
			t.Errorf("%+v", a)
		}
	})
}

// TestProbeCannotTell: without mountinfo or awk the probe leaves out its last
// line, and nothing else of it fails.
func TestProbeCannotTell(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		os.Remove(m.path("proc/self/mountinfo"))
		if a := iinst.ParseRescueProbe(strings.Join(m.probe(shell, ""), "\n")); a.UID == "" || a.Kernel == "" || a.Root != iinst.RootUnsure || a.On == "" {
			t.Errorf("without mountinfo: %+v", a)
		}
		if ownTools(shell) {
			return // it has an awk of its own
		}
		m.rescue(inMemory)
		if a := iinst.ParseRescueProbe(strings.Join(m.probe(shell, m.path("bin")), "\n")); a.Root != iinst.RootMemory {
			t.Errorf("with awk: %+v", a)
		}
		os.Remove(m.path("bin/awk"))
		if a := iinst.ParseRescueProbe(strings.Join(m.probe(shell, m.path("bin")), "\n")); a.UID == "" || a.Root != iinst.RootUnsure || a.On != "it does not say" {
			t.Errorf("without awk: %+v", a)
		}
	})
}

// TestScriptInstallerRunning: the disks of a server on which ump installs a
// system belong to the installer. / is in memory there as well, so that
// alone does not keep the look away from them.
func TestScriptInstallerRunning(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		for line, refused := range map[string]bool{
			"bash " + iinst.InstallerPath + " --spec " + iinst.SpecPath + " --record /run/ump-install/record": true,
			"bash /run/ump-pxe/install.sh --spec /run/ump-pxe/spec.json":                                      true,
			"less " + iinst.SpecPath: false,
		} {
			m := newMachine(t)
			m.rescue(inMemory)
			if strings.Contains(line, "spec") {
				// ump's own rescue system, where a NixOS is installed
				m.write("etc/ump-rescue-version", "2026.10.12\n")
				m.write("proc/self/mountinfo", inMemory+newNix)
			}
			// the programs that run: the shell of the look, pgrep itself
			// and timeout over it, and that one
			m.program("pgrep", `printf '%s\n' "sh -s" "pgrep $*" "timeout -s KILL 10 pgrep $*" "`+line+`" >"`+m.path("ps")+`"
[ "$1" = -f ] && awk -v p="$2" '$0 ~ p { print NR; f = 1 } END { exit !f }' "`+m.path("ps")+`"`)
			out := m.run(shell, Options{Rescue: true}, nil)
			s, err := Parse(testMarker, out)
			if errors.Is(err, ErrInstallerRunning) != refused || !refused && err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			if w := writers.FindString(m.called()); refused == (w != "") {
				t.Errorf("%s: it called %q", line, w)
			}
			if !refused && s.Word() != HasData {
				t.Errorf("%s: %s", line, s.Word())
			}
			// the system that runs is only read: nobody is in the way there
			m.write("proc/self/mountinfo", "25 1 8:1 / / rw - ext4 /dev/sda1 rw\n")
			if m.look(shell, Options{}); strings.Contains(m.called(), "pgrep") {
				t.Errorf("%s: in the running system it called\n%s", line, m.called())
			}
		}
	})
	// the installation library looks for the same
	if !strings.Contains(install.Survey, " "+iinst.InstallerRunning) {
		t.Errorf("the script does not look for installers by %s", iinst.InstallerRunning)
	}
}

func TestScriptOtherSystem(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.program("uname", "echo FreeBSD")
		out := m.run(shell, Options{}, nil)
		if _, err := Parse(testMarker, out); !errors.Is(err, ErrNotLinux) {
			t.Errorf("%v\n%s", err, out)
		}
	})
}

// TestScriptWithoutTools: a server that has next to nothing installed, and
// the blkid of busybox.
func TestScriptWithoutTools(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		os.Remove(m.path("bin/blkid"))
		s := m.look(shell, Options{})
		if s.Word() != OldSystem || noted(s, NoteTool) == "" {
			t.Errorf("without blkid: %s\n%s", s.Word(), show(s))
		}
		m.program("blkid", `case $1 in -V) echo "BusyBox v1.37"; exit 1 ;; */sda1) echo "$1: LABEL=\"a TYPE=\"swap\"\" UUID=\"aaaaaaaa-0000-4000-8000-000000000002\" TYPE=\"ext4\"" ;; */sdb) echo "$1: TYPE=\"btrfs\"" ;; esac`)
		s = m.look(shell, Options{})
		if x := thingNamed(t, s, "sda1"); x.Holds != "ext4" || id(x.Contents, IDFS) != "aaaaaaaa-0000-4000-8000-000000000002" {
			t.Errorf("with the blkid of busybox the root is %+v", x)
		}
		if x := thingNamed(t, s, "sdb"); x.Holds != "btrfs" || x.Role != RoleData {
			t.Errorf("with the blkid of busybox sdb is %+v", x)
		}
	})
}

// TestScriptNoRoot: a login without root reads what every user can.
func TestScriptNoRoot(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.program("id", "echo 1000")
		for _, p := range []string{"lvs", "vgs", "pvs", "mdadm", "btrfs"} {
			m.program(p, "exit 5")
		}
		s := m.look(shell, Options{})
		if s.Root || s.Word() != NotLooked || len(s.Disks) != 2 || thingNamed(t, s, "sda1").Role != RoleSystem {
			t.Errorf("%s\n%s", s.Word(), show(s))
		}
		if regexp.MustCompile(`(?m)^(blkid|lvs|vgs|pvs|mdadm|btrfs) `).MatchString(m.called()) {
			t.Errorf("without root it called\n%s", m.called())
		}
	})
}

// TestCommand: the command runs the script as root where it can, and as
// the user else, also where sudo is missing, wants a password or reads the
// standard input.
func TestCommand(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		if ownTools(shell) {
			t.Skip("this busybox runs an id of its own")
		}
		for name, c := range map[string]struct{ id, sudo, want string }{
			"root":                     {"echo 0", "echo sudo was asked; exit 1", "as user\n"},
			"no sudo":                  {"echo 1000", "", "as user\n"},
			"sudo asks for a password": {"echo 1000", "cat >/dev/null; exit 1", "as user\n"},
			"sudo works":               {"echo 1000", `[ "$1" = -n ] && shift; if [ "$1" = true ]; then cat >/dev/null; exit; fi; WHO=root; export WHO; exec "$@"`, "as root\n"},
		} {
			m := newMachine(t)
			m.program("id", c.id)
			if c.sudo != "" {
				m.program("sudo", c.sudo)
			}
			cmd := exec.Command(shell[0], append(slices.Clone(shell[1:len(shell)-1]), "-c", Command)...)
			cmd.Env = []string{"PATH=" + m.path("bin")}
			cmd.Stdin = strings.NewReader("echo as ${WHO:-user}\n")
			out, err := cmd.Output()
			if err != nil || string(out) != c.want {
				t.Errorf("%s: %v %q", name, err, out)
			}
		}
	})
}

// TestScriptText: what must not be in the script, whatever it does with it.
func TestScriptText(t *testing.T) {
	// without comments: they may name what is not done
	code := regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAllString(install.Survey, "")
	// a here-document is a file on the server's disk
	for _, never := range []string{"<<", "mkfs", "wipefs", "sgdisk", "sfdisk", "parted", "blkdiscard", " of=", "cryptsetup open", "cryptsetup luks", "luksOpen",
		"zpool import", "vgimport", "pvcreate", "--create", "--zero-superblock", "modprobe", "systemctl", "reboot", "eval ", "vgchange", "fsck"} {
		if strings.Contains(code, never) {
			t.Errorf("the script has %q", never)
		}
	}
	// what starts something is only in the rescue system's part
	start, end := strings.Index(code, "\nbring_up() {"), strings.Index(code, "\nabout() {")
	if start < 0 || end < start {
		t.Fatal("the script has no part of the rescue system")
	}
	part, rest := code[start:end], code[:start]+code[end:]
	for _, only := range []string{"--assemble", "lvchange", "blockdev", "mount -", "echo readonly", "echo inactive", "--stop", "mktemp"} {
		if strings.Contains(rest, only) || !strings.Contains(part, only) {
			t.Errorf("%q is not only in the rescue system's part", only)
		}
	}
	// and that part is only reached in the rescue system
	for _, call := range []string{"bring_up", "put_back", "found_systems"} {
		for _, line := range strings.Split(code, "\n") {
			if !regexp.MustCompile(`\b`+call+`\b`).MatchString(line) || strings.HasPrefix(line, call+"()") {
				continue
			}
			if !strings.Contains(line, "rescue") && !strings.HasPrefix(line, "\t\t") {
				t.Errorf("not only in the rescue system: %s", line)
			}
		}
	}
	if strings.Count(code, " mount -") != 1 || !strings.Contains(code, `mount -t "$2" -o "$o,nodev,nosuid,noexec"`) {
		t.Error("a file system is mounted in another way than the one that is known")
	}
	for _, o := range regexp.MustCompile(`\bo=([a-z][^ ;]*)`).FindAllStringSubmatch(code, -1) {
		if o[1] != "ro" && !strings.HasPrefix(o[1], "ro,") {
			t.Errorf("mounted with %s", o[1])
		}
	}
	if !regexp.MustCompile(`(?m)^export .*\bBLKID_FILE=/dev/null\b`).MatchString(code) {
		t.Error("libblkid may write its cache")
	}
	if !strings.HasSuffix(install.Survey, "\nmain; exit\n") {
		t.Error("the script does not start in its last line")
	}
}

// TestKnownFolders: the script measures the folders that the package knows.
func TestKnownFolders(t *testing.T) {
	_, after, _ := strings.Cut(install.Survey, "\nknown='")
	known, after, _ := strings.Cut(after, "'\nfor k in ")
	under, _, ok := strings.Cut(after, "; do")
	if !ok {
		t.Fatal("the list is not where it was")
	}
	got := strings.Fields(known)
	for _, k := range strings.Fields(strings.ReplaceAll(under, "\\\n", " ")) {
		got = append(got, "/var/lib/"+k)
	}
	if !slices.Equal(got, KnownFolders()) {
		t.Errorf("the script has\n%v\nnot\n%v", got, KnownFolders())
	}
}

func TestFirstLine(t *testing.T) {
	for want, o := range map[string]Options{
		"mode=running; folders=0; limit=60":  {},
		"mode=rescue; folders=0; limit=180":  {Rescue: true},
		"mode=running; folders=1; limit=5":   {Folders: true, Limit: 5 * time.Second},
		"mode=running; folders=0; limit=1":   {Limit: time.Millisecond},
		"mode=rescue; folders=1; limit=3600": {Rescue: true, Folders: true, Limit: time.Hour},
		"mode=disks; folders=0; limit=60":    {Rescue: true, Folders: true, DisksOnly: true},
	} {
		m := NewMarker()
		if line, _, _ := strings.Cut(Script(m, o), "\n"); line != "m="+m+"; "+want {
			t.Errorf("the first line is %q, not %q", line, want)
		}
	}
	if a, b := NewMarker(), NewMarker(); a == b || len(a) != 32 {
		t.Errorf("the markers are %s and %s", a, b)
	}
	if Script("x; reboot", Options{}) != "" {
		t.Error("a script with a marker that is none")
	}
}
