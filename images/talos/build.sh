#!/usr/bin/env bash
# Write the manifests of Talos: ump builds no Talos and keeps no copy of
# it. A server fetches the disk image and talosctl from Talos's own
# servers when it is installed, and the manifest says where they are, how
# large, and which SHA-256 they must have. The sums of the metal image and
# of talosctl are those of the release's sha256sum.txt, whose signature is
# checked with cosign: it was made by the release's own workflow on
# GitHub. The image for Hetzner Cloud is no file of the release: Talos's
# Image Factory makes it when somebody asks for it, so it is fetched once
# here, for its sum, and thrown away.
#
# Usage: build.sh VERSION [ARCH...]   (1.15.0, without the v; default
#        architectures: amd64 arm64)
# Writes out/talos-<minor>/<arch>/manifest.json, the name from the first
# two numbers of the version; publish with images/upload.sh os. Run
# images/test-talos.sh for a new minor version first (README.md).
# Needs curl, jq and cosign (https://github.com/sigstore/cosign), and for
# the image about 250 MB of the temporary directory. Environment:
# UNSIGNED=1 goes on without cosign: the sums are then what the server of
# the release says, and the manifest's note says so.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
RELEASES=https://github.com/siderolabs/talos/releases/download
FACTORY=https://factory.talos.dev/image
# the schematic of an image without extensions: the Factory's name for the
# image that the release has, too
SCHEMATIC=376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba
die() { echo "build.sh: $*" >&2; exit 1; }
get() { curl -fsSL --connect-timeout 30 --retry 5 --retry-all-errors --retry-delay 2 "$@"; }

[ $# -gt 0 ] || { sed -n '2,/^set -euo/{/^set -euo/!p;}' "$0" | sed 's/^# \{0,1\}//'; exit 2; }
version="$1"; shift
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9a-z.]+)?$ ]] || { echo "build.sh: the version is 1.15.0, without a v: not $version" >&2; exit 2; }
[ $# -gt 0 ] || set -- amd64 arm64
for arch in "$@"; do case "$arch" in amd64|arm64) ;; *) echo "build.sh: unknown architecture $arch (amd64, arm64)" >&2; exit 2 ;; esac; done
os="talos-$(cut -d. -f1,2 <<< "$version")"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
sha256() { if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1; }

release="$RELEASES/v$version"
get -o "$work/sha256sum.txt" "$release/sha256sum.txt" || die "no $release/sha256sum.txt: is $version a release of Talos?"
signed="the sums of Talos's release, whose signature was checked"
if command -v cosign >/dev/null; then
	get -o "$work/sha256sum.txt.bundle" "$release/sha256sum.txt.bundle" || die "no $release/sha256sum.txt.bundle: the release is not signed as Talos signs them"
	cosign verify-blob --bundle "$work/sha256sum.txt.bundle" \
		--certificate-identity "https://github.com/siderolabs/talos/.github/workflows/ci.yaml@refs/tags/v$version" \
		--certificate-oidc-issuer https://token.actions.githubusercontent.com "$work/sha256sum.txt" \
		|| die "the signature of $release/sha256sum.txt is not that of Talos's release workflow"
elif [ "${UNSIGNED:-0}" = 1 ]; then
	echo "build.sh: warning: the signature of sha256sum.txt is not checked (UNSIGNED=1)" >&2
	signed="the sums of Talos's release, whose signature was NOT checked"
else
	die "cosign is missing, which checks the signature of the release's sums (https://github.com/sigstore/cosign; UNSIGNED=1 goes on without it)"
fi

# sum_of FILE: its line in the release's list
sum_of() {
	local s
	s="$(awk -v f="$1" '$2 == f || $2 == "*" f {print $1}' "$work/sha256sum.txt")"
	[[ "$s" =~ ^[0-9a-f]{64}$ ]] || die "sha256sum.txt of $version has no one sum for $1"
	echo "$s"
}
# size_of URL: in bytes, from the headers of the last answer
size_of() {
	local n
	n="$(get -I "$1" | tr -d '\r' | awk 'toupper($1) ~ /^HTTP\// {n = ""} tolower($1) == "content-length:" {n = $2} END {print n}')"
	[[ "$n" =~ ^[1-9][0-9]*$ ]] || die "$1 has no size"
	echo "$n"
}

for arch in "$@"; do
	metal="metal-$arch.raw.zst"; ctl="talosctl-linux-$arch"
	metal_sum="$(sum_of "$metal")"; ctl_sum="$(sum_of "$ctl")"
	metal_size="$(size_of "$release/$metal")"; ctl_size="$(size_of "$release/$ctl")"
	hcloud="$FACTORY/$SCHEMATIC/v$version/hcloud-$arch.raw.zst"
	echo "==> fetching $hcloud, for its sum"
	get -o "$work/hcloud" "$hcloud" || die "the Image Factory does not give $hcloud"
	hcloud_sum="$(sha256 "$work/hcloud")"; hcloud_size="$(wc -c < "$work/hcloud" | tr -d ' ')"
	rm -f "$work/hcloud"
	out="$HERE/out/$os/$arch"
	mkdir -p "$out"
	# (os and version on lines of their own near the top: upload.sh reads
	# them with sed)
	jq -n --arg os "$os" --arg version "$version" --arg arch "$arch" --arg schematic "$SCHEMATIC" \
		--arg note "metal and talosctl: $signed. hcloud: made on demand by Talos's Image Factory, its sum was taken when this file was made." \
		--arg metal "$release/$metal" --arg metal_sum "$metal_sum" --argjson metal_size "$metal_size" \
		--arg hcloud "$hcloud" --arg hcloud_sum "$hcloud_sum" --argjson hcloud_size "$hcloud_size" \
		--arg ctl "$release/$ctl" --arg ctl_sum "$ctl_sum" --argjson ctl_size "$ctl_size" '{
		format: 1, os: $os, version: $version, arch: $arch, family: "talos", schematic: $schematic, note: $note,
		platforms: {
			metal: {url: $metal, sha256: $metal_sum, size: $metal_size},
			hcloud: {url: $hcloud, sha256: $hcloud_sum, size: $hcloud_size}},
		talosctl: {url: $ctl, sha256: $ctl_sum, size: $ctl_size}}' > "$out/manifest.json"
	echo "==> $out/manifest.json ($os $version $arch)"
done
