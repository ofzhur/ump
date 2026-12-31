// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/disks"
)

// TestErase: the provider's rescue system plays the script of an erase, and
// keeps to what a true one does: which disk is meant, one erase at a time,
// and that a record comes first.
func TestErase(t *testing.T) {
	type wipe struct {
		Started bool `json:"started"`
	}
	type cp struct {
		Step string `json:"step"`
		Wipe *wipe  `json:"wipe,omitempty"`
	}
	m, c := inRescue(t, Options{Erase: EraseAnswer{Looks: 1}})
	ask := func(r iinst.EraseRequest) iinst.EraseAnswer {
		t.Helper()
		script, err := iinst.EraseScript(r)
		if err != nil {
			t.Fatal(err)
		}
		out, status := run(t, c, iinst.EraseCommand, []byte(script))
		a, err := iinst.ParseErase(out)
		if err != nil || (status != 0) != (a.Refused != "") {
			t.Fatalf("%v, status %d: %q", err, status, out)
		}
		return a
	}
	s := m.Disks()
	disk := func(i int) iinst.EraseDisk {
		var ids []string
		for _, id := range s.Disks[i].IDs {
			if id.Kind != disks.IDTable && id.Kind != disks.IDNamespace {
				ids = append(ids, id.Value)
			}
		}
		return iinst.EraseDisk{Key: s.Disks[i].Name, Name: s.Disks[i].Name, Mark: iinst.EraseMark(ids), Size: s.Disks[i].Size, Phase: iinst.EraseWaiting}
	}
	if a := ask(iinst.EraseRequest{Op: iinst.EraseStatus}); a.State != iinst.EraseNone {
		t.Errorf("before: %+v", a)
	}
	a := ask(iinst.EraseRequest{Op: iinst.EraseLook, Disks: []iinst.EraseDisk{disk(0), disk(1)}})
	if f := a.Found["nvme0n1"]; !f.Known || f.First != iinst.FirstTable || f.Table != s.Disks[0].Table || len(f.Places) == 0 {
		t.Errorf("the disk with a system: %+v", f)
	}
	if f := a.Found["sda"]; f.Known || f.First != iinst.FirstZero {
		t.Errorf("the blank disk: %+v", f)
	}
	// another disk than the one that is meant
	other := disk(1)
	other.Mark = "id:other"
	if a := ask(iinst.EraseRequest{Op: iinst.EraseStart, Run: "r1", Record: "{}", Disks: []iinst.EraseDisk{other}}); !strings.Contains(a.Refused, "sda is not the disk") || m.Count("erase") != 0 {
		t.Errorf("another disk: %+v", a)
	}
	m.Record(cp{Step: "in-rescue"})
	a = ask(iinst.EraseRequest{Op: iinst.EraseStart, Run: "r1", Record: "{}", Disks: []iinst.EraseDisk{disk(0)}})
	if a.State != iinst.EraseRunning || a.Run != "r1" || a.Record != "{}" || len(a.Disks) != 1 || !a.Disks[0].Cut || m.Count("erase") != 1 {
		t.Errorf("the start: %+v", a)
	}
	if got := m.Problems(); !slices.Equal(got, []string{"erase while the last record is at in-rescue, without the wipe started"}) {
		t.Errorf("problems: %q", got)
	}
	if a = ask(iinst.EraseRequest{Op: iinst.EraseStart, Run: "r2", Record: "{}", Disks: []iinst.EraseDisk{disk(1)}}); a.Run != "r1" || m.Count("erase") != 1 {
		t.Errorf("a second start: %+v", a)
	}
	if now := m.Disks(); now.Disks[0].Table != "" || len(now.Systems) != 0 || now.Word() == disks.Blank {
		t.Errorf("half-way: %s, %+v", now.Word(), now.Systems)
	}
	if a = ask(iinst.EraseRequest{Op: iinst.EraseStatus}); a.State != iinst.EraseRunning {
		t.Errorf("the first look: %+v", a)
	}
	if a = ask(iinst.EraseRequest{Op: iinst.EraseStatus}); a.State != iinst.EraseEnded || a.Disks[0].Phase != iinst.EraseDone {
		t.Errorf("the second look: %+v", a)
	}
	if now := m.Disks(); now.Word() != disks.Blank {
		t.Errorf("at the end: %s", now.Word())
	}
	// a start that comes late: after an erase of somebody else, and after
	// one that was stopped
	if a = ask(iinst.EraseRequest{Op: iinst.EraseStart, Run: "r3", Record: "{}", Disks: []iinst.EraseDisk{disk(1)}}); a.Run != "r1" || a.State != iinst.EraseEnded || m.Count("erase") != 1 {
		t.Errorf("a start from before the erase: %+v", a)
	}
	turn := a.Turn
	if a = ask(iinst.EraseRequest{Op: iinst.EraseStart, Turn: turn, Run: "r4", Record: "{}", Disks: []iinst.EraseDisk{disk(1)}}); a.Run != "r4" || m.Count("erase") != 2 {
		t.Errorf("another erase: %+v", a)
	}
	if a = ask(iinst.EraseRequest{Op: iinst.EraseStop}); !a.Free {
		t.Errorf("the stop: %+v", a)
	}
	if a = ask(iinst.EraseRequest{Op: iinst.EraseStart, Turn: turn, Run: "r5", Record: "{}", Disks: []iinst.EraseDisk{disk(1)}}); a.Refused == "" || m.Count("erase") != 2 {
		t.Errorf("a start from before the stop: %+v", a)
	}
	m.Reset()
	if m.System() == SystemRunning {
		t.Error("the erased system starts")
	}
}

// inRescue is a machine in its provider's rescue system, and a login there.
func inRescue(t *testing.T, opts Options) (*Machine, *ssh.Client) {
	t.Helper()
	m, key := start(t, opts), newKey(t)
	keys, err := m.Arm([]string{line(key.PublicKey())})
	if err != nil {
		t.Fatal(err)
	}
	m.Reset()
	c, err := login(t, m, 22, "root", key, ssh.FixedHostKey(keys[0]), ssh.KeyAlgoED25519)
	if err != nil {
		t.Fatal(err)
	}
	return m, c
}
