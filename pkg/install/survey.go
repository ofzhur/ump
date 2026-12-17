// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ofzhur/ump/pkg/disks"
)

// surveyGrace is how much longer than the script's own limit Survey waits
// for the end of the look: the script takes back what it mounted after its
// time ran out.
const surveyGrace = 15 * time.Second

// Survey looks at what is on the disks of the server that c is connected
// to. It writes nothing there: see package disks. With o.Rescue the server
// must run a rescue system that the caller started; the look refuses any
// other (disks.ErrNotInMemory), and one in which ump installs a system at
// that moment (disks.ErrInstallerRunning).
//
// The user that c logged in as should be root, or able to use sudo without
// a password. Otherwise the Survey holds the little that every user can
// see, and its word is disks.NotLooked.
//
// A look that writes more than disks.MaxOutput fails with
// ErrOutputTooLong. An error repeats nothing of the output.
func Survey(ctx context.Context, c *Client, o disks.Options) (*disks.Survey, error) {
	return survey(ctx, c, o, o.Time()+surveyGrace)
}

// survey is Survey with the time that it waits in all.
func survey(ctx context.Context, c *Client, o disks.Options, wait time.Duration) (*disks.Survey, error) {
	whole := ctx
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	marker := disks.NewMarker()
	out := &limitedBuffer{max: disks.MaxOutput, full: cancel}
	status, err := c.Run(ctx, disks.Command, strings.NewReader(disks.Script(marker, o)), out, nil)
	switch {
	case out.over():
		return nil, fmt.Errorf("the look at the disks: %w (%d bytes)", ErrOutputTooLong, disks.MaxOutput)
	case errors.Is(err, context.DeadlineExceeded) && whole.Err() == nil:
		return nil, fmt.Errorf("the look at the disks did not end within %s: %w", wait, err)
	case err != nil:
		return nil, fmt.Errorf("the look at the disks: %w", err)
	}
	s, err := disks.Parse(marker, []byte(out.String()))
	if err != nil && status != 0 {
		return nil, fmt.Errorf("%w (the script ended with status %d)", err, status)
	}
	return s, err
}
