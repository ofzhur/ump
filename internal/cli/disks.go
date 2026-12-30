// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/internal/sshkey"
	"github.com/ofzhur/ump/pkg/disks"
)

// ump server disks: what is on a server's disks. The look is a script
// (install/survey.sh) that ump sends over SSH and that writes nothing;
// package disks reads its answer. It runs in the system that answers, or
// with --rescue in the UMP rescue system, from where the old system is
// started again.

// disksGrace is how much longer than the script's own limit ump waits
// for the end of a look: connecting, and taking back what was mounted.
const disksGrace = 30 * time.Second

type disksOptions struct {
	rescue  bool
	yes     bool
	folders bool
	output  string
}

func (a *app) newServerDisksCmd() *cobra.Command {
	var o disksOptions
	sub := &cobra.Command{
		Use:   "disks NAME|ID|IP|PROVIDER/ID [--rescue [--yes]] [--folders] [-o table|json|yaml]",
		Short: "Show what is on a server's disks, without writing to them",
		Long: `Look at the disks of a server: which systems, volume groups, arrays and
file systems are on them, how much they hold, and what cannot be told.
The first line says it in a sentence. A server "has data" when a file
system, an array or a group is there that is not the system's own, or
when the system's root holds a folder where data usually is
(/var/lib/postgresql, /srv, /home ...). It "may have data" when
something could not be read or recognised: unknown bytes, a locked
container, a volume that is not active.

The look runs in the system that answers over SSH, as root or an
administrator with sudo, and takes a minute at most. Nothing is written,
mounted or started there. No contents of files leave the server, and of
names only those of the host, its volumes, labels and mount points with
their sources, the folders above, and the key files in /etc/crypttab.

With --rescue the server is looked at from the UMP rescue system, which
sees volumes the running system has not activated, and file systems it
has not mounted. The server restarts twice for that: into the rescue
system, as for ump server reinstall --keep-data, and back into its own
system once the look is done. Its services are not stopped for that, so
first stop those that write to its disks. ump asks before it, or takes
--yes. In the rescue system arrays are started and volumes activated
read-only, and file systems are mounted read-only without their journal.
A server that is in the UMP rescue system already is looked at there,
with or without --rescue, and stays there.`,
		Example: `  ump server disks db-01
  ump server disks db-01 --folders
  ump server disks db-01 --rescue
  ump server disks db-01 -o json | jq '.things[] | select(.role == "data")'`,
		Args: usageArgs(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.serverDisks(cmd, args[0], o)
		},
	}
	sub.Flags().BoolVar(&o.rescue, "rescue", false, "look from the UMP rescue system: the server restarts twice")
	sub.Flags().BoolVar(&o.yes, "yes", false, "with --rescue: do not ask for confirmation")
	sub.Flags().BoolVar(&o.folders, "folders", false, "measure the folders on the system's root too, two levels deep (20 seconds at most)")
	sub.Flags().StringVarP(&o.output, "output", "o", "", "output format: table, json or yaml")
	return sub
}

// serverDisks looks at the disks of one server and prints what is there.
func (a *app) serverDisks(cmd *cobra.Command, ref string, o disksOptions) error {
	format, err := parseFormat(o.output)
	if err != nil || !slices.Contains([]outputFormat{formatTable, formatJSON, formatYAML}, format) {
		return usageErrorf(cmd, "unknown output format %q (use one of table, json, yaml)", o.output)
	}
	cfg, _, err := a.loadConfig()
	if err != nil {
		return err
	}
	m, prov, err := a.resolveOne(cmd, ref)
	if err != nil {
		return err
	}
	doc, err := a.loadState(cmd.Context(), cfg)
	if err != nil {
		return err
	}
	_, keyPath, err := a.stagingKey(cfg)
	if err != nil {
		return err
	}
	l := &diskLook{a: a, cmd: cmd, m: m, options: disks.Options{Folders: o.folders}, format: format,
		p: &installPlan{ref: ref, m: m, prov: prov, keyPath: keyPath, rescueURL: cfg.StagingImage(), logins: a.loginUsers(cfg, m, doc), keep: &keepData{}}}
	ctx, addr := cmd.Context(), primaryAddress(m)
	user, probe, ok, notAdmin := "", hostProbe{}, false, ""
	if addr != "" {
		user, probe, ok, notAdmin = l.access(ctx, addr)
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	switch {
	case ok && probe.rescue():
		return l.inRescue(user, addr, probe.version)
	case o.rescue:
		if l.p.keys, l.p.keyPaths, _, err = a.rescueKeys(cfg, nil); err != nil {
			return err
		}
		return l.fromRescue(o.yes, ok, ok || notAdmin != "" || addr != "" && a.answers(ctx, addr))
	case addr == "":
		return noAddress(m)
	case ok && probe.freebsd():
		if _, has := prov.(provider.Rescue); !has {
			return fmt.Errorf("%s runs FreeBSD, and ump looks at disks from Linux alone; provider type %s has no rescue system to look from", m.Name, m.Provider)
		}
		return fmt.Errorf("%s runs FreeBSD, and ump looks at disks from Linux alone. %s", m.Name, l.otherWay())
	case !ok && notAdmin == "":
		return withExit(exitUnreachable, fmt.Errorf("no access to %s over SSH (tried %s, with UMP's key and yours). %s", addr, strings.Join(l.p.logins, ", "), l.otherWay()))
	}
	survey, err := l.look(nonEmpty(user, notAdmin), addr, l.identities(), false)
	if err != nil {
		return err
	}
	if err := l.print(survey); err != nil {
		return err
	}
	if !survey.Root {
		fmt.Fprintf(a.stderr, "%s is not root on %s and has no sudo, so ump saw little. %s.\n", nonEmpty(notAdmin, user), m.Name, l.otherWay())
	}
	return nil
}

// diskLook is a look at the disks of one server. p has what the way into
// the rescue system and back needs, as for a keep-data installation.
type diskLook struct {
	a       *app
	cmd     *cobra.Command
	m       provider.Machine
	p       *installPlan
	options disks.Options
	format  outputFormat
	// quiet: the look says nothing of itself
	quiet bool
	// marker and answer are what the script said, as disks.Parse takes it
	marker string
	answer []byte
}

// identities are the keys for the running system: UMP's and yours.
func (l *diskLook) identities() []string {
	return append([]string{l.p.keyPath}, sshkey.DefaultIdentityFiles()...)
}

// access tries the logins of the running system in turn, as probeAdmin
// does, and says how it went.
func (l *diskLook) access(ctx context.Context, addr string) (user string, probe hostProbe, ok bool, notAdmin string) {
	a := l.a
	fmt.Fprintf(a.stderr, "Checking root access to %s over SSH ...", addr)
	user, probe, ok, notAdmin = a.probeAdmin(ctx, l.p.logins, addr, l.identities(), false)
	switch {
	case ok && !probe.root:
		fmt.Fprintf(a.stderr, " yes (%s, as %s with sudo).\n", nonEmpty(probe.os, "unknown system"), user)
	case ok:
		fmt.Fprintf(a.stderr, " yes (%s).\n", nonEmpty(probe.os, "unknown system"))
	case notAdmin != "":
		fmt.Fprintf(a.stderr, " no (%s gets in, but is not root and has no sudo).\n", notAdmin)
	default:
		fmt.Fprintf(a.stderr, " no (tried %s).\n", strings.Join(l.p.logins, ", "))
	}
	return user, probe, ok, notAdmin
}

// otherWay says how to see the disks where the running system shows ump
// nothing or little of them.
func (l *diskLook) otherWay() string {
	if _, ok := l.p.prov.(provider.Rescue); ok {
		return fmt.Sprintf("ump server disks %s --rescue looks from the UMP rescue system (the server restarts twice)", l.p.ref)
	}
	return "Let UMP in there as root or a sudo user (with UMP's key, ump config key show, or one of yours)"
}

// cappedOutput keeps what is written to it up to max bytes. The rest is
// dropped; full, where it is set, is called once when that begins.
type cappedOutput struct {
	b    bytes.Buffer
	max  int
	over bool
	full func()
}

func (c *cappedOutput) Write(p []byte) (int, error) {
	room := c.max - c.b.Len()
	if len(p) <= room {
		return c.b.Write(p)
	}
	c.b.Write(p[:room])
	if !c.over && c.full != nil {
		c.full()
	}
	c.over = true
	return len(p), nil
}

// look runs the script at addr as user and reads its answer.
func (l *diskLook) look(user, addr string, identities []string, identitiesOnly bool) (*disks.Survey, error) {
	return l.lookFor(l.options.Time()+disksGrace, user, addr, identities, identitiesOnly)
}

// lookFor is look, and wait is how long ump waits for the end.
func (l *diskLook) lookFor(wait time.Duration, user, addr string, identities []string, identitiesOnly bool) (*disks.Survey, error) {
	a, o := l.a, l.options
	say := a.stderr
	if l.quiet {
		say = io.Discard
	}
	fmt.Fprintf(say, "Looking at the disks of %s (up to %s; nothing is written) ...", l.m.Name, fmtWait(o.Time()))
	start := time.Now()
	whole := l.cmd.Context()
	ctx, cancel := context.WithTimeout(whole, wait)
	defer cancel()
	marker := disks.NewMarker()
	argv := withSSHOptions(a.sshTo(user, addr, identities, identitiesOnly, true, []string{disks.Command}), batchOptions(10*time.Second)...)
	out, said := &cappedOutput{max: disks.MaxOutput, full: cancel}, &cappedOutput{max: 4 << 10}
	code, err := a.sshExec(ctx, argv, strings.NewReader(disks.Script(marker, o)), out, said)
	var s *disks.Survey
	switch {
	case whole.Err() != nil:
		err = whole.Err()
	case out.over:
		err = fmt.Errorf("the look at the disks of %s wrote more than %d bytes; nothing of it is used", l.m.Name, disks.MaxOutput)
	case ctx.Err() != nil:
		err = fmt.Errorf("the look at the disks of %s did not end within %s", l.m.Name, fmtWait(wait))
	case err != nil:
	case code == 255:
		err = withExit(exitUnreachable, fmt.Errorf("the connection to %s ended during the look at its disks: %s", addr, nonEmpty(sshSaid(said.b.String()), "exit status 255")))
	default:
		if s, err = disks.Parse(marker, out.b.Bytes()); errors.Is(err, disks.ErrInstallerRunning) {
			err = withExit(exitAborted, fmt.Errorf("the disks of %s are in use: %w", l.m.Name, err))
		} else if err != nil {
			err = fmt.Errorf("the look at the disks of %s failed (exit status %d): %w", l.m.Name, code, err)
		}
	}
	if err != nil {
		fmt.Fprintln(say)
		return nil, err
	}
	fmt.Fprintf(say, " done after %s.\n", time.Since(start).Round(time.Second))
	l.marker, l.answer = marker, out.b.Bytes()
	return s, nil
}

// sshSaid is the last line that ssh wrote to its standard error, when it
// is one of ssh's own about the connection; else empty. What the server
// wrote comes the same way and may be anything, also for a terminal.
func sshSaid(text string) string {
	text = strings.TrimSpace(text)
	line := text[strings.LastIndexByte(text, '\n')+1:]
	if !slices.ContainsFunc([]string{"Connection ", "ssh: ", "client_loop: ", "Read from remote host ", "Timeout, ", "kex_exchange_identification: "},
		func(own string) bool { return strings.HasPrefix(line, own) }) {
		return ""
	}
	line = strings.Map(func(c rune) rune {
		if c == utf8.RuneError || !unicode.IsPrint(c) {
			return -1
		}
		return c
	}, line)
	if r := []rune(line); len(r) > 200 {
		line = string(r[:200])
	}
	return line
}

// inRescue looks at the disks of a server that is in the UMP rescue
// system already, and leaves it there. The server's lock keeps the look
// apart from an installation by an ump that has the same locks. One that
// was started from another computer, by the library or over the network
// the script finds and refuses to look (disks.ErrInstallerRunning); one
// that starts while the look runs nothing keeps away.
func (l *diskLook) inRescue(user, addr, version string) error {
	a := l.a
	unlock, err := a.lockServer(l.cmd.Context(), l.m, "disks")
	if err != nil {
		return err
	}
	defer unlock()
	l.options.Rescue = true
	s, err := l.look(user, addr, l.identities(), false)
	if err != nil {
		return err
	}
	if err := l.print(s); err != nil {
		return err
	}
	fmt.Fprintf(a.stderr, "%s was in the UMP rescue system %s already and stays there. %s.\n", l.m.Name, version, a.oldSystemBack(l.cmd.Context(), l.p))
	return nil
}

// fromRescue brings the server into the UMP rescue system, looks at its
// disks there and starts its old system again. admin says that the
// running system lets UMP in, answered that its SSH answered, so that its
// return can be waited for.
func (l *diskLook) fromRescue(yes, admin, answered bool) error {
	a, m, ctx := l.a, l.m, l.cmd.Context()
	rs, hasRescue := l.p.prov.(provider.Rescue)
	switch {
	case !hasRescue && admin:
		return withExit(exitAborted, fmt.Errorf("%s has no provider rescue system to fall back on: if the jump into the UMP rescue system fails, only the provider's console brings the server back. ump server rescue %s --force --no-connect takes that risk, and ump server disks %s then looks from there. Nothing was changed", describeRef(m), l.p.ref, l.p.ref))
	case !hasRescue:
		return withExit(exitUnreachable, fmt.Errorf("no root access to %s over SSH, and provider type %s has no rescue system: ump has no way to its disks. %s. Nothing was changed", m.Name, m.Provider, l.otherWay()))
	}
	defer a.invalidateListing(m.Account)
	a.warnPreflight(ctx, m, l.p.prov)
	a.noteBelieved(m, l.p.prov, "")
	if err := a.confirm(l.cmd, yes, fmt.Sprintf("Look at the disks of %s from the UMP rescue system? The server restarts twice, into the rescue system and back, and its services are down meanwhile. A running Linux is not shut down for it: where ump gets in, its file systems are synced and set read-only before the jump, else the provider resets it as it runs. First stop the services that write to its disks. The look writes nothing to a disk.", describeRef(m))); err != nil {
		return err
	}
	unlock, err := a.lockServer(ctx, m, "disks")
	if err != nil {
		return err
	}
	defer unlock()
	entry, err := a.bringToImage(l.cmd, m, l.p.prov, l.p.keys, l.p.keyPath, l.p.keyPaths, l.p.rescueURL, entryOptions{confirmed: true, quiet: true, users: l.p.logins, keepData: true, look: true})
	if err != nil {
		return l.notThere(err, rs, answered)
	}
	l.p.keep.entry = a.entered(l.p, entry)
	l.options.Rescue = true
	s, err := l.look(entry.user, entry.addr, []string{l.p.keyPath}, true)
	switch {
	case ctx.Err() != nil:
		fmt.Fprintf(a.stderr, "%s.\n", a.keepUnwritten(ctx, l.p))
		return ctx.Err()
	case errors.Is(err, disks.ErrInstallerRunning):
		return fmt.Errorf("%w. It is not restarted, as that would cut the installation off", err)
	case entry.via == "running" && entry.info == nil:
		// it got there between the question and the way in, by someone else
		if err == nil {
			err = l.print(s)
		}
		fmt.Fprintf(a.stderr, "%s was in the UMP rescue system already and stays there. %s.\n", m.Name, a.oldSystemBack(ctx, l.p))
		return err
	}
	// the old system first, then what was found: the server is down
	// while this is read
	back := l.startOldSystem()
	if s != nil {
		if perr := l.print(s); perr != nil && err == nil {
			err = perr
		}
	}
	switch {
	case back != nil && err != nil:
		return fmt.Errorf("%w. Nothing was written to the disks, and %v", err, back)
	case back != nil:
		return back
	}
	return l.restarted(err, answered)
}

// notThere ends a look for which the server did not come into the UMP
// rescue system, with the error of the way in. Where the provider has
// reset the server by then, its old system is started again as after every
// look. After a jump that is left to the operator: the rescue system may
// only come up late. So it is where the system that answers shows another
// host key than it should, or does not say what it runs from: the server may
// run its own system again. Where it does (startedOwn), there is none to
// start. Where one that was looked at again went down and nothing came up
// (staysDown), the old one is started. A server that has not left its system
// is not restarted.
func (l *diskLook) notThere(err error, rs provider.Rescue, answered bool) error {
	a, m, ctx := l.a, l.m, l.cmd.Context()
	var left *leftSystem
	if !errors.As(err, &left) {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keepAskWait)
		on, aerr := rs.RescueEnabled(actx, m)
		cancel()
		if ctx.Err() == nil && (aerr != nil || !on) {
			return err
		}
	} else if left.entry != nil {
		l.p.keep.entry = a.entered(l.p, left.entry)
		if ctx.Err() == nil {
			err = fmt.Errorf("%w. No disk of %s was looked at", err, m.Name)
			if back := l.startOldSystem(); back != nil {
				return fmt.Errorf("%w, and %v", err, back)
			}
			return l.restarted(err, answered)
		}
	}
	// an interrupt ends ump with that word alone, so this comes first
	back := fmt.Sprintf("No disk of %s was looked at", m.Name)
	if !errors.As(err, new(startedOwn)) {
		back += ". Where it has left its own system, " + lowerFirst(a.oldSystemBack(ctx, l.p))
	}
	if ctx.Err() != nil {
		fmt.Fprintf(a.stderr, "%s.\n", back)
		return ctx.Err()
	}
	return fmt.Errorf("%w. %s", err, back)
}

// restarted waits for the old system, which startOldSystem started again.
// err is the error of the look, if there is one, and answered says that the
// server's SSH answered before it.
func (l *diskLook) restarted(err error, answered bool) error {
	a, m, e := l.a, l.m, l.p.keep.entry
	if !answered {
		fmt.Fprintf(a.stderr, "%s restarts into its own system. ump does not wait for it: its SSH did not answer before.\n", m.Name)
		return err
	}
	if werr := a.waitForSSH(l.cmd.Context(), e.system, e.system == e.addr); werr != nil {
		if err != nil {
			return fmt.Errorf("%w. %s was restarted into its own system: %v", err, m.Name, werr)
		}
		return fmt.Errorf("%s was looked at and restarted into its own system: %w", m.Name, werr)
	}
	return err
}

// startOldSystem starts the old system of a server in the rescue system
// again, the way oldSystemBack names: the provider's rescue system is
// disabled where it is the boot option still, or where the provider does
// not say, and the server is rebooted by its provider, or from within
// the rescue system where that has no power control.
func (l *diskLook) startOldSystem() error {
	a, m, ctx := l.a, l.m, l.cmd.Context()
	failed := func(err error) error {
		return fmt.Errorf("%s stays in the rescue system, because its restart failed: account %s: %w. %s", m.Name, m.Account, err, a.oldSystemBack(ctx, l.p))
	}
	if rs, ok := l.p.prov.(provider.Rescue); ok {
		actx, cancel := context.WithTimeout(ctx, keepAskWait)
		on, err := rs.RescueEnabled(actx, m)
		cancel()
		if on || err != nil {
			if err := rs.DisableRescue(ctx, m); err != nil {
				return failed(err)
			}
		}
	}
	e := l.p.keep.entry
	_, power := l.p.prov.(provider.Power)
	if err := a.rebootEntry(ctx, l.p, e, "systemctl reboot", power, m.Name+" is in the rescue system still"); err != nil {
		return fmt.Errorf("%w. %s", err, a.oldSystemBack(ctx, l.p))
	}
	a.unpin(e.addr)
	fmt.Fprintf(a.stderr, "%s restarts into its own system.\n", m.Name)
	return nil
}

// print writes the survey in the format asked for.
func (l *diskLook) print(s *disks.Survey) error {
	w := l.a.stdout
	switch l.format {
	case formatJSON:
		return printEncoded(w, s, l.format)
	case formatYAML:
		// with the names that the JSON has
		data, err := json.Marshal(s)
		if err != nil {
			return err
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var doc any
		if err := dec.Decode(&doc); err != nil {
			return err
		}
		return printEncoded(w, plainNumbers(doc), l.format)
	}
	return printDisks(w, l.m.Name, s)
}

// --- the table -----------------------------------------------------------

// cannotTell are the notes about what could not be told; the others say
// what is odd.
var cannotTell = []string{disks.NoteLimit, disks.NoteLocked, disks.NoteBytes, disks.NoteUnread, disks.NoteClosed, disks.NoteTool, disks.NoteUnlisted, disks.NoteUsed}

// diskSentence says what is on the disks of the server name.
func diskSentence(name string, s *disks.Survey) string {
	lead := map[string]string{disks.HasData: " has data: ", disks.CannotTell: " may have data: ", disks.OldSystem: " has only its system: "}[s.Word()]
	return name + nonEmpty(lead, ": ") + s.Sentence() + "."
}

// printDisks writes a survey for people: the sentence, the disks, the
// things on them that hold something, the folders with data on a
// system's root, and what could not be told.
func printDisks(w io.Writer, name string, s *disks.Survey) error {
	text := diskSentence(name, s)
	if s.From == disks.FromRunning && s.Uptime > 0 {
		text += " Up " + span(s.Uptime) + "."
	}
	if _, err := fmt.Fprintln(w, text); err != nil {
		return err
	}
	v := newDiskView(s)
	var rows [][]string
	for i := range s.Disks {
		d := &s.Disks[i]
		kind := diskKind(d.Kind)
		if d.ReadOnly {
			kind += ", read-only"
		}
		rows = append(rows, []string{d.Name, kind, size(d.Size), serial(d), v.onIt(d)})
	}
	if err := section(w, []string{"DISK", "KIND", "SIZE", "SERIAL", "ON IT"}, rows); err != nil {
		return err
	}
	rows = nil
	var folders [][]string
	for i := range s.Things {
		t := &s.Things[i]
		for _, f := range t.Folders {
			text := "more than could be measured"
			if f.Size >= 0 {
				text = size(f.Size)
			}
			folders = append(folders, []string{f.Path, t.Name, text})
		}
		if t.Role == disks.RoleCarrier || t.Role == disks.RoleEmpty {
			continue
		}
		at := strings.Join(t.At, ", ")
		if at != "" && !t.Mounted {
			at += " (fstab)"
		}
		written := "-"
		if t.Written >= 0 {
			written = span(t.Written) + " ago"
		}
		rows = append(rows, []string{t.Name, strings.Join(v.disksOf(t), ", "), holds(t), size(t.Size), size(t.Used), nonEmpty(at, "-"), written})
	}
	if err := section(w, []string{"THING", "ON", "KIND", "SIZE", "USED", "MOUNTED", "WRITTEN"}, rows); err != nil {
		return err
	}
	if err := section(w, []string{"FOLDER", "ON", "SIZE"}, folders); err != nil {
		return err
	}
	first := "\n"
	for _, n := range s.Notes {
		label := "Note: "
		switch {
		case n.Code == disks.NoteNotRoot || n.Code == disks.NoteTooMany:
			// the sentence says it
			continue
		case slices.Contains(cannotTell, n.Code):
			label = "Cannot tell: "
		}
		if _, err := fmt.Fprintln(w, first+label+n.Text+"."); err != nil {
			return err
		}
		first = ""
	}
	return nil
}

// section writes a table after an empty line; nothing when it has no
// rows.
func section(w io.Writer, headers []string, rows [][]string) error {
	if len(rows) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(w); err != nil {
		return err
	}
	return writeTable(w, headers, rows, false)
}

// size is a size for people; "-" when it is not known.
func size(n int64) string {
	if n < 0 {
		return "-"
	}
	return provider.DecimalBytes(n).String()
}

// span is a time in seconds in its largest unit: 214 days, 1 minute.
func span(seconds int64) string {
	n, unit := seconds/86400, "day"
	switch {
	case seconds < 60:
		return "less than a minute"
	case seconds < 3600:
		n, unit = seconds/60, "minute"
	case seconds < 86400:
		n, unit = seconds/3600, "hour"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

func diskKind(kind string) string {
	switch kind {
	case disks.DiskNVMe:
		return "NVMe"
	case disks.DiskSSD, disks.DiskHDD, disks.DiskUSB:
		return strings.ToUpper(kind)
	case disks.DiskRAID:
		return "RAID controller"
	}
	return kind
}

// serial is the serial number of a disk, else its WWID, as labels and
// other programs show it: a survey has identities in lower case, and the
// numbers of real disks are in upper case.
func serial(d *disks.Disk) string {
	for _, kind := range []string{disks.IDSerialNVMe, disks.IDSerialVPD, disks.IDSerialUdev, disks.IDNAA, disks.IDEUI, disks.IDNGUID, disks.IDUUID} {
		for _, id := range d.IDs {
			if id.Kind != kind {
				continue
			}
			if strings.HasPrefix(kind, "serial-") && d.Kind != disks.DiskVirtual && d.Kind != disks.DiskVolume {
				return strings.ToUpper(id.Value)
			}
			return id.Value
		}
	}
	return "-"
}

// holds is what a thing holds, for people.
func holds(t *disks.Thing) string {
	switch t.Holds {
	case "":
		return "-"
	case disks.HoldsBytes:
		return "unknown"
	case "crypto_LUKS":
		return "LUKS"
	}
	return t.Holds
}

// diskView finds what lies on which disk.
type diskView struct {
	s      *disks.Survey
	disks  map[string]*disks.Disk
	things map[string]*disks.Thing
}

func newDiskView(s *disks.Survey) *diskView {
	v := &diskView{s: s, disks: map[string]*disks.Disk{}, things: map[string]*disks.Thing{}}
	for i := range s.Disks {
		v.disks[s.Disks[i].Key] = &s.Disks[i]
	}
	for i := range s.Things {
		v.things[s.Things[i].Key] = &s.Things[i]
	}
	return v
}

// under calls f for a thing and everything that it lies on, down to the
// disks, each once.
func (v *diskView) under(t *disks.Thing, thing func(t *disks.Thing), disk func(d *disks.Disk)) {
	seen := map[string]bool{}
	var down func(key string)
	down = func(key string) {
		if seen[key] {
			return
		}
		seen[key] = true
		if d := v.disks[key]; d != nil {
			disk(d)
		} else if t := v.things[key]; t != nil {
			thing(t)
			for _, k := range t.On {
				down(k)
			}
		}
	}
	down(t.Key)
}

// disksOf are the names of the disks a thing lies on, in order.
func (v *diskView) disksOf(t *disks.Thing) []string {
	var names []string
	v.under(t, func(*disks.Thing) {}, func(d *disks.Disk) { names = append(names, d.Name) })
	slices.Sort(names)
	return names
}

// arrayText says in which array with which other disks a thing lies, for
// the disk d; empty when it is in none.
func (v *diskView) arrayText(t *disks.Thing, d *disks.Disk) string {
	var arrays []string
	v.under(t, func(t *disks.Thing) {
		if t.Kind == disks.KindArray {
			arrays = append(arrays, t.Key)
		}
	}, func(*disks.Disk) {})
	for _, g := range v.s.Groups {
		if g.Kind != disks.GroupArray || !slices.ContainsFunc(arrays, func(k string) bool { return slices.Contains(g.Members, k) }) {
			continue
		}
		var others []string
		for _, k := range g.Disks {
			if o := v.disks[k]; o != nil && o != d {
				others = append(others, o.Name)
			}
		}
		if len(others) == 0 {
			continue
		}
		level := nonEmpty(g.Level, "array")
		if level == "raid1" {
			level = "mirror"
		}
		return level + " with " + strings.Join(others, ", ")
	}
	return ""
}

// onIt says in short what is on a disk: the systems, then the groups,
// then what else there is, at most three by name.
func (v *diskView) onIt(d *disks.Disk) string {
	var items []string
	told := map[string]bool{}
	var here []*disks.Thing
	for i := range v.s.Things {
		t := &v.s.Things[i]
		v.under(t, func(*disks.Thing) {}, func(o *disks.Disk) {
			if o == d {
				here = append(here, t)
			}
		})
	}
	for _, y := range v.s.Systems {
		i := slices.IndexFunc(here, func(t *disks.Thing) bool { return t.Key == y.Root })
		if i < 0 {
			continue
		}
		item := y.Name
		if text := v.arrayText(here[i], d); text != "" {
			item += " (" + text + ")"
		}
		if here[i].Used >= 0 {
			item += ", " + size(here[i].Used) + " used"
		}
		items, told[y.Root] = append(items, item), true
	}
	// a group of nothing but the system is told with that
	own := func(g *disks.Group) bool {
		return !slices.ContainsFunc(g.Members, func(k string) bool {
			t := v.things[k]
			return t != nil && !told[k] && (t.Role == disks.RoleData || t.Role == disks.RoleClosed)
		})
	}
	for i := range v.s.Groups {
		g := &v.s.Groups[i]
		if g.Kind == disks.GroupArray || !slices.Contains(g.Disks, d.Key) || own(g) {
			continue
		}
		items = append(items, fmt.Sprintf("%s %q", groupKind(g.Kind), g.Name))
		for _, k := range g.Members {
			told[k] = true
		}
	}
	rest := map[string]bool{}
	for _, t := range here {
		switch {
		case told[t.Key]:
		case t.Role == disks.RoleClosed && t.Holds == "crypto_LUKS":
			items = append(items, t.Name+" locked")
		case t.Role == disks.RoleClosed:
			items = append(items, "unknown bytes")
		case t.Role == disks.RoleData:
			item := t.Holds
			if t.Label != "" {
				item += fmt.Sprintf(" %q", t.Label)
			}
			if text := v.arrayText(t, d); text != "" {
				item += " (" + text + ")"
			}
			items = append(items, item)
		default:
			rest[t.Role] = true
		}
	}
	items = slices.Compact(items)
	if len(items) == 0 {
		switch {
		case d.Word == disks.NotLooked:
			items = append(items, "not looked at")
		case d.Word == disks.Blank:
			items = append(items, "empty")
		case v.s.TooMany > 0:
			items = append(items, "too much to list")
		case rest[disks.RoleBoot]:
			items = append(items, "boot files")
		case rest[disks.RoleSwap]:
			items = append(items, "swap")
		case len(here) == 1 && here[0].Kind == disks.KindWholeDisk && here[0].Role == disks.RoleEmpty:
			items = append(items, "unused LVM physical volume")
		case len(here) > 0:
			items = append(items, "partitions, nothing in them")
		default:
			items = append(items, "unknown")
		}
	}
	if len(items) > 3 {
		items = append(items[:3], fmt.Sprintf("%d more", len(items)-3))
	}
	if len(d.SeenAs) > 0 {
		items = append(items, "the same disk as "+strings.Join(d.SeenAs, ", "))
	}
	if d.Unusable != "" {
		items = append(items, d.Unusable)
	}
	return strings.Join(items, "; ")
}

func groupKind(kind string) string {
	switch kind {
	case disks.GroupLVM:
		return "volume group"
	case disks.GroupZFS:
		return "ZFS pool"
	case disks.GroupCeph:
		return "Ceph"
	}
	return kind
}
