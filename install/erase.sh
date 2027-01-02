#!/bin/sh
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0
#
# Erases disks of this machine and reads them back, in a provider's rescue
# system. ump sends it to "sh -s" over SSH as the value of a variable
# (internal/install/erase.go, EraseScript), after these:
#
#   op=look|start|status|stop  root=  run=ID  turn=N  record=TEXT  job=LINES
#
# look      whether this system has what an erase needs, and where the
#           partitions are and where data is. It writes to no disk.
# start     closes what this system opened on the disks, starts the erase
#           by itself (run) and says how it stands.
# status    how the erase stands that was started last.
# stop      ends it, and says "free" once nothing writes any more
#
# Every erase that begins and every stop counts "turn" up. status tells it, and
# start wants the one that it was told: a start that comes late, after a stop
# or after the erase of somebody else, does not begin.
#
# root is empty on a server; the tests have their own /sys, /proc, /dev and
# /run below it. A line of job is a disk, with "-" where a field is empty:
#
#   KEY NAME SIZE MARK [KNOWN PHASE FROM PARTITIONS PLACES]
#
# MARK is what the disk is known by: id:WORD,WORD, all of them, table:GUID, or
# "-" for the size and a first MiB that is empty. PARTITIONS are the small
# ones, START:LENGTH in sectors of 512 bytes, PLACES the blocks of 4 KiB that
# were not empty, both with commas. With the PHASE "zeros" the disk is
# overwritten from the byte FROM on; with "read-back" its discard is over, and it
# is read from the beginning; all else begins with the disk as a whole. The
# answer is lines "ump-erase", a tab and words; the last one is "end".
#
# The order of an erase: what starts the old system, on all disks; then the
# first and the last MiB of all disks, where the partition tables are; then all
# small partitions, where Talos has its keys; then each disk as a whole, side
# by side. A discard counts only when every byte reads back empty after it, and
# a block that does not is overwritten. Where the places that held something
# right before it do so still, and where these are not known, every byte of the
# disk is overwritten at once.
#
# So the old system is whole until nothing starts it any more. A Talos that
# starts and does not find its configuration is open to everybody, and one on a
# mirror starts from either disk: an erase that was cut off when the first was
# empty and the second not would leave just that.
#
# Whoever may write to a disk has the file "lock" open and locked, the dd and
# the blkdiscard of an erase too: when the lock is free, nothing writes, also
# after the shell was killed. No error repeats anything that was read from a
# disk.
#
# Runs with dash, busybox and bash. Everything is in functions, and the last
# line starts them.

export LC_ALL=C
PATH=/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/sbin:/usr/local/bin:$PATH
export PATH
umask 077
tab=$(printf '\t')
d=$root/run/ump-erase
mib=1048576
# what a partition has at most that is overwritten and read back as a whole,
# and how many of them, and of the places, a disk has at most
small=268435456
most=32
# how much is written, read, or discarded before the erase notes how far it is
piece=1073741824
discard_piece=17179869184
# what of a disk that was discarded is overwritten where it is not empty, and
# how often in a piece: with more such places all the rest of the disk is, which
# takes less time then. And what is read at once where dd does not say itself
# which block that is (clear)
block=4194304
spots=16
part=$((8 * block))
# how many seconds a disk has to answer a look; a program to close something;
# the disks to be ready; and a disk to come through a step before the others
# go on without it. One that is about to die may take minutes for one place.
looks=120
closes=60
readies=60
steps=600

has() { command -v "$1" >/dev/null 2>&1; }
tell() { printf 'ump-erase\t%s\n' "$1"; }
refuse() {
	[ -z "$began" ] || rm -f "$d/start"
	tell "refused $1"
	exit 2
}
began=

# moment N: a short wait, the Nth. What is quick costs no whole second.
moment() { if [ "$1" -lt 50 ]; then (:); else sleep 1; fi; }

# lock FD SECONDS: the lock of a file that is open, within a time (the flock
# of busybox cannot wait by itself)
lock() {
	lo_i=0
	until flock -n "$1"; do
		[ $lo_i -lt "$2" ] || return 1
		lo_i=$((lo_i + 1))
		sleep 1
	done
}

# rd FILE: $R, the first line of a file
rd() {
	R=
	[ -r "$1" ] && read -r R <"$1"
	[ -n "$R" ]
}

# uptime: $R, the seconds since this system started
uptime() {
	rd "$root/proc/uptime" || R=0
	R=${R%%.*}
}

folder() { mkdir -p "$d" && [ -d "$d" ] && [ ! -L "$d" ] && : >>"$d/lock" || refuse "no folder can be made below /run"; }

# --- one disk -------------------------------------------------------------

# words: what the kernel and udev know the disk $name by, a line each, in
# small letters and digits alone; without what they put in front: the type
# of a WWID, and the four bytes of a SCSI serial number that say how long it is
words() {
	wo_s=$root/sys/class/block/$name
	{
		for wo_x in wwid device/wwid; do
			[ ! -r "$wo_s/$wo_x" ] || { sed 's/^naa\.//; s/^eui\.//; s/^uuid\.//' "$wo_s/$wo_x" 2>/dev/null; echo; }
		done
		for wo_x in device/serial serial nguid eui uuid; do
			[ ! -r "$wo_s/$wo_x" ] || { cat "$wo_s/$wo_x" 2>/dev/null; echo; }
		done
		[ ! -r "$wo_s/device/vpd_pg80" ] || { tail -c +5 "$wo_s/device/vpd_pg80" 2>/dev/null; echo; }
		rd "$wo_s/dev" && [ -r "$root/run/udev/data/b$R" ] &&
			awk '/^E:ID_(SCSI_SERIAL|SERIAL_SHORT|WWN_WITH_EXTENSION)=/ {
				wwn = /^E:ID_WWN/
				sub(/^[^=]*=/, "")
				if (wwn) sub(/^(0x|naa\.|eui\.|uuid\.)/, "")
				print
			}' "$root/run/udev/data/b$R"
	} | tr 'A-Z' 'a-z' | tr -cd '0-9a-z\n'
}

# there: whether the disk that has the name $name now is the one that is
# meant: as large, and known by the same words. (Of a very long one pkg/disks
# keeps the beginning)
there() {
	rd "$root/sys/class/block/$name/size" && [ $((R * 512)) = "$size" ] || return 1
	case $mark in id:?*) ;; *) return 0 ;; esac
	words | awk -v all="${mark#id:}" '
		BEGIN { n = split(all, w, ",") }
		{ for (i = 1; i <= n; i++) if ($0 "" == w[i] "" || length(w[i]) >= 50 && index($0, w[i]) == 1) f[i] = 1 }
		END { for (i = 1; i <= n; i++) if (!f[i]) exit 1 }'
}

# hold COMMAND...: the command in a shell of its own that has the disk open.
# As long as it is, the kernel gives its name to no other disk, and $at is
# this one whatever becomes of the name. The status is 9 when it is not there.
hold() {
	dev=$root/dev/$name at=/proc/self/fd/8
	if [ -n "$root" ]; then at=$dev; elif [ ! -b "$dev" ]; then return 9; fi
	{ (
		there || exit 9
		"$@"
	) 8<"$dev" || return $?; } 2>/dev/null
}

# zero FROM BYTES BLOCK: zeros over a part of the disk, past the kernel's
# memory and on the disk when this ends. $E is why it failed.
zero() {
	E=$(dd if=/dev/zero of="$at" bs="$3" iflag=count_bytes,fullblock oflag=seek_bytes,direct count="$2" seek="$1" conv=notrunc,fsync status=none 2>&1 </dev/null) && return 0
	E=$(printf '%s\n' "$E" | awk 'NF { l = $0 } END { sub(/.*: /, "", l); print (l == "" ? "no reason was given" : l) }')
	return 1
}

# flush: what the disk was told so far outlasts its power
flush() { dd if=/dev/null of="$at" conv=notrunc,fsync status=none 2>/dev/null </dev/null; }

# get FROM BYTES: a part of the disk, read from the disk and not from the
# kernel's memory of it
get() { dd if="$at" bs=1M iflag=direct,skip_bytes,count_bytes,fullblock skip="$1" count="$2" status=none 2>/dev/null </dev/null; }

# zeros BYTES: whether the input is so many bytes and all of them are zero. 1:
# something else is among them; 2: there are fewer. Of one reading: the zeros
# become lines, which are counted beside the bytes.
zeros() {
	set -- "$1" $(tr '\000\012' '\012\001' | wc -lc)
	[ "$1" = "$3" ] || return 2
	[ "$1" = "$2" ]
}
empty() { get "$1" "$2" | zeros "$2"; }

# blocks BLOCK...: these blocks of 4 KiB, one after the other, up to the
# first that cannot be read, or until the time $until
until=
blocks() {
	for bl_x in "$@"; do
		if [ -n "$until" ]; then uptime; [ "$R" -lt "$until" ] || return 1; fi
		get $((bl_x * 4096)) 4096 || return 1
	done
}

# gpt FROM AT: what 8 KiB of the disk hold that should have the header of a
# GPT at byte AT: "table GUID"; "table -" for another partition table (or a boot
# sector, which looks the same); "blank -" when the first half is empty; else
# "data -". Nothing when they cannot be read.
gpt() {
	get "$1" 8192 | od -An -v -tx1 | awk -v at="$2" '
		{ for (i = 1; i <= NF; i++) { b[n++] = $i; if (n <= 4096 && $i != "00") some = 1 } }
		function hex(from, to,   r) { for (; from != to; from += from < to ? 1 : -1) r = r b[at + from]; return r b[at + to] }
		END {
			if (hex(0, 7) == "4546492050415254")
				print "table", hex(59, 56) "-" hex(61, 60) "-" hex(63, 62) "-" hex(64, 65) "-" hex(66, 71)
			else if (n) print (b[510] b[511] == "55aa" ? "table" : (some ? "data" : "blank")), "-"
		}'
}

# sector: $lb, the bytes of a sector as the partition table counts them
sector() {
	lb=512
	! rd "$root/sys/class/block/$name/queue/logical_block_size" || lb=$R
}

# begins: what the disk begins with, as gpt says it. When the first 4 KiB are
# empty the GUID is that of the GPT at the end of the disk: so one is known
# whose first MiB was overwritten, or half of it, and whose last one was not.
begins() {
	sector
	set -- $(gpt 0 "$lb")
	if [ "$1" = blank ]; then
		set -- $(gpt $((size - 8192)) $((8192 - lb)))
		[ "$1" = table ] || set -- data -
		set -- data "$2"
	fi
	echo "$@"
}

# spread: places all over the disk, in blocks of 4 KiB: 64 of them, and those
# where a look looks when there are no partitions
spread() {
	awk -v n=$((size / 4096)) 'BEGIN {
		for (i = 0; i < 64; i++) printf "%.0f\n", int((i + 0.5) * n / 64)
		m = n - 512
		split("0 1 16 256 1024", x, " ")
		for (i = 1; i <= 5; i++) printf "%.0f\n", 256 + x[i]
		for (i = 1; i < 4; i++) printf "%.0f\n", 256 + int(m * i / 4)
		printf "%.0f\n", 256 + m - 2
	}'
}

# --- look -----------------------------------------------------------------

# tools: refuse where something is missing that the erase needs. What it can
# do without is not asked for: without blkdiscard everything is overwritten,
# and what closes arrays and volumes is needed only where some are open.
tools() {
	[ "$(id -u)" = 0 ] || refuse "not root: the erase needs it"
	[ -n "$root" ] || [ "$(uname -s)" = Linux ] || refuse "this system is no Linux"
	for x in awk blockdev cat dd flock ls mkdir mv od readlink rm sed setsid sleep sort tail tr wc; do
		has "$x" || refuse "$x is missing in this system"
	done
	[ -d "$root/sys/class/block" ] && [ -r "$root/proc/self/mountinfo" ] || refuse "this system has no /sys or no /proc"
}

# direct: whether dd can go past the kernel's memory; "flags" when it is dd
# that cannot, "unread" when it is the disk
no_direct="dd cannot read past the kernel's memory in this system"
direct() {
	x=$(dd if="$at" bs=4096 iflag=direct,skip_bytes,count_bytes,fullblock skip=4096 count=4096 status=none 2>&1 >/dev/null </dev/null) && return 0
	case $x in *flag*|*nvalid*|*nrecognized*|*perand*|*sage*) echo flags ;; *) echo unread ;; esac
	return 1
}

# look: a line "look KEY KNOWN FIRST TABLE PARTITIONS PLACES" for each disk.
# KNOWN is 1 when the places can prove a discard. FIRST is what the first MiB
# holds: zero, table, data, or unread. TABLE is the GUID of a GPT (begins).
# PLACES is "?" when not all that was to be read could be. A disk that does
# not answer in time counts as one that cannot be read: it holds up no other.
look() {
	tools
	folder
	w=$d/look.$$ n=0
	rm -rf "$w"
	mkdir "$w" || refuse "no folder can be made below /run"
	while read -r key name size mark _; do
		[ -n "$key" ] || continue
		n=$((n + 1))
		{
			x=$(hold looked) || x='0 unread - - ?'
			printf '%s\n' "$x" >"$w/new.$n" && mv "$w/new.$n" "$w/$n"
		} >/dev/null 2>&1 &
	done <<-END
	$job
	END
	i=0 all=$n
	while [ $i -lt $((50 + looks)) ]; do
		n=1
		while [ $n -le $all ] && [ -e "$w/$n" ]; do n=$((n + 1)); done
		[ $n -le $all ] || break
		i=$((i + 1))
		moment $i
	done
	n=0 bad='' said=''
	while read -r key _; do
		[ -n "$key" ] || continue
		n=$((n + 1))
		rd "$w/$n" || R='0 unread - - ?'
		case $R in
		flags) bad=1 ;;
		*) said="$said${said:+
}look $key $R" ;;
		esac
	done <<-END
	$job
	END
	rm -rf "$w"
	[ -z "$bad" ] || refuse "$no_direct"
	while read -r x; do [ -z "$x" ] || tell "$x"; done <<-END
	$said
	END
}

looked() {
	[ "$(direct)" != flags ] || { echo flags; return; }
	s=$root/sys/class/block/$name
	uptime
	until=$((R + looks / 2))
	first=unread
	empty 0 $mib
	case $? in 0) first=zero ;; 1) first=data ;; esac
	table=-
	if [ $first != unread ]; then
		set -- $(begins)
		table=${2:--}
		[ $first = zero ] || first=${1:-unread}
	fi
	parts=
	for x in "$s/$name"*; do
		rd "$x/partition" && rd "$x/start" && from=$R && rd "$x/size" && [ "$R" -gt 0 ] || continue
		parts="$parts$from $R
"
	done
	# the small partitions, whether these are all, and where to look for data:
	# at the beginning of the others and further inside, and all over the disk;
	# not where the erase writes zeros first
	set -- $(printf '%s' "$parts" | sort -n | awk -v small=$small -v most=$most -v size="$size" -v mib=$mib '
		# (kept in order, each once)
		function add(b,   i) {
			b = int(b)
			if (b < 0 || (b + 1) * 4096 > size) return
			for (i = k; i > 0 && want[i] >= b; i--) if (want[i] == b) return
			for (i = ++k; i > 1 && want[i - 1] > b; i--) want[i] = want[i - 1]
			want[i] = b
		}
		function part(from, len,   b, n) {
			b = int((from + 4095) / 4096); n = int(len / 4096)
			add(b); add(b + 1); add(b + 16); add(b + 256); add(b + 1024); add(b + n / 4); add(b + n / 2); add(b + n * 3 / 4); add(b + n - 2)
		}
		BEGIN { zero(0, mib); zero(size - mib, mib) }
		function zero(from, len) { z++; za[z] = from; zb[z] = from + len }
		{
			some = 1
			if ($2 * 512 > small) { if (++large <= most) part($1 * 512, $2 * 512); next }
			if (++n > most) next
			list = list (n > 1 ? "," : "") $1 ":" $2
			zero($1 * 512, $2 * 512)
		}
		END {
			if (!some) part(mib, size - 2 * mib)
			for (i = 0; i < 64; i++) add((i + 0.5) * size / 4096 / 64)
			print (list == "" ? "-" : list), (some ? (n <= most) : 2)
			for (i = 1; i <= k; i++) {
				at = want[i] * 4096
				for (j = 1; j <= z; j++) if (at < zb[j] && at + 4096 > za[j]) break
				if (j > z) printf "%.0f\n", want[i]
			}
		}')
	list=$1 known=$2
	shift 2
	# without partitions there may be data right on the disk; but not after a
	# table that this system does not read, nor where the first MiB is empty:
	# somebody may have erased just that
	[ $known != 2 ] || { known=0; [ $first != data ] || known=1; }
	found='?'
	[ $first = unread ] || found=$(blocks "$@" | od -An -v -tx1 | awk -v want="$*" -v most=$most '
		BEGIN { all = split(want, at, " ") }
		!NF { next }
		{ line++ }
		/[1-9a-f]/ { b = int((line - 1) / 256) + 1; if (b != last) p[++n] = at[b]; last = b }
		END {
			# (fewer lines: one of them could not be read)
			if (line != all * 256) { print "?"; exit }
			k = n < most ? n : most
			for (i = 0; i < k; i++) printf "%s%s", (i ? "," : ""), p[int(i * n / k) + 1]
		}')
	case $found in ''|'?') known=0 ;; esac
	echo "$known $first $table $list ${found:--}"
}

# --- what this system has open on the disks ---------------------------------

# tree: $on, the disks, their partitions, and what the kernel has on top of
# them; $up, what of these is on top; and $called, other names of these (where
# no udev runs, /dev/mapper/NAME is no link)
tree() {
	on=' ' up='' called=' '
	for x in $names; do grow "$x"; done
}
grow() {
	case $on in *" $1 "*) return ;; esac
	on="$on$1 "
	! rd "$root/sys/class/block/$1/dm/name" || called="$called$R "
	for x in "$root/sys/class/block/$1/$1"*; do
		[ ! -e "$x/partition" ] || grow "${x##*/}"
	done
	for x in "$root/sys/class/block/$1/holders"/*; do
		[ -e "$x" ] || continue
		case " $up " in *" ${x##*/} "*) ;; *) up="$up ${x##*/}" ;; esac
		grow "${x##*/}"
	done
}

# lies PATH: whether a device is one of $on
lies() {
	li_x=$(readlink -f "$1") || li_x=$1
	case "$on$called" in *" ${li_x##*/} "*) return 0 ;; esac
	return 1
}

# shared: refuse where an array, a volume, a btrfs or a pool of ZFS lies on
# another disk as well. What is there would be half of something, and closing
# it would write to that disk: it is not named, so nobody agreed to that.
shared() {
	for x in $on; do
		for y in "$root/sys/class/block/$x"/slaves/*; do
			[ -e "$y" ] || continue
			case $on in *" ${y##*/} "*) continue ;; esac
			! rd "$root/sys/class/block/$x/dm/name" || x="$x ($R)"
			refuse "$x is on one of the disks and on ${y##*/} too, which is not to be erased"
		done
	done
	for x in "$root"/sys/fs/btrfs/*/devices; do
		[ -d "$x" ] || continue
		us='' other=
		for y in "$x"/*; do
			case $on in *" ${y##*/} "*) us=${y##*/} ;; *) other=${y##*/} ;; esac
		done
		[ -z "$us" ] || [ -z "$other" ] || refuse "the btrfs on $us is on $other too, which is not to be erased"
	done
	pools=
	if has zpool && [ -e "$root/proc/spl/kstat/zfs" ]; then
		for pool in $(zpool list -H -o name 2>/dev/null); do
			us='' other=
			for x in $(zpool list -v -H -P -L "$pool" 2>/dev/null); do
				case $x in /dev/*) if lies "$x"; then us=$x; else other=$x; fi ;; esac
			done
			[ -n "$us" ] || continue
			[ -z "$other" ] || refuse "the ZFS pool $pool is on $us and on $other too, which is not to be erased"
			pools="$pools $pool"
		done
	fi
}

# starting PIDS WHAT: what the start of an erase is at, for status and stop:
# since when, which processes these are (with commas), and what it waits for
starting() { printf '%s\n' "$began $1 $2" >"$d/start.new" && mv "$d/start.new" "$d/start"; }

# within WHAT COMMAND...: what the command says, 0 when all went well, within
# the time that a program has to close something. Longer than that takes one
# that waits for a disk which does not answer any more. The lock is held until
# it ends, for it may still write; but not by the command, which may leave
# something behind that stays.
closing=0
within() {
	wi_w=$1 closing=$((closing + 1)) wi_i=0
	wi_f=$d/closed.$$.$closing
	shift
	(
		"$@" >/dev/null 2>&1 </dev/null 9>&- &
		echo $! >"$wi_f.pid"
		wait $!
		echo $? >"$wi_f.new" && mv "$wi_f.new" "$wi_f"
	) >/dev/null 2>&1 &
	until [ -e "$wi_f" ]; do
		rd "$wi_f.pid" || R=-
		if [ $wi_i -ge $((50 + closes)) ]; then
			kill -s KILL "$R" 2>/dev/null
			starting "$R" "$wi_w"
			began=
			refuse "$wi_w has not come to its end after $closes seconds"
		fi
		starting "$$,$R" "$wi_w"
		wi_i=$((wi_i + 1))
		moment $wi_i
	done
	rd "$wi_f"
	rm -f "$wi_f" "$wi_f.pid"
	return "$R"
}

# mounts: the mounts that may be on the disks, the last one first: whether it
# is sure (1), whether something else is mounted over it, its number, what is
# mounted and where
mounts() {
	awk -v nums="$nums" '
		{
			for (i = 7; i < NF && $i != "-"; i++);
			hit[NR] = index(nums, " " $3 " ") > 0 ? 1 : ($3 ~ /^0:/ && $(i + 2) ~ "^/dev/" ? 2 : 0)
			id[NR] = $1; up[NR] = $2; at[NR] = $5; src[NR] = $(i + 2)
		}
		END {
			for (n = NR; n > 0; n--) if (hit[n]) {
				over = 0
				for (k = 1; k <= NR; k++) if (up[k] == id[n] && at[k] == at[n]) over = 1
				print hit[n], over, id[n], src[n], at[n]
			}
		}' "$root/proc/self/mountinfo"
}

# leave: end what uses the disks: swap, mounts, ZFS. Nothing is unmounted
# behind the back of a program that uses it, and nothing of another disk.
leave() {
	nums=' '
	for x in $on; do ! rd "$root/sys/class/block/$x/dev" || nums="$nums$R "; done
	while read -r x _; do
		case $x in /dev/*) ;; *) continue ;; esac
		! lies "$x" || within "swapoff of $x" swapoff "$x" || refuse "$x is used as swap and cannot be taken out of use"
	done <"$root/proc/swaps"
	# one at a time: a folder may have several file systems, one over the other
	was=
	while :; do
		mine=
		while read -r hit over id src x; do
			[ -n "$x" ] || continue
			[ "$hit" = 1 ] || lies "$src" || continue
			mine=$id
			break
		done <<-END
		$(mounts)
		END
		[ -n "$mine" ] || break
		[ "$x" != / ] || refuse "/ is on one of the disks: this is no rescue system that runs from memory"
		[ "$over" = 0 ] || refuse "$x is mounted from one of the disks, and something else is mounted over it"
		[ "$mine" != "$was" ] || refuse "$x is mounted from one of the disks, and stays so"
		was=$mine
		y=$(printf '%bx' "$(printf %s "$x" | sed 's/\\/\\0/g')")
		within "umount of $x" umount "${y%x}" || refuse "$x is mounted from one of the disks, and something uses it"
	done
	for pool in $pools; do
		within "the export of the ZFS pool $pool" zpool export "$pool" || refuse "the ZFS pool $pool is on one of the disks and cannot be exported"
	done
}

# shut DEVICE: stop an array, or remove a device of the device mapper: a
# volume of LVM, an opened LUKS
shut() {
	case $1 in
	md*) has mdadm || refuse "the array $1 is on one of the disks, and mdadm is missing"
		within "mdadm --stop of $1" mdadm --stop "/dev/$1" ;;
	dm-*) has dmsetup || refuse "$1 is on one of the disks, and dmsetup is missing"
		rd "$root/sys/class/block/$1/dm/name" && within "dmsetup remove of $R" dmsetup remove "$R" ;;
	*) refuse "one of the disks is used by $1, which ump cannot close" ;;
	esac
}

# close_all: whatever this system opened on the disks, from the top down.
# udev may open something once more, so it looks again at the end.
close_all() {
	round=0
	while :; do
		tree
		shared
		leave
		[ -n "$up" ] || return 0
		round=$((round + 1))
		[ $round -le 20 ] || refuse "one of the disks is still used by${up}"
		for top in $up; do
			free=1
			for x in "$root/sys/class/block/$top"/holders/* "$root/sys/class/block/$top/$top"*/holders/*; do [ ! -e "$x" ] || free=0; done
			[ $free = 0 ] || shut "$top"
		done
		! has udevadm || udevadm settle --timeout=10 >/dev/null 2>&1 9>&-
		[ $round -lt 3 ] || sleep 1
	done
}

# idle: refuse when a program has a disk or a partition open to write to it:
# what it still has to write would be on the disk after the erase
idle() {
	x=$(ls -l "$root"/proc/[0-9]*/fd "$root/proc/self/fd" 2>/dev/null | awk -v on="$on" '
		/:$/ && !/ -> / { n = split($0, p, "/"); pid = p[n - 1]; next }
		$1 ~ /^l.w/ && $NF ~ "^/dev/" {
			n = split($NF, p, "/")
			if (index(on, " " p[n] " ")) { print pid, $NF; exit }
		}')
	[ -n "$x" ] || return 0
	rd "$root/proc/${x%% *}/comm" || R='a program'
	refuse "$R (process ${x%% *}) has ${x#* } open and may write to it"
}

# --- start, status, stop ----------------------------------------------------

# meant: whether the disk begins with the table that it is known by
meant() {
	set -- $(begins)
	[ "table:$2" = "$mark" ]
}

# start: the disks that are named and no others, closed, and an erase that
# runs by itself. One that runs already is left alone: status says which.
start() {
	tools
	folder
	exec 9>>"$d/lock"
	if ! lock 9 3; then
		exec 9>&-
		status
		return
	fi
	turn_now
	if [ "$R" != "$turn" ]; then
		rd "$d/end" || [ ! -e "$d/id" ] || R=cut-off
		case $R in "done"|failed|cut-off) ;; *) refuse "it was stopped by somebody else at this moment" ;; esac
		exec 9>&-
		status
		return
	fi
	uptime
	began=$R
	starting $$ "the disks"
	# (status takes nothing for true that it read while the ID went)
	rm -f "$d/id"
	rm -f "$d"/pid "$d"/end "$d"/unbootable "$d"/refused "$d"/no "$d"/disk.* "$d"/cut.* "$d"/at.* "$d"/gate.* "$d"/why.* "$d"/closed.*
	names=
	while read -r key name size mark _; do
		[ -n "$key" ] || continue
		names="$names $name"
		there || refuse "$(another)"
		case $mark in table:*) hold meant || refuse "$(another)" ;; esac
	done <<-END
	$job
	END
	[ -n "$names" ] || refuse "no disk is named"
	close_all
	idle
	n=0
	while read -r key name size mark known phase from _; do
		[ -n "$key" ] || continue
		n=$((n + 1))
		note "$phase" "$from"
	done <<-END
	$job
	END
	echo $((turn + 1)) >"$d/turn" && printf '%s\n' "$job" >"$d/job" && printf '%s\n' "$record" >"$d/record" &&
		printf "op=run\nroot='%s'\n%s\n" "$root" "$text" >"$d/run.sh" &&
		printf '%s\n' "$run" >"$d/id.new" && mv "$d/id.new" "$d/id" || refuse "the erase cannot be written down below /run"
	rm -f "$d/start"
	began=
	(setsid sh "$d/run.sh" </dev/null >/dev/null 2>&1 &)
	exec 9>&-
	# until it is sure whether it begins, and then long enough to say that
	# nothing starts any more, or that it went wrong
	i=0
	while [ $i -lt $((60 + readies)) ] && [ ! -e "$d/gate.1" ] && [ ! -e "$d/refused" ] && [ ! -e "$d/end" ]; do
		i=$((i + 1))
		moment $i
		! unlocked || break
	done
	! rd "$d/refused" || refuse "$R"
	i=0
	while [ $i -lt 55 ] && [ ! -e "$d/unbootable" ] && [ ! -e "$d/end" ]; do
		i=$((i + 1))
		moment $i
		! unlocked || break
	done
	status
}

another() { echo "$name is not the disk that was found under this name"; }
turn_now() { rd "$d/turn" || R=0; }
unlocked() { (flock -n -s 9) 9>>"$d/lock"; }

# status: "run none", or "run ID running" or "run ID ended WORD", with the
# record that this erase was started with and a line for each disk; or "run
# starting SECONDS WHAT", since when a start goes on and what it waits for
status() {
	i=0
	while :; do
		if rd "$d/id"; then
			id=$R
			x=$(stands)
			! rd "$d/id" || [ "$R" != "$id" ] || { printf '%s\n' "$x"; return; }
		else
			turn_now
			[ -e "$d/lock" ] && ! unlocked || { tell "turn $R"; tell "run none"; return; }
		fi
		# somebody starts one right now
		if [ $i -ge 10 ]; then
			tell "turn $R"
			waits
			uptime
			tell "run starting $((R - since)) $what"
			return
		fi
		i=$((i + 1))
		sleep 1
	done
}
# waits: $since and $what of a start, and $pids
waits() {
	since='' pids=- what=
	[ ! -r "$d/start" ] || read -r since pids what <"$d/start"
	[ -n "$since" ] || { uptime; since=$R; }
}
stands() {
	turn_now
	tell "turn $R"
	word=running
	! unlocked || { rd "$d/end"; word="ended ${R:-cut-off}"; }
	tell "run $id $word"
	rd "$d/record"
	tell "record $R"
	for x in "$d"/disk.*; do
		! rd "$x" || tell "disk $R"
	done
}

# stop: the erase and all that it started are ended, or the start of one. A
# write that the kernel has begun may take a while to come to its end; "busy"
# and what a start waits for when it has not after a minute.
stop() {
	i=0
	# (start needs the folder and flock too)
	has flock && mkdir -p "$d" && : >>"$d/lock" || { tell free; return; }
	while :; do
		if (
			flock -n 9 || exit 1
			turn_now
			echo $((R + 1)) >"$d/turn"
			[ ! -e "$d/id" ] || [ -e "$d/end" ] || echo stopped >"$d/end"
		) 9>>"$d/lock"; then break; fi
		! rd "$d/pid" || kill -s KILL -- "-$R" 2>/dev/null
		waits
		for x in $(items "$pids"); do [ "$x" = - ] || kill -s KILL "$x" 2>/dev/null; done
		[ $i -lt 60 ] || { tell "busy $what"; return; }
		i=$((i + 1))
		sleep 1
	done
	tell free
}

# --- the erase itself -------------------------------------------------------

# note PHASE BYTES [REASON]: how far the erase of disk number $n is, for
# status. BYTES are those from the beginning that are overwritten: the next
# erase goes on there.
note() {
	cut=0
	[ ! -e "$d/cut.$n" ] || cut=1
	printf '%s\n' "$key $name $1 $2 $cut${3:+ $3}" >"$d/new.$n" && mv "$d/new.$n" "$d/disk.$n"
}
failed() { note failed "$1" "$2"; }
items() { [ "$1" = - ] || printf '%s\n' "$1" | tr , '\n'; }

# gate N SECONDS: opens gate N once all disks have come to it, or without the
# late ones after a time: a disk that hangs keeps no other from its erase. The
# gates after the first do not wait a second time for one that was late ($late).
late=
gate() {
	g_i=0
	while :; do
		g_n=1 g_late=
		while [ $g_n -le $total ]; do
			case "$late " in *" $g_n "*) ;; *) [ -e "$d/at.$1.$g_n" ] || g_late="$g_late $g_n" ;; esac
			g_n=$((g_n + 1))
		done
		[ -n "$g_late" ] && [ $g_i -lt $((50 + $2)) ] || break
		g_i=$((g_i + 1))
		moment $g_i
	done
	if [ "$1" = 1 ]; then
		for x in "$d"/why.*; do ! rd "$x" || return 1; done
	else
		late=$late$g_late
	fi
	: >"$d/gate.$1"
}

# pass N: this disk has come to gate N, and waits for it to open. 1: the
# erase does not begin, or nobody is there who opens it.
pass() {
	: >"$d/at.$1.$n"
	p_i=0
	until [ -e "$d/gate.$1" ]; do
		[ ! -e "$d/no" ] && kill -0 $$ 2>/dev/null || return 1
		p_i=$((p_i + 1))
		moment $p_i
	done
}

# unfit WHY: this disk must not be written to. Nothing is erased then; but
# where the others went on without it, it alone is not, and is as far as it was.
unfit() {
	printf '%s\n' "$1" >"$d/why.$n"
	! pass 1 || failed "$from" "$1"
}

# ready: why the disk must not be written to, or nothing. It is open here and
# stays so until its erase is over: what is sure now stays sure. The kernel
# reads no partition table again of a disk that something uses, also what is
# not seen from here: a mount of another namespace, the journal of a file
# system on another disk, a program that has a partition open.
ready() {
	case $mark in
	table:*) meant || { another; return; } ;;
	-) empty 0 $mib || { another; return; } ;;
	esac
	[ "$(direct)" != flags ] || { echo "$no_direct"; return; }
	r_i=0
	while :; do
		x=$(blockdev --rereadpt "$at" 2>&1 >/dev/null) && return 0
		# (not every device has partitions)
		case $x in *[Bb]usy*) ;; *) return 0 ;; esac
		[ $r_i -lt 10 ] || break
		r_i=$((r_i + 1))
		sleep 1
	done
	echo "something uses $name or a partition of it: a mount in another namespace, the journal of a file system on another disk, or a program that has it open"
}

# life: the erase of one disk, which it has open from here to the end. udev
# leaves a disk alone that somebody has locked, so that it does not start an
# array from the partitions that are about to go.
life() {
	lock 8 30
	x=$(ready)
	[ -z "$x" ] || { unfit "$x"; return; }
	pass 1 || return 0
	disarm
	# (when nobody opens it, another disk may still start the old system)
	pass 2 || return 0
	sound=1
	ends || sound=0
	blockdev --rereadpt "$at" >/dev/null 2>&1
	flock -u 8
	pass 3
	smalls || sound=0
	if [ $sound = 1 ]; then
		: >"$d/cut.$n"
		case $phase in zeros|read-back) note "$phase" "$from" ;; *) note unbootable 0 ;; esac
	fi
	pass 4
	whole
}

# partitions FROM UPTO: those in the GPT of the disk, or of a part of it that
# has one of its own: a line "KIND AT BYTES" each. KIND is 1 for an EFI system
# partition, 2 for one that a BIOS starts from (GRUB's, FreeBSD's), 3 for BOOT
# beside STATE, where Talos has its kernel for a BIOS, and 4 for any other; but
# nothing else of a Talos is named. Of the two tables it is the one that
# firmware takes: the first whose entries have the sum that its header says.
# Where neither has, it is the first that has a header. Never both: an old
# one at the end of the disk may name places where META and STATE are now.
partitions() {
	use=
	for x in $(($1 + lb)) $(($2 - lb)); do
		# (it says itself where it is: one that an array left at the end of its
		# disk says something else.) Where the entries are, how many bytes, of
		# 256 as Linux has it, how many each has, and their sum
		set -- "$1" "$2" $(get "$x" "$lb" | od -An -v -tx1 | awk -v here="$x" -v from="$1" -v upto="$2" -v lb="$lb" "$numbers"'
			END {
				at = from + num(72, 8) * lb; each = num(84, 4); all = num(80, 4) * each
				if (hex(0, 8) == "4546492050415254" && from + num(24, 8) * lb == here && each >= 128 && at < upto) printf "%.0f %.0f %.0f %s", at, (all > 32768 ? 32768 : all), each, hex(88, 4)
			}')
		[ $# = 6 ] || continue
		use=${use:-$3 $4 $5}
		[ "$(crc "$3" "$4")" != "$6" ] || { use="$3 $4 $5"; break; }
	done
	set -- "$1" "$2" $use
	[ $# = 5 ] || return 0
	get "$3" $((($4 + lb - 1) / lb * lb)) | od -An -v -tx1 | awk -v from="$1" -v upto="$2" -v lb="$lb" -v each="$5" "$numbers"'
		END {
			for (e = 0; e + 128 <= n; e += each) if (hex(e + 56, 12) == "530054004100540045000000") talos = 1
			for (e = 0; e + 128 <= n; e += each) {
				type = hex(e, 16); name = hex(e + 56, 12)
				if (type == "28732ac11ff8d211ba4b00a0c93ec93b") kind = 1
				else if (type == "4861682149646f6e744e656564454649" || type == "9d6bbd83417fdc11be0b001560b84f0f") kind = 2
				else if (talos && name == "42004f004f00540000000000") kind = 3
				else if (talos || type !~ /[1-9a-f]/) continue
				else kind = 4
				at = from + num(e + 32, 8) * lb; end = from + (num(e + 40, 8) + 1) * lb
				if (end > upto) end = upto
				if (at > from && at < end) printf "%d %.0f %.0f\n", kind, at, end - at
			}
		}'
}

# crc FROM BYTES: the CRC-32 of a part of the disk in hex, as a GPT has it:
# gzip writes the same one behind what it packs
crc() { get "$1" "$2" | gzip -c 2>/dev/null | tail -c 8 | od -An -v -tx1 | tr -d ' \n' | sed 's/........$//'; }

# mbr AT [EXTENDED DEPTH]: the partitions of a disk that has an MBR and no GPT,
# in the same way: 1 for an EFI system partition, 4 for any other. An extended
# one begins with a sector of this kind too, which has one partition and says
# where the next such sector is, counted from where the extended one (EXTENDED)
# begins. Nothing where a partition of the type ee stands for a GPT, and where
# a boot sector has something else in the place of the partitions.
mbr() {
	get "$1" "$lb" | od -An -v -tx1 | awk -v at="$1" -v extended="$2" -v upto="$size" -v lb="$lb" "$numbers"'
		END {
			if (b[510] b[511] != "55aa") exit
			for (e = 446; e < 510; e += 16) if (b[e] != "00" && b[e] != "80" || b[e + 4] == "ee") exit
			for (e = 446; e < 510; e += 16) {
				type = b[e + 4]; kind = (type == "05" || type == "0f" || type == "85") ? 5 : type == "ef" ? 1 : 4
				from = (kind == 5 ? extended : at) + num(e + 8, 4) * lb; end = from + num(e + 12, 4) * lb
				if (end > upto) end = upto
				if (type == "00" || from <= at || from >= end || kind == 5 && at > 0 && more++) continue
				printf "%d %.0f %.0f\n", kind, from, end - from
			}
		}' | while read -r kind at_x len_x; do
		if [ "$kind" != 5 ]; then echo "$kind $at_x $len_x"
		elif [ "${3:-0}" -lt $most ]; then mbr "$at_x" "${2:-$at_x}" $((${3:-0} + 1)); fi
	done
}

# what awk needs for these: b, the n bytes that od gives; hex, some of them as
# digits; and num, a number, which has its last byte first
numbers='
	{ for (i = 1; i <= NF; i++) b[n++] = $i }
	function hex(at, len,   r) { while (len-- > 0) r = r b[at++]; return r }
	function digit(x, i) { return index("0123456789abcdef", substr(x, i, 1)) - 1 }
	function num(at, len,   r) { while (len-- > 0) r = r * 256 + digit(b[at + len], 1) * 16 + digit(b[at + len], 2); return r }'

# starters: what starts the system on the disk, as mbr or partitions says it, in
# the order in which it goes. It is read from the disk: the kernel may show no
# partitions of one that is half of a mirror. Half of a mirror over partitions
# begins with a table of its own, and UEFI starts from what that names too. A
# GPT beside an MBR with partitions is an old one, which no firmware reads.
starters() {
	sector
	x=$(mbr 0)
	if [ -n "$x" ]; then printf '%s\n' "$x"; else partitions 0 "$size"; fi | while read -r kind at_x len_x; do
		echo "$kind $at_x $len_x"
		[ "$kind" != 4 ] || partitions "$at_x" $((at_x + len_x))
	done | awk '$1 < 4' | sort -k 1,1n -k 2,2n
}

# disarm: nothing starts from the disk any more, and all the rest of it is as it
# was. The first MiB of a partition is enough: there a file system has its head,
# and a boot loader its beginning. A disk that takes no zeros there goes on.
disarm() {
	starters | while read -r _ at_x len_x; do
		[ "$len_x" -le $mib ] || len_x=$mib
		zero "$at_x" "$len_x" 1M
	done
}

# ends: the first and the last MiB, where the partition tables are
ends() {
	last=$((size - mib)) went=0
	zero 0 $mib 1M || went=1
	zero $last $mib 1M || went=1
	empty 0 $mib && empty $last $mib || went=1
	return $went
}

# smalls: the small partitions
smalls() {
	went=0
	for x in $(items "$list"); do
		at_x=$((${x%:*} * 512)) len_x=$((${x#*:} * 512))
		zero $at_x $len_x 1M && empty $at_x $len_x || went=1
	done
	return $went
}

# blank UPTO: whether what is most likely to hold something is empty, up to a
# byte: the first and the last 4 MiB, the small partitions, the places that held
# data, and others all over the disk. $W says what is not.
blank() {
	W=
	b_end=$((4 * mib))
	blank_at 0 $b_end "$1" && blank_at $((size - b_end)) $b_end "$1" || return 1
	for x in $(items "$list"); do blank_at $((${x%:*} * 512)) $((${x#*:} * 512)) "$1" || return 1; done
	set -- "$1" $(for x in $(items "$places") $(spread); do [ $(((x + 1) * 4096)) -gt "$1" ] || echo "$x"; done)
	shift
	! blocks "$@" | zeros $(($# * 4096)) || return 0
	# which one it was
	for x in "$@"; do blank_at $((x * 4096)) 4096 "$size" || return 1; done
	W="it did not read the same twice"
	return 1
}
blank_at() {
	[ $(($1 + $2)) -le "$3" ] || return 0
	empty "$1" "$2"
	case $? in
	0) return 0 ;;
	1) W="it is not empty at byte $1" ;;
	*) W="it cannot be read at byte $1" ;;
	esac
	return 1
}

# proves: whether one of the places that held something does so still. One
# that is empty already, from an overwrite that did not come to its end, says
# nothing of a discard.
proves() {
	[ "$known" = 1 ] || return 1
	set -- $(items "$places")
	blocks "$@" | zeros $(($# * 4096))
	[ $? = 1 ]
}

# discard: whether the disk took a discard of everything, and has it for good:
# some keep what is discarded in a memory that goes with the power. It is made in
# steps of a GiB, each from a multiple of a GiB on. Of a longer one the kernel
# makes requests that end, from 4 GiB on, 4 KiB beside such a border, and a
# virtual disk that keeps blocks of 64 KiB leaves the block there as it is, for
# each request names only a part of it. Where the disk takes less at once the
# kernel cuts a step, and side by side is faster than one after the other; only
# where that is no whole part of a GiB the steps are the largest power of two
# that it takes. (The blkdiscard of busybox has no steps. What is left then is
# found as it is read.)
discard() {
	has blkdiscard && rd "$root/sys/class/block/$name/queue/discard_max_bytes" && [ "$R" -gt 0 ] || return 1
	step=$piece
	[ $((piece % R)) = 0 ] || while [ $step -gt "$R" ] && [ $step -gt $mib ]; do step=$((step / 2)); done
	o=0
	while [ $o -lt "$size" ]; do
		note discard $o
		l=$discard_piece
		[ $((o + l)) -le "$size" ] || l=$((size - o))
		blkdiscard -p $step -o $o -l $l "$at" >/dev/null 2>&1 </dev/null ||
			blkdiscard -o $o -l $l "$at" >/dev/null 2>&1 </dev/null || return 1
		o=$((o + l))
	done
	flush
}

# nulls ARGUMENTS: how many bytes dd reads before the first block that is not
# empty, or cannot be read. It passes over blocks of zeros (sparse), and
# /dev/full takes no others. So they go through no pipe and no other program,
# which is slower than many a disk.
nulls() { dd bs=$block conv=sparse "$@" 2>&1 >/dev/full </dev/null | sed -n 's/^\([0-9][0-9]*\) bytes.*/\1/p'; }

# clear FROM BYTES: $R, how many bytes from there on are empty, up to the first
# block that is not, or cannot be read. Where dd does not tell ($quick), a part
# is read after the other, and the block is looked for in halves of the one that
# is not empty: it costs no more than two parts that are read once more.
clear() {
	if [ -n "$quick" ]; then
		R=$(nulls if="$at" iflag=direct,skip_bytes,count_bytes,fullblock skip="$1" count="$2")
		R=${R:-0}
		return
	fi
	R=0
	while :; do
		[ $R -lt "$2" ] || return 0
		c_l=$part
		[ $((R + c_l)) -le "$2" ] || c_l=$(($2 - R))
		empty $(($1 + R)) $c_l || break
		R=$((R + c_l))
	done
	while [ $c_l -gt $block ]; do
		c_h=$(((c_l / block + 1) / 2 * block))
		if empty $(($1 + R)) $c_h; then R=$((R + c_h)) c_l=$((c_l - c_h)); else c_l=$c_h; fi
	done
}

# every: reads every byte of the disk. A block that is not empty, or cannot be
# read, gets zeros and is read once more. $from is how far it came, and all
# before that is empty. It ends before its time at a block where the zeros do
# not help ($doubt), and where a piece has too many such blocks.
every() {
	quick=
	if [ -c /dev/full ] && [ "$(nulls if=/dev/zero count=1)" = $block ] && [ "$(nulls if=/dev/urandom count=1)" = 0 ]; then quick=1; fi
	while [ "$from" -lt "$size" ]; do
		note read-back "$from"
		e_n=0 e_end=$((from + piece))
		[ $e_end -le "$size" ] || e_end=$size
		while clear "$from" $((e_end - from)); from=$((from + R)); [ "$from" -lt $e_end ]; do
			e_n=$((e_n + 1)) e_l=$block doubt=$from
			[ $((from + e_l)) -le $e_end ] || e_l=$((e_end - from))
			[ $e_n -le $spots ] && zero "$from" $e_l 4M && empty "$from" $e_l || return
			from=$((from + e_l)) doubt=
		done
	done
}

# settle: reads the block at $doubt, which has its zeros by now, up to a place
# that took none. One that is not empty all the same counts as one that could not
# be overwritten: how far the erase is stays there, and the next one comes back to
# it. Else that one would overwrite the disk and not know that it has to look here.
settle() {
	s_l=$block
	[ $((doubt + s_l)) -le "${bad:-$size}" ] || s_l=$((${bad:-$size} - doubt))
	if [ $s_l -gt 0 ] && ! blank_at "$doubt" $s_l "$size"; then
		bad=$doubt lost=$((lost + s_l)) why="zeros were written there, and ${W% at byte*}"
	fi
	doubt=
}

# whole: the disk as a whole. What takes no zeros is left out and named, and
# all the rest is overwritten: $bad is the first such byte, $why the reason,
# $lost how many bytes these are. An erase that was cut off while it read the
# disk reads it from the beginning.
whole() {
	bad='' why='' lost=0 dead=0 doubt=
	if [ "$phase" != zeros ]; then
		from=0
		if [ $sound = 1 ] && { [ "$phase" = read-back ] || { proves && discard; }; }; then
			note read-back 0
			! blank "$size" || every
			if [ "$from" = "$size" ]; then note "done" "$size"; return; fi
		fi
	else
		# (the erase before may have ended at a block that does not become empty)
		doubt=$from
		# somebody wrote to it since, or it lost what it had taken
		blank "$from" || from=0
	fi
	o=$from
	while [ "$o" -lt "$size" ]; do
		note zeros "${bad:-$o}" "${bad:+$(left); it is at byte $o now}"
		l=$piece
		[ $((o + l)) -le "$size" ] || l=$((size - o))
		if zero "$o" $l 4M; then
			dead=0
		elif ! mend "$o" $l; then
			lost=$((lost + size - o - l))
			break
		fi
		[ -z "$doubt" ] || [ "$doubt" -ge $((o + l)) ] || settle
		o=$((o + l))
	done
	[ $lost -lt "$size" ] || { failed 0 "it cannot be written: $why"; return; }
	[ -z "$bad" ] || { failed "$bad" "$(left); the rest was overwritten"; return; }
	note read-back "$size"
	if blank "$size"; then
		: >"$d/cut.$n"
		note "done" "$size"
	else
		failed 0 "$W, after it was overwritten"
	fi
}
left() { echo "$(((lost + mib - 1) / mib)) MiB could not be overwritten, the first at byte $bad: $why"; }

# mend FROM BYTES: a piece that did not go as a whole, MiB by MiB. A write that
# fails may take half a minute: after 16 the rest of the piece is left out.
# 1: the last 64 all failed, and this disk takes nothing any more.
mend() {
	m_o=$1 m_end=$(($1 + $2)) m_n=0
	while [ $m_o -lt $m_end ]; do
		m_l=$mib
		[ $((m_o + m_l)) -le $m_end ] || m_l=$((m_end - m_o))
		if zero $m_o $m_l 1M; then
			dead=0
		else
			[ -n "$bad" ] || bad=$m_o why=$E
			m_n=$((m_n + 1)) dead=$((dead + 1))
			[ $m_n -lt 16 ] || m_l=$((m_end - m_o))
			lost=$((lost + m_l))
		fi
		m_o=$((m_o + m_l))
	done
	[ $dead -lt 64 ]
}

run() {
	echo $$ >"$d/pid"
	total=0
	while read -r key name size mark known phase from list places; do
		[ -n "$key" ] || continue
		total=$((total + 1))
		n=$total
		{
			hold life
			x=$?
			if [ $x = 9 ]; then
				unfit "$(another)"
			elif [ ! -e "$d/at.1.$n" ]; then
				# (it cannot even be opened: the others can)
				! pass 1 || failed "$from" "it cannot be opened"
			fi
			for x in 1 2 3 4; do : >"$d/at.$x.$n"; done
		} &
	done <"$d/job"
	if ! gate 1 $readies; then
		# before anything was written: there is no erase
		: >"$d/no"
		rm -f "$d/id"
		uptime
		began=$R
		starting - "a disk that does not answer"
		for x in "$d"/why.*; do ! rd "$x" || break; done
		printf '%s\n' "$R" >"$d/refused.new" && mv "$d/refused.new" "$d/refused"
		return
	fi
	gate 2 $steps
	gate 3 $steps
	gate 4 $steps
	n=1
	while [ $n -le $total ] && [ -e "$d/cut.$n" ]; do n=$((n + 1)); done
	[ $n -le $total ] || : >"$d/unbootable"
	wait
	word=done n=1
	while [ $n -le $total ]; do
		rd "$d/disk.$n"
		set -- $R
		[ "$3" = "done" ] || word=failed
		n=$((n + 1))
	done
	echo $word >"$d/end.new" && mv "$d/end.new" "$d/end"
}

case $op in
look|start|status|stop)
	"$op"
	tell end ;;
run) run ;;
esac
