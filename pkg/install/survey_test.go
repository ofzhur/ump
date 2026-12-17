// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/install"
	"github.com/ofzhur/ump/pkg/disks"
)

// recordedMarker is the marker of the looks in the testdata of pkg/disks.
const recordedMarker = "0123456789abcdef0123456789abcdef"

// lookedAt starts a server that answers disks.Command with what answer
// writes for the marker and the first line of the script, and connects to
// it.
func lookedAt(t *testing.T, answer func(marker, line string, stdout io.Writer) outcome) *Client {
	t.Helper()
	key, host := newSigner(t), newSigner(t)
	ts := &transportServer{host: host, allowed: map[string]bool{"key": true}, userKey: key.PublicKey()}
	ts.fakeServer = newFakeServer(t, ts.config, func(s *session) outcome {
		if s.command != disks.Command {
			t.Errorf("another command ran: %q", s.command)
			return outcome{status: 127}
		}
		in := bufio.NewReader(s.stdin)
		line, _ := in.ReadString('\n')
		m := regexp.MustCompile(`^m=([0-9a-f]{32}); `).FindStringSubmatch(line)
		if m == nil {
			t.Errorf("the first line is %q", line)
			return outcome{status: 2}
		}
		script, err := io.ReadAll(in)
		if err != nil || string(script) != install.Survey {
			t.Errorf("the script came as %d bytes, not %d: %v", len(script), len(install.Survey), err)
		}
		return answer(m[1], strings.TrimSpace(line), s.stdout)
	})
	c, err := Dial(context.Background(), ts.target(Target{Signers: []ssh.Signer{key}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// TestSurvey: the script runs with a marker of its own each time and with
// the options given, and its output becomes a survey.
func TestSurvey(t *testing.T) {
	look, err := os.ReadFile("../disks/testdata/debian-13-rescue.txt")
	if err != nil {
		t.Fatal(err)
	}
	var lines, markers []string
	c := lookedAt(t, func(marker, line string, stdout io.Writer) outcome {
		lines, markers = append(lines, line), append(markers, marker)
		io.WriteString(stdout, strings.ReplaceAll(string(look), recordedMarker, marker))
		return outcome{}
	})
	for _, o := range []disks.Options{{Rescue: true}, {Folders: true, Limit: 20 * time.Second}} {
		s, err := Survey(context.Background(), c, o)
		if err != nil {
			t.Fatal(err)
		}
		if s.Word() != disks.HasData || len(s.Disks) == 0 || s.From != disks.FromRescue {
			t.Errorf("%+v: %s from %s, %d disks", o, s.Word(), s.From, len(s.Disks))
		}
	}
	if len(lines) != 2 || markers[0] == markers[1] ||
		!strings.HasSuffix(lines[0], "; mode=rescue; folders=0; limit=180") ||
		!strings.HasSuffix(lines[1], "; mode=running; folders=1; limit=20") {
		t.Errorf("the script began with %q", lines)
	}
}

// TestSurveyFails: what goes wrong is said without a word of the output.
func TestSurveyFails(t *testing.T) {
	const planted = "planted-Secret-4711"
	for name, tc := range map[string]struct {
		answer func(marker, line string, stdout io.Writer) outcome
		wait   time.Duration
		is     error
		want   string
	}{
		"too long": {func(marker, _ string, stdout io.Writer) outcome {
			io.WriteString(stdout, marker+" about\n")
			line := strings.Repeat(planted, 1000) + "\n"
			for range 2 * disks.MaxOutput / len(line) {
				if _, err := io.WriteString(stdout, line); err != nil {
					break
				}
			}
			return outcome{}
		}, time.Minute, ErrOutputTooLong, "1048576 bytes"},
		"no end": {func(marker, _ string, stdout io.Writer) outcome {
			io.WriteString(stdout, marker+" about\n"+planted+"\n")
			return outcome{hang: true}
		}, 100 * time.Millisecond, context.DeadlineExceeded, "did not end within 100ms"},
		"connection lost": {func(marker, _ string, stdout io.Writer) outcome {
			io.WriteString(stdout, marker+" about\n"+planted+"\n")
			return outcome{drop: true}
		}, time.Minute, ErrConnectionLost, "the look at the disks"},
		"not in memory": {func(marker, _ string, stdout io.Writer) outcome {
			io.WriteString(stdout, marker+" about\nformat\t1\nmode\trescue\nrefused not-in-memory\n"+marker+" end ok\n")
			return outcome{}
		}, time.Minute, disks.ErrNotInMemory, "not in memory"},
		"no shell": {func(_, _ string, stdout io.Writer) outcome {
			io.WriteString(stdout, planted+": command not found\n")
			return outcome{status: 127}
		}, time.Minute, nil, "ended with status 127"},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := survey(context.Background(), lookedAt(t, tc.answer), disks.Options{}, tc.wait)
			if s != nil || err == nil || tc.is != nil && !errors.Is(err, tc.is) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, %v", s, err)
			}
			if strings.Contains(err.Error(), planted) {
				t.Errorf("the error repeats the output: %v", err)
			}
		})
	}
	// the caller's own end is passed on
	ctx, cancel := context.WithCancel(context.Background())
	c := lookedAt(t, func(string, string, io.Writer) outcome { cancel(); return outcome{hang: true} })
	if _, err := Survey(ctx, c, disks.Options{}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}
