// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestAcceptedError(t *testing.T) {
	rateLimit := &APIError{Provider: "hetzner-cloud", Status: http.StatusTooManyRequests, Code: "rate_limit_exceeded", Message: "rate limit exceeded"}
	err := Accepted("hetzner-cloud", "reboot", "", rateLimit)
	if got, want := err.Error(), "hetzner-cloud: action reboot was accepted, but waiting for it to finish failed: rate limit exceeded (rate_limit_exceeded, HTTP 429)"; got != want {
		t.Errorf("message:\n got %q\nwant %q", got, want)
	}
	wrapped := fmt.Errorf("server 42: %w", err)
	if !errors.Is(wrapped, ErrActionAccepted) {
		t.Error("errors.Is does not find ErrActionAccepted")
	}
	var accepted *AcceptedError
	if !errors.As(wrapped, &accepted) || accepted.Action != "reboot" || accepted.Err != rateLimit {
		t.Errorf("errors.As: %+v", accepted)
	}
	// the rate limit came after the action was accepted: it is not a
	// refusal, and must not look like one
	var apiErr *APIError
	if errors.As(wrapped, &apiErr) {
		t.Errorf("an accepted action's error unwraps to the API error %v", apiErr)
	}

	step := Accepted("hetzner-robot", "reset power_long", "switching the server on again", context.DeadlineExceeded)
	if got, want := step.Error(), "hetzner-robot: action reset power_long was accepted, but switching the server on again failed: context deadline exceeded"; got != want {
		t.Errorf("message with a step:\n got %q\nwant %q", got, want)
	}
	// the context's end stays visible, so code that stops on it still does
	if !errors.Is(step, context.DeadlineExceeded) || errors.Is(step, context.Canceled) || errors.Is(wrapped, context.DeadlineExceeded) {
		t.Error("errors.Is and the context's end disagree")
	}
	if Accepted("x", "reboot", "", nil) != nil {
		t.Error("Accepted of nil is not nil")
	}
	if again := Accepted("hetzner-cloud", "poweroff", "switching the power on again", wrapped); again != wrapped {
		t.Errorf("an accepted error was wrapped again: %v", again)
	}
	if errors.Is(rateLimit, ErrActionAccepted) || errors.Is(errors.New("x"), ErrActionAccepted) {
		t.Error("other errors match ErrActionAccepted")
	}
}

func TestDecimalBytes(t *testing.T) {
	for b, want := range map[DecimalBytes]string{40_000_000_000: "40 GB", 1_920_000_000_000: "1.92 TB", 512: "512 B"} {
		if got := b.String(); got != want {
			t.Errorf("DecimalBytes(%d) = %q, want %q", int64(b), got, want)
		}
	}
}
