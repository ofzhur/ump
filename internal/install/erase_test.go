// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

var eraseJob = EraseRequest{
	Op: EraseStart, Run: "0123456789abcdef", Turn: 3, Record: `{"format":1,"disks":[]}`,
	Disks: []EraseDisk{
		{Key: "d0123456789", Name: "nvme0n1", Mark: EraseMark([]string{"eui.0025-388B", "S675 NX0T"}), Size: 512110190592, Known: true, Phase: EraseWaiting, Small: [][2]int64{{2048, 2048}, {8404992, 204800}}, Places: []int64{1280, 5000000000}},
		{Key: "k2", Name: "vda", Mark: "table:0c3b1d5e-6f70-4812-93a4-b5c6d7e8f901", Size: 20 << 30, Phase: EraseZeros, From: 1 << 30},
		{Key: "k3", Name: "vdb", Mark: "-", Size: 20 << 30, Phase: EraseWaiting},
	},
}

func TestEraseRequest(t *testing.T) {
	if got := eraseJob.Disks[0].Mark; got != "id:eui0025388b,s675nx0t" {
		t.Errorf("a mark: %q", got)
	}
	script, err := EraseScript(eraseJob)
	if err != nil {
		t.Fatal(err)
	}
	back, ok := ReadEraseRequest(script)
	if !ok || !reflect.DeepEqual(back, eraseJob) {
		t.Errorf("read back: %v\n%+v\nnot\n%+v", ok, back, eraseJob)
	}
	look := eraseJob
	look.Op, look.Run, look.Record = EraseLook, "", ""
	if script, err = EraseScript(look); err != nil {
		t.Fatal(err)
	}
	if back, ok = ReadEraseRequest(script); !ok || len(back.Disks) != 3 || back.Disks[1].Mark != look.Disks[1].Mark || back.Disks[1].Phase != "" {
		t.Errorf("a look: %v %+v", ok, back)
	}
	for _, other := range []string{"", "# another script\n", WipeScript(SysRoot), script[:len(script)-1], strings.Replace(script, "\nturn=", "\nturns=", 1)} {
		if _, ok := ReadEraseRequest(other); ok {
			t.Errorf("a request was read out of %.40q", other)
		}
	}
	// what would end a quote, or is no name of a disk
	for name, change := range map[string]func(r *EraseRequest){
		"record": func(r *EraseRequest) { r.Record = "it's" },
		"lines":  func(r *EraseRequest) { r.Record = "a\nb" },
		"run":    func(r *EraseRequest) { r.Run = "a b" },
		"key":    func(r *EraseRequest) { r.Disks[0].Key = "a b" },
		"name":   func(r *EraseRequest) { r.Disks[0].Name = "../sda" },
		"mark":   func(r *EraseRequest) { r.Disks[0].Mark = "id:" },
		"size":   func(r *EraseRequest) { r.Disks[0].Size = 0 },
	} {
		r := eraseJob
		r.Disks = append([]EraseDisk{}, eraseJob.Disks...)
		change(&r)
		if _, err := EraseScript(r); err == nil {
			t.Errorf("%s: a script was made", name)
		}
	}
}

// TestEraseScriptCut: a script that did not come whole does nothing at all:
// neither a tool is run nor anything written.
func TestEraseScriptCut(t *testing.T) {
	script, err := EraseScript(eraseJob)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2, 3, 4, 10} {
		cmd := exec.Command("/bin/sh", "-s")
		// (without a PATH: whatever it ran would complain)
		cmd.Env = []string{"PATH=/nonexistent"}
		cmd.Stdin = strings.NewReader(script[:len(script)*n/11])
		out, _ := cmd.Output()
		if len(out) > 0 {
			t.Errorf("%d of 11 parts say %q", n, out)
		}
	}
}

func TestParseErase(t *testing.T) {
	for name, a := range map[string]EraseAnswer{
		"refused": {Refused: "flock is missing in this system"},
		"look": {Found: map[string]EraseFound{
			"0": {Known: true, First: FirstTable, Table: "0c3b1d5e-6f70-4812-93a4-b5c6d7e8f901", Small: [][2]int64{{34, 2048}}, Places: []int64{1, 2}},
			"1": {First: FirstUnread, Unread: true},
			"2": {First: FirstData, Table: "0c3b1d5e-6f70-4812-93a4-b5c6d7e8f902"},
		}},
		"none":     {State: EraseNone, Turn: 2},
		"starting": {State: EraseStarting, Turn: 2, Since: 75, Waits: "umount of /mnt/a b"},
		"busy":     {Waits: "umount of /mnt/a b"},
		"running": {State: EraseRunning, Run: "a1", Record: `{"format":1}`, Disks: []EraseAt{
			{Key: "k1", Name: "sda", Phase: EraseZeros, Bytes: 1 << 40, Cut: true},
			{Key: "k2", Name: "sdb", Phase: EraseFailed, Reason: "it cannot be written: Input/output error"},
		}},
		"over":    {State: EraseEnded, Run: "a1"},
		"cut off": {State: EraseCutOff, Run: "a1"},
		"free":    {Free: true},
	} {
		if a.Found == nil && a.Refused == "" {
			a.Found = map[string]EraseFound{}
		}
		got, err := ParseErase("Welcome to the rescue system\n" + a.String() + "bye\n")
		if a.Refused != "" {
			got.Found = nil
		}
		if err != nil || !reflect.DeepEqual(got, a) {
			t.Errorf("%s: %v\n%+v\nnot\n%+v", name, err, got, a)
		}
	}
	const tag = "ump-erase\t"
	for _, out := range []string{
		"", "Welcome\n", tag + "run none\n", tag + "refused \n",
		tag + "run a1 walking\n" + tag + "end\n",
		tag + "look 0 1 zero - 1:2,x -\n" + tag + "end\n",
		tag + "look 0 1 full - - -\n" + tag + "end\n",
		tag + "disk k1 sda done -1 1\n" + tag + "end\n",
		tag + "disk k1 sda gone 1 1\n" + tag + "end\n",
		tag + "disk k1 ../sda done 1 1\n" + tag + "end\n",
	} {
		if a, err := ParseErase(out); err == nil {
			t.Errorf("%q reads as %+v", out, a)
		} else if strings.Contains(err.Error(), "sda") || strings.Contains(err.Error(), "walking") {
			t.Errorf("the error repeats the answer: %v", err)
		}
	}
	// (a disk may stop, and whatever ended it said nothing)
	if a, err := ParseErase(tag + "run a1 ended stopped\n" + tag + "end\n"); err != nil || a.State != EraseCutOff {
		t.Errorf("%+v %v", a, err)
	}
}

func TestEraseBlank(t *testing.T) {
	for _, c := range []struct {
		found EraseFound
		blank bool
	}{
		{EraseFound{First: FirstZero}, true},
		{EraseFound{First: FirstZero, Table: "0c3b1d5e-6f70-4812-93a4-b5c6d7e8f901", Small: [][2]int64{{34, 2048}}}, true},
		{EraseFound{First: FirstZero, Places: []int64{5}}, false},
		{EraseFound{First: FirstZero, Unread: true}, false},
		{EraseFound{First: FirstData}, false},
		{EraseFound{First: FirstUnread, Unread: true}, false},
	} {
		if got := c.found.Blank(); got != c.blank {
			t.Errorf("%+v: %v", c.found, got)
		}
	}
}
