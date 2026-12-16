// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The wipe of every disk of a server in the provider's rescue system
// (pkg/install's Wipe): a POSIX shell script, run with WipeCommand and
// the script on stdin, that removes the signatures of each disk
// (wipefs) and discards its blocks where the disk takes it
// (blkdiscard). Its lines for people start with "==> " (one per disk)
// or "ump-wipe: "; its lines for the library are WipeCountLine and
// WipeDiskLine, which ParseWipe reads.
const (
	// WipeHead is the script's first line: a fake of the provider's
	// rescue system (pkg/install/installtest) knows the script by it.
	WipeHead = "# ump-wipe 1"
	// WipeCommand runs the script, which comes on stdin.
	WipeCommand = "sh -s"
	// SysRoot is the root of sysfs on a server, which WipeScript reads
	// the disks' discard limits from.
	SysRoot = "/sys"
	// MaxWipeDisks is the most disks a wipe takes: a server with more is
	// refused.
	MaxWipeDisks = 64
	// WipeFailed is the script's exit status when wipefs left signatures
	// on a disk (the other disks are wiped); WipeRefused when it refused
	// before it changed anything.
	WipeFailed  = 1
	WipeRefused = 2
)

// The outcomes of a disk's wipe (WipeDisk).
const (
	// SignaturesRemoved: wipefs removed every signature, and lists none
	// afterwards; SignaturesFailed: it failed, or lists some still.
	SignaturesRemoved = "removed"
	SignaturesFailed  = "failed"
	// DiscardDone: blkdiscard discarded the disk's blocks;
	// DiscardUnsupported: the disk takes no discard
	// (/sys/block/NAME/queue/discard_max_bytes is 0, as on a hard disk);
	// DiscardMissing: the rescue system has no blkdiscard; DiscardFailed:
	// blkdiscard failed.
	DiscardDone        = "done"
	DiscardUnsupported = "unsupported"
	DiscardMissing     = "missing"
	DiscardFailed      = "failed"
)

// The tags of the script's lines for the library.
const (
	wipeCountTag = "ump-wipe-disks"
	wipeDiskTag  = "ump-wipe-disk"
)

// The bounds of what a wipe reports of a disk.
const (
	// maxWipePath is the longest path of a disk: /dev/ and a kernel name
	// of 32 bytes at most, with room.
	maxWipePath = 40
	// MaxWipeField is the longest model or serial number kept.
	MaxWipeField = 64
)

// WipeDisk is what the wipe reports of a disk: its path, its size in
// bytes, its model and serial number as lsblk tells them (empty where
// it tells none), and what came of its signatures and its discard.
type WipeDisk struct {
	Path       string
	Size       int64
	Model      string
	Serial     string
	Signatures string
	Discard    string
}

// Check checks a disk as the script reports it: a path under /dev of
// at most 40 bytes, each a letter (A to Z, a to z), a digit or one of
// . _ + : / - (as the kernel names disks; JSON keeps each as it is, so
// a checkpoint reads back as it was written), a size, and the outcomes
// it knows.
func (d WipeDisk) Check() error {
	switch {
	case !strings.HasPrefix(d.Path, "/dev/") || len(d.Path) <= len("/dev/") || len(d.Path) > maxWipePath || !wipePathBytes(d.Path):
		return fmt.Errorf("disk %q: no path of a disk under /dev", d.Path)
	case d.Size < 0:
		return fmt.Errorf("disk %s: size %d", d.Path, d.Size)
	case d.Signatures != SignaturesRemoved && d.Signatures != SignaturesFailed:
		return fmt.Errorf("disk %s: signatures %q, not %s or %s", d.Path, d.Signatures, SignaturesRemoved, SignaturesFailed)
	case d.Discard != DiscardDone && d.Discard != DiscardUnsupported && d.Discard != DiscardMissing && d.Discard != DiscardFailed:
		return fmt.Errorf("disk %s: discard %q, not %s, %s, %s or %s", d.Path, d.Discard, DiscardDone, DiscardUnsupported, DiscardMissing, DiscardFailed)
	case len(d.Model) > MaxWipeField || len(d.Serial) > MaxWipeField:
		return fmt.Errorf("disk %s: a model or serial number longer than %d bytes", d.Path, MaxWipeField)
	}
	return nil
}

// wipePathBytes says whether each byte of a disk's path is a letter (A
// to Z, a to z), a digit or one of . _ + : / -.
func wipePathBytes(p string) bool {
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case c == '.', c == '_', c == '+', c == ':', c == '/', c == '-':
		default:
			return false
		}
	}
	return true
}

// WipeCountLine is the script's line that says how many disks it
// wipes, before it changes anything.
func WipeCountLine(n int) string {
	return wipeCountTag + "\t" + strconv.Itoa(n)
}

// WipeDiskLine is the script's line for the library about a disk it
// wiped: the path, the size, the outcomes, the serial number and the
// model, separated by tabs.
func WipeDiskLine(d WipeDisk) string {
	return strings.Join([]string{wipeDiskTag, d.Path, strconv.FormatInt(d.Size, 10), d.Signatures, d.Discard, wipeField(d.Serial), wipeField(d.Model)}, "\t")
}

// IsWipeLine says whether a line of the script's output is one of its
// lines for the library.
func IsWipeLine(line string) bool {
	return strings.HasPrefix(line, wipeCountTag+"\t") || strings.HasPrefix(line, wipeDiskTag+"\t")
}

// WipedLine is the script's line for people about a disk it wiped:
// "==> wiped PATH SIZE MODEL: signatures removed; discarded", or why
// not.
func WipedLine(d WipeDisk) string {
	model := ""
	if d.Model != "" {
		model = " " + d.Model
	}
	signatures := "signatures removed"
	if d.Signatures != SignaturesRemoved {
		signatures = "signatures left"
	}
	discard := map[string]string{
		DiscardDone:        "discarded",
		DiscardUnsupported: "not discarded (the disk does not support it)",
		DiscardMissing:     "not discarded (blkdiscard is missing)",
		DiscardFailed:      "the discard failed",
	}[d.Discard]
	return fmt.Sprintf("==> wiped %s %s%s: %s; %s", d.Path, WipeSize(d.Size), model, signatures, discard)
}

// WipeSize renders a size in bytes as the script does: 1024-based, one
// decimal (476.9G, 1.8T, 40G, 512B).
func WipeSize(b int64) string {
	units := []string{"B", "K", "M", "G", "T", "P", "E"}
	v, i := float64(b), 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%dB", b)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + units[i]
}

// wipeField is a model or serial number as a line of the script carries
// it: no tab, no line break, MaxWipeField bytes at most.
func wipeField(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
	s = strings.TrimSpace(s)
	if len(s) > MaxWipeField {
		i := MaxWipeField
		for i > 0 && !utf8.RuneStart(s[i]) {
			i--
		}
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// ParseWipe reads the script's lines for the library out of its output
// (IsWipeLine; the other lines are left out): the count first, then a
// line per disk, as many as the count says, each path once. An output
// that does not read so is an error: the script did not run to its
// end, or is not this one.
func ParseWipe(out string) ([]WipeDisk, error) {
	count := -1
	var disks []WipeDisk
	seen := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, "\r")
		if !IsWipeLine(l) {
			continue
		}
		f := strings.Split(l, "\t")
		switch f[0] {
		case wipeCountTag:
			n, err := strconv.Atoi(f[1])
			if len(f) != 2 || err != nil || n < 1 || n > MaxWipeDisks || count >= 0 {
				return nil, fmt.Errorf("the wipe's count %q does not read", clipLine(l))
			}
			count = n
		case wipeDiskTag:
			if count < 0 {
				return nil, fmt.Errorf("the wipe reported a disk before it said how many: %q", clipLine(l))
			}
			if len(f) != 7 {
				return nil, fmt.Errorf("the wipe's line %q does not read", clipLine(l))
			}
			size, err := strconv.ParseInt(f[2], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("the wipe's line %q: size %q", clipLine(l), f[2])
			}
			d := WipeDisk{Path: f[1], Size: size, Signatures: f[3], Discard: f[4], Serial: wipeField(f[5]), Model: wipeField(f[6])}
			if err := d.Check(); err != nil {
				return nil, fmt.Errorf("the wipe's line: %w", err)
			}
			if seen[d.Path] {
				return nil, fmt.Errorf("the wipe reported %s twice", d.Path)
			}
			seen[d.Path] = true
			disks = append(disks, d)
			if len(disks) > count {
				return nil, fmt.Errorf("the wipe reported more disks than the %d it said", count)
			}
		}
	}
	switch {
	case count < 0:
		return nil, fmt.Errorf("the wipe did not say how many disks it wipes")
	case len(disks) != count:
		return nil, fmt.Errorf("the wipe reported %d of the %d disks it said", len(disks), count)
	}
	return disks, nil
}

// clipLine cuts a line for an error.
func clipLine(l string) string {
	if len(l) > 200 {
		return l[:200] + "..."
	}
	return l
}

// WipeScript is the wipe, a POSIX shell script for WipeCommand, with
// sysfs at sys (SysRoot on a server). It refuses with WipeRefused before
// it changes anything, with a line that says why: not root, wipefs,
// lsblk or findmnt missing, no disk, more than MaxWipeDisks, a mount on
// / that is on one of the disks or on ZFS, or findmnt saying nothing of
// / (the rescue system must run from memory). The disks are those the
// installer takes when the specification names none (install.sh): whole
// disks that are not read-only, not loop, RAM, zram, optical, floppy,
// network block, md or device-mapper devices, and not on USB. It frees
// them first, each where its tool exists: swap on them is switched off,
// what is mounted from them is unmounted lazily, ZFS pools are exported,
// LVM volume groups deactivated, md arrays stopped and device-mapper
// mappings on them removed. Then per disk: wipefs -af on each
// partition, then on the disk, and wipefs -n must list nothing
// afterwards; then blkdiscard where the disk takes a discard. Its exit
// status is 0 when every disk's signatures were removed (a failed
// discard is reported, not a failure), WipeFailed when some were not.
func WipeScript(sys string) string {
	return strings.Replace(wipeScript, "__SYS__", ShellJoin([]string{sys}), 1)
}

// wipeRule picks the disks from lsblk, as install.sh's rule for "every
// disk" does (its section "the disks": all_disks), NVMe first, then the
// rest by name: $disks, one per line.
const wipeRule = `all=$(lsblk -dnr -o PATH,TYPE,RO,TRAN | sort | while read -r path type ro tran; do
	[ "$type" = disk ] || continue
	[ "$ro" = 0 ] || continue
	case "${path##*/}" in loop*|ram*|zram*|sr*|fd*|nbd*|md*|dm-*) continue ;; esac
	[ "$tran" = usb ] && continue
	printf '%s\n' "$path"
done)
disks=$(printf '%s\n' "$all" | awk 'NF && /^\/dev\/nvme/'; printf '%s\n' "$all" | awk 'NF && !/^\/dev\/nvme/')
`

// wipeScript is WipeScript's text; __SYS__ is sysfs. The whole is one
// function, read before it runs, with stdin from /dev/null: the script
// comes on the shell's stdin, which no command may read from.
const wipeScript = WipeHead + `
# Wipes every disk of the server from the provider's rescue system, which
# runs from memory: the signatures of each disk and its partitions
# (wipefs), and its blocks where the disk takes a discard (blkdiscard).
# Exit status: 0 every disk's signatures removed, 1 some left, 2 refused
# with nothing changed.
ump_wipe() {
SYS=__SYS__
say() { printf 'ump-wipe: %s\n' "$*" >&2; }
refuse() { say "refused: $*; nothing was changed"; exit 2; }
has() { command -v "$1" >/dev/null 2>&1; }
# in DEVS (lines "PATH ..."), whether $1 is one of the paths
member() { DEVS="$devs" awk -v p="$1" 'BEGIN { n = split(ENVIRON["DEVS"], l, "\n"); for (i = 1; i <= n; i++) { split(l[i], f, " "); if (f[1] == p) exit 0 }; exit 1 }'; }
human() { awk -v b="$1" 'BEGIN { split("B K M G T P E", u, " "); i = 1; while (b >= 1024 && i < 7) { b /= 1024; i++ }; if (i == 1) { printf "%dB", b; exit }; s = sprintf("%.1f", b); sub(/\.0$/, "", s); printf "%s%s", s, u[i] }'; }
field() { lsblk -dn -o "$1" "$2" 2>/dev/null | head -n 1 | tr '\t' ' ' | awk '{ sub(/^ +/, ""); sub(/ +$/, ""); print substr($0, 1, 64) }'; }
last() { printf '%s\n' "$1" | awk 'NF { l = $0 } END { print l }'; }

uid=$(id -u 2>/dev/null)
[ "$uid" = 0 ] || refuse "not root (uid ${uid:-unknown}): the wipe runs as root"
has wipefs || refuse "wipefs is missing"
has lsblk || refuse "lsblk is missing, so no disk can be found"
has findmnt || refuse "findmnt is missing, so whether / is on a disk cannot be told"

` + wipeRule + `n=$(printf '%s\n' "$disks" | awk 'NF { n++ } END { print n + 0 }')
[ "$n" -gt 0 ] || refuse "no disk found"
[ "$n" -le 64 ] || refuse "$n disks, more than the 64 a wipe takes"

# every device on the disks: the disks, their partitions, and what holds
# them (md, LVM, dm-crypt)
devs=
for d in $disks; do
	devs="$devs$(lsblk -nr -o PATH,TYPE,FSTYPE "$d" 2>/dev/null)
"
done
# what / is mounted from, each mount on it (findmnt lists them all, the
# one on top last): none on the disks, none on ZFS, and none told is a
# refusal; a source on several devices (bcachefs) has each checked
roots=$(findmnt -n -r -o SOURCE,FSTYPE / 2>/dev/null)
[ -n "$roots" ] || refuse "findmnt does not say what / is mounted from, so whether it is on a disk cannot be told"
while read -r src fstype; do
	[ "$fstype" = zfs ] && refuse "/ is the ZFS dataset $src: the provider's rescue system must run from memory"
	on=$(printf '%s\n' "${src%%\[*}" | tr ':' '\n' | while read -r r; do case "$r" in /dev/*) member "$r" && printf '%s\n' "$r" ;; esac; done | head -n 1)
	[ -z "$on" ] || refuse "/ is on one of the disks ($on): the provider's rescue system must run from memory"
done <<EOF
$roots
EOF
# and by the device numbers of the mounts on /, whatever name they were
# mounted by (/dev/disk/by-uuid/..., /dev/dm-N, /dev/block/MAJ:MIN): none
# of a device on the disks; major 0 is no block device (tmpfs, overlay,
# rootfs; btrfs and bcachefs, whose sources are checked above)
nums=
for d in $disks; do
	nums="$nums$(lsblk -nr -o MAJ:MIN,PATH "$d" 2>/dev/null)
"
done
for mm in $(findmnt -n -r -o MAJ:MIN / 2>/dev/null); do
	case "$mm" in 0:*) continue ;; esac
	on=$(printf '%s\n' "$nums" | awk -v m="$mm" '$1 == m { print $2; exit }')
	[ -z "$on" ] || refuse "/ is on one of the disks ($on, device $mm): the provider's rescue system must run from memory"
done

printf '` + wipeCountTag + `\t%s\n' "$n"

# free the disks: swap, mounts, ZFS, LVM, md, device-mapper
if has swapoff; then
	printf '%s\n' "$devs" | awk '$3 == "swap" && !seen[$1]++ { print $1 }' | while read -r p; do swapoff "$p" 2>/dev/null; done
fi
if has umount; then
	findmnt -n -l -o SOURCE,TARGET 2>/dev/null | DEVS="$devs" awk 'BEGIN { n = split(ENVIRON["DEVS"], l, "\n"); for (i = 1; i <= n; i++) { split(l[i], f, " "); if (f[1] != "") on[f[1]] = 1 } }
		{ s = $1; sub(/\[.*$/, "", s); if (!(s in on)) next; t = $0; sub(/^[^ ]+ +/, "", t); print t }' | sort -r | while IFS= read -r t; do umount -l "$t" 2>/dev/null; done
fi
has zpool && zpool export -a >/dev/null 2>&1
has vgchange && vgchange -an >/dev/null 2>&1
has mdadm && mdadm --stop --scan >/dev/null 2>&1
if has dmsetup; then
	for dm in "$SYS"/block/dm-*; do
		[ -d "$dm/slaves" ] || continue
		for sl in "$dm"/slaves/*; do
			[ -e "$sl" ] || continue
			if member "/dev/${sl##*/}"; then
				dmsetup remove "$(cat "$dm/dm/name" 2>/dev/null)" >/dev/null 2>&1
				break
			fi
		done
	done
fi

# wipe each disk: its partitions, then the disk; then the discard
failed=0
for d in $disks; do
	size=$(lsblk -dnb -o SIZE "$d" 2>/dev/null | awk 'NR == 1 { printf "%.0f", $1 + 0 }')
	model=$(field MODEL "$d")
	serial=$(field SERIAL "$d")
	sig=removed
	for p in $(lsblk -nr -o PATH,TYPE "$d" 2>/dev/null | awk '$2 == "part" { print $1 }'); do
		if ! e=$(wipefs -af "$p" 2>&1 >/dev/null); then
			sig=failed; say "wipefs -af $p failed: $(last "$e")"
		elif ! out=$(wipefs -n "$p" 2>/dev/null) || [ -n "$out" ]; then
			sig=failed; say "signatures are left on $p: $(last "$out")"
		fi
	done
	if ! e=$(wipefs -af "$d" 2>&1 >/dev/null); then
		sig=failed; say "wipefs -af $d failed: $(last "$e")"
	elif ! out=$(wipefs -n "$d" 2>/dev/null) || [ -n "$out" ]; then
		sig=failed; say "signatures are left on $d: $(last "$out")"
	fi
	max=$(cat "$SYS/block/${d##*/}/queue/discard_max_bytes" 2>/dev/null)
	if [ "${max:-0}" = 0 ]; then
		discard=unsupported; how="not discarded (the disk does not support it)"
	elif ! has blkdiscard; then
		discard=missing; how="not discarded (blkdiscard is missing)"
	elif e=$(blkdiscard "$d" 2>&1 >/dev/null); then
		discard=done; how=discarded
	else
		discard=failed; how="the discard failed"; say "blkdiscard $d failed: $(last "$e")"
	fi
	if [ "$sig" = removed ]; then what="signatures removed"; else what="signatures left"; failed=$((failed + 1)); fi
	printf '==> wiped %s %s%s: %s; %s\n' "$d" "$(human "${size:-0}")" "${model:+ $model}" "$what" "$how"
	printf '` + wipeDiskTag + `\t%s\t%s\t%s\t%s\t%s\t%s\n' "$d" "${size:-0}" "$sig" "$discard" "$serial" "$model"
done
[ "$failed" = 0 ] || { say "wipefs left signatures on $failed of the $n disks"; exit 1; }
exit 0
}
ump_wipe </dev/null
`
