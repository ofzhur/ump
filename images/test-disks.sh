#!/usr/bin/env bash
# Run install/install.sh in QEMU on disks that erased an installation
# before the installer looked at them first, and check what becomes of
# every disk: where it refuses, each disk file is byte for byte what it was
# (sha256), and its exit status is 2; where it installs, the disks that the
# specification leaves alone are, and the new system starts. The machine is
# the UMP rescue system with two NVMe disks (a, b), two SCSI disks (c, d)
# and one more disk that has two paths (e), all of them new files; its
# network reaches the storage this script serves, and nothing else.
#
#   kept-md0        a new mirror on a and b, and an array named md0 on c and
#                   d, which is kept, and in use while this runs
#   two-paths       an installation on both paths of e
#   lvm-on-raid     a volume group on a mirror, installed twice, and once
#                   more in the same rescue system
#   no-mountpoint   a layout with a file system that has no mount point
#   no-image        a storage with a manifest and without the image
#   shared-group    an installation on c, where c and d hold one volume group
#   group-name      a new volume group with the name of one on d
#   copied-disk     the same, where d is a copy of c, which is erased
#   dead-disk       an installation on a, while d is there and cannot be read
#
# and with a decision about the disks, which the library makes and checks
# (pkg/install, TestDecisionInQEMU):
#
#   decided         a and b for the system, beside a volume group on c and d
#   names-swapped   the same for a alone, which has b's name when the
#                   installation looks
#   volume-added    a volume was added on b after the decision: refused
#   keeps           the system on a mirror of a and b is replaced, and what a
#                   volume group on c and d holds stays (PostgreSQL's folder),
#                   as does its /var, which is a volume of its own: decided in
#                   the system that runs, which is shut down then and cut off
#                   (pkg/install, TestKeepInQEMU)
#   keeps-beside    the same, and the old system's files stay as well
#
# Usage: test-disks.sh [CASE...]   (default: every case)
# Needs the rescue image in images/rescue/out/<arch> and the image of OS in
# images/base/out/OS/<arch>; qemu-system-<arch>, ssh, python3, jq and nc, and
# go for the last five cases.
# Environment: OS (default debian-13), ARCH (default this machine's),
# RESCUE, IMAGE (their directories), INSTALL (the installer; an older one
# shows what each case did before), MEM (MB, default 2560), TIMEOUT (s),
# BOOT=0 (do not start the installed systems; the last two cases start them
# all the same), APT (a directory with an apt repository that has cryptsetup,
# for an IMAGE whose only source is http://10.0.2.100/apt: the last two cases
# then keep an encrypted volume as well, whose key is in a file on the old
# root; the machine reaches no other archive). The work directory, with the
# disks and the logs, is made under TMPDIR (default /tmp); KEEP=1 leaves it.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
OS="${OS:-debian-13}"
ARCH="${ARCH:-$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')}"
RESCUE="${RESCUE:-$HERE/rescue/out/$ARCH}"
IMAGE="${IMAGE:-$HERE/base/out/$OS/$ARCH}"
INSTALL="${INSTALL:-$ROOT/install/install.sh}"
MEM="${MEM:-2560}"
TIMEOUT="${TIMEOUT:-900}"
BOOT="${BOOT:-1}"
need="ssh ssh-keygen python3 jq nc"
case " $* " in "  " | *" decided "* | *" names-swapped "* | *" volume-added "* | *" keeps"*) need="$need go" ;; esac
for t in $need; do command -v "$t" >/dev/null || { echo "test-disks.sh: $t is missing" >&2; exit 2; }; done
[ -f "$RESCUE/vmlinuz" ] && [ -f "$RESCUE/initrd.zst" ] || { echo "test-disks.sh: no rescue image in $RESCUE" >&2; exit 2; }
[ -f "$IMAGE/manifest.json" ] && [ -f "$IMAGE/rootfs.tar.zst" ] || { echo "test-disks.sh: no image in $IMAGE" >&2; exit 2; }
# sums FILE...: the sha256 of each (side by side: they are gigabytes)
sums() { python3 -I -c 'import hashlib, sys
from concurrent.futures import ThreadPoolExecutor
def one(name):
    h = hashlib.sha256()
    with open(name, "rb") as f:
        for part in iter(lambda: f.read(1 << 20), b""): h.update(part)
    return h.hexdigest() + "  " + name
with ThreadPoolExecutor() as pool:
    for line in pool.map(one, sys.argv[1:]): print(line)' "$@"; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/ump-disks-test.XXXXXX")"
WORK="$(cd "$WORK" && pwd -P)"
qemu_pid="" http_pid=""
halt() {
	[ -n "$qemu_pid" ] || return 0
	kill "$qemu_pid" 2>/dev/null || true
	wait "$qemu_pid" 2>/dev/null || true
	qemu_pid=""
}
finish() {
	halt
	[ -z "$http_pid" ] || kill "$http_pid" 2>/dev/null || true
	if [ "${KEEP:-0}" = 1 ]; then echo "work directory: $WORK"; else rm -rf "$WORK"; fi
}
trap finish EXIT

case "$ARCH" in
arm64)
	qemu=qemu-system-aarch64; console=ttyAMA0; fw=edk2-aarch64-code.fd; vars=edk2-arm-vars.fd; machine=(-M virt -cpu cortex-a72)
	if [ "$(uname -s)" = Darwin ] && [ "$(uname -m)" = arm64 ]; then machine=(-M virt -accel hvf -cpu host)
	elif [ "$(uname -s)" = Linux ] && [ "$(uname -m)" = aarch64 ] && [ -w /dev/kvm ]; then machine=(-M virt -accel kvm -cpu host); fi
	;;
amd64)
	qemu=qemu-system-x86_64; console=ttyS0; fw=edk2-x86_64-code.fd; vars=edk2-i386-vars.fd; machine=(-M q35)
	if [ "$(uname -s)" = Linux ] && [ "$(uname -m)" = x86_64 ] && [ -w /dev/kvm ]; then machine=(-M q35 -accel kvm -cpu host); fi
	;;
*) echo "test-disks.sh: unsupported architecture $ARCH" >&2; exit 2 ;;
esac
command -v "$qemu" >/dev/null || { echo "test-disks.sh: $qemu is missing" >&2; exit 2; }
. "$HERE/qemu-firmware.sh"; fw="$(qemu_firmware "$qemu" "$fw")"; vars="$(qemu_firmware "$qemu" "$vars")"
cp "$fw" "$WORK/code.fd"; cp "$vars" "$WORK/vars.new"; chmod u+w "$WORK/code.fd" "$WORK/vars.new"
if [ "$ARCH" = arm64 ]; then python3 -I -c 'import sys
for f in sys.argv[1:]: open(f, "r+b").truncate(64 << 20)' "$WORK/code.fd" "$WORK/vars.new"; fi
ssh-keygen -q -t ed25519 -N '' -C ump-disks-test -f "$WORK/key"
read -r PORT HTTP < <(python3 -I -c 'import socket
s = [socket.socket() for _ in range(2)]
for x in s: x.bind(("127.0.0.1", 0))
print(*[x.getsockname()[1] for x in s])')

# the storage: the image, and an OS whose manifest is there alone
mkdir -p "$WORK/storage/os/$OS/$ARCH" "$WORK/storage/os/gone/$ARCH" "$WORK/storage/install"
cp "$IMAGE/manifest.json" "$WORK/storage/os/$OS/$ARCH/"; cp "$IMAGE/manifest.json" "$WORK/storage/os/gone/$ARCH/"
ln -s "$(cd "$IMAGE" && pwd)/rootfs.tar.zst" "$WORK/storage/os/$OS/$ARCH/rootfs.tar.zst"
cp "$ROOT/install/motd.sh" "$ROOT/install/bashrc.sh" "$ROOT/install/capabilities.json" "$WORK/storage/install/"
cp "$INSTALL" "$WORK/storage/install/install.sh"
APT="${APT:-}"
[ -z "$APT" ] || ln -s "$(cd "$APT" && pwd)" "$WORK/storage/apt"
python3 -I -m http.server --bind 127.0.0.1 --directory "$WORK/storage" "$HTTP" > "$WORK/http.log" 2>&1 &
http_pid=$!

# (QEMU's DHCP server names no gateway on a network that reaches nothing:
# the rescue system is given its address, as ump rescue does)
MAC=52:54:00:ab:cd:01
# blank FILE GB: a new disk
blank() { rm -f "$1"; python3 -I -c 'import sys
open(sys.argv[1], "wb").truncate(int(sys.argv[2]) << 30)' "$1" "$2"; }
new_disks() {
	local d
	for d in a b e; do blank "$WORK/$d.img" 5; done
	for d in c d; do blank "$WORK/$d.img" 1; done
	cp "$WORK/vars.new" "$WORK/vars.fd"
}
# the disks' names in the machine do not follow the order they are given
# in: by the serial number
DISKS_OF='for l in /dev/sd* /dev/nvme?n1; do [ "$(lsblk -dno TYPE "$l" 2>/dev/null)" = disk ] || continue; s="$(lsblk -dno SERIAL "$l" | tr -d " ")"; case "$s" in UMPTEST[A-D]) printf "%s=%s\n" "$(printf "%s" "${s#UMPTEST}" | tr A-D a-d)" "$l" ;; UMPTESTE) if [ -z "${e1:-}" ]; then e1="$l"; echo "e1=$l"; else echo "e2=$l"; fi ;; esac; done'
run() { ssh -i "$WORK/key" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 -p "$PORT" "${LOGIN:-root}@127.0.0.1" "$@"; }
# boot rescue|disk: the machine, up to a shell. With swapped=1 the disks a
# and b are in each other's place.
swapped=0
boot() {
	local k=() i waited=0 nvme=(-device nvme,drive=da,serial=UMPTESTA -device nvme,drive=db,serial=UMPTESTB)
	[ "$swapped" = 0 ] || nvme=(-device nvme,drive=db,serial=UMPTESTB -device nvme,drive=da,serial=UMPTESTA)
	halt
	if [ "$1" = rescue ]; then
		LOGIN=root
		k=(-kernel "$RESCUE/vmlinuz" -initrd "$RESCUE/initrd.zst" -append "console=$console ump.hostname=rescue ump.mac=$MAC ump.ip=10.0.2.15/24,10.0.2.2 ump.authorized_keys=$(base64 < "$WORK/key.pub" | tr -d '\n')")
	else
		LOGIN=ump
	fi
	"$qemu" "${machine[@]}" -m "$MEM" -smp 2 -nographic \
		-drive "if=pflash,format=raw,readonly=on,file=$WORK/code.fd" -drive "if=pflash,format=raw,file=$WORK/vars.fd" ${k[@]+"${k[@]}"} \
		-netdev "user,id=n0,restrict=on,hostfwd=tcp:127.0.0.1:$PORT-:22,guestfwd=tcp:10.0.2.100:80-cmd:nc 127.0.0.1 $HTTP" -device virtio-net-pci,netdev=n0,mac=$MAC \
		-drive "file=$WORK/a.img,format=raw,if=none,id=da" -drive "file=$WORK/b.img,format=raw,if=none,id=db" "${nvme[@]}" \
		-device virtio-scsi-pci,id=scsi0 \
		-drive "file=$WORK/c.img,format=raw,if=none,id=dc" -device scsi-hd,drive=dc,bus=scsi0.0,serial=UMPTESTC,wwn=0x5000cca0000000c1 \
		-drive "file=$WORK/d.img,format=raw,if=none,id=dd" -device scsi-hd,drive=dd,bus=scsi0.0,serial=UMPTESTD,wwn=0x5000cca0000000d1 \
		-drive "file=$WORK/e.img,format=raw,if=none,id=e1,file.locking=off" -device scsi-hd,drive=e1,bus=scsi0.0,serial=UMPTESTE,wwn=0x5000cca0000000e1,share-rw=on \
		-drive "file=$WORK/e.img,format=raw,if=none,id=e2,file.locking=off" -device scsi-hd,drive=e2,bus=scsi0.0,serial=UMPTESTE,wwn=0x5000cca0000000e1,share-rw=on \
		-serial "file:$WORK/serial.log" -monitor none -display none </dev/null >/dev/null 2>"$WORK/qemu.err" &
	qemu_pid=$!
	until run true 2>/dev/null; do
		kill -0 "$qemu_pid" 2>/dev/null || { cat "$WORK/qemu.err"; echo "the machine stopped"; return 1; }
		waited=$((waited + 2)); [ "$waited" -lt "$TIMEOUT" ] || { tail -n 20 "$WORK/serial.log"; echo "the machine does not answer (from $1)"; return 1; }
		sleep 2
	done
	[ "$1" = rescue ] || return 0
	run 'cat > /root/install.sh && chmod 755 /root/install.sh' < "$INSTALL"
	eval "$(run "$DISKS_OF")"
	[ -n "${a:-}" ] && [ -n "${b:-}" ] && [ -n "${c:-}" ] && [ -n "${d:-}" ] && [ -n "${e1:-}" ] && [ -n "${e2:-}" ] || { echo "a disk is missing in the machine"; return 1; }
}
# disk_sums: the sha256 of every disk file, after what the machine still holds is written
disk_sums() { run 'sync; for x in /dev/sd? /dev/nvme?n1; do blockdev --flushbufs "$x" 2>/dev/null; done; sleep 1; sync'; (cd "$WORK" && sums a.img b.img c.img d.img e.img); }
# same SUMS DISK...: the files of these disks have the sums they had (and
# they have one: two that could not be made are no proof)
same() {
	local was="$1" now x; shift
	now="$(disk_sums)"
	for x in "$@"; do
		grep -q " $x.img" <<< "$now" || { echo "no sum of disk $x"; return 1; }
		[ "$(grep " $x.img" <<< "$was")" = "$(grep " $x.img" <<< "$now")" ] || { echo "disk $x is not what it was"; return 1; }
	done
}
# spec OS DISKS PARTS: a specification of these (JSON)
spec() {
	jq -n --arg key "$(cat "$WORK/key.pub")" --arg os "$1" --argjson disks "$2" --argjson parts "$3" '
		{os: $os, hostname: "disks-test", timezone: "UTC", storage: "http://10.0.2.100", kernel: {mitigations: true, ipv6: false, extra: ""},
		 layout: {name: "test", parts: $parts}, disks: $disks,
		 users: [{name: "ump", sudo: true, groups: [], shell: "/bin/bash", keys: [$key]}], userdata: [],
		 firewall: {policy: "accept", allow: []}, network: {rename: true}, profile: {name: "test"}}'
}
# install OS DISKS PARTS: the installer with such a specification; its
# output in $WORK/install.log, its status in rc
install() {
	spec "$@" | run 'cat > /root/spec.json'
	rc=0
	run 'bash /root/install.sh --spec /root/spec.json' > "$WORK/install.log" 2>&1 || rc=$?
	{ echo "=== $name: status $rc"; cat "$WORK/install.log"; } >> "$WORK/all.log"
}
# library VAR=VALUE...: what the library does with a decision about the
# disks (TestDecisionInQEMU, or the one that TEST names)
library() {
	(cd "$ROOT" && env "UMP_QEMU_SSH=127.0.0.1:$PORT" "UMP_QEMU_KEY=$WORK/key" "UMP_QEMU_STORAGE=127.0.0.1:$HTTP" "UMP_QEMU_SPEC=$WORK/spec.json" "UMP_QEMU_DECISION=$WORK/decision.json" "$@" \
		go test ./pkg/install -run "^${TEST:-TestDecisionInQEMU}\$" -count=1 -v -timeout 40m)
}
# decide PARTS DISK...: a decision of these disks (a, b ...) for the system,
# with everything else left alone, for an installation with this layout
decide() {
	local parts="$1" serials="" x; shift
	for x in "$@"; do serials="$serials UMPTEST$(printf '%s' "$x" | tr a-d A-D)"; done
	spec "$OS" '[]' "$parts" > "$WORK/spec.json"
	library "UMP_QEMU_DISKS=$serials" > "$WORK/decide.log" 2>&1 || { cat "$WORK/decide.log"; echo "no decision"; return 1; }
	{ echo "=== $name: the decision"; cat "$WORK/decide.log"; } >> "$WORK/all.log"
}
# install_decided: the installation with that decision, as install
install_decided() {
	rc=0
	library UMP_QEMU_DISKS= > "$WORK/install.log" 2>&1 || rc=$?
	{ echo "=== $name: status $rc"; cat "$WORK/install.log"; } >> "$WORK/all.log"
}
# refused WORDS: the installer said so, with status 2 and without a write
refused() {
	[ "$rc" = 2 ] || { tail -n 3 "$WORK/install.log"; echo "status $rc, not 2"; return 1; }
	grep -qF -- "$1" "$WORK/install.log" || { tail -n 3 "$WORK/install.log"; echo "it does not say: $1"; return 1; }
	grep -qxF "install.sh: nothing was written to the disks" "$WORK/install.log" || { echo "it does not say that nothing was written"; return 1; }
	! grep -qx '==> writing begins' "$WORK/install.log" || { echo "it says that writing began"; return 1; }
}
installed() { [ "$rc" = 0 ] && grep -q '^==> installed: ' "$WORK/install.log" || { tail -n 3 "$WORK/install.log"; echo "not installed (status $rc)"; return 1; }; }
# starts COMMAND...: the new system boots from its disks, and the command passes there
starts() { [ "$BOOT" = 1 ] || return 0; run 'sync; systemctl poweroff' 2>/dev/null || true; sleep 5; boot disk || return 1; run "$@" || { echo "in the new system: $* fails"; return 1; }; }

# the boot partitions of every layout here
boot_parts() { printf '{"type": "slice", "target": ["first"], "size": "512M", "filesystem": "efi", "mountpoint": "/boot/efi"}, {"type": "slice", "target": ["first"], "size": "1G", "filesystem": "ext4", "mountpoint": "/boot"}'; }

case_kept_md0() {
	local was
	run "set -e; for x in $c $d; do sgdisk -n 1:0:0 -t 1:fd00 \$x >/dev/null; done; udevadm settle
		mdadm --create /dev/md/md0 --name=md0 --level=1 --raid-devices=2 --metadata=1.2 --assume-clean --run ${c}1 ${d}1 2>/dev/null
		udevadm settle; mkfs.ext4 -q /dev/md/md0; mount /dev/md/md0 /mnt; echo kept > /mnt/file; umount /mnt; mdadm --wait-clean --scan
		dmsetup create kept --readonly --table \"0 \$(blockdev --getsz /dev/md/md0) linear /dev/md/md0 0\"" || return 1
	was="$(disk_sums)"
	install "$OS" "[\"$a\", \"$b\"]" "[$(boot_parts), {\"type\": \"md\", \"target\": [\".*\"], \"size\": \"rest\", \"raid\": 1, \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" c d e || return 1
	installed || return 1
	run 'dmsetup ls | grep -q ^kept && test -e /dev/md/md0' || { echo "the kept array was stopped"; return 1; }
	starts 'set -e; test "$(findmnt -no FSTYPE /)" = ext4; lsblk -no TYPE "$(findmnt -no SOURCE /)" | grep -q raid1
		for m in /dev/md[0-9]*; do [ "$(lsblk -dno FSTYPE "$m")" = ext4 ] || continue; [ "$m" != "$(findmnt -no SOURCE /)" ] || continue; sudo mount -o ro,noload "$m" /mnt; done
		grep -qx kept /mnt/file' || return 1
	echo "installed on a mirror of its own beside the kept one, whose disks are byte for byte the same; both are there in the new system"
}
case_two_paths() {
	local was; was="$(disk_sums)"
	install "$OS" "[\"$e1\", \"$e2\"]" "[$(boot_parts), {\"type\": \"slice\", \"target\": [\".*\"], \"size\": \"rest\", \"filesystem\": \"lvm\", \"vg\": \"vg0\"}, {\"type\": \"lvm\", \"vg\": \"vg0\", \"name\": \"root\", \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" a b c d e || return 1
	refused "are one disk (naa.5000cca0000000e1): two paths to it. The installer does not install on multipath disks" || return 1
	echo "refused, every disk byte for byte the same"
}
case_lvm_on_raid() {
	local was parts
	parts="[$(boot_parts), {\"type\": \"md\", \"target\": [\".*\"], \"size\": \"rest\", \"raid\": 1, \"filesystem\": \"lvm\", \"vg\": \"vg0\"}, {\"type\": \"lvm\", \"vg\": \"vg0\", \"name\": \"root\", \"size\": \"2G\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}, {\"type\": \"lvm\", \"vg\": \"vg0\", \"name\": \"data\", \"size\": \"rest\", \"filesystem\": \"xfs\", \"mountpoint\": \"/data\"}]"
	was="$(disk_sums)"
	install "$OS" "[\"$a\", \"$b\"]" "$parts"; installed || { echo "the first time"; return 1; }
	run 'sync; systemctl poweroff' 2>/dev/null || true; sleep 5
	boot rescue || return 1
	install "$OS" "[\"$a\", \"$b\"]" "$parts"; installed || { echo "the second time"; return 1; }
	install "$OS" "[\"$a\", \"$b\"]" "$parts"; installed || { echo "once more in the same rescue system"; return 1; }
	same "$was" c d e || return 1
	starts 'test "$(findmnt -no SOURCE /)" = /dev/mapper/vg0-root && findmnt -no FSTYPE /data | grep -qx xfs' || return 1
	echo "installed three times over itself, the other disks byte for byte the same"
}
case_no_mountpoint() {
	local was; was="$(disk_sums)"
	install "$OS" "[\"$a\", \"$b\"]" "[$(boot_parts), {\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"2G\", \"filesystem\": \"ext4\"}, {\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" a b c d e || return 1
	refused "layout test, part 3 (slice): an ext4 part needs a mountpoint" || return 1
	echo "refused, every disk byte for byte the same"
}
case_no_image() {
	local was; was="$(disk_sums)"
	install gone "[\"$a\", \"$b\"]" "[$(boot_parts), {\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" a b c d e || return 1
	refused "the image cannot be fetched from http://10.0.2.100/os/gone/$ARCH/rootfs.tar.zst (HTTP 404)" || return 1
	echo "refused, every disk byte for byte the same"
}
case_shared_group() {
	local was
	run "set -e; pvcreate -q -y $c $d >/dev/null; vgcreate -q data $c $d >/dev/null; lvcreate -q -y -n files -l 100%FREE data >/dev/null; mkfs.ext4 -q /dev/data/files; vgchange -q -an data >/dev/null" || return 1
	was="$(disk_sums)"
	install "$OS" "[\"$a\", \"$c\"]" "[$(boot_parts), {\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" a b c d e || return 1
	refused "the volume group data is on $c, which would be erased, and on $d, which is left alone: take both, or neither" || return 1
	echo "refused, every disk byte for byte the same"
}
case_group_name() {
	local was
	run "set -e; pvcreate -q -y $d >/dev/null; vgcreate -q vg0 $d >/dev/null; lvcreate -q -y -n files -l 100%FREE vg0 >/dev/null; mkfs.ext4 -q /dev/vg0/files; vgchange -q -an vg0 >/dev/null" || return 1
	was="$(disk_sums)"
	install "$OS" "[\"$a\", \"$b\"]" "[$(boot_parts), {\"type\": \"slice\", \"target\": [\".*\"], \"size\": \"rest\", \"filesystem\": \"lvm\", \"vg\": \"vg0\"}, {\"type\": \"lvm\", \"vg\": \"vg0\", \"name\": \"root\", \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" a b c d e || return 1
	refused "a volume group vg0 is on $d, which is left alone: give the new one another name" || return 1
	echo "refused, every disk byte for byte the same"
}
case_copied_disk() {
	local was
	run "set -e; pvcreate -q -y $c >/dev/null; vgcreate -q vg0 $c >/dev/null; lvcreate -q -y -n files -L 500M vg0 >/dev/null; mkfs.ext4 -q /dev/vg0/files; vgchange -q -an vg0 >/dev/null
		sync; dd if=$c of=$d bs=1M conv=fsync status=none; blockdev --flushbufs $d; udevadm settle" || return 1
	was="$(disk_sums)"
	install "$OS" "[\"$a\", \"$c\"]" "[$(boot_parts), {\"type\": \"slice\", \"target\": [\".*\"], \"size\": \"rest\", \"filesystem\": \"lvm\", \"vg\": \"vg0\"}, {\"type\": \"lvm\", \"vg\": \"vg0\", \"name\": \"root\", \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" a b c d e || return 1
	refused "a volume group vg0 is on $d, which is left alone: give the new one another name" || return 1
	echo "refused, every disk byte for byte the same"
}
case_dead_disk() {
	local was; was="$(disk_sums)"
	run "echo offline > /sys/block/${d##*/}/device/state; ! blockdev --getsize64 $d 2>/dev/null" || { echo "the disk can be read still"; return 1; }
	install "$OS" "[\"$a\"]" "[$(boot_parts), {\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	same "$was" b c d e || return 1
	installed || return 1
	grep -qF "$d: left alone (its size cannot be read)" "$WORK/install.log" || { echo "the plan does not say that the disk cannot be read"; return 1; }
	echo "installed beside it, the other disks byte for byte the same"
}

# data_group: a volume group "data" on c and d, with a file in its volume
data_group() {
	run "set -e; pvcreate -q -y $c $d >/dev/null; vgcreate -q data $c $d >/dev/null; lvcreate -q -y -n files -l 100%FREE data >/dev/null; mkfs.ext4 -q /dev/data/files
		mount /dev/data/files /mnt; echo kept > /mnt/file; umount /mnt; vgchange -q -an data >/dev/null"
}
group_parts() { printf '[%s, {"type": "slice", "target": [".*"], "size": "rest", "filesystem": "lvm", "vg": "vg0"}, {"type": "lvm", "vg": "vg0", "name": "root", "size": "rest", "filesystem": "ext4", "mountpoint": "/"}]' "$(boot_parts)"; }
case_decided() {
	local was x
	data_group || return 1
	was="$(disk_sums)"
	decide "$(group_parts)" a b || return 1
	same "$was" a b c d e || { echo "(after the look)"; return 1; }
	install_decided
	same "$was" c d e || return 1
	installed || return 1
	for x in $a $b; do grep -qxF "table $x $(run "blkid -o value -s PTUUID $x")" "$WORK/install.log" || { echo "the new table of $x has not the GUID it was given"; return 1; }; done
	starts 'set -e; test "$(findmnt -no SOURCE /)" = /dev/mapper/vg0-root; sudo vgchange -q -ay data >/dev/null; sudo mount -o ro,noload /dev/data/files /mnt; grep -qx kept /mnt/file' || return 1
	echo "installed on a and b, the volume group on the other disks byte for byte the same, and there in the new system"
}
case_names_swapped() {
	local was name_a="$a" i
	data_group || return 1
	run "set -e; mkfs.ext4 -q $b; mount $b /mnt; echo kept > /mnt/file; umount /mnt" || return 1
	was="$(disk_sums)"
	decide "[$(boot_parts), {\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]" a || return 1
	for i in 1 2 3 4; do
		[ "$a" = "$name_a" ] || break
		swapped=$((1 - swapped))
		boot rescue || return 1
	done
	[ "$b" = "$name_a" ] || { echo "the names are not swapped: a is $a, and was $name_a"; return 1; }
	install_decided
	same "$was" b c d e || return 1
	installed || return 1
	grep -qF "goes on $a." "$WORK/install.log" || { echo "it does not say that the system goes on $a"; return 1; }
	starts 'test "$(findmnt -no FSTYPE /)" = ext4' || return 1
	echo "decided for $name_a, installed on $a, which is the same disk; the one that has the name now is byte for byte the same"
}
case_volume_added() {
	local was
	run "set -e; pvcreate -q -y $b >/dev/null; vgcreate -q old $b >/dev/null; lvcreate -q -y -n one -L 500M old >/dev/null; mkfs.ext4 -q /dev/old/one; vgchange -q -an old >/dev/null" || return 1
	decide "$(group_parts)" a b || return 1
	run "set -e; vgchange -q -ay old >/dev/null; lvcreate -q -y -n two -L 500M old >/dev/null; mkfs.ext4 -q /dev/old/two; vgchange -q -an old >/dev/null" || return 1
	was="$(disk_sums)"
	install_decided
	same "$was" a b c d e || return 1
	[ "$rc" != 0 ] || { echo "it installed"; return 1; }
	grep -F "the disks of disks-test are not as they were decided about: " "$WORK/install.log" | grep -qF "old/two" || { tail -n 5 "$WORK/install.log"; echo "it does not name the new volume"; return 1; }
	grep -qF "check-disks failed (written: false)" "$WORK/install.log" || { echo "it does not say that nothing was written"; return 1; }
	echo "refused before the installer, every disk byte for byte the same"
}

# keeping WHAT: what the library does with a system whose data stays
# (TestKeepInQEMU)
keeping() {
	local said=0
	TEST=TestKeepInQEMU library "UMP_QEMU_KEEP=$1" > "$WORK/keeping.log" 2>&1 || said=$?
	{ echo "=== $name: $1"; cat "$WORK/keeping.log"; } >> "$WORK/all.log"
	[ "$said" = 0 ] || { tail -n 12 "$WORK/keeping.log"; echo "$1 failed"; return 1; }
}
# the files in PostgreSQL's folder with their checksums
PG='cd /var/lib/postgresql && sudo find . -type f -print0 | sort -z | sudo xargs -0 sha256sum'
# old_system: a system on a mirror of a and b that runs, with its /var on a
# volume of its own and PostgreSQL's folder on the volume group "data" over c
# and d; with APT there is an encrypted volume in that group too
old_system() {
	local parts
	parts="[{\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"256M\", \"filesystem\": \"efi\", \"mountpoint\": \"/boot/efi\"}, {\"type\": \"slice\", \"target\": [\"first\"], \"size\": \"512M\", \"filesystem\": \"ext4\", \"mountpoint\": \"/boot\"},
		{\"type\": \"md\", \"target\": [\".*\"], \"size\": \"rest\", \"raid\": 1, \"filesystem\": \"lvm\", \"vg\": \"vg0\"}, {\"type\": \"lvm\", \"vg\": \"vg0\", \"name\": \"var\", \"size\": \"600M\", \"filesystem\": \"ext4\", \"mountpoint\": \"/var\"},
		{\"type\": \"lvm\", \"vg\": \"vg0\", \"name\": \"root\", \"size\": \"rest\", \"filesystem\": \"ext4\", \"mountpoint\": \"/\"}]"
	spec "$OS" '[]' "$parts" > "$WORK/spec.json"
	install "$OS" "[\"$a\", \"$b\"]" "$parts"; installed || { echo "(the old system)"; return 1; }
	run 'sync; systemctl poweroff' 2>/dev/null || true; sleep 5
	boot disk || return 1
	eval "$(run "$DISKS_OF")"
	run "sudo LOCKED=${APT:+1} c=$c d=$d bash -s" <<'SETUP' || { echo "(the old system's data)"; return 1; }
set -euo pipefail
pvcreate -q -y "$c" "$d" >/dev/null; vgcreate -q data "$c" "$d" >/dev/null
lvcreate -q -y -n pg -L 1200M data >/dev/null; mkfs.ext4 -q /dev/data/pg
mkdir -p /var/lib/postgresql; echo '/dev/data/pg /var/lib/postgresql ext4 noatime 0 2' >> /etc/fstab
if [ -n "${LOCKED:-}" ]; then
	apt-get update -qq; apt-get install -y -qq --no-install-recommends cryptsetup systemd-cryptsetup >/dev/null
	lvcreate -q -y -n safe -L 200M data >/dev/null
	mkdir -p /etc/keys /srv/safe; (umask 077; head -c 64 /dev/urandom > /etc/keys/safe.key)
	cryptsetup luksFormat -q --pbkdf pbkdf2 --key-file /etc/keys/safe.key /dev/data/safe
	cryptsetup open --key-file /etc/keys/safe.key /dev/data/safe safe; mkfs.ext4 -q /dev/mapper/safe
	echo "safe UUID=$(cryptsetup luksUUID /dev/data/safe) /etc/keys/safe.key luks" >> /etc/crypttab
	echo '/dev/mapper/safe /srv/safe ext4 defaults 0 2' >> /etc/fstab
fi
systemctl daemon-reload; mount -a
[ -z "${LOCKED:-}" ] || echo safe > /srv/safe/file
mkdir -p /var/lib/postgresql/17/main/base/1; echo 17 > /var/lib/postgresql/17/main/PG_VERSION
for i in $(seq 1 60); do head -c 1000000 /dev/urandom > "/var/lib/postgresql/17/main/base/1/$i"; done
chown -R 999:999 /var/lib/postgresql/17; echo old > /root/old-system; echo old > /var/old-system
SETUP
}
# replaced decide|beside: the old system is looked at, decided about, shut
# down and cut off; the new one is installed and started. Nothing on c and d
# changes meanwhile
replaced() {
	local was pg
	old_system || return 1
	pg="$(run "$PG")"
	[ "$(wc -l <<< "$pg" | tr -d ' ')" = 61 ] || { echo "PostgreSQL's folder has not the 61 files it was given"; return 1; }
	keeping "$1" || return 1
	[ "$(grep -c '^gone: ' "$WORK/keeping.log")" = "$([ "$1" = beside ] && echo 1 || echo 2)" ] || { grep '^gone: ' "$WORK/keeping.log"; echo "it gives up other things than the root and /boot"; return 1; }
	keeping shutdown || return 1
	boot rescue || return 1
	run 'mdadm --assemble --scan >/dev/null 2>&1; vgchange -q -ay >/dev/null; udevadm settle
		for x in /dev/vg0/root /dev/vg0/var /dev/data/pg; do
			f=$(dumpe2fs -h $x 2>/dev/null | grep "^Filesystem features") || { echo "$x cannot be read"; exit 1; }
			case " $f " in *" needs_recovery "*) echo "$x was not unmounted"; exit 1 ;; esac
		done
		vgchange -q -an >/dev/null; mdadm --stop --scan >/dev/null 2>&1; true' || return 1
	was="$(disk_sums)"
	install_decided
	same "$was" c d e || return 1
	installed || return 1
	grep -qF "The installer's plan for disks-test is what was decided" "$WORK/install.log" || { echo "it does not say that the plan is what was decided"; return 1; }
	run 'sync; systemctl poweroff' 2>/dev/null || true; sleep 5
	boot disk || return 1
	[ "$(run "$PG")" = "$pg" ] || { echo "PostgreSQL's folder is not what it was"; return 1; }
	run 'set -e; test "$(findmnt -no SOURCE /var/lib/postgresql)" = /dev/mapper/data-pg; test "$(stat -c %u /var/lib/postgresql/17/main)" = 999
		test "$(findmnt -no SOURCE /var.old)" = /dev/mapper/vg0-var; sudo grep -qx old /var.old/old-system; test ! -e /var/old-system; sudo test ! -e /root/old-system' || { echo "in the new system something is not where it was to be"; return 1; }
	if [ "$1" = beside ]; then run 'sudo sh -c "grep -qx old /old-root-*/root/old-system"' || { echo "the old system's files are gone"; return 1; }; fi
	if [ -n "$APT" ]; then run 'test "$(findmnt -no SOURCE /srv/safe)" = /dev/mapper/safe && sudo grep -qx safe /srv/safe/file' || { echo "the encrypted volume is not there"; return 1; }; fi
	keeping after || return 1
}
also_locked() { [ -z "$APT" ] || printf ', and the encrypted volume with its key file'; }
case_keeps() {
	replaced decide || return 1
	echo "shut down, replaced on a and b, and the disks of the volume group byte for byte the same; PostgreSQL's folder is mounted where it was with the files it had, the old /var at /var.old$(also_locked)"
}
case_keeps_beside() {
	replaced beside || return 1
	echo "the same beside the old system, whose files are in /old-root-DATE$(also_locked)"
}

ALL="kept-md0 two-paths lvm-on-raid no-mountpoint no-image shared-group group-name copied-disk dead-disk decided names-swapped volume-added keeps keeps-beside"
failed=0; [ $# -gt 0 ] || set -- $ALL
for name in "$@"; do
	case " $ALL " in *" $name "*) ;; *) echo "test-disks.sh: no such case: $name ($ALL)" >&2; exit 2 ;; esac
	rc=0; swapped=0; new_disks
	if boot rescue > "$WORK/said" 2>&1 && "case_${name//-/_}" > "$WORK/said" 2>&1; then
		echo "ok      $name: $(tail -n 1 "$WORK/said")"
	else
		echo "FAILED  $name:"; sed 's/^/        /' "$WORK/said"; failed=$((failed + 1))
	fi
done
halt
[ "$failed" = 0 ] || { echo "$failed of $# cases failed"; exit 1; }
echo "test-disks.sh: all $# cases as they must be"
