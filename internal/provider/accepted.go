// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"strings"
)

// ErrActionAccepted is what an *AcceptedError matches with errors.Is: the
// provider accepted the action the call sent, and what failed came after.
var ErrActionAccepted = errors.New("the provider accepted the action")

// AcceptedError is returned by a call whose action the provider accepted
// (a reboot, a reset, a power change, the rescue system) when what came
// after failed: waiting for the action to finish (a rate limit or a
// network error while asking how it went, the context's end), or a later
// step of the same call (the power-on of a power cycle). The action may
// still be running, or may have done its work: it is not to be sent again
// as if the provider had refused it. Look at the machine first.
//
// It matches ErrActionAccepted with errors.Is and holds the error that
// came after in Err, but it does not unwrap to that error: errors.As
// finds no *APIError in it. Code that sends a request again after a rate
// limit so never sends an accepted action a second time. Only the
// context's end stays visible: errors.Is finds context.Canceled and
// context.DeadlineExceeded when they cut the waiting short, so code that
// stops when its context ends still does.
type AcceptedError struct {
	// Provider is the provider type's name.
	Provider string
	// Action is the action the provider accepted, as the provider names
	// it: reboot, reset, poweroff.
	Action string
	// Step is what failed after; empty: waiting for the action to finish.
	Step string
	// Err is why it failed.
	Err error
}

// Accepted returns err as an *AcceptedError of an action the provider
// accepted, with the step that failed after (empty: waiting for the
// action to finish); nil stays nil, and an *AcceptedError stays as it is.
func Accepted(provider, action, step string, err error) error {
	if err == nil || errors.Is(err, ErrActionAccepted) {
		return err
	}
	return &AcceptedError{Provider: provider, Action: action, Step: step, Err: err}
}

func (e *AcceptedError) Error() string {
	step := e.Step
	if step == "" {
		step = "waiting for it to finish"
	}
	cause := "unknown error"
	if e.Err != nil {
		cause = strings.TrimPrefix(e.Err.Error(), e.Provider+": ")
	}
	return e.Provider + ": action " + e.Action + " was accepted, but " + step + " failed: " + cause
}

// Is reports whether target is ErrActionAccepted, or the context's end
// that cut the waiting short.
func (e *AcceptedError) Is(target error) bool {
	if target == ErrActionAccepted {
		return true
	}
	return (target == context.Canceled || target == context.DeadlineExceeded) && errors.Is(e.Err, target)
}
