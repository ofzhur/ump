// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	iinst "github.com/ofzhur/ump/internal/install"
)

// The script of a wipe (internal/install's WipeScript) on the disks of the
// lab, which are files: what it does with a disk from which a system starts.
// What it does with the others is in internal/install.

// wipeTools gives the lab what a wipe asks for, and udev: when a program closes
// a disk that it had open for writing, udev reads the table again, unless
// somebody has locked the disk. Then the kernel shows the partitions of its
// table, which it does not while the disk is half of an array, and an array is
// there again, from what is still on the disks. A volume group on it (group)
// keeps the array for a while: systemd starts it some time after udev has
// settled, when the script has just stopped all there are.
func (l *lab) wipeTools() {
	l.t.Helper()
	l.link("head")
	l.tool("lsblk", `for a; do case $a in PATH*|MAJ*|SIZE|MODEL|SERIAL) cols=$a ;; *) dev=$a ;; esac; done
name=${dev##*/}
case $cols in
PATH,TYPE,RO,TRAN) for x in "$M"/dev/sd*; do echo "$x disk 0 sata"; done ;;
SIZE) echo "$(($(cat "$M/sys/class/block/$name/size") * 512))" ;;
PATH,TYPE) [ ! -e "$M/shown" ] || while read -r n _; do echo "$dev$n part"; done <"$M/parts.$name" ;;
esac`)
	l.tool("findmnt", `case "$*" in *SOURCE,FSTYPE*) echo "overlay overlay" ;; esac`)
	l.write("locked", `# locked DISK: whether somebody has locked it
locked() { [ -e "$M/bin/flock" ] && ! "$M/bin/flock" -n 9 9<"$1"; }
`)
	l.tool("udevadm", `echo "$*" >>"$M/settled"
[ -e "$M/written" ] || exit 0
rm "$M/written"
: >"$M/shown"
. "$M/array"`)
	// (the kernel shows an array with each disk that it has)
	l.write("array", `for x in "$M"/dev/sd*; do mkdir -p "$M/sys/class/block/${x##*/}/holders/md1"; done
`)
	l.tool("mdadm", `n=$(cat "$M/group" 2>/dev/null)
if [ -e "$M/sys/class/block/sda/holders/md1" ] && [ "${n:-0}" -gt 0 ]; then echo $((n - 1)) >"$M/group"; echo "mdadm: Cannot get exclusive access to /dev/md1" >&2; exit 1; fi
rm -rf "$M"/sys/class/block/sd*/holders`)
	l.tool("dd", `if=- of=- bs=512 count=0 seek=0
for a; do case $a in if=*) if=${a#if=} ;; of=*) of=${a#of=} ;; count=*) count=${a#count=} ;; seek=*) seek=${a#seek=} ;; conv=*) conv=${a#conv=} ;; bs=*) bs=${a#bs=} ;; esac; done
case $if in "$M"/dev/*) exec "$DD" "$@" ;; esac
[ "$conv" = notrunc,fsync ] || echo "not written through to the disk: $*" >>"$M/wrong"
n=${of##*/}
. "$M/count"
[ ! -e "$M/unwritten.$n" ] || { echo "dd: error writing '$of': Input/output error" >&2; echo "0+0 records out" >&2; exit 1; }
echo "$n $((seek * bs)) $((count * bs))" >>"$M/writes"
if [ "$(cat "$M/half" 2>/dev/null)" = 1 ] && [ -e "$M/seen/$stop" ]; then count=$((count / 2)); fi
"$DD" if=/dev/zero of="$of" bs=$bs seek=$seek count=$count conv=notrunc 2>/dev/null
. "$M/locked"
locked "$of" || : >"$M/written"
`+labStop)
	// a signature is at the beginning of a partition; that of a table is at the
	// beginning of the disk and at its end
	l.tool("wipefs", `[ "$1" = -af ] || exit 0
[ ! -e "$M/sys/class/block/sda/holders/md1" ] || echo "$2 is wiped while an array is open on it" >>"$M/wrong"
# (an array starts when udev may look at any of its disks)
. "$M/locked"
for x in "$M"/dev/sd*; do [ ! -e "$M/bin/flock" ] || locked "$x" || echo "$2 is wiped while $x is not locked" >>"$M/wrong"; done
n=${2##*/} d=${2%%[0-9]}
. "$M/count"
echo "$n" >>"$M/wiped"
if [ "$d" = "$2" ]; then
	"$DD" if=/dev/zero of="$d" bs=512 count=34 conv=notrunc 2>/dev/null
	"$DD" if=/dev/zero of="$d" bs=512 seek=$(($(cat "$M/sys/class/block/$n/size") - 33)) count=33 conv=notrunc 2>/dev/null
else
	while read -r part from; do
		[ "$part" != "${n#"${d##*/}"}" ] || "$DD" if=/dev/zero of="$d" bs=512 seek="$from" count=8 conv=notrunc 2>/dev/null
	done <"$M/parts.${d##*/}"
fi
`+labStop)
	l.tool("blkdiscard", `n=${1##*/}
[ ! -e "$M/sys/class/block/sda/holders/md1" ] || { echo "blkdiscard: cannot open $1: Device or resource busy" >&2; exit 1; }
. "$M/count"
"$DD" if=/dev/zero of="$1" bs=1048576 count=$(($(cat "$M/sys/class/block/$n/size") / 2048)) conv=notrunc 2>/dev/null
`+labStop)
	os.Symlink("class/block", l.path("sys/block"))
}

// wipe runs the script to its end, or until it is cut off. It gives what the
// script says, with the disks in /dev, and its exit status.
func (l *lab) wipe() (out, errs string, status int) {
	l.t.Helper()
	cmd := exec.Command(l.path("bin/setsid"), append(slices.Clone(l.shell), "-s")...)
	cmd.Dir, cmd.Env = l.root, []string{"PATH=" + l.path("bin")}
	cmd.Stdin = strings.NewReader(iinst.WipeScript(l.path("sys")))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		l.t.Fatal(err)
	}
	if wrong, err := os.ReadFile(l.path("wrong")); err == nil {
		l.t.Errorf("%s", wrong)
		os.Remove(l.path("wrong"))
	}
	dev := strings.NewReplacer(l.path("dev")+"/", "/dev/")
	return dev.Replace(stdout.String()), dev.Replace(stderr.String()), cmd.ProcessState.ExitCode()
}

// TestWipeStarters: a wipe of disks from which a Talos starts that is cut off
// at any write, or in the middle of it, leaves a system that is whole, with its
// configuration, or one that starts from no disk.
func TestWipeStarters(t *testing.T) {
	const size = 64 * labMiB
	// what starts a Talos that lies at byte from, in the order in which it goes:
	// EFI, BIOS, BOOT
	talos := func(from int64) [][2]int64 {
		return [][2]int64{{from + 6*labMiB, labMiB}, {from + 9*labMiB, labMiB / 2}, {from + labMiB, labMiB}}
	}
	mirror := func(l *lab, d *labDisk) []labPart {
		l.table(d, 512, 0, size-2*labMiB, labTalos(size-2*labMiB)...)
		return labTalos(size - 2*labMiB)
	}
	for name, c := range map[string]struct {
		disks int
		// the kernel shows the partitions from the beginning
		shown bool
		// what else there is to this rescue system
		has   string
		parts func(l *lab, d *labDisk) []labPart
		want  [][2]int64
	}{
		"one disk": {1, true, "", func(l *lab, d *labDisk) []labPart {
			l.table(d, 512, 0, size, labTalos(size)...)
			return labTalos(size)
		}, talos(0)},
		"a mirror":                  {2, false, "", mirror, talos(0)},
		"a mirror, and no flock":    {2, false, "no flock", mirror, talos(0)},
		"a mirror that just starts": {2, false, "starts", mirror, talos(0)},
		"a mirror over partitions": {2, true, "", func(l *lab, d *labDisk) []labPart {
			parts := []labPart{{labEFI, "esp", labMiB, 4 * labMiB}, {labRAID, "raid", 5 * labMiB, size - 6*labMiB}}
			l.table(d, 512, 0, size, parts...)
			l.table(d, 512, 5*labMiB, size-7*labMiB, labTalos(size-7*labMiB)...)
			return parts
		}, append([][2]int64{{labMiB, labMiB}}, talos(5*labMiB)...)},
		"sectors of 4 KiB": {1, true, "", func(l *lab, d *labDisk) []labPart {
			l.table(d, 4096, 0, size, labTalos(size)...)
			return labTalos(size)
		}, talos(0)},
	} {
		// make is a lab with these disks, and what was on them
		make := func(t *testing.T, shell []string) (*lab, [][]byte) {
			a, b := two()
			l := newLab(t, shell, []*labDisk{a, b}[:c.disks]...)
			l.wipeTools()
			for _, d := range l.disks {
				var list strings.Builder
				for i, p := range c.parts(l, d) {
					fmt.Fprintln(&list, i+1, p.at/512)
				}
				l.write("parts."+d.name, list.String())
			}
			if c.shown {
				l.write("shown", "")
			}
			l.write("group", "2")
			switch c.has {
			case "no flock":
				os.Remove(l.path("bin/flock"))
			case "starts":
				for _, d := range l.disks {
					os.MkdirAll(l.path("sys/class/block/"+d.name+"/holders/md1"), 0o755)
				}
			}
			return l, l.all()
		}
		writes := 0
		for shell, cmd := range eraseShells(t) {
			l, _ := make(t, cmd)
			out, errs, status := l.wipe()
			disks, err := iinst.ParseWipe(out)
			if status != 0 || err != nil || len(disks) != c.disks || errs != "" || disks[0].Discard != iinst.DiscardDone {
				t.Fatalf("%s in %s: %d %v\n%s%s", name, shell, status, err, out, errs)
			}
			var want []string
			for _, d := range l.disks {
				for _, p := range c.want {
					want = append(want, fmt.Sprint(d.name, " ", p[0], " ", p[1]))
				}
			}
			if got, _ := os.ReadFile(l.path("writes")); string(got) != strings.Join(want, "\n")+"\n" {
				t.Errorf("%s in %s: zeros go to\n%snot\n%s", name, shell, got, strings.Join(want, "\n"))
			}
			// every partition that the kernel shows by then is wiped, then its disk
			want = nil
			for _, d := range l.disks {
				for i := range c.parts(l, d) {
					if c.shown || c.has == "no flock" {
						want = append(want, d.name+strconv.Itoa(i+1))
					}
				}
				want = append(want, d.name)
			}
			if got, _ := os.ReadFile(l.path("wiped")); string(got) != strings.Join(want, "\n")+"\n" {
				t.Errorf("%s in %s: wiped are\n%snot\n%s", name, shell, got, strings.Join(want, "\n"))
			}
			writes = l.written()
		}
		for n := 1; n <= writes; n++ {
			for _, half := range []bool{false, true} {
				// (a program takes long to start elsewhere. The rest has no halves)
				if runtime.GOOS != "linux" && n%5 != 1 || half && n > len(c.want)*c.disks {
					continue
				}
				t.Run(fmt.Sprintf("%s/%d/%v", name, n, half), func(t *testing.T) {
					t.Parallel()
					l, before := make(t, oneShell(t))
					l.write("stop-at", strconv.Itoa(n))
					if half {
						l.write("half", "1")
					}
					if out, errs, status := l.wipe(); status == 0 || l.written() != n {
						t.Fatalf("it is not cut off at write %d: %d, %d writes\n%s%s", n, status, l.written(), out, errs)
					}
					starts, touched := "", ""
					for i, now := range l.all() {
						for _, p := range c.want {
							if bytes.HasPrefix(now[p[0]:], []byte(labSecret)) {
								starts = fmt.Sprintf("%s at byte %d", l.disks[i].name, p[0])
							}
							copy(now[p[0]:p[0]+p[1]], before[i][p[0]:])
						}
						for at := range now {
							if now[at] != before[i][at] {
								touched = fmt.Sprintf("byte %d of %s", at, l.disks[i].name)
								break
							}
						}
					}
					if starts != "" && touched != "" {
						t.Errorf("the old system starts from %s, and is not whole: %s was written to", starts, touched)
					}
				})
			}
		}
	}
}

// TestWipeWaitsForALock: what udev is at with a disk comes to its end first. A
// disk that somebody keeps locked, and one that does not open, are wiped all
// the same, in every shell, and what came back is released once more.
func TestWipeWaitsForALock(t *testing.T) {
	for shell, cmd := range eraseShells(t) {
		for name, c := range map[string]struct {
			// how often the lock is not free, and how often the wipe waits
			taken, waits int
			settled      bool
		}{
			"for a moment":  {3, 3, false},
			"for ever":      {1000, 30, true},
			"does not open": {0, 0, true},
		} {
			t.Run(shell+"/"+name, func(t *testing.T) {
				t.Parallel()
				a, b := two()
				l := newLab(t, cmd, a, b)
				l.wipeTools()
				for _, d := range l.disks {
					l.table(d, 512, 0, d.size, labTalos(d.size)...)
					l.write("parts."+d.name, "1 2048\n")
				}
				l.write("shown", "")
				os.Rename(l.path("bin/flock"), l.path("bin/flock.true"))
				l.write("taken", strconv.Itoa(c.taken))
				l.tool("flock", `n=$(cat "$M/taken")
[ "$n" = 0 ] || { echo $((n - 1)) >"$M/taken"; exit 1; }
exec "$M/bin/flock.true" "$@"`)
				if name == "does not open" {
					if os.Geteuid() == 0 {
						t.Skip("root opens everything")
					}
					os.Chmod(l.path("dev/sda"), 0)
				}
				out, errs, status := l.wipe()
				disks, err := iinst.ParseWipe(out)
				if status != 0 || err != nil || len(disks) != 2 || errs != "" {
					t.Errorf("%d %v\n%s%s", status, err, out, errs)
				}
				waits, _ := os.ReadFile(l.path("sleeps"))
				_, err = os.Stat(l.path("settled"))
				if n := bytes.Count(waits, []byte("\n")); n != c.waits || (err == nil) != c.settled {
					t.Errorf("it waited %d times, and released again: %v", n, err == nil)
				}
				if got, _ := os.ReadFile(l.path("wiped")); !strings.HasSuffix(string(got), "sda\nsdb1\nsdb\n") {
					t.Errorf("wiped are\n%s", got)
				}
			})
		}
	}
}

// TestWipeTakesNoZeros: a place of the old system that cannot be overwritten is
// named, and keeps nothing else from being wiped.
func TestWipeTakesNoZeros(t *testing.T) {
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	l.wipeTools()
	for _, d := range l.disks {
		l.table(d, 512, 0, d.size, labTalos(d.size)...)
		l.write("parts."+d.name, "1 2048\n")
	}
	l.write("shown", "")
	l.write("unwritten.sda", "")
	out, errs, status := l.wipe()
	disks, err := iinst.ParseWipe(out)
	if status != 0 || err != nil || len(disks) != 2 {
		t.Errorf("%d %v\n%s", status, err, out)
	}
	var want strings.Builder
	for _, at := range []int{6 * labMiB, 9 * labMiB, labMiB} {
		fmt.Fprintf(&want, "ump-wipe: /dev/sda takes no zeros at byte %d, where the old system starts: dd: error writing '/dev/sda': Input/output error\n", at)
	}
	if errs != want.String() {
		t.Errorf("it says\n%snot\n%s", errs, want.String())
	}
	if got, _ := os.ReadFile(l.path("writes")); strings.Count(string(got), "sdb ") != 3 {
		t.Errorf("zeros go to\n%s", got)
	}
	if got, _ := os.ReadFile(l.path("wiped")); string(got) != "sda1\nsda\nsdb1\nsdb\n" {
		t.Errorf("wiped are\n%s", got)
	}
}
