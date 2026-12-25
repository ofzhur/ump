# Sourced by the tests that boot machines in QEMU.
#
# qemu_firmware QEMU NAME: the path of the UEFI firmware that QEMU itself calls
# NAME (edk2-...), as Homebrew has it. Debian and Ubuntu leave it out and
# have the same firmware in packages of its own.
qemu_firmware() {
	local share file
	share="$(dirname "$(dirname "$(command -v "$1")")")/share"
	file="$share/qemu/$2"
	if [ ! -f "$file" ]; then
		case "$2" in
		edk2-x86_64-code.fd) file="$share/OVMF/OVMF_CODE_4M.fd" ;;
		edk2-i386-vars.fd) file="$share/OVMF/OVMF_VARS_4M.fd" ;;
		edk2-aarch64-code.fd) file="$share/AAVMF/AAVMF_CODE.fd" ;;
		edk2-arm-vars.fd) file="$share/AAVMF/AAVMF_VARS.fd" ;;
		esac
	fi
	[ -f "$file" ] || { echo "no UEFI firmware $2 for $1; on Debian and Ubuntu it is in the package ovmf, for arm64 in qemu-efi-aarch64" >&2; return 1; }
	echo "$file"
}
