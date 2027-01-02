// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	inst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/profile"
	"github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/internal/state"
	"github.com/ofzhur/ump/internal/talos"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install"
)

// Talos is installed like the other systems, but for three things. The
// installer gets the machine configuration (--machine-config), with the keys
// of a cluster in it, so it goes only to a rescue system that has proved
// itself, and is removed from there. One disk is erased, or two that become a
// mirror, and the others stay. And the new system has no SSH: ump asks its API
// who it is.

// talosInstall is what an installation of Talos has beside the others.
type talosInstall struct {
	// plan is what its installer gets beside the specification
	plan *inst.TalosPlan
	// eraseAll is --erase-all: the other disks are erased as well
	eraseAll bool
	// offer says that ump's question offers two disks as a mirror
	// (chooseDisk), and noOffer why it does not. Neither is set where ump
	// did not ask the storage about it (offerMirror).
	offer   bool
	noOffer error
}

// mirror says that the installation of p puts Talos on two disks as a mirror.
func (p *installPlan) mirror() bool { return p.talos != nil && len(p.spec.Disks) == 2 }

// theKeys are what an error calls the machine configuration that did not go
// anywhere.
const theKeys = "the machine configuration, with the keys of the cluster,"

// heardOf is how long ump waits for a Ctrl-C that ssh may have had before it.
const heardOf = 250 * time.Millisecond

// disksRest is how long after its start UMP's rescue system is taken to have
// found all disks of a server: a controller may show them seconds after SSH
// answers.
var disksRest = 30 * time.Second

// stableDisk is a path that names the same disk at every start. The kernel
// gives a name such as sda or nvme0n1 anew each time, and the installation
// begins with a start: that of the rescue system.
var stableDisk = regexp.MustCompile(`^/dev/disk/by-(id|path)/[^/]+$`)

// talosImage is the name of a published profile of Talos, and of its image.
var talosImage = regexp.MustCompile(`^talos-[0-9]+\.[0-9]+$`)

// namesTalos says that the flags name Talos by the name of its image or of its
// published profile. (A profile of one's own is known once it is read.)
func namesTalos(o installOptions) bool {
	return talosImage.MatchString(nonEmpty(o.os, o.profile))
}

// readMachineConfig reads --machine-config, a file or standard input (-), and
// checks it; nil without the flag. It is read once, before anything else
// happens. yes is --yes.
func (a *app) readMachineConfig(cmd *cobra.Command, path string, yes bool) (*talos.MachineConfig, error) {
	if path == "" {
		return nil, nil
	}
	var data []byte
	if path == "-" {
		if !yes {
			return nil, usageErrorf(cmd, "--machine-config - reads the machine configuration from standard input, where no question can be answered then: add --yes")
		}
		// (a read that Ctrl-C ends, as the questions have it)
		text, err := a.newPrompterTo(cmd.Context(), io.Discard).await(func() (string, error) {
			b, err := io.ReadAll(io.LimitReader(a.input(), talos.MaxSize+1))
			return string(b), err
		})
		if err != nil {
			return nil, err
		}
		data = []byte(text)
	} else {
		f, err := os.Open(expandHome(path))
		if err != nil {
			return nil, withExit(exitUsage, fmt.Errorf("--machine-config: %w", err))
		}
		defer f.Close()
		if s, err := f.Stat(); err == nil && s.Mode().IsRegular() && s.Mode().Perm()&0o077 != 0 && runtime.GOOS != "windows" {
			fmt.Fprintf(a.stderr, "Warning: others on this computer can read %s (mode %04o), and it has the secrets of the cluster in it: chmod 600 %s\n", path, s.Mode().Perm(), shellJoin([]string{path}))
		}
		if data, err = io.ReadAll(io.LimitReader(f, talos.MaxSize+1)); err != nil {
			return nil, withExit(exitUsage, fmt.Errorf("--machine-config: %w", err))
		}
	}
	c, err := talos.Parse(data)
	if err != nil {
		return nil, withExit(exitUsage, err)
	}
	return c, nil
}

// machineConfigs reads the machine configurations of the servers of a
// multiinstall, each file once (standard input as well), and says whether all
// of them get Talos.
func (a *app) machineConfigs(cmd *cobra.Command, entries []multiEntry, yes bool) (all bool, err error) {
	read := map[string]*talos.MachineConfig{}
	all = true
	for i := range entries {
		e := &entries[i]
		path := e.o.machineConfig
		if path == "" {
			all = false
			if namesTalos(e.o) {
				if err := talosFlags(cmd, nonEmpty(e.o.os, e.o.profile), e.o, e.f); err != nil {
					return false, e.inPlan(err)
				}
			}
			continue
		}
		if read[path] == nil {
			if read[path], err = a.readMachineConfig(cmd, path, yes); err != nil {
				return false, e.inPlan(err)
			}
		}
		e.f.machine = read[path]
	}
	return all, nil
}

// talosHosts refuses --hosts and --playbook where only Talos is installed.
const talosHosts = "--hosts and --playbook narrow the provisioning, and Talos has none: ump provision needs SSH"

// talosFlags checks the flags of an installation against its system os, once
// that is known (exit status 2): those of Talos are for Talos alone, and Talos
// takes some of the others not.
func talosFlags(cmd *cobra.Command, os string, o installOptions, f installFlags) error {
	if profile.Family(os) != "talos" {
		for _, flag := range []struct {
			name  string
			given bool
		}{{"--machine-config", o.machineConfig != ""}, {"--network-from-config", o.networkFromConfig}, {"--erase-all", o.eraseAll}} {
			if flag.given {
				return usageErrorf(cmd, "%s is for Talos alone, and this installs %s", flag.name, os)
			}
		}
		return nil
	}
	const unattended = "an unattended installation of Talos would have to keep the machine configuration, with its secrets, until the machine fetches it: "
	switch {
	case o.unattended:
		return withExit(exitUsage, errors.New(unattended+"leave --unattended out"))
	case o.standing:
		return withExit(exitUsage, errors.New(unattended+"ump server reinstall NAME --machine-config FILE installs it"))
	case f.keep != nil:
		return withExit(exitUsage, errors.New("Talos keeps data by leaving the other disks alone: leave --keep-data out"))
	case f.machine == nil:
		return withExit(exitUsage, errors.New("Talos needs a machine configuration: --machine-config FILE (docs/talos.md)"))
	}
	if o.disks == "" {
		return nil
	}
	named := strings.Split(o.disks, ",")
	if len(named) > 2 {
		return usageErrorf(cmd, "--disks names %d disks, and Talos takes one, or two as a mirror", len(named))
	}
	for _, d := range named {
		// (a name that the installer's shell takes for several, or fills in
		// as a pattern, does not say which two disks a mirror is on)
		if len(named) == 2 && strings.ContainsAny(d, " \t\n*?[") {
			return usageErrorf(cmd, "--disks: %q has a blank or a pattern in it: write the paths of both disks of a mirror in full, with nothing but a comma between them", d)
		}
		if !stableDisk.MatchString(d) {
			return withExit(exitUsage, fmt.Errorf("--disks %s: name the disk by its path under /dev/disk/by-id. The kernel gives names such as /dev/sda anew at every start, so in the rescue system this one may be another disk, which would be erased. Without --disks ump server reinstall asks there which disk it is", nonEmpty(d, o.disks)))
		}
	}
	if len(named) == 2 && named[0] == named[1] {
		return usageErrorf(cmd, "--disks names one disk twice")
	}
	return nil
}

// planTalos finishes the machine configuration for the server of p, and asks
// the storage what the installation needs: all of it before anything restarts.
func (a *app) planTalos(ctx context.Context, p *installPlan, o installOptions, c *talos.MachineConfig) (err error) {
	t := inst.TalosOptions{Provider: p.m.Provider, Hostname: p.hostname, OwnHostname: o.hostname != "", NetworkFromConfig: o.networkFromConfig, EraseOthers: o.eraseAll}
	t.Address, _ = netip.ParseAddr(primaryAddress(p.m))
	if u := p.spec.Network.Uplink; u != nil {
		t.Nameservers = inst.Resolvers(u.DNS)
	}
	p.talos = &talosInstall{eraseAll: o.eraseAll}
	if p.talos.plan, err = inst.PlanTalos(c, t); err != nil {
		return withExit(exitUsage, err)
	}
	// the installer comes from the storage and reads the keys of the cluster,
	// and so does the system that it runs in
	for _, storage := range []string{p.storage, p.rescueURL} {
		if err := inst.PlainStorage(storage); err != nil {
			return withExit(exitUsage, fmt.Errorf("%w. %s was not touched", err, p.m.Name))
		}
	}
	if p.mirror() {
		if err := p.talos.otherArray(); err != nil {
			return withExit(exitUsage, fmt.Errorf("%w. %s was not touched", err, p.m.Name))
		}
	}
	p.talos.plan.SetMirror(p.mirror())
	if err := a.checkTalosStorage(ctx, p, p.mirror()); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		code := exitGeneric
		if errors.Is(err, install.ErrNotCovered) {
			code = exitUsage
		}
		return withExit(code, fmt.Errorf("%w. %s was not touched", err, p.m.Name))
	}
	return nil
}

// checkTalosStorage asks the storage of p whether it has the Talos that p
// installs, and an installer that can put it on one disk, or on two as a
// mirror.
func (a *app) checkTalosStorage(ctx context.Context, p *installPlan, mirror bool) error {
	in := install.Installation{Machine: p.m, Spec: p.spec, Storage: p.storage, StorageClient: a.httpClient, TalosMirror: mirror}
	return in.CheckStorage(ctx)
}

// otherArray is the error of a machine configuration with a RAIDArrayConfig
// that is not the mirror's: the installer refuses it, in the rescue system.
// Whether one of the mirror's name is this mirror's, the installer alone sees.
func (t *talosInstall) otherArray() error {
	if arrays := t.plan.Info().Arrays; len(arrays) > 0 && !slices.Equal(arrays, []string{"boot"}) {
		return errors.New("the machine configuration has a RAIDArrayConfig that is not the one of this mirror: take it out, and add it after the first start")
	}
	return nil
}

// asks says that neither the flags nor the layout of p say which disk Talos
// goes on: ump asks a person in the rescue system (chooseDisk).
func (t *talosInstall) asks(p *installPlan) bool {
	return !t.eraseAll && len(p.spec.Disks) == 0 && slices.Contains(p.spec.Layout.Parts[0].Target, "first")
}

// offerMirror finds out, before anything restarts, whether that question may
// offer a mirror. What speaks against it ends nothing: ump says it with the
// question, where two disks could be one.
func (a *app) offerMirror(ctx context.Context, p *installPlan) error {
	t := p.talos
	if !t.asks(p) {
		return nil
	}
	if t.noOffer = t.otherArray(); t.noOffer == nil {
		t.noOffer = a.checkTalosStorage(ctx, p, true)
	}
	t.offer = t.noOffer == nil
	return ctx.Err()
}

// notOffered is what ump says where two disks could be a mirror and its
// question offers none.
func (t *talosInstall) notOffered() string {
	if errors.Is(t.noOffer, install.ErrNotCovered) && !errors.Is(t.noOffer, install.ErrNotInStorage) {
		return "The installer in the storage makes no mirror for Talos yet: publish the installer of this version of ump."
	}
	return fmt.Sprintf("No mirror is offered: %v.", t.noOffer)
}

// says are the plan's lines for the person who installs.
func (t *talosInstall) says(p *installPlan) []string {
	lines := append(t.plan.Says(), "way in: "+t.way(p))
	if may, _ := t.stock(p); may {
		lines = append(lines, "host key: nothing reports the one of the provider's own installation, so the first one is believed"+believedKeys)
	}
	if t.booted(p) {
		lines = append(lines, "host key: the rescue system reports its own over the network that "+p.m.Name+" starts from; whoever is on that network can answer in its place, and gets the machine configuration, with the keys of the cluster")
	}
	return lines
}

// letsIn says that the provider has a rescue system for m that ump can log in
// to.
func letsIn(m provider.Machine, prov provider.Provider) bool {
	kr, ok := prov.(provider.KeylessRescue)
	if ok && kr.RescueTakesNoKey(m) {
		return false
	}
	_, ok = prov.(provider.Rescue)
	return ok
}

// via is --via for Talos: auto takes the provider's rescue system where there
// is one. The running system is believed only where ssh knows its host key.
func (t *talosInstall) via(p *installPlan) string {
	if p.via != "direct" && letsIn(p.m, p.prov) {
		return "provider"
	}
	return p.via
}

// stock says that the provider's own installation, which erases the server, is
// a way in: certainly, or where the running system does not let ump in.
func (t *talosInstall) stock(p *installPlan) (may, certain bool) {
	_, ok := p.prov.(provider.StockInstaller)
	_, rescue := p.prov.(provider.Rescue)
	return ok && t.eraseAll && p.via != "direct" && !letsIn(p.m, p.prov) && (p.via != "provider" || rescue), p.via == "provider"
}

// booted says that the way in is a network boot, which ump waits for.
func (t *talosInstall) booted(p *installPlan) bool {
	_, waits := p.prov.(provider.RescueWaiter)
	return waits && t.via(p) == "provider" && letsIn(p.m, p.prov)
}

// way names the way into the UMP rescue system.
func (t *talosInstall) way(p *installPlan) string {
	may, certain := t.stock(p)
	switch {
	case t.booted(p):
		return "a network boot of the UMP rescue system"
	case t.via(p) == "provider" && letsIn(p.m, p.prov):
		return "the rescue system of " + providerName(p.m)
	case may && certain:
		return "the provider's own installation"
	case may:
		return "the running system over SSH, whose host key this computer has to know, else the provider's own installation"
	}
	return "the running system over SSH, whose host key this computer has to know"
}

// cluster is what the question says of the machine configuration.
func (t *talosInstall) cluster() string {
	i := t.plan.Info()
	s := map[string]string{talos.ControlPlane: "Control plane", talos.Worker: "Worker"}[i.MachineType] + " of "
	if i.Cluster != "" {
		s += fmt.Sprintf("the cluster %q", i.Cluster)
	} else {
		s += "a cluster without a name"
	}
	if i.Endpoint != "" {
		s += ", " + i.Endpoint
	}
	return s + "."
}

// erased says which disk of the server of p the installation erases, or which
// two; asks says that a person can be asked for it in the rescue system
// (chooseDisk).
func (t *talosInstall) erased(p *installPlan, asks bool) string {
	disk, pattern := strings.Join(p.spec.Disks, " and "), ""
	if target := p.spec.Layout.Parts[0].Target; disk == "" && !slices.Contains(target, "first") {
		pattern = strings.Join(target, ", ")
	}
	switch {
	case t.eraseAll && p.mirror():
		return "Every disk of the server is erased; Talos goes on " + disk + " as a mirror."
	case p.mirror():
		return "Its disks " + disk + " are erased and become a mirror; the other disks stay as they are."
	case t.eraseAll && disk != "":
		return "Every disk of the server is erased; Talos goes on " + disk + "."
	case t.eraseAll && pattern != "":
		return "Every disk of the server is erased; Talos goes on the one that the layout names (" + pattern + ")."
	case t.eraseAll:
		return "Every disk of the server is erased; Talos goes on the first of 10 GB or more."
	case disk != "":
		return "Its disk " + disk + " is erased; the other disks stay as they are."
	case pattern != "":
		return "The disk that the layout names in the rescue system (" + pattern + ") is erased; the other disks stay as they are."
	}
	if !asks {
		return "Its one disk is erased. Where it has several, the installer stops in the rescue system and writes nothing: --disks names one, --erase-all erases them all."
	}
	if t.offer {
		return "One disk is erased, the only one or the one you name once the rescue system runs, or two that you choose there for a mirror; the others stay as they are."
	}
	return "One disk is erased: the only one, or the one you name once the rescue system runs; the others stay as they are."
}

// question is the question of a reinstall with Talos, without what stands
// behind it for every system.
func (t *talosInstall) question(p *installPlan) string {
	q := fmt.Sprintf("Install %s on %s as %s? %s %s", p.what(), describeRef(p.m), p.hostname, t.erased(p, true), t.cluster())
	return q + t.stockWords(p, "it")
}

// stockWords says, with a blank before it, that the provider installs a system
// of its own on the server first, which is called name; nothing where it does
// not.
func (t *talosInstall) stockWords(p *installPlan, name string) string {
	switch may, certain := t.stock(p); {
	case may && certain:
		return fmt.Sprintf(" The provider installs its own Linux on %s first, which erases it.", name)
	case may:
		return fmt.Sprintf(" Where the running system does not let ump in, the provider installs its own Linux on %s first, which erases it.", name)
	}
	return ""
}

// someDisksNames are the servers of plans where Talos takes one disk, and those
// where it takes two, and the others stay.
func someDisksNames(plans []*installPlan) (one, two []string) {
	for _, p := range plans {
		switch {
		case p.talos == nil || p.talos.eraseAll:
		case p.mirror():
			two = append(two, p.ref)
		default:
			one = append(one, p.ref)
		}
	}
	return one, two
}

// known says that an installation is certain to erase the disk with the key.
func (t *talosInstall) known(p *installPlan, s *disks.Survey, key string) bool {
	if t.eraseAll {
		return true
	}
	takes := talosDisks(s)
	if len(p.spec.Disks) == 0 {
		return len(takes) == 1 && takes[0].Key == key
	}
	return slices.ContainsFunc(p.spec.Disks, func(path string) bool {
		d := byID(takes, path)
		return d != nil && d.Key == key
	})
}

// byID is the disk that a path under /dev/disk/by-id names, by the serial
// number or WWID in it; nil where that is not certain.
func byID(all []*disks.Disk, path string) *disks.Disk {
	name := strings.ToLower(path[strings.LastIndexByte(path, '/')+1:])
	var found *disks.Disk
	for _, d := range all {
		if !slices.ContainsFunc(d.IDs, func(i disks.Identity) bool {
			// (one of a few characters may be in any name)
			return i.Kind != disks.IDTable && i.Kind != disks.IDNamespace && len(i.Value) > 3 && strings.Contains(name, i.Value)
		}) {
			continue
		}
		if found != nil {
			return nil
		}
		found = d
	}
	return found
}

// talosDisks are the disks of a server that Talos can go on, as the installer
// counts them: neither USB disks nor read-only ones.
func talosDisks(s *disks.Survey) []*disks.Disk {
	var found []*disks.Disk
	for i := range s.Disks {
		if d := &s.Disks[i]; d.Kind != disks.DiskUSB && !d.ReadOnly {
			found = append(found, d)
		}
	}
	return found
}

// diskLine says which disk d of s is, and what is on it.
func diskLine(s *disks.Survey, d *disks.Disk) string {
	_, holds, some := strings.Cut(s.DiskSentence(d.Key), "holds ")
	switch {
	case some:
		holds = "holds " + holds
	case d.Word == disks.Blank:
		holds = "looks empty"
	default:
		holds = "nothing is known to be on it"
	}
	return fmt.Sprintf("%-13s %-9s %-6s %s, serial number %s: %s", "/dev/"+d.Name, size(d.Size), diskKind(d.Kind), nonEmpty(oneLine(d.Model), "unknown model"), serial(d), holds)
}

// missing says which of the disks that the running system had (seen) are not in
// s, a look in the rescue system; empty where none is, or nobody looked before.
// They are counted, as a disk without a serial number is not known again.
func (t *talosInstall) missing(seen, s *disks.Survey) string {
	if seen == nil {
		return ""
	}
	had, has := talosDisks(seen), talosDisks(s)
	if len(has) >= len(had) {
		return ""
	}
	text := fmt.Sprintf("The running system had %s, and the rescue system shows %d", plural(len(had), "disk"), len(has))
	for _, d := range had {
		if _, there := seen.SameDisk(*d, s); !there {
			text += "; not there: " + strings.Join(strings.Fields(diskLine(seen, d)), " ")
		}
	}
	return text
}

// chooseDisk looks at the disks in the UMP rescue system where the
// installation is about to run (e), where neither the flags nor the layout say
// which one Talos goes on. The only one is said before it is erased. Of
// several a person is asked for one, or for two as a mirror (ask), and the
// installer refuses to choose where nobody is asked. A disk that the running
// system had and that is not there makes a question too, for the one that is
// left may be the wrong one; and one disk alone is looked at again where
// others may come late (disksRest). Where the disks cannot be looked at, the
// installer decides.
func (a *app) chooseDisk(cmd *cobra.Command, p *installPlan, e *installEntry, ask bool) error {
	if !p.talos.asks(p) {
		return nil
	}
	ctx, missing := cmd.Context(), ""
	var s *disks.Survey
	l := &diskLook{a: a, cmd: cmd, m: p.m, p: p, options: disks.Options{Rescue: true}}
	for again := false; ; again = true {
		var err error
		s, err = l.look(e.user, e.addr, []string{p.keyPath}, true)
		switch {
		case ctx.Err() != nil:
			fmt.Fprintf(a.stderr, "%s.\n", a.unwritten(ctx, p, e))
			return ctx.Err()
		case errors.Is(err, disks.ErrInstallerRunning):
			return err
		case err != nil && p.seen != nil && len(talosDisks(p.seen)) > 1:
			return fmt.Errorf("%w. %s has several disks, and which one Talos goes on cannot be asked: --disks names it. %s", err, p.m.Name, a.unwritten(ctx, p, e))
		case err != nil:
			fmt.Fprintf(a.stderr, "What is on the disks of %s is not known: %v.\n", p.m.Name, err)
			return nil
		}
		missing = p.talos.missing(p.seen, s)
		rest := disksRest - time.Duration(s.Uptime)*time.Second
		if again || rest <= 0 || missing == "" && (p.seen != nil || len(talosDisks(s)) > 1) {
			break
		}
		fmt.Fprintf(a.stderr, "The rescue system of %s has just started, and may find more disks: ump looks again in %s.\n", p.m.Name, fmtWait(rest))
		sleepCtx(ctx, rest)
	}
	found := talosDisks(s)
	if len(found) == 1 && missing == "" {
		fmt.Fprintf(a.stderr, "Talos goes on the one disk of %s: %s\n", p.m.Name, strings.Join(strings.Fields(diskLine(s, found[0])), " "))
		return nil
	}
	if missing != "" {
		fmt.Fprintf(a.stderr, "%s.\n", missing)
	}
	if ui := a.resolverUI(cmd); ask && ui != nil && len(found) > 0 {
		items := make([]string, len(found))
		for i, d := range found {
			items[i] = diskLine(s, d)
		}
		pairs := a.pairsOffered(ctx, p, s, found)
		question := "Which disk is Talos installed on? It is erased, and the others stay as they are."
		var mirrors []menuLine
		for _, m := range pairs {
			question = "Which disk is Talos installed on? What you choose is erased, and the others stay as they are."
			mirrors = append(mirrors, menuLine{fmt.Sprintf("%d+%d", m[0]+1, m[1]+1),
				fmt.Sprintf("a mirror of %d and %d: both are erased with all that is on them, each gets all of Talos, and one may die", m[0]+1, m[1]+1)})
		}
		i, err := ui.chooseWith(question, mirrors, items, -1)
		if err != nil {
			fmt.Fprintf(a.stderr, "%s.\n", a.unwritten(ctx, p, e))
			if errors.Is(err, errQuit) {
				err = withExit(exitAborted, errors.New("aborted"))
			}
			return err
		}
		if i < len(pairs) {
			p.spec.Disks = []string{"/dev/" + found[pairs[i][0]].Name, "/dev/" + found[pairs[i][1]].Name}
		} else {
			p.spec.Disks = []string{"/dev/" + found[i-len(pairs)].Name}
		}
		p.talos.plan.SetMirror(p.mirror())
		p.specJSON, err = p.spec.JSON()
		return err
	}
	return nil
}

// maxPairsOffered is how many mirrors the question offers at most: four disks
// of one size can be six.
const maxPairsOffered = 3

// pairsOffered are the mirrors that the question offers of the disks of s:
// the places in found, two and two. Where two disks could be one and none is
// offered, or none could and the question before the restart spoke of two, it
// says why.
func (a *app) pairsOffered(ctx context.Context, p *installPlan, s *disks.Survey, found []*disks.Disk) [][2]int {
	pairs, t := s.MirrorPairs(), p.talos
	if len(pairs) > 0 && errors.Is(t.noOffer, install.ErrStorage) {
		// (it did not answer before the restart, minutes ago)
		t.noOffer = a.checkTalosStorage(ctx, p, true)
		t.offer = t.noOffer == nil
	}
	switch {
	case ctx.Err() != nil:
		return nil
	case len(pairs) == 0:
		if t.offer && len(found) > 1 {
			fmt.Fprintln(a.stderr, "No two of these disks are offered as a mirror: that takes two of one size (within 64 MiB) and of 10 GB or more, each with a serial number of its own, and no volume of the provider.")
		}
		return nil
	case t.noOffer != nil:
		fmt.Fprintln(a.stderr, t.notOffered())
		return nil
	case !t.offer:
		return nil
	case len(pairs) > maxPairsOffered:
		fmt.Fprintln(a.stderr, "Two disks of one size can be a mirror: --disks A,B names them. To make one, answer q and run this again with the paths of both under /dev/disk/by-id.")
		return nil
	}
	// (found has every disk of a pair: MirrorPairs leaves out more of them)
	place := func(key string) int {
		return slices.IndexFunc(found, func(d *disks.Disk) bool { return d.Key == key })
	}
	offered := make([][2]int, len(pairs))
	for i, keys := range pairs {
		offered[i] = [2]int{place(keys[0]), place(keys[1])}
	}
	return offered
}

// unwritten says of a server whose disks an installation left as they were
// where it is, and how its old system starts again.
func (a *app) unwritten(ctx context.Context, p *installPlan, e *installEntry) string {
	if e.via == "stock" {
		return fmt.Sprintf("The installer wrote nothing to the disks of %s, which have the provider's own installation; it stays in the UMP rescue system (%s)", p.m.Name, e.staging)
	}
	return fmt.Sprintf("Nothing was written to the disks of %s, which stays in the UMP rescue system (%s); %s", p.m.Name, e.staging, lowerFirst(a.oldSystemBack(ctx, p)))
}

// unproved is the error of a way into the UMP rescue system that did not prove
// that it is the server's (imageEntry.proved): nothing of the machine
// configuration goes there. why says what is missing.
func unproved(m provider.Machine, addr, why string) error {
	return withExit(exitUnreachable, fmt.Errorf("%s: nothing proves that the rescue system at %s is that of %s, and %s did not go there", why, addr, m.Name, theKeys))
}

// ranBefore is the error of a server that is in a UMP rescue system already,
// where no provider's rescue system leads out of it.
func ranBefore(m provider.Machine) error {
	return withExit(exitUnreachable, fmt.Errorf("%s is in a UMP rescue system that this run did not load, and nothing proves that it is %s: restart it into its own system first", m.Name, m.Name))
}

// unknownKey is the error of a server whose running system ump may not go
// through for Talos, since ssh does not know its host key: it is that system
// that gets the word by which the rescue system proves itself. ssh refuses a
// UMP rescue system that ran before as well, which says so itself.
func (a *app) unknownKey(ctx context.Context, p hostProbe, m provider.Machine, addr string, identities []string) error {
	if !strings.Contains(p.refused, "Host key verification failed") {
		return nil
	}
	l, err := a.loginFirst(ctx, "root", addr, identities, false, nil, 10*time.Second, inst.VersionCommand)
	if err != nil {
		return err
	}
	l.drop()
	if version, _ := inst.ParseVersion(l.out); l.code == 0 && version != "" {
		return ranBefore(m)
	}
	login := "ump ssh " + m.Name
	if doc, _, err := a.stateStore().Read(ctx); err == nil && talosServer(doc.Servers[m.Ref()]) {
		// (its provider has put a system of its own in the place of Talos)
		login += " --user root"
	}
	return withExit(exitUnreachable, fmt.Errorf("the host key of %s at %s is not known on this computer, and %s would go where it leads: log in once (%s), compare the key, run this again", m.Name, addr, theKeys, login))
}

// holdSignals keeps ump alive until release is called: a second Ctrl-C, which
// ends it the usual way (Main), and output that nobody takes any more (the tee
// behind ump gets the Ctrl-C as well) would leave the keys of a cluster behind.
func holdSignals() (release func()) {
	held := make(chan os.Signal, 1)
	signal.Notify(held, append(endSignals(), syscall.SIGPIPE)...)
	return func() { signal.Stop(held) }
}

// runTalos is runInstaller for Talos. The machine configuration goes to the
// rescue system with a command of its own, before the installer is fetched
// (inst.SendTalos), and is removed there whatever became of the installer. What
// the installer recorded of the new system comes back in e.
func (a *app) runTalos(ctx context.Context, p *installPlan, e *installEntry, args []string) (int, string, error) {
	if !e.proved {
		return -1, "", unproved(p.m, e.addr, "this run did not load it")
	}
	data, err := p.talos.plan.Input(p.specJSON)
	if err != nil {
		return -1, "", err
	}
	var buf bytes.Buffer
	shown := io.MultiWriter(a.stderr, &buf)
	remote := func(rctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		argv := withSSHOptions(a.sshTo(e.user, e.addr, []string{p.keyPath}, true, true, []string{command}), batchOptions(10*time.Second)...)
		code, err := a.sshExec(rctx, argv, stdin, stdout, stderr)
		if err == nil && (code == 255 || code < 0) {
			// Ctrl-C on a terminal ends ssh as well (-1: before it was
			// connected), which may be gone before ump hears of it
			code = 255
			sleepCtx(ctx, heardOf)
		}
		return code, err
	}
	release := holdSignals()
	defer release()
	calls := 0
	code, over, err := inst.SendTalos(ctx, func(ctx context.Context, command string, stdin io.Reader) (int, error) {
		calls++
		return remote(ctx, command, stdin, shown, shown)
	}, p.storage, p.keys, data, inst.TalosCleanTime/2)
	if calls == 0 {
		return code, "", err
	}
	if calls == 1 && code == 255 && ctx.Err() == nil {
		// ssh does not send a system that is not the pinned one anything
		if err := a.otherSystem(e.addr, buf.String()); err != nil {
			return code, "", err
		}
	}
	clean := inst.TalosClean
	if calls == 1 && (code == 255 || !over) {
		// the connection ended, and the command that writes the file may go
		// on for a moment
		clean = "sleep 1; " + clean
	}
	dry := slices.Contains(args, "--dry-run")
	fetched := calls == 2 && code == 0 && err == nil && ctx.Err() == nil
	if fetched {
		if !dry {
			args = append(args, inst.RecordArgs()...)
		}
		code, err = remote(ctx, inst.StartCommand(args), nil, shown, shown)
	}
	if ctx.Err() != nil {
		err = ctx.Err()
		fmt.Fprintf(a.stderr, "\nInterrupted: removing the machine configuration from the memory of the rescue system of %s (up to %s) ...\n", p.m.Name, fmtWait(inst.TalosCleanTime))
	}
	if inst.Still(ctx, func(ctx context.Context) error {
		code, err := remote(ctx, clean, nil, io.Discard, io.Discard)
		if err == nil && code != 0 {
			err = exitCode(code)
		}
		return err
	}) != nil {
		fmt.Fprintf(a.stderr, "Warning: %s.\n", inst.TalosLeft(p.m.Name))
	}
	release()
	out := buf.String()
	if ctx.Err() != nil && !inst.WritingBegan(out) {
		text := a.unwritten(ctx, p, e)
		if fetched && !dry {
			// (its next line may have gone with the connection)
			text = "As far as the installer came to say, " + lowerFirst(text)
		}
		fmt.Fprintf(a.stderr, "%s.\n", text)
	}
	if err == nil && code == 255 && !installerRan(out) {
		err = a.otherSystem(e.addr, out)
	}
	switch {
	case err != nil:
	case code == 0 && !dry:
		var record bytes.Buffer
		if code, err := remote(ctx, inst.RecordCommand, nil, &record, io.Discard); err == nil && code == 0 {
			_, e.facts = inst.ParseRecord(record.String())
		}
	case fetched:
	case code == 255:
		err = withExit(exitUnreachable, fmt.Errorf("the connection to %s ended before the installer was started. %s", e.addr, a.unwritten(ctx, p, e)))
	case calls == 1:
		err = fmt.Errorf("the machine configuration could not be put into the memory of the rescue system of %s (exit status %d, see above). %s", p.m.Name, code, a.unwritten(ctx, p, e))
	}
	return code, out, err
}

// startTalos is startInstalled for Talos. It has no SSH and no administrator:
// once it runs, its API shows a certificate that one of the cluster's
// authorities signed. The record comes back beside an error as well: the disk
// holds Talos by then, and that nobody can ask it is no reason to keep the old
// system's name in the state. Only where the old system answers there is none.
func (a *app) startTalos(cmd *cobra.Command, p *installPlan, r installRun, e *installEntry, result installResult) (installResult, *state.Install, error) {
	ctx, m := cmd.Context(), p.m
	details := ""
	for _, k := range []string{"image_version", "interfaces"} {
		if v := e.facts[k]; v != "" {
			details += k + "=" + v + " "
		}
	}
	record := installRecord(p.spec.OS, p.profile, p.layout(), p.hostname, "", details, a.now())
	result.InstalledAt = &record.At
	runs := p.spec.OS
	if record.ImageVersion != "" {
		runs = "Talos " + record.ImageVersion
	}
	// how says what is certain by then: Talos runs, or is on the disks alone
	mirrored := func(how string) {
		if p.mirror() {
			fmt.Fprintf(a.stderr, "Talos %s both disks. Nothing tells you when one dies: [UU] in \"talosctl -n %s read /proc/mdstat\" means both (docs/talos.md).\n", how, e.system)
		}
	}
	// failed ends with an error, and with the same words about a mirror: not
	// where a Talos answers that is not this one, which would tell of its own
	// disks
	failed := func(err error) (installResult, *state.Install, error) {
		mirrored("is on")
		return result, &record, err
	}
	diskBoot, err := bootFromDisks(ctx, m, p.prov, p.spec.OS+" is installed")
	if err != nil {
		return failed(err)
	}
	if r.noReboot {
		how := "a reboot"
		if diskBoot {
			how = "a reboot through the provider (ump server reboot " + p.ref + ")"
		}
		fmt.Fprintf(a.stderr, "Installed; %s stays in the %s, %s starts %s.\n", m.Name, e.rescue(), how, runs)
		mirrored("is on")
		return result, &record, nil
	}
	fmt.Fprintf(a.stderr, "Rebooting %s into %s ...\n", m.Name, runs)
	if err := a.rebootEntry(ctx, p, e, inst.RebootCommand, diskBoot, m.Name+" is installed"); err != nil {
		return failed(err)
	}
	result.Rebooted = true
	a.unpin(e.addr)

	info, addr, limit := p.talos.plan.Info(), e.system, a.waitLimit(waitTimeout)
	worker, waits := info.MachineType == talos.Worker, inst.TalosWaits(info.Endpoint)
	if worker {
		fmt.Fprintf(a.stderr, "A%s: up to %s. It is installed already; Ctrl-C ends the waiting only.\n", strings.TrimPrefix(waits, "a"), fmtWait(limit))
	}
	fmt.Fprintf(a.stderr, "Waiting for Talos on %s to show a certificate of its cluster on port %d (up to %s) ...", addr, inst.TalosPort, fmtWait(limit))
	start := time.Now()
	tick, dial := a.waitTicker(start), &talosDialer{a: a, addr: addr}
	answer, err := inst.AwaitTalos(ctx, func(ctx context.Context) (net.Conn, error) {
		tick()
		return dial.dial(ctx)
	}, p.talos.plan.Authorities(), start.Add(limit), waitPoll)
	switch {
	case err != nil:
		fmt.Fprintln(a.stderr)
		return failed(err)
	case answer == inst.TalosConfirmed:
		fmt.Fprintf(a.stderr, " up after %s.\n", time.Since(start).Round(time.Second))
		result.System = &installedSystem{Name: strings.TrimSuffix("Talos (v"+record.ImageVersion+")", " (v)")}
		fmt.Fprintf(a.stderr, "%s runs %s: its certificate is the cluster's.\n", m.Name, runs)
		mirrored("runs from")
		if !worker {
			fmt.Fprintf(a.stderr, "The first control plane of a new cluster needs, once and on no other: talosctl --talosconfig talosconfig -e %s -n %s bootstrap (docs/talos.md).\n", addr, addr)
		}
		return result, &record, nil
	}
	fmt.Fprintln(a.stderr)
	switch {
	case answer == inst.TalosOpen:
		return result, &record, errors.New(inst.TalosIsOpen(m.Name))
	case answer == inst.TalosOtherCluster:
		return result, &record, errors.New(inst.TalosIsOther(addr))
	case a.answers(ctx, addr):
		// Talos has no SSH: this is the rescue system still, or an old system
		l, err := a.loginFirst(ctx, "root", addr, []string{p.keyPath}, true, nil, 10*time.Second, inst.RescueProbe)
		if err != nil {
			return failed(err)
		}
		l.drop()
		if inst.ParseRescueProbe(l.out).Root == inst.RootMemory {
			return failed(withExit(exitUnreachable, fmt.Errorf("%s is installed, but a rescue system still answers at %s after %s: the reboot did not take. Reboot it once more: ump server reboot %s --hard", m.Name, addr, fmtWait(limit), p.ref)))
		}
		return result, nil, withExit(exitUnreachable, fmt.Errorf("%s. Choose Talos's disk in the firmware's boot order (the server's console); the state was left as it is", inst.TalosIsNot(m.Name, sshPort)))
	case worker:
		result.Unconfirmed = m.Name + " is installed and not confirmed: " + waits
		fmt.Fprintf(a.stderr, "%s.\n", result.Unconfirmed)
		mirrored("is on")
		return result, &record, nil
	}
	if answer == inst.TalosElse && dial.refused() {
		answer = inst.TalosNothing
	}
	return failed(withExit(exitUnreachable, errors.New(inst.TalosIsSilent(addr, fmtWait(limit), answer))))
}

// onDisks says where Talos is once the installation of p has written it.
func (p *installPlan) onDisks() string {
	if p.mirror() {
		return "is on both its disks"
	}
	return "is on its disk"
}

// recordTalos records an installation of Talos that ended with an error once
// the disk held it (startTalos).
func (a *app) recordTalos(ctx context.Context, p *installPlan, record *state.Install) {
	if record != nil && a.recordInstallation(context.WithoutCancel(ctx), p.m, *record, p.groups) {
		fmt.Fprintf(a.stderr, "%s is recorded with %s, which %s.\n", p.m.Name, record.OS, p.onDisks())
	}
}

// talosDialer makes the connections on which the server at addr is asked
// whose Talos it is: directly, or each through an ssh to its jump host.
type talosDialer struct {
	a    *app
	addr string
	last *jumpConn
}

func (d *talosDialer) dial(ctx context.Context) (net.Conn, error) {
	if jump := d.a.route(d.addr).jump; jump != "" {
		d.last = d.a.dialJump(ctx, jump, d.addr, inst.TalosPort)
		return d.last, nil
	}
	dial := d.a.dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return dial(ctx, "tcp", net.JoinHostPort(d.addr, strconv.Itoa(inst.TalosPort)))
}

// refused says that nothing came over the last connection through the jump
// host, which looks the same whether the port is closed or something there is
// silent.
func (d *talosDialer) refused() bool { return d.last != nil && !d.last.came.Load() }

// talosServer says that the state has Talos as the system of a server.
func talosServer(s state.Server) bool {
	return s.Installed != nil && profile.Family(s.Installed.OS) == "talos"
}

// talosHost says that --hosts names a server that has Talos.
func (a *app) talosHost(name string) bool {
	if a.doc != nil {
		for _, s := range a.doc.Servers {
			if talosServer(s) && s.Installed.Hostname == name {
				return true
			}
		}
	}
	return false
}

// oneDiskNoWay is the refusal of an installation of Talos that erases one disk
// alone, or the two of a mirror, on a server that ump could reach only through
// its provider's stock installation, which erases all of them (first and why
// say what stands in the other ways, as for keepNoWay).
func oneDiskNoWay(first, why string) error {
	return fmt.Errorf("%s, and %s: the only way in is the provider's own installation, which erases every disk: --erase-all allows it. Nothing was changed", first, why)
}
