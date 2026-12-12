// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ofzhur/ump/internal/provider"
)

// TestExitCodeOfProviderErrors: an API error, and an action the provider
// accepted before waiting for it failed, end with the provider's exit
// status 4.
func TestExitCodeOfProviderErrors(t *testing.T) {
	rateLimit := &provider.APIError{Provider: "hetzner-cloud", Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "rate limit exceeded"}
	for _, c := range []struct {
		err  error
		want int
	}{
		{rateLimit, exitProvider},
		{fmt.Errorf("web-01: %w", provider.Accepted("hetzner-cloud", "reboot", "", rateLimit)), exitProvider},
		{errors.New("something else"), exitGeneric},
	} {
		if got := exitCodeFor(c.err); got != c.want {
			t.Errorf("%v: exit status %d, want %d", c.err, got, c.want)
		}
	}
}

// TestRebootAccepted: a reboot the provider accepted before waiting for
// it failed says so and ends with exit status 4; interrupted while
// waiting, it is an interruption that says the reboot went out.
func TestRebootAccepted(t *testing.T) {
	e := newTestEnv(t)
	e.write(testConfig)
	resetFakePower()
	defer resetFakePower()
	rateLimit := &provider.APIError{Provider: "fake", Status: http.StatusTooManyRequests, Message: "rate limit exceeded"}

	fakePower.rebootErr = provider.Accepted("fake", "reboot", "", rateLimit)
	_, errOut, code := e.run("", false, "server", "reboot", "web-01", "--yes", "--account", "one")
	if want := "fake: action reboot was accepted, but waiting for it to finish failed: rate limit exceeded (HTTP 429)"; code != exitProvider || !strings.Contains(errOut, want) {
		t.Errorf("accepted reboot: code %d, stderr %q", code, errOut)
	}

	fakePower.rebootErr = provider.Accepted("fake", "reboot", "", context.Canceled)
	_, errOut, code = e.run("", false, "server", "reboot", "web-01", "--yes", "--account", "one")
	if code != exitAborted || errOut != "ump: interrupted: account one: fake: action reboot was accepted, but waiting for it to finish failed: context canceled\n" {
		t.Errorf("interrupted reboot: code %d, stderr %q", code, errOut)
	}
	if got := strings.Join(fakePower.actions, ","); got != "reboot:soft,reboot:soft" {
		t.Errorf("actions: %s", got)
	}
}
