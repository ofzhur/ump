// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"strings"
	"testing"
)

func TestCheckHostname(t *testing.T) {
	for _, good := range []string{"a", "web-01", "prod-web-01.example.net", "x1-y2", "0.example", strings.Repeat("a", 63) + ".example", strings.Repeat("a.", 126) + "a"} {
		if err := CheckHostname(good); err != nil {
			t.Errorf("CheckHostname(%q): %v", good, err)
		}
	}
	for _, bad := range []string{"", "Web-01", "web_01", ".web", "web-", "-web", "web..01", "a b", "web.", strings.Repeat("a", 64), strings.Repeat("a.", 127) + "a"} {
		if err := CheckHostname(bad); err == nil || !strings.Contains(err.Error(), "invalid name") {
			t.Errorf("CheckHostname(%q) = %v; want an invalid name", bad, err)
		}
	}
}

func TestPTRName(t *testing.T) {
	for in, want := range map[string]string{
		"web-01.example.net":  "web-01.example.net",
		"web-01.example.net.": "web-01.example.net",
		"web-01":              "web-01",
	} {
		if got, err := PTRName(in); err != nil || got != want {
			t.Errorf("PTRName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", ".", "web-01.example.net..", "Web-01.example.net", "web_01.example.net", "web 01"} {
		if got, err := PTRName(bad); err == nil {
			t.Errorf("PTRName(%q) = %q; want an error", bad, got)
		}
	}
}
