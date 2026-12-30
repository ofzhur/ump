// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ofzhur/ump/pkg/disks"
)

// The kernel's names in --disks. The kernel gives /dev/sda anew at every
// start: who names it means the disk that the running system calls so, and
// in the rescue system it can be another one. ump reads what the names are in
// the running system before the server leaves it, and compares them in the
// rescue system before the installer starts.

// namesWait is how long ump waits in all for what the names are in the
// running system, and namesLogin how long for the login, where there was none
// yet, and for the note (namesNote).
var (
	namesWait  = 10 * time.Second
	namesLogin = 5 * time.Second
)

// namesNote is the file in the rescue system's memory with what the names were
// in the system that the server left: the same command again, after a refusal
// say, finds the server in the rescue system, and would take the names as they
// are there. Each part of it begins with a line "names MARKER NAME...", and the
// answer of the look that these names are from follows. It is gone with the next
// start, as the names are.
const namesNote = "/run/ump-names"

// namesSeen is what names of --disks are in the system that the server left:
// its own, or a rescue system that a person took them from.
type namesSeen struct {
	names []string
	in    *disks.Survey
	text  []byte // its part of the note
}

// kernelNames are the disks that p names as the kernel does, or by another
// name that may not stay, each a word as the installer's shell takes them. A
// path in /dev/disk/by-id or by-path names one disk in every system, an
// installation that keeps the data chooses no disks, and Talos takes no such
// name (stableDisk).
func (p *installPlan) kernelNames() []string {
	if p.talos != nil || p.keep != nil || p.spec == nil {
		return nil
	}
	var names []string
	for _, d := range strings.Fields(strings.Join(p.spec.Disks, " ")) {
		if c := path.Clean(d); !stableDisk.MatchString(c) && !strings.HasPrefix(d, "serial:") && !slices.Contains(names, c) {
			names = append(names, c)
		}
	}
	return names
}

// lookOf is the look that says what a name was before the server left its
// system; nil where nobody looked. Where that system is itself a rescue system
// (Survey.InMemory), its names are not those of the one on the disks.
func (p *installPlan) lookOf(name string) *disks.Survey {
	for _, n := range p.names {
		if slices.Contains(n.names, name) {
			return n.in
		}
	}
	return p.seen
}

// were says which disks the names in --disks were before, and how to name
// them; empty where that is not known.
func (p *installPlan) were() string {
	var out []string
	for _, word := range p.kernelNames() {
		then := p.lookOf(word)
		for _, name := range namesOf(word, then) {
			d := then.Named(name)
			text := name + " was " + diskText(d)
			if link := d.Path(); link != "" {
				text += ": name it " + link
			}
			out = append(out, text)
		}
	}
	return strings.Join(out, "; ")
}

// namesWords is what the question about p says of the names that ump could
// not read in the server's own system.
func (p *installPlan) namesWords() string {
	names := slices.DeleteFunc(p.kernelNames(), func(n string) bool { s := p.lookOf(n); return s != nil && !s.InMemory })
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf(" The names in --disks (%s) are those of the rescue system: ump does not know what they are in the installed system, where they may be other disks.", strings.Join(names, ", "))
}

// disksOf asks the system at addr which disks it has, and reads none of them.
func (a *app) disksOf(cmd *cobra.Command, p *installPlan, wait time.Duration, user, addr string, identities []string, identitiesOnly bool) (*diskLook, *disks.Survey, error) {
	l := &diskLook{a: a, cmd: cmd, m: p.m, p: p, quiet: true, options: disks.Options{DisksOnly: true, Limit: max(wait-disksEnd, time.Second)}}
	s, err := l.lookFor(wait, user, addr, identities, identitiesOnly)
	if err == nil && len(s.Disks) == 0 {
		return nil, nil, fmt.Errorf("ump has no list of the disks of %s (%s)", p.m.Name, plural(s.TooMany, "disk"))
	}
	return l, s, err
}

// saw takes s, what l saw in the system that runs, for what the names are,
// unless the note of an earlier run says it. That is looked for in any system:
// some rescue systems do not say that they are one (Survey.InMemory). What the
// names are in a rescue system is noted as well: the person may have them from
// there, and in the next one they can be other disks.
func (a *app) saw(ctx context.Context, l *diskLook, s *disks.Survey, user, addr string) {
	p := l.p
	p.seen = s
	if len(p.kernelNames()) == 0 {
		return
	}
	// (where that fails, the look is what there is)
	_ = a.readNames(ctx, p, user, addr, l.identities(), false)
	// no other system has a note
	s.InMemory = s.InMemory || len(p.names) > 0
	names := slices.DeleteFunc(p.kernelNames(), func(n string) bool {
		return slices.ContainsFunc(p.names, func(s namesSeen) bool { return slices.Contains(s.names, n) })
	})
	if len(names) > 0 {
		p.names = append(p.names, namesSeen{names, s, noteOf(names, l)})
	}
}

// noteOf is the note of names, by what l was answered. What that says of the
// contents of the disks stays out of it.
func noteOf(names []string, l *diskLook) []byte {
	section := func(s string) []byte { return []byte("\n" + l.marker + " " + s) }
	about, rest, _ := bytes.Cut(l.answer, section("devices\n"))
	devices, _, _ := bytes.Cut(rest, section(""))
	first := "names " + l.marker + " " + strings.Join(names, " ") + "\n"
	return slices.Concat([]byte(first), about, section("devices\n"), devices, section("end ok\n"))
}

// seeNames reads what the names are in the running system, which let ump in
// as user, unless the question read it already. A system that does not say it
// in time stops nothing.
func (a *app) seeNames(cmd *cobra.Command, p *installPlan, wait time.Duration, user, addr string) {
	names := p.kernelNames()
	if len(names) == 0 || p.seen != nil {
		return
	}
	l, s, err := a.disksOf(cmd, p, wait, user, addr, (&diskLook{p: p}).identities(), false)
	switch {
	case cmd.Context().Err() != nil:
	case err != nil:
		fmt.Fprintf(a.stderr, "What %s is in the running system of %s cannot be compared with the rescue system: %v.\n", strings.Join(names, ", "), p.m.Name, err)
	default:
		a.saw(cmd.Context(), l, s, user, addr)
	}
}

// askNames is seeNames where the way in leaves the running system aside
// (--via provider): it logs in for that, where the system lets ump in. The
// question may know already that it does not.
func (a *app) askNames(cmd *cobra.Command, p *installPlan) {
	addr := primaryAddress(p.m)
	if len(p.kernelNames()) == 0 || p.seen != nil || p.shut || addr == "" {
		return
	}
	end := time.Now().Add(namesWait)
	ctx, cancel := context.WithTimeout(cmd.Context(), min(namesLogin, namesWait))
	defer cancel()
	user, probe, ok, _ := a.probeAdmin(ctx, p.logins, addr, (&diskLook{p: p}).identities(), false)
	if ok && !probe.freebsd() {
		a.seeNames(cmd, p, max(time.Until(end), time.Millisecond), user, addr)
	}
}

// noteNames leaves the note of what the names were in the rescue system at
// addr.
func (a *app) noteNames(ctx context.Context, p *installPlan, user, addr string) {
	run, cancel := context.WithTimeout(ctx, namesLogin)
	defer cancel()
	argv := withSSHOptions(a.sshTo(user, addr, []string{p.keyPath}, true, true, []string{"umask 077; cat >" + namesNote}), batchOptions(namesLogin)...)
	var text []byte
	for _, n := range p.names {
		text = append(text, n.text...)
	}
	if code, err := a.sshExec(run, argv, bytes.NewReader(text), io.Discard, io.Discard); err != nil || code != 0 {
		a.unnoted(p, "ump could not note in the rescue system")
	}
}

// unnoted says which disks the names were, where the server is in a rescue
// system without a note of it, or may be.
func (a *app) unnoted(p *installPlan, why string) {
	if were := p.were(); were != "" {
		fmt.Fprintf(a.stderr, "%s of %s what %s was before: another run takes such names as they are there. %s.\n", why, p.m.Name, strings.Join(p.kernelNames(), ", "), were)
	}
}

// readNames reads the note, where the system at addr has one. An error says
// that it could not be asked.
func (a *app) readNames(ctx context.Context, p *installPlan, user, addr string, identities []string, identitiesOnly bool) error {
	run, cancel := context.WithTimeout(ctx, namesLogin)
	defer cancel()
	argv := withSSHOptions(a.sshTo(user, addr, identities, identitiesOnly, true, []string{"cat " + namesNote}), batchOptions(namesLogin)...)
	out := &cappedOutput{max: 2 * disks.MaxOutput, full: cancel}
	code, err := a.sshExec(run, argv, nil, out, io.Discard)
	switch {
	case err == nil && run.Err() != nil:
		err = run.Err()
	case err == nil && code == 255:
		err = fmt.Errorf("the connection to %s ended", addr)
	}
	if err != nil || code != 0 {
		return err
	}
	p.names = nil
	const begins = "\nnames "
	for _, part := range strings.Split("\n"+strings.TrimSuffix(out.b.String(), "\n"), begins)[1:] {
		first, answer, _ := strings.Cut(part, "\n")
		if f := strings.Fields(first); len(f) > 1 {
			if s, err := disks.Parse(f[0], []byte(answer)); err == nil && len(s.Disks) > 0 {
				p.names = append(p.names, namesSeen{f[1:], s, []byte(begins[1:] + part + "\n")})
			}
		}
	}
	return nil
}

// checkNames compares the names in the UMP rescue system where the
// installation is about to run (e) with what they were in the running system.
// One that is another disk now stops the installation, and so does one that
// is gone, for the disk that comes late may be another one. Else it says in a
// line which disks they are.
func (a *app) checkNames(cmd *cobra.Command, p *installPlan, e *installEntry) error {
	names := p.kernelNames()
	if len(names) == 0 {
		return nil
	}
	ctx := cmd.Context()
	if p.names != nil {
		a.noteNames(ctx, p, e.user, e.addr)
	} else if e.via == "running" {
		if err := a.readNames(ctx, p, e.user, e.addr, []string{p.keyPath}, true); err != nil && ctx.Err() == nil {
			return fmt.Errorf("could not ask whether an earlier run noted there what %s was before: %w. %s", strings.Join(names, ", "), err, a.unwritten(ctx, p, e))
		}
	}
	known := slices.ContainsFunc(names, func(n string) bool { return p.lookOf(n) != nil })
	var c comparedNames
	for said := false; ; said = true {
		// (ump's own system: where it does not answer in time, something is
		// wrong, and there is time to find that out)
		_, s, err := a.disksOf(cmd, p, disksGrace, e.user, e.addr, []string{p.keyPath}, true)
		switch {
		case ctx.Err() != nil:
			fmt.Fprintf(a.stderr, "%s.\n", a.unwritten(ctx, p, e))
			return ctx.Err()
		case err != nil && !known:
			fmt.Fprintf(a.stderr, "Which disks %s are is not known: %v.\n", strings.Join(names, ", "), err)
			return nil
		case err != nil:
			return fmt.Errorf("%w. Whether %s is the disk that it was in the running system is not known. %s", err, strings.Join(names, ", "), a.unwritten(ctx, p, e))
		}
		c = compareNames(names, p.lookOf, s)
		// a controller may still look for its disks (disksRest)
		rest := disksRest - time.Duration(s.Uptime)*time.Second
		if len(c.gone) == 0 || len(c.other) > 0 || rest <= 0 {
			break
		}
		if !said {
			fmt.Fprintf(a.stderr, "The rescue system of %s has just started, and does not show every disk of --disks yet: ump waits for them (up to %s).\n", p.m.Name, fmtWait(rest))
		}
		sleepCtx(ctx, min(rest, waitPoll))
	}
	if wrong := append(c.other, c.gone...); len(wrong) > 0 {
		return fmt.Errorf("%s. The kernel gives such names anew at every start. %s", strings.Join(wrong, ". "), a.unwritten(ctx, p, e))
	}
	if len(c.are) > 0 {
		fmt.Fprintf(a.stderr, "%s.\n", strings.Join(c.are, "; "))
	}
	if len(c.theirs) > 0 {
		fmt.Fprintf(a.stderr, "%s (the names are those of the rescue system: ump did not read what they are in the installed system).\n", strings.Join(c.theirs, "; "))
	}
	if len(c.unknown) > 0 {
		// (a link by a disk's number, say, or a name that is wrong: of that
		// the installer says so)
		fmt.Fprintf(a.stderr, "ump could not compare %s with the running system: the kernel gives no disk such a name.\n", strings.Join(c.unknown, ", "))
	}
	return nil
}

// comparedNames is what compareNames says of the names, a text for each.
type comparedNames struct {
	are     []string // nothing speaks against them
	theirs  []string // nor against these, but what they are in the server's own system is not known
	gone    []string // the rescue system has no disk for them
	other   []string // they are another disk
	unknown []string // neither look has a disk of that name
}

// compareNames says of each name what it is in the rescue system (now), and
// compares that with what it was before (nil: nobody looked).
func compareNames(names []string, before func(name string) *disks.Survey, now *disks.Survey) (c comparedNames) {
	for _, word := range names {
		then := before(word)
		where, are := "the running system", &c.are
		if then == nil || then.InMemory {
			where, are = "the rescue system that ran before", &c.theirs
		}
		all := namesOf(word, then, now)
		if all == nil {
			c.unknown = append(c.unknown, word)
		}
		for _, name := range all {
			was, is := then.Named(name), now.Named(name)
			if is == nil {
				c.gone = append(c.gone, fmt.Sprintf("%s is not there in the rescue system: in %s it was %s. %s", name, where, diskText(was), meant(was, now)))
				continue
			}
			text := name + " is " + diskText(is)
			if was == nil {
				switch {
				case then == nil:
				case name != word:
					// a pattern, which did not stand for this disk
					c.other = append(c.other, fmt.Sprintf("%s in the rescue system, and %s had no disk of that name", text, where))
					continue
				default:
					text += ", and " + where + " had no disk of that name"
				}
				*are = append(*are, text)
				continue
			}
			same, known := was.Same(is)
			that := find(was, now)
			switch {
			case same:
				*are = append(*are, text+", as in "+where)
			case that == nil && was.Size != is.Size && serial(was) != "-" && strings.EqualFold(serial(was), serial(is)):
				c.other = append(c.other, fmt.Sprintf("%s in the rescue system, and in %s it had another size, %s%s", text, where, size(was.Size), ifMeant(is)))
			case known, that != nil, find(is, then) != nil:
				c.other = append(c.other, fmt.Sprintf("%s in the rescue system, and in %s it was another disk: %s. %s", text, where, diskText(was), meant(was, now)))
			case len(was.SeenAs) > len(is.SeenAs):
				// (a virtual machine may number the places anew without the
				// disk that is missing: the same place proves nothing then)
				c.other = append(c.other, fmt.Sprintf("%s in the rescue system, and in %s there were more disks with that number: nothing says which of them this is%s", text, where, ifMeant(is)))
			default:
				why, like := "the two systems show no serial number or WWID that says it", "its size is the same"
				if len(was.SeenAs)+len(is.SeenAs) > 0 {
					why = "another disk has the same serial number"
				}
				if placed(was) && placed(is) {
					like = "its size and its connection are the same"
				}
				*are = append(*are, fmt.Sprintf("%s, which cannot be compared for certain with %s (%s; %s)", text, where, why, like))
			}
		}
	}
	return c
}

// namesOf are the kernel's names of the disks that word stands for in one of
// the looks: itself, or what it fits as a pattern, which the installer's shell
// fills in; nil where there is none.
func namesOf(word string, looks ...*disks.Survey) []string {
	var names []string
	for _, s := range looks {
		if s == nil {
			continue
		}
		for i := range s.Disks {
			name := "/dev/" + strings.ReplaceAll(s.Disks[i].Name, "!", "/")
			if fits, _ := path.Match(strings.ReplaceAll(word, "[!", "[^"), name); fits && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names
}

// find is the disk of s that d is by its serial number or WWID; nil where none
// is.
func find(d *disks.Disk, s *disks.Survey) *disks.Disk {
	i := slices.IndexFunc(s.Disks, func(e disks.Disk) bool { same, _ := d.Same(&e); return same })
	if i < 0 {
		return nil
	}
	return &s.Disks[i]
}

// placed says whether the look has where the disk is connected.
func placed(d *disks.Disk) bool {
	return slices.ContainsFunc(d.Links, func(l string) bool { return strings.HasPrefix(l, "/dev/disk/by-path/") })
}

// meant says how the disk that was is called in every system, and what it is
// called in now.
func meant(was *disks.Disk, now *disks.Survey) string {
	is := find(was, now)
	if is == nil {
		text := "The rescue system shows no disk of that size with that number"
		if known, _ := was.Same(was); !known {
			text = "Nothing says which disk that is now"
		}
		if link := was.Path(); link != "" {
			text += "; its path was " + link
		}
		return text
	}
	if link := is.Path(); link != "" {
		return fmt.Sprintf("That one is /dev/%s now, and %s in every system: name it so", is.Name, link)
	}
	return fmt.Sprintf("That one is /dev/%s now, and has no path below /dev/disk/by-id", is.Name)
}

// ifMeant says how to name d where a person knows that it is the right one.
func ifMeant(d *disks.Disk) string {
	if link := d.Path(); link != "" {
		return ". Where it is the disk that was meant, name it " + link
	}
	return ""
}

// diskText says which disk d is.
func diskText(d *disks.Disk) string {
	sn := "no serial number"
	if x := serial(d); x != "-" {
		sn = "serial number " + x
	}
	return fmt.Sprintf("%s %s %s, %s", size(d.Size), diskKind(d.Kind), nonEmpty(oneLine(d.Model), "(unknown model)"), sn)
}
