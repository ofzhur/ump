#!/usr/bin/env bash
# Erase disks in QEMU with the library (pkg/install, TestEraseInQEMU), and
# read them back with another program, on this side of the machine, which
# looks for the secrets that were planted there. The UMP rescue system stands
# for a provider's. Its disks are new files:
#
#   a   takes a discard              b   says that it does, and does nothing
#   c   knows no discard             d   NVMe with sectors of 4 KiB
#   e   is not named: it stays byte for byte what it was
#   f   has no serial number
#
#   whole     they have an old system: a volume group with swap, a mirror on b
#             and c, btrfs and xfs, all of it open and mounted. a and d need
#             no zeros, b, c do
#   cut       the erase is killed at every write that there is, after it or
#             half-way; every second time what the rescue system knew of it is
#             lost too
#   power     the plug is pulled in the middle, again and again, and the
#             disks change their names at each start
#   forgets   the plug is pulled right after the end, on a disk that keeps
#             what it discarded in its memory until it is told to write it
#             down (a qcow2)
#   two       two callers at once: one erase. One that is ended: nothing
#             writes any more, and the next call goes on
#   node      the disk of a Talos node (NODE), on each kind of disk: once it is
#             "unbootable" neither firmware starts anything from it, and
#             nothing of its small partitions is left; at the end every byte
#             is zero
#
# Usage: test-erase.sh [CASE...]   (default: every case, node only with NODE)
# Needs the rescue image in images/rescue/out/<arch>; qemu-system-<arch>,
# qemu-img, ssh, python3, jq and go. node is for amd64.
# Environment: ARCH (default this machine's), RESCUE (the image's directory),
# MEM (MB, default 2048), TIMEOUT (s, default 300), NODE (a disk image of a
# Talos node that has run; it is only read), WORDS (a file with words of its
# machine configuration that must not be found, a line each), LOGS (a
# directory that gets what was said; default none). The work directory is made
# under TMPDIR (default /tmp), needs 10 GB (node: twice the size of NODE), and
# is removed at the end; KEEP=1 leaves it.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
ARCH="${ARCH:-$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')}"
RESCUE="${RESCUE:-$HERE/rescue/out/$ARCH}"
MEM="${MEM:-2048}" TIMEOUT="${TIMEOUT:-300}" NODE="${NODE:-}" WORDS="${WORDS:-}"
[ $# -gt 0 ] || { set -- whole cut power forgets two; [ -z "$NODE" ] || set -- "$@" node; }
for t in qemu-img ssh ssh-keygen python3 jq go; do command -v "$t" >/dev/null || { echo "test-erase.sh: $t is missing" >&2; exit 2; }; done
[ -f "$RESCUE/vmlinuz" ] && [ -f "$RESCUE/initrd.zst" ] || { echo "test-erase.sh: no rescue image in $RESCUE" >&2; exit 2; }
case "$ARCH" in
arm64)
	qemu=qemu-system-aarch64; console=ttyAMA0; machine=(-M virt -cpu cortex-a72)
	if [ "$(uname -s)" = Darwin ] && [ "$(uname -m)" = arm64 ]; then machine=(-M virt -accel hvf -cpu host)
	elif [ "$(uname -m)" = aarch64 ] && [ -w /dev/kvm ]; then machine=(-M virt -accel kvm -cpu host); fi
	;;
amd64)
	qemu=qemu-system-x86_64; console=ttyS0; machine=(-M q35 -cpu max)
	if [ "$(uname -m)" = x86_64 ] && [ -w /dev/kvm ]; then machine=(-M q35 -accel kvm -cpu host); fi
	;;
*) echo "test-erase.sh: unsupported architecture $ARCH" >&2; exit 2 ;;
esac
command -v "$qemu" >/dev/null || { echo "test-erase.sh: $qemu is missing" >&2; exit 2; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/ump-erase-test.XXXXXX")"
WORK="$(cd "$WORK" && pwd -P)"
qemu_pid=""
halt() {
	[ -n "$qemu_pid" ] || return 0
	kill -KILL "$qemu_pid" 2>/dev/null || true
	wait "$qemu_pid" 2>/dev/null || true
	qemu_pid=""
}
finish() {
	halt
	if [ -n "${LOGS:-}" ]; then mkdir -p "$LOGS"; cp "$WORK"/*.log "$LOGS/" 2>/dev/null || true; fi
	if [ "${KEEP:-0}" = 1 ]; then echo "work directory: $WORK"; else rm -rf "$WORK"; fi
}
trap finish EXIT
ssh-keygen -q -t ed25519 -N '' -C ump-erase-test -f "$WORK/key"
port() { python3 -I -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])'; }
PORT="$(port)"
(cd "$ROOT" && go test -c -o "$WORK/library" ./pkg/install)

SECRET='planted-Talos-Secret-0815'
printf '%s\n' "$SECRET" >"$WORK/words"
case_=start
fail() { echo "FAILED  $case_: $*"; tail -n 30 "$WORK/said.log" 2>/dev/null || true; exit 1; }
ok() { echo "ok      $case_: $*"; }

# --- the second program ---------------------------------------------------------

# look FILE...: whether every byte of these files is zero, else where the
# first one is that is not
# look words WORDS FILE [OF]: how many of the words, a line each, are in the
# file; with OF only in what the small partitions of that disk were (by
# its GPT), and whether something is left there or in the first or last MiB
cat >"$WORK/look.py" <<'PY'
import re, struct, sys
MIB = 1 << 20
def parts(f):
    f.seek(512); h = f.read(92); at, = struct.unpack_from('<Q', h, 72); n, size = struct.unpack_from('<II', h, 80)
    assert h[:8] == b'EFI PART', 'no GPT'
    f.seek(at * 512); t = f.read(n * size)
    for i in range(n):
        e = t[i * size:(i + 1) * size]; a, b = struct.unpack_from('<QQ', e, 32)
        if any(e[:16]) and (b - a + 1) * 512 <= 256 * MIB: yield a * 512, (b - a + 1) * 512, e[56:128].decode('utf-16le').rstrip('\0')
def pieces(f, at, n):
    f.seek(at)
    while n > 0:
        b = f.read(min(n, 4 * MIB))
        if not b: break
        yield at, b
        at += len(b); n -= len(b)
def first(f, at, n):
    for a, b in pieces(f, at, n):
        if b.count(0) != len(b): return a + next(i for i, x in enumerate(b) if x)
if sys.argv[1] == 'words':
    words = {w for w in open(sys.argv[2], 'rb').read().split(b'\n') if w}
    # (one word anywhere; of many those that stand alone, or it takes hours)
    any_ = re.compile(b'|'.join(map(re.escape, words)) if len(words) == 1 else rb'[A-Za-z0-9+/=._-]{13,}')
    longest = max(map(len, words)); found = set()
    f = open(sys.argv[3], 'rb'); end = f.seek(0, 2)
    areas = [(0, end, 'disk')]
    if len(sys.argv) > 4:
        areas = [(0, MIB, 'begin'), (end - MIB, MIB, 'end'), *parts(open(sys.argv[4], 'rb'))]
        left = [n for a, l, n in areas if first(f, a, l) is not None]
        print('left:', ' '.join(left) or 'nothing')
    for at, n, _ in areas:
        tail = b''
        for _, b in pieces(f, at, n):
            if b.count(0) == len(b) and not tail: continue
            found.update(words.intersection(any_.findall(tail + b))); tail = b[-longest:]
    print('words:', len(found), 'of', len(words))
else:
    bad = 0
    for name in sys.argv[1:]:
        f = open(name, 'rb'); at = first(f, 0, f.seek(0, 2))
        if at is not None: bad = 1; print(name.rsplit('/', 1)[-1], 'has something at byte', at)
    sys.exit(bad)
PY
# blank DISK...: every byte of them is zero
blank() { local x l=(); for x in "$@"; do l+=("$WORK/$x.img"); done; python3 -I "$WORK/look.py" "${l[@]}" || fail "not every byte is zero"; }
# planted DISK...: the secret is there
planted() { local x; for x in "$@"; do [ "$(python3 -I "$WORK/look.py" words "$WORK/words" "$WORK/$x.img")" = "words: 1 of 1" ] || fail "the secret is not on disk $x"; done; }
sum() { python3 -I -c 'import hashlib, sys
print(hashlib.file_digest(open(sys.argv[1], "rb"), "sha256").hexdigest())' "$WORK/$1.img"; }

# --- the machine -----------------------------------------------------------------

new() { rm -f "$WORK/$1.img"; python3 -I -c 'import sys
open(sys.argv[1], "wb").truncate(int(sys.argv[2]) << 20)' "$WORK/$1.img" "$2"; }
new_disks() { new a 1536; new b 1536; new c 1536; new d 1024; new e 600; new f 1300; }
run() { ssh -i "$WORK/key" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -p "$PORT" root@127.0.0.1 "$@"; }
# boot DISK:KIND...: the rescue system with these disks, up to a shell.
# throttle is the most bytes that a disk writes in a second
throttle=0
boot() {
	local args=() x n waited=0 common
	halt
	for x in "$@"; do
		n="${x%%:*}"; common="file=$WORK/$n.img,format=raw,if=none,id=$n,cache=writeback,detect-zeroes=off"
		[ "$throttle" = 0 ] || common="$common,throttling.bps-write=$throttle"
		local serial="UMPTEST$(tr a-z A-Z <<<"$n")"
		case "${x#*:}" in
		true) args+=(-drive "$common,discard=unmap" -device "virtio-blk-pci,drive=$n,serial=$serial") ;;
		forgets) args+=(-drive "file=$WORK/$n.qcow2,format=qcow2,if=none,id=$n,cache=writeback,discard=unmap,pass-discard-request=off" -device "virtio-blk-pci,drive=$n,serial=$serial") ;;
		lies) args+=(-drive "$common,discard=ignore" -device "virtio-blk-pci,drive=$n,serial=$serial") ;;
		none) args+=(-drive "$common" -device "virtio-blk-pci,drive=$n,serial=$serial,discard=off,write-zeroes=off") ;;
		nvme) args+=(-drive "$common,discard=unmap" -device "nvme,drive=$n,serial=$serial,logical_block_size=4096,physical_block_size=4096") ;;
		bare) args+=(-drive "$common" -device "virtio-blk-pci,drive=$n") ;;
		esac
	done
	"$qemu" "${machine[@]}" -m "$MEM" -smp 2 -kernel "$RESCUE/vmlinuz" -initrd "$RESCUE/initrd.zst" \
		-append "console=$console ump.hostname=rescue ump.mac=52:54:00:ab:cd:02 ump.ip=10.0.2.15/24,10.0.2.2 ump.authorized_keys=$(base64 <"$WORK/key.pub" | tr -d '\n')" \
		-netdev "user,id=n0,restrict=on,hostfwd=tcp:127.0.0.1:$PORT-:22" -device virtio-net-pci,netdev=n0,mac=52:54:00:ab:cd:02 -device virtio-rng-pci "${args[@]}" \
		-serial "file:$WORK/serial.log" -monitor none -display none </dev/null >/dev/null 2>"$WORK/qemu.log" &
	qemu_pid=$!
	until run true 2>/dev/null </dev/null; do
		kill -0 "$qemu_pid" 2>/dev/null || { cat "$WORK/qemu.log"; fail "the machine stopped"; }
		waited=$((waited + 1)); [ "$waited" -lt "$TIMEOUT" ] || { tail -n 20 "$WORK/serial.log"; fail "the machine does not answer"; }
		sleep 1
	done
	run 'cat >/root/lib.sh' <<-'IN'
		# at DISK: its device now
		at() {
			local x s
			for x in $(lsblk -dnro PATH); do
				s="$(lsblk -dno SERIAL "$x" | tr -d ' ')"
				case $s in UMPTEST$(tr a-z A-Z <<<"$1")) echo "$x" ;; "") [ "$1" != f ] || [ "$(blockdev --getsize64 "$x" 2>/dev/null)" != 1363148800 ] || echo "$x" ;; esac
			done
		}
		part() { case $1 in *[0-9]) echo "$1p$2" ;; *) echo "$1$2" ;; esac; }
		secrets() { yes "$SECRET-$2" | head -c "$1" || true; }
		# talos DISK: the partitions of a Talos disk; the secret in META, STATE
		# and EPHEMERAL
		talos() {
			local d; d="$(at "$1")"
			sgdisk -Z "$d" >/dev/null 2>&1 || true
			sgdisk -n 1:0:+50M -c 1:EFI -t 1:ef00 -n 2:0:+1M -c 2:BIOS -n 3:0:+50M -c 3:BOOT -n 4:0:+1M -c 4:META -n 5:0:+100M -c 5:STATE -n 6:0:0 -c 6:EPHEMERAL "$d" >/dev/null
			blockdev --rereadpt "$d" 2>/dev/null || true; udevadm settle
			secrets 1048576 meta | dd of="$(part "$d" 4)" bs=1M iflag=fullblock oflag=direct status=none
			secrets 8388608 state | dd of="$(part "$d" 5)" bs=1M iflag=fullblock oflag=direct status=none
			secrets 8388608 data | dd of="$(part "$d" 6)" bs=1M iflag=fullblock oflag=direct status=none
			secrets 8388608 more | dd of="$(part "$d" 6)" bs=1M seek=200 iflag=fullblock oflag=direct status=none
		}
		# files FOLDER: a lot of them, with the secret all over
		files() { local i; for i in $(seq 60); do secrets 3000000 "file-$i" >"$1/file$i"; done; sync; }
	IN
}
in_rescue() { { echo "set -euo pipefail; SECRET='$SECRET'; . /root/lib.sh"; cat; } | run 'bash -s'; }

# library WHAT: what the library does (TestEraseInQEMU); its words in $WORK/said
library() {
	local rc=0
	env "UMP_QEMU_SSH=127.0.0.1:$PORT" "UMP_QEMU_KEY=$WORK/key" "UMP_QEMU_JOB=$WORK/job.json" "UMP_QEMU_DISKS=${DISKS:-}" "UMP_QEMU_ERASE=$1" \
		"$WORK/library" -test.run '^TestEraseInQEMU$' -test.v -test.timeout 40m >"$WORK/said" 2>&1 || rc=$?
	{ echo "=== $case_: $1"; cat "$WORK/said"; } >>"$WORK/said.log"
	! grep -qF "$SECRET" "$WORK/said" "$WORK/job.json" || fail "the secret is in what the library says or keeps"
	return $rc
}
said() { grep -q -- "$1" "$WORK/said"; }
ALL="a=UMPTESTA b=UMPTESTB c=UMPTESTC d=UMPTESTD f=1363148800"
KINDS="a:true b:lies c:none d:nvme e:true f:bare"

# --- the cases -------------------------------------------------------------------

case_whole() {
	local e x
	new_disks
	boot $KINDS
	in_rescue <<-'IN' || fail "the old system cannot be made"
		for x in a b c d e f; do talos $x; done
		mkdir -p /mnt/{a,b,d,e,f}
		a="$(part "$(at a)" 6)" b="$(part "$(at b)" 6)" c="$(part "$(at c)" 6)"
		wipefs -aq "$a" "$b" "$c"
		pvcreate -q -y "$a" >/dev/null; vgcreate -q old "$a" >/dev/null
		lvcreate -q -y -n swap -L 64M old >/dev/null; mkswap /dev/old/swap >/dev/null; swapon /dev/old/swap
		lvcreate -q -y -n data -L 900M old >/dev/null; mkfs.xfs -q /dev/old/data; mount /dev/old/data /mnt/a
		mdadm --create /dev/md/old --name=old --level=1 --raid-devices=2 --metadata=1.2 --assume-clean --run "$b" "$c" 2>/dev/null
		mkfs.ext4 -q /dev/md/old; mount /dev/md/old /mnt/b
		mkfs.btrfs -q -f "$(part "$(at d)" 6)" >/dev/null; mount "$(part "$(at d)" 6)" /mnt/d
		for x in e f; do mkfs.xfs -q -f "$(part "$(at $x)" 6)"; mount "$(part "$(at $x)" 6)" /mnt/$x; done
		for x in a b d e f; do files /mnt/$x; done
		umount /mnt/e; blockdev --flushbufs "$(at e)"; sync
	IN
	planted a b c d e f
	e="$(sum e)"
	DISKS="$ALL" library disks || fail "the disks are not found"
	library finish || fail "they are not erased"
	said '^finished true' && said '^unbootable' || fail "it does not say that it has finished"
	for x in a d; do ! said "^disk $x zeros" || fail "disk $x takes a discard, and was overwritten"; done
	for x in b c; do said "^disk $x zeros" || fail "disk $x was not overwritten"; done
	blank a b c d f
	[ "$(sum e)" = "$e" ] || fail "disk e was not named, and is not what it was"
	run '! grep -q . <(tail -n +2 /proc/swaps) && ! vgs old 2>/dev/null && ! ls /dev/md* 2>/dev/null && ! findmnt /mnt/a && ! findmnt /mnt/b' >/dev/null || fail "something is still open"
	library finish && said '^finished true' && ! said '^erase: Erasing' || fail "a call after the end does more than look"
	ok "five disks erased, with all that was open on them closed first; every byte is zero, and disk e is as it was"
}

# counted: dd and blkdiscard of the rescue system count what they write while
# /run/seen is there: /run/stop-at is the last one there is
counted() {
	in_rescue <<-'IN' || fail "the rescue system does not take other tools"
		for x in /usr/bin/dd "$(command -v blkdiscard)"; do
			mv "$x" "$x.real"
			cat >"$x" <<-'TOOL'
				#!/bin/bash
				case " $* " in *" of=/proc/self/fd/8 "* | *" -o "*) ;; *) exec "$0.real" "$@" ;; esac
				[ -d /run/seen ] || exec "$0.real" "$@"
				c=1
				while ! mkdir /run/seen/$c 2>/dev/null; do c=$((c + 1)); done
				stop=$(cat /run/stop-at 2>/dev/null)
				args=() last=
				for a; do
					if [ -n "$stop" ] && [ -e /run/half ] && [ $c -ge $stop ]; then
						case $a in count=*) a=count=$((${a#count=} / 8192 * 4096)) ;; esac
						[ "$last" != -l ] || a=$((a / 8192 * 4096))
					fi
					last=$a args+=("$a")
				done
				"$0.real" "${args[@]}"
				s=$?
				[ -z "$stop" ] || [ $c -lt $stop ] || kill -KILL 0
				exit $s
			TOOL
			chmod 755 "$x"
		done
	IN
}
seen() { run 'ls /run/seen | wc -l' | tr -d ' '; }

case_cut() {
	local n=0 half
	new_disks
	boot $KINDS
	counted
	while :; do
		n=$((n + 1)) half=$((n % 2))
		run 'rm -rf /run/seen /run/stop-at /run/half /run/ump-erase'
		in_rescue <<<'for x in a b c d; do talos $x; done' || fail "before write $n"
		[ $n != 1 ] || planted a b c d
		DISKS="${ALL% f=*}" library disks || fail "the disks are not found"
		run "mkdir /run/seen; echo $n >/run/stop-at; [ $half = 0 ] || : >/run/half"
		library start || said 'ended right after its start' || fail "cut off at write $n"
		run 'while ! flock -n /run/ump-erase/lock true; do sleep 0.1; done'
		[ "$(seen)" -ge $n ] || break
		run 'rm -f /run/stop-at /run/half'
		# the erase alone is gone, or the rescue system with all that it knew
		[ $((n % 4)) -lt 2 ] || run 'rm -rf /run/ump-erase'
		library finish && said '^finished true' || fail "after a cut at write $n it does not come to its end"
		blank a b c d
	done
	[ $n -gt 30 ] || fail "only $((n - 1)) writes"
	ok "cut off at each of the $((n - 1)) writes to four disks: it goes on, and every byte is zero"
}

zeroed() { jq -r '.names as $n | .record | fromjson | [.disks[] | select($n[.key] == "'"$1"'") | if .phase == "done" then 9999999999 else .zeros // 0 end][0] // 0' "$WORK/job.json"; }
case_power() {
	local n x was now
	new_disks
	throttle=200000000
	boot $KINDS
	in_rescue <<<'for x in a b c d f; do talos $x; done' || fail "the disks cannot be made"
	planted a b c d f
	DISKS="$ALL" library disks || fail "the disks are not found"
	for n in 1 2 3 4 5 6; do
		library start || fail "start $n"
		for x in $(seq "$n"); do sleep 2; library start || fail "look $x after start $n"; done
		# (from the fourth time on there is something to go on from)
		x=0
		while [ "$n" -ge 4 ] && [ "$(zeroed c)" = 0 ]; do x=$((x + 1)); [ $x -lt 60 ] || fail "disk c gets no zeros"; sleep 1; library start || fail "a look after start $n"; done
		was="$(zeroed c)"
		halt
		# the disks change their places
		case $((n % 2)) in 1) boot c:none f:bare e:true d:nvme b:lies a:true ;; *) boot $KINDS ;; esac
		library start || fail "after the plug was pulled for time $n"
		now="$(zeroed c)"
		[ "$now" -ge "$was" ] || fail "disk c had $was bytes of zeros before the plug was pulled, and $now after it"
	done
	library finish && said '^finished true' || fail "it does not come to its end"
	throttle=0
	! grep -q "^disk a zeros" <(sed -n '/^=== power/,$p' "$WORK/said.log") || fail "disk a takes a discard, and was overwritten"
	blank a b c d f
	ok "the plug pulled six times, the disks under other names each time: it goes on from its record, and every byte is zero"
}

case_forgets() {
	# (qcow2 has a table for each 512 MiB, and writes some of them down by itself)
	qemu-img create -q -f qcow2 "$WORK/a.qcow2" 4G
	boot a:forgets
	in_rescue <<-'IN' || fail "the disk cannot be made"
		talos a
		for x in 600 1200 1800 2400 3000 3600; do
			secrets 8388608 "at-$x" | dd of="$(part "$(at a)" 6)" bs=1M seek=$x iflag=fullblock oflag=direct status=none
		done
		sync "$(at a)"
	IN
	halt; qemu-img convert -O raw "$WORK/a.qcow2" "$WORK/a.img"
	planted a
	boot a:forgets
	# (the blkdiscard of util-linux 2.41 has the disk write that down before it
	# ends; older ones do not, and neither does this one)
	cat >"$WORK/blkdiscard.go" <<-'GO'
		package main

		import (
			"os"
			"strconv"
			"syscall"
			"unsafe"
		)

		// blkdiscard -o FROM -l BYTES DISK
		func main() {
			from, _ := strconv.ParseUint(os.Args[2], 10, 64)
			bytes, _ := strconv.ParseUint(os.Args[4], 10, 64)
			disk, err := os.OpenFile(os.Args[5], os.O_WRONLY, 0)
			if err != nil {
				os.Exit(1)
			}
			part := [2]uint64{from, bytes}
			if _, _, no := syscall.Syscall(syscall.SYS_IOCTL, disk.Fd(), 0x1277, uintptr(unsafe.Pointer(&part))); no != 0 {
				os.Exit(1)
			}
		}
	GO
	(cd "$WORK" && GOOS=linux GOARCH="$ARCH" CGO_ENABLED=0 go build -o blkdiscard blkdiscard.go)
	run 'x="$(command -v blkdiscard)" && cat >"$x.new" && chmod 755 "$x.new" && mv "$x.new" "$x"' <"$WORK/blkdiscard" || fail "the rescue system does not take another blkdiscard"
	DISKS="a=UMPTESTA" library disks || fail "the disk is not found"
	library finish && said '^finished true' || fail "it is not erased"
	halt
	! said '^disk a zeros' || fail "the disk takes a discard, and was overwritten"
	qemu-img convert -O raw "$WORK/a.qcow2" "$WORK/a.img"
	blank a
	rm "$WORK/a.qcow2"
	ok "the plug pulled right after the end: what was discarded stays so"
}

case_two() {
	local one was
	new_disks
	boot $KINDS
	counted
	in_rescue <<<'for x in a b c d; do talos $x; done' || fail "the disks cannot be made"
	DISKS="${ALL% f=*}" library disks && run 'mkdir /run/seen' && library finish || fail "one caller"
	one="$(seen)"
	run 'rm -rf /run/seen'
	in_rescue <<<'for x in a b c d; do talos $x; done' || fail "the disks cannot be made again"
	planted a b c d
	DISKS="${ALL% f=*}" library disks && run 'mkdir /run/seen' && library two || fail "two callers"
	[ "$(grep -c '^caller [12]: finished true' "$WORK/said")" = 2 ] || fail "not both callers say that it has finished"
	[ "$(seen)" = "$one" ] || fail "two callers make $(seen) writes, one makes $one"
	blank a b c d
	ok "two callers at once: one erase, with the $one writes of a single caller"

	throttle=100000000
	boot $KINDS
	in_rescue <<<'for x in a b c d; do talos $x; done' || fail "the disks cannot be made for the stop"
	DISKS="${ALL% f=*}" library disks && library start || fail "start"
	! said '^finished true' || fail "it is over too soon for this test"
	library stop || fail "the stop"
	run 'flock -n /run/ump-erase/lock true' || fail "something still has the lock"
	was="$(sum a)$(sum b)$(sum c)$(sum d)"
	sleep 5
	[ "$(sum a)$(sum b)$(sum c)$(sum d)" = "$was" ] || fail "something wrote after the stop"
	throttle=0
	library finish && said '^finished true' || fail "after the stop it does not come to its end"
	blank a b c d
	ok "a stop: nothing writes any more; the next call goes on"
}

# starts DISK FIRMWARE SECONDS: whether Talos answers from it within the time
starts() {
	local api args=() waited=0 rc=1
	api="$(port)"
	if [ "$2" = uefi ]; then
		. "$HERE/qemu-firmware.sh"
		cp "$(qemu_firmware "$qemu" edk2-i386-vars.fd)" "$WORK/vars.fd"; chmod u+w "$WORK/vars.fd"
		args=(-drive "if=pflash,format=raw,readonly=on,file=$(qemu_firmware "$qemu" edk2-x86_64-code.fd)" -drive "if=pflash,format=raw,file=$WORK/vars.fd")
	else
		args=(-chardev "file,id=bios,path=$WORK/bios-$1.log" -device isa-debugcon,iobase=0x402,chardev=bios)
	fi
	"$qemu" "${machine[@]}" -m 3072 -smp 2 "${args[@]}" -drive "file=$WORK/$1.img,format=raw,if=none,id=x,snapshot=on" -device virtio-blk-pci,drive=x,serial=UMPTESTA,bootindex=0 \
		-netdev "user,id=n0,restrict=on,hostfwd=tcp:127.0.0.1:$api-:50000" -device virtio-net-pci,netdev=n0,mac=52:54:00:12:34:56,romfile= -device virtio-rng-pci \
		-serial "file:$WORK/$2-$1.log" -monitor none -display none </dev/null >/dev/null 2>&1 &
	qemu_pid=$!
	waited=$SECONDS
	while [ $((SECONDS - waited)) -lt "$3" ]; do
		if python3 -I -c 'import socket, ssl, sys
c = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT); c.check_hostname = False; c.verify_mode = ssl.CERT_NONE
c.wrap_socket(socket.create_connection(("127.0.0.1", int(sys.argv[1])), 5)).getpeercert(True)' "$api" 2>/dev/null; then rc=0; break; fi
		sleep 2
	done
	halt
	[ $rc != 0 ] || echo "        Talos answers after $((SECONDS - waited)) s ($2)"
	return $rc
}
case_node() {
	[ "$ARCH" = amd64 ] && [ -f "$NODE" ] && [ -s "$WORDS" ] || fail "it needs NODE and WORDS, and amd64"
	local kind x n
	cp --sparse=always "$NODE" "$WORK/node.img"
	# (Talos keeps what the firmware of its first start needs, and no more)
	starts node uefi 200 || starts node bios 200 || fail "the node does not start before the erase, neither with UEFI nor with a BIOS"
	n="$(python3 -I "$WORK/look.py" words "$WORDS" "$WORK/node.img" "$WORK/node.img" | sed -n 's/^words: //p')"
	[ "${n%% *}" -gt 0 ] || fail "the words are not on the disk before the erase"
	echo "        before: $n words in its small partitions, $(python3 -I "$WORK/look.py" words "$WORDS" "$WORK/node.img" | sed 's/words: //') on the whole disk"
	for kind in none lies true; do
		cp --sparse=always "$NODE" "$WORK/a.img"
		# slow enough to stop between the two
		throttle=200000000
		boot "a:$kind"
		DISKS="a=UMPTESTA" library disks && library unbootable || fail "$kind: not unbootable"
		run 'sync'; halt
		x="$(python3 -I "$WORK/look.py" words "$WORDS" "$WORK/a.img" "$WORK/node.img" | paste -sd' ' -)"
		[ "$x" = "left: nothing words: 0 of ${n##* }" ] || fail "$kind: once it is unbootable: $x"
		echo "        $kind: unbootable, and of the words $(python3 -I "$WORK/look.py" words "$WORDS" "$WORK/a.img" | sed 's/words: //') are left on the rest of the disk"
		if [ $kind = none ]; then
			! starts a uefi 200 || fail "it starts with UEFI once it is unbootable"
			! starts a bios 200 || fail "it starts with a BIOS once it is unbootable"
			grep -aqi 'no bootable device' "$WORK/bios-a.log" || fail "the BIOS does not say that nothing is bootable"
		fi
		throttle=0
		boot "a:$kind"
		library finish && said '^finished true' || fail "$kind: it does not come to its end"
		blank a
		halt
	done
	ok "a Talos node on each kind of disk: neither firmware starts it once it is unbootable, and at the end every byte is zero"
}

for case_ in "$@"; do "case_$case_"; done
echo "test-erase.sh: passed"
