// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

// lvm gives the machine a physical volume on its second disk, and reports
// of LVM that say what the texts print.
func (m *machine) lvm(pvs, vgs, lvs string) {
	m.t.Helper()
	m.program("blkid", `
case $1 in -V) echo "blkid from util-linux 2.41"; exit ;; esac
case $4 in
*/sda1) printf 'ID_FS_UUID_ENC=aaaaaaaa-0000-4000-8000-000000000002\nID_FS_TYPE=ext4\n' ;;
*/sdb) printf 'ID_FS_UUID_ENC=p1\nID_FS_TYPE=LVM2_member\n' ;;
*/dm-*) printf 'ID_FS_TYPE=ext4\n' ;;
*) exit 2 ;;
esac`)
	m.program("pvs", pvs)
	m.program("vgs", vgs)
	m.program("lvs", lvs)
}

// TestScriptWordsOfLVM: LVM writes some of what it has to say between its
// rows. That does not make the look fail, but a report with such a line may
// lack a row: it does not count as whole.
func TestScriptWordsOfLVM(t *testing.T) {
	const words = `echo "  Retrying metadata scan."; `
	const pvs, vgs, lvs = `echo "  p1|g1|a--|/dev/sdb"`, `echo "  g1|100|0|0|data"`, `echo "  g1|v1|100|linear|||pg||/dev/sdb(0)"`
	each(t, func(t *testing.T, shell []string) {
		m := newMachine(t)
		for name, c := range map[string]struct {
			pvs, vgs, lvs, ran string
			unlisted           bool
		}{
			"nothing but rows": {pvs + "; echo", vgs, lvs, "ran\tpvs\t0\n", false},
			"before a row":     {words + pvs, vgs, words + lvs, "ran\tpvs\t1\n", true},
			"after the rows":   {pvs, vgs, lvs + "; " + words, "ran\tlvs\t1\n", true},
			"and it failed":    {pvs, words + vgs + "; exit 5", lvs, "ran\tvgs\t5\n", true},
		} {
			m.lvm(c.pvs, c.vgs, c.lvs)
			out := m.run(shell, Options{}, nil)
			s, err := Parse(testMarker, out)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if x := thingNamed(t, s, "data/pg"); x.Role != RoleClosed || s.Word() != HasData || !bytes.Contains(out, []byte(c.ran)) || (noted(s, NoteUnlisted) != "") != c.unlisted {
				t.Errorf("%s: %s\n%s", name, s.Word(), show(s))
			}
		}
		// and where the words are all there is
		m.lvm(words, words, words)
		if s := m.look(shell, Options{}); s.Word() != CannotTell || noted(s, NoteUnlisted) == "" || noted(s, NoteTool) == "" {
			t.Errorf("no rows: %s\n%s", s.Word(), show(s))
		}
		// a physical volume whose group is gone
		m.lvm(`echo "  p1||u--|/dev/sdb"`, "", "")
		if s := m.look(shell, Options{}); s.Word() != CannotTell || noted(s, NoteUnread) != "sdb is a part of a volume group whose metadata is missing or damaged" || noted(s, NoteUnlisted) != "" {
			t.Errorf("a group that is gone: %s\n%s", s.Word(), show(s))
		}
	})
}

// TestScriptManyVolumes: the names of the volumes of a cloud are long. More
// of them than an answer has room for are counted, and not cut off.
func TestScriptManyVolumes(t *testing.T) {
	each(t, func(t *testing.T, shell []string) {
		const uuid = "aaaaaaaa-0000-4000-8000-%012d"
		const active = 300
		m := newMachine(t)
		for i := range active {
			at := fmt.Sprintf("devices/virtual/block/dm-%d", i)
			m.block(fmt.Sprintf("dm-%d", i), at, 2048, map[string]string{"dev": fmt.Sprintf("254:%d", i), "dm/uuid": "LVM-" + strings.Repeat("g", 32) + fmt.Sprintf("%06d%020d%06d", i, 0, i),
				"dm/name": strings.ReplaceAll(fmt.Sprintf("cinder-volumes-volume-"+uuid, i), "-", "--"), "slaves/sdb/x": ""})
		}
		rows := func(n int) string {
			return fmt.Sprintf(`awk 'BEGIN {
	for (i = 0; i < %d; i++) {
		u = sprintf("aaaaaaaa-0000-4000-8000-%%012d", i)
		printf "  gggggg-gggg-gggg-gggg-gggg-gggg-gggggg|%%06d-0000-0000-0000-0000-0000-%%06d|10737418240|%%s\n", i, i,
			i %% 2 ? "linear||volume-" u "|_snapshot-" u "||volume-" u "(0)" : "linear|||volume-" u "||/dev/sdb(" i * 2560 ")"
	}
}'`, n)
		}
		const pvs, vgs = `echo "  p1|gggggg-gggg-gggg-gggg-gggg-gggg-gggggg|a--|/dev/sdb"`, `echo "  gggggg-gggg-gggg-gggg-gggg-gggg-gggggg|100|0|0|cinder-volumes"`
		for n, want := range map[int]string{
			5200: "5200 volumes: too many to list",
			4000: "4000 volumes: too many to list",
			// that many are listed, and are too many for a survey
			1000: "1000 volumes: too many to list",
		} {
			m.lvm(pvs, vgs, rows(n))
			out := m.run(shell, Options{}, nil)
			s, err := Parse(testMarker, out)
			if err != nil {
				t.Errorf("%d volumes: %v", n, err)
				continue
			}
			fit(t, s)
			if s.Word() != HasData || s.Sentence() != want {
				t.Errorf("%d volumes: %s: %s", n, s.Word(), s.Sentence())
			}
			if !bytes.Contains(out, []byte("\nran\tlvs\t0\n")) || bytes.Contains(out, []byte("\nlv\t")) != (n == 1000) {
				t.Errorf("%d volumes: the output of %d bytes has not what it should", n, len(out))
			}
			t.Logf("%d volumes: %d bytes", n, len(out))
		}
	})
}
