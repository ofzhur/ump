#!/usr/bin/env bash
# The script of an erase, install/erase.sh, on loop devices, in dash, bash
# and busybox: it runs as ump sends it to a provider's rescue system, with
# this machine's own /sys, /dev, dd and blkdiscard. The library's part is
# played here; test-erase.sh has both, in QEMU. What is on the disks
# afterwards is read from the files below them, with grep and cmp.
#
#   kinds         a disk that takes a discard, one that knows none, one whose
#                 discard says that all is well and does nothing, and one
#                 whose discard leaves 64 KiB here and there. Beside them one
#                 that nobody named, which stays as it was
#   opened        a volume group on a mirror, a file system that is
#                 mounted, swap: closed, and erased. A program that uses
#                 one of them: refused, and nothing is written
#   used          an array or a volume that lies on another disk too, what
#                 is mounted elsewhere or out of sight, and a program that
#                 has a partition open: refused, and nothing is written
#   swapped       another disk under the name of one that is being erased
#   spot          a disk that takes no writes in one place: all the rest
#                 is overwritten
#   hang          a disk that does not answer any more: another one is
#                 erased all the same. A file system of it is not closed
#                 in time: refused, and a stop says what it waits for
#   cut           the erase is killed at every write there is, half of
#                 it done or all, and goes on from what was noted; every
#                 second time what is below /run is lost as well
#   stop          nothing writes any more once it says so, and a start
#                 that was asked for before that is refused
#
# Usage: test-erase-loop.sh [CASE...]   (SHELLS="dash" for one of the shells)
# As root on Linux with gdisk, lvm2 (dmsetup), mdadm, e2fsprogs, dash, busybox and
# the dd of GNU it runs there. Anywhere else, and where CONTAINER_IMAGE is set, it
# runs in a privileged container, which sees the machine's disks (it writes to
# its own loop devices alone; CONTAINER: docker or podman, CONTAINER_IMAGE:
# debian:13).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
if [ -n "${CONTAINER_IMAGE:-}" ] || [ "$(uname -s)" != Linux ] || [ "$(id -u)" != 0 ]; then
	c="${CONTAINER:-$(command -v docker || command -v podman || true)}"
	[ -n "$c" ] || { echo "test-erase-loop.sh: run it as root on Linux, or with docker or podman (it makes loop devices)" >&2; exit 2; }
	exec "$c" run --rm --privileged --name ump-erase-loop-test -e SHELLS="${SHELLS:-}" -v /dev:/dev -v /lib/modules:/lib/modules:ro -v "$HERE/..":/ump:ro "${CONTAINER_IMAGE:-debian:13}" bash -c '
		export DEBIAN_FRONTEND=noninteractive
		{ apt-get update -q && apt-get install -y -q --no-install-recommends gdisk lvm2 mdadm e2fsprogs dash busybox-static kmod util-linux; } >/tmp/apt.log 2>&1 || { tail -n 20 /tmp/apt.log; exit 2; }
		# (no udev is here that would make the devices of the volumes)
		printf "activation {\n udev_sync = 0\n udev_rules = 0\n}\n" >/etc/lvm/lvmlocal.conf
		exec bash /ump/images/test-erase-loop.sh "$@"' - "$@"
fi
for t in sgdisk losetup vgcreate dmsetup mdadm mkfs.ext4 mkswap unshare dash busybox cmp; do
	command -v "$t" >/dev/null || { echo "test-erase-loop.sh: $t is missing" >&2; exit 2; }
done
modprobe -q loop 2>/dev/null || true; modprobe -q raid1 2>/dev/null || true
[ ! -e /run/ump-erase ] || { echo "test-erase-loop.sh: /run/ump-erase is there: an erase runs on this machine" >&2; exit 2; }
SECRET='planted-Talos-Secret-0815'
W="$(mktemp -d /tmp/ump-erase-loop-test.XXXXXX)"
mkdir "$W/bin" "$W/seen" "$W/mnt"
LOOPS=()
finish() {
	set +e
	dmsetup resume umperase-low 2>/dev/null
	killall_
	[ -z "${PROGRAM:-}" ] || kill "$PROGRAM" 2>/dev/null
	while mountpoint -q "$W/mnt"; do umount "$W/mnt" || break; done
	swapoff /dev/umperase/swap 2>/dev/null
	vgchange -q -an umperase >/dev/null 2>&1
	forget
	[ -z "${MD:-}" ] || mdadm --stop "$MD" 2>/dev/null
	[ -z "${X:-}" ] || losetup -d "$X" 2>/dev/null
	dmsetup remove --retry umperase-low 2>/dev/null
	for l in "${LOOPS[@]:-}"; do [ -z "$l" ] || losetup -d "$l" 2>/dev/null; done
	! mountpoint -q "$W/ram" || umount "$W/ram"
	rm -rf "$W" /run/ump-erase
}
killall_() { [ ! -s /run/ump-erase/pid ] || kill -KILL -- "-$(cat /run/ump-erase/pid)" 2>/dev/null || true; }
trap finish EXIT
fail() { { echo "FAILED  $name: $*"; [ ! -s "$W/answer" ] || sed 's/^/        /' "$W/answer"; } >&2; exit 1; }
ok() { echo "ok      $name: $*"; }
name=start

# --- disks --------------------------------------------------------------------

# disk VARIABLE FILE 0|1: a loop device of 400 MiB, and whether it knows a
# discard: it does not where the file system of its file has none
disk() {
	truncate -s 400M "$W/$2.img"
	LOOP="$(losetup --show -f -P "$W/$2.img")"; LOOPS+=("$LOOP"); printf -v "$1" '%s' "$LOOP"
	[ "$(($(cat "/sys/class/block/${LOOP##*/}/queue/discard_max_bytes") > 0))" = "$3" ] || fail "$LOOP is no disk with discard $3"
	plant "$LOOP"
}
# plant DISK: the partitions of a Talos disk, small ones and a large one, and
# secrets in all of them
plant() {
	divide "$1" -n 1:0:+40M -c 1:EFI -t 1:ef00 -n 2:0:+1M -c 2:META -n 3:0:+20M -c 3:STATE -n 4:0:0 -c 4:EPHEMERAL
	local p
	for p in 1 2 3; do yes "$SECRET-$p" | dd of="$1" bs=1M seek="$(($(cat "/sys/class/block/${1##*/}/${1##*/}p$p/start") * 512))" oflag=seek_bytes count=1 iflag=fullblock conv=notrunc,fsync status=none 2>/dev/null || true; done
	mkfs.ext4 -q -F "${1}p4"
	mount "${1}p4" "$W/mnt"
	for p in $(seq 1 40); do yes "$SECRET-$p" | head -c 500000 >"$W/mnt/file$p" || true; done
	umount "$W/mnt"
	sync
	LC_ALL=C grep -qaF "$SECRET-3" "$(below "$1")" && LC_ALL=C grep -qaF "$SECRET-40" "$(below "$1")" || fail "the secrets are not on $1"
}
# divide DISK ARGUMENTS...: new partitions, once the kernel has these and no
# others, and /dev has them too. (udev may have one open when sgdisk is done,
# and the kernel reads no table then)
divide() {
	local x="$1" i=0 want
	shift
	sgdisk -Z "$x" >/dev/null 2>&1 || true
	sgdisk "$@" "$x" >/dev/null 2>&1 || fail "no partitions on $x"
	want="$(sgdisk -p "$x" | awk '$1 ~ /^[0-9]+$/ { print $1, $2, $3 - $2 + 1 }')"
	while :; do
		settle
		[ "$(for p in "/sys/class/block/${x##*/}/${x##*/}p"*; do [ ! -b "/dev/${p##*/}" ] || echo "$(cat "$p/partition" "$p/start" "$p/size" 2>/dev/null)"; done | paste -d' ' - - - | sort -n)" != "$want" ] || return 0
		i=$((i + 1)); [ $i -lt 200 ] || fail "the kernel does not see the partitions of $x"
		sleep 0.1
		blockdev --rereadpt "$x" 2>/dev/null || true
	done
}
settle() { ! command -v udevadm >/dev/null || udevadm settle --timeout=20 2>/dev/null || true; }
below() { losetup -n -O BACK-FILE -l "$1" | tr -d ' '; }
# blank DISK...: nothing is on them any more, as this program reads them
blank() {
	local x f
	sync
	for x in "$@"; do
		f="$(below "$x")"
		! LC_ALL=C grep -qaF "$SECRET" "$f" || fail "a secret is still on $x"
		cmp -s -n "$(stat -c %s "$f")" "$f" /dev/zero || fail "$x is not empty: $(cmp -n "$(stat -c %s "$f")" "$f" /dev/zero)"
	done
}
sum() { sync; sha256sum <"$(below "$1")"; }

# --- the script ---------------------------------------------------------------

# dd and blkdiscard that count what they write. Number stop-at is the last
# one there is, or half of it, and takes the whole erase with it. A discard that
# leaves something leaves the last 64 KiB before each piece (in_shell) but the last one
LEFT="1535 3071 4607"
real_dd="$(command -v dd)" real_discard="$(command -v blkdiscard)"
cat >"$W/bin/dd" <<-END
	#!/bin/bash
	W=$W real=\$(cat $W/dd)
	case " \$* " in *" of="*) ;; *) exec \$real "\$@" ;; esac
END
cat >"$W/bin/blkdiscard" <<-END
	#!/bin/bash
	W=$W real=\$(cat $W/discard)
	[ ! -e "\$W/lies" ] || real=true
	[ ! -e "\$W/leaves" ] || real=leaves
	leaves() {
		for x in $LEFT; do $real_dd if="\${!#}" of="\$W/left.\$x" bs=64K count=1 skip="\$x" status=none; done
		\$(cat $W/discard) "\$@"
		s=\$?
		for x in $LEFT; do $real_dd if="\$W/left.\$x" of="\${!#}" bs=64K seek="\$x" conv=notrunc,fsync status=none; done
		return \$s
	}
END
for x in dd blkdiscard; do
	cat >>"$W/bin/$x" <<-'END'
		c=1
		while ! mkdir "$W/seen/$c" 2>/dev/null; do c=$((c + 1)); done
		echo "${0##*/} $*" >"$W/seen/$c/what"
		stop=$(cat "$W/stop-at" 2>/dev/null)
		args=()
		for a; do
			if [ -n "$stop" ] && [ -e "$W/half" ] && [ "$c" -ge "$stop" ]; then
				case $a in count=*) a=count=$((${a#count=} / 8192 * 4096)) ;; esac
				[ "$last" != -l ] || a=$((a / 8192 * 4096))
			fi
			last=$a
			args+=("$a")
		done
		[ ! -e "$W/slow" ] || sleep 2
		$real "${args[@]}"
		s=$?
		[ -z "$stop" ] || [ "$c" -lt "$stop" ] || kill -KILL 0
		exit $s
	END
	chmod 755 "$W/bin/$x"
done
# in_shell SHELL: the shell of everything that follows. The script has the
# pieces of a small disk; and busybox, which takes its own dd before that of a
# PATH, one that counts it.
in_shell() {
	local dd="$real_dd" discard="$real_discard" own=
	calls=1
	case $1 in
	dash) shell=(dash) ;;
	bash) shell=(bash --posix) ;;
	busybox)
		# (its blkdiscard, where it has one, knows no steps, and is asked twice)
		! busybox --list | grep -qx blkdiscard || discard="busybox blkdiscard" calls=2
		shell=(busybox ash) dd="busybox dd" own="dd() { $W/bin/dd \"\$@\"; }; blkdiscard() { $W/bin/blkdiscard \"\$@\"; }" ;;
	esac
	echo "$dd" >"$W/dd"
	echo "$discard" >"$W/discard"
	printf '#!/bin/bash\nexec %s "$@"\n' "$(command -v "${shell[0]}")${shell[1]:+ ${shell[1]}}" >"$W/bin/sh"
	chmod 755 "$W/bin/sh"
	script="$(OWN="$own" DIR="$W/bin" awk '
		/^PATH=\/usr\/sbin:/ { print "PATH=" ENVIRON["DIR"] ":$PATH"; print ENVIRON["OWN"]; n++; next }
		/^piece=/ { print "piece=100663296"; n++; next }
		/^discard_piece=/ { print "discard_piece=201326592"; n++; next }
		{ print }
		END { exit n != 3 }' "$HERE/../install/erase.sh")" || { echo "test-erase-loop.sh: erase.sh is not what this test expects" >&2; exit 2; }
}
# impatient: from here on the script waits only a little for what hangs
impatient() {
	script="$(sed -e 's/^looks=.*/looks=10/' -e 's/^closes=.*/closes=5/' -e 's/^readies=.*/readies=20/' -e 's/^steps=.*/steps=5/' <<<"$script")"
	[ "$(grep -cE '^(looks=10|closes=5|readies=20|steps=5)$' <<<"$script")" = 4 ] || fail "erase.sh is not what this test expects"
}
# ask OP JOB [TURN]: the answer in $W/answer. (All that is in quotes is one
# value for the shell, as internal/install.EraseScript has it)
ask() {
	printf "# ump-erase 1\nop='%s'\nroot=''\nrun='0123456789ab'\nturn='%s'\nrecord='{}'\njob='%s'\ntext='%s'\neval \"\$text\"\n" "$1" "${3:-0}" "$2" "$(sed "s/'/'\\\\''/g" <<<"$script")" |
		"${shell[@]}" -s 2>"$W/errors" | sed 's/^ump-erase\t//' >"$W/answer" || true
	[ ! -s "$W/errors" ] || { cat "$W/errors" >&2; fail "it writes to its standard error"; }
	[ "$(tail -n 1 "$W/answer")" = end ] || grep -q '^refused ' "$W/answer" || fail "$1 has no end"
	! grep -qF "$SECRET" "$W/answer" || fail "$1 repeats a secret"
}
# job DISK...: the job of a look; found: of a start, after it
job() { local x; for x in "$@"; do echo "${x##*/} ${x##*/} $(($(cat "/sys/class/block/${x##*/}/size") * 512)) ${mark:--}"; done; }
found() {
	ask look "$1"
	! grep -q ^refused "$W/answer" || fail "the look is refused"
	while read -r key kernel size mark_; do
		read -r _ _ known first table parts places < <(grep "^look $key " "$W/answer")
		[ "$first" = table ] && [ "$known" = 1 ] && [ "$parts" != - ] && [ "$places" != - ] || fail "it does not find what is on $key"
		echo "$key $kernel $size table:$table $known waiting 0 $parts $places"
	done <<<"$1"
}
# over: until the erase has ended; how, in $word
over() {
	local i=0
	while :; do
		ask status ""
		word="$(sed -n 's/^run starting .*/starting/p; t; s/^run [0-9a-z]* //p' "$W/answer")"
		case $word in running | starting) ;; *) return ;; esac
		i=$((i + 1)); [ $i -lt 600 ] || fail "it does not end"
		sleep 0.2
	done
}
phase() { sed -n "s/^disk ${1##*/} [^ ]* //p" "${2:-$W/answer}"; }
again() { killall_; rm -rf /run/ump-erase "$W/seen" "$W/stop-at" "$W/half" "$W/lies" "$W/leaves" "$W/slow"; mkdir "$W/seen"; }
# left DISK: its discard leaves something from now on, and there is a secret
left() {
	local x
	: >"$W/leaves"
	for x in $LEFT; do yes "$SECRET-left" | dd of="$1" bs=64K count=1 iflag=fullblock seek="$x" conv=notrunc,fsync status=none 2>/dev/null || true; done
}
turn() { ask status ""; sed -n 's/^turn //p' "$W/answer"; }
# denied JOB WORDS: the start is refused in these words, and nothing is written
denied() {
	ask start "$1" "$(turn)"
	grep -q "^refused $2" "$W/answer" || fail "it is not refused with \"$2\""
	[ "$(writes dd)$(writes blkdiscard)" = 00 ] || fail "something was written"
}
# erased JOB DISK...: the start is not refused, and leaves nothing on the disks
erased() {
	ask start "$1" "$(turn)"
	! grep -q ^refused "$W/answer" || fail "it is refused"
	shift
	over
	[ "$word" = "ended done" ] || fail "it ends with \"$word\""
	blank "$@"
}
writes() { cat "$W"/seen/*/what 2>/dev/null | grep -c "^$1 " || true; }

# --- the cases ----------------------------------------------------------------

case_kinds() {
	local was kind j d
	was="$(sum "$C")"
	for kind in discard none lies leaves; do
		again
		case $kind in none) d=$B ;; lies) d=$A; : >"$W/lies" ;; *) d=$A ;; esac
		plant "$d"
		[ $kind != leaves ] || left "$d"
		j="$(found "$(job "$d")")"
		ask start "$j"
		! grep -q ^refused "$W/answer" || fail "$kind"
		over
		[ "$word" = "ended done" ] && [ "$(phase "$d")" = "done $((400 << 20)) 1" ] || fail "$kind: it ends with \"$word\""
		blank "$d"
		# (after the discards the disk is told to keep them, by a dd too)
		case $kind in
		discard) [ "$(writes dd)" = 7 ] && [ "$(writes blkdiscard)" = $((3 * calls)) ] ;;
		none) [ "$(writes dd)" = 11 ] && [ "$(writes blkdiscard)" = 0 ] ;;
		lies) [ "$(writes dd)" = 12 ] && [ "$(writes blkdiscard)" = 3 ] ;;
		leaves) [ "$(writes dd)" = $((7 + 3)) ] && [ "$(writes blkdiscard)" = $((3 * calls)) ] ;;
		esac || fail "$kind: $(writes dd) writes and $(writes blkdiscard) discards"
	done
	[ "$(sum "$C")" = "$was" ] || fail "a disk that nobody named is not what it was"
	ok "with a discard, without one, with one that lies, and with one that leaves something: every byte is zero; the disk beside them is as it was"
}

# forget: the names of the volumes, which stay behind where no udev runs
forget() { [ -e "/sys/class/block/$(basename "$(readlink -f /dev/umperase/data)")/dm" ] || rm -rf /dev/umperase /dev/mapper/umperase-*; }
open_all() {
	local swaps
	swaps="$(wc -l </proc/swaps)"
	plant "$A"; plant "$B"
	divide "$B" -n 1:0:+30M -n 2:0:+1M -n 3:0:0
	MD=/dev/md/umperase
	mdadm --create "$MD" --name=umperase --level=1 --raid-devices=2 --metadata=1.2 --assume-clean --run "${A}p4" "${B}p3" >/dev/null 2>&1 || return 1
	MD="$(readlink -f "$MD")"
	pvcreate -q -y "$MD" >/dev/null; vgcreate -q umperase "$MD" >/dev/null
	lvcreate -q -y -n swap -L 20M umperase >/dev/null; lvcreate -q -y -n data -L 200M umperase >/dev/null
	mkswap /dev/umperase/swap >/dev/null 2>&1; swapon /dev/umperase/swap
	mkfs.ext4 -q /dev/umperase/data; mkdir -p "$W/mnt"; mount /dev/umperase/data "$W/mnt"
	yes "$SECRET-lvm" | head -c 5000000 >"$W/mnt/file" || true
	sync
	mountpoint -q "$W/mnt" && [ "$(wc -l </proc/swaps)" -gt "$swaps" ] || fail "the volumes of the old system are not open"
}
case_opened() {
	local j was pid
	again
	forget
	open_all || { echo "skipped $name: this machine cannot make an array"; return 0; }
	j="$(found "$(job "$A" "$B")")"
	was="$(sum "$A")$(sum "$B")"
	sleep 600 <"$W/mnt/file" & pid=$!
	ask start "$j"
	grep -q "^refused $W/mnt is mounted from one of the disks, and something uses it" "$W/answer" || fail "it is not refused while something uses the file system"
	kill $pid; wait $pid 2>/dev/null || true
	[ "$(writes dd)$(writes blkdiscard)" = 00 ] || fail "something was written"
	ask start "$j"
	! grep -q ^refused "$W/answer" || fail "it is refused"
	over
	[ "$word" = "ended done" ] || fail "it ends with \"$word\""
	blank "$A" "$B"
	! mountpoint -q "$W/mnt" && [ -z "$(ls "/sys/class/block/${A##*/}p4/holders" 2>/dev/null)" ] && [ "$(cat "/sys/class/block/${MD##*/}/md/array_state" 2>/dev/null || echo clear)" = clear ] || fail "something is still open"
	MD=
	ok "refused while a program used the file system; then the mount, swap, the volume group and the mirror are closed, and both disks erased"
}

case_cut() {
	local n=0 first j line half=0 p mark
	while :; do
		n=$((n + 1))
		for half in 0 1; do
			again
			plant "$A"; plant "$B"
			left "$A"
			first="$(found "$(job "$A" "$B")")"
			echo $n >"$W/stop-at"
			[ $half = 0 ] || : >"$W/half"
			ask start "$first"
			! grep -q ^refused "$W/answer" || fail "cut off at write $n: refused"
			over
			[ "$(ls "$W/seen" | wc -l)" -ge $n ] || break 2
			[ "$word" = "ended cut-off" ] || fail "cut off at write $n: \"$word\""
			rm -f "$W/stop-at" "$W/half"
			# what the library would send: how far each disk is, if somebody can
			# still say so, and by what it is known: the table that is left at its
			# beginning or its end, or that it begins with nothing
			cp "$W/answer" "$W/stood"
			if [ $((n % 2)) = $half ]; then rm -rf /run/ump-erase; : >"$W/stood"; fi
			ask look "$first"
			j="$(while read -r line; do
				set -- $line
				p="$(phase "$1" "$W/stood")"
				mark="$(sed -n "s/^look $1 [01] [a-z]* \([^ ]*\) .*/\1/p" "$W/answer")"
				[ "$mark" = - ] || mark="table:$mark"
				case $p in zeros*) set -- $p "$@"; echo "$4 $5 $6 $mark $8 zeros $2 ${11} ${12}" ;; read-back*) echo "$1 $2 $3 $mark $5 read-back 0 $8 $9" ;; *) echo "$1 $2 $3 $mark $5 waiting 0 $8 $9" ;; esac
			done <<<"$first")"
			erased "$j" "$A" "$B"
		done
	done
	[ $n -gt 15 ] || fail "only $((n - 1)) writes"
	ok "cut off at each of $((n - 1)) writes, after it and half-way: it goes on, and every byte is zero"
}

case_used() {
	local j
	again; forget
	plant "$A"; plant "$B"
	j="$(found "$(job "$A")")"
	if mdadm --create /dev/md/umperase --name=umperase --level=1 --raid-devices=2 --metadata=1.2 --assume-clean --run "${A}p4" "${B}p4" >/dev/null 2>&1; then
		MD="$(readlink -f /dev/md/umperase)"
		denied "$j" "${MD##*/} is on one of the disks and on ${B##*/}p4 too, which is not to be erased"
		grep -q "^${MD##*/} : active" /proc/mdstat || fail "the array was closed"
		mdadm --stop "$MD" >/dev/null 2>&1; MD=
		mdadm --zero-superblock "${A}p4" "${B}p4"
	else
		echo "skipped $name: this machine cannot make an array"
	fi
	pvcreate -q -y -ff "${A}p4" "${B}p4" >/dev/null 2>&1; vgcreate -q umperase "${A}p4" "${B}p4" >/dev/null
	lvcreate -q -y -Wn -n wide -l 100%FREE umperase >/dev/null
	denied "$j" "dm-[0-9]* (umperase-wide) is on one of the disks and on ${B##*/}p4 too, which is not to be erased"
	[ "$(dmsetup info -c --noheadings -o name umperase-wide)" = umperase-wide ] || fail "the volume was closed"
	vgchange -q -an umperase >/dev/null; vgremove -q -f umperase >/dev/null; pvremove -q -y -ff "${A}p4" "${B}p4" >/dev/null 2>&1; forget

	# two file systems on one folder: that of the disk is below
	plant "$A"; plant "$B"
	j="$(found "$(job "$A")")"
	mount "${A}p4" "$W/mnt"; mount "${B}p4" "$W/mnt"
	denied "$j" "$W/mnt is mounted from one of the disks, and something else is mounted over it"
	[ "$(grep -c " $W/mnt " /proc/self/mountinfo)" = 2 ] || fail "something was unmounted"
	umount "$W/mnt"; umount "$W/mnt"

	# in another namespace, where this one does not see it
	unshare -m --propagation private bash -c "mount '${A}p4' '$W/mnt' && : >'$W/there' && exec sleep 1000" & PROGRAM=$!
	until [ -e "$W/there" ]; do sleep 0.1; done
	rm "$W/there"
	denied "$j" "something uses ${A##*/} or a partition of it: a mount in another namespace"
	kill $PROGRAM; wait $PROGRAM 2>/dev/null || true; PROGRAM=

	# the journal of a file system on the other disk
	mke2fs -q -F -b 4096 -O journal_dev "${A}p1" >/dev/null 2>&1; mkfs.ext4 -q -F -b 4096 -J device="${A}p1" "${B}p4"
	mount "${B}p4" "$W/mnt"
	denied "$j" "something uses ${A##*/} or a partition of it: .*the journal of a file system on another disk"
	mountpoint -q "$W/mnt" || fail "the file system of the other disk was unmounted"
	umount "$W/mnt"

	# a program that still has something to write
	sleep 1000 1<>"${A}p3" & PROGRAM=$!
	sleep 0.5
	denied "$j" "sleep (process $PROGRAM) has ${A}p3 open and may write to it"
	kill $PROGRAM; wait $PROGRAM 2>/dev/null || true; PROGRAM=
	settle
	erased "$j" "$A"
	ok "an array and a volume with another disk, a mount below another one, one in another namespace, the journal of another disk's file system, a program that has a partition open: refused, and nothing written"
}

case_swapped() {
	local D j other was
	again
	disk D "swapped$$" 1
	other="$W/other$$.img"
	truncate -s 400M "$other"; mkfs.ext4 -q -F "$other"; yes "$SECRET-other" | dd of="$other" bs=1M seek=150 count=20 iflag=fullblock conv=notrunc status=none 2>/dev/null || true
	was="$(sha256sum <"$other")"
	j="$(found "$(job "$D")")"
	: >"$W/slow"
	ask start "$j"
	grep -q '^run .* running$' "$W/answer" || fail "it does not run"
	# out with it, and the other one in, as large, under the same name if the
	# kernel gives it that
	losetup -d "$D"
	losetup "$D" "$other" 2>/dev/null || true
	rm -f "$W/slow"
	over
	[ "$word" = "ended done" ] || fail "it ends with \"$word\""
	sync
	[ "$(sha256sum <"$other")" = "$was" ] || fail "the other disk was written to"
	! LC_ALL=C grep -qaF "$SECRET" "$W/swapped$$.img" || fail "a secret is still on the disk that was taken out"
	losetup -d "$D" 2>/dev/null || true
	rm -f "$other" "$W/swapped$$.img"
	ok "a disk that is taken out while it is erased: what comes after it is not touched"
}

# low TABLE: $X, a disk on top of $B, with this table of the device mapper
low() {
	dmsetup create --noudevsync umperase-low --table "$1"
	LOW="/dev/dm-$(dmsetup info -c --noheadings -o minor umperase-low | tr -d ' ')"
	settle
	X="$(losetup --show -f -P --direct-io=on "$LOW")"
	settle
}
unlow() { losetup -d "$X"; X=; settle; dmsetup remove --retry umperase-low 2>"$W/errors" || { cat "$W/errors" >&2; fail "the disk on top of $B stays"; }; }
case_spot() {
	local j n at=$((200 << 20)) f
	again
	plant "$B"; f="$(below "$B")"; n=$(cat "/sys/class/block/${B##*/}/size")
	low "0 $((at / 512 + 16)) linear $B 0
$((at / 512 + 16)) 8 error
$((at / 512 + 24)) $((n - at / 512 - 24)) linear $B $((at / 512 + 24))"
	j="$(found "$(job "$X")" | sed 's/ 1 waiting / 0 waiting /')"
	ask start "$j"
	! grep -q ^refused "$W/answer" || fail "it is refused"
	over
	[ "$word" = "ended failed" ] && [ "$(phase "$X")" = "failed $at 1 1 MiB could not be overwritten, the first at byte $at: Input/output error; the rest was overwritten" ] || fail "it ends with \"$word\""
	sync
	cmp -s -n $at "$f" /dev/zero && cmp -s -i $((at + (1 << 20))):0 -n $((n * 512 - at - (1 << 20))) "$f" /dev/zero || fail "the rest is not overwritten"
	# the disk takes it now: nothing before that place is overwritten again
	dmsetup suspend umperase-low; dmsetup load umperase-low --table "0 $n linear $B 0"; dmsetup resume umperase-low
	rm -rf "$W/seen"; mkdir "$W/seen"
	erased "$(sed "s/ table:[^ ]* 0 waiting 0 / - 0 zeros $at /" <<<"$j")" "$B"
	[ "$(writes dd)" = $((5 + 3)) ] || fail "$(writes dd) writes"
	unlow
	ok "a disk that takes nothing in one place: that MiB is named, all the rest is overwritten, and the next erase goes on there"
}

case_hang() {
	local j k n i
	again
	forget
	plant "$A"; plant "$B"; n=$(cat "/sys/class/block/${B##*/}/size")
	low "0 $n linear $B 0"
	j="$(found "$(job "$A")")"
	k="${X##*/} ${X##*/} $((n * 512)) - 0 waiting 0 - -"
	(
		impatient
		# a file system of it that is not closed in time
		mount "${X}p4" "$W/mnt"
		echo x >"$W/mnt/dirty"
		dmsetup suspend --noflush --nolockfs umperase-low
		denied "$k" "umount of $W/mnt has not come to its end after 5 seconds"
		ask status ""
		grep -q "^run starting [0-9]* umount of $W/mnt" "$W/answer" || fail "the status does not say what it waits for"
		ask stop ""
		grep -q "^busy umount of $W/mnt" "$W/answer" || fail "the stop does not say what it waits for"
		dmsetup resume umperase-low
		ask stop ""
		grep -qx free "$W/answer" || fail "it does not say that nothing writes"
		! mountpoint -q "$W/mnt" || umount "$W/mnt"

		# it answers nobody, beside one that does
		dmsetup suspend --noflush --nolockfs umperase-low
		ask look "$(job "$A" "$X")"
		grep -qx "look ${X##*/} 0 unread - - ?" "$W/answer" && grep -q "^look ${A##*/} 1 table [0-9a-f-]* [0-9:,]* [0-9,]*$" "$W/answer" || fail "the look waits for the disk, or leaves out the other one"
		ask start "$j
$k" "$(turn)"
		! grep -q ^refused "$W/answer" || fail "it is refused"
		i=0
		until [ "$(phase "$A")" = "done $((400 << 20)) 1" ]; do
			i=$((i + 1)); [ $i -lt 300 ] || fail "the other disk is not erased"
			sleep 0.2
			ask status ""
		done
		[ ! -e /run/ump-erase/unbootable ] && [ "$(phase "$X")" = "waiting 0 0" ] || fail "the disk that hangs counts as unbootable"
		blank "$A"
		ask stop ""
		grep -q '^busy' "$W/answer" || fail "a program still waits for the disk, and the stop says that nothing does"
		dmsetup resume umperase-low
		ask stop ""
		grep -qx free "$W/answer" || fail "it does not say that nothing writes"
	) || exit 1
	unlow
	ok "a disk that hangs: a file system of it that is not closed in time is refused and named; beside it another disk is erased, and the stop says when nothing waits any more"
}

case_stop() {
	local j was old
	again
	plant "$A"
	j="$(found "$(job "$A")")"
	: >"$W/slow"
	ask start "$j"
	! grep -q ^refused "$W/answer" || fail "refused"
	old="$(turn)"
	ask stop ""
	grep -qx free "$W/answer" || fail "it does not say that nothing writes"
	was="$(sum "$A")"
	ask start "$j" "$old"
	grep -q '^refused it was stopped by somebody else' "$W/answer" || fail "a start from before the stop is not refused"
	sleep 5
	[ "$(sum "$A")" = "$was" ] || fail "something wrote after the stop"
	rm -f "$W/slow"
	erased "$(sed 's/ table:[^ ]* / - /' <<<"$j")" "$A"
	ok "nothing was written after the stop; a start from before it is refused, one after it erases the disk"
}

[ $# -gt 0 ] || set -- kinds opened used swapped spot hang cut stop
name=start
mkdir "$W/ram"; mount -t ramfs ramfs "$W/ram"
disk A a 1; disk B ram/b 0; disk C c 1
in_shell dash; ask look "$(job "$A")"
! grep -q '^refused dd cannot' "$W/answer" || { echo "test-erase-loop.sh: the erase refuses this system, because its dd cannot read past the kernel's memory; set CONTAINER_IMAGE for a system that can" >&2; exit 2; }
for s in ${SHELLS:-dash bash busybox}; do
	in_shell "$s"
	ask look "$(job "$A")"
	! grep -q '^refused dd cannot' "$W/answer" || { echo "skipped $s: its own dd cannot read past the kernel's memory (an old busybox), and the erase refuses it"; continue; }
	for x in "$@"; do name="$x in $s"; "case_$x"; done
done
echo "test-erase-loop.sh: passed"
