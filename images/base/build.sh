#!/usr/bin/env bash
# Build a UMP base image: a complete Ubuntu LTS or Debian server system as
# a root file system archive, with the distribution's kernel, its
# firmware, LVM, netplan, SSH and the tools a server needs, and the UMP
# defaults from overlay/ and finish.sh. install.sh unpacks it onto a
# machine's disks and does what depends on the machine; see README.md.
#
# Usage: build.sh [amd64|arm64] [ubuntu-26.04|ubuntu-24.04|ubuntu-22.04|debian-13|debian-12]
#
# Runs as root on Debian trixie (natively or in a privileged container,
# see the Makefile's os-image target). The other architecture is built
# from the same container through qemu-user-static. Environment: OS (the
# name under which the image is published, default: ubuntu-26.04; the
# suite follows from it), SUITE (to override), MIRROR, VERSION (default:
# today's date), OUT (default: ./out/<os>/<arch>).
#
# packages.txt lists the packages for both distributions; a line may end
# with "@suite,suite" to be taken for those suites only, or "!suite,suite"
# for all but those.
set -euo pipefail

ARCH="${1:-$(dpkg --print-architecture)}"
OS="${2:-${OS:-ubuntu-26.04}}"
case "$OS" in
ubuntu-26.04) default_suite=resolute ;;
ubuntu-24.04) default_suite=noble ;;
ubuntu-22.04) default_suite=jammy ;;
debian-13) default_suite=trixie ;;
debian-12) default_suite=bookworm ;;
*) default_suite="" ;;
esac
SUITE="${SUITE:-$default_suite}"
[ -n "$SUITE" ] || { echo "build.sh: unknown OS $OS; give SUITE= (ubuntu-26.04 resolute, ubuntu-24.04 noble, ubuntu-22.04 jammy, debian-13 trixie, debian-12 bookworm)" >&2; exit 2; }
DISTRO="${OS%%-*}"   # ubuntu or debian
VERSION="${VERSION:-$(date -u +%Y.%m.%d)}"
HERE="$(cd "$(dirname "$0")" && pwd)"
OUT="${OUT:-$HERE/out/$OS/$ARCH}"
WORK="$(mktemp -d /tmp/ump-base.XXXXXX)"
ROOTFS="$WORK/rootfs"
# never into what is still mounted there, such as the UEFI variables of this machine
trap 'rm -rf --one-file-system "$WORK"' EXIT

case "$ARCH" in
	amd64) boot="grub-efi-amd64-bin,grub-pc-bin" ;;
	arm64) boot="grub-efi-arm64-bin" ;;
	*) echo "build.sh: unsupported architecture $ARCH (amd64 or arm64)" >&2; exit 2 ;;
esac
# the CPU microcode, loaded from the initramfs from the first boot on:
# Ubuntu's linux-image-generic brings it, Debian's kernel does not (the
# installer rebuilds the initramfs on the machine, for its own CPU)
if [ "$DISTRO" = debian ] && [ "$ARCH" = amd64 ]; then
	boot="$boot,intel-microcode,iucode-tool,amd64-microcode"
fi
# the distribution: its archive, keyring, components and kernel
case "$DISTRO:$ARCH" in
	ubuntu:amd64) MIRROR="${MIRROR:-http://archive.ubuntu.com/ubuntu}"; SECURITY="${SECURITY:-http://security.ubuntu.com/ubuntu}" ;;
	ubuntu:arm64) MIRROR="${MIRROR:-http://ports.ubuntu.com/ubuntu-ports}"; SECURITY="${SECURITY:-http://ports.ubuntu.com/ubuntu-ports}" ;;
	debian:*) MIRROR="${MIRROR:-http://deb.debian.org/debian}"; SECURITY="${SECURITY:-http://security.debian.org/debian-security}" ;;
esac
case "$DISTRO" in
	ubuntu) keyring=/usr/share/keyrings/ubuntu-archive-keyring.gpg; components=main,universe; kernel=linux-image-generic ;;
	debian) keyring=/usr/share/keyrings/debian-archive-keyring.gpg; components=main,contrib,non-free,non-free-firmware; kernel="linux-image-$ARCH" ;;
	*) echo "build.sh: unknown distribution $DISTRO" >&2; exit 2 ;;
esac
if [ "$(id -u)" != 0 ]; then
	echo "build.sh: run as root, for example with 'make os-image' in a privileged container" >&2
	exit 2
fi

log() { printf '\n==> %s\n' "$*"; }

log "build dependencies"
export DEBIAN_FRONTEND=noninteractive
HOST_ARCH="$(dpkg --print-architecture)"
deps=(mmdebstrap zstd ca-certificates ubuntu-keyring debian-archive-keyring)
if [ "$ARCH" != "$HOST_ARCH" ]; then
	deps+=(qemu-user-static binfmt-support arch-test)
fi
missing=()
for p in "${deps[@]}"; do dpkg -s "$p" >/dev/null 2>&1 || missing+=("$p"); done
if [ ${#missing[@]} -gt 0 ]; then
	apt-get update -q
	apt-get install -y -q --no-install-recommends "${missing[@]}"
fi
if [ "$ARCH" != "$HOST_ARCH" ] && ! arch-test "$ARCH" >/dev/null 2>&1; then
	echo "build.sh: this system cannot run $ARCH binaries (binfmt_misc with qemu-user-static is needed)" >&2
	exit 1
fi

packages="$(awk -v suite="$SUITE" '
	/^[[:space:]]*(#|$)/ { next }
	{
		pkg = $1; take = 1
		if ($2 ~ /^@/) { take = 0; n = split(substr($2, 2), only, ","); for (i = 1; i <= n; i++) if (only[i] == suite) take = 1 }
		if ($2 ~ /^!/) { n = split(substr($2, 2), not, ","); for (i = 1; i <= n; i++) if (not[i] == suite) take = 0 }
		if (take) print pkg
	}' "$HERE/packages.txt" | paste -sd, -),$kernel,$boot"

# the release with its updates and its security fixes, so that an image
# carries the current kernel and packages of its release, not those of
# the day it came out
comps="${components//,/ }"
sources=("deb $MIRROR $SUITE $comps" "deb $MIRROR $SUITE-updates $comps" "deb $SECURITY $SUITE-security $comps")

# On a machine started with UEFI a package mounts its firmware's variables,
# writable, in the new system: the first hook takes them out again.
log "bootstrapping $OS ($SUITE, with -updates and -security) for $ARCH from $MIRROR"
mmdebstrap \
	--arch="$ARCH" \
	--variant=minbase \
	--mode=root \
	--keyring="$keyring" \
	--components="$components" \
	--aptopt='Apt::Install-Recommends "false"' \
	--dpkgopt='path-exclude=/usr/share/man/*' \
	--dpkgopt='path-exclude=/usr/share/doc/*' \
	--dpkgopt='path-include=/usr/share/doc/*/copyright' \
	--dpkgopt='path-exclude=/usr/share/info/*' \
	--dpkgopt='path-exclude=/usr/share/lintian/*' \
	--include="$packages" \
	--customize-hook='! mountpoint -q "$1/sys/firmware/efi/efivars" || umount "$1/sys/firmware/efi/efivars"' \
	--customize-hook="sync-in $HERE/overlay /" \
	--customize-hook="copy-in $HERE/finish.sh /tmp" \
	--customize-hook="chroot \"\$1\" env UMP_VERSION=$VERSION UMP_ARCH=$ARCH UMP_SUITE=$SUITE UMP_DISTRO=$DISTRO sh /tmp/finish.sh && rm -f \"\$1/tmp/finish.sh\"" \
	"$SUITE" "$ROOTFS" "${sources[@]}"
if grep -q " $ROOTFS/" /proc/self/mountinfo; then
	echo "build.sh: still mounted in the new system, and not to go into the image:" >&2
	grep " $ROOTFS/" /proc/self/mountinfo >&2
	exit 1
fi

log "assembling the image"
mkdir -p "$OUT"
kver="$(ls "$ROOTFS"/boot/vmlinuz-* | sed 's|.*/vmlinuz-||' | sort -V | tail -n 1)"
# build-host traces: emulation caches (Rosetta on an Apple Silicon host)
# and the build container's resolv.conf that resolved's postinst saved
rm -rf "$ROOTFS/root/.cache" "$ROOTFS/etc/.resolv.conf.systemd-resolved.bak"
# read the package list from the host side: a foreign-architecture root
# cannot be chrooted into without /proc (the emulation needs it)
dpkg-query --admindir="$ROOTFS/var/lib/dpkg" -W -f='${Package} ${Version}\n' > "$OUT/packages.txt"
# capabilities (ping, ...) and ACLs travel as extended attributes
tar --numeric-owner --xattrs --xattrs-include='*' --acls -C "$ROOTFS" -cf - . | zstd -T0 -15 -q > "$OUT/rootfs.tar.zst"
size="$(du -sm "$ROOTFS" | cut -f1)"

log "manifest"
cd "$OUT"
sha256sum rootfs.tar.zst > SHA256SUMS
{
	printf '{\n'
	printf '  "version": "%s",\n  "os": "%s",\n  "distro": "%s",\n  "suite": "%s",\n  "arch": "%s",\n  "kernel": "%s",\n' "$VERSION" "$OS" "$DISTRO" "$SUITE" "$ARCH" "$kver"
	printf '  "built": "%s",\n  "unpacked_mb": %s,\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$size"
	printf '  "files": {\n'
	printf '    "rootfs.tar.zst": {"sha256": "%s", "size": %s}\n' "$(sha256sum rootfs.tar.zst | cut -d' ' -f1)" "$(stat -c %s rootfs.tar.zst)"
	printf '  }\n}\n'
} > manifest.json
ls -la "$OUT"
log "done: $OUT ($OS, $SUITE, kernel $kver, version $VERSION, $size MB unpacked)"
