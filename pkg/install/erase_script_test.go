// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// The script of an erase (install/erase.sh) runs here in the shells there
// are, sent by Erase itself over the fake machine's SSH, on disks that are
// files: they, /sys, /proc and /run are below a folder of the test, and PATH
// has nothing but stand-ins for what writes to a disk and links to harmless
// programs. images/test-erase.sh runs it on true devices.

const (
	labMiB = 1 << 20
	// labSecret is on every disk of a test before the erase.
	labSecret = "planted-Talos-Secret-0815"
)

// lab is a server whose rescue system runs the script.
type lab struct {
	t     *testing.T
	root  string
	shell []string
	r     *rig
	cp    Checkpoint
	disks []*labDisk
	// saved is what Save was called with, saves how often
	saved string
	saves int
	// lost says that a record was lost on the way
	lost bool
	// save, when set, is asked before a record is kept, before before the
	// script runs, with what it is asked for
	save   func(record string) error
	before func(op string)
	// short lets the script wait less long for what hangs
	short bool
}

// labDisk is a disk of the lab: a file with a GPT, two small partitions and
// a large one, and secrets in them.
type labDisk struct {
	name, serial, table string
	naa                 string // its WWID
	size                int64
	discard             bool
	number              int // of the kernel's
}

// eraseShells are the shells that the script has to run in.
func eraseShells(t *testing.T) map[string][]string {
	t.Helper()
	shells := map[string][]string{}
	for name, cmd := range map[string][]string{"dash": {"dash"}, "bash": {"bash", "--posix"}, "busybox": {"busybox", "ash"}} {
		path, err := exec.LookPath(cmd[0])
		if err != nil {
			continue
		}
		cmd[0] = path
		// (Debian's busybox has a dd and a flock of its own, which would not
		// ask the stand-ins; images/test-erase.sh has it with true devices)
		if name == "busybox" && (&exec.Cmd{Path: path, Args: []string{"busybox", "ash", "-c", "command -v dd"}, Env: []string{"PATH=/nonexistent"}}).Run() == nil {
			continue
		}
		shells[name] = cmd
	}
	if len(shells) == 0 {
		t.Skip("no shell")
	}
	return shells
}

// oneShell is the shell of the tests that do not depend on it.
func oneShell(t *testing.T) []string {
	shells := eraseShells(t)
	for _, name := range []string{"dash", "bash", "busybox"} {
		if s := shells[name]; s != nil {
			return s
		}
	}
	return nil
}

func newLab(t *testing.T, shell []string, disks ...*labDisk) *lab {
	t.Helper()
	l := &lab{t: t, root: filepath.Join(t.TempDir(), "lab"), shell: shell, disks: disks}
	l.write("proc/self/mountinfo", "22 1 0:5 / / rw - rootfs rootfs rw\n")
	l.write("proc/swaps", "Filename\tType\tSize\tUsed\tPriority\n")
	l.write("proc/uptime", "100.25 50.00\n")
	for _, d := range []string{"run", "bin", "sys/class/block", "seen"} {
		os.MkdirAll(l.path(d), 0o755)
	}
	for _, name := range []string{"awk", "cat", "mkdir", "mv", "od", "readlink", "rm", "sort", "tr", "wc", "sed", "tail", "ls", "gzip"} {
		l.link(name)
	}
	// (a second of the script is a moment here)
	l.tool("sleep", `echo $PPID >>"$M/sleeps"; exec `+l.look("sleep")+` 0.05`)
	l.tool("sh", `exec '`+strings.Join(shell, "' '")+`' "$@"`)
	l.tool("id", `echo 0`)
	l.lockTools()
	l.tool("dd", labDD)
	l.tool("blkdiscard", `p=
while [ $# -gt 1 ]; do case $1 in -o) o=$2 ;; -l) l=$2 ;; -p) p=$2 ;; esac; shift 2; done
n=${1##*/}
[ -z "$p" ] || [ ! -e "$M/no-steps" ] || { echo "blkdiscard: invalid option -- 'p'" >&2; exit 1; }
. "$M/count"
echo "$n ${p:--} $o $l" >>"$M/discards"
[ -z "$stop" ] || [ ! -e "$M/seen/$stop" ] || [ "$(cat "$M/half" 2>/dev/null)" != 1 ] || l=$((l / 2))
mode=$(cat "$M/mode.$n")
# (a virtual disk, which leaves its blocks where the requests of the kernel do
# not begin and end: in steps they do)
if [ "$mode" = blocks ]; then if [ -n "$p" ]; then mode=true; else mode=spares; fi; fi
# (one that keeps it in a memory that goes with the power, until a flush)
[ "$mode" != forgets ] || [ -e "$M/volatile.$n" ] || cat "$1" >"$M/volatile.$n"
[ "$mode" != spares ] || while read -r x c; do "$DD" if="$1" of="$M/spared.$x" bs=4096 count=$c skip=$x 2>/dev/null; done <"$M/spares.$n"
case $mode in
lies) ;;
fails) echo "blkdiscard: $1: BLKDISCARD ioctl failed: Operation not supported" >&2; exit 1 ;;
leaves) "$DD" if=/dev/zero of="$1" bs=4096 count=$((l / 8192)) seek=$((o / 4096)) conv=notrunc 2>/dev/null ;;
*) "$DD" if=/dev/zero of="$1" bs=4096 count=$((l / 4096)) seek=$((o / 4096)) conv=notrunc 2>/dev/null ;;
esac
[ "$mode" != spares ] || while read -r x c; do "$DD" if="$M/spared.$x" of="$1" bs=4096 seek=$x conv=notrunc 2>/dev/null; done <"$M/spares.$n"
`+labStop)
	// the kernel reads the table again: of an empty one no partition is left
	l.tool("blockdev", `[ "$1" = --rereadpt ] || exit 0
while [ -e "$M/silent.${2##*/}" ]; do "$SLEEP" 0.05; done
[ ! -e "$M/busy.${2##*/}" ] || { echo "blockdev: ioctl error on $2: Device or resource busy" >&2; exit 1; }
[ "$("$DD" if="$2" bs=1024 count=1 2>/dev/null | tr -d '\000' | wc -c)" -gt 0 ] || rm -rf "$M/sys/class/block/${2##*/}/${2##*/}"?* "$M/sys/class/block/${2##*/}"[0-9]`)
	l.write("count", `c=1
# (not mkdir: that of uutils tells two at once that each of them made it)
set -C
while ! { echo "${0##*/} $n" >"$M/seen/$c"; } 2>/dev/null; do c=$((c + 1)); done
set +C
stop=$(cat "$M/stop-at" 2>/dev/null)
`)
	for i, d := range disks {
		l.disk(d, i)
	}
	l.r = newRig(t, installtest.Options{Exec: l.exec})
	l.see()
	l.cp = l.r.enter()
	t.Cleanup(func() {
		// what a test left running
		if pid, err := os.ReadFile(l.path("run/ump-erase/pid")); err == nil {
			exec.Command("/bin/kill", "-KILL", "--", "-"+strings.TrimSpace(string(pid))).Run()
		}
		pids, _ := os.ReadFile(l.path("hanging"))
		for _, pid := range strings.Fields(string(pids)) {
			exec.Command("/bin/kill", "-KILL", pid).Run()
		}
		if wrong, err := os.ReadFile(l.path("wrong")); err == nil {
			t.Errorf("dd was asked to do what proves nothing:\n%s", wrong)
		}
	})
	return l
}

// labHangs is for a tool that never comes back.
const labHangs = `echo $$ >>"$M/hanging"; exec "$SLEEP" 1000`

// labDD does what the script asks of dd with a dd that knows no flags, and
// counts what it writes: number stop-at is the last one, or half of it, and
// takes the whole erase with it. A disk hangs, cannot be read (unread), has a
// part that cannot be read before it is written to (unreadable), takes no
// write in a part of it (unwritten), or says that it took one and keeps what
// it had there (keeps); a part is its first byte and the one after its last. It
// notes when a write begins and ends, which on a disk may take a while (late)
// or have no end (stuck, in a part or anywhere), and what is read in large
// pieces, which may take a while too (slow-read). Where the script wants to hear
// of the first MiB that is not empty (sparse), it says so as the dd of GNU does;
// that of busybox does not know how (no-sparse).
const labDD = `if=- of=- bs=512 count=0 skip=0 seek=0
for a; do case $a in if=*) if=${a#if=} ;; of=*) of=${a#of=} ;; count=*) count=${a#count=} ;; skip=*) skip=${a#skip=} ;; seek=*) seek=${a#seek=} ;; iflag=*) iflag=${a#iflag=} ;; oflag=*) oflag=${a#oflag=} ;; conv=*) conv=${a#conv=} ;; bs=*) bs=${a#bs=} ;; esac; done
case $if in "$M"/dev/*)
	n=${if##*/}
	case ,$iflag, in *,direct,*) ;; *) echo "read from the memory of the kernel: $*" >>"$M/wrong" ;; esac
	[ ! -e "$M/hangs.$n" ] || { ` + labHangs + `; }
	[ ! -e "$M/unread.$n" ] || { echo "dd: error reading '$if': Input/output error" >&2; exit 1; }
	[ ! -e "$M/old-dd" ] || case $iflag in *skip_bytes*) echo "dd: invalid input flag: 'skip_bytes'" >&2; exit 1 ;; esac
	case $iflag in *count_bytes*) ;; *) count=$bs ;; esac
	if [ "$count" -ge 8388608 ]; then
		echo "$skip $count" >>"$M/read.$n"
		[ ! -e "$M/slow-read" ] || "$SLEEP" "$(cat "$M/slow-read")"
	fi
	case $conv in *sparse*) ;; *)
		if [ -e "$M/unreadable.$n" ] && read -r from to <"$M/unreadable.$n" && [ "$skip" -lt "$to" ] && [ $((skip + count)) -gt "$from" ]; then echo "dd: error reading '$if': Input/output error" >&2; exit 1; fi
		exec "$DD" if="$if" bs=512 skip=$((skip / 512)) count=$((count / 512)) 2>/dev/null ;;
	esac ;;
esac
case $conv in *sparse*)
	[ ! -e "$M/no-sparse" ] || { echo "dd: invalid argument 'sparse' to 'conv'" >&2; exit 1; }
	case $if in
	/dev/zero) good=$((count * 1048576)) count=$good ;;
	/dev/urandom) good=0 ;;
	*)
		good=$count
		x=$("$DD" if="$if" bs=512 skip=$((skip / 512)) count=$((count / 512)) 2>/dev/null | "$CMP" - /dev/zero 2>&1 | sed -n 's/.*differ: [a-z]* \([0-9]*\),.*/\1/p')
		[ -z "$x" ] || good=$(((x - 1) / 1048576 * 1048576))
		if [ -e "$M/unreadable.$n" ] && read -r from to <"$M/unreadable.$n" && [ "$skip" -lt "$to" ] && [ $((skip + good)) -gt "$from" ]; then good=$(((from - skip) / 1048576 * 1048576)); [ $good -gt 0 ] || good=0; fi ;;
	esac
	echo "$good bytes copied, 1 s" >&2
	[ "$good" = "$count" ]
	exit ;;
esac
n=${of##*/}
case ,$conv, in *,fsync,*) ;; *) echo "written and not flushed: $*" >>"$M/wrong" ;; esac
[ "$if" != /dev/null ] || { rm -f "$M/volatile.$n"; exit 0; }
case ,$oflag, in *,direct,*) ;; *) echo "written to the memory of the kernel: $*" >>"$M/wrong" ;; esac
. "$M/count"
echo "begins $n $seek $count" >>"$M/writes"
[ ! -e "$M/late.$n" ] || "$SLEEP" 0.3
# touches FILE: whether this write touches the part that a file names
touches() { [ -e "$1" ] && read -r from to <"$1" && [ "$seek" -lt "$to" ] && [ $((seek + count)) -gt "$from" ]; }
if touches "$M/stuck.$n" || { [ -e "$M/stuck.$n" ] && [ ! -s "$M/stuck.$n" ]; }; then ` + labHangs + `; fi
if touches "$M/unwritten.$n"; then echo "dd: error writing '$of': Input/output error" >&2; exit 1; fi
if [ "$(cat "$M/half" 2>/dev/null)" = 1 ] && [ -n "$stop" ] && [ -e "$M/seen/$stop" ]; then count=$((count / 1024 * 512)); fi
b=512
for x in 1048576 65536 4096; do if [ $((seek % x)) = 0 ] && [ $((count % x)) = 0 ]; then b=$x; break; fi; done
kept=
! touches "$M/keeps.$n" || { kept=$((from / 512)); "$DD" if="$of" of="$M/kept.$n" bs=512 skip=$kept count=$(((to - from) / 512)) 2>/dev/null; }
"$DD" if=/dev/zero of="$of" bs=$b seek=$((seek / b)) count=$((count / b)) conv=notrunc 2>/dev/null
[ -z "$kept" ] || "$DD" if="$M/kept.$n" of="$of" bs=512 seek=$kept conv=notrunc 2>/dev/null
rm -f "$M/volatile.$n"
! touches "$M/unreadable.$n" || [ -e "$M/stays.$n" ] || rm "$M/unreadable.$n"
echo "ended $n $seek $count" >>"$M/writes"
` + labStop

// labStop is after a write: the last one that there is to be ends the erase.
const labStop = `[ -z "$stop" ] || [ ! -e "$M/seen/$stop" ] || kill -KILL 0
[ ! -e "$M/slow" ] || "$SLEEP" "$(cat "$M/slow")"
exit 0`

func (l *lab) path(name string) string { return filepath.Join(l.root, filepath.FromSlash(name)) }

func (l *lab) write(name, text string) {
	l.t.Helper()
	os.MkdirAll(filepath.Dir(l.path(name)), 0o755)
	if err := os.WriteFile(l.path(name), []byte(text), 0o644); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) look(name string) string {
	l.t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		l.t.Skip(name, "is not installed")
	}
	return path
}

func (l *lab) link(name string) {
	l.t.Helper()
	if err := os.Symlink(l.look(name), l.path("bin/"+name)); err != nil {
		l.t.Fatal(err)
	}
}

// tool is a stand-in; $M is the lab's folder.
func (l *lab) tool(name, text string) {
	l.t.Helper()
	l.write("bin/"+name, "#!/bin/sh\nM='"+l.root+"' DD='"+l.look("dd")+"' CMP='"+l.look("cmp")+"' SLEEP='"+l.look("sleep")+"'\n"+text+"\n")
	os.Chmod(l.path("bin/"+name), 0o755)
}

// lockTools gives the lab flock and setsid: those of util-linux, or perl's
// where there are none.
func (l *lab) lockTools() {
	if _, err := exec.LookPath("flock"); err == nil && runtime.GOOS == "linux" {
		l.link("flock")
		l.link("setsid")
		return
	}
	perl := l.look("perl")
	l.tool("flock", `mode=2 wait=-1
while [ $# -gt 1 ]; do case $1 in -n) wait=0 ;; -s) mode=1 ;; -u) mode=8 ;; -w) wait=$2; shift ;; esac; shift; done
exec '`+perl+`' -e 'open(F, ">&=", $ARGV[0]) or open(F, "<&=", $ARGV[0]) or exit 66; exit !flock(F, $ARGV[1]) if $ARGV[2] < 0; for (0 .. $ARGV[2] * 20) { exit 0 if flock(F, $ARGV[1] | 4); select(undef, undef, undef, 0.05) if $ARGV[2] > 0 } exit 1' "$1" $mode $wait`)
	l.tool("setsid", `exec '`+perl+`' -MPOSIX -e 'setsid(); exec @ARGV' "$@"`)
}

// disk makes a disk with its partitions: sizes are small, the forms are true.
func (l *lab) disk(d *labDisk, n int) {
	l.t.Helper()
	d.size = max(d.size, 64*labMiB)
	d.number = 16 * n
	d.table = fmt.Sprintf("0c3b1d5e-6f70-4812-93a4-b5c6d7e8f9%02x", n)
	at := "sys/class/block/" + d.name + "/"
	l.write(at+"size", strconv.FormatInt(d.size/512, 10)+"\n")
	l.write(at+"dev", fmt.Sprintf("8:%d\n", d.number))
	l.write(at+"device/serial", "  "+d.serial+"  \n")
	if d.naa != "" {
		// as SCSI has it: the length of the serial number stands before it, a
		// letter here, and udev writes the WWID in its own way
		os.Remove(l.path(at + "device/serial"))
		l.write(at+"device/wwid", "naa."+d.naa+"\n")
		l.write(at+"device/vpd_pg80", "\x00\x80\x00A"+d.serial)
		l.write(fmt.Sprintf("run/udev/data/b8:%d", d.number), "E:ID_SERIAL=3"+d.naa+"\nE:ID_SERIAL_SHORT="+d.naa+"\nE:ID_WWN_WITH_EXTENSION=0x"+d.naa+"\n")
	}
	discard := "0\n"
	if d.discard {
		discard = "2147450880\n"
	}
	l.write(at+"queue/discard_max_bytes", discard)
	l.write(at+"queue/logical_block_size", "512\n")
	l.write("mode."+d.name, "true\n")
	l.partitions(d)
	l.write("dev/"+d.name, "")
	if err := os.Truncate(l.path("dev/"+d.name), d.size); err != nil {
		l.t.Fatal(err)
	}
	l.fill(d)
}

// partitions are those that the kernel has of a disk: 1 MiB, 3 MiB, and the
// rest without the last MiB.
func (l *lab) partitions(d *labDisk) {
	for i, p := range [][2]int64{{2048, 2048}, {4096, 6144}, {10240, d.size/512 - 10240 - 2048}} {
		name := fmt.Sprintf("%s%d", d.name, i+1)
		at := "sys/class/block/" + d.name + "/" + name + "/"
		l.write(at+"partition", strconv.Itoa(i+1)+"\n")
		l.write(at+"start", strconv.FormatInt(p[0], 10)+"\n")
		l.write(at+"size", strconv.FormatInt(p[1], 10)+"\n")
		l.write(at+"dev", fmt.Sprintf("8:%d\n", d.number+i+1))
		os.Remove(l.path("sys/class/block/" + name))
		if err := os.Symlink(d.name+"/"+name, l.path("sys/class/block/"+name)); err != nil {
			l.t.Fatal(err)
		}
	}
}

// fill writes the table and the secrets.
func (l *lab) fill(d *labDisk) {
	head := make([]byte, 1024)
	head[510], head[511] = 0x55, 0xaa
	copy(head[512:], "EFI PART")
	guid, _ := parseGUID(d.table)
	copy(head[568:], guid)
	l.put(d, 0, head)
	l.put(d, d.size-512, head[512:])
	for _, at := range []int64{labMiB, labMiB + 4096, 2*labMiB + 8192, 5*labMiB - 100, 5 * labMiB, 5*labMiB + 70000, d.size / 3, d.size/2 + 12345, d.size - labMiB - 4096} {
		l.put(d, at, []byte(labSecret))
	}
}

// labPart is a partition in a table that a test makes, in bytes: its type, as
// parseGUID takes it, its name, where it begins and how large it is.
type labPart struct {
	kind, name string
	at, size   int64
}

const (
	labEFI     = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	labBIOS    = "21686148-6449-6e6f-744e-656564454649"
	labFreeBSD = "83bd6b9d-7f41-11dc-be0b-001560b84f0f"
	labLinux   = "0fc63daf-8483-4772-8e79-3d69d8477de4"
	labRAID    = "a19d880f-05fc-4d3b-a006-743f0f84911e"
)

// labTalos is a disk of a Talos node, of so many bytes. Its partitions have
// another order than they have to go in, and the one for a BIOS is smaller than
// a MiB, right before META.
func labTalos(size int64) []labPart {
	return []labPart{
		{labLinux, "BOOT", labMiB, 5 * labMiB},
		{labEFI, "EFI", 6 * labMiB, 3 * labMiB},
		{labBIOS, "BIOS", 9 * labMiB, labMiB / 2},
		{labLinux, "META", 9*labMiB + labMiB/2, labMiB},
		{labLinux, "STATE", 10*labMiB + labMiB/2, 2*labMiB + labMiB/2},
		{labLinux, "EPHEMERAL", 13 * labMiB, size - 14*labMiB},
	}
}

// table makes a disk new, or the size bytes of it from byte from on: a GPT at
// their beginning, behind the MBR that protects it, and one at their end, for
// sectors of so many bytes, and something at the beginning and in the middle of
// each partition. The kernel shows none of them.
func (l *lab) table(d *labDisk, sector, from, size int64, parts ...labPart) {
	l.t.Helper()
	l.put(d, from, make([]byte, size))
	os.WriteFile(l.path("sys/class/block/"+d.name+"/queue/logical_block_size"), fmt.Appendln(nil, sector), 0o644)
	for i := range 3 {
		os.RemoveAll(l.path(fmt.Sprintf("sys/class/block/%s/%s%d", d.name, d.name, i+1)))
		os.Remove(l.path(fmt.Sprintf("sys/class/block/%s%d", d.name, i+1)))
	}
	le := binary.LittleEndian
	entries := make([]byte, 128*128)
	for i, p := range parts {
		e := entries[128*i:]
		kind, _ := parseGUID(p.kind)
		copy(e, kind)
		e[16] = byte(i + 1)
		le.PutUint64(e[32:], uint64(p.at/sector))
		le.PutUint64(e[40:], uint64((p.at+p.size)/sector-1))
		for j, c := range []byte(p.name) {
			e[56+2*j] = c
		}
		if p.at+p.size > p.at && from+p.at+p.size/2 < d.size {
			l.put(d, from+p.at, []byte(labSecret))
			l.put(d, from+p.at+min(p.size, labMiB)/2, []byte(labSecret))
		}
	}
	guid, _ := parseGUID(d.table)
	sum := crc32.ChecksumIEEE(entries)
	head := func(at, entries int64) []byte {
		h := make([]byte, sector)
		copy(h, "EFI PART")
		le.PutUint64(h[24:], uint64(at/sector))
		copy(h[56:], guid)
		le.PutUint64(h[72:], uint64(entries/sector))
		le.PutUint32(h[80:], 128)
		le.PutUint32(h[84:], 128)
		le.PutUint32(h[88:], sum)
		return h
	}
	protects := make([]byte, 66)
	protects[4], protects[8] = 0xee, 1
	le.PutUint32(protects[12:], uint32(size/sector-1))
	protects[64], protects[65] = 0x55, 0xaa
	l.put(d, from+446, protects)
	l.put(d, from+sector, head(sector, 2*sector))
	l.put(d, from+2*sector, entries)
	l.put(d, from+size-sector-int64(len(entries)), entries)
	l.put(d, from+size-sector, head(size-sector, size-sector-int64(len(entries))))
}

// mbr puts an MBR at byte at, with up to four partitions, whose types are bytes
// in hex. They count from byte at, and what an extended one has next from byte
// extended.
func (l *lab) mbr(d *labDisk, at, extended int64, parts ...labPart) {
	l.t.Helper()
	b := make([]byte, 66)
	for i, p := range parts {
		kind, _ := strconv.ParseUint(p.kind, 16, 8)
		from := at
		if kind == 0x0f {
			from = extended
		}
		b[16*i+4] = byte(kind)
		binary.LittleEndian.PutUint32(b[16*i+8:], uint32((p.at-from)/512))
		binary.LittleEndian.PutUint32(b[16*i+12:], uint32(p.size/512))
	}
	b[64], b[65] = 0x55, 0xaa
	l.put(d, at+446, b)
}

// parseGUID gives a GUID in the order of a GPT.
func parseGUID(s string) ([]byte, error) {
	var b []byte
	_, err := fmt.Sscanf(strings.ReplaceAll(s, "-", ""), "%x", &b)
	if err == nil {
		slices.Reverse(b[0:4])
		slices.Reverse(b[4:6])
		slices.Reverse(b[6:8])
	}
	return b, err
}

func (l *lab) put(d *labDisk, at int64, what []byte) {
	l.t.Helper()
	f, err := os.OpenFile(l.path("dev/"+d.name), os.O_WRONLY, 0)
	if err != nil {
		l.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt(what, at); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) bytes(d *labDisk) []byte {
	l.t.Helper()
	data, err := os.ReadFile(l.path("dev/" + d.name))
	if err != nil {
		l.t.Fatal(err)
	}
	return data
}

// see tells the fake machine of the disks that the lab has, which answers the
// look for them.
func (l *lab) see() {
	l.t.Helper()
	s := &disks.Survey{Machine: installtest.DefaultSurvey().Machine}
	for i, d := range l.disks {
		if _, err := os.Stat(l.path("sys/class/block/" + d.name)); err != nil {
			continue
		}
		x := disks.Disk{Key: fmt.Sprintf("d%d", i), Name: d.name, Size: d.size, Kind: disks.DiskHDD}
		if strings.HasPrefix(d.name, "vd") {
			x.Kind = disks.DiskVirtual
		}
		x.IDs = d.ids()
		s.Disks = append(s.Disks, x)
	}
	if err := l.r.m.SetDisks(s); err != nil {
		l.t.Fatal(err)
	}
}

func (d *labDisk) ids() []disks.Identity {
	var ids []disks.Identity
	if d.naa != "" {
		ids = append(ids, disks.Identity{Kind: disks.IDNAA, Value: d.naa})
	}
	if d.serial != "" {
		ids = append(ids, disks.Identity{Kind: disks.IDSerialVPD, Value: strings.ToLower(d.serial)})
	}
	return ids
}

func (d *labDisk) ref() disks.DiskRef {
	return disks.DiskRef{Key: "key-" + d.serial + d.table[len(d.table)-2:], IDs: d.ids(), Table: d.table, Size: d.size, Use: disks.UseErase}
}

// exec runs the script of an erase in the shell of the lab.
func (l *lab) exec(c *installtest.Command) (int, bool) {
	if c.Line != iinst.EraseCommand || c.System != installtest.SystemRescue {
		return 0, false
	}
	data, _ := io.ReadAll(c.Stdin)
	c.Stdin = bytes.NewReader(data)
	script := string(data)
	if !strings.HasPrefix(script, iinst.EraseHead+"\n") {
		return 0, false
	}
	const path = "PATH=/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/sbin:/usr/local/bin:$PATH\n"
	if strings.Count(script, "\nroot=''\n") != 1 || strings.Count(script, path) != 1 {
		l.t.Errorf("the script has no root or no PATH of its own")
		return 1, true
	}
	script = strings.Replace(script, "\nroot=''\n", "\nroot='"+l.root+"'\n", 1)
	script = strings.Replace(script, path, "PATH="+l.path("bin")+"\n", 1)
	// small disks have a large partition, and take more than one step
	change := [][2]string{{"\nsmall=268435456\n", "\nsmall=8388608\n"}, {"\npiece=1073741824\n", "\npiece=16777216\n"}, {"\nblock=4194304\n", "\nblock=1048576\n"}, {"\nspots=16\n", "\nspots=4\n"}, {"\ndiscard_piece=17179869184\n", "\ndiscard_piece=33554432\n"}}
	if l.short {
		change = append(change, [2]string{"\nlooks=120\n", "\nlooks=100\n"}, [2]string{"\ncloses=60\n", "\ncloses=40\n"}, [2]string{"\nreadies=60\n", "\nreadies=100\n"}, [2]string{"\nsteps=600\n", "\nsteps=150\n"})
	} else {
		// a second is short here, and a busy machine needs more of them until each
		// disk has said whether something uses it, and is through a step
		change = append(change, [2]string{"\nreadies=60\n", "\nreadies=2000\n"}, [2]string{"\nsteps=600\n", "\nsteps=20000\n"})
	}
	for _, x := range change {
		if strings.Count(script, x[0]) != 1 {
			l.t.Errorf("the script lacks %q", x[0])
		}
		script = strings.Replace(script, x[0], x[1], 1)
	}
	if l.before != nil {
		l.before(strings.SplitN(script, "'", 3)[1])
	}
	cmd := exec.Command(l.shell[0], append(slices.Clone(l.shell[1:]), "-s")...)
	cmd.Dir, cmd.Env = l.root, []string{"PATH=" + l.path("bin")}
	cmd.Stdin, cmd.Stdout = strings.NewReader(script), c.Stdout
	var errs bytes.Buffer
	cmd.Stderr = &errs
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if errs.Len() > 0 {
		l.t.Errorf("the script writes to its standard error:\n%s", errs.String())
	}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), true
	case err != nil:
		l.t.Errorf("the script: %v", err)
		return 1, true
	}
	return 0, true
}

// job is one of these disks, all of them when none is given, that goes on
// from what was saved.
func (l *lab) job(of ...*labDisk) EraseJob {
	if len(of) == 0 {
		of = l.disks
	}
	j := EraseJob{Record: l.saved, Save: func(_ context.Context, record string) error {
		if l.save != nil {
			if err := l.save(record); err != nil {
				return err
			}
		}
		if len(record) > MaxEraseRecord || strings.Contains(record, labSecret) {
			l.t.Errorf("a record of %d bytes: %s", len(record), record)
		}
		l.saved = record
		l.saves++
		return nil
	}}
	for _, d := range of {
		j.Disks = append(j.Disks, d.ref())
	}
	return j
}

// erase calls Erase once, and checks that the state says no more than is
// true, and that nothing repeats what is on a disk.
func (l *lab) erase(of ...*labDisk) (EraseState, error) {
	l.t.Helper()
	s, err := Erase(context.Background(), l.r.e, &l.cp, l.job(of...))
	if text := fmt.Sprint(s, err, l.r.lines(), l.cp); strings.Contains(text, labSecret) {
		l.t.Errorf("what was on a disk is in what is said: %s", text)
	}
	if len(of) == 0 {
		of = l.disks
	}
	for i, d := range s.Disks {
		data := []byte{0}
		switch {
		case d.Missing:
			continue
		case s.Finished:
			data = l.bytes(of[i])
		case s.Unbootable:
			data = l.bytes(of[i])
			begin := 5 * labMiB
			if l.lost {
				begin = labMiB
			}
			data = append(data[:begin:begin], data[len(data)-labMiB:]...)
		}
		if i := bytes.IndexFunc(data, func(r rune) bool { return r != 0 }); i >= 0 {
			l.t.Errorf("%s has something at byte %d, and the state is %+v", d.Key, i, s)
		}
	}
	return s, err
}

// until calls Erase until the state is as wanted, or a call fails.
func (l *lab) until(want func(s EraseState) bool, of ...*labDisk) (EraseState, error) {
	l.t.Helper()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		s, err := l.erase(of...)
		if err != nil || want(s) {
			return s, err
		}
		if time.Since(start) > time.Minute {
			l.t.Fatalf("the erase does not come to its end: %+v", s)
		}
	}
}

func finished(s EraseState) bool { return s.Finished }

// blank checks that a disk has nothing on it any more.
func (l *lab) blank(d *labDisk) {
	l.t.Helper()
	if i := bytes.IndexFunc(l.bytes(d), func(r rune) bool { return r != 0 }); i >= 0 {
		l.t.Errorf("%s is not blank: something is at byte %d", d.name, i)
	}
}

// heal lets every write through again.
func (l *lab) heal() {
	os.Remove(l.path("stop-at"))
	os.Remove(l.path("half"))
}

// restart is a rescue system that was started again: nothing of the erase
// runs, and its memory is empty. The kernel reads the partitions anew.
func (l *lab) restart() {
	l.t.Helper()
	l.heal()
	os.RemoveAll(l.path("run/ump-erase"))
	os.RemoveAll(l.path("seen"))
	os.MkdirAll(l.path("seen"), 0o755)
	for _, d := range l.disks {
		if _, err := os.Stat(l.path("volatile." + d.name)); err == nil {
			// the discard was never flushed
			if err := os.Rename(l.path("volatile."+d.name), l.path("dev/"+d.name)); err != nil {
				l.t.Fatal(err)
			}
		}
		if head := l.bytes(d)[:1024]; head[510] != 0x55 || string(head[512:520]) != "EFI PART" {
			for n := 1; n <= 3; n++ {
				os.RemoveAll(l.path(fmt.Sprintf("sys/class/block/%s/%s%d", d.name, d.name, n)))
				os.Remove(l.path(fmt.Sprintf("sys/class/block/%s%d", d.name, n)))
			}
		}
	}
}

// ends waits until nothing of the erase runs any more.
func (l *lab) ends() {
	l.t.Helper()
	for start := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		cmd := exec.Command("/bin/sh", "-c", "flock -n 9 9>>run/ump-erase/lock")
		cmd.Dir, cmd.Env = l.root, []string{"PATH=" + l.path("bin")}
		if cmd.Run() == nil {
			return
		}
		if time.Since(start) > time.Minute {
			l.t.Fatal("the erase does not end")
		}
	}
}

// labWrites is how often the erase of two disks writes: on each its ends and
// two small partitions, then two pieces of 32 MiB that are discarded, and four
// of 16 MiB that are overwritten.
const labWrites = 4 + 2 + 4 + 4

func two() (*labDisk, *labDisk) {
	return &labDisk{name: "sda", serial: "ZC1ABCDE", discard: true}, &labDisk{name: "sdb", serial: "ZC1FGHIJ"}
}

// TestEraseScript: from the first call to the end, in every shell: a disk
// that is discarded, one that lies about it, one whose discard fails, one
// that leaves a part, one without a discard, and one that is not named.
func TestEraseScript(t *testing.T) {
	for name, shell := range eraseShells(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			all := []*labDisk{
				{name: "sda", serial: "TRUE0001", discard: true},
				{name: "sdb", serial: "LIES0002", discard: true},
				{name: "sdc", serial: "FAIL0003", discard: true},
				{name: "sdd", serial: "PART0004", discard: true},
				{name: "sde", serial: "NONE0005"},
				{name: "sdf", serial: "LEAVE006", discard: true},
			}
			l := newLab(t, shell, all...)
			l.write("mode.sdb", "lies\n")
			l.write("mode.sdc", "fails\n")
			l.write("mode.sdd", "leaves\n")
			before := l.bytes(all[5])
			s, err := Erase(context.Background(), l.r.e, &l.cp, l.job(all[:5]...))
			if err != nil {
				t.Fatalf("%v\n%s", err, l.r.lines())
			}
			if l.saves == 0 || l.cp.Wipe == nil || !l.cp.Wipe.Started || !l.cp.MayHaveWritten() || len(s.Disks) != 5 || s.Total != 5*64*labMiB {
				t.Errorf("after the start: %d times saved, %+v, %+v", l.saves, l.cp.Wipe, s)
			}
			s, err = l.until(finished, all[:5]...)
			if err != nil || !s.Unbootable || s.Done != s.Total {
				t.Fatalf("%v %+v", err, s)
			}
			for i, d := range s.Disks {
				if d.Phase != EraseDone || d.Done != d.Total || d.Missing || d.Reason != "" || d.Key != all[i].ref().Key {
					t.Errorf("%+v", d)
				}
				l.blank(all[i])
			}
			if !bytes.Equal(before, l.bytes(all[5])) {
				t.Error("a disk that nobody named was written to")
			}
			// its ends and two small partitions; two discards, or the one
			// that failed, with steps and without; and four times zeros, but
			// not where the discard held: that disk alone was read as a whole
			for i, want := range [][2]int{{4, 2}, {4 + 4, 2}, {4 + 4, 2}, {4 + 4, 2}, {4 + 4, 0}} {
				if got := [2]int{l.did("dd", all[i].name), l.did("blkdiscard", all[i].name)}; got != want {
					t.Errorf("%s: %d writes and discards, not %d", all[i].name, got, want)
				}
				if got, want := l.wholly(all[i]), map[bool]int{true: 4}[i == 0]; got != want {
					t.Errorf("%s: %d pieces of 16 MiB were read, not %d", all[i].name, got, want)
				}
			}
			if log := l.r.lines(); !strings.Contains(log, "erase: Erasing /dev/sda, /dev/sdb, /dev/sdc, /dev/sdd, /dev/sde of web-01 ") || !strings.Contains(log, "erase: The disks of web-01 are erased, and read back empty.") {
				t.Errorf("the progress:\n%s", log)
			}
			// once more: it is over, and nothing is written
			n := l.written()
			if s, err = Erase(context.Background(), l.r.e, &l.cp, l.job(all[:5]...)); err != nil || !s.Finished || l.written() != n {
				t.Errorf("again: %v %+v, %d writes after %d", err, s, l.written(), n)
			}
			l.r.check()
		})
	}
}

// did is how often a program wrote to a disk.
func (l *lab) did(program, disk string) int {
	n := 0
	files, _ := filepath.Glob(l.path("seen/*"))
	for _, f := range files {
		if data, _ := os.ReadFile(f); string(data) == program+" "+disk+"\n" {
			n++
		}
	}
	return n
}

// wholly is how often a whole piece of a disk was read at once.
func (l *lab) wholly(d *labDisk) int {
	data, _ := os.ReadFile(l.path("read." + d.name))
	return strings.Count(string(data), " "+strconv.Itoa(16*labMiB)+"\n")
}

// read is how many bytes of a disk were read in large pieces.
func (l *lab) read(d *labDisk) (n int64) {
	data, _ := os.ReadFile(l.path("read." + d.name))
	for line := range strings.Lines(string(data)) {
		var from, count int64
		fmt.Sscan(line, &from, &count)
		n += count
	}
	return n
}

// written is how many writes and discards there were.
func (l *lab) written() int {
	files, _ := os.ReadDir(l.path("seen"))
	return len(files)
}

// TestEraseCutOff: the rescue system goes down at every write there is, in
// the middle of it or after it. What comes after goes on from the last record
// that was saved, and leaves nothing.
func TestEraseCutOff(t *testing.T) {
	shell := oneShell(t)
	for _, half := range []bool{false, true} {
		for n := 1; n <= labWrites; n++ {
			// (a program takes long to start elsewhere)
			if runtime.GOOS != "linux" && n%5 != 1 {
				continue
			}
			t.Run(fmt.Sprintf("%d/%v", n, half), func(t *testing.T) {
				t.Parallel()
				a, b := two()
				l := newLab(t, shell, a, b)
				l.write("stop-at", strconv.Itoa(n))
				if half {
					l.write("half", "1")
				}
				if _, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) {
					t.Fatal(err)
				}
				l.ends()
				if l.written() < n {
					t.Fatalf("the erase writes %d times", l.written())
				}
				// the whole rescue system, or the erase in it alone
				l.heal()
				if n%2 == 1 {
					l.restart()
				}
				s, err := l.until(finished)
				if err != nil || !s.Unbootable {
					t.Fatalf("%v %+v", err, s)
				}
				l.blank(a)
				l.blank(b)
				l.r.check()
			})
		}
	}
}

// first checks the order of the writes: these are the first ones on each disk,
// "DISK BYTE BYTES" each, and all of them are at their end before any other write
// begins on any disk. The next one on each is its first MiB.
func (l *lab) first(want ...string) {
	l.t.Helper()
	data, _ := os.ReadFile(l.path("writes"))
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	of, next := map[string][]string{}, map[string]string{}
	last, other := -1, len(lines)
	for i, line := range lines {
		what, write, _ := strings.Cut(line, " ")
		disk, _, _ := strings.Cut(write, " ")
		switch {
		case slices.Contains(want, write) && what == "ended":
			last = max(last, i)
		case slices.Contains(want, write):
			of[disk] = append(of[disk], write)
		default:
			other = min(other, i)
			if next[disk] == "" {
				next[disk] = write
			}
		}
	}
	var got []string
	for _, d := range l.disks {
		got = append(got, of[d.name]...)
		if want := d.name + " 0 " + fmt.Sprint(labMiB); next[d.name] != want {
			l.t.Errorf("after what starts the old system %q is written, and not %q", next[d.name], want)
		}
	}
	if !slices.Equal(got, want) || last > other {
		l.t.Errorf("first of all\n%s\nare written, and not\n%s\nand another write begins at line %d of\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), other+1, strings.Join(lines[:min(len(lines), last+4)], "\n"))
	}
}

// TestEraseStarters: what starts the old system goes on every disk before
// anything else goes on any, whichever disk is the slow one: an erase that is
// cut off leaves a system that starts nowhere, or one that is whole.
func TestEraseStarters(t *testing.T) {
	const size = 64 * labMiB
	talos := func(from int64) []string {
		return []string{fmt.Sprint(from+6*labMiB, " ", labMiB), fmt.Sprint(from+9*labMiB, " ", labMiB/2), fmt.Sprint(from+labMiB, " ", labMiB)}
	}
	for name, c := range map[string]struct {
		change func(l *lab, d *labDisk)
		want   []string
	}{
		// an array ends before its disk does, and so does its table
		"a mirror": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size-2*labMiB, labTalos(size-2*labMiB)...)
		}, talos(0)},
		"sectors of 4 KiB": {func(l *lab, d *labDisk) {
			l.table(d, 4096, 0, size, labTalos(size)...)
		}, talos(0)},
		"a mirror over partitions": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labPart{labEFI, "esp", labMiB, 4 * labMiB}, labPart{labRAID, "raid", 5 * labMiB, size - 6*labMiB})
			l.table(d, 512, 5*labMiB, size-7*labMiB, labTalos(size-7*labMiB)...)
		}, append([]string{fmt.Sprint(labMiB, " ", labMiB)}, talos(5*labMiB)...)},
		// an erase of before began with the first MiB
		"only the second table is left": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labTalos(size)...)
			l.put(d, 0, make([]byte, labMiB))
		}, talos(0)},
		// firmware asks the second table when the entries of the first are not
		// what its header says: here the EFI system partition is another one
		"a damaged first table": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labTalos(size)...)
			l.put(d, 1024+128+32, []byte{0, 0x38})
		}, talos(0)},
		"a first table that cannot be read": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labTalos(size)...)
			l.write("unreadable."+d.name, "1024 1536\n")
		}, talos(0)},
		"a first table of another place": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labTalos(size)...)
			end := l.bytes(d)[size-labMiB/2:]
			l.table(d, 512, 0, size, labPart{labEFI, "efi", 20 * labMiB, 2 * labMiB})
			l.put(d, 512+24, []byte{7})
			l.put(d, size-labMiB/2, end)
		}, talos(0)},
		// no firmware starts that, as far as anybody knows: the first one counts
		"two damaged tables": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labPart{labEFI, "efi", 11 * labMiB, 3 * labMiB})
			end := l.bytes(d)[size-labMiB/2:]
			l.table(d, 512, 0, size, labTalos(size)...)
			l.put(d, size-labMiB/2, end)
			l.put(d, 512+88, []byte{1, 2, 3, 4})
			l.put(d, size-512+88, []byte{1, 2, 3, 4})
		}, talos(0)},
		// the one at the end is from a system before, and has its EFI system
		// partition where STATE is now
		"an old second table": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labPart{labEFI, "efi", 11 * labMiB, 3 * labMiB})
			end := l.bytes(d)[size-labMiB/2:]
			l.table(d, 512, 0, size-labMiB, labTalos(size-labMiB)...)
			l.put(d, size-labMiB/2, end)
		}, talos(0)},
		// with a GPT from before, whose EFI system partition was where STATE is
		"a mirror over partitions of an MBR": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labPart{labEFI, "efi", 16 * labMiB, 2 * labMiB})
			l.table(d, 512, 5*labMiB, size-7*labMiB, labTalos(size-7*labMiB)...)
			l.put(d, labMiB, []byte(labSecret))
			l.mbr(d, 0, 0, labPart{"ef", "", labMiB, 4 * labMiB}, labPart{"fd", "", 5 * labMiB, size - 6*labMiB})
		}, append([]string{fmt.Sprint(labMiB, " ", labMiB)}, talos(5*labMiB)...)},
		// the third partition of an extended one; the fourth is not in it
		"a mirror over partitions in an extended one": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size)
			l.table(d, 512, 30*labMiB, 30*labMiB, labTalos(30*labMiB)...)
			l.mbr(d, 0, 0, labPart{"83", "", labMiB, 9 * labMiB}, labPart{"0f", "", 10 * labMiB, size - 11*labMiB})
			l.mbr(d, 10*labMiB, 10*labMiB, labPart{"ef", "", 12 * labMiB, 2 * labMiB}, labPart{"0f", "", 20 * labMiB, 4 * labMiB})
			l.mbr(d, 20*labMiB, 10*labMiB, labPart{"83", "", 21 * labMiB, 3 * labMiB}, labPart{"0f", "", 29 * labMiB, 32 * labMiB})
			l.mbr(d, 29*labMiB, 10*labMiB, labPart{"fd", "", 30 * labMiB, 31 * labMiB}, labPart{"0f", "", 10 * labMiB, 32 * labMiB})
		}, append([]string{fmt.Sprint(12*labMiB, " ", labMiB)}, talos(30*labMiB)...)},
		"extended partitions without an end": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size)
			l.mbr(d, 0, 0, labPart{"ef", "", labMiB, labMiB}, labPart{"0f", "", 20 * labMiB, size - 20*labMiB})
			for i := range int64(40) {
				at := 20*labMiB + i*4096
				l.mbr(d, at, 20*labMiB, labPart{"0f", "", at + 4096, labMiB}, labPart{"0f", "", at + 8192, labMiB})
			}
			l.mbr(d, 20*labMiB+40*4096, 20*labMiB, labPart{"ef", "", 30 * labMiB, labMiB})
		}, []string{fmt.Sprint(labMiB, " ", labMiB)}},
		// the code of a boot sector is where an MBR has its partitions
		"a file system on the whole disk": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size)
			l.put(d, 0, make([]byte, labMiB))
			l.put(d, size-labMiB, make([]byte, labMiB))
			l.mbr(d, 0, 0, labPart{"ef", "", 4 * labMiB, labMiB}, labPart{"ef", "", 5 * labMiB, labMiB})
			l.put(d, 446+16, []byte{0xeb})
		}, nil},
		"another system": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labPart{labFreeBSD, "boot", labMiB, labMiB / 2}, labPart{labEFI, "efi", 5 * labMiB, 2 * labMiB},
				labPart{labLinux, "BOOT", 7 * labMiB, 8 * labMiB}, labPart{labLinux, "root", 15 * labMiB, size - 16*labMiB})
		}, []string{fmt.Sprint(5*labMiB, " ", labMiB), fmt.Sprint(labMiB, " ", labMiB/2)}},
		// nothing outside of the disk, or of the partition that has the table
		"a table that lies": {func(l *lab, d *labDisk) {
			l.table(d, 512, 0, size, labPart{labEFI, "beyond", size - labMiB/2, size}, labPart{labEFI, "outside", 2 * size, labMiB},
				labPart{labBIOS, "no end", 20 * labMiB, -10 * labMiB}, labPart{labEFI, "the table itself", 0, labMiB}, labPart{labRAID, "raid", 5 * labMiB, 10 * labMiB})
			l.table(d, 512, 5*labMiB, 10*labMiB, labPart{labEFI, "outside", 12 * labMiB, labMiB})
			for _, at := range []int64{512, size - 512} {
				l.put(d, at+80, []byte{0xff, 0xff, 0xff, 0xff})
			}
		}, []string{fmt.Sprint(size-labMiB/2, " ", labMiB/2)}},
	} {
		for i := range 2 {
			if i == 1 && !strings.HasPrefix(name, "a mirror") {
				// (how a table is read has nothing to do with the slow disk)
				continue
			}
			t.Run(fmt.Sprint(name, "/", i), func(t *testing.T) {
				t.Parallel()
				a, b := two()
				l := newLab(t, oneShell(t), a, b)
				var want []string
				for _, d := range l.disks {
					c.change(l, d)
					for _, w := range c.want {
						want = append(want, d.name+" "+w)
					}
				}
				l.write("late."+l.disks[i].name, "")
				if s, err := l.until(func(s EraseState) bool { return s.Unbootable }); err != nil {
					t.Fatalf("%v %+v", err, s)
				}
				// (one of them to its end: the others take long enough)
				if name == "a mirror" {
					if s, err := l.until(finished); err != nil {
						t.Fatalf("%v %+v", err, s)
					}
				} else if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
					t.Error(err)
				}
				l.first(want...)
				for _, d := range l.disks {
					if name == "a mirror" {
						l.blank(d)
					}
					if n := len(l.bytes(d)); n != size {
						t.Errorf("%s has %d bytes now", d.name, n)
					}
				}
			})
		}
	}
}

// all is what is on the disks of the lab.
func (l *lab) all() [][]byte {
	var out [][]byte
	for _, d := range l.disks {
		out = append(out, l.bytes(d))
	}
	return out
}

// refused checks that an erase was refused, for this reason, and that nothing
// was written.
func (l *lab) refused(before [][]byte, err error, why string) {
	l.t.Helper()
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), "nothing was written") {
		l.t.Errorf("it is not refused with %q: %v", why, err)
	}
	if l.written() > 0 || !slices.EqualFunc(before, l.all(), bytes.Equal) {
		l.t.Errorf("something was written (%d times)", l.written())
	}
	if l.cp.Wipe != nil {
		l.t.Errorf("the checkpoint says that a wipe began: %+v", l.cp.Wipe)
	}
	l.r.check(err)
}

// TestEraseRecordFirst: without a record that is saved nothing is written.
func TestEraseRecordFirst(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	before := l.all()
	l.save = func(string) error { return errors.New("the database is away") }
	s, err := l.erase()
	if err == nil || !strings.Contains(err.Error(), "the database is away") || !strings.Contains(err.Error(), "nothing was written") || s.Unbootable || s.Done != 0 {
		t.Errorf("%v %+v", err, s)
	}
	if l.written() > 0 || !slices.EqualFunc(before, l.all(), bytes.Equal) || l.cp.Wipe != nil {
		t.Errorf("something was written (%d times), %+v", l.written(), l.cp.Wipe)
	}
	// the first record says where everything is, before anything is written
	l.save = func(record string) error {
		if l.saves == 0 && (l.written() > 0 || !strings.Contains(record, `"small":[[2048,2048],[4096,6144]]`) || !strings.Contains(record, `"places":[1280`)) {
			t.Errorf("the first record, after %d writes: %s", l.written(), record)
		}
		return nil
	}
	if _, err := l.until(finished); err != nil {
		t.Fatal(err)
	}
}

// TestEraseRefused: what keeps an erase from beginning.
func TestEraseRefused(t *testing.T) {
	shell := oneShell(t)
	mount := func(l *lab, line string) {
		l.write("proc/self/mountinfo", "22 1 0:5 / / rw - rootfs rootfs rw\n"+line+"\n")
		l.tool("umount", "echo \"umount $*\" >>\"$M/log\"\nexit 32")
	}
	for name, c := range map[string]struct {
		change func(l *lab)
		why    string
	}{
		"no flock":    {func(l *lab) { os.Remove(l.path("bin/flock")) }, "flock is missing"},
		"no setsid":   {func(l *lab) { os.Remove(l.path("bin/setsid")) }, "setsid is missing"},
		"no od":       {func(l *lab) { os.Remove(l.path("bin/od")) }, "od is missing"},
		"no blockdev": {func(l *lab) { os.Remove(l.path("bin/blockdev")) }, "blockdev is missing"},
		"an old dd":   {func(l *lab) { l.write("old-dd", "") }, "dd cannot read past the kernel's memory"},
		"not root":    {func(l *lab) { l.tool("id", "echo 1000") }, "not root"},
		"mounted":     {func(l *lab) { mount(l, `30 22 8:3 / /mnt/a\040b rw - ext4 /dev/sda3 rw`) }, `/mnt/a\040b is mounted from one of the disks`},
		"mounted and it stays": {func(l *lab) {
			mount(l, "30 22 8:3 / /mnt/a rw - ext4 /dev/sda3 rw")
			l.tool("umount", "")
		}, "/mnt/a is mounted from one of the disks, and stays so"},
		"another mount over it": {func(l *lab) {
			mount(l, "30 22 8:3 / /mnt/a rw - ext4 /dev/sda3 rw\n31 30 8:99 / /mnt/a rw - ext4 /dev/sdx3 rw")
		}, "/mnt/a is mounted from one of the disks, and something else is mounted over it"},
		"an array with another disk": {func(l *lab) {
			for _, x := range []string{"sda/sda3/holders/md127", "md127/slaves/sda3", "md127/slaves/sdc3"} {
				l.write("sys/class/block/"+x+"/x", "")
			}
		}, "md127 is on one of the disks and on sdc3 too, which is not to be erased"},
		"a volume with another disk": {func(l *lab) {
			for _, x := range []string{"sdb/sdb3/holders/dm-0", "dm-0/slaves/sdb3", "dm-0/slaves/sdc"} {
				l.write("sys/class/block/"+x+"/x", "")
			}
			l.write("sys/class/block/dm-0/dm/name", "vg-data\n")
		}, "dm-0 (vg-data) is on one of the disks and on sdc too, which is not to be erased"},
		"a btrfs with another disk": {func(l *lab) {
			mount(l, "30 22 0:40 / /mnt/a rw - btrfs /dev/sda1 rw")
			l.write("sys/fs/btrfs/3f1c/devices/sda1/x", "")
			l.write("sys/fs/btrfs/3f1c/devices/sdc1/x", "")
		}, "the btrfs on sda1 is on sdc1 too, which is not to be erased"},
		"a pool with another disk": {func(l *lab) {
			l.write("proc/spl/kstat/zfs/x", "")
			l.tool("zpool", `case "$1 $*" in "list "*-v*) echo "tank 1G"; echo "/dev/sda3 1G"; echo "/dev/sdc3 1G" ;; list*) echo tank ;; *) echo "zpool $*" >>"$M/log" ;; esac`)
		}, "the ZFS pool tank is on /dev/sda3 and on /dev/sdc3 too, which is not to be erased"},
		"a program that writes": {func(l *lab) {
			os.MkdirAll(l.path("proc/4711/fd"), 0o755)
			l.write("proc/4711/comm", "mkfs.ext4\n")
			if err := os.Symlink("/dev/sdb3", l.path("proc/4711/fd/3")); err != nil {
				l.t.Fatal(err)
			}
		}, "mkfs.ext4 (process 4711) has /dev/sdb3 open and may write to it"},
		"something unseen": {func(l *lab) { l.write("busy.sdb", "") }, "something uses sdb or a partition of it: a mount in another namespace"},
		"the system":       {func(l *lab) { l.write("proc/self/mountinfo", "22 1 8:3 / / rw - ext4 /dev/sda3 rw\n") }, "/ is on one of the disks"},
		"btrfs system":     {func(l *lab) { l.write("proc/self/mountinfo", "22 1 0:31 /@ / rw - btrfs /dev/sdb3 rw\n") }, "/ is on one of the disks"},
		"swap": {func(l *lab) {
			l.write("proc/swaps", "Filename\tType\tSize\tUsed\tPriority\n/dev/sda2 partition 3072 0 -2\n")
			l.tool("swapoff", "exit 255")
		}, "/dev/sda2 is used as swap"},
		"an array without mdadm": {func(l *lab) {
			l.write("sys/class/block/sda/sda3/holders/md127/x", "")
			l.write("sys/class/block/md127/dev", "9:127\n")
		}, "the array md127 is on one of the disks, and mdadm is missing"},
		"a cache": {func(l *lab) { l.write("sys/class/block/sdb/holders/bcache0/x", "") }, "one of the disks is used by bcache0"},
		"an array that stays": {func(l *lab) {
			l.write("sys/class/block/sda/sda3/holders/md127/x", "")
			l.tool("mdadm", "exit 1")
		}, "one of the disks is still used by md127"},
		"another disk under the name": {func(l *lab) {
			l.before = func(op string) {
				if op == iinst.EraseStart {
					l.write("sys/class/block/sdb/device/serial", "ANOTHER1\n")
				}
			}
		}, "sdb is not the disk that was found under this name"},
		"another disk whose number ends alike": {func(l *lab) {
			l.before = func(op string) {
				if op == iinst.EraseStart {
					l.write("sys/class/block/sdb/device/serial", "S4EVNF0MZC1FGHIJ\n")
				}
			}
		}, "sdb is not the disk that was found under this name"},
		"a larger one": {func(l *lab) {
			l.before = func(op string) {
				if op == iinst.EraseStart {
					l.write("sys/class/block/sdb/size", "262144\n")
				}
			}
		}, "sdb is not the disk that was found under this name"},
		"none there": {func(l *lab) {
			for _, d := range l.disks {
				os.RemoveAll(l.path("sys/class/block/" + d.name))
			}
			l.disks = append(l.disks, &labDisk{name: "sdc", serial: "OTHER"})
			l.disk(l.disks[2], 2)
			l.see()
			l.disks = l.disks[:2]
		}, "none of the disks is in this server"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := two()
			l := newLab(t, shell, a, b)
			c.change(l)
			before := l.all()
			_, err := l.erase()
			l.refused(before, err, c.why)
			if log, err := os.ReadFile(l.path("log")); err == nil && !strings.HasPrefix(string(log), "umount /mnt/a b\n") {
				t.Errorf("closed all the same: %s", log)
			}
		})
	}
}

// TestEraseTwoCallers: many calls at once, each with its own record. One
// erase runs, and all of them see it.
func TestEraseTwoCallers(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	l.write("slow", "0.5")
	var wg sync.WaitGroup
	var mu sync.Mutex
	runs := map[string]bool{}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			record, cp := "", l.cp
			e := *l.r.e
			job := l.job()
			job.Save = func(_ context.Context, r string) error { record = r; return nil }
			for start := time.Now(); ; {
				job.Record = record
				s, err := Erase(context.Background(), &e, &cp, job)
				if err != nil {
					t.Error(err)
					return
				}
				if id, err := os.ReadFile(l.path("run/ump-erase/id")); err == nil {
					mu.Lock()
					runs[string(id)] = true
					mu.Unlock()
				}
				if s.Finished {
					break
				}
				if time.Since(start) > 2*time.Minute {
					t.Errorf("no end: %+v", s)
					return
				}
			}
			if !strings.Contains(record, `"phase":"done"`) {
				t.Errorf("a record: %s", record)
			}
		}()
	}
	wg.Wait()
	if n := l.written(); len(runs) != 1 || n != labWrites {
		t.Errorf("%d erases, %d writes: %d and %d of sda, %d and %d of sdb", len(runs), n, l.did("dd", "sda"), l.did("blkdiscard", "sda"), l.did("dd", "sdb"), l.did("blkdiscard", "sdb"))
	}
	l.blank(a)
	l.blank(b)
}

// TestEraseFaster: between what a caller asks and its start somebody else
// erases the disks from the beginning to the end. The late start erases
// nothing, and the caller knows how it stands.
func TestEraseFaster(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	l.save = func(string) error {
		l.save = nil
		record, cp := "", l.cp
		job := l.job()
		job.Save = func(_ context.Context, r string) error { record = r; return nil }
		for start := time.Now(); time.Since(start) < time.Minute; time.Sleep(10 * time.Millisecond) {
			job.Record = record
			if s, err := Erase(context.Background(), l.r.e, &cp, job); err != nil || s.Finished {
				return err
			}
		}
		return errors.New("the other erase has no end")
	}
	s, err := l.erase()
	if err != nil || !s.Finished {
		t.Errorf("%v %+v", err, s)
	}
	if n := l.written(); n != labWrites {
		t.Errorf("%d writes", n)
	}
	if s, err = l.erase(); err != nil || !s.Finished || l.written() != labWrites {
		t.Errorf("once more: %v %+v, %d writes", err, s, l.written())
	}
	l.blank(a)
	l.blank(b)
}

// TestEraseStopped: StopErase ends what runs, and what is still on its way.
// The erase after it goes on where the other one was.
func TestEraseStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, b := two()
	b.size = 256 * labMiB
	l := newLab(t, oneShell(t), a, b)
	// nothing to end
	if err := StopErase(ctx, l.r.e, &l.cp); err != nil {
		t.Fatal(err)
	}
	// somebody ends it right before it begins
	before := l.all()
	l.save = func(string) error { return StopErase(ctx, l.r.e, &l.cp) }
	_, err := l.erase()
	l.refused(before, err, "it was stopped by somebody else")
	l.save = nil

	l.write("slow", "0.2")
	s, err := l.until(func(s EraseState) bool { return s.Disks[1].Phase == EraseZeros && s.Disks[1].Done > 0 })
	if err != nil || s.Finished || !s.Unbootable {
		t.Fatalf("%v %+v", err, s)
	}
	at := s.Disks[1].Done
	if err := StopErase(ctx, l.r.e, &l.cp); err != nil {
		t.Fatal(err)
	}
	n, now := l.written(), l.all()
	time.Sleep(500 * time.Millisecond)
	if l.written() != n || !slices.EqualFunc(now, l.all(), bytes.Equal) {
		t.Error("something was written after the end")
	}
	os.Remove(l.path("slow"))
	first := int64(-1)
	s, err = l.until(func(s EraseState) bool {
		if first < 0 {
			first = s.Disks[1].Done
		}
		return s.Finished
	})
	if err != nil || first < at {
		t.Errorf("it did not go on at %d but at %d: %v %+v", at, first, err, s)
	}
	l.blank(a)
	l.blank(b)
	l.r.check()
}

// TestEraseMissing: a disk that is not there is named, and one that has its
// name is left alone; when it is back, under another name, it is erased.
func TestEraseMissing(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	want := []disks.DiskRef{a.ref(), b.ref()}
	job := func() EraseJob { j := l.job(a, b); j.Disks = want; return j }
	// another disk of the same size is sdb now, and b is out
	other := &labDisk{name: "sdb", serial: "ZC1OTHER"}
	os.Rename(l.path("dev/sdb"), l.path("dev/out"))
	os.RemoveAll(l.path("sys/class/block/sdb"))
	l.disks = []*labDisk{a, other}
	l.disk(other, 5)
	l.see()
	before := l.bytes(other)
	var s EraseState
	var err error
	for !s.Finished && err == nil {
		s, err = Erase(context.Background(), l.r.e, &l.cp, job())
	}
	if err != nil || !s.Unbootable || !s.Disks[1].Missing || s.Disks[1].Reason != "no disk of this size has its serial number" || s.Disks[1].Path != "" || s.Total != a.size || s.Done != s.Total {
		t.Errorf("%v %+v", err, s)
	}
	for _, line := range []string{
		"erase: Disk " + want[1].Key + " of web-01 is not erased: no disk of this size has its serial number.",
		"erase: The disks of web-01 are erased, and read back empty. Not in the server, and not erased: " + want[1].Key + ".",
	} {
		if !strings.Contains(l.r.lines(), line) {
			t.Errorf("no %q in the progress:\n%s", line, l.r.lines())
		}
	}
	l.blank(a)
	n := l.written()
	// it is back
	b.name = "sdc"
	l.disks = []*labDisk{a, other, b}
	l.disk(b, 7)
	l.see()
	for s.Finished = false; !s.Finished && err == nil; {
		s, err = Erase(context.Background(), l.r.e, &l.cp, job())
	}
	if err != nil || s.Disks[1].Missing || s.Total != a.size+b.size || l.written() != n+4+4 {
		t.Errorf("%v %+v, %d writes after %d", err, s, l.written(), n)
	}
	l.blank(b)
	if !bytes.Equal(before, l.bytes(other)) {
		t.Error("a disk that nobody named was written to")
	}
}

// TestEraseNameless: disks without a serial number are found by their
// partition table, and once that is gone only where nothing else is alike.
func TestEraseNameless(t *testing.T) {
	t.Parallel()
	a, b := two()
	a.name, a.serial, b.name, b.serial = "vda", "", "vdb", ""
	b.size = 80 * labMiB
	l := newLab(t, oneShell(t), a, b)
	l.write("stop-at", "9")
	if s, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) || s.Disks[0].Missing || s.Disks[1].Missing {
		t.Fatalf("%v %+v", err, s)
	}
	l.ends()
	l.restart()
	if s, err := l.until(finished); err != nil || s.Disks[0].Missing || s.Disks[1].Missing {
		t.Errorf("%v %+v", err, s)
	}
	l.blank(a)
	l.blank(b)

	// two that are alike: nobody can say which is which any more
	a, b = two()
	a.name, a.serial, b.name, b.serial = "vda", "", "vdb", ""
	l = newLab(t, oneShell(t), a, b)
	if s, err := l.until(finished, a); err != nil || s.Disks[0].Missing {
		t.Fatalf("%v %+v", err, s)
	}
	before := l.bytes(b)
	c := &labDisk{name: "vdc"}
	l.disks = append(l.disks, c)
	l.disk(c, 3)
	l.see()
	l.saved = ""
	os.RemoveAll(l.path("run/ump-erase"))
	n := l.written()
	_, err := l.erase(a)
	if !errors.Is(err, ErrRefused) || l.written() != n || !bytes.Equal(before, l.bytes(b)) {
		t.Errorf("%v, %d writes after %d", err, l.written(), n)
	}
}

// TestEraseNamelessOther: a disk without a serial number was looked at, or
// its erase has begun. Then another one is in its place, as large and without
// a number too: it is not taken for the first.
func TestEraseNamelessOther(t *testing.T) {
	shell := oneShell(t)
	for name, begin := range map[string]func(l *lab){
		"looked at": func(l *lab) {
			l.write("busy.vda", "")
			if _, err := l.erase(); !errors.Is(err, ErrRefused) {
				l.t.Fatal(err)
			}
			os.Remove(l.path("busy.vda"))
		},
		"cut off": func(l *lab) {
			l.write("stop-at", "5")
			if _, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) {
				l.t.Fatal(err)
			}
			l.ends()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := &labDisk{name: "vda"}
			l := newLab(t, shell, a)
			begin(l)
			l.restart()
			if !strings.Contains(l.saved, `"looked":true`) {
				t.Fatalf("the record: %s", l.saved)
			}
			// a file system right on the disk, which has no partition table
			if err := errors.Join(os.Remove(l.path("dev/vda")), os.WriteFile(l.path("dev/vda"), make([]byte, a.size), 0o600)); err != nil {
				t.Fatal(err)
			}
			l.put(a, 1080, []byte{0x53, 0xef})
			l.put(a, 9*labMiB, []byte(labSecret))
			before, n := l.all(), l.written()
			s, err := l.erase()
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "none of the disks can be told from others") || !strings.Contains(err.Error(), "/dev/vda, of its size, begins with something else") {
				t.Error(err)
			}
			if d := s.Disks[0]; s.Unbootable || s.Finished || d.Phase != EraseFailed || d.Missing || d.Reason == "" {
				t.Errorf("%+v", s)
			}
			if l.written() != n || !slices.EqualFunc(before, l.all(), bytes.Equal) {
				t.Errorf("something was written: %d times after %d", l.written(), n)
			}
		})
	}
}

// TestEraseHalfOfTheFirst: the very first write to a disk without a serial
// number was cut off in its middle: the disk is known by the table at its end.
func TestEraseHalfOfTheFirst(t *testing.T) {
	t.Parallel()
	a := &labDisk{name: "vda"}
	l := newLab(t, oneShell(t), a)
	l.put(a, 700000, []byte(labSecret))
	l.write("stop-at", "1")
	l.write("half", "1")
	if _, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) {
		t.Fatal(err)
	}
	l.ends()
	l.restart()
	if s, err := l.until(finished); err != nil || !s.Unbootable {
		t.Fatalf("%v %+v", err, s)
	}
	l.blank(a)
}

// TestEraseUnclear: a disk of the job that nothing tells from another one is
// not in the way of the others, and nobody hears that all are erased.
func TestEraseUnclear(t *testing.T) {
	t.Parallel()
	a, _ := two()
	b, c := &labDisk{name: "vdb"}, &labDisk{name: "vdc"}
	l := newLab(t, oneShell(t), a, b, c)
	refs := []disks.DiskRef{a.ref(), b.ref()}
	// (neither has the table that it is known by)
	refs[1].Table = "0c3b1d5e-6f70-4812-93a4-b5c6d7e8f9ff"
	before := l.all()
	var s EraseState
	var err error
	for start := time.Now(); err == nil && time.Since(start) < time.Minute; time.Sleep(10 * time.Millisecond) {
		job := l.job(a, b)
		job.Disks = refs
		if s, err = Erase(context.Background(), l.r.e, &l.cp, job); s.Unbootable || s.Finished {
			t.Fatalf("%v %+v", err, s)
		}
	}
	const why = "it has no serial number, and nothing tells whether it is /dev/vdb, /dev/vdc"
	if !errors.Is(err, ErrFailed) || !strings.HasSuffix(err.Error(), ": disk "+refs[1].Key+": "+why+"; the others are erased") {
		t.Error(err)
	}
	if len(s.Disks) != 2 || s.Disks[0].Phase != EraseDone || s.Disks[1].Phase != EraseFailed || s.Disks[1].Missing || s.Disks[1].Reason != why {
		t.Errorf("%+v", s)
	}
	if strings.Contains(l.r.lines(), "are erased, and read back empty") {
		t.Errorf("the progress:\n%s", l.r.lines())
	}
	l.blank(a)
	if after := l.all(); !bytes.Equal(before[1], after[1]) || !bytes.Equal(before[2], after[2]) {
		t.Error("a disk that nobody is sure of was written to")
	}
}

// TestEraseReinstalled: a new system was installed on a disk whose erase was
// asked for, or had begun. It is not erased for the old one's sake.
func TestEraseReinstalled(t *testing.T) {
	shell := oneShell(t)
	for _, at := range []string{"1", "7", "1 still there", "7 still there"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			_, b := two()
			l := newLab(t, shell, b)
			refs := []disks.DiskRef{b.ref()}
			// (or the rescue system still knows of the erase that was cut off)
			at, still := strings.CutSuffix(at, " still there")
			l.write("stop-at", at)
			if _, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) {
				t.Fatal(err)
			}
			l.ends()
			l.heal()
			b.table = "77777777-6f70-4812-93a4-b5c6d7e8f900"
			l.partitions(b)
			l.fill(b)
			if !still {
				l.restart()
			}
			before, n := l.all(), l.written()
			erase := func() (EraseState, error) {
				job := l.job()
				job.Disks = refs
				return Erase(context.Background(), l.r.e, &l.cp, job)
			}
			s, err := erase()
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "somebody has written something new to /dev/sdb since its erase was asked for") || s.Unbootable || s.Finished || s.Disks[0].Phase != EraseFailed {
				t.Errorf("%v %+v", err, s)
			}
			if l.written() != n || !slices.EqualFunc(before, l.all(), bytes.Equal) {
				t.Errorf("something was written: %d times after %d", l.written(), n)
			}
			// somebody asks for it anew
			l.saved = ""
			for s.Finished, err = false, nil; !s.Finished && err == nil; {
				s, err = erase()
			}
			if err != nil {
				t.Errorf("%v %+v", err, s)
			}
			l.blank(b)
		})
	}
}

// TestEraseOnceMore: an erase came to its end, and the same rescue system
// still knows of it. A new one, with an empty record, begins where somebody
// wrote to the disk since, and has nothing to do where nobody did; and a disk
// without a serial number is not taken for the one that was erased.
func TestEraseOnceMore(t *testing.T) {
	t.Parallel()
	a, b := two()
	b.name, b.serial = "vdb", ""
	l := newLab(t, oneShell(t), a, b)
	refs := []disks.DiskRef{a.ref(), b.ref()}
	erase := func() (EraseState, error) {
		job := l.job()
		job.Disks = refs
		return Erase(context.Background(), l.r.e, &l.cp, job)
	}
	if _, err := l.until(finished); err != nil {
		t.Fatal(err)
	}
	n := l.written()
	l.saved = ""
	// (as long as nobody could look, nobody knows)
	if err := os.Rename(l.path("bin/od"), l.path("od")); err != nil {
		t.Fatal(err)
	}
	if s, err := erase(); !errors.Is(err, ErrRefused) || s.Finished || s.Unbootable {
		t.Errorf("without a look: %v %+v", err, s)
	}
	if err := os.Rename(l.path("od"), l.path("bin/od")); err != nil {
		t.Fatal(err)
	}
	if s, err := erase(); err != nil || !s.Finished || l.written() != n {
		t.Errorf("nobody wrote to them: %v %+v, %d writes after %d", err, s, l.written(), n)
	}
	a.table, b.table = "77777777-6f70-4812-93a4-b5c6d7e8f900", "77777777-6f70-4812-93a4-b5c6d7e8f901"
	for _, d := range l.disks {
		l.partitions(d)
		l.fill(d)
	}
	was := l.bytes(b)
	l.saved = ""
	var s EraseState
	var err error
	for err == nil {
		if s, err = erase(); s.Finished || s.Unbootable {
			t.Fatalf("%v %+v", err, s)
		}
	}
	if !errors.Is(err, ErrFailed) || s.Disks[0].Phase != EraseDone || s.Disks[1].Phase != EraseFailed || !strings.Contains(s.Disks[1].Reason, "/dev/vdb, of its size, begins with something else") {
		t.Errorf("%v %+v", err, s)
	}
	l.blank(a)
	if !bytes.Equal(was, l.bytes(b)) {
		t.Error("another disk was written to")
	}
}

// TestEraseSCSI: a disk as SCSI shows it, with a WWID in more than one form
// and a serial number that has its length before it.
func TestEraseSCSI(t *testing.T) {
	t.Parallel()
	a := &labDisk{name: "sda", serial: "ZC1ABCDE", naa: "5000c500a1b2c3d4", discard: true}
	l := newLab(t, oneShell(t), a)
	if _, err := l.until(finished); err != nil {
		t.Fatal(err)
	}
	l.blank(a)
}

// TestEraseDoneAndRead: a disk was erased, and does not read back empty when
// it is looked at once more, or not at all. Nobody hears that it is erased.
func TestEraseDoneAndRead(t *testing.T) {
	t.Parallel()
	a, _ := two()
	l := newLab(t, oneShell(t), a)
	if _, err := l.until(finished); err != nil {
		t.Fatal(err)
	}
	n := l.written()
	l.write("unread.sda", "")
	s, err := l.erase()
	if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "it was erased, and cannot be read any more") || s.Finished || s.Unbootable || s.Disks[0].Phase != EraseFailed {
		t.Errorf("%v %+v", err, s)
	}
	os.Remove(l.path("unread.sda"))
	if s, err := l.erase(); err != nil || !s.Finished {
		t.Errorf("%v %+v", err, s)
	}
	l.put(a, (128+256*10)*4096, []byte(labSecret))
	s, err = l.erase()
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "/dev/sda was erased, and somebody has written to it since") || s.Finished || s.Unbootable {
		t.Errorf("%v %+v", err, s)
	}
	if l.written() != n {
		t.Errorf("%d writes after %d", l.written(), n)
	}
}

// TestEraseFails: a disk that takes no writes, or none in one spot, is named.
// All the rest of it is erased, and so are the others; the next call goes on
// at the spot.
func TestEraseFails(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	const spot = 40 * labMiB
	for i, c := range []struct {
		from, to int64
		why      string
		done     int64
	}{
		{0, b.size, "it cannot be written: Input/output error", 0},
		{spot + 8192, spot + 12288, "1 MiB could not be overwritten, the first at byte 41943040: Input/output error; the rest was overwritten", spot},
	} {
		l.write("unwritten.sdb", fmt.Sprintf("%d %d\n", c.from, c.to))
		s, err := l.until(finished)
		if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "/dev/sdb: "+c.why) || s.Finished || s.Disks[1].Phase != EraseFailed || s.Disks[1].Reason != c.why || s.Disks[1].Done != c.done || s.Unbootable != (i == 1) {
			t.Fatalf("%v %+v", err, s)
		}
		if i == 0 && (s.Disks[0].Phase != EraseDone || !strings.HasSuffix(err.Error(), "; the others are erased")) {
			t.Errorf("%v %+v", err, s)
		}
		l.blank(a)
	}
	rest := l.bytes(b)
	clear(rest[spot : spot+labMiB])
	if at := bytes.IndexFunc(rest, func(r rune) bool { return r != 0 }); at >= 0 {
		t.Errorf("the rest of the disk is not blank: something is at byte %d", at)
	}
	os.Remove(l.path("unwritten.sdb"))
	n := l.written()
	if s, err := l.until(finished); err != nil || !s.Unbootable {
		t.Fatalf("%v %+v", err, s)
	}
	if got := l.written() - n; got != 4+2 {
		t.Errorf("%d writes, not the four at the beginning and two pieces", got)
	}
	l.blank(b)
}

// TestEraseKeeps: a disk that says it took a write, or a discard, and has the
// old bytes in one place all the same. Whatever that place is, it is read.
func TestEraseKeeps(t *testing.T) {
	shell := oneShell(t)
	for name, c := range map[string]struct {
		from       int64
		why        string
		unbootable bool
	}{
		"the table":            {0, "it is not empty at byte 0, after it was overwritten", false},
		"the last sector":      {64*labMiB - 512, "it is not empty at byte 62914560, after it was overwritten", false},
		"a small partition":    {5*labMiB - 512, "it is not empty at byte 2097152, after it was overwritten", false},
		"where something was":  {1281 * 4096, "it is not empty at byte 5246976, after it was overwritten", true},
		"where nobody noticed": {-1, "after it was overwritten", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, b := two()
			l := newLab(t, shell, b)
			l.put(b, 1281*4096, []byte(labSecret))
			if c.from < 0 {
				// more places hold something than the record has
				for i := int64(0); i < 64; i++ {
					l.put(b, (128+256*i)*4096, []byte(labSecret))
				}
			}
			l.save = func(record string) error {
				from := c.from
				for i := int64(20); from < 0 && i < 60; i++ {
					if at := 128 + 256*i; !strings.Contains(record, fmt.Sprintf(",%d,", at)) {
						from = at * 4096
					}
				}
				l.write("keeps.sdb", fmt.Sprintf("%d %d\n", from, from+512))
				l.save = nil
				return nil
			}
			s, err := l.until(finished)
			if !errors.Is(err, ErrFailed) || !strings.HasSuffix(s.Disks[0].Reason, c.why) || s.Disks[0].Phase != EraseFailed || s.Finished || s.Unbootable != c.unbootable {
				t.Errorf("%v %+v", err, s)
			}
			os.Remove(l.path("keeps.sdb"))
			if s, err := l.until(finished); err != nil || !s.Unbootable {
				t.Errorf("%v %+v", err, s)
			}
			l.blank(b)
		})
	}
	t.Run("a discard", func(t *testing.T) {
		t.Parallel()
		a, _ := two()
		l := newLab(t, shell, a)
		l.put(a, 1281*4096, []byte(labSecret))
		l.write("mode.sda", "spares\n")
		l.write("spares.sda", "1281 1\n")
		if s, err := l.until(finished); err != nil || !s.Unbootable {
			t.Errorf("%v %+v", err, s)
		}
		l.blank(a)
		if n := l.written(); n != 4+2+4 {
			t.Errorf("%d writes, not the ends, two small partitions, two discards and four pieces", n)
		}
	})
}

// left gives a disk a discard that leaves these places as they are, and
// something in each: the first byte and the bytes of each, whole blocks.
func (l *lab) left(d *labDisk, mode string, places ...[2]int64) {
	l.t.Helper()
	text := ""
	for _, p := range places {
		l.put(d, p[0], bytes.Repeat([]byte(labSecret+" and more"), int(p[1])/len(labSecret+" and more")))
		text += fmt.Sprintln(p[0]/4096, p[1]/4096)
	}
	l.write("mode."+d.name, mode+"\n")
	l.write("spares."+d.name, text)
}

// labLeft are the last 64 KiB before each 16 MiB of a disk of 64, but the last
// ones: what a virtual disk left of a discard, and nobody saw.
var labLeft = [][2]int64{{16*labMiB - 65536, 65536}, {32*labMiB - 65536, 65536}, {48*labMiB - 65536, 65536}}

// TestEraseLeft: a discard leaves something where no quick look finds it, as a
// virtual disk does beside the borders of the kernel's requests. It is made in
// steps, so that nothing is left there. What is left all the same is found,
// with a dd that finds it by itself and with one that does not, and it alone is
// overwritten. With the second one no place costs the reading of a whole piece.
func TestEraseLeft(t *testing.T) {
	shell := oneShell(t)
	every := func(from, to int64) (all [][2]int64) {
		// (the quick look is at the middle of each MiB, and at its beginning)
		for at := from; at < to; at += labMiB {
			all = append(all, [2]int64{at + 300<<10, 4096})
		}
		return all
	}
	for name, c := range map[string]struct {
		mode    string
		places  [][2]int64
		noSteps bool
		writes  int   // more than its ends and two small partitions
		slowly  int64 // the most MiB that the second dd reads in large pieces
	}{
		"in steps":    {"blocks", labLeft, false, 0, 64},
		"no steps":    {"blocks", labLeft, true, 3, 64},
		"always":      {"spares", labLeft, false, 3, 64},
		"one block":   {"spares", [][2]int64{{41*labMiB - 4096, 4096}}, false, 1, 64},
		"at the ends": {"spares", [][2]int64{{8*labMiB - 4096, 8192}, {16*labMiB - 4096, 8192}}, false, 4, 64},
		// four in each piece are not too many; from the fifth on all the rest is
		// overwritten: twelve MiB, and two pieces
		"a few": {"spares", append(every(5*labMiB, 9*labMiB), every(28*labMiB, 32*labMiB)...), false, 8, 64 + 16},
		"many":  {"spares", append(every(5*labMiB, 9*labMiB), every(16*labMiB, 60*labMiB)...), false, 4 + 4 + 3, 64 + 8},
	} {
		for _, quick := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/%v", name, quick), func(t *testing.T) {
				t.Parallel()
				a, _ := two()
				l := newLab(t, shell, a)
				l.left(a, c.mode, c.places...)
				if !quick {
					l.write("no-sparse", "")
				}
				if c.noSteps {
					l.write("no-steps", "")
				}
				if s, err := l.until(finished); err != nil || !s.Unbootable || s.Done != s.Total {
					t.Errorf("%v %+v", err, s)
				}
				l.blank(a)
				if got := [2]int{l.did("dd", "sda"), l.did("blkdiscard", "sda")}; got != [2]int{4 + c.writes, 2} {
					t.Errorf("%d writes and discards, not %d and 2", got, 4+c.writes)
				}
				if n := l.read(a) / labMiB; !quick && n > c.slowly {
					t.Errorf("%d MiB were read, and %d are enough", n, c.slowly)
				}
			})
		}
	}
}

// TestEraseSteps: a discard is made in steps that end at borders, as large as
// they are noted. What is smaller in the kernel goes side by side there; only
// where its requests would not end at the borders the steps are smaller too.
func TestEraseSteps(t *testing.T) {
	t.Parallel()
	for most, want := range map[string]string{
		"2147450880": "16777216", "16777216": "16777216", "16776704": "8388608", "5000000": "4194304", "1000000": "1048576", "4194304": "16777216", "4096": "16777216",
	} {
		t.Run(most, func(t *testing.T) {
			t.Parallel()
			a, _ := two()
			a.size = 72 * labMiB
			l := newLab(t, oneShell(t), a)
			l.write("sys/class/block/sda/queue/discard_max_bytes", most+"\n")
			if _, err := l.until(finished); err != nil {
				t.Fatal(err)
			}
			l.blank(a)
			got, _ := os.ReadFile(l.path("discards"))
			if want := fmt.Sprintf("sda %s 0 33554432\nsda %s 33554432 33554432\nsda %s 67108864 8388608\n", want, want, want); string(got) != want {
				t.Errorf("the discards, as step, first byte and bytes:\n%snot\n%s", got, want)
			}
		})
	}
}

// TestEraseReadCutOff: an erase is ended while it reads a disk back. The next
// one reads it from the beginning, without another discard, and finds what is
// left behind the place where the first one was; the caller sees how far it is.
func TestEraseReadCutOff(t *testing.T) {
	shell := oneShell(t)
	for _, how := range []string{"ended", "restarted", "cut off as it overwrites", "ended twice"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			a, b := two()
			disks := []*labDisk{a}
			if how == "ended twice" {
				b.discard, disks = true, []*labDisk{a, b}
			}
			l := newLab(t, shell, disks...)
			l.left(a, "spares", labLeft...)
			l.write("slow-read", "0.5")
			if how == "cut off as it overwrites" {
				// (its ends, two small partitions, two discards and the first place)
				l.write("stop-at", "8")
				l.write("half", "1")
			}
			reads := func(s EraseState) bool {
				d := s.Disks[0]
				return s.Unbootable && d.Phase == EraseReadBack && d.Done > 0 && d.Done < d.Total && !s.Finished
			}
			if s, err := l.until(reads); err != nil {
				t.Fatalf("%v %+v", err, s)
			}
			switch how {
			case "ended":
				if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
					t.Fatal(err)
				}
			case "restarted":
				if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
					t.Fatal(err)
				}
				l.restart()
			case "ended twice":
				// (the second time before it reads anything: it waits for the
				// other disk, which hangs in its small partitions)
				if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
					t.Fatal(err)
				}
				l.write("stuck.sdb", fmt.Sprintln(labMiB, 2*labMiB))
				waits := func(EraseState) bool {
					_, err := os.Stat(l.path("run/ump-erase/at.4.1"))
					return err == nil
				}
				if s, err := l.until(waits); err != nil {
					t.Fatalf("%v %+v", err, s)
				}
				if s, err := l.erase(); err != nil || s.Disks[0].Phase != EraseReadBack {
					t.Errorf("%v %+v", err, s)
				}
				if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
					t.Fatal(err)
				}
				os.Remove(l.path("stuck.sdb"))
			default:
				l.ends()
				l.heal()
			}
			if !strings.Contains(l.saved, `"phase":"read-back"`) {
				t.Errorf("the record: %s", l.saved)
			}
			os.Remove(l.path("slow-read"))
			os.Remove(l.path("read.sda"))
			discards := l.did("blkdiscard", "sda")
			if s, err := l.until(finished); err != nil || !s.Unbootable || s.Done != s.Total {
				t.Errorf("%v %+v", err, s)
			}
			for _, d := range disks {
				l.blank(d)
			}
			if n := l.did("blkdiscard", "sda"); n != discards {
				t.Errorf("%d discards after %d", n, discards)
			}
			data, _ := os.ReadFile(l.path("read.sda"))
			if !strings.Contains(string(data), fmt.Sprintln(0, 16*labMiB)) || strings.Contains(l.saved, `"zeros"`) {
				t.Errorf("it was not read from the beginning, or overwritten as a whole:\n%s%s", data, l.saved)
			}
		})
	}
}

// TestEraseLeftUnread: a place cannot be read after the discard, or keeps what
// it has. It is overwritten, and read then. Where that does not help, the disk is
// not erased; all the rest of it is. The next call comes to the same end, also
// after a cut, and with no more than the record, until the place is empty.
func TestEraseLeftUnread(t *testing.T) {
	shell := oneShell(t)
	const at = 40*labMiB + 8192
	part := fmt.Sprintf("%d %d\n", at, at+4096)
	for name, c := range map[string]struct {
		files []string
		why   string
	}{
		"and is then":      {[]string{"unreadable"}, ""},
		"and not written":  {[]string{"unreadable", "unwritten"}, "Input/output error"},
		"and never":        {[]string{"unreadable", "stays"}, "zeros were written there, and it cannot be read"},
		"and keeps it":     {[]string{"keeps"}, "zeros were written there, and it is not empty"},
		"nor by either dd": {[]string{"unreadable", "unwritten", "no-sparse"}, "Input/output error"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, _ := two()
			l := newLab(t, shell, a)
			l.left(a, "spares", [2]int64{at, 4096}, [2]int64{60*labMiB - 4096, 4096})
			for _, f := range c.files {
				if f == "no-sparse" {
					l.write(f, "")
				} else {
					l.write(f+".sda", part)
				}
			}
			if c.why == "" {
				if s, err := l.until(finished); err != nil || l.did("dd", "sda") != 4+2 {
					t.Errorf("%v %+v, %d writes", err, s, l.did("dd", "sda"))
				}
				if _, err := os.Stat(l.path("unreadable.sda")); err == nil {
					t.Error("the place that could not be read was not overwritten")
				}
				l.blank(a)
				return
			}
			fails := func(when string) {
				t.Helper()
				s, err := l.until(finished)
				why := "1 MiB could not be overwritten, the first at byte 41943040: " + c.why + "; the rest was overwritten"
				if d := s.Disks[0]; !errors.Is(err, ErrFailed) || d.Phase != EraseFailed || d.Reason != why || d.Done != 40*labMiB || s.Finished {
					t.Errorf("%s: %v %+v", when, err, s)
				}
				rest := l.bytes(a)
				clear(rest[40*labMiB : 41*labMiB])
				if i := bytes.IndexFunc(rest, func(r rune) bool { return r != 0 }); i >= 0 {
					t.Errorf("%s: the rest of the disk is not blank: something is at byte %d", when, i)
				}
			}
			fails("at first")
			fails("once more")
			for n := 1; n <= 2; n++ {
				l.cutAt(l.written() + 4 + n)
				fails(fmt.Sprintf("after a cut at piece %d", n))
			}
			for _, f := range c.files {
				os.Remove(l.path(f + ".sda"))
			}
			if s, err := l.until(finished); err != nil || !s.Unbootable {
				t.Errorf("%v %+v", err, s)
			}
			l.blank(a)
		})
	}
}

// cutAt ends the rescue system after a write, the one of this number. The caller
// looks all the time, and each write takes a while.
func (l *lab) cutAt(n int) {
	l.t.Helper()
	l.write("late.sda", "")
	l.write("stop-at", strconv.Itoa(n))
	for start := time.Now(); l.written() < n; time.Sleep(10 * time.Millisecond) {
		if s, err := l.erase(); err != nil && l.written() < n || time.Since(start) > time.Minute {
			l.t.Fatalf("there is no write %d: %v %+v", n, err, s)
		}
	}
	l.ends()
	l.restart()
	os.Remove(l.path("late.sda"))
}

// TestEraseLeftCutOff: the erase that finds a place which keeps what it has is
// cut off, as it overwrites that or the rest of the disk. The next one knows of
// the place.
func TestEraseLeftCutOff(t *testing.T) {
	shell := oneShell(t)
	const at = 20*labMiB + 8192
	// its ends, two small partitions, two discards and the place; then the pieces
	for n := 7; n <= 7+3; n++ {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			t.Parallel()
			a, _ := two()
			l := newLab(t, shell, a)
			l.left(a, "spares", [2]int64{at, 4096})
			l.write("keeps.sda", fmt.Sprintf("%d %d\n", at, at+4096))
			l.cutAt(n)
			if s, err := l.until(finished); !errors.Is(err, ErrFailed) || s.Disks[0].Done != 20*labMiB || s.Finished {
				t.Errorf("%v %+v", err, s)
			}
			os.Remove(l.path("keeps.sda"))
			if s, err := l.until(finished); err != nil || !s.Unbootable {
				t.Errorf("%v %+v", err, s)
			}
			l.blank(a)
		})
	}
}

// TestEraseForgets: a disk that has a discard in a memory which goes with its
// power, until it is told to keep it.
func TestEraseForgets(t *testing.T) {
	t.Parallel()
	a, _ := two()
	l := newLab(t, oneShell(t), a)
	l.write("mode.sda", "forgets\n")
	if _, err := l.until(finished); err != nil {
		t.Fatal(err)
	}
	if n := l.did("blkdiscard", "sda"); n != 2 {
		t.Errorf("%d discards", n)
	}
	l.restart()
	l.blank(a)
}

// TestEraseProofGone: a disk lies about its discard and is overwritten, until
// the rescue system goes down. The caller did not see that, and what its
// record knows of the disk is overwritten by now: a discard would prove
// nothing any more.
func TestEraseProofGone(t *testing.T) {
	t.Parallel()
	a, _ := two()
	l := newLab(t, oneShell(t), a)
	l.write("mode.sda", "lies\n")
	l.write("stop-at", "7")
	first := ""
	l.save = func(record string) error {
		if first == "" {
			first = record
		}
		return nil
	}
	if _, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) {
		t.Fatal(err)
	}
	l.ends()
	if !strings.Contains(first, `"known":true`) || !strings.Contains(first, `"places":[1280]`) {
		t.Fatalf("the first record: %s", first)
	}
	l.restart()
	l.saved = first
	if s, err := l.until(finished); err != nil || !s.Unbootable {
		t.Fatalf("%v %+v", err, s)
	}
	l.blank(a)
	if n := l.did("blkdiscard", "sda"); n != 0 {
		t.Errorf("%d discards that prove nothing", n)
	}
}

// TestEraseRecordFound: the caller lost its record, and the rescue system
// still has that of the erase and how far it came: it goes on there.
func TestEraseRecordFound(t *testing.T) {
	t.Parallel()
	_, b := two()
	l := newLab(t, oneShell(t), b)
	l.write("stop-at", "7")
	if _, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) {
		t.Fatal(err)
	}
	l.ends()
	l.heal()
	l.saved = ""
	if s, err := l.until(finished); err != nil || !s.Unbootable {
		t.Fatalf("%v %+v", err, s)
	}
	l.blank(b)
	// (the third piece was written, and not noted)
	if n := l.written() - 7; n != 4+2 {
		t.Errorf("%d writes, not the four at the beginning and two pieces", n)
	}
}

// TestEraseHangs: a disk does not answer any more. The others are looked at
// and erased without it, and StopErase ends what waits for it.
func TestEraseHangs(t *testing.T) {
	for name, shell := range eraseShells(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := two()
			l := newLab(t, shell, a, b)
			l.short = true
			l.write("hangs.sdb", "")
			s, err := l.until(func(s EraseState) bool { return s.Disks[0].Phase == EraseDone })
			if err != nil || s.Finished || s.Unbootable || s.Disks[1].Phase != EraseWaiting {
				t.Errorf("%v %+v", err, s)
			}
			l.blank(a)
			if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
				t.Error(err)
			}
			l.ends()
			os.Remove(l.path("hangs.sdb"))
			if s, err := l.until(finished); err != nil || !s.Unbootable {
				t.Errorf("%v %+v", err, s)
			}
			l.blank(b)
		})
	}
}

// TestEraseHangsFirst: a disk hangs when what starts the old system is to go.
// The others go on without it, and wait for it only once.
func TestEraseHangsFirst(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	l.short = true
	l.table(b, 512, 0, b.size, labTalos(b.size)...)
	before := l.bytes(b)
	l.write("stuck.sdb", "")
	s, err := l.until(func(s EraseState) bool { return s.Disks[0].Phase == EraseDone })
	if err != nil || s.Finished || s.Unbootable || s.Disks[1].Phase != EraseWaiting {
		t.Errorf("%v %+v", err, s)
	}
	l.blank(a)
	pid, _ := os.ReadFile(l.path("run/ump-erase/pid"))
	sleeps, _ := os.ReadFile(l.path("sleeps"))
	if n := bytes.Count(sleeps, pid); n < 100 || n >= 200 {
		t.Errorf("the erase waited %d times, not the 150 or so of one step", n)
	}
	if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
		t.Error(err)
	}
	if !bytes.Equal(before, l.bytes(b)) {
		t.Error("something was written to the disk that hangs")
	}
	os.Remove(l.path("stuck.sdb"))
	if s, err := l.until(finished); err != nil || !s.Unbootable {
		t.Errorf("%v %+v", err, s)
	}
	l.blank(b)
}

// TestEraseLeftAlone: the shell that opens the gates dies, and it alone, while
// one disk still waits for the other. Nothing more goes on the first then: what
// starts the old system may be on the other still.
func TestEraseLeftAlone(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	for _, d := range l.disks {
		l.table(d, 512, 0, d.size, labTalos(d.size)...)
	}
	l.write("stuck.sdb", "")
	if _, err := l.erase(); err != nil {
		t.Fatal(err)
	}
	wait := func(what string, is func() bool) {
		t.Helper()
		for start := time.Now(); !is(); time.Sleep(10 * time.Millisecond) {
			if time.Since(start) > time.Minute {
				t.Fatal(what)
			}
		}
	}
	there := func(name string) bool { _, err := os.Stat(l.path(name)); return err == nil }
	wait("sda does not come to the second gate", func() bool { return there("run/ump-erase/at.2.1") })
	pid, _ := os.ReadFile(l.path("run/ump-erase/pid"))
	if err := exec.Command("/bin/kill", "-KILL", strings.TrimSpace(string(pid))).Run(); err != nil {
		t.Fatal(err)
	}
	wait("sda does not come to an end", func() bool { return there("run/ump-erase/at.4.1") })
	writes, _ := os.ReadFile(l.path("writes"))
	if n := bytes.Count(writes, []byte("begins sda ")); n != 3 {
		t.Errorf("%d writes to sda, and not its first three:\n%s", n, writes)
	}
}

// TestEraseUnfitLater: a disk answers when the others have gone on without it,
// and cannot be erased. Nobody waits for it at any gate after that, and what was
// known of it stays so: the place where it took no zeros in an erase before.
func TestEraseUnfitLater(t *testing.T) {
	shell := oneShell(t)
	for name, spot := range map[string]int64{"at first": 0, "once more": 40 * labMiB} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := two()
			l := newLab(t, shell, a, b)
			l.short = true
			if spot > 0 {
				l.write("unwritten.sda", fmt.Sprintln(spot, spot+4096))
				l.write("unwritten.sdb", fmt.Sprintln(spot, spot+4096))
				if s, err := l.until(finished); !errors.Is(err, ErrFailed) || s.Disks[1].Done != spot {
					t.Errorf("%v %+v", err, s)
				}
				os.Remove(l.path("unwritten.sda"))
				os.Remove(l.path("unwritten.sdb"))
			}
			l.write("busy.sdb", "")
			l.write("silent.sdb", "")
			before := l.bytes(b)
			s, err := l.until(func(s EraseState) bool {
				if _, err := os.Stat(l.path("run/ump-erase/gate.1")); err == nil {
					os.Remove(l.path("silent.sdb"))
				}
				return s.Disks[0].Phase == EraseDone && s.Disks[1].Phase == EraseFailed
			})
			l.blank(a)
			pid, _ := os.ReadFile(l.path("run/ump-erase/pid"))
			sleeps, _ := os.ReadFile(l.path("sleeps"))
			if n := bytes.Count(sleeps, pid); n < 100 || n >= 200 {
				t.Errorf("the erase waited %d times, not the 100 or so of the first gate", n)
			}
			if s.Finished || s.Unbootable != (spot > 0) || s.Disks[1].Phase != EraseFailed || s.Disks[1].Done != spot || !strings.Contains(s.Disks[1].Reason, "something uses sdb") {
				t.Errorf("%v %+v", err, s)
			}
			if !bytes.Equal(before, l.bytes(b)) {
				t.Error("something was written to the disk that is used")
			}
		})
	}
}

// TestEraseStartHangs: what closes the disks does not come back. The call says
// so after a while, and nothing is written; every other call sees what is
// waited for, and StopErase says when that does not end either.
func TestEraseStartHangs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	l.short = true
	l.write("proc/self/mountinfo", "22 1 0:5 / / rw - rootfs rootfs rw\n30 22 8:3 / /mnt/a rw - ext4 /dev/sda3 rw\n")
	l.tool("umount", labHangs)
	before := l.all()
	_, err := l.erase()
	l.refused(before, err, "umount of /mnt/a has not come to its end after 40 seconds")

	// a program that not even that can end: it has the lock
	hold := exec.Command("/bin/sh", "-c", "exec 9>>run/ump-erase/lock; flock -n 9 || exit 1; echo locked; exec '"+l.look("sleep")+"' 1000")
	hold.Dir, hold.Env = l.root, []string{"PATH=" + l.path("bin")}
	out, err := hold.StdoutPipe()
	if err == nil {
		err = hold.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { hold.Process.Kill(); hold.Wait() }()
	if text := make([]byte, 6); true {
		if _, err := io.ReadFull(out, text); err != nil {
			t.Fatal(err)
		}
	}
	l.write("run/ump-erase/start", "100 - umount of /mnt/a\n")
	if s, err := l.erase(); err != nil || s.Unbootable || s.Finished || s.Disks[0].Phase != EraseWaiting {
		t.Errorf("%v %+v", err, s)
	}
	l.write("proc/uptime", "520.50 50.00\n")
	if _, err := l.erase(); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "has been starting for 7 minutes, and waits for umount of /mnt/a") {
		t.Error(err)
	}
	if err := StopErase(ctx, l.r.e, &l.cp); !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "it waits for umount of /mnt/a") {
		t.Error(err)
	}
	hold.Process.Kill()
	hold.Wait()
	if err := StopErase(ctx, l.r.e, &l.cp); err != nil {
		t.Error(err)
	}
	if l.written() > 0 || !slices.EqualFunc(before, l.all(), bytes.Equal) {
		t.Errorf("something was written (%d times)", l.written())
	}
}

// TestEraseNotRead: a disk that cannot be read is overwritten, and does not
// count as erased.
func TestEraseNotRead(t *testing.T) {
	t.Parallel()
	a, b := two()
	l := newLab(t, oneShell(t), a, b)
	l.write("unread.sda", "")
	s, err := l.until(finished)
	if !errors.Is(err, ErrFailed) || s.Unbootable || s.Disks[0].Phase != EraseFailed || s.Disks[1].Phase != EraseDone {
		t.Errorf("%v %+v", err, s)
	}
	l.blank(b)
	os.Remove(l.path("unread.sda"))
	if s, err := l.until(finished); err != nil || !s.Unbootable {
		t.Errorf("%v %+v", err, s)
	}
	l.blank(a)
}

// TestEraseReadLater: a disk could not be read when its erase was asked for.
// What it has once it can be read is what the erase is for, and what somebody
// installs after that is not.
func TestEraseReadLater(t *testing.T) {
	t.Parallel()
	_, b := two()
	l := newLab(t, oneShell(t), b)
	refs := []disks.DiskRef{b.ref()}
	l.write("busy.sdb", "")
	l.write("unread.sdb", "")
	for range 2 {
		if _, err := l.erase(); !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "something uses sdb") {
			t.Fatal(err)
		}
		os.Remove(l.path("unread.sdb"))
	}
	os.Remove(l.path("busy.sdb"))
	b.table = "77777777-6f70-4812-93a4-b5c6d7e8f900"
	l.fill(b)
	before := l.all()
	job := l.job()
	job.Disks = refs
	_, err := Erase(context.Background(), l.r.e, &l.cp, job)
	l.refused(before, err, "somebody has written something new to /dev/sdb since its erase was asked for")
}

// TestEraseLostRecord: the record of an erase that was cut off is gone, and
// with it where the partitions were: a discard proves nothing then.
func TestEraseLostRecord(t *testing.T) {
	t.Parallel()
	a, _ := two()
	l := newLab(t, oneShell(t), a)
	l.write("mode.sda", "lies\n")
	l.write("stop-at", "2")
	if _, err := l.erase(); err != nil && !errors.Is(err, ErrFailed) {
		t.Fatal(err)
	}
	l.ends()
	l.restart()
	l.saved, l.lost = "", true
	if s, err := l.until(finished); err != nil || !s.Unbootable {
		t.Fatalf("%v %+v", err, s)
	}
	l.blank(a)
	if n := l.written(); n != 2+4 {
		t.Errorf("%d writes, not its ends and four pieces", n)
	}
}

// TestEraseWrittenSince: somebody writes to a disk after it was erased. It is
// not erased once more without a new job; one that was half-way is erased
// from the beginning.
func TestEraseWrittenSince(t *testing.T) {
	t.Parallel()
	a, b := two()
	b.size = 256 * labMiB
	l := newLab(t, oneShell(t), a, b)
	l.write("slow", "0.6")
	if s, err := l.until(func(s EraseState) bool { return s.Disks[0].Phase == EraseDone && s.Disks[1].Done > 0 }); err != nil || s.Finished {
		t.Fatalf("%v %+v", err, s)
	}
	if err := StopErase(context.Background(), l.r.e, &l.cp); err != nil {
		t.Fatal(err)
	}
	os.Remove(l.path("slow"))
	l.partitions(b)
	l.fill(b)
	if s, err := l.until(finished); err != nil {
		t.Fatalf("%v %+v", err, s)
	}
	l.blank(b)

	l.restart()
	l.partitions(a)
	l.fill(a)
	before, n := l.all(), l.written()
	_, err := l.erase()
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "/dev/sda was erased, and somebody has written to it since") || l.written() != n || !slices.EqualFunc(before, l.all(), bytes.Equal) {
		t.Errorf("%v, %d writes after %d", err, l.written(), n)
	}
	l.saved = ""
	if s, err := l.until(finished); err != nil {
		t.Fatalf("%v %+v", err, s)
	}
	l.blank(a)
}

// TestEraseWrittenUnseen: the erase came to its end, and somebody wrote to
// the disk before a call saw that.
func TestEraseWrittenUnseen(t *testing.T) {
	t.Parallel()
	a, _ := two()
	l := newLab(t, oneShell(t), a)
	l.write("slow", "0.6")
	if s, err := l.erase(); err != nil || s.Finished {
		t.Fatalf("%v %+v", err, s)
	}
	l.ends()
	l.partitions(a)
	l.fill(a)
	before, n := l.all(), l.written()
	s, err := l.erase()
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "somebody has written to it since") || s.Finished || s.Unbootable || l.written() != n || !slices.EqualFunc(before, l.all(), bytes.Equal) {
		t.Errorf("%v %+v, %d writes after %d", err, s, l.written(), n)
	}
}

// TestEraseCloses: what the rescue system opened on the disks is closed from
// the top down before the first write, and nothing that is on another disk.
func TestEraseCloses(t *testing.T) {
	for name, shell := range eraseShells(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := two()
			c := &labDisk{name: "sdc", serial: "ZC1OTHER"}
			l := newLab(t, shell, a, b, c)
			// an array of a and b, a volume group on it with a volume that is
			// mounted and one that is swapped to; a LUKS on b, swapped to, whose
			// name is no link; a btrfs of a and b; and an array and a file
			// system on c alone
			for _, x := range []string{
				"sda/sda3/holders/md127", "sdb/sdb3/holders/md127", "md127/slaves/sda3", "md127/slaves/sdb3",
				"md127/holders/dm-0", "dm-0/slaves/md127", "md127/holders/dm-1", "dm-1/slaves/md127",
				"sdb/sdb2/holders/dm-2", "dm-2/slaves/sdb2", "sdc/sdc3/holders/md5", "md5/slaves/sdc3",
			} {
				l.write("sys/class/block/"+x+"/x", "")
			}
			for x, dev := range map[string]string{"md127": "9:127", "dm-0": "253:0", "dm-1": "253:1", "dm-2": "253:2", "md5": "9:5"} {
				l.write("sys/class/block/"+x+"/dev", dev+"\n")
				if strings.HasPrefix(x, "dm-") {
					l.write("sys/class/block/"+x+"/dm/name", "vg-"+x+"\n")
				}
			}
			l.write("sys/fs/btrfs/3f1c/devices/sda1/x", "")
			l.write("sys/fs/btrfs/3f1c/devices/sdb1/x", "")
			l.write("proc/self/mountinfo", `22 1 0:5 / / rw - rootfs rootfs rw
30 22 253:0 / /mnt/root rw - ext4 /dev/mapper/vg-root rw
31 30 253:0 /srv /mnt/root/srv\040a rw - ext4 /dev/mapper/vg-root rw
32 22 0:40 / /mnt/btrfs rw - btrfs /dev/sdb1 rw
33 22 9:5 / /mnt/other rw - xfs /dev/md5 rw
`)
			l.write("proc/swaps", "Filename\tType\tSize\tUsed\tPriority\n/dev/dm-1 partition 3072 0 -2\n/dev/mapper/vg-dm-2 partition 3072 0 -4\n/dev/md5 partition 3072 0 -3\n")
			l.tool("umount", `echo "umount $*" >>"$M/log"
at=$(printf %s "$1" | sed 's/ /\\040/g') awk '$5 != ENVIRON["at"]' "$M/proc/self/mountinfo" >"$M/mounts" && cat "$M/mounts" >"$M/proc/self/mountinfo"`)
			l.tool("swapoff", `echo "swapoff $*" >>"$M/log"`)
			l.tool("udevadm", ``)
			l.tool("dmsetup", `echo "dmsetup $*" >>"$M/log"; rm -rf "$M/sys/class/block/${2#vg-}" "$M"/sys/class/block/*/holders/"${2#vg-}" "$M"/sys/class/block/*/*/holders/"${2#vg-}"`)
			l.tool("mdadm", `[ ! -d "$M/sys/class/block/md127/holders/dm-0" ] || exit 1
echo "mdadm $*" >>"$M/log"; rm -rf "$M/sys/class/block/${2##*/}" "$M"/sys/class/block/*/*/holders/"${2##*/}"`)
			before := l.bytes(c)
			if s, err := l.until(finished, a, b); err != nil {
				t.Fatalf("%v %+v", err, s)
			}
			log, _ := os.ReadFile(l.path("log"))
			lines := strings.Split(strings.TrimSpace(string(log)), "\n")
			want := []string{"swapoff /dev/dm-1", "swapoff /dev/mapper/vg-dm-2", "umount /mnt/btrfs", "umount /mnt/root/srv a", "umount /mnt/root", "dmsetup remove vg-dm-0", "dmsetup remove vg-dm-1", "dmsetup remove vg-dm-2", "mdadm --stop /dev/md127"}
			var once []string
			for _, x := range lines {
				if !slices.Contains(once, x) {
					once = append(once, x)
				}
			}
			if !slices.Equal(once, want) {
				t.Errorf("closed:\n%s\nwant\n%s", strings.Join(once, "\n"), strings.Join(want, "\n"))
			}
			if !bytes.Equal(before, l.bytes(c)) {
				t.Error("a disk that nobody named was written to")
			}
		})
	}
}
