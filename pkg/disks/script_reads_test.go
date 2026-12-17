// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestScriptBrokenReadings: the samples of a disk are read twice, once to
// count and once for the checksum. Whichever reading fails, stops early or
// hangs, a disk with something on it is never blank, and no checksum is
// that of a part.
func TestScriptBrokenReadings(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		for name, how := range map[string]string{
			"fails":         "exit 1",
			"stops early":   "head -c 1000000 /dev/zero; exit 1",
			"ends too soon": "head -c 1000000 /dev/zero; exit 0",
			"hangs":         "exec sleep 1000",
		} {
			m := newMachine(t)
			m.put("sdb", 2<<20)
			m.disk("sdc", 6<<11, nil)
			sums := map[string]string{}
			for _, n := range []string{"sdb", "sdc"} {
				b, err := os.ReadFile(m.path("dev/" + n))
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256(b)
				sums[n] = hex.EncodeToString(sum[:])
			}
			for nth := 1; nth <= 2; nth++ {
				os.Remove(m.path("read-sdb"))
				os.Remove(m.path("read-sdc"))
				m.real("dd", fmt.Sprintf(`
for n in sdb sdc; do
	case "$*" in
	*"/dev/$n "*)
		echo >>"%s/read-$n"
		if [ $(wc -l <"%[1]s/read-$n") -eq %d ]; then %s; fi ;;
	esac
done`, m.root, nth, how))
				o := Options{}
				if name == "hangs" {
					m.withTimeout()
					o.Limit = 6 * time.Second
				}
				s := m.look(shell, o)
				full, empty := diskNamed(t, s, "sdb"), diskNamed(t, s, "sdc")
				if full.Word != CannotTell || s.Word() == OldSystem || s.Word() == Blank {
					t.Errorf("reading %d %s: the disk with a byte on it is %s, the server %s", nth, name, full.Word, s.Word())
				}
				if nth == 1 && empty.Word == Blank {
					t.Errorf("reading %d %s: a disk that was not read whole is %s", nth, name, empty.Word)
				}
				if nth > 1 && name != "hangs" && empty.Word != Blank {
					t.Errorf("reading %d %s: the empty disk is %s\n%s", nth, name, empty.Word, show(s))
				}
				// a dd that says it came to the end is believed: the count
				// comes from the first reading, whatever the checksum is of
				for _, d := range []*Disk{full, empty} {
					if d.Samples != "" && d.Samples != sums[d.Name] && !(name == "ends too soon" && nth == 2) {
						t.Errorf("reading %d %s: %s has the checksum %s", nth, name, d.Name, d.Samples)
					}
				}
			}
		}
	})
}

// TestScriptBrokenChecksums: a sha256sum that does not run, or says
// nothing, proves nothing.
func TestScriptBrokenChecksums(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.put("sdb", 2<<20)
		m.disk("sdc", 6<<11, nil)
		for _, how := range []string{"exit 127", "cat >/dev/null", "echo " + noSum + " -; cat >/dev/null"} {
			m.program("sha256sum", how)
			s := m.look(shell, Options{})
			if d := diskNamed(t, s, "sdb"); d.Word != CannotTell || s.Word() != CannotTell {
				t.Errorf("%s: the disk is %+v, the server %s", how, d, s.Word())
			}
			for _, d := range s.Disks {
				if d.Samples != "" {
					t.Errorf("%s: %s has the checksum %q", how, d.Name, d.Samples)
				}
			}
		}
	})
}

// TestScriptTables: of a disk with a partition table but no partitions all
// is read but the table's own places: a partition that was deleted leaves
// what was in it.
func TestScriptTables(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.program("blkid", `
case $1 in -V) echo "blkid from util-linux 2.41"; exit ;; esac
case $4 in
*/sda1) printf 'ID_FS_TYPE=ext4\n' ;;
*/sdb) exit 2 ;;
*) printf 'ID_PART_TABLE_TYPE=gpt\n' ;;
esac`)
		const size = 200 << 20
		for name, at := range map[string]int64{"sdc": -1, "sdd": 1 << 20, "sde": size - 1<<20 - 1, "sdf": size / 2} {
			m.disk(name, size/512, nil)
			m.put(name, 512)
			m.put(name, 1<<20-1)
			m.put(name, size-1<<20)
			m.put(name, size-1)
			if at >= 0 {
				m.put(name, at)
			}
		}
		// one whose end cannot be read, and two that hold little but a table
		m.disk("sdg", size/512, nil)
		if err := os.Truncate(m.path("dev/sdg"), size-2<<20); err != nil {
			t.Fatal(err)
		}
		m.disk("sdh", 4<<11, nil)
		m.disk("sdi", 1<<11, nil)
		s := m.look(shell, Options{})
		for name, want := range map[string]string{"sdc": NoteTable, "sdd": NoteBytes, "sde": NoteBytes, "sdg": NoteUnread, "sdh": NoteTable, "sdi": NoteUnread} {
			d := diskNamed(t, s, name)
			found := ""
			for _, n := range s.Notes {
				if n.Key == d.Key || strings.HasPrefix(n.Text, name+" ") {
					found = n.Code
				}
			}
			if found != want || d.Word != CannotTell || d.Samples != "" {
				t.Errorf("%s has the note %q, not %q: %+v", name, found, want, d)
			}
		}
		if s.Word() != CannotTell {
			t.Errorf("the server is %s", s.Word())
		}
	})
}

// TestScriptPipes: a named pipe in place of a file that the script reads
// does not hold it, nor does a file without an end to its first line.
func TestScriptPipes(t *testing.T) {
	files := []string{"etc/os-release", "etc/hostname", "etc/fstab", "etc/crypttab"}
	each(t, func(t *testing.T, shell []string) {
		for _, f := range files {
			m := newMachine(t)
			m.rescue(inMemory)
			m.pipe("old/" + f)
			s := m.look(shell, Options{Rescue: true})
			if noted(s, NoteLimit) != "" || len(s.Systems) != 1 || !hasFolder(thingNamed(t, s, "sda1"), "/var/lib/mysql") {
				t.Errorf("a pipe as %s: %s\n%s", f, s.Word(), show(s))
			}
			if n := strings.Count(m.called(), "\numount "); n != 1 {
				t.Errorf("a pipe as %s: %d times taken back", f, n)
			}
		}
		m := newMachine(t)
		m.rescue(inMemory)
		m.write("old/etc/hostname", strings.Repeat("h", 5<<20))
		if s := m.look(shell, Options{Rescue: true}); len(s.Systems) != 1 || s.Systems[0].HostName != strings.Repeat("h", maxName) {
			t.Errorf("a long host name: %+v", s.Systems)
		}
		m = newMachine(t)
		for _, f := range files {
			m.pipe(f)
		}
		if s := m.look(shell, Options{}); noted(s, NoteLimit) != "" || s.Word() != OldSystem {
			t.Errorf("pipes in the system that runs: %s\n%s", s.Word(), show(s))
		}
	})
}

// TestScriptSlowDisks: a df that hangs does not hide the data on the root.
func TestScriptSlowDisks(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.withTimeout()
		m.write("var/lib/postgresql/data", strings.Repeat("x", 3<<20))
		m.program("df", "exec sleep 1000")
		s := m.look(shell, Options{})
		if s.Word() != HasData || !hasFolder(thingNamed(t, s, "sda1"), "/var/lib/postgresql") || noted(s, NoteLimit) != "" {
			t.Errorf("%s\n%s", s.Word(), show(s))
		}
	})
}

// TestScriptUnanswered: what waits in the kernel for a file system that
// does not answer takes no signal. The look goes on without it.
func TestScriptUnanswered(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		m.withTimeout()
		m.write("srv/x", "x")
		m.write("var/www/x", strings.Repeat("x", 3<<20))
		for _, p := range []string{"setsid", "kill"} {
			if path, err := exec.LookPath(p); err == nil {
				m.link("bin/"+p, path)
			}
		}
		// a process that no signal to du reaches holds its output. After it
		// a folder gets two seconds, which can be too few here
		m.real("du", `
case "$*" in
*/srv)
	if command -v setsid >/dev/null; then setsid sleep 900 & else set -m; sleep 900 & fi
	echo $! >"`+m.root+`/stray"
	exec sleep 1000 ;;
esac`)
		t.Cleanup(func() {
			text, _ := os.ReadFile(m.path("stray"))
			if pid, err := strconv.Atoi(strings.TrimSpace(string(text))); err == nil && pid > 1 {
				if p, err := os.FindProcess(pid); err == nil {
					p.Kill()
				}
			}
		})
		start := time.Now()
		s := m.look(shell, Options{})
		if d := time.Since(start); d > 10*time.Minute {
			t.Errorf("it took %v", d)
		}
		x := thingNamed(t, s, "sda1")
		if len(x.Folders) != 2 || !slices.Contains(x.Folders, Folder{"/srv", -1, true}) || !slices.ContainsFunc(x.Folders, func(f Folder) bool { return f.Path == "/var/www" && (f.Size == -1 || f.Size >= 3<<20) }) || noted(s, NoteLimit) != "" {
			t.Errorf("the folders are %+v\n%s", x.Folders, show(s))
		}
	})
}
