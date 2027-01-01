#!/usr/bin/env bash
# Check what install/install.sh makes sure of before it writes, and what it
# touches when it does, without a machine: its sections about the disks and
# the plan and its whole-disk steps run on the machines of
# testdata/install-guards, one directory each, with stub commands and saved
# facts. What they make of a machine is compared with the directory's
# expected: the plan as people read it and the commands that release, wipe
# and partition, in their order; or the refusal, with its exit status (2:
# nothing was written). Whatever the case, no command may name a disk that
# is left alone, or what is on it, and none that writes may come before the
# line "==> writing begins". Then six guards of their own: how a run ends
# (guard_ends), a new array that holds an old volume group
# (guard_new_array), an image that cannot be fetched (guard_image), what is
# asked for before the wipe, for every family of systems (guard_files),
# where the size, the serial number and the WWID of a disk are read for
# --checked (guard_identities), and the plans of the published layouts,
# which are those of ump v0.11.0 (guard_published; recorded from its
# installer, and changed only where a layout is; the reasons of the
# refusals are this installer's).
#
# A case is a shell file, case, that says what the installer reads on a
# real machine:
#   disk NAME BYTES [KEY=VALUE...]         a disk: serial, wwid, tran, rota,
#                                          model, fs, uuid, sub, table: the
#                                          names in the partition table that
#                                          lies on it, whether the kernel
#                                          shows them or not (NAME:KIB where
#                                          it is smaller than 1 MiB); BYTES
#                                          dead: it is there and cannot be
#                                          read
#   dev NAME TYPE PARENT[,PARENT] [KEY=VALUE...]   what lies on it, as lsblk
#                                          has it (part, raid1, lvm, crypt,
#                                          mpath; fs, uuid, sub: the UUID a
#                                          btrfs gives the device; label: a
#                                          partition's name; table)
#   arrays, groups     (variables) what mdadm --examine --scan --verbose and
#                      pvs print: the superblocks and the groups on the disks
#   copies             what pvs -a prints, where a disk is a copy of another
#   mounts             what is mounted: lines of DEVICE WHERE
#   swaps              what is swapped to: lines of DEVICE NAME (DEVICE -: a
#                      file whose file system is unmounted; it stays on)
#   wanted             the disks the specification names (--disks);
#                      /dev/disk/by-id/ANY-NAME is a link to /dev/NAME
#   layout             (a here-document) the layout's parts, as in
#                      profiles/layouts.yaml
#   efi, arch, unpacked_mb   where they differ from 1, amd64, 800
#   install=1          go on: release, wipe and partition the disks and make
#                      the layout
#   checked=1          --checked, with an expect that is true for the machine:
#                      wanted is for the new system, erased is wiped and not
#                      used, guids (JSON) the GUIDs of the partition tables
#   change             (a jq filter) what is different in the specification
#   takes_not          DISK BYTE: a place of a disk that takes no write; the
#                      run ends there
#   later              (shell) what happens to the machine after the plan: it
#                      has to end the run before the first write
#
# Usage: test-install-guards.sh [CASE...]   (default: every case and guard)
# Needs bash 4 or later and jq. VERBOSE=1 names every case; UPDATE=1 writes
# the expected files instead of comparing (review the diff).
set -euo pipefail
# GitHub's runner ignores SIGPIPE in all it runs, and a shell can neither
# trap nor reset a signal that was ignored when it started: start again
# with the signal as a server has it (env's option: GNU coreutils 8.31)
if [ -n "$(trap -p PIPE)" ] && env --default-signal=PIPE true 2>/dev/null; then exec env --default-signal=PIPE bash "$0" "$@"; fi
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
CASES="$HERE/testdata/install-guards"
INSTALL="${INSTALL:-$ROOT/install/install.sh}"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/ump-install-guards-test.XXXXXX")"
WORK="$(cd "$WORK" && pwd -P)"
trap 'command rm -rf "$WORK"' EXIT
[ "${BASH_VERSINFO[0]}" -ge 4 ] || { echo "test-install-guards.sh: bash 4 or later is needed (this is $BASH_VERSION)" >&2; exit 2; }
command -v jq >/dev/null || { echo "test-install-guards.sh: jq is needed" >&2; exit 2; }

# fn NAME: a function of install.sh that starts in the first column
# (with the functions that are defined inside it; a here-document's lines
# are no code)
fn() {
	awk -v f="$1" '
		!on && ($0 == f "() {" || index($0, f "() { ") == 1) {on = 1}
		on {print}
		here != "" {if ($0 == here) here = ""; next}
		match($0, /<<-?'"'"'?[A-Z]+'"'"'?/) {here = substr($0, RSTART, RLENGTH); gsub(/[<'"'"'-]/, "", here)}
		on && /^[a-z_]+\(\) \{/ && !/\}[ \t]*(#.*)?$/ {depth++}
		on && $0 == "}" {if (--depth == 0) exit}' "$INSTALL"
}
# section START: a section of install.sh, from the line that starts with
# "# --- START" to the next section
section() { awk -v s="# --- $1" 'index($0, s) == 1 && !on {on = 1; next} on && /^# --- /{exit} on' "$INSTALL"; }

# the head of the script, where it says how a run ends
ENDS="$(awk '/^set -Eeuo pipefail$/ {on = 1} /^spec_file=""$/ {exit} on' "$INSTALL"; grep "^trap 'rc=" "$INSTALL")"
FB="$(section "FreeBSD: ")"
FACTS="$(section "what lies on the disks")"
DISKS="$(section "the disks ")"
PLAN="$(section "the plan: ")"
[ -n "$ENDS" ] && [ -n "$FB" ] && [ -n "$FACTS" ] && [ -n "$DISKS" ] && [ -n "$PLAN" ] || { echo "test-install-guards.sh: install/install.sh lacks one of the sections this test runs" >&2; exit 2; }
wrote=0
warn() { echo "install.sh: warning: $*"; }
eval "$(fn die)"; eval "$(fn writing_begins)"; eval "$(fn the_end)"; at_end=""
eval "$FB"; eval "$FACTS"
for f in print_layout release_disks stop_arrays wipe_disks format add_pv make_layout old_talos old_talos_away; do
	eval "$(fn "$f")"
	[ "$(type -t "$f")" = function ] || { echo "test-install-guards.sh: no $f() in install/install.sh" >&2; exit 2; }
done
# (each on one line)
for f in tl_fact_table tl_fact_names; do
	eval "$(grep "^$f() { .* }\$" "$INSTALL")"
	[ "$(type -t "$f")" = function ] || { echo "test-install-guards.sh: no $f() in install/install.sh" >&2; exit 2; }
done

# --- the facts of a case ---------------------------------------------------

# what lies on the machine, one device per line:
# path|type|bytes|tran|rota|model|serial|fs|uuid|sub|wwid|parents|label|table
NODES="$WORK/nodes"
node() { # node PATH TYPE BYTES PARENTS [KEY=VALUE...]
	local path="$1" type="$2" bytes="$3" parents="$4" kv tran="" rota=0 model="" serial="" fs="" uuid="" sub="" wwid="" label="" table=""
	shift 4
	for kv in "$@"; do printf -v "${kv%%=*}" '%s' "${kv#*=}"; done
	echo "$path|$type|$bytes|$tran|$rota|$model|$serial|$fs|$uuid|$sub|$wwid|$parents|$label|$table" >> "$NODES"
}
disk() { local n="$1" b="$2"; shift 2; node "/dev/$n" disk "$b" "" "$@"; }
dev() { local n="$1" t="$2" p="$3"; shift 3; case "$t" in lvm|crypt|mpath) n="mapper/$n" ;; esac; node "/dev/$n" "$t" 1073741824 "/dev/${p//,/ /dev/}" "$@"; }
layout() { cat > "$WORK/$name.layout"; }
# layout_json NAME FILE: the parts of a file, YAML flow mappings, one line
# each, as a specification carries them
layout_json() {
	sed -E -n 's/^[[:space:]]*- \{/{/p' "$2" \
		| sed -E 's/([{,] *)([a-z]+): /\1"\2": /g; s/: ([^]["{},][^,}]*)/: "\1"/g; s/\[([a-z]+)\]/["\1"]/g' \
		| jq -s -c --arg name "$1" '{name: $name, parts: map(with_entries(if .key == "index" or .key == "raid" then .value |= tonumber else . end))} | if (.parts | length) == 0 then error("no parts") else . end'
}
published() { awk -v n="  $1:" '$0 == n {on = 1; next} on && /^  [a-z]/ {exit} on' "$ROOT/profiles/layouts.yaml"; }

# lsblk from the nodes: a device and what lies on it (-s: and what it lies
# on; -d: alone), or all of them; a device under two is shown under both
lsblk() {
	local flags="" cols="" dev=""
	while [ $# -gt 0 ]; do
		case "$1" in
		-o) cols="$2"; shift 2 ;;
		-*) flags="$flags${1#-}"; shift ;;
		*) dev="$(unlinked "$1")"; shift ;;
		esac
	done
	awk -F '|' -v flags="$flags" -v cols="$cols" -v dev="$dev" '
		function human(b) {return b >= 1099511627776 ? sprintf("%dT", b / 1099511627776) : sprintf("%dG", b / 1073741824)}
		function show(p,   i, n, c, l, v) {
			n = split(cols, c, ","); l = ""
			for (i = 1; i <= n; i++) {
				split(node[p], v, "|")
				l = l (i > 1 ? " " : "") (c[i] == "PATH" ? p : c[i] == "NAME" || c[i] == "KNAME" ? name(p) : c[i] == "TYPE" ? v[2] : c[i] == "SIZE" ? human(v[3]) : c[i] == "RO" ? 0 : c[i] == "TRAN" ? v[4] : c[i] == "ROTA" ? v[5] : c[i] == "MODEL" ? v[6] : c[i] == "SERIAL" ? v[7] : c[i] == "FSTYPE" ? v[8] : c[i] == "UUID" ? v[9] : v[2] != "part" ? "" : c[i] == "PARTLABEL" ? v[13] : c[i] == "PKNAME" ? name(v[12]) : "")
			}
			print l
		}
		function name(p) {sub(/^.*\//, "", p); return p}
		function down(p,   i) {show(p); for (i = 1; i <= n_; i++) if (index(" " up[order[i]] " ", " " p " ")) down(order[i])}
		function above(p,   i, n, a) {show(p); n = split(up[p], a, " "); for (i = 1; i <= n; i++) above(a[i])}
		{order[++n_] = $1; node[$1] = $0; up[$1] = $12}
		END {
			if (dev != "") {
				if (!(dev in node)) exit 32
				if (flags ~ /d/) show(dev); else if (flags ~ /s/) above(dev); else down(dev)
			} else for (i = 1; i <= n_; i++) if (up[order[i]] == "") {if (flags ~ /d/) show(order[i]); else down(order[i])}
		}' "$NODES"
}
unlinked() { case "$1" in /dev/disk/by-id/*) echo "/dev/${1##*-}" ;; *) echo "$1" ;; esac; }
field() { awk -F '|' -v p="$(unlinked "$1")" -v n="$2" '$1 == p {print $n; exit}' "$NODES"; }
blockdev() { case "$1" in --getsize64) if [ "$(field "$2" 3)" = dead ]; then echo "blockdev: cannot open $2: No such device or address" >&2; return 1; fi; field "$2" 3 ;; --getss) echo 512 ;; *) called "blockdev $*" ;; esac; }
blkid() { case "$*" in "-o value -s UUID_SUB "*) field "$5" 10 ;; *) called "blkid $*" ;; esac; }
is_block() { [ -n "$(field "$1" 1)" ] || [ "$wrote" = 1 ]; }
disk_fact_wwid() { field "$1" 11; }
disk_fact_boot() { echo "$boot"; }
disk_fact_size() { field "$1" 3; }
disk_fact_serials() { local s; s="$(field "$1" 7)"; [ -z "$s" ] || id_text "$s"; }
disk_fact_wwids() { local w; w="$(field "$1" 11)"; [ -z "$w" ] || echo "$w"; }
# what was stopped, removed or unmounted is gone
disk_fact_running() { local p t; while IFS='|' read -r p t _; do case "$t" in raid*) ran "mdadm --stop $p" || echo "$p" ;; esac; done < "$NODES"; }
disk_fact_md() { disk_fact_running; }
disk_fact_maps() {
	local p t vg
	while IFS='|' read -r p t _; do
		case "$t" in lvm|crypt) ;; *) continue ;; esac
		ran "dmsetup remove ${p##*/}" && continue
		vg="${p##*/}"; vg="${vg%%-*}"
		[ "$t" = lvm ] && ran "vgchange -an -S vg_uuid=$(awk -F '|' -v vg="$vg" '$2 == vg {gsub(/ /, "", $1); print $1; exit}' <<< "$groups")" && continue
		echo "$p ${p##*/}"
	done < "$NODES"
}
disk_fact_mounts() { [ -z "$mounts" ] || echo "$mounts" | sort -k2 -r; }
disk_fact_swaps() { local src name; while read -r src name; do [ -z "$src" ] || { [ "$src" != - ] && ran "swapoff $name"; } || echo "$src $name"; done <<< "$swaps"; }
fb_fact_was() { :; }
# the table that lies on a device: each partition begins as many MiB from
# the start as its number says
partx() {
	[ "$1 $2 $3 $5" = "-g -s -o -" ] || { called "partx $*"; return 1; }
	field "$6" 14 | tr , '\n' | awk -F : -v cols="$4" '
		NF {
			n = split(cols, c, ",")
			for (i = 1; i <= n; i++) printf " %s%s", (c[i] == "NR" ? NR : c[i] == "START" ? NR * 2048 : c[i] == "SECTORS" ? (NF > 1 ? $2 * 2 : 2048) : $1), (i < n ? "" : "\n")
		}'
}
tl_lim() { shift; "$@"; }

# The commands: each writes its name down, in the order they come, with
# what the script says between them
called() { echo "    $*" >> "$CALLS"; }
ran() { grep -qxF "    $*" "$CALLS"; }
for c in umount mkfs.ext4 mkfs.xfs mkfs.btrfs mkfs.vfat mkswap wipefs sgdisk pvcreate vgcreate lvcreate vgchange partprobe dmsetup swapoff pvscan kill_chrooted rm mount; do
	eval "$c() { called \"$c \$*\"; }"
done
dd() { called "dd $*"; [ -z "$takes_not" ] || case "$*" in *" of=${takes_not% *} "*" seek=${takes_not#* } "*) return 1 ;; esac; }
mdadm() { case "$*" in "--examine --scan --verbose") [ -z "$arrays" ] || echo "$arrays" ;; *) called "mdadm $*" ;; esac; }
pvs() { case "$*" in *" vg_uuid,vg_name,pv_name") [ -z "$groups" ] || echo "$groups" ;; "-a "*" vg_name,pv_name,pv_duplicate") [ -z "$copies" ] || echo "$copies" ;; esac; }
vgs() { awk -v vg="${!#}" '$1 == "vgcreate" && $3 == vg {print "  " NF - 3}' "$CALLS"; }
mountpoint() { return 1; }
udevadm() { :; }; sleep() { :; }; sync() { :; }

# --- the cases ---------------------------------------------------------------

machine() { # machine: its defaults
	: > "$NODES"; : > "$CALLS"
	arrays=""; groups=""; copies=""; mounts=""; swaps=""; wanted=""; efi=1; arch=amd64; unpacked_mb=800; install=0
	keep=0; fb=0; tl=0; record=""; family=image; os=debian-13; wrote=0; TARGET=/mnt/target
	checked=0; erased=""; guids='{}'; change=.; later=""; takes_not=""; boot=3b241101-e2bb-4255-8caf-4136c566a962
}
# expected: the disks that are written to, as a survey finds them
expected() {
	local d
	for d in $wanted $erased; do
		jq -n -c --arg path "$d" --arg size "$(field "$d" 3)" --arg serial "$(field "$d" 7)" --arg wwid "$(field "$d" 11)" '{path: $path, size: (if $size == "" then 1 else $size | tonumber end), serial: ($serial | ascii_downcase), wwid: $wwid}'
	done | jq -s -c .
}
# specification LAYOUT_JSON: the case's; then $DISKS and $PLAN make the plan
# (evaluated where it is used: what they declare belongs to the function
# that runs them)
specification() {
	spec="$(jq -n -c --argjson layout "$1" --arg wanted "$wanted" '{os: "debian-13", layout: $layout, disks: ($wanted | split(" ") | map(select(. != ""))), userdata: []}')"
	[ "$checked" = 0 ] || spec="$(jq -c --arg erased "$erased" --argjson guids "$guids" --arg boot "$boot" --argjson on "$(expected)" '. + {
		erase: ($erased | split(" ") | map(select(. != ""))), table_guids: $guids, expect: {boot_id: $boot, disks: $on}}' <<< "$spec")"
	spec="$(jq -c "$change" <<< "$spec")"
	layout_name="$(jq -r .layout.name <<< "$spec")"
	if jq -e '[.layout.parts[] | select(.type == "zfs")] | length > 0' >/dev/null <<< "$spec"; then fb=1; fi
}
run_case() {
	local x left l writes=0
	machine
	log() { printf '==> %s\n' "$*"; }
	. "$CASE/case"
	[ ! -s "$CALLS" ] || { echo "the case called a command"; return 1; }
	specification "$(layout_json test "$WORK/$name.layout")"
	eval "$DISKS"; eval "$PLAN"
	[ ! -s "$CALLS" ] || { echo "the plan called what could change a disk:"; cat "$CALLS"; return 1; }
	print_layout
	check_root
	[ ! -s "$CALLS" ] || { echo "the checks called what could change a disk:"; cat "$CALLS"; return 1; }
	[ "$install" = 1 ] || return 0
	log() { echo "==> $*" >> "$CALLS"; }
	if [ -n "$later" ]; then
		eval "$later"
		if ( wipe_disks ); then echo "the disks were wiped all the same"; return 1; else echo "(exit status $?)"; fi
		cat "$CALLS"
		! grep -qE '^==> (writing begins|wiping the disks)|^    (wipefs|sgdisk|dd|mdadm|mkfs|pvcreate) ' "$CALLS" || { echo "something was written"; return 1; }
		return 0
	fi
	if [ -n "$takes_not" ]; then
		if ( wipe_disks ); then echo "the disks were wiped all the same"; return 1; else echo "(exit status $?)"; fi
		cat "$CALLS"
		return 0
	fi
	wipe_disks
	make_layout
	cat "$CALLS"
	# what must hold, whatever the machine: no command before the line that
	# may write, and none on what is left alone
	while IFS= read -r l; do
		case "$l" in
		"==> writing begins") writes=$((writes + 1)) ;;
		"    "umount*|"    "swapoff*|"    vgchange -an "*|"    dmsetup remove "*|"    kill_chrooted "*|"    rm "*) ;;
		"    "*) [ "$writes" = 1 ] || { echo "before the first write:$l"; return 1; } ;;
		esac
	done < "$CALLS"
	[ "$writes" = 1 ] || { echo "the line that says that writing begins came $writes times"; return 1; }
	for x in "${all_disks[@]}"; do
		! chosen "$x" || continue
		for left in $(lsblk -nr -o PATH "$x"); do
			! grep -wF -- "$left" "$CALLS" || { echo "a command names $left, which is left alone"; return 1; }
			! grep -wF -- "${left##*/}" "$CALLS" || { echo "a command names ${left##*/}, which is left alone"; return 1; }
		done
	done
}

# --- the guards ----------------------------------------------------------------

# guard_ends: the head of the script runs in a shell of its own with a
# command that ends it, before and after the first write: the status says
# which of the two it was, whatever the command's own was; the last line
# says that the disks are unwritten, where they are, and only there; and
# what is mounted is undone
guard_ends() {
	local when what rc before after
	trap - INT # (a shell ignores it in what it runs in the background)
	printf '%s\n' "$ENDS" > "$WORK/ends.sh"
	echo "what ends the run | its status before the first write | and after it"
	while IFS= read -r what; do
		for when in before after; do
			{
				cat "$WORK/ends.sh"
				echo 'undone() { echo undone; false; nothing_of_this_name; }; at_end=undone'
				[ "$when" = before ] || echo 'writing_begins; writing_begins'
				printf '%s\n' "$what" 'exit 0'
			} > "$WORK/end-$when.sh"
			rc=0; bash "$WORK/end-$when.sh" > "$WORK/end-$when.out" 2>&1 || rc=$?
			printf -v "$when" '%s' "$rc$(grep -q 'nothing was written to the disks' "$WORK/end-$when.out" && echo ", says so" || true)$([ "$(tail -n 1 "$WORK/end-$when.out")" = "install.sh: nothing was written to the disks" ] && echo " last" || true)"
			[ "$(grep -cx undone "$WORK/end-$when.out")" = 1 ] || { echo "$what: what was mounted is not undone once"; return 1; }
			[ "$(grep -cx '==> writing begins' "$WORK/end-$when.out")" = "$([ "$when" = after ] && echo 1 || echo 0)" ] || { echo "$what: the line that writing begins is not there once"; return 1; }
		done
		echo "$what | $before | $after"
		case "$what" in "exit 0"|"( exit 0 )"|true) [ "$before $after" = "0 0" ] ;; *) [ "$before $after" = "2, says so last 1" ] ;; esac || { echo "  NOT AS IT MUST BE"; return 1; }
	done <<'ENDS'
true
exit 0
exit 1
exit 2
exit 5
exit 22
echo "install.sh: unknown argument --bogus" >&2; exit 2
die "no disk matches"
(die "no disk matches")
(exit 2)
(exit 22)
(exit 130)
x="$(exit 2)"
false | cat
bash -c 'kill -9 $$'
echo "$no_such_variable"
no_such_command
kill -TERM $$; sleep 5
kill -INT $$; sleep 5
kill -HUP $$; sleep 5
kill -PIPE $$; sleep 5
ENDS
}

# guard_new_array: a new array at the place of an old one, where the old
# volume group comes up by itself, at the second look only: deactivated by
# its UUID, its volumes' mappings removed, its signature cleared, until
# nothing holds the array; an array with nothing on it is cleared once
guard_new_array() {
	local looks
	eval "$(fn clear_array)"
	[ "$(type -t clear_array)" = function ] || { echo "no clear_array() in install.sh"; return 1; }
	machine
	looks="$WORK/looks"; echo 0 > "$looks"
	udevadm() { echo $(($(cat "$looks") + 1)) > "$looks"; }
	up() { [ "$(cat "$looks")" = 1 ]; }
	pvs() { ! up || echo "  aBcDeF-0000-1111-2222-3333-4444-555555"; }
	lsblk() { case "$*" in *NAME,TYPE*) echo "md0 raid1"; ! up || echo "vg0-root lvm" ;; *PATH*) echo /dev/md0; ! up || echo /dev/mapper/vg0-root ;; esac; }
	clear_array /dev/md0
	cat "$CALLS"
	echo "--- an array with nothing on it"
	: > "$CALLS"; echo 5 > "$looks"
	clear_array /dev/md0
	cat "$CALLS"
}

# guard_image: what the storage answers for the image, and what the
# installer makes of it before the wipe
guard_image() {
	local what
	eval "$(fn fetchable)"
	[ "$(type -t fetchable)" = function ] || { echo "no fetchable() in install.sh"; return 1; }
	rm() { command rm "$@"; }
	# what curl says of a certificate that it does not trust
	untrusted() {
		cat >&2 <<'END'
curl: (60) SSL certificate problem: self-signed certificate
More details here: https://curl.se/docs/sslcerts.html

curl failed to verify the legitimacy of the server and therefore could not
establish a secure connection to it. To learn more about this situation and
how to fix it, please visit the webpage mentioned above.
END
	}
	# answer HEAD|GET URL: the headers and the body of a server of this test
	curl() {
		local headers=""
		echo "curl $(sed "s|-D [^ ]*|-D HEADERS|" <<< "$*")" >> "$CALLS"
		case "$*" in *" -D "*) while [ "$1" != -D ]; do shift; done; headers="$2" ;; esac
		case "$what:${headers:+get}" in
		there:) printf 'HTTP/2 200 \r\ncontent-length: 299108461\r\n\r\n' ;;
		"there, of unknown size:") printf 'HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n' ;;
		"behind a redirect:") printf 'HTTP/2 302 \r\ncontent-length: 0\r\nlocation: https://mirror.example.net/x\r\n\r\nHTTP/2 200 \r\ncontent-length: 5\r\n\r\n' ;;
		"HEAD refused:") return 22 ;;
		"HEAD refused:get") printf 'HTTP/1.1 206 Partial Content\r\nContent-Length: 1\r\n\r\n' > "$headers"; printf x ;;
		"HEAD refused and no ranges:") return 22 ;;
		"HEAD refused and no ranges:get") printf 'HTTP/1.1 200 OK\r\nContent-Length: 299108461\r\n\r\n' > "$headers"; printf 'the whole file' ;;
		"HEAD says empty, and it is not:") printf 'HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n' ;;
		"HEAD says empty, and it is not:get") printf 'HTTP/1.1 206 Partial Content\r\n\r\n' > "$headers"; printf x ;;
		"missing:") return 22 ;;
		"missing:get") printf 'HTTP/1.1 404 Not Found\r\n\r\n' > "$headers"; echo "curl: (22) The requested URL returned error: 404" >&2; return 22 ;;
		"forbidden behind a redirect:") return 22 ;;
		"forbidden behind a redirect:get") printf 'HTTP/2 302 \r\n\r\nHTTP/2 403 \r\n\r\n' > "$headers"; return 22 ;;
		"HEAD never answered:") return 28 ;;
		"HEAD never answered:get") printf 'HTTP/1.1 206 Partial Content\r\nContent-Length: 1\r\n\r\n' > "$headers"; printf x ;;
		"headers, and then nothing:") return 28 ;;
		"headers, and then nothing:get") printf 'HTTP/1.1 200 OK\r\nContent-Length: 299108461\r\n\r\n' > "$headers"; echo "curl: (28) Operation timed out after 120002 milliseconds with 0 out of 299108461 bytes received" >&2; return 28 ;;
		"empty:") printf 'HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n' ;;
		"empty:get") printf 'HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n' > "$headers" ;;
		"a certificate that is not trusted:") return 60 ;;
		"a certificate that is not trusted:get") untrusted; return 60 ;;
		"the same behind a redirect:") return 60 ;;
		"the same behind a redirect:get") printf 'HTTP/1.1 302 Found\r\nContent-Length: 0\r\n\r\n' > "$headers"; untrusted; return 60 ;;
		"no server:") return 7 ;;
		"no server:get") echo "curl: (7) Failed to connect to ump.example.net port 443 after 2 ms: Could not connect to server" >&2; return 7 ;;
		esac
	}
	for what in there "there, of unknown size" "behind a redirect" "HEAD refused" "HEAD refused and no ranges" "HEAD says empty, and it is not" missing "forbidden behind a redirect" empty "HEAD never answered" "headers, and then nothing" "a certificate that is not trusted" "the same behind a redirect" "no server"; do
		: > "$CALLS"
		echo "=== $what: $( set +e; (set -e; fetchable https://ump.example.net/dl/os/debian-13/amd64/rootfs.tar.zst) > "$CALLS.out" 2>&1; echo "status $?")"
		cat "$CALLS" "$CALLS.out"
	done
}

# guard_files: what is asked for before the wipe, for every family: each
# file that nothing can do without afterwards; and one that is missing
# ends the run there. Nothing is asked for without a time limit: a server
# that never answers would hold the installation up for ever
guard_files() {
	local gone manifests i
	eval "$(fn fetch_manifest)"
	[ "$(type -t fetch_manifest)" = function ] || { echo "no fetch_manifest() in install.sh"; return 1; }
	fetchable() { echo "asked for: $1"; [ "$1" != "$gone" ] || die "the image cannot be fetched from $1 (HTTP 404)"; }
	curl() {
		local url="${!#}"
		case "$*" in *"--connect-timeout "*"--max-time "*) ;; *) echo "no time limit: $url" >&2; return 28 ;; esac
		case "$url" in
		*/manifest.json) [ -n "$manifest_there" ] || return 22; echo "$manifest_there" ;;
		*) echo "fetched: $url" >&2; [ "$url" != "$gone" ] || { echo "curl: (22) The requested URL returned error: 404" >&2; return 22; } ;;
		esac
	}
	machine
	log() { printf '==> %s\n' "$*"; }
	spec='{"userdata": []}'; storage=https://ump.example.net/dl; layout_name=test
	manifests=(
		'{"family": "image", "version": "2026.12.16", "kernel": "6.12", "unpacked_mb": 1100, "files": {"rootfs.tar.zst": {"sha256": "0a"}}}'
		'{"family": "nixos", "channel": "nixos-25.11", "state_version": "25.11", "nix": {"url": "https://releases.example.net/nix.tar.xz", "sha256": "0a"}}'
		'{"family": "arch", "mirror": "https://mirror.example.net/arch", "packages": ["base"], "bootstrap": {"release": "2026.12.01", "url": "https://mirror.example.net/arch/bootstrap.tar.zst", "sha256": "0a"}}'
		'{"family": "arch", "mirror": "https://mirror.example.net/arch", "packages": ["base"], "bootstrap": {"release": "2026.12.01", "url": "https://mirror.example.net/arch/bootstrap.tar.zst", "sha256": "0a"}, "cachyos": {"mirror": "https://mirror.example.net/cachyos", "keyring": {"url": "https://mirror.example.net/cachyos/keyring.pkg.tar.zst", "sha256": "0a"}}}'
	)
	for i in "${manifests[@]}"; do
		manifest_there="$i"; os="$(jq -r '.family + (if .cachyos then " (cachyos)" else "" end)' <<< "$i")"; image_url="$storage/os/${os%% *}/amd64"
		for gone in "" "$storage/install/nixos/ump.nix" "$storage/install/motd.sh" "$storage/install/bashrc.sh"; do
			[ -z "$gone" ] || [ "$os" = nixos ] || continue
			echo "=== $os${gone:+, without $gone}"
			set +e; (set -e; fetch_manifest) 2>&1; echo "status $?"; set -e
		done
	done
	echo "=== debian-13, which the storage does not have"
	manifest_there=""; os=debian-13; image_url="$storage/os/$os/amd64"
	set +e; (set -e; fetch_manifest) 2>&1; echo "status $?"; set -e
	echo "=== freebsd, the manifest of its rescue image"
	manifest_there='{"system": "freebsd"}'
	set +e; (set -e; fb_fact_fetch "$storage/rescue/freebsd-15.1/amd64/manifest.json") 2>&1; echo "status $?"; set -e
}

# guard_identities: where --checked reads what a disk is, on the files that
# the kernel and udev have of an NVMe, a SATA and a virtual disk, and how it
# writes it: as the survey does (pkg/disks)
guard_identities() {
	local f d sys="$WORK/identities"
	for f in disk_fact_size disk_fact_lines disk_fact_udev disk_fact_serials disk_fact_wwids; do
		eval "$(fn "$f" | sed "s|/sys/block|$sys/block|g; s|/run/udev/data|$sys/udev|g")"
	done
	command mkdir -p "$sys/block/nvme0n1/device" "$sys/block/sda/device" "$sys/block/vda" "$sys/block/vdb" "$sys/udev"
	echo 1000215216 > "$sys/block/nvme0n1/size"; echo 259:0 > "$sys/block/nvme0n1/dev"
	printf 'S4GENA0M100001      \n' > "$sys/block/nvme0n1/device/serial"
	echo 00253881-0120-5b1e-0025-388b01234567 > "$sys/block/nvme0n1/nguid"
	echo '00 25 38 8b 01 23 45 67' > "$sys/block/nvme0n1/eui"
	echo 6e2f1a0c-8a51-4c37-9d1b-0f5a7c3e2b11 > "$sys/block/nvme0n1/uuid"
	echo eui.002538810120 5b1e0025388b01234567 | tr -d ' ' > "$sys/block/nvme0n1/wwid"
	echo 7814037168 > "$sys/block/sda/size"; echo 8:0 > "$sys/block/sda/dev"
	echo naa.5000C500A1B2C3D4 > "$sys/block/sda/device/wwid"
	printf '\000\200\000\024            ZC1A2B3C' > "$sys/block/sda/device/vpd_pg80"
	printf 'S:disk/by-id/x\nE:ID_SCSI_SERIAL=ZC1A2B3C\nE:ID_SERIAL_SHORT=5000c500a1b2c3d4\nE:ID_WWN=0x5000c500a1b2c3d4\nE:ID_WWN_WITH_EXTENSION=0x5000c500a1b2c3d4\n' > "$sys/udev/b8:0"
	echo 41943040 > "$sys/block/vda/size"; echo 254:0 > "$sys/block/vda/dev"
	printf 'a "name" | with \303\244 and $(reboot), and longer than any serial number is' > "$sys/block/vda/serial"
	echo 41943040 > "$sys/block/vdb/size"
	for d in nvme0n1 sda vda vdb sdz; do
		echo "$d: $(disk_fact_size "/dev/$d") bytes"
		disk_fact_serials "/dev/$d" | sed 's/^/  serial number /'
		disk_fact_wwids "/dev/$d" | sed 's/^/  WWID /'
	done
}

# guard_published: every published layout on machines with one disk, with
# two and with three, NVMe, SATA and both: the partitions, arrays and
# volumes. A layout that a machine cannot have is refused, as it was, and
# the reason is compared: no other one may come in its place
guard_published() {
	local l m i j k
	local -a layouts
	mapfile -t layouts < <(sed -n 's/^  \([a-z][a-z0-9-]*\):$/\1/p' "$ROOT/profiles/layouts.yaml")
	log() { :; }
	fb_fact_keys() { echo key; }; fb_fact_memory() { echo 4096; }
	one_plan() {
		machine
		for i in $m; do
			case "$i" in
			nvme*) disk "$i" 512110190592 tran=nvme "serial=S-$i" "wwid=eui.00$(( ${i//[!0-9]/} + 1))" ;;
			*) disk "$i" 4000787030016 tran=sata rota=1 "serial=S-$i" ;;
			esac
		done
		published "$l" > "$NODES.layout"
		specification "$(layout_json "$l" "$NODES.layout")"
		eval "$DISKS"; eval "$PLAN"
		for i in "${!P_DISK[@]}"; do echo "  partition ${P_INDEX[$i]} of ${P_DISK[$i]}: ${P_SIZE[$i]} ${P_FS[$i]}${P_VG[$i]:+ in ${P_VG[$i]}}${P_MD[$i]:+ of array ${P_MD[$i]}}${P_LABEL[$i]:+ called ${P_LABEL[$i]}}${P_MOUNT[$i]:+ at ${P_MOUNT[$i]}}"; done
		for j in "${!M_LEVEL[@]}"; do echo "  array ${M_DEV[$j]}: raid ${M_LEVEL[$j]} ${M_FS[$j]}${M_VG[$j]:+ in ${M_VG[$j]}}${M_MOUNT[$j]:+ at ${M_MOUNT[$j]}}"; done
		for k in "${!L_VG[@]}"; do echo "  volume ${L_DEV[$k]}: ${L_SIZE[$k]} raid ${L_RAID[$k]} ${L_FS[$k]}${L_MOUNT[$k]:+ at ${L_MOUNT[$k]}}"; done
		[ -z "$Z_POOL" ] || echo "  pool $Z_POOL: $Z_VDEV at $Z_MOUNT"
	}
	plans() { # plans: those of layout l
		local one="$WORK/published.$l.one"
		NODES="$WORK/published.$l.nodes"; CALLS="$WORK/published.$l.calls"
		for m in nvme0n1 "nvme0n1 nvme1n1" sda "sda sdb" "nvme0n1 sda" "nvme0n1 nvme1n1 sda" "sda sdb sdc"; do
			set +e; (set -e; one_plan) > "$one" 2>&1; set -e
			if grep -q '^install.sh: ' "$one"; then echo "$l on $m: refused: $(sed -n 's/^install.sh: //p' "$one" | head -n 1)"; else echo "$l on $m:"; cat "$one"; fi
		done
	}
	# (side by side: there are many)
	for l in "${layouts[@]}"; do plans > "$WORK/published.$l" 2>&1 & done
	wait
	for l in "${layouts[@]}"; do cat "$WORK/published.$l"; done
}

failed=0 n=0
JOBS="$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 2)"
NAMES=(); EXPECTED=()
run() { # run NAME EXPECTED COMMAND...: the command's output for NAME, side by side with the others'
	local name="$1"; NAMES+=("$1"); EXPECTED+=("$2"); shift 2
	while [ "$(jobs -rp | wc -l)" -ge "$JOBS" ]; do command sleep 0.1; done
	(
		CALLS="$WORK/$name.calls"; NODES="$WORK/$name.nodes"
		set +e
		# (it ends as the script does: what a refusal says, and its status)
		( trap 'the_end "$?"' EXIT; set -e; "$@" ) > "$WORK/$name.out" 2>&1
		rc=$?
		[ "$rc" = 0 ] || echo "(exit status $rc)" >> "$WORK/$name.out"
	) &
}
compare() { # compare NAME EXPECTED: its output with the case's expected
	local name="$1" expected="$2" out="$WORK/$1.out"
	n=$((n + 1))
	if [ "${UPDATE:-0}" = 1 ]; then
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
wanted_case() { [ ${#only[@]} -eq 0 ] || printf '%s\n' "${only[@]}" | grep -qxF "$1"; }
for CASE in "$CASES"/*/; do
	CASE="${CASE%/}"
	[ -f "$CASE/case" ] || continue
	wanted_case "$(basename "$CASE")" || continue
	run "$(basename "$CASE")" "$CASE/expected" run_case
done
for g in guard_ends guard_new_array guard_image guard_files guard_identities guard_published; do
	if wanted_case "$g"; then run "$g" "$CASES/$g" "$g"; fi
done
wait
for i in "${!NAMES[@]}"; do compare "${NAMES[$i]}" "${EXPECTED[$i]}"; done
[ "$n" -gt 0 ] || { echo "test-install-guards.sh: no such case: $*" >&2; exit 2; }
if [ "$failed" -gt 0 ]; then echo "$failed of $n cases failed"; exit 1; fi
echo "test-install-guards.sh: all $n cases as expected"
