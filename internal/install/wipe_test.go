// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	scripts "github.com/ofzhur/ump/install"
)

// The wipe script runs under /bin/sh with stand-ins for every tool that
// looks at or changes a disk, first and alone in PATH: each writes its
// call to a log, in order, and answers from the machine's lsblk fixture
// (testdata/wipe), its mounts and a sysfs of the test's. No real disk
// is touched: PATH holds the stand-ins and harmless tools only.

// wipeStubs are the stand-ins, by name; the others log their call and
// end with 0.
var wipeStubs = map[string]string{
	"id": `echo "${STUB_UID:-0}"`,
	"lsblk": `d=0 r=0 cols= dev=
while [ $# -gt 0 ]; do
	case "$1" in
	-o) cols=$2; shift ;;
	-*) case "$1" in *d*) d=1 ;; esac; case "$1" in *r*) r=1 ;; esac ;;
	*) dev=$1 ;;
	esac
	shift
done
exec awk -v d="$d" -v r="$r" -v cols="$cols" -v dev="$dev" '
/^#/ || NF == 0 { next }
{
	p = $1; order[++np] = p; mm[p] = "8:" np; type[p] = $2; ro[p] = $3; tran[p] = $4; size[p] = $5; fs[p] = $7; serial[p] = $8
	m = ""; for (i = 9; i <= NF; i++) m = m (i > 9 ? " " : "") $i; model[p] = m
	if ($6 != "-") { n = split($6, ps, ","); for (i = 1; i <= n; i++) kids[ps[i]] = kids[ps[i]] " " p }
}
function val(p, c,   v) {
	if (c == "PATH") v = p; else if (c == "TYPE") v = type[p]; else if (c == "RO") v = ro[p]; else if (c == "TRAN") v = tran[p]
	else if (c == "SIZE") v = size[p]; else if (c == "FSTYPE") v = fs[p]; else if (c == "SERIAL") v = serial[p]; else if (c == "MODEL") v = model[p]
	else if (c == "MAJ:MIN") v = mm[p]
	else { print "lsblk: unknown column " c > "/dev/stderr"; exit 1 }
	if (v == "-") v = ""
	if (r) gsub(/ /, "\\x20", v)
	return v
}
function out(p,   n, cs, i, line) { n = split(cols, cs, ","); line = ""; for (i = 1; i <= n; i++) line = line (i > 1 ? " " : "") val(p, cs[i]); print line }
function walk(p,   n, c, i) { out(p); n = split(kids[p], c, " "); for (i = 1; i <= n; i++) walk(c[i]) }
END {
	if (dev == "") { for (i = 1; i <= np; i++) if (type[order[i]] != "part") out(order[i]); exit }
	if (!(dev in type)) { print "lsblk: " dev ": not a block device" > "/dev/stderr"; exit 32 }
	if (d) out(dev); else walk(dev)
}' "$STUB_DEVICES"`,
	"findmnt": `for a; do last=$a; done
case "$*" in
"-n -r -o SOURCE,FSTYPE /")
	exec awk '{ t = $0; sub(/^[^ ]+ +[^ ]+ +/, "", t); if (t == "/") { print $1 " " $2; f = 1 } } END { exit !f }' "$STUB_MOUNTS" ;;
"-n -l -o SOURCE,TARGET")
	exec awk '{ t = $0; sub(/^[^ ]+ +[^ ]+ +/, "", t); print $1 " " t }' "$STUB_MOUNTS" ;;
"-n -r -o MAJ:MIN /")
	# the device number of each mount on /: that of the device the source
	# (or STUB_ROOT_DEV, the device a name such as /dev/disk/by-uuid/...
	# stands for) is in the fixture, as lsblk numbers it; the number in
	# /dev/block/MAJ:MIN; 259:N for another device, 0:N for no device
	exec awk -v dev="$STUB_ROOT_DEV" 'FILENAME == ENVIRON["STUB_DEVICES"] { if (!/^#/ && NF) { n++; mm[$1] = "8:" n }; next }
	{ t = $0; sub(/^[^ ]+ +[^ ]+ +/, "", t); if (t != "/") next
		s = $1; sub(/\[.*$/, "", s); if (dev != "") s = dev; o++; f = 1
		if (s ~ /^\/dev\/block\/[0-9]+:[0-9]+$/) print substr(s, 12); else if (s in mm) print mm[s]; else if (s ~ /^\/dev\/[^:]+$/) print "259:" o; else print "0:" (o + 20) }
	END { exit !f }' "$STUB_DEVICES" "$STUB_MOUNTS" ;;
esac
echo "findmnt: unexpected arguments: $*" >&2
exit 64`,
	"wipefs": `for a; do dev=$a; done
key=$(printf '%s' "$dev" | tr / _)
case "$1" in
-af)
	case " $WIPEFS_FAIL " in *" $dev "*) echo "wipefs: error: $dev: probing initialization failed: Device or resource busy" >&2; exit 1 ;; esac
	: > "$STUB_STATE/wiped$key"
	exit 0 ;;
-n)
	case " $WIPEFS_LEFT " in *" $dev "*) printf 'DEVICE OFFSET TYPE UUID LABEL\n%s 0x200 gpt\n' "$dev"; exit 0 ;; esac
	[ -e "$STUB_STATE/wiped$key" ] || printf 'DEVICE OFFSET TYPE UUID LABEL\n%s 0x438 ext4 1234\n' "$dev"
	exit 0 ;;
esac
echo "wipefs: unexpected arguments: $*" >&2
exit 64`,
	"blkdiscard": `case " $BLKDISCARD_FAIL " in *" $1 "*) echo "blkdiscard: $1: BLKDISCARD ioctl failed: Input/output error" >&2; exit 1 ;; esac`,
}

// wipeTools are the stand-ins the script may call. (dd reads nothing: on
// these disks nothing starts a system. Disks with something on them are in
// pkg/install, TestWipeStarters.)
var wipeTools = []string{"id", "lsblk", "findmnt", "wipefs", "blkdiscard", "mdadm", "vgchange", "dmsetup", "zpool", "swapoff", "umount", "dd", "udevadm"}

// wipeHarmless are the real tools the script and the stand-ins use,
// none of which touches a disk.
var wipeHarmless = []string{"awk", "sort", "grep", "sed", "tr", "head", "tail", "cat", "basename", "od", "gzip"}

// wipeMachine is a machine the script runs on.
type wipeMachine struct {
	// devices is the lsblk fixture (testdata/wipe/NAME.lsblk, or a path)
	devices string
	// mounts are "SOURCE FSTYPE TARGET" lines, in the order mounted;
	// "overlay overlay /" when empty
	mounts string
	// sys are sysfs files, by their path under the root
	sys map[string]string
	// missing are the tools left out
	missing []string
	// env: STUB_UID, WIPEFS_FAIL, WIPEFS_LEFT, BLKDISCARD_FAIL,
	// STUB_ROOT_DEV
	env []string
}

// wipeRun is what came of a run.
type wipeRun struct {
	stdout, stderr string
	status         int
	calls          []string
}

// fixture is the path of an lsblk fixture by its name, or the path given.
func fixture(name string) string {
	if strings.Contains(name, "/") {
		return name
	}
	return filepath.Join("testdata", "wipe", name+".lsblk")
}

// shellBin makes a directory of the stand-ins (but missing) and one of
// links to the harmless tools, and returns PATH of the two.
func shellBin(t *testing.T, missing []string) string {
	t.Helper()
	dir := t.TempDir()
	stubs, tools := filepath.Join(dir, "stubs"), filepath.Join(dir, "tools")
	os.Mkdir(stubs, 0o755)
	os.Mkdir(tools, 0o755)
	for _, name := range wipeTools {
		if slices.Contains(missing, name) {
			continue
		}
		body := "#!/bin/sh\necho \"" + name + " $*\" >> \"$STUB_LOG\"\n" + wipeStubs[name] + "\n"
		if err := os.WriteFile(filepath.Join(stubs, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range wipeHarmless {
		if slices.Contains(missing, name) {
			continue
		}
		p, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("no %s", name)
		}
		if err := os.Symlink(p, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	return stubs + ":" + tools
}

// runWipe runs the script on the machine.
func runWipe(t *testing.T, m wipeMachine) wipeRun {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	dir := t.TempDir()
	sys := filepath.Join(dir, "sys")
	for name, content := range m.sys {
		p := filepath.Join(sys, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(sys, "block"), 0o755)
	mounts := m.mounts
	if mounts == "" {
		mounts = "overlay overlay /\n"
	}
	os.WriteFile(filepath.Join(dir, "mounts"), []byte(mounts), 0o644)
	state := filepath.Join(dir, "state")
	os.Mkdir(state, 0o755)
	devices, err := filepath.Abs(fixture(m.devices))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-s")
	cmd.Stdin = strings.NewReader(WipeScript(sys))
	cmd.Env = append([]string{
		"PATH=" + shellBin(t, m.missing), "LC_ALL=C",
		"STUB_LOG=" + filepath.Join(dir, "log"), "STUB_DEVICES=" + devices,
		"STUB_MOUNTS=" + filepath.Join(dir, "mounts"), "STUB_STATE=" + state,
	}, m.env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	status := 0
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		status = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}
	log, _ := os.ReadFile(filepath.Join(dir, "log"))
	calls := strings.Split(strings.TrimRight(string(log), "\n"), "\n")
	if len(log) == 0 {
		calls = nil
	}
	return wipeRun{stdout: stdout.String(), stderr: stderr.String(), status: status, calls: calls}
}

// index is the place of the first call that starts with prefix, -1 when
// none does.
func (r wipeRun) index(prefix string) int {
	return slices.IndexFunc(r.calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// changed are the calls that change something.
func (r wipeRun) changed() []string {
	var out []string
	for _, c := range r.calls {
		for _, p := range []string{"wipefs -af", "blkdiscard", "mdadm", "vgchange", "dmsetup", "zpool", "swapoff", "umount", "dd if=/dev/zero", "udevadm"} {
			if strings.HasPrefix(c, p) {
				out = append(out, c)
			}
		}
	}
	return out
}

// disks reads the run's disks, and checks that each has its line for
// people, as WipedLine renders it, and that the progress has no other
// line.
func (r wipeRun) disks(t *testing.T) []WipeDisk {
	t.Helper()
	disks, err := ParseWipe(r.stdout)
	if err != nil {
		t.Fatalf("%v\n%s%s", err, r.stdout, r.stderr)
	}
	var progress, want []string
	for _, l := range strings.Split(r.stdout, "\n") {
		if strings.HasPrefix(l, "==> ") {
			progress = append(progress, l)
		}
	}
	for _, d := range disks {
		want = append(want, WipedLine(d))
	}
	if !slices.Equal(progress, want) {
		t.Errorf("the lines for people:\n%s\nwant\n%s", strings.Join(progress, "\n"), strings.Join(want, "\n"))
	}
	return disks
}

// paths are the disks' paths.
func paths(disks []WipeDisk) []string {
	var out []string
	for _, d := range disks {
		out = append(out, d.Path)
	}
	return out
}

// discards is a sysfs with these discard limits, by disk.
func discards(limits map[string]string) map[string]string {
	sys := map[string]string{}
	for name, v := range limits {
		sys["block/"+name+"/queue/discard_max_bytes"] = v + "\n"
	}
	return sys
}

// mixedSys: the NVMe and the SATA SSD take a discard, the hard disk not.
var mixedSys = discards(map[string]string{"nvme0n1": "2199023255040", "sda": "2147450880", "sdb": "0"})

func TestWipeScript(t *testing.T) {
	r := runWipe(t, wipeMachine{devices: "mixed", sys: mixedSys})
	if r.status != 0 {
		t.Fatalf("exit status %d\n%s%s", r.status, r.stdout, r.stderr)
	}
	disks := r.disks(t)
	want := []WipeDisk{
		{Path: "/dev/nvme0n1", Size: 512110190592, Model: "SAMSUNG MZVL2512HCJQ-00B00", Serial: "S675NX0T123456", Signatures: SignaturesRemoved, Discard: DiscardDone},
		{Path: "/dev/sda", Size: 960197124096, Model: "SAMSUNG MZ7LH960HAJR-00005", Serial: "S4CNNX0N123456", Signatures: SignaturesRemoved, Discard: DiscardDone},
		{Path: "/dev/sdb", Size: 4000787030016, Model: "ST4000NM0035-1V4107", Serial: "ZC1ABCDE", Signatures: SignaturesRemoved, Discard: DiscardUnsupported},
	}
	if !slices.Equal(disks, want) {
		t.Errorf("disks:\n%+v\nwant\n%+v", disks, want)
	}
	// the NVMe and the SATA SSD discarded, the hard disk not; nothing
	// else touched
	var discarded []string
	for _, c := range r.calls {
		if d, ok := strings.CutPrefix(c, "blkdiscard "); ok {
			discarded = append(discarded, d)
		}
		for _, other := range []string{"/dev/sdc", "/dev/sdd", "/dev/sr0", "/dev/zram0", "/dev/loop0", "/dev/ram0", "/dev/fd0", "/dev/nbd0"} {
			if strings.HasSuffix(c, " "+other) && !strings.HasPrefix(c, "lsblk") {
				t.Errorf("%s touched: %s", other, c)
			}
		}
	}
	if !slices.Equal(discarded, []string{"/dev/nvme0n1", "/dev/sda"}) {
		t.Errorf("discarded: %q", discarded)
	}
	// each partition before its disk, and each checked
	order := []string{
		"wipefs -af /dev/nvme0n1p1", "wipefs -n /dev/nvme0n1p1", "wipefs -af /dev/nvme0n1p2", "wipefs -n /dev/nvme0n1p2", "wipefs -af /dev/nvme0n1", "wipefs -n /dev/nvme0n1",
		"wipefs -af /dev/sda1", "wipefs -n /dev/sda1", "wipefs -af /dev/sda2", "wipefs -n /dev/sda2", "wipefs -af /dev/sda", "wipefs -n /dev/sda",
		"wipefs -af /dev/sdb1", "wipefs -n /dev/sdb1", "wipefs -af /dev/sdb", "wipefs -n /dev/sdb",
	}
	var wipes []string
	for _, c := range r.calls {
		if strings.HasPrefix(c, "wipefs") {
			wipes = append(wipes, c)
		}
	}
	if !slices.Equal(wipes, order) {
		t.Errorf("wipefs:\n%s", strings.Join(wipes, "\n"))
	}
	if !strings.Contains(r.stdout, "==> wiped /dev/sdb 3.6T ST4000NM0035-1V4107: signatures removed; not discarded (the disk does not support it)\n") ||
		!strings.Contains(r.stdout, "==> wiped /dev/nvme0n1 476.9G SAMSUNG MZVL2512HCJQ-00B00: signatures removed; discarded\n") {
		t.Errorf("stdout:\n%s", r.stdout)
	}
	if r.stderr != "" {
		t.Errorf("stderr: %s", r.stderr)
	}

	// Hetzner Cloud: the server's disk and an attached Volume
	r = runWipe(t, wipeMachine{devices: "cloud", sys: discards(map[string]string{"sda": "1073741824", "sdb": "1073741824"})})
	if disks := r.disks(t); r.status != 0 || !slices.Equal(paths(disks), []string{"/dev/sda", "/dev/sdb"}) || disks[1].Model != "Volume" || disks[1].Serial != "103456789" || disks[0].Serial != "" || disks[1].Discard != DiscardDone {
		t.Errorf("cloud: %d %+v\n%s", r.status, disks, r.stderr)
	}
}

// TestWipeScriptFrees: swap, mounts, ZFS, LVM, md and device-mapper are
// let go before any wipefs.
func TestWipeScriptFrees(t *testing.T) {
	sys := discards(map[string]string{"sda": "0", "sdb": "0"})
	for name, content := range map[string]string{
		"block/dm-0/slaves/md0": "", "block/dm-0/dm/name": "vg0-root\n",
		"block/dm-1/slaves/md0": "", "block/dm-1/dm/name": "vg0-swap\n",
		"block/dm-2/slaves/sda3": "", "block/dm-2/dm/name": "old-data\n",
		// a mapping on another disk: left alone
		"block/dm-3/slaves/sdc1": "", "block/dm-3/dm/name": "stick\n",
	} {
		sys[name] = content
	}
	mounts := "overlay overlay /\n/dev/mapper/vg0-root ext4 /mnt\n/dev/md1 ext4 /mnt/boot\n/dev/mapper/vg0-root[/srv] btrfs /mnt/my data\n/dev/sdc1 vfat /media/stick\ntmpfs tmpfs /run\n"
	r := runWipe(t, wipeMachine{devices: "raid", mounts: mounts, sys: sys})
	if r.status != 0 {
		t.Fatalf("exit status %d\n%s%s", r.status, r.stdout, r.stderr)
	}
	disks := r.disks(t)
	if !slices.Equal(paths(disks), []string{"/dev/sda", "/dev/sdb"}) || disks[0].Discard != DiscardUnsupported {
		t.Errorf("disks: %+v", disks)
	}
	free := []string{
		"swapoff /dev/mapper/vg0-swap",
		"umount -l /mnt/my data", "umount -l /mnt/boot", "umount -l /mnt",
		"zpool export -a", "vgchange -an", "mdadm --stop --scan",
		"dmsetup remove vg0-root", "dmsetup remove vg0-swap", "dmsetup remove old-data",
	}
	first := r.index("wipefs")
	if first < 0 {
		t.Fatalf("no wipefs: %q", r.calls)
	}
	if got := r.changed()[:len(free)]; !slices.Equal(got, free) {
		t.Errorf("freed:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(free, "\n"))
	}
	for _, c := range free {
		if i := slices.Index(r.calls, c); i < 0 || i > first {
			t.Errorf("%s not before the first wipefs (%d, %d)", c, i, first)
		}
	}
	// nothing starts from these disks, so nothing goes before wipefs: the
	// calls are those of a wipe without that step
	if got := r.changed()[len(free)]; !strings.HasPrefix(got, "wipefs -af ") {
		t.Errorf("after the disks are free: %s", got)
	}
	// the partitions before their disk, the arrays' and volumes' devices
	// not wiped themselves
	for _, disk := range []string{"/dev/sda", "/dev/sdb"} {
		d := slices.Index(r.calls, "wipefs -af "+disk)
		for i, c := range r.calls {
			if strings.HasPrefix(c, "wipefs -af "+disk) && c != "wipefs -af "+disk && i > d {
				t.Errorf("%s after its disk", c)
			}
		}
	}
	for _, c := range r.calls {
		if strings.HasPrefix(c, "wipefs") && (strings.Contains(c, "/dev/md") || strings.Contains(c, "/dev/mapper")) || strings.Contains(c, "stick") {
			t.Errorf("%s", c)
		}
	}

	// without the tools to free them, the disks are wiped all the same
	r = runWipe(t, wipeMachine{devices: "raid", mounts: mounts, sys: sys, missing: []string{"swapoff", "umount", "zpool", "vgchange", "mdadm", "dmsetup"}})
	if r.status != 0 || len(r.disks(t)) != 2 {
		t.Errorf("without the tools: %d\n%s", r.status, r.stderr)
	}
	for _, c := range r.changed() {
		if !strings.HasPrefix(c, "wipefs -af ") {
			t.Errorf("without the tools: %s", c)
		}
	}
}

// TestWipeScriptRefuses: each refusal ends with 2 and a line saying why,
// before anything is changed.
func TestWipeScriptRefuses(t *testing.T) {
	many := filepath.Join(t.TempDir(), "many.lsblk")
	os.WriteFile(many, []byte(manyDisks(MaxWipeDisks+1)), 0o644)
	for _, c := range []struct {
		name string
		m    wipeMachine
		why  string
	}{
		{"not root", wipeMachine{devices: "mixed", env: []string{"STUB_UID=1000"}}, "refused: not root (uid 1000)"},
		{"root on a disk", wipeMachine{devices: "mixed", mounts: "/dev/sda2 ext4 /\n"}, "refused: / is on one of the disks (/dev/sda2)"},
		{"root on LVM on md", wipeMachine{devices: "raid", mounts: "/dev/mapper/vg0-root ext4 /\n"}, "refused: / is on one of the disks (/dev/mapper/vg0-root)"},
		{"root on a subvolume", wipeMachine{devices: "mixed", mounts: "/dev/nvme0n1p2[/@] btrfs /\n"}, "refused: / is on one of the disks (/dev/nvme0n1p2)"},
		{"root on ZFS", wipeMachine{devices: "mixed", mounts: "rpool/ROOT/pve-1 zfs /\n/dev/nvme0n1p1 vfat /boot/efi\n"}, "refused: / is the ZFS dataset rpool/ROOT/pve-1"},
		{"root on several devices", wipeMachine{devices: "mixed", mounts: "/dev/sdc1:/dev/sda2 bcachefs /\n"}, "refused: / is on one of the disks (/dev/sda2)"},
		{"root on a disk, under another mount", wipeMachine{devices: "mixed", mounts: "/dev/sda2 ext4 /\noverlay overlay /\n"}, "refused: / is on one of the disks (/dev/sda2)"},
		// mounted by another name than lsblk's path, found by its device
		// number (the stand-in lsblk numbers the fixture's devices 8:1, 8:2
		// and on, in order: /dev/sda2 is 8:4 in mixed)
		{"root by its UUID", wipeMachine{devices: "mixed", mounts: "/dev/disk/by-uuid/0b1c2d3e-aaaa-bbbb-cccc-000000000001 ext4 /\n", env: []string{"STUB_ROOT_DEV=/dev/sda2"}}, "refused: / is on one of the disks (/dev/sda2, device 8:4)"},
		{"root as dm-0 on LVM on md", wipeMachine{devices: "raid", mounts: "/dev/dm-0 ext4 /\n", env: []string{"STUB_ROOT_DEV=/dev/mapper/vg0-root"}}, "refused: / is on one of the disks (/dev/mapper/vg0-root, device 8:"},
		{"root by its device number", wipeMachine{devices: "mixed", mounts: "/dev/block/8:4 ext4 /\n"}, "refused: / is on one of the disks (/dev/sda2, device 8:4)"},
		{"root not told", wipeMachine{devices: "mixed", mounts: "tmpfs tmpfs /run\n"}, "refused: findmnt does not say what / is mounted from"},
		{"wipefs missing", wipeMachine{devices: "mixed", missing: []string{"wipefs"}}, "refused: wipefs is missing"},
		{"lsblk missing", wipeMachine{devices: "mixed", missing: []string{"lsblk"}}, "refused: lsblk is missing"},
		{"findmnt missing", wipeMachine{devices: "mixed", missing: []string{"findmnt"}}, "refused: findmnt is missing"},
		{"no disk", wipeMachine{devices: "none"}, "refused: no disk found"},
		{"too many", wipeMachine{devices: many}, "refused: 65 disks, more than the 64 a wipe takes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := runWipe(t, c.m)
			if r.status != WipeRefused || !strings.Contains(r.stderr, "ump-wipe: "+c.why) || !strings.Contains(r.stderr, "; nothing was changed") {
				t.Errorf("%d\n%s%s", r.status, r.stdout, r.stderr)
			}
			if ch := r.changed(); len(ch) > 0 || strings.Contains(r.stdout, "ump-wipe") || r.index("wipefs") >= 0 {
				t.Errorf("changed: %q\n%s", ch, r.stdout)
			}
		})
	}
	// a root of the rescue system from memory, or on a device no wipe
	// takes, is no refusal
	for _, mounts := range []string{"tmpfs tmpfs /\n", "rootfs rootfs /\n", "overlay overlay /\n", "/dev/sdc1 ext4 /\n", "/dev/zram0 ext4 /\n", "/dev/sdc1:/dev/zram0 bcachefs /\n", "rootfs rootfs /\ntmpfs tmpfs /\n"} {
		if r := runWipe(t, wipeMachine{devices: "mixed", mounts: mounts, sys: mixedSys}); r.status != 0 {
			t.Errorf("%q: %d %s", mounts, r.status, r.stderr)
		}
	}
	// 64 disks are taken
	os.WriteFile(many, []byte(manyDisks(MaxWipeDisks)), 0o644)
	if r := runWipe(t, wipeMachine{devices: many}); r.status != 0 || len(r.disks(t)) != MaxWipeDisks {
		t.Errorf("64 disks: %d %s", r.status, r.stderr)
	}
}

// manyDisks is an lsblk fixture of n SATA disks, sda on.
func manyDisks(n int) string {
	var b strings.Builder
	for i := 0; i < n; i++ {
		name := string(rune('a' + i%26))
		if i >= 26 {
			name = string(rune('a'+i/26-1)) + name
		}
		fmt.Fprintf(&b, "/dev/sd%s disk 0 sata 1000204886016 - - SER%03d Disk %d\n", name, i, i)
	}
	return b.String()
}

// TestWipeScriptFails: a disk whose signatures were not all removed
// ends the script with 1; the other disks are wiped. A discard that
// fails or cannot run is reported, and no failure.
func TestWipeScriptFails(t *testing.T) {
	for _, c := range []struct {
		name, env, failed, line string
	}{
		{"wipefs fails on a disk", "WIPEFS_FAIL=/dev/sda", "/dev/sda", "ump-wipe: wipefs -af /dev/sda failed: wipefs: error: /dev/sda: probing initialization failed: Device or resource busy"},
		{"wipefs fails on a partition", "WIPEFS_FAIL=/dev/nvme0n1p2", "/dev/nvme0n1", "ump-wipe: wipefs -af /dev/nvme0n1p2 failed"},
		{"a signature left", "WIPEFS_LEFT=/dev/sdb", "/dev/sdb", "ump-wipe: signatures are left on /dev/sdb: /dev/sdb 0x200 gpt"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := runWipe(t, wipeMachine{devices: "mixed", sys: mixedSys, env: []string{c.env}})
			if r.status != WipeFailed || !strings.Contains(r.stderr, c.line) || !strings.Contains(r.stderr, "ump-wipe: wipefs left signatures on 1 of the 3 disks") {
				t.Errorf("%d\n%s", r.status, r.stderr)
			}
			disks := r.disks(t)
			if len(disks) != 3 {
				t.Fatalf("disks: %+v", disks)
			}
			for _, d := range disks {
				want := SignaturesRemoved
				if d.Path == c.failed {
					want = SignaturesFailed
				}
				if d.Signatures != want || slices.Index(r.calls, "wipefs -af "+d.Path) < 0 {
					t.Errorf("%s: %+v", d.Path, d)
				}
			}
			if !strings.Contains(r.stdout, "==> wiped "+c.failed+" ") || !strings.Contains(r.stdout, ": signatures left; ") {
				t.Errorf("stdout:\n%s", r.stdout)
			}
		})
	}

	// blkdiscard missing, or failing: reported, exit status 0
	r := runWipe(t, wipeMachine{devices: "mixed", sys: mixedSys, missing: []string{"blkdiscard"}})
	disks := r.disks(t)
	if r.status != 0 || disks[0].Discard != DiscardMissing || disks[1].Discard != DiscardMissing || disks[2].Discard != DiscardUnsupported || r.index("blkdiscard") >= 0 {
		t.Errorf("blkdiscard missing: %d %+v", r.status, disks)
	}
	if !strings.Contains(r.stdout, "==> wiped /dev/sda 894.3G SAMSUNG MZ7LH960HAJR-00005: signatures removed; not discarded (blkdiscard is missing)\n") {
		t.Errorf("stdout:\n%s", r.stdout)
	}
	r = runWipe(t, wipeMachine{devices: "mixed", sys: mixedSys, env: []string{"BLKDISCARD_FAIL=/dev/nvme0n1"}})
	disks = r.disks(t)
	if r.status != 0 || disks[0].Discard != DiscardFailed || disks[1].Discard != DiscardDone || !strings.Contains(r.stderr, "ump-wipe: blkdiscard /dev/nvme0n1 failed: blkdiscard: /dev/nvme0n1: BLKDISCARD ioctl failed") ||
		!strings.Contains(r.stdout, ": signatures removed; the discard failed\n") {
		t.Errorf("blkdiscard fails: %d %+v\n%s", r.status, disks, r.stderr)
	}
	// without what the first step needs, the disks are wiped all the same
	for _, name := range []string{"dd", "od"} {
		r = runWipe(t, wipeMachine{devices: "mixed", sys: mixedSys, missing: []string{name}})
		if disks := r.disks(t); r.status != 0 || len(disks) != 3 || r.stderr != "ump-wipe: dd or od is missing: what starts the old system does not go first\n" {
			t.Errorf("without %s: %d %+v\n%s", name, r.status, disks, r.stderr)
		}
	}
	// no sysfs entry: no discard
	r = runWipe(t, wipeMachine{devices: "mixed"})
	for _, d := range r.disks(t) {
		if d.Discard != DiscardUnsupported {
			t.Errorf("without sysfs: %+v", d)
		}
	}
}

// TestWipeRuleShared: the script takes the disks install.sh takes when
// the specification names none, on every lsblk fixture.
func TestWipeRuleShared(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "install", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	// install.sh's rule: from all_disks=() to the end of its loop
	var section []string
	for _, l := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(l, "all_disks=()") || len(section) > 0 {
			section = append(section, l)
		}
		if len(section) > 0 && strings.HasPrefix(l, "done < <(lsblk -dnr -o PATH,TYPE,RO,TRAN | sort)") {
			break
		}
	}
	if len(section) < 5 || !strings.HasPrefix(section[len(section)-1], "done < <(lsblk") {
		t.Fatalf("install.sh's rule for its disks not found:\n%s", strings.Join(section, "\n"))
	}
	fixtures, _ := filepath.Glob(filepath.Join("testdata", "wipe", "*.lsblk"))
	many := filepath.Join(t.TempDir(), "many.lsblk")
	os.WriteFile(many, []byte(manyDisks(MaxWipeDisks+1)), 0o644)
	fixtures = append(fixtures, many)
	want := map[string][]string{
		"mixed": {"/dev/nvme0n1", "/dev/sda", "/dev/sdb"},
		"raid":  {"/dev/sda", "/dev/sdb"},
		"cloud": {"/dev/sda", "/dev/sdb"},
		"none":  nil,
	}
	path := shellBin(t, nil)
	for _, f := range fixtures {
		devices, _ := filepath.Abs(f)
		env := []string{"PATH=" + path, "LC_ALL=C", "STUB_LOG=" + filepath.Join(t.TempDir(), "log"), "STUB_DEVICES=" + devices}
		run := func(shell, script string) []string {
			cmd := exec.Command(shell)
			cmd.Stdin = strings.NewReader(script)
			cmd.Env = env
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s %s: %v\n%s", shell, f, err, out)
			}
			var disks []string
			for _, l := range strings.Split(string(out), "\n") {
				if l != "" {
					disks = append(disks, l)
				}
			}
			return disks
		}
		installer := run(bash, strings.Join(section, "\n")+"\nprintf '%s\\n' \"${all_disks[@]}\"\n")
		wipe := run("/bin/sh", wipeRule+"printf '%s\\n' \"$disks\"\n")
		name := strings.TrimSuffix(filepath.Base(f), ".lsblk")
		if w, ok := want[name]; ok && !slices.Equal(wipe, w) {
			t.Errorf("%s: the wipe takes %q, want %q", name, wipe, w)
		}
		if name == "many" && len(wipe) != MaxWipeDisks+1 {
			t.Errorf("many: %d disks", len(wipe))
		}
		if !slices.Equal(slices.Sorted(slices.Values(installer)), slices.Sorted(slices.Values(wipe))) {
			t.Errorf("%s: install.sh takes %q, the wipe %q", name, installer, wipe)
		}
	}
}

func TestWipeScriptText(t *testing.T) {
	script := WipeScript(SysRoot)
	if first, _, _ := strings.Cut(script, "\n"); first != WipeHead {
		t.Errorf("first line %q", first)
	}
	if !strings.Contains(script, "\nSYS=/sys\n") || !strings.Contains(WipeScript("/tmp/a b"), "\nSYS='/tmp/a b'\n") {
		t.Errorf("sysfs")
	}
	if !strings.Contains(script, `[ "$n" -le `+fmt.Sprint(MaxWipeDisks)+` ]`) {
		t.Errorf("the script's bound is not MaxWipeDisks")
	}
	// what finds what starts a system is that of install/erase.sh, as it is
	// there
	starters := wipeStarters()
	for _, name := range []string{"partitions() {", "crc() {", "mbr() {", "numbers='", "starters() {"} {
		if strings.Count(script, "\n"+name) != 1 || !strings.Contains(starters, "\n"+name) {
			t.Errorf("%s is not in the script, or not once", name)
		}
	}
	if !strings.Contains(scripts.Erase, starters) || strings.Contains(starters, "disarm") || strings.Contains(script, "__") {
		t.Errorf("the part of install/erase.sh:\n%s", starters)
	}
	// no command runs before the whole is read
	if !strings.HasSuffix(script, "\nump_wipe </dev/null\n") {
		t.Errorf("the script's end")
	}
	if _, err := os.Stat("/bin/sh"); err == nil {
		if out, err := exec.Command("/bin/sh", "-n", "-c", script).CombinedOutput(); err != nil {
			t.Errorf("sh -n: %v\n%s", err, out)
		}
	}
}

func TestParseWipe(t *testing.T) {
	d := WipeDisk{Path: "/dev/sda", Size: 1000204886016, Model: "Samsung SSD 870", Serial: "S6P7NF0T", Signatures: SignaturesRemoved, Discard: DiscardDone}
	out := "==> wiped\n" + WipeCountLine(2) + "\nump-wipe: something\n" + WipeDiskLine(d) + "\n" + WipeDiskLine(WipeDisk{Path: "/dev/sdb", Signatures: SignaturesFailed, Discard: DiscardFailed}) + "\r\n"
	disks, err := ParseWipe(out)
	if err != nil || len(disks) != 2 || disks[0] != d || disks[1].Path != "/dev/sdb" || disks[1].Model != "" {
		t.Errorf("%+v %v", disks, err)
	}
	if WipedLine(d) != "==> wiped /dev/sda 931.5G Samsung SSD 870: signatures removed; discarded" {
		t.Errorf("WipedLine: %s", WipedLine(d))
	}
	// a model with what a line cannot carry
	odd := d
	odd.Model = "a\tb\nc" + strings.Repeat("ü", 40)
	disks, err = ParseWipe(WipeCountLine(1) + "\n" + WipeDiskLine(odd))
	if err != nil || len(disks[0].Model) > MaxWipeField || strings.ContainsAny(disks[0].Model, "\t\n") || !strings.HasPrefix(disks[0].Model, "a b c") {
		t.Errorf("an odd model: %+v %v", disks, err)
	}
	line := func(f ...string) string { return strings.Join(append([]string{wipeDiskTag}, f...), "\t") }
	for name, out := range map[string]string{
		"nothing":               "",
		"no count":              WipeDiskLine(d),
		"count twice":           WipeCountLine(1) + "\n" + WipeCountLine(1) + "\n" + WipeDiskLine(d),
		"count zero":            wipeCountTag + "\t0",
		"count too large":       WipeCountLine(MaxWipeDisks + 1),
		"count not a num":       wipeCountTag + "\tx",
		"fewer disks":           WipeCountLine(2) + "\n" + WipeDiskLine(d),
		"more disks":            WipeCountLine(1) + "\n" + WipeDiskLine(d) + "\n" + line("/dev/sdb", "1", "removed", "done", "", ""),
		"a disk twice":          WipeCountLine(2) + "\n" + WipeDiskLine(d) + "\n" + WipeDiskLine(d),
		"fields missing":        WipeCountLine(1) + "\n" + line("/dev/sda", "1", "removed", "done"),
		"no path":               WipeCountLine(1) + "\n" + line("sda", "1", "removed", "done", "", ""),
		"a long path":           WipeCountLine(1) + "\n" + line("/dev/"+strings.Repeat("s", 40), "1", "removed", "done", "", ""),
		"a path not UTF-8":      WipeCountLine(1) + "\n" + line("/dev/\xffa", "1", "removed", "done", "", ""),
		"a path JSON escapes":   WipeCountLine(1) + "\n" + line("/dev/sd<a", "1", "removed", "done", "", ""),
		"a path with a quote":   WipeCountLine(1) + "\n" + line(`/dev/sd"a`, "1", "removed", "done", "", ""),
		"a path with a control": WipeCountLine(1) + "\n" + line("/dev/sd\x1ba", "1", "removed", "done", "", ""),
		"size":                  WipeCountLine(1) + "\n" + line("/dev/sda", "1T", "removed", "done", "", ""),
		"negative size":         WipeCountLine(1) + "\n" + line("/dev/sda", "-1", "removed", "done", "", ""),
		"signatures":            WipeCountLine(1) + "\n" + line("/dev/sda", "1", "gone", "done", "", ""),
		"discard":               WipeCountLine(1) + "\n" + line("/dev/sda", "1", "removed", "yes", "", ""),
		"cut short at the":      WipeCountLine(3) + "\n" + WipeDiskLine(d) + "\n",
	} {
		if disks, err := ParseWipe(out); err == nil {
			t.Errorf("%s read: %+v", name, disks)
		}
	}
	// the paths a kernel gives disks read
	for _, p := range []string{"/dev/nvme0n1", "/dev/sda", "/dev/vdb", "/dev/xvda", "/dev/mmcblk0", "/dev/cciss/c0d0", "/dev/my_disk.1+a:b-c"} {
		if disks, err := ParseWipe(WipeCountLine(1) + "\n" + line(p, "1", "removed", "done", "", "")); err != nil || disks[0].Path != p {
			t.Errorf("%s: %+v %v", p, disks, err)
		}
	}
	for b, want := range map[int64]string{0: "0B", 1023: "1023B", 1024: "1K", 1536: "1.5K", 40 << 30: "40G", 512110190592: "476.9G", 4000787030016: "3.6T"} {
		if got := WipeSize(b); got != want {
			t.Errorf("WipeSize(%d) = %s, want %s", b, got, want)
		}
	}
}
