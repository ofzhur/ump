// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/disks"
)

// What the question of ump server reinstall says of the disks it is
// about: the sentence of a look at them in the running system.

// disksWait is how long that question waits in all, for the way in and
// the look.
var disksWait = 20 * time.Second

// disksEnd is the part of it that is left to the script for taking down
// what it made, and to the connection.
const disksEnd = 3 * time.Second

// diskWords is what the question about the reinstall of p begins with,
// with a blank after it: what is on the disks, and where all of it goes
// the question whether it may. It is empty where nobody is asked, where
// nothing is erased (--dry-run, --keep-data), and where no look at the
// running system came to an end in time: the question is then the one it
// is without. What was seen stays in the plan, for the rescue system
// (checkNames, chooseDisk). A dry run of Talos looks all the same: it leaves
// the server in the rescue system, and no later run can see that a disk is
// missing there (talosInstall.missing).
func (a *app) diskWords(cmd *cobra.Command, p *installPlan, o installOptions) (string, error) {
	addr := primaryAddress(p.m)
	if o.yes || o.dryRun && p.talos == nil || p.keep != nil || addr == "" || a.isTTY == nil || !a.isTTY() {
		return "", nil
	}
	whole := cmd.Context()
	ctx, cancel := context.WithTimeout(whole, disksWait)
	defer cancel()
	l := &diskLook{a: a, cmd: cmd, m: p.m, p: p}
	user, probe, ok, _ := l.access(ctx, addr)
	if err := whole.Err(); err != nil {
		return "", err
	}
	// UMP's rescue system is no running system, and the script knows Linux
	if !ok || probe.rescue() || probe.freebsd() {
		if p.shut = !ok; ok && probe.rescue() && len(p.kernelNames()) > 0 {
			// (what cannot be read here is asked for again in checkNames)
			_ = a.readNames(whole, p, user, addr, l.identities(), false)
		}
		return "", nil
	}
	end, _ := ctx.Deadline()
	left := max(time.Until(end), time.Millisecond)
	l.options.Limit = max(left-disksEnd, time.Second)
	s, err := l.lookFor(left, user, addr, l.identities(), false)
	if werr := whole.Err(); werr != nil {
		return "", werr
	}
	if err != nil {
		fmt.Fprintf(a.stderr, "What is on the disks of %s is not known: %v.\n", p.m.Name, err)
		return "", nil
	}
	if s.Word() == disks.NotLooked {
		return "", nil
	}
	// (over 64 disks there is no list of them, and nothing to compare)
	if p.talos != nil || len(s.Disks) > 0 {
		a.saw(whole, l, s, user, addr)
	}
	if o.dryRun {
		return "", nil
	}
	words := diskSentence(p.m.Name, s) + " "
	volumes := p.volumesErased(s)
	for _, v := range volumes {
		words += v + " "
	}
	// --disks leaves the others alone, and an unattended installation
	// says by itself what it may erase
	all := len(p.spec.Disks) == 0
	if p.talos != nil {
		all = p.talos.eraseAll
	}
	if all && !o.unattended && (s.Word() != disks.Blank || len(volumes) > 0) {
		words += "Erase all of it? "
	}
	return words, nil
}

// maxVolumesNamed is how many volumes of the provider the question names.
const maxVolumesNamed = 3

// volumesErased says which volumes of the provider hold something and are
// erased by the installation of p. A volume does not count for the word and
// the sentence of a server, since a decision about the disks leaves it
// alone, but an installer that is told no disks takes every one that is
// neither USB nor read-only. Talos takes one, or two, and is said to erase a
// volume only where it is certain to.
func (p *installPlan) volumesErased(s *disks.Survey) []string {
	var said []string
	for i := range s.Disks {
		d := &s.Disks[i]
		if d.Kind != disks.DiskVolume || d.ReadOnly || !p.mayErase(s, d) {
			continue
		}
		if text := s.DiskSentence(d.Key); text != "" {
			said = append(said, text+": it is erased too.")
		}
	}
	if n := len(said) - maxVolumesNamed; n > 0 {
		more := fmt.Sprintf("%d more volumes of the provider hold something: they are erased too.", n)
		if n == 1 {
			more = "One more volume of the provider holds something: it is erased too."
		}
		said = append(said[:maxVolumesNamed], more)
	}
	return said
}

// mayErase says whether the installation may erase a disk that nobody named
// (--disks): an unattended one has a rule of its own, and takes blank disks
// alone, or those that the machine's last boot reported, by their WWN or
// serial number; and Talos erases one disk, or two (talosInstall.known).
func (p *installPlan) mayErase(s *disks.Survey, d *disks.Disk) bool {
	switch {
	case p.talos != nil:
		return p.talos.known(p, s, d.Key)
	case len(p.spec.Disks) > 0:
		return false
	case p.disks == nil:
		return true
	case p.disks.Rule != provider.DisksSeen:
		return false
	}
	return slices.ContainsFunc(p.disks.Disks, func(id string) bool {
		_, v, _ := strings.Cut(id, ":")
		for _, prefix := range []string{"0x", "naa.", "eui.", "uuid."} {
			v = strings.TrimPrefix(v, prefix)
		}
		return slices.ContainsFunc(d.IDs, func(i disks.Identity) bool {
			return i.Kind != disks.IDTable && i.Kind != disks.IDNamespace && strings.EqualFold(i.Value, v)
		})
	})
}
