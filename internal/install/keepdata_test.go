// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"slices"
	"strings"
	"testing"
)

func TestHaltCommand(t *testing.T) {
	for _, c := range []struct {
		freebsd, sudo bool
		want          string
	}{
		{false, false, "systemctl halt || shutdown -H now"},
		{false, true, "sudo -n sh -c 'systemctl halt || shutdown -H now'"},
		{true, false, "shutdown -h now"},
		{true, true, "sudo -n sh -c 'shutdown -h now'"},
	} {
		if got := HaltCommand(c.freebsd, c.sudo); got != c.want {
			t.Errorf("freebsd %v, sudo %v: %s", c.freebsd, c.sudo, got)
		}
	}
}

func TestKeepOptions(t *testing.T) {
	if got := (KeepOptions{}).Args(); !slices.Equal(got, []string{"--keep-data"}) {
		t.Errorf("without options: %q", got)
	}
	got := KeepOptions{Root: "UUID=x:@", KeepRoot: true, Format: []string{"/srv", "/opt"}}.Args()
	if want := "--keep-data --root UUID=x:@ --keep-root --format /srv --format /opt"; strings.Join(got, " ") != want {
		t.Errorf("with options: %q", got)
	}
}

func TestKeepPlan(t *testing.T) {
	p, err := ParseKeepPlan([]byte(`{"version":1,"refused":"several","candidates":[{"device":"/dev/sda2","system":"Debian 12","hostname":"a"},{"device":"/dev/sdb2","subvolume":"@"}],"root":{"device":"/dev/sdb2","subvolume":"@"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := p.CandidateNames(); !slices.Equal(got, []string{"/dev/sda2 (Debian 12, a)", "/dev/sdb2:@"}) {
		t.Errorf("the candidates are %q", got)
	}
	if p.RootName() != "/dev/sdb2:@" || p.Refused != "several" {
		t.Errorf("the plan is %+v", p)
	}
	if _, err := ParseKeepPlan([]byte("bash: no")); err == nil {
		t.Error("what is no JSON was read")
	}
}
