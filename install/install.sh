#!/usr/bin/env bash
# UMP installer. Runs as root in the UMP rescue system, where no disk is in
# use, and puts an operating system on the machine's disks the way a
# specification says (ump install renders it from a profile): wipes the
# disks, partitions them, builds md arrays and volume groups, then puts the
# system there the way its family wants it, and leaves the machine ready to
# reboot into it. With --keep-data it replaces the old system instead and
# leaves its data: no disk is wiped or partitioned. See README.md.
#
#   image (Ubuntu)  unpacks the image and configures what depends on the
#                   machine (hostname, network, users and keys, userdata,
#                   firewall, boot loader)
#   nixos           writes the profile, what this script found on the
#                   machine and the firewall ruleset next to UMP's NixOS
#                   module (install/nixos/ump.nix on the storage), with the
#                   profile's userdata as NixOS modules, and runs
#                   nixos-install from the image's channel
#   freebsd         is not installed from here: the disks are planned and
#                   wiped as for every system, then get the boot image of
#                   the UMP FreeBSD rescue system, with its boot config
#                   and the plan (ump/cmdline, authorized_keys, plan.json
#                   on the image's partition umpboot). The firmware
#                   starts it, and the installer for FreeBSD
#                   (install/freebsd/install.sh on the storage) makes the
#                   layout, a ZFS one, and installs there
#   talos           writes Talos's own disk image to one disk, or to a
#                   mirror of two (talos.mirror), and the
#                   machine configuration to a partition STATE beside it,
#                   where Talos looks for it at its first start; no users,
#                   userdata or layout of the profile's (README.md)
#
# Usage: install.sh --spec FILE [--record DIR] [--checked] [--dry-run] [--force]
#        install.sh --spec FILE --keep-data [--root DEVICE] [--keep-root] [--format MOUNTPOINT]...
#                   (--dry-run | --plan FILE | --confirm HASH) [--record DIR]
#        install.sh --storage URL --hostname NAME [--os ubuntu-26.04] [--disks /dev/sda,/dev/sdb]
#                   [--keys FILE] [--ipv6] [--mitigations] [--timezone ZONE] [--record DIR] [--dry-run] [--force]
#
#   --spec FILE      the specification (JSON): os, hostname, timezone, storage,
#                    kernel, layout, disks, users, userdata, firewall, network
#                    (rename: false keeps the kernel's interface names;
#                    private_networks: the server's addresses in its private
#                    networks, private the first, recorded in /etc/ump/install,
#                    configured nowhere yet; uplink: the uplink's interface by
#                    MAC, its IPv4 and IPv6 and its resolvers, where the
#                    provider knows them, else what the rescue system has);
#                    for Talos the part talos, which holds the machine
#                    configuration: that file is removed at every end
#   --record DIR     copy /etc/ump/install and the SSH host keys (public) of
#                    the new system into DIR at the end (with --keep-data
#                    also the plan, keep-data.json; for Talos the record
#                    alone, which that system does not have itself)
#   --checked        write only to the machine that was looked at: the
#                    specification names every disk and says in expect what each
#                    must be (the size, serial number and WWID under each path)
#                    and the boot in which that was seen. A disk or a boot that
#                    differs ends the run before anything is written. Only with
#                    it the specification may have erase (disks that are wiped
#                    and not used) and table_guids (the GUIDs of the new
#                    partition tables)
#   --keep-data      replace the old system and keep its data: the old root is
#                    found (the file system whose /etc/fstab mounts it at /),
#                    it and a separate /boot are formatted, every other volume
#                    of the old fstab is kept and mounted where it was (a
#                    separate /var at /var.old), the EFI system partition gets
#                    the new boot loader, the rest is not touched; the layout
#                    is not applied (keep_data in the specification says the
#                    same: {root, keep_root, format, confirm})
#   --root DEVICE    the old root, where several old systems are found or none
#                    (a device, UUID=..., DEVICE:SUBVOLUME on btrfs)
#   --keep-root      do not format the root: the old system moves into
#                    /old-root-DATE on its file system (whence it cannot be
#                    started again), the new one is unpacked beside it; a
#                    separate /boot is formatted all the same
#   --format MOUNTPOINT  format this volume of the old fstab too and mount it
#                    there again, with the file system it had (ext4 for ext2
#                    and ext3; repeatable; /var: the new /var)
#   --plan FILE      keep-data: print the plan, write it to FILE as JSON and
#                    stop; nothing is written to a disk (--dry-run: the same
#                    without the file)
#   --confirm HASH   keep-data: write, if the plan is still the one with this
#                    hash (what --plan and --dry-run print); without it
#                    keep-data writes nothing
#   without --spec   the lvm-linear layout with root alone; the flags are:
#   --storage URL    base URL of the storage, which serves os/<os>/<arch>/
#                    manifest.json and rootfs.tar.zst (or UMP_STORAGE)
#   --hostname NAME  hostname of the new system
#   --os NAME        the image to install (default ubuntu-26.04)
#   --disks LIST     the disks to use, comma-separated (default: every disk; USB
#                    devices are left out)
#   --keys FILE      authorized_keys for root (default: /root/.ssh/authorized_keys)
#   --ipv6           keep IPv6 on; by default the kernel gets ipv6.disable=1
#   --mitigations    keep the CPU vulnerability mitigations; by default mitigations=off
#   --timezone ZONE  default UTC
#   --force          run outside the UMP rescue system too (it erases every disk
#                    of the machine it runs on)
#   --dry-run        print the plan and stop before touching a disk
#
# Exit status, with a layout, with --keep-data and for FreeBSD alike: 0
# done; 2 nothing was written to the disks (a refusal, or a failure before
# the first write); 1 writing had begun, and the installation failed. The
# line "==> writing begins" comes right before the first write. (For
# FreeBSD 0 says that its rescue system is on the disks: the last line is
# "==> staged: ..." instead of "==> installed: ...".)
#
# What this installer can do, for a program that reads the storage: the
# same words are in capabilities.json beside it (see README.md).
# Features: exact-disks writing-begins checked keep-plan talos talos-mirror
set -Eeuo pipefail
# the new system's files as a root shell over SSH makes them, whatever
# umask the caller has (a PXE machine's runner has 077: /etc/ump would
# be root's alone)
umask 022

log() { printf '==> %s\n' "$*"; }
# wrote: 1 from the first write on; only writing_begins sets it
wrote=0
# writing_begins: called right before the first command that changes a
# byte on a disk. Before it the disks are released only: unmounted, swap
# off, volume groups deactivated. (The variable first: a run that ends
# between the two counts as one that wrote.)
writing_begins() {
	[ "$wrote" = 0 ] || return 0
	wrote=1
	log "writing begins"
}
# the_end STATUS: the end of every run, whatever ended it. at_end names
# the function that undoes what the run has mounted, once there is one.
# The status says what became of the disks, not which command failed: a
# tar that ends with 2 after the wipe is no refusal. Where nothing was
# written the last line says so, whatever the end was
at_end=""
the_end() {
	trap '' HUP INT TERM PIPE
	trap - EXIT
	set +e
	# (a signal that comes while "IFS= read" waits leaves IFS so)
	IFS=$' \t\n'
	[ -z "$at_end" ] || "$at_end"
	[ "$1" != 0 ] || exit 0
	[ "$wrote" = 0 ] || exit 1
	echo "install.sh: nothing was written to the disks" >&2
	exit 2
}
die() {
	dying=1; echo "install.sh: $*" >&2
	[ "$wrote" = 0 ] || exit 1
	exit 2
}
# stopped SIGNAL: what a signal does. It calls the_end itself: bash runs
# the EXIT trap once, and where a signal comes in its first moment (a
# connection that is lost sends more than one) an exit would end the run
# there, with nothing undone
stopped() {
	trap '' HUP INT TERM PIPE
	dying=1; echo "install.sh: stopped by a signal ($1)" >&2
	the_end 1
}
trap 'the_end "$?"' EXIT
# (where no trap is set for a signal, bash ends by the signal itself after
# the_end, and the caller does not see the status)
trap 'stopped SIGHUP' HUP
trap 'stopped SIGINT' INT
trap 'stopped SIGTERM' TERM
trap 'the_end 1' PIPE

spec_file=""
storage="${UMP_STORAGE:-}"
hostname=""
os="ubuntu-26.04"
disks_arg=""
keys="/root/.ssh/authorized_keys"
ipv6=0
mitigations=0
timezone="UTC"
force=0
dry=0
record=""
checked=0
keep=0
keep_root_arg=""
keep_root=0
keep_format=()
plan_file=""
confirm=""
while [ $# -gt 0 ]; do
	case "$1" in
	--spec) spec_file="$2"; shift 2 ;;
	--record) record="$2"; shift 2 ;;
	--storage) storage="$2"; shift 2 ;;
	--hostname) hostname="$2"; shift 2 ;;
	--os) os="$2"; shift 2 ;;
	--disks) disks_arg="$2"; shift 2 ;;
	--keys) keys="$2"; shift 2 ;;
	--ipv6) ipv6=1; shift ;;
	--mitigations) mitigations=1; shift ;;
	--timezone) timezone="$2"; shift 2 ;;
	--force) force=1; shift ;;
	--dry-run) dry=1; shift ;;
	--checked) checked=1; shift ;;
	--keep-data) keep=1; shift ;;
	--root) keep_root_arg="$2"; shift 2 ;;
	--keep-root) keep_root=1; shift ;;
	--format) keep_format+=("$2"); shift 2 ;;
	--plan) plan_file="$2"; shift 2 ;;
	--confirm) confirm="$2"; shift 2 ;;
	-h|--help) sed -n '2,/^set -Eeuo/{/^set -Eeuo/!p;}' "$0"; exit 0 ;;
	*) echo "install.sh: unknown argument $1" >&2; exit 2 ;;
	esac
done
[ "$(id -u)" = 0 ] || { echo "install.sh: run as root" >&2; exit 2; }
case "$(uname -m)" in
x86_64) arch=amd64 ;;
aarch64) arch=arm64 ;;
*) echo "install.sh: unsupported machine $(uname -m)" >&2; exit 2 ;;
esac
if [ ! -f /etc/ump-rescue-version ] && [ "$force" = 0 ]; then
	echo "install.sh: this is not the UMP rescue system. The installer erases every disk of the machine it runs on; run it from the rescue system (ump install), or pass --force if that is what you want." >&2
	exit 2
fi
# Every command this script relies on, checked up front: the rescue system
# is minimal, and a missing tool must fail here, not halfway through the
# disks. mdadm is needed for md layouts and to stop old arrays.
for t in jq lsblk sgdisk wipefs partprobe udevadm blockdev pvcreate vgcreate lvcreate pvscan vgchange vgs swapoff mount umount mountpoint \
	mkfs.ext4 mkfs.vfat mkswap blkid zstd tar curl chroot dd sha256sum mktemp nproc awk sed grep sort head tail cut tr seq date \
	ln chmod chown mkdir rm cat basename ip sync sleep touch wc uname id tee; do
	command -v "$t" >/dev/null || { echo "install.sh: $t is missing in this rescue system; the UMP rescue image has it (images/rescue/packages.txt)" >&2; exit 2; }
done
command -v mdadm >/dev/null || echo "install.sh: warning: mdadm is missing; old md arrays cannot be stopped and md parts cannot be made" >&2

# a command that fails under set -e names its line, so that a failure is
# never silent (die says why on its own); set -E carries this into
# functions, and only the main shell speaks, not a command substitution
# whose status the caller looks at
trap 'rc=$?; [ "$rc" = 0 ] || [ -n "${dying:-}" ] || [ "$BASHPID" != "$$" ] || echo "install.sh: failed at line $LINENO (exit status $rc)" >&2' ERR
warn() { echo "install.sh: warning: $*" >&2; }
# (a function, for images/test-freebsd-plan.sh and images/test-install-guards.sh, whose disks are none)
is_block() { [ -b "$1" ]; }
TARGET=/mnt/target

# --- Talos: its disk image, with the machine configuration beside it ----

# Functions only, which images/test-talos-plan.sh runs on machines of its
# own. Talos comes as a disk image, and takes its machine configuration
# from an XFS partition STATE, which this installer makes beside the
# image's own. A Talos that finds none is open to everybody on port 50000
# (maintenance mode), and one with the wrong one is somebody else's.
# Hence: the configuration is on the disk, and read back, before the disk
# has a partition table; until then, and after every failure, the disk
# starts nothing. The configuration holds the keys of a cluster: it goes
# from file to file in memory, and into no variable, argument, message or
# record. What the machine holds comes through the tl_fact_ functions
# alone (the test has its own), which only read.
#
# As a mirror it goes on a Linux RAID 1 over two whole disks. The array's
# data begins with the disks' first byte, and its superblock is at their
# end: to the firmware each half is a disk of its own, and Talos puts the
# two together by the superblocks. There is one rule for them: at no
# moment do both disks have a superblock and one alone a partition table.
# Talos would start from the disk with the table, read the beginning of
# the array from the other one, find no partitions there, and be open to
# everybody. So a disk's superblock goes before its table, and comes after
# it, in a new mirror and in an old one.

TL=/run/ump-talos
tl=0                # 1 when Talos is installed
tl_spec_file=""     # the specification that holds the configuration: every end of the run removes it
tl_config=0         # 1 when machine_config was a text as it has to be
tl_armed=0          # 1 while a failure has to take the partition table away again
tl_network_was=""   # what the plan says about the network
tl_added=0          # 1 when the uplink was added to the configuration
tl_mirror=0         # 1 when Talos goes on two disks as a mirror
tl_dev=""           # what its image is written to: the disk, or the array
tl_size=0           # the array's size in bytes
tl_least=10000000000   # the smallest disk that Talos takes (pkg/install/talos.go has it too)
tl_room=67108864    # what it leaves free at the end of the smaller disk: a new disk of another make may have a little less
tl_links=()         # the two disks as Talos knows them
tl_uuid=""          # the array's, as 32 hexadecimal digits
tl_busy=""          # the array that tl_stop_arrays could not stop
tl_places=""        # where the disks that are erased start an old Talos from (old_talos)
# what tl_look started, and nothing else, is stopped by tl_put_back
tl_md_had=""; tl_md_new=""; tl_md_was=""; tl_lv_new=(); tl_pvs=""; tl_volumes=""
declare -A tl_users=()   # disk that stays -> Talos's user volumes on it
declare -A tl_boots=()   # disk that stays -> 1 when it has a boot partition

# tl_read FILE: takes a specification with a part talos apart: the machine
# configuration into $TL/config.yaml, the rest into spec. It leaves every
# other one to the lines that have always read it. (What jq says about a
# text that it cannot read may show a part of it: it is not passed on.)
tl_read() {
	local what t
	[ -f "$1" ] || return 0
	what="$(jq -rs 'if length == 0 then error("empty") elif any(.[]; type == "object" and has("talos")) then "talos \(length)" else "other" end' "$1" 2>/dev/null)" || what=""
	case "$what" in
	other) return 0 ;;
	"")
		# (a connection that ended in the middle: nobody can tell what it was
		# for)
		[ "$1" != /tmp/ump-install.json ] || rm -f "$1"
		die "$1 is not valid JSON"
		;;
	esac
	tl_spec_file="$1"; at_end=tl_end
	umask 077
	[ "$what" = "talos 1" ] || die "$1 is not valid JSON"
	for t in mkfs.xfs partx truncate cmp base64 timeout od; do
		command -v "$t" >/dev/null || die "$t is missing in this rescue system; Talos needs it (images/rescue/packages.txt)"
	done
	# (what a run left that was killed goes first: an array that still ran
	# would keep its name, and the files under it)
	tl_try_away || true
	umount -R -l "$TL" 2>/dev/null || true
	mkdir -p "$TL"
	mount -t tmpfs -o mode=700,size=90% ump-talos "$TL" || die "no memory for Talos's files at $TL"
	if jq -e '.talos | type == "object" and (.machine_config | type == "string")' "$1" >/dev/null 2>&1; then
		jq -j '.talos.machine_config' "$1" > "$TL/config.b64" 2>/dev/null || die "the part talos cannot be read"
		# (1398104 characters are 1 MiB. One line of base64 with its padding:
		# base64 itself takes line breaks)
		if [ "$(wc -c < "$TL/config.b64")" -le 1398104 ] && [ "$(wc -l < "$TL/config.b64")" -eq 0 ] \
			&& [ $(($(wc -c < "$TL/config.b64") % 4)) = 0 ] && LC_ALL=C grep -qE '^[A-Za-z0-9+/]+={0,2}$' "$TL/config.b64" \
			&& base64 -d < "$TL/config.b64" > "$TL/config.yaml" 2>/dev/null \
			&& [ -s "$TL/config.yaml" ] && [ "$(wc -c < "$TL/config.yaml")" -le 1048576 ]; then
			tl_config=1
		fi
		rm -f "$TL/config.b64"
	fi
	spec="$(jq -c 'if (.talos | type) == "object" then del(.talos.machine_config) else . end' "$1" 2>/dev/null)" || die "the part talos cannot be read"
}

# tl_check_spec: Talos has a part of its own in the specification, and
# nobody else does; tl says from here on which it is
tl_check_spec() {
	local bad n t
	if [ -z "$tl_spec_file" ]; then
		# (through a pipe it was read as a whole: only a file can be removed)
		! jq -e 'type == "object" and has("talos")' >/dev/null <<< "$spec" || die "the specification holds a machine configuration: give it as a file (--spec FILE)"
		case "$os" in talos*) die "Talos needs a newer ump: this one sends no machine configuration" ;; esac
		return 0
	fi
	case "$os" in talos*) ;; *) die "the specification has a part talos, and $os is not Talos" ;; esac
	bad="$(jq -r --argjson config "$tl_config" --argjson checked "$checked" '
		def name: if length <= 40 and (test("[^A-Za-z0-9_-]") | not) then . else "(a name withheld)" end;
		def address: type == "string" and length <= 45 and ((test("[^0-9.]") | not) or (contains(":") and (test("[^0-9A-Fa-f:.]") | not)));
		def title: type == "string" and length > 0 and length <= 36 and (explode | all(. >= 32 and . != 127));
		.talos as $t | "the part talos: " as $p
		| if ($t | type) != "object" then "the part talos is not an object"
		elif ($t | keys) - ["address", "erase_others", "host_route", "mirror", "network", "platform", "volume_labels"] != [] then
			"the part talos has the field \(($t | keys) - ["address", "erase_others", "host_route", "mirror", "network", "platform", "volume_labels"] | .[0] | name), which this installer does not know: publish the installer of this version of ump"
		elif $t.platform != "metal" and $t.platform != "hcloud" then $p + "platform is not metal or hcloud"
		elif $config != 1 then $p + "machine_config is not a text in base64, on one line, of 1 byte to 1 MiB"
		elif $t.network != "add" and $t.network != "keep" then $p + "network is not add or keep"
		elif $t.platform == "hcloud" and $t.network != "keep" then $p + "network is not keep, which hcloud needs"
		elif ($t.address // "") != "" and ($t.address | address | not) then $p + "address is not an IP address without a prefix"
		elif ($t.address // "") != "" and $t.network != "keep" then $p + "address is not empty, which network add needs"
		elif ($t | has("host_route")) and ($t.host_route | type) != "boolean" then $p + "host_route is not true or false"
		elif $t.host_route == true and $t.network != "add" then $p + "host_route is not false, which network keep needs"
		elif ($t | has("erase_others")) and ($t.erase_others | type) != "boolean" then $p + "erase_others is not true or false"
		elif ($t | has("mirror")) and ($t.mirror | type) != "boolean" then $p + "mirror is not true or false"
		elif ($t | has("volume_labels")) and (($t.volume_labels | type) != "array" or any($t.volume_labels[]; title | not)) then $p + "volume_labels is not a list of the names of partitions"
		elif $t.erase_others == true and $checked == 1 then "erase_others does not go with --checked: erase names the disks"
		else empty end' <<< "$spec" 2>/dev/null)" || bad="the part talos cannot be read"
	[ -z "$bad" ] || die "$bad"
	if [ "$keep" = 1 ] || jq -e '.keep_data != null and .keep_data != false' >/dev/null <<< "$spec"; then
		die "Talos keeps data by leaving the other disks alone: leave --keep-data out"
	fi
	jq -e '.layout.parts | type == "array" and length == 1 and .[0].type == "image" and .[0].size == "all" and (.[0].target | type) == "array"' >/dev/null 2>&1 <<< "$spec" \
		|| die "the layout is not Talos's: one part of the type image, with a target and the size all"
	if [ "$(sb .talos.mirror)" = true ]; then
		n="$(jq -r '.disks // [] | .[]' <<< "$spec" 2>/dev/null | wc -w | tr -d ' ')" || n=0
		[ "$n" = 2 ] || die "a mirror takes two disks, and the specification names $n"
		for t in mdadm losetup; do
			command -v "$t" >/dev/null || die "$t is missing in this rescue system; Talos needs it (images/rescue/packages.txt)"
		done
		tl_mirror=1
	fi
	tl=1
}

# tl_end: at every end of the run, whatever the status: a table that must
# not stay goes, what was started is stopped, and the configuration goes
# from memory
tl_end() {
	local x
	umount -l "$TL/efi" 2>/dev/null || true
	umount -l "$TL/state" 2>/dev/null || true
	if [ "$wrote$tl_armed" = 11 ]; then
		# (first what still starts an old one, also from a disk that is only
		# erased. Where such a disk does not take that, its table goes as well)
		old_talos_away "$tl_places" || true
		# (an array that runs would write its superblock again when it stops)
		tl_stop_arrays $chosen_disks || true
		for x in $(printf '%s\n' $old_talos_on "${disks[@]}" | awk '!seen[$0]++'); do
			# (the superblock before the table. mdadm does not take it from a disk
			# in use: then tl_zero does)
			mdadm --zero-superblock "$x" >/dev/null 2>&1 || true
			sync
			tl_zero "$x"
		done
	fi
	tl_try_away || true
	tl_put_back
	umount -R -l "$TL" 2>/dev/null || true
	rm -rf "$TL"
	[ -z "$tl_spec_file" ] || rm -f "$tl_spec_file"
}

# tl_zero DISK: the last and the first MiB, where the two partition tables
# are: a disk whose installation failed starts nothing. The last one goes
# first, because it has the superblock of a mirror too; and where that does
# not go, the first table stays (the rule of the superblock, above)
tl_zero() {
	local size ok=1
	size="$(disk_bytes "$1")" || size=""
	[ -n "$size" ] && dd if=/dev/zero of="$1" bs=1M count=1 seek=$((size - 1048576)) oflag=seek_bytes conv=notrunc,fsync status=none || ok=0
	if tl_is_half "$1"; then ok=0; else dd if=/dev/zero of="$1" bs=1M count=1 conv=notrunc,fsync status=none || ok=0; fi
	tl_reread "$1"
	if [ "$ok" = 1 ]; then
		echo "install.sh: $1 has no partition table now, and starts nothing" >&2
	else
		echo "install.sh: the partition table of $1 cannot be taken away again: it may start a Talos that is not whole; do not start the server before the disk is erased" >&2
	fi
}

# tl_lim SECONDS COMMAND...: a command that ends: nobody follows the clock
tl_lim() { timeout -k 5 "$@"; }
# tl_quiet SECONDS COMMAND...: the same without its words. (Thrown away
# here: where a call of tl_lim did that, what a signal's trap says while
# the command runs would be lost too)
tl_quiet() { timeout -k 5 "$@" >/dev/null 2>&1; }

# tl_fact_cpu: the flags of the processor
tl_fact_cpu() { awk -F ':' '/^flags/ {print $2; exit}' /proc/cpuinfo; }
# tl_fact_sector DISK: the size of its sectors
tl_fact_sector() { blockdev --getss "$1"; }
# tl_fact_free: the memory that can be had, in MB
tl_fact_free() { awk '/^MemAvailable/ {printf "%d", $2 / 1024}' /proc/meminfo; }
# tl_fact_secure_boot: 1 when the firmware checks what it starts (the
# variable's last byte; the four before it are its attributes)
tl_fact_secure_boot() {
	{ tail -c 1 /sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c 2>/dev/null || true; } | od -An -tu1 | tr -d ' \n'
}
# tl_fact_addresses MAC: the global addresses on the card, one per line;
# without a MAC those of every card
tl_fact_addresses() {
	local d
	for d in /sys/class/net/*; do
		[ -e "$d/address" ] || continue
		[ -z "$1" ] || [ "$(cat "$d/address")" = "$1" ] || continue
		ip -o addr show dev "${d##*/}" scope global 2>/dev/null | awk '{sub(/\/.*/, "", $4); print $4}'
	done
}
# tl_fact_host HOST: the addresses of a host, one per line; an IPv4
# address that stands in for an IPv6 one begins with ::ffff:
tl_fact_host() { { tl_lim 20 getent ahostsv6 "$1" 2>/dev/null || true; } | awk '!seen[$1]++ {print $1}'; }
# tl_fact_uptime: how long this system runs, in seconds
tl_fact_uptime() { local up _; read -r up _ < /proc/uptime; echo "${up%%.*}"; }
# tl_fact_links: the links that udev gives the disks, one per line: the
# disk and the link. (Of a link that two disks have /dev shows one alone)
tl_fact_links() {
	local d
	for d in $(lsblk -dnr -o PATH); do
		{ udevadm info -q symlink -n "$d" 2>/dev/null || true; } | tr ' ' '\n' | sed -n "s|^disk/|$d /dev/disk/|p"
	done
}
# tl_fact_blocks: every block device, one per line: its path and type
tl_fact_blocks() { lsblk -nr -o PATH,TYPE 2>/dev/null | sort -u; }
# tl_fact_names DEVICE [ARGUMENT...]: the names of the partitions in the
# table that the device itself holds, one per line. (With the - a partition
# is asked for a table of its own; without it partx shows its entry in the
# disk's)
tl_fact_names() { { tl_lim 20 partx "${@:2}" -g -s -o NAME - "$1" 2>/dev/null || true; } | sed 's/^ *//; s/ *$//; /^$/d'; }
# tl_fact_ends DEVICE: its first and its last MiB, in $TL/ends, a file of its
# size in memory; 1 when they cannot be read. (No file for a device of less
# than 2 MiB: nothing of Talos fits there)
tl_fact_ends() {
	local f="$TL/ends" size last
	rm -f "$f"
	size="$(disk_bytes "$1" 2>/dev/null)" || return 1
	[ "$size" -ge 2097152 ] || return 0
	last=$((size - 1048576))
	tl_quiet 20 dd if="$1" of="$f" bs=1M count=1 status=none && truncate -s "$size" "$f" \
		&& tl_quiet 20 dd if="$1" of="$f" bs=1M count=1 skip="$last" seek="$last" iflag=skip_bytes,fullblock oflag=seek_bytes conv=notrunc status=none
}
# tl_fact_old_names SECTOR: the names in $TL/ends of a GPT that Linux does
# not use any more, and Talos does: it wants no MBR in front of one, and
# where sector 1 holds something else it takes the second one, at the end
# of the device. A disk that got an MBR, or went to LVM as a whole, may
# still have that of its old system. partx goes by the MBR: it gets one
# that says GPT
tl_fact_old_names() {
	local f="$TL/ends"
	[ -e "$f" ] || return 0
	# (all zero is no table for Talos, whatever the end holds)
	[ "$(dd if="$f" bs="$1" count=1 skip=1 status=none | tr -d '\000' | wc -c)" -gt 0 ] || return 0
	{ head -c 446 /dev/zero; printf '\000\000\002\000\356\377\377\377\001\000\000\000\377\377\377\377'; head -c 48 /dev/zero; printf '\125\252'; } \
		| dd of="$f" conv=notrunc status=none
	tl_fact_names "$f" -S "$1"
}
# tl_fact_types DISK: the types of its partitions, one per line
tl_fact_types() { lsblk -nr -o PARTTYPE "$1" 2>/dev/null || true; }
# tl_fact_parts DISK [NAME]: its partitions in the order of their numbers,
# and what lies on them; or the one with a name
tl_fact_parts() {
	if [ $# -gt 1 ]; then
		lsblk -nr -o PATH,PARTLABEL "$1" | awk -v n="$2" '$2 == n && !seen++ {print $1}'
	else
		lsblk -nr -o PATH,TYPE,PARTN "$1" | awk '$2 != "disk" {print ($2 == "part" ? $3 + 0 : 1000000), $1}' | sort -n | awk '!seen[$2]++ {print $2}'
	fi
}
# tl_fact_md: the arrays that there are, one per line: the name, the
# state, the kind of its superblock, the members
tl_fact_md() {
	local d
	for d in /sys/class/block/md*; do
		[ ! -e "$d/md/array_state" ] || echo "${d##*/} $(cat "$d/md/array_state") $(cat "$d/md/metadata_version") $(ls "$d/slaves" 2>/dev/null | sed 's|!|/|g; s|^|/dev/|' | paste -sd' ' -)"
	done
}
# tl_md_state NAME STATE: an array that is there gets another state; one
# that something lies on keeps it
tl_md_state() {
	local d
	for d in "/sys/class/block/$1"/holders/*; do [ ! -e "$d" ] || return 0; done
	echo "$2" > "/sys/class/block/$1/md/array_state"
}
# tl_fact_log DEVICE...: an array of these members writes to them when it
# is started, for reading too: one with a journal or a log of its parity
# (of the bits 0x200, 0x400 and 0x800), or one whose shape was being
# changed (what mdadm kept of the place that it was at goes back); also a
# firmware RAID's. (One that does not answer may be any of these)
tl_fact_log() {
	local d said rc
	for d in "$@"; do
		rc=0; said="$(tl_lim 20 mdadm --examine "$d" 2>/dev/null)" || rc=$?
		[ "$rc" != 124 ] && [ "$rc" != 137 ] || return 0
		! grep -qE '^ *(Feature Map : 0x[0-9a-f]*[2-9a-f][0-9a-f]{2}$|RWH Policy : .*PPL|Reshape pos.n :|Migrate State : general migration)' <<< "$said" || return 0
	done
	return 1
}
# tl_fact_half DISK: the level and the metadata of the array that a disk
# itself is a member of: raid1 1.0, raid1 0.90.00
tl_fact_half() { { mdadm --examine "$1" 2>/dev/null || true; } | awk '$1 == "Version" {v = $3} $1 == "Raid" && $2 == "Level" {l = $4} END {print l, v}'; }
# tl_fact_unused DISK: nobody has it to himself: no array, no volume, and no
# file system, also none that was unmounted while a program stands in it,
# which no list shows. (mdadm opens a disk in the same way before it writes.
# For reading alone: udev looks anew at a disk that was open for writing)
tl_fact_unused() { perl -MFcntl -e 'exit !sysopen my $disk, $ARGV[0], O_RDONLY | O_EXCL' "$1" 2>/dev/null; }
# tl_fact_member DISK: what a half says about its array: the UUID, the
# state, the number of its last change, and who is there: AA is both
tl_fact_member() {
	{ mdadm --examine "$1" 2>/dev/null || true; } | awk '
		$1 == "Array" && $2 == "UUID" {gsub(/:/, "", $4); u = $4}
		$1 == "State" {s = $3} $1 == "Events" {e = $3} $1 == "Array" && $2 == "State" {a = $4}
		END {print u, s, e, a}'
}
# tl_fact_up ARRAY: which of its disks are there and whole: [UU] is both
tl_fact_up() { awk -v a="${1#/dev/}" '/^[^ ]/ {on = $1 == a} on && match($0, /\[[U_]+\]/) {print substr($0, RSTART, RLENGTH); exit}' /proc/mdstat; }
# tl_fact_field DISK: a number in the superblock that Linux 6.19 and later
# write there, the size of the array's blocks. An older Linux that finds
# it does not open the array: Talos 1.14 is one, and the rescue system
tl_fact_field() {
	dd if="$1" bs=512 count=1 skip="$(tl_super "$1")" iflag=direct,skip_bytes status=none | od -An -tu4 -j224 -N4 | tr -d ' \n'
}
# tl_super DISK: where a member's superblock is (metadata 1.0), in bytes:
# 8 KiB before the end, or a little more
tl_super() { echo $((($(disk_bytes "$1") / 512 - 16) / 8 * 8 * 512)); }

# tl_fact_started: the volumes that run, one per line, as the kernel names
# them
tl_fact_started() { cat /sys/class/block/dm-*/dm/uuid 2>/dev/null || true; }
# tl_fact_volumes DEVICES: the logical volumes on these physical ones, one
# per line, with | between: the kernel's name for it, what it is, its
# group and name. plain and thin can be started without a write to the
# disk, other cannot (RAID, a mirror, a cache, one with snapshots, one that
# pvmove was moving: LVM writes its third attribute large, and goes on with
# the move); a pool holds other volumes and no table. A thin volume starts
# what its pool lies on: hidden volumes (in brackets), which can be of any
# kind too
tl_fact_volumes() {
	tl_lim 60 lvs -a --devices "$1" --readonly --noheadings --separator '|' -o vg_uuid,lv_uuid,lv_attr,segtype,vg_name,lv_name,pool_lv,data_lv,metadata_lv 2>/dev/null | awk -F '|' '
		{
			sub(/^ */, ""); hidden = $6 ~ /^\[/; gsub(/[][]/, "")
			id = $1 $2; gsub(/-/, "", id)
			if (!(id in kind)) {
				kind[id] = $3 ~ /^V/ ? "thin" : "plain"; flat[$1, $6] = 1
				if (!hidden) order[++n] = id
			}
			name[id] = $5 "/" $6; group[id] = $1; pool[id] = $7; moved = $3 ~ /^..[A-Z]/
			if ($4 !~ /^(linear|striped)$/ || moved) flat[$1, $6] = 0
			if ($4 ~ /-pool$/) {kind[id] = "pool"; data[$1, $6] = $8; meta[$1, $6] = $9}
			else if ($3 !~ /^[-V]/ || $4 !~ /^(linear|striped|thin)$/ || moved) kind[id] = "other"
		}
		END {
			for (i = 1; i <= n; i++) {
				id = order[i]; g = group[id]; p = pool[id]
				if (kind[id] == "thin" && !(flat[g, data[g, p]] && flat[g, meta[g, p]])) kind[id] = "other"
				print "LVM-" id "|" kind[id] "|" name[id]
			}
		}'
}

# tl_rest: right before the disks are listed, waits until all of them are
# there. SSH answers seconds before some controllers show their disks: the
# one that is there by then would count as the only one, and what a later
# one holds would not be looked at. (30 s after the start, as ump itself
# waits before it asks: disksRest in internal/cli/talos.go)
tl_rest() {
	local left
	left=$((30 - $(tl_fact_uptime)))
	if [ "$left" -gt 0 ]; then
		log "the rescue system has just started, and may find more disks: waiting $left s"
		# (one at a time: a signal is heard when the command that runs has ended)
		while [ "$(tl_fact_uptime)" -lt 30 ]; do sleep 1; done
	fi
	tl_settled
}

# tl_serial DISK: its serial number, or its WWID where it has none, as ump
# server disks shows them
tl_serial() {
	local x
	x="$(fb_field SERIAL "$1")"
	! says_nothing "$x" || { x="$(disk_fact_wwid "$1")"; x="${x#*.}"; }
	says_nothing "$x" || printf '%s' "$x"
}
# tl_describe DISK: what tells it from the others, also from an equal one
tl_describe() {
	local x
	x="$(tl_serial "$1")"
	echo "$(describe_disk "$1")${x:+, serial number $x}"
}
# tl_path DISK LINKS: the path by which a person names it. The kernel gives
# /dev/sda anew at every start, and another run begins with one. Below
# /dev/disk/by-id that is the link with the serial number, which a person
# can compare, and of several the first in the alphabet; the one below
# by-path where there is none. A link that a second disk has too (two disks
# with one serial number) points to whichever came last, and
# lvm-pv-uuid-... names what lies on the disk: neither is taken. Where
# nothing is left it is the kernel's name
tl_path() {
	awk -v disk="$1" -v serial="$(tl_serial "$1" | sed 's/[^A-Za-z0-9#+.:=@_-]/_/g')" '
		{has[$2]++}
		$1 == disk && $2 ~ /^\/dev\/disk\/by-(id|path)\// && $2 !~ /\/lvm-pv-uuid-/ {link[$2]}
		END {
			best = disk; rank = 4
			for (x in link) {
				if (has[x] > 1) continue
				r = x ~ /^\/dev\/disk\/by-path/ ? 3 : serial == "" || !index(x, serial) ? 2 : 1
				if (r < rank || (r == rank && x < best)) {best = x; rank = r}
			}
			print best
		}' <<< "$2"
}

# tl_disks: the one disk that Talos takes, or the two of a mirror, and
# what must not be on the others
tl_disks() {
	local target d x p links others small=0
	local -a list=()
	# (the table's GUID goes by the disk's name in the specification)
	tl_guid=""
	others="$(sb .talos.erase_others)"
	target="$(jq -c '.layout.parts[0].target' <<< "$spec")"
	if [ "$tl_mirror" = 1 ]; then
		# (tl_check_spec counted the names, and the shell may find several
		# disks under one, /dev/sd[ab])
		[ ${#disks[@]} = 2 ] || die "a mirror takes two disks, and the specification names ${#disks[@]}: $(printf '%s\n' "${disks[@]}" | paste -sd, - | sed 's/,/, /g')"
		tl_guid="$(table_guid "${disks[0]}")"
		for d in "${disks[@]}"; do
			x="$(lsblk -dnr -o PATH "$d" | head -n 1)"
			list+=("${x:-$d}")
		done
		# (from here on both have the kernel's name, and nobody could say how
		# they were named)
		[ "${list[0]}" != "${list[1]}" ] || die "${disks[0]} and ${disks[1]} are one disk (${list[0]}): name each disk once"
		disks=("${list[@]}")
	elif [ -n "$wanted" ]; then
		[ ${#disks[@]} = 1 ] || die "Talos takes one disk, and the specification names ${#disks[@]}: $(printf '%s\n' "${disks[@]}" | paste -sd, - | sed 's/,/, /g')"
		tl_guid="$(table_guid "${disks[0]}")"
		x="$(lsblk -dnr -o PATH "${disks[0]}" | head -n 1)"
		[ -z "$x" ] || disks=("$x")
	else
		mapfile -t list < <(match_disks "$target")
		if jq -e 'index("first")' >/dev/null <<< "$target"; then
			# (every machine has a first disk: that is no answer to which one.
			# Of those that are all erased it is the first that is large enough)
			list=()
			if [ ${#disks[@]} = 1 ]; then list=("${disks[0]}")
			elif [ "$others" = true ]; then
				for d in "${disks[@]}"; do if [ "$(disk_bytes "$d" 2>/dev/null || echo 0)" -ge "$tl_least" ]; then list=("$d"); break; fi; done
				[ ${#list[@]} = 1 ] || small=1
			fi
		elif [ -z "${list[0]:-}" ]; then
			[ ${#disks[@]} -gt 1 ] || die "layout $layout_name: no disk matches $target (disks: ${disks[*]})"
			list=()
		fi
		if [ ${#list[@]} != 1 ]; then
			x=""; links="$(tl_fact_links)"
			for d in "${disks[@]}"; do
				p="$(tl_path "$d" "$links")"
				x="${x:+$x, }$p ($([ "$p" = "$d" ] || echo "now $d, ")$(tl_describe "$d"))"
			done
			[ "$small" = 0 ] || die "none of the ${#disks[@]} disks of this machine has the $((tl_least / 1000000000)) GB that Talos needs: $x"
			die "this machine has ${#disks[@]} disks, and Talos takes one: name it (--disks PATH)$([ "$others" = true ] || echo ", or erase them all (--erase-all)"): $x"
		fi
		disks=("${list[0]}")
	fi
	boot_disk="${disks[0]}"
	if [ "$others" = true ]; then
		for d in "${all_disks[@]}"; do case " ${disks[*]} " in *" $d "*) ;; *) erase+=("$d") ;; esac; done
	fi
	check_chosen
	check_left
	check_expected
	tl_machine
	[ "$tl_mirror" = 0 ] || tl_two
	tl_look
}

# tl_machine: what Talos and its disk image need
tl_machine() {
	local flags f missing="" n d
	if [ "$arch" = amd64 ]; then
		flags=" $(tl_fact_cpu) "
		for f in cx16 lahf_lm popcnt pni ssse3 sse4_1 sse4_2; do case "$flags" in *" $f "*) ;; *) missing="${missing:+$missing }$f" ;; esac; done
		[ -z "$missing" ] || die "this processor has no x86-64-v2, which Talos needs (missing: $missing)"
	else
		[ "$efi" = 1 ] || die "Talos's image for arm64 starts with UEFI only"
	fi
	if [ "$efi" = 1 ] && [ "$(tl_fact_secure_boot)" = 1 ]; then die "Secure Boot is on: Talos's image of this profile does not start with it"; fi
	for d in "${disks[@]}"; do
		n="$(tl_fact_sector "$d")"
		[ "$n" = 512 ] || die "$d has sectors of $n bytes, and Talos's disk image is made for 512"
		n="$(disk_bytes "$d")"
		[ "$n" -ge "$tl_least" ] || die "$d has $((n / 1000000000)) GB, and Talos needs $((tl_least / 1000000000))"
	done
}

# tl_two: what the two disks of a mirror need: one size, a link by which
# Talos knows each of them, and no array of the mirror's name beside them
tl_two() {
	local a b links d p dev members x
	local -a left=()
	a="$(disk_bytes "${disks[0]}")"; b="$(disk_bytes "${disks[1]}")"
	tl_size=$((a < b ? a : b))
	[ $((a + b - 2 * tl_size)) -le "$tl_room" ] \
		|| die "${disks[0]} has $a bytes and ${disks[1]} has $b: a mirror takes two disks of one size (they may differ by $((tl_room / 1048576)) MiB)"
	tl_size=$(((tl_size - tl_room) / 1048576 * 1048576))
	# (by-path names a place in the server and no disk. And the link goes into
	# a line of YAML)
	links="$({ tl_fact_links | grep -E '^[^ ]+ /dev/disk/by-id/[A-Za-z0-9#+.:=@_/-]+$'; } || true)"
	tl_links=()
	for d in "${disks[@]}"; do
		p="$(tl_path "$d" "$links")"
		[ "$p" != "$d" ] || die "$d has no path of its own below /dev/disk/by-id, by which Talos could know it again: a mirror needs one"
		tl_links+=("$p")
	done
	while IFS='|' read -r _ dev _ members; do
		# (/dev/md/boot: mdadm 4.4 does not say the name beside it any more)
		[ "${dev##*[/:]}" = boot ] || continue
		left=()
		for x in $(for p in $members; do disks_under "$p"; done | sort -u); do chosen "$x" || left+=("$x"); done
		case ${#left[@]} in
		0) ;;
		1) die "a RAID array \"boot\" is on ${left[0]}, which is left alone: Talos would take one for the other. Erase it, or take that disk out of the server" ;;
		*) die "a RAID array \"boot\" is on $(and_list "${left[@]}"), which are left alone: Talos would take one for the other. Erase them, or take those disks out of the server" ;;
		esac
	done <<< "$(disk_fact_arrays)"
}

# tl_look: an old Talos on a disk that stays. Talos finds its partitions
# by their names on every block device there is, also in a table inside a
# logical volume: beside an older one it would take that one's
# configuration, or write to its disk. So arrays and volumes are started
# for the look, as install/survey.sh does it: without a write to a disk
# that stays, hence not every kind
tl_look() {
	local dev type name on x names found old labels sector
	tl_start_arrays
	# (a group on an array is there only now)
	check_left
	tl_start_volumes
	labels="$(printf 'META\nSTATE\nEPHEMERAL\n'; jq -r '.talos.volume_labels // [] | .[]' <<< "$spec")"
	while read -r dev type; do
		case "$type" in loop|rom|"") continue ;; esac
		case "$dev" in /dev/loop*|/dev/zram*|/dev/ram*|/dev/fd[0-9]*) continue ;; esac
		on="$(disks_under "$dev")"
		! all_chosen $on || continue
		found=""; old=""; names="$(tl_fact_names "$dev")"
		if [ -z "$names" ]; then
			# (no answer is not a no. The same question once more to a copy, and
			# only what that does not show either is an old table: a disk that was
			# late has one that is in use)
			sector="$(tl_fact_sector "$dev" 2>/dev/null)" && tl_fact_ends "$dev" \
				|| die "$(tl_volume_path "$dev") cannot be read, so nobody can say whether it holds a Talos: take that disk out of the server; nothing was changed"
			names="$(tl_fact_names "$TL/ends" -S "$sector")"
			[ -n "$names" ] || { old=1; names="$(tl_fact_old_names "$sector")"; }
			rm -f "$TL/ends"
		fi
		[ -n "$names" ] || continue
		while IFS= read -r name; do
			# (where an old table has a user volume, a raw one or swap, there may
			# be anything now)
			if grep -qxF -- "$name" <<< "$labels" || { [ -n "$old" ] && [[ "$name" =~ ^[urs]-[A-Za-z0-9._-]+$ ]]; }; then
				case ", $found, " in *", $name, "*) ;; *) found="${found:+$found, }$name" ;; esac
			fi
			# (the names are what somebody wrote to that disk)
			if [[ "$name" =~ ^u-[A-Za-z0-9._-]+$ ]]; then
				for x in $on; do case ", ${tl_users[$x]:-}, " in *", $name, "*) ;; *) tl_users[$x]="${tl_users[$x]:+${tl_users[$x]}, }$name" ;; esac; done
			fi
		done <<< "$names"
		[ -n "$found" ] || continue
		x="$(tl_volume_path "$dev")"
		[ -z "$old" ] || die "$x still has an old partition table, which Linux does not use any more and Talos does ($found), so the new system may write to what lies there now. Remove that table alone ($(tl_old_table_away "$dev" "$x")), or take that disk out of the server; nothing was changed"
		die "$x holds the disk of a Talos machine ($found). Talos finds its partitions by these names anywhere, so the new system would use that disk or its configuration. Erase it, or take that disk out of the server; nothing was changed"
	done < <(tl_fact_blocks)
	tl_put_back
	for x in "${all_disks[@]}"; do
		! chosen "$x" || continue
		# (an EFI system partition, of a GPT or an MBR, or a BIOS boot one)
		! grep -qixE 'c12a7328-f81f-11d2-ba4b-00a0c93ec93b|21686148-6449-6e6f-744e-656564454649|0xef' <<< "$(tl_fact_types "$x")" || tl_boots[$x]=1
	done
}
# tl_old_table_away DEVICE NAME: the commands, for a message, that take its
# old table away and nothing else. wipefs gets no disk that a volume or an
# array is started on, and a volume or an array itself only when it is
# started
tl_old_table_away() {
	local first="vgchange -an; mdadm --stop --scan"
	if [ "$1" != "$2" ]; then first="lvchange -ay ${2#/dev/}"
	elif [[ "$1" == /dev/md* ]]; then first="mdadm --assemble --scan; vgchange -an"; fi
	echo "$first; wipefs -a -t gpt $2"
}
# tl_volume_path DEVICE: a logical volume as LVM's own tools name it
# (/dev/pve/vm-100-disk-0), every other device as it is
tl_volume_path() {
	local id kind name vg lv
	while IFS='|' read -r id kind name; do
		vg="${name%%/*}"; lv="${name#*/}"
		if [ "$1" = "/dev/mapper/${vg//-/--}-${lv//-/--}" ]; then echo "/dev/$name"; return 0; fi
	done <<< "$tl_volumes"
	echo "$1"
}

# tl_start_arrays: every array that can be put together, for reading only;
# the second call takes those that miss a disk. One that is there and does
# not run (udev found some of its disks) is started by the kernel's own
# file. One that would write all the same stays closed: a reason to
# refuse, unless its disks are erased. So is one that does not start
tl_start_arrays() {
	local name state kind members uuid arrays _
	local -a conf=()
	arrays="$(disk_fact_arrays)"
	while IFS='|' read -r uuid _ _ members; do
		tl_fact_log $members || continue
		# (one that runs already is looked at as it is)
		! tl_md_runs $members || continue
		tl_md_erased $members || tl_closed "the RAID array on $(and_list $(printf '%s\n' $members | sort))"
		echo "ARRAY <ignore> UUID=$uuid" >> "$TL/mdadm.conf"
		conf=(--config "$TL/mdadm.conf")
	done <<< "$arrays"
	while read -r name state kind members; do
		[ "$state" = inactive ] || continue
		case "$kind" in external:*) continue ;; esac
		! tl_fact_log $members || continue
		tl_md_was="$tl_md_was $name"
		tl_md_state "$name" readonly 2>/dev/null || true
	done < <(tl_fact_md)
	command -v mdadm >/dev/null || return 0
	tl_md_had=" $(tl_fact_md | awk '{print $1}' | paste -sd' ' -) "
	tl_quiet 60 mdadm --assemble --scan "${conf[@]}" --readonly || true
	tl_quiet 60 mdadm --assemble --scan "${conf[@]}" --readonly --run || true
	tl_new_arrays
	tl_settled
	# (a firmware RAID has its members in two lines: those of its volumes name
	# none, and say nothing here)
	while IFS='|' read -r _ _ _ members; do
		[ -n "$members" ] || continue
		tl_md_runs $members || tl_md_erased $members || tl_closed "the RAID array on $(and_list $(printf '%s\n' $members | sort))"
	done <<< "$arrays"
}
# tl_md_runs MEMBER...: an array runs that has one of these
tl_md_runs() { awk -v on=" $* " '$2 != "inactive" {for (i = 4; i <= NF; i++) if (index(on, " " $i " ")) found = 1} END {exit !found}' <<< "$(tl_fact_md)"; }
# tl_md_erased MEMBER...: they lie on disks that are erased, all of them
tl_md_erased() { all_chosen $(for x in "$@"; do disks_under "$x"; done); }
# tl_settled: udev is done with what the look started: before that not
# every device is there
tl_settled() { udevadm settle || die "udev does not come to rest, so nobody can say whether another disk holds a Talos; nothing was changed"; }
# tl_new_arrays: those that were not there before mdadm was called
tl_new_arrays() {
	local name _
	[ -n "$tl_md_had" ] || return 0
	while read -r name _; do
		case "$tl_md_had" in *" $name "*) ;; *) tl_md_new="$tl_md_new $name" ;; esac
	done < <(tl_fact_md)
	tl_md_had=""
}

# tl_start_volumes: every logical volume on a disk that stays. LVM is
# shown the devices of those disks alone: of a disk that is there twice
# (a copy), one of which is erased, it would take either
tl_start_volumes() {
	local id name path x kind started ro="" rc=0
	local -a thin=()
	while IFS= read -r path; do
		# (of a group that misses a disk LVM has no path)
		case "$path" in /dev/*) ;; *) continue ;; esac
		x="$(disks_under "$path")"
		all_chosen $x || tl_pvs="${tl_pvs:+$tl_pvs,}$path"
	done < <({ disk_fact_pvs | cut -d'|' -f3-; disk_fact_pv_copies | cut -d'|' -f2-; } | sort -u)
	[ -n "$tl_pvs" ] || return 0
	tl_volumes="$(tl_fact_volumes "$tl_pvs")" || rc=$?
	[ "$rc" != 124 ] && [ "$rc" != 137 ] || die "the logical volumes of this server cannot be read (lvs does not end), so nobody can say whether one holds a Talos; nothing was changed"
	started="$(tl_fact_started)"
	while IFS='|' read -r id kind name; do
		[ -n "$id" ] && [ "$kind" != pool ] || continue
		! grep -qxF -- "$id" <<< "$started" || continue
		[ "$kind" != other ] || tl_closed "the volume $name"
		tl_lv_new+=("$name")
		if [ "$kind" = thin ]; then thin+=("$name"); else ro="$ro${ro:+, }\"$name\""; fi
	done <<< "$tl_volumes"
	[ ${#tl_lv_new[@]} -gt 0 ] || return 0
	# a thin pool takes no read-only table: its volumes are set read-only as
	# soon as they are there
	tl_quiet $((60 + ${#tl_lv_new[@]})) lvchange --devices "$tl_pvs" -ay -K --config "activation { read_only_volume_list = [ ${ro:-\"\"} ] monitoring = 0 }" "${tl_lv_new[@]}" || true
	tl_settled
	for name in "${thin[@]}"; do tl_quiet 10 blockdev --setro "/dev/$name" || true; done
	started="$(tl_fact_started)"
	while IFS='|' read -r id kind name; do
		[ -n "$id" ] && [ "$kind" != pool ] || continue
		grep -qxF -- "$id" <<< "$started" || tl_closed "the volume $name"
	done <<< "$tl_volumes"
}
tl_closed() {
	die "$1 cannot be looked into without a write to its disk, so nobody can say whether it holds a Talos: erase its disks, or take them out of the server; nothing was changed"
}

# tl_put_back: what the look started is stopped again, also when a signal
# came while it was being started
tl_put_back() {
	local name
	[ ${#tl_lv_new[@]} = 0 ] || tl_quiet 60 lvchange --devices "$tl_pvs" -an "${tl_lv_new[@]}" || true
	tl_new_arrays
	for name in $tl_md_new; do tl_quiet 30 mdadm --stop "/dev/$name" || true; done
	for name in $tl_md_was; do tl_md_state "$name" inactive 2>/dev/null || true; done
	[ -z "${tl_lv_new[*]}$tl_md_new$tl_md_was" ] || udevadm settle || warn "udev does not come to rest after the look at the disks"
	tl_lv_new=(); tl_md_new=""; tl_md_was=""
}

# tl_address ADDRESS: an address as two writings of it are compared: small
# letters, and an IPv6 one with its eight numbers
tl_address() {
	printf '%s\n' "$1" | tr 'A-F' 'a-f' | awk '
		!/:/ {print; next}
		{
			n = split($0, half, "::"); a = split(half[1], left, ":"); b = n > 1 ? split(half[2], right, ":") : 0
			for (i = 1; i <= 8; i++) {
				x = i <= a ? left[i] : i > 8 - b ? right[i - 8 + b] : "0"
				sub(/^0+/, "", x); printf "%s%s", (i == 1 ? "" : ":"), (x == "" ? "0" : x)
			}
			print ""
		}'
}

# tl_network: the way out of the new system. keep: the configuration has
# it, and rests on an address that this server must have. add: the uplink,
# as today's other systems get it, in documents at the end
tl_network() {
	local want have x a4 g4 a6 g6 said="" card
	card="$(tr 'A-F' 'a-f' <<< "$mac")"
	if [ "$(s .talos.network)" = keep ]; then
		tl_network_was="as the machine configuration has it"
		[ "$(s .talos.platform)" != hcloud ] || tl_network_was="from Hetzner Cloud's metadata service"
		want="$(s .talos.address)"
		[ -n "$want" ] || return 0
		have="$({ for x in "$rescue_ip4" "$rescue_ip6"; do x="${x%%,*}"; echo "${x%%/*}"; done; tl_fact_addresses "$card"; } | awk 'NF && !seen[$0]++')"
		for x in $have; do [ "$(tl_address "$x")" != "$(tl_address "$want")" ] || return 0; done
		# (of its two kinds of addresses, those of the one that is asked for)
		x="$({ case "$want" in *:*) grep : ;; *) grep -v : ;; esac <<< "$have" || true; } | paste -sd, - | sed 's/,/, /g')"
		die "the machine configuration sets up the network for $want, and this server has ${x:-no such address}: it may not come back (--network-from-config takes the file as it is)"
	fi
	[ "$ipv6" = true ] || net6=none
	[ "$net4$net6" != nonenone ] || die "the server has no IPv4 address, and the profile's IPv6 is off (kernel.ipv6): the new system would be unreachable"
	a4=""; g4=""; a6=""; g6=""
	if [ "$net4" = static ]; then
		a4="${ip4%%,*}"; case "$ip4" in *,*) g4="${ip4#*,}" ;; esac
		[ "$(sb .talos.host_route)" != true ] || a4="${a4%%/*}/32"
		said="$a4${g4:+ over $g4}"
	elif [ "$net4" = dhcp ]; then
		said="DHCP"
	fi
	if [ "$net6" = static ]; then
		a6="${ip6%%,*}"; case "$ip6" in *,*) g6="${ip6#*,}" ;; esac
		said="${said:+$said and }$a6${g6:+ over $g6}"
	elif [ "$net6" = auto ]; then
		said="${said:+$said and }IPv6 as the router announces it"
	fi
	tl_network_was="$said on the card $card, added"; tl_added=1
	{
		# (the file may end without the end of its last line)
		[ -z "$(tail -c 1 "$TL/config.yaml" | tr -d '\n')" ] || echo
		printf -- '---\napiVersion: v1alpha1\nkind: LinkAliasConfig\nname: uplink\nselector:\n  match: mac(link.permanent_addr) == "%s"\n' "$card"
		[ "$net4" != dhcp ] || printf -- '---\napiVersion: v1alpha1\nkind: DHCPv4Config\nname: uplink\n'
		if [ "$net4" != dhcp ] || [ -n "$a6" ]; then
			printf -- '---\napiVersion: v1alpha1\nkind: LinkConfig\nname: uplink\nup: true\n'
			[ -z "$a4$a6" ] || echo "addresses:"
			for x in $a4 $a6; do echo "  - address: $x"; done
			[ -z "$g4$g6" ] || echo "routes:"
			[ -z "$g4" ] || printf '  - destination: %s/32\n  - gateway: %s\n' "$g4" "$g4"
			case "$g6" in ""|[Ff][Ee]80:*) ;; *) printf '  - destination: %s/128\n' "$g6" ;; esac
			# (2001:db8::, the subnet's router, would be a key in YAML)
			case "$g6" in "") ;; *:) printf '  - gateway: "%s"\n' "$g6" ;; *) printf '  - gateway: %s\n' "$g6" ;; esac
			# (Talos also takes the default route that a router announces.
			# That one has the metric 1024, as Talos's own without this
			# line: where it is there first, the kernel refuses the second)
			[ -z "$g6" ] || echo "    metric: 512"
		fi
	} > "$TL/added.yaml"
	cat "$TL/added.yaml" >> "$TL/config.yaml"
	rm -f "$TL/added.yaml"
}

# tl_repair: the document by which Talos looks after the mirror: without
# it Talos starts from the two disks, and takes no new one in the place of
# one that is lost. Another document of its kind can want the same disks:
# Talos's own example takes every NVMe disk that is large enough
tl_repair() {
	case "$(tl_own_array)" in
	own) return 0 ;;
	none) ;;
	*) die "the machine configuration has a RAIDArrayConfig that is not the one of this mirror: take it out, and add it after the first start" ;;
	esac
	{
		# (the file may end without the end of its last line)
		[ -z "$(tail -c 1 "$TL/config.yaml" | tr -d '\n')" ] || echo
		printf -- '---\napiVersion: v1alpha1\nkind: RAIDArrayConfig\nname: boot\nlevel: raid1\nmetadata: "1.0"\nprovisioning:\n  volumeSelector:\n'
		printf "    match: \"'%s' in disk.symlinks || '%s' in disk.symlinks\"\n" "${tl_links[@]}"
	} > "$TL/added.yaml"
	cat "$TL/added.yaml" >> "$TL/config.yaml"
	rm -f "$TL/added.yaml"
}
# tl_own_array: what the configuration says about RAID arrays: none; own,
# when it has the document of this mirror and no other (somebody fetched
# the file from the server after an earlier installation); or other. Each
# key of the document is compared with its value as one word, without
# blanks and quotes: Talos writes both in its own way, and leaves the
# metadata out where they are 1.0
tl_own_array() {
	awk -v a="'${tl_links[0]}' in disk.symlinks" -v b="'${tl_links[1]}' in disk.symlinks" '
		function word(s) { gsub(/[[:space:]"\047\\]/, "", s); return s }
		function document(   i, n) {
			for (i in said) {
				if (said[i] in want) n++
				else if (said[i] != "" && said[i] != "metadata:1.0") n = -9
			}
			if (raid) {found++; if (n == 5) own++}
			raid = keys = 0; split("", said)
		}
		BEGIN {
			want["apiVersion:v1alpha1"]; want["kind:RAIDArrayConfig"]; want["name:boot"]; want["level:raid1"]
			want["provisioning:volumeSelector:match:" word(a "||" b)]; want["provisioning:volumeSelector:match:" word(b "||" a)]
		}
		/^---([[:space:]]|$)/ {document(); next}
		{sub(/(^|[[:space:]])#.*$/, "")}
		/(^|[^A-Za-z0-9_])kind["\047]?[[:space:]]*:[[:space:]]*["\047]?RAIDArrayConfig/ {raid = 1}
		{if ($0 ~ /^[^[:space:]]/) keys++; said[keys] = said[keys] word($0)}
		END {document(); if (!found) print "none"; else print (found == 1 && own == 1) ? "own" : "other"}' "$TL/config.yaml"
}

# tl_plan: what happens to every disk, and the network
tl_plan() {
	local x say
	if [ "$tl_mirror" = 1 ]; then
		log "system disks: ${disks[0]} ($(tl_describe "${disks[0]}")) and ${disks[1]} ($(tl_describe "${disks[1]}")), both erased whole, as a mirror of $(human_size "$tl_size")"
	else
		log "system disk: $boot_disk ($(tl_describe "$boot_disk")), erased whole"
	fi
	for x in "${erase[@]}"; do log "  $x ($(tl_describe "$x")): erased, not used"; done
	for x in "${all_disks[@]}"; do
		! chosen "$x" || continue
		say="stays as it is"
		[ -z "${tl_users[$x]:-}" ] || say="$say, with the user volumes ${tl_users[$x]}, which the new Talos finds again"
		[ -z "${tl_boots[$x]:-}" ] || say="$say; it has a boot partition, and the firmware may start that system first"
		log "  $x ($(tl_describe "$x")): $say"
	done
	[ "$tl_mirror" = 0 ] || log "repair: Talos knows the two by ${tl_links[0]} and ${tl_links[1]}"
	log "network: $tl_network_was"
}

# tl_mb BYTES: millions of them, as the sizes of downloads are written
tl_mb() { echo $((($1 + 500000) / 1000000)); }

# tl_manifest: Talos's two files as the manifest names them, and that this
# machine can take them: they lie in memory one after the other
tl_manifest() {
	local platform k at size most=0 need have
	platform="$(s .talos.platform)"
	[[ "$image_version" =~ ^[0-9][0-9A-Za-z.+-]*$ ]] || die "the Talos manifest names no version"
	# (an older one waits for the other disk for ever, open to everybody)
	[ "$tl_mirror" = 0 ] || awk -F '[.+-]' '{exit !($1 * 1000000 + $2 * 1000 + $3 >= 1014005)}' <<< "$image_version" \
		|| die "Talos $image_version does not start from a mirror that has lost a disk: 1.14.5 is the first that does"
	tl_schematic="$(jq -r '.schematic // empty' <<< "$manifest")"
	[[ "$tl_schematic" =~ ^[0-9a-f]{64}$ ]] || die "the Talos manifest names no schematic"
	for k in ".platforms[\"$platform\"]" .talosctl; do
		at="$(jq -r "$k | [.url, .sha256, .size] | map(. // \"\" | tostring) | join(\"\\u001f\")" <<< "$manifest" 2>/dev/null)" || at=""
		[[ "$at" =~ ^https?://[^/@[:space:]]+/[^[:space:]]*$'\037'[0-9a-f]{64}$'\037'[1-9][0-9]*$ ]] \
			|| die "the Talos manifest names no $([ "$k" = .talosctl ] && echo talosctl || echo "image for the platform $platform") with its url, sha256 and size"
		size="${at##*$'\037'}"
		[ "$size" -le "$most" ] || most="$size"
		if [ "$k" = .talosctl ]; then tl_ctl="$at"; else tl_image="$at"; fi
	done
	need=$((most / 1048576 + 512)); have="$(tl_fact_free)"
	[ "$have" -ge "$need" ] || die "Talos's files need $need MB of free memory, and the rescue system has $have"
	tl_fetchable "${tl_ctl%%$'\037'*}"
	tl_fetchable "${tl_image%%$'\037'*}"
	log "system: Talos $image_version ($platform, $arch) from ${tl_image%%$'\037'*}"
}
# tl_fetchable URL: it can be fetched; where the two have no address of
# one kind, that is said (github.com has IPv4 only)
tl_fetchable() {
	local host found own
	host="${1#*://}"; host="${host%%/*}"
	case "$host" in
	\[*) ;;
	*)
		host="${host%%:*}"
		own="$(tl_fact_addresses "")"
		if ! grep -qE '^[0-9.]+$' <<< "$own"; then
			found="$(tl_fact_host "$host")"
			[ -z "$found" ] || grep -qv '^::ffff:' <<< "$found" || die "$host has no IPv6 address: this server needs IPv4, or a storage of your own"
		fi
		;;
	esac
	fetchable "$1"
}

# tl_fetch FILE WHAT URL SHA256: into memory, and the sum compared. (A
# server that stops sending ends the run; one that is slow does not)
tl_fetch() {
	curl -fsSL --connect-timeout 30 --speed-limit 10000 --speed-time 60 --retry 3 -o "$TL/$1" "$3" || die "$2 cannot be fetched from $3"
	[ "$(sha256sum < "$TL/$1" | cut -d' ' -f1)" = "$4" ] || die "$2 from $3 does not have the checksum of the manifest"
}

# tl_run: everything after the plan, up to the last line
tl_run() {
	local url sum size
	IFS=$'\037' read -r url sum size <<< "$tl_ctl"
	log "fetching talosctl ($(tl_mb "$size") MB) into memory"
	tl_fetch talosctl talosctl "$url" "$sum"
	log "talosctl has the checksum of the manifest"
	tl_check
	rm -f "$TL/talosctl"
	if [ "$dry" = 1 ]; then
		log "dry run: stopping here, no disk was touched"
		return 0
	fi
	IFS=$'\037' read -r url sum size <<< "$tl_image"
	log "fetching Talos's image ($(tl_mb "$size") MB) into memory"
	tl_fetch image "Talos's image" "$url" "$sum"
	log "the image has the checksum of the manifest"
	tl_prepare
	tl_write
	[ -z "$record" ] || tl_record
	log "installed: $os $image_version as $hostname on $([ "$tl_mirror" = 0 ] && echo "$boot_disk" || echo "${disks[0]} and ${disks[1]}, mirrored"); reboot to start it"
}

# tl_check: the machine configuration as Talos's own tool of this version
# judges it, the documents of the network with it
tl_check() {
	local rc=0 size warned=""
	chmod 700 "$TL/talosctl"
	HOME="$TL" TALOSCONFIG="$TL/none" timeout -k 5 60 "$TL/talosctl" validate --mode cloud --config "$TL/config.yaml" \
		> "$TL/validate.out" 2> "$TL/validate.err" < /dev/null || rc=$?
	case "$rc" in
	0) ;;
	1) die "the machine configuration is not valid for Talos $image_version: $(cat "$TL/validate.err" "$TL/validate.out" | tl_filter "$image_version"). Run talosctl validate --mode cloud --config FILE to see all of it" ;;
	124) die "talosctl did not end within a minute, so the machine configuration was not checked" ;;
	*) die "talosctl cannot check the machine configuration here (exit status $rc)" ;;
	esac
	# (a warning can repeat a value of the file)
	! grep -q . "$TL/validate.err" || warned=", with warnings (talosctl validate --mode cloud --config FILE shows them)"
	rm -f "$TL/validate.out" "$TL/validate.err"
	size=$((($(wc -c < "$TL/config.yaml") + 500) / 1000)); [ "$size" -gt 0 ] || size=1
	log "machine configuration: $size KB, valid for Talos $image_version$warned"
}

# tl_filter VERSION: what talosctl says, on standard input, as one
# sentence that holds no value of the file: only words that were known
# before, the numbers of lines, and names that look like a key or a kind
# of document
tl_filter() {
	LC_ALL=C awk -v version="$1" '
		BEGIN {
			known["issuing CA key is required for controlplane nodes (.machine.ca.key)"]
			known["issuing CA is required (.machine.ca)"]
			known["machine instructions are required"]
			known["cluster instructions are required"]
			known["static hostname is already set in v1alpha1 config"]
			known["\047auto\047 and \047hostname\047 cannot be set at the same time"]
			known[".persist should be enabled"]
			known["UnattendedInstallConfig config is incompatible with v1alpha1 config (.machine.install)"]
			known["cluster name and endpoint are required when Kubernetes is configured"]
		}
		function add(text) { if (!(text in said)) {said[text]; out = out (out == "" ? "" : "; ") text} }
		function withheld() { add("(text withheld: it may hold a secret)") }
		function kind_of(s) { return s == "v1alpha1" || (length(s) <= 40 && s ~ /^[A-Z][A-Za-z]*[0-9]?[0-9]?[A-Za-z]+$/) ? s : "(a name withheld)" }
		function key_of(s) { return length(s) <= 30 && s ~ /^[a-z][A-Za-z]+$/ ? s : "(a name withheld)" }
		# the number after the first BEFORE in s, "" where none stands there
		function number(s, before,   i) {
			i = index(s, before); if (!i) return ""
			s = substr(s, i + length(before))
			return match(s, /^[0-9]+/) && RLENGTH <= 7 ? substr(s, 1, RLENGTH) : ""
		}
		function line(n) { return n == "" ? "" : "line " n ": " }
		# the kind in APIVERSION/KIND/NAME
		function kind_in(s) { s = substr(s, index(s, "/") + 1); return kind_of(substr(s, 1, index(s, "/") - 1)) }
		# the way to the key that was read last, when nothing lies below it
		function leaf(   i, way) {
			if (!depth) return
			if (++paths > 10) return
			for (i = 1; i <= depth; i++) way = way (i == 1 ? "" : ".") way_to[i]
			keys = keys (keys == "" ? "" : ", ") way
		}
		mode == "keys" {
			match($0, /^ */); at = RLENGTH; rest = substr($0, at + 1)
			if (rest == "" || (below >= 0 && at > below)) next
			below = -1
			while (substr(rest, 1, 2) == "- ") {dash = at; at += 2; rest = substr(rest, 3); match(rest, /^ */); at += RLENGTH; rest = substr(rest, RLENGTH + 1); below = dash}
			if (!match(rest, /:( |$)/)) next
			below = -1
			name = substr(rest, 1, RSTART - 1); value = substr(rest, RSTART + 1)
			if (depth && at <= column[depth]) leaf()
			while (depth && at <= column[depth]) depth--
			way_to[++depth] = key_of(name); column[depth] = at
			# (what stands deeper than a key that has a value is that value)
			if (value !~ /^ *$/) below = at
			next
		}
		mode == "list" {
			if (substr($0, 1, 3) != "\t* ") next
			item = substr($0, 4)
			if (item ~ /: [0-9]+ errors? occurred:$/) next
			hit = 0
			for (k in known) if (index(item, k)) {add(k); hit = 1}
			if (!hit) withheld()
			next
		}
		/^WARNING: / || /^$/ || done {next}
		/^[0-9]+ errors? occurred:$/ {mode = "list"; next}
		/^error decoding document / && match($0, / \(line [0-9]+\): /) {
			# (number() has a match() of its own: it comes last)
			document = substr($0, 25, RSTART - 25); what = substr($0, RSTART + RLENGTH); n = number(substr($0, RSTART), "(line "); done = 1
			if (what == "unknown keys found during decoding:") {mode = "keys"; head = kind_in(document) ", " line(n) "unknown keys: "; below = -1}
			else if (what ~ /^".*" ".*": not registered$/) add(line(n) "a kind of document that Talos " version " does not know: " kind_of(substr(what, 2, index(substr(what, 2), "\"") - 1)))
			else if (what == "missing apiVersion") add(line(n) what)
			else if (index(what, "go-yaml load error ")) add(line(number(what, " at L")) "this is no YAML")
			else if (index(what, "yaml: construct errors: ")) add(line(number(what, "yaml: construct errors: line ")) "a value of another form than Talos wants")
			else withheld()
			next
		}
		/^expected a YAML document at line [0-9]+$/ {add(line(number($0, "at line ")) "expected a YAML document"); done = 1; next}
		/^config not found$/ {add($0); done = 1; next}
		/^decode error: yaml: / {add(line(number($0, "decode error: yaml: line ")) "this is no YAML"); done = 1; next}
		/^decode error: go-yaml load error / {add(line(number($0, " at L")) "this is no YAML"); done = 1; next}
		/^duplicate document .* is not allowed \(line [0-9]+\)$/ {
			match($0, /\(line [0-9]+\)$/)
			add(line(number(substr($0, RSTART), "(line ")) "a second document " kind_in(substr($0, 20))); done = 1; next
		}
		{withheld(); done = 1}
		END {
			if (mode == "keys") {leaf(); add(head (keys == "" ? "(a name withheld)" : keys) (paths > 10 ? " and " paths - 10 " more" : ""))}
			if (out == "") withheld()
			print out
		}'
}

# tl_prepare: everything that can fail without the disk, before the disk
# is touched: the partition table as the disk gets it, with STATE in it,
# and STATE itself with the configuration
tl_prepare() {
	local size names n first
	if [ "$tl_mirror" = 1 ]; then size="$tl_size"; else size="$(disk_bytes "$boot_disk")"; fi
	# (zstd is cut off after the first MiB)
	{ zstd -dc "$TL/image" 2>/dev/null || true; } | dd of="$TL/table" bs=1M count=1 iflag=fullblock status=none
	[ "$(wc -c < "$TL/table")" -eq 1048576 ] || die "Talos's image cannot be read"
	truncate -s "$size" "$TL/table"
	# GUIDs of its own for the disk and its partitions: the image has the
	# same on every machine, and Talos looks for its disk by them
	sgdisk -e "$TL/table" >/dev/null 2>&1 && sgdisk -n 0:0:+100M -t 0:8300 -c 0:STATE "$TL/table" >/dev/null 2>&1 && sgdisk -G "$TL/table" >/dev/null 2>&1 \
		|| die "the partition table of Talos's image takes no partition STATE on $boot_disk"
	[ -z "$tl_guid" ] || sgdisk "--disk-guid=$tl_guid" "$TL/table" >/dev/null 2>&1 || die "the partition table of $boot_disk does not take the GUID $tl_guid"
	names="$(sgdisk -p "$TL/table" 2>/dev/null | awk '$1 ~ /^[0-9]+$/ {print $2, $7, $3}')"
	for n in EFI META STATE; do
		[ "$(awk -v n="$n" '$2 == n' <<< "$names" | wc -l)" -eq 1 ] || die "Talos's image is not as this installer knows it: it has no partition $n, or two"
	done
	first="$(sort -n <<< "$names" | awk 'NR == 1 {print $1}')"
	[ "$first" -ge 2048 ] || die "Talos's image is not as this installer knows it: its first partition begins at sector $first, inside the first MiB"
	tl_state_at=$(($(awk '$2 == "STATE" {print $1}' <<< "$names") * 512))
	if [ "$tl_mirror" = 1 ]; then
		tl_efi_at=$(($(awk '$2 == "EFI" {print $1}' <<< "$names") * 512))
		tl_efi_size=$(($(awk '$2 == "EFI" {print $3 + 1}' <<< "$names") * 512 - tl_efi_at))
		# (now, and not on the disks at the end: the second table is at the end
		# of the array, and sgdisk calls that a fault of the disk)
		sgdisk -v "$TL/table" 2>/dev/null | grep 'No problems found' >/dev/null || die "the partition table for the mirror has problems"
		tl_try
	fi
	truncate -s 100M "$TL/state.img"
	mkfs.xfs --unsupported -q -f -L STATE "$TL/state.img" >/dev/null 2>&1 || die "mkfs.xfs cannot make STATE's file system"
	mkdir -p "$TL/state"
	mount -t xfs -o loop "$TL/state.img" "$TL/state" || die "STATE's file system cannot be mounted"
	cat "$TL/config.yaml" > "$TL/state/config.yaml"
	umount "$TL/state" || die "STATE's file system cannot be unmounted"
}

# tl_make NAME UUID KIB DEVICE DEVICE: a new mirror, and what mdadm says.
# (clean from the beginning: every byte that Talos reads before it writes
# there goes through the array. In the free space old data stays, which
# differs between the disks, and no file system reads it)
tl_make() {
	mdadm --create "/dev/md/$1" "--name=$1" --homehost=talos "--uuid=${2:0:8}:${2:8:8}:${2:16:8}:${2:24:8}" --level=1 --raid-devices=2 --metadata=1.0 \
		--bitmap=internal --assume-clean "--size=$3" --run "$4" "$5" 2>&1 < /dev/null
}
# tl_random: a UUID, as 32 hexadecimal digits
tl_random() { tr -d '\n-' < /proc/sys/kernel/random/uuid; }
# tl_try: a small mirror in memory: a rescue system that cannot make one,
# or makes one that Talos cannot open, is found out before two disks are
# erased
tl_try() {
	local f said x
	local -a on=()
	for f in try1 try2; do
		truncate -s 16777216 "$TL/$f"
		said="$(losetup -f --show "$TL/$f" 2>&1)" || die "this rescue system cannot make a mirror: $(tail -n 1 <<< "$said")"
		on+=("$said")
	done
	said="$(tl_make ump-try "$(tl_random)" 8192 "${on[@]}")" || die "this rescue system cannot make a mirror: $(tail -n 1 <<< "$said")"
	tl_try_away stop || die "this rescue system cannot make a mirror: the one that it made in memory does not stop"
	for x in "${on[@]}"; do tl_openable "$x"; done
	tl_try_away || die "a loop device of the mirror in memory cannot be given back"
}
# tl_try_away [stop]: the mirror in memory is stopped, and its loop
# devices go. By what the kernel has: a signal may have come before
# anybody knew the names
tl_try_away() {
	local f x a rc=0
	for f in try1 try2; do
		[ -e "$TL/$f" ] || continue
		for x in $(losetup -n -O NAME -j "$TL/$f" 2>/dev/null); do
			for a in $(awk -v x=" ${x#/dev/}[" '/^md/ && index($0, x) {print $1}' /proc/mdstat); do mdadm --stop "/dev/$a" >/dev/null 2>&1 || rc=1; done
			[ $# -gt 0 ] || losetup -d "$x" 2>/dev/null || rc=1
		done
	done
	return "$rc"
}
# tl_openable MEMBER: Linux of every Talos can open the array
tl_openable() {
	[ "$(tl_fact_field "$1")" = 0 ] || die "this rescue system makes arrays that Talos 1.14 cannot open: start the UMP rescue system of this version of ump"
}

# tl_write: the disk. Its old system loses what starts it first, the
# partition table that starts the new one comes last, and in between
# neither firmware finds anything to start: the first table is not there,
# and the second, which UEFI would take for it, is written only when the
# configuration has been read back. (That of a mirror is at the end of the
# array, where no firmware looks)
tl_write() {
	local size last x old
	release_disks
	check_expected
	old="$(tl_old_mirrors)"
	# (while every array runs: of one over partitions nothing else may show
	# that a Talos is in it)
	tl_places="$(old_talos)"
	tl_stop_old "$old"
	tl_armed=1
	writing_begins
	old_talos_away "$tl_places" || die "$(and_list $old_talos_on) cannot be erased"
	# (udev starts an old mirror again whose disks were written to)
	[ -z "$old" ] || tl_stop_arrays $old || die "the array $tl_busy cannot be stopped"
	tl_halves "$old"
	stop_arrays
	for x in "${disks[@]}" "${erase[@]}"; do tl_wipe "$x"; done
	tl_dev="$boot_disk"
	[ "$tl_mirror" = 0 ] || tl_array
	size="$(disk_bytes "$tl_dev")"; last=$((size - 1048576))
	zstd -dc "$TL/image" | { dd of=/dev/null bs=1M count=1 iflag=fullblock status=none; dd of="$tl_dev" bs=4M seek=1048576 oflag=seek_bytes iflag=fullblock conv=notrunc,fsync status=none; } \
		|| die "Talos's image cannot be written to $tl_dev"
	rm -f "$TL/image"
	dd if="$TL/state.img" of="$tl_dev" bs=1M seek="$tl_state_at" oflag=seek_bytes conv=notrunc,fsync status=none || die "STATE cannot be written to $tl_dev"
	if [ "$tl_mirror" = 1 ]; then
		blockdev --flushbufs "$tl_dev"
		tl_loader
		tl_second "$last"
		tl_apart
		log "the image and the machine configuration are written, and the configuration reads back the same from both disks; the partition tables come last"
		tl_ends
		tl_whole "$last"
	else
		tl_reads_back "$tl_dev"
		log "the image and the machine configuration are written, and the configuration reads back the same; the partition table comes last"
		tl_second "$last"
		tl_first "$tl_dev"
		# (not grep -q: it leaves at the first match, and an sgdisk that still
		# writes would then count as one that failed)
		sgdisk -v "$tl_dev" 2>/dev/null | grep 'No problems found' >/dev/null || die "the partition table of $tl_dev has problems (sgdisk -v $tl_dev)"
	fi
	sync
	tl_armed=0
}
# tl_reads_back DISK: STATE, from the disk itself, past the kernel's
# memory of it
tl_reads_back() {
	blockdev --flushbufs "$1"
	dd if="$1" bs=1M count=100 skip="$tl_state_at" iflag=direct,skip_bytes,fullblock status=none | cmp -s - "$TL/state.img" \
		|| die "the machine configuration does not read back the same from $1"
}
# tl_second PLACE: the second table, onto the last MiB of the disk or the
# array
tl_second() {
	dd if="$TL/table" of="$tl_dev" bs=1M count=1 skip="$1" seek="$1" iflag=skip_bytes,fullblock oflag=seek_bytes conv=notrunc,fsync status=none || die "the second partition table cannot be written to $tl_dev"
}
# tl_first DISK: the table that starts it, and the configuration read
# through it. (nouuid: the file system on the other half has the same one)
tl_first() {
	local part
	dd if="$TL/table" of="$1" bs=1M count=1 iflag=fullblock conv=notrunc,fsync status=none || die "the partition table cannot be written to $1"
	tl_reread "$1"
	part="$(tl_fact_parts "$1" STATE)"
	[ -n "$part" ] || die "the partition STATE of $1 did not appear"
	mount -t xfs -o "ro,norecovery$([ "$tl_mirror" = 0 ] || echo ,nouuid),nodev,nosuid,noexec" "$part" "$TL/state" || die "STATE cannot be read from $part"
	cmp -s "$TL/config.yaml" "$TL/state/config.yaml" || die "the machine configuration does not read back the same from $part"
	umount "$TL/state" || die "$part cannot be unmounted"
}

# tl_array: the mirror over the two disks, which nothing starts from yet
tl_array() {
	local x said
	# (the array does not reach the end of the disks: what an old one has
	# there would stay)
	for x in "${disks[@]}"; do
		dd if=/dev/zero of="$x" bs=1M count=1 seek=$(($(disk_bytes "$x") - 1048576)) oflag=seek_bytes conv=notrunc,fsync status=none || die "$x cannot be erased"
	done
	# the GUID that the disk's table gets, where a program gave one: by that
	# it knows the disks again after a run that was killed here
	tl_uuid="$(tr -d '-' <<< "${tl_guid,,}")"
	[ -n "$tl_uuid" ] || tl_uuid="$(tl_random)"
	said="$(tl_make boot "$tl_uuid" $((tl_size / 1024)) "${disks[@]}")" || die "the mirror on $(and_list "${disks[@]}") cannot be made: $(tail -n 1 <<< "$said")"
	udevadm settle || true
	tl_dev="$(readlink -f /dev/md/boot)" && is_block "$tl_dev" || die "the mirror on $(and_list "${disks[@]}") did not appear"
	[ "$(disk_bytes "$tl_dev")" = "$tl_size" ] || die "the mirror has $(disk_bytes "$tl_dev") bytes, not $tl_size"
	for x in "${disks[@]}"; do tl_openable "$x"; done
	tl_both
}
# tl_both: the array has both disks, and no copy between them runs
tl_both() {
	local up
	up="$(tl_fact_up "$tl_dev")"
	[ "$up" = "[UU]" ] || die "the mirror on $(and_list "${disks[@]}") has lost a disk (/proc/mdstat: ${up:-no such array})"
}
# tl_loader: the two files that systemd-boot writes at a start, to the EFI
# partition of the disk that it was started from, and so to one half alone:
# the seed of the random numbers is written anew at each start. They are
# made here as Talos 1.15 makes them on its own mirrors (espmirror.go): a
# seed of zeros counts for nothing, and the boot loader leaves a file alone
# that is read-only
tl_loader() {
	local f i
	mkdir -p "$TL/efi"
	mount -t vfat -o "loop,offset=$tl_efi_at,sizelimit=$tl_efi_size,nodev,nosuid,noexec" "$tl_dev" "$TL/efi" || die "the EFI partition of Talos's image cannot be mounted from $tl_dev"
	mkdir -p "$TL/efi/loader"
	for f in random-seed:/dev/zero boot-secret-mixin:/dev/urandom; do
		if [ "$({ wc -c < "$TL/efi/loader/${f%%:*}"; } 2>/dev/null | tr -d ' ')" != 32 ]; then
			dd if="${f#*:}" of="$TL/efi/loader/${f%%:*}" bs=32 count=1 conv=fsync status=none || die "the EFI partition of Talos's image does not take the file loader/${f%%:*}"
		fi
		chmod a-w "$TL/efi/loader/${f%%:*}"
	done
	umount "$TL/efi" || die "the EFI partition of Talos's image cannot be unmounted"
	# (its loop device goes when the last one who looks at it is done)
	for i in 1 2 3 4 5; do
		udevadm settle || true
		[ -n "$(losetup -n -O NAME -j "$tl_dev" 2>/dev/null)" ] || break
		[ "$i" != 5 ] || die "a loop device still holds $tl_dev"
		sleep 1
	done
	blockdev --flushbufs "$tl_dev"
}
# tl_apart: the array is stopped, and each half looked at by itself. md
# goes on without a word when a disk does not take what is written: both
# disks are there, and one has a hole. It keeps the place in a list
tl_apart() {
	local x
	mdadm --wait-clean "$tl_dev" >/dev/null 2>&1 || die "the mirror $tl_dev does not come to rest"
	tl_both
	tl_stop_arrays "${disks[@]}" || die "the mirror $tl_dev cannot be stopped"
	for x in "${disks[@]}"; do
		tl_reads_back "$x"
		mdadm --examine-badblocks "$x" 2>/dev/null | grep 'list is empty' >/dev/null || die "$x did not take all that was written to it (mdadm --examine-badblocks $x)"
	done
}
# tl_ends: the first tables, one half after the other, with the array
# stopped: through the array both would get theirs at once, or one alone
# where the power goes. The second disk is without its superblock until
# both have a table (the rule of the superblock, above). Ended in between,
# Talos starts from one disk, with its configuration
tl_ends() {
	local b="${disks[1]}" at
	at="$(tl_super "$b")"
	dd if="$b" of="$TL/super" bs=4096 count=2 skip="$at" iflag=direct,skip_bytes,fullblock status=none && [ "$(wc -c < "$TL/super")" -eq 8192 ] || die "the superblock of $b cannot be read"
	tl_no_half "$b" || die "the superblock of $b cannot be taken away"
	tl_first "${disks[0]}"
	tl_first "$b"
	dd if="$TL/super" of="$b" bs=4096 seek="$at" oflag=seek_bytes conv=notrunc,fsync status=none || die "the superblock of $b cannot be written back"
}
# tl_whole PLACE: what is on the disks at the end, read from each of them:
# both tables, the second at that place, and two superblocks that agree
tl_whole() {
	local x said
	local -a says=()
	for x in "${disks[@]}"; do
		dd if="$x" bs=1M count=1 iflag=direct,fullblock status=none | cmp -s - <(head -c 1048576 "$TL/table") \
			&& dd if="$x" bs=1M count=1 skip="$1" iflag=direct,skip_bytes,fullblock status=none | cmp -s - <(tail -c 1048576 "$TL/table") \
			|| die "the partition tables do not read back the same from $x"
		said="$(tl_fact_member "$x")"
		[[ "$said" =~ ^"$tl_uuid clean "[0-9]+" AA"$ ]] || die "$x is no whole half of the mirror (mdadm --examine $x): $said"
		says+=("$said")
	done
	[ "${says[0]}" = "${says[1]}" ] || die "the two halves of the mirror are not in step: ${says[0]}, and ${says[1]}"
}

# tl_old_mirrors: the mirrors over whole chosen disks whose data begins
# where the disks begin, as a Talos has them: the disks, one array per
# line. By their superblocks, whether they run or not: the rescue system
# cannot start one that Talos 1.15 made
tl_old_mirrors() {
	local members x
	while IFS='|' read -r _ _ _ members; do
		all_chosen $members || continue
		for x in $members; do tl_is_half "$x" || continue 2; done
		echo "$members"
	done <<< "$(disk_fact_arrays)"
}
# tl_is_half DISK: it has the superblock of such a mirror
tl_is_half() { case "$(tl_fact_half "$1")" in "raid1 1.0"|"raid1 0.90"*) return 0 ;; esac; return 1; }
# tl_no_half DISK: its superblock goes, and is gone from the disk itself:
# mdadm ends with 0 also where the disk did not take the write
tl_no_half() {
	mdadm --zero-superblock "$1" >/dev/null 2>&1 && sync && ! tl_is_half "$1"
}
# tl_stop_old MIRRORS: nothing writes to the disks behind the installer's
# back: the old mirrors are stopped, and for a new one every array on the
# chosen disks. Before the first write: an array in use ends the run, and
# the old system still starts. So does a disk in use: mdadm takes no
# superblock from it and makes no array of it, and half a mirror can be in
# use while its array does not run
tl_stop_old() {
	local members x i
	tl_busy=""
	if [ "$tl_mirror" = 1 ]; then
		tl_stop_arrays $chosen_disks || true
	else
		while read -r members; do [ -z "$members" ] || tl_stop_arrays $members || break; done <<< "$1"
	fi
	[ -z "$tl_busy" ] || die "the array $tl_busy is in use (a shell or a program in one of its directories?): leave it, or start the rescue system again"
	members="$1"
	[ "$tl_mirror" = 0 ] || members="$members ${disks[*]}"
	for x in $(printf '%s\n' $members | sort -u); do
		command -v perl >/dev/null || die "perl is missing in this rescue system; Talos needs it (images/rescue/packages.txt)"
		# (udev's mdadm may have it for a moment)
		for i in 1 2 3 4; do
			! tl_fact_unused "$x" || continue 2
			[ "$i" = 4 ] || { udevadm settle || true; sleep 1; }
		done
		die "$x is in use (a shell or a program in one of its directories?): leave it, or start the rescue system again"
	done
}
# tl_stop_arrays DISK...: what runs on these alone is stopped, the upper of
# two before the lower; 1 when one is still there, which tl_busy names.
# (udev may look into one for a moment)
tl_stop_arrays() {
	local a x on i
	for i in 1 2 3 4; do
		tl_busy=""
		for a in $(disk_fact_running); do
			on="$(disks_under "$a")"
			[ -n "$on" ] || continue
			for x in $on; do case " $* " in *" $x "*) ;; *) continue 2 ;; esac; done
			mdadm --stop "$a" >/dev/null 2>&1 || tl_busy="$a"
		done
		[ -n "$tl_busy" ] || return 0
		[ "$i" = 4 ] || { udevadm settle || true; sleep 1; }
	done
	return 1
}
# tl_halves MIRRORS: the old mirrors go disk by disk, and of each disk the
# superblock before the table, whatever Talos goes on: nothing starts from
# either disk by then (old_talos_away), and the order is there for the rule
# above. (stop_arrays knows only an array that runs, and takes no
# superblock.) Then the beginnings of the partitions, as tl_wipe has them:
# without a table the kernel shows none
tl_halves() {
	local members d at x
	while read -r members; do
		for d in $members; do
			at="$({ sgdisk -p "$d" 2>/dev/null || true; } | awk -v b="$(tl_fact_sector "$d")" '$1 ~ /^[0-9]+$/ {printf "%d\n", $2 * b}')"
			tl_no_half "$d" || die "the superblock of the old mirror on $d cannot be erased"
			dd if=/dev/zero of="$d" bs=1M count=1 conv=notrunc,fsync status=none || die "$d cannot be erased"
			sync
			# (one at the end that is smaller has no room for all of it)
			for x in $at; do dd if=/dev/zero of="$d" bs=1M count=1 seek="$x" oflag=seek_bytes conv=notrunc,fsync status=none 2>/dev/null || true; done
			tl_reread "$d"
		done
	done <<< "$1"
}
# tl_wipe DISK: its partitions one after the other, each on the disk
# before the next: in every table of Talos, what starts it stands before
# its configuration. The signatures are not enough: UEFI starts from a
# FAT that has lost them, and an older Talos whose EFI was still good and
# whose STATE was not would be open to everybody
tl_wipe() {
	local p
	for p in $(tl_fact_parts "$1"); do
		wipefs -af "$p" >/dev/null 2>&1 || true
		# (one that is smaller has no room for all of it)
		dd if=/dev/zero of="$p" bs=1M count=1 conv=notrunc,fsync status=none 2>/dev/null || true
		sync
	done
	sgdisk --zap-all "$1" >/dev/null 2>&1 || true
	wipefs -af "$1" >/dev/null || die "$1 cannot be erased"
	dd if=/dev/zero of="$1" bs=1M count=1 conv=notrunc,fsync status=none || die "$1 cannot be erased"
	sync
	tl_reread "$1"
}
# tl_reread DISK: the kernel reads the table anew. (partprobe would call
# the image's first blocks a fault)
tl_reread() {
	local i
	blockdev --flushbufs "$1" 2>/dev/null || true
	for i in 1 2 3 4 5; do
		udevadm settle || true
		if blockdev --rereadpt "$1" 2>/dev/null; then udevadm settle || true; return 0; fi
		sleep 1
	done
	partx -u "$1" 2>/dev/null || true
	udevadm settle || true
}

# tl_record: what the caller reads. A new Talos can be asked for nothing
# of it, and has no host key
tl_record() {
	(umask 022; mkdir -p "$record")
	rm -f "$record/install" "$record/keep-data.json" "$record"/ssh_host_*_key.pub
	{
		printf 'os=%s\nimage_version=%s\ninstalled=%s\nprofile=%s\nlayout=%s\ndisks=%s\nboot_disk=%s\nhostname=%s\n' \
			"$os" "$image_version" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$profile_name" "$layout_name" "$(printf '%s\n' "${disks[@]}" | paste -sd, -)" "$boot_disk" "$hostname"
		printf 'talos_platform=%s\ntalos_schematic=%s\n' "$(s .talos.platform)" "$tl_schematic"
		[ "$tl_mirror" = 0 ] || printf 'talos_mirror=%s\n' "$tl_uuid"
		[ "$tl_added" = 0 ] || printf 'interfaces=uplink=%s\nuplink=uplink\n' "$(tr 'A-F' 'a-f' <<< "$mac")"
	} > "$record/install"
	chmod 644 "$record/install"
	log "record: $record"
}

# --- the specification -------------------------------------------------

if [ -n "$spec_file" ]; then
	# (Talos's holds the machine configuration: no variable gets that)
	tl_read "$spec_file"
	if [ -z "$tl_spec_file" ]; then
		spec="$(cat "$spec_file")" || die "cannot read $spec_file"
		jq -e . >/dev/null <<< "$spec" || die "$spec_file is not valid JSON"
	fi
else
	[ -n "$storage" ] || { echo "install.sh: --storage URL is required" >&2; exit 2; }
	[ -n "$hostname" ] || { echo "install.sh: --hostname NAME is required" >&2; exit 2; }
	[ -f "$keys" ] || die "$keys does not exist; the new system would have no way in"
	spec="$(jq -n --arg os "$os" --arg hostname "$hostname" --arg timezone "$timezone" --arg storage "${storage%/}" \
		--argjson mitigations "$([ "$mitigations" = 1 ] && echo true || echo false)" --argjson ipv6 "$([ "$ipv6" = 1 ] && echo true || echo false)" \
		--arg disks "$disks_arg" --rawfile keys "$keys" '{
		os: $os, hostname: $hostname, timezone: $timezone, storage: $storage,
		kernel: {mitigations: $mitigations, ipv6: $ipv6, extra: ""},
		layout: {name: "lvm-linear", parts: [
			{type: "slice", target: ["first"], size: "1M", filesystem: "bios"},
			{type: "slice", target: ["first"], size: "512M", filesystem: "efi", mountpoint: "/boot/efi"},
			{type: "slice", target: ["first"], size: "1G", filesystem: "ext4", mountpoint: "/boot"},
			{type: "slice", target: [".*"], size: "rest", filesystem: "lvm", vg: "vg0"},
			{type: "lvm", vg: "vg0", name: "root", size: "rest", filesystem: "ext4", mountpoint: "/"}]},
		disks: ($disks | if . == "" then [] else split(",") end),
		users: [{name: "root", shell: "/bin/bash", groups: [], sudo: false, keys: ($keys | split("\n") | map(select(test("^[a-z]"))))}],
		userdata: [], firewall: {policy: "accept", allow: []},
		profile: {name: "command line"}}')"
fi
s() { jq -r "$1 // empty" <<< "$spec"; }           # a string, empty when absent
sb() { jq -r "$1 // false" <<< "$spec"; }           # a boolean
os="$(s .os)"; hostname="$(s .hostname)"; timezone="$(s .timezone)"; storage="$(s .storage)"
[ -n "$os" ] && [ -n "$hostname" ] && [ -n "$storage" ] || die "the specification needs os, hostname and storage"
tl_check_spec
[ -n "$timezone" ] || timezone=UTC
storage="${storage%/}"
mitigations="$(sb .kernel.mitigations)"; ipv6="$(sb .kernel.ipv6)"; kernel_extra="$(s .kernel.extra)"
layout_name="$(s .layout.name)"; [ -n "$layout_name" ] || layout_name="inline"
# keep-data: the flags, or keep_data of the specification, which the flags
# add to; the layout is not applied then, and need not be there
if jq -e '.keep_data != null and .keep_data != false' >/dev/null <<< "$spec"; then
	keep=1
	jq -e '.keep_data | type == "object"' >/dev/null <<< "$spec" || { echo "install.sh: keep_data of the specification is an object (root, keep_root, format, confirm)" >&2; exit 2; }
	[ -n "$keep_root_arg" ] || keep_root_arg="$(s .keep_data.root)"
	[ "$(sb .keep_data.keep_root)" != true ] || keep_root=1
	while IFS= read -r x; do [ -z "$x" ] || keep_format+=("$x"); done < <(jq -r '.keep_data.format // [] | .[]' <<< "$spec")
	[ -n "$confirm" ] || confirm="$(s .keep_data.confirm)"
fi
if [ "$keep" = 1 ]; then
	[ "$checked" = 0 ] || { echo "install.sh: --checked belongs to a layout: keep-data writes what --confirm confirms" >&2; exit 2; }
	layout_name="keep-data"
	[ -z "$(jq -r '.disks // [] | .[]' <<< "$spec")" ] || { echo "install.sh: keep-data takes no disks: it finds the old system and wipes none" >&2; exit 2; }
	# (a plan file from before is no plan of this run)
	[ -z "$plan_file" ] || { dry=1; rm -f "$plan_file"; }
	[ "$dry" = 1 ] || [[ "$confirm" =~ ^[0-9a-f]{64}$ ]] || { echo "install.sh: keep-data writes only what was confirmed: --dry-run or --plan FILE shows the plan and its hash, --confirm HASH installs it" >&2; exit 2; }
	for t in mdadm btrfs cryptsetup lvs dumpe2fs stat du df timeout base64 readlink od; do
		command -v "$t" >/dev/null || { echo "install.sh: $t is missing in this rescue system; keep-data needs it (images/rescue/packages.txt)" >&2; exit 2; }
	done
elif [ -n "$keep_root_arg$plan_file$confirm" ] || [ "$keep_root" = 1 ] || [ ${#keep_format[@]} -gt 0 ]; then
	echo "install.sh: --root, --keep-root, --format, --plan and --confirm belong to --keep-data" >&2; exit 2
fi
[ "$keep" = 1 ] || jq -e '.layout.parts | length > 0' >/dev/null <<< "$spec" || die "the layout has no parts"
# a layout with a zfs part is FreeBSD's (fb): root on a ZFS pool, which
# the installer for FreeBSD makes in the UMP FreeBSD rescue system; this
# run plans it and puts that system on the disks
fb=0
if [ "$keep" = 0 ] && jq -e '[.layout.parts[] | select(.type == "zfs")] | length > 0' >/dev/null <<< "$spec"; then fb=1; fi
[ "$tl" = 1 ] || jq -e '.users | length > 0' >/dev/null <<< "$spec" || die "the specification names no users"
profile_name="$(s .profile.name)"
# the private networks, in order; a specification from before several
# networks has the one, private
privates="$(jq -c '.network.private_networks // [.network.private | select(. != null)]' <<< "$spec")"
private_list="$(jq -r 'map("\(.network):\(.address)") | join(",")' <<< "$privates")"
private_network="$(jq -r '.[0].network // empty' <<< "$privates")"; private_address="$(jq -r '.[0].address // empty' <<< "$privates")"
image_url="$storage/os/$os/$arch"
efi=0; [ -d /sys/firmware/efi ] && efi=1

# kho=off: the kernel's kexec handover (on by default in Ubuntu's kernel)
# reserves a scratch area of up to half the memory of a small machine for
# live updates of hypervisors, and that reservation starved the kexec
# into the rescue system on a 1 GB machine
kernel_cmdline="kho=off"
[ "$mitigations" = true ] || kernel_cmdline="$kernel_cmdline mitigations=off"
[ "$ipv6" = true ] || kernel_cmdline="$kernel_cmdline ipv6.disable=1"
[ -n "$kernel_extra" ] && kernel_cmdline="$kernel_cmdline $kernel_extra"

# --- the network: the uplink, and the files that configure it ----------

# Functions only, which images/test-network.sh runs on machines of its
# own. The uplink is the interface with the MAC mac and the name uplink;
# net4 is static, dhcp or none, ip4 ADDRESS/PREFIX[,GATEWAY] when static;
# net6 static, auto (router advertisements) or none, ip6 likewise; dns
# the resolvers, empty when they come from DHCP, and dns_source says
# whence: public (1.1.1.1 and 8.8.8.8, ump's default), spec or dhcp;
# client_id is mac when DHCP identifies the machine by its MAC, and
# lease_dns no when the uplink takes its address from a DHCP lease but
# not the lease's resolvers (the specification lists its own). The
# interfaces are IF_MAC, IF_NAME and IF_KIND; uplink_spec is the
# specification's uplink, empty without one.

# net_from_spec JSON: the uplink of the specification (network.uplink,
# which the provider gives where it knows the machine's network, as for
# a PXE machine); without a mac there, mac stays as it is
net_from_spec() {
	local m gw
	m="$(jq -r '.mac // empty' <<< "$1" | tr 'A-F-' 'a-f:')"
	if [ -n "$m" ]; then
		[[ "$m" =~ ^([0-9a-f]{2}:){5}[0-9a-f]{2}$ ]] || die "network.uplink.mac: $m is not a MAC address"
		mac="$m"
	fi
	net4="$(jq -r '.ipv4.mode // "" | if . == "" then "none" else . end' <<< "$1")"
	net6="$(jq -r '.ipv6.mode // "" | if . == "" then "none" else . end' <<< "$1")"
	ip4=""; ip6=""
	case "$net4" in
	static)
		ip4="$(jq -r '.ipv4.address // empty' <<< "$1")"; gw="$(jq -r '.ipv4.gateway // empty' <<< "$1")"
		case "$ip4" in */*) ;; *) die "network.uplink.ipv4: a static address is ADDRESS/PREFIX, not \"$ip4\"" ;; esac
		ip4="$ip4${gw:+,$gw}" ;;
	dhcp|none) ;;
	*) die "network.uplink.ipv4: mode $net4 is not static, dhcp or none" ;;
	esac
	case "$net6" in
	static)
		ip6="$(jq -r '.ipv6.address // empty' <<< "$1")"; gw="$(jq -r '.ipv6.gateway // empty' <<< "$1")"
		case "$ip6" in */*) ;; *) die "network.uplink.ipv6: a static address is ADDRESS/PREFIX, not \"$ip6\"" ;; esac
		ip6="$ip6${gw:+,$gw}" ;;
	auto|none) ;;
	*) die "network.uplink.ipv6: mode $net6 is not static, auto or none" ;;
	esac
	if [ "$net6" != none ] && [ "$ipv6" != true ]; then
		warn "network.uplink.ipv6 is $net6, and the kernel's IPv6 is off (kernel.ipv6): no IPv6"
		net6=none; ip6=""
	fi
	[ "$net4$net6" != nonenone ] || die "network.uplink has neither IPv4 nor IPv6; the new system would be unreachable"
	client_id=""
	[ "$net4" != dhcp ] || client_id=mac
	dns="$(jq -r '.dns // [] | join(" ")' <<< "$1")"; dns_source=spec
	if [ "$(jq -r '.dns_from_dhcp // false' <<< "$1")" = true ]; then
		[ "$net4" = dhcp ] || [ "$net6" = auto ] || die "network.uplink.dns_from_dhcp: no lease to take resolvers from (ipv4 $net4, ipv6 $net6)"
		dns=""; dns_source=dhcp
	elif [ -z "$dns" ]; then
		dns="1.1.1.1 8.8.8.8"; dns_source=public
	fi
	# resolvers of its own: those alone, not the lease's besides
	lease_dns=yes
	[ "$net4" != dhcp ] || [ "$dns_source" != spec ] || lease_dns=no
}

# net_from_machine: the uplink as the rescue system found it (ip4, ip6),
# as ump has always configured it: static with the addresses found, DHCP
# without any, and the public resolvers
net_from_machine() {
	net4=none; net6=none
	[ -n "$ip4$ip6" ] || net4=dhcp
	[ -z "$ip4" ] || net4=static
	[ -z "$ip6" ] || net6=static
	client_id=""; dns="1.1.1.1 8.8.8.8"; dns_source=public; lease_dns=yes
}

# netplan_yaml: /etc/netplan/10-ump.yaml (Ubuntu, Debian): every wired
# interface by MAC, the uplink configured, the others up without
# addresses
netplan_yaml() {
	local i a4="" g4="" a6="" g6="" keys=0
	echo "# written by UMP at installation; netplan try / netplan apply after editing"
	echo "network:"
	echo "  version: 2"
	echo "  renderer: networkd"
	echo "  ethernets:"
	for i in "${!IF_MAC[@]}"; do
		[ "${IF_NAME[$i]}" = "$uplink" ] && continue
		echo "    ${IF_NAME[$i]}:"
		echo "      match:"
		echo "        macaddress: \"${IF_MAC[$i]}\""
		[ "$rename" = yes ] && echo "      set-name: ${IF_NAME[$i]}"
		echo "      dhcp4: false"
		echo "      optional: true"
		[ "$ipv6" = true ] || echo "      link-local: []"
	done
	echo "    $uplink:"
	echo "      match:"
	echo "        macaddress: \"$mac\""
	[ "$rename" = yes ] && echo "      set-name: $uplink"
	if [ "$net4" = dhcp ]; then
		echo "      dhcp4: true"
		[ -z "$client_id" ] || echo "      dhcp-identifier: $client_id"
		[ "$lease_dns" = yes ] || printf '      dhcp4-overrides:\n        use-dns: false\n'
	else
		echo "      dhcp4: false"
	fi
	if [ "$net4" = static ]; then a4="${ip4%%,*}"; case "$ip4" in *,*) g4="${ip4#*,}" ;; esac; fi
	if [ "$ipv6" = true ] && [ "$net6" = static ]; then a6="${ip6%%,*}"; case "$ip6" in *,*) g6="${ip6#*,}" ;; esac; fi
	# without an uplink in the specification a static uplink has both
	# lists, empty or not, as it always had
	[ -n "$uplink_spec" ] || [ "$net4" = dhcp ] || keys=1
	if [ -n "$a4$a6" ] || [ "$keys" = 1 ]; then
		echo "      addresses:"
		[ -z "$a4" ] || echo "        - \"$a4\""
		[ -z "$a6" ] || echo "        - \"$a6\""
	fi
	if [ -n "$g4$g6" ] || [ "$keys" = 1 ]; then
		echo "      routes:"
		[ -z "$g4" ] || printf '        - to: default\n          via: "%s"\n          on-link: true\n' "$g4"
		[ -z "$g6" ] || printf '        - to: "::/0"\n          via: "%s"\n          on-link: true\n' "$g6"
	fi
	if [ "$ipv6" != true ]; then
		echo "      link-local: []"
	elif [ "$net6" = auto ]; then
		echo "      accept-ra: true"
		echo "      ipv6-address-generation: eui64"
	else
		echo "      accept-ra: false"
	fi
	if [ -n "$dns" ]; then
		echo "      nameservers:"
		echo "        addresses: [$(echo "$dns" | sed 's/ /, /g')]"
	fi
}

# networkd_files DIR: the same for systemd-networkd itself (Arch), in DIR:
# the names by MAC (.link), the others up without addresses, the uplink
networkd_files() {
	local nd="$1" i d
	for i in "${!IF_MAC[@]}"; do
		if [ "$rename" = yes ]; then
			printf '# written by UMP at installation: the uniform name of this interface\n[Match]\nMACAddress=%s\n\n[Link]\nName=%s\n' \
				"${IF_MAC[$i]}" "${IF_NAME[$i]}" > "$nd/10-ump-${IF_NAME[$i]}.link"
		fi
		[ "${IF_NAME[$i]}" = "$uplink" ] && continue
		printf '# written by UMP at installation: up, without addresses\n[Match]\nMACAddress=%s\n\n[Link]\nRequiredForOnline=no\n\n[Network]\nLinkLocalAddressing=no\n' \
			"${IF_MAC[$i]}" > "$nd/20-ump-${IF_NAME[$i]}.network"
	done
	{
		echo "# written by UMP at installation; networkctl reload after editing"
		echo "[Match]"
		echo "MACAddress=$mac"
		echo
		echo "[Network]"
		[ "$net4" != dhcp ] || echo "DHCP=ipv4"
		[ "$net4" != static ] || echo "Address=${ip4%%,*}"
		[ "$ipv6" != true ] || [ "$net6" != static ] || echo "Address=${ip6%%,*}"
		for d in $dns; do echo "DNS=$d"; done
		if [ "$ipv6" != true ]; then
			echo "LinkLocalAddressing=no"; echo "IPv6AcceptRA=no"
		elif [ "$net6" = auto ]; then
			echo "IPv6AcceptRA=yes"
		else
			echo "IPv6AcceptRA=no"
		fi
		if [ "$net4" = static ]; then case "$ip4" in *,*) printf '\n[Route]\nGateway=%s\nGatewayOnLink=yes\n' "${ip4#*,}" ;; esac; fi
		if [ "$ipv6" = true ] && [ "$net6" = static ]; then case "$ip6" in *,*) printf '\n[Route]\nGateway=%s\nGatewayOnLink=yes\n' "${ip6#*,}" ;; esac; fi
		[ -z "$client_id" ] || printf '\n[DHCPv4]\nClientIdentifier=%s\n' "$client_id"
		[ "$lease_dns" = yes ] || printf 'UseDNS=no\n'
		if [ "$ipv6" = true ] && [ "$net6" = auto ]; then printf '\n[IPv6AcceptRA]\nToken=eui64\n'; fi
	} > "$nd/20-ump-$uplink.network"
}

# resolved_conf: the global resolvers of systemd-resolved
# (/etc/systemd/resolved.conf.d/ump.conf), the same the uplink has
resolved_conf() {
	case "$dns_source" in
	public) printf '# UMP: public resolvers, independent of the provider; the .network\n# file sets the same per interface. Replace both to use your own.\n[Resolve]\nDNS=%s\n' "$dns" ;;
	spec) printf '# UMP: the resolvers of the specification (network.uplink.dns); the\n# uplink'"'"'s configuration sets the same. Replace both to use others.\n[Resolve]\nDNS=%s\n' "$dns" ;;
	dhcp) printf '# UMP: no resolvers here: they come from the DHCP lease of the uplink\n# (network.uplink.dns_from_dhcp).\n[Resolve]\n' ;;
	esac
}

# nixos_net_facts: the uplink as facts.json has it for UMP's NixOS
# module; with an uplink in the specification also dhcp4 (DHCP, which
# then identifies the machine by its MAC), dhcp4_dns (the lease's
# resolvers, unless the specification lists its own) and auto6 (router
# advertisements)
nixos_net_facts() {
	local more='{}'
	if [ -n "$uplink_spec" ]; then
		more="$(jq -n --argjson dhcp4 "$([ "$net4" = dhcp ] && echo true || echo false)" \
			--argjson dhcp4_dns "$([ "$net4" = dhcp ] && [ "$lease_dns" = yes ] && echo true || echo false)" \
			--argjson auto6 "$([ "$net6" = auto ] && echo true || echo false)" '{dhcp4: $dhcp4, dhcp4_dns: $dhcp4_dns, auto6: $auto6}')"
	fi
	jq -n --arg uplink_mac "$mac" --arg ip4 "${ip4%%,*}" --arg gw4 "$(case "$ip4" in *,*) echo "${ip4#*,}" ;; esac)" \
		--arg ip6 "${ip6%%,*}" --arg gw6 "$(case "$ip6" in *,*) echo "${ip6#*,}" ;; esac)" --arg dns "$dns" --argjson more "$more" \
		'{uplink_mac: $uplink_mac, ip4: $ip4, gw4: $gw4, ip6: $ip6, gw6: $gw6, dns: ($dns | split(" "))} + $more'
}

# net_plan: the uplink, as the plan shows it
net_plan() {
	local addresses="$ip4${ip6:+ $ip6}"
	if [ -n "$uplink_spec" ]; then
		addresses="IPv4 $net4${ip4:+ $ip4}$([ "$net4" != dhcp ] || echo " (client ID: MAC)"), IPv6 $net6${ip6:+ $ip6} (the specification's uplink)"
	fi
	echo "$uplink ($mac) $addresses; IPv6 $([ "$ipv6" = true ] && echo on || echo off); DNS ${dns:-from DHCP}$([ "$lease_dns" = yes ] || echo ", not the lease's")"
}

# net_record: the lines of /etc/ump/install that say how the
# specification's uplink is configured: network (IPv4) and network6 are
# static, dhcp, auto or none, dns the resolvers or dhcp
net_record() {
	printf 'network=%s\nnetwork6=%s\ndns=%s\n' "$net4" "$net6" "$([ "$dns_source" = dhcp ] && echo dhcp || echo "${dns// /,}")"
}

# --- keep-data: the old system on the disks, and the plan for it --------

# Functions only, which images/test-keep-plan.sh runs on machines of its
# own. Keep-data replaces the old system and leaves its data: nothing is
# wiped or partitioned; the old root is found, its /etc/fstab read, and
# every entry of it is formatted, kept, set aside or left alone, as the
# plan says. What the machine holds comes through the kd_fact_ functions
# alone (the test has its own): they mount read-only, replay no journal
# and write nothing. KD_JQ turns the facts into the plan; kd_build
# gathers the facts and prints it.

KD_DIR=/run/ump-keep-data
KD_LOOK="$KD_DIR/look"
KD_MARK=.ump-keep-data   # at the top of the root's file system: what an interrupted installation saved
KD_STAMP=""     # the date in the names of what is set aside, when writing begins

# kd_look DEV FSTYPE [OPTIONS]: DEV read-only at $KD_LOOK, without the
# journal: a look must not change the device. The device itself is
# read-only meanwhile: a file system that was not unmounted cleanly is
# read as the disk has it, and whatever its driver would write (an
# error it finds, into the superblock) does not reach the disk
kd_look() {
	local t="$2" o=ro
	case "$2" in
	ext2|ext3|ext4) t=ext4; o=ro,noload,errors=continue ;;
	xfs) o=ro,norecovery ;;
	btrfs) o=ro,rescue=nologreplay ;;
	"") return 1 ;;
	esac
	mkdir -p "$KD_LOOK"
	kd_unlook
	if [ "$(blockdev --getro "$1" 2>/dev/null)" = 0 ] && blockdev --setro "$1" 2>/dev/null; then echo "$1" > "$KD_DIR/read-only"; fi
	mount -t "$t" -o "$o${3:+,$3}" "$1" "$KD_LOOK" 2>/dev/null || { kd_unlook; return 1; }
}
kd_unlook() {
	if mountpoint -q "$KD_LOOK"; then umount "$KD_LOOK" || die "keep-data: $KD_LOOK cannot be unmounted"; fi
	if [ -s "$KD_DIR/read-only" ]; then
		blockdev --setrw "$(cat "$KD_DIR/read-only")" || die "keep-data: $(cat "$KD_DIR/read-only") cannot be made writable again (blockdev --setrw)"
		rm -f "$KD_DIR/read-only"
	fi
}

# kd_dirty DEV FSTYPE: true when the file system was not unmounted
# cleanly: its journal or log holds what the look does not see
kd_dirty() {
	local r=false out=""
	# (what they print is taken whole or cut short, never searched in a
	# pipeline, whose status a reader that has seen enough would spoil)
	case "$2" in
	ext*) out="$(dumpe2fs -h "$1" 2>/dev/null | sed -n 's/^Filesystem features: *//p' || true)"; case " $out " in *" needs_recovery "*) r=true ;; esac ;;
	xfs) if command -v xfs_logprint >/dev/null; then out="$(xfs_logprint -t "$1" 2>/dev/null | head -n 20 || true)"; case "$out" in *"<DIRTY>"*) r=true ;; esac; fi ;;
	btrfs) out="$(btrfs inspect-internal dump-super "$1" 2>/dev/null | awk '$1 == "log_root" {print $2}' || true)"; case "$out" in ""|0) ;; *) r=true ;; esac ;;
	esac
	echo "$r"
}

# kd_marker_ok DIR: what an interrupted installation saved in DIR is
# whole: the old fstab and the first plan are the ones it wrote
kd_marker_ok() { [ -f "$1/SHA256SUMS" ] && [ -f "$1/etc/fstab" ] && [ -f "$1/plan.json" ] && [ -f "$1/state" ] && (cd "$1" && sha256sum -c --status SHA256SUMS 2>/dev/null); }
# kd_state DIR KEY: a value of its state
kd_state() { sed -n "s/^$2=//p" "$1/state" 2>/dev/null | head -n 1; }

# kd_fact_lsblk: every block device, as lsblk's JSON
kd_fact_lsblk() { lsblk -J -b -o NAME,KNAME,PATH,TYPE,SIZE,FSTYPE,UUID,LABEL,PARTUUID,PARTLABEL,PARTTYPE,PARTN,PTTYPE,MOUNTPOINTS,RO,RM,TRAN,START; }

# kd_fact_realpath PATH: the device a path under /dev leads to
kd_fact_realpath() { readlink -f "$1" 2>/dev/null || printf '%s\n' "$1"; }

# kd_fact_fs DEV FSTYPE: the old systems on a file system: {roots:
# [{subvolume, system, hostname, resume}], subvolumes: [{id, top, path}],
# default, dirty, broken}. A root holds /etc/fstab and /etc/os-release;
# on btrfs every subvolume is looked at. resume: what an interrupted
# keep-data installation saved of the old root's files, at the top of
# the file system ($KD_MARK, whose state names the subvolume); broken:
# that is there and damaged, and nothing on the file system is taken
# for an old system
kd_fact_fs() {
	local dev="$1" fs="$2" o="" subs='[]' def="" roots='[]' p base b f resume system host mark="" msub="" broken=false dirty
	[ "$fs" != btrfs ] || o=subvolid=5
	dirty="$(kd_dirty "$dev" "$fs")"
	kd_look "$dev" "$fs" "$o" || { jq -n -c --argjson dirty "$dirty" '{error: "it cannot be mounted", dirty: $dirty}'; return 0; }
	if [ "$fs" = btrfs ]; then
		subs="$(btrfs subvolume list "$KD_LOOK" 2>/dev/null | sed -n 's/^ID \([0-9]*\) gen [0-9]* top level \([0-9]*\) path \(.*\)$/\1\t\2\t\3/p' \
			| jq -R -s -c 'split("\n") | map(select(. != "") | split("\t") | {id: (.[0] | tonumber), top: (.[1] | tonumber), path: .[2]})')"
		def="$(btrfs subvolume get-default "$KD_LOOK" 2>/dev/null | sed -n 's/^ID [0-9]* gen [0-9]* top level [0-9]* path \(.*\)$/\1/p')"
	fi
	if [ -e "$KD_LOOK/$KD_MARK" ] || [ -L "$KD_LOOK/$KD_MARK" ]; then
		if [ -d "$KD_LOOK/$KD_MARK" ] && [ ! -L "$KD_LOOK/$KD_MARK" ] && kd_marker_ok "$KD_LOOK/$KD_MARK"; then mark="$KD_LOOK/$KD_MARK"; msub="$(kd_state "$mark" subvolume)"; else broken=true; fi
	fi
	while IFS= read -r p; do
		[ "$broken" = false ] || break
		p="${p#=}"; base="$KD_LOOK${p:+/$p}"
		if [ -n "$mark" ] && [ "$p" = "$msub" ]; then
			resume=true; b="$mark"
		elif [ -f "$base/etc/fstab" ] && [ ! -L "$base/etc/fstab" ] && { [ -e "$base/etc/os-release" ] || [ -L "$base/etc/os-release" ]; }; then
			resume=false; b="$base"
		else
			continue
		fi
		# os-release is a link into /usr, which must not lead into this system's
		system=""
		for f in "$b/usr/lib/os-release" "$b/etc/os-release"; do
			if [ -f "$f" ] && [ ! -L "$f" ]; then system="$(sed -n 's/^PRETTY_NAME="\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' "$f" | head -n 1)"; break; fi
		done
		host=""; if [ -f "$b/etc/hostname" ] && [ ! -L "$b/etc/hostname" ]; then host="$(head -n 1 "$b/etc/hostname")"; fi
		roots="$(jq -c --arg s "$p" --arg system "$system" --arg host "$host" --argjson resume "$resume" '. + [{subvolume: $s, system: $system, hostname: $host, resume: $resume}]' <<< "$roots")"
	done < <(echo "="; jq -r '.[] | "=" + .path' <<< "$subs"; if [ -n "$msub" ] && ! jq -e --arg s "$msub" 'any(.path == $s)' >/dev/null <<< "$subs"; then echo "=$msub"; fi)
	kd_unlook
	# (what can be long goes to jq on its input: an argument has a limit)
	printf '%s\n' "$roots" "$subs" | jq -c -s --arg default "$def" --argjson dirty "$dirty" --argjson broken "$broken" '{roots: .[0], subvolumes: .[1], default: $default, dirty: $dirty, broken: $broken}'
}

# kd_fact_has_uuid UUID: a file system with this UUID is there
kd_fact_has_uuid() { [ -n "$(blkid -U "$1" 2>/dev/null)" ]; }

# kd_journal FILE: the saved fstab on stdin, with the file systems an
# interrupted installation made anew named by the UUIDs they have now:
# FILE has "OLD NEW" per line, written before each mkfs (one that was
# made anew twice has a line for each time); a line whose mkfs never ran
# changes nothing
kd_journal() {
	local text o n i
	local -a olds=() news=()
	local -A final=()
	text="$(cat)"
	if [ -f "$1" ] && [ ! -L "$1" ]; then
		while read -r o n; do
			if [ -n "$o" ] && [ -n "$n" ]; then olds+=("$o"); news+=("$n"); fi
		done < "$1"
		for ((i = ${#olds[@]} - 1; i >= 0; i--)); do
			o="${olds[$i]}"; n="${news[$i]}"
			if [ -n "${final[$n]:-}" ]; then final[$o]="${final[$n]}"
			elif kd_fact_has_uuid "$n"; then final[$o]="$n"; fi
		done
		for o in "${!final[@]}"; do
			text="$(printf '%s\n' "$text" | awk -v o="$o" -v n="${final[$o]}" 'tolower($1) == "uuid=" tolower(o) && !/^[ \t]*#/ {$1 = "UUID=" n} {print}')"
		done
	fi
	printf '%s\n' "$text"
}

# kd_saved_json DIR RAM: what an interrupted installation saved (in DIR:
# $KD_MARK of the root's file system, or the copy in memory), as
# kd_fact_root gives it: the old fstab (kd_journal), the first plan, and
# how far that installation came (saved: {root: old, aside or gone;
# aside: the name the old system was moved to})
kd_saved_json() {
	local b="$1" keyfiles='[]' k fstab hostid="" zc=false first=null
	rf() { if [ -f "$b/$1" ] && [ ! -L "$b/$1" ]; then cat "$b/$1"; fi; }
	while IFS= read -r k; do
		[ -n "$k" ] || continue
		if [ -f "$b$k" ] && [ ! -L "$b$k" ]; then keyfiles="$(jq -c --arg p "$k" --arg m "$(stat -c %a "$b$k")" '. + [{path: $p, mode: $m}]' <<< "$keyfiles")"; fi
	done < <(rf etc/crypttab | awk '$1 !~ /^#/ && $3 ~ /^\// && $3 !~ /^\/dev\// {print $3}' | sort -u)
	fstab="$(rf etc/fstab | kd_journal "$b/formats")"
	if [ -f "$b/etc/hostid" ] && [ ! -L "$b/etc/hostid" ]; then hostid="$(base64 -w0 < "$b/etc/hostid")"; fi
	if [ -f "$b/etc/zfs/zpool.cache" ]; then zc=true; fi
	if jq -e 'type == "object"' "$b/plan.json" >/dev/null 2>&1; then first="$(jq -c . "$b/plan.json")"; fi
	printf '%s\n' "$first" | jq -c --arg fstab "$fstab" --arg crypttab "$(rf etc/crypttab)" --arg mdadm_conf "$(rf etc/mdadm/mdadm.conf; rf etc/mdadm.conf)" \
		--arg hostid "$hostid" --argjson zpool_cache "$zc" --argjson keyfiles "$keyfiles" --argjson ram "$2" \
		--arg root "$(kd_state "$b" root)" --arg aside "$(kd_state "$b" aside)" \
		'{fstab: $fstab, crypttab: $crypttab, mdadm_conf: $mdadm_conf, hostid: $hostid, zpool_cache: $zpool_cache, keyfiles: $keyfiles, opens: {}, modules: [],
		  resume: true, ram: $ram, first: ., saved: {root: $root, aside: $aside}}'
}

# kd_fact_root DEV SUBVOLUME FSTYPE: what the old root says: {fstab,
# crypttab, mdadm_conf, hostid (base64), zpool_cache, keyfiles: [{path,
# mode}] (the key files of crypttab that are files of the root), opens:
# {NAME: false} for a crypttab entry whose key file does not open its
# LUKS container (tried without opening it), modules: the versions of
# the kernels it has modules for, resume (then first and saved, as
# kd_saved_json has them)}
kd_fact_root() {
	local dev="$1" sub="$2" fs="$3" o="" b keyfiles='[]' opens='{}' modules='[]' k n src co d hostid="" zc=false
	[ "$fs" != btrfs ] || o=subvolid=5
	kd_look "$dev" "$fs" "$o" || { echo '{}'; return 0; }
	if [ -d "$KD_LOOK/$KD_MARK" ] && [ ! -L "$KD_LOOK/$KD_MARK" ] && kd_marker_ok "$KD_LOOK/$KD_MARK" && [ "$(kd_state "$KD_LOOK/$KD_MARK" subvolume)" = "$sub" ]; then
		kd_saved_json "$KD_LOOK/$KD_MARK" false
		kd_unlook
		return 0
	fi
	b="$KD_LOOK${sub:+/$sub}"
	[ -d "$b" ] || { kd_unlook; echo '{}'; return 0; }
	rf() { if [ -f "$b/$1" ] && [ ! -L "$b/$1" ]; then cat "$b/$1"; fi; }
	while IFS= read -r k; do
		[ -n "$k" ] || continue
		if [ -f "$b$k" ] && [ ! -L "$b$k" ]; then
			keyfiles="$(jq -c --arg p "$k" --arg m "$(stat -c %a "$b$k")" '. + [{path: $p, mode: $m}]' <<< "$keyfiles")"
		fi
	done < <(rf etc/crypttab | awk '$1 !~ /^#/ && $3 ~ /^\// && $3 !~ /^\/dev\// {print $3}' | sort -u)
	while read -r n src k co; do
		[ -f "$b$k" ] && [ ! -L "$b$k" ] || continue
		# options that say how the key is read, or that it is no LUKS: not tried
		case ",$co," in *,keyfile-size=*|*,keyfile-offset=*|*,header=*|*,plain,*|*,tcrypt,*|*,bitlk,*|*,swap,*|*,tmp,*|*,tmp=*) continue ;; esac
		case "$src" in UUID=*) d="/dev/disk/by-uuid/${src#UUID=}" ;; /dev/*) d="$src" ;; *) continue ;; esac
		[ -b "$d" ] && cryptsetup isLuks "$d" 2>/dev/null || continue
		cryptsetup open --test-passphrase --key-file "$b$k" "$d" >/dev/null 2>&1 || opens="$(jq -c --arg n "$n" '.[$n] = false' <<< "$opens")"
	done < <(rf etc/crypttab | awk '$1 !~ /^#/ && $3 ~ /^\// && $3 !~ /^\/dev\// {print $1, $2, $3, $4}')
	# the kernels the old system has modules for (/lib a link into /usr
	# must not lead into this system's)
	modules="$(for d in "$b/usr/lib/modules" "$b/lib/modules"; do
			[ -d "$d" ] && [ ! -L "$d" ] && [ ! -L "${d%/modules}" ] || continue
			for k in "$d"/*/; do [ -d "$k" ] && basename "$k"; done
		done | sort -u | jq -R -s -c 'split("\n") | map(select(. != ""))')"
	if [ -f "$b/etc/hostid" ] && [ ! -L "$b/etc/hostid" ]; then hostid="$(base64 -w0 < "$b/etc/hostid")"; fi
	if [ -f "$b/etc/zfs/zpool.cache" ]; then zc=true; fi
	jq -n -c --arg fstab "$(rf etc/fstab)" --arg crypttab "$(rf etc/crypttab)" --arg mdadm_conf "$(rf etc/mdadm/mdadm.conf; rf etc/mdadm.conf)" \
		--arg hostid "$hostid" --argjson zpool_cache "$zc" --argjson keyfiles "$keyfiles" --argjson opens "$opens" --argjson modules "$modules" \
		'{fstab: $fstab, crypttab: $crypttab, mdadm_conf: $mdadm_conf, hostid: $hostid, zpool_cache: $zpool_cache, keyfiles: $keyfiles, opens: $opens, modules: $modules, resume: false}'
	kd_unlook
}

# kd_fact_ram: {device, subvolume, system, hostname} when an installation
# failed in this rescue system between its first write and the moment
# the old system's files were saved on the root (the root was being
# formatted): they are in memory still ($KD_DIR/old, while
# $KD_DIR/unsaved is there), and the root is the device they name, as
# long as it holds nothing, or the file system that installation made
kd_fact_ram() {
	local old="$KD_DIR/old" dev now system=""
	[ -e "$KD_DIR/unsaved" ] && kd_marker_ok "$old" || return 0
	dev="$(kd_state "$old" device)"
	[ -b "$dev" ] || return 0
	now="$(kd_fact_uuid "$dev")"
	[ -z "$now" ] || [ "$now" = "$(kd_state "$old" uuid_new)" ] || return 0
	if [ -f "$old/etc/os-release" ]; then system="$(sed -n 's/^PRETTY_NAME="\{0,1\}\([^"]*\)"\{0,1\}$/\1/p' "$old/etc/os-release" | head -n 1)"; fi
	jq -n -c --arg d "$dev" --arg s "$(kd_state "$old" subvolume)" --arg system "$system" --arg host "$(head -n 1 "$old/etc/hostname" 2>/dev/null || true)" \
		'{device: $d, subvolume: $s, system: $system, hostname: $host}'
}
# kd_fact_root_ram: kd_fact_root's answer from that copy
kd_fact_root_ram() { kd_saved_json "$KD_DIR/old" true; }

# kd_fact_usage DEV SUBVOLUME FSTYPE SIZES: the old root's file system:
# {size_mb, used_mb, free_mb, features (ext4's that an older GRUB cannot
# read), dirty (not unmounted cleanly), immutable (the entries at its top
# that cannot be renamed: chattr +i or +a), usage: [{path, kb}]}: with
# SIZES 1 what the root holds beyond the system itself: the home
# directories, /root, /srv, /opt, /etc, the directories under /var/lib,
# whatever else lies at the top
kd_fact_usage() {
	local dev="$1" sub="$2" fs="$3" sizes="$4" o="" df usage='[]' feat="" dirty d tree="" immutable='[]'
	[ "$fs" != btrfs ] || { o=subvolid=5; [ -z "$sub" ] || o="subvol=/$sub"; }
	dirty="$(kd_dirty "$dev" "$fs")"
	kd_look "$dev" "$fs" "$o" || { jq -n -c --argjson dirty "$dirty" '{dirty: $dirty}'; return 0; }
	df="$(df -m --output=size,used,avail "$KD_LOOK" | tail -n 1)"
	case "$fs" in ext*)
		feat="$(dumpe2fs -h "$dev" 2>/dev/null | sed -n 's/^Filesystem features: *//p' | tr ' ' '\n' | grep -xE 'orphan_file|metadata_csum_seed' | paste -sd' ' - || true)" ;;
	esac
	if command -v lsattr >/dev/null; then
		immutable="$(cd "$KD_LOOK" && for d in * .[!.]* ..?*; do
			[ -e "$d" ] || [ -L "$d" ] || continue
			case "$d" in lost+found|old-root-*|failed-install-*|"$KD_MARK") continue ;; esac
			[ -L "$d" ] || lsattr -d -- "$d" 2>/dev/null | awk '$1 ~ /[ia]/ {sub(/^[^ ]+ /, ""); print "/" $0}'
		done | jq -R -s -c 'split("\n") | map(select(. != ""))')"
	fi
	if [ "$sizes" = 1 ]; then
		# the system's own directories are not counted, nor a swap file
		usage="$(cd "$KD_LOOK" && for d in usr/local home/* var/lib/* var/* *; do
			[ -e "$d" ] && [ ! -L "$d" ] || continue
			case "$d" in bin|boot|dev|home|lib|lib32|lib64|libx32|lost+found|proc|run|sbin|snap|sys|tmp|usr|var|swapfile|swap.img|var/lib|var/cache|var/tmp|var/run|var/lock) continue ;; esac
			timeout 900 du -sk -- "$d" 2>/dev/null || true
		done | awk -F'\t' '!seen[$2]++' | jq -R -s -c 'split("\n") | map(select(. != "") | split("\t") | {path: ("/" + .[1]), kb: (.[0] | tonumber)})')"
		# a subvolume that is deleted gives its space back
		if [ "$fs" = btrfs ] && [ -n "$sub" ]; then tree="$(timeout 900 du -sm "$KD_LOOK" 2>/dev/null | cut -f1 || true)"; fi
	fi
	kd_unlook
	set -- $df
	jq -c --argjson size "${1:-0}" --argjson used "${2:-0}" --argjson free "${3:-0}" --argjson tree "${tree:-0}" --arg features "$feat" --argjson dirty "$dirty" --argjson immutable "$immutable" \
		'{size_mb: $size, used_mb: $used, free_mb: $free, tree_mb: $tree, features: $features, dirty: $dirty, immutable: $immutable, usage: .}' <<< "$usage"
}

# kd_fact_boot DEV FSTYPE: what a device holds of a /boot: {kernels: the
# versions of its vmlinuz-VERSION files, loaders: the boot loaders'
# directories there (grub, grub2, extlinux, syslinux, loader, EFI)}
kd_fact_boot() {
	local kernels loaders f
	kd_look "$1" "$2" || { echo '{"error": "it cannot be mounted"}'; return 0; }
	kernels="$(for f in "$KD_LOOK"/vmlinuz-* "$KD_LOOK"/vmlinux-*; do [ -f "$f" ] && { f="${f##*/}"; printf '%s\n' "${f#vmlinu?-}"; }; done | sort -u | jq -R -s -c 'split("\n") | map(select(. != ""))')"
	loaders="$(for f in grub grub2 extlinux syslinux loader EFI; do [ -d "$KD_LOOK/$f" ] && printf '%s\n' "$f"; done | jq -R -s -c 'split("\n") | map(select(. != ""))')"
	kd_unlook
	jq -n -c --argjson kernels "$kernels" --argjson loaders "$loaders" '{kernels: $kernels, loaders: $loaders}'
}

# kd_fact_esp DEV ID...: the EFI system partition: {free_mb, loaders,
# fallback}: the boot loaders on it that are the old system's: a
# directory under EFI (but BOOT, which the new loader takes) with a file
# that names one of the IDs, those of the old root and /boot (GRUB's
# image or its grub.cfg does), or systemd-boot whose entries do. The
# firmware would start them, and they would look for a system that is
# gone. fallback: EFI/BOOT holds a boot loader now, which the new one
# replaces
kd_fact_esp() {
	local dev="$1" free loaders='[]' d n u hit fallback=false; shift
	kd_look "$dev" vfat || { echo '{"error": "it cannot be mounted"}'; return 0; }
	free="$(df -m --output=avail "$KD_LOOK" | tail -n 1 | tr -d ' ')"
	for d in "$KD_LOOK"/EFI/*/; do
		[ -d "$d" ] || continue
		n="$(basename "$d")"
		# not BOOT, which the new loader takes; not what an earlier keep-data set aside
		case "$(printf '%s' "$n" | tr a-z A-Z)" in
		BOOT) if [ -n "$(ls -A "$d" 2>/dev/null)" ]; then fallback=true; fi; continue ;;
		*-OLD-[0-9]*-[0-9]*) continue ;;
		esac
		hit=0
		for u in "$@"; do
			[ -n "$u" ] || continue
			if grep -rqsiF -- "$u" "$d"; then hit=1; fi
			case "$(printf '%s' "$n" | tr a-z A-Z)" in SYSTEMD) if grep -rqsiF -- "$u" "$KD_LOOK/loader"; then hit=1; fi ;; esac
		done
		[ "$hit" = 0 ] || loaders="$(jq -c --arg n "EFI/$n" '. + [$n]' <<< "$loaders")"
	done
	kd_unlook
	jq -n -c --argjson free "${free:-0}" --argjson loaders "$loaders" --argjson fallback "$fallback" '{free_mb: $free, loaders: $loaders, fallback: $fallback}'
}

# kd_fact_mbr DISK: grub when GRUB's boot code is in the disk's first sector
kd_fact_mbr() { if dd if="$1" bs=512 count=1 status=none 2>/dev/null | grep -qa GRUB; then echo grub; fi; }

# kd_fact_lvs: the logical volumes: PATH|SEGMENT TYPE|ACTIVE|VOLUME'S UUID per line
kd_fact_lvs() { lvs --noheadings --separator '|' -o lv_dm_path,segtype,lv_active,lv_uuid 2>/dev/null | sed 's/^ *//' || true; }

# The plan, from the facts: {machine: {efi, arch, os, image: {version,
# sha256} (the image the manifest names), unpacked_mb, root_fs, final},
# options: {root, keep_root, format}, lsblk, fs: {DEV:
# what kd_fact_fs says}, roots: {"DEV<tab>SUBVOLUME": kd_fact_root's,
# with fstab_sha256}, usage, esp: {DEV: kd_fact_esp's}, boot: {DEV:
# kd_fact_boot's}, links: {PATH: device}, mbr: {DISK: grub}, lvs}. A
# refusal is an error {refused: why}.
read -r -d '' KD_JQ <<'JQ' || true
def refuse($m): error({refused: $m});
def norm_uuid: ascii_downcase | gsub("[-:]"; "");
def lines: split("\n") | map(sub("^[ \t]+"; "") | sub("[ \t\r]+$"; "")) | map(select(length > 0 and (startswith("#") | not)));
def words: [splits("[ \t]+")] | map(select(. != ""));
def fstab: lines | map(words | select(length >= 2)
	| {spec: .[0], mountpoint: (.[1] | if length > 1 then sub("/+$"; "") else . end), type: (.[2] // "auto"), options: (.[3] // "defaults"), dump: (.[4] // "0"), pass: (.[5] // "0")});
def crypttab: lines | map(words | select(length >= 2) | {name: .[0], source: .[1], keyfile: (.[2] // "none"), options: (.[3] // "")});
# the arrays of an mdadm.conf by the names it gives them, /dev/md0 and /dev/md/0 alike
def mdconf: lines | map(words | select(.[0] == "ARRAY" and length >= 3)
		| {device: .[1], uuid: ((map(select(test("^(UUID|uuid)=")))[0] // "") | sub("^(UUID|uuid)="; "") | norm_uuid)} | select(.uuid != ""))
	| map(., (if (.device | test("^/dev/md/[0-9]+$")) then .device = "/dev/md" + (.device | sub("^/dev/md/"; ""))
		elif (.device | test("^/dev/md[0-9]+$")) then .device = "/dev/md/" + (.device | sub("^/dev/md"; "")) else empty end))
	| map({key: .device, value: .uuid}) | from_entries;
def opts: split(",") | map(select(. != ""));
def opt($k): (opts | map(select(. == $k or startswith($k + "="))) | .[0]) as $o
	| if $o == null then null elif $o == $k then "" else $o[($k | length) + 1:] end;
def with_opt($o): if (opts | index($o)) != null then . else (opts + [$o] | join(",")) end;
def without_opt($k): opts | map(select((. == $k or startswith($k + "=")) | not)) | join(",") | if . == "" then "defaults" else . end;
# What the plan says of the old tables, which others read: never who logs in to a source, nor an option
# or a key that is not known to be harmless (a password is in any of them). The survey (survey.sh,
# mount_table) leaves out the same, and a few words more that only this plan looks at; the new tables are
# written from what is under private
def shown_spec: if test("^(/dev/|(PART)?(UUID|LABEL)=)") or (contains("@") | not) then .
	else (if test("^([0-9A-Za-z+.#-]+:)?//") then capture("^(?<head>([0-9A-Za-z+.#-]+:)?//)").head else "" end) + "\u2026@" + (split("@") | last) end;
def shown_opts: split(",") | map(if test("^(defaults|rw|ro|noatime|nodiratime|relatime|strictatime|lazytime|nodev|nosuid|noexec|auto|noauto|user|nouser|nofail|_netdev|discard|ssd|inode64|usrquota|grpquota|prjquota|pquota|bind|rbind|loop|sw)$")
	or test("^(errors|data|subvol|subvolid|compress|compress-force|space_cache|uid|gid|umask|fmask|dmask|mode|size|logbufs|logbsize)=") or startswith("x-systemd.") then . else "\u2026" end) | join(",");
def shown_crypt_opts: split(",") | map(if . == "" or test("^(luks|plain|tcrypt|bitlk|swap|tmp|discard|nofail|noauto|noearly|_netdev|read-only|readonly|initramfs|verify|headless|same-cpu-crypt|submit-from-crypt-cpus|no-read-workqueue|no-write-workqueue)$")
	or test("^(cipher|size|hash|offset|skip|sector-size|keyfile-size|keyfile-offset|key-slot|header|tmp|timeout|tries)=") or startswith("x-systemd.") then . else "\u2026" end) | join(",");
# (the third field of a crypttab may be the word that a keyscript gets)
def shown_key: if . == "none" or . == "-" or startswith("/") then . else "\u2026" end;
def size: if . >= 10240 then "\(. / 1024 | floor)G" elif . >= 1024 then "\(. * 10 / 1024 | floor | . / 10)G" else "\(.)M" end;
# the file systems of the kernel itself and of the network, which have no device here; those of a device the new system mounts for certain
def pseudo: . as $t | ["tmpfs", "ramfs", "proc", "sysfs", "devpts", "devtmpfs", "debugfs", "tracefs", "securityfs", "configfs", "hugetlbfs", "mqueue", "binfmt_misc", "cgroup", "cgroup2", "efivarfs", "bpf", "fusectl", "pstore", "autofs", "rpc_pipefs", "nfsd"] | index($t) != null;
def network: . as $t | (["nfs", "nfs4", "cifs", "smb3", "smbfs", "ceph", "glusterfs", "9p", "virtiofs", "davfs", "lustre", "ocfs2", "gfs2", "beegfs"] | index($t) != null) or ($t | test("^fuse(\\.|$)|sshfs"));
def knownfs: . as $t | ["ext2", "ext3", "ext4", "xfs", "btrfs", "vfat", "exfat", "iso9660", "udf", "f2fs", "squashfs"] | index($t) != null;
# a label a file system made anew can take
def fits($fs): if . == null or . == "" then "" elif $fs == "xfs" and (length > 12 or test(" ")) then "" elif $fs == "vfat" and length > 11 then "" elif length > 16 and $fs != "btrfs" then "" else . end;
# every block device once, with all it sits on (ancestors); no loop, RAM or optical devices; usb: on a USB or removable disk
def devices:
	def w($anc; $usb): . as $d | (($d.tran == "usb") or ($d.rm == true) or $usb) as $u
		| ($d | del(.children) | .ancestors = $anc | .usb = $u), ((.children // [])[] | w($anc + [$d.path]; $u));
	[.blockdevices[] | w([]; false)] | group_by(.path) | map(.[0] + {ancestors: (map(.ancestors) | add | unique), usb: (map(.usb) | any)})
	| map(select(.name | test("^(loop|ram|zram|sr|fd|nbd)") | not))
	| map(.mountpoints = ((.mountpoints // []) | map(select(. != null))) | .size_mb = ((.size // 0) / 1048576 | floor));
# the file systems an old root can be on, a btrfs of several devices once; none on a USB or removable disk
def filesystems: map(select((.fstype == "ext2" or .fstype == "ext3" or .fstype == "ext4" or .fstype == "xfs" or .fstype == "btrfs") and (.usb | not)))
	| group_by(if .fstype == "btrfs" then "btrfs " + (.uuid // .path) else "dev " + .path end) | map(.[0]) | sort_by(.path);
def plan:
	. as $f
	| ($f.machine) as $m
	| ($f.options // {}) as $o
	| ($f.lsblk | devices) as $devs
	| ($devs | map({key: .path, value: .}) | from_entries) as $by
	| "c12a7328-f81f-11d2-ba4b-00a0c93ec93b" as $espguid
	| "21686148-6449-6e6f-744e-656564454649" as $biosguid
	| def dev($p): $by[$p];
	  def chain($p): [$p] + (dev($p).ancestors // []);
	  def disks_of($p): chain($p) | map(select(dev(.).type == "disk")) | unique;
	  def samefs($a; $b): $a == $b or (dev($a).fstype == "btrfs" and dev($b).fstype == "btrfs" and dev($a).uuid != null and dev($a).uuid == dev($b).uuid);
	  def fskey($p): if dev($p).fstype == "btrfs" and dev($p).uuid != null then ([$devs[] | select(.fstype == "btrfs" and .uuid == dev($p).uuid)][0].path) else $p end;
	  def extfs: . == "ext2" or . == "ext3" or . == "ext4";
	  def isarray: (.type // "") | test("^(raid|md|linear)");
	  def isesp: .fstype == "vfat" and ((.parttype // "") | ascii_downcase | (. == $espguid or . == "0xef"));
	  # read-only: an array is as its members are (one that was assembled read-only here is made writable when writing begins)
	  def isro($p): dev($p) as $d | if ($d | isarray) then ($d.ancestors | any(dev(.) as $a | ($a | isarray | not) and $a.ro == true)) else $d.ro == true end;
	  # what a device is, for whoever must recognise it
	  def what($p): dev($p) as $d | "\($d.fstype // "no file system")\(if ($d.label // "") != "" then ", label " + $d.label else "" end), \($d.size_mb | size)";
	  def kernelname: test("^/dev/(sd|vd|hd|xvd|nvme|mmcblk|loop|md[0-9_]|md/|dm-)");
	  # resolve: the device an fstab or crypttab field names: {how: found|missing|ambiguous|crypt|none, device}
	  def resolve($md; $cnames):
		. as $s
		| ($s | sub("^/dev/disk/by-uuid/"; "UUID=") | sub("^/dev/disk/by-label/"; "LABEL=") | sub("^/dev/disk/by-partuuid/"; "PARTUUID=") | sub("^/dev/disk/by-partlabel/"; "PARTLABEL=")) as $t
		| def unq: sub("^\""; "") | sub("\"$"; "");
		  def fsd: $devs | map(select(.fstype != "linux_raid_member" and .fstype != "LVM2_member"));
		  def pick: (if length > 1 and (map(.fstype) | unique) == ["btrfs"] and (map(.uuid) | unique | length) == 1 then .[0:1] else . end)
			| if length == 1 then {how: "found", device: .[0].path}
			  elif length == 0 then {how: "missing", device: null}
			  else {how: "ambiguous", device: null, matches: map(.path)} end;
		  if ($t | startswith("UUID=")) then ($t[5:] | unq | ascii_downcase) as $u | [fsd[] | select(((.uuid // "") | ascii_downcase) == $u)] | pick
		  elif ($t | startswith("LABEL=")) then ($t[6:] | unq) as $l | [fsd[] | select(.label == $l)] | pick
		  elif ($t | startswith("PARTUUID=")) then ($t[9:] | unq | ascii_downcase) as $u | [$devs[] | select(((.partuuid // "") | ascii_downcase) == $u)] | pick
		  elif ($t | startswith("PARTLABEL=")) then ($t[10:] | unq) as $l | [$devs[] | select(.partlabel == $l)] | pick
		  elif ($t | startswith("/dev/")) then
			if $md[$t] != null then
				# an array by the name the old mdadm.conf gave it: here it has another
				[$devs[] | select(isarray) | select(.ancestors | any(dev(.) | (.fstype == "linux_raid_member" and ((.uuid // "") | norm_uuid) == $md[$t])))] | pick
			else
				($f.links[$t] // $t) as $p
				| [$devs[] | select(.path == $p or ("/dev/" + .kname) == $p or .path == $t)]
				| if length == 0 and ($t | test("^/dev/mapper/")) and (($cnames | index($t | sub("^/dev/mapper/"; ""))) != null)
				  then {how: "crypt", device: null, name: ($t | sub("^/dev/mapper/"; ""))} else pick end
			end
		  else {how: "none", device: null} end;
	  # the subvolume a btrfs entry mounts: subvol=, subvolid=, else the default one ("" is the top)
	  def subvol_of($opts; $d):
		($f.fs[fskey($d)] // {}) as $i
		| ($opts | opt("subvol")) as $sv | ($opts | opt("subvolid")) as $id
		| if $sv != null then ($sv | sub("^/+"; ""))
		  elif $id != null then (if $id == "5" or $id == "0" then "" else ((($i.subvolumes // []) | map(select((.id | tostring) == $id) | .path) | .[0]) // "?") end)
		  else ($i.default // "") end;
	  def rootfiles($c): $f.roots[$c.device + "\t" + $c.subvolume] // {};
	  # the device the fstab of a candidate names as its root: resolve's answer, null without one such entry
	  def rootspec($c): rootfiles($c) as $r | (($r.fstab // "") | fstab | map(select(.mountpoint == "/"))) as $e
		| if ($e | length) != 1 then null else ($e[0].spec | resolve(($r.mdadm_conf // "") | mdconf; [])) + {spec: $e[0].spec, options: $e[0].options} end;
	  # an old system is the one its own fstab mounts at /: a copy of it, or a snapshot, names another
	  def consistent($c):
		if $c.resume then true else
			rootspec($c) as $x
			| if $x == null or $x.how != "found" or (samefs($x.device; $c.device) | not) then false
			  elif dev($c.device).fstype != "btrfs" then true
			  else subvol_of($x.options; $c.device) == $c.subvolume end
		end;
	  def describe: "\(.device)\(if .subvolume != "" then ":" + .subvolume else "" end)\(if .system != "" then " (" + .system + ")" else "" end)";

	# nothing of the machine's disks may be in use
	([$devs[] | select(.mountpoints | length > 0) | "\(.path) (\(.mountpoints | map(if . == "[SWAP]" then "swap" else . end) | join(", ")))"]) as $busy
	| if ($busy | length) > 0 then refuse("the disks are in use: \($busy | join(", ")); unmount them (umount, swapoff) or reboot the rescue system") else . end
	| ([($f.fs // {}) | to_entries[] | .key as $d | (.value.roots // [])[]
		| {device: $d, subvolume: (.subvolume // ""), system: (.system // ""), hostname: (.hostname // ""), resume: (.resume // false)} + (if .ram == true then {ram: true} else {} end)]
		| map(. + {consistent: consistent(.)})) as $cands
	| ([$devs[] | select(.fstype == "crypto_LUKS") | .path]) as $luks
	| ([$devs[] | select(.fstype == "zfs_member") | .path]) as $zfsm
	# what was not seen: file systems that could not be looked at, or not whole
	| ([($f.fs // {}) | to_entries[] | select(.value.broken == true) | .key]) as $broken
	| ([($f.fs // {}) | to_entries[] | select(.value.error != null) | .key]) as $unseen
	| ([($f.fs // {}) | to_entries[] | select(.value.dirty == true and ((.value.roots // []) | length) == 0 and .value.broken != true) | .key]) as $unclean
	| ((if ($broken | length) > 0 then "; \($broken | join(", ")) holds what an interrupted keep-data installation saved of the old system, and that is damaged: it is not read (--root \($broken[0]) installs onto it without the old system's other volumes, which stay as they are)" else "" end)
	   + (if ($unseen | length) > 0 then "; \($unseen | map(. + " (" + (dev(.).fstype // "?") + ")") | join(", ")) could not be looked at (it cannot be mounted read-only)" else "" end)
	   + (if ($unclean | length) > 0 then "; \($unclean | map(. + " (" + (dev(.).fstype // "?") + ")") | join(", ")) was not unmounted cleanly and is read without its journal: an old system on it may not be seen (mount it once in the rescue system, which replays the journal: mount DEVICE /mnt; umount /mnt; and run again)" else "" end)) as $hints

	# --- the old root: the one old system, or the one --root names
	| (if ($o.root // "") != "" then
		(($o.root | resolve({}; [])) as $x
		 | if $x.how == "found" or $x.how == "ambiguous" then {x: $x, sub: null}
		   else ((($o.root | capture("^(?<d>.+):(?<s>[^:]*)$")) // null) as $c
			| if $c == null then {x: $x, sub: null} else {x: ($c.d | resolve({}; [])), sub: ($c.s | sub("^/+"; ""))} end) end) as $r0
		| if $r0.x.how == "ambiguous" then refuse("--root \($o.root) names several devices (\($r0.x.matches | join(", ")))")
		  elif $r0.x.how != "found" then refuse("--root \($o.root): no such device on this machine")
		  else
			fskey($r0.x.device) as $d | dev($d) as $dd
			| ($cands | map(select(.device == $d))) as $here
			| if (chain($d) | any(dev(.).fstype == "crypto_LUKS")) then refuse("--root \($d) is encrypted (LUKS): an encrypted root is not supported in this version")
			  elif $dd.fstype == "zfs_member" then refuse("--root \($d) is a member of a ZFS pool: a ZFS root is not supported")
			  elif ($here | any(.ram == true)) then ($here | map(select(.ram == true)) | .[0]) + {by: "option", known: true}
			  elif (($dd.fstype // "") | (extfs or . == "xfs" or . == "btrfs")) | not then refuse("--root \($d) holds \($dd.fstype // "no file system"): the root to replace is an ext4, xfs or btrfs file system")
			  else
				(if $r0.sub != null then ($here | map(select(.subvolume == $r0.sub)))
				   elif ($here | length) <= 1 then $here
				   else ($here | map(select(.consistent))) end) as $pick
				| if ($pick | length) == 1 then $pick[0] + {by: "option", known: true}
				  elif ($pick | length) > 1 or ($r0.sub == null and ($here | length) > 1) then
					refuse("--root \($d) holds several old systems (\($here | map(describe) | join(", "))); name the subvolume: --root \($d):SUBVOLUME")
				  elif $r0.sub != null and $r0.sub != "" and ((($f.fs[$d].subvolumes // []) | any(.path == $r0.sub)) | not) then
					refuse("--root \($o.root): \($d) has no subvolume \($r0.sub)")
				  elif $dd.fstype == "btrfs" and $r0.sub == null and (($f.fs[$d].subvolumes // []) | length) > 0 then
					refuse("--root \($d) is a btrfs with subvolumes and no old system at its top; name the subvolume: --root \($d):SUBVOLUME")
				  else {device: $d, subvolume: ($r0.sub // ""), system: "", hostname: "", resume: false, consistent: false, by: "option", known: false} end
			  end
		  end
	   else
		($cands | map(select(.consistent))) as $ok
		| if ($ok | length) == 1 then $ok[0] + {by: "detection", known: true}
		  elif ($ok | length) > 1 then error({refused: "several old systems are on this machine: \($ok | map(describe) | join(", ")); --root DEVICE names the one to replace", candidates: $cands})
		  elif ($cands | length) > 0 then
			# why none of them is the root: the root its fstab names is on several devices, or elsewhere
			([$cands[] | . as $c | rootspec($c) | select(. != null and .how == "ambiguous") | "\(.spec), which the /etc/fstab on \($c | describe) mounts at /, is on several devices here (\(.matches | join(", "))): a copy or a snapshot of a volume is among them"]) as $twice
			| if ($twice | length) > 0 then error({refused: "\($twice | join("; ")): which one is the old root is not certain; --root DEVICE names it\($hints)", candidates: $cands})
			  else error({refused: "an old system's files are on \($cands | map(describe) | join(", ")), but the /etc/fstab there does not mount it at /: the root is not identified; --root DEVICE names it\($hints)", candidates: $cands}) end
		  elif ($luks | length) > 0 then refuse("no old system is found (a file system with /etc/fstab and /etc/os-release), and \($luks | join(", ")) \(if ($luks | length) > 1 then "are LUKS containers" else "is a LUKS container" end), not opened here: an encrypted root is not supported in this version\($hints)")
		  elif ($zfsm | length) > 0 then refuse("no old system is found (a file system with /etc/fstab and /etc/os-release), and \($zfsm | join(", ")) \(if ($zfsm | length) > 1 then "are members of ZFS pools" else "is a member of a ZFS pool" end), not imported here: a ZFS root is not supported; --root DEVICE names a root on another file system\($hints)")
		  else refuse("no old system is found (a file system with /etc/fstab and /etc/os-release); --root DEVICE names the root to replace\($hints)") end
	   end) as $root
	| dev($root.device) as $rd
	| if (chain($root.device) | any(dev(.).fstype == "crypto_LUKS")) then refuse("the old root \($root.device) is encrypted (LUKS): an encrypted root is not supported in this version") else . end
	| if isro($root.device) then refuse("the old root \($root.device) is read-only (a write-protected disk, or blockdev --setro): nothing can be installed onto it") else . end
	| if $rd.usb then refuse("the old root \($root.device) is on a USB or removable device: the installer installs onto none") else . end
	| rootfiles($root) as $R
	| (($R.mdadm_conf // "") | mdconf) as $md
	| (($R.fstab // "") | fstab | to_entries | map(.value + {i: .key})) as $E
	| ($f.fs[$root.device] // {}) as $rfs
	| ($o.keep_root == true) as $keeproot
	| ([$devs[] | select(.fstype == "btrfs" and .uuid == $rd.uuid)] | length) as $rdevs
	| ($E | map(select(.mountpoint == "/"))) as $rootE
	| ($rd.fstype == "btrfs" and $root.subvolume != "") as $subroot
	| if $subroot and $root.known and ($root.resume | not) and (($rootE | length) != 1 or (($rootE[0].options | opt("subvol")) == null and ($rootE[0].options | opt("subvolid")) == null))
	  then refuse("the old root is the btrfs subvolume \($root.subvolume) of \($root.device), which its fstab does not name (the default subvolume): a layout this installer does not read with certainty") else . end
	| if $rd.fstype == "btrfs" and ($subroot | not) and ($keeproot | not) and $rdevs > 1
	  then refuse("the old root is a btrfs over \($rdevs) devices, at its top: it cannot be made anew on one of them; --keep-root keeps the file system") else . end
	# a second attempt: how far the interrupted one came (old: the old root is there; aside: moved aside whole; gone)
	| ((($R.saved // {}).root) // "") as $sroot
	| ((($R.saved // {}).aside) // "") as $saside
	| if $root.resume and $keeproot and $sroot == "gone" then refuse("the interrupted installation replaced the old root on \($root.device) already: --keep-root has nothing left to keep; run it without --keep-root") else . end
	# a device named as the kernel named it: an array the old mdadm.conf names is known by its UUID, the rest
	# by nothing but the name. When the root's own name does not lead to the root, the names here are not
	# the old system's
	| def kn: . as $s | ($s | kernelname) and ($md[$s] == null);
	  (if ($rootE | length) == 1 and ($rootE[0].spec | kn) and ($root.resume | not)
	   then (($rootE[0].spec | resolve($md; [])) as $x | $x.how != "found" or (samefs($x.device; $root.device) | not)) else false end) as $knbad
	| "named by a kernel name, and the kernel names here are not the old system's (its root's, \($rootE[0].spec // "?"), does not lead to the root)" as $knwhy
	# the root made anew: with the file system of the layout; else it stays what it is
	| (if $keeproot or $subroot then $rd.fstype else ($m.root_fs // "ext4") end) as $newfs
	# GRUB reads /boot on the root: a partition, a linear volume or an array, with an ext file system
	| ((($f.lvs // []) | map(select(.path == $root.device) | .segtype) | .[0]) // "") as $rseg
	| ((chain($root.device) | all(dev(.) as $a | $a.type == "part" or $a.type == "disk" or $a.type == "lvm" or ($a | isarray)))
	   and ($rseg == "" or $rseg == "linear" or $rseg == "striped") and (($newfs // "") | extfs)) as $grubroot

	# --- the old crypttab: what the new system opens again
	| (($R.crypttab // "") | crypttab | map(. as $c
		| ($c.source | resolve($md; [])) as $x
		| if $x.how == "ambiguous" then refuse("the old crypttab's \($c.source) (\($c.name)) names several devices here (\($x.matches | join(", ")))") else . end
		| (if $x.device != null then dev($x.device) else null end) as $d
		| ($c.options | opts) as $co
		| (if ($c.keyfile == "none" or $c.keyfile == "-" or $c.keyfile == "") then "passphrase"
		   elif ($c.keyfile | startswith("/dev/")) then "device"
		   elif (($R.keyfiles // []) | any(.path == $c.keyfile)) then (if ($R.opens // {})[$c.name] == false then "wrong" else "file" end)
		   else "elsewhere" end) as $key
		# made anew at every boot: systemd-cryptsetup runs mkswap or mkfs on it, whatever it holds
		| (if ($co | any(. == "swap")) then "swap" elif ($co | any(. == "tmp" or startswith("tmp="))) then "tmp"
		   elif ($c.keyfile | test("^/dev/(u?random|hwrng)$")) and (($d.fstype // "") != "crypto_LUKS") then "a random key" else "" end) as $vol
		| ($c.source | kn) as $k
		# a small file system in front (offset=), which names it: as its documentation has it
		| ($vol != "" and ($co | any(startswith("offset="))) and ($c.source | test("^(UUID|LABEL)=|^/dev/disk/by-(uuid|label)/"))) as $labelled
		| (if $x.how == "none" then null
		   elif $d == null then "\($c.source) is not there"
		   elif $k and $knbad then $knwhy
		   elif $vol != "" then
			(if $d.fstype != null and ($labelled | not) then "it is made anew at every boot (\($vol)), and \($d.path) holds a file system now (\(what($d.path))), which that would overwrite"
			 elif $d.usb then "it is made anew at every boot (\($vol)), and \($d.path) is on a USB or removable device"
			 elif $k and (($d.partuuid // "") == "") then "it is made anew at every boot (\($vol)), and \($c.source) is a kernel name, with no PARTUUID to name it by: the new system could overwrite another device"
			 else null end)
		   elif $d.fstype != "crypto_LUKS" and ($co | any(. == "plain" or . == "tcrypt" or . == "bitlk" or startswith("header=")) | not) then "\($d.path) holds \($d.fstype // "no file system"), not a LUKS container"
		   else null end) as $why
		| $c + {device: $x.device, keep: ($why == null), why: $why, key: $key, volatile: $vol, kn: ($k and $d != null),
			nofail: ($key != "file" and $key != "device" or $x.how == "none")}
		| if .keep and .kn then
			(if $d.fstype == "crypto_LUKS" and (($d.uuid // "") != "") then .source_new = "UUID=" + $d.uuid
			 elif ($d.partuuid // "") != "" then .source_new = "PARTUUID=" + $d.partuuid else . end)
		  else . end)) as $C

	# --- every entry of the old fstab
	| def unusedpath: test("^/(usr|bin|sbin|lib|lib32|lib64|libx32|etc|dev|proc|sys|run)(/|$)") and (test("^/usr/local(/|$)") | not);
	  def asidepath: . == "/var" or . == "/var/lib" or . == "/var/cache";
	  def classify:
		. as $e
		| ($e.spec | resolve($md; ($C | map(.name)))) as $x
		| ($e.spec | test("^(UUID|LABEL|PARTUUID|PARTLABEL)=|^/dev/")) as $isdev
		| (if $x.device != null then dev($x.device) else null end) as $d
		| (($e.spec | kn) and $d != null) as $k
		| def out($a; $n): $e + {device: $x.device, action: $a, note: $n} + (if $k then {kn: true} else {} end);
		  def crypt:
			($C | map(select(.name == $x.name)) | .[0]) as $c
			| if $c.keep then $e + {device: $c.device, action: "keep", crypt: $c.name, nofail: $c.nofail,
				note: ("encrypted: opened by the new system as " + $c.name + ", "
					+ (if $c.key == "file" then "with the key file " + $c.keyfile
					   elif $c.key == "device" then "with a key from " + $c.keyfile
					   elif $c.key == "elsewhere" then "with the key file " + ($c.keyfile | shown_key) + ", which is not on the old root (nofail)"
					   elif $c.key == "wrong" then "with the key file " + $c.keyfile + ", which does not open it now (nofail)"
					   else "with a passphrase (nofail)" end))} + (if $c.volatile != "" then {volatile: $c.volatile} else {} end)
			  else $e + {device: null, action: "drop", note: ("its encrypted volume " + $c.name + " is dropped: " + $c.why)} end;
		  if $e.mountpoint == "/" then out("root"; "")
		  elif $x.how == "ambiguous" then refuse("the old fstab's \($e.spec) (\($e.mountpoint)) names several devices here (\($x.matches | join(", "))): which one is meant is not certain")
		  elif $e.type == "swap" then
			if ($isdev | not) then out("drop"; "a swap file of the old root")
			elif $x.how == "crypt" then crypt
			elif $d == null then out("drop"; "the device is not there")
			elif $k and $knbad then out("drop"; $knwhy)
			elif $d.fstype != "swap" then out("drop"; "\($d.path) holds \($d.fstype // "nothing"), not swap space")
			else out("swap"; "") end
		  elif ($isdev | not) then
			# no device of this machine: a file system of the kernel's own stays where it is; a bind mount or a
			# network file system where the new system has its own is mounted beside it, or not at all
			if ($e.type | pseudo) then out("text"; "")
			elif ($e.mountpoint | asidepath) then out("text"; "at \($e.mountpoint) in the old system: the new system's own is on the root") + {to: ($e.mountpoint + ".old")}
			elif ($e.mountpoint | unusedpath) then out("unused"; "")
			elif $e.type == "zfs" then out("text"; "a ZFS dataset: with nofail") + {nofail: true}
			elif ($e.type | network) or $e.type == "overlay" or ($e.spec | startswith("/")) or ($e.options | opts | any(. == "bind" or . == "rbind")) then out("text"; "")
			else out("text"; "\($e.type): with nofail, the new system may not know it") + {nofail: true, unsure: true} end
		  elif $x.how == "crypt" then crypt
		  elif $d == null then
			if ($C | any(.keep)) and ($e.spec | test("^(UUID|LABEL)=")) then
				$e + {device: null, action: "keep", nofail: true, note: "not found now, perhaps inside an encrypted volume: kept with nofail"}
			else out("drop"; "the device is not there") end
		  elif $k and $knbad then
			if $e.mountpoint == "/boot" then refuse("the old fstab names /boot by a kernel name (\($e.spec)), and the kernel names here are not the old system's (its root's, \($rootE[0].spec), does not lead to the root): what would be formatted as /boot is not certain; name /boot by UUID= in the old /etc/fstab (blkid shows it), or by LABEL=")
			else out("drop"; $knwhy) end
		  elif ($e.type | (extfs or . == "xfs" or . == "btrfs" or . == "vfat")) and $d.fstype != $e.type and ((($e.type | extfs) and (($d.fstype // "") | extfs)) | not) then
			out("drop"; "the old fstab says \($e.type), \($d.path) holds \($d.fstype // "no file system")")
		  elif samefs($d.path; $root.device) then
			if $d.fstype != "btrfs" then refuse("the old fstab mounts the root's own device \($d.path) at \($e.mountpoint) too: not a layout this installer reads with certainty")
			elif ($subroot | not) then refuse("the old root is the top of the btrfs \($root.device), and \($e.mountpoint) is a subvolume of the same file system: not supported in this version (the root as a subvolume of its own is)")
			else subvol_of($e.options; $root.device) as $sv
				| if $sv == $root.subvolume or ($sv | startswith($root.subvolume + "/")) or $sv == "" or $sv == "?" then
					refuse("the old fstab mounts \(if $sv == "" then "the top" else "the subvolume " + $sv end) of the root's btrfs at \($e.mountpoint): it holds or is the root subvolume \($root.subvolume), which is replaced; not a layout this installer reads with certainty")
				  elif $e.mountpoint == "/boot" then
					refuse("the old /boot is the subvolume \($sv) of the root's btrfs: the new /boot would be in the root subvolume, and the old one mounted over it; not supported in this version")
				  else out("keep"; "the subvolume \($sv) of the root's btrfs") end
			end
		  elif $e.mountpoint == "/boot" then (if $d.fstype == "vfat" and $m.efi then out("esp"; "") else out("boot"; "") end)
		  elif $e.mountpoint == "/boot/efi" or $e.mountpoint == "/efi" then
			if $d.fstype != "vfat" then refuse("the old fstab mounts \($d.path) (\($d.fstype // "no file system")) at \($e.mountpoint): not an EFI system partition")
			elif $m.efi then out("esp"; "") else out("keep"; "") end
		  elif ($e.mountpoint | unusedpath) then out("unused"; "")
		  elif ($e.mountpoint | asidepath) then out("aside"; "") + {to: ($e.mountpoint + ".old")}
		  elif (($d.fstype // "") | knownfs) | not then out("keep"; "\($d.fstype // "no file system the installer knows"): with nofail, the new system may not be able to mount it") + {nofail: true, unsure: true}
		  elif $d.usb then out("keep"; "on a USB or removable device: with nofail") + {nofail: true}
		  else out("keep"; "") end;
	  ($E | map(select(.mountpoint != "none" or .type == "swap") | classify)) as $E1
	# an EFI system partition named as the kernel named it must be one by its partition type too
	| ($E1 | map(if .action == "esp" and .kn == true and (dev(.device) | isesp | not) then .action = "drop" | .note = "named by a kernel name, and \(.device) is no EFI system partition by its type" else . end)) as $E1
	# one ESP: the first; a second one stays mounted where it was
	| ($E1 | map(select(.action == "esp")) | .[0]) as $espE
	| ($E1 | map(if .action == "esp" and .i != $espE.i then .action = "keep" else . end)) as $E2
	| ($E2 | map(select(.action == "boot"))) as $bootEs
	| if ($bootEs | length) > 1 then refuse("the old fstab mounts /boot twice") else . end
	# how many entries, the root among them, are on the file system of a device
	| def users($p): [$root.device, ($E2[] | select(.action != "root") | .device // empty)] | map(select(samefs(.; $p))) | length;
	  if ($bootEs | length) == 1 and users($bootEs[0].device) > 1
	  then refuse("the old /boot (\($bootEs[0].device)) is mounted elsewhere by the old fstab too: it cannot be formatted") else . end
	# a /boot too small for the new kernels is left alone, and /boot is on the root, where GRUB reads that
	| (($bootEs | length) == 1 and dev($bootEs[0].device).size_mb < 300) as $bootsmall
	| if $bootsmall and ($grubroot | not) then refuse("the old /boot (\($bootEs[0].device), \(dev($bootEs[0].device).size_mb) MB) is too small for the new system's kernels (300 MB at least), and /boot cannot be on the root instead (GRUB reads it on a partition, a linear volume or an md array with an ext4 file system; this root is \($newfs // "?") on \($root.device)\(if $rseg != "" then ", " + $rseg else "" end)): make a larger /boot in the rescue system first (keep-data changes no partition), or install without --keep-data") else . end
	| ($E2 | map(if .action == "boot" and $bootsmall then .action = "unused" | .note = "too small for the new system's kernels (\(dev(.device).size_mb) MB, 300 MB at least): /boot is on the root" else . end)) as $E2
	| ($E2 | map(select(.action == "boot")) | .[0]) as $bootE
	| (if ($bootEs | length) == 1 then $bootEs[0].device else null end) as $oldboot

	# --- --format: volumes of the old fstab that are formatted too
	| (($o.format // []) | map(if length > 1 then sub("/+$"; "") else . end) | unique) as $fmt
	| ($fmt | map(. as $mp
		| ($E2 | map(select(.mountpoint == $mp))) as $hit
		| if $mp == "/" then (if $keeproot then refuse("--format / and --keep-root contradict each other") else empty end)
		  elif ($hit | length) == 0 then refuse("--format \($mp): the old fstab has no such mountpoint")
		  elif ($hit | length) > 1 then refuse("--format \($mp): the old fstab has it \($hit | length) times")
		  else $hit[0] as $h
			| if $h.action == "boot" then empty
			  elif $h.action == "esp" then refuse("--format \($mp): the EFI system partition is never formatted (other systems' boot loaders may be on it)")
			  elif $h.action == "unused" then refuse("--format \($mp): the new system does not use it; it stays as it is")
			  elif $h.action == "drop" then refuse("--format \($mp): \($h.note)")
			  elif $h.action == "text" then refuse("--format \($mp): not a volume of this machine (\($h.spec | shown_spec), \($h.type))")
			  elif $h.crypt != null or $h.device == null then refuse("--format \($mp): it is encrypted, and the installer opens no encrypted volume")
			  elif $h.kn == true then refuse("--format \($mp): the old fstab names it by a kernel name (\($h.spec)), which may be another device here (\($h.device): \(what($h.device))): it is not formatted; name it by UUID= or LABEL= in the old /etc/fstab")
			  elif samefs($h.device; $root.device) then refuse("--format \($mp): \($h.device) is the root's own file system\(if $subroot then ", of which \($mp) is a subvolume" else "" end): it cannot be formatted")
			  elif users($h.device) > 1 then refuse("--format \($mp): \($h.device) is mounted elsewhere by the old fstab too (subvolumes): it cannot be formatted")
			  elif (dev($h.device).fstype | (extfs or . == "xfs" or . == "btrfs" or . == "vfat")) | not then refuse("--format \($mp): \($h.device) holds \(dev($h.device).fstype); the installer makes ext4 (of ext2 and ext3 too), xfs, btrfs and vfat")
			  elif ([$devs[] | select(.fstype == "btrfs" and .uuid == dev($h.device).uuid)] | length) > 1 then refuse("--format \($mp): a btrfs over several devices cannot be made anew on one")
			  elif isro($h.device) then refuse("--format \($mp): \($h.device) is read-only")
			  elif dev($h.device).usb then refuse("--format \($mp): \($h.device) is on a USB or removable device")
			  elif ($mp | test("\\\\")) then refuse("--format \($mp): a mountpoint with escaped characters is not supported")
			  else $h.i end
		  end)) as $fmti
	# a device the old system named as its kernel did is named by its UUID: the new kernel may name it otherwise;
	# a volume made anew has no subvolumes
	| ($E2 | map(if (.i as $i | $fmti | index($i)) != null then .action = "format" | .fs = (dev(.device).fstype | if extfs then "ext4" else . end) | del(.to) | .options = (.options | without_opt("subvol") | without_opt("subvolid")) else . end)
		| map(if .device != null and .crypt == null and (.spec | kernelname) and ((dev(.device).uuid // "") != "") then .spec_new = "UUID=" + dev(.device).uuid else . end)) as $E3
	# what an entry without a device needs of the old root: the source of a bind mount, the file of a loop
	# mount, the directories of an overlay. Where they are now: on a kept volume, as before; on one that
	# is set aside, under its new name; on the old root or a formatted volume, gone
	| def fate($s):
		([$E3[] | select(.action != "root" and .action != "swap" and .action != "drop" and .action != "unused" and (.mountpoint as $mp | $s == $mp or ($s | startswith($mp + "/"))))] | sort_by(.mountpoint | length) | last) as $h
		| if $h == null then {on: "root"}
		  elif $h.to != null then {on: "aside", path: ($h.to + $s[($h.mountpoint | length):])}
		  elif $h.action == "format" then {on: "format"}
		  else {on: "kept"} end;
	  ($E3 | map(
		if .action != "text" or (.type | pseudo) or (.type | network) then .
		elif .type == "overlay" then
			([((.options | opt("lowerdir")) // "" | split(":") | .[]), ((.options | opt("upperdir")) // empty), ((.options | opt("workdir")) // empty)] | map(select(startswith("/")))) as $dirs
			| ($dirs | map(select(fate(.).on != "kept"))) as $gone
			| if ($gone | length) > 0 then .action = "drop" | .note = "an overlay whose directories (\($gone | join(", "))) were on the old root, or on a volume that is set aside or formatted" else . end
		elif (.spec | test("^/[^/]") | not) then .
		elif (.options | opts | any(. == "bind" or . == "rbind")) then
			fate(.spec) as $w
			| if $w.on == "aside" then .spec_new = $w.path | .source = "aside" elif $w.on == "kept" then . else .source = $w.on end
		else
			fate(.spec) as $w
			| if $w.on == "aside" then .spec_new = $w.path | .source = "aside"
			  elif $w.on == "kept" then .
			  else .action = "drop" | .note = "its file \(.spec | shown_spec) was \(if $w.on == "root" then "on the old root" else "on a volume that is formatted" end)" end
		end)) as $E3
	| ($C | map(select(.keep and .volatile != ""))) as $Cvol

	# --- how the machine boots
	| (if $m.efi then
		(if $espE != null then {device: $espE.device, from: "fstab"}
		 else ([$devs[] | select(isesp and (.usb | not))]) as $esps
			| (disks_of($root.device)) as $rdisks
			| (($esps | map(select(.path as $p | disks_of($p) | any(. as $x | $rdisks | index($x) != null)))) + $esps | .[0]) as $e
			| if $e == null then refuse("this machine boots with UEFI and has no EFI system partition: it cannot be made bootable without repartitioning, which keep-data never does")
			  else {device: $e.path, from: "partition type"} end
		 end)
	   else null end) as $esp
	| if $m.efi and (chain($esp.device) | any(dev(.).fstype == "crypto_LUKS" or dev(.).type == "lvm")) then refuse("the EFI system partition \($esp.device) is not a plain partition") else . end
	| if $m.efi and isro($esp.device) then refuse("the EFI system partition \($esp.device) is read-only: the new boot loader cannot be put there") else . end
	| if $m.efi and ($E3 | any(.action == "format" and samefs(.device; $esp.device))) then refuse("--format \($E3 | map(select(.action == "format" and samefs(.device; $esp.device)) | .mountpoint) | join(", ")): \($esp.device) is the EFI system partition, which is never formatted (other systems' boot loaders may be on it)") else . end
	| if ($m.efi | not) and $m.arch != "amd64" then refuse("this machine does not boot with UEFI: on \($m.arch) the installer has no other way to make it bootable") else . end
	| (if $bootE != null then $bootE.device else $root.device end) as $bootdev
	| if $bootE != null and (chain($bootdev) | any(dev(.).fstype == "crypto_LUKS")) then refuse("the old /boot (\($bootdev)) is encrypted") else . end
	| if $bootE != null and isro($bootdev) then refuse("the old /boot (\($bootdev)) is read-only") else . end
	| if $bootE != null and dev($bootdev).usb then refuse("the old /boot (\($bootdev)) is on a USB or removable device") else . end
	# a /boot the old fstab named as the kernel did is the old /boot when it holds the old system's kernels
	| (($f.boot // {})[$bootdev] // {}) as $bootfacts
	| ((($bootfacts.kernels // []) | map(select(. as $v | ($R.modules // []) | index($v) != null)))) as $bootproof
	| if $bootE != null and $bootE.kn == true and $m.final == true and ($bootproof | length) == 0
	  then refuse("the old fstab names /boot by a kernel name (\($bootE.spec)), which is \($bootdev) here (\(what($bootdev))), and that does not hold the old system's kernels (\(if (($bootfacts.kernels // []) | length) > 0 then "its vmlinuz files are of " + ($bootfacts.kernels | join(", ")) else "no vmlinuz-VERSION is on it" end); the old root has \(if (($R.modules // []) | length) > 0 then "the modules of " + ($R.modules | join(", ")) else "no kernel modules to tell by" end)): it is not formatted; name /boot by UUID= in the old /etc/fstab (blkid shows it), or by LABEL=") else . end
	# GRUB's place on a disk under BIOS: "" when it has one, else what is wrong
	| def biosboot($p): ([$devs[] | select((.ancestors | index($p)) != null and ((.parttype // "") | ascii_downcase) == $biosguid)] | length) > 0;
	  def grubroom($p):
		if dev($p).pttype == "dos" then
			([$devs[] | select(.type == "part" and (.ancestors | index($p)) != null) | .start]) as $s
			| if ($s | length) == 0 or ($s | any(. == null)) then "where its partitions start is not known"
			  elif ($s | min) < 2048 then "its first partition starts at sector \($s | min), which leaves GRUB no room before it (2048 sectors, as partitioning tools have left since 2010)"
			  else "" end
		elif biosboot($p) then ""
		else "a GPT without a BIOS boot partition (or no partition table)" end;
	  (if $m.efi then {must: [], also: [], left: []} else
		(disks_of($bootdev)) as $bd
		| ($bd | map(select(grubroom(.) != ""))) as $bad
		| if ($bd | length) == 0 then refuse("the disk under \($bootdev) is not found: where the boot loader goes is not certain")
		  elif ($bad | length) > 0 then refuse("this machine boots with BIOS, and GRUB has no place on \($bad | map(. + " (" + grubroom(.) + ")") | join(", ")): keep-data changes no partition table, and the new system could not be started")
		  else
			# and every other disk that carries GRUB's boot code now: the BIOS may start any of them
			([$devs[] | select(.type == "disk" and (.usb | not) and $f.mbr[.path] == "grub") | .path | select(. as $p | ($bd | index($p)) == null)]) as $others
			| {must: $bd, also: ($others | map(select(grubroom(.) == ""))), left: ($others | map(select(grubroom(.) != "")))}
		  end
	   end) as $bios

	# --- the root: what becomes of it
	| ($f.usage // {}) as $U
	| (($m.unpacked_mb // 0)) as $need
	| if ($keeproot | not) and ($subroot | not) and $need > 0 and $rd.size_mb < $need * 2
	  then refuse("the old root \($root.device) (\($rd.size_mb) MB) is too small for \($m.os) (\($need) MB unpacked; twice that is needed): grow it in the rescue system first (a logical volume: lvextend -r -L \($need * 2)M \($root.device)), or install without --keep-data") else . end
	| if ($keeproot or $subroot) and $need > 0 and ($U.free_mb != null) and (($U.free_mb + (if $keeproot then 0 else ($U.tree_mb // 0) end)) < $need + 1024)
	  then refuse("the old root \($root.device) has \($U.free_mb) MB free: too little for \($m.os) beside what stays (\($need) MB unpacked and 1024 MB to spare are needed): free or grow it in the rescue system first\(if $keeproot then ", or run without --keep-root" else "" end)") else . end
	| if $keeproot and ($subroot | not) and ((($U.immutable // []) | length) > 0)
	  then refuse("--keep-root: \($U.immutable | join(", ")) at the top of the old root cannot be renamed (chattr +i or +a): the old system could not be moved aside whole; take the attribute off in the rescue system (mount \($root.device) /mnt; chattr -ia /mnt\($U.immutable[0]); umount /mnt) and run again") else . end
	| if $m.efi and ($f.esp[$esp.device] != null) and ($f.esp[$esp.device].error != null) then refuse("the EFI system partition \($esp.device) cannot be read: \($f.esp[$esp.device].error)") else . end
	| if $m.efi and ($f.esp[$esp.device] != null) and (($f.esp[$esp.device].free_mb // 0) < 16) then refuse("the EFI system partition \($esp.device) has \($f.esp[$esp.device].free_mb // 0) MB free: too little for the new boot loader (16 MB); remove what is not needed from it in the rescue system") else . end
	| (($f.esp[($esp.device // "")] // {}).loaders // []) as $loaders
	| (if $subroot then ($rfs.subvolumes // []) | map(.path | select(startswith($root.subvolume + "/"))) else [] end) as $nested
	# a btrfs made anew takes its subvolumes with it: those the system makes by itself go, any other is data
	| (if $rd.fstype == "btrfs" and ($subroot | not) and ($keeproot | not) then (($rfs.subvolumes // []) | map(.path)) else [] end) as $topsubs
	| ($topsubs | map(select(test("^var/lib/(machines|portables)$|^var/lib/(docker|containers/storage)/btrfs/subvolumes/") | not))) as $datasubs
	| if ($datasubs | length) > 0 then refuse("the old root is the top of the btrfs \($root.device), which holds the subvolumes \($datasubs | join(", ")): made anew, the file system would take them with it; --keep-root keeps the file system, and the old system moves into /old-root-DATE") else . end
	# the default subvolume cannot be deleted: the top is the default while the root subvolume is replaced
	| (($rfs.default // "") as $dflt | if $subroot and $dflt != "" and ($dflt == $root.subvolume or (($keeproot | not) and ($dflt | startswith($root.subvolume + "/")))) then {reset: true, restore: ($dflt == $root.subvolume)} else {reset: false, restore: false} end) as $default

	# --- the views of the plan
	| ([(if $keeproot then empty
	     elif $subroot then {device: $root.device, filesystem: "btrfs", mountpoint: "/", how: "subvolume", subvolume: $root.subvolume, size_mb: $rd.size_mb}
	     else {device: $root.device, filesystem: $newfs, mountpoint: "/", how: "mkfs", was: $rd.fstype, uuid: $rd.uuid, label: ($rd.label // ""), size_mb: $rd.size_mb} end),
	    (if $bootE != null then {device: $bootdev, filesystem: "ext4", mountpoint: "/boot", how: "mkfs", was: dev($bootdev).fstype, uuid: dev($bootdev).uuid, label: (dev($bootdev).label // ""), size_mb: dev($bootdev).size_mb} else empty end),
	    ($E3[] | select(.action == "format") | {device: .device, filesystem: .fs, mountpoint: .mountpoint, how: "mkfs", was: dev(.device).fstype, uuid: dev(.device).uuid, label: (dev(.device).label // ""), size_mb: dev(.device).size_mb})]) as $format
	| ([(if $esp != null then {device: $esp.device, filesystem: "vfat", mountpoint: "/boot/efi", uuid: (dev($esp.device).uuid // ""),
			note: ("the EFI system partition" + (if $esp.from != "fstab" then ", found by its partition type" elif $espE.mountpoint != "/boot/efi" then ", at \($espE.mountpoint) in the old system" else "" end)
				+ ": not formatted, the new boot loader is added"
				+ (if ($loaders | length) > 0 then "; the old system's (\($loaders | join(", "))) \(if ($loaders | length) > 1 then "move" else "moves" end) aside on it, with -old-DATE after the name" else "" end))} else empty end),
	    (if $keeproot and ($subroot | not) then {device: $root.device, filesystem: $rd.fstype, mountpoint: "/", uuid: ($rd.uuid // ""), note: "the root file system, not formatted: the new system is unpacked beside the old one, which moves into /old-root-DATE"} else empty end),
	    ($E3[] | select(.action == "swap") | {device: .device, filesystem: "swap", mountpoint: "swap", uuid: (dev(.device).uuid // ""), note: ""}),
	    ($E3[] | select((.action == "keep" or .action == "text") and .volatile == null)
			| {device: .device, filesystem: (if .device != null and (.crypt == null) then (dev(.device).fstype // .type) else .type end), mountpoint: (.to // .mountpoint)}
			+ (if .device != null then {uuid: (dev(.device).uuid // "")} else {} end)
			+ {note: (.note // "")}
			+ (if .action == "text" then {spec: (.spec_new // .spec | shown_spec)} else {} end))]) as $keep
	# what the new system makes anew at every boot, as the old one did: the encrypted swap and /tmp of crypttab
	| ([$Cvol[] | . as $c | {device: .device, filesystem: (if .volatile == "swap" then "swap" else "-" end), mountpoint: (([$E3[] | select(.crypt == $c.name) | .mountpoint] | .[0]) // "-"),
		name: .name, source: (.source_new // .source | shown_spec), options: (.options | shown_crypt_opts), how: .volatile}]) as $volatile
	| ([($E3[] | select(.action == "aside") | {device: .device, filesystem: dev(.device).fstype, from: .mountpoint, mountpoint: .to, uuid: (dev(.device).uuid // ""), how: "mounted"}),
	    (if $keeproot and ($subroot | not) then {device: $root.device, filesystem: $rd.fstype, from: "/", mountpoint: "/old-root-DATE", how: "moved"}
	     elif $keeproot then {device: $root.device, filesystem: "btrfs", from: $root.subvolume, mountpoint: ($root.subvolume + "-old-DATE"), how: "renamed"} else empty end)]) as $aside
	| ([$E3[] | select(.action == "unused") | {device: .device, filesystem: (if .device != null then dev(.device).fstype else .type end), mountpoint: .mountpoint}
		+ (if .device != null then {uuid: (dev(.device).uuid // "")} else {spec: (.spec | shown_spec)} end) + (if (.note // "") != "" then {note: .note} else {} end)]) as $unused
	| ([$E3[] | select(.action == "drop") | {spec: (.spec | shown_spec), mountpoint: .mountpoint, reason: .note}]) as $dropped
	| ([$root.device, ($esp.device // empty), ($E3[] | select(.action != "drop") | .device // empty), ($C[] | select(.keep) | .device // empty)] | map(fskey(.)) | unique) as $used
	| ([$devs[].ancestors[]] | unique) as $parents
	| ([$devs[] | select(.path as $p | ($parents | index($p)) == null and ($used | index(fskey($p))) == null)
		| select((.type == "disk" and .fstype == null and .pttype != null) | not)
		| . as $d
		| {device: .path, filesystem: (.fstype // ""), label: (.label // ""), size_mb: .size_mb,
		   note: (if .fstype == "zfs_member" then "a member of the ZFS pool \(.label // "?")"
			  elif .fstype == "crypto_LUKS" then "a LUKS container the old crypttab does not open"
			  elif .fstype == "LVM2_member" then "an LVM physical volume without volumes"
			  elif .fstype == "linux_raid_member" then "a member of an md array that is not assembled"
			  elif ((.parttype // "") | ascii_downcase) == $biosguid then "the BIOS boot partition"
			  elif .fstype == null then "no file system"
			  elif ($cands | any(.device == $d.path and (.consistent | not))) then "holds an operating system's files, whose fstab names another root"
			  elif ($cands | any(.device == $d.path)) then "holds another old system"
			  elif .usb then "on a USB or removable device"
			  else "" end)}]) as $untouched
	| (if $keeproot then [] else
		[($U.usage // [])[] | select(if (.path | test("^/(etc|root|home/[^/]+)$")) then true
			elif (.path | test("^/(var/|usr/local$|mnt$|media$)")) then .kb >= 65536 else .kb >= 1024 end)
		 | {path: .path, mb: ((.kb + 1023) / 1024 | floor)}] | sort_by(.path) end) as $lost
	| ([$devs[] | select(.fstype == "zfs_member")] | {members: map(.path), pools: (map(.label // "?") | unique)}) as $zfs
	| ($m.os | test("^ubuntu-")) as $ubuntu
	| ([$E3[] | select(.action == "keep" or .action == "text" or .action == "aside" or .action == "format")]) as $live
	| ((if ($C | any(.keep)) then ["cryptsetup"] else [] end)
	   + (if ($zfs.members | length) > 0 and $ubuntu then ["zfsutils-linux"] else [] end)
	   + (if ((($f.lvs // []) | map(select(.segtype | test("thin")) | .path)) as $thin | ([$root.device, $bootdev, ($live[] | .device // empty)] | any(. as $p | $thin | index($p) != null))) then ["thin-provisioning-tools"] else [] end)
	   + (if ($live | any(.type == "nfs" or .type == "nfs4")) then ["nfs-common"] else [] end)
	   + (if ($live | any(.type == "cifs" or .type == "smb3")) then ["cifs-utils"] else [] end)) as $packages
	# the volumes the home directories lie on: those the installer mounts for the users' section, and those
	# it cannot (encrypted, of the network, of ZFS, of a file system it does not know, read-only), which hide
	# what it makes on the root once the new system mounts them
	| ([$E3[] | select(.action == "keep" and .device != null and .crypt == null and .unsure != true and (.mountpoint | test("^/(home|root)(/|$)"))) | select(isro(.device) | not)]) as $homes
	| ([$E3[] | select((.action == "keep" or .action == "text") and ((.to // .mountpoint) | test("^/(home|root)(/|$)")) and (.i as $i | ($homes | map(.i) | index($i)) == null))]) as $hidden
	| ($ubuntu and ($zfs.members | length) > 0) as $zfson
	# the bind mounts whose source went with the old root or a formatted volume: an empty directory in its place
	| ([$E3[] | select(.action == "text" and (.source == "root" or .source == "format"))]) as $binds
	| ([$devs[] | select(isesp and .path != ($esp.device // ""))
		| select(.path as $p | ($E3 | any(.device == $p)) | not) | .path]) as $otheresp
	# a second attempt after an interrupted one: what the first plan kept, formatted or set aside and this one does not
	| def mounted: [(.format // [])[], (.keep // [])[], (.aside // [])[], (.volatile // [])[] | .mountpoint | select(. != "/" and (test("DATE$") | not))];
	  (if $root.resume and $R.first != null then
		(({format: $format, keep: $keep, aside: $aside, volatile: $volatile} | mounted) as $now
		 | reduce $now[] as $x ($R.first | mounted; index($x) as $i | if $i == null then . else del(.[$i]) end))
	   else [] end) as $missing
	| ($root.resume and (($missing | length) > 0 or $R.first == null)) as $shrunk

	| ([
		(if ($root.known | not) then "\($root.device) holds no old system (no /etc/fstab and /etc/os-release): it becomes the root because --root says so, and no other volume is mounted in the new system" else empty end),
		(if $root.known and ($root.consistent | not) and ($root.resume | not) then "the /etc/fstab on \($root.device) does not mount it at /: it is the root because --root says so" else empty end),
		(if $root.resume then "\($root.device) \(if $root.ram == true then "was being formatted by a keep-data installation that failed: the old system's fstab is the one this rescue system still has in memory" else "holds an interrupted keep-data installation: the old system's fstab is the one saved there" end)" else empty end),
		(if $shrunk then "this plan keeps less than the one the interrupted installation was confirmed with: \(if ($missing | length) > 0 then ($missing | join(", ")) + " \(if ($missing | length) > 1 then "are" else "is" end) not in it any more" else "that plan was not saved" end); what the old fstab named there is not found now. Look at it before you confirm" else empty end),
		(if $root.resume and ($keeproot | not) and ($subroot | not) and $saside != "" and $sroot != "gone" then "the interrupted installation was moving the old system into /\($saside) (--keep-root): without --keep-root it is lost with the root now" else empty end),
		(if $U.dirty == true then "the old root \($root.device) was not unmounted cleanly: it is read as the disk has it, without its journal; what the old system wrote last may be missing here" else empty end),
		(if $knbad then "the old fstab names its root as its kernel did (\($rootE[0].spec)), and that name does not lead to the root here: the kernel names of this rescue system are not the old system's, and every other entry named that way is dropped" else empty end),
		($cands[] | select(.device != $root.device or .subvolume != $root.subvolume)
			| if .device == $root.device and $saside != "" and .subvolume == $saside then "\(describe) is the old system, which the interrupted installation set aside: left as it is"
			  else "\(describe) holds an operating system's files too\(if .consistent then "" else ", a copy or snapshot whose fstab names another root" end): left as it is" end),
		($unseen[] | "\(.) (\(dev(.).fstype // "?")) could not be looked at (it cannot be mounted read-only): no old system was looked for on it"),
		($broken[] | select(. != $root.device) | "\(.) holds what an interrupted keep-data installation saved, damaged: it is not read"),
		($E3[] | select(.kn == true and .action != "drop" and .action != "root")
			| "\(.spec) (\(.mountpoint)) is named as the old system's kernel named it; here that is \(.device) (\(what(.device))): \(if .action == "boot" then "it holds the old system's kernels (\($bootproof | join(", "))), so it is the old /boot" elif .action == "esp" then "it is an EFI system partition by its type" else "taken for the volume meant, and named by its UUID from now on" end)"),
		($dropped[] | "\(.spec) (\(.mountpoint)) of the old fstab is dropped: \(.reason)"),
		($C[] | select(.keep | not) | "\(.name) of the old crypttab is dropped: \(.why)"),
		($C[] | select(.keep and .kn) | "\(.name) of the old crypttab names \(.source) as the old system's kernel did; here that is \(.device) (\(what(.device)))\(if .source_new != null then ": named \(.source_new) from now on" else "" end)"),
		($C[] | select(.keep and .nofail and .volatile == "") | "the encrypted volume \(.name) \(if .key == "passphrase" then "asks for a passphrase" elif .key == "wrong" then "is not opened by its key file (\(.keyfile))" elif .key == "elsewhere" then "has its key (\(.keyfile | shown_key)) outside the old root" else "is a file (\(.source | shown_spec)), which may not be there at boot" end): nofail in crypttab and fstab, so that the new system boots without it; open it after the boot (systemctl start systemd-cryptsetup@\(.name))"),
		($Cvol[] | "\(.name) of the old crypttab (\(.source_new // .source | shown_spec), \(.volatile)) is made anew at every boot of the new system, as it was by the old one: whatever \(.device) holds then is overwritten"),
		(if ($nested | length) > 0 and ($keeproot | not) then "the subvolumes inside the root subvolume go with it: \($nested | join(", "))" else empty end),
		(if ($topsubs | length) > 0 then "the subvolumes of the old root's btrfs go with it, which is made anew: \($topsubs | join(", "))" else empty end),
		(if $default.reset and $keeproot then "the root subvolume \($root.subvolume) is the default subvolume of \($root.device): the new \($root.subvolume) becomes the default (the old one, renamed, would be mounted in its place)"
		 elif $default.reset then "the root subvolume \($root.subvolume) \(if $default.restore then "is" else "holds" end) the default subvolume of \($root.device), which cannot be deleted: the default is the top of the file system while the root subvolume is replaced\(if $default.restore then ", and the new \($root.subvolume) after" else ", and stays that" end)" else empty end),
		(if $bootsmall then "the old /boot (\($oldboot), \(dev($oldboot).size_mb) MB) is too small for the new system's kernels (300 MB at least): it is left as it is, and /boot is on the root" else empty end),
		(if ($zfs.members | length) > 0 then
			(if $ubuntu then "ZFS: \($zfs.members | join(", ")) (\($zfs.pools | join(", "))) \(if ($zfs.members | length) > 1 then "are" else "is" end) left as \(if ($zfs.members | length) > 1 then "they are" else "it is" end); zfsutils-linux is installed, and the pools are imported at boot\(if ($R.hostid // "") != "" then " (the old /etc/hostid is carried over)" else "" end)"
			 else "ZFS: \($zfs.members | join(", ")) (\($zfs.pools | join(", "))) \(if ($zfs.members | length) > 1 then "are" else "is" end) left as \(if ($zfs.members | length) > 1 then "they are" else "it is" end); \($m.os) has no ZFS packaged with its kernel: install it and import the pools yourself\(if ($R.hostid // "") != "" then " (the old /etc/hostid is carried over)" else "" end)" end)
		 else empty end),
		(if ($homes | length) > 0 then "\($homes | map(.mountpoint) | join(", ")) is kept: the profile's users get their home directories and keys there; a home directory that is there already goes to the user of its name (its files change owner where the user's ID differs), its authorized_keys is replaced (the old one saved beside it)" else empty end),
		($hidden[] | "\(.to // .mountpoint) is kept and not mounted by the installer (\(if .crypt != null then "encrypted" elif .device == null then .type else "a file system or device it does not write to" end)): the profile's users' home directories and keys are made on the root, where it hides them once it is mounted"),
		(if ($hidden | length) > 0 or $zfson then "the profile's users' keys are also in /etc/ssh/authorized_keys/NAME, which the new system's sshd reads besides (sshd_config.d/20-ump-keep-data.conf): they get in whatever \(if ($hidden | length) > 0 then ($hidden | map(.to // .mountpoint) | join(", ")) else "a ZFS dataset mounted over /home or /root" end) holds" else empty end),
		(if ($otheresp | length) > 0 then "other EFI system partitions (\($otheresp | join(", "))) are left as they are: a firmware that starts from one of them finds the old boot loader" else empty end),
		(if $esp != null and (($f.esp[$esp.device] // {}).fallback == true) then "EFI/BOOT on the EFI system partition holds a boot loader now, whichever system put it there: the new system's replaces it" else empty end),
		(if ($loaders | any(ascii_downcase == "efi/systemd")) then "the old system's systemd-boot moves aside with its entries (/loader on the EFI system partition, which another system that starts through it shares)" else empty end),
		($binds[] | "the source \(.spec | shown_spec) of the bind mount at \(.mountpoint) was \(if .source == "root" then "on the old root" else "on a volume that is formatted" end): the new system gets an empty directory there, so that the mount does not fail\(if .source == "root" and $keeproot then " (the old one is under /old-root-DATE)" else "" end)"),
		($E3[] | select(.action == "text" and .source == "aside") | "\(.spec | shown_spec) of the entry at \(.mountpoint) is on a volume that is set aside: the entry names \(.spec_new | shown_spec) from now on"),
		($E3[] | select(.action != "drop" and .unsure == true) | "\(.device // (.spec | shown_spec)) (\(.mountpoint)) is \(if .device != null then (dev(.device).fstype // "of no file system the installer knows") else .type end), which the new system may not be able to mount: kept with nofail, so that it boots without it"),
		($E3[] | select(.action == "text" and .type == "zfs" and ($zfson | not)) | "\(.spec | shown_spec) (\(.mountpoint)) is a ZFS dataset, and the new system has no ZFS: kept with nofail"),
		($E3[] | select(.action == "unused" and .device == null) | "\(.spec | shown_spec) (\(.mountpoint), \(.type)) of the old fstab is not mounted by the new system, whose own \(.mountpoint) is on the root"),
		($E3[] | select(.action == "text" and .to != null) | "\(.spec | shown_spec) (\(.mountpoint), \(.type)) of the old fstab is mounted at \(.to): the new system's own \(.mountpoint) is on the root"),
		(if ($live | any(.type == "nfs" or .type == "nfs4" or .type == "cifs" or .type == "smb3")) then "network file systems are kept as the old fstab has them; nfs-common or cifs-utils is installed for them on Ubuntu and Debian" else empty end),
		(if $keeproot and $bootE == null and (($U.features // "") != "") and ($m.os | test("^(ubuntu-2[02]\\.|debian-1[012]$)")) then "the root file system has the ext4 features \($U.features), which the GRUB of \($m.os) cannot read, and /boot is on it: the new system may not boot" else empty end),
		($bios.left[] | "\(.) carries GRUB's boot code now and has no place for the new one (\(grubroom(.))): it is left as it is, and a BIOS that starts from it finds the old boot loader"),
		(($f.lvs // [])[] | select(.active != "active") | "the logical volume \(.path) is not active here (\(.segtype)): what is on it is not seen")
	  ]) as $warnings

	# (the image is in the plan, and so in its hash: what is confirmed is this image on these disks)
	| {version: 1, os: $m.os, image: ($m.image // {version: "", sha256: ""}), firmware: (if $m.efi then "uefi" else "bios" end), arch: $m.arch,
	   options: {root: ($o.root // ""), keep_root: $keeproot, format: $fmt}}
	  + (if $root.resume then {resumed: true} else {} end) + (if $shrunk then {shrunk: true} else {} end)
	  + {old: {system: $root.system, hostname: $root.hostname, fstab_sha256: ($R.fstab_sha256 // "")},
	   root: ({device: $root.device, subvolume: $root.subvolume, filesystem: $newfs, was: $rd.fstype, uuid: ($rd.uuid // ""), size_mb: $rd.size_mb, by: $root.by}
		+ (if $root.known then {} else {known: false} end)
		+ (if ($keeproot or $subroot) and $U.free_mb != null then {free_mb: $U.free_mb} else {} end)),
	   candidates: $cands,
	   boot: {esp: ($esp.device // ""), boot: (if $bootE != null then $bootdev else "" end), bios_disks: ($bios.must + $bios.also), bios_optional: $bios.also,
		disk: ((disks_of($esp.device // $bootdev))[0] // ""), disks: ([$root.device, $bootdev, ($esp.device // empty)] | map(disks_of(.)[]) | unique)},
	   format: $format, keep: $keep, volatile: $volatile, aside: $aside, unused: $unused, untouched: $untouched, dropped: $dropped, lost: $lost,
	   crypttab: ($C | map(select(.keep) | {name, device, source: (.source_new // .source | shown_spec), keyfile: (.keyfile | shown_key), options: (if .nofail then (.options | with_opt("nofail")) else .options end | shown_crypt_opts)})),
	   packages: $packages, warnings: $warnings,
	   entries: ($E3 | map({spec: (.spec | shown_spec), mountpoint, type, options: (.options | shown_opts), device, action})),
	   private: {entries: $E3, crypttab: $C, keyfiles: ($R.keyfiles // []), hostid: ($R.hostid // ""), zpool_cache: ($R.zpool_cache // false),
		root_entry: (if ($keeproot or $subroot) and ($rootE | length) == 1 then $rootE[0] else null end),
		loaders: $loaders,
		# what a boot loader of the old system names its root or /boot by: the file system, the volume, the
		# array, or the partition's number on the disk it was started from (GRUB's "(,gpt3)/grub")
		loader_ids: ([$root.device, ($oldboot // $root.device)] | unique | map(. as $p
			| (dev($p).uuid // empty),
			  ((($f.lvs // []) | map(select(.path == $p) | .uuid) | .[0]) // empty | select(. != "")),
			  (dev($p).ancestors[] | dev(.) | select(.fstype == "linux_raid_member") | (.uuid // "") | norm_uuid | select(. != "") | "mduuid/" + .),
			  (if $esp != null and dev($p).type == "part" and (disks_of($p) == disks_of($esp.device)) then
				((dev($p).partn // ((dev($p).kname | capture("(?<n>[0-9]+)$").n) // empty)) | tostring) as $n
				| (if dev($p).pttype == "dos" then ",msdos" else ",gpt" end) + $n + ")"
			   else empty end)) | unique),
		binds: ($binds | map(.spec)), md: ([$devs[] | select(isarray)] | length > 0),
		zfs: $zfson, homes: ($homes | map(.i)), keys_outside: (($hidden | length) > 0 or $zfson),
		default: $default, saved: {root: $sroot, aside: $saside}, ram: ($root.ram == true),
		labels: ($format | map(select(.how == "mkfs") | . as $r | {key: $r.device, value: (($r.label // "") | fits($r.filesystem))}) | from_entries),
		# the old fstab as a second attempt reads it: a device named as the kernel named it, and one that is
		# formatted (whose label may go), by the UUID it has now
		resolved: ([$E3[] | select(.device != null and .crypt == null and ((dev(.device).uuid // "") != "") and ((.spec | kernelname) or .action == "boot" or .action == "format"))
			| {spec, mountpoint, to: ("UUID=" + dev(.device).uuid)}]),
		rw: ([$format[].device, $root.device, $bootdev, ($esp.device // empty), ($homes[] | .device)] | map(chain(.)[]) | map(select(dev(.) | isarray)) | unique)}};
# the plan as people read it, a line each
def text:
	def pad($n): . + ([range(0; $n - length)] | map(" ") | join(""));
	def fsname: .filesystem | if . == null or . == "" then "-" else . end;
	([.format[], .keep[], .volatile[], .aside[], .unused[], .untouched[] | (.device // .spec // "-") | length] | max // 0) as $w
	| ([.format[], .keep[], .volatile[], .aside[], .unused[], .untouched[] | fsname | length] | max // 0) as $v
	| def row: "  \((.device // .spec // "-") | pad($w))  \(fsname | pad($v))  \(.mountpoint)";
	  def note: if (.note // "") != "" then "  (\(.note))" else "" end;
	"keep-data: the old system\(if .old.system != "" then " " + .old.system else "" end)\(if .old.hostname != "" then " (" + .old.hostname + ")" else "" end) on \(.root.device)\(if .root.subvolume != "" then ", subvolume " + .root.subvolume else "" end)\(if .root.by == "option" then " (--root)" else "" end)\(if .resumed == true then ", after an interrupted installation" else "" end); \(.firmware | ascii_upcase) firmware; the layout of the profile is not applied, no disk is wiped or partitioned",
	"FORMAT (what is on them is lost)",
	(.format[] | row + (if .how == "subvolume" then "  (the subvolume \(.subvolume) is deleted and made anew; the rest of the file system stays)"
		else "  (\(.size_mb | size)\(if (.was // "") != "" and .was != .filesystem then ", was " + .was else "" end)\(if (.label // "") != "" then ", label " + .label else "" end))" end)),
	(if (.format | length) == 0 then "  nothing" else empty end),
	"KEEP (as they are, mounted where they were)",
	(.keep[] | row + note),
	(if (.keep | length) == 0 then "  nothing" else empty end),
	(if (.volatile | length) > 0 then "MADE ANEW AT EVERY BOOT (crypttab: what is on them is overwritten each time the new system starts, as the old one did)",
		(.volatile[] | row + "  (\(.name): \(.source), \(.options))") else empty end),
	(if (.aside | length) > 0 then "ASIDE (kept, under another name)", (.aside[] | "  \(.device | pad($w))  \(fsname | pad($v))  \(.from) -> \(.mountpoint)  (\(.how))") else empty end),
	(if (.unused | length) > 0 then "UNUSED (left as they are, not mounted by the new system)", (.unused[] | row + note) else empty end),
	(if (.untouched | length) > 0 then "UNTOUCHED (not in the old fstab: left as they are)", (.untouched[] | "  \(.device | pad($w))  \(fsname | pad($v))  \(.size_mb | size)\(if .label != "" and .filesystem != "zfs_member" then "  " + .label else "" end)" + note) else empty end),
	(if .options.keep_root then empty else "LOST (on the old root, beyond the system itself)", (.lost[] | "  \(.path)  \(.mb | size)"), (if (.lost | length) == 0 then "  nothing found" else empty end) end),
	(if (.boot.bios_disks | length) > 0 then "BOOT LOADER (BIOS): \(.boot.bios_disks - .boot.bios_optional | join(", "))\(if (.boot.bios_optional | length) > 0 then "; and \(.boot.bios_optional | join(", ")), which \(if (.boot.bios_optional | length) > 1 then "carry" else "carries" end) GRUB now (tried: a failure there is a warning)" else "" end)" else empty end),
	(if (.packages | length) > 0 then "PACKAGES (installed for what is kept): \(.packages | join(", "))" else empty end),
	(if (.warnings | length) > 0 then "WARNINGS", (.warnings[] | "  " + .) else empty end);
JQ

# kd_jq FILTER: the plan's program over stdin
kd_jq() { local f="$1"; shift; jq -c "$@" "$KD_JQ $f"; }

# kd_refused WHY [JSON]: the refusal as the plan's JSON; ends kd_build with 9
kd_refused() {
	local more="${2:-}"
	[ -n "$more" ] || more='{}'
	jq -c --arg why "$1" '{version: 1, refused: $why} + .' <<< "$more"
	exit 9
}

# kd_build: the plan as JSON, with what only the installer needs under
# private and its hash (sha256 of the rest, keys sorted); status 9 and
# {refused: why} when the installer refuses the machine. Reads only.
kd_build() {
	local lsblk fs='{}' roots='{}' links='{}' mbr='{}' esp='{}' boot='{}' usage=null lvs facts plan dev fstype info rinfo sub key path disk root rsub rfs ids e pass ram rdev=""
	lsblk="$(kd_fact_lsblk)"
	jq -e '.blockdevices | length > 0' >/dev/null <<< "$lsblk"
	# an installation that failed here while it formatted the root: what it held of the old system is in memory
	ram="$(kd_fact_ram)"
	if [ -n "$ram" ]; then
		rdev="$(jq -r .device <<< "$ram")"
		rinfo="$(kd_fact_root_ram)"
		fs="$(jq -c '{(.device): {roots: [{subvolume, system, hostname, resume: true, ram: true}], subvolumes: [], default: ""}}' <<< "$ram")"
		roots="$(printf '%s\n' "$ram" "$rinfo" | jq -c -s --arg sum "$(jq -j '.fstab // ""' <<< "$rinfo" | sha256sum | cut -d' ' -f1)" '{(.[0].device + "\t" + .[0].subvolume): (.[1] + {fstab_sha256: $sum})}')"
	fi
	while IFS=$'\t' read -r dev fstype; do
		[ -n "$dev" ] && [ "$dev" != "$rdev" ] || continue
		info="$(kd_fact_fs "$dev" "$fstype")"
		fs="$(printf '%s\n' "$fs" "$info" | jq -c -s --arg d "$dev" '.[0] + {($d): .[1]}')"
		while IFS= read -r sub; do
			sub="${sub#=}"
			rinfo="$(kd_fact_root "$dev" "$sub" "$fstype")"
			roots="$(printf '%s\n' "$roots" "$rinfo" | jq -c -s --arg k "$dev"$'\t'"$sub" --arg sum "$(jq -j '.fstab // ""' <<< "$rinfo" | sha256sum | cut -d' ' -f1)" '.[0] + {($k): (.[1] + {fstab_sha256: $sum})}')"
		done < <(jq -r '(.roots // [])[] | "=" + (.subvolume // "")' <<< "$info")
	done < <(kd_jq 'devices | filesystems | map(select(.mountpoints | length == 0)) | .[] | [.path, .fstype] | @tsv' -r <<< "$lsblk")
	if [ "$efi" = 0 ]; then
		while IFS= read -r disk; do
			[ -n "$disk" ] || continue
			mbr="$(jq -c --arg d "$disk" --arg v "$(kd_fact_mbr "$disk")" '.[$d] = $v' <<< "$mbr")"
		done < <(kd_jq 'devices | .[] | select(.type == "disk") | .path' -r <<< "$lsblk")
	fi
	lvs="$(kd_fact_lvs | jq -R -s -c 'split("\n") | map(select(. != "") | split("|") | {path: .[0], segtype: (.[1] // ""), active: (.[2] // ""), uuid: (.[3] // "")})')"
	for pass in 1 2; do
		# what the fields of the old fstab and crypttab under /dev lead to here
		while IFS= read -r path; do
			[ -n "$path" ] || continue
			jq -e --arg s "$path" 'has($s)' >/dev/null <<< "$links" || links="$(jq -c --arg s "$path" --arg p "$(kd_fact_realpath "$path")" '.[$s] = $p' <<< "$links")"
		done < <({ jq -r '.[] | (.fstab // ""), (.crypttab // "")' <<< "$roots" | awk '$1 !~ /^#/ {print $1; print $2}'; printf '%s\n' "$keep_root_arg" "${keep_root_arg%:*}"; } | grep '^/dev/' | sort -u || true)
		facts="$(printf '%s\n' "$lsblk" "$fs" "$roots" "$links" "$mbr" "$esp" "$usage" "$lvs" "$boot" | jq -c -s \
			--argjson efi "$([ "$efi" = 1 ] && echo true || echo false)" --arg arch "$arch" --arg os "$os" --argjson final "$([ "$pass" = 2 ] && echo true || echo false)" \
			--arg image_version "${image_version:-}" --arg image_sum "${want_sum:-}" \
			--argjson unpacked "${unpacked_mb:-0}" --arg root_fs "$(kd_root_fs)" --arg root "$keep_root_arg" --argjson keep_root "$([ "$keep_root" = 1 ] && echo true || echo false)" \
			--argjson format "$(printf '%s\n' "${keep_format[@]:-}" | jq -R -s -c 'split("\n") | map(select(. != ""))')" \
			'{machine: {efi: $efi, arch: $arch, os: $os, image: {version: $image_version, sha256: $image_sum}, unpacked_mb: $unpacked, root_fs: $root_fs, final: $final}, options: {root: $root, keep_root: $keep_root, format: $format},
			  lsblk: .[0], fs: .[1], roots: .[2], links: .[3], mbr: .[4], esp: .[5], usage: .[6], lvs: .[7], boot: .[8]}')"
		plan="$(kd_jq 'try plan catch (if type == "object" and has("refused") then . else error end)' <<< "$facts")"
		if jq -e 'has("refused")' >/dev/null <<< "$plan"; then
			kd_refused "$(jq -r .refused <<< "$plan")" "$(jq -c 'del(.refused)' <<< "$plan")"
		fi
		[ "$pass" = 1 ] || break
		# the root is known: what it holds, what a separate /boot holds, and what is on the ESP
		root="$(jq -r .root.device <<< "$plan")"; rsub="$(jq -r .root.subvolume <<< "$plan")"; rfs="$(jq -r '.root.was // ""' <<< "$plan")"
		key="$root"$'\t'"$rsub"
		if ! jq -e --arg k "$key" 'has($k)' >/dev/null <<< "$roots"; then
			info="$(kd_fact_root "$root" "$rsub" "$rfs")"
			roots="$(printf '%s\n' "$roots" "$info" | jq -c -s --arg k "$key" --arg sum "$(jq -j '.fstab // ""' <<< "$info" | sha256sum | cut -d' ' -f1)" '.[0] + {($k): (.[1] + {fstab_sha256: $sum})}')"
		fi
		usage="$(kd_fact_usage "$root" "$rsub" "$rfs" "$([ "$keep_root" = 1 ] && echo 0 || echo 1)")"
		e="$(jq -r .boot.boot <<< "$plan")"
		if [ -n "$e" ]; then
			boot="$(kd_fact_boot "$e" "$(jq -r --arg d "$e" '[.format[] | select(.device == $d) | .was // ""][0] // ""' <<< "$plan")" | jq -c --arg d "$e" '{($d): .}')"
		fi
		e="$(jq -r .boot.esp <<< "$plan")"
		if [ -n "$e" ]; then
			mapfile -t ids < <(jq -r '.private.loader_ids[]' <<< "$plan")
			esp="$(kd_fact_esp "$e" "${ids[@]}" | jq -c --arg d "$e" '{($d): .}')"
		fi
	done
	jq -c --arg hash "$(jq -cS 'del(.private)' <<< "$plan" | sha256sum | cut -d' ' -f1)" '. + {hash: $hash}' <<< "$plan"
}

# kd_root_fs: the file system of a root made anew: the one the profile's
# layout gives /, where that is one the installer makes; else ext4
kd_root_fs() {
	jq -r '[(.layout.parts // [])[] | select(.mountpoint == "/") | .filesystem] | if length == 1 and (.[0] == "ext4" or .[0] == "xfs" or .[0] == "btrfs") then .[0] else "ext4" end' <<< "$spec"
}

# kd_public: the plan as others get it (--plan, the record), without what
# only the installer needs
kd_public() { jq 'del(.private)' <<< "$kd_plan"; }

# kd_text: the plan as people read it
kd_text() { kd_jq 'text' -r <<< "$kd_plan"; }

# kd_fact_uuid DEV: the UUID of what is on a device now
kd_fact_uuid() { blkid -s UUID -o value "$1" 2>/dev/null || true; }

# kd_new_uuid FS: a UUID for a file system that is made anew, as blkid
# will show it: known before mkfs runs, so that what is saved for a
# second attempt can name the new file system
kd_new_uuid() {
	local h
	case "$1" in
	vfat) h="$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n' | tr a-f A-F)"; printf '%s-%s\n' "${h:0:4}" "${h:4:4}" ;;
	*) cat /proc/sys/kernel/random/uuid ;;
	esac
}

# kd_cleanup: nothing of the old system stays mounted, and no key stays in
# memory, unless memory is the only place the old system's files are in
# (an installation that failed while it formatted the root: the next run
# in this rescue system reads them there)
kd_cleanup() {
	local m
	for m in "$KD_LOOK" "$KD_DIR/top"; do
		if mountpoint -q "$m" 2>/dev/null; then umount "$m" 2>/dev/null || umount -l "$m" 2>/dev/null || true; fi
	done
	if [ -s "$KD_DIR/read-only" ]; then blockdev --setrw "$(cat "$KD_DIR/read-only")" 2>/dev/null || true; rm -f "$KD_DIR/read-only"; fi
	[ -e "$KD_DIR/unsaved" ] || rm -rf "${KD_DIR:?}/old"
	return 0
}

# kd_detect: the plan into kd_plan; a refusal ends the run with status 2,
# after the plan file (--plan) got it
kd_detect() {
	local rc
	mkdir -p "$KD_DIR"; chmod 700 "$KD_DIR"
	log "keep-data: looking for the old system (read-only: nothing is written)"
	udevadm settle 2>/dev/null || true
	# arrays and volume groups the rescue system did not bring up by
	# itself: arrays read-only, so that nothing is synchronised or marked
	mdadm --assemble --scan --readonly >/dev/null 2>&1 || true
	udevadm settle 2>/dev/null || true
	vgchange -ay >/dev/null 2>&1 || true
	udevadm settle 2>/dev/null || true
	# (a refusal is no failure for the trap that reports failed commands)
	dying=1; set +e; ( set -e; kd_build ) > "$KD_DIR/plan.json"; rc=$?; set -e; dying=""
	kd_cleanup
	case "$rc" in
	0) kd_plan="$(cat "$KD_DIR/plan.json")" ;;
	9)
		kd_plan="$(cat "$KD_DIR/plan.json")"
		[ -n "$(jq -r '.refused // empty' <<< "$kd_plan" 2>/dev/null)" ] || die "keep-data: the machine's storage could not be read"
		if [ -n "$plan_file" ]; then kd_public > "$plan_file"; fi
		echo "install.sh: keep-data: refused: $(jq -r .refused <<< "$kd_plan")" >&2
		exit 2 ;;
	2) exit 2 ;;
	*) die "keep-data: the machine's storage could not be read (status $rc)" ;;
	esac
}

# kd_confirmed: the plan is the one that was confirmed, or nothing is written
kd_confirmed() {
	local hash
	hash="$(jq -r .hash <<< "$kd_plan")"
	if [ "$confirm" != "$hash" ]; then
		echo "install.sh: keep-data: refused: the plan (above, $hash) is not the one that was confirmed ($confirm): the disks, the options or the image on the storage changed since; look at it again and confirm it" >&2
		exit 2
	fi
}

# kd_may_format DEV FS: format()'s guard in keep mode: the device is one
# the confirmed plan formats, and still holds what the plan saw there;
# each once
kd_may_format() {
	local e u i
	case "$2" in ext4|xfs|btrfs|vfat) ;; *) die "keep-data: $1 as $2: not a file system keep-data makes" ;; esac
	for i in "${!KD_FORMAT[@]}"; do
		e="${KD_FORMAT[$i]}"
		[ "${e%% *}" = "$1" ] || continue
		u="$(kd_fact_uuid "$1")"
		[ "$u" = "${e#* }" ] || die "keep-data: $1 is not what the confirmed plan saw (UUID ${e#* } then, ${u:-none} now): not formatted"
		unset "KD_FORMAT[$i]"
		return 0
	done
	die "keep-data: $1 is not in the confirmed plan: not formatted"
}

# kd_check_write: once more, before the first write, what the plan's
# rules already say: no device is formatted twice, and none that the
# root (kept, or a subvolume), /boot or the EFI system partition is on
# beside its own row
kd_check_write() {
	local bad
	bad="$(jq -r '([.format[] | select(.how == "mkfs") | .device] | group_by(.) | map(select(length > 1) | .[0])) as $twice
		| ([.format[] | select(.how == "mkfs" and .mountpoint != "/") | .device]) as $others
		| ([(.root.device), (.boot.esp | select(. != ""))] | map(select(. as $d | $others | index($d) != null))) as $own
		| ($twice + $own) | unique | join(", ")' <<< "$kd_plan")"
	[ -z "$bad" ] || die "keep-data: the plan formats $bad twice, or under the root or the EFI system partition: nothing is written (a fault of the installer: report it)"
}

# kd_save_old: what the new system takes over from the old root, into
# memory before the root goes ($KD_DIR/old, as it is then saved on the
# root's file system for a second attempt): its fstab, with the devices
# the plan found for kernel names and for what it formats named by their
# UUIDs, its crypttab and the key files crypttab names, the host ID and
# the pool cache of ZFS, the plan that was confirmed, and the state: the
# root device and subvolume, the date, how far the installation came. A
# second attempt keeps what the first saved, its plan included
kd_save_old() {
	local dev sub fs o="" b old="$KD_DIR/old" f k t
	dev="$(jq -r .root.device <<< "$kd_plan")"; sub="$(jq -r .root.subvolume <<< "$kd_plan")"; fs="$(jq -r '.root.was // ""' <<< "$kd_plan")"
	if [ "$(jq -r .private.ram <<< "$kd_plan")" = true ]; then
		kd_marker_ok "$old" || die "keep-data: what this rescue system held of the old system in memory is gone"
		return 0
	fi
	[ "$fs" != btrfs ] || o=subvolid=5
	rm -rf "${KD_DIR:?}/old" "${KD_DIR:?}/unsaved"; mkdir -p "$old/etc"; chmod 700 "$old"
	kd_look "$dev" "$fs" "$o" || die "keep-data: the old root $dev cannot be mounted"
	if [ "$(jq -r '.resumed // false' <<< "$kd_plan")" = true ]; then
		kd_marker_ok "$KD_LOOK/$KD_MARK" || die "keep-data: what the interrupted installation saved on $dev is gone or damaged"
		cp -a "$KD_LOOK/$KD_MARK/." "$old/"
		kd_unlook
		return 0
	fi
	b="$KD_LOOK${sub:+/$sub}"
	for f in etc/fstab etc/crypttab etc/mdadm/mdadm.conf etc/mdadm.conf etc/hostid etc/hostname etc/zfs/zpool.cache; do
		if [ -f "$b/$f" ] && [ ! -L "$b/$f" ]; then mkdir -p "$old/$(dirname "$f")"; cp -a "$b/$f" "$old/$f"; fi
	done
	[ -f "$old/etc/fstab" ] || : > "$old/etc/fstab"
	for f in usr/lib/os-release etc/os-release; do
		if [ -f "$b/$f" ] && [ ! -L "$b/$f" ]; then cp "$b/$f" "$old/etc/os-release"; break; fi
	done
	while IFS= read -r k; do
		[ -n "$k" ] || continue
		[ -f "$b$k" ] && [ ! -L "$b$k" ] || die "keep-data: the key file $k of the old crypttab is gone"
		mkdir -p "$old$(dirname "$k")"
		cp -a "$b$k" "$old$k"
	done < <(jq -r '.private.keyfiles[].path' <<< "$kd_plan")
	kd_unlook
	# the fstab as a second attempt reads it
	while IFS=$'\x1f' read -r f k t; do
		[ -n "$f" ] || continue
		KD_S="$f" KD_M="$k" KD_T="$t" awk '{x = $2; sub(/\/+$/, "", x)} $1 == ENVIRON["KD_S"] && (x == ENVIRON["KD_M"] || $2 == ENVIRON["KD_M"]) && !/^[ \t]*#/ {$1 = ENVIRON["KD_T"]} {print}' "$old/etc/fstab" > "$old/etc/fstab.new"
		mv "$old/etc/fstab.new" "$old/etc/fstab"
	done < <(jq -r '.private.resolved[] | [.spec, .mountpoint, .to] | join("\u001f")' <<< "$kd_plan")
	kd_public > "$old/plan.json"
	printf 'device=%s\nsubvolume=%s\nstamp=%s\nroot=old\naside=\nuuid_old=%s\nuuid_new=\n' "$dev" "$sub" "$KD_STAMP" "$(jq -r '.root.uuid // ""' <<< "$kd_plan")" > "$old/state"
	(cd "$old" && sha256sum etc/fstab plan.json > SHA256SUMS)
}

# kd_state_set DIR KEY VALUE...: new values in a state, the file replaced
# whole, and on the disk before the step it announces
kd_state_set() {
	local d="$1"; shift
	cp "$d/state" "$d/state.new"
	while [ $# -ge 2 ]; do
		{ grep -v "^$1=" "$d/state.new" || true; printf '%s=%s\n' "$1" "$2"; } > "$d/state.tmp"
		mv "$d/state.tmp" "$d/state.new"; shift 2
	done
	sync "$d/state.new" 2>/dev/null || true
	mv "$d/state.new" "$d/state"
	sync -f "$d" 2>/dev/null || sync
}

# kd_marker_write TOP: what kd_save_old holds, onto the root's file
# system mounted at TOP: under another name first, on the disk, then
# under its own. From then on a second attempt finds the old system's
# files there, and the copy in memory is no longer the only one
kd_marker_write() {
	local m="${1:?}/$KD_MARK"
	if [ -d "$m" ] && [ ! -L "$m" ] && kd_marker_ok "$m"; then
		# a second attempt: what the first saved stays, with the state of this one
		cp "$KD_DIR/old/state" "$m/state.new" || die "keep-data: the state cannot be saved on the root ($m)"
		sync "$m/state.new" 2>/dev/null || true
		mv "$m/state.new" "$m/state"
	else
		rm -rf "$m" "$m.new"
		mkdir -m 700 "$m.new" || die "keep-data: the old system's files cannot be saved on the root ($m)"
		cp -a "$KD_DIR/old/." "$m.new/" || die "keep-data: the old system's files cannot be saved on the root ($m)"
		sync -f "$m.new" 2>/dev/null || sync
		mv "$m.new" "$m" || die "keep-data: the old system's files cannot be saved on the root ($m)"
	fi
	sync -f "$1" 2>/dev/null || sync
	kd_marker_ok "$m" || die "keep-data: what was saved of the old system on the root ($m) does not read back"
	rm -f "$KD_DIR/unsaved"
}

# kd_write: the storage of the confirmed plan: the root made anew (a file
# system, or its btrfs subvolume) or its old system moved aside, /boot
# and what --format names formatted. Nothing else is written to: no
# partition table, no array, no volume group. Before the first step that
# destroys, the old system's files are saved for a second attempt at the
# top of the root's file system ($KD_MARK); where the root itself is
# formatted, they are in memory until the new file system has them
# ($KD_DIR/unsaved says so, and the next run in this rescue system reads
# them there)
kd_write() {
	local dev fs mp sub top="$KD_DIR/top" e p old="$KD_DIR/old" was new first aside sroot id now dflt
	KD_STAMP="$(date -u +%Y%m%d-%H%M%S)"; now="$KD_STAMP"
	# what format() may make anew: the plan's devices, each with the UUID it had
	mapfile -t KD_FORMAT < <(jq -r '.format[] | select(.how == "mkfs") | "\(.device) \(.uuid // "")"' <<< "$kd_plan")
	kd_check_write
	kd_save_old
	# a second attempt: how far the first one came, and the name it gave what it set aside
	sroot="$(kd_state "$old" root)"; aside="$(kd_state "$old" aside)"
	dev="$(jq -r .root.device <<< "$kd_plan")"; sub="$(jq -r .root.subvolume <<< "$kd_plan")"; fs="$(jq -r '.root.was // ""' <<< "$kd_plan")"
	# the default subvolume that the new root subvolume is to be: this plan's word, or the first attempt's
	dflt="$(kd_state "$old" default)"; [ "$(jq -r .private.default.restore <<< "$kd_plan")" != true ] || dflt=restore
	writing_begins
	# (the line readers knew before every way had the one above)
	log "keep-data: writing begins"
	for p in $(jq -r '.private.rw[]' <<< "$kd_plan"); do
		mdadm --readwrite "$p" >/dev/null 2>&1 || true
		[ "$(blockdev --getro "$p" 2>/dev/null)" != 1 ] || die "keep-data: the array $p stays read-only (mdadm --readwrite $p)"
	done
	mkdir -p "$top"
	if [ "$fs" = btrfs ] && [ -n "$sub" ]; then
		mount -t btrfs -o subvolid=5 "$dev" "$top" || die "keep-data: $dev cannot be mounted"
		if [ "$keep_root" = 1 ]; then
			if [ "$sroot" = aside ] && [ -n "$aside" ] && [ -d "$top/$aside" ]; then
				# a second attempt: the old root is aside already; what the first made in its place goes aside too
				KD_STAMP="${aside##*-old-}"
				kd_marker_write "$top"
				if [ -d "$top/$sub" ]; then
					log "the subvolume $sub of the interrupted installation is now $sub-failed-$now (it can be deleted)"
					mv "$top/$sub" "$top/$sub-failed-$now" || die "keep-data: the subvolume $sub cannot be renamed"
				fi
			else
				[ -d "$top/$sub" ] || die "keep-data: $dev has no subvolume $sub any more"
				kd_state_set "$old" stamp "$KD_STAMP" root old aside "$sub-old-$KD_STAMP" default "$dflt"
				kd_marker_write "$top"
				log "the old root subvolume $sub is now $sub-old-$KD_STAMP"
				mv "$top/$sub" "$top/$sub-old-$KD_STAMP" || die "keep-data: the subvolume $sub cannot be renamed"
				kd_state_set "$top/$KD_MARK" root aside
			fi
		else
			kd_state_set "$old" stamp "$KD_STAMP" root gone default "$dflt"
			kd_marker_write "$top"
			if [ "$(jq -r .private.default.reset <<< "$kd_plan")" = true ]; then
				log "the default subvolume of $dev is its top while $sub is replaced"
				btrfs subvolume set-default 5 "$top" >/dev/null || die "keep-data: the default subvolume of $dev cannot be changed"
			fi
			if [ -d "$top/$sub" ]; then
				log "deleting the old root subvolume $sub of $dev"
				# the subvolumes inside it first, the deepest first
				while IFS= read -r p; do
					[ -n "$p" ] || continue
					btrfs subvolume delete "$top/$p" >/dev/null || die "keep-data: the subvolume $p cannot be deleted"
				done < <(btrfs subvolume list "$top" | sed -n 's/^ID [0-9]* gen [0-9]* top level [0-9]* path //p' | awk -v s="$sub/" 'index($0, s) == 1 {print length($0) "\t" $0}' | sort -rn | cut -f2-)
				btrfs subvolume delete "$top/$sub" >/dev/null || die "keep-data: the subvolume $sub cannot be deleted"
				btrfs subvolume sync "$top" >/dev/null 2>&1 || true
			fi
		fi
		btrfs subvolume create "$top/$sub" >/dev/null || die "keep-data: the subvolume $sub cannot be made"
		if [ "$dflt" = restore ]; then
			id="$(btrfs subvolume list "$top" | awk -v s="$sub" '{p = $0; sub(/^ID [0-9]* gen [0-9]* top level [0-9]* path /, "", p)} p == s {print $2}')"
			if [ -n "$id" ] && btrfs subvolume set-default "$id" "$top" >/dev/null; then log "the default subvolume of $dev is the new $sub"
			else warn "the default subvolume of $dev could not be set to the new $sub: it is the top of the file system"; fi
		fi
	elif [ "$keep_root" = 1 ]; then
		mount -t "$fs" "$dev" "$top" || die "keep-data: the old root $dev cannot be mounted"
		if [ "$sroot" = aside ] && [ -n "$aside" ] && [ -d "$top/$aside" ]; then
			# a second attempt: the old system is aside already, whole; what the first unpacked goes aside too
			KD_STAMP="${aside#old-root-}"
			kd_marker_write "$top"
			first="$top/failed-install-$now"
			log "what the interrupted installation unpacked moves into /failed-install-$now on $dev (it can be removed)"
		else
			# (a second attempt that finds the move begun carries on into the same directory)
			if [ "$sroot" = old ] && [ -n "$aside" ] && [ -d "$top/$aside" ]; then KD_STAMP="${aside#old-root-}"; fi
			kd_state_set "$old" stamp "$KD_STAMP" root old aside "old-root-$KD_STAMP"
			kd_marker_write "$top"
			first="$top/old-root-$KD_STAMP"
			log "the old system moves into /old-root-$KD_STAMP on $dev"
		fi
		mkdir -p "$first" || die "keep-data: $first cannot be made"
		for e in "$top"/* "$top"/.[!.]* "$top"/..?*; do
			[ -e "$e" ] || [ -L "$e" ] || continue
			case "${e##*/}" in lost+found|old-root-*|failed-install-*|"$KD_MARK"|"$KD_MARK".new) continue ;; esac
			mv "$e" "$first/" || die "keep-data: ${e#"$top"} cannot be moved aside; what was moved is in /${first##*/} of $dev, and the same command carries on"
		done
		kd_state_set "$top/$KD_MARK" root aside
	else
		new="$(kd_new_uuid "$(jq -r .root.filesystem <<< "$kd_plan")")"
		kd_state_set "$old" stamp "$KD_STAMP" root gone uuid_new "$new"
		# from here until the new file system holds them, the old system's files are in memory alone
		echo "$dev" > "$KD_DIR/unsaved"
		log "formatting $dev ($(jq -r .root.filesystem <<< "$kd_plan"), /)"
		format "$dev" "$(jq -r .root.filesystem <<< "$kd_plan")" "$(jq -r --arg d "$dev" '.private.labels[$d] // ""' <<< "$kd_plan")" "$new"
		udevadm settle
		mount "$dev" "$top" || die "keep-data: the new root $dev cannot be mounted"
		kd_marker_write "$top"
	fi
	# the other file systems that are made anew: each with a UUID that is
	# written down first, beside the old one, so that a second attempt
	# reads the saved fstab's entry as the new file system
	while IFS=$'\x1f' read -r p fs mp was; do
		[ "$mp" != / ] || continue
		new="$(kd_new_uuid "$fs")"
		if [ -n "$was" ]; then
			printf '%s %s\n' "$was" "$new" >> "$top/$KD_MARK/formats"
			sync "$top/$KD_MARK/formats" 2>/dev/null || true
			sync -f "$top" 2>/dev/null || sync
		fi
		log "formatting $p ($fs, $mp)"
		format "$p" "$fs" "$(jq -r --arg d "$p" '.private.labels[$d] // ""' <<< "$kd_plan")" "$new"
		udevadm settle
	done < <(jq -r '.format[] | select(.how == "mkfs") | [.device, .filesystem, .mountpoint, (.uuid // "")] | join("\u001f")' <<< "$kd_plan")
	umount "$top" || die "keep-data: $dev cannot be unmounted"
	udevadm settle
}

# kd_done: the installation is complete: what was saved of the old system
# for a second attempt goes, the key files with it
kd_done() {
	local dev sub top="$KD_DIR/top"
	dev="$(jq -r .root.device <<< "$kd_plan")"; sub="$(jq -r .root.subvolume <<< "$kd_plan")"
	if [ -n "$sub" ]; then
		mkdir -p "$top"
		if mount -t btrfs -o subvolid=5 "$dev" "$top"; then
			rm -rf "${top:?}/$KD_MARK" "${top:?}/$KD_MARK.new"
			umount "$top" || true
		else
			warn "the top of $dev could not be mounted: /$KD_MARK there (the old system's fstab and the key files of its crypttab) is to be removed by hand"
		fi
	else
		rm -rf "${TARGET:?}/$KD_MARK" "${TARGET:?}/$KD_MARK.new"
	fi
	rm -rf "${KD_DIR:?}/old" "${KD_DIR:?}/unsaved"
}

# kd_mounts: what the new system is unpacked into: the root, /boot, the
# EFI system partition and the volumes that were formatted for it
kd_mounts() {
	local dev fs mp sub
	MOUNTS=(); SWAPS=()
	dev="$(jq -r .root.device <<< "$kd_plan")"; sub="$(jq -r .root.subvolume <<< "$kd_plan")"
	MOUNTS+=("/ $dev $(jq -r .root.filesystem <<< "$kd_plan")")
	[ -z "$sub" ] || MOUNT_OPTS[/]="subvol=/$sub"
	efi_dev="$(jq -r .boot.esp <<< "$kd_plan")"
	[ -z "$efi_dev" ] || MOUNTS+=("/boot/efi $efi_dev vfat")
	while IFS=$'\x1f' read -r dev fs mp; do
		[ "$mp" = / ] || MOUNTS+=("$mp $dev $fs")
	done < <(jq -r '.format[] | select(.how == "mkfs") | [.device, .filesystem, .mountpoint] | join("\u001f")' <<< "$kd_plan")
}

# kd_esp_aside: the old system's boot loaders on the EFI system partition
# get another name: the firmware's entries for them lead nowhere then,
# and it starts the new one
kd_esp_aside() {
	local l esp="$TARGET/boot/efi"
	while IFS= read -r l; do
		[ -n "$l" ] && [ -d "$esp/$l" ] || continue
		log "the old boot loader $l on the EFI system partition is now $l-old-$KD_STAMP"
		mv "$esp/$l" "$esp/$l-old-$KD_STAMP" || die "keep-data: $l on the EFI system partition cannot be renamed"
		case "$(printf '%s' "$l" | tr a-z A-Z)" in
		EFI/SYSTEMD) if [ -d "$esp/loader" ]; then mv "$esp/loader" "$esp/loader-old-$KD_STAMP" || true; fi ;;
		esac
	done < <(jq -r '.private.loaders[]' <<< "$kd_plan")
}

# kd_fstab: the new /etc/fstab: the root, /boot, the EFI system partition,
# swap, then the old entries that are kept, in their order and with their
# options. A device the old fstab named by a kernel name is named by its
# UUID; one that was formatted has a new one
kd_fstab() {
	local dev fs opts sub u spec mp type dump pass action nofail new last
	if [ "$keep_root" = 1 ]; then echo "# /etc/fstab, written by UMP (keep-data: the new system beside the old one, which was set aside; the old system's other volumes as they were)"
	else echo "# /etc/fstab, written by UMP (keep-data: the root made anew, the old system's other volumes as they were)"; fi
	dev="$(jq -r .root.device <<< "$kd_plan")"; fs="$(jq -r .root.filesystem <<< "$kd_plan")"; sub="$(jq -r .root.subvolume <<< "$kd_plan")"
	# a root that was not made anew keeps the options it had
	opts="$(kd_jq '.private.root_entry | if . == null then "" else (.options | opts | map(select((startswith("subvol=") or startswith("subvolid=")) | not)) | join(",")) end
		| if $sub != "" then (if . == "" or . == "defaults" then "" else . + "," end) + "subvol=/" + $sub else . end' -r --arg sub "$sub" <<< "$kd_plan")"
	if [ -z "$opts" ]; then opts=defaults; [ "$fs" != ext4 ] || opts=defaults,errors=remount-ro; fi
	last="$(jq -r '.private.root_entry | if . == null then "0 1" else "\(.dump) \(.pass)" end' <<< "$kd_plan")"
	printf 'UUID=%s  /  %s  %s  %s\n' "$(kd_fact_uuid "$dev")" "$fs" "$opts" "$last"
	dev="$(jq -r .boot.boot <<< "$kd_plan")"
	[ -z "$dev" ] || printf 'UUID=%s  /boot  ext4  defaults  0 2\n' "$(kd_fact_uuid "$dev")"
	dev="$(jq -r .boot.esp <<< "$kd_plan")"
	[ -z "$dev" ] || printf 'UUID=%s  /boot/efi  vfat  umask=0077  0 1\n' "$(kd_fact_uuid "$dev")"
	while IFS=$'\x1f' read -r action spec mp type opts dump pass dev new; do
		case "$action" in
		format)
			# the new file system: by its UUID, unless the old entry named
			# the device in a way that still holds (a volume's path, a label)
			u="$(kd_fact_uuid "$dev")"
			case "$spec" in UUID=*|/dev/disk/by-uuid/*) spec="UUID=$u" ;; *) [ "$new" = "$spec" ] || spec="UUID=$u" ;; esac ;;
		*) spec="$new" ;;
		esac
		printf '%s  %s  %s  %s  %s %s\n' "$spec" "$mp" "$type" "$opts" "$dump" "$pass"
	done < <(kd_jq '.private.entries | (map(select(.action == "swap")) + map(select(.action == "keep" or .action == "text" or .action == "aside" or .action == "format")))[]
		| [.action, .spec, (.to // .mountpoint), (if .action == "format" then .fs else .type end),
		   (if .nofail == true then (.options | with_opt("nofail")) else .options end), .dump, .pass, (.device // "-"), (.spec_new // .spec)] | join("\u001f")' -r <<< "$kd_plan")
}

# kd_crypttab: the new /etc/crypttab: the old entries whose devices are
# there (one named as the kernel named it by its UUID or PARTUUID);
# those that cannot be opened unattended with nofail
kd_crypttab() {
	kd_jq '.private.crypttab | map(select(.keep)) | if length == 0 then empty else
		"# /etc/crypttab, written by UMP (keep-data: the old system'"'"'s entries)",
		(.[] | (if .nofail then (.options | with_opt("nofail")) else .options end) as $o | "\(.name)  \(.source_new // .source)  \(.keyfile)\(if $o != "" then "  " + $o else "" end)") end' -r <<< "$kd_plan"
}

# kd_carry: what the kept volumes need in the new system: crypttab and
# its key files, the host ID of ZFS, the mountpoints, the sources of
# bind mounts
kd_carry() {
	local old="$KD_DIR/old" ct k mp spec d
	ct="$(kd_crypttab)"
	if [ -n "$ct" ]; then
		printf '%s\n' "$ct" > "$TARGET/etc/crypttab"
		while IFS= read -r k; do
			[ -n "$k" ] || continue
			mkdir -p "$TARGET$(dirname "$k")"
			cp -a "$old$k" "$TARGET$k" || die "keep-data: the key file $k could not be put into the new system"
		done < <(jq -r '.private.keyfiles[].path' <<< "$kd_plan")
		log "crypttab: $(jq -r '[.private.crypttab[] | select(.keep) | .name] | join(", ")' <<< "$kd_plan")$(jq -r '.private.keyfiles | if length > 0 then "; key files " + (map(.path) | join(", ")) else "" end' <<< "$kd_plan")"
	fi
	if [ -f "$old/etc/hostid" ]; then cp -a "$old/etc/hostid" "$TARGET/etc/hostid"; fi
	if [ -f "$old/etc/zfs/zpool.cache" ] && [ "$(jq -r .private.zfs <<< "$kd_plan")" = true ]; then
		mkdir -p "$TARGET/etc/zfs"; cp -a "$old/etc/zfs/zpool.cache" "$TARGET/etc/zfs/zpool.cache"
	fi
	# the mountpoints; fstab writes a space in a name as \040
	while IFS= read -r mp; do
		case "$mp" in /dev/*|/proc/*|/sys/*|/run/*) continue ;; /*) ;; *) continue ;; esac
		d="$TARGET$(printf "${mp//%/%%}")"
		if [ -d "$d" ]; then
			[ -z "$(ls -A "$d" 2>/dev/null)" ] || warn "$mp of the new system holds files, which the kept volume mounted there hides"
		else
			mkdir -p "$d" 2>/dev/null || warn "the mountpoint $mp could not be made"
		fi
	done < <(jq -r '.private.entries[] | select(.action == "keep" or .action == "text" or .action == "aside") | (.to // .mountpoint)' <<< "$kd_plan")
	# a bind mount's source on the root is gone with the old root, one on
	# a formatted volume with what that held: an empty one, so that the
	# mount does not fail the boot
	while IFS= read -r spec; do
		d="$TARGET$(printf "${spec//%/%%}")"
		if [ ! -e "$d" ]; then mkdir -p "$d" 2>/dev/null || warn "the source $spec of a bind mount could not be made"; fi
	done < <(jq -r '.private.binds[]' <<< "$kd_plan")
}

# kd_mount_homes: the kept volumes the users' home directories lie on
# (/home, /root), mounted for the users' section: the profile's users
# and their keys must be there when the new system mounts them
kd_mount_homes() {
	local mp dev type opts
	while IFS=$'\x1f' read -r mp dev type opts; do
		[ -n "$mp" ] || continue
		mkdir -p "$TARGET$mp"
		mount -t "$type" -o "$opts" "$dev" "$TARGET$mp" 2>/dev/null || mount -t "$type" "$dev" "$TARGET$mp" \
			|| die "keep-data: the kept $mp ($dev) cannot be mounted: the users' home directories and keys would not be there"
		MOUNTS+=("$mp $dev $type")
		log "users: the kept $mp ($dev) is mounted for their home directories"
	done < <(kd_jq '.private as $p | $p.entries[] | select(.i as $i | $p.homes | index($i) != null)
		| [.mountpoint, .device, (if .type == "auto" then "auto" else .type end), (.options | opts | map(select(. != "noauto" and . != "ro")) | join(",") | if . == "" then "defaults" else . end)] | join("\u001f")' -r <<< "$kd_plan" | awk -F'\x1f' '{print length($1) "\t" $0}' | sort -n | cut -f2-)
}

# kd_home_uid NAME: the useradd option for a new user's ID where /home is
# a kept volume: the ID its home directory there belongs to, when that is
# free; else the first free one that no other home directory there
# belongs to (the files of a user from before are not the new user's)
kd_home_uid() {
	local d="$TARGET/home/$1" u others
	[ "$(jq -r '.private.homes | length' <<< "$kd_plan")" -gt 0 ] || return 0
	if [ -d "$d" ]; then
		u="$(stat -c %u "$d")"
		if [ "$u" -ge 1000 ] && [ "$u" -lt 60000 ] && ! in_target getent passwd "$u" >/dev/null 2>&1; then printf '%s\n' -u "$u"; return 0; fi
	fi
	others=" $(for u in "$TARGET"/home/*; do [ "$u" = "$d" ] || [ ! -d "$u" ] || stat -c %u "$u"; done | sort -un | paste -sd' ' -) "
	for ((u = 1000; u < 60000; u++)); do
		case "$others" in *" $u "*) continue ;; esac
		in_target getent passwd "$u" >/dev/null 2>&1 || { printf '%s\n' -u "$u"; return 0; }
	done
}

# kd_home_take NAME HOME: a home directory that was there before goes to
# the user of its name; the authorized_keys it had is saved beside the new
kd_home_take() {
	local d="$TARGET$2" was now
	[ -d "$d" ] || return 0
	was="$(stat -c %u "$d")"; now="$(in_target id -u "$1")"
	if [ "$was" != "$now" ]; then
		log "users: $2 was there, and belonged to the ID $was: its files go to $1 ($now)"
		in_target chown -R --from="$was" "$1:" "$2" || warn "could not change the owner of $2"
		in_target chown "$1:" "$2" || true
	fi
	if [ -f "$d/.ssh/authorized_keys" ] && [ ! -L "$d/.ssh/authorized_keys" ]; then
		cp -p "$d/.ssh/authorized_keys" "$d/.ssh/authorized_keys.old-$KD_STAMP"
	fi
}

# kd_keys_outside: the profile's users' keys also where no kept volume
# hides them: /home or /root that the installer could not mount (of the
# network, encrypted, a ZFS dataset) covers the home directories it made
# on the root, and nobody would get in
kd_keys_outside() {
	local n name i
	[ "$(jq -r .private.keys_outside <<< "$kd_plan")" = true ] || return 0
	mkdir -p -m 755 "$TARGET/etc/ssh/authorized_keys" "$TARGET/etc/ssh/sshd_config.d"
	n="$(jq '.users | length' <<< "$spec")"
	for ((i = 0; i < n; i++)); do
		name="$(jq -r ".users[$i].name" <<< "$spec")"
		jq -r ".users[$i].keys[]" <<< "$spec" | awk '!seen[$0]++' > "$TARGET/etc/ssh/authorized_keys/$name"
		chmod 644 "$TARGET/etc/ssh/authorized_keys/$name"
	done
	printf '%s\n' "# UMP (keep-data): /home or /root is a volume of the old system that the" \
		"# installer could not mount. The keys of the profile's users are in" \
		"# /etc/ssh/authorized_keys/NAME too, so that they get in whatever that" \
		"# volume holds." \
		"AuthorizedKeysFile .ssh/authorized_keys /etc/ssh/authorized_keys/%u" > "$TARGET/etc/ssh/sshd_config.d/20-ump-keep-data.conf"
	log "ssh: the users' keys also in /etc/ssh/authorized_keys (a kept volume may cover their home directories)"
}

# kd_mdadm_conf: the arrays for the new system's mdadm.conf: those that
# are there, each under the name the old mdadm.conf gave it, else the one
# it has here, and by its UUID alone (no name of another host)
kd_mdadm_conf() {
	local old="$KD_DIR/old" line u name f
	mdadm --detail --scan | while IFS= read -r line; do
		u="$(printf '%s\n' "$line" | sed -n 's/.*UUID=\([0-9a-fA-F:]*\).*/\1/p')"
		name="$(printf '%s\n' "$line" | awk '{print $2}')"
		[ -n "$u" ] || { printf '%s\n' "$line"; continue; }
		for f in "$old/etc/mdadm/mdadm.conf" "$old/etc/mdadm.conf"; do
			[ -f "$f" ] || continue
			name="$(awk -v u="$u" '$1 == "ARRAY" {for (i = 3; i <= NF; i++) if (tolower($i) == "uuid=" tolower(u)) {print $2; exit}}' "$f" | grep . || echo "$name")"
		done
		printf 'ARRAY %s%s UUID=%s\n' "$name" "$(printf '%s\n' "$line" | sed -n 's/.*\( metadata=[^ ]*\).*/\1/p')" "$u"
	done
}

# kd_verify_fstab: the new fstab, read by the new system's findmnt: what
# it finds wrong is a warning (an entry that cannot be mounted stops the
# boot unless it has nofail); the volumes crypttab opens are not there
# yet. A source that somebody logs in to may have the password in it: the
# mountpoint says which entry it is
kd_verify_fstab() {
	local out
	out="$(in_target findmnt --verify 2>&1 | awk -v skip="$(jq -r '[.private.crypttab[] | select(.keep) | "/dev/mapper/" + .name] | join(" ")' <<< "$kd_plan")" '
		BEGIN {n = split(skip, s, " "); for (i = 1; i <= n; i++) crypt[s[i]] = 1}
		/^[^ ]/ {target = $0; next}
		/\[E\]/ {for (c in crypt) if (index($0, c)) next; if (index($0, "@")) sub(/: .*/, ""); print target ":" $0}')" || true
	[ -z "$out" ] || { warn "findmnt --verify finds fault with the new /etc/fstab (an entry that cannot be mounted stops the boot, unless it has nofail):"; printf '%s\n' "$out" | sed 's/^/install.sh:   /' >&2; }
}

# kd_packages: the packages what is kept needs in the new system
# (cryptsetup for crypttab, ZFS on Ubuntu, the tools of thin volumes and
# network file systems), from the system's archive
kd_packages() {
	local pk=() p
	mapfile -t pk < <(jq -r '.packages[]' <<< "$kd_plan")
	[ ${#pk[@]} -gt 0 ] || return 0
	log "packages: ${pk[*]} (what is kept needs them)"
	net_on
	run_in_target "apt-get update" apt-get update -q
	# systemd's part of cryptsetup is a package of its own in newer releases
	for p in "${pk[@]}"; do
		if [ "$p" = cryptsetup ] && in_target apt-cache show systemd-cryptsetup >/dev/null 2>&1; then pk+=(systemd-cryptsetup); fi
	done
	run_in_target "apt-get install ${pk[*]}" apt-get install -y -q --no-install-recommends "${pk[@]}"
	net_off
	if [ "$(jq -r .private.zfs <<< "$kd_plan")" = true ]; then
		# the pools by the cache the old system left, else whatever is found
		[ -f "$TARGET/etc/zfs/zpool.cache" ] || in_target systemctl enable zfs-import-scan.service >/dev/null 2>&1 || warn "could not enable zfs-import-scan.service"
	fi
}

# kd_record: the lines of /etc/ump/install that say what was kept
kd_record() {
	printf 'keep_data=yes\nkeep_root=%s\nkeep_plan=%s\n' "$([ "$keep_root" = 1 ] && echo yes || echo no)" "$(jq -r .hash <<< "$kd_plan")"
	printf 'old_system=%s\n' "$(jq -r '.old.system' <<< "$kd_plan")"
	printf 'formatted=%s\n' "$(jq -r '[.format[] | "\(.device):\(.mountpoint)"] | join(" ")' <<< "$kd_plan")"
	printf 'kept=%s\n' "$(jq -r '[.keep[] | select(.device != null) | "\(.device):\(.mountpoint)"] | join(" ")' <<< "$kd_plan")"
	printf 'aside=%s\n' "$(jq -r --arg d "$KD_STAMP" '[.aside[] | "\(.device):\(.mountpoint | sub("DATE$"; $d))"] | join(" ")' <<< "$kd_plan")"
}

# --- FreeBSD: the plan for its installer, and the boot config of its rescue system ---

# Functions only, which images/test-freebsd-plan.sh runs on machines of
# its own. FreeBSD is installed in a rescue system of its own, which this
# run puts on the disks: its boot image, written to the start of every
# disk of the plan that can carry it, with a boot config in the
# directory ump of the image's FAT partition (GPT label umpboot):
# cmdline, the words the rescue images take at boot
# (images/rescue/README.md), authorized_keys, root's keys, and plan.json,
# the disks and their partitions as planned here, by which the installer
# for FreeBSD finds the disks again under FreeBSD's names and makes the
# layout. What the machine holds comes through the fb_fact_ functions
# alone (the test has its own).

# fb_fact_disk DISK: its size in bytes, the size of its logical sectors,
# its serial number and its WWN, as JSON
fb_field() { lsblk -dn -o "$1" "$2" 2>/dev/null | head -n 1 | sed 's/^[[:space:]]*//; s/[[:space:]]*$//'; }
fb_fact_disk() {
	jq -n -c --argjson size "$(blockdev --getsize64 "$1")" --argjson sector "$(blockdev --getss "$1")" \
		--arg serial "$(fb_field SERIAL "$1")" --arg wwn "$(fb_field WWN "$1")" '{size: $size, sector: $sector, serial: $serial, wwn: $wwn}'
}
# fb_fact_memory: the machine's memory in MB, as the kernel counts it
fb_fact_memory() { awk '/^MemTotal/ {printf "%d", $2 / 1024}' /proc/meminfo; }
# fb_fact_words: the words this rescue system was started with: those of
# its boot config, which come first, and the kernel command line's
fb_fact_words() { { cat /etc/ump/boot/cmdline 2>/dev/null || true; cat /proc/cmdline; } | tr '\n' ' '; }
fb_fact_hostname() { hostname; }
# fb_fact_resolvers: the resolvers this rescue system asks, comma-separated
fb_fact_resolvers() { { awk '$1 == "nameserver" && $2 !~ /%/ && $2 !~ /^127\./ {print $2}' /run/systemd/resolve/resolv.conf 2>/dev/null || true; } | head -n 3 | paste -sd, -; }
# fb_fact_keys: root's authorized_keys here, without comments and blank lines
fb_fact_keys() { { grep -v '^[[:space:]]*#' /root/.ssh/authorized_keys 2>/dev/null || true; } | { grep '[^[:space:]]' || true; }; }
fb_fact_time() { date +%s; }
fb_fact_fetch() { curl -fsSL --connect-timeout 30 --max-time 120 "$1"; }
# fb_fact_was DISK: what an earlier attempt left on DISK: nothing where
# no partition has the label umpboot; else that partition's path, and
# after it the boot log the FreeBSD rescue system wrote there
# (ump/boot.log), when it wrote one. The partition is mounted read-only
# for it: nothing is written.
fb_fact_was() {
	local part mnt
	part="$(lsblk -lnpo NAME,PARTLABEL "$1" 2>/dev/null | awk '$2 == "umpboot" {print $1; exit}')"
	[ -n "$part" ] || return 0
	echo "$part"
	mnt="$(mktemp -d)"
	if mount -t vfat -o ro "$part" "$mnt" 2>/dev/null; then
		cat "$mnt/ump/boot.log" 2>/dev/null || true
		umount "$mnt" 2>/dev/null || true
	fi
	rmdir "$mnt" 2>/dev/null || true
}

# fb_fact_holds DISK: what DISK and its partitions hold, as JSON: the
# kind of file system or member (fstype), its label and the GPT label
# of each
fb_fact_holds() {
	lsblk -J -o FSTYPE,LABEL,PARTLABEL "$1" 2>/dev/null | jq -c '[.. | objects | select(has("fstype")) | {fstype: (.fstype // ""), label: (.label // ""), partlabel: (.partlabel // "")}]'
}

# fb_word NAME: a word this rescue system was started with (ump.dns, ...)
fb_word() { local w; for w in $(fb_fact_words); do case "$w" in "$1="*) printf '%s' "${w#*=}"; return 0 ;; esac; done; return 0; }
# fb_vdev RAID: how a pool of that raid level joins its disks, as
# plan.json names it (none is 0, a stripe); nothing for a number that
# is no level of a pool (raidz3 has none in a layout in this version)
fb_vdev() { case "$1" in none|0) echo stripe ;; 1) echo mirror ;; 5) echo raidz ;; 6) echo raidz2 ;; esac; }
# fb_need VDEV: the disks it needs
fb_need() { case "$1" in mirror) echo 2 ;; raidz) echo 3 ;; raidz2) echo 4 ;; raidz3) echo 5 ;; *) echo 1 ;; esac; }
# fb_has_parts DISK: the plan puts a partition on it
fb_has_parts() { local i; for i in "${!P_DISK[@]}"; do if [ "${P_DISK[$i]}" = "$1" ]; then return 0; fi; done; return 1; }
# fb_bytes SIZE: a size of the plan (512K, 2G) in bytes
fb_bytes() { case "$1" in *K) echo $(( ${1%K} * 1024 )) ;; *M) echo $(( ${1%M} * 1048576 )) ;; *G) echo $(( ${1%G} * 1073741824 )) ;; *T) echo $(( ${1%T} * 1099511627776 )) ;; *) echo 0 ;; esac; }

# fb_check_layout: the rules of a layout with a zfs part, as ump checks
# them when a layout is edited: one pool, which is the root, and beside
# it efi, bios and swap slices alone; and no --record
fb_check_layout() {
	local bad
	# (the record of an installation is made where it ends: by the
	# installer for FreeBSD, with its own --record)
	[ -z "${record:-}" ] || die "--record: this run stages FreeBSD's installation, which ends in the UMP FreeBSD rescue system; the record is made there, by its installer"
	bad="$(jq -r '
		[.layout.parts | to_entries[] | (.key + 1) as $n | .value
		 | if .type == "zfs" then
			if (.mountpoint // "") != "/" then ", part \($n) (zfs): a zfs part is the root pool and needs mountpoint /"
			elif ((.filesystem // "") | . != "" and . != "zfs") then ", part \($n) (zfs): a zfs part has no filesystem but zfs, not \(.filesystem)"
			elif ((.raid // 0) | . != 0 and . != 1 and . != 5 and . != 6) then ", part \($n) (zfs): raid \(.raid | tojson) is not a level of a ZFS pool (0 a stripe, 1 a mirror, 5 raidz, 6 raidz2)"
			elif ((.name // "zroot") | (test("^[a-z][a-z0-9_-]*$") | not) or test("^(mirror|raidz|draid|spare|log|cache|special|dedup)")) then ", part \($n) (zfs): name \(.name) is not a name for a ZFS pool (a small letter, then small letters, digits, - and _; none that begins with mirror, raidz, draid, spare, log, cache, special or dedup)"
			else empty end
		   elif .type != "slice" or ((.filesystem // "") | . != "efi" and . != "bios" and . != "swap") then
			", part \($n) (\(.type)): beside a zfs part a layout has efi, bios and swap slices only: FreeBSD takes no md, no LVM and none of ext4, xfs, btrfs and vfat, and its loader reads the pool, so there is no /boot"
		   else empty end]
		+ (if ([.layout.parts[] | select(.type == "zfs")] | length) > 1 then [": one zfs part makes the root pool, and no other pool is made in this version"] else [] end)
		| .[0] // empty' <<< "$spec")"
	[ -z "$bad" ] || die "layout $layout_name$bad"
}

# fb_image_disks: the disks that get the boot image of the FreeBSD rescue
# system, one per line: every disk the plan partitions that has 512-byte
# logical sectors (the image's partition table is laid out for them) and
# at least 4 GiB, as the boot disk has, and the boot disk itself. The
# firmware starts whichever of them it tries first. A disk without
# partitions in the plan gets none: it stays empty.
fb_image_disks() {
	local d f
	for d in "${disks[@]}"; do
		fb_has_parts "$d" || continue
		f="$(fb_fact_disk "$d")"
		[ "$(jq -r .sector <<< "$f")" = 512 ] || continue
		if [ "$d" = "$boot_disk" ] || [ "$(jq -r .size <<< "$f")" -ge $((4 * 1024 * 1024 * 1024)) ]; then echo "$d"; fi
	done
}

# fb_left: the disks of the machine that are not erased, one per line:
# those --disks leaves alone
fb_left() {
	local d
	for d in "${all_disks[@]}"; do
		case " ${disks[*]} ${erase[*]:-} " in *" $d "*) ;; *) echo "$d" ;; esac
	done
}

# fb_labels: the GPT labels the installer for FreeBSD gives the plan's
# partitions, one per line: boot, efi, swap or zfs, and the number of the
# disk among the plan's, from 0
fb_labels() {
	local i k
	for k in "${!disks[@]}"; do
		for i in "${!P_DISK[@]}"; do
			[ "${P_DISK[$i]}" = "${disks[$k]}" ] || continue
			case "${P_FS[$i]}" in bios) echo "boot$k" ;; *) echo "${P_FS[$i]}$k" ;; esac
		done
	done
}

# fb_check_machine: what is known here, before anything is touched, not
# to work: a boot disk the image is not laid out for, no disk to put the
# image on, nobody who could log in to the FreeBSD rescue system; and
# what the installer for FreeBSD would refuse once the disks are wiped:
# two parts of a kind on a disk, an efi part too small for its FAT32,
# parts that do not fit their disk,
# and a disk left alone that holds a member of a pool with the new
# pool's name (FreeBSD takes its root pool by name, and started the old
# one) or a GPT label the plan makes (/dev/gpt has one of the two)
fb_check_machine() {
	local s d i size fixed kinds holds l
	if fb_has_parts "$boot_disk"; then
		s="$(jq -r .sector <<< "$(fb_fact_disk "$boot_disk")")"
		[ "$s" = 512 ] || die "the boot disk $boot_disk has $s-byte logical sectors, and the boot image of the UMP FreeBSD rescue system is laid out for 512: FreeBSD is not installed on such a disk in this version"
	fi
	[ -n "$(fb_image_disks)" ] || die "no disk of the plan can carry the boot image of the UMP FreeBSD rescue system (512-byte logical sectors, 4 GiB or more)"
	[ -n "$(fb_fact_keys)" ] || die "root has no SSH key here (/root/.ssh/authorized_keys): nobody could log in to the UMP FreeBSD rescue system"
	for d in "${disks[@]}"; do
		fb_has_parts "$d" || continue
		size="$(jq -r .size <<< "$(fb_fact_disk "$d")")"; fixed=0; kinds=""
		for i in "${!P_DISK[@]}"; do
			[ "${P_DISK[$i]}" = "$d" ] || continue
			case " $kinds " in *" ${P_FS[$i]} "*) die "$d would get two ${P_FS[$i]} parts: FreeBSD has one of a kind on a disk" ;; esac
			kinds="$kinds ${P_FS[$i]}"
			s="$(fb_size "$d" "${P_SIZE[$i]}" "${P_FS[$i]}")"
			[ "$s" != rest ] || continue
			fixed=$(( fixed + $(fb_bytes "$s") ))
			[ "${P_FS[$i]}" != efi ] || [ "$(fb_bytes "$s")" -ge $((33 * 1048576)) ] || die "partition ${P_INDEX[$i]} of $d: an efi part of $s is too small for FreeBSD's FAT32 (33M at least)"
		done
		[ $(( fixed + 64 * 1048576 )) -le "$size" ] || die "the parts of $d ($(( fixed / 1048576 )) MB without the one that takes the rest) do not fit on it ($(( size / 1048576 )) MB)"
	done
	while IFS= read -r d; do
		[ -n "$d" ] || continue
		holds="$(fb_fact_holds "$d")"
		jq -e --arg pool "$Z_POOL" 'all(.[]; .fstype != "zfs_member" or .label != $pool)' >/dev/null <<< "$holds" \
			|| die "$d, which is left alone, holds a member of a pool named $Z_POOL, and so would the new system's be: FreeBSD takes its root pool by name and may start the old one. Put the disk into the installation (--disks), or give the layout's zfs part another pool name (name: NAME)"
		while IFS= read -r l; do
			jq -e --arg l "$l" 'all(.[]; .partlabel != $l)' >/dev/null <<< "$holds" \
				|| die "$d, which is left alone, has a partition with the GPT label $l, and so would the new system: FreeBSD finds one of the two under /dev/gpt/$l. Give that partition another label, or put the disk into the installation (--disks)"
		done < <(fb_labels)
	done < <(fb_left)
}

# fb_size DISK SIZE KIND: a part's size as the plan carries it: a number
# with K, M, G or T (binary units), or rest. A share of the disk is
# worked out here, as for the other systems. A bios part is FreeBSD's
# freebsd-boot partition and 512K whatever the layout says: pmbr loads
# the whole of it, and gpart(8) wants it under 545K.
fb_size() {
	case "$3:$2" in
	bios:*) echo 512K ;;
	*:rest|*:all|*:100%) echo rest ;;
	*:*%) echo "$(( $(jq -r .size <<< "$(fb_fact_disk "$1")") / 100 * ${2%\%} / 1024 / 1024 ))M" ;;
	*) echo "$2" ;;
	esac
}

# fb_pool_mb: what the pool will hold, roughly, in MB: its members'
# sizes, joined as its vdev joins them
fb_pool_mb() {
	local i j d m size n=0 min=0 sum=0
	for i in "${!P_DISK[@]}"; do
		[ "${P_FS[$i]}" = zfs ] || continue
		d="${P_DISK[$i]}"
		m="$(fb_size "$d" "${P_SIZE[$i]}" zfs)"
		if [ "$m" = rest ]; then
			# the disk without its other partitions, and its tables
			size=$(( $(jq -r .size <<< "$(fb_fact_disk "$d")") - 2 * 1048576 ))
			for j in "${!P_DISK[@]}"; do
				if [ "${P_DISK[$j]}" = "$d" ] && [ "$j" != "$i" ]; then size=$(( size - $(fb_bytes "$(fb_size "$d" "${P_SIZE[$j]}" "${P_FS[$j]}")") )); fi
			done
		else
			size="$(fb_bytes "$m")"
		fi
		m=$(( size / 1048576 )); n=$((n + 1)); sum=$((sum + m))
		if [ "$n" = 1 ] || [ "$m" -lt "$min" ]; then min=$m; fi
	done
	case "$Z_VDEV" in
	mirror) echo "$min" ;;
	raidz) echo $(( min * (n - 1) )) ;;
	raidz2) echo $(( min * (n - 2) )) ;;
	raidz3) echo $(( min * (n - 3) )) ;;
	*) echo "$sum" ;;
	esac
}

# fb_plan: plan.json. disks are the disks of the installation, all of
# them erased, each with its parts in the order they are made (by
# number, the one that takes the rest last; none for a disk no part of
# the layout matches, which stays empty); left are the other disks of
# the machine, those --disks leaves alone, which the installer for
# FreeBSD must not take for one of the plan's. One of those that cannot
# be read has no size to be known by, and is left out: a disk FreeBSD
# finds beside the plan's it leaves alone too.
fb_plan() {
	local d i f pass order parts ds='[]' left='[]'
	while IFS= read -r d; do
		[ -n "$d" ] || continue
		f="$(fb_fact_disk "$d" 2>/dev/null)" || continue
		left="$(jq -c --arg n "$d" --argjson f "$f" '. + [{name: $n, size: $f.size, serial: $f.serial}]' <<< "$left")"
	done < <(fb_left)
	for d in "${disks[@]}"; do
		f="$(fb_fact_disk "$d")"; parts='[]'
		order="$(for i in "${!P_DISK[@]}"; do if [ "${P_DISK[$i]}" = "$d" ]; then echo "${P_INDEX[$i]} $i"; fi; done | sort -n | cut -d' ' -f2)"
		for pass in fixed rest; do
			for i in $order; do
				case "${P_SIZE[$i]}" in rest|all|100%) [ "$pass" = rest ] || continue ;; *) [ "$pass" = fixed ] || continue ;; esac
				parts="$(jq -c --argjson n "${P_INDEX[$i]}" --arg kind "${P_FS[$i]}" --arg size "$(fb_size "$d" "${P_SIZE[$i]}" "${P_FS[$i]}")" '. + [{index: $n, kind: $kind, size: $size}]' <<< "$parts")"
			done
		done
		ds="$(jq -c --arg n "$d" --argjson f "$f" --argjson parts "$parts" '. + [{name: $n, size: $f.size, serial: $f.serial, wwn: $f.wwn, parts: $parts}]' <<< "$ds")"
	done
	jq -n --arg firmware "$([ "$efi" = 1 ] && echo uefi || echo bios)" --arg boot "$boot_disk" --argjson disks "$ds" --argjson left "$left" \
		--arg pool "$Z_POOL" --arg vdev "$Z_VDEV" --arg mount "$Z_MOUNT" \
		'{version: 1, firmware: $firmware, boot_disk: $boot, disks: $disks, left: $left, pool: {name: $pool, vdev: $vdev, mountpoint: $mount}}'
}

# fb_cmdline: ump/cmdline, the words the FreeBSD rescue system starts
# with: what this rescue system has itself, so that it answers where
# this one does: the hostname, the uplink by its MAC with its addresses
# and gateways, the resolvers, the interface of a network boot, and the
# time, for a clock that is off
fb_cmdline() {
	local h d r b line
	h="$(fb_word ump.hostname)"; [ -n "$h" ] || h="$(fb_fact_hostname)"
	line="ump.hostname=$h"
	[ -z "$rescue_mac" ] || line="$line ump.mac=$rescue_mac"
	[ -z "$rescue_ip4" ] || line="$line ump.ip=$rescue_ip4"
	[ -z "$rescue_ip6" ] || line="$line ump.ip6=$rescue_ip6"
	# the resolvers this system was given; those of a lease by their
	# addresses, since an address a lease gave here is a static one there
	d="$(fb_word ump.dns)"
	case "$d" in
	""|dhcp)
		r="$(fb_fact_resolvers)"
		if [ -n "$r" ]; then d="$r"; elif [ -n "$rescue_ip4$rescue_ip6" ]; then d=""; fi ;;
	esac
	[ -z "$d" ] || line="$line ump.dns=$d"
	b="$(fb_word ump.boot-mac)"
	[ -z "$b" ] || line="$line ump.boot-mac=$b"
	echo "$line ump.time=$(fb_fact_time)"
}

# fb_tunables: what the profile's kernel section means on FreeBSD, for
# the plan: loader tunables
fb_tunables() {
	local t=""
	[ "$mitigations" = true ] || [ "$arch" != amd64 ] || t="vm.pmap.pti=0"
	t="$t${kernel_extra:+ $kernel_extra}"; t="${t# }"
	echo "${t:-none}"
}

# fb_was: says what the FreeBSD rescue system of an earlier attempt left
# on the disks: the log of its boot, which tells why it did not answer
fb_was() {
	local d out part
	for d in "${all_disks[@]}"; do
		out="$(fb_fact_was "$d")"
		[ -n "$out" ] || continue
		part="$(head -n 1 <<< "$out")"; out="$(tail -n +2 <<< "$out")"
		if [ -n "$out" ]; then
			log "a FreeBSD rescue system was here and left its boot log ($part):"
			sed 's/^\(.\)/    \1/' <<< "$out"
		else
			log "a FreeBSD rescue system was put on $d and left no boot log ($part): the firmware did not start it, or its kernel did not come as far as its rc scripts"
		fi
	done
}

# fb_manifest: FreeBSD's manifest, and that of the rescue system it is
# installed from (rescue/NAME/ARCH of the same storage); what they say
# this machine cannot do stops the installation here, before the wipe
fb_manifest() {
	local k have need d m
	for k in base.txz kernel.txz packages.tar; do
		[ -n "$(jq -r --arg k "$k" '.files[$k].sha256 // empty' <<< "$manifest")" ] || die "the FreeBSD manifest names no $k checksum"
	done
	fb_rescue="$(jq -r '.rescue // empty' <<< "$manifest")"
	[[ "$fb_rescue" =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die "the FreeBSD manifest names no rescue image to install from (rescue)"
	fb_rescue_url="$storage/rescue/$fb_rescue/$arch"
	m="$(fb_fact_fetch "$fb_rescue_url/manifest.json")" || die "cannot fetch $fb_rescue_url/manifest.json; the storage must serve the FreeBSD rescue image that $os is installed from"
	[ "$(jq -r '.system // empty' <<< "$m")" = freebsd ] || die "$fb_rescue_url is no FreeBSD rescue image (its manifest's system)"
	jq -e '.features // [] | index("boot-config") != null' >/dev/null <<< "$m" || die "the FreeBSD rescue image $fb_rescue takes no boot config (its manifest's features)"
	fb_image_sum="$(jq -r '.files["disk.img.zst"].sha256 // empty' <<< "$m")"
	[ -n "$fb_image_sum" ] || die "the manifest of the FreeBSD rescue image names no disk.img.zst checksum"
	need="$(jq -r '.memory_mb // 0' <<< "$m")"
	log "image $os version ${image_version:-?}: FreeBSD $(jq -r '.release // "?"' <<< "$manifest"), installed from the UMP FreeBSD rescue system ($fb_rescue $(jq -r '.version // "?"' <<< "$m"), $need MB of memory at least)"
	have="$(fb_fact_memory)"
	[ "$have" -ge "$need" ] || die "this machine has $have MB of memory, and the UMP FreeBSD rescue system ($fb_rescue) needs $need MB: it runs from memory, and the installation with it"
	need="$(jq -r '.disk_mb // 0' <<< "$m")"
	while IFS= read -r d; do
		have=$(( $(jq -r .size <<< "$(fb_fact_disk "$d")") / 1048576 ))
		[ "$have" -gt "$need" ] || die "$d ($have MB) is too small for the boot image of the UMP FreeBSD rescue system ($need MB)"
	done < <(fb_image_disks)
	# the pool must hold twice the system, as a root file system must
	need=$(( ${unpacked_mb:-0} * 2 )); have="$(fb_pool_mb)"
	[ "$have" -ge "$need" ] || die "the pool $Z_POOL would hold about $have MB, too little for $os ($unpacked_mb MB unpacked)"
	# (the boot image is fetched here, the rest by the installer for FreeBSD)
	fetchable "$fb_rescue_url/disk.img.zst"
	for k in base.txz kernel.txz packages.tar; do fetchable "$image_url/$k"; done
}

# --- what lies on the disks: facts, and what the plan must not do -------

# Functions only, which images/test-install-guards.sh runs on machines of
# its own. A layout erases the chosen disks (disks) and no other: what
# lies on both kinds, what would collide with a disk that is left alone,
# and what cannot fit is found here, before anything is written. What the
# machine holds comes through the disk_fact_ functions and lsblk alone,
# and they only read.

# disk_fact_wwid DISK: the world wide identifier of a disk as the kernel
# has it (naa.5000c500a1b2c3d4, eui.0025388b01234567); nothing where it
# has none
disk_fact_wwid() {
	local n
	n="$(lsblk -dnr -o KNAME "$1" 2>/dev/null | head -n 1)"; n="${n//\//!}"
	[ -n "$n" ] || return 0
	{ cat "/sys/block/$n/wwid" 2>/dev/null || cat "/sys/block/$n/device/wwid" 2>/dev/null || true; } | head -n 1 | tr -s '[:space:]' ' ' | sed 's/^ //; s/ $//'
}
# disk_fact_boot: the id of this boot
disk_fact_boot() { cat /proc/sys/kernel/random/boot_id 2>/dev/null || true; }
# disk_fact_size DISK: its size in bytes as the kernel has it; nothing
# where the disk is gone
disk_fact_size() {
	local n
	n="$(cat "/sys/block/${1#/dev/}/size" 2>/dev/null)" || return 0
	echo $((n * 512))
}
# disk_fact_lines PREFIX FILE...: what the kernel's files hold, one line
# each with the prefix before it (not every file ends with a new line)
disk_fact_lines() {
	local p="$1" f
	shift
	for f in "$@"; do [ ! -r "$f" ] || printf '%s%s\n' "$p" "$(tr -d '\000\n' < "$f" 2>/dev/null || true)"; done
}
# disk_fact_udev DISK KEY...: what udev knows of a disk under these keys,
# one per line
disk_fact_udev() {
	local at k
	at="$(cat "/sys/block/${1#/dev/}/dev" 2>/dev/null)" || return 0
	shift
	for k in "$@"; do sed -n "s/^E:$k=//p" "/run/udev/data/b$at" 2>/dev/null || true; done
}
# disk_fact_serials DISK: its serial numbers, one per line, from every
# place that install/survey.sh reads them from: the drive itself (NVMe,
# and SCSI's page 0x80, whose first four bytes are no part of it), the
# kernel, udev
disk_fact_serials() {
	local d="/sys/block/${1#/dev/}"
	{
		case "$1" in
		/dev/nvme*) disk_fact_lines "" "$d/device/serial" ;;
		*)
			if [ -r "$d/device/vpd_pg80" ]; then { tail -c +5 "$d/device/vpd_pg80" 2>/dev/null || true; } | tr -d '\000\n'; echo; fi
			disk_fact_lines "" "$d/serial"
			;;
		esac
		disk_fact_udev "$1" ID_SCSI_SERIAL ID_SERIAL_SHORT
	} | while IFS= read -r d; do id_text "$d"; done | sed '/^$/d'
}
# disk_fact_wwids DISK: its names that are unique in the world, one per
# line, from every place that install/survey.sh reads them from, as the
# kernel writes them: naa.5000c500a1b2c3d4, eui.0025388b01234567 (an NGUID
# too) or uuid.…, in small letters and without what separates the digits
disk_fact_wwids() {
	local d="/sys/block/${1#/dev/}"
	{
		disk_fact_lines "" "$d/wwid" "$d/device/wwid"
		disk_fact_udev "$1" ID_WWN_WITH_EXTENSION
		disk_fact_lines eui. "$d/nguid" "$d/eui"
		disk_fact_lines uuid. "$d/uuid"
	} | tr 'A-F' 'a-f' | tr -d ' :-' | sed 's/^0x/naa./; /^$/d'
}
# id_text TEXT: a serial number as two readings of it are compared: small
# letters, no blanks, nothing that is not ASCII, the first 40 characters
# (a survey cuts one that is much longer, and reads what is no text in its
# own way)
id_text() { printf '%s\n' "$1" | LC_ALL=C tr 'A-Z' 'a-z' | LC_ALL=C tr -cd '!-~\n' | cut -c 1-40; }
# disk_fact_running: the arrays the kernel runs, one per line, inactive
# ones too
disk_fact_running() { awk '/^md/ {print "/dev/" $1}' /proc/mdstat 2>/dev/null || true; }
# disk_fact_md: the md devices there are, one per line: those, and what
# /dev has beside them
disk_fact_md() {
	local f
	for f in /dev/md[0-9]*; do [ ! -e "$f" ] || echo "$f"; done
	disk_fact_running
}
# disk_fact_mounts: what is mounted, one per line: the device and where,
# the deepest first. Where is as the kernel writes it, on one line and
# without a blank: \040 stands for one
disk_fact_mounts() { awk '$1 ~ /^\/dev\// {print $1, $2}' /proc/mounts | sort -k2 -r; }
# disk_fact_swaps: what is swapped to, one per line: the device it is on
# (its own, or that of a file's file system; - where that is not found:
# unmounted under the file), and its name
disk_fact_swaps() {
	local name type dev
	{ tail -n +2 /proc/swaps 2>/dev/null || true; } | while read -r name type _; do
		name="${name//\\040/ }"; dev="$name"
		[ "$type" != file ] || dev="$({ df --output=source "$name" 2>/dev/null || true; } | tail -n +2)"
		printf '%s %s\n' "${dev:--}" "$name"
	done
}
# disk_fact_maps: the device mapper's devices, one per line: the device and its name
disk_fact_maps() {
	local dm
	for dm in /sys/block/dm-*; do [ ! -e "$dm/dm/name" ] || echo "/dev/${dm##*/} $(cat "$dm/dm/name")"; done
}
# disk_fact_arrays: the arrays whose members' superblocks are on a disk,
# running or not, one per line, with | between: the UUID, the device
# mdadm would give it, the name in the superblock, the members. The name
# is whatever wrote the disk put there, also a |, a "UUID=" or a new line:
# it must not hide an array, or a member. Hence a UUID by its form, the
# members from the line that begins with them (or with the number of
# spares, of which a journal is one), and an array that has members but no
# UUID to be read goes by its members
disk_fact_arrays() {
	command -v mdadm >/dev/null || return 0
	{ mdadm --examine --scan --verbose 2>/dev/null || true; } | awk '
		function word(s) { gsub(/[|[:cntrl:]]/, "_", s); return s }
		function out(   id) {
			id = uuid != "" ? uuid : members; gsub(/ /, ",", id)
			if (id != "") printf "%s|%s|%s|%s\n", id, dev, name, members
			uuid = dev = name = members = ""
		}
		$1 == "ARRAY" {out(); if ($2 ~ /^\//) dev = word($2)}
		{m = $1 ~ /^spares=[0-9]+$/ ? $2 : $1}
		m ~ /^devices=/ {members = word(substr(m, 9)); gsub(/,/, " ", members); next}
		{for (i = 1; i <= NF; i++) {
			if (uuid == "" && $i ~ /^UUID=[0-9a-f]+:[0-9a-f:]+$/) uuid = substr($i, 6)
			# (in quotes: one with blanks, which the device has without)
			if (name == "" && $i ~ /^name=[^"\047]/) name = word(substr($i, 6))
		}}
		END {out()}'
}
# disk_fact_pvs: the physical volumes of volume groups, one per line, with
# | between: the group's UUID and name, and the device
disk_fact_pvs() {
	{ pvs --noheadings --separator '|' -o vg_uuid,vg_name,pv_name 2>/dev/null || true; } | sed -n 's/^ *//; /^[^|]/p'
}
# disk_fact_pv_copies: the physical volumes that LVM leaves out of those,
# because another device has the same one (a copy of a whole disk), one per
# line, with | between: the group's name, and the device
disk_fact_pv_copies() {
	{ pvs -a --noheadings --separator '|' -o vg_name,pv_name,pv_duplicate 2>/dev/null || true; } | sed -n 's/^ *//; s/|duplicate *$//p'
}
# disk_fact_btrfs: the devices with a btrfs on them, one per line, with
# | between: the file system's UUID, the device's own in it, the device
disk_fact_btrfs() {
	local path fs uuid
	{ lsblk -nr -o PATH,FSTYPE,UUID 2>/dev/null || true; } | sort -u | while read -r path fs uuid; do
		[ "$fs" = btrfs ] && [ -n "$uuid" ] || continue
		printf '%s|%s|%s\n' "$uuid" "$(blkid -o value -s UUID_SUB "$path" 2>/dev/null || true)" "$path"
	done
}
# disks_under DEVICE: the whole disks a device lies on, one per line, as
# the kernel has them (an inactive array has no size, and lsblk leaves it
# out without -a)
disks_under() { { lsblk -asnr -o PATH,TYPE "$1" 2>/dev/null || true; } | awk '$2 == "disk" {print $1}' | sort -u; }

# --checked: what the specification says about the disks is true for the
# machine that a program has looked at, and for the boot in which it did:
# a kernel gives a disk another name in the next one. The fields: expect
# {boot_id, disks: [{path, size, serial, wwid}]}, with every disk that is
# written to; erase [path], disks that are wiped and not used; table_guids
# {path: GUID}, by which a later look tells what this run has written

# checked_fields: says what is wrong with them, nothing when they are right
checked_fields() {
	jq -r '
		# (jq takes $ for the end of a line too)
		def disk: type == "string" and startswith("/dev/") and (.[5:] | length > 0 and (test("[^A-Za-z0-9]") | not));
		def word: type == "string" and length <= 256 and (explode | all(. >= 32 and . != 127));
		def guid: type == "string" and length == 36 and (split("-") | map(length) == [8, 4, 4, 4, 12]) and (test("[^0-9A-Fa-f-]") | not);
		(.disks // []) as $disks | (.erase // []) as $erase
		| if (.expect | type) != "object" then "the specification has no expect: it says what the disks are"
		elif (.expect.boot_id | guid | not) then "expect.boot_id is not the id of a boot"
		elif ($disks | type) != "array" or ($disks | length) == 0 then "the specification names no disks"
		elif ($erase | type) != "array" then "erase is a list of disks"
		elif (($disks + $erase) | map(select(disk | not)) | length) > 0 then "the disks are whole paths, /dev/sda: not \(($disks + $erase) | map(select(disk | not)) | .[0] | tojson)"
		elif (($disks + $erase) | (unique | length) != length) then "a disk is named twice"
		elif (.expect.disks | type) != "array" or any(.expect.disks[]; type != "object") then "expect.disks is a list of {path, size, serial, wwid}"
		elif (.expect.disks | map(.path | tojson) | sort) != ($disks + $erase | map(tojson) | sort) then "expect.disks names other disks than disks and erase do"
		elif any(.expect.disks[]; (.size | type) != "number" or .size <= 0 or .size != (.size | floor)) then "a disk of expect has no size in bytes"
		elif any(.expect.disks[]; (.serial // "" | word | not) or (.wwid // "" | word | not)) then "a serial number or WWID of expect is no text"
		elif (.table_guids // {} | type) != "object" or any(.table_guids // {} | .[]; guid | not) then "table_guids gives disks GUIDs"
		elif (.table_guids // {} | keys) - $disks != [] then "table_guids names \((.table_guids | keys) - $disks | .[0] | tojson), which disks does not"
		elif (.table_guids // {} | map(ascii_downcase) | (unique | length) != length) then "table_guids gives two disks one GUID"
		else empty end' <<< "$spec"
}
# check_expected: the machine is the one that was looked at: the boot, and
# under every path the disk that was there. A serial number and a WWID
# that a disk has are what some place says: each has several
check_expected() {
	local path size serial wwid have now
	[ "$checked" = 1 ] || return 0
	have="$(disk_fact_boot)"
	[ "$have" = "$(jq -r .expect.boot_id <<< "$expect")" ] || die "the machine is not the one that was checked: it has started again since"
	while IFS=$'\037' read -r path size serial wwid; do
		have="$(disk_fact_size "$path")"
		[ -n "$have" ] || die "the machine is not the one that was checked: $path is not there now"
		[ "$have" = "$size" ] || die "the machine is not the one that was checked: $path has $have bytes now, not $size"
		have="$(disk_fact_serials "$path")"; now="$(head -n 1 <<< "$have")"
		[ -z "$serial" ] || grep -qxF -- "$(id_text "$serial")" <<< "$have" \
			|| die "the machine is not the one that was checked: $path has $([ -n "$now" ] && echo "the serial number $now" || echo "no serial number") now, not $(id_text "$serial")"
		have="$(disk_fact_wwids "$path")"; now="$(head -n 1 <<< "$have")"
		[ -z "$wwid" ] || grep -qxF -- "${wwid,,}" <<< "$have" \
			|| die "the machine is not the one that was checked: $path has $([ -n "$now" ] && echo "the WWID $now" || echo "no WWID") now, not $wwid"
	done < <(jq -r '.expect.disks[] | [.path, (.size | tostring), .serial // "", .wwid // ""] | join("\u001f")' <<< "$expect")
}

# table_guid DISK: the GUID that its new partition table gets; nothing
# where none was given
table_guid() { jq -r --arg d "$1" '.table_guids[$d] // empty' <<< "$expect"; }

# chosen DISK: the installation erases it. (The specification may call a
# disk by another name than the kernel's, /dev/disk/by-id/...: chosen_disks
# has the kernel's.)
chosen_disks=""
chosen() { case " $chosen_disks " in *" $1 "*) return 0 ;; esac; return 1; }
# busy_swaps: the swap that has to be off before the chosen disks are
# erased, one per line: what lies on one of them, and what nothing tells
# the disk of
busy_swaps() {
	local src name x on
	disk_fact_swaps | while read -r src name; do
		on="$(disks_under "$src")"
		[ -n "$on" ] || { echo "$name"; continue; }
		for x in $on; do if chosen "$x"; then echo "$name"; break; fi; done
	done
}
# all_chosen DISK...: there is one, and all of them are erased
all_chosen() { local d; [ $# -gt 0 ] || return 1; for d in "$@"; do chosen "$d" || return 1; done; }

# on_disks: what lies on disks and can lie on several, one per line, with
# | between: its kind, its UUID, its name, and the disks it lies on
on_disks() {
	local id dev name members path x
	disk_fact_pvs | while IFS='|' read -r id name path; do
		for x in $(disks_under "$path"); do echo "volume group|$id|$name|$x"; done
	done | on_disks_join
	disk_fact_arrays | while IFS='|' read -r id dev name members; do
		[ -n "$name" ] || { name="${dev#/dev/}"; name="${name#md/}"; name="${name:-$id}"; }
		for path in $members; do
			for x in $(disks_under "$path"); do echo "RAID array|$id|$name|$x"; done
		done
	done | on_disks_join
	# (the copy of a disk is no second device of its file system: there the
	# device's own UUID is the same too)
	disk_fact_btrfs | awk -F '|' '$2 == "" || !seen[$1, $2]++' | while IFS='|' read -r id name path; do
		for x in $(disks_under "$path"); do echo "btrfs|$id|$id|$x"; done
	done | on_disks_join
}
# on_disks_join: one line for all lines of a kind and UUID, with every disk once
on_disks_join() {
	awk -F '|' -v OFS='|' '
		{k = $1 OFS $2; if (!(k in what)) {order[++n] = k; what[k] = k OFS $3}}
		!seen[k, $4]++ {on[k] = on[k] (on[k] == "" ? "" : " ") $4}
		END {for (i = 1; i <= n; i++) print what[order[i]], on[order[i]]}'
}

# and_list WORD...: a, b and c
and_list() { printf '%s\n' "$@" | awk '{w[NR] = $0} END {for (i = 1; i <= NR; i++) printf "%s%s", (i == 1 ? "" : i == NR ? " and " : ", "), w[i]}'; }
# human_size BYTES: a size as a disk's maker writes it (4 TB, 3.8 TB, 480 GB)
human_size() {
	local t=$(($1 * 10)) u
	for u in B kB MB GB TB PB; do
		[ "$t" -ge 9995 ] && [ "$u" != PB ] || break
		t=$(((t + 500) / 1000))
	done
	if [ "$t" -ge 100 ] || [ $((t % 10)) = 0 ]; then echo "$(((t + 5) / 10)) $u"; else echo "$((t / 10)).$((t % 10)) $u"; fi
}

# says_nothing SERIAL: a serial number that names no disk: none, one
# character over and over, or what a maker leaves in where nobody filled
# one in
says_nothing() {
	local s="${1,,}"
	s="${s//[^a-z0-9]/}"
	[ -n "$s" ] || return 0
	[ -n "${s//${s:0:1}/}" ] || return 0
	case "$s" in
	na|none|null|unknown|default|defaultstring|notspecified|notavailable|notapplicable|tobefilledbyoem|serial|serialnumber|sn|123456789|1234567890|0123456789|12345678|01234567|123456789012|0123456789abcdef) return 0 ;;
	esac
	return 1
}

# check_chosen: each chosen disk is one this installer can erase by itself:
# no path of a multipath device, no member of a firmware RAID set, and no
# disk that the machine has twice. Two paths to one disk look like two
# disks, and an installation over both ends after the wipe
check_chosen() {
	local d x i j path type fs a b why
	local -a all=()
	local -A given=() wwid=() serial=() size=() kind=()
	chosen_disks=""
	for d in "${disks[@]}" "${erase[@]}"; do
		while read -r path type fs; do
			[ "$type" != mpath ] || die "$d is a path of the multipath device $path: the installer does not install on multipath disks"
			case "$type:$fs" in
			disk:mpath_member) die "$d is a path to a multipath disk (mpath_member): the installer does not install on multipath disks" ;;
			disk:isw_raid_member|disk:ddf_raid_member) die "$d is a member of a firmware RAID set ($fs): the installer does not install on those" ;;
			esac
		done < <(lsblk -nr -o PATH,TYPE,FSTYPE "$d")
		x="$(lsblk -dnr -o PATH "$d" | head -n 1)"; [ -n "$x" ] || x="$d"
		[ -z "${given[$x]:-}" ] || [ "${given[$x]}" = "$d" ] || die "${given[$x]} and $d are one disk ($x): name each disk once"
		chosen "$x" || { chosen_disks="$chosen_disks $x"; all+=("$x"); given[$x]="$d"; }
	done
	for d in "${all_disks[@]}"; do chosen "$d" || all+=("$d"); done
	for d in "${all[@]}"; do
		wwid[$d]="$(disk_fact_wwid "$d")"
		kind[$d]=""; case "${wwid[$d]}" in *.*) kind[$d]="${wwid[$d]%%.*}" ;; esac
		! says_nothing "${wwid[$d]#"${kind[$d]}"}" || wwid[$d]=""
		serial[$d]="$(lsblk -dn -o SERIAL "$d" 2>/dev/null | head -n 1 | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')"
		! says_nothing "${serial[$d]}" || serial[$d]=""
		# (a dead disk is often why the others are named)
		size[$d]="$(disk_bytes "$d" 2>/dev/null)" || size[$d]=""
		[ -n "${size[$d]}" ] || ! chosen "$d" || die "$d cannot be read: it is dead, or the machine lost it. Name the disks to install on without it (--disks)"
	done
	for i in "${!all[@]}"; do
		a="${all[$i]}"
		chosen "$a" || continue
		for j in "${!all[@]}"; do
			b="${all[$j]}"; why=""
			[ "$j" -gt "$i" ] || continue
			if [ -n "${wwid[$a]}" ] && [ "${wwid[$a]}" = "${wwid[$b]}" ]; then
				why="${wwid[$a]}"
			elif [ -n "${serial[$a]}" ] && [ "${serial[$a]}" = "${serial[$b]}" ] && [ "${size[$a]}" = "${size[$b]}" ]; then
				# (the namespaces of one NVMe drive and the volumes of one RAID
				# controller have one serial number and a WWID each)
				[ -n "${wwid[$a]}" ] && [ -n "${wwid[$b]}" ] && [ "${kind[$a]}" = "${kind[$b]}" ] || why="serial number ${serial[$a]}"
			fi
			[ -z "$why" ] || die "$a and $b are one disk ($why): two paths to it. The installer does not install on multipath disks"
		done
	done
}

# md_taken: the numbers a new array does not get, one per line: those of
# the md devices there are, and those that arrays on disks that are left
# alone have as a name in their superblocks (host:0, /dev/md/md0): mdadm
# --create refuses a name that another array has, when the disks are wiped
# already
md_taken() {
	local id dev name members path x
	{
		disk_fact_md
		disk_fact_arrays | while IFS='|' read -r id dev name members; do
			for path in $members; do
				for x in $(disks_under "$path"); do chosen "$x" || { printf '%s\n' "$dev" "$name"; continue 3; }; done
			done
		done
	} | sed -n 's|^.*:||; s|^/dev/||; s|^md/||; s|^md||; s|p[0-9][0-9]*$||; s|^0*\([0-9]\)|\1|; /^[0-9][0-9]*$/p' | sort -un
}

# check_left: the disks that are left alone stay whole: nothing lies on
# one of them and on a chosen disk; and a new volume group has no name
# that a group on one of them has
check_left() {
	local kind id name on d i at vg
	local -a gone left
	while IFS='|' read -r kind id name on; do
		gone=(); left=()
		for d in $on; do if chosen "$d"; then gone+=("$d"); else left+=("$d"); fi; done
		[ ${#left[@]} -gt 0 ] || continue
		if [ ${#gone[@]} -gt 0 ]; then
			die "$(part_on "${gone[0]}"): the $kind $name is on $(and_list "${gone[@]}"), which would be erased, and on $(and_list "${left[@]}"), which $([ ${#left[@]} = 1 ] && echo is || echo are) left alone: take $([ $((${#gone[@]} + ${#left[@]})) = 2 ] && echo "both, or neither" || echo "all of them, or none")"
		fi
		[ "$kind" = "volume group" ] || continue
		for vg in "${!VG_AT[@]}"; do
			[ "$vg" != "$name" ] || die "${VG_AT[$vg]}: a volume group $vg is on $(and_list "${left[@]}"), which $([ ${#left[@]} = 1 ] && echo is || echo are) left alone: give the new one another name"
		done
	done < <(on_disks)
	# (the group of a copy, too: LVM sees it once the chosen disk is wiped.
	# It is no group on both disks: each has all of it)
	while IFS='|' read -r name d; do
		[ -n "$name" ] && [ -n "${VG_AT[$name]:-}" ] || continue
		for i in $(disks_under "$d"); do
			chosen "$i" || die "${VG_AT[$name]}: a volume group $name is on $i, which is left alone: give the new one another name"
		done
	done < <(disk_fact_pv_copies)
}
# part_on DISK: the first part of the layout on a disk, for a message; the
# layout, where none is (the disk is erased all the same)
part_on() {
	local i
	for i in "${!P_DISK[@]}"; do [ "${P_DISK[$i]}" != "$1" ] || { printf '%s' "${P_AT[$i]}"; return 0; }; done
	printf 'layout %s' "$layout_name"
}

# check_sizes: the parts with a size of their own fit on their disk, the
# volumes in their group, and something is left for the one that takes the
# rest. Plain sums of what there is at most: where LVM and md take some for
# themselves, or round, the layout passes, and the tool that makes it has
# the last word. P_MOST, M_MOST and L_MOST are what each can have at most,
# in bytes; a group is counted in extents of 4 MiB, LVM's default
check_sizes() {
	local d i j k size fixed rest least most n min sum vg cost take ext=4194304
	local -A room=() used=() full=()
	P_MOST=(); M_MOST=(); L_MOST=()
	for d in "${disks[@]}"; do
		# the first MiB and the second partition table at the end
		size=$(( $(disk_bytes "$d") - 1048576 - 16896 )); fixed=0; rest=""
		for i in "${!P_DISK[@]}"; do
			[ "${P_DISK[$i]}" = "$d" ] || continue
			case "${P_SIZE[$i]}" in
			rest|all|100%) rest="$i"; continue ;;
			*%) P_MOST[$i]=$(( $(disk_bytes "$d") / 100 * ${P_SIZE[$i]%\%} / 1048576 * 1048576 )) ;;
			*) P_MOST[$i]="$(fb_bytes "${P_SIZE[$i]}")" ;;
			esac
			fixed=$(( fixed + P_MOST[i] ))
			[ "$fixed" -le "$size" ] || die "${P_AT[$i]}: $d has $((size / 1048576)) MB for partitions, and those with a size of their own take $((fixed / 1048576)) MB up to this one"
		done
		[ -n "$rest" ] || continue
		P_MOST[$rest]=$((size - fixed))
		# (LVM takes no physical volume under 2 MiB)
		least=1; [ "${P_FS[$rest]}" != lvm ] || least=2097152
		[ $((size - fixed)) -ge "$least" ] || die "${P_AT[$rest]}: nothing is left of $d for the part that takes the rest: the others take $((fixed / 1048576)) MB of its $((size / 1048576)) MB"
	done
	for j in "${!M_LEVEL[@]}"; do
		n=0; min=0; sum=0
		for i in "${!P_DISK[@]}"; do
			[ "${P_MD[$i]}" = "$j" ] || continue
			n=$((n + 1)); sum=$((sum + P_MOST[i]))
			if [ "$n" = 1 ] || [ "${P_MOST[$i]}" -lt "$min" ]; then min="${P_MOST[$i]}"; fi
		done
		case "${M_LEVEL[$j]}" in
		1) M_MOST[$j]="$min" ;;
		4|5) M_MOST[$j]=$((min * (n - 1))) ;;
		6) M_MOST[$j]=$((min * (n - 2))) ;;
		10) M_MOST[$j]=$((min * n / 2)) ;;
		*) M_MOST[$j]="$sum" ;;
		esac
	done
	# (a physical volume keeps its first MiB for itself)
	for i in "${!P_DISK[@]}"; do
		[ "${P_FS[$i]}" != lvm ] || { vg="${P_VG[$i]}"; [ "${P_MOST[$i]}" -lt 1048576 ] || room[$vg]=$(( ${room[$vg]:-0} + (P_MOST[i] - 1048576) / ext )); }
	done
	for j in "${!M_LEVEL[@]}"; do
		[ "${M_FS[$j]}" != lvm ] || { vg="${M_VG[$j]}"; [ "${M_MOST[$j]}" -lt 1048576 ] || room[$vg]=$(( ${room[$vg]:-0} + (M_MOST[j] - 1048576) / ext )); }
	done
	for k in "${!L_VG[@]}"; do
		vg="${L_VG[$k]}"; most="${room[$vg]:-0}"; n="${VG_NPV[$vg]}"
		[ -z "${full[$vg]:-}" ] || die "${L_AT[$k]}: nothing is left of the volume group $vg for ${L_NAME[$k]}: ${full[$vg]}, before it, takes the rest"
		# what a volume takes of its group for each 100 of its own
		case "${L_RAID[$k]}" in
		1|10) cost=200 ;;
		5) cost=$((100 * n / (n - 1))) ;;
		6) cost=$((100 * n / (n - 2))) ;;
		*) cost=100 ;;
		esac
		case "${L_SIZE[$k]}" in
		rest|all|100%)
			[ $((most - ${used[$vg]:-0})) -ge $((cost / 100)) ] || die "${L_AT[$k]}: nothing is left of the volume group $vg for ${L_NAME[$k]}, which takes the rest: the others take all of its $((most * 4)) MB"
			L_MOST[$k]=$(( (most - ${used[$vg]:-0}) * 100 / cost * ext ))
			# (a raid level may leave a part of an uneven disk)
			[ "${L_RAID[$k]}" != none ] || full[$vg]="${L_NAME[$k]}"
			;;
		*%)
			# (LVM takes a share as a limit: it gives what there is)
			L_MOST[$k]=$(( most * ${L_SIZE[$k]%\%} / 100 * ext ))
			;;
		*)
			take=$(( ($(fb_bytes "${L_SIZE[$k]}") + ext - 1) / ext ))
			L_MOST[$k]=$((take * ext))
			used[$vg]=$(( ${used[$vg]:-0} + take * cost / 100 ))
			[ "${used[$vg]}" -le "$most" ] || die "${L_AT[$k]}: the volume group $vg has $((most * 4)) MB, and the volumes with a size of their own take $((${used[$vg]} * 4)) MB up to ${L_NAME[$k]}, with what their raid levels cost"
			;;
		esac
	done
}

# check_root: the root holds twice the image, as it must: what its size in
# the plan can be at most (the new file system is measured again)
check_root() {
	local i at="" most=0
	[ -n "${unpacked_mb:-}" ] || return 0
	# (a slice on several disks: one of them becomes the root)
	for i in "${!P_DISK[@]}"; do [ "${P_MOUNT[$i]}" != / ] || [ "${P_MOST[$i]}" -lt "$most" ] || { at="${P_AT[$i]}"; most="${P_MOST[$i]}"; }; done
	for i in "${!M_LEVEL[@]}"; do [ "${M_MOUNT[$i]}" != / ] || { at="${M_AT[$i]}"; most="${M_MOST[$i]}"; }; done
	for i in "${!L_VG[@]}"; do [ "${L_MOUNT[$i]}" != / ] || { at="${L_AT[$i]}"; most="${L_MOST[$i]}"; }; done
	[ -n "$at" ] || return 0
	[ $((most / 1048576)) -ge $((unpacked_mb * 2)) ] || die "$at: the root gets $((most / 1048576)) MB at most, and $os needs $((unpacked_mb * 2)) MB: twice its $unpacked_mb MB unpacked"
}

# --- the disks ---------------------------------------------------------

# (keep-data looks at the old system's file systems: none stays mounted)
[ "$keep" = 0 ] || at_end=kd_cleanup

[ "$tl" = 0 ] || tl_rest
# whole block devices that are not removable media, RAM or loop devices,
# and not on USB (an install medium or virtual media)
all_disks=()
# (raw lsblk output drops empty columns, so the one that can be empty is last)
while IFS= read -r line; do
	set -- $line
	path="$1"; type="$2"; ro="$3"; tran="${4:-}"
	[ "$type" = disk ] || continue
	[ "$ro" = 0 ] || continue
	case "$(basename "$path")" in loop*|ram*|zram*|sr*|fd*|nbd*|md*|dm-*) continue ;; esac
	[ "$tran" = usb ] && continue
	all_disks+=("$path")
done < <(lsblk -dnr -o PATH,TYPE,RO,TRAN | sort)
# --checked: the three fields are this run's alone, and good for this
# boot: the specification that the new system keeps is without them
expect="{}"
if [ "$checked" = 1 ]; then
	bad="$(checked_fields)" || bad="its fields cannot be read"
	[ -z "$bad" ] || die "--checked: $bad"
	expect="$(jq -c '{expect, erase: (.erase // []), table_guids: (.table_guids // {})}' <<< "$spec")"
	spec="$(jq -c 'del(.expect, .erase, .table_guids)' <<< "$spec")"
elif jq -e '[.expect, .erase, .table_guids] | any(. != null)' >/dev/null <<< "$spec"; then
	die "expect, erase and table_guids of the specification belong to --checked"
fi
disks=()
wanted="$(jq -r '.disks // [] | .[]' <<< "$spec")"
if [ -n "$wanted" ]; then
	for d in $wanted; do
		is_block "$d" || die "$d is not a block device"
		[ "$(lsblk -dnr -o TYPE "$d")" = disk ] || die "$d is not a whole disk"
		disks+=("$d")
	done
else
	# NVMe first, then the rest by name: the first one is "first" in layouts
	for d in "${all_disks[@]}"; do case "$d" in /dev/nvme*) disks+=("$d") ;; esac; done
	for d in "${all_disks[@]}"; do case "$d" in /dev/nvme*) ;; *) disks+=("$d") ;; esac; done
fi
[ ${#disks[@]} -gt 0 ] || die "no disk found"
# erase: the disks that are wiped and that the layout does not see
erase=()
for d in $(jq -r '.erase // [] | .[]' <<< "$expect"); do
	is_block "$d" || die "$d is not a block device"
	[ "$(lsblk -dnr -o TYPE "$d")" = disk ] || die "$d is not a whole disk"
	erase+=("$d")
done
# "first" in layouts: the first disk of at least 4 GiB, so that a small
# helper disk (a Linode's swap disk, a provider's configuration disk)
# never takes the boot partitions, whatever name the kernel gave it this
# boot; the first disk when none is that big. (For Talos: tl_disks)
boot_disk="${disks[0]}"
for d in "${disks[@]}"; do
	if [ "$(blockdev --getsize64 "$d" 2>/dev/null || echo 0)" -ge $((4 * 1024 * 1024 * 1024)) ]; then boot_disk="$d"; break; fi
done
describe_disk() {
	local size rota tran model
	size="$(lsblk -dnr -o SIZE "$1")"; rota="$(lsblk -dnr -o ROTA "$1")"
	tran="$(lsblk -dnr -o TRAN "$1")"; model="$(lsblk -dn -o MODEL "$1" | sed 's/^[[:space:]]*//; s/[[:space:]]*$//')"
	printf '%s %s%s%s' "$size" "$([ "$rota" = 1 ] && echo HDD || echo SSD)" "${tran:+ $tran}" "${model:+ $model}"
}
disk_bytes() { blockdev --getsize64 "$1"; }

# --- the plan: every partition, array and volume, before anything is touched ---

# partitions: one entry per planned partition
P_DISK=(); P_INDEX=(); P_SIZE=(); P_FS=(); P_MOUNT=(); P_LABEL=(); P_VG=(); P_MD=(); P_DEV=(); P_AT=(); P_MOST=()
# md arrays
M_LEVEL=(); M_FS=(); M_MOUNT=(); M_LABEL=(); M_VG=(); M_DEV=(); M_AT=(); M_MOST=()
# logical volumes
L_VG=(); L_NAME=(); L_SIZE=(); L_RAID=(); L_FS=(); L_MOUNT=(); L_LABEL=(); L_DEV=(); L_AT=(); L_MOST=()
# the ZFS pool of a zfs part (FreeBSD's root): its name (the part's name), how its disks are joined (by the part's raid level), where it is mounted
Z_POOL=""; Z_VDEV=""; Z_MOUNT=""
declare -A VG_PVS=()        # volume group -> physical volume devices
declare -A VG_NPV=()        # volume group -> number of physical volumes
declare -A VG_AT=()         # volume group -> the first part that joins it, for messages (P_AT, M_AT and L_AT: each one's part)
declare -A DISK_REST=()     # disk -> 1 when a partition takes the rest

match_disks() { # match_disks TARGETS_JSON -> the matching disks, in order, once each
	local t d out=()
	while IFS= read -r t; do
		[ -n "$t" ] || continue
		for d in "${disks[@]}"; do
			if [ "$t" = first ]; then [ "$d" = "$boot_disk" ] || continue
			# (a whole path is that disk: as a pattern, which has no end,
			# /dev/sda is /dev/sdaa too)
			elif [[ "$t" =~ ^/dev/[A-Za-z0-9]+$ ]]; then [ "$d" = "$t" ] || continue
			else [[ "$d" =~ $t ]] || continue; fi
			case " ${out[*]:-} " in *" $d "*) ;; *) out+=("$d") ;; esac
		done
	done < <(jq -r '.[]' <<< "$1")
	printf '%s\n' "${out[@]:-}"
}
next_index() { # next_index DISK: the next free partition number below 100
	local i max=0
	for i in "${!P_DISK[@]}"; do
		[ "${P_DISK[$i]}" = "$1" ] || continue
		[ "${P_INDEX[$i]}" -lt 100 ] && [ "${P_INDEX[$i]}" -gt "$max" ] && max="${P_INDEX[$i]}"
	done
	echo $((max + 1))
}
plan_partition() { # plan_partition DISK INDEX SIZE FS MOUNT LABEL VG MD
	local i
	for i in "${!P_DISK[@]}"; do
		[ "${P_DISK[$i]}" = "$1" ] && [ "${P_INDEX[$i]}" = "$2" ] && die "partition $2 of $1 is planned twice"
	done
	case "$3" in rest|all|100%)
		[ -z "${DISK_REST[$1]:-}" ] || die "two parts take the rest of $1"
		DISK_REST[$1]=1 ;;
	esac
	P_DISK+=("$1"); P_INDEX+=("$2"); P_SIZE+=("$3"); P_FS+=("$4"); P_MOUNT+=("$5"); P_LABEL+=("$6"); P_VG+=("$7"); P_MD+=("$8"); P_DEV+=(""); P_AT+=("$at")
}
min_members() { # min_members LEVEL KIND(md|lvm)
	case "$2:$1" in
	md:0|md:1|md:10) echo 2 ;; md:4|md:5) echo 3 ;; md:6) echo 4 ;;
	lvm:0|lvm:1) echo 2 ;; lvm:5) echo 3 ;; lvm:6) echo 5 ;; lvm:10) echo 4 ;;
	*) echo 1 ;;
	esac
}

# (the layout's plan and the whole-disk steps are functions, for a run
# that applies the layout; --keep-data calls none of them)
plan_layout() {
[ "$fb" = 0 ] || fb_check_layout
check_chosen
# the numbers of the new arrays: those that nothing has
md_used=" $(md_taken | paste -sd' ' -) "; md_next=0
nparts="$(jq '.layout.parts | length' <<< "$spec")"
for ((n = 0; n < nparts; n++)); do
	part="$(jq -c ".layout.parts[$n]" <<< "$spec")"
	f() { jq -r "$1 // empty" <<< "$part"; }
	type="$(f .type)"; size="$(f .size)"; fs="$(f .filesystem)"; mount="$(f .mountpoint)"; label="$(f .label)"; vg="$(f .vg)"
	raid="$(jq -r '.raid // "none"' <<< "$part")"
	at="layout $layout_name, part $((n + 1)) ($type)"
	[ "$fs" != lvm ] || [ -n "${VG_AT[$vg]:-}" ] || VG_AT[$vg]="$at"
	case "$type:$fs" in
	slice:ext4|slice:xfs|slice:btrfs|slice:vfat|md:ext4|md:xfs|md:btrfs|md:vfat|lvm:ext4|lvm:xfs|lvm:btrfs|lvm:vfat)
		[ -n "$mount" ] || die "$at: $(case "$fs" in ext4|xfs) echo an ;; *) echo a ;; esac) $fs part needs a mountpoint" ;;
	slice:efi)
		[ -n "$mount" ] || [ "$fb" = 1 ] || die "$at: an efi part needs mountpoint /boot/efi" ;;
	esac
	case "$type" in
	slice|md)
		mapfile -t targets < <(match_disks "$(jq -c '.target // []' <<< "$part")")
		[ -n "${targets[0]:-}" ] || die "$at: no disk matches $(jq -c '.target' <<< "$part") (disks: ${disks[*]})"
		if [ "$type" = slice ]; then
			index="$(jq -r '.index // 0' <<< "$part")"
			for d in "${targets[@]}"; do
				i="$index"; [ "$i" -gt 0 ] || i="$(next_index "$d")"
				plan_partition "$d" "$i" "$size" "$fs" "$mount" "$label" "$vg" ""
			done
		else
			need="$(min_members "$raid" md)"
			[ ${#targets[@]} -ge "$need" ] || die "$at: raid $raid needs $need disks, ${#targets[@]} match"
			j=${#M_LEVEL[@]}
			while case "$md_used" in *" $md_next "*) true ;; *) false ;; esac; do md_next=$((md_next + 1)); done
			M_LEVEL+=("$raid"); M_FS+=("$fs"); M_MOUNT+=("$mount"); M_LABEL+=("$label"); M_VG+=("$vg"); M_DEV+=("/dev/md$md_next"); M_AT+=("$at")
			md_next=$((md_next + 1))
			for d in "${targets[@]}"; do plan_partition "$d" "$(next_index "$d")" "$size" "md" "" "" "" "$j"; done
		fi
		;;
	lvm)
		name="$(f .name)"
		L_VG+=("$vg"); L_NAME+=("$name"); L_SIZE+=("$size"); L_RAID+=("$raid"); L_FS+=("$fs"); L_MOUNT+=("$mount"); L_LABEL+=("$label"); L_DEV+=("/dev/$vg/$name"); L_AT+=("$at")
		;;
	zfs)
		# a partition on every matching disk and one pool over them, which
		# the installer for FreeBSD makes
		mapfile -t targets < <(match_disks "$(jq -c '.target // []' <<< "$part")")
		[ -n "${targets[0]:-}" ] || die "$at: no disk matches $(jq -c '.target' <<< "$part") (disks: ${disks[*]})"
		Z_POOL="$(f .name)"; [ -n "$Z_POOL" ] || Z_POOL=zroot
		Z_VDEV="$(fb_vdev "$raid")"
		[ -n "$Z_VDEV" ] || die "$at: raid $raid is not a level of a ZFS pool (0 a stripe, 1 a mirror, 5 raidz, 6 raidz2)"
		Z_MOUNT="$mount"
		need="$(fb_need "$Z_VDEV")"
		[ ${#targets[@]} -ge "$need" ] || die "$at: $Z_VDEV needs $need disks, ${#targets[@]} match"
		for d in "${targets[@]}"; do plan_partition "$d" "$(next_index "$d")" "$size" zfs "" "" "" ""; done
		;;
	*) die "$at: unknown part type" ;;
	esac
done
# the volume groups: how many physical volumes each will have, for the
# raid levels that need a minimum
for i in "${!P_DISK[@]}"; do [ "${P_FS[$i]}" = lvm ] && VG_NPV[${P_VG[$i]}]=$(( ${VG_NPV[${P_VG[$i]}]:-0} + 1 )); done
for j in "${!M_LEVEL[@]}"; do [ "${M_FS[$j]}" = lvm ] && VG_NPV[${M_VG[$j]}]=$(( ${VG_NPV[${M_VG[$j]}]:-0} + 1 )); done
for k in "${!L_VG[@]}"; do
	[ -n "${VG_NPV[${L_VG[$k]}]:-}" ] || die "${L_AT[$k]}: volume group ${L_VG[$k]} of volume ${L_NAME[$k]} gets no physical volume on this machine"
	need="$(min_members "${L_RAID[$k]}" lvm)"
	if [ "${L_RAID[$k]}" = 0 ] && [ "${VG_NPV[${L_VG[$k]}]}" -lt 2 ]; then
		L_RAID[$k]="none"   # striping over one physical volume is linear
	elif [ "${VG_NPV[${L_VG[$k]}]}" -lt "$need" ]; then
		die "${L_AT[$k]}: volume ${L_NAME[$k]}: raid ${L_RAID[$k]} needs $need physical volumes in ${L_VG[$k]}, this machine gives ${VG_NPV[${L_VG[$k]}]}"
	fi
done
# what the boot loader needs
has_bios=0; has_efi=0; root_dev=""
for i in "${!P_DISK[@]}"; do
	[ "${P_FS[$i]}" = bios ] && has_bios=1
	[ "${P_FS[$i]}" = efi ] && has_efi=1
done
[ "$has_efi" = 1 ] || [ "$efi" = 0 ] || die "this machine boots with UEFI and the layout has no efi part"
[ "$has_bios" = 1 ] || [ "$efi" = 1 ] || [ "$arch" != amd64 ] || die "this machine boots with BIOS and the layout has no bios part"
jq -e '[.layout.parts[] | select(.mountpoint == "/")] | length == 1' >/dev/null <<< "$spec" || die "the layout must mount exactly one part at /"
if [ "$fb" = 1 ]; then fb_check_machine; else check_sizes; fi
check_left
check_expected
return 0
}
has_bios=0; has_efi=0; root_dev=""
if [ "$tl" = 1 ]; then tl_disks; elif [ "$keep" = 0 ]; then plan_layout; fi

# --- the uplink of this machine, and its interfaces ------------------------

# the network: the uplink of the specification where it has one (a PXE
# machine's), else what the rescue system was given on its kernel command
# line (ump rescue carries the running system's over), else what is
# configured
uplink_spec="$(jq -c '.network.uplink // empty' <<< "$spec")"
cmdline="$(cat /proc/cmdline)"
param() { for w in $cmdline; do case "$w" in "$1="*) printf '%s' "${w#*=}"; return 0 ;; esac; done; return 1; }
mac="$(param ump.mac || true)"
ip4="$(param ump.ip || true)"
ip6="$(param ump.ip6 || true)"
if [ -z "$mac" ]; then
	iface="$(ip -o route show default 2>/dev/null | awk '{for (i = 1; i <= NF; i++) if ($i == "dev") print $(i + 1)}' | head -n 1)"
	[ -n "$iface" ] && mac="$(cat "/sys/class/net/$iface/address")"
	if [ -n "$iface" ] && [ -z "$ip4" ]; then
		a="$(ip -o -4 addr show dev "$iface" scope global 2>/dev/null | awk '{print $4}' | head -n 1)"
		g="$(ip -o -4 route show default dev "$iface" 2>/dev/null | awk '{print $3}' | head -n 1)"
		[ -n "$a" ] && ip4="$a${g:+,$g}"
	fi
	if [ -n "$iface" ] && [ -z "$ip6" ]; then
		a="$(ip -o -6 addr show dev "$iface" scope global 2>/dev/null | awk '$0 !~ /deprecated|tentative|temporary/ {print $4}' | head -n 1)"
		g="$(ip -o -6 route show default dev "$iface" 2>/dev/null | awk '{print $3}' | head -n 1)"
		[ -n "$a" ] && ip6="$a${g:+,$g}"
	fi
fi
# (what this rescue system has itself, whatever the specification gives
# the new system: the FreeBSD rescue system is started with it)
rescue_mac="$mac"; rescue_ip4="$ip4"; rescue_ip6="$ip6"
if [ -n "$uplink_spec" ]; then
	net_from_spec "$uplink_spec"
else
	net_from_machine
fi
[ -n "$mac" ] || die "no network interface with a default route; the new system would be unreachable"

# chroot_resolv FILE: the resolver for a chroot, the rescue system's own
# (its systemd-resolved falls back to TCP where a firewall at the provider
# lets no UDP answers in), else the uplink's static resolvers or the
# public ones
chroot_resolv() {
	if grep -q '^nameserver' /etc/resolv.conf 2>/dev/null; then
		grep -E '^(nameserver|options|search) ' /etc/resolv.conf > "$1"
	else
		printf 'nameserver %s\n' ${dns:-1.1.1.1 8.8.8.8} > "$1"
	fi
}

# the interfaces: every wired one, by MAC. The uplink and those with a
# public address are external (ext01, ext02, ...), the rest internal
# (int01, ...), unless the profile keeps the kernel's names.
rename="$(jq -r 'if .network.rename == false then "no" else "yes" end' <<< "$spec")"
IF_MAC=(); IF_NAME=(); IF_KIND=(); IF_OLD=()
next_ext=1; next_int=1
private='^(10\.|192\.168\.|172\.(1[6-9]|2[0-9]|3[01])\.|100\.(6[4-9]|[7-9][0-9]|1[01][0-9]|12[0-7])\.|169\.254\.)'
for d in $(ls /sys/class/net | sort -V); do
	[ "$d" = lo ] && continue
	[ -e "/sys/class/net/$d/device" ] || continue         # a device, not a bond, vlan or bridge
	[ "$(cat "/sys/class/net/$d/type" 2>/dev/null)" = 1 ] || continue   # ethernet
	[ -d "/sys/class/net/$d/wireless" ] && continue
	m="$(cat "/sys/class/net/$d/address" 2>/dev/null || true)"
	case "$m" in ""|00:00:00:00:00:00) continue ;; esac
	kind=int
	if [ "$m" = "$mac" ]; then
		kind=ext
	elif ip -o -4 addr show dev "$d" scope global 2>/dev/null | awk '{print $4}' | grep -qvE "$private"; then
		kind=ext
	elif ip -o -6 addr show dev "$d" scope global 2>/dev/null | awk '{print $4}' | grep -qviE '^f[cd]'; then
		kind=ext
	fi
	IF_MAC+=("$m"); IF_KIND+=("$kind"); IF_OLD+=("$d")
	if [ "$rename" = yes ]; then
		if [ "$kind" = ext ]; then IF_NAME+=("$(printf 'ext%02d' "$next_ext")"); next_ext=$((next_ext + 1))
		else IF_NAME+=("$(printf 'int%02d' "$next_int")"); next_int=$((next_int + 1)); fi
	else
		IF_NAME+=("$d")
	fi
done
uplink=""
for i in "${!IF_MAC[@]}"; do [ "${IF_MAC[$i]}" = "$mac" ] && uplink="${IF_NAME[$i]}"; done
if [ -z "$uplink" ]; then
	[ -z "$uplink_spec" ] || die "the uplink of the specification, $mac, is no interface of this machine (it has ${IF_MAC[*]:-none})"
	# the uplink's MAC was given, but no such interface is up here: keep it
	uplink=uplink; [ "$rename" = yes ] && uplink=ext01
	IF_MAC=("$mac" "${IF_MAC[@]}"); IF_KIND=(ext "${IF_KIND[@]}"); IF_OLD=("?" "${IF_OLD[@]}"); IF_NAME=("$uplink" "${IF_NAME[@]}")
fi

[ "$tl" = 0 ] || tl_network
[ "$tl_mirror" = 0 ] || tl_repair

# --- the plan, printed ---------------------------------------------------

log "machine: $arch, $([ "$efi" = 1 ] && echo UEFI || echo BIOS) firmware, $(nproc) CPUs, $(awk '/^MemTotal/ {printf "%d", $2 / 1024}' /proc/meminfo) MB RAM"
log "image: $os for $arch from $image_url (profile ${profile_name:-?}, layout $layout_name)"
print_layout() {
d=""; for x in "${disks[@]}"; do d="${d:+$d, }$x ($(describe_disk "$x"))"; done
log "disks (${#disks[@]}): $d"
for x in "${disks[@]}"; do
	line=""
	for i in "${!P_DISK[@]}"; do
		[ "${P_DISK[$i]}" = "$x" ] || continue
		what="${P_FS[$i]}"
		[ "${P_FS[$i]}" = lvm ] && what="lvm (${P_VG[$i]})"
		[ "${P_FS[$i]}" = md ] && what="${M_DEV[${P_MD[$i]}]#/dev/} member"
		[ "${P_FS[$i]}" = zfs ] && what="zfs ($Z_POOL)"
		# (FreeBSD: the size as its plan carries it)
		psize="${P_SIZE[$i]}"; [ "$fb" = 0 ] || psize="$(fb_size "$x" "$psize" "${P_FS[$i]}")"
		line="${line:+$line, }${P_INDEX[$i]}: $psize $what${P_MOUNT[$i]:+ at ${P_MOUNT[$i]}}"
	done
	log "  $x: ${line:-erased, not used}"
done
for x in "${erase[@]}"; do log "  $x: erased, not used"; done
for x in "${all_disks[@]}"; do
	! chosen "$x" || continue
	size="$(disk_bytes "$x" 2>/dev/null)" || size=""
	log "  $x: left alone ($([ -n "$size" ] && human_size "$size" || echo "its size cannot be read"))"
done
for j in "${!M_LEVEL[@]}"; do
	what="${M_FS[$j]}"; [ "${M_FS[$j]}" = lvm ] && what="lvm (${M_VG[$j]})"
	log "  ${M_DEV[$j]#/dev/}: raid ${M_LEVEL[$j]} over $(for i in "${!P_DISK[@]}"; do [ "${P_MD[$i]}" = "$j" ] && printf '%s ' "${P_DISK[$i]}"; done), $what${M_MOUNT[$j]:+ at ${M_MOUNT[$j]}}"
done
for k in "${!L_VG[@]}"; do
	r="linear"; [ "${L_RAID[$k]}" != none ] && r="raid ${L_RAID[$k]}"
	log "  ${L_VG[$k]}/${L_NAME[$k]}: ${L_SIZE[$k]} $r ${L_FS[$k]}${L_MOUNT[$k]:+ at ${L_MOUNT[$k]}}"
done
if [ -n "$Z_POOL" ]; then
	log "  $Z_POOL: $Z_VDEV over $(for i in "${!P_DISK[@]}"; do if [ "${P_FS[$i]}" = zfs ]; then echo "${P_DISK[$i]}"; fi; done | paste -sd' ' -), at $Z_MOUNT"
	log "  made by the installer for FreeBSD in the UMP FreeBSD rescue system, whose boot image goes to $(fb_image_disks | paste -sd, - | sed 's/,/, /g') and starts from there"
fi
return 0
}
if [ "$tl" = 1 ]; then
tl_plan
else
if [ "$keep" = 0 ]; then print_layout; fi
log "network: $(net_plan); hostname $hostname; time zone $timezone"
ifs=""
for i in "${!IF_MAC[@]}"; do
	was=""
	if [ "${IF_OLD[$i]}" != "${IF_NAME[$i]}" ]; then was=", now ${IF_OLD[$i]}"; fi
	ifs="${ifs:+$ifs, }${IF_NAME[$i]} (${IF_KIND[$i]}, ${IF_MAC[$i]}$was)"
done
log "interfaces: $ifs$([ "$rename" = yes ] || printf '; kernel names kept')"
if [ -n "$private_list" ]; then
	log "$(jq -r '(if length > 1 then "private networks: " else "private network: " end) + (map("\(.address) in \(.network) (\(.cidr))") | join(", "))' <<< "$privates"); recorded, no interface configured"
fi
log "users: $(jq -r '[.users[] | "\(.name) (\(.keys | length) key(s)\(if .sudo then ", sudo" else "" end))"] | join(", ")' <<< "$spec")"
log "userdata: $(jq -r '.userdata | if length == 0 then "none" else map(.name) | join(" ") end' <<< "$spec"); firewall: $(jq -r '.firewall | if .policy == "drop" then "drop, allow " + ([.allow[] | if .proto == "icmp" then "icmp" else "\(.proto)/\(.port)\(if .from then " from " + .from else "" end)" end] | join(", ")) else "none" end' <<< "$spec")"
if [ "$fb" = 1 ]; then
	log "loader tunables: $(fb_tunables)"
else
log "kernel command line: $kernel_cmdline"
fi
# what an earlier attempt at FreeBSD left: its rescue system's boot log
[ "$keep" = 1 ] || fb_was
if [ "$dry" = 1 ] && [ "$keep" = 0 ]; then
	log "dry run: stopping here, no disk was touched"
	exit 0
fi
fi

# --- the image: the manifest first, so that a missing image costs no disk ---

# fetchable URL: what is fetched after the wipe can be fetched now: the
# server answers, with success, and not with an empty file. Its headers
# say so; where it refuses to send them alone (HEAD), or never answers
# that, the first byte is asked for, and read (a server that knows no
# ranges sends the whole file, of which no more is taken). Neither waits
# without end: nobody may be looking
fetchable() {
	local answer size got why
	if answer="$(curl -fsSIL --connect-timeout 10 --max-time 30 "$1" 2>/dev/null)"; then
		# (of several answers, redirects, the last)
		size="$(tr -d '\r' <<< "$answer" | awk 'toupper($1) ~ /^HTTP\// {n = ""} tolower($1) == "content-length:" {n = $2} END {print n}')"
		[ "$size" = 0 ] || return 0
	fi
	answer="$(mktemp)"
	got="$({ curl -fsSL --connect-timeout 30 --max-time 120 -r 0-0 -D "$answer" "$1" 2>"$answer.err" || true; } | head -c 1 | wc -c | tr -d ' ')"
	why="$(tr -d '\r' < "$answer" | awk 'toupper($1) ~ /^HTTP\// {n = $2} END {print n}')"
	# (curl's own line alone: what it says about a certificate goes on for
	# several more. After a 3* it is about the server that was redirected to)
	case "$why" in
	"") why="$(grep -m 1 '^curl: ' "$answer.err" || true)" ;;
	2*|3*) why="HTTP $why, $(grep -m 1 '^curl: ' "$answer.err" || echo "an empty file")" ;;
	*) why="HTTP $why" ;;
	esac
	rm -f "$answer" "$answer.err"
	[ "$got" = 1 ] || die "the image cannot be fetched from $1 (${why:-no answer})"
}

fetch_manifest() {
log "fetching the manifest"
manifest="$(curl -fsSL --connect-timeout 30 --max-time 120 "$image_url/manifest.json")" || die "cannot fetch $image_url/manifest.json; the storage must $([ "$tl" = 1 ] && echo "have the manifest of this Talos (see images/talos/README.md)" || echo "serve the image (see images/base/README.md)")"
family="$(printf '%s' "$manifest" | jq -r '.family // "image"')"
image_version="$(printf '%s' "$manifest" | jq -r '.version // empty')"
image_kernel="$(printf '%s' "$manifest" | jq -r '.kernel // empty')"
# the size of the installed system: the root file system must hold twice it
unpacked_mb="$(printf '%s' "$manifest" | jq -r '.unpacked_mb // empty')"
# a manifest may say why there is nothing for this machine (Arch Linux on
# arm64)
unsupported="$(printf '%s' "$manifest" | jq -r '.unsupported // empty')"
[ -z "$unsupported" ] || die "$os on $arch: $unsupported"
if [ "$tl" = 1 ]; then
	[ "$family" = talos ] || die "$os is Talos, and its manifest is of the family $family"
	tl_manifest
	return 0
fi
case "$family" in
image)
	want_sum="$(printf '%s' "$manifest" | jq -r '.files["rootfs.tar.zst"].sha256 // empty')"
	[ -n "$want_sum" ] || die "the manifest names no rootfs.tar.zst checksum"
	fetchable "$image_url/rootfs.tar.zst"
	log "image $os version ${image_version:-?}, kernel ${image_kernel:-?}, ${unpacked_mb:-?} MB unpacked"
	;;
nixos)
	for k in channel nix.url nix.sha256 state_version; do
		[ -n "$(printf '%s' "$manifest" | jq -r ".$k // empty")" ] || die "the NixOS manifest names no $k"
	done
	fetchable "$(printf '%s' "$manifest" | jq -r .nix.url)"
	# (and UMP's own files, which no NixOS is made without: small ones)
	for k in nixos/ump.nix motd.sh bashrc.sh; do
		curl -fsSL --connect-timeout 30 --max-time 120 -o /dev/null "$storage/install/$k" || die "cannot fetch $storage/install/$k"
	done
	log "image $os: NixOS from the channel $(printf '%s' "$manifest" | jq -r .channel), installed with nixos-install"
	;;
arch)
	for k in bootstrap.url bootstrap.sha256 mirror; do
		[ -n "$(printf '%s' "$manifest" | jq -r ".$k // empty")" ] || die "the Arch Linux manifest names no $k"
	done
	[ "$(printf '%s' "$manifest" | jq -r '.packages | length')" -gt 0 ] || die "the Arch Linux manifest names no packages"
	fetchable "$(printf '%s' "$manifest" | jq -r .bootstrap.url)"
	if [ -n "$(printf '%s' "$manifest" | jq -r '.cachyos // empty')" ]; then
		for k in cachyos.mirror cachyos.keyring.url cachyos.keyring.sha256; do
			[ -n "$(printf '%s' "$manifest" | jq -r ".$k // empty")" ] || die "the CachyOS manifest names no $k"
		done
		fetchable "$(printf '%s' "$manifest" | jq -r .cachyos.keyring.url)"
		log "image $os: CachyOS from $(printf '%s' "$manifest" | jq -r .cachyos.mirror) over Arch Linux from $(printf '%s' "$manifest" | jq -r .mirror) (bootstrap $(printf '%s' "$manifest" | jq -r .bootstrap.release)), installed with pacstrap"
		log "CachyOS is experimental in UMP: not for production unless you know what you are doing (docs/oses.md#cachyos)"
	else
		log "image $os: Arch Linux from $(printf '%s' "$manifest" | jq -r .mirror) (bootstrap $(printf '%s' "$manifest" | jq -r .bootstrap.release)), installed with pacstrap"
	fi
	;;
freebsd)
	# (keep-data refuses the family below, whatever the layout)
	if [ "$keep" = 0 ]; then
		if [ "$fb" = 0 ]; then
			fb=1
			die "layout $layout_name has no zfs part: $os is FreeBSD, whose root is a ZFS pool; its layouts are the ZFS ones (zfs, zfs-mirror, zfs-raidz)"
		fi
		fb_manifest
	fi
	;;
talos) die "the manifest of $os is of the family talos, and $os is not Talos" ;;
*) die "the manifest's family $family is not one this installer knows (image, nixos, arch, freebsd, talos)" ;;
esac
[ "$fb" = 0 ] || [ "$family" = freebsd ] || die "layout $layout_name is a ZFS layout, which only FreeBSD takes; $os is of the family $family"
# the userdata must be of the kind the system takes
want_ud=bash; [ "$family" = nixos ] && want_ud=nix
bad_ud="$(jq -r --arg t "$want_ud" '[.userdata[] | select((.type // "bash") != $t) | .name] | join(", ")' <<< "$spec")"
[ -z "$bad_ud" ] || die "userdata $bad_ud is not of the type $os takes ($want_ud)"
return 0
}
fetch_manifest
[ "$keep" = 1 ] || [ "$fb" = 1 ] || [ "$tl" = 1 ] || check_root
if [ "$keep" = 1 ]; then
	# keep-data: the old system found, read-only, and what becomes of every
	# volume: the plan. The image's size is part of it, hence the manifest
	# first. Nothing is written without the plan confirmed (--confirm).
	[ "$family" = image ] || die "keep-data installs the images (Ubuntu, Debian) in this version; $os is of the family $family, which it does not support yet"
	kd_detect
	while IFS= read -r line; do log "$line"; done < <(kd_text)
	log "plan: $(jq -r .hash <<< "$kd_plan") (sha256; --confirm takes it)"
	if [ "$dry" = 1 ]; then
		if [ -n "$plan_file" ]; then
			kd_public > "$plan_file"; log "plan file: $plan_file"
			log "the plan is made: stopping here, no disk was touched; --confirm with its hash installs it"
		else
			log "dry run: stopping here, no disk was touched"
		fi
		exit 0
	fi
	kd_confirmed
	mapfile -t disks < <(jq -r '.boot.disks[]' <<< "$kd_plan")
	boot_disk="$(jq -r .boot.disk <<< "$kd_plan")"
	[ -z "$(jq -r .boot.esp <<< "$kd_plan")" ] || has_efi=1
fi

# --- the disks ---------------------------------------------------------

# kill_chrooted: ends what still runs in the new system or a bootstrap
# (a gpg-agent that pacman-key started there, a daemon a userdata
# script left): it keeps the root file system busy, and an attempt
# after a failed one could not release the disks. Every process whose
# root is not the rescue system's: nothing of the rescue system runs
# chrooted, and once its file system is unmounted lazily, the root of a
# process left behind no longer reads as a path under $TARGET.
kill_chrooted() {
	local p r found=""
	for p in /proc/[0-9]*; do
		r="$(readlink "$p/root" 2>/dev/null)" || continue
		[ "$r" = / ] || { kill -9 "${p#/proc/}" 2>/dev/null && found=1; }
	done
	[ -z "$found" ] || sleep 1
	return 0
}

# release_disks: nothing uses the chosen disks any more: swap, mounts,
# volume groups and mappings. No byte on a disk changes
release_disks() {
[ "$keep" = 0 ] || die "keep-data: the disks are never wiped"
kill_chrooted
# (only what lies on the chosen disks: swap or a volume of a disk that is
# left alone, which somebody turned on, mounted or started here, stays as
# it is)
busy_swaps | while IFS= read -r name; do swapoff "$name" 2>/dev/null || true; done
# a swap file of an earlier attempt whose file system was unmounted under
# it cannot be found by its name any more, and keeps its disk busy
stale_swap="$(busy_swaps | paste -sd' ' -)"
[ -z "$stale_swap" ] || die "swap of an earlier attempt is still active ($stale_swap) and keeps a disk busy; reboot the rescue system (ump server rescue with a reboot) and run the installation again"
while read -r src tgt; do
	# (\040 is a blank; printf takes three digits after \0, so that one that
	# follows in the name stays there)
	printf -v tgt '%b' "${tgt//\\/\\0}"
	for x in $(disks_under "$src"); do if chosen "$x"; then umount -l "$tgt" 2>/dev/null || true; break; fi; done
done < <(disk_fact_mounts)
# whatever an earlier attempt left on $TARGET
for _ in 1 2 3 4 5; do mountpoint -q "$TARGET" && umount -R -l "$TARGET" 2>/dev/null || break; done
while IFS='|' read -r kind id name on; do
	# (by the UUID: a group on a disk that is left alone may have the same name)
	if [ "$kind" = "volume group" ] && all_chosen $on; then vgchange -an -S "vg_uuid=$id" >/dev/null 2>&1 || true; fi
done < <(on_disks)
# a mapping LVM no longer knows (its metadata wiped by an earlier
# attempt) still holds its disk: removed when it sits on ours alone, the
# upper ones before those under them
for _ in 1 2 3 4 5; do
	removed=""
	while read -r dm name; do
		if all_chosen $(disks_under "$dm") && dmsetup remove "$name" 2>/dev/null; then removed=1; fi
	done < <(disk_fact_maps)
	[ -n "$removed" ] || break
done
return 0
}

# tl_fact_table DEVICE: the partitions in the table that lies on it, whether
# the kernel shows them or not: the number, where it begins and how long it
# is, in bytes, and the name
tl_fact_table() { { tl_lim 20 partx -g -s -o NR,START,SECTORS,NAME - "$1" 2>/dev/null || true; } | awk '$1 ~ /^[0-9]+$/ {printf "%d %.0f %.0f %s\n", $1, $2 * 512, $3 * 512, $4}'; }
# old_talos: where the disks that are erased start an old Talos from, one
# place per line: the partition's number, the disk, the byte, and how much
# goes there: the first MiB, or all of a partition that is smaller. It is
# every partition but those of its configuration and its data, by the table
# on the disk itself: so each half of a mirror over whole disks has them,
# whether the array runs or not. A Talos in an array over partitions is
# started from others beside it, which can be a mirror too; and UEFI also
# finds the table that begins such a partition: there those are taken that
# lie within
old_talos() {
	local x n p at size names members within
	for x in $chosen_disks; do
		members="$(lsblk -nr -o PATH,TYPE,PKNAME,FSTYPE "$x" | awk -v d="${x#/dev/}" '$2 == "part" && $3 == d && $4 == "linux_raid_member" {n = $1; sub(/.*[^0-9]/, "", n); print n, $1}')"
		names="$(lsblk -nr -o PARTLABEL "$x"; for p in "$x" $(awk '{print $2}' <<< "$members"); do tl_fact_names "$p"; done)"
		grep -xF STATE <<< "$names" >/dev/null || continue
		tl_fact_table "$x" | while read -r n at size names; do
			p="$(awk -v n="$n" '$1 == n {print $2}' <<< "$members")"
			if [ -n "$p" ]; then
				within="$(tl_fact_table "$p")"
				[ -z "$within" ] || { awk -v x="$x" -v at="$at" '{printf "%d %s %.0f %.0f %s\n", $1, x, at + $2, $3, $4}' <<< "$within"; continue; }
				# (the beginning of the array that STATE is in)
				! grep -xF STATE <<< "$(lsblk -nr -o PARTLABEL "$p")" >/dev/null || continue
			fi
			echo "$n $x $at $size $names"
		done
	done | awk '$5 !~ /^(STATE|META|EPHEMERAL|IMAGECACHE|[a-z]-.*)$/ {print $1, $2, $3, ($4 < 1048576 ? $4 : "1M")}' | sort -n -s
}
# old_talos_away PLACES: the beginning of each of these (old_talos) is
# zeroed, EFI on every disk before the next partition on any: until nothing
# starts it any more, the old Talos is whole. A run that is cut off after
# its configuration is gone would leave one that starts open to everybody.
# A disk that does not take it keeps no other from losing its own: then 1,
# and old_talos_on names the disks that may start it still
old_talos_away() {
	local d at size
	[ "$keep" = 0 ] || die "keep-data: the disks are never wiped"
	old_talos_on=""
	[ -n "$1" ] || return 0
	while read -r _ d at size; do
		dd if=/dev/zero of="$d" bs="$size" count=1 seek="$at" oflag=seek_bytes conv=notrunc,fsync status=none || old_talos_on="$old_talos_on $d"
	done <<< "$1"
	old_talos_on="$(printf '%s\n' $old_talos_on | sort -u)"
	# (udev reads the table of a disk again that was open for writing, and for
	# a moment the partitions are gone: who asks for them then sees none)
	udevadm settle || true
	[ -z "$old_talos_on" ]
}

# stop_arrays: the arrays on the chosen disks, wiped while they run: what
# one holds (a volume group) would be there again when the new one is made
# at the same place. Then they are stopped, the upper of two before the
# lower, and their members wiped with everything else.
stop_arrays() {
[ "$keep" = 0 ] || die "keep-data: the disks are never wiped"
for _ in 1 2 3 4; do
	running=""
	for a in $(disk_fact_running); do
		all_chosen $(disks_under "$a") || continue
		for p in $(lsblk -nr -o PATH "$a" 2>/dev/null | awk '{l[NR] = $0} END {for (i = NR; i > 0; i--) print l[i]}'); do wipefs -af "$p" >/dev/null 2>&1 || true; done
		mdadm --stop "$a" >/dev/null 2>&1 || running=1
	done
	[ -n "$running" ] || break
done
return 0
}

# The whole-disk steps: every disk released, wiped and partitioned, the
# layout's arrays, volume groups and file systems made. Never with
# --keep-data, which calls kd_write instead, nor for Talos (tl_write).
wipe_disks() {
[ "$keep" = 0 ] || die "keep-data: the disks are never wiped"
# (what a keep-data installation that failed here still held in memory
# of an old system is of no use once the disks are wiped)
rm -rf /run/ump-keep-data
log "releasing the disks"
release_disks

# (the disks are as they were when the plan was made, right before the
# first write once more)
check_expected
writing_begins
log "wiping the disks"
old_talos_away "$(old_talos)" || die "$(and_list $old_talos_on) cannot be erased"
stop_arrays
for x in "${disks[@]}" "${erase[@]}"; do
	for p in $(lsblk -nr -o PATH "$x" | tail -n +2); do wipefs -af "$p" >/dev/null 2>&1 || true; done
	sgdisk --zap-all "$x" >/dev/null 2>&1 || true
	wipefs -af "$x" >/dev/null
	dd if=/dev/zero of="$x" bs=1M count=2 conv=notrunc status=none 2>/dev/null || true
done
partprobe "${disks[@]}" "${erase[@]}" >/dev/null 2>&1 || true
udevadm settle
pvscan --cache >/dev/null 2>&1 || true
# FreeBSD: its installer partitions, in its own rescue system
[ "$family" != freebsd ] || return 0

log "partitioning"
sg_size() { # sg_size DISK SIZE -> the end argument for sgdisk
	case "$2" in
	rest|all|100%) echo 0 ;;
	*%) echo "+$(( $(disk_bytes "$1") / 100 * ${2%\%} / 1024 / 1024 ))M" ;;
	*) echo "+$2" ;;
	esac
}
type_code() { case "$1" in bios) echo ef02 ;; efi) echo ef00 ;; swap) echo 8200 ;; lvm) echo 8e00 ;; md) echo fd00 ;; *) echo 8300 ;; esac; }
for x in "${disks[@]}"; do
	args=()
	# every partition in index order, the one that takes the rest last
	for pass in fixed rest; do
		for i in $(for i in "${!P_DISK[@]}"; do [ "${P_DISK[$i]}" = "$x" ] && echo "${P_INDEX[$i]} $i"; done | sort -n | cut -d' ' -f2); do
			case "${P_SIZE[$i]}" in rest|all|100%) [ "$pass" = rest ] || continue ;; *) [ "$pass" = fixed ] || continue ;; esac
			name="${P_LABEL[$i]:-${P_FS[$i]}}"
			args+=(-n "${P_INDEX[$i]}:0:$(sg_size "$x" "${P_SIZE[$i]}")" -t "${P_INDEX[$i]}:$(type_code "${P_FS[$i]}")" -c "${P_INDEX[$i]}:$name")
		done
	done
	[ ${#args[@]} -gt 0 ] || continue
	# (a GUID that was given: by it a later look knows the table for this run's)
	guid="$(table_guid "$x")"; [ -z "$guid" ] || args=("--disk-guid=$guid" "${args[@]}")
	sgdisk "${args[@]}" "$x" >/dev/null || die "partitioning $x failed"
done
partprobe "${disks[@]}" >/dev/null 2>&1 || true
udevadm settle
partdev() { # partdev DISK N
	local p
	p="$(lsblk -nr -o PATH,PARTN "$1" 2>/dev/null | awk -v n="$2" '$2 == n {print $1}' | head -n 1)"
	if [ -z "$p" ]; then case "$1" in *[0-9]) p="${1}p$2" ;; *) p="$1$2" ;; esac; fi
	is_block "$p" || die "partition $2 of $1 did not appear"
	printf '%s' "$p"
}
for i in "${!P_DISK[@]}"; do P_DEV[$i]="$(partdev "${P_DISK[$i]}" "${P_INDEX[$i]}")"; done

# clear_array DEVICE: a new array holds what its members held at the same
# place before, and a volume group found in it comes up by itself and
# keeps it busy: the group deactivated, what is left of it forgotten. The
# group may come up while this looks, hence the turns
clear_array() {
	local id p
	for _ in 1 2 3 4 5 6 7 8 9 10; do
		for id in $(pvs --noheadings -o vg_uuid "$1" 2>/dev/null || true); do vgchange -an -S "vg_uuid=$id" >/dev/null 2>&1 || true; done
		for p in $(lsblk -nr -o NAME,TYPE "$1" 2>/dev/null | awk '$2 == "lvm" {print $1}' | sort -u); do dmsetup remove "$p" 2>/dev/null || true; done
		wipefs -af "$1" >/dev/null 2>&1 || true
		udevadm settle
		[ -n "$(lsblk -nr -o PATH "$1" 2>/dev/null | tail -n +2)" ] || return 0
		sleep 0.5
	done
}
if [ ${#M_LEVEL[@]} -gt 0 ]; then
	log "md arrays"
	for j in "${!M_LEVEL[@]}"; do
		members=(); for i in "${!P_DISK[@]}"; do [ "${P_MD[$i]}" = "$j" ] && members+=("${P_DEV[$i]}"); done
		mdadm --create "${M_DEV[$j]}" --level="${M_LEVEL[$j]}" --raid-devices="${#members[@]}" --metadata=1.2 --force --run "${members[@]}" >/dev/null 2>&1 || die "mdadm --create ${M_DEV[$j]} failed"
	done
	udevadm settle
	for a in "${M_DEV[@]}"; do clear_array "$a"; done
fi
return 0
}

format() { # format DEV FS LABEL [UUID]
	local l=() u="${4:-}"
	# keep-data: only a device the confirmed plan names, still as the plan saw it
	[ "$keep" = 0 ] || kd_may_format "$1" "$2"
	case "$2" in
	efi|vfat) [ -n "$3" ] && l=(-n "$3"); [ -z "$u" ] || l+=(-i "${u//-/}"); mkfs.vfat -F 32 "${l[@]}" "$1" >/dev/null ;;
	# without orphan_file and metadata_csum_seed, which a current mkfs.ext4
	# turns on and the GRUB of older releases (Ubuntu 22.04) cannot read
	ext4) [ -n "$3" ] && l=(-L "$3"); [ -z "$u" ] || l+=(-U "$u"); mkfs.ext4 -q -F -O ^orphan_file,^metadata_csum_seed "${l[@]}" "$1" ;;
	xfs) [ -n "$3" ] && l=(-L "$3"); [ -z "$u" ] || l+=(-m "uuid=$u"); command -v mkfs.xfs >/dev/null || die "mkfs.xfs is missing"; mkfs.xfs -f -q "${l[@]}" "$1" ;;
	btrfs) [ -n "$3" ] && l=(-L "$3"); [ -z "$u" ] || l+=(-U "$u"); command -v mkfs.btrfs >/dev/null || die "mkfs.btrfs is missing"; mkfs.btrfs -f -q "${l[@]}" "$1" >/dev/null ;;
	swap) [ -n "$3" ] && l=(-L "$3"); mkswap -f "${l[@]}" "$1" >/dev/null ;;
	lvm) pvcreate -ff -y "$1" >/dev/null ;;
	bios|none|md) ;;
	*) die "unknown file system $2" ;;
	esac
}
add_pv() { VG_PVS[$1]="${VG_PVS[$1]:-}${VG_PVS[$1]:+ }$2"; }

make_layout() {
[ "$keep" = 0 ] || die "keep-data: no layout is made"
if [ "$family" = freebsd ]; then
	# FreeBSD: no layout is made here. The disks get the boot image of the
	# UMP FreeBSD rescue system instead, each straight from the download,
	# and on its partition umpboot the boot config: the words that system
	# starts with, root's keys, and the plan for its installer.
	mapfile -t fb_disks < <(fb_image_disks)
	log "writing the FreeBSD rescue system to $(printf '%s\n' "${fb_disks[@]}" | paste -sd, - | sed 's/,/, /g')"
	fb_conf="$(mktemp -d)"
	mkdir "$fb_conf/mnt"
	fb_cmdline > "$fb_conf/cmdline"; fb_fact_keys > "$fb_conf/authorized_keys"; fb_plan > "$fb_conf/plan.json"
	for x in "${fb_disks[@]}"; do
		sumfile="$(mktemp)"
		rm -f "$sumfile"
		curl -fsSL "$fb_rescue_url/disk.img.zst" \
			| tee >(sha256sum | cut -d' ' -f1 > "$sumfile") \
			| zstd -dc \
			| dd of="$x" bs=1M conv=fsync status=none || die "writing the boot image of the FreeBSD rescue system to $x failed"
		for _ in $(seq 1 100); do [ -s "$sumfile" ] && break; sleep 0.1; done
		have_sum="$(cat "$sumfile" 2>/dev/null || true)"
		rm -f "$sumfile"
		[ "$have_sum" = "$fb_image_sum" ] || die "checksum mismatch for disk.img.zst: manifest $fb_image_sum, download ${have_sum:-?}; $x holds what was downloaded"
		# the image's backup partition table is where the image ended: it
		# moves to the end of the disk; and the disk and its partitions get
		# GUIDs of their own, the image being on several disks
		guid="$(table_guid "$x")"
		sgdisk -e -G ${guid:+"--disk-guid=$guid"} "$x" >/dev/null 2>&1 || die "the partition table of the boot image on $x could not be fitted to the disk"
		partprobe "$x" >/dev/null 2>&1 || true
		udevadm settle
		p=""
		for _ in $(seq 1 50); do
			p="$(lsblk -lnpo NAME,PARTLABEL "$x" 2>/dev/null | awk '$2 == "umpboot" {print $1; exit}')"
			[ -z "$p" ] || break
			sleep 0.2
		done
		[ -n "$p" ] || die "the boot image on $x has no partition umpboot"
		mount -t vfat "$p" "$fb_conf/mnt" || die "mounting $p, the partition umpboot of $x, failed"
		mkdir -p "$fb_conf/mnt/ump"
		cp "$fb_conf/cmdline" "$fb_conf/authorized_keys" "$fb_conf/plan.json" "$fb_conf/mnt/ump/" || die "writing the boot config to $p failed"
		umount "$fb_conf/mnt" || die "unmounting $p failed"
	done
	sync
	rm -f "$fb_conf/cmdline" "$fb_conf/authorized_keys" "$fb_conf/plan.json"
	rmdir "$fb_conf/mnt" "$fb_conf"
	return 0
fi
log "file systems"
for i in "${!P_DISK[@]}"; do
	format "${P_DEV[$i]}" "${P_FS[$i]}" "${P_LABEL[$i]}"
	[ "${P_FS[$i]}" = lvm ] && add_pv "${P_VG[$i]}" "${P_DEV[$i]}"
done
for j in "${!M_LEVEL[@]}"; do
	format "${M_DEV[$j]}" "${M_FS[$j]}" "${M_LABEL[$j]}"
	[ "${M_FS[$j]}" = lvm ] && add_pv "${M_VG[$j]}" "${M_DEV[$j]}"
done
if [ ${#VG_PVS[@]} -gt 0 ]; then
	log "volume groups: $(for vg in "${!VG_PVS[@]}"; do printf '%s (%s) ' "$vg" "${VG_PVS[$vg]}"; done)"
	for vg in "${!VG_PVS[@]}"; do vgcreate -y "$vg" ${VG_PVS[$vg]} >/dev/null || die "vgcreate $vg failed"; done
	for k in "${!L_VG[@]}"; do
		npv="$(vgs --noheadings -o pv_count "${L_VG[$k]}" | tr -d ' ')"
		sz=()
		case "${L_SIZE[$k]}" in
		rest|all|100%) sz=(-l 100%FREE) ;;
		*%) sz=(-l "${L_SIZE[$k]}VG") ;;
		*) sz=(-L "${L_SIZE[$k]}") ;;
		esac
		kind=()
		case "${L_RAID[$k]}" in
		0) kind=(--type striped -i "$npv") ;;
		1) kind=(--type raid1 -m 1) ;;
		5) kind=(--type raid5 -i $((npv - 1))) ;;
		6) kind=(--type raid6 -i $((npv - 2))) ;;
		10) kind=(--type raid10 -i $((npv / 2)) -m 1) ;;
		esac
		lvcreate -y "${sz[@]}" "${kind[@]}" -n "${L_NAME[$k]}" "${L_VG[$k]}" >/dev/null || die "lvcreate ${L_VG[$k]}/${L_NAME[$k]} failed"
	done
	udevadm settle
	for k in "${!L_VG[@]}"; do format "${L_DEV[$k]}" "${L_FS[$k]}" "${L_LABEL[$k]}"; done
fi
return 0
}
# Talos: a disk image, which needs none of this and has no root file system
# to go on with
if [ "$tl" = 1 ]; then
	tl_run
	exit 0
fi
if [ "$keep" = 1 ]; then
	kd_write
else
	wipe_disks
	make_layout
fi
# FreeBSD: nothing more from here. Its rescue system is on the disks, the
# firmware starts it at the next boot, and its installer does the rest
# with the same specification.
if [ "$family" = freebsd ]; then
	log "staged: the UMP FreeBSD rescue system is on the disks, with its boot config; a reboot starts it, and the installation goes on there"
	exit 0
fi

# --- mounting: root first, then the rest by depth -------------------------

MOUNTS=()   # "mountpoint dev fs"
declare -A MOUNT_OPTS=()   # mountpoint -> mount options (keep-data: the root's subvolume)
SWAPS=()
efi_dev=""
collect() { # collect DEV FS MOUNT
	case "$2" in
	swap) SWAPS+=("$1") ;;
	efi) [ -n "$efi_dev" ] || { efi_dev="$1"; MOUNTS+=("$3 $1 vfat"); } ;;
	bios|lvm|md|none) ;;
	*) [ -n "$3" ] && MOUNTS+=("$3 $1 $2") ;;
	esac
}
for i in "${!P_DISK[@]}"; do collect "${P_DEV[$i]}" "${P_FS[$i]}" "${P_MOUNT[$i]}"; done
for j in "${!M_LEVEL[@]}"; do collect "${M_DEV[$j]}" "${M_FS[$j]}" "${M_MOUNT[$j]}"; done
for k in "${!L_VG[@]}"; do collect "${L_DEV[$k]}" "${L_FS[$k]}" "${L_MOUNT[$k]}"; done
[ "$keep" = 0 ] || kd_mounts
mapfile -t MOUNTS < <(printf '%s\n' "${MOUNTS[@]}" | awk '{print length($1), $0}' | sort -n | cut -d' ' -f2-)
root_dev=""
for m in "${MOUNTS[@]}"; do set -- $m; [ "$1" = / ] && root_dev="$2"; done
[ -n "$root_dev" ] || die "nothing is mounted at /"
root_mb="$(lsblk -dnr -o SIZE -b "$root_dev" | awk '{printf "%d", $1 / 1024 / 1024}')"
# (keep-data checked the root, or the room on it, for its plan)
if [ "$keep" = 0 ] && [ -n "$unpacked_mb" ] && [ "$root_mb" -lt $((unpacked_mb * 2)) ]; then
	die "the root file system ($root_mb MB) is too small for the image ($unpacked_mb MB unpacked)"
fi

log "mounting the new system at $TARGET"
mkdir -p "$TARGET"
# the directory above $TARGET a private mount of its own, before the new
# system is mounted: nothing mounted there is copied into the mount
# namespaces of the rescue system's services (resolved, udevd, networkd).
# A copy of a mount made private later (the Arch Linux bootstrap's) would
# never see it unmounted, and keep the disks busy for the next attempt.
# Not $TARGET itself: nixos-generate-config would take that mount for a
# second root file system.
target_parent="$(dirname "$TARGET")"
if ! mountpoint -q "$target_parent"; then
	mount --bind "$target_parent" "$target_parent" && mount --make-private "$target_parent" || die "cannot make $target_parent a private mount"
fi
for m in "${MOUNTS[@]}"; do
	set -- $m
	mkdir -p "$TARGET$1"
	mount -t "$3" ${MOUNT_OPTS[$1]:+-o "${MOUNT_OPTS[$1]}"} "$2" "$TARGET$1" || die "mounting $2 at $1 failed"
done
cleanup() {
	set +e
	kill_chrooted
	# a swap file on the new root keeps it busy: off before it is unmounted
	[ -n "${target_swap:-}" ] && swapoff "$target_swap" 2>/dev/null && rm -f "$target_swap"
	# what is mounted into the Arch Linux bootstrap
	[ -n "${arch_boot:-}" ] && arch_umount
	mountpoint -q /nix && umount -l /nix 2>/dev/null
	for m in "$TARGET/dev/pts" "$TARGET/run" "$TARGET/sys" "$TARGET/proc" "$TARGET/dev"; do mountpoint -q "$m" && umount -l "$m" 2>/dev/null; done
	for ((n = ${#MOUNTS[@]} - 1; n >= 0; n--)); do set -- ${MOUNTS[$n]}; mountpoint -q "$TARGET$1" && umount -l "$TARGET$1" 2>/dev/null; done
	[ "$keep" = 0 ] || kd_cleanup
}
at_end=cleanup
[ "$keep" = 0 ] || [ -z "$efi_dev" ] || kd_esp_aside

# the administrator: the first sudo user other than root, else root, as
# ump picks it; ump logs in as it
admin="$(jq -r '([.users[] | select(.sudo == true and .name != "root")][0].name) // ([.users[] | select(.name == "root")][0].name) // .users[0].name' <<< "$spec")"

# the firewall ruleset, the same for every system: input policy, and the
# same list for new connections forwarded in from the external interfaces
nft_ruleset() {
	ext=""; for i in "${!IF_MAC[@]}"; do [ "${IF_KIND[$i]}" = ext ] && ext="${ext:+$ext, }\"${IF_NAME[$i]}\""; done
	# the allowed entries, for the input chain (dport) and for the forward
	# chain, where the destination port is the container's after the DNAT
	# of a published port, so the original one is matched; ICMPv6 is
	# protocol 58, by number because an older nft resolves the name
	# through /etc/protocols only
	allow() { # allow input|forward
		if [ "$1" = input ]; then
			jq -r '.firewall.allow[] | if .proto == "icmp" then "    ip protocol icmp accept\n    meta l4proto 58 accept" else (if .from then (if (.from | test(":")) then "    ip6 saddr " + .from + " " else "    ip saddr " + .from + " " end) else "    " end) + .proto + " dport " + .port + " accept" end' <<< "$spec"
		else
			jq -r '.firewall.allow[] | if .proto == "icmp" then "    ip protocol icmp accept\n    meta l4proto 58 accept" else (if .from then (if (.from | test(":")) then "    ip6 saddr " + .from + " " else "    ip saddr " + .from + " " end) else "    " end) + "meta l4proto " + .proto + " ct original proto-dst " + .port + " accept" end' <<< "$spec"
		fi
	}
	echo "#!/usr/sbin/nft -f"
	echo "# written by UMP from the profile's firewall section; nft -f after editing"
	echo "flush ruleset"
	echo "table inet filter {"
	echo "  chain input {"
	echo "    type filter hook input priority 0; policy drop;"
	echo "    iif lo accept"
	echo "    ct state established,related accept"
	echo "    ct state invalid drop"
	allow input
	echo "  }"
	echo "  # Forwarded traffic (containers, virtual machines) passes, except"
	echo "  # new connections coming in on the external interfaces: those are"
	echo "  # held to the same list, by the port they were addressed to. A"
	echo "  # port a container publishes (docker run -p) is reachable only"
	echo "  # when it is allowed here, whatever the container engine adds."
	echo "  chain forward {"
	echo "    type filter hook forward priority 0; policy accept;"
	echo "    ct state established,related accept"
	echo "    ct state invalid drop"
	echo "    iifname { ${ext:-\"ext*\"} } ct state new jump forward-in"
	echo "  }"
	echo "  chain forward-in {"
	allow forward
	echo "    drop"
	echo "  }"
	echo "  chain output {"
	echo "    type filter hook output priority 0; policy accept;"
	echo "  }"
	echo "}"
}

# --- Arch Linux: pacstrap from the mirrors, out of the monthly bootstrap ---

# Arch is a rolling release: there is no image to unpack, but the official
# bootstrap tarball (pinned by the manifest, from archive.archlinux.org)
# runs pacstrap, which installs the manifest's packages as the mirror has
# them today; pacman checks every package's signature against the Arch
# keyring. The bootstrap lives on the new disk, not in the rescue system's
# memory, and is removed afterwards.
arch_umount() {
	local m
	kill_chrooted
	for m in mnt dev sys proc; do
		mountpoint -q "$arch_boot/$m" && umount -R -l "$arch_boot/$m" 2>/dev/null
	done
	return 0
}

# CachyOS: Arch Linux with CachyOS's repositories in front of Arch's,
# whose packages are built for newer CPUs (x86-64-v3: AVX2 and more) and
# win over Arch's of the same name, its own pacman and kernel among them.
# The keyring package comes pinned by its checksum, as the bootstrap
# does; it makes pacman trust the keys that sign CachyOS's packages.
cachyos_level=""

# cachyos_conf FILE Server|Include LEVEL: CachyOS's repositories in front
# of the first repository of the pacman.conf FILE: those of LEVEL
# (x86-64-v3, x86-64-v4; none for the plain x86_64 ones alone), with the
# manifest's mirror (Server, for the bootstrap's stock pacman, which
# knows no $arch_v3) or CachyOS's mirror lists (Include, for the new
# system, whose pacman is CachyOS's)
cachyos_conf() {
	local file="$1" how="$2" level="$3" cmirror blocks="" r v=""
	cmirror="$(jq -r .cachyos.mirror <<< "$manifest")"
	case "$level" in x86-64-v3) v=v3 ;; x86-64-v4) v=v4 ;; esac
	if [ -n "$v" ]; then
		for r in "cachyos-$v" "cachyos-core-$v" "cachyos-extra-$v"; do
			if [ "$how" = Server ]; then
				blocks="$blocks[$r]\nServer = $cmirror/x86_64_$v/\$repo\n\n"
			else
				blocks="$blocks[$r]\nInclude = /etc/pacman.d/cachyos-$v-mirrorlist\n\n"
			fi
		done
	fi
	if [ "$how" = Server ]; then
		blocks="$blocks[cachyos]\nServer = $cmirror/x86_64/\$repo\n\n"
	else
		blocks="$blocks[cachyos]\nInclude = /etc/pacman.d/cachyos-mirrorlist\n\n"
	fi
	awk -v b="$blocks" '!done && /^\[/ && $0 != "[options]" {printf "%s", b; done = 1} {print}' "$file" > "$file.ump" \
		&& mv "$file.ump" "$file" || die "cannot add CachyOS's repositories to $file"
	grep -q '^\[cachyos\]' "$file" || die "cannot add CachyOS's repositories to $file"
}

cachyos_repos() {
	local url sum have l levels archs=x86_64
	url="$(jq -r .cachyos.keyring.url <<< "$manifest")"
	sum="$(jq -r .cachyos.keyring.sha256 <<< "$manifest")"
	# the newest of the manifest's CPU levels this machine runs, as the
	# bootstrap's glibc tells it
	levels="$(in_boot /usr/lib/ld-linux-x86-64.so.2 --help 2>/dev/null || true)"
	for l in $(jq -r '.cachyos.levels // [] | .[]' <<< "$manifest"); do
		if grep -q "$l (supported, searched)" <<< "$levels"; then
			cachyos_level="$l"
			break
		fi
	done
	if [ -n "$cachyos_level" ]; then
		log "CachyOS: this CPU runs $cachyos_level; its repositories first"
		archs="x86_64 x86_64_${cachyos_level#x86-64-}"
	else
		cachyos_level=x86-64
		log "CachyOS: this CPU runs none of $(jq -r '.cachyos.levels // [] | join(", ")' <<< "$manifest"); the plain x86_64 repository"
	fi
	log "CachyOS keyring"
	curl -fsSL -o "$arch_boot/root/cachyos-keyring.pkg.tar.zst" "$url" || die "cannot download $url"
	have="$(sha256sum "$arch_boot/root/cachyos-keyring.pkg.tar.zst" | cut -d' ' -f1)"
	[ "$have" = "$sum" ] || die "checksum mismatch for $url: manifest $sum, download $have"
	{ in_boot pacman -U --noconfirm /root/cachyos-keyring.pkg.tar.zst && in_boot pacman-key --populate cachyos; } >> "$plog" 2>&1 \
		|| { tail -n 20 "$plog" >&2; die "the CachyOS keyring could not be set up"; }
	rm -f "$arch_boot/root/cachyos-keyring.pkg.tar.zst"
	cachyos_conf "$arch_boot/etc/pacman.conf" Server "$cachyos_level"
	sed -i "s/^#*Architecture = .*/Architecture = $archs/" "$arch_boot/etc/pacman.conf"
}

arch_pacstrap() {
	local url sum mirror release have pkgs plog
	url="$(jq -r .bootstrap.url <<< "$manifest")"
	sum="$(jq -r .bootstrap.sha256 <<< "$manifest")"
	release="$(jq -r .bootstrap.release <<< "$manifest")"
	mirror="$(jq -r .mirror <<< "$manifest")"
	mapfile -t pkgs < <(jq -r '.packages[]' <<< "$manifest")

	arch_boot="$TARGET/.ump-arch-bootstrap"
	log "downloading the Arch Linux bootstrap $release"
	mkdir -p "$arch_boot"
	have="$(mktemp)"
	curl -fsSL "$url" | tee >(sha256sum | cut -d' ' -f1 > "$have") | zstd -dc | tar --warning=no-unknown-keyword -xpf - -C "$arch_boot" --strip-components=1 \
		|| die "cannot download or unpack $url"
	for _ in $(seq 1 100); do [ -s "$have" ] && break; sleep 0.1; done
	[ "$(cat "$have")" = "$sum" ] || die "checksum mismatch for $url: manifest $sum, download $(cat "$have")"
	rm -f "$have"

	printf 'Server = %s/$repo/os/$arch\n' "$mirror" > "$arch_boot/etc/pacman.d/mirrorlist"
	# parallel downloads; and no free space check, which needs the
	# bootstrap's / to be a mount point (the installer checked the root's
	# size already; the new system keeps Arch's pacman.conf with the check)
	sed -i -e 's/^#ParallelDownloads.*/ParallelDownloads = 5/' -e 's/^CheckSpace/#CheckSpace/' "$arch_boot/etc/pacman.conf"
	rm -f "$arch_boot/etc/resolv.conf"
	chroot_resolv "$arch_boot/etc/resolv.conf"
	# the new system with everything mounted in it (/boot, /boot/efi) as
	# the bootstrap's /mnt, first, while the bootstrap has no mounts of its
	# own yet; private, so that nothing mounted later shows up twice. /sys
	# and /dev as arch-chroot binds them: slaves, so that unmounting them
	# never reaches the rescue system's own.
	mkdir -p "$arch_boot/mnt"
	mount --rbind "$TARGET" "$arch_boot/mnt"
	mount --make-rprivate "$arch_boot/mnt"
	mount -t proc proc "$arch_boot/proc"
	mount --rbind /sys "$arch_boot/sys"
	mount --make-rslave "$arch_boot/sys"
	mount --rbind /dev "$arch_boot/dev"
	mount --make-rslave "$arch_boot/dev"
	in_boot() { chroot "$arch_boot" /usr/bin/env -i HOME=/root LANG=C.UTF-8 PATH=/usr/local/sbin:/usr/local/bin:/usr/bin "$@"; }

	log "pacman keyring"
	plog="$TARGET/.ump-pacstrap.log"
	{ in_boot pacman-key --init && in_boot pacman-key --populate archlinux; } > "$plog" 2>&1 \
		|| { tail -n 20 "$plog" >&2; die "the pacman keyring could not be set up"; }
	[ -z "$(jq -r '.cachyos // empty' <<< "$manifest")" ] || cachyos_repos
	# the newest keys first: the bootstrap's may predate who signs today
	in_boot pacman -Sy --noconfirm archlinux-keyring >> "$plog" 2>&1 \
		|| { tail -n 20 "$plog" >&2; die "cannot update archlinux-keyring from $mirror"; }

	log "pacstrap: ${#pkgs[@]} packages from $mirror (this takes a few minutes)"
	# without -K: the new system takes the bootstrap's keyring, made for
	# this installation a moment ago, instead of making and filling another
	in_boot pacstrap /mnt "${pkgs[@]}" >> "$plog" 2>&1 \
		|| { tail -n 40 "$plog" >&2; die "pacstrap failed"; }
	# the new system's pacman.conf (CachyOS's pacman's, which knows only
	# Arch's repositories) gets CachyOS's in front, from their mirror lists
	if [ -n "$cachyos_level" ]; then
		cachyos_conf "$TARGET/etc/pacman.conf" Include "$cachyos_level"
		sed -i 's/^#*Architecture = .*/Architecture = auto/' "$TARGET/etc/pacman.conf"
	fi

	arch_umount
	# the new system was mounted in there: nothing may be left mounted
	# before the bootstrap is deleted
	if awk -v d="$arch_boot/" 'index($2, d) == 1 {found = 1} END {exit !found}' /proc/mounts; then
		die "something is still mounted under $arch_boot; not deleting it (the new system is mounted in there)"
	fi
	rm -rf "$arch_boot"
	arch_boot=""
	mkdir -p "$TARGET/var/log"
	mv "$plog" "$TARGET/var/log/ump-pacstrap.log"
	image_version="rolling, packages of $(date -u +%Y-%m-%d)${cachyos_level:+, CachyOS repositories $cachyos_level}"
	image_kernel="$(ls "$TARGET/usr/lib/modules" | head -n 1)"
}

# --- an image (Ubuntu, Debian), or Arch Linux: then configured in place ----

install_image() {
if [ "$family" = arch ]; then
	arch_pacstrap
else
log "downloading and unpacking $image_url/rootfs.tar.zst"
sumfile="$(mktemp)"
rm -f "$sumfile"
curl -fsSL "$image_url/rootfs.tar.zst" \
	| tee >(sha256sum | cut -d' ' -f1 > "$sumfile") \
	| zstd -dc \
	| tar --xattrs --xattrs-include='*' --acls --numeric-owner -xpf - -C "$TARGET"
for _ in $(seq 1 100); do [ -s "$sumfile" ] && break; sleep 0.1; done
have_sum="$(cat "$sumfile" 2>/dev/null || true)"
rm -f "$sumfile"
[ "$have_sum" = "$want_sum" ] || die "checksum mismatch for rootfs.tar.zst: manifest $want_sum, download ${have_sum:-?}; nothing was configured"
fi
sync

# --- the machine's own configuration ------------------------------------

log "configuring $hostname"
[ -f "$TARGET/usr/share/zoneinfo/$timezone" ] || die "unknown time zone $timezone"
echo "$hostname" > "$TARGET/etc/hostname"
printf '127.0.0.1\tlocalhost\n::1\t\tlocalhost\n127.0.1.1\t%s\n' "$hostname" > "$TARGET/etc/hosts"
ln -sf "/usr/share/zoneinfo/$timezone" "$TARGET/etc/localtime"
echo "$timezone" > "$TARGET/etc/timezone"

if [ "$keep" = 1 ]; then
kd_fstab > "$TARGET/etc/fstab"
kd_carry
else
{
	echo "# /etc/fstab, written by UMP (layout $layout_name over ${disks[*]})"
	for m in "${MOUNTS[@]}"; do
		set -- $m
		uuid="$(blkid -s UUID -o value "$2")"
		case "$1:$3" in
		/boot/efi:*) printf 'UUID=%s  %s  vfat  umask=0077  0 1\n' "$uuid" "$1" ;;
		/:ext4) printf 'UUID=%s  /  ext4  defaults,errors=remount-ro  0 1\n' "$uuid" ;;
		/:*) printf 'UUID=%s  /  %s  defaults  0 1\n' "$uuid" "$3" ;;
		*) printf 'UUID=%s  %s  %s  defaults  0 2\n' "$uuid" "$1" "$3" ;;
		esac
	done
	for sw in "${SWAPS[@]:-}"; do [ -n "$sw" ] && printf 'UUID=%s  none  swap  sw  0 0\n' "$(blkid -s UUID -o value "$sw")"; done
} > "$TARGET/etc/fstab"
fi

if [ "$family" = arch ]; then
# Arch: systemd-networkd itself, the same configuration as netplan writes
# on Ubuntu and Debian
mkdir -p "$TARGET/etc/systemd/network"
networkd_files "$TARGET/etc/systemd/network"
ln -sf ../run/systemd/resolve/stub-resolv.conf "$TARGET/etc/resolv.conf"
echo "LANG=C.UTF-8" > "$TARGET/etc/locale.conf"
echo "KEYMAP=us" > "$TARGET/etc/vconsole.conf"
else
mkdir -p "$TARGET/etc/netplan"
netplan_yaml > "$TARGET/etc/netplan/10-ump.yaml"
chmod 600 "$TARGET/etc/netplan/10-ump.yaml"
# the image's resolved configuration has the public resolvers; others
# come from the specification's uplink
if [ "$dns_source" != public ]; then
	mkdir -p "$TARGET/etc/systemd/resolved.conf.d"
	resolved_conf > "$TARGET/etc/systemd/resolved.conf.d/ump.conf"
fi
fi

if [ "$family" = arch ]; then
	# Arch's GRUB reads /etc/default/grub alone (no grub.d)
	[ -f "$TARGET/etc/default/grub" ] || die "the new system has no /etc/default/grub"
	sed -i "/^GRUB_CMDLINE_LINUX_DEFAULT=/c\\
# UMP: the kernel command line of this machine: mitigations=off and\\
# ipv6.disable=1 unless the profile turns them on, kho=off always (see\\
# docs/oses.md). Change it here, run grub-mkconfig -o /boot/grub/grub.cfg\\
# and reboot.\\
GRUB_CMDLINE_LINUX_DEFAULT=\"$kernel_cmdline\"" "$TARGET/etc/default/grub"
else
mkdir -p "$TARGET/etc/default/grub.d"
cat > "$TARGET/etc/default/grub.d/ump-cmdline.cfg" <<GRUB
# UMP: the kernel command line of this machine. By default the CPU
# vulnerability mitigations are off (mitigations=off) and IPv6 is off
# (ipv6.disable=1): both cost performance, and most servers need neither.
# To turn one back on, remove it from the line below and run update-grub;
# for IPv6 also add the address and route to /etc/netplan/10-ump.yaml
# (netplan apply). Then reboot. kho=off keeps the kernel's kexec handover
# from reserving a large part of the memory for live updates, which no
# server needs and which stops ump from re-entering its rescue system.
GRUB_CMDLINE_LINUX_DEFAULT="$kernel_cmdline"
GRUB
fi

: > "$TARGET/etc/machine-id"
rm -f "$TARGET/var/lib/dbus/machine-id"

mount --bind /dev "$TARGET/dev"
mount -t devpts devpts "$TARGET/dev/pts" 2>/dev/null || true
mount -t proc proc "$TARGET/proc"
mount -t sysfs sysfs "$TARGET/sys"
mount --bind /run "$TARGET/run"
in_target() { chroot "$TARGET" /usr/bin/env PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin DEBIAN_FRONTEND=noninteractive "$@"; }
run_in_target() { # run_in_target WHAT COMMAND...: the output is shown only when it fails
	local what="$1" out; shift
	if ! out="$(in_target "$@" 2>&1)"; then printf '%s\n' "$out" >&2; die "$what failed"; fi
}
in_target ssh-keygen -A >/dev/null

# the shell setup and the message of the day, the same on every system:
# from the storage, else the image's own stay
if curl -fsSL -o "$TARGET/etc/skel/.bashrc.ump" "$storage/install/bashrc.sh"; then
	mv "$TARGET/etc/skel/.bashrc.ump" "$TARGET/etc/skel/.bashrc"
	cp "$TARGET/etc/skel/.bashrc" "$TARGET/root/.bashrc"
else
	rm -f "$TARGET/etc/skel/.bashrc.ump"
	warn "cannot fetch $storage/install/bashrc.sh; the image's shell setup stays"
fi
if [ "$family" = arch ]; then
	# Arch has no update-motd.d: the login shell shows it, as on NixOS
	mkdir -p "$TARGET/usr/local/bin" "$TARGET/etc/profile.d"
	if curl -fsSL -o "$TARGET/usr/local/bin/ump-motd" "$storage/install/motd.sh"; then
		chmod 755 "$TARGET/usr/local/bin/ump-motd"
		cat > "$TARGET/etc/profile.d/ump-motd.sh" <<'MOTD'
# the message of the day of UMP, once per SSH login
if [ -n "${SSH_CONNECTION:-}" ] && [ -t 1 ] && [ -z "${UMP_MOTD_SHOWN:-}" ]; then
	export UMP_MOTD_SHOWN=1
	/usr/local/bin/ump-motd
fi
MOTD
	else
		warn "cannot fetch $storage/install/motd.sh; no message of the day"
	fi
else
mkdir -p "$TARGET/etc/update-motd.d"
if curl -fsSL -o "$TARGET/etc/update-motd.d/00-ump" "$storage/install/motd.sh"; then
	chmod 755 "$TARGET/etc/update-motd.d/00-ump"
	ln -sf /etc/update-motd.d/00-ump "$TARGET/usr/local/bin/ump-motd"
else
	warn "cannot fetch $storage/install/motd.sh; the image's message of the day stays"
fi
# Ubuntu's news for the message of the day comes from 50-motd-news, which
# UMP's images leave out; its timer would start the missing script every
# few hours and leave the system degraded (images up to 2026-10-19 still
# have the timer on)
if [ ! -e "$TARGET/etc/update-motd.d/50-motd-news" ] && { [ -e "$TARGET/usr/lib/systemd/system/motd-news.timer" ] || [ -e "$TARGET/lib/systemd/system/motd-news.timer" ]; }; then
	rm -f "$TARGET/etc/systemd/system/timers.target.wants/motd-news.timer"
	ln -sf /dev/null "$TARGET/etc/systemd/system/motd-news.timer"
fi
fi

# --- users --------------------------------------------------------------

log "users"
[ "$keep" = 0 ] || kd_mount_homes
# the group of the administrators: sudo on Ubuntu and Debian, wheel on Arch
sudo_group=sudo; [ "$family" = arch ] && sudo_group=wheel
nusers="$(jq '.users | length' <<< "$spec")"
for ((n = 0; n < nusers; n++)); do
	u="$(jq -c ".users[$n]" <<< "$spec")"
	name="$(jq -r .name <<< "$u")"; shell="$(jq -r '.shell // "/bin/bash"' <<< "$u")"; sudo="$(jq -r '.sudo // false' <<< "$u")"
	if [ "$name" = root ]; then
		home=/root
	else
		if ! in_target getent passwd "$name" >/dev/null 2>&1; then
			# (keep-data: with the ID its home directory on a kept volume has)
			uid_arg=(); [ "$keep" = 0 ] || mapfile -t uid_arg < <(kd_home_uid "$name")
			run_in_target "useradd $name" useradd -m -s "$shell" "${uid_arg[@]}" "$name"
		else
			# an account of the image (www-data, backup, daemon) has no login
			# shell: nobody would get in after the reboot
			uid="$(in_target getent passwd "$name" | cut -d: -f3)"
			if [ "$uid" -lt 1000 ] || [ "$uid" -ge 65534 ]; then
				die "user $name is a system account of the image; choose another name"
			fi
		fi
		home="$(in_target getent passwd "$name" | cut -d: -f6)"
		for g in $(jq -r '.groups // [] | .[]' <<< "$u"); do
			in_target getent group "$g" >/dev/null 2>&1 || run_in_target "groupadd $g" groupadd "$g"
			run_in_target "usermod $name" usermod -aG "$g" "$name"
		done
		if [ "$sudo" = true ]; then
			run_in_target "usermod $name" usermod -aG "$sudo_group" "$name"
			mkdir -p "$TARGET/etc/sudoers.d"
			printf '%s ALL=(ALL) NOPASSWD:ALL\n' "$name" > "$TARGET/etc/sudoers.d/90-ump-$name"
			chmod 440 "$TARGET/etc/sudoers.d/90-ump-$name"
		fi
	fi
	[ "$keep" = 0 ] || kd_home_take "$name" "$home"
	mkdir -p -m 700 "$TARGET$home/.ssh"
	jq -r '.keys[]' <<< "$u" | awk '!seen[$0]++' > "$TARGET$home/.ssh/authorized_keys"
	chmod 600 "$TARGET$home/.ssh/authorized_keys"
	[ "$name" = root ] || in_target chown -R "$name:$name" "$home/.ssh"
done
[ "$keep" = 0 ] || kd_keys_outside
# root over SSH only when the profile lists it with keys (the image says
# no)
mkdir -p "$TARGET/etc/ssh/sshd_config.d"
rm -f "$TARGET/etc/ssh/sshd_config.d/10-ump-root.conf"
if jq -e '[.users[] | select(.name == "root")] | length > 0' >/dev/null <<< "$spec"; then
	printf '# UMP: the profile lists root with keys.\nPermitRootLogin prohibit-password\n' > "$TARGET/etc/ssh/sshd_config.d/10-ump-root.conf"
	log "ssh: root logs in with keys; administrator $admin"
else
	log "ssh: root cannot log in; administrator $admin (sudo)"
fi

# --- nftables, userdata -------------------------------------------------

# the network for the chroot: the resolver of the rescue system serves it,
# and no service starts there
net_on() {
	resolv_was="$(readlink "$TARGET/etc/resolv.conf" 2>/dev/null || true)"
	rm -f "$TARGET/etc/resolv.conf"
	chroot_resolv "$TARGET/etc/resolv.conf"
	printf '#!/bin/sh\nexit 101\n' > "$TARGET/usr/sbin/policy-rc.d"; chmod 755 "$TARGET/usr/sbin/policy-rc.d"
}
net_off() {
	in_target apt-get clean >/dev/null 2>&1 || true
	rm -f "$TARGET/usr/sbin/policy-rc.d" "$TARGET/etc/resolv.conf"
	[ -n "$resolv_was" ] && ln -s "$resolv_was" "$TARGET/etc/resolv.conf"
	return 0
}

if jq -e '.firewall.policy == "drop"' >/dev/null <<< "$spec" && [ ! -x "$TARGET/usr/sbin/nft" ]; then
	log "packages: nftables (the firewall needs it)"
	net_on
	run_in_target "apt-get update" apt-get update -q
	run_in_target "apt-get install" apt-get install -y -q --no-install-recommends nftables
	net_off
fi

[ "$keep" = 0 ] || kd_packages
[ "$keep" = 0 ] || kd_verify_fstab

# the userdata: each entry as a script under /etc/ump/userdata in the new
# system, run there in order as root, with network; a failing one fails
# the installation
n_userdata=$(jq -r '.userdata | length' <<< "$spec")
if [ "$n_userdata" -gt 0 ]; then
	mkdir -p "$TARGET/etc/ump/userdata"
	net_on
	for ((i = 0; i < n_userdata; i++)); do
		ud_name="$(jq -r ".userdata[$i].name" <<< "$spec")"
		ud_type="$(jq -r ".userdata[$i].type // \"bash\"" <<< "$spec")"
		[ "$ud_type" = bash ] || die "userdata $ud_name: type $ud_type is not supported by this installer (bash only)"
		ud_file="/etc/ump/userdata/$(printf '%02d' "$((i + 1))")-$ud_name.sh"
		jq -r ".userdata[$i].script" <<< "$spec" > "$TARGET$ud_file"
		chmod 700 "$TARGET$ud_file"
		log "userdata: $ud_name ($ud_file; its output in /var/log/ump-userdata.log)"
		if ! ud_out="$(in_target env UMP_USERDATA="$ud_name" UMP_HOSTNAME="$hostname" UMP_OS="$os" UMP_PROFILE="$profile_name" UMP_ADMIN="$admin" bash "$ud_file" 2>&1)"; then
			printf '%s\n' "$ud_out" >&2; die "userdata $ud_name failed"
		fi
		printf '=== userdata %s (%s) at %s ===\n%s\n' "$ud_name" "$ud_file" "$(date -u +%FT%TZ)" "$ud_out" >> "$TARGET/var/log/ump-userdata.log"
	done
	net_off
fi

# --- firewall -----------------------------------------------------------

if jq -e '.firewall.policy == "drop"' >/dev/null <<< "$spec"; then
	log "firewall: input drop, allowing $(jq -r '[.firewall.allow[] | if .proto == "icmp" then "icmp" else "\(.proto)/\(.port)" end] | join(", ")' <<< "$spec"); the same for connections forwarded in from outside (containers' published ports)"
	nft_ruleset > "$TARGET/etc/nftables.conf"
	chmod 755 "$TARGET/etc/nftables.conf"
	if ! out="$(in_target nft -c -f /etc/nftables.conf 2>&1)"; then
		printf '%s\n' "$out" >&2
		# a syntax error is the file's fault; anything else is the rescue
		# kernel's (the check needs its nf_tables)
		case "$out" in *"Error:"*) die "the firewall rules in /etc/nftables.conf are wrong (see above)" ;; esac
		warn "could not check /etc/nftables.conf here (see above); the new system loads it at boot"
	fi
	run_in_target "enabling nftables" systemctl enable nftables.service
fi

# --- the boot loader ---------------------------------------------------

if [ "$family" = arch ]; then
	# What UMP's Ubuntu and Debian images bring from their build
	# (images/base: overlay/ and finish.sh), done here: Arch's packages
	# set nothing up and enable nothing.
	mkdir -p "$TARGET/etc/ssh/sshd_config.d" "$TARGET/etc/systemd/resolved.conf.d" "$TARGET/etc/tuned"
	cat > "$TARGET/etc/ssh/sshd_config.d/50-ump.conf" <<'SSHD'
# UMP: no passwords over SSH, and no root login. The installer writes
# 10-ump-root.conf (which wins, sshd keeps the first value it reads) with
# "PermitRootLogin prohibit-password" when the profile lists root with
# keys. The administrator is the profile's sudo user, ump by default.
PermitRootLogin no
PasswordAuthentication no
KbdInteractiveAuthentication no
SSHD
	grep -q '^Include /etc/ssh/sshd_config.d/\*\.conf' "$TARGET/etc/ssh/sshd_config" \
		|| sed -i '1i Include /etc/ssh/sshd_config.d/*.conf' "$TARGET/etc/ssh/sshd_config"
	resolved_conf > "$TARGET/etc/systemd/resolved.conf.d/ump.conf"
	echo throughput-performance > "$TARGET/etc/tuned/active_profile"
	echo manual > "$TARGET/etc/tuned/profile_mode"
	# the boot menu: two seconds, no other systems searched
	sed -i -e 's/^GRUB_TIMEOUT=.*/GRUB_TIMEOUT=2/' -e '/^#*GRUB_DISABLE_OS_PROBER=/d' "$TARGET/etc/default/grub"
	echo 'GRUB_DISABLE_OS_PROBER=true' >> "$TARGET/etc/default/grub"
	in_target passwd -l root >/dev/null 2>&1 || true
	# network, resolver, time, SSH, tuned; the activity history of sar and
	# atop, where the packages have their units
	run_in_target "enabling the services" systemctl enable systemd-networkd.service systemd-resolved.service sshd.service systemd-timesyncd.service tuned.service
	for u in sysstat.service sysstat-collect.timer sysstat-summary.timer atop.service atop-rotate.timer; do
		[ -f "$TARGET/usr/lib/systemd/system/$u" ] || continue
		in_target systemctl enable "$u" >/dev/null 2>&1 || warn "could not enable $u"
	done
fi

log "installing the boot loader"
# (keep-data: the arrays that are there, which the layout did not make)
kd_md=0; [ "$keep" = 0 ] || [ "$(jq -r .private.md <<< "$kd_plan")" != true ] || kd_md=1
if [ ${#M_LEVEL[@]} -gt 0 ] || [ "$kd_md" = 1 ]; then
	mdadm_conf=/etc/mdadm/mdadm.conf; [ "$family" = arch ] && mdadm_conf=/etc/mdadm.conf
	mkdir -p "$TARGET$(dirname "$mdadm_conf")"
	if [ "$keep" = 1 ]; then kd_mdadm_conf >> "$TARGET$mdadm_conf"; else mdadm --detail --scan >> "$TARGET$mdadm_conf"; fi
fi
need_initramfs=0
[ ${#M_LEVEL[@]} -gt 0 ] && need_initramfs=1
for k in "${!L_VG[@]}"; do [ "${L_RAID[$k]}" != none ] && need_initramfs=1; done
# keep-data: whatever the old system's storage is made of, the initramfs
# is built on it (arrays, the volumes of crypttab)
[ "$keep" = 0 ] || need_initramfs=1
if [ "$family" = arch ]; then
	# Arch's initramfs knows neither LVM nor md without its hooks, and the
	# root is always on a volume group
	hooks="lvm2"
	[ ${#M_LEVEL[@]} -gt 0 ] && hooks="mdadm_udev lvm2"
	sed -i -E "/^HOOKS=/ s/ filesystems/ $hooks filesystems/" "$TARGET/etc/mkinitcpio.conf"
	grep -q "^HOOKS=.* lvm2 filesystems" "$TARGET/etc/mkinitcpio.conf" || die "cannot add the lvm2 hook to /etc/mkinitcpio.conf"
	log "initramfs (mkinitcpio, hooks $hooks)"
	run_in_target "mkinitcpio" mkinitcpio -P
elif [ "$need_initramfs" = 1 ]; then
	log "initramfs ($([ "$keep" = 1 ] && echo "the kept storage" || echo "md or raid volumes"))"
	run_in_target "update-initramfs" update-initramfs -u -k all
fi
case "$arch" in
amd64)
	for x in "${disks[@]}"; do
		for i in "${!P_DISK[@]}"; do
			[ "${P_DISK[$i]}" = "$x" ] && [ "${P_FS[$i]}" = bios ] || continue
			run_in_target "grub-install (BIOS, $x)" grub-install --target=i386-pc --recheck "$x"
			break
		done
	done
	# keep-data: under BIOS, the disks the plan names: those /boot is on,
	# and those that carry GRUB now, where a failure is no failure of the
	# installation: the new system starts from the first; under UEFI the
	# ESP alone
	if [ "$keep" = 1 ]; then
		for x in $(jq -r '(.boot.bios_disks - .boot.bios_optional)[]' <<< "$kd_plan"); do run_in_target "grub-install (BIOS, $x)" grub-install --target=i386-pc --recheck "$x"; done
		for x in $(jq -r '.boot.bios_optional[]' <<< "$kd_plan"); do
			if ! out="$(in_target grub-install --target=i386-pc --recheck "$x" 2>&1)"; then
				printf '%s\n' "$out" | tail -n 3 >&2
				warn "grub-install on $x failed (above): it carries the old boot loader still, and a BIOS that starts from it does not find the new system"
			fi
		done
	fi
	[ "$has_efi" = 1 ] && run_in_target "grub-install (EFI)" grub-install --target=x86_64-efi --efi-directory=/boot/efi --boot-directory=/boot --removable --no-nvram --recheck
	;;
arm64)
	[ "$has_efi" = 1 ] && run_in_target "grub-install (EFI)" grub-install --target=arm64-efi --efi-directory=/boot/efi --boot-directory=/boot --removable --no-nvram --recheck
	;;
esac
if [ "$family" = arch ]; then
	run_in_target "grub-mkconfig" grub-mkconfig -o /boot/grub/grub.cfg
else
	run_in_target "update-grub" update-grub
fi
grep -q 'vmlinuz' "$TARGET/boot/grub/grub.cfg" || die "grub.cfg names no kernel"
}

# --- NixOS: UMP's module and the profile, installed with nixos-install ----

# a swap file on the new root while Nix evaluates and builds: evaluating
# a NixOS configuration takes about a gigabyte, which a small machine's
# rescue system (in RAM) does not have
swap_on_target() {
	local avail need=2048
	avail=$(( $(awk '/^MemAvailable:/ {print $2}' /proc/meminfo) / 1024 ))
	[ "$avail" -ge "$need" ] && return 0
	target_swap="$TARGET/.ump-install-swap"
	log "memory: $avail MB free; a swap file of $need MB on the new root while NixOS is built"
	dd if=/dev/zero of="$target_swap" bs=1M count="$need" status=none && chmod 600 "$target_swap" && mkswap "$target_swap" >/dev/null && swapon "$target_swap" \
		|| { rm -f "$target_swap"; target_swap=""; warn "no swap file; building may run out of memory"; }
}

install_nixos() {
	local channel nix_url nix_sum work nixdir nixbin p chan tools log_file ud_n i ud_name

	channel="$(jq -r .channel <<< "$manifest")"
	nix_url="$(jq -r .nix.url <<< "$manifest")"
	nix_sum="$(jq -r .nix.sha256 <<< "$manifest")"
	target_swap=""

	# Nix, from its release tarball, with the store on the new system's
	# disk from the first byte: /nix here is the new /nix
	log "downloading Nix from $nix_url"
	mkdir -p "$TARGET/nix" /nix
	mount --bind "$TARGET/nix" /nix
	work="$(mktemp -d)"
	curl -fsSL -o "$work/nix.tar.xz" "$nix_url" || die "cannot download $nix_url"
	[ "$(sha256sum "$work/nix.tar.xz" | cut -d' ' -f1)" = "$nix_sum" ] || die "checksum mismatch for $nix_url"
	tar -xJf "$work/nix.tar.xz" -C "$work"
	nixdir="$(ls -d "$work"/nix-*/ | head -n 1)"
	mkdir -p /nix/store
	cp -RPp "$nixdir"/store/* /nix/store/
	for p in "$nixdir"/store/*; do [ -x "$p/bin/nix-build" ] && nixbin="/nix/store/$(basename "$p")/bin"; done
	[ -n "${nixbin:-}" ] || die "no nix-build in $nix_url"
	# single-user Nix as root: no build users, no sandbox (the rescue system
	# has neither), and everything comes from the binary cache anyway
	export HOME=/root USER=root PATH="$nixbin:$PATH" NIX_SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
	export NIX_CONFIG=$'build-users-group =\nsandbox = false\nexperimental-features = nix-command\nfallback = true'
	"$nixbin/nix-store" --load-db < "$nixdir/.reginfo"
	rm -rf "$work"

	log "channel: $channel"
	nix-channel --add "$channel" nixos >/dev/null
	nix-channel --update nixos >/dev/null 2>&1 || die "nix-channel --update failed for $channel"
	chan=/nix/var/nix/profiles/per-user/root/channels/nixos
	[ -d "$chan" ] || chan="$(nix-instantiate --eval --expr '<nixos>' 2>/dev/null)"
	nixos_rev="$(cat "$chan/.git-revision" 2>/dev/null || true)"
	export NIX_PATH="nixpkgs=$chan:nixos=$chan:nixos-config=$TARGET/etc/nixos/configuration.nix"
	tools="$(nix-build '<nixpkgs>' -A nixos-install-tools --no-out-link 2>/dev/null)" || die "cannot get nixos-install from $channel"
	export PATH="$tools/bin:$PATH"

	log "configuration: /etc/nixos (hardware-configuration.nix, ump/, userdata/)"
	"$tools/bin/nixos-generate-config" --root "$TARGET" >/dev/null 2>&1 || die "nixos-generate-config failed"
	# only now: the hardware configuration must not take the swap file
	swap_on_target
	mkdir -p "$TARGET/etc/nixos/ump" "$TARGET/etc/nixos/userdata"
	curl -fsSL -o "$TARGET/etc/nixos/ump/default.nix" "$storage/install/nixos/ump.nix" || die "cannot fetch $storage/install/nixos/ump.nix"
	curl -fsSL -o "$TARGET/etc/nixos/ump/motd.sh" "$storage/install/motd.sh" || die "cannot fetch $storage/install/motd.sh"
	curl -fsSL -o "$TARGET/etc/nixos/ump/bashrc.sh" "$storage/install/bashrc.sh" || die "cannot fetch $storage/install/bashrc.sh"
	printf '%s\n' "$spec" | jq 'del(.userdata)' > "$TARGET/etc/nixos/ump/spec.json"
	nft_ruleset > "$TARGET/etc/nixos/ump/nftables.conf"
	{
		printf '%s\n' "${IF_MAC[@]}" | paste -d'\t' - <(printf '%s\n' "${IF_NAME[@]}") <(printf '%s\n' "${IF_KIND[@]}") \
			| jq -R 'split("\t") | {mac: .[0], name: .[1], kind: .[2]}' | jq -s .
	} > "$TARGET/etc/nixos/ump/interfaces.json"
	# (true at the end: the last disk need not have a bios part)
	bios_disks="$(for x in "${disks[@]}"; do for i in "${!P_DISK[@]}"; do [ "${P_DISK[$i]}" = "$x" ] && [ "${P_FS[$i]}" = bios ] && { echo "$x"; break; }; done; done; true)"
	lvm_raid=false; for k in "${!L_VG[@]}"; do [ "${L_RAID[$k]}" != none ] && lvm_raid=true; done
	jq -n --arg os "$os" --arg state_version "$(jq -r .state_version <<< "$manifest")" \
		--slurpfile interfaces "$TARGET/etc/nixos/ump/interfaces.json" --argjson net "$(nixos_net_facts)" \
		--arg cmdline "$kernel_cmdline" --argjson rename "$([ "$rename" = yes ] && echo true || echo false)" \
		--argjson efi "$([ "$has_efi" = 1 ] && echo true || echo false)" --arg bios "$bios_disks" \
		--argjson md "$([ ${#M_LEVEL[@]} -gt 0 ] && echo true || echo false)" --arg mdadm_conf "$( [ ${#M_LEVEL[@]} -gt 0 ] && mdadm --detail --scan || true)" \
		--arg swaps "$(for sw in "${SWAPS[@]:-}"; do [ -n "$sw" ] && blkid -s UUID -o value "$sw"; done)" \
		--argjson lvm_raid "$lvm_raid" '{
		os: $os, state_version: $state_version, rename: $rename, interfaces: $interfaces[0]} + $net + {
		kernel_params: ($cmdline | split(" ") | map(select(. != ""))),
		efi: $efi, bios_disks: ($bios | split("\n") | map(select(. != ""))),
		md: $md, mdadm_conf: $mdadm_conf, lvm_raid: $lvm_raid,
		swaps: ($swaps | split("\n") | map(select(. != "")))}' > "$TARGET/etc/nixos/ump/facts.json"
	rm -f "$TARGET/etc/nixos/ump/interfaces.json"

	ud_n=$(jq -r '.userdata | length' <<< "$spec")
	for ((i = 0; i < ud_n; i++)); do
		ud_name="$(jq -r ".userdata[$i].name" <<< "$spec")"
		jq -r ".userdata[$i].script" <<< "$spec" > "$TARGET/etc/nixos/userdata/$(printf '%02d' "$((i + 1))")-$ud_name.nix"
		log "userdata: $ud_name (/etc/nixos/userdata/$(printf '%02d' "$((i + 1))")-$ud_name.nix)"
	done
	cat > "$TARGET/etc/nixos/configuration.nix" <<'NIX'
# Written by ump server reinstall. The machine is ./ump (what UMP set up
# from the profile: users and keys, network, firewall, boot loader) plus
# the userdata modules in ./userdata, in the order of their names; NixOS
# merges them, and the userdata wins over UMP's defaults. Change the
# machine here or in a userdata module, then nixos-rebuild switch.
{ lib, ... }:
{
  imports = [ ./hardware-configuration.nix ./ump ]
    ++ map (f: ./userdata + "/${f}") (lib.attrNames (lib.filterAttrs (n: t: t == "regular" && lib.hasSuffix ".nix" n) (builtins.readDir ./userdata)));
}
NIX

	log "nixos-install (downloads from the binary cache; this takes a few minutes)"
	log_file="$TARGET/var/log/ump-nixos-install.log"
	mkdir -p "$(dirname "$log_file")"
	# once more on a failure: a transient one (a download, a bus error seen
	# once on an OVHcloud VPS) passes the second time, and nixos-install
	# carries on with what the store already has
	if ! "$tools/bin/nixos-install" --root "$TARGET" --no-root-passwd > "$log_file" 2>&1; then
		tail -n 3 "$log_file" >&2
		warn "nixos-install failed (above); trying once more"
		if ! "$tools/bin/nixos-install" --root "$TARGET" --no-root-passwd >> "$log_file" 2>&1; then
			tail -n 40 "$log_file" >&2
			die "nixos-install failed twice (the whole output is in /var/log/ump-nixos-install.log of the new system)"
		fi
	fi
	image_version="$(jq -r .version <<< "$manifest")${nixos_rev:+ (nixpkgs ${nixos_rev:0:12})}"
	image_kernel="$(basename "$(dirname "$(readlink -f "$TARGET/nix/var/nix/profiles/system/kernel")")" | sed 's/^[a-z0-9]*-linux-//')"
	[ -n "$target_swap" ] && { swapoff "$target_swap" 2>/dev/null; rm -f "$target_swap"; }
	umount /nix 2>/dev/null || umount -l /nix
}

case "$family" in
image|arch) install_image ;;
nixos) install_nixos ;;
esac

mkdir -p "$TARGET/etc/ump"
printf '%s\n' "$spec" | jq . > "$TARGET/etc/ump/spec.json"
chmod 600 "$TARGET/etc/ump/spec.json"
cat > "$TARGET/etc/ump/install" <<META
os=$os
image_version=$image_version
image_kernel=$image_kernel
installed=$(date -u +%Y-%m-%dT%H:%M:%SZ)
profile=$profile_name
layout=$layout_name
disks=${disks[*]}
boot_disk=$boot_disk
root=$root_dev
hostname=$hostname
admin=$admin
interfaces=$(for i in "${!IF_MAC[@]}"; do printf '%s=%s ' "${IF_NAME[$i]}" "${IF_MAC[$i]}"; done | sed 's/ $//')
uplink=$uplink
ipv6=$([ "$ipv6" = true ] && echo on || echo off)
mitigations=$([ "$mitigations" = true ] && echo on || echo off)
firewall=$(jq -r '.firewall.policy' <<< "$spec")
userdata=$(jq -r '.userdata | map(.name) | join(",")' <<< "$spec")
private=$private_list
private_network=$private_network
private_address=$private_address
META
[ -z "$uplink_spec" ] || net_record >> "$TARGET/etc/ump/install"
if [ "$keep" = 1 ]; then
	# what was kept, and the plan itself; the old system's files for a
	# second attempt are not needed any more
	kd_record >> "$TARGET/etc/ump/install"
	kd_public > "$TARGET/etc/ump/keep-data.json"
	kd_done
fi
chmod 644 "$TARGET/etc/ump/install"

# the record for the caller (--record): the installation and the host
# keys of the new system, read before it is unmounted
if [ -n "$record" ]; then
	# NixOS's sshd makes its host keys at the first boot; made now, they
	# can be recorded, and the first connection can check them
	if [ "$family" = nixos ]; then
		mkdir -p "$TARGET/etc/ssh"
		for t in ed25519 rsa; do
			k="$TARGET/etc/ssh/ssh_host_${t}_key"
			bits=(); [ "$t" = rsa ] && bits=(-b 4096)
			[ -f "$k" ] || ssh-keygen -q -t "$t" "${bits[@]}" -N '' -C "root@$hostname" -f "$k" || warn "could not make the SSH host key $k"
		done
	fi
	mkdir -p "$record"
	rm -f "$record/install" "$record/keep-data.json" "$record"/ssh_host_*_key.pub
	cp "$TARGET/etc/ump/install" "$record/install"
	[ "$keep" = 0 ] || cp "$TARGET/etc/ump/keep-data.json" "$record/keep-data.json"
	cp "$TARGET"/etc/ssh/ssh_host_*_key.pub "$record/" 2>/dev/null || warn "the new system has no SSH host keys to record"
	log "record: $record"
fi

sync
cleanup
at_end=""
# (keep-data started every group to look at it; a layout has its own alone)
if [ "$keep" = 1 ]; then
	vgchange -an >/dev/null 2>&1 || true
else
	for vg in "${!VG_PVS[@]}"; do vgchange -an "$vg" >/dev/null 2>&1 || true; done
fi
if [ "$keep" = 1 ]; then
	log "installed: $os ${image_version:-?} (kernel ${image_kernel:-?}) as $hostname, root on $root_dev ($root_mb MB; keep-data: $(jq -r '"\(.format | length) formatted, \([.keep[] | select(.device != null)] | length) kept, \(.aside | length) aside, \(.untouched | length) untouched"' <<< "$kd_plan")); reboot to start it"
else
log "installed: $os ${image_version:-?} (kernel ${image_kernel:-?}) as $hostname, root on $root_dev ($root_mb MB; layout $layout_name over ${#disks[@]} disk(s)); reboot to start it"
fi
