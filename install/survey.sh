#!/bin/sh
# Copyright 2026 Oleg Zhurko
# Author: Oleg Zhurko <oleg@zhurko.de>
# SPDX-License-Identifier: Apache-2.0
#
# What is on this machine's disks, without writing to them. ump sends it
# to "sh -s" over SSH with a first line in front (pkg/disks, Script):
#
#   m=MARKER; mode=running|rescue|disks; folders=0|1; limit=SECONDS
#
# running   the system that runs: it is asked and read, nothing is started,
#           activated or mounted.
# rescue    a system in memory whose disks nobody uses: arrays are started
#           read-only, plain and thin volumes activated read-only, file
#           systems mounted read-only without their journal, and all of it
#           is taken back at the end. What would write to the disks all the
#           same stays closed. Refused where / is on a disk, and while ump
#           installs a system there.
# disks     which disks there are, in any system, and nothing of what is on
#           them: no disk is read, so that one that does not answer holds
#           nothing up.
#
# The answer is lines "MARKER SECTION" with the section's records after
# each: a type and its fields, separated by tabs, where every byte below
# 0x21, 0x5c and above 0x7e is \ooo, as in /proc/self/mountinfo. The last
# line is "MARKER end ok", or "MARKER end limit" when the time ran out.
# Runs with dash, busybox and bash. Everything is in functions and the last
# line starts them: a script that was cut off on its way does nothing.

# libblkid, which btrfs asks for its devices, would leave its cache in /run
export LC_ALL=C TZ=UTC0 BLKID_FILE=/dev/null
PATH=/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/sbin:/usr/local/bin:$PATH
export PATH
umask 077
tab=$(printf '\t')
nl='
'

# the folders where the data of a server is when it is on its root; pkg/disks
# has the same list (KnownFolders), and a test compares them
known='/srv /data /var/www /var/mail /var/vmail /var/opt /home /root /opt'
for k in cassandra ceph clickhouse consul containerd containers couchdb docker dovecot elasticsearch etcd \
	forgejo gitea gitlab glusterd grafana incus influxdb jellyfin jenkins k0s kafka kubelet ldap libvirt loki \
	lxc lxd machines mariadb meilisearch minio mongo mongodb mysql nats neo4j nextcloud nomad opensearch \
	pgsql plexmediaserver postgresql prometheus rabbitmq rancher redis samba solr valkey vault \
	victoria-metrics vz zookeeper; do
	known="$known /var/lib/$k"
done

# esc(s): s with the bytes escaped, at most its first 4096; esc(s, 1): a
# value of the kernel's, whose \ooo stay as they are
awk_esc='
function esc(s, kept,   i, c, r) {
	s = substr(s, 1, 4096)
	if (s ~ "^[0-9A-Za-z._:/+,=@%-]*$") return s
	for (i = 1; i <= length(s); i++) {
		c = substr(s, i, 1)
		r = r (kept && c == "\\" ? c : (c in byte) ? byte[c] : "\\077")
	}
	return r
}
BEGIN {
	for (i = 1; i < 256; i++) {
		c = sprintf("%c", i)
		byte[c] = (i > 32 && i < 127 && i != 92) ? c : sprintf("\\%03o", i)
	}
}'

has() { command -v "$1" >/dev/null 2>&1; }
sec() { printf '%s %s\n' "$m" "$1"; }

# rest: whether time is left, and how many seconds ($left)
rest() {
	up=
	read -r up _ </proc/uptime
	up=${up%%.*}
	left=$((until - ${up:-0}))
	[ "$left" -gt 0 ]
}

# lim SECONDS COMMAND...: the command without input, ended after that time
# or when the look's time is over
lim() {
	rest || return 124
	lim_s=$1
	shift
	[ "$lim_s" -le "$left" ] || lim_s=$left
	if [ "$timed" = 1 ]; then timeout -s KILL "$lim_s" "$@"; else "$@"; fi </dev/null
}

# ended SECONDS COMMAND...: lim, and after the output a line "?MARKER STATUS".
# What waits for a file system whose server does not answer takes no signal:
# such a command is left behind, and its output lacks that line.
ended() {
	rest || left=0
	ended_s=$((($1 < left ? $1 : left) + 5))
	{ { lim "$@"; echo "?$m $?"; } & } | if [ "$timed" = 1 ]; then
		timeout -s KILL $ended_s awk -v end="?$m" '{ print } $1 == end { exit }'
	else
		awk -v end="?$m" '{ print } $1 == end { exit }'
	fi
}

# back COMMAND...: one that takes a step of the look back, also when the
# time is over
back() {
	if [ "$timed" = 1 ]; then timeout -s KILL 20 "$@"; else "$@"; fi </dev/null >/dev/null
}

# octal SKIP: stdin without its first SKIP bytes, escaped
octal() {
	od -An -v -to1 | awk -v skip="$1" '
		BEGIN { for (i = 33; i < 127; i++) if (i != 92) c[sprintf("%03o", i)] = sprintf("%c", i) }
		{ for (i = 1; i <= NF && n < skip + 4096; i++) if (++n > skip) printf "%s", ($i in c) ? c[$i] : "\\" $i }'
}

# esc VALUE: $E, the value escaped
plain='*[!0-9A-Za-z._:/+,=@%-]*'
spaced='*[!0-9A-Za-z._:/+,=@% -]*'
esc() {
	E=$1
	[ ${#E} -le 4096 ] || { E=$(printf %s "$1" | octal 0); return; }
	case $E in
	$spaced) E=$(printf %s "$1" | octal 0) ;;
	$plain)
		esc_e=
		while :; do
			case $E in
			*' '*) esc_e=$esc_e${E%%' '*}'\040'; E=${E#*' '} ;;
			*) E=$esc_e$E; break ;;
			esac
		done ;;
	esac
}

# add KEY VALUE: a field of the record $F, when there is a value
add() {
	[ -n "$2" ] || return 0
	esc "$2"
	F=$F$tab$1=$E
}

# rd FILE: $R, the first line of a file of the kernel's
rd() {
	R=
	[ -r "$1" ] && read -r R <"$1"
	[ -n "$R" ]
}

# node NAME: $D, the device's file
node() {
	case $1 in
	*!*) D=/dev/${1%%!*}/${1#*!} ;;
	*) D=/dev/$1 ;;
	esac
}

# inside ROOT PATH: $I, the path in the system whose root is mounted at
# ROOT ("" is the running one), with its links followed inside that root,
# and $in_at, the path as that system has it. The status is 1 when nothing
# is there, 2 when the path leads to one of $others, and 3 when it leads
# to a place whose own folder is not known.
#
# $others are the places where another file system is mounted than the
# root's, one in a line, escaped. They are known by their names alone and
# never touched: an automount would mount its disk, and what does not
# answer would hold the look for ever.
inside() {
	in_r=$1
	in_at='' in_to=$2 in_n=0
	while [ -n "$in_to" ]; do
		in_c=${in_to%%/*}
		case $in_to in */*) in_to=${in_to#*/} ;; *) in_to= ;; esac
		case $in_c in
		''|.) continue ;;
		..) in_at=${in_at%/*}; continue ;;
		esac
		if [ -n "$others" ]; then
			esc "$in_at/$in_c"
			case $nl$others$nl in *"$nl$E$nl"*) return 2 ;; esac
		fi
		placed "$in_at/$in_c" || return 3
		if [ -L "$I" ]; then
			# as many as the kernel follows
			in_n=$((in_n + 1))
			[ $in_n -le 40 ] || return 1
			in_l=$(readlink "$I")
			case $in_l in /*) in_at= ;; esac
			in_to=$in_l/$in_to
		else
			in_at=$in_at/$in_c
		fi
	done
	placed "$in_at" && [ -e "$I" ]
}

# placed PATH: $I, where a path of the system at $in_r is: under its root,
# or under one of $places, the words "PLACE FOLDER" of every place where
# more of the root's file system is mounted in that system; FOLDER is "-"
# when it is not known
placed() {
	I=$in_r$1
	pl_at='' pl_p=''
	for pl_q in $places; do
		[ -n "$pl_p" ] || { pl_p=$pl_q; continue; }
		case $1/ in
		"$pl_p"/*) [ ${#pl_p} -le ${#pl_at} ] || { pl_at=$pl_p; I=$pl_q${1#"$pl_p"}; } ;;
		esac
		pl_p=
	done
	case $I in -*) return 3 ;; esac
}

# file ROOT PATH: inside, for a file that can be read to its end: a pipe in
# its place would never give one
file() { inside "$1" "$2" && [ -f "$I" ]; }

# --- the rescue system's steps, and back ---------------------------------

# root_on IMAGE: what / is on, as a word and what mountinfo says of it:
# "memory", also where it comes over the network; "disk ..."; or "unsure
# ...", where neither can be seen from here. IMAGE is 1 in ump's own
# image. ump asks the rescue systems of providers the same: it cuts this
# function out by its first and its last line (internal/install/run.go).
#
# What an overlay writes to says where it is. Where that place is hidden, it
# is in memory in ump's image, and in another system when no disk is
# mounted at all. A part of it that is seen on a disk decides before that:
# overlayroot and ostree run so from the server's own disk. So do
# systemd.volatile=yes and NixOS with a / in memory, by their programs in
# /usr and /nix; but not ump's image, where the installer of a NixOS binds
# the new system's /nix from the disk to /nix (install.sh, install_nixos).
root_on() {
	awk -v image="$1" '
		{
			for (i = 7; i < NF && $i != "-"; i++);
			split($3, dev, ":")
			type[$5] = $(i + 1)
			src[$5] = $(i + 2)
			opts[$5] = $(i + 3)
			# neither a memory disk, a loop, a CD, a network disk nor the
			# snapshots over a loop that a live system of dracut runs on, by
			# their whole names: a volume group may be called live
			disk[$5] = $(i + 1) == "zfs" || $(i + 1) != "iso9660" && $(i + 2) ~ "^/dev/" && $(i + 2) !~ "^/dev/(loop|sr|z?ram|nbd|fuse)" && $(i + 2) !~ "^/dev/mapper/live-(rw|ro|base|osimg-min)$" && dev[1] !~ /^(1|7|11|43)$/
		}
		function seen(at) { return type[at] " on " src[at] }
		# the mount that has a path: "" for that of /, which hides the
		# folders of an overlay
		function mount(path, at, on) {
			for (at in type) if (at != "/" && index(path "/", at "/") == 1 && length(at) > length(on)) on = at
			return on
		}
		END {
			t = type["/"]
			if (t == "") { print "unsure no / among its mounts"; exit }
			if (disk["/"]) { print "disk " seen("/"); exit }
			n = split("/usr /nix", dir, " ")
			if (!image) for (i = 1; i <= n; i++) if (disk[dir[i]]) { print "disk " t " with " dir[i] ", " seen(dir[i]); exit }
			if (t != "overlay") {
				print (t ~ /^(rootfs|tmpfs|ramfs|nfs4?)$/ ? "memory" : "unsure " seen("/"))
				exit
			}
			up = ""
			n = split(opts["/"], opt, ",")
			for (i = 1; i <= n; i++) {
				key = path = opt[i]
				sub(/[+]?=.*/, "", key)
				if (key !~ /^(upper|lower|data)dir$/) continue
				sub(/^[^=]*=/, "", path)
				k = split(path, dir, ":")
				if (key == "upperdir") { k = 1; dir[1] = up = path }
				for (j = 1; j <= k; j++) if (disk[on = mount(dir[j])]) { print "disk overlay with " on ", " seen(on); exit }
			}
			if (up == "") { print "unsure overlay that writes nowhere"; exit }
			on = mount(up)
			if (on != "") {
				print (type[on] ~ /^(rootfs|tmpfs|ramfs|nfs4?)$/ ? "memory" : "unsure overlay that writes to " on ", " seen(on))
				exit
			}
			if (!image) for (on in disk) if (disk[on]) { print "unsure overlay that hides where it writes to, beside " on ", " seen(on); exit }
			print "memory"
		}' /proc/self/mountinfo
}

# in_memory: whether / is in memory, as far as that can be seen
in_memory() {
	image=0
	! inside '' /etc/ump-rescue-version || image=1
	case $(root_on $image) in memory*) return 0 ;; esac
	return 1
}

# installs: whether ump installs a system on this machine right now, over
# SSH or from the network: its disks are in use, and / is in memory all the
# same. The pattern does not fit the line that it stands in.
installs() { has pgrep && lim 10 pgrep -f '[/](tmp/ump-install|run/ump-pxe/install)[.]sh' >/dev/null; }

settle() { if has udevadm; then back udevadm settle --timeout=10; fi; }

# bring_up: start the arrays and activate the volumes that can be without
# a write, and remember what was started
bring_up() {
	# udev may activate volumes by itself on what is started here
	on=' ' thin=''
	for d in /sys/class/block/dm-*; do rd "$d/dm/uuid" && on="$on$R "; done
	# an array that misses a disk is there but not started
	for d in /sys/class/block/md*; do
		rd "$d/md/array_state" && [ "$R" = inactive ] && rd "$d/md/metadata_version" || continue
		case $R in external:*) continue ;; esac
		k=
		for x in "$d"/slaves/*; do node "${x##*/}"; k="$k $D"; done
		! md_logs $k || continue
		md_was="$md_was ${d##*/}"
		echo readonly >"$d/md/array_state" || md_was=${md_was% *}
	done
	if has mdadm; then
		had=' '
		for d in /sys/class/block/md*; do had="$had${d##*/} "; done
		start_arrays
		new_arrays
		settle
	fi
	has lvs && has lvchange || return 0
	# RAID, mirrored and cached volumes, those with snapshots and those that
	# pvmove was moving (LVM writes their third attribute large) write when
	# they are activated: they stay closed, and with them a thin volume whose
	# pool or outside origin lies on such a one, hidden (in brackets) or not.
	# Over 512 nothing is looked into
	for k in $(lim 20 lvs -a $lvm_opts -o vg_uuid,lv_uuid,lv_attr,segtype,vg_name,lv_name,pool_lv,data_lv,metadata_lv,origin | awk -F'|' '
		function ok(v) { return (v in flat) && flat[v] && (!(v in pool) || ok(data[pool[v]]) && ok(meta[pool[v]]) && (!(from[v] in flat) || ok(from[v]))) }
		{
			sub(/^ */, "")
			hidden = $6 ~ /^\[/
			id = $1 $2
			gsub(/-/, "", id)
			v = $1 "|" $6
			if (!(id in kind)) { kind[id] = $3 ~ /^V/ ? "thin" : "plain"; flat[v] = 1; if (!hidden) order[++n] = id }
			name[id] = $5 "/" $6
			lv[id] = v
			if ($4 == "thin") { pool[v] = $1 "|" $7; from[v] = $1 "|" $10 }
			if ($4 == "thin-pool") { data[v] = $1 "|" $8; meta[v] = $1 "|" $9 }
			if ($4 !~ /^(linear|striped|thin)$/ || $3 ~ /^..[A-Z]/) flat[v] = 0
			if ($3 !~ /^[-V]/ || name[id] !~ "^[0-9A-Za-z+_./-]*$") kind[id] = ""
		}
		END { if (n <= 512) for (i = 1; i <= n; i++) if (kind[order[i]] != "" && ok(lv[order[i]])) print "LVM-" order[i] "|" kind[order[i]] "|" name[order[i]] }'); do
		case $on in *" ${k%%|*} "*) continue ;; esac
		x=${k##*|}
		lv_new="$lv_new $x"
		case $k in
		*'|thin|'*) thin="$thin $x" ;;
		*) ro_list="$ro_list${ro_list:+, }\"$x\"" ;;
		esac
	done
	[ -n "$lv_new" ] || return 0
	# a thin pool takes no read-only table: its volumes are set read-only
	# as soon as they are there
	lim 60 lvchange -ay -K --config "activation { read_only_volume_list = [ ${ro_list:-\"\"} ] monitoring = 0 }" $lv_new >/dev/null
	settle
	for x in $thin; do lim 5 blockdev --setro "/dev/$x"; done
}

# md_logs DEVICE...: an array of these writes to them when it is started,
# for reading too: one with a journal or a log of its parity (of the bits
# 0x200, 0x400 and 0x800), or one whose shape was being changed; also a
# firmware RAID's. (One that does not answer may be any of these)
md_logs() {
	for x in "$@"; do
		o=$(lim 10 mdadm --examine "$x")
		[ $? -lt 124 ] || return 0
		printf '%s\n' "$o" | awk '
			/^ *(Feature Map : 0x[0-9a-f]*[2-9a-f][0-9a-f][0-9a-f]$|RWH Policy : .*PPL|Reshape pos.n :|Migrate State : general migration)/ { logs = 1 }
			END { exit logs }' || return 0
	done
	return 1
}

# start_arrays: those that mdadm finds, without the ones that would write
start_arrays() {
	o=$(lim 30 mdadm --examine --scan --verbose)
	[ $? -lt 124 ] || return 0
	set --
	for k in $(printf '%s\n' "$o" | awk '
		function out() { if (uuid != "" && members != "") print uuid "," members; uuid = members = "" }
		$1 == "ARRAY" { out() }
		{ m = $1 ~ /^spares=[0-9]+$/ ? $2 : $1 }
		m ~ /^devices=/ { members = substr(m, 9); next }
		{ for (i = 1; i <= NF; i++) if (uuid == "" && $i ~ /^UUID=[0-9a-f]+:[0-9a-f:]+$/) uuid = substr($i, 6) }
		END { out() }'); do
		md_logs $(printf '%s\n' "${k#*,}" | tr , ' ') || continue
		[ -n "$conf" ] || conf=$(mktemp) || return 0
		echo "ARRAY <ignore> UUID=${k%%,*}" >>"$conf"
		set -- --config "$conf"
	done
	# the second time those that miss a disk
	lim 30 mdadm --assemble --scan "$@" --readonly >/dev/null
	lim 30 mdadm --assemble --scan "$@" --readonly --run >/dev/null
}

# new_arrays: $md_new, the arrays that were not there before mdadm was
# called. $had is empty when that was not, or when they are known already.
new_arrays() {
	[ -n "$had" ] || return 0
	md_new=
	for d in /sys/class/block/md*; do
		case $had in *" ${d##*/} "*) continue ;; esac
		[ -e "$d/partition" ] || [ ! -e "$d" ] || md_new="$md_new ${d##*/}"
	done
	had=
}

# put_back: what the look mounted, set, activated and started, also when a
# signal came while that was being done
put_back() {
	trap '' HUP INT TERM PIPE
	new_arrays
	if [ -n "$w" ]; then
		close_fs
		rmdir "$w"
		w=
	fi
	[ -z "$conf" ] || rm -f "$conf"
	conf=
	[ -z "$lv_new" ] || back lvchange -an $lv_new
	for k in $md_new; do back mdadm --stop "/dev/$k"; done
	for k in $md_was; do
		for d in "/sys/class/block/$k"/holders/*; do [ ! -e "$d" ] || continue 2; done
		echo inactive >"/sys/class/block/$k/md/array_state"
	done
	lv_new='' md_new='' md_was=''
	settle
}

# open_fs NAME TYPE [top]: mount a file system at $w; a btrfs with "top"
# from its top, and not from the subvolume that it is mounted from by
# itself. The device is set read-only first: ext4 deletes what was open
# when the machine went down also on a read-only mount without a journal,
# unless the device is.
open_fs() {
	[ -n "$w" ] || w=$(mktemp -d) || return 1
	case $2 in
	ext2) o=ro ;;
	ext3|ext4) o=ro,noload ;;
	xfs) o=ro,norecovery,nouuid ;;
	btrfs) o=ro,rescue=nologreplay${3:+,subvolid=5} ;;
	*) return 1 ;;
	esac
	node "$1"
	case $(lim 5 blockdev --getro "$D") in
	1) ;;
	0) ro_new=$D; lim 5 blockdev --setro "$D" && [ "$(lim 5 blockdev --getro "$D")" = 1 ] || { close_fs; return 1; } ;;
	*) return 1 ;;
	esac
	# set before: a mount that is cut off may be there all the same
	mounted=1
	lim 20 mount -t "$2" -o "$o,nodev,nosuid,noexec" "$D" "$w" || { close_fs; return 1; }
}

close_fs() {
	[ -z "$mounted" ] || back umount "$w" || { awk -v w="$w" '$2 == w { f = 1 } END { exit !f }' /proc/mounts && back umount -l "$w"; }
	[ -z "$ro_new" ] || back blockdev --setrw "$ro_new"
	ro_new='' mounted=''
}

# --- what is there -------------------------------------------------------

about() {
	sec about
	printf 'format\t1\nmode\t%s\nuid\t%s\n' "$mode" "$uid"
	printf 'arch\t%s\n' "$(uname -m)"
	if [ -d /sys/firmware/efi ]; then echo "firmware${tab}uefi"; else echo "firmware${tab}bios"; fi
	rd /proc/sys/kernel/random/boot_id && printf 'boot\t%s\n' "$R"
	rest
	printf 'uptime\t%s\nnow\t%s\n' "$up" "$(date +%s)"
	F=
	for k in sys_vendor:vendor product_name:product product_serial:serial product_uuid:uuid; do
		rd "/sys/class/dmi/id/${k%:*}" && add "${k#*:}" "$R"
	done
	printf 'machine%s\n' "$F"
	F=
	for k in blkid lvs mdadm btrfs dumpe2fs xfs_db zpool sha256sum timeout; do has "$k" && F="$F$tab$k"; done
	printf 'tools%s\n' "$F"
}

# devices: every block device as the kernel has it
devices() {
	sec devices
	names='' things=0 whole=0
	for d in /sys/class/block/*; do
		n=${d##*/}
		case $n in loop*|ram*|zram*|sr*|fd[0-9]*|nbd*|nvme*c*n*) continue ;; esac
		rd "$d/size" && [ "$R" -gt 0 ] || continue
		names="$names $n"
		case $n in dm-*|md*) things=$((things + 1)) ;; *) if [ -e "$d/partition" ]; then things=$((things + 1)); else whole=$((whole + 1)); fi ;; esac
	done
	[ $things -le $most ] || [ "$mode" = disks ] || printf 'many\t%s\n' $things
	# the links of more disks than pkg/disks lists would fill the answer
	linked=0
	[ $whole -gt 64 ] || linked=1
	for n in $names; do
		d=/sys/class/block/$n
		p=$(cd -P "$d" && pwd -P)
		[ $things -le $most ] || { case $p in */virtual/block/*) continue ;; esac; [ ! -e "$d/partition" ] || continue; }
		F=
		rd "$d/dev" && add dev "$R"
		rd "$d/size" && add size "$R"
		rd "$d/ro" && [ "$R" = 1 ] && add ro 1
		rd "$d/stat" && { set -- $R; add writes "$7"; }
		slaves=
		for x in "$d"/slaves/*; do [ ! -e "$x" ] || slaves=$slaves${slaves:+,}${x##*/}; done
		add slaves "$slaves"
		x=$(cd -P "$d/bcache/set" && pwd -P) || x=$(cd -P "$d/bcache/cache" && pwd -P)
		add bcache "${x##*/}"
		case $p in
		*/virtual/block/*)
			add virtual 1
			rd "$d/dm/name" && add dm "$R"
			rd "$d/dm/uuid" && add dmuuid "$R"
			rd "$d/md/level" && add md "$R"
			rd "$d/md/metadata_version" && add mdmeta "$R"
			rd "$d/md/degraded" && add mdmissing "$R" ;;
		esac
		if [ -e "$d/partition" ]; then
			p=${p%/*}
			add parent "${p##*/}"
			rd "$d/partition" && add part "$R"
			rd "$d/start" && add start "$R"
			printf 'dev\t%s%s\n' "$n" "$F"
			continue
		fi
		rd "$d/queue/rotational" && add rotational "$R"
		case $p in
		*/virtual/block/*) printf 'dev\t%s%s\n' "$n" "$F"; continue ;;
		*/usb[0-9]*) add usb 1 ;;
		esac
		rd "$d/device/vendor" && add vendor "$R"
		rd "$d/device/model" && add model "$R"
		case $p in
		*/host[0-9]*/target*)
			x=${p%%/target*} x=${x#*/host} x=host${x%%/*}
			rd "/sys/class/scsi_host/$x/proc_name" && add driver "$R" ;;
		esac
		case $n in
		nvme*) rd "$d/device/serial" && add nvme "$R" ;;
		*) rd "$d/serial" && add serial "$R" ;;
		esac
		for x in nsid nguid eui uuid; do rd "$d/$x" && add "$x" "$R"; done
		{ rd "$d/wwid" || rd "$d/device/wwid"; } && add wwid "$R"
		[ ! -r "$d/device/vpd_pg80" ] || F="$F${tab}vpd=$(octal 4 <"$d/device/vpd_pg80")"
		rd "$d/dev" && [ -r "/run/udev/data/b$R" ] &&
			F=$F$(awk -v linked=$linked "$awk_esc"'
				linked && /^S:disk\/by-(id|path)\// && !/\/lvm-pv-uuid-/ && length(all) < 3000 { all = all (all == "" ? "" : " ") substr($0, 8) }
				match($0, /^E:ID_(SCSI_SERIAL|SERIAL_SHORT|WWN_WITH_EXTENSION)=/) {
					k = substr($0, 6, RLENGTH - 6)
					if (!(k in got)) printf "\t%s=%s", (k == "SCSI_SERIAL" ? "udevscsi" : (k == "SERIAL_SHORT" ? "udev" : "udevwwn")), esc(substr($0, RLENGTH + 1))
					got[k]
				}
				END { if (all != "") printf "\tlinks=%s", esc(all) }' "/run/udev/data/b$R")
		printf 'dev\t%s%s\n' "$n" "$F"
	done
}

# signatures: what a device's own bytes say it is. $unsigned are the devices
# without a word, $tabled the disks with a partition table alone, $fses the
# file systems as NAME:TYPE:UUID
signatures() {
	sec signatures
	unsigned='' tabled='' fses='' members=''
	[ "$uid" = 0 ] || return 0
	blk=
	if has blkid; then case $(lim 5 blkid -V 2>&1) in *util-linux*) blk=full ;; *) blk=small ;; esac; fi
	for n in $names; do
		rest || return 0
		node "$n"
		o='' st=0
		case $blk in
		full) o=$(lim 10 blkid -p -o udev "$D"); st=$? ;;
		# busybox's: LABEL="..." UUID="..." TYPE="..." with the label as it is
		small) o=$(lim 10 blkid "$D"); st=$? ;;
		esac
		F=$(printf '%s\n' "$o" | awk -v small="$blk" "$awk_esc"'
			BEGIN {
				split("FS_TYPE:type FS_UUID_ENC:uuid FS_UUID_SUB_ENC:sub FS_LABEL_ENC:label FS_AMBIVALENT:several " \
					"FS_EXT_JOURNAL:journal FS_LOGUUID:loguuid PART_TABLE_TYPE:table PART_TABLE_UUID:tableid " \
					"PART_ENTRY_UUID:part PART_ENTRY_TYPE:parttype PART_ENTRY_NAME:partname PART_ENTRY_SCHEME:scheme", w, " ")
				for (i in w) { split(w[i], f, ":"); key["ID_" f[1]] = f[2] }
			}
			small == "small" { s = s $0 " "; next }
			{
				at = index($0, "=")
				k = substr($0, 1, at - 1)
				if (at && (k in key) && !(k in got)) printf "\t%s=%s", key[k], esc(substr($0, at + 1))
				got[k]
			}
			END {
				if (small != "small" || !match(s, / TYPE="[0-9A-Za-z_-]*" *$/)) exit
				t = substr(s, RSTART + 7)
				sub(/" *$/, "", t)
				printf "\ttype=%s", t
				s = substr(s, 1, RSTART)
				if (match(s, /[ :]UUID="[0-9A-Za-z-]*" $/)) printf "\tuuid=%s", substr(s, RSTART + 7, RLENGTH - 9)
			}')
		printf 'sig\t%s\tstatus=%s%s\n' "$n" "$st" "$F"
		case $F in
		*"${tab}type="*|*"${tab}several="*) ;;
		*"${tab}table="*) case $n in dm-*|md*) ;; *) tabled="$tabled $n" ;; esac ;;
		*) unsigned="$unsigned $n" ;;
		esac
		case $F in *"${tab}type="linux_raid_member*) members="$members $n" ;; esac
		k=${F#*"${tab}type="} k=${k%%"$tab"*} u=
		case $F in *"${tab}uuid="*) u=${F#*"${tab}uuid="} u=${u%%"$tab"*} ;; esac
		# half of a mirrored volume has the signature of the whole one
		for x in "/sys/class/block/$n"/holders/*; do [ ! -e "$x" ] || continue 2; done
		case $F in
		*"${tab}type="ext[234]*|*"${tab}type="xfs*|*"${tab}type="btrfs*) fses="$fses $n:$k:$u" ;;
		esac
	done
}

# mounts: where the block devices are mounted, at most 16 places each (a
# folder of a file system mounted elsewhere counts only when nothing else
# is) and 2048 data sets of ZFS, what is swapped to, and what is used
mounts() {
	sec mounts
	list=$(awk "$awk_esc"'
		{
			for (i = 7; i < NF && $i != "-"; i++);
			type = $(i + 1)
			src = $(i + 2)
			if (type != "zfs" && (src !~ "^/dev/" || src ~ "^/dev/(loop|sr|fuse|ram|zram|fd|nbd)")) next
			if (type == "zfs" && $5 != "/" && ++sets > 2048) next
			k = type == "btrfs" || type == "zfs" ? src : $3
			opts = "," $(i + 3) ","
			log_at = match(opts, /,logdev=\/dev\/[^,]*/) ? substr(opts, RSTART + 8, RLENGTH - 8) : "-"
			line = "mount\t" $3 "\t" esc(type, 1) "\t" esc($4, 1) "\t" esc($5, 1) "\t" esc(src, 1) "\t" esc(log_at, 1)
			if ($4 != "/" && type != "btrfs" && type != "zfs") { if (!(k in part)) { part[k] = line; parts[++np] = k } next }
			if (n[k]++ < 16) print line
		}
		END { for (i = 1; i <= np; i++) if (!(parts[i] in n)) print part[parts[i]] }' /proc/self/mountinfo)
	[ -z "$list" ] || printf '%s\n' "$list"
	awk "$awk_esc"'NR > 1 && $1 ~ "^/dev/" { print "swap\t" esc($1, 1) }' /proc/swaps
	seen=' '
	[ -z "$list" ] || printf '%s\n' "$list" | while IFS=$tab read -r _ k t _ p s _; do
		case $t in btrfs) k=$s ;; zfs) k=${s%%/*} ;; esac
		case $seen in *" $k "*) continue ;; esac
		seen="$seen$k "
		p=$(printf '%bx' "$(printf %s "$p" | sed 's/\\/\\0/g')")
		lim 10 df -P -k "${p%x}" | awk -v s="$s" "$awk_esc"'
			NR > 1 { l = $0 }
			END { if (split(l, f, " ") >= 4) print "used\t" esc(s) "\t" esc(f[1]) "\t" esc(f[3]) }'
	done
}

# rows TYPE FIELDS: the rows of an LVM report as records, read to their
# end, and the status of the command. LVM writes words of its own between
# them ("Retrying metadata scan."): what has not so many fields is no row,
# and the report then counts as one that failed, as a row may lack. Of one
# that would take half of the answer, less where there are many devices,
# only the number of rows is said.
rows() {
	awk -v type="$1" -v fields="$2" -v most=$((most * 4)) -v room=$((524288 - things * 320)) "$awk_esc"'
		/^\?[0-9]+$/ { status = substr($0, 2); next }
		{
			sub(/^ */, "")
			if ($0 == "") next
			m = split($0, f, "|")
			if (m != fields) { odd = 1; next }
			if (++n > most || size > room) next
			r = type
			for (i = 1; i <= m; i++) {
				if (type == "lv" && i == 8) {
					# of the tags only what Ceph keeps in them about its volumes
					k = split(f[i], t, ",")
					f[i] = ""
					for (j = 1; j <= k; j++) if (t[j] ~ /^ceph\.(osd_id|osd_fsid|type|block_uuid|db_uuid|wal_uuid)=/) f[i] = f[i] (f[i] == "" ? "" : ",") t[j]
				}
				r = r "\t" esc(f[i])
			}
			row[n] = r
			size += length(r) + 1
		}
		END {
			if (n > most || size > room) print "many\t" n
			else for (i = 1; i <= n; i++) print row[i]
			if (status != "") print "ran\t" type "s\t" (odd && status == 0 ? 1 : status)
		}'
}

volumes() {
	sec volumes
	[ "$uid" = 0 ] && has lvs || return 0
	{ lim 10 pvs $lvm_opts -o pv_uuid,vg_uuid,pv_attr,pv_name; echo "?$?"; } | rows pv 4
	{ lim 10 vgs $lvm_opts -o vg_uuid,vg_size,vg_free,vg_missing_pv_count,vg_name; echo "?$?"; } | rows vg 5
	{ lim 10 lvs -a $lvm_opts -o vg_uuid,lv_uuid,lv_size,segtype,pool_lv,origin,lv_name,lv_tags,devices; echo "?$?"; } | rows lv 9
}

# export_md TYPE NAME: a mdadm --export report as one record
export_md() {
	awk -v r="$1$tab$2" "$awk_esc"'
		{
			at = index($0, "=")
			k = substr($0, 1, at - 1)
			if (at && k ~ /^MD_(LEVEL|DEVICES|UUID|NAME)$/ && !(k in got)) {
				r = r "\t" tolower(substr(k, 4)) "=" esc(substr($0, at + 1))
				some = 1
			}
			got[k]
		}
		END { if (some) print r }'
}

sets() {
	sec sets
	[ "$uid" = 0 ] || return 0
	if has mdadm; then
		for n in $names; do
			case $n in md*) [ -e "/sys/class/block/$n/partition" ] || lim 10 mdadm --detail --export "/dev/$n" | export_md array "$n" ;; esac
		done
		for n in $members; do lim 10 mdadm --examine --export "/dev/$n" | export_md member "$n"; done
	fi
	seen=' '
	if has btrfs; then
		for k in $fses; do
			u=${k##*:}
			case $k in *:btrfs:?*) ;; *) continue ;; esac
			case $seen in *" $u "*) continue ;; esac
			seen="$seen$u "
			# a label may hold lines of its own: the last ones are btrfs's
			lim 10 btrfs filesystem show --raw "$u" | awk -v u="$u" "$awk_esc"'
				/^\tTotal devices [0-9]+ FS bytes used [0-9]+/ { n = $3; used = $7; here = 0 }
				/^\tdevid / && !/MISSING/ { here++ }
				END { if (n) print "btrfs\t" u "\t" n "\t" here "\t" used }'
		done
	fi
	# zpool loads the module where it is not: only where it is
	if has zpool && [ -e /proc/spl/kstat/zfs ]; then
		lim 10 zpool list -H -p -o name,guid,size,alloc,free,health | awk -F'\t' "$awk_esc"'
			{ print "pool\t" esc($1) "\t" esc($2) "\t" esc($3) "\t" esc($4) "\t" esc($5) "\t" esc($6) }'
	fi
	return 0
}

# unmounted: what the superblock of a file system that nobody mounted says,
# with what the file system itself takes (meta), which df leaves out
unmounted() {
	sec unmounted
	[ "$uid" = 0 ] || return 0
	for k in $fses; do
		rest || return 0
		n=${k%%:*} k=${k#*:}
		rd "/sys/class/block/$n/dev"
		case "$nl$list" in *"${nl}mount$tab$R$tab"*) continue ;; esac
		node "$n"
		# a label and the last place may hold lines of their own, before the true ones
		case $k in
		ext*) has dumpe2fs && lim 10 dumpe2fs -h "$D" | awk -v n="$n" "$awk_esc"'
			/^Block count: / { b = $3 }
			/^Free blocks: / { f = $3 }
			/^Block size: / { s = $3 }
			/^Overhead clusters: / { over = $3 }
			/^Inode count: / { i = $3 }
			/^Inode size: / { z = $3 }
			/^(Total j|J)ournal size: / { j = $NF * (/K$/ ? 1024 : 1048576) }
			/^Last write time: / { sub(/^Last write time: */, ""); w = $0 }
			END { if (b) print "super\t" n "\tblocks=" esc(b) "\tfree=" esc(f) "\tblock=" esc(s) "\tmeta=" sprintf("%.0f", over ? over * s : i * z + j) "\twritten=" esc(w) }' ;;
		xfs*) has xfs_db && lim 10 xfs_db -r -c 'sb 0' -c 'p dblocks fdblocks blocksize logstart logblocks' "$D" | awk -v n="$n" "$awk_esc"'
			$2 == "=" { v[$1] = $3 }
			END { if (v["dblocks"]) print "super\t" n "\tblocks=" esc(v["dblocks"]) "\tfree=" esc(v["fdblocks"]) "\tblock=" esc(v["blocksize"]) "\tmeta=" sprintf("%.0f", v["logstart"] == "0" ? 0 : v["logblocks"] * v["blocksize"]) "\tlog=" (v["logstart"] == "0" ? "elsewhere" : "inside") }' ;;
		esac
	done
}

# --- the systems ---------------------------------------------------------

# mount_table FILE: an fstab. Options that are not known to be harmless are
# left out (a password, a credentials file), as is who logs in to a source.
mount_table() {
	lim 10 dd if="$1" bs=65537 count=1 | awk "$awk_esc"'
		function masked(o,   n, i, a, r) {
			n = split(o, a, ",")
			for (i = 1; i <= n && i <= 64; i++) {
				if (a[i] !~ /^(defaults|rw|ro|noatime|nodiratime|relatime|strictatime|lazytime|nodev|nosuid|noexec|auto|noauto|user|nouser|nofail|_netdev|discard|ssd|inode64|usrquota|grpquota|prjquota)$/ &&
					a[i] !~ /^(errors|data|subvol|subvolid|compress|compress-force|space_cache|uid|gid|umask|fmask|dmask|mode|size|logbufs|logbsize)=/ &&
					a[i] !~ /^x-systemd\./) a[i] = "\342\200\246"
				r = r (i > 1 ? "," : "") a[i]
			}
			return r
		}
		{ if (NR > 1 && kept != "") lines[++n] = kept; kept = $0; size += length($0) + 1 }
		END {
			cut = size > 65536
			if (!cut && kept != "") lines[++n] = kept
			for (i = 1; i <= n && i <= 256; i++) {
				if (split(lines[i], f, /[ \t]+/) && f[1] == "") for (j = 1; j < 6; j++) f[j] = f[j + 1]
				if (f[1] == "" || f[1] ~ /^#/ || f[3] == "") continue
				if (f[1] !~ "^(/dev/|(PART)?(UUID|LABEL)=)" && match(f[1], /.*@/)) {
					who = RLENGTH
					head = match(f[1], "^([0-9A-Za-z+.#-]+:)?//") ? substr(f[1], 1, RLENGTH) : ""
					f[1] = head "\342\200\246" substr(f[1], who)
				}
				print "fstab\t" esc(f[1], 1) "\t" esc(f[2], 1) "\t" esc(f[3], 1) "\t" esc(masked(f[4]), 1)
			}
			if (cut || n > 256) print "cut\tfstab"
		}'
}

# crypt_table FILE: a crypttab without its options but the header's place
crypt_table() {
	lim 10 dd if="$1" bs=65536 count=1 | awk "$awk_esc"'
		$1 == "" || $1 ~ /^#/ || $2 == "" || ++n > 64 { next }
		{
			head = match("," $4 ",", /,header=[^,]*/) ? substr("," $4 ",", RSTART + 8, RLENGTH - 8) : ""
			print "crypt\t" esc($1, 1) "\t" esc($2, 1) "\t" ($3 ~ "^/" ? esc($3, 1) : "") "\t" esc(head, 1)
		}'
}

# links FILE FIELD: which device a path under /dev is that a table names.
# In the rescue system only names that do not depend on the order in which
# the disks were found.
links() {
	lim 10 awk -v f="$2" '$f ~ "^/dev/[0-9A-Za-z._:/+=@%-]+$" && $1 !~ /^#/ && length($f) < 4096 && ++n <= 64 { print $f }' "$1" | while read -r x; do
		[ "$mode" = running ] || case $x in /dev/*/*) ;; *) continue ;; esac
		[ -e "$x" ] || continue
		y=$(readlink -f "$x")
		printf 'link\t%s\t%s\n' "$x" "${y#/dev/}"
	done
}

# nested FOLDER: whether a subvolume that is not mounted by itself lies in
# a folder of the running system, or nobody could tell. The root of each
# has the inode 256.
nested() {
	{ printf '%s\n' "$mine"; echo "?$m"; ended 10 $idle find "$1" -xdev -mindepth 1 -inum 256; } | awk -v end="?$m" "$awk_esc"'
		$1 == end { if (n++) told = $2 == "0"; next }
		!n { mounted[$0]; next }
		!(esc($0) in mounted) { some = 1 }
		END { exit !(some || !told) }'
}

# size FOLDER SECONDS: $K, the KiB on its own file system of a folder that
# inside found; -1 when that was not measured whole in the time
size() {
	sz=-x
	if [ "$root_type" = btrfs ]; then
		# du -x takes a subvolume for another file system and passes it over
		esc "$in_at/"
		case $nl$others in
		*"$nl$E"*) ! nested "$1" || { K=-1; return; } ;;
		*) sz= ;;
		esac
	fi
	K=$(ended "$2" $idle du $sz -s -k "$1" | awk -v end="?$m" '
		NR == 1 { k = $1 }
		$1 == end { whole = $2 < 124 }
		END { print (whole && k ~ /^[0-9]+$/ ? k : -1) }')
}

# sizes ROOT NAMES: the known data folders of the system whose root is at
# ROOT, and the places where more of the root's file system is mounted in
# it (the first words of the lines of NAMES)
sizes() {
	each=10 lost=' '
	# what is not measured counts as data: a place with other characters in
	# its name, and the first one over the 64 for all that follow
	x=$(printf '%s\n' "$2" | awk -v known=" $known " '
		$1 == "" || $1 ~ "^/((boot|usr|nix|[.]snapshots)(/.*)?|tmp|var(/(cache|crash|lib|log|spool|tmp))?)$" || index(known, " " $1 " ") || s[$1]++ { next }
		++n > 64 { print "folder\t" $1 "\t-1\ncut\tplaces"; exit }
		$1 !~ "^/[0-9A-Za-z._/@+-]+$" { print "folder\t" $1 "\t-1"; next }
		{ print $1 }')
	printf '%s\n' "$x" | awk '/\t/'
	for f in $known $(printf '%s\n' "$x" | awk '!/\t/'); do
		inside "$1" "$f"
		case $? in
		0)
			[ -d "$I" ] || continue
			size "$I" $each
			[ "$K" != -1 ] || each=2 ;;
		3)
			# one folder says that the place was not found
			case $lost in *" $pl_at "*) continue ;; esac
			lost="$lost$pl_at " K=-1 ;;
		*) continue ;;
		esac
		printf 'folder\t%s\t%s\n' "$f" "$K"
	done
	[ "$folders" = 1 ] || return 0
	sz=-x
	[ "$root_type" != btrfs ] || [ -n "$others" ] || sz=
	{
		ended 20 $idle du $sz -k -d 2 "$1/"
		[ "$root_type$sz" != btrfs-x ] || ! nested "$1/" || echo "?$m 124"
	} | awk -v n="${#1}" -v end="?$m" "$awk_esc"'
		$1 == end { ends++; if ($2 >= 124) cut = 1; next }
		/^[0-9]+\t\// {
			p = substr($0, index($0, "\t") + 1 + n)
			sub("^//*", "/", p)
			if (p == "/" || p == "") next
			# the 64 largest, in no order
			if (have < 64) at = ++have
			else if ($1 + 0 > kib[low] + 0) at = low
			else next
			kib[at] = $1
			name[at] = p
			for (low = i = 1; i <= have; i++) if (kib[i] + 0 < kib[low] + 0) low = i
		}
		END {
			for (i = 1; i <= have; i++) print "dir\t" esc(name[i]) "\t" kib[i]
			if (cut || !ends) print "cut\tfolders"
		}'
}

# system NAME ROOT [SUBVOLUME]: the system whose root is mounted at ROOT,
# from the device NAME
system() {
	release='' host=''
	file "$2" /usr/lib/os-release && release=$I
	file "$2" /etc/os-release && release=$I
	F=$(lim 10 dd if="$release" bs=65536 count=1 | awk "$awk_esc"'
		match($0, /^(ID|VERSION_ID|NAME)=/) {
			k = tolower(substr($0, 1, RLENGTH - 1))
			v = substr($0, RLENGTH + 1)
			gsub(/["\047]/, "", v)
			if (!(k in got)) printf "\t%s=%s", k, esc(v)
			got[k]
		}')
	if [ -z "$2" ]; then host=$(uname -n); else file "$2" /etc/hostname && host=$(lim 10 dd if="$I" bs=4096 count=1 | head -n 1); fi
	add host "$host"
	[ -z "$3" ] || add sub "$3"
	printf 'system\t%s%s\n' "$1" "$F"
	table=
	if file "$2" /etc/fstab; then
		table=$(mount_table "$I")
		[ -z "$table" ] || printf '%s\n' "$table"
		links "$I" 1
	fi
	if file "$2" /etc/crypttab; then
		crypt_table "$I"
		links "$I" 2
		for k in $(lim 10 awk '$1 ~ "^[0-9A-Za-z._+-]+$" && ++n <= 64 { print $1 }' "$I"); do
			inside "$2" "/etc/cryptsetup-keys.d/$k.key" && printf 'key\t%s\t/etc/cryptsetup-keys.d/%s.key\n' "$k" "$k"
		done
	fi
	return 0
}

# is_system ROOT: a system that starts by itself. The root of a container
# on a volume of its own has a release too, but no kernel modules.
is_system() {
	inside "$1" /etc/NIXOS && return 0
	inside "$1" /etc/os-release || inside "$1" /usr/lib/os-release || return 1
	for x in /lib/modules /usr/lib/modules; do
		inside "$1" "$x" && for x in "$I"/*/; do [ -d "$x" ] && return 0; done
	done
	return 1
}

# running_system: the system that runs; the sizes of its folders come last
# (running_sizes), as they take the longest
running_system() {
	sec systems
	system - ''
}

# found_systems: the file systems that nobody mounted, one after the other,
# and the systems on them
found_systems() {
	sec systems
	seen=' '
	for k in $fses; do
		rest || return 0
		n=${k%%:*} k=${k#*:}
		t=${k%%:*} u=${k#*:}
		rd "/sys/class/block/$n/dev"
		case "$nl$list" in *"${nl}mount$tab$R$tab"*) continue ;; esac
		# the mounts show a btrfs under a number that is no disk's; the
		# kernel lists those that are mounted by their UUID
		[ "$t" != btrfs ] || [ ! -d "/sys/fs/btrfs/${u:-none}" ] || continue
		# a file system over several disks is mounted once
		[ "$t" != btrfs ] || { case $seen in *" $u "*) continue ;; esac; seen="$seen$u "; }
		open_fs "$n" "$t" || { printf 'unread\t%s\n' "$n"; continue; }
		lim 10 df -P -k "$w" | awk -v n="$n" "$awk_esc"'NR > 1 { l = $0 } END { if (split(l, f, " ") >= 4) print "space\t" n "\t" esc(f[3]) }'
		top=
		if [ "$t" = btrfs ]; then
			# one that is mounted from a subvolume by itself, as openSUSE
			# makes it, has the places of the others beside that
			top=$(awk -v w="$w" '$5 == w { p = $4 } END { if (p != "/" && p ~ "^/[0-9A-Za-z._/@+-]+$") print p }' /proc/self/mountinfo)
			[ -z "$top" ] || { close_fs; open_fs "$n" "$t" top; } || { printf 'unread\t%s\n' "$n"; continue; }
		fi
		for r in "$top" '' /@ /root /@rootfs; do
			[ -z "$r" ] || [ "$t" = btrfs ] || break
			is_system "$w$r" || continue
			system "$n" "$w$r" "$r"
			root_type=$t p=
			[ "$t" != btrfs ] || for x in $(subvolumes "$u" "$w"); do
				[ -n "$p" ] || { p=$x; continue; }
				[ -d "$x" ] || x=-
				places="$places$p $x " p=
			done
			sizes "$w$r" "$(printf '%s %s\n' $places)"
			places=
			break
		done
		close_fs
	done
}

# subvolumes UUID ROOT: the places of the last system's fstab where a
# subvolume of its root's own btrfs is mounted, as lines "PLACE FOLDER":
# that of the subvolume below ROOT, the top of the btrfs, or "-" when the
# fstab names it by a number or with other characters. The shell splits
# these lines, and would take a place with * ? or [ for a pattern: those
# are escaped as well.
subvolumes() {
	printf '%s\n' "$table" | awk -F'\t' -v u="$1" -v w="$2" '
		$4 != "btrfs" || $3 !~ "^/" { next }
		{
			src = tolower($2)
			gsub(/"/, "", src)
			at = $3
			sub("/+$", "", at)
			gsub(/[*]/, "\\052", at)
			gsub(/[?]/, "\\077", at)
			gsub(/[[]/, "\\133", at)
			opts = "," $5 ","
			if (at == "" || src ~ /^uuid=/ && src != "uuid=" tolower(u) || opts !~ /,subvol(id)?=/) next
			s = "-"
			if (match(opts, /,subvol=[0-9A-Za-z._\/@+-]+,/)) {
				s = substr(opts, RSTART + 8, RLENGTH - 9)
				sub("^/*", "/", s)
				sub("/+$", "", s)
				s = w s
			} else if (opts ~ /,subvolid=[05],/) s = w
			print at, s
		}'
}

# running_sizes: the folders of the system that runs, and the places where
# more of its root's file system is mounted ($mine). Which those are, and
# which places belong to others, is read from the kernel's list alone.
running_sizes() {
	[ "$uid" = 0 ] || return 0
	x=$(awk "$awk_esc"'
		{
			for (i = 7; i < NF && $i != "-"; i++);
			type = $(i + 1)
			k = $3
			if (type == "zfs") { k = $(i + 2); sub("/.*", "", k) }
			at = esc($5, 1)
			if (!(at in on)) order[++n] = at
			# the last one at a place is the one that is seen there
			on[at] = k
			if (at == "/") { root = k; kind = type }
		}
		END {
			print "root " kind
			for (i = 1; i <= n; i++) if (order[i] != "/") print (on[order[i]] == root ? "mine " : "others ") order[i]
		}' /proc/self/mountinfo)
	root_type=$(printf '%s\n' "$x" | awk '$1 == "root" { print $2 }')
	mine=$(printf '%s\n' "$x" | awk '$1 == "mine" { print $2 }')
	others=$(printf '%s\n' "$x" | awk '$1 == "others" { print $2 }')
	case $root_type in btrfs|zfs) sizes '' "$mine" ;; *) sizes '' '' ;; esac
}

# --- samples -------------------------------------------------------------

# bytes NAME SECTORS FROM: the samples of so many sectors of a device from
# its MiB FROM on: the first and last 4 MiB and 64 times 1 MiB spread
# between them, or all of it where it is no larger
bytes() {
	node "$1"
	mib=$(($2 / 2048))
	b=512 x=$2
	[ $(($2 % 8)) -ne 0 ] || { b=4096 x=$(($2 / 8)); }
	s=$(($3 * 1048576 / b))
	if [ $mib -lt 72 ]; then
		lim 10 $idle dd if="$D" bs=$b count=$x skip=$s
		return
	fi
	lim 10 $idle dd if="$D" bs=1048576 count=4 skip="$3" || return
	i=0
	while [ $i -lt 64 ]; do
		lim 10 $idle dd if="$D" bs=1048576 count=1 skip=$(($3 + 4 + (mib - 9) * i / 63)) || return
		i=$((i + 1))
	done
	y=$((4194304 / b))
	lim 10 $idle dd if="$D" bs=$b count=$y skip=$((s + x - y))
}

# samples: whether a device without a signature holds anything: how many
# bytes were to be read, how many were, how many of them are not zero, and
# the checksum. Of a disk with a partition table but no partitions the
# same, without the checksum, for what lies beside the table: all but the
# first and the last MiB.
samples() {
	sec samples
	for n in $unsigned $tabled; do
		rest || return 0
		d=/sys/class/block/$n
		for x in "$d"/holders/* "$d/$n"*/partition; do [ ! -e "$x" ] || continue 2; done
		rd "$d/size"
		from=0
		case " $tabled " in *" $n "*) from=1 R=$((R - 4096)) ;; esac
		[ "$R" -gt 0 ] || continue
		want=$((R < 147456 ? R * 512 : 75497472))
		# both numbers come from one reading, so one that stopped early
		# cannot be taken for zeros: as many lines as there were zeros, and
		# all bytes
		set -- $(bytes "$n" "$R" $from | tr '\000\012' '\012\001' | wc -lc)
		zero=$((${1:-0})) got=$((${2:-0}))
		if [ $from = 1 ]; then
			printf 'beside\t%s\t%s\t%s\t%s\n' "$n" "$want" "$got" "$((got - zero))"
			continue
		fi
		sum=
		if [ "$got" = "$want" ] && has sha256sum; then
			# a reading that came to its end says so in a line before
			sum=$({ { bytes "$n" "$R" 0 && echo whole >&3; } | sha256sum; } 3>&1)
			case $sum in
			"whole$nl"*) sum=${sum#*"$nl"} sum=${sum%% *} ;;
			*) sum= ;;
			esac
		fi
		printf 'sample\t%s\t%s\t%s\t%s\t%s\n' "$n" "$want" "$got" "$((got - zero))" "$sum"
	done
}

# writes: the counters of devices again: one that grew was written to now
writes() {
	sec writes
	for n in $names; do rd "/sys/class/block/$n/stat" && { set -- $R; printf 'writes\t%s\t%s\n' "$n" "$7"; }; done
}

main() {
	exec 2>/dev/null </dev/null
	cd /
	uid=$(id -u)
	if [ "$(uname -s)" != Linux ]; then
		sec about
		echo 'refused not-linux'
		sec 'end ok'
		return
	fi
	timed=0 until=$limit
	rest
	until=$((up + limit))
	# an old busybox has a timeout that takes its arguments differently
	has timeout && timeout 1 true && timed=1
	idle=
	has nice && idle='nice -n 19'
	has ionice && idle="$idle ionice -c 3"
	# the devices over which nothing but the disks is named
	most=1200
	[ "$mode" != disks ] || most=-1
	had='' conf='' md_new='' md_was='' lv_new='' ro_new='' mounted='' ro_list='' w='' list='' table='' places='' mine='' others=''
	lvm_opts='--readonly --noheadings --nosuffix --units b --separator |'
	about
	if [ "$mode" != rescue ]; then
		! in_memory || echo "memory${tab}1"
	else
		refused=
		if ! in_memory; then refused=not-in-memory; elif installs; then refused=installer-running; fi
		if [ -n "$refused" ]; then
			echo "refused $refused"
			sec 'end ok'
			return
		fi
		trap put_back EXIT
		trap 'exit 1' HUP INT TERM PIPE
		[ "$uid" != 0 ] || bring_up
	fi
	devices
	if [ $things -le $most ]; then
		mounts
		signatures
		volumes
		sets
		unmounted
		if [ "$mode" = rescue ]; then found_systems; else running_system; fi
		samples
		if [ "$mode" = running ]; then sec folders; running_sizes; fi
	fi
	writes
	if rest; then end='end ok'; else end='end limit'; fi
	[ "$mode" != rescue ] || put_back
	trap - EXIT
	sec "$end"
}

main; exit
