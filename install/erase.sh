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
# were not empty, both with commas. The answer is lines "ump-erase", a tab and
# words; the last one is "end".
#
# The order of an erase: the first and the last MiB of all disks, so that
# nothing starts from them any more; then all small partitions, where Talos
# has its keys; then each disk as a whole, side by side. A discard counts
# only when the places that held something right before it read back empty;
# else, and where these are not known, every byte is overwritten.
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
# how much is written, or discarded, before the erase notes how far it is
piece=1073741824
discard_piece=17179869184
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

# begins: what the disk begins with, as gpt says it. When the first 4 KiB are
# empty the GUID is that of the GPT at the end of the disk: so one is known
# whose first MiB was overwritten, or half of it, and whose last one was not.
begins() {
	lb=512
	! rd "$root/sys/class/block/$name/queue/logical_block_size" || lb=$R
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
# late ones after a time: a disk that hangs keeps no other from its erase
gate() {
	g_i=0
	while [ $g_i -lt $((50 + $2)) ]; do
		g_n=1
		while [ $g_n -le $total ] && [ -e "$d/at.$1.$g_n" ]; do g_n=$((g_n + 1)); done
		[ $g_n -le $total ] || break
		g_i=$((g_i + 1))
		moment $g_i
	done
	if [ "$1" = 1 ]; then
		for x in "$d"/why.*; do ! rd "$x" || return 1; done
	fi
	: >"$d/gate.$1"
}

# pass N: this disk has come to gate N, and waits for it to open. 1: the
# erase does not begin.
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
# where the others went on without it, it alone is not.
unfit() {
	printf '%s\n' "$1" >"$d/why.$n"
	! pass 1 || failed 0 "$1"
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
	sound=1
	ends || sound=0
	blockdev --rereadpt "$at" >/dev/null 2>&1
	flock -u 8
	pass 2
	smalls || sound=0
	if [ $sound = 1 ]; then
		: >"$d/cut.$n"
		case $phase in zeros) note zeros "$from" ;; *) note unbootable 0 ;; esac
	fi
	pass 3
	whole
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

# blank UPTO: whether what can prove it is empty, up to a byte: the first
# and the last 4 MiB, the small partitions, the places that held data, and
# others all over the disk. $W says what is not.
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
# some keep what is discarded in a memory that goes with the power
discard() {
	has blkdiscard && rd "$root/sys/class/block/$name/queue/discard_max_bytes" && [ "$R" -gt 0 ] || return 1
	o=0
	while [ $o -lt "$size" ]; do
		note discard $o
		l=$discard_piece
		[ $((o + l)) -le "$size" ] || l=$((size - o))
		blkdiscard -o $o -l $l "$at" >/dev/null 2>&1 </dev/null || return 1
		o=$((o + l))
	done
	flush
}

# whole: the disk as a whole. What takes no zeros is left out and named, and
# all the rest is overwritten: $bad is the first such byte, $why the reason,
# $lost how many bytes these are.
whole() {
	bad='' why='' lost=0 dead=0
	if [ "$phase" != zeros ]; then
		from=0
		if [ $sound = 1 ] && proves && discard; then
			note read-back "$size"
			if blank "$size"; then note "done" "$size"; return; fi
		fi
	elif ! blank "$from"; then
		# somebody wrote to it since, or it lost what it had taken
		from=0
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
				! pass 1 || failed 0 "it cannot be opened"
			fi
			for x in 1 2 3; do : >"$d/at.$x.$n"; done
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
