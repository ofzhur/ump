#!/usr/bin/env bash
# Check what install/install.sh does with Talos, without a machine. The
# whole script runs, with stub commands, on the machines of
# testdata/talos, one directory each; its /proc, /sys and /run are
# directories of the test, and a disk is what the stubs remember of it.
# What it prints and the commands that change something, in their order,
# are compared with the directory's expected, with its exit status, the
# record and the documents that it added to the machine configuration.
#
# Whatever the case, a run is looked at once more when it has ended:
# nothing is written to a disk that stays, and nothing at all before the
# line "==> writing begins"; what was started for the look is stopped, and
# none of it writes when it starts; the configuration's secret is in no
# line, argument, environment or file that is left; the record holds
# nothing of an older one; and a disk whose installation failed after the
# first write has neither of its two partition tables, and no superblock
# of an array (one that does not take the write there keeps that and its
# table). One that was only to be erased has no table either then, or
# nothing that starts an old Talos. For the two disks of a mirror the stubs
# watch the rule of the superblock (install.sh, above TL=) at every change:
# never do both have one and one alone a partition table.
#
# Then guards of their own: what a failure or a signal at each command
# after the first write leaves (guard_steps; guard_mirror for a mirror,
# guard_over_mirror for one disk, both over an old mirror); the texts of talosctl
# validate of both versions, of testdata/talos/validate, and hostile ones,
# through the filter (guard_filter); every field of the part talos
# (guard_part); a specification that is cut off or comes through a pipe
# (guard_file); and what other systems read as they always did
# (guard_others).
#
# A case is a shell file, case, that says what is on the machine:
#   disk NAME BYTES [KEY=VALUE...]         a disk: model, serial, wwid,
#                                          tran, rota, ro, sector; table:
#                                          the names in its partition table;
#                                          old: those in one that Linux does
#                                          not use any more (zero=1: with
#                                          nothing in sector 1); parts=N
#                                          gives it so many partitions;
#                                          late=1: it does not answer partx
#                                          in time, and then it does;
#                                          bad=first|last|open: its first or
#                                          last MiB cannot be read, or nothing;
#                                          links: what udev has for it below
#                                          /dev/disk, with commas; from=N: it
#                                          is there N s after the start
#   dev NAME TYPE PARENT[,PARENT] [KEY=VALUE...]   what lies on it and runs:
#                                          part, raid1, lvm (NAME VG-LV);
#                                          table, partn, partlabel, parttype,
#                                          fs
#   volume VG/LV ATTR SEGTYPE PV[,PV] [KEY=VALUE...]   a logical volume as
#                                          lvs lists it; start=no: it does
#                                          not start; data, meta: what the
#                                          two hidden volumes of a thin pool
#                                          are (linear); moved=1: pvmove was
#                                          moving the first of them
#   array NAME MEMBER[,MEMBER] [KEY=VALUE...]   an array that does not run
#                                          yet; missing=1: a disk of it is
#                                          gone; says: a line of mdadm
#                                          --examine about a member of an
#                                          array that writes when it starts;
#                                          late=1: mdadm --examine does not
#                                          answer in time; start=no: it does
#                                          not start; there: the state it is
#                                          in, where udev has made it already
#                                          (dev is needed beside it)
#   mirror NAME DISK[,DISK] [KEY=VALUE...]   an old array whose members are
#                                          whole disks, as Talos has it:
#                                          level (raid1), metadata (1.0),
#                                          name (talos:boot); state: active,
#                                          inactive (its other disk is gone),
#                                          no (the rescue system cannot open
#                                          it); busy=1: it does not stop
#   groups, copies         (variables) what pvs and pvs -a print
#   addresses, routes      lines of CARD inet|inet6 ADDRESS/PREFIX, and of
#                          CARD 4|6 GATEWAY; the card eth0 has mac
#   cmdline, cpu, memory, efi, secure_boot, machine   the rest of the machine
#   uptime                 how long it runs, in seconds (default an hour)
#   spec                   the specification: spec.json, or spec-mirror.json
#   talos, change          (jq filters) what is different in the part talos
#                          and in the specification
#   config                 the machine configuration
#   manifest               (a jq filter) what is different in the manifest
#   checked=1, args        how install.sh is called; expect is true for the
#                          machine then
#   validate, warns        the exit status of talosctl validate and what it
#                          says
#   missing, wrong         an address that has no such file; one whose file
#                          is not the manifest's
#   later                  (shell) runs right before the first write
#   without                a program that the rescue system does not have
#   array_field            what this Linux writes to the byte 224 of the
#                          superblock of a new array (default 0); disk_field:
#                          on the two disks alone
#   create_fails           what mdadm says when it cannot make one
#   stop_fails             the new array, by its name, that does not stop
#   bad_blocks             a disk of the new mirror that did not take all
#   lost                   /proc/mdstat of the new mirror ([UU] otherwise)
#   lost_later             the same, once something is written to it
#   out_of_step            a disk whose superblock is older than the other's
#   array_bytes            how large the new mirror is, where that is not what
#                          was asked for
#   table_spoilt           a disk of it whose second table reads back as another
#   loop_stays             for how many seconds the loop device of the EFI
#                          partition is there after it was unmounted
#   in_use                 a disk that somebody uses while no array runs on it;
#                          in_use_later: from the first write on
#   bad_end                a disk that does not take what is written to its last
#                          MiB, and mdadm does not say so; bad_end_later: once
#                          it is half of the new mirror
#   takes_not              DISK BYTE: a place of a disk that never takes a write
#   starts_again           =1: udev starts an old mirror again when its disks
#                          were written to and both have their superblock
#   killed                 =1: an earlier run was killed while it had the small
#                          mirror in memory, and all of that is still there
#   udev_busy              which call of udevadm settle runs out of its time
#   signal                 a signal that comes while the installer waits for
#                          what pvs says, once the arrays are started
#   signal_try             one that comes while the mirror in memory is made
#   signal_end             one that comes when the end of the run has just begun
#   system                 the disk that Talos goes to, where the
#                          specification does not name it
#
# Usage: test-talos-plan.sh [CASE...]   (default: every case and guard)
# Needs bash 4 or later and jq. VERBOSE=1 names every case; UPDATE=1 writes
# the expected files instead of comparing (review the diff).
set -euo pipefail
# GitHub's runner ignores SIGPIPE in all it runs, and a shell can neither
# trap nor reset a signal that was ignored when it started: start again
# with the signal as a server has it (env's option: GNU coreutils 8.31)
if [ -n "$(trap -p PIPE)" ] && env --default-signal=PIPE true 2>/dev/null; then exec env --default-signal=PIPE bash "$0" "$@"; fi
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
CASES="$HERE/testdata/talos"
INSTALL="${INSTALL:-$ROOT/install/install.sh}"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/ump-talos-plan-test.XXXXXX")"
WORK="$(cd "$WORK" && pwd -P)"
trap 'command rm -rf "$WORK"' EXIT
[ "${BASH_VERSINFO[0]}" -ge 4 ] || { echo "test-talos-plan.sh: bash 4 or later is needed (this is $BASH_VERSION)" >&2; exit 2; }
command -v jq >/dev/null || { echo "test-talos-plan.sh: jq is needed" >&2; exit 2; }
SECRET=PLANTED.0123456789abcdef

# the commands that install.sh may call as they are: they change nothing
# but the test's own files (rm: a function of the stubs looks at what it
# removes). Every other one is such a function, or is not found
mkdir "$WORK/bin"
for c in bash jq awk sed grep sort head tail cut tr seq date cat basename wc paste mktemp mkdir chmod touch ls base64 cmp tee env od readlink uniq rm mv sleep; do
	x="$(command -v "$c")" || { echo "test-talos-plan.sh: $c is needed" >&2; exit 2; }
	ln -s "$x" "$WORK/bin/$c"
done

# --- the stubs -------------------------------------------------------------

# They run inside install.sh, where M is the directory of the machine.
# nodes has what lsblk shows, one device per line:
# path|type|bytes|tran|rota|model|serial|parents|ro|sector|table|partn|partlabel|parttype|wwid|old|zero|late|bad|links|from|fs
cat > "$WORK/stubs.sh" <<'STUBS'
# called WORD...: a command that changes something: into the output, and
# it fails, or a signal comes, where the test wants that: at the command
# with the number fail_at, counted from the first write
called() {
	local n
	echo "    $*" >> "$M/out"
	[ -e "$M/writing" ] || return 0
	n=$(($(cat "$M/steps") + 1)); echo "$n" > "$M/steps"
	[ "$n" = "$(cat "$M/fail-at" 2>/dev/null)" ] || return 0
	case "$(cat "$M/fail-how")" in
	fail) echo "    (which fails)" >> "$M/out"; return 1 ;;
	*) echo "    ($(cat "$M/fail-how") comes)" >> "$M/out"; kill -"$(cat "$M/fail-how")" "$$"; return 0 ;;
	esac
}
asked() { printf '%s\n' "$*" >> "$M/asked"; }
field() { awk -F '|' -v p="$1" -v n="$2" '$1 == p {print $n; exit}' "$M/nodes"; }
# what a disk has at a place: first, last: the first and the last MiB;
# image: the MiB after the first, state: STATE's place; second: the last
# MiB of an array that it is a member of; super: the superblock of that:
# UUID LEVEL METADATA EVENTS STATE FIELD NAME. What is written to an array
# is on each of its disks
content() { cat "$M/content/${1#/dev/}.$2" 2>/dev/null || echo nothing; }
holds() {
	local d what="$2"
	case "$1" in
	/dev/md*)
		[ "$2" != last ] || what=second
		for d in $(field "$1" 8); do holds "$d" "$what" "$3"; done
		if [ -s "$M/lost-later" ]; then sed "s/\[UU\]/$(cat "$M/lost-later")/" "$M/proc/mdstat" > "$M/mdstat.new"; command mv "$M/mdstat.new" "$M/proc/mdstat"; fi
		return 0
		;;
	esac
	echo "$3" > "$M/content/${1#/dev/}.$what"
	# (it is in the last MiB)
	[ "$what/$3" != last/nothing ] || echo nothing > "$M/content/${1#/dev/}.super"
	[ "$what/$3" != "first/the new table" ] || cmp -s "$M/content/${1#/dev/}.state" "$M/run/ump-talos/config.yaml" || echo "    (a table on $1 before the configuration)" >> "$M/out"
	rule
}
# rule: no array has all its disks while one of them alone has a table.
# (One whose data does not begin where the disks begin is none of Talos's:
# metadata 1.1 and 1.2)
rule() {
	awk '
		FNR == 1 {n = split(FILENAME, x, "/"); d = x[n]; sub(/\..*/, "", d)}
		FILENAME ~ /\.super$/ && $1 != "nothing" && $3 !~ /^1\.[12]/ {of[d] = $1; there[$1]++}
		FILENAME ~ /\.first$/ {table[d] = $0 != "nothing"}
		END {
			for (d in of) {if (table[d]) with[of[d]]++; else without[of[d]]++}
			for (u in there) if (there[u] == 2 && with[u] && without[u]) print "    (both disks have a superblock, and one alone a table)"
		}' "$M"/content/*.super "$M"/content/*.first >> "$M/out"
}
# md_there NAME LEVEL METADATA UP DISK...: an array, as /proc/mdstat has it
md_there() {
	local name="$1" level="$2" meta="$3" up="$4" n=0 d on=""
	shift 4
	for d in "$@"; do on=" ${d#/dev/}[$n]$on"; n=$((n + 1)); done
	if [ "$up" = inactive ]; then printf '%s : inactive%s(S)\n      466 blocks super %s\n\n' "$name" "$on" "$meta"
	else printf '%s : active %s%s\n      466 blocks super %s [%s/2] %s\n\n' "$name" "$level" "$on" "$meta" "$(tr -cd U <<< "$up" | wc -c | tr -d ' ')" "$up"; fi >> "$M/proc/mdstat"
	mkdir -p "$M/sys/class/block/$name"/{md,slaves}; echo "$([ "$up" = inactive ] && echo inactive || echo clean)" > "$M/sys/class/block/$name/md/array_state"; echo "$meta" > "$M/sys/class/block/$name/md/metadata_version"
	for d in "$@"; do : > "$M/sys/class/block/$name/slaves/${d#/dev/}"; done
}
# held DISK: somebody has it to himself
held() { [ -n "$(md_on "$1")" ] || grep -qxF -- "$1" "$M/in-use" || { [ -e "$M/writing" ] && grep -qxF -- "$1" "$M/in-use-later"; }; }
# perl: install.sh opens a disk with it, for reading alone and for itself
perl() {
	asked perl "$@"
	[ "$#/$1/$2/$3" = "4/-MFcntl/-e/exit !sysopen my \$disk, \$ARGV[0], O_RDONLY | O_EXCL" ] || { echo "    perl $*: not known to the test" >> "$M/out"; return 1; }
	! held "$4"
}
# loops_go: a loop device whose last user is done is gone
loops_go() {
	[ -s "$M/loop-until" ] && awk -v t="$(cat "$M/loop-until")" '{exit $1 < t}' "$M/proc/uptime" || return 0
	grep -v '^/dev/loop9 ' "$M/loops" > "$M/loops.new" || true; command mv "$M/loops.new" "$M/loops"
}
# md_on DISK: the array that runs on it
md_on() { awk -v d=" ${1#/dev/}[" '/^md/ && index($0, d) {print "/dev/" $1; exit}' "$M/proc/mdstat"; }

lsblk() {
	local flags="" cols="" dev=""
	asked lsblk "$@"
	while [ $# -gt 0 ]; do
		case "$1" in
		-o) cols="$2"; shift 2 ;;
		-*) flags="$flags${1#-}"; shift ;;
		*) dev="$1"; shift ;;
		esac
	done
	# (a disk with a link: /dev/disk/by-id/...)
	case "$dev" in /dev/disk/by-id/*) dev="/dev/${dev##*-}" ;; esac
	awk -F '|' -v flags="$flags" -v cols="$cols" -v dev="$dev" -v up="$(cut -d' ' -f1 "$M/proc/uptime")" '
		function human(b) {return b >= 1099511627776 ? sprintf("%dT", b / 1099511627776) : sprintf("%dG", b / 1073741824)}
		function show(p,   i, n, c, l, v, w) {
			n = split(cols, c, ","); l = ""
			for (i = 1; i <= n; i++) {
				split(node[p], v, "|")
				w = c[i] == "PATH" ? p : c[i] == "NAME" || c[i] == "KNAME" ? name(p) : c[i] == "TYPE" ? v[2] : c[i] == "SIZE" ? human(v[3]) : c[i] == "RO" ? v[9] : c[i] == "TRAN" ? v[4] : c[i] == "ROTA" ? v[5] : c[i] == "MODEL" ? v[6] : c[i] == "SERIAL" ? v[7] : c[i] == "PARTN" ? v[12] : c[i] == "PARTLABEL" ? v[13] : c[i] == "PARTTYPE" ? v[14] : c[i] == "FSTYPE" ? v[22] : c[i] == "PKNAME" && v[2] == "part" ? name(v[8]) : ""
				# (an empty column is dropped from what programs read)
				if (w != "") l = l (l == "" ? "" : " ") w
			}
			print l
		}
		function name(p) {sub(/^.*\//, "", p); return p}
		function down(p,   i) {show(p); for (i = 1; i <= n_; i++) if (index(" " on[order[i]] " ", " " p " ")) down(order[i])}
		function above(p,   i, n, a) {show(p); n = split(on[p], a, " "); for (i = 1; i <= n; i++) above(a[i])}
		$21 > up + 0 {next}
		{order[++n_] = $1; node[$1] = $0; on[$1] = $8}
		END {
			if (dev != "") {
				if (!(dev in node)) exit 32
				if (flags ~ /d/) show(dev); else if (flags ~ /s/) above(dev); else down(dev)
			} else for (i = 1; i <= n_; i++) if (on[order[i]] == "") {if (flags ~ /d/) show(order[i]); else down(order[i])}
		}' "$M/nodes"
}
blockdev() {
	case "$1" in
	--getsize64) [ "$(field "$2" 19)" != open ] && [ -n "$(field "$2" 1)$(grep -o '^/dev/disk/by-id/' <<< "$2" || true)" ] || return 1; case "$2" in /dev/disk/by-id/*) field "/dev/${2##*-}" 3 ;; *) field "$2" 3 ;; esac ;;
	--getss) [ "$(field "$2" 19)" != open ] || return 1; field "$2" 10 ;;
	--flushbufs|--rereadpt) [ "$1" = --flushbufs ] || reread "$2"; command rm -f "$M/in-memory"; asked blockdev "$@" ;;
	*) called blockdev "$@" ;;
	esac
}
# reread DISK: the kernel takes the table that the disk has now
reread() {
	local n name p="$1"
	case "$p" in *[0-9]) p="${p}p" ;; esac
	awk -F '|' -v d="$1" '!($2 == "part" && $8 == d)' "$M/nodes" > "$M/nodes.new"
	command mv "$M/nodes.new" "$M/nodes"
	[ "$(content "$1" first)" = "the new table" ] || return 0
	n=0
	for name in $(tail -n +2 "$M/content/table.names" | cut -d' ' -f1); do
		n=$((n + 1)); echo "$p$n|part|104857600||0|||$1|0|512||$n|$name||" >> "$M/nodes"
	done
}
is_block_stub() { case "$1" in /dev/disk/by-id/*) return 0 ;; esac; [ -n "$(field "$1" 1)" ]; }

partx() {
	asked partx "$@"
	local names of
	case "$1" in
	-g)
		case "$*" in "-g -s -o NAME - ${!#}"|"-g -s -o NR,START,SECTORS,NAME - ${!#}") ;; *) echo "    partx $*: this shows another table" >> "$M/out"; return 1 ;; esac
		[ -z "$(field "${!#}" 18)" ] || return 124
		names="$(field "${!#}" 11)"
		# (a disk whose table was taken away)
		[ -n "$names" ] && { [ "$(field "${!#}" 2)" != disk ] || [ "$(content "${!#}" first)" != nothing ]; } || return 1
		if [ "$4" = NAME ]; then tr ',' '\n' <<< "$names" | sed 's/$/   /'
		else
			# (at the places that sgdisk -p says)
			tr ',' '\n' <<< "$names" | awk '{printf " %d %d 2048 %s\n", NR, (1 + 3 * NR) * 2048, $1}' | tee -a "$M/old-places"
		fi
		;;
	-S)
		# (the ends of a device, as they are or behind an MBR that says GPT)
		of="$(sed -n 's/^first //p' "$M/ends")"
		case "$(cat "$M/ends")" in
		"$(printf 'first %s\nsize %s\nlast %s' "$of" "$(field "$of" 3)" "$of")") names="$(field "$of" 11)" ;;
		"$(printf 'first %s\nsize %s\nlast %s\nMBR' "$of" "$(field "$of" 3)" "$of")") names="$(field "$of" 16)" ;;
		*) of="" ;;
		esac
		[ -n "$of" ] && [ "$*" = "-S $(field "$of" 10) -g -s -o NAME - $M/run/ump-talos/ends" ] \
			|| { echo "    partx $*: these are not the ends of a device: $(paste -sd, - < "$M/ends")" >> "$M/out"; return 1; }
		[ -n "$names" ] || return 1
		tr ',' '\n' <<< "$names" | sed 's/$/   /'
		;;
	*) called partx "$@" ;;
	esac
}
pvs() {
	asked pvs "$@"
	# (the main shell waits for the end of this: it has the signal by then)
	[ ! -s "$M/signal" ] || ! grep -q '^    mdadm --assemble .* --run$' "$M/out" || { kill -"$(cat "$M/signal")" "$$"; command sleep 0.5; }
	case "$*" in
	*" vg_uuid,vg_name,pv_name") while IFS='|' read -r a b c; do [ -z "$c" ] || [ -z "$(field "$c" 1)" ] || echo "  $a|$b|$c"; done < "$M/groups" ;;
	"-a "*" vg_name,pv_name,pv_duplicate") cat "$M/copies" ;;
	esac
}
lvs() {
	asked lvs "$@"
	local all=0
	[ "$1" != -a ] || { all=1; shift; }
	case "$1 $3" in "--devices --readonly") ;; *) echo "    lvs $*: not for reading, or of every disk" >> "$M/out"; return 1 ;; esac
	# (the volumes of a pool come after it; what it lies on is shown with -a
	# alone, in brackets)
	awk -F '|' -v devices=",$2," -v all="$all" '{
		n = split($6, pv, ",")
		for (i = 1; i <= n; i++) if (index(devices, "," pv[i] ",")) {
			split($5, x, "/"); pool = $4 == "thin-pool"
			if (pool) of[x[1]] = x[2]
			print "  " $1 "|" $2 "|" $3 "|" $4 "|" x[1] "|" x[2] "|" ($4 == "thin" ? of[x[1]] : "") "|" (pool ? "[" x[2] "_tdata]|[" x[2] "_tmeta]" : "|")
			if (pool && all) {
				print "  " $1 "|" $2 "-d|" ($9 == "linear" ? "T" : "r") "w" ($12 == 1 ? "I" : "i") "-------|" $9 "|" x[1] "|[" x[2] "_tdata]|||"
				print "  " $1 "|" $2 "-m|ewi-------|" $10 "|" x[1] "|[" x[2] "_tmeta]|||"
			}
			next
		}
	}' "$M/volumes"
}
# writes VG/LV: whether a write comes when this volume starts: of its own
# kind, or of what its pool lies on
writes() {
	awk -F '|' -v name="$1" '
		$4 == "thin-pool" {split($5, x, "/"); flat[x[1]] = $9 == "linear" && $10 == "linear" && $12 != 1}
		$5 == name {split($5, x, "/"); bad = $4 == "thin" ? !flat[x[1]] : $4 !~ /^(linear|striped)$/ || $3 ~ /^..I/}
		END {exit !bad}' "$M/volumes"
}
lvchange() {
	local x way="" n
	called lvchange "$@"
	for x in "$@"; do case "$x" in -ay) way=on ;; -an) way=off ;; esac; done
	for x in "$@"; do
		case "$x" in */*) ;; *) continue ;; esac
		grep -qF "|$x|" "$M/volumes" 2>/dev/null || continue
		n="$(grep -nF "|$x|" "$M/volumes" | head -n 1 | cut -d: -f1)"
		if [ "$way" = on ]; then
			! sed -n "${n}p" "$M/volumes" | grep -q '|no|' || continue
			! writes "$x" || echo "    ($x writes to its disks when it starts)" >> "$M/out"
			mkdir -p "$M/sys/class/block/dm-$n/dm"
			sed -n "${n}p" "$M/volumes" | awk -F '|' '{x = $1 $2; gsub(/-/, "", x); print "LVM-" x}' > "$M/sys/class/block/dm-$n/dm/uuid"
			sed -n "${n}p" "$M/volumes" | awk -F '|' '{split($5, x, "/"); gsub(/-/, "--", x[1]); gsub(/-/, "--", x[2]); gsub(/,/, " ", $6); print "/dev/mapper/" x[1] "-" x[2] "|lvm|1073741824||0|||" $6 "|0|512|" $8 "|||||" $11 "|"}' >> "$M/nodes"
			mkdir -p "$M/dev/${x%/*}"; : > "$M/dev/$x"
		else
			command rm -rf "$M/sys/class/block/dm-$n"
			awk -F '|' -v p="$(sed -n "${n}p" "$M/volumes" | awk -F '|' '{split($5, x, "/"); gsub(/-/, "--", x[1]); gsub(/-/, "--", x[2]); print "/dev/mapper/" x[1] "-" x[2]}')" '$1 != p' "$M/nodes" > "$M/nodes.new"
			command mv "$M/nodes.new" "$M/nodes"
		fi
	done
}
mdadm() {
	local name members missing table uuid says late start old x left=/dev/null
	case "$*" in
	"--examine --scan --verbose") cat "$M/arrays" ;;
	"--examine /dev/"*)
		asked mdadm "$@"
		printf '%s:\n    Feature Map : 0x1\n           Name : rescue:0x400\n' "$2"
		! read -r uuid says late start old x < "$M/content/${2#/dev/}.super" 2>/dev/null || [ "$uuid" = nothing ] || {
			[ "$2" != "$(cat "$M/out-of-step")" ] || start=1
			printf '        Version : %s\n     Array UUID : %s\n     Raid Level : %s\n          State : %s\n         Events : %s\n    Array State : AA (%s == active)\n' "$late" "$uuid" "$says" "$old" "$start" "'A'"
		}
		while IFS='|' read -r name members missing table uuid says late start old; do case ",$members," in *",$2,"*) [ -z "$late" ] || return 124; [ -z "$says" ] || echo "    $says" ;; esac; done < "$M/closed"
		;;
	"--assemble --scan "*"--readonly"*)
		called mdadm "$@"
		case "$3" in --config) left="$4"; ! grep -vE '^ARRAY <ignore> UUID=[0-9a-f:]{35}$' "$left" >> "$M/out" || return 1 ;; esac
		while IFS='|' read -r name members missing table uuid says late start old; do
			[ -n "$name" ] && [ "$start" != no ] && [ -z "$(field "/dev/$name" 1)" ] && ! grep -qF "UUID=$uuid" "$left" || continue
			[ -z "$missing" ] || [ "${!#}" = --run ] || continue
			[ -z "$says$late" ] || echo "    ($name writes to its disks when it starts)" >> "$M/out"
			echo "/dev/$name|raid1|1073741824||0|||${members//,/ }|0|512|$table|||||$old|" >> "$M/nodes"
			mkdir -p "$M/sys/class/block/$name"/{md,slaves}; echo readonly > "$M/sys/class/block/$name/md/array_state"; echo 1.2 > "$M/sys/class/block/$name/md/metadata_version"
			for x in ${members//,/ }; do : > "$M/sys/class/block/$name/slaves/${x#/dev/}"; done
		done < "$M/closed"
		;;
	"--stop "*)
		called mdadm "$@" || return 1
		# (in use, or something lies on it)
		loops_go
		if grep -qxF "$2" "$M/busy" || awk -F '|' -v p="$2" '$8 == p && $2 != "part" {found = 1} END {exit !found}' "$M/nodes" || grep -qF " ($2)" "$M/loops"; then
			echo "    (which does not stop)" >> "$M/out"; return 1
		fi
		awk -F '|' -v p="$2" '$1 != p && $8 != p' "$M/nodes" > "$M/nodes.new"; command mv "$M/nodes.new" "$M/nodes"
		awk -v p="${2#/dev/}" '/^[^ ]/ {on = $1 == p} !on' "$M/proc/mdstat" > "$M/mdstat.new"; command mv "$M/mdstat.new" "$M/proc/mdstat"
		command rm -rf "$M/sys/class/block/${2#/dev/}"
		;;
	"--create /dev/md/"*)
		called mdadm "$@" || { echo "mdadm: it fails"; return 1; }
		if [ -s "$M/create-fails" ]; then cat "$M/create-fails"; return 1; fi
		name="${2#/dev/md/}"; members="${*: -2:2}"
		x="$(awk -v n="$name" '$1 == n {x = $2} END {print x}' "$M/md-names")"
		[ -z "$x" ] || [ -z "$(field "$x" 1)" ] || { echo "mdadm: Array name /dev/md/$name is in use already."; return 1; }
		for x in $members; do
			! held "$x" || { echo "mdadm: $x is busy"; return 1; }
			[ "$(content "$x" first)" = nothing ] || [ "${x#/dev/loop}" != "$x" ] || { echo "mdadm: $x has a table"; return 1; }
		done
		x=127; while [ -n "$(field "/dev/md$x" 1)" ]; do x=$((x - 1)); done
		for left in "$@"; do case "$left" in --uuid=*) uuid="${left#*=}" ;; --size=*) says="${left#*=}" ;; esac; done
		says=$((says * 1024))
		if [ "$name" = boot ]; then says="$(cat "$M/array-bytes" | grep . || echo "$says")"; cat "$M/bad-end-later" >> "$M/bad-end"; fi
		echo "/dev/md$x|raid1|$says||0|||$members|0|512||||||||||" >> "$M/nodes"
		echo "$name /dev/md$x" >> "$M/md-names"
		[ "$name" != "$(cat "$M/stop-fails")" ] || echo "/dev/md$x" >> "$M/busy"
		for left in $members; do echo "$uuid raid1 1.0 2 clean $(cat "$M/$([ "$name" = boot ] && echo disk || echo array)-field") talos:$name" > "$M/content/${left#/dev/}.super"; done
		md_there "md$x" raid1 1.0 "$([ "$name" = boot ] && cat "$M/lost" || echo "[UU]")" $members
		rule
		[ ! -s "$M/signal-try" ] || kill -"$(cat "$M/signal-try")" "$$"
		;;
	"--zero-superblock /dev/"*)
		called mdadm "$@" || return 1
		if held "$2"; then echo "    ($2 is in use)" >> "$M/out"; return 2; fi
		if grep -qxF -- "$2" "$M/bad-end"; then echo "    (which the disk does not take, and mdadm ends with 0)" >> "$M/out"; return 0; fi
		echo nothing > "$M/content/${2#/dev/}.super"
		rule
		;;
	"--examine-badblocks /dev/"*)
		asked mdadm "$@"
		if [ "$2" = "$(cat "$M/bad-blocks")" ]; then printf 'Bad-blocks on %s:\n                 2048 for 8 sectors\n' "$2"; else echo "Bad-blocks list is empty in $2"; fi
		;;
	*) called mdadm "$@" ;;
	esac
}
# losetup: files in memory, and what mount -o loop makes of the array
losetup() {
	local n=0
	asked losetup "$@"
	loops_go
	case "$*" in
	"-f --show "*)
		while grep -q "^/dev/loop$n " "$M/loops"; do n=$((n + 1)); done
		echo "/dev/loop$n ($3)" >> "$M/loops"; echo "/dev/loop$n|loop|16777216||0||||0|512|||||||||" >> "$M/nodes"; echo "/dev/loop$n"
		;;
	"-n -O NAME -j "*) awk -v f="($5)" '$2 == f {print $1}' "$M/loops" ;;
	"-d /dev/loop"*)
		[ -z "$(md_on "$2")" ] || return 1
		awk -v l="$2" '$1 != l' "$M/loops" > "$M/loops.new"; command mv "$M/loops.new" "$M/loops"
		awk -F '|' -v l="$2" '$1 != l' "$M/nodes" > "$M/nodes.new"; command mv "$M/nodes.new" "$M/nodes"
		command rm -f "$M/content/${2#/dev/}.super"
		;;
	*) echo "    losetup $*: not known to the test" >> "$M/out"; return 1 ;;
	esac
}
readlink() { case "$2" in /dev/md/*) awk -v n="${2#/dev/md/}" '$1 == n {x = $2} END {print (x == "" ? "/dev/md/" n : x)}' "$M/md-names" ;; *) command readlink "$@" ;; esac; }
ip() {
	local f=inet card
	asked ip "$@"
	case "$*" in
	"-o route show default") while read -r card f x; do [ "$f" != 4 ] || echo "default via $x dev $card"; done < "$M/routes" ;;
	"-o -4 route show default dev "*) awk -v c="${!#}" '$1 == c && $2 == 4 {print "default via " $3}' "$M/routes" ;;
	"-o -6 route show default dev "*) awk -v c="${!#}" '$1 == c && $2 == 6 {print "default via " $3}' "$M/routes" ;;
	"-o addr show dev "*" scope global") awk -v c="$5" '$1 == c {print "2: " $1 "    " $2 " " $3 " scope global " $1}' "$M/addresses" ;;
	"-o -4 addr show dev "*" scope global") awk -v c="$6" '$1 == c && $2 == "inet" {print "2: " $1 "    " $2 " " $3 " scope global " $1}' "$M/addresses" ;;
	"-o -6 addr show dev "*" scope global") awk -v c="$6" '$1 == c && $2 == "inet6" {print "2: " $1 "    " $2 " " $3 " scope global " $1}' "$M/addresses" ;;
	*) echo "    ip $*: not known to the test" >> "$M/out"; return 1 ;;
	esac
}
getent() { asked getent "$@"; case "$2" in *v4only*|github.com) echo "::ffff:192.0.2.80 STREAM $2" ;; *) echo "2001:db8::80 STREAM $2" ;; esac; }
curl() {
	local out="" head=0 url="${!#}" x
	asked curl "$@"
	# (what goes to a file is large: a server that stops sending must not
	# keep the run for ever)
	case "$*" in *" -o $M/run/ump-talos/"*)
		for x in "--connect-timeout 30" "--speed-limit 10000" "--speed-time 60" "--retry 3"; do case " $* " in *" $x "*) ;; *) echo "    curl $url: without $x" >> "$M/out" ;; esac; done
		;;
	esac
	while [ $# -gt 0 ]; do case "$1" in -o) out="$2"; shift ;; -fsSIL) head=1 ;; esac; shift; done
	if [ -n "$(cat "$M/missing")" ] && [[ "$url" == *"$(cat "$M/missing")"* ]]; then echo "curl: (22) The requested URL returned error: 404" >&2; return 22; fi
	if [ "$head" = 1 ]; then printf 'HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n'; return 0; fi
	case "$url" in
	*/manifest.json) cat "$M/manifest.json" ;;
	*/talosctl*) cat "$M/talosctl" > "$out" ;;
	*.raw.zst) cat "$M/image" > "$out" ;;
	*) echo "    curl $url: not known to the test" >> "$M/out"; return 1 ;;
	esac
}
# (a command after its limit: every one here ends)
timeout() { while :; do case "$1" in -k) shift 2 ;; [0-9]*) shift ;; *) break ;; esac; done; "$@"; }

mount() {
	local dir="${!#}" from="${@: -2:1}" x
	asked mount "$@"
	case "$*" in
	"-t tmpfs "*) echo "    mount $*" >> "$M/out"; [ "$dir" = "$M/run/ump-talos" ] || return 1; echo "$dir" >> "$M/mounted" ;;
	"-t xfs -o loop "*) cat "$from" > "$dir/config.yaml"; command rm -f "$dir/config.yaml"; echo "$dir $from" >> "$M/mounted" ;;
	"-t xfs -o ro,norecovery,nodev,nosuid,noexec "*|"-t xfs -o ro,norecovery,nouuid,nodev,nosuid,noexec "*)
		called mount "$@" || return 1
		x="$(field "$from" 8)"
		cat "$M/content/${x#/dev/}.state" > "$dir/config.yaml"; echo "$dir" >> "$M/mounted"
		[ ! -e "$M/spoil-mounted" ] || echo spoilt >> "$dir/config.yaml"
		;;
	"-t vfat -o loop,offset=1048576,sizelimit=50151424,nodev,nosuid,noexec "*)
		called mount "$@" || return 1
		mkdir -p "$dir/loader"; for x in "$M/loader"/*; do [ ! -e "$x" ] || cat "$x" > "$dir/loader/${x##*/}"; done
		echo "$dir" >> "$M/mounted"; echo "/dev/loop9 ($from)" >> "$M/loops"
		;;
	*) called mount "$@"; return 1 ;;
	esac
}
umount() {
	local dir="${!#}" d from hit=1
	asked umount "$@"
	while read -r d from; do
		[ -n "$d" ] || continue
		case "$d" in "$dir") ;; "$dir"/*) case "$*" in *-R*) ;; *) echo "$d $from"; continue ;; esac ;; *) echo "$d $from"; continue ;; esac
		# (a file system in a file: what was written to it is in the file)
		if [ -n "$from" ] && [ -e "$d/config.yaml" ]; then
			[ "$(ls -l "$d/config.yaml" | cut -c1-10)" = "-rw-------" ] || echo "    config.yaml in STATE is not root's alone" >> "$M/out"
			cat "$d/config.yaml" > "$from"
		fi
		# (what the EFI partition holds now, and its loop device is gone)
		if [ "${d##*/}" = efi ] && [ -d "$d/loader" ]; then
			(cd "$d/loader"; for from in *; do echo "    (loader/$from: $(ls -l "$from" | cut -c1-10), $(wc -c < "$from" | tr -d ' ') bytes$([ "$(tr -d '\000' < "$from" | wc -c)" -gt 0 ] || echo ", all zero"))"; done) >> "$M/out"
			awk -v s="$(cat "$M/loop-stays")" '{print $1 + s}' "$M/proc/uptime" > "$M/loop-until"; loops_go
		fi
		command rm -rf "$d"; mkdir -p "$d"; hit=0
	done < "$M/mounted" > "$M/mounted.new"
	command mv "$M/mounted.new" "$M/mounted"
	return "$hit"
}
mountpoint() { return 1; }
truncate() { asked truncate "$@"; : >> "$3"; case "$3" in */ends) echo "size $2" >> "$M/ends" ;; esac; }
mkfs.xfs() { asked mkfs.xfs "$@"; case "${!#}" in "$M/run/ump-talos/"*) ;; *) called mkfs.xfs "$@" ;; esac; }
zstd() { asked zstd "$@"; cat "${!#}"; }
sgdisk() {
	local last="${!#}" names
	asked sgdisk "$@"
	names="$M/content/table.names"
	case "$*" in
	"-v "*) called sgdisk "$@" || return 1; echo "No problems found. 0 free sectors" ;;
	"-p /dev/"*)
		# (an old table, by the names in it: a MiB for each)
		echo "Number  Start (sector)    End (sector)  Size       Code  Name"
		field "$last" 11 | tr ',' '\n' | awk 'NF {printf "   %d            %d        %d   1024.0 KiB  8300  %s\n", NR, (1 + 3 * NR) * 2048, (2 + 3 * NR) * 2048 - 1, $1}' | tee "$M/old-places"
		;;
	"-p "*)
		echo "Number  Start (sector)    End (sector)  Size       Code  Name"
		awk 'NR > 1 {printf "   %d            %s        99999   1024.0 KiB  8300  %s\n", NR - 1, $2, $1}' "$names"
		;;
	*"$M/run/ump-talos/table")
		echo "    sgdisk ${*:1:$#-1} (the new table, in memory)" >> "$M/out"
		case "$1" in -n) cat "$M/no-room" 2>/dev/null && return 1; echo "STATE 8404992" >> "$names" ;; esac
		;;
	*) called sgdisk "$@" || return 1; holds "$last" first nothing; holds "$last" last nothing ;;
	esac
}
wipefs() { called wipefs "$@"; }
sync() { called sync "$@"; }
# dd: the first MiB of a disk, the last one, what lies between (image) and
# STATE's place are what the test remembers of it
dd() {
	local from="" to="" seek=0 skip=0 x last what bytes
	asked dd "$@"
	for x in "$@"; do case "$x" in if=*) from="${x#if=}" ;; of=*) to="${x#of=}" ;; seek=*) seek="${x#seek=}" ;; skip=*) skip="${x#skip=}" ;; esac; done
	case "$to" in
	"$M/run/ump-talos/table") command cat > /dev/null; head -c 1048576 /dev/zero > "$to"; return 0 ;;
	/dev/null) return 0 ;;
	"$M/run/ump-talos/super")
		# (what the member has from its superblock on)
		[ "$*" = "if=$from of=$to bs=4096 count=2 skip=$(($(field "$from" 3) / 4096 * 4096 - 8192)) iflag=direct,skip_bytes,fullblock status=none" ] || { echo "    dd $*: this is not the superblock of $from" >> "$M/out"; return 1; }
		{ content "$from" super; head -c 8192 /dev/zero; } | head -c 8192 > "$to"; return 0
		;;
	"$M/run/ump-talos/efi/loader/"*)
		called dd "$@" || return 1
		head -c 32 "$from" > "$to"; return 0
		;;
	"$M/run/ump-talos/ends")
		case "$(field "$from" 19)/$skip" in first/0|last/[1-9]*|open/*) return 1 ;; esac
		if [ -z "$from" ]; then
			# (the byte 450 says GPT, and the last two that it is an MBR)
			bytes="$(od -An -v -tx1 | tr -d ' \n')"
			[ "${#bytes}/${bytes:900:2}/${bytes:1020}" != 1024/ee/55aa ] || echo MBR >> "$M/ends"
		else
			last=$(($(field "$from" 3) - 1048576))
			case "$*" in
			"if=$from of=$to bs=1M count=1 status=none") echo "first $from" > "$M/ends"; : > "$to" ;;
			"if=$from of=$to bs=1M count=1 skip=$last seek=$last iflag=skip_bytes,fullblock oflag=seek_bytes conv=notrunc status=none") echo "last $from" >> "$M/ends" ;;
			*) echo "    dd $*: these are not the ends of $from" >> "$M/out" ;;
			esac
		fi
		return 0
		;;
	"")
		# (sector 1 of a device whose ends were read: something, where the case
		# has an old table, or zeros)
		x="$(sed -n 's/^first //p' "$M/ends" 2>/dev/null || true)"
		if [ "$*" = "if=$M/run/ump-talos/ends bs=$(field "$x" 10) count=1 skip=1 status=none" ]; then
			[ -n "$(field "$x" 16)" ] && [ -z "$(field "$x" 17)" ] && echo something || printf '\000\000'
			return 0
		fi
		# (the byte 224 of the superblock of a member, and the two tables of a
		# half as they are on the disk)
		if [ "$*" = "if=$from bs=512 count=1 skip=$(($(field "$from" 3) / 4096 * 4096 - 8192)) iflag=direct,skip_bytes status=none" ]; then
			head -c 224 /dev/zero; printf "\\x$(printf %02x "$(cut -d' ' -f6 "$M/content/${from#/dev/}.super")")\\0\\0\\0"; return 0
		fi
		case "$*" in
		"if=$from bs=1M count=1 iflag=direct,fullblock status=none") x=first ;;
		"if=$from bs=1M count=1 skip=$(cat "$M/array-end" 2>/dev/null) iflag=direct,skip_bytes,fullblock status=none") x=second ;;
		*) x="" ;;
		esac
		if [ -n "$x" ]; then
			asked "read back: $x of $from"
			[ "$(content "$from" "$x")" != "the new table" ] || [ "$x/$from" = "second/$(cat "$M/table-spoilt")" ] || head -c 1048576 /dev/zero
			return 0
		fi
		[ "$skip" = $((8404992 * 512)) ] || { echo "    dd $*: not where STATE is" >> "$M/out"; return 1; }
		case "$*" in *iflag=direct,*) ;; *) : > "$M/in-memory" ;; esac
		[ ! -e "$M/in-memory" ] || echo "    dd $*: what the kernel remembers of STATE, and not the disk" >> "$M/out"
		cat "$M/content/${from#/dev/}.state"; return 0
		;;
	esac
	called dd "$@" || return 1
	[ -n "$from" ] || command cat > /dev/null
	last=$(($(field "$to" 3) - 1048576))
	if { [ "$seek" = "$last" ] && grep -qxF -- "$to" "$M/bad-end"; } || [ "$to $seek" = "$(cat "$M/takes-not")" ]; then echo "    (which the disk does not take)" >> "$M/out"; return 1; fi
	case "$from" in
	/dev/zero) what=nothing ;;
	"$M/run/ump-talos/table") what="the new table" ;;
	"$M/run/ump-talos/super")
		[ "$seek" = $(($(field "$to" 3) / 4096 * 4096 - 8192)) ] || echo "    dd $*: nobody expects it there" >> "$M/out"
		head -n 1 "$from" > "$M/content/${to#/dev/}.super"; rule; return 0
		;;
	"$M/run/ump-talos/state.img")
		: > "$M/in-memory"
		for x in $(case "$to" in /dev/md*) field "$to" 8 ;; *) echo "$to" ;; esac); do
			cat "$from" > "$M/content/${x#/dev/}.state"
			# (the file names one disk, or is empty: every one)
			case "$(cat "$M/spoil" 2>/dev/null || echo none)" in ""|"$x") echo spoilt >> "$M/content/${x#/dev/}.state" ;; esac
		done
		return 0
		;;
	"") what="Talos's image" ;;
	esac
	case "$to" in /dev/md*) echo "$last" > "$M/array-end" ;; esac
	# (the beginning of an old partition)
	if [ "$what" = nothing ] && awk -v s="$seek" '$2 * 512 == s {found = 1} END {exit !found}' "$M/old-places" 2>/dev/null; then echo "$to $seek" >> "$M/zeroed"; : > "$M/written"; return 0; fi
	case "$seek" in 0) holds "$to" first "$what" ;; "$last") holds "$to" last "$what" ;; 1048576) holds "$to" image "$what" ;; *) echo "    dd $*: nobody expects it there" >> "$M/out" ;; esac
}
rm() {
	local x
	for x in "$@"; do
		case "$x" in -*|"$M"/*) ;; *) echo "    rm $*: not the test's" >> "$M/out"; return 1 ;; esac
	done
	command rm "$@"
}
id() { echo 0; }
uname() { cat "$M/machine"; }
nproc() { echo 16; }
trap() { [ "${FUNCNAME[1]}" != the_end ] || [ ! -s "$M/signal-end" ] || kill -"$(cat "$M/signal-end")" "$$"; builtin trap "$@"; }
# again: udev starts the old mirror, where its disks still say that they
# are one
again() {
	local a x
	a="$(cut -d'|' -f1 "$M/again")"
	[ -n "$a" ] && [ -z "$(field "$a" 1)" ] || return 0
	for x in $(cut -d'|' -f8 "$M/again"); do [ "$(content "$x" super)" != nothing ] || return 0; done
	cat "$M/again" >> "$M/nodes"; md_there "${a#/dev/}" raid1 1.0 "[UU]" $(cut -d'|' -f8 "$M/again")
}
udevadm() {
	asked udevadm "$@"
	[ "$1" != settle ] || [ ! -e "$M/written" ] || { command rm -f "$M/written"; again; }
	case "$*" in
	"info -q symlink -n "*) field "$5" 20 | tr ',' '\n' | sed 's|^.|disk/&|' | paste -sd' ' - ;;
	# (the call that the case names comes to no rest)
	*) [ "$(grep -c '^udevadm settle$' "$M/asked")" != "$(cat "$M/udev-busy")" ] ;;
	esac
}
# (time goes on where the installer waits, and nowhere else)
sleep() { awk -v s="$1" '{printf "%.2f %s\n", $1 + s, $2}' "$M/proc/uptime" > "$M/uptime.new"; command mv "$M/uptime.new" "$M/proc/uptime"; }
blkid() { :; }
for c in partprobe pvcreate vgcreate lvcreate pvscan vgchange vgs swapoff mkfs.ext4 mkfs.vfat mkswap tar chroot dmsetup ln chown; do
	eval "$c() { called $c \"\$@\"; }"
done
command -v sha256sum >/dev/null || sha256sum() { "$SHASUM" -a 256; }
[ ! -s "$M/without" ] || unset -f "$(cat "$M/without")"
STUBS

# (the machine of a case has old arrays: two of the stubs write them)
awk '/^(md_there|md_on)\(\) \{/ {on = 1} on {print} /^\}$/ {on = 0}' "$WORK/stubs.sh" > "$WORK/md.sh"

# a copy of install.sh for a machine: its paths are below M, and the stubs
# stand where the commands do; LATER runs right before the first write
copy() { # copy M [LATER]
	sed -E -e "s#/(proc/sys|proc|sys)/#$1/\\1/#g; s#/run/ump#$1/run/ump#g; s#/tmp/ump-install.json#$1/tmp/ump-install.json#g" \
		-e 's/^is_block\(\) \{.*/is_block() { is_block_stub "$1"; }/' "$INSTALL" \
		| awk -v m="$1" -v stubs="$WORK/stubs.sh" -v later="${2:-}" '
			{print}
			/^set -Eeuo pipefail$/ {print "M=\047" m "\047; . \"" stubs "\""}
			/^release_disks\(\) \{$/ {print later}
			/^tl_md_state\(\) \{$/ {print "\techo \"    $1 becomes $2\" >> \"$M/out\""}
			/^writing_begins\(\) \{$/ {print "\t: > \"$M/writing\""}'
}

# --- the machine of a case -------------------------------------------------

node() { # node PATH TYPE BYTES PARENTS [KEY=VALUE...]
	local path="$1" type="$2" bytes="$3" parents="$4" kv tran="" rota=0 model="" serial="" wwid="" ro=0 sector=512 table="" partn="" partlabel="" parttype="" parts=0 old="" zero="" late="" bad="" links="" from="" fs=""
	shift 4
	for kv in "$@"; do printf -v "${kv%%=*}" '%s' "${kv#*=}"; done
	echo "$path|$type|$bytes|$tran|$rota|$model|$serial|$parents|$ro|$sector|$table|$partn|$partlabel|$parttype|$wwid|$old|$zero|$late|$bad|$links|$from|$fs" >> "$M/nodes"
	[ "$type" != disk ] || { echo "an old table" > "$M/content/${path#/dev/}.first"; echo "an old table" > "$M/content/${path#/dev/}.last"; echo nothing > "$M/content/${path#/dev/}.super"; }
	for ((kv = 1; kv <= parts; kv++)); do node "$path$([[ "$path" != *[0-9] ]] || echo p)$kv" part 1073741824 "$path" "partn=$kv"; done
}
disk() { local n="$1" b="$2"; shift 2; node "/dev/$n" disk "$b" "" "$@"; }
dev() { local n="$1" t="$2" p="$3"; shift 3; case "$t" in lvm|crypt) n="mapper/$n" ;; esac; node "/dev/$n" "$t" 1073741824 "/dev/${p//,/ /dev/}" "$@"; }
volume() { # (its numbers are made from its place in the list)
	local name="$1" attr="$2" type="$3" pvs="/dev/${4//,/,/dev/}" kv start=yes table="" old="" data=linear meta=linear moved=0
	shift 4
	for kv in "$@"; do printf -v "${kv%%=*}" '%s' "${kv#*=}"; done
	echo "vgvgvg-0000-${name%%/*}|lvlvlv-$(wc -l < "$M/volumes" | tr -d ' ')-0000|$attr|$type|$name|$pvs|$start|$table|$data|$meta|$old|$moved" >> "$M/volumes"
}
array() { # (mdadm counts a journal as a spare)
	local name="$1" members="/dev/${2//,/,/dev/}" kv missing="" table="" old="" says="" late="" start=yes there="" uuid x d
	uuid="$(printf '%08x' "$(wc -l < "$M/closed")"):00000000:00000000:00000000"
	shift 2
	for kv in "$@"; do printf -v "${kv%%=*}" '%s' "${kv#*=}"; done
	echo "$name|$members|$missing|$table|$uuid|$says|$late|$start|$old" >> "$M/closed"
	arrays="${arrays:+$arrays$'\n'}ARRAY /dev/md/$name level=raid5 metadata=1.2 num-devices=3 UUID=$uuid"$'\n'"   $(case "$says" in *" 0x2"*) echo "spares=1   " ;; esac)devices=$members"
	[ -n "$there" ] || return 0
	d="$M/sys/class/block/$name"; mkdir -p "$d"/{md,slaves}; echo "$there" > "$d/md/array_state"; echo 1.2 > "$d/md/metadata_version"
	for x in ${members//,/ }; do : > "$d/slaves/${x#/dev/}"; done
}

# left_in_memory: what a run leaves that is killed while the small mirror
# in memory is there
left_in_memory() {
	local n
	mkdir -p "$M/run/ump-talos"; echo "$M/run/ump-talos" >> "$M/mounted"
	for n in 0 1; do
		: > "$M/run/ump-talos/try$((n + 1))"
		echo "/dev/loop$n ($M/run/ump-talos/try$((n + 1)))" >> "$M/loops"; echo "/dev/loop$n|loop|16777216||0||||0|512|||||||||" >> "$M/nodes"
	done
	echo "/dev/md126|raid1|8388608||0|||/dev/loop0 /dev/loop1|0|512||||||||||" >> "$M/nodes"; echo "ump-try /dev/md126" >> "$M/md-names"
	(. "$WORK/md.sh"; md_there md126 raid1 1.0 "[UU]" /dev/loop0 /dev/loop1)
}

mirror() {
	local name="$1" members="/dev/${2//,/,/dev/}" kv level=raid1 metadata=1.0 name_=talos:boot state=active busy="" table=EFI,META,STATE,EPHEMERAL uuid d field=0
	shift 2
	for kv in "$@"; do case "$kv" in name=*) name_="${kv#*=}" ;; *) printf -v "${kv%%=*}" '%s' "${kv#*=}" ;; esac; done
	uuid="$(printf '%08x' "$((0xa0 + $(wc -l < "$M/closed")))"):00000000:00000000:00000000"
	[ "$state" != no ] || field=2
	for d in ${members//,/ }; do echo "$uuid $level $metadata 99 clean $field $name_" > "$M/content/${d#/dev/}.super"; done
	arrays="${arrays:+$arrays$'\n'}ARRAY /dev/md/${name_##*:}  level=$level metadata=$metadata num-devices=2 UUID=$uuid"$'\n'"   devices=$members"
	echo "$name|$members||$table|$uuid|||no|" >> "$M/closed"
	[ -z "$busy" ] || echo "/dev/$name" >> "$M/busy"
	[ "$state" != no ] || return 0
	echo "/dev/$name|$level|1000000000000||0|||${members//,/ }|0|512|$table||||||||||" >> "$M/nodes"
	(. "$WORK/md.sh"; md_there "$name" "$level" "$metadata" "$([ "$state" = inactive ] && echo inactive || echo "[UU]")" ${members//,/ })
}

GOOD_CPU="fpu sse2 cx16 lahf_lm popcnt pni ssse3 sse4_1 sse4_2 avx"
defaults() {
	mkdir -p "$M"/{content,run,tmp,etc,proc,sys/firmware,sys/class/net/eth0/device,sys/class/block,sys/kernel}
	: > "$M/nodes"; : > "$M/volumes"; : > "$M/closed"; : > "$M/mounted"; : > "$M/out"; : > "$M/asked"; echo 0 > "$M/steps"
	: > "$M/busy"; : > "$M/loops"; : > "$M/md-names"; echo "Personalities :" > "$M/proc/mdstat"
	spec=spec.json; without=""; array_field=0; disk_field=""; lost_later=""; create_fails=""; stop_fails=""; bad_blocks=""; lost="[UU]"; out_of_step=""; signal_try=""
	array_bytes=""; table_spoilt=""; loop_stays=0; in_use=""; in_use_later=""; bad_end=""; bad_end_later=""; takes_not=""; starts_again=""; killed=0
	groups=""; copies=""; arrays=""; talos=.; change=.; manifest=.; checked=0; args=""; validate=0; warns=""; missing=""; wrong=""; later=""; udev_busy=0; signal=""; signal_end=""
	addresses="eth0 inet 192.0.2.10/26"; routes="eth0 4 192.0.2.1"; mac=52:54:00:12:34:56
	cmdline="console=ttyS0"; cpu="$GOOD_CPU"; memory=65738752; uptime=3600; efi=1; secure_boot=0; machine=x86_64
	config="version: v1alpha1
machine:
  type: controlplane
  token: $SECRET
"
	system=/dev/nvme0n1
	names="EFI:2048 BIOS:206848 BOOT:208896 META:8402944"
}
# prepare: the files that the stubs read, from what the case said
prepare() {
	local url ctl img
	printf '%s' "${groups:+$groups$'\n'}" > "$M/groups"; printf '%s' "${copies:+$copies$'\n'}" > "$M/copies"; printf '%s' "${arrays:+$arrays$'\n'}" > "$M/arrays"
	printf '%s\n' "$addresses" > "$M/addresses"; printf '%s\n' "$routes" > "$M/routes"
	echo "$cmdline" > "$M/proc/cmdline"; echo "$uptime 7200.00" > "$M/proc/uptime"; echo "$machine" > "$M/machine"; echo "$missing" > "$M/missing"; echo "$udev_busy" > "$M/udev-busy"; printf '%s' "$signal" > "$M/signal"; printf '%s' "$signal_end" > "$M/signal-end"
	printf 'processor : 0\nflags\t\t: %s\n' "$cpu" > "$M/proc/cpuinfo"
	printf 'MemTotal: %s kB\nMemAvailable: %s kB\n' 65738752 "$memory" > "$M/proc/meminfo"
	mkdir -p "$M/proc/sys/kernel/random"; echo 3b241101-e2bb-4255-8caf-4136c566a962 > "$M/proc/sys/kernel/random/boot_id"
	echo 12345678-9abc-4def-8123-456789abcdef > "$M/proc/sys/kernel/random/uuid"
	: > "$M/proc/mounts"; : > "$M/proc/swaps"
	printf '%s' "$without" > "$M/without"; echo "$array_field" > "$M/array-field"; echo "${disk_field:-$array_field}" > "$M/disk-field"; printf '%s' "$lost_later" > "$M/lost-later"; printf '%s' "$create_fails" > "$M/create-fails"; echo "$stop_fails" > "$M/stop-fails"
	echo "$bad_blocks" > "$M/bad-blocks"; echo "$lost" > "$M/lost"; echo "$out_of_step" > "$M/out-of-step"; printf '%s' "$signal_try" > "$M/signal-try"
	echo "$array_bytes" > "$M/array-bytes"; echo "$table_spoilt" > "$M/table-spoilt"; echo "$loop_stays" > "$M/loop-stays"
	echo "$in_use" > "$M/in-use"; echo "$in_use_later" > "$M/in-use-later"; echo "$bad_end" > "$M/bad-end"; echo "$bad_end_later" > "$M/bad-end-later"
	echo "$takes_not" > "$M/takes-not"; : > "$M/again"; [ -z "$starts_again" ] || awk -F '|' '$2 == "raid1"' "$M/nodes" > "$M/again"
	[ "$killed" = 0 ] || left_in_memory
	[ "$efi" = 0 ] || { mkdir -p "$M/sys/firmware/efi/efivars"; printf '\006\000\000\000%b' "\\00$secure_boot" > "$M/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"; }
	echo "$mac" > "$M/sys/class/net/eth0/address"; echo 1 > "$M/sys/class/net/eth0/type"
	while IFS='|' read -r path type bytes _ _ _ serial _ _ _ _ _ _ _ wwid _; do
		[ "$type" = disk ] || continue
		mkdir -p "$M/sys/block/${path#/dev/}/device"
		echo $((bytes / 512)) > "$M/sys/block/${path#/dev/}/size"
		[ -z "$wwid" ] || echo "$wwid" > "$M/sys/block/${path#/dev/}/wwid"
		[ -z "$serial" ] || echo "$serial" | tee "$M/sys/block/${path#/dev/}/serial" > "$M/sys/block/${path#/dev/}/device/serial"
	done < "$M/nodes"
	{ echo "names"; printf '%s\n' $names | tr ':' ' '; } > "$M/content/table.names"
	# talosctl of this machine: it notes what it was started with
	{ printf '#!%s\nM=%q\n' "$(command -v bash)" "$M"; cat <<'CTL'; } > "$M/talosctl"
{ echo "talosctl $*"; "$M/../../bin/env"; } >> "$M/asked"
while [ $# -gt 0 ]; do case "$1" in --config) "$M/../../bin/cat" "$2" > "$M/checked" ;; esac; shift; done
"$M/../../bin/cat" "$M/warns" >&2
[ "$("$M/../../bin/cat" "$M/validate")" != 0 ] || echo "config.yaml is valid for cloud mode"
exit "$("$M/../../bin/cat" "$M/validate")"
CTL
	echo "$validate" > "$M/validate"; printf '%s' "$warns" > "$M/warns"
	echo "the image" > "$M/image"
	ctl="$(sha256 "$M/talosctl")"; img="$(sha256 "$M/image")"
	case "$wrong" in talosctl) ctl="${ctl%?}$([ "${ctl: -1}" = 0 ] && echo 1 || echo 0)" ;; image) img="${img%?}$([ "${img: -1}" = 0 ] && echo 1 || echo 0)" ;; esac
	url=https://github.com/siderolabs/talos/releases/download/v1.15.0
	jq -n --arg ctl "$ctl" --arg img "$img" --arg url "$url" '{
		format: 1, os: "talos-1.15", version: "1.15.0", arch: "amd64", family: "talos",
		schematic: "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba", note: "for the test",
		platforms: {metal: {url: "\($url)/metal-amd64.raw.zst", sha256: $img, size: 228796265},
			hcloud: {url: "https://factory.example.com/image/hcloud-amd64.raw.zst", sha256: $img, size: 228797775}},
		talosctl: {url: "\($url)/talosctl-linux-amd64", sha256: $ctl, size: 159150240}}' | jq "$manifest" > "$M/manifest.json"
	jq --arg config "$(printf '%s' "$config" | base64 | tr -d '\n')" '.talos.machine_config = $config' "$CASES/$spec" \
		| jq ".talos |= ($talos) | $change" > "$M/tmp/ump-install.json"
	jq -e 'has("talos")' "$M/tmp/ump-install.json" >/dev/null || : > "$M/no-part"
	if [ "$checked" = 1 ]; then
		args="$args --checked"
		jq --argjson on "$(for x in $(jq -r '(.disks + (.erase // [])) | .[]' "$M/tmp/ump-install.json"); do
			awk -F '|' -v p="$x" '$1 == p {printf "{\"path\": \"%s\", \"size\": %s, \"serial\": \"%s\", \"wwid\": \"%s\"}\n", $1, $3, $7, $15}' "$M/nodes"
		done | jq -s .)" '.expect = {boot_id: "3b241101-e2bb-4255-8caf-4136c566a962", disks: $on}' "$M/tmp/ump-install.json" > "$M/spec.new"
		mv "$M/spec.new" "$M/tmp/ump-install.json"
	fi
	copy "$M" "$later" > "$M/install.sh"
	# (the disk that Talos goes to, or the two of a mirror; system says so where
	# the specification does not)
	jq -r '.disks // [] | .[] | if startswith("/dev/disk/by-id/") then "/dev/" + (split("-") | last) else . end' "$M/tmp/ump-install.json" > "$M/system-disk"
	[ -s "$M/system-disk" ] || echo "$system" > "$M/system-disk"
}
sha256() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }

# start: runs install.sh as the caller does; what it prints and what it
# calls are in out, in their order
start() {
	local rc=0
	mkdir -p "$M/run/ump-install/record"; echo old | tee "$M/run/ump-install/record/ssh_host_ed25519_key.pub" "$M/run/ump-install/record/keep-data.json" > "$M/run/ump-install/record/install"
	(
		cd "$M"; umask 022
		exec env -i PATH="$WORK/bin" SHASUM="$(command -v shasum || true)" TMPDIR="$M/tmp" LC_ALL=C \
			bash "$M/install.sh" --force --spec "$M/tmp/ump-install.json" --record "$M/run/ump-install/record" $args
	) >> "$M/out" 2>&1 < /dev/null || rc=$?
	echo "$rc" > "$M/status"
}
# show: what a person compares, without the directory's name
show() {
	cat "$M/out"
	echo "(exit status $(cat "$M/status"))"
	if grep -q '^==> record: ' "$M/out"; then echo "--- the record"; sed 's/^installed=20[0-9-]*T[0-9:]*Z$/installed=THEN/' "$M/run/ump-install/record/install"; fi
	if [ -f "$M/checked" ]; then echo "--- added to the machine configuration"; tail -c "+$((${#config} + 1))" "$M/checked"; fi
}
tidy() { sed "s#$M##g"; }

# holds_up: what must be so after every run, whatever the case
holds_up() {
	local rc first last x left bad=0 begun line super erased
	rc="$(cat "$M/status")"
	wrong_with() { echo "NOT AS IT MUST BE: $*"; bad=1; }
	begun="$(grep -c '^==> writing begins$' "$M/out" || true)"
	case "$rc:$begun" in
	0:1|1:1) ;;
	2:0) [ "$(tail -n 1 "$M/out")" = "install.sh: nothing was written to the disks" ] || wrong_with "the last line does not say that nothing was written" ;;
	0:0) grep -q '^==> dry run: stopping here, no disk was touched$' "$M/out" || wrong_with "done, and nothing written" ;;
	*) wrong_with "the exit status is $rc, and writing begins stands there $begun times" ;;
	esac
	[ ! -e "$M/run/ump-talos" ] || wrong_with "/run/ump-talos is still there"
	[ ! -s "$M/mounted" ] || wrong_with "still mounted: $(cat "$M/mounted")"
	[ ! -e "$M/tmp/ump-install.json" ] || [ -e "$M/no-part" ] || wrong_with "the specification is still there"
	# (the command calls the installer without the runner that clears it)
	[ "$rc:$begun" != 0:1 ] || [ "$(ls "$M/run/ump-install/record")" = install ] || wrong_with "the record still holds an older one: $(ls "$M/run/ump-install/record" | paste -sd' ' -)"
	# (before the first write only what is started for the look)
	line="$(awk '/^==> writing begins$/ {exit} /^    (wipefs|dd|mkfs|partprobe|sync|pvcreate|vgcreate|lvcreate)/ || (/^    mdadm --(create|zero-superblock)/ && !/ \/dev\/loop[0-9]+ \/dev\/loop[0-9]+$/) || /writes to its disks when it starts/ || /^    sgdisk .*\/dev\// || (/^    / && /which fails/)' "$M/out")"
	[ -z "$line" ] || wrong_with "before the first write: $line"
	# (the disks are listed when all of them are there, and not before)
	if grep -q '^lsblk ' "$M/asked"; then
		[ "$(grep -m 1 -E '^(lsblk|udevadm settle)' "$M/asked")" = "udevadm settle" ] && awk '{exit $1 < 30}' "$M/proc/uptime" || wrong_with "the disks are listed before all of them are there"
	fi
	# the rule of the superblock, and a table that would start nothing of ours
	line="$(grep -E '^    \((both disks have a superblock|a table on )' "$M/out" || true)"
	[ -z "$line" ] || wrong_with "$line"
	[ ! -s "$M/loops" ] || wrong_with "a loop device is left: $(cat "$M/loops")"
	# what was started is stopped
	[ -z "$(ls "$M/sys/class/block" | grep -vxF -f "$M/ran-before" | grep -vxF "$(sed 's|^/dev/||' "$M/busy")" || true)" ] || wrong_with "still running: $(ls "$M/sys/class/block" | paste -sd' ' -)"
	# nothing is written to what stays
	for x in $(cut -d'|' -f1,2 "$M/nodes" | sed -n 's/|disk$//p'); do
		! grep -qxF -- "$x" "$M/system-disk" && ! grep -qF -- "$x (" <<< "$(grep ': erased, not used$' "$M/out" || true)" || continue
		left="$(grep -E '^    (wipefs|sgdisk|dd|mkfs|pvcreate|partx|partprobe)' "$M/out" | grep -E -- "$x(p?[0-9]+)?( |\$)" || true)"
		[ -z "$left" ] || wrong_with "$x stays, and was written to: $left"
		[ "$(cat "$M/content/${x#/dev/}.first")" = "an old table" ] || wrong_with "$x stays, and has lost its partition table"
	done
	# the system disk, or each of the two: all of it, or nothing that starts;
	# and no superblock of an array but the new one's, on both
	if [ "$begun" = 1 ]; then
		for x in $(cat "$M/system-disk"); do
			first="$(cat "$M/content/${x#/dev/}.first")"; last="$(cat "$M/content/${x#/dev/}.last")"; super="$(cat "$M/content/${x#/dev/}.super")"
			# (a disk that takes nothing at its end keeps the superblock, and then
			# the table that it had has to stay as well)
			if [ "$rc" != 0 ] && grep -qxF -- "$x" "$M/bad-end"; then
				[ "$first" != "the new table" ] && [ "$super" != nothing ] || wrong_with "failed, and $x, which keeps its superblock, has the first table: $first, and the superblock: $super"
				continue
			fi
			if [ "$rc" != 0 ]; then
				[ "$first/$last/$super" = "nothing/nothing/nothing" ] || wrong_with "failed, and $x has the tables: $first/$last, and the superblock: $super"
				continue
			fi
			cmp -s "$M/checked" "$M/content/${x#/dev/}.state" || wrong_with "STATE on $x holds another configuration than the one that was checked"
			if [ "$(wc -l < "$M/system-disk")" -eq 1 ]; then
				[ "$first/$last/$super" = "the new table/the new table/nothing" ] || wrong_with "installed, and $x has the tables: $first/$last, and the superblock: $super"
			else
				[ "$first/$(cat "$M/content/${x#/dev/}.second")" = "the new table/the new table" ] || wrong_with "installed, and $x has the tables: $first/$(cat "$M/content/${x#/dev/}.second")"
				[ "$(cut -d' ' -f1 <<< "$super" | tr -d :)" = "$(sed -n 's/^talos_mirror=//p' "$M/run/ump-install/record/install")" ] || wrong_with "installed, and $x has the superblock: $super"
			fi
		done
		# (what is erased and not used, and still has its table: each partition
		# that starts an old Talos is zeroed)
		if [ "$rc" != 0 ]; then
			for x in $(sed -n 's/^==>   \([^ ]*\) (.*: erased, not used$/\1/p' "$M/out"); do
				[ "$(cat "$M/content/${x#/dev/}.first")" = "an old table" ] || continue
				left="$(awk -F '|' -v x="$x" '$1 == x && ("," $11 ",") ~ /,STATE,/ {n = split($11, a, ","); for (i = 1; i <= n; i++) if (a[i] !~ /^(META|STATE|EPHEMERAL)$/) print x, (1 + 3 * i) * 1048576}' "$M/nodes" | { grep -vxF -f <(cat "$M/zeroed" 2>/dev/null) || true; })"
				[ -z "$left" ] || wrong_with "failed, and an old Talos still starts from $x, which is erased: $(paste -sd, - <<< "$left")"
			done
		fi
		# (what is erased and not used starts nothing, and is no half)
		if [ "$rc" = 0 ]; then
			for x in $(sed -n 's/^==>   \([^ ]*\) (.*: erased, not used$/\1/p' "$M/out"); do
				erased="$(cat "$M/content/${x#/dev/}".{first,super} | paste -sd/ -)"
				[ "$erased" = nothing/nothing ] || wrong_with "installed, and $x, which is erased, has: $erased"
			done
		fi
	fi
	# the secret: in the output, the arguments and the environment of every
	# command, the record, and whatever file is left
	x="$(grep -rlF -e "$SECRET" -e "$(printf '%s' "$config" | base64 | tr -d '\n' | cut -c 40-80)" "$M" | grep -vE '/(checked|warns|content/[a-z0-9]*\.state)$' || true)"
	[ -z "$x" ] || wrong_with "the secret is in $x"
	return "$bad"
}

run_case() {
	local config names groups copies arrays talos change manifest checked args validate warns missing wrong later udev_busy signal signal_end addresses routes mac cmdline cpu memory uptime efi secure_boot machine system spec without array_field disk_field lost_later create_fails stop_fails bad_blocks lost out_of_step signal_try array_bytes table_spoilt loop_stays in_use in_use_later bad_end bad_end_later takes_not starts_again killed bad=0
	M="$WORK/m/$name"; mkdir -p "$M"
	defaults
	. "$CASE/case"
	ls "$M/sys/class/block" > "$M/ran-before"
	prepare
	start
	show | tidy
	holds_up | tidy || bad=1
	return "$bad"
}

# --- the guards --------------------------------------------------------------

# the machine of the guards: an old Talos on the system disk, a disk that
# is erased with it, and one with somebody's data that stays
guard_machine() {
	defaults
	disk nvme0n1 512110190592 model=EXAMPLE-1 serial=S1 table=EFI,META,STATE,EPHEMERAL parts=4
	disk nvme1n1 512110190592 model=EXAMPLE-1 serial=S2 parts=1
	disk sda 4000787030016 model=EXAMPLE-2 serial=S3 tran=sata rota=1 parts=1
	groups="aaaa-0|data|/dev/sda1"
	volume data/files -wi------- linear sda1
	checked=1; change='.erase = ["/dev/nvme1n1"]'
}

# mirror_machine: an old mirror on two disks, and one with somebody's data
# that stays
mirror_machine() {
	defaults
	disk nvme0n1 960197124096 model=EXAMPLE-1 serial=S1 links=by-id/nvme-EXAMPLE_1_S1 table=EFI,STATE parts=2
	disk nvme1n1 960197124096 model=EXAMPLE-1 serial=S2 links=by-id/nvme-EXAMPLE_1_S2 table=EFI,STATE parts=2
	disk sda 4000787030016 model=EXAMPLE-2 serial=S3 tran=sata rota=1 parts=1
	mirror md127 nvme0n1,nvme1n1
	spec=spec-mirror.json; checked=1
}
# over_mirror_machine: the same with one disk as the target
over_mirror_machine() {
	mirror_machine
	spec=spec.json; change='.erase = ["/dev/nvme1n1"]'
}

# each_command MACHINE: each command after the first write fails once, and
# once a signal comes there: whatever it is, a disk has both tables and its
# configuration, or neither table; the two of a mirror also have the
# superblocks, or none
each_command() {
	local config names groups copies arrays talos change manifest checked args validate warns missing wrong later udev_busy signal signal_end addresses routes mac cmdline cpu memory uptime efi secure_boot machine system spec without array_field disk_field lost_later create_fails stop_fails bad_blocks lost out_of_step signal_try array_bytes table_spoilt loop_stays in_use in_use_later bad_end bad_end_later takes_not starts_again killed
	local n steps how rows="$WORK/$1.steps" bad=0
	mkdir -p "$rows"
	step() { # step MACHINE N HOW
		local d first last rc left=""
		M="$WORK/m/$1-$2-$3"; mkdir -p "$M"
		"$1"
		ls "$M/sys/class/block" > "$M/ran-before"
		prepare
		echo "$2" > "$M/fail-at"; echo "$3" > "$M/fail-how"
		start
		rc="$(cat "$M/status")"
		for d in $(cat "$M/system-disk"); do
			first="$(cat "$M/content/${d#/dev/}.first")"; last="$(cat "$M/content/${d#/dev/}.last")"
			# (that of a mirror is at the end of the array, where one that failed
			# may leave it)
			[ "$(wc -l < "$M/system-disk")" -eq 1 ] || [ "$first" = nothing ] || last="$(cat "$M/content/${d#/dev/}.second")"
			[ "$first/$last" != nothing/nothing ] || first=""
			left="${left:+$left; }${first:+$first, $last}"; [ -n "$first" ] || left="${left}no table"
		done
		echo "$3: status $rc, $left" > "$rows/$2.$3"
		holds_up | tidy >> "$rows/bad" || true
		{ grep -B 1 -E '^    \((which fails|TERM comes)\)$' "$M/out" || true; } | head -n 1 | tidy > "$rows/$2.what"
	}
	step "$1" 0 none
	steps="$(cat "$WORK/m/$1-0-none/steps")"
	for ((n = 1; n <= steps; n++)); do
		for how in fail TERM; do
			while [ "$(jobs -rp | wc -l)" -ge "$JOBS" ]; do command sleep 0.1; done
			step "$1" "$n" "$how" &
		done
	done
	wait
	for ((n = 1; n <= steps; n++)); do echo "$n $(cat "$rows/$n.what")"; echo "        $(cat "$rows/$n.fail"); $(cat "$rows/$n.TERM")"; done
	if [ -s "$rows/bad" ]; then cat "$rows/bad"; return 1; fi
}
guard_steps() { each_command guard_machine; }
guard_mirror() { each_command mirror_machine; }
guard_over_mirror() { each_command over_mirror_machine; }

# texts VERSION: what talosctl validate of that version said about each
# file that it refused
texts() {
	local f
	for f in "$CASES/validate/$1"/*.txt; do
		! grep -qx 'status: 0' "$f" || continue
		echo "$1 $(basename "$f" .txt): $(sed -n '/^--- stderr$/,$p' "$f" | sed 1d | tl_filter "$1")"
	done
}
# guard_filter: what goes out of all that talosctl says, and nothing of
# what the files held; then texts that nobody has seen from it
guard_filter() {
	local out="$WORK/filter.out" n=0 line
	eval "$(fn tl_filter)"
	[ "$(type -t tl_filter)" = function ] || { echo "no tl_filter() in install.sh"; return 1; }
	{
		texts 1.14.9; texts 1.15.0
		while IFS= read -r line; do
			n=$((n + 1)); echo "made up $n: $(printf '%b' "$line" | tl_filter 1.15.0)"
		done <<'HOSTILE'

something PLANTED else
error decoding document v1alpha1/LinkConfig/PLANTED (line 7): unknown keys found during decoding:\n (line 12): unknown keys found during decoding:\nmtuu: PLANTED\n
error decoding document v1alpha1/LinkConfig/PLANTED\nPLANTED (line 7): unknown keys found during decoding:\nmtuu: PLANTED\n
error decoding document /v1alpha1/ (line 123456789): unknown keys found during decoding:\ntokn: PLANTED\n
error decoding document /v1alpha1/ (line 1): unknown keys found during decoding:\nmachine:\n    tokn: "PLANTED PLANTED\n        secretword: PLANTED"\n    kye: |-\n        PLANTED\n\n        anotherword: PLANTED\n    lst:\n        - |\n            thirdword: PLANTED\n        - - deeper: PLANTED\n        - "PLANTED: x"\n        - PLANTED: x\n
error decoding document /v1alpha1/ (line 1): unknown keys found during decoding:\naa: 1\nbb: 1\ncc: 1\ndd: 1\nee: 1\nff: 1\ngg: 1\nhh: 1\nii: 1\njj: 1\nkk: 1\nll: 1\n
error decoding document /v1alpha1/ (line 1): unknown keys found during decoding:\nx: PLANTED\nplanted_word: 1\nabcdefghijklmnopqrstuvwxyzabcdefghij: 1\n"machine PLANTED": 1\n
error decoding document v1alpha1/PLANTEDPLANTEDPLANTEDPLANTEDPLANTEDPLANTED/ (line 3): "PLANTEDPLANTEDPLANTEDPLANTEDPLANTEDPLANTED" "v1alpha1": not registered
duplicate document v1alpha1/planted/PLANTED is not allowed (line 9)
decode error: yaml: line PLANTED: PLANTED
decode error: go-yaml load error in scanner at LPLANTED: PLANTED
2 errors occurred:\n\\t* PLANTED\n\\t* PLANTED machine instructions are required PLANTED\n\\t* PLANTED\n
WARNING: PLANTED\nPLANTED\n
panic: PLANTED\n\ngoroutine 1 [running]:\nPLANTED\n
HOSTILE
	} > "$out"
	cat "$out"
	! grep -n PLANTED "$out" || { echo "NOT AS IT MUST BE: words of the files went out"; return 1; }
}

# guard_part: every field of the part, and what does not go with Talos:
# each row a filter for the specification, and the refusal; nothing else is
# looked at before it
guard_part() {
	local config names groups copies arrays talos change manifest checked args validate warns missing wrong later udev_busy signal signal_end addresses routes mac cmdline cpu memory uptime efi secure_boot machine system spec without array_field disk_field lost_later create_fails stop_fails bad_blocks lost out_of_step signal_try array_bytes table_spoilt loop_stays in_use in_use_later bad_end bad_end_later takes_not starts_again killed
	local row flags bad=0 n=0
	while IFS='@' read -r row flags; do
		n=$((n + 1)); M="$WORK/m/part-$n"; mkdir -p "$M"
		defaults
		disk nvme0n1 512110190592
		change="$row"; args="$flags"
		ls "$M/sys/class/block" > "$M/ran-before"
		prepare
		start
		echo "$row${flags:+ ($flags)}"; { grep -v '^    ' "$M/out" || true; } | sed 's/^/    /' | tidy
		[ "$(cat "$M/status")" = 2 ] || { echo "NOT AS IT MUST BE: the exit status is $(cat "$M/status")"; bad=1; }
		# (nobody asked the disks, the network or the storage)
		! grep -qE '^(lsblk|curl|ip|partx|lvs) ' "$M/asked" || { echo "NOT AS IT MUST BE: asked before: $(head -n 1 "$M/asked")"; bad=1; }
		holds_up | tidy || bad=1
	done <<'ROWS'
del(.talos)
.os = "debian-13"
.talos = "metal"
.talos = null
.talos.extra = 1
.talos["a name\nwith more"] = 1
del(.talos.platform)
.talos.platform = "vultr"
del(.talos.machine_config)
.talos.machine_config = ""
.talos.machine_config = 1
.talos.machine_config = "PLANTED.0123456789abcdef"
.talos.machine_config = "bWFj\naGluZToK"
.talos.machine_config = "bWFjaGluZToK\n"
.talos.machine_config = "bWFjaGluZTo"
.talos.machine_config = ("AAAA" * 349526)
del(.talos.network)
.talos.network = "refuse"
.talos.platform = "hcloud"
.talos.address = "192.0.2.10"
.talos.network = "keep" | .talos.host_route = false | .talos.address = "192.0.2.10/24"
.talos.network = "keep" | .talos.host_route = false | .talos.address = 5
.talos.network = "keep"
.talos.host_route = "yes"
.talos.erase_others = 1
.talos.mirror = "yes"
.talos.mirror = null
.talos.mirror = true
.talos.mirror = true | .disks = []
.talos.mirror = true | .disks = ["/dev/sda", "/dev/sdb", "/dev/sdc"]
.talos.volume_labels = "CRI"
.talos.volume_labels = [""]
.talos.erase_others = true@--checked
.@--keep-data
.keep_data = {}
.@--keep-data --plan /tmp/plan
.layout.parts[0].type = "slice"
.layout.parts[0].size = "10G"
.layout.parts += .layout.parts
del(.storage)
ROWS
	return "$bad"
}

# guard_file: how the specification comes: cut off in the middle, twice in
# one file, through a pipe
guard_file() {
	local config names groups copies arrays talos change manifest checked args validate warns missing wrong later udev_busy signal signal_end addresses routes mac cmdline cpu memory uptime efi secure_boot machine system spec without array_field disk_field lost_later create_fails stop_fails bad_blocks lost out_of_step signal_try array_bytes table_spoilt loop_stays in_use in_use_later bad_end bad_end_later takes_not starts_again killed
	local what bad=0 n=0 rc spec
	while IFS= read -r what; do
		n=$((n + 1)); M="$WORK/m/file-$n"; mkdir -p "$M"
		defaults
		disk nvme0n1 512110190592
		ls "$M/sys/class/block" > "$M/ran-before"
		prepare
		spec="$M/tmp/ump-install.json"
		case "$what" in
		"cut off") head -c 600 "$spec" > "$M/half"; mv "$M/half" "$spec" ;;
		"cut off, another name") head -c 600 "$spec" > "$M/tmp/spec.json"; rm "$spec"; spec="$M/tmp/spec.json" ;;
		"nothing in it") : > "$spec" ;;
		"twice") cat "$spec" "$spec" > "$M/two"; mv "$M/two" "$spec" ;;
		"another system's, then Talos's") { echo '{"os": "debian-13"}'; cat "$spec"; } > "$M/two"; mv "$M/two" "$spec" ;;
		"not there") rm "$spec" ;;
		"through a pipe") mv "$spec" "$M/half"; spec=/dev/stdin ;;
		esac
		rc=0
		(
			cd "$M"
			if [ "$spec" = /dev/stdin ]; then cat "$M/half"; fi | env -i PATH="$WORK/bin" SHASUM="$(command -v shasum || true)" TMPDIR="$M/tmp" LC_ALL=C bash "$M/install.sh" --force --spec "$spec"
		) >> "$M/out" 2>&1 || rc=$?
		rm -f "$M/half"; echo "$rc" > "$M/status"
		echo "$what"; grep -v '^    ' "$M/out" | sed 's/^/    /' | tidy
		[ "$rc" = 2 ] || { echo "NOT AS IT MUST BE: the exit status is $rc"; bad=1; }
		if [ "$what" = "cut off, another name" ]; then
			[ -e "$spec" ] || { echo "NOT AS IT MUST BE: a file that is not ump's is gone"; bad=1; }
			rm -f "$spec"
		fi
		holds_up | tidy || bad=1
	done <<'WHAT'
cut off
cut off, another name
nothing in it
twice
another system's, then Talos's
not there
through a pipe
WHAT
	return "$bad"
}

# guard_others: every other specification is read as it always was: the
# text of the file, to the byte, wherever it comes from, and the file
# stays; nothing of Talos is made for it
guard_others() {
	local config names groups copies arrays talos change manifest checked args validate warns missing wrong later udev_busy signal signal_end addresses routes mac cmdline cpu memory uptime efi secure_boot machine system spec without array_field disk_field lost_later create_fails stop_fails bad_blocks lost out_of_step signal_try array_bytes table_spoilt loop_stays in_use in_use_later bad_end bad_end_later takes_not starts_again killed
	local f bad=0
	M="$WORK/m/others"; mkdir -p "$M"
	defaults
	disk nvme0n1 512110190592
	prepare
	awk '{print} /^tl_check_spec$/ {print "printf %s \"$spec\" > \"$M/read\"; exit 0"}' "$M/install.sh" > "$M/install.new"; mv "$M/install.new" "$M/install.sh"
	[ "$(grep -c '"\$M/read"; exit 0$' "$M/install.sh")" = 1 ] || { echo "install.sh reads its specification somewhere else"; return 1; }
	jq '.os = "debian-13" | del(.talos)' "$CASES/spec.json" > "$M/pretty.json"
	jq -c '.os = "debian-13" | del(.talos) | .hostname = "caf\u00e9 \\ \" $HOME `x`" | .userdata = [{name: "talos", script: "a\n\n\ttalos: x\n"}]' "$CASES/spec.json" | sed 's/$/   /' > "$M/one-line.json"
	printf '\n\n  {"os":"ubuntu-24.04",  "hostname":"a", "storage":"https://storage.example.com/ump/", "keep_data":{"talos":1}, "n": 1.0 }\n\n\n' > "$M/odd.json"
	for f in pretty one-line odd; do
		for x in file pipe; do
			rm -f "$M/read"
			if [ "$x" = file ]; then cp "$M/$f.json" "$M/tmp/ump-install.json"; x="$M/tmp/ump-install.json"; else x=/dev/stdin; fi
			env -i PATH="$WORK/bin" TMPDIR="$M/tmp" LC_ALL=C.UTF-8 bash "$M/install.sh" --force --spec "$x" < "$M/$f.json" >> "$M/out" 2>&1 || { echo "NOT AS IT MUST BE: $f: status $?"; bad=1; }
			[ "$(cat "$M/read"; echo .)" = "$(cat "$M/$f.json")." ] || { echo "NOT AS IT MUST BE: $f was read as another text"; bad=1; }
			[ "$x" = /dev/stdin ] || cmp -s "$M/$f.json" "$x" || { echo "NOT AS IT MUST BE: $f: the file is gone, or another one"; bad=1; }
		done
	done
	[ ! -s "$M/asked" ] && [ ! -e "$M/run/ump-talos" ] || { echo "NOT AS IT MUST BE: something was made or asked for"; bad=1; }
	cat "$M/out"
	echo "three specifications, from a file and through a pipe: read as they are"
	# Talos has no users, and the others need one still
	for f in ubuntu-24.04 debian-13 nixos-25.11 arch freebsd-15.1; do
		jq --arg os "$f" '.os = $os | del(.talos)' "$CASES/spec.json" > "$M/tmp/ump-install.json"
		x=0; copy "$M" | env -i PATH="$WORK/bin" TMPDIR="$M/tmp" LC_ALL=C bash /dev/stdin --force --spec "$M/tmp/ump-install.json" > "$M/users" 2>&1 || x=$?
		echo "$f without users:"; sed 's/^/    /' "$M/users"
		[ "$x" = 2 ] || { echo "NOT AS IT MUST BE: the exit status is $x"; bad=1; }
	done
	return "$bad"
}

# fn NAME: a function of install.sh that starts in the first column
fn() { awk -v f="$1" '!on && $0 == f "() {" {on = 1} on {print} on && $0 == "}" {exit}' "$INSTALL"; }

failed=0 n=0
JOBS="${JOBS:-$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 2)}"
NAMES=(); EXPECTED=()
run() { # run NAME EXPECTED COMMAND...: the command's output for NAME, side by side with the others'
	local name="$1"; NAMES+=("$1"); EXPECTED+=("$2"); shift 2
	while [ "$(jobs -rp | wc -l)" -ge "$JOBS" ]; do command sleep 0.1; done
	(
		trap - EXIT
		set +e
		( set -e; "$@" ) > "$WORK/$name.out" 2>&1
		rc=$?
		[ "$rc" = 0 ] || echo "(the test ended with $rc)" >> "$WORK/$name.out"
	) &
}
compare() { # compare NAME EXPECTED: its output with the case's expected
	local name="$1" expected="$2" out="$WORK/$1.out"
	n=$((n + 1))
	# (what must hold whatever the case is no matter of the expected file)
	if grep -qE '^NOT AS IT MUST BE: |^\(the test ended with ' "$out"; then
		echo "FAIL    $name"; sed 's/^/        /' "$out"; failed=$((failed + 1))
	elif [ "${UPDATE:-0}" = 1 ]; then
		command cp "$out" "$expected"
		echo "wrote   $name"
	elif [ ! -f "$expected" ]; then
		echo "MISSING $name (UPDATE=1 writes it)"; failed=$((failed + 1))
	elif diff -u "$expected" "$out" > "$WORK/$name.diff"; then
		[ "${VERBOSE:-0}" = 0 ] || echo "ok      $name"
	else
		echo "FAIL    $name"; sed 's/^/        /' "$WORK/$name.diff"; failed=$((failed + 1))
	fi
}

only=("$@")
wanted_case() { [ ${#only[@]} -eq 0 ] || grep -qxF "$1" <<< "$(printf '%s\n' "${only[@]}")"; }
for CASE in "$CASES"/*/; do
	CASE="${CASE%/}"
	[ -f "$CASE/case" ] || continue
	name="$(basename "$CASE")"
	wanted_case "$name" || continue
	run "$name" "$CASE/expected" run_case
done
for g in guard_steps guard_mirror guard_over_mirror guard_filter guard_part guard_file guard_others; do
	if wanted_case "$g"; then run "$g" "$CASES/$g" "$g"; fi
done
wait
for i in "${!NAMES[@]}"; do compare "${NAMES[$i]}" "${EXPECTED[$i]}"; done
[ "$n" -gt 0 ] || { echo "test-talos-plan.sh: no such case: $*" >&2; exit 2; }
if [ "$failed" -gt 0 ]; then echo "$failed of $n cases failed"; exit 1; fi
echo "test-talos-plan.sh: all $n cases as expected"
