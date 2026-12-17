// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// folderPaths are the folders of a thing, sorted.
func folderPaths(x *Thing) []string {
	out := []string{}
	for _, f := range x.Folders {
		out = append(out, f.Path)
	}
	slices.Sort(out)
	return out
}

// TestScriptOtherMounts: a known folder where something else is mounted is
// known from the kernel's list alone. Touching an automount would mount
// its disk, and a server that does not answer would hold the look. Here
// each of those places is a link to a folder with data, so that one that
// was touched is in the answer.
func TestScriptOtherMounts(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.write("proc/self/mountinfo", `20 1 0:5 / /proc rw - proc proc rw
25 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
30 25 0:40 / /data rw,relatime shared:2 - autofs systemd-1 rw,fd=1,direct
31 25 0:41 / /srv rw - nfs4 192.0.2.7:/srv rw
32 25 0:42 / /mnt/my\040disk rw - fuse.sshfs user@192.0.2.7:/ rw
33 25 0:43 / /var/lib/redis rw - tmpfs tmpfs rw
34 25 8:1 /var/real /var/lib/redis rw - ext4 /dev/sda1 rw
35 25 0:44 / /var/lib/docker/x/merged rw - overlay overlay rw
`)
		m.write("var/trap/ibdata1", strings.Repeat("x", 3<<20))
		m.write("var/real/x", strings.Repeat("x", 3<<20))
		m.link("data", "var/trap")
		m.link("srv", "var/trap")
		m.link("mnt/my disk", "../var/trap")
		// links that lead there, by a long way round
		m.link("var/lib/mysql", "/data/.")
		m.link("var/lib/postgresql", "../../mnt/../mnt/my disk")
		m.link("var/lib/mongodb", "mongo")
		m.link("var/lib/mongo", "//srv")
		// and one that leads to a folder of the root
		m.link("var/www", "../var/lib/../real")
		m.link("var/lib/redis", "/var/real")
		m.link("var/lib/grafana", "grafana")
		m.write("var/lib/docker/x/y", strings.Repeat("x", 2<<20))
		for _, o := range []Options{{}, {Folders: true}} {
			s := m.look(shell, o)
			got := folderPaths(thingNamed(t, s, "sda1"))
			got = slices.DeleteFunc(got, func(p string) bool { return !slices.Contains(knownFolders, p) })
			if want := []string{"/var/lib/docker", "/var/lib/redis", "/var/www"}; !slices.Equal(got, want) {
				t.Errorf("the folders are %v, not %v", got, want)
			}
		}
	})
}

// TestScriptSubvolumes: du -x takes every subvolume of a btrfs for another
// file system. A container in one must not be measured as nothing.
func TestScriptSubvolumes(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.write("proc/self/mountinfo", `25 1 0:30 /@ / rw - btrfs /dev/sda1 rw,subvol=/@
20 25 0:5 / /proc rw - proc proc rw
26 25 0:30 /@home /home rw - btrfs /dev/sda1 rw,subvol=/@home
27 25 0:30 /@shop /srv/shop rw - btrfs /dev/sda1 rw,subvol=/@shop
28 25 0:50 / /srv/nfs rw - nfs 192.0.2.7:/ rw
29 25 0:51 / /var/lib/docker/overlay2/a/merged rw - overlay overlay rw
30 25 0:52 / /var/lib/kubelet/pods/b rw - tmpfs tmpfs rw
`)
		for _, d := range []string{"home", "srv/shop", "srv/nfs", "var/lib/machines/shop", "var/lib/docker/overlay2/a/merged", "var/lib/kubelet/pods/b"} {
			m.write(d+"/x", "x")
		}
		m.write("srv/y", strings.Repeat("x", 3<<20))
		m.real("du", "")
		m.program("find", `
case $1 in
*/docker) echo "$1/btrfs/subvolumes/c1" ;;
*/kubelet) exit 1 ;;
*/srv) echo /srv/shop ;;
esac`)
		s := m.look(shell, Options{})
		want := []Folder{{"/srv", 3 << 20, true}, {"/var/lib/docker", -1, true}, {"/var/lib/kubelet", -1, true}}
		got := thingNamed(t, s, "sda1").Folders
		for i := range got {
			got[i].Size = min(got[i].Size, 3<<20) // what the folders themselves take on top
		}
		if slices.SortFunc(got, func(a, b Folder) int { return strings.Compare(a.Path, b.Path) }); !slices.Equal(got, want) {
			t.Errorf("the folders are %+v, not %+v", got, want)
		}
		for _, call := range []string{"du -s -k " + m.root + "/var/lib/machines\n", "du -x -s -k " + m.root + "/srv\n", "du -s -k " + m.root + "/home\n"} {
			if !strings.Contains(m.called(), call) {
				t.Errorf("it did not call %q in\n%s", call, m.called())
			}
		}
		// without find nobody can tell
		os.Remove(m.path("bin/find"))
		if s = m.look(shell, Options{}); !slices.Contains(thingNamed(t, s, "sda1").Folders, Folder{"/srv", -1, true}) {
			t.Errorf("without find the folders are %+v", thingNamed(t, s, "sda1").Folders)
		}
	})
}

// TestScriptDefaultSubvolume: an openSUSE is mounted from a snapshot by
// itself, and its folders are subvolumes beside that.
func TestScriptDefaultSubvolume(t *testing.T) {
	const uuid = "aaaaaaaa-0000-4000-8000-000000000002"
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.rescue(inMemory)
		m.program("blkid", `
case $1 in -V) echo "blkid from util-linux 2.41"; exit ;; esac
case $4 in
*/sda1) printf 'ID_FS_UUID_ENC=`+uuid+`\nID_FS_TYPE=btrfs\n' ;;
*) exit 2 ;;
esac`)
		m.program("mount", `for d; do :; done
rmdir "$d"
case "$*" in
*,subvolid=5,*) cp -R "`+m.root+`/top" "$d"; at=/ ;;
*) at=/@/.snapshots/1/snapshot; cp -R "`+m.root+`/top$at" "$d" ;;
esac
echo "90 25 0:60 $at $d ro - btrfs /dev/sda1 ro" >>"`+m.root+`/proc/self/mountinfo"`)
		root := "top/@/.snapshots/1/snapshot/"
		m.write(root+"etc/os-release", "ID=opensuse-leap\nVERSION_ID=15.6\n")
		m.write(root+"etc/fstab", `UUID=`+uuid+` / btrfs defaults 0 0
UUID=`+uuid+` /var btrfs subvol=/@/var 0 0
/dev/disk/by-uuid/`+uuid+` /srv/ btrfs subvol=@/srv 0 0
UUID="`+strings.ToUpper(uuid)+`" /home btrfs subvol=/@/home,noatime 0 0
UUID=`+uuid+` /root btrfs subvolid=259 0 0
UUID=`+uuid+` /opt btrfs subvol=/@/opt 0 0
UUID=`+uuid+` /var/lib/mongo btrfs subvol=/@/my\040own 0 0
UUID=`+uuid+` /büro btrfs subvol=/@/opt 0 0
UUID=`+uuid+` /my\040shop btrfs subvol=/@/opt 0 0
UUID=`+uuid+` /[e-u]*/?ib btrfs subvol=/@/opt 0 0
UUID=`+uuid+` /var/log btrfs subvol=/@/var/log 0 0
UUID=aaaaaaaa-0000-4000-8000-000000000009 /data btrfs subvol=/data 0 0
`)
		m.write(root+"usr/lib/modules/6.4/modules.dep", "")
		m.write("top/@/srv/pg/x", strings.Repeat("x", 3<<20))
		m.write("top/@/home/x", "x")
		m.write("top/@/var/lib/mysql/x", strings.Repeat("x", 3<<20))
		// a link from one subvolume into another
		m.link("top/@/var/lib/postgresql", "/srv/pg")
		m.real("du", "")
		s := m.look(shell, Options{Rescue: true})
		x := thingNamed(t, s, "sda1")
		// where the subvolume is not known, what it holds is not either
		want := []string{"/[e-u]*/?ib", "/büro", "/my shop", "/opt", "/root", "/srv", "/var/lib/mongo", "/var/lib/mysql", "/var/lib/postgresql"}
		if got := folderPaths(x); !slices.Equal(got, want) || x.Role != RoleSystem || s.Systems[0].Name != "openSUSE Leap 15.6" {
			t.Errorf("the folders are %v, not %v\n%s", got, want, show(s))
		}
		for _, f := range x.Folders {
			if unknown := !slices.Contains([]string{"/srv", "/var/lib/mysql", "/var/lib/postgresql"}, f.Path); unknown != (f.Size < 0) || !f.Data {
				t.Errorf("the folder is %+v", f)
			}
		}
		called := m.called()
		if n := strings.Count(called, "\nmount "); n != 2 || n != strings.Count(called, "\numount ") || strings.Contains(called, "\ndu -x ") {
			t.Errorf("the calls are\n%s", called)
		}
	})
}

// TestScriptPlaces: a place where more of the root's btrfs is mounted may
// have any name. One with characters that the script does not give to other
// programs is named with its size unknown, and so is the first of those
// that are more than it measures.
func TestScriptPlaces(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		mounts := "25 1 0:30 /@ / rw - btrfs /dev/sda1 rw,subvol=/@\n"
		place := func(p string) { mounts += "26 25 0:30 /@x " + p + " rw - btrfs /dev/sda1 rw,subvol=/@x\n" }
		for i := range 19 {
			place(fmt.Sprintf("/mnt/m%d", i))
			m.write(fmt.Sprintf("mnt/m%d/x", i), "x")
		}
		for _, p := range []string{"/mnt/last", "/büro", `/my\040shop`, "/srv/büro", "/var/log"} {
			place(p)
		}
		m.write("mnt/last/x", strings.Repeat("x", 3<<20))
		m.write("büro/x", "x")
		m.program("find", "")
		m.write("proc/self/mountinfo", mounts)
		s := m.look(shell, Options{})
		got := map[string]bool{}
		for _, f := range thingNamed(t, s, "sda1").Folders {
			if f.Data && f.Path != "/mnt/last" && f.Size != -1 {
				t.Errorf("the folder is %+v", f)
			}
			got[f.Path] = f.Data
		}
		if want := map[string]bool{"/mnt/last": true, "/büro": true, "/my shop": true, "/srv/büro": true}; !maps.Equal(got, want) || s.Word() != HasData || noted(s, NoteCut) != "" {
			t.Errorf("the folders are %v\n%s", got, show(s))
		}
		// with one more than 64, and nothing in any
		mounts = "25 1 0:30 /@ / rw - btrfs /dev/sda1 rw,subvol=/@\n"
		for i := range 64 {
			place(fmt.Sprintf("/n%d", i))
		}
		m.write("proc/self/mountinfo", mounts)
		if s = m.look(shell, Options{}); s.Word() != OldSystem || noted(s, NoteCut) != "" {
			t.Errorf("64 places: %s\n%s", s.Word(), show(s))
		}
		place("/n64")
		place("/n65")
		m.write("proc/self/mountinfo", mounts)
		if s = m.look(shell, Options{}); s.Word() != HasData || noted(s, NoteCut) == "" || !slices.Equal(folderPaths(thingNamed(t, s, "sda1")), []string{"/n64"}) {
			t.Errorf("66 places: %s\n%s", s.Word(), show(s))
		}
	})
}

// TestScriptMountedBtrfs: the number that the mounts show for a btrfs is
// that of no disk. One that somebody mounted in the rescue system is left
// alone all the same: set read-only, it would fail under his hands.
func TestScriptMountedBtrfs(t *testing.T) {
	const uuid = "bbbbbbbb-0000-4000-8000-000000000002"
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.rescue("20 1 0:5 / /proc rw - proc proc rw\n25 1 0:30 / / rw - tmpfs tmpfs rw\n90 25 0:58 / /mnt/x rw - btrfs /dev/sdb rw\n")
		m.program("blkid", `
case $1 in -V) echo "blkid from util-linux 2.41"; exit ;; esac
case $4 in
*/sda1) printf 'ID_FS_UUID_ENC=aaaaaaaa-0000-4000-8000-000000000002\nID_FS_TYPE=btrfs\n' ;;
*/sdb) printf 'ID_FS_UUID_ENC=`+uuid+`\nID_FS_TYPE=btrfs\n' ;;
*) exit 2 ;;
esac`)
		m.write("sys/fs/btrfs/features/x", "")
		m.write("sys/fs/btrfs/"+uuid+"/label", "")
		s := m.look(shell, Options{Rescue: true})
		if x := thingNamed(t, s, "sdb"); !x.Mounted || x.Role != RoleData || s.Word() != HasData || len(s.Systems) != 1 {
			t.Errorf("%s\n%s", s.Word(), show(s))
		}
		called := m.called()
		for _, line := range strings.Split(called, "\n") {
			if writers.MatchString(line) && strings.Contains(line, "/sdb") {
				t.Errorf("it called %q", line)
			}
		}
		// the other one is nobody's
		if n := strings.Count(called, "\nmount "); n != 1 || !strings.Contains(called, "blockdev --setro "+m.root+"/dev/sda1\n") {
			t.Errorf("%d times mounted:\n%s", n, called)
		}
	})
}
