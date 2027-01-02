#!/usr/bin/env bash
# Install Talos with install/install.sh in QEMU and check the result: the
# UMP rescue image starts, the installer runs there as ump runs it, with a
# specification that holds a machine configuration made for the test, and
# then the disk starts, and Talos is asked who it is: port 50000 has a
# certificate of the configuration's CA, the configuration came from
# STATE, and the host name and the address are the configuration's. Beside
# the disk of Talos there is a second one with somebody's data on LVM,
# which must be the same at the end, byte for byte.
#
# Usage: test-talos.sh OS [arm64|amd64] [CASE...]   (OS: talos-1.15, ...;
#        the architecture defaults to this machine's)
# The cases, all of them where none is named (on arm64 uefi alone):
#   uefi, bios    the image metal, the network from the rescue system; two
#                 starts; the files from where the manifest says
#   hcloud        the image hcloud, beside a stand-in for the metadata
#                 service
#   documents     every form of the uplink's documents, judged by talosctl
#                 on a dry run
#   dhcp, ipv6    the uplink by DHCP; with a static IPv6 address, where another
#                 router has announced itself before Talos sets its own route
#   nvme          the system disk is an NVMe one
#   which-disk    several disks and none named: refused with a path for each
#                 (NVMe, SATA, SCSI, one without a serial number, two with
#                 the same one); the same where the second disk comes seconds
#                 after SSH, and the first has somebody's data; the path from
#                 the refusal, as it stands there, installs on the one that it
#                 names
#   small-first   all disks are erased and none is named, and the first has
#                 5 GB: Talos goes on the next one, and starts
#   worker        silent alone, and answers once its control plane runs
#   user-volume   a user volume on the other disk, found again by the Talos
#                 that is installed anew
#   old-table     the other disk got an MBR and a file system after an older
#                 Talos, whose own table is still there: refused; that
#                 table removed: installed, and the file system is as it was
#                 when the new Talos has run
#   old-talos     an older Talos on the other disk, and in a logical volume
#                 there: refused; erased with it: installed
#   look          RAID and logical volumes on the other disks: refused where
#                 a start writes to them, or none comes, looked at where it
#                 does not write, and no byte there changes, also when
#                 install/survey.sh looks at them; a signal during the look;
#                 the commands that the refusal for an old table names
#   refused       a misspelt key, an image and a talosctl that are not the
#                 manifest's: nothing is written
#   spoilt        STATE is changed on the disk before it is read back, and
#                 once more after the partition table is there
#   term          a signal at each command after "writing begins": neither
#                 partition table is left, and neither firmware starts
#                 anything
#   kill          the installer is killed at each of them, and the disk is
#                 started as it is then: whatever starts has its
#                 configuration
# and with two equal disks as a mirror:
#   mirror-uefi, mirror-bios   on NVMe and on SATA disks: a start, a cluster,
#                 each half alone, an upgrade, a new disk that is 40 MiB
#                 smaller in the place of a lost one, that one alone; both
#                 halves are the same after each of them; and the
#                 configuration that is fetched back installs again
#   mirror-over   over random data, an old mirror, one that the rescue system
#                 does not open, half a mirror, two halves that both ran
#                 alone, an older Talos on one disk; and one disk over an
#                 old mirror
#   mirror-refused   what install.sh refuses, on real disks: they are as they
#                 were
#   mirror-term   a signal at each command that writes: no table and no
#                 superblock is left, and nothing in memory
#   mirror-kill   the installer is killed at each of these over an old
#                 mirror, and four machines start from what is there: each
#                 disk first, both firmwares. None may be one that is open.
#                 Then one disk with erase_others over the same mirror, over
#                 one that the rescue system does not open, and over one that
#                 is still being copied to a new disk, up to the image.
#                 STEPS=1/4 does the first of four parts of it
# and for another system over an old Talos:
#   other-kill    Debian's specification over a mirror, over one that is still
#                 being copied to a new disk, over one disk, and over an
#                 array of partitions beside an EFI partition on each disk:
#                 the installer is killed at each command that takes away
#                 what starts the old Talos, at the two after them and at the
#                 last two before the new partitions, and what is on the
#                 disks then is started, each disk first, with both
#                 firmwares: the old Talos with its configuration, or
#                 nothing. (The run itself ends at the image: a file that is
#                 none stands in its place)
#
# Needs the rescue image in images/rescue/out/<arch> and the manifest of
# images/talos/build.sh; QEMU, jq, python3, openssl, curl, ssh, fsck.fat,
# GNU's timeout and the internet. Environment: MEM (MB for the rescue
# system, default 2048), BOOT_MEM (MB for Talos, default 3072), DISK (GB,
# default 12), BOOTS (starts of uefi, bios and hcloud, default 2; 1 where
# the processor is emulated), STEPS (K/N: of the commands of mirror-term and
# mirror-kill every Nth, from the Kth on; default all), TIMEOUT (s for a
# start, default 300; emulated 1500), PORT (the first of the ports used
# here, default 2262; worker takes 6443 and 50001 too), RESCUE and TALOS
# (the directories, default images/rescue/out/<arch> and images/talos/out),
# LOGS (a directory that gets the machines' output; default none). The work
# directory is made under TMPDIR (default /tmp), needs about 10 GB (a mirror
# 20), and is removed at the end. The configurations hold the
# keys of clusters that never exist.
set -euo pipefail
OS="${1:?usage: test-talos.sh OS [arm64|amd64] [CASE...]}"; shift
HOST_ARCH="$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')"
ARCH="$HOST_ARCH"
case "${1:-}" in amd64|arm64) ARCH="$1"; shift ;; esac
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
RESCUE="${RESCUE:-$ROOT/images/rescue/out/$ARCH}"
TALOS="${TALOS:-$HERE/talos/out}"
MANIFEST="$TALOS/$OS/$ARCH/manifest.json"
MEM="${MEM:-2048}"; BOOT_MEM="${BOOT_MEM:-3072}"; DISK="${DISK:-12}"
PORT="${PORT:-2262}"; HTTP=$((PORT + 1)); next_port=$((PORT + 2))
MAC=52:54:00:12:34:56
ADDRESS="ump.mac=$MAC ump.ip=10.0.2.15/24,10.0.2.2 ump.dns=10.0.2.3"
[ -f "$RESCUE/vmlinuz" ] || { echo "no rescue image in $RESCUE" >&2; exit 2; }
for f in "$MANIFEST" "$TALOS/$OS/$HOST_ARCH/manifest.json"; do [ -f "$f" ] || { echo "no manifest at $f; images/talos/build.sh makes it" >&2; exit 2; }; done
VERSION="$(jq -r .version "$MANIFEST")"

STEPS="${STEPS:-1/1}"; [[ "$STEPS" =~ ^[1-9][0-9]*/[1-9][0-9]*$ ]] || { echo "STEPS is K/N: 1/4" >&2; exit 2; }

emulated=1
case "$ARCH" in
arm64)
	qemu=qemu-system-aarch64; machine=(-M virt -cpu cortex-a72); fw=edk2-aarch64-code.fd; vars=edk2-arm-vars.fd
	if [ "$HOST_ARCH" = arm64 ] && [ "$(uname -s)" = Darwin ]; then machine=(-M virt -accel hvf -cpu host); emulated=0
	elif [ "$HOST_ARCH" = arm64 ] && [ -w /dev/kvm ]; then machine=(-M virt -accel kvm -cpu host); emulated=0; fi
	;;
amd64)
	qemu=qemu-system-x86_64; machine=(-M q35 -cpu max); fw=edk2-x86_64-code.fd; vars=edk2-i386-vars.fd
	if [ "$HOST_ARCH" = amd64 ] && [ -w /dev/kvm ]; then machine=(-M q35 -accel kvm -cpu host); emulated=0; fi
	;;
esac
if [ "$emulated" = 1 ]; then BOOTS="${BOOTS:-1}"; TIMEOUT="${TIMEOUT:-1500}"; else BOOTS="${BOOTS:-2}"; TIMEOUT="${TIMEOUT:-300}"; fi
. "$HERE/qemu-firmware.sh"; fw="$(qemu_firmware "$qemu" "$fw")"; vars="$(qemu_firmware "$qemu" "$vars")"
if [ $# -gt 0 ]; then cases=("$@")
elif [ "$ARCH" = arm64 ]; then cases=(uefi)
else cases=(uefi bios hcloud documents dhcp ipv6 nvme which-disk small-first worker user-volume old-table old-talos look refused spoilt term kill mirror-uefi mirror-bios mirror-over mirror-refused mirror-term mirror-kill other-kill); fi
for c in "${cases[@]}"; do case "$c" in uefi|hcloud|documents|dhcp|ipv6|nvme|small-first|worker|user-volume|old-table|old-talos|look|refused|mirror-uefi) ;; bios|which-disk|spoilt|term|kill|mirror-bios|mirror-over|mirror-refused|mirror-term|mirror-kill|other-kill) [ "$ARCH" = amd64 ] || { echo "the case $c is for amd64" >&2; exit 2; } ;; *) echo "unknown case $c" >&2; exit 2 ;; esac; done

WORK="$(mktemp -d "${TMPDIR:-/tmp}/ump-talos-test.XXXXXX")"
http_pid=""
cleanup() {
	local f
	[ -z "$http_pid" ] || kill "$http_pid" 2>/dev/null || true
	for f in "$WORK"/run/*/pid; do [ ! -s "$f" ] || kill "$(cat "$f")" 2>/dev/null || true; done
	if [ -n "${LOGS:-}" ]; then mkdir -p "$LOGS"; (cd "$WORK/run" && for f in */serial.log */*.txt; do [ ! -f "$f" ] || cp "$f" "$LOGS/$OS-$ARCH-$(tr '/' '-' <<< "$f")"; done); fi
	rm -rf "$WORK"
}
trap cleanup EXIT
mkdir -p "$WORK"/{run,cfg,storage/files}
sha256() { openssl dgst -sha256 -r | cut -d' ' -f1; }
now() { date +%s; }

bad=0
# ok WHAT COMMAND...: says so; a failure is counted, and the case goes on
ok() { local what="$1"; shift; if "$@" >/dev/null 2>&1; then echo "    $what"; else echo "    FAILED: $what"; bad=$((bad + 1)); return 1; fi; }
same() { [ "$1" = "$2" ]; }

# --- the storage -------------------------------------------------------------

# The manifest as it was built (real), the same with this machine's copies
# of the files (near), and two whose sums are wrong
file_of() { basename "$(jq -r "$1.url" "$MANIFEST")"; }
get() { # get URL SHA256: a file of the manifest, once
	local f="$WORK/storage/files/${1##*/}"
	[ -f "$f" ] || curl -fsSL --retry 5 -o "$f" "$1"
	[ "$(sha256 < "$f")" = "$2" ] || { echo "$1 does not have the sum of its manifest" >&2; exit 1; }
}
near_storage() {
	local k d
	for k in .platforms.metal .platforms.hcloud .talosctl; do get "$(jq -r "$k.url" "$MANIFEST")" "$(jq -r "$k.sha256" "$MANIFEST")"; done
	k="$TALOS/$OS/$HOST_ARCH/manifest.json"; get "$(jq -r .talosctl.url "$k")" "$(jq -r .talosctl.sha256 "$k")"
	talosctl="$WORK/storage/files/$(basename "$(jq -r .talosctl.url "$k")")"; chmod 755 "$talosctl"
	for d in real near wrong-image wrong-talosctl; do mkdir -p "$WORK/storage/$d/os/$OS/$ARCH"; done
	cp "$MANIFEST" "$WORK/storage/real/os/$OS/$ARCH/"
	jq --arg at "http://10.0.2.2:$HTTP/files/" '(.platforms[], .talosctl) |= (.url = $at + (.url | split("/") | last))' "$MANIFEST" > "$WORK/storage/near/os/$OS/$ARCH/manifest.json"
	for k in image talosctl; do
		jq --arg k "$k" 'def off: .sha256 |= (if startswith("0") then "1" else "0" end) + .[1:]; if $k == "image" then .platforms.metal |= off else .talosctl |= off end' \
			"$WORK/storage/near/os/$OS/$ARCH/manifest.json" > "$WORK/storage/wrong-$k/os/$OS/$ARCH/manifest.json"
	done
	python3 -m http.server --bind 127.0.0.1 --directory "$WORK/storage" "$HTTP" >/dev/null 2>&1 &
	http_pid=$!
}

# --- the machine configurations ----------------------------------------------

# config NAME TYPE HOST [ENDPOINT]: a cluster of its own; what stands on
# standard input is added to the file
config() {
	local d="$WORK/cfg/$1" host="$3"
	mkdir -p "$d"
	TALOSCONFIG="$d/none" "$talosctl" gen config "example-$1" "${4:-https://10.0.2.15:6443}" --force --with-docs=false --with-examples=false \
		--additional-sans 127.0.0.1,10.0.2.2 --output-dir "$d" >/dev/null 2>"$d/gen.err" || { cat "$d/gen.err"; exit 1; }
	jq -Rrs --arg host "$host" 'split("\n---\n") | map(select(contains("kind: HostnameConfig") | not)) + ["apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: \($host)\n"] | map(sub("\n+$"; "")) | join("\n---\n") + "\n"' "$d/$2.yaml" > "$d/config.yaml"
	cat >> "$d/config.yaml"
	awk '/^machine:/ {on = 1} on && $1 == "ca:" {ca = 1} ca && $1 == "crt:" {print $2; exit}' "$d/controlplane.yaml" | openssl base64 -d -A > "$d/ca.crt"
	# (every long word of it: none may be found anywhere)
	grep -oE '[A-Za-z0-9+/=._-]{13,}' "$d/config.yaml" | awk 'length >= 24 || /[0-9]/' | grep -vE '^(https?:|v?[0-9.]+$)' | sort -u > "$d/words"
}
# spec CFG FILTER: the specification for it; the network is added, as ump
# has it for a server whose configuration says nothing of the network
spec() {
	jq -n --rawfile config "$WORK/cfg/$1/config.yaml" --arg os "$OS" --arg storage "http://10.0.2.2:$HTTP/near" '{
		os: $os, hostname: "web-01", timezone: "UTC", storage: $storage,
		kernel: {mitigations: true, ipv6: true, extra: ""},
		layout: {name: "inline", parts: [{type: "image", target: ["first"], size: "all"}]},
		disks: ["/dev/vda"], users: [], userdata: [], firewall: {policy: "drop", allow: []}, network: {rename: true}, profile: {name: $os},
		talos: {platform: "metal", machine_config: ($config | @base64), network: "add", host_route: true, volume_labels: []}}' | jq "${2:-.}"
}
UPLINK_BASE='.network.uplink = {mac: "'$MAC'", ipv4: {mode: "none"}, ipv6: {mode: "none"}, dns: ["10.0.2.3"]}'

# --- the machines --------------------------------------------------------------

# start NAME FIRMWARE MB DISKS [QEMU ARGUMENT...]: a machine; each disk is
# FILE[:nvme|:sata][:boot][:asis][:serial=TEXT], with a comma between (boot:
# the firmware tries this one alone; asis: nothing of what the machine
# writes is kept, and another machine may have the file open; the serial
# number is ump-test-N otherwise, by the place in the list)
start() {
	local name="$1" firmware="$2" mb="$3" disk opts n=0 net="user,id=n0" d="$WORK/run/$1" dev serial
	local -a args=()
	mkdir -p "$d"
	for disk in ${4//,/ }; do
		opts=":${disk#*:}:"; [ "$disk" != "${disk%%:*}" ] || opts=""; disk="${disk%%:*}"
		serial="ump-test-$n"; case "$opts" in *:serial=*) serial="${opts#*:serial=}"; serial="${serial%%:*}" ;; esac
		case "$opts" in *:nvme:*) dev="nvme,drive=d$n" ;; *:sata:*) dev="ide-hd,drive=d$n,bus=ide.$n" ;; *) dev="virtio-blk-pci,drive=d$n" ;; esac
		dev="$dev,serial=$serial"
		case "$opts" in *:boot:*) dev="$dev,bootindex=0" ;; esac
		args+=(-drive "file=$disk,format=raw,if=none,id=d$n,cache=unsafe,discard=unmap,detect-zeroes=unmap$(case "$opts" in *:asis:*) echo ,snapshot=on,file.locking=off ;; esac)" -device "$dev")
		n=$((n + 1))
	done
	shift 4
	case "$firmware" in
	uefi)
		if [ ! -f "$d/vars.fd" ]; then cp "$vars" "$d/vars.fd"; cp "$fw" "$d/code.fd"; [ "$ARCH" = amd64 ] || truncate -s 64M "$d/vars.fd" "$d/code.fd"; fi
		args+=(-drive "if=pflash,format=raw,readonly=on,file=$d/code.fd" -drive "if=pflash,format=raw,file=$d/vars.fd")
		;;
	# (what SeaBIOS says comes out here)
	bios) args+=(-chardev "file,id=bios,path=$d/bios.log" -device isa-debugcon,iobase=0x402,chardev=bios) ;;
	esac
	api=$next_port; next_port=$((next_port + 1)); echo "$api" > "$d/api"
	case " $* " in *" -netdev "*) ;; *) args+=(-netdev "$net,hostfwd=tcp:127.0.0.1:$api-:50000") ;; esac
	: > "$d/serial.log"
	"$qemu" "${machine[@]}" -m "$mb" -smp 2 "${args[@]}" ${1+"$@"} -device "virtio-net-pci,netdev=n0,mac=$MAC$([ "$ARCH" = arm64 ] || echo ,romfile=)" -device virtio-rng-pci \
		-serial "file:$d/serial.log" -monitor none -display none </dev/null >/dev/null 2>"$d/qemu.err" &
	echo $! > "$d/pid"
}
runs() { kill -0 "$(cat "$WORK/run/$1/pid")" 2>/dev/null; }
stop() { local p; p="$(cat "$WORK/run/$1/pid" 2>/dev/null)" || return 0; [ -z "$p" ] || { kill "$p" 2>/dev/null || true; wait "$p" 2>/dev/null || true; }; : > "$WORK/run/$1/pid"; }
off() { # off NAME SECONDS: it switches itself off; after that the plug is pulled
	local end=$(($(now) + $2))
	while runs "$1" && [ "$(now)" -lt "$end" ]; do sleep 0.5; done
	stop "$1"
}
disk() { rm -f "$WORK/$1.img"; truncate -s "${2:-$DISK}G" "$WORK/$1.img"; }

# the rescue system: rescue DISKS [FIRMWARE [KERNEL ARGUMENTS [QEMU
# ARGUMENT...]]] starts it as a jump from the running system does, with the address on its command
# line; r COMMAND runs there; rescue_off
ssh-keygen -q -t ed25519 -N '' -C ump-talos-test -f "$WORK/key"
ssh_opts=(-i "$WORK/key" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR
	-o ConnectTimeout=20 -o ServerAliveInterval=10 -p "$PORT")
r() { timeout "${LIMIT:-7200}" ssh "${ssh_opts[@]}" root@127.0.0.1 "$@"; }
rescue() {
	local end=$(($(now) + TIMEOUT))
	start rescue "${2:-uefi}" "$MEM" "$1" -kernel "$RESCUE/vmlinuz" -initrd "$RESCUE/initrd.zst" \
		-append "console=ttyS0 console=ttyAMA0 ump.hostname=rescue ump.authorized_keys=$(base64 < "$WORK/key.pub" | tr -d '\n') ${3-$ADDRESS}" \
		-netdev "user,id=n0,hostfwd=tcp:127.0.0.1:$PORT-:22" "${@:4}"
	until r true 2>/dev/null </dev/null; do
		runs rescue || { echo "qemu exited"; cat "$WORK/run/rescue/qemu.err"; exit 1; }
		[ "$(now)" -lt "$end" ] || { echo "no rescue system within ${TIMEOUT}s"; tail -n 40 "$WORK/run/rescue/serial.log"; exit 1; }
		sleep 1
	done
	r 'cat > /tmp/ump-install.sh' < "$ROOT/install/install.sh"
}
rescue_off() { r 'sync; systemctl poweroff' </dev/null >/dev/null 2>&1 || true; off rescue 60; }
sum() { r "sync; blockdev --flushbufs $1; openssl dgst -sha256 -r $1 | cut -d' ' -f1" </dev/null; }
# data DEVICE: somebody's volume group with a file system on the disk
data() {
	r "set -e; sgdisk -n 1:0:+1G -t 1:8e00 -c 1:data $1; partx -u $1; udevadm settle; pvcreate -q $1$2; vgcreate -q data $1$2; lvcreate -q -y -n files -L 200M data; mkfs.ext4 -q /dev/data/files; vgchange -q -an data" </dev/null >/dev/null
}

# install CFG FILTER [ARGUMENTS]: as ump does it, its output in out and its
# exit status in rc
install() {
	spec "$1" "$2" | r 'umask 077; cat > /tmp/ump-install.json'
	rc=0
	out="$(r "install -d -m 700 /run/ump-install; bash /tmp/ump-install.sh --spec /tmp/ump-install.json --record /run/ump-install/record ${3:-}" </dev/null 2>&1)" || rc=$?
	printf '%s\n' "$out" >> "$WORK/run/rescue/install.txt"
}
# clean CFG: nothing of the configuration is left, in no file of the
# rescue system and in no line
clean() {
	local words found
	words="$(cat "$WORK/cfg/$1/words")"
	found="$(r 'ls -d /tmp/ump-install.json /run/ump-talos* 2>/dev/null; grep ump-talos /proc/mounts; losetup -a | grep ump-talos; true' </dev/null)"
	ok "nothing is left: no specification, no /run/ump-talos, nothing mounted, no loop device${found:+: $found}" same "$found" "" || true
	found="$(r 'cat > /dev/shm/words; { grep -ralFf /dev/shm/words /run /tmp /var /root /etc 2>/dev/null; journalctl -a --no-pager 2>/dev/null | grep -aFf /dev/shm/words | cut -c1-20; dmesg | grep -aFf /dev/shm/words | cut -c1-20; true; }; rm /dev/shm/words' <<< "$words")"
	[ -z "$found" ] || echo "$found" | head -n 5
	ok "none of the $(wc -l <<< "$words" | tr -d ' ') long words of the configuration is in /run, /tmp, /var, the journal, the record or the output" same "$found$(grep -Ff "$WORK/cfg/$1/words" <<< "$out" || true)" "" || true
}
refused() { # refused DEVICE TEXT SUM: with status 2 and these words, and the disk has the same sum
	printf '%s\n' "$out" | sed -n 's/^install.sh/    &/p'
	ok "refused with status 2 (it is $rc), and the disk is untouched" same "$rc:$(sum "$1")" "2:$3" || true
	ok "the reason: $2" grep -qF -- "$2" <<< "$out" || true
}
done_well() { printf '%s\n' "$out" | grep '^==> \(system\|network\|  \|machine conf\|installed\)' | sed 's/^/    /'; ok "installed" same "$rc" 0 || { printf '%s\n' "$out" | tail -n 15; return 1; }; }

# config_on DISK CFG: the configuration in its partition STATE. (nouuid: the
# other half of a mirror has the same file system. norecovery: without it
# XFS writes to its log when it goes, and the halves are not the same any
# more)
config_on() {
	ok "$1: STATE holds the configuration, for root alone" same "$(r "mkdir -p /run/s; mount -t xfs -o ro,norecovery,nouuid \$(lsblk -nr -o PATH,PARTLABEL $1 | awk '\$2 == \"STATE\" {print \$1}') /run/s; stat -c '%a %u %s' /run/s/config.yaml; head -c $(wc -c < "$WORK/cfg/$2/config.yaml") /run/s/config.yaml | openssl dgst -sha256 -r | cut -d' ' -f1; umount /run/s; rmdir /run/s" </dev/null | awk 'NR == 1 {print $1, $2} NR == 2')" "600 0
$(sha256 < "$WORK/cfg/$2/config.yaml")" || true
}
# state_of DEVICE CFG: the disk after an installation, in the rescue system
state_of() {
	ok "the partitions: $(r "lsblk -nr -o PARTN,PARTLABEL,SIZE $1 | awk 'NR > 1' | paste -sd, -" </dev/null)" same "$(r "lsblk -nr -o PARTLABEL $1 | grep -xE 'EFI|META|STATE|EPHEMERAL' | paste -sd' ' -" </dev/null)" 'EFI META STATE' || true
	r "curl -fsS http://10.0.2.2:$HTTP/files/$(file_of .platforms.metal) 2>/dev/null | zstd -dc 2>/dev/null | head -c 1048576 > /run/image; truncate -s 20G /run/image" </dev/null || true
	# (the disk's and one for each partition: arm64's image has two)
	ok "the disk's GUIDs are its own, not the image's" r "a=\$({ partx -g -o UUID /run/image; blkid -p -o value -s PTUUID /run/image; } | tr -d ' ' | sort); b=\$(lsblk -nr -o PTUUID,PARTUUID $1 | tr ' ' '\n' | sort -u); [ \$(wc -w <<< \"\$a\") -ge 3 ] && [ \$(wc -w <<< \"\$b\") -ge 4 ] && [ -z \"\$(comm -12 <(echo \"\$a\") <(echo \"\$b\"))\" ]" </dev/null || true
	ok "the table has no problem" r "rm /run/image; sgdisk -v $1 | grep -q 'No problems found'" </dev/null || true
	config_on "$1" "$2"
}

# --- Talos that runs -------------------------------------------------------------

# ask NAME CFG SECONDS: who has port 50000: ours (a certificate of the
# configuration's CA), another, open (a Talos without a configuration), or
# nothing within the time, or before that when its firmware has given up, or
# no kernel runs after 45 s (known of the machines of started_two)
ask() {
	local end=$(($(now) + $3)) silence=$(($(now) + (emulated ? 450 : 45))) port got
	port="$(cat "$WORK/run/$1/api")"
	while :; do
		got="$(timeout 10 openssl s_client -connect "127.0.0.1:$port" -CAfile "$WORK/cfg/$2/ca.crt" </dev/null 2>/dev/null)" || true
		# (openssl finds nothing wrong either where it got no certificate)
		if grep -q 'BEGIN CERTIFICATE' <<< "$got"; then
			printf '%s\n' "$got" > "$WORK/run/$1/certificate"
			if grep -q 'Verify return code: 0 (ok)' <<< "$got"; then echo ours
			elif grep -qE '^issuer=.*[A-Za-z]' <<< "$got"; then echo another
			else echo open; fi
			return 0
		fi
		if grep -qE 'No bootable (option or )?device' "$WORK/run/$1/serial.log" "$WORK/run/$1/bios.log" 2>/dev/null; then echo nothing; return 0; fi
		# (a boot loader that is not whole says nothing; a kernel speaks to the
		# network long before that. A file without a packet has 24 bytes)
		if [ "$(now)" -ge "$silence" ] && [ -f "$WORK/run/$1/packets" ] && [ "$(wc -c < "$WORK/run/$1/packets")" -le 24 ]; then echo nothing; return 0; fi
		runs "$1" && [ "$(now)" -lt "$end" ] || { echo silent; return 0; }
		sleep 0.5
	done
}
# ctl NAME CFG ARGUMENT...: talosctl to it
ctl() { local n="$1" c="$2"; shift 2; HOME="$WORK" timeout 60 "$talosctl" --talosconfig "$WORK/cfg/$c/talosconfig" -n 127.0.0.1 -e "127.0.0.1:$(cat "$WORK/run/$n/api")" "$@"; }
# soon SECONDS COMMAND...: it holds within that time
soon() { local end=$(($(now) + $1)); shift; until "$@"; do [ "$(now)" -lt "$end" ] || return 1; sleep 2; done; }
# (grep reads to the end: with -q it leaves at the first match, and
# talosctl counts as failed)
says() { local n="$1" c="$2" what="$3"; shift 3; ctl "$n" "$c" "$@" 2>/dev/null | grep -E -- "$what" >/dev/null; }
runs_version() { ctl "$1" "$2" version 2>/dev/null | sed -n '/^Server/,$p' | grep -E "Tag:[[:space:]]*v$VERSION\$" >/dev/null; }
# talos NAME CFG HOST ADDRESS: it is up, and what it says of itself
talos() {
	local t0 got wait=60; t0="$(now)"; [ "$emulated" = 0 ] || wait=400
	got="$(ask "$1" "$2" "$TIMEOUT")"
	ok "port 50000 after $(($(now) - t0)) s: $got" same "$got" ours || { tail -c 3000 "$WORK/run/$1/serial.log" | tr -d '\r' | tail -n 20; return 1; }
	ok "its configuration came from STATE" soon "$wait" says "$1" "$2" 'config loaded successfully.*"sources": \["state"\]' dmesg || true
	ok "Talos $VERSION" soon "$wait" runs_version "$1" "$2" || true
	ok "host name $3" soon "$wait" says "$1" "$2" " $3( |\$)" get hostname || true
	ok "address $4" soon "$wait" says "$1" "$2" "/$4 " get addresses || true
	ctl "$1" "$2" dmesg > "$WORK/run/$1/dmesg.txt" 2>/dev/null || true
}
talos_off() { ctl "$1" "$2" shutdown --wait=false >/dev/null 2>&1 || true; off "$1" 90; }

# --- the cases ---------------------------------------------------------------------

# whole FIRMWARE PLATFORM: the installation, the starts, the other disk
whole() {
	local name="$1-$2" i before filter
	local -a net=()
	disk system; disk other 2
	if [ "$2" = hcloud ]; then
		filter=".talos.platform = \"hcloud\" | .talos.network = \"keep\" | del(.talos.host_route) | .storage |= sub(\"near\"; \"real\")"
	else
		filter=".storage |= sub(\"near\"; \"real\")"
	fi
	config "$name" controlplane web-01 < /dev/null
	rescue "$WORK/system.img,$WORK/other.img" "$1"
	data /dev/vdb 1; before="$(sum /dev/vdb)"
	install "$name" "$filter"
	done_well || { rescue_off; return 0; }
	state_of /dev/vda "$name"
	ok "the record: $(r 'grep -E "^(image_version|boot_disk|hostname|talos_platform)=" /run/ump-install/record/install | paste -sd" " -' </dev/null)" r "[ \"\$(stat -c %a /run/ump-install/record/install)\" = 644 ] && grep -qx 'os=$OS' /run/ump-install/record/install && grep -qx 'talos_platform=$2' /run/ump-install/record/install" </dev/null || true
	clean "$name"
	ok "the other disk is as it was" same "$(sum /dev/vdb)" "$before" || true
	rescue_off
	[ "$2" != hcloud ] || { metadata; net=(-netdev "user,id=n0,net=169.254.169.0/24,dhcpstart=169.254.169.15,hostfwd=tcp:127.0.0.1:$next_port-:50000,guestfwd=tcp:169.254.169.254:80-cmd:python3 -I $WORK/metadata.py $WORK/run/$name.requests"); }
	for ((i = 1; i <= BOOTS; i++)); do
		[ "$2" != hcloud ] || net[1]="${net[1]/hostfwd=tcp:127.0.0.1:*-:50000/hostfwd=tcp:127.0.0.1:$next_port-:50000}"
		start "$name" "$1" "$BOOT_MEM" "$WORK/system.img,$WORK/other.img" ${net[@]+"${net[@]}"}
		echo "  start $i"
		talos "$name" "$name" web-01 "$([ "$2" = hcloud ] && echo 169.254.169.15/24 || echo 10.0.2.15/32)" || { stop "$name"; break; }
		talos_off "$name" "$name"
	done
	ok "the other disk is as it was after $BOOTS start(s)" same "$(sha256 < "$WORK/other.img")" "$before" || true
	[ "$2" != hcloud ] || ok "the metadata service was asked: $(sort -u "$WORK/run/$name.requests" | paste -sd' ' -)" grep -q network-config "$WORK/run/$name.requests" || true
}
# metadata: a stand-in for Hetzner Cloud's metadata service: QEMU starts it
# for each connection to 169.254.169.254
metadata() {
	cat > "$WORK/metadata.py" <<'PY'
import sys
root = '/hetzner/v1/'
have = {
    root + 'metadata/hostname': 'cloud-name-01', root + 'metadata/instance-id': '4711',
    root + 'metadata/availability-zone': 'fsn1-dc14', root + 'metadata/region': 'eu-central',
    root + 'metadata/public-ipv4': '169.254.169.15',
    root + 'metadata/network-config': 'version: 1\nconfig:\n- type: physical\n  name: eth0\n  mac_address: 52:54:00:12:34:56\n  subnets:\n  - {type: dhcp, ipv4: true}\n  - {type: static, ipv6: true, address: "2001:db8:47::1/64", gateway: "fe80::1"}\n',
    root + 'userdata': '#cloud-config\nusers:\n  - name: old\n',
}
path = sys.stdin.buffer.readline().split()[1].decode()
while sys.stdin.buffer.readline().strip():
    pass
body = have.get(path)
with open(sys.argv[1], 'a') as f:
    print(path.replace(root, ''), 200 if body else 404, file=f)
data = (body or '').encode()
sys.stdout.buffer.write(b'HTTP/1.1 %s\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s' % (b'200 OK' if body else b'404 Not Found', len(data), data))
sys.stdout.buffer.flush()
PY
}
case_uefi() { whole uefi metal; }
case_bios() { whole bios metal; }
case_hcloud() { whole uefi hcloud; whole bios hcloud; }

case_documents() {
	local before what filter c
	disk system
	rescue "$WORK/system.img"
	before="$(sum /dev/vda)"
	config documents controlplane web-01 < /dev/null
	config documents-worker worker web-01 < /dev/null
	while IFS='@' read -r what filter; do
		for c in documents documents-worker; do
			install "$c" "$UPLINK_BASE | $filter" --dry-run
			ok "$what, $c: $(grep -E '^==> (network|machine configuration)|^install.sh' <<< "$out" | sed 's/^==> //' | paste -sd';' -)" same "$rc:$(grep -c '^==> dry run: stopping here' <<< "$out")" 0:1 || true
		done
	done <<'FORMS'
static@.network.uplink.ipv4 = {mode: "static", address: "192.0.2.10/26", gateway: "192.0.2.1"}
static, its own prefix@.network.uplink.ipv4 = {mode: "static", address: "192.0.2.10/26", gateway: "192.0.2.1"} | .talos.host_route = false
no gateway@.network.uplink.ipv4 = {mode: "static", address: "192.0.2.10/26"}
both@.network.uplink.ipv4 = {mode: "static", address: "192.0.2.10/26", gateway: "192.0.2.1"} | .network.uplink.ipv6 = {mode: "static", address: "2001:db8:1::2/64", gateway: "fe80::1"}
both, another gateway@.network.uplink.ipv4 = {mode: "static", address: "192.0.2.10/26", gateway: "192.0.2.1"} | .network.uplink.ipv6 = {mode: "static", address: "2001:db8:1:2::2/64", gateway: "2001:db8:1::"}
DHCP@.network.uplink.ipv4 = {mode: "dhcp"}
DHCP and IPv6@.network.uplink.ipv4 = {mode: "dhcp"} | .network.uplink.ipv6 = {mode: "static", address: "2001:db8:1::2/64", gateway: "fe80::1"}
IPv6 alone@.network.uplink.ipv6 = {mode: "static", address: "2001:db8:1::2/64", gateway: "fe80::1"}
IPv6 as announced@.network.uplink.ipv6 = {mode: "auto"}
FORMS
	clean documents
	ok "the disk is untouched" same "$(sum /dev/vda)" "$before" || true
	rescue_off
}

# one NAME FILTER DISKS DEVICE ADDRESS [KERNEL ARGUMENTS [QEMU ARGUMENT...]]:
# installed and started once; the arguments are the rescue system's and the
# started disk's
one() {
	disk system
	config "$1" controlplane web-01 < /dev/null
	rescue "$3" uefi "${6-$ADDRESS}"
	install "$1" "$2"
	if done_well; then
		state_of "$4" "$1"; clean "$1"; rescue_off
		start "$1" uefi "$BOOT_MEM" "$3" "${@:7}"
		talos "$1" "$1" web-01 "$5" || true
	else rescue_off; return 1; fi
}
# announce PORT: the router fe80::99 announces itself a hundred times a second
# to the machine whose network takes frames on this UDP port of 127.0.0.1,
# until stop announce. (Talos 1.14 sets its routes 0.2 s after the card is up)
announce() {
	mkdir -p "$WORK/run/announce"
	python3 -I - "$PORT" "$1" <<'PY' &
import ipaddress, socket, struct, sys, time
here, there = ('127.0.0.1', int(sys.argv[1])), ('127.0.0.1', int(sys.argv[2]))
mac = bytes.fromhex('525400000099')
source, all_nodes = ipaddress.ip_address('fe80::99').packed, ipaddress.ip_address('ff02::1').packed
def icmp(checksum):
    # a router for 1800 s, and its MAC address
    return struct.pack('!BBHBBHII', 134, 0, checksum, 64, 0, 1800, 0, 0) + b'\x01\x01' + mac
data = source + all_nodes + struct.pack('!II', len(icmp(0)), 58) + icmp(0)
n = sum(struct.unpack('!%dH' % (len(data) // 2), data))
while n >> 16:
    n = (n & 0xffff) + (n >> 16)
frame = bytes.fromhex('333300000001') + mac + b'\x86\xdd' + struct.pack('!IHBB', 6 << 28, len(icmp(0)), 58, 255) + source + all_nodes + icmp(~n & 0xffff)
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind(here)
while True:
    try:
        s.sendto(frame, there)
    except OSError:
        pass
    time.sleep(0.01)
PY
	echo $! > "$WORK/run/announce/pid"
}
case_dhcp() {
	one dhcp "$UPLINK_BASE | .network.uplink.ipv4 = {mode: \"dhcp\"}" "$WORK/system.img" /dev/vda 10.0.2.15/24 "" || return 0
	talos_off dhcp dhcp
}
case_ipv6() {
	# (QEMU's own network, and beside it the port for the announcements)
	local port=$((next_port + 1))
	local -a net=(-netdev "user,id=u0,hostfwd=tcp:127.0.0.1:$port-:50000" -netdev "socket,id=a0,udp=127.0.0.1:$PORT,localaddr=127.0.0.1:$port"
		-netdev hubport,id=h0,hubid=1,netdev=u0 -netdev hubport,id=h1,hubid=1,netdev=a0 -netdev hubport,id=n0,hubid=1)
	announce "$port"
	one ipv6 "$UPLINK_BASE | .network.uplink.ipv4 = {mode: \"static\", address: \"10.0.2.15/24\", gateway: \"10.0.2.2\"} | .network.uplink.ipv6 = {mode: \"static\", address: \"fec0::15/64\", gateway: \"fec0::2\"}" "$WORK/system.img" /dev/vda 10.0.2.15/32 "$ADDRESS" "${net[@]}" || { stop announce; return 0; }
	ok "and the address fec0::15/64" soon 30 says ipv6 ipv6 '/fec0::15/64 ' get addresses || true
	ok "a router announced itself, fe80::99, and Talos has a default route over it" soon 30 says ipv6 ipv6 ' fe80::99 .* 1024$' get routes || true
	ok "and all the same the one over fec0::2, which goes first" soon 30 says ipv6 ipv6 ' fec0::2 .* 512$' get routes || true
	talos_off ipv6 ipv6; stop announce
}
case_nvme() {
	one nvme '.disks = ["/dev/nvme0n1"]' "$WORK/system.img:nvme" /dev/nvme0n1 10.0.2.15/32 || return 0
	talos_off nvme nvme
}

# paths: what the refusal says of each disk, one per line: the path, and the
# device that it is now
paths() { grep -oE '/dev/[^ ]+ \((now /dev/[a-z0-9]+)?' <<< "$out" | sed 's/ (now / /; s/ ($//'; }
# plug: QEMU gives the machine the disk late, on its SCSI controller
plug() {
	python3 -I - "$WORK/qmp" <<'PY'
import json, socket, sys
s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
f = s.makefile('rw')
f.readline()
for c in ({'execute': 'qmp_capabilities'}, {'execute': 'device_add', 'arguments': {'driver': 'scsi-hd', 'bus': 'scsi.0', 'drive': 'late', 'serial': 'ump-late', 'device_id': 'ump-late'}}):
    f.write(json.dumps(c) + '\n')
    f.flush()
    said = f.readline()
    if '"error"' in said:
        sys.exit(said)
PY
}
case_which_disk() {
	local d before path t0 plugged
	local -a more=(-device virtio-scsi-pci,id=scsi)
	config which controlplane web-01 < /dev/null
	disk system; disk other
	for d in a b c d e f g; do disk "which-$d" 1; more+=(-drive "file=$WORK/which-$d.img,format=raw,if=none,id=$d,cache=unsafe"); done
	rescue "$WORK/other.img" uefi "$ADDRESS" "${more[@]}" -device nvme,id=nvme,serial=ump-two -device nvme-ns,drive=a,bus=nvme,nsid=1 -device nvme-ns,drive=b,bus=nvme,nsid=2 \
		-device ide-hd,drive=c,bus=ide.0,serial=ump-sata -device scsi-hd,drive=d,bus=scsi.0,serial=ump-scsi,device_id=ump-scsi -device virtio-blk-pci,drive=e \
		-device virtio-blk-pci,drive=f,serial=ump-same -device virtio-blk-pci,drive=g,serial=ump-same
	data /dev/vda 1; before="$(sum /dev/vda)"
	install which '.disks = []'
	printf '%s\n' "$out" | grep '^install.sh: this' | sed 's/^/    /' || true
	ok "eight disks and none named: refused with status 2 (it is $rc)" same "$rc:$(paths | wc -l | tr -d ' ')" 2:8 || true
	# (udev gives the short name of an NVMe disk to its first namespace alone)
	for d in nvme-QEMU_NVMe_Ctrl_ump-two nvme-QEMU_NVMe_Ctrl_ump-two_2 ata-QEMU_HARDDISK_ump-sata scsi-0QEMU_QEMU_HARDDISK_ump-scsi virtio-ump-test-0; do
		ok "it names /dev/disk/by-id/$d" grep -q "^/dev/disk/by-id/$d /dev/" <<< "$(paths)" || true
	done
	for d in "vdb, which has no serial number" "vdc, which has the same one as vdd" "vdd, which has the same one as vdc"; do
		ok "it names a path below /dev/disk/by-path for $d" grep -q "^/dev/disk/by-path/[^ ]* /dev/${d%%,*}\$" <<< "$(paths)" || true
	done
	ok "each path is the disk that it stands beside" r 'while read -r path disk; do [ "$(readlink -f "$path")" = "$disk" ] || exit 1; done' <<< "$(paths)" || true
	rescue_off
	# (the disk that is there first has the data: it would be taken for the
	# only one)
	rescue "$WORK/other.img" uefi "$ADDRESS" -device virtio-scsi-pci,id=scsi -drive "file=$WORK/system.img,format=raw,if=none,id=late,cache=unsafe,discard=unmap,detect-zeroes=unmap" -qmp "unix:$WORK/qmp,server=on,wait=off"
	{ sleep 2; r 'kill -TERM "$(pgrep -o -f "^bash /tmp/ump-install.sh ")"' </dev/null; } & t0="$(now)"
	install which '.disks = []'
	ok "a signal while it waits for the disks: status 2 (it is $rc) after $(($(now) - t0)) s" same "$rc:$(sed 's/: waiting .*//' <<< "$out" | paste -sd'|' -)" "2:==> the rescue system has just started, and may find more disks|install.sh: stopped by a signal (SIGTERM)|install.sh: nothing was written to the disks" || true
	d="$(r 'cut -d. -f1 /proc/uptime' </dev/null)"
	{ sleep 3; plug; } & plugged=$!
	install which '.disks = []'
	ok "QEMU gave the second disk" wait "$plugged" || true
	printf '%s\n' "$out" | sed 's/^/    /'
	ok "asked $d s after the start, and 3 s before the second disk came: refused with status 2 (it is $rc)" same "$rc:$(grep -c '^install.sh: this machine has 2 disks, and Talos takes one: ' <<< "$out")" 2:1 || true
	ok "the first one is as it was" same "$(sum /dev/vda)" "$before" || true
	path="$(paths | awk '$1 ~ /ump-late/ {print $1}')"
	install which ".disks = [\"$path\"]"
	done_well || { rescue_off; return 0; }
	ok "$path is the second one, and the plan says so" grep -qE '^==> system disk: /dev/sda \(.*, serial number ump-late\), erased whole$' <<< "$out" || true
	ok "and that the first one stays" grep -qE '^==>   /dev/vda \(.*, serial number ump-test-0\): stays as it is$' <<< "$out" || true
	state_of /dev/sda which; clean which
	rescue_off
	start which uefi "$BOOT_MEM" "$WORK/system.img,$WORK/other.img"
	talos which which web-01 10.0.2.15/32 || true
	talos_off which which
	ok "the disk with the data is as it was" same "$(sha256 < "$WORK/other.img")" "$before" || true
	rm -f "$WORK"/which-?.img
}

case_worker() {
	local got
	config plane controlplane cp-01 https://10.0.2.2:6443 < /dev/null
	# (the worker of the same cluster)
	mkdir -p "$WORK/cfg/worker"; cp "$WORK/cfg/plane/ca.crt" "$WORK/cfg/plane/talosconfig" "$WORK/cfg/plane/words" "$WORK/cfg/worker/"
	jq -Rrs 'split("\n---\n") | map(select(contains("kind: HostnameConfig") | not)) + ["apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: worker-01\n"] | join("\n---\n")' "$WORK/cfg/plane/worker.yaml" > "$WORK/cfg/worker/config.yaml"
	disk system; disk plane
	# (each alone with its disk: a Talos beside it would be refused)
	rescue "$WORK/plane.img"; install plane .; done_well || { rescue_off; return 0; }; rescue_off
	rescue "$WORK/system.img"
	install worker '.talos.address = "" | .hostname = "worker-01"'; done_well || { rescue_off; return 0; }
	state_of /dev/vda worker; clean worker
	rescue_off
	start worker uefi "$BOOT_MEM" "$WORK/system.img"
	got="$(ask worker worker 90)"
	ok "alone it says nothing for 90 s: $got" same "$got" silent || true
	start plane uefi "$BOOT_MEM" "$WORK/plane.img" -netdev "user,id=n0,hostfwd=tcp:127.0.0.1:$next_port-:50000,hostfwd=tcp:127.0.0.1:50001-:50001,hostfwd=tcp:127.0.0.1:6443-:6443"
	echo "  the control plane"; talos plane plane cp-01 10.0.2.15/32 || true
	# (a worker answers talosctl through a control plane alone, which cannot
	# reach it here: its certificate says that it has its configuration)
	got="$(ask worker worker "$TIMEOUT")"
	ok "the worker has its certificate from it: $got" same "$got" ours || true
	ok "and its host name is worker-01" grep -q worker-01 <<< "$(openssl x509 -noout -text < "$WORK/run/worker/certificate")" || true
	talos_off worker worker; talos_off plane plane
}

files_volume() {
	cat <<'DOC'
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: files
provisioning:
  diskSelector:
    match: "!system_disk"
  minSize: 1GiB
  maxSize: 2GiB
DOC
}
case_user_volume() {
	local was is
	disk system; disk other 4
	files_volume | config volume-1 controlplane web-01
	files_volume | config volume-2 controlplane web-01
	rescue "$WORK/system.img,$WORK/other.img"; install volume-1 '.talos.volume_labels = ["u-files"]'; done_well || { rescue_off; return 0; }; rescue_off
	start volume uefi "$BOOT_MEM" "$WORK/system.img,$WORK/other.img"
	talos volume volume-1 web-01 10.0.2.15/32 || true
	ok "the volume u-files is made on the other disk" soon 60 says volume volume-1 'u-files.*ready.*/dev/vdb1' get volumestatus || true
	talos_off volume volume-1
	rescue "$WORK/system.img,$WORK/other.img"
	r 'mount /dev/vdb1 /mnt && echo kept > /mnt/file && umount /mnt' </dev/null
	was="$(r 'blkid -p -o export /dev/vdb1 | grep UUID | sort' </dev/null)"
	install volume-2 '.talos.volume_labels = ["u-files"]'
	ok "refused where the name is one that must not be there: $(grep '^install.sh' <<< "$out" | head -n 1)" grep -q '/dev/vdb holds the disk of a Talos machine (u-files)' <<< "$out" || true
	install volume-2 .; done_well || { rescue_off; return 0; }
	ok "the plan says so: $(grep vdb <<< "$out" | sed 's/^==> *//')" grep -q 'with the user volumes u-files, which the new Talos finds again' <<< "$out" || true
	rescue_off
	start volume uefi "$BOOT_MEM" "$WORK/system.img,$WORK/other.img"
	talos volume volume-2 web-01 10.0.2.15/32 || true
	ok "the new Talos has the volume u-files" soon 60 says volume volume-2 'u-files.*ready.*/dev/vdb1' get volumestatus || true
	ok "with its file" soon 30 says volume volume-2 '^kept$' read /var/mnt/files/file || true
	talos_off volume volume-2
	rescue "$WORK/other.img"; is="$(r 'blkid -p -o export /dev/vda1 | grep UUID | sort' </dev/null)"; ok "and the file system is the same one" same "$is" "$was" || true; rescue_off
}

# old CFG: a Talos that ran once, with the partition EPHEMERAL, in old.img
old() {
	[ ! -f "$WORK/old.img" ] || return 0
	disk old 8
	# (install.sh asks for 10 GB: a copy that does not)
	config old controlplane old-01 < /dev/null
	rescue "$WORK/old.img"
	ok "a copy of install.sh that takes a disk of 8 GB" r "sed -i 's/^tl_least=10000000000 /tl_least=8000000000 /' /tmp/ump-install.sh; grep -q '^tl_least=8000000000 ' /tmp/ump-install.sh" </dev/null || exit 1
	install old .; done_well || exit 1
	rescue_off
	start old uefi "$BOOT_MEM" "$WORK/old.img"
	talos old old old-01 10.0.2.15/32 || exit 1
	ok "the older Talos has its partition EPHEMERAL" soon 60 says old old 'EPHEMERAL.*ready' get volumestatus || exit 1
	talos_off old old
}
case_old_table() {
	local blank other
	old
	config new controlplane web-01 < /dev/null
	disk system; cp "$WORK/old.img" "$WORK/table.img"
	rescue "$WORK/system.img,$WORK/table.img"
	blank="$(sum /dev/vda)"
	# a partition behind an MBR, with somebody's file system
	r 'set -e; { head -c 446 /dev/zero; printf "\200\000\002\000\203\377\377\377\000\010\000\000\000\000\040\000"; head -c 48 /dev/zero; printf "\125\252"; } | dd of=/dev/vdb conv=notrunc,fsync status=none
		blockdev --rereadpt /dev/vdb; udevadm settle; wipefs -q -a /dev/vdb1; mkfs.ext4 -q /dev/vdb1; mount /dev/vdb1 /mnt; echo kept > /mnt/file; umount /mnt' </dev/null
	ok "Linux sees that partition alone: $(r 'lsblk -nr -o NAME /dev/vdb | paste -sd" " -' </dev/null)" same "$(r 'lsblk -nr -o NAME /dev/vdb | paste -sd" " -' </dev/null)" "vdb vdb1" || true
	other="$(sum /dev/vdb)"
	install new .
	refused /dev/vda '/dev/vdb still has an old partition table, which Linux does not use any more and Talos does (' "$blank"
	# (a boot loader behind the MBR: Talos takes the table at the end)
	r 'head -c 1048064 /dev/urandom | dd of=/dev/vdb bs=512 seek=1 conv=notrunc,fsync status=none' </dev/null
	install new .
	refused /dev/vda '/dev/vdb still has an old partition table, which Linux does not use any more and Talos does (' "$blank"
	r 'dd if=/dev/zero of=/dev/vdb bs=512 seek=1 count=2047 conv=notrunc,fsync status=none' </dev/null
	install new . --dry-run
	ok "with nothing in sector 1 it is no table for Talos either" same "$rc" 0 || true
	r 'set -e; printf x | dd of=/dev/vdb bs=512 seek=1 conv=notrunc,fsync status=none; wipefs -q -a -t gpt /dev/vdb; udevadm settle; mount -o ro,noload /dev/vdb1 /mnt; grep -qx kept /mnt/file; umount /mnt' </dev/null
	other="$(sum /dev/vdb)"
	install new .
	done_well || { rescue_off; return 0; }
	rescue_off
	start table uefi "$BOOT_MEM" "$WORK/system.img,$WORK/table.img"
	talos table new web-01 10.0.2.15/32 || true
	ok "it makes its own partition EPHEMERAL" soon 60 says table new 'EPHEMERAL.*ready.*/dev/vda' get volumestatus || true
	talos_off table new
	ok "the other disk is as it was" same "$(sha256 < "$WORK/table.img")" "$other" || true
	rm -f "$WORK/table.img"
}

case_small_first() {
	config small controlplane web-01 < /dev/null
	disk small 5; disk system
	rescue "$WORK/small.img,$WORK/system.img"
	data /dev/vda 1
	install small '.disks = [] | .talos.erase_others = true'
	done_well || { rescue_off; return 0; }
	ok "the second disk is Talos's, and the plan says so" grep -qE '^==> system disk: /dev/vdb \(.*, serial number ump-test-1\), erased whole$' <<< "$out" || true
	ok "the first one is erased, and holds no signature" r '[ -z "$(wipefs /dev/vda)" ]' </dev/null || true
	state_of /dev/vdb small; clean small
	rescue_off
	start small uefi "$BOOT_MEM" "$WORK/small.img,$WORK/system.img"
	talos small small web-01 10.0.2.15/32 || true
	talos_off small small
	rm -f "$WORK/small.img"
}
case_old_talos() {
	local blank other
	old
	config new controlplane web-01 < /dev/null
	disk system; disk volumes 10
	rescue "$WORK/system.img,$WORK/old.img,$WORK/volumes.img"
	blank="$(sum /dev/vda)"; other="$(sum /dev/vdb)"
	install new .
	refused /dev/vda '/dev/vdb holds the disk of a Talos machine (' "$blank"
	ok "all three names are in it" grep -q '(EPHEMERAL, META, STATE)\|(META, STATE, EPHEMERAL)' <<< "$out" || true
	ok "and the older Talos is as it was" same "$(sum /dev/vdb)" "$other" || true
	# the same bytes in a logical volume, as Proxmox VE keeps a machine's disk
	r 'set -e; sgdisk -n 1:0:0 -t 1:8e00 /dev/vdc; partx -u /dev/vdc; udevadm settle; pvcreate -q /dev/vdc1; vgcreate -q pve /dev/vdc1; lvcreate -q -y -n vm-100-disk-0 -L 8G pve; dd if=/dev/vdb of=/dev/pve/vm-100-disk-0 bs=4M conv=sparse,fsync status=none; vgchange -q -an pve; sgdisk --zap-all /dev/vdb; dd if=/dev/zero of=/dev/vdb bs=1M count=1; blockdev --rereadpt /dev/vdb' </dev/null >/dev/null 2>&1
	other="$(sum /dev/vdc)"
	install new .
	refused /dev/vda '/dev/pve/vm-100-disk-0 holds the disk of a Talos machine (' "$blank"
	ok "the disk with the volume is as it was, and the volume is closed again" same "$(sum /dev/vdc) $(r 'ls /dev/mapper | grep -c pve || true' </dev/null)" "$other 0" || true
	install new '.talos.erase_others = true'
	done_well || { rescue_off; return 0; }
	ok "the disks that were erased hold no signature" r '[ -z "$(wipefs /dev/vdb /dev/vdc)" ]' </dev/null || true
	clean new
	rescue_off
	start new uefi "$BOOT_MEM" "$WORK/system.img,$WORK/old.img,$WORK/volumes.img"
	talos new new web-01 10.0.2.15/32 || true
	talos_off new new
	rm -f "$WORK/old.img" "$WORK/volumes.img"
}

# stated WHAT: the disks vdb to vde as the script on standard input makes
# them
stated() {
	r 'vgs --noheadings -o vg_name | while read -r g; do vgchange -q -an "$g"; done; mdadm --stop --scan; for d in b c d e; do dd if=/dev/zero of=/dev/vd$d bs=4M conv=fsync; done; udevadm settle; true' </dev/null >/dev/null 2>&1
	r 'cat > /run/made.sh; { bash -ex /run/made.sh </dev/null && udevadm settle; } > /run/made.out 2>&1 || { tail -n 20 /run/made.out; exit 1; }' || { ok "$1 is made" false || true; return 1; }
}
sums() { local d; for d in b c d e; do sum "/dev/vd$d"; done; }
# there: the arrays and the volumes that are started
there() { r 'cat /sys/class/block/md*/md/array_state 2>/dev/null; dmsetup ls | grep -v "^No devices"; true' </dev/null; }
# looked WHAT REFUSAL: what the script on standard input makes, and stops
# again, is looked at with a dry run: refused with these words, or all is
# well where there are none; then by install/survey.sh
looked() {
	local answer runs
	stated "$1" || return 0
	before="$(sums)"; runs="$(there)"
	LIMIT=300 install new . --dry-run
	# (what hangs in the kernel holds the disks: nothing can come after it)
	[ "$rc" != 124 ] || { echo "    FAILED: $1: the look does not end"; exit 1; }
	if [ -n "$2" ]; then ok "$1: refused with status 2 (it is $rc): $(grep '^install.sh' <<< "$out" | head -n 1 | cut -c13-100)" same "$rc:$(grep -cF -- "install.sh: $2 cannot be looked into without a write to its disk" <<< "$out")" 2:1 || true
	else ok "$1: looked at (the status is $rc)" same "$rc:$(grep -c '^==> dry run: stopping here' <<< "$out")" 0:1 || true; fi
	ok "and no byte on its disks is another one, and nothing runs that did not before" same "$(sums) $(there)" "$before $runs" || true
	answer="$({ echo 'm=MARK; mode=rescue; folders=0; limit=180'; cat "$ROOT/install/survey.sh"; } | LIMIT=300 r 'sh -s')" || true
	ok "nor after the survey ($(tail -n 1 <<< "$answer"))" same "$(tail -n 1 <<< "$answer") $(sums) $(there)" "MARK end ok $before $runs" || true
}
# freed DEVICE: what the script on standard input makes has a volume g/v
# with a file, and the table of an older Talos on the device: the commands
# of the refusal, as they stand there, take that table away and leave the
# file
freed() {
	local commands
	stated "an old table on $1" || return 0
	install new . --dry-run
	commands="$(sed -n "s|^install.sh: $1 still has an old partition table.* Remove that table alone (\(.*\)), or take that disk out.*|\1|p" <<< "$out")"
	ok "an old table on $1: refused with status 2 (it is $rc), and the commands: $commands" same "$rc:${commands:+1}" 2:1 || true
	ok "they run" r "$commands" </dev/null || true
	install new . --dry-run
	ok "and with that no refusal (the status is $rc)" same "$rc" 0 || true
	ok "and the file is there" r 'mdadm --assemble --scan; set -e; vgchange -q -ay g; udevadm settle; mount /dev/g/v /mnt; grep -qx kept /mnt/file; umount /mnt' </dev/null || true
}
# signalled PROGRAM: a signal comes to the installer alone while it waits
# for this program, once an array is started for the look
signalled() {
	local runs
	runs="$(there)"
	r "cat > /usr/local/sbin/$1; chmod 755 /usr/local/sbin/$1" <<'P'
#!/bin/bash
"/usr/sbin/${0##*/}" "$@"; rc=$?
if grep -q ' : active' /proc/mdstat; then rm -f "$0"; kill -TERM "$(pgrep -o -f '^bash /tmp/ump-install.sh ')"; sleep 1; fi
exit "$rc"
P
	install new . --dry-run
	ok "a signal while it waits for $1: status 2 (it is $rc), and both lines" same "$rc:$(tail -n 2 <<< "$out" | paste -sd'|' -)" "2:install.sh: stopped by a signal (SIGTERM)|install.sh: nothing was written to the disks" || true
	ok "and what it had started is stopped" same "$(r "[ ! -e /usr/local/sbin/$1 ] || echo no signal came" </dev/null)$(there)" "$runs" || true
}
case_look() {
	local d list="" before=""
	config new controlplane web-01 < /dev/null
	disk system
	for d in b c d e; do rm -f "$WORK/look-$d.img"; truncate -s 300M "$WORK/look-$d.img"; list="$list,$WORK/look-$d.img"; done
	rescue "$WORK/system.img$list"
	# (nobody starts them again behind the test's back)
	r 'printf "activation {\n auto_activation_volume_list = []\n}\n" > /etc/lvm/lvmlocal.conf; mkdir -p /run/udev/rules.d; for f in /usr/lib/udev/rules.d/*md-raid-assembly.rules; do ln -s /dev/null "/run/udev/rules.d/${f##*/}"; done; udevadm control --reload' </dev/null
	looked "a thin pool on volumes and an array that misses a disk" "" <<'M'
pvcreate -q /dev/vdb; vgcreate -q g /dev/vdb
lvcreate -y -q --type thin-pool -L 100M -n pool g; lvcreate -q -V 200M -T g/pool -n t; mkfs.ext4 -q /dev/g/t; vgchange -q -an g
mdadm --create /dev/md0 --run -l5 -n3 -e1.2 --bitmap=none --assume-clean /dev/vdc /dev/vdd /dev/vde
mkfs.ext4 -q /dev/md0; udevadm settle; mdadm --stop /dev/md0
mdadm --zero-superblock /dev/vde
M
	signalled mdadm
	signalled pvs
	looked "a thin pool on a RAID1 volume" "the volume g/t" <<'M'
pvcreate -q /dev/vdb /dev/vdc; vgcreate -q g /dev/vdb /dev/vdc
lvcreate -y -q --type raid1 -m1 -L 100M -n pool g; lvconvert -y --type thin-pool g/pool
lvcreate -q -V 200M -T g/pool -n t; mkfs.ext4 -q /dev/g/t; vgchange -q -an g
M
	looked "a thin pool behind a cache" "the volume g/t" <<'M'
pvcreate -q /dev/vdb /dev/vdc; vgcreate -q g /dev/vdb /dev/vdc
lvcreate -y -q -L 200M -n pool g /dev/vdb; lvcreate -y -q -L 64M -n fast g /dev/vdc
lvconvert -y --type cache --cachemode writeback --cachevol g/fast g/pool; lvconvert -y --type thin-pool g/pool
lvcreate -q -V 200M -T g/pool -n t; mkfs.ext4 -q /dev/g/t; vgchange -q -an g
M
	looked "a RAID5 with a log of its parity" "the RAID array on /dev/vdb, /dev/vdc and /dev/vdd" <<'M'
mdadm --create /dev/md0 --run -l5 -n3 -e1.2 --consistency-policy=ppl --assume-clean /dev/vdb /dev/vdc /dev/vdd
mkfs.ext4 -q /dev/md0; udevadm settle; mdadm --stop /dev/md0
M
	install new '.talos.erase_others = true' --dry-run
	ok "no refusal where its disks are erased (the status is $rc), and it stays closed" same "$rc:$(sums)" "0:$before" || true
	# (as udev leaves it at a start of the rescue system)
	looked "a RAID5 with a journal, one disk missing, put together and not started" "the RAID array on /dev/vdb, /dev/vdc and /dev/vde" <<'M'
mdadm --create /dev/md0 --run -l5 -n3 -e1.2 --write-journal /dev/vde --assume-clean /dev/vdb /dev/vdc /dev/vdd
mkfs.ext4 -q /dev/md0; udevadm settle; mdadm --stop /dev/md0
mdadm --zero-superblock /dev/vdd; for d in b c e; do mdadm -I /dev/vd$d; done
[ "$(cat /sys/class/block/md*/md/array_state)" = inactive ]
M
	looked "a RAID5 that was not clean and misses a disk" "the RAID array on /dev/vdb and /dev/vdc" <<'M'
echo 1000 > /proc/sys/dev/raid/speed_limit_max; echo 500 > /proc/sys/dev/raid/speed_limit_min
mdadm --create /dev/md0 --run --force -l5 -n3 -e1.2 --bitmap=none /dev/vdb /dev/vdc /dev/vdd; sleep 1
[ "$(cat /sys/class/block/md0/md/sync_action)" = resync ]
mdadm --stop /dev/md0; mdadm --zero-superblock /dev/vdd
M
	looked "a RAID0 of a firmware (DDF)" "the RAID array on /dev/vdb and /dev/vdc" <<'M'
mdadm --create /dev/md/ddf0 --run -e ddf -l container -n2 /dev/vdb /dev/vdc
mdadm --create /dev/md/vol --run -l0 -n2 -z 200M /dev/md/ddf0; mkfs.ext4 -q /dev/md/vol; udevadm settle; sync; sleep 2
mdadm --stop /dev/md/vol; mdadm --stop /dev/md/ddf0
M
	# (without its devices, as a machine that went down leaves it)
	looked "a volume that pvmove was moving" "the volume g/d" <<'M'
pvcreate -q /dev/vdb /dev/vdc; vgcreate -q g /dev/vdb /dev/vdc
lvcreate -y -q -L 200M -n d g /dev/vdb; mkfs.ext4 -q /dev/g/d
modprobe dm_mirror; echo 1 > /sys/module/dm_mirror/parameters/raid1_resync_throttle
pvmove -b -n d /dev/vdb /dev/vdc; sleep 1
pkill 'pvmove|lvmpolld|lvpoll' || true; dmsetup remove -f g-d; dmsetup remove -f g-pvmove0
[ "$(lvs --noheadings -o lv_attr g/d | cut -c 3-5)" = -wI ]
M
	freed /dev/vdb <<'M'
sgdisk -n 1:0:+50M -c 1:META -n 2:0:0 -c 2:STATE /dev/vdb; dd if=/dev/zero of=/dev/vdb bs=1M count=1 conv=fsync; blockdev --rereadpt /dev/vdb; udevadm settle
pvcreate -q -y /dev/vdb; vgcreate -q g /dev/vdb; lvcreate -y -q -L 200M -n v g; mkfs.ext4 -q /dev/g/v; mount /dev/g/v /mnt; echo kept > /mnt/file; umount /mnt
M
	freed /dev/md0 <<'M'
mdadm --create /dev/md0 --run -l1 -n2 -e1.2 --assume-clean /dev/vdb /dev/vdc
sgdisk -n 1:0:+50M -c 1:META -n 2:0:0 -c 2:STATE /dev/md0; dd if=/dev/zero of=/dev/md0 bs=1M count=1 conv=fsync; blockdev --rereadpt /dev/md0; udevadm settle
pvcreate -q -y /dev/md0; vgcreate -q g /dev/md0; lvcreate -y -q -L 200M -n v g; mkfs.ext4 -q /dev/g/v; mount /dev/g/v /mnt; echo kept > /mnt/file; umount /mnt
vgchange -q -an g; mdadm --stop /dev/md0
M
	# (a file system as large as the volume takes the end of it: mke2fs
	# zeroes the last 64 KiB)
	freed /dev/g/v <<'M'
pvcreate -q /dev/vdb; vgcreate -q g /dev/vdb; lvcreate -y -q -L 200M -n v g
sgdisk -n 1:0:+50M -c 1:META -n 2:0:0 -c 2:STATE /dev/g/v; mkfs.ext4 -q -F -E nodiscard /dev/g/v 150M; mount /dev/g/v /mnt; echo kept > /mnt/file; umount /mnt
printf x | dd of=/dev/g/v bs=512 seek=1 conv=notrunc,fsync; vgchange -q -an g
M
	rescue_off
}

case_refused() {
	local blank
	disk system
	rescue "$WORK/system.img"; blank="$(sum /dev/vda)"
	config wrong-key controlplane web-01 <<'DOC'
---
apiVersion: v1alpha1
kind: LinkConfig
name: PLANTED-NAME-1
addres: PLANTED-ADDRESS-1
DOC
	config good controlplane web-01 < /dev/null
	install wrong-key .
	refused /dev/vda 'unknown keys: addres' "$blank"
	ok "no value of the file is in it" same "$(grep -c PLANTED <<< "$out" || true)" 0 || true
	clean wrong-key
	install good '.storage |= sub("near"; "wrong-image")'
	refused /dev/vda 'does not have the checksum of the manifest' "$blank"
	install good '.storage |= sub("near"; "wrong-talosctl")'
	refused /dev/vda 'talosctl from ' "$blank"
	clean good
	rescue_off
}

# faults [writes]: a command of the rescue system fails, changes something
# or never ends as it should. Each command that install.sh calls after
# "writing begins" is counted (writes: each that may change a disk), and at
# the one with the number in /run/at
#   TERM    the installer gets the signal while the command runs
#   KILL    the installer and all it started are killed 0.3 s after the
#           command began: in the middle of the image, and right after each
#           of the short ones
# and with these, whatever the number:
#   SPOIL   a byte of the configuration changes once STATE is on the disk
#   SPOIL2  the same once the partition table is there
faults() {
	r "echo ${1:-all} > /run/counted"' && mkdir -p /run/wrap && cat > /run/wrap/fault && chmod 755 /run/wrap/fault && cd /run/wrap && for c in wipefs sgdisk dd blockdev partx mount umount sync cmp zstd mdadm chmod; do ln -sf fault $c; done' <<'FAULT'
#!/bin/bash
c="${0##*/}"; real="$(PATH="${PATH#/run/wrap:}" command -v "$c")"
grep -q '^==> writing begins$' /run/out || exec "$real" "$@"
case "$c $*" in "chmod a-w "*) ;; "chmod "*) exec "$real" "$@" ;; esac
case "$(cat /run/counted) $c $*" in
"all "*|"writes dd "*of=/dev/[mnsv][dv]*|"writes dd "*/efi/loader/*) ;;
"writes dd "*|"writes blockdev "*|"writes partx "*|"writes cmp "*|"writes sgdisk -"[pv]" "*|"writes mdadm --examine"*|"writes mdadm --wait-clean "*) exec "$real" "$@" ;;
esac
exec 9>/run/steps.lock; flock 9; n=$(($(cat /run/n) + 1)); echo $n > /run/n; echo "$n $c $*" >> /run/steps; flock -u 9; exec 9>&-
how="$(cat /run/how)"
spoil() { local at; at="$(dd if=/dev/vda bs=1M count=100 skip="$1" iflag=skip_bytes status=none | grep -abo -m 1 'version: v1alpha1' | head -n 1 | cut -d: -f1)"; printf X | dd of=/dev/vda bs=1 seek=$(($1 + at)) conv=notrunc,fsync status=none; blockdev --flushbufs /dev/vda; }
PATH="${PATH#/run/wrap:}"
case "$how $c $*" in
"SPOIL dd "*/state.img*of=/dev/vda*) "$real" "$@"; for x in "$@"; do case "$x" in seek=*) spoil "${x#seek=}" ;; esac; done; exit 0 ;;
"SPOIL2 mount "*norecovery*) spoil $(($(cat /sys/class/block/vda/vda5/start) * 512)) ;;
esac
[ "$n" = "$(cat /run/at)" ] || exec "$real" "$@"
case "$how" in
TERM) kill -TERM "$(cat /run/pid)" ;;
KILL) "$real" "$@" <&0 & sleep 0.3; kill -KILL -- "-$(cat /run/pid)" ;;
esac
exec "$real" "$@"
FAULT
}
# broken CFG HOW N [FILTER [ARGUMENTS]]: an installation with that fault, in
# a group of its own
broken() {
	spec "$1" "${4:-.}" | r 'umask 077; cat > /tmp/ump-install.json'
	rc=0
	out="$(r "echo $2 > /run/how; echo $3 > /run/at; echo 0 > /run/n; : > /run/steps; : > /run/out; install -d -m 700 /run/ump-install
		PATH=/run/wrap:\$PATH setsid bash -c 'echo \$\$ > /run/pid; exec bash /tmp/ump-install.sh --spec /tmp/ump-install.json --record /run/ump-install/record ${5:-}' > /run/out 2>&1 < /dev/null; rc=\$?
		sleep 0.2; cat /run/out; exit \$rc" </dev/null 2>/dev/null)" || rc=$?
	printf '%s %s:\n%s\n' "$2" "$3" "$out" >> "$WORK/run/rescue/install.txt"
}
# tables: whether the first and the last MiB of the disk hold anything
# (the last one may after a wipe: sgdisk clears the header of Talos's
# second table, but looks for its entries where other tables have them)
tables() { r 'blockdev --flushbufs /dev/vda; s=$(blockdev --getsize64 /dev/vda); for at in 0 $((s - 1048576)); do if dd if=/dev/vda bs=1M count=1 skip=$at iflag=skip_bytes,direct status=none | cmp -s -n 1048576 - /dev/zero; then echo no; else echo yes; fi; done | paste -sd/ -' </dev/null; }
# started CFG SECONDS: what each firmware makes of the disk as it is now,
# while the rescue system goes on
started() {
	local f
	for f in uefi bios; do rm -rf "$WORK/run/try-$f"; start "try-$f" "$f" 2560 "$WORK/system.img:boot:asis"; done
	for f in uefi bios; do ask "try-$f" "$1" "$2" > "$WORK/run/try-$f/what" & asks[${#asks[@]}]=$!; done
	wait "${asks[@]}"; asks=()
	for f in uefi bios; do stop "try-$f"; done
	echo "$(cat "$WORK/run/try-uefi/what")/$(cat "$WORK/run/try-bios/what")"
}
asks=()

case_spoilt() {
	local how
	disk system
	config new controlplane web-01 < /dev/null
	rescue "$WORK/system.img"; faults
	for how in SPOIL SPOIL2; do
		broken new "$how" 0
		printf '%s\n' "$out" | grep '^install.sh' | sed 's/^/    /'
		ok "status 1 (it is $rc)" same "$rc" 1 || true
		ok "the reason: the configuration does not read back the same" grep -q '^install.sh: the machine configuration does not read back the same from /dev/vda' <<< "$out" || true
		ok "neither partition table is there" same "$(tables)" no/no || true
		ok "neither firmware starts anything" same "$(started new 60)" nothing/nothing || true
		clean new
	done
	rescue_off
}

# each_step HOW: an older Talos on the disk again (from the storage: on a
# disk of its own it would be a reason to refuse), the fault at one command
# after the other, and what then starts. It has not run yet: its first
# start takes the other firmware's boot loader away
each_step() {
	local how="$1" n steps wiped got t say at want
	local -i good
	disk system
	config old controlplane old-01 < /dev/null
	config new controlplane web-01 < /dev/null
	rescue "$WORK/system.img"
	install old .; done_well || { rescue_off; return 0; }
	# (its STATE ends before these 4.5 GB do)
	r 'dd if=/dev/vda bs=4M count=1100 status=none | zstd -1 -c' </dev/null > "$WORK/storage/files/old.zst"
	r 'dd if=/dev/vda bs=1M count=1 status=none' </dev/null > "$WORK/storage/files/old.table"
	faults
	at="http://10.0.2.2:$HTTP/files"
	again() { r "blkdiscard -f /dev/vda && curl -fsS $at/old.zst | zstd -dc | dd of=/dev/vda bs=4M iflag=fullblock conv=sparse,notrunc && sgdisk -e /dev/vda && sync && { blockdev --rereadpt /dev/vda || partx -u /dev/vda; } && udevadm settle" </dev/null >/dev/null 2>&1; }
	again || { ok "the older Talos is on the disk again" false || true; rescue_off; return 0; }
	got="$(started old 60)"; ok "before the installation the older Talos starts with either firmware: $got" same "$got" ours/ours || true
	broken new NONE 0
	ok "without a fault: installed" same "$rc" 0 || { printf '%s\n' "$out" | tail -n 5; rescue_off; return 0; }
	steps="$(r 'cat /run/n' </dev/null)"; r 'cat /run/steps' </dev/null > "$WORK/run/rescue/steps-$how.txt"
	# (from the image on, nothing of what was there before is left)
	wiped="$(awk '$2 == "zstd" {print $1; exit}' "$WORK/run/rescue/steps-$how.txt")"
	got="$(started new 60)"; ok "and it starts with either firmware: $got" same "$got" ours/ours || true
	for ((n = 1; n <= steps; n++)); do
		if [ "$n" -le "$((wiped + 1))" ]; then again || true; else r "sgdisk --zap-all /dev/vda; curl -fsS $at/old.table | dd of=/dev/vda bs=1M count=1 iflag=fullblock conv=notrunc; sgdisk -e /dev/vda; blockdev --rereadpt /dev/vda; udevadm settle; true" </dev/null >/dev/null 2>&1; fi
		broken new "$how" "$n"
		say="$(r "awk '\$1 == $n {\$1 = \"\"; print}' /run/steps" </dev/null | cut -c1-90)"
		t="$(tables)"; got="$(started new 60)"
		if [ "$how" = TERM ]; then
			# (the last ones clear up after an installation that is done)
			if grep -q '^==> installed: ' <<< "$out"; then want="0 yes/yes ours/ours"; else want="1 no/no nothing/nothing"; fi
			ok "$n$say: status $rc, tables $t, starts $got" same "$rc $t $got" "$want" || printf '%s\n' "$out" | tail -n 5
			r '[ ! -e /tmp/ump-install.json ] && [ ! -e /run/ump-talos ]' </dev/null || { echo "    FAILED: something is left of it"; bad=$((bad + 1)); }
		else
			# nothing, or a Talos that has its configuration: the older one
			# (another) until it is wiped, the new one (ours) after that. An
			# open one never. (silent: a boot loader that finds nothing more)
			good=1
			for want in "${got%/*}" "${got#*/}"; do case "$want:$((n < wiped))" in nothing:?|another:1|silent:1|ours:0) ;; *) good=0 ;; esac; done
			ok "$n$say: tables $t, starts $got" [ "$good" = 1 ] || true
		fi
	done
	broken new NONE 0; ok "and once more without a fault: installed" same "$rc" 0 || true
	clean new
	rescue_off
}
case_term() { each_step TERM; }
case_kill() { each_step KILL; }


# --- two equal disks as a mirror ------------------------------------------

# two A B [FILTER]: the filter for the specification of a mirror
two() { echo ".disks = [\"$1\", \"$2\"] | .talos.mirror = true${3:+ | $3}"; }
# made COMMANDS: what a case needs in the rescue system; what they say is in
# the machine's made.txt
made() { { echo "== $1"; r "$1" </dev/null; echo "== status $?"; } >> "$WORK/run/rescue/made.txt" 2>&1 || true; }
# device SERIAL: the disk with this serial number, in the rescue system
device() { r "lsblk -dnr -o PATH,SERIAL | awk '\$2 == \"$1\" {print \$1}'" </dev/null; }
# halves FILE FILE WHAT: on this machine, what the two disks of a mirror
# hold: the same tables, and the same bytes in each partition (all), or in
# those that the installer writes (new: in the others old data stays, and
# is not the same on both). The two EFI partitions go to $WORK/efi-1 and -2
cat > "$WORK/halves.py" <<'PY'
import struct, sys
a, b, what, out = sys.argv[1:5]
f = [open(x, 'rb') for x in (a, b)]
def at(i, o, n):
    f[i].seek(o)
    return f[i].read(n)
def table(i, o):
    h = at(i, o, 512)
    if h[:8] != b'EFI PART':
        return None
    entries, count, size = struct.unpack_from('<QII', h, 72)
    return h[56:72], struct.unpack_from('<Q', h, 32)[0], at(i, entries * 512, count * size), size
first = [table(i, 512) for i in (0, 1)]
bad = []
if not first[0] or first[0] != first[1]:
    sys.exit('the first tables differ, or one is missing')
second = [table(i, first[0][1] * 512) for i in (0, 1)]
if not second[0] or second[0] != second[1] or second[0][2] != first[0][2]:
    bad.append('the second tables differ')
_, last, entries, size = first[0]
seen = []
for n in range(0, len(entries), size):
    e = entries[n:n + size]
    if e[:16] == bytes(16):
        continue
    begin, end = struct.unpack_from('<QQ', e, 32)
    name = e[56:128].decode('utf-16le').rstrip('\0')
    if what == 'new' and name == 'EPHEMERAL':
        continue
    if name == 'EFI':
        for i in (0, 1):
            open('%s-%d' % (out, i + 1), 'wb').write(at(i, begin * 512, (end + 1 - begin) * 512))
    differ, M = [], 1 << 20
    for o in range(begin * 512, (end + 1) * 512, M):
        length = min(M, (end + 1) * 512 - o)
        x, y = at(0, o, length), at(1, o, length)
        if x != y:
            differ += [o + k - begin * 512 for k in range(0, length, 512) if x[k:k + 512] != y[k:k + 512]]
    seen.append(name)
    if differ:
        bad.append('%s differs in %d sectors, from byte %d to %d' % (name, len(differ), differ[0], differ[-1] + 512))
if bad:
    sys.exit('; '.join(bad))
print(' '.join(seen))
PY
halves() {
	local said rc=0 i
	said="$(python3 -I "$WORK/halves.py" "$1" "$2" "$3" "$WORK/efi" 2>&1)" || rc=$?
	ok "the two halves are the same: $said" same "$rc" 0 || true
	for i in 1 2; do ok "fsck.fat finds no fault in the EFI partition of half $i" fsck.fat -n "$WORK/efi-$i" || { fsck.fat -n "$WORK/efi-$i" | tail -n 5; }; done
}
# marks DISK...: what each of them has, in the rescue system: T, something in
# its first MiB; S, the superblock of an array; - in the place of what is
# not there
marks() {
	r "for d in $*; do blockdev --flushbufs \$d; t=T; ! dd if=\$d bs=1M count=1 iflag=direct status=none | cmp -s -n 1048576 - /dev/zero || t=-; s=S; mdadm --examine \$d 2>/dev/null | grep 'Raid Level' >/dev/null || s=-; echo \$t\$s; done | paste -sd' ' -" </dev/null
}
# mirrored A B CFG: the two disks right after an installation, each by
# itself, in the rescue system
mirrored() {
	local d said
	ok "both have a table and a superblock, and no array runs" same "$(marks "$1" "$2") $(r 'grep -c ^md /proc/mdstat; true' </dev/null)" "TS TS 0" || true
	said="$(r "for d in $1 $2; do mdadm --examine \$d | awk '\$1 == \"Array\" && \$2 == \"UUID\" {gsub(/:/, \"\", \$4); u = \$4} \$1 == \"State\" {s = \$3} \$1 == \"Events\" {e = \$3} \$1 == \"Array\" && \$2 == \"State\" {a = \$4} \$1 == \"Name\" {n = \$3} \$1 == \"Version\" {v = \$3} END {print v, n, s, e, a, u}'; done | sort -u" </dev/null)"
	ok "the superblocks agree: $said" same "$said" "$(awk '{print $1, "talos:boot clean", $4, "AA"}' <<< "$said") $(r 'sed -n s/^talos_mirror=//p /run/ump-install/record/install' </dev/null)" || true
	ok "the field that Talos 1.14 refuses is 0 in both" same "$(r "for d in $1 $2; do dd if=\$d bs=512 count=1 skip=\$(((\$(blockdev --getsz \$d) - 16) / 8 * 8)) status=none | od -An -tu4 -j224 -N4; done | tr -d ' \n'" </dev/null)" 00 || true
	ok "the record: $(r 'grep -E "^(disks|boot_disk|talos_mirror)=" /run/ump-install/record/install | paste -sd" " -' </dev/null)" same "$(r 'sed -n s/^disks=//p /run/ump-install/record/install' </dev/null)" "$1,$2" || true
	for d in "$1" "$2"; do
		ok "$d: the partitions $(r "lsblk -nr -o PARTLABEL $d | paste -sd' ' - | tr -s ' '" </dev/null)" same "$(r "lsblk -nr -o PARTLABEL $d | grep -xE 'EFI|META|STATE|EPHEMERAL' | paste -sd' ' -" </dev/null)" 'EFI META STATE' || true
		config_on "$d" "$3"
		said="$(r "mkdir -p /run/e; mount -t vfat -o ro \$(lsblk -nr -o PATH,PARTLABEL $d | awk '\$2 == \"EFI\" {print \$1}') /run/e; cd /run/e/loader; stat -c '%n %s %A' random-seed boot-secret-mixin; tr -d '\\000' < random-seed | wc -c; cd /; umount /run/e; rmdir /run/e" </dev/null | paste -sd' ' -)"
		ok "$d: the two files of the boot loader: $said" same "$(sed -E 's/-r(-x|--)r(-x|--)r(-x|--)/ro/g' <<< "$said")" 'random-seed 32 ro boot-secret-mixin 32 ro 0' || true
	done
}
# started_two CFG SECONDS: what starts from m-1 and m-2 as they are now,
# while the rescue system goes on: four machines, each with both disks, for
# each firmware the first disk first, and then the second. With BIOS the
# file packets gets what the machine sends to the network (UEFI sends by
# itself, and says when it finds nothing)
started_two() {
	local f i t said=""
	local -a try=()
	for f in uefi bios; do for i in 1 2; do
		t="try-$f-$i"; try+=("$t"); rm -rf "$WORK/run/$t"
		start "$t" "$f" 2560 "$WORK/m-$i.img:boot:asis:serial=ump-test-$((i - 1)),$WORK/m-$((3 - i)).img:asis:serial=ump-test-$((2 - i))" \
			$([ "$f" = uefi ] || echo "-object filter-dump,id=f0,netdev=n0,queue=rx,file=$WORK/run/$t/packets")
	done; done
	for t in "${try[@]}"; do ask "$t" "$1" "$2" > "$WORK/run/$t/what" & asks[${#asks[@]}]=$!; done
	wait "${asks[@]}"; asks=()
	for t in "${try[@]}"; do stop "$t"; said="$said${said:+/}$(cat "$WORK/run/$t/what")"; done
	echo "$said"
}

# both NAME CFG PATTERN [SECONDS]: /proc/mdstat of a Talos that runs
both() { ok "/proc/mdstat has $3" soon "${4:-60}" says "$1" "$2" "$3" read /proc/mdstat || { ctl "$1" "$2" read /proc/mdstat 2>&1 | sed 's/^/    /'; true; }; }
has_etcd() { ok "etcd has its member" soon 240 says "$1" "$2" ':2380' etcd members || true; }
# whole_mirror FIRMWARE BUS
whole_mirror() {
	local name="mirror-$1" a b i t0 other schematic to="$VERSION"
	local BOOT_MEM=$((BOOT_MEM < 4096 ? 4096 : BOOT_MEM)) VERSION="$VERSION"
	local d1="$WORK/$name-1.img" d2="$WORK/$name-2.img" d3="$WORK/$name-3.img"
	case "$VERSION" in 1.14.*) to=1.15.0 ;; esac
	disk "$name-1"; disk "$name-2"; disk "$name-3"; truncate -s "-40M" "$d3"; disk other 2
	config "$name" controlplane web-01 < /dev/null
	rescue "$d1:$2,$d2:$2,$WORK/other.img" "$1"
	a="$(device ump-test-0)"; b="$(device ump-test-1)"
	data "$(device ump-test-2)" 1; other="$(sum "$(device ump-test-2)")"
	t0="$(now)"; install "$name" "$(two "$a" "$b" '.storage |= sub("near"; "real")')"
	done_well || { rescue_off; return 0; }
	echo "    it took $(($(now) - t0)) s"
	mirrored "$a" "$b" "$name"; clean "$name"
	ok "the other disk is as it was" same "$(sum "$(device ump-test-2)")" "$other" || true
	rescue_off
	halves "$d1" "$d2" all

	echo "  the first start"
	start "$name" "$1" "$BOOT_MEM" "$d1:$2:boot,$d2:$2"
	talos "$name" "$name" web-01 10.0.2.15/32 || { stop "$name"; return 0; }
	both "$name" "$name" '\[2/2\] \[UU\]'
	ok "a cluster begins" soon 120 ctl "$name" "$name" bootstrap || true
	has_etcd "$name" "$name"
	talos_off "$name" "$name"; halves "$d1" "$d2" all

	for i in 1 2; do
		echo "  half $i alone, as a copy"
		rm -rf "$WORK/run/$name-half-$i"
		start "$name-half-$i" "$1" "$BOOT_MEM" "$([ "$i" = 1 ] && echo "$d1" || echo "$d2"):$2:boot:asis:serial=ump-test-$((i - 1))"
		if talos "$name-half-$i" "$name" web-01 10.0.2.15/32; then both "$name-half-$i" "$name" '\[2/1\] \[(U_|_U)\]'; has_etcd "$name-half-$i" "$name"; fi
		stop "$name-half-$i"
	done

	# (in any case another image: one that also writes to the serial console)
	echo "  an upgrade to $to"
	schematic="$(printf 'customization:\n  extraKernelArgs:\n    - console=ttyS0\n' | curl -fsS --retry 5 -X POST --data-binary @- https://factory.talos.dev/schematics | jq -r .id)"
	start "$name" "$1" "$BOOT_MEM" "$d1:$2:boot,$d2:$2"
	talos "$name" "$name" web-01 10.0.2.15/32 || { stop "$name"; return 0; }
	has_etcd "$name" "$name"
	t0="$(now)"
	ok "talosctl upgrade" env HOME="$WORK" timeout 900 "$talosctl" --talosconfig "$WORK/cfg/$name/talosconfig" -n 127.0.0.1 -e "127.0.0.1:$(cat "$WORK/run/$name/api")" upgrade --image "factory.talos.dev/metal-installer/$schematic:v$to" --drain=false --progress plain || true
	echo "    it took $(($(now) - t0)) s"
	VERSION="$to"; talos "$name" "$name" web-01 10.0.2.15/32 || { stop "$name"; return 0; }
	ok "with the new image" soon 30 says "$name" "$name" 'console=ttyS0' read /proc/cmdline || true
	both "$name" "$name" '\[2/2\] \[UU\]'; has_etcd "$name" "$name"
	talos_off "$name" "$name"; halves "$d1" "$d2" all

	echo "  disk 1 is lost, a new one of $(stat -c %s "$d3" 2>/dev/null || stat -f %z "$d3") bytes comes"
	start "$name" "$1" "$BOOT_MEM" "$d2:$2:boot:serial=ump-test-1,$d3:$2:serial=ump-test-3"
	talos "$name" "$name" web-01 10.0.2.15/32 || { stop "$name"; return 0; }
	both "$name" "$name" '\[2/1\] \[(U_|_U)\]'
	# (the document as the installer wrote it, with the new disk's link in the
	# place of the old one's)
	array_document "$name" ump-test-0 ump-test-3 > "$WORK/cfg/$name/patch.yaml"
	cp "$WORK/cfg/$name/patch.yaml" "$WORK/run/$name/patch.txt"
	ok "the new disk's link in the document" ctl "$name" "$name" patch mc -p "@$WORK/cfg/$name/patch.yaml" || true
	t0="$(now)"; both "$name" "$name" '\[2/2\] \[UU\]' 300; echo "    after $(($(now) - t0)) s"
	mkdir -p "$WORK/cfg/$name-back"; cp "$WORK/cfg/$name"/* "$WORK/cfg/$name-back/"
	ctl "$name" "$name" get mc v1alpha1 -o jsonpath='{.spec}' > "$WORK/cfg/$name-back/config.yaml" 2>/dev/null || true
	array_document "$name" none none > "$WORK/run/$name/document.txt"
	talos_off "$name" "$name"; halves "$d2" "$d3" all
	echo "  the new disk alone, as a copy"
	rm -rf "$WORK/run/$name-new"
	start "$name-new" "$1" "$BOOT_MEM" "$d3:$2:boot:asis:serial=ump-test-3"
	if talos "$name-new" "$name" web-01 10.0.2.15/32; then both "$name-new" "$name" '\[2/1\] \[(U_|_U)\]'; has_etcd "$name-new" "$name"; fi
	stop "$name-new"

	echo "  the configuration that was fetched from the server"
	rescue "$d2:$2:serial=ump-test-1,$d3:$2:serial=ump-test-3" "$1"
	a="$(device ump-test-3)"; b="$(device ump-test-1)"
	install "$name-back" "$(two "$a" "$b" '.talos.network = "keep" | del(.talos.host_route)')" --dry-run
	ok "it has the document of this mirror: $(grep -E '^install.sh|^==> repair' <<< "$out" | head -n 1 | cut -c1-200)" same "$rc" 0 || true
	rescue_off
	rm -f "$d1" "$d2" "$d3"
}
# array_document CFG SERIAL SERIAL: the RAIDArrayConfig that Talos has, with the
# second serial number in the place of the first
array_document() {
	ctl "$1" "$1" get mc v1alpha1 -o jsonpath='{.spec}' 2>/dev/null | awk '/^---/ {if (on) exit; text = ""; next} {text = text $0 "\n"} /^kind: RAIDArrayConfig/ {on = 1} END {if (on) printf "%s", text}' | sed "s/$2/$3/"
}
case_mirror_uefi() { whole_mirror uefi nvme; }
case_mirror_bios() { whole_mirror bios sata; }

# old_mirror CFG: a mirror of this configuration on m-1 and m-2, vda and vdb
# of the rescue system, which has not run yet, and a copy of it in the
# storage: what lies on both, and the end of each
old_mirror() {
	local d
	install "$1" "$(two /dev/vda /dev/vdb)"; done_well || return 1
	r 'dd if=/dev/vda bs=4M count=1100 status=none | zstd -1 -c' </dev/null > "$WORK/storage/files/$1.zst"
	for d in a b; do r "dd if=/dev/vd$d bs=1M skip=\$((\$(blockdev --getsize64 /dev/vd$d) / 1048576 - 65)) status=none" </dev/null > "$WORK/storage/files/$1.end-$d"; done
}
# newer_field CFG: a copy of its ends as Linux 6.19 and later write them:
# the byte 224 of the superblock says how large the blocks are, and the
# rescue system does not open the array
newer_field() {
	python3 -I - "$WORK/storage/files/$1.end-a" "$WORK/storage/files/$1.end-b" <<'PY'
import struct, sys
def checksum(b):
    size = 256 + struct.unpack_from('<I', b, 220)[0] * 2
    c = bytearray(b[:size])
    struct.pack_into('<I', c, 216, 0)
    s = sum(struct.unpack_from('<%dI' % (size // 4), c, 0))
    if size % 4 == 2:
        s += struct.unpack_from('<H', c, size - 2)[0]
    return ((s & 0xffffffff) + (s >> 32)) & 0xffffffff
for name in sys.argv[1:]:
    b = open(name, 'rb').read()
    at = len(b) - 8192
    head = bytearray(b[at:at + 4096])
    assert struct.unpack_from('<I', head, 0)[0] == 0xa92b4efc and checksum(head) == struct.unpack_from('<I', head, 216)[0]
    struct.pack_into('<I', head, 224, 512)
    struct.pack_into('<I', head, 216, checksum(head))
    open(name.replace('.end-', '.newer-'), 'wb').write(b[:at] + head + b[at + 4096:])
PY
}
# back CFG [end|newer]: that mirror is on the two disks again, and as a start
# of the rescue system leaves it: it runs, or it cannot
back() {
	local at="http://10.0.2.2:$HTTP/files"
	made "umount -R -l /run/ump-talos; losetup -D; udevadm settle; for i in 1 2 3; do mdadm --stop --scan; sleep 0.5; done
		put() { blkdiscard -f \$1; curl -fsS $at/$1.zst | zstd -dc | dd of=\$1 bs=4M iflag=fullblock conv=sparse,notrunc && curl -fsS $at/$1.${2:-end}-\$2 | dd of=\$1 bs=1M seek=\$((\$(blockdev --getsize64 \$1) / 1048576 - 65)) iflag=fullblock conv=notrunc; }
		put /dev/vda a & put /dev/vdb b & wait; sync; for d in a b; do blockdev --flushbufs /dev/vd\$d; blockdev --rereadpt /dev/vd\$d; done; udevadm settle
		[ -n \"\$(cat /proc/mdstat | grep ^md)\" ] || { mdadm -I /dev/vda; mdadm -I /dev/vdb; }; udevadm settle; true"
	[ "$(marks /dev/vda /dev/vdb)" = "TS TS" ] || { ok "the old mirror is on the disks again" false || true; return 1; }
}
# being_copied CFG: a copy of its ends, copied, for back: disk 1 is a new
# one, and the mirror is still being copied to it, past its configuration.
# So each disk has all of the old Talos, and disk 1 alone is no half that
# starts. As a newer Linux writes it, where this Talos opens that: the
# rescue system does not go on with the copy. (Else it does, slowly)
being_copied() {
	local d form=newer
	case "$VERSION" in 1.14.*) form=end ;; esac
	back "$1" || return 1
	made 'mdadm --stop --scan; mdadm --zero-superblock /dev/vda; blkdiscard -f /dev/vda; blockdev --rereadpt /dev/vda; udevadm settle; mdadm --stop --scan
		mdadm --assemble --run /dev/md/boot /dev/vdb; cd "/sys/block/$(basename "$(readlink -f /dev/md/boot)")/md"; echo 10000384 > sync_max; mdadm --manage /dev/md/boot --add /dev/vda
		for i in $(seq 120); do read -r a _ < sync_completed; [ "$a" = none ] || [ "$a" -lt 10000384 ] || break; sleep 1; done; cat sync_completed; cd /; mdadm --stop /dev/md/boot
		for x in min max; do echo 1 > /proc/sys/dev/raid/speed_limit_$x; done'
	ok "the old mirror is being copied to a new disk 1: $(r "mdadm --examine /dev/vda | grep 'Recovery Offset' | tr -s ' '" </dev/null)" same "$(r "mdadm --examine /dev/vda | awk '/Recovery Offset/ {print \$4}'" </dev/null) $(marks /dev/vda /dev/vdb)" "10000384 TS TS" || return 1
	for d in a b; do r "dd if=/dev/vd$d bs=1M skip=\$((\$(blockdev --getsize64 /dev/vd$d) / 1048576 - 65)) status=none" </dev/null > "$WORK/storage/files/copied.end-$d"; done
	newer_field copied
	for d in a b; do cp "$WORK/storage/files/copied.$form-$d" "$WORK/storage/files/$1.copied-$d"; done
}
running() { r "awk '/^md/ {print \$3, \$4}' /proc/mdstat 2>/dev/null | paste -sd' ' -" </dev/null; }

# over WHAT [FILTER]: an installation over what is on the two disks: both are
# halves, and Talos starts from each of them with either firmware. With a
# filter one disk is the target. (Where the other one is tried first, UEFI
# finds nothing on it and goes on to the next)
over() {
	local got t0
	echo "  over $1: $(marks /dev/vda /dev/vdb), running: $(running)"
	t0="$(now)"
	install new "${2:-$(two /dev/vda /dev/vdb)}"; done_well || return 0
	echo "    it took $(($(now) - t0)) s"
	if [ $# -gt 1 ]; then
		state_of /dev/vda new; ok "neither disk is half of a mirror any more, and the other one has nothing" same "$(marks /dev/vda /dev/vdb)" 'T- --' || true
	else
		mirrored /dev/vda /dev/vdb new; r sync </dev/null; halves "$WORK/m-1.img" "$WORK/m-2.img" new
	fi
	got="$(started_two new 150)"
	if [ $# -gt 1 ]; then ok "it starts from the first disk with either firmware, and nothing from the second: $got" same "$got" ours/ours/ours/nothing || true
	else ok "it starts, each disk first, with either firmware: $got" same "$got" ours/ours/ours/ours || true; fi
}
case_mirror_over() {
	local i
	disk m-1; disk m-2
	config old controlplane old-01 < /dev/null
	config new controlplane web-01 < /dev/null
	rescue "$WORK/m-1.img,$WORK/m-2.img"
	r 'for d in a b; do dd if=/dev/urandom of=/dev/vd$d bs=4M count=1200 conv=fsync status=none; dd if=/dev/urandom of=/dev/vd$d bs=1M count=100 seek=$(($(blockdev --getsize64 /dev/vd$d) / 1048576 - 100)) conv=fsync status=none; done' </dev/null
	over "random data"
	made 'mdadm --stop --scan; for d in a b; do blkdiscard -f /dev/vd$d; done'
	echo "  an old mirror"; old_mirror old || { rescue_off; return 0; }; newer_field old
	back old; over "an old mirror"
	back old newer; ok "a mirror as a newer Linux writes it does not run here" same "$(running)" '' || true
	over "a mirror that the rescue system does not open"
	back old; made 'mdadm --stop --scan; mdadm --zero-superblock /dev/vdb; blkdiscard -f /dev/vdb; blockdev --rereadpt /dev/vdb; udevadm settle; mdadm -I --run /dev/vda'
	over "half a mirror"
	back old; over "an old mirror, with one disk" '.talos.erase_others = true'
	back old newer; over "a mirror that the rescue system does not open, with one disk" '.talos.erase_others = true'
	back old; rescue_off
	for i in 1 2; do
		start "alone-$i" uefi "$BOOT_MEM" "$WORK/m-$i.img:boot:serial=ump-test-$((i - 1))"
		echo "  half $i of the old mirror runs alone"; talos "alone-$i" old old-01 10.0.2.15/32 || true
		talos_off "alone-$i" old
	done
	rescue "$WORK/m-1.img,$WORK/m-2.img"
	over "two halves that both ran alone"
	made 'mdadm --stop --scan; for d in a b; do blkdiscard -f /dev/vd$d; blockdev --rereadpt /dev/vd$d; done; udevadm settle'
	install old .; done_well || { rescue_off; return 0; }
	over "an older Talos on one disk"
	clean new
	rescue_off
}

case_mirror_refused() {
	local one two before
	disk m-1; disk m-2; disk m-3 $((DISK + 1)); disk m-4
	config new controlplane web-01 < /dev/null
	config old controlplane old-01 < /dev/null
	config document controlplane web-01 <<'DOC'
---
apiVersion: v1alpha1
kind: RAIDArrayConfig
name: data
level: raid1
metadata: "1.2"
provisioning:
  volumeSelector:
    match: disk.transport == 'nvme' && disk.size > 100u * GB
DOC
	mkdir -p "$WORK/storage/early/os/$OS/$ARCH"; jq '.version = "1.14.4"' "$WORK/storage/near/os/$OS/$ARCH/manifest.json" > "$WORK/storage/early/os/$OS/$ARCH/manifest.json"
	rescue "$WORK/m-1.img,$WORK/m-2.img,$WORK/m-3.img" uefi "$ADDRESS" -drive "file=$WORK/m-4.img,format=raw,if=none,id=bare,cache=unsafe" -device virtio-blk-pci,drive=bare
	one="$(sum /dev/vda)"
	install new "$(two /dev/vda /dev/vdc)"; refused /dev/vda 'a mirror takes two disks of one size (they may differ by 64 MiB)' "$one"
	install new "$(two /dev/vda /dev/vdd)"; refused /dev/vda '/dev/vdd has no path of its own below /dev/disk/by-id' "$one"
	install new "$(two /dev/vda /dev/disk/by-id/virtio-ump-test-0)"; refused /dev/vda 'are one disk (/dev/vda): name each disk once' "$one"
	install new '.disks = ["/dev/vda", "/dev/vdb"]'; refused /dev/vda 'Talos takes one disk, and the specification names 2' "$one"
	install document "$(two /dev/vda /dev/vdb)"; refused /dev/vda 'has a RAIDArrayConfig that is not the one of this mirror' "$one"
	install new "$(two /dev/vda /dev/vdb '.storage |= sub("near"; "early")')"; refused /dev/vda 'Talos 1.14.4 does not start from a mirror that has lost a disk' "$one"
	made 'sgdisk -n 1:0:+500M -n 2:0:+500M /dev/vdc; partx -u /dev/vdc; udevadm settle; mdadm --create /dev/md/boot --name=boot --homehost=web-01 --run -l1 -n2 -e1.2 --assume-clean /dev/vdc1 /dev/vdc2; mdadm --stop --scan; mdadm --examine --scan --verbose'
	install new "$(two /dev/vda /dev/vdb)"; refused /dev/vda 'a RAID array "boot" is on /dev/vdc, which is left alone' "$one"
	made 'mdadm --stop --scan; blkdiscard -f /dev/vdc; blockdev --rereadpt /dev/vdc; udevadm settle'
	# an old mirror with a shell in one of its directories
	install old "$(two /dev/vda /dev/vdb)"; done_well || { rescue_off; return 0; }
	made 'mdadm -I /dev/vda; mdadm -I /dev/vdb; udevadm settle; mkdir -p /run/look; mount -t xfs -o ro,norecovery $(lsblk -nr -o PATH,PARTLABEL,TYPE /dev/md127 | awk "\$2 == \"STATE\" {print \$1}") /run/look; cd /run/look; setsid sleep 3600 > /dev/null 2>&1 < /dev/null &'
	one="$(sum /dev/vda)"; two="$(sum /dev/vdb)"; before="$(running)"
	install new "$(two /dev/vda /dev/vdb)"; refused /dev/vda 'the array /dev/md127 is in use (a shell or a program in one of its directories?)' "$one"
	install new '.talos.erase_others = true'; refused /dev/vda 'the array /dev/md127 is in use (a shell or a program in one of its directories?)' "$one"
	ok "the other half is as it was, and the array still runs: $before" same "$(sum /dev/vdb) $(running)" "$two $before" || true
	# and with one in a directory of the second half alone, while no array runs:
	# the installer unmounts it, and no list shows any more who has the disk
	made 'pkill -x sleep; sleep 1; mdadm --stop --scan; blockdev --rereadpt /dev/vdb; udevadm settle; mount -t xfs -o ro,norecovery,nouuid $(lsblk -nr -o PATH,PARTLABEL /dev/vdb | awk "\$2 == \"STATE\" {print \$1}") /run/look; cd /run/look; setsid sleep 3600 > /dev/null 2>&1 < /dev/null &'
	one="$(sum /dev/vda)"; two="$(sum /dev/vdb)"
	ok "no array runs, and a program is in a directory of /dev/vdb" same "$(running)$(r 'readlink /proc/$(pgrep -x sleep)/cwd; findmnt -n -o SOURCE /run/look | cut -c1-8' </dev/null | paste -sd' ' -)" "/run/look /dev/vdb" || true
	install new "$(two /dev/vda /dev/vdb)"; refused /dev/vda '/dev/vdb is in use (a shell or a program in one of its directories?)' "$one"
	install new '.talos.erase_others = true'; refused /dev/vda '/dev/vdb is in use (a shell or a program in one of its directories?)' "$one"
	ok "the other half is as it was" same "$(sum /dev/vdb)" "$two" || true
	made 'pkill -x sleep; sleep 1'
	ok "the old mirror still starts, each disk first" same "$(started_two old 150)" ours/ours/ours/ours || true
	clean new
	rescue_off
}

# starts_away FILE: how many of the commands in it, from the first on, take
# away what starts an old Talos (old_talos_away of install.sh)
starts_away() { awk '!/^[0-9]+ dd if=\/dev\/zero of=\/dev\/[a-z0-9]+ bs=1M count=1 seek=/ {print $1 - 1; exit}' "$1"; }
# each_write HOW WHAT FILTER COPY: over the old mirror, the fault at one
# command that writes after the other; with one disk as the target up to the
# image, where nothing of the mirror is left
each_write() {
	local how="$1" what="$2" filter="$3" copy="$4" n steps wiped away got t say want mine good said=0
	echo "  $what"
	back old "$copy" || return 0
	broken new NONE 0 "$filter"
	ok "without a fault: installed" same "$rc" 0 || { printf '%s\n' "$out" | tail -n 5; return 0; }
	steps="$(r 'cat /run/n' </dev/null)"; r 'cat /run/steps' </dev/null > "$WORK/run/rescue/steps-$how-${what// /-}.txt"
	wiped="$(awk '$2 == "zstd" {print $1; exit}' "$WORK/run/rescue/steps-$how-${what// /-}.txt")"
	away="$(starts_away "$WORK/run/rescue/steps-$how-${what// /-}.txt")"
	[ "$what" = "the mirror" ] || steps="$wiped"
	echo "    $steps commands that write, the first $away take away what starts the old Talos, the image is number $wiped; of these $STEPS"
	for ((n = ${STEPS%/*}; n <= steps; n += ${STEPS#*/})); do
		back old "$copy" || continue
		broken new "$how" "$n" "$filter"
		say="$(r "awk '\$1 == $n {\$1 = \"\"; print}' /run/steps" </dev/null | cut -c1-100)"
		mine="$(marks /dev/vda /dev/vdb)"
		if [ "$how" = TERM ]; then
			# (the last one clears up after an installation that is done)
			if grep -q '^==> installed: ' <<< "$out"; then want="0 TS TS"; else want="1 -- --"; fi
			# (the rescue system's own root is on a loop device)
			t="$(r 'grep ^md /proc/mdstat; losetup -a | grep -v rootfs.squashfs; ls -d /tmp/ump-install.json /run/ump-talos 2>/dev/null; true' </dev/null)"
			ok "$n$say: status $rc, the disks have $mine${t:+, and there is still $t}" same "$rc $mine$t" "$want" || printf '%s\n' "$out" | tail -n 5
			continue
		fi
		got="$(started_two new 110)"
		# nothing, or a Talos that has its configuration: the older one
		# (another) until what starts it is gone from both disks, before
		# anything else of it is; the new one (ours) from the image on; and
		# never both superblocks with one table. (silent: a kernel runs, and may
		# be a Talos that waits)
		good=1; case "$mine" in "TS -S"|"-S TS") good=0 ;; esac
		for want in ${got//\// }; do
			case "$want:$((n < away))$((n < wiped))" in nothing:??|another:11|ours:?0) ;; *) good=0 ;; esac
			[ "$want" != open ] || said=$((said + 1))
		done
		ok "$n$say: the disks have $mine, starts $got" [ "$good" = 1 ] || true
	done
	[ "$how" = TERM ] || echo "    open to everybody: $said"
	# (a killed run left what it left: the next one goes over it)
	broken new NONE 0 "$filter"; ok "and once more over what the last one left: installed" same "$rc" 0 || { printf '%s\n' "$out" | tail -n 5; true; }
	got="$(started_two new 150)"
	ok "it starts: $got" same "$got" "$([ "$what" = "the mirror" ] && echo ours/ours/ours/ours || echo ours/ours/ours/nothing)" || true
}
# write_faults HOW: the old mirror, which is copied back before each command
write_faults() {
	local got
	disk m-1; disk m-2
	config old controlplane old-01 < /dev/null
	config new controlplane web-01 < /dev/null
	rescue "$WORK/m-1.img,$WORK/m-2.img"
	old_mirror old || { rescue_off; return 1; }; newer_field old; back old; faults writes
	got="$(started_two old 150)"; ok "before the installation the old mirror starts, each disk first: $got" same "$got" ours/ours/ours/ours || true
}
case_mirror_term() {
	write_faults TERM || return 0
	each_write TERM "the mirror" "$(two /dev/vda /dev/vdb)" end
	clean new; rescue_off
}
case_mirror_kill() {
	write_faults KILL || return 0
	each_write KILL "the mirror" "$(two /dev/vda /dev/vdb)" end
	each_write KILL "one disk" '.talos.erase_others = true' end
	each_write KILL "one disk over a mirror that does not run here" '.talos.erase_others = true' newer
	if being_copied old; then each_write KILL "one disk over a mirror that is being copied" '.talos.erase_others = true' copied; fi
	clean new; rescue_off
}

# --- another system over an old Talos ----------------------------------------

# debian DISKS [ERASED]: the filter that makes a specification of Debian of
# Talos's, checked, as ump asks for it. In the storage there is a manifest,
# and a file that is no image: the installation ends there, long after the
# disks were wiped
debian() {
	local d="$WORK/storage/near/os/debian-13/amd64" on
	mkdir -p "$d"; echo "no image" > "$d/rootfs.tar.zst"
	jq -n --arg sum "$(sha256 < "$d/rootfs.tar.zst")" '{family: "image", version: "test", kernel: "test", unpacked_mb: 800, files: {"rootfs.tar.zst": {sha256: $sum}}}' > "$d/manifest.json"
	on="$(r "cat /proc/sys/kernel/random/boot_id; for d in $1 ${2:-}; do lsblk -bdnr -o PATH,SIZE,SERIAL \$d; done" </dev/null | jq -Rnc '{boot_id: input, disks: [inputs | split(" ") | {path: .[0], size: (.[1] | tonumber), serial: .[2], wwid: ""}]}')"
	jq -nr --arg disks "$1" --arg erase "${2:-}" --arg key "$(cat "$WORK/key.pub")" --argjson on "$on" '
		def list: split(" ") | map(select(. != ""));
		[{os: "debian-13", profile: {name: "debian-13"}, disks: ($disks | list), erase: ($erase | list), table_guids: {}, expect: $on, firewall: {policy: "accept", allow: []},
			users: [{name: "ump", sudo: true, groups: ["adm"], shell: "/bin/bash", keys: [$key]}],
			layout: {name: "inline", parts: [{type: "slice", target: ["first"], size: "1M", filesystem: "bios"}, {type: "slice", target: ["first"], size: "512M", filesystem: "efi", mountpoint: "/boot/efi"},
				{type: "slice", target: ["first"], size: "1G", filesystem: "ext4", mountpoint: "/boot"}, {type: "slice", target: [".*"], size: "rest", filesystem: "lvm", vg: "vg0"},
				{type: "lvm", vg: "vg0", name: "root", size: "rest", filesystem: "ext4", mountpoint: "/"}]}}]
		| "del(.talos) + \(.[0])"'
}
# content FILE FILE: on this machine, what the two disks hold, as one word:
# where it is the same, the same starts. (Of their last 2 MiB, where the
# kernel counts what it did with an array, only the places of superblocks and
# of partition tables)
cat > "$WORK/content.py" <<'PY'
import hashlib, os, sys
M = 1 << 20
word = hashlib.sha256()
for name in sys.argv[1:]:
    f = os.open(name, os.O_RDONLY)
    end, o = os.fstat(f).st_size - 2 * M, 0
    while o < end:
        try:
            o = os.lseek(f, o, os.SEEK_DATA) // M * M
        except OSError:
            break
        b = os.pread(f, min(M, end - o), o) if o < end else b''
        if b.count(0) != len(b):
            word.update(b'%d ' % o + b)
        o += M
    b = os.pread(f, 2 * M, end)
    word.update(repr(([x for x in range(0, 2 * M, 4096) if b[x:x + 4] == b'\xfc\x4e\x2b\xa9'], [x for x in range(0, 2 * M, 512) if b[x:x + 8] == b'EFI PART'])).encode())
print(word.hexdigest())
PY
content() { r 'sync; for d in /dev/vda /dev/vdb; do blockdev --flushbufs $d; done' </dev/null; python3 -I "$WORK/content.py" "$1" "$2"; }

# emptied: what a run left mounted or running is stopped, and the two disks
# are empty
emptied() { made 'umount -R -l /mnt/target; vgchange -an; udevadm settle; for i in 1 2 3; do mdadm --stop --scan; sleep 0.5; done; for d in a b; do blkdiscard -f /dev/vd$d; blockdev --rereadpt /dev/vd$d; done; udevadm settle; mdadm --stop --scan'; }
# keep_disks NAME: a copy of what is on the two disks, for old_again: all
# that such an old Talos has, and the end of each disk
keep_disks() {
	local d
	made 'mdadm --stop --scan; udevadm settle'; marks /dev/vda /dev/vdb > "$WORK/storage/files/$1.marks"
	for d in a b; do
		r "dd if=/dev/vd$d bs=4M count=1700 status=none | zstd -1 -c" </dev/null > "$WORK/storage/files/$1-$d.zst"
		r "dd if=/dev/vd$d bs=1M skip=\$((\$(blockdev --getsize64 /dev/vd$d) / 1048576 - 65)) status=none" </dev/null > "$WORK/storage/files/$1-$d.end"
	done
}
# old_again WHAT: the old Talos is on the two disks again, and the kernel
# shows the partitions, also of a mirror that does not run
old_again() {
	local at="http://10.0.2.2:$HTTP/files"
	emptied
	case "$1" in
	mirror) back old || return 1 ;;
	copied) back old copied || return 1 ;;
	*)
		made "put() { curl -fsS $at/$1-\$2.zst | zstd -dc | dd of=\$1 bs=4M iflag=fullblock conv=sparse,notrunc && curl -fsS $at/$1-\$2.end | dd of=\$1 bs=1M seek=\$((\$(blockdev --getsize64 \$1) / 1048576 - 65)) iflag=fullblock conv=notrunc; }
			put /dev/vda a & put /dev/vdb b & wait; sync; for d in a b; do blockdev --flushbufs /dev/vd\$d; done"
		[ "$(marks /dev/vda /dev/vdb)" = "$(cat "$WORK/storage/files/$1.marks")" ] || { ok "the old Talos is on the disks again" false || true; return 1; }
		;;
	esac
	made 'for d in a b; do blockdev --rereadpt /dev/vd$d; done; udevadm settle; lsblk -o NAME,SIZE,TYPE,FSTYPE,PARTLABEL'
	r "$(case "$1" in mirror|parts) echo 'grep -q ^md /proc/mdstat' ;; *) echo '[ -e /sys/class/block/vda1 ] || grep -q ^md /proc/mdstat' ;; esac)" </dev/null || { ok "the rescue system shows the old Talos" false || true; return 1; }
}
# other_over WHAT TEXT DISKS ERASED STARTS: Debian over this old Talos, which
# starts as STARTS says; every state of the disks that is another one than
# before is started
other_over() {
	local what="$1" filter got steps="$WORK/run/rescue/steps-other-$1.txt" away new n say word want good seen="" t0
	t0="$(now)"; echo "  over $2"
	old_again "$what" || return 0
	filter="$(debian "$3" "$4")"
	echo "    running: $(running); shown: $(r 'ls /sys/class/block | grep ^vd | paste -sd" " -' </dev/null)"
	got="$(started_two old 150)"; ok "before the installation it starts, each disk first, with either firmware: $got" same "$got" "$5" || return 0
	broken old NONE 0 "$filter" --checked
	r 'cat /run/steps' </dev/null > "$steps"
	away="$(starts_away "$steps")"; new="$(awk '$2 == "sgdisk" && / -n / {print $1; exit}' "$steps")"
	ok "without a fault it ends at the image, status $rc; ${away:-0} commands take away what starts the old Talos, and the new partitions come with number ${new:-?}" [ "$rc:$((${away:-0} > 0)):$((${new:-0} > ${away:-0} + 2))" = 1:1:1 ] || { printf '%s\n' "$out" | tail -n 5; [ -n "$new" ] || return 0; }
	for n in $(seq 1 $((away + 2))) $((new - 2)) $((new - 1)); do
		old_again "$what" || continue
		broken old KILL "$n" "$filter" --checked
		say="$(r "awk '\$1 == $n {\$1 = \"\"; print}' /run/steps" </dev/null | cut -c1-100)"
		word="$(content "$WORK/m-1.img" "$WORK/m-2.img")"
		if grep -q "^$word " <<< "$seen"; then ok "$n$say: the disks are as after number $(awk -v w="$word" '$1 == w {print $2}' <<< "$seen")" [ -n "$say" ] || true; continue; fi
		seen="$seen$word $n"$'\n'
		got="$(started_two old 150)"
		# the old one with its configuration (ours) until what starts it is gone
		# from both disks, or nothing. (silent: a kernel runs, and may be a Talos
		# that waits)
		good=1; [ -n "$say" ] || good=0
		for want in ${got//\// }; do case "$want:$((n < away))" in nothing:?|ours:1) ;; *) good=0 ;; esac; done
		ok "$n$say: starts $got" [ "$good" = 1 ] || true
	done
	echo "    it took $(($(now) - t0)) s"
}
case_other_kill() {
	config old controlplane old-01 < /dev/null
	disk m-1; disk m-2
	rescue "$WORK/m-1.img,$WORK/m-2.img"
	old_mirror old || { rescue_off; return 0; }; faults writes
	other_over mirror "a mirror that runs" "/dev/vda /dev/vdb" "" ours/ours/ours/ours
	if being_copied old; then other_over copied "a mirror that is being copied to a new disk 1, with disk 2 erased" /dev/vda /dev/vdb ours/ours/ours/ours; fi
	emptied; install old .; done_well || { rescue_off; return 0; }; keep_disks one
	other_over one "one disk" /dev/vda "" ours/ours/ours/nothing
	rescue_off
	# an array of partitions, as somebody makes it by hand: each disk has an EFI
	# partition of its own, and the table of Talos begins the second one. (BIOS
	# finds no boot loader on such a disk)
	disk m-1 $((DISK + 3)); disk m-2 $((DISK + 3))
	rescue "$WORK/m-1.img,$WORK/m-2.img"; faults writes
	made "for i in a b; do sgdisk -n 1:1M:+2200M -t 1:ef00 -c 1:ESP-\$i -n 2:0:0 -t 2:fd00 -c 2:raid-\$i /dev/vd\$i; done; udevadm settle
		mdadm --create /dev/md/boot --name=boot --homehost=talos --level=1 --raid-devices=2 --metadata=1.0 --bitmap=internal --assume-clean --run /dev/vda2 /dev/vdb2
		curl -fsS http://10.0.2.2:$HTTP/files/one-a.zst | zstd -dc | dd of=/dev/md/boot bs=4M iflag=fullblock conv=fsync; sgdisk -e /dev/md/boot; blockdev --rereadpt /dev/md/boot; udevadm settle
		for d in /dev/vda1 /dev/vdb1; do dd if=\$(lsblk -nr -o PATH,PARTLABEL /dev/md/boot | awk '\$2 == \"EFI\" {print \$1}') of=\$d bs=4M conv=fsync; done"
	keep_disks parts
	other_over parts "an array of partitions beside an EFI partition on each disk" "/dev/vda /dev/vdb" "" ours/ours/nothing/nothing
	rescue_off
}

near_storage
echo "==> $OS $VERSION, $ARCH$([ "$emulated" = 0 ] || echo " (emulated)"), rescue system $(jq -r .version "$RESCUE/manifest.json" 2>/dev/null)"
failed=""
for c in "${cases[@]}"; do
	bad=0; t0="$(now)"
	echo "==> $c"
	"case_${c//-/_}"
	for f in "$WORK"/run/*/pid; do if [ -s "$f" ]; then stop "$(basename "$(dirname "$f")")"; fi; done
	[ "$bad" = 0 ] || failed="$failed $c"
	echo "==> $c: $([ "$bad" = 0 ] && echo ok || echo "$bad FAILED") ($(($(now) - t0)) s)"
done
[ -z "$failed" ] || { echo "==> failed:$failed"; exit 1; }
echo "==> ok"
