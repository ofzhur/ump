package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/ofzhur/ump/internal/backend"
	"github.com/ofzhur/ump/internal/config"
	"github.com/ofzhur/ump/internal/plan"
	"github.com/ofzhur/ump/internal/profile"
	"github.com/ofzhur/ump/internal/provider"
)

// ump server multiinstall: installations on several servers side by
// side, each as ump server reinstall makes one (runInstall), after one
// round of checks and one question, and one provisioning run for all of
// them at the end.

type multiOptions struct {
	// server are the flags of serverFlags, for every server
	server      installOptions
	plan        string
	parallel    int
	noProvision bool
	dryRun      bool
	yes         bool
	output      string
	hosts       string
	playbooks   listFlag
}

func (a *app) newServerMultiinstallCmd() *cobra.Command {
	var o multiOptions
	sub := &cobra.Command{
		Use:     "multiinstall NAME... | --plan FILE",
		Aliases: []string{"parallel-install"},
		Short:   "Install operating systems on several servers at once",
		Long: `Install several servers at once, each the way ump server reinstall
installs one, and provision them with one run. The servers are named on
the command line, all with the same values of reinstall's flags for a
server (--profile, --layout, --group and the others), or in a plan file
(--plan), each with values of its own:

  defaults:                  # for every server
    profile: web
    group: [web]
  servers:                   # each over the defaults
    web-01: {}
    web-02:
      layout: lvm-raid1
    db-01:
      profile: db
      group: [db, backup]
      hostname: db-01.example.net
      private-network: [default, db]
      private-ip: [default=10.0.0.10, db=10.0.1.10]
      user: [oleg:local, deploy]

The keys are the flags' names (profile, layout, firewall, os, hostname,
private-network, private-ip, timezone, disks, ssh-key, set, user,
userdata, group, ipv6, mitigations, via, storage, keep-data, root,
keep-root, format, machine-config, network-from-config, erase-all), with
a list for a repeatable one; a server's value replaces that of defaults.
Any other key, a key without a value and a second YAML document are
refused, and so is one of these flags on the command line with --plan;
private-ip (NETWORK=ADDRESS, or ADDRESS alone in the server's only
network) goes with one server alone (not in defaults, not with several on
the command line).

Every check comes first, and a failure stops ump (exit status 2) before
any server is touched: each server is resolved, once; its profile,
layout, firewall, users, userdata and keys, as reinstall resolves them,
and its architecture where the provider tells it; the hostnames, each
once among the servers, none a group of another server (new, or in the
state) and none another's in the inventory; the private addresses, one
per network of a server, each one server's alone: the ones the servers
keep first, then those given by hand (refused when another server of
the run keeps it), then the lowest free ones; the Ansible layout, the playbooks, and --hosts against
the inventory with every new host in it; and no server may be locked. A
table shows the servers, and one question covers them all (without a
terminal, --yes is required). The question does not say what is on the
disks, as that of reinstall does: look at each server with ump server
disks first. Then ump takes every server's lock, as
reinstall takes its one (a lock held elsewhere meanwhile stops the run,
exit status 3, with the locks taken let go and nothing touched), and
records the private addresses in one change of the state (another ump
that changed one of them meanwhile stops all, nothing changed); an
installation that fails before its installer wrote the disks gives its
server's back.

The installations run side by side, --parallel N at a time (default:
all), each under the lock of its server, which a failed one lets go and
a completed one keeps until the end, their progress line by line, each
line with [NAME] in front. A failed installation does not stop the
others; its server stays where it stopped, in the UMP rescue system as a
rule, as with reinstall. Once all are done, ump records every installed
server and runs ump provision once, under the fleet's lock: the host
files, then the playbooks on the fleet (--hosts PATTERN and --playbook
NAME narrow it); each server is provisioned by its own line of the
recap. --no-provision runs nothing (where the layout is there, the host
files are still written). --dry-run brings every server into the rescue
system and prints each installer's plan, side by side; nothing is
written, nothing provisioned.

A server with keep-data (--keep-data for all, keep-data: true in a
plan) keeps its data, as with reinstall --keep-data. Those servers go
first: each into the rescue system, where the installer plans, side by
side, and writes nothing. Then one question covers their plans (--yes
answers it where reinstall's --yes takes each of them), and the
installations of all servers start, the ones that wipe their disks
too; a no ends the run with nothing written anywhere (exit status 3).
A server whose plan the installer refused is a failed installation;
the others go on.

A server that gets Talos (--machine-config, as with reinstall) has one
disk erased, or two that become a mirror, and nobody is asked which:
--disks names it, or both, --erase-all takes them all, or the server has
one. Several workers take one file, where it names no host. Talos has no
SSH, so ump provision leaves these servers out.

--unattended installs every server as reinstall --unattended installs
one (PXE machines): one question for all, all armed under their locks
with their private addresses reserved together, the installations
waited for side by side, each new system checked, then the records and
one provisioning run; --no-wait returns once all are armed, and the
next ump provision records them.

A summary says per server what was installed, what failed and why, and
what was provisioned; -o json|yaml prints that per server, with the
run's result. Exit status 1 means an installation failed, 6 that the
provisioning did not complete (on any host), 0 that all went well.
docs/cli.md describes the plan file.`,
		Example: `  ump server multiinstall web-01 web-02 web-03 --group web --dry-run
  ump server multiinstall web-01 web-02 web-03 --profile web --group web
  ump server multiinstall --plan fleet.yaml --parallel 4
  ump server multiinstall --plan fleet.yaml --hosts db --yes -o json`,
		Args: usageArgs(func(cmd *cobra.Command, args []string) error {
			switch {
			case o.plan != "" && len(args) > 0:
				return errors.New("give the servers as NAME... or in the plan, not both")
			case o.plan == "" && len(args) == 0:
				return errors.New("give the servers, NAME..., or a plan, --plan FILE")
			}
			return nil
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.multiInstall(cmd, args, o)
		},
	}
	addServerFlags(sub, &o.server)
	sub.Flags().StringVar(&o.plan, "plan", "", "a plan file (YAML): the servers, each with values of its own for reinstall's flags, over defaults")
	sub.Flags().IntVar(&o.parallel, "parallel", 0, "how many installations run at a time (default: all)")
	sub.Flags().BoolVar(&o.dryRun, "dry-run", false, "print each installer's plan instead of installing")
	sub.Flags().BoolVar(&o.yes, "yes", false, "do not ask for confirmation")
	sub.Flags().StringVarP(&o.output, "output", "o", "", "print the result as json or yaml")
	sub.Flags().BoolVar(&o.noProvision, "no-provision", false, "do not provision: no Ansible layout needed, no playbook runs")
	hostsFlag(sub, &o.hosts, "an Ansible host pattern: provision the hosts it matches alone (default: the whole fleet)")
	sub.Flags().StringArrayVar((*[]string)(&o.playbooks), "playbook", nil, "a playbook of playbooks/, without .yml: provision with those alone (repeatable, or comma-separated; default: every one)")
	addUnattendedFlags(sub, &o.server)
	return sub
}

// multiEntry is one server of a multiinstall: as named, with its flags
// and their checked values; where names it in a plan.
type multiEntry struct {
	ref   string
	o     installOptions
	f     installFlags
	where string
}

// fail names the entry in an error about it.
func (e multiEntry) fail(err error) error {
	if e.where != "" {
		return fmt.Errorf("%s: %w", e.where, err)
	}
	return fmt.Errorf("%s: %w", e.ref, err)
}

// inPlan names the entry of a plan in an error that names the server.
func (e multiEntry) inPlan(err error) error {
	if e.where != "" {
		return fmt.Errorf("%s: %w", e.where, err)
	}
	return err
}

// multiServer is what multiinstall reports of one server: its
// installation's result, whether it was installed, and why not or why it
// was not provisioned.
type multiServer struct {
	installResult `yaml:",inline"`
	Installed     bool   `json:"installed" yaml:"installed"`
	Reason        string `json:"reason,omitempty" yaml:"reason,omitempty"`
	// ref is the server as named; talos: it gets Talos, which nothing
	// provisions
	ref   string
	talos bool
}

// multiResult is what multiinstall reports: the servers in order, and
// the provisioning run.
type multiResult struct {
	Servers   []multiServer    `json:"servers" yaml:"servers"`
	Provision *provisionResult `json:"provision,omitempty" yaml:"provision,omitempty"`
}

// installOutcome is how an installation of multiinstall ended: its
// result, the record when it completed, and the error when not; unlock
// releases the server's lock, which a completed installation keeps until
// its provisioning is done.
type installOutcome struct {
	result installResult
	record *serverRecord
	err    error
	unlock func()
	// stopped says that the installation ended with the plan of its
	// keep-data installation: refused or failed, or a dry run
	stopped bool
}

func (a *app) multiInstall(cmd *cobra.Command, refs []string, o multiOptions) error {
	format, err := resultFormat(cmd, o.output)
	if err != nil {
		return err
	}
	a.dryRun = o.dryRun
	if cmd.Flags().Changed("parallel") && o.parallel < 1 {
		return usageErrorf(cmd, "--parallel %d: give 1 or more (default: all at once)", o.parallel)
	}
	named, err := playbookNames(cmd, o.playbooks)
	if err != nil {
		return err
	}
	pattern, err := hostsPattern(cmd, o.hosts)
	if err != nil {
		return err
	}
	if o.noProvision && (pattern != "" || len(named) > 0) {
		return usageErrorf(cmd, "--hosts and --playbook narrow the provisioning, which --no-provision leaves out")
	}
	unattended, noWait := o.server.unattended, o.server.noWait
	if err := checkUnattendedFlags(cmd, o.server, pattern, named); err != nil {
		return err
	}
	entries, err := multiEntries(cmd, refs, o)
	if err != nil {
		return err
	}
	for i := range entries {
		e := &entries[i]
		e.o.unattended, e.o.noWait, e.o.armedFor = unattended, noWait, o.server.armedFor
		if unattended && e.o.via != "" && e.o.via != "auto" {
			return e.inPlan(usageErrorf(cmd, "via %s and --unattended: the machine boots its installation by itself", e.o.via))
		}
		// once more, now that the entry knows of --unattended, which a
		// plan's servers get here
		if _, err := checkKeepFlags(cmd, e.o); err != nil {
			return e.inPlan(err)
		}
	}
	allTalos, err := a.machineConfigs(cmd, entries, o.yes)
	if err != nil {
		return err
	}
	if allTalos {
		if pattern != "" || len(named) > 0 {
			return usageErrorf(cmd, talosHosts)
		}
		o.noProvision = true
	}
	ctx := cmd.Context()
	repo, run, inv, unchecked, err := a.installRepo(ctx, o.noProvision || noWait, named, pattern)
	if err != nil {
		return err
	}
	cfg, _, err := a.loadConfig()
	if err != nil {
		return err
	}
	plans, warnings, err := a.planInstalls(cmd, cfg, repo, inv, entries, pattern)
	if err != nil {
		// a check that fails is a validation error, whatever it is
		// elsewhere; an aborted question or a provider's error keep theirs
		if exitCodeFor(err) == exitGeneric && ctx.Err() == nil {
			err = withExit(exitUsage, err)
		}
		return err
	}
	accounts := map[string]bool{}
	for _, p := range plans {
		accounts[p.m.Account] = true
	}
	defer func() {
		for acct := range accounts {
			a.invalidateListing(acct)
		}
	}()

	// one table, one question
	// noBack are those of them that get FreeBSD or Talos, which no
	// reinstall by ump leaves again there
	var noRescue []string
	noBack := map[string][]string{}
	for _, p := range plans {
		a.warnNoRescue(p.m, p.prov)
		a.warnPreflight(ctx, p.m, p.prov)
		if noRescueWarning(p.m, p.prov) != "" {
			noRescue = append(noRescue, p.ref)
			family := profile.Family(p.spec.OS)
			noBack[family] = append(noBack[family], p.ref)
		}
	}
	if !unattended {
		// once per provider; keys: a machine configuration goes there too
		noted, keys := map[string]bool{}, map[string]string{}
		for _, p := range plans {
			if p.talos != nil {
				keys[believedNote(p.m, p.prov, p.via)] = believedKeys
			}
		}
		for _, p := range plans {
			if n := believedNote(p.m, p.prov, p.via); n != "" && !noted[n] {
				noted[n] = true
				fmt.Fprintln(a.stderr, n+keys[n])
			}
		}
	}
	for _, w := range warnings {
		fmt.Fprintln(a.stderr, w)
	}
	rows := make([][]string, 0, len(plans))
	for _, p := range plans {
		private := "none"
		if len(p.private) > 0 {
			private = privateIPv4(p.private)
		}
		rows = append(rows, []string{p.ref, p.m.Ref(), p.spec.OS, p.layout(), p.hostname, private, strings.Join(p.inGroups(), ",")})
	}
	if err := writeTable(a.stderr, []string{"SERVER", "PROVIDER", "OS", "LAYOUT", "HOSTNAME", "PRIVATE-IPV4", "GROUPS"}, rows, false); err != nil {
		return err
	}
	voids := ""
	for _, p := range plans {
		if p.talos != nil {
			for _, line := range append(p.talos.says(p), p.talos.erased(p, false)) {
				fmt.Fprintf(a.stderr, "%s: %s\n", p.ref, line)
			}
		}
		if p.disks != nil {
			fmt.Fprintf(a.stderr, "The installation on %s may erase %s.\n", p.m.Name, p.disks.Words)
		}
		voids += a.voids(p.armed, p.ref)
	}
	question := fmt.Sprintf("Install on these %s? Every disk of each is erased.", plural(len(plans), "server"))
	// the servers where Talos takes one disk, or two as a mirror
	but := ""
	ones, twos := someDisksNames(plans)
	if len(ones) > 0 {
		but = strings.Join(ones, ", ") + " (Talos), where one disk is and the others stay as they are"
	}
	if len(twos) > 0 {
		if but != "" {
			but += ", and "
		}
		but += strings.Join(twos, ", ") + " (Talos), where two disks are and the others stay as they are"
	}
	if but != "" {
		question = fmt.Sprintf("Install on these %s? Every disk of each is erased, but for %s.", plural(len(plans), "server"), but)
		but += ", and "
	}
	// the servers that keep their data: nothing is written there before
	// the second question, about their plans
	keeps := keepNames(plans)
	switch {
	case unattended:
		question = fmt.Sprintf("Erase these %s at their next boot and install them unattended?", plural(len(plans), "server"))
	case len(ones) == len(plans):
		question = fmt.Sprintf("Install on these %s? One disk of each is erased; the others stay as they are.", plural(len(plans), "server"))
	case len(twos) == len(plans):
		question = fmt.Sprintf("Install on these %s? Two disks of each are erased; the others stay as they are.", plural(len(plans), "server"))
	case len(ones)+len(twos) == len(plans):
		question = fmt.Sprintf("Install on these %s? One disk each is erased on %s, and two each on %s; the others stay as they are.", plural(len(plans), "server"), strings.Join(ones, ", "), strings.Join(twos, ", "))
	case len(keeps) == len(plans):
		question = fmt.Sprintf("Reinstall these %s? Their data is kept: no disk is wiped. Each is shut down (not always cleanly: services that write to the volumes that are kept are best stopped first) and boots the rescue system, where the installer finds the old system and plans what it formats and what it keeps; nothing is written to a disk until you confirm the plans.", plural(len(plans), "server"))
	case len(keeps) > 0:
		question = fmt.Sprintf("Install on these %s? Every disk of each is erased, but for %s%s (keep-data): there the running system is shut down (not always cleanly: services that write to the volumes that are kept are best stopped first), the installer plans in the rescue system, and nothing is written to a disk until you confirm the plans; the other installations start after that.", plural(len(plans), "server"), but, strings.Join(keeps, ", "))
	}
	var byKernel []string
	for _, p := range plans {
		if p.talos != nil {
			question += p.talos.stockWords(p, p.ref)
		}
		if len(p.kernelNames()) > 0 && !unattended {
			byKernel = append(byKernel, p.ref)
		}
	}
	if len(byKernel) > 0 {
		question += fmt.Sprintf(" The names of disks such as /dev/sda (%s) are compared with the running system, where ump gets in there; elsewhere they are those of the rescue system.", strings.Join(byKernel, ", "))
	}
	question += voids
	switch len(noRescue) {
	case 0:
	case 1:
		question += " " + noRescue[0] + " has no rescue system to fall back on: a failed installation is yours to recover."
	default:
		question += " " + strings.Join(noRescue, ", ") + " have no rescue system to fall back on: a failed installation is yours to recover."
	}
	for _, of := range [][2]string{{"freebsd", "FreeBSD"}, {"talos", "Talos"}} {
		switch from := noBack[of[0]]; len(from) {
		case 0:
		case 1:
			question += " " + of[1] + " cannot be left again from " + from[0] + ": the next reinstall of this server is the provider's."
		default:
			question += " " + of[1] + " cannot be left again from " + strings.Join(from, ", ") + ": the next reinstall of these servers is the provider's."
		}
	}
	switch {
	case noWait:
		question += " The next ump provision records them and provisions them."
	case !o.noProvision:
		question += " Then ump provision runs " + run.String() + "."
	}
	if o.dryRun && unattended {
		return a.multiDryUnattended(plans, format)
	}
	if o.dryRun {
		question = fmt.Sprintf("Bring these %s into the rescue system and show their installation plans? (dry run: nothing is erased)", plural(len(plans), "server"))
	}
	if err := a.confirm(cmd, o.yes, question); err != nil {
		return err
	}
	// every server's lock, then the private addresses, as reinstall takes
	// its one: from here on no other ump reinstalls, rescues or changes
	// the address of any of them; the installations let the locks go
	unlocks, err := a.lockServers(ctx, plans, "multiinstall")
	if err != nil {
		return err
	}
	for i := range unlocks {
		unlocks[i] = sync.OnceFunc(unlocks[i])
	}
	locked := true
	defer func() {
		if !locked {
			return
		}
		for _, unlock := range unlocks {
			unlock()
		}
	}()
	// the unattended installations the question said go
	if !o.dryRun && !unattended {
		for _, p := range plans {
			if err := a.voidArmed(ctx, p); err != nil {
				a.releaseVoided(ctx, plans)
				return fmt.Errorf("%s: %w", p.ref, err)
			}
		}
	}
	var outcomes []installOutcome
	if unattended {
		// all armed under their locks, then the locks go: the arms are
		// the reservations, and the machines install by themselves
		infos, errs := a.armAll(ctx, plans, a.armedUntil(o.server), !noWait)
		for _, unlock := range unlocks {
			unlock()
		}
		locked = false
		if noWait {
			return a.multiArmed(plans, infos, errs, format)
		}
		if !o.noProvision {
			fmt.Fprintf(a.stderr, "Provisioning after the installations: %s.\n", run)
		}
		fmt.Fprintf(a.stderr, "Waiting for the installations of %s ...\n", plural(len(plans), "server"))
		outcomes = a.unattendedAll(cmd, plans, infos, errs)
	} else {
		// the private addresses are the servers' from now on; those of the
		// installations whose installer does not write the disks go back
		if !o.dryRun {
			if err := a.reservePrivate(ctx, plans); err != nil {
				return err
			}
		}

		// the installations, side by side
		parallel := o.parallel
		if parallel <= 0 || parallel > len(plans) {
			parallel = len(plans)
		}
		if !o.noProvision {
			fmt.Fprintf(a.stderr, "Provisioning after the installations: %s.\n", run)
		}
		at := "all at once"
		if parallel < len(plans) {
			at = fmt.Sprintf("%d at a time", parallel)
		}
		r := installRun{dryRun: o.dryRun}
		// the keep-data installations plan first, side by side, and one
		// question covers their plans; the others wait for the answer
		var planned []installOutcome
		if len(keeps) > 0 {
			fmt.Fprintf(a.stderr, "Keep-data plans for %s, %s ...\n", strings.Join(keeps, ", "), at)
			planned = a.installAll(cmd, cfg, plans, unlocks, r, parallel, nil, true)
			var made []*installPlan
			for i, p := range plans {
				if p.keep != nil && !planned[i].stopped {
					made = append(made, p)
				}
			}
			if len(made) > 0 {
				if err := a.confirmKeep(cmd, o.yes, made); err != nil {
					a.releasePrivate(ctx, plans)
					return err
				}
			}
		}
		// what is left to install: all but the keep-data installations that
		// ended with their plans
		left := len(plans)
		for _, oc := range planned {
			if oc.stopped {
				left--
			}
		}
		switch {
		case left == 0:
		case o.dryRun:
			fmt.Fprintf(a.stderr, "Installation plans for %s, %s ...\n", plural(left, "server"), at)
		default:
			fmt.Fprintf(a.stderr, "Installing %s, %s ...\n", plural(left, "server"), at)
		}
		outcomes = a.installAll(cmd, cfg, plans, unlocks, r, parallel, planned, false)
		locked = false
	}
	defer func() {
		for _, oc := range outcomes {
			if oc.unlock != nil {
				oc.unlock()
			}
		}
	}()

	res := multiResult{Servers: make([]multiServer, len(plans))}
	// done are the servers to record, and hosts those of them that have a
	// part in the provisioning, records by name
	var failed, records []string
	var done, hosts []serverRecord
	for i, p := range plans {
		oc := outcomes[i]
		s := multiServer{installResult: oc.result, Installed: oc.err == nil && !o.dryRun, ref: p.ref, talos: p.talos != nil}
		if p.talos == nil {
			s.Playbooks = run.playbooks
		}
		if oc.err != nil {
			s.Reason = oc.err.Error()
			if errors.Is(oc.err, context.Canceled) {
				s.Reason = "interrupted"
			}
			failed = append(failed, p.ref)
		}
		switch {
		case oc.record == nil:
		case p.talos != nil:
			// (also beside an error: startTalos)
			done = append(done, *oc.record)
			if oc.err != nil {
				s.Reason += "; " + p.spec.OS + " " + p.onDisks() + andRecorded
			}
		default:
			done, hosts = append(done, *oc.record), append(hosts, *oc.record)
			records = append(records, p.ref)
		}
		res.Servers[i] = s
	}
	interrupted := ctx.Err()
	var provErr error
	switch {
	case o.dryRun:
	case len(done) == 0:
		if !o.noProvision {
			fmt.Fprintln(a.stderr, "Not provisioned: no server was installed.")
		}
	// what was installed is recorded, also after an interrupt
	case !a.recordInstallations(context.WithoutCancel(ctx), done):
		for i, s := range res.Servers {
			switch {
			case !s.Installed:
				res.Servers[i].Reason = strings.Replace(s.Reason, plans[i].onDisks()+andRecorded, plans[i].onDisks()+" and not recorded; record it (see above)", 1)
			case plans[i].talos != nil:
				res.Servers[i].Reason = "installed but not recorded; record it (see above)"
			default:
				res.Servers[i].Reason = "installed but not recorded, and the inventory comes from the record; record it (see above)"
			}
		}
		if len(hosts) == 0 {
			break
		}
		if o.noProvision {
			fmt.Fprintln(a.stderr, "Not provisioned (--no-provision), nor in the inventory as installed: the inventory comes from the record; record it.")
			break
		}
		provErr = withExit(exitProvision, fmt.Errorf("provisioning failed: %s installed but not recorded, and the inventory comes from the record; record it and run ump provision", namesAre(records)))
	case len(hosts) == 0:
		if !o.noProvision {
			fmt.Fprintln(a.stderr, "Not provisioned: of these servers only Talos is installed, which has no SSH.")
		}
	case interrupted != nil:
		why := "interrupted before the provisioning; run ump provision"
		if o.noProvision {
			why = "interrupted; the host files are not written"
		}
		for i, s := range res.Servers {
			if s.Installed && plans[i].talos == nil {
				res.Servers[i].Reason = why
			}
		}
		them := "them"
		if len(records) == 1 {
			them = "it"
		}
		fmt.Fprintf(a.stderr, "Interrupted: %s installed and recorded; the next ump provision includes %s.\n", namesAre(records), them)
	case o.noProvision && repo != nil:
		written := make([]hostEntry, len(hosts))
		for i, r := range hosts {
			written[i] = hostEntry{r.record.Hostname, append([]string{commonGroup}, r.groups...), a.inventoryVars(cfg, r.m, r.record, r.private)}
		}
		if err := a.addToInventory(ctx, cfg, repo, "installing "+strings.Join(records, ", "), written); err != nil {
			provErr = withExit(exitCodeFor(err), fmt.Errorf("%s installed and recorded, but not all written into the inventory: %w", namesAre(records), err))
			break
		}
		fmt.Fprintln(a.stderr, "Not provisioned (--no-provision); the next ump provision includes the servers.")
	case o.noProvision:
		why := "no Ansible layout here"
		if unchecked != "" {
			why = unchecked
		}
		fmt.Fprintf(a.stderr, "Not provisioned (--no-provision), and no host files (%s): ump provision, run from the infrastructure repository, writes them and includes the servers; where ump is the inventory, they are in it already.\n", why)
	default:
		known := make([]provider.Machine, len(hosts))
		for i, r := range hosts {
			known[i] = r.m
		}
		prov, err := a.provision(ctx, cfg, repo, run, "provision after installing "+strings.Join(records, ", "), known)
		res.Provision = prov
		all := true
		for i, s := range res.Servers {
			if !s.Installed || plans[i].talos != nil {
				continue
			}
			own, ran := recapOf(prov, s.Hostname)
			res.Servers[i].Provisioned = ran && own.Failed == 0 && own.Unreachable == 0
			switch {
			case prov == nil:
				res.Servers[i].Reason = "the provisioning did not run (see below)"
			case !ran:
				res.Servers[i].Reason = "no play of the run matched it"
			case own.Failed > 0:
				res.Servers[i].Reason = "failed in the run (see above)"
			case own.Unreachable > 0:
				res.Servers[i].Reason = "unreachable in the run (see above)"
			}
			all = all && res.Servers[i].Provisioned
		}
		var rf *runFailure
		switch {
		case err != nil && ctx.Err() != nil:
			interrupted = ctx.Err()
		case err != nil && all && errors.As(err, &rf):
			provErr = withExit(exitProvision, fmt.Errorf("%s provisioned; the run failed%s", namesAre(records), rf.detail()))
		case errors.As(err, &rf):
			provErr = err
		case err != nil:
			provErr = withExit(exitCodeFor(err), fmt.Errorf("%s installed and recorded, but not provisioned: %w", namesAre(records), err))
		default:
			fmt.Fprintln(a.stderr, prov.summary())
		}
	}

	if format != "" {
		if err := printEncoded(a.stdout, res, format); err != nil {
			return err
		}
	} else if err := a.multiSummary(res, o.dryRun, !o.noProvision); err != nil {
		return err
	}
	if interrupted != nil {
		return interrupted
	}
	var msgs []string
	code := exitOK
	if len(failed) > 0 {
		code = exitGeneric
		msgs = append(msgs, "the installation failed on "+strings.Join(failed, ", ")+", see above")
	}
	if provErr != nil {
		if code == exitOK {
			code = exitCodeFor(provErr)
		}
		msgs = append(msgs, provErr.Error())
	}
	if len(msgs) > 0 {
		return withExit(code, errors.New(strings.Join(msgs, "; ")))
	}
	return nil
}

// namesAre is servers' names as the subject of a sentence: web-01 is,
// web-01, web-02 are.
func namesAre(names []string) string {
	if len(names) == 1 {
		return names[0] + " is"
	}
	return strings.Join(names, ", ") + " are"
}

// recapOf is the line of a host in a run's recap.
func recapOf(res *provisionResult, host string) (hostRecap, bool) {
	if res == nil {
		return hostRecap{}, false
	}
	r, ok := res.Hosts[host]
	return r, ok
}

// andRecorded ends the reason of a server whose installation ended with an
// error once the disk held Talos (installPlan.onDisks): INSTALLED says no, and
// the old system is gone.
const andRecorded = " and recorded"

// multiSummary prints the result as a table: per server whether it was
// installed (dry-run for a plan alone, armed for an unattended
// installation not waited for) and provisioned (- where nothing ran, and
// for Talos), and why not.
func (a *app) multiSummary(res multiResult, dryRun, provisioning bool) error {
	rows := make([][]string, 0, len(res.Servers))
	for _, s := range res.Servers {
		installed, provisioned := "no", "-"
		switch {
		case s.Installed:
			installed = "yes"
		case s.Armed != "":
			installed = "armed"
		case dryRun && s.Reason == "":
			installed = "dry-run"
		}
		reason := s.Reason
		if reason == "" {
			reason = s.Unconfirmed
		}
		if s.Installed && provisioning && !s.talos {
			provisioned = "no"
			if s.Provisioned {
				provisioned = "yes"
			}
		}
		rows = append(rows, []string{s.ref, s.Hostname, installed, provisioned, reason})
	}
	return writeTable(a.stdout, []string{"SERVER", "HOSTNAME", "INSTALLED", "PROVISIONED", "REASON"}, rows, false)
}

// multiEntries are the servers of a multiinstall with their flags: those
// named, each with the flags given, or those of the plan, whose values
// none of the flags may compete with.
func multiEntries(cmd *cobra.Command, refs []string, o multiOptions) ([]multiEntry, error) {
	var entries []multiEntry
	if o.plan == "" {
		if len(o.server.privateIPs) > 0 && len(refs) > 1 {
			return nil, usageErrorf(cmd, "--private-ip gives one server its address, not %d the same one; give each its own in a plan (private-ip:)", len(refs))
		}
		for _, r := range refs {
			entries = append(entries, multiEntry{ref: r, o: o.server})
		}
	} else {
		for _, name := range serverFlags {
			if cmd.Flags().Changed(name) {
				return nil, usageErrorf(cmd, "--%s and --plan: the plan has the servers' values, and its defaults those for every server", name)
			}
		}
		data, err := os.ReadFile(expandHome(o.plan))
		if err != nil {
			return nil, withExit(exitUsage, err)
		}
		p, err := parsePlan(data)
		if err != nil {
			return nil, withExit(exitUsage, fmt.Errorf("%s: %w", o.plan, err))
		}
		for _, s := range p.servers {
			entries = append(entries, multiEntry{ref: s.name, o: planOptions(p.defaults.Over(s.values)), where: o.plan + ": servers." + s.name})
		}
	}
	for i := range entries {
		f, err := checkServerFlags(cmd, entries[i].o)
		if err != nil {
			return nil, entries[i].inPlan(err)
		}
		entries[i].f = f
	}
	return entries, nil
}

// planInstalls makes every check of a multiinstall that needs no server
// touched, and returns the plans, in order, with the warnings the
// question covers. Each server is resolved against one listing, once.
func (a *app) planInstalls(cmd *cobra.Command, cfg *config.Config, repo *infraRepo, inv *inventory, entries []multiEntry, pattern string) ([]*installPlan, []string, error) {
	ctx := cmd.Context()
	machines, byAccount, failed, total, err := a.listedMachines(cmd)
	if err != nil {
		return nil, nil, err
	}
	var plans []*installPlan
	for _, e := range entries {
		m, prov, err := a.resolveListed(cmd, machines, byAccount, failed, total, e.ref)
		if err != nil {
			return nil, nil, e.inPlan(err)
		}
		for _, q := range plans {
			if q.m.Ref() == m.Ref() {
				return nil, nil, withExit(exitUsage, fmt.Errorf("%s and %s are the same server, %s; name it once", q.ref, e.ref, m.Ref()))
			}
		}
		p, err := newInstallPlan(e.ref, m, prov, e.o, e.f)
		if err != nil {
			return nil, nil, e.inPlan(err)
		}
		if err := checkInstall(ctx, m, prov); err != nil {
			return nil, nil, e.inPlan(err)
		}
		// an installation armed for the server is disarmed once the run
		// has its lock, but for one that a boot claimed and installs
		if p.ui, p.armed, err = unattendedOf(ctx, m, prov); err != nil {
			return nil, nil, e.inPlan(err)
		}
		if e.o.unattended && p.ui == nil {
			return nil, nil, e.inPlan(withExit(exitUsage, fmt.Errorf("--unattended: provider type %s has no unattended installations, so %s cannot have one", m.Provider, m.Ref())))
		}
		if err := a.beingInstalled(m, p.armed); err != nil {
			return nil, nil, e.inPlan(err)
		}
		plans = append(plans, p)
	}
	doc, err := a.loadState(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	// the profiles as reinstall resolves them, and the architectures
	// where the provider tells them; the storage is asked once per OS
	var warnings []string
	warned := false
	archs := map[string]map[string]string{}
	for i, p := range plans {
		e := entries[i]
		if p.keys, p.keyPaths, p.keyPath, err = a.rescueKeys(cfg, e.o.keyFiles); err != nil {
			return nil, nil, e.fail(err)
		}
		if len(p.keys) == 1 && !warned {
			a.warnUMPKeyOnly(p.ref)
			warned = true
		}
		if err := a.resolveInstall(ctx, cmd, cfg, doc, p, e.o, e.f); err != nil {
			return nil, nil, e.fail(err)
		}
		if e.o.unattended {
			if p.disks, err = p.ui.InstallDisks(ctx, p.m, p.spec.Disks); err != nil {
				return nil, nil, e.fail(withExit(exitUsage, err))
			}
		}
		key := p.storage + " " + p.spec.OS
		bad, ok := archs[key]
		if !ok {
			bad = a.osArchs(ctx, p.spec.OS, p.storage)
			archs[key] = bad
		}
		switch {
		case len(bad) == 0:
		case p.m.Arch != "":
			if err := archRefusal(p.m, p.spec.OS, p.m.Arch, "as the provider says", bad); err != nil {
				return nil, nil, err
			}
		default:
			warnings = append(warnings, fmt.Sprintf("Warning: %s exists for %s only, and the provider of %s does not say its architecture. On another architecture the installation stops in the rescue system, after the server was rebooted into it or, without a rescue system, reinstalled by its provider: a wiped server and no new system.", p.spec.OS, strings.Join(archsWith(bad), " and "), p.ref))
		}
	}
	// the private addresses: each one server's alone, also among these
	if i, err := assignPlans(doc, plans); err != nil {
		return nil, nil, entries[i].fail(err)
	}
	// the hostnames: each once, none a group of another new host or of
	// another server in the state, and in the inventory where no other
	// server's host is
	for i, p := range plans {
		for _, q := range plans[:i] {
			if q.hostname == p.hostname {
				return nil, nil, withExit(exitUsage, fmt.Errorf("%s and %s would both have the hostname %s; give one of them another (hostname: in a plan)", q.ref, p.ref, p.hostname))
			}
		}
		for _, q := range plans {
			if q != p && slices.Contains(q.groups, p.hostname) {
				return nil, nil, withExit(exitUsage, fmt.Errorf("the hostname %s of %s is also a group of %s: %s; give one of them another", p.hostname, p.ref, q.ref, sameName))
			}
		}
		if err := checkStateGroups(doc, p.hostname, p.m.Ref(), "give "+p.ref+" another hostname"); err != nil {
			return nil, nil, err
		}
	}
	if repo != nil {
		files, err := repo.readHostFiles(ctx)
		if err != nil {
			return nil, nil, err
		}
		files.forget(a.goneServer(ctx, cfg, doc))
		inv = inv.without(files.goneHosts())
		for _, p := range plans {
			retry := "give " + p.ref + " another hostname"
			if err := checkHostName(p.hostname, p.inGroups(), retry, ""); err != nil {
				return nil, nil, err
			}
			if err := files.check(p.hostname, p.m.Ref(), retry); err != nil {
				return nil, nil, err
			}
			if err := inv.check(p.hostname, p.m.Ref(), p.inGroups(), retry, ""); err != nil {
				return nil, nil, err
			}
		}
	}
	// --hosts matches a host of the inventory as it will be, with every
	// new host in it
	if pattern != "" {
		hosts := map[string]inventoryHost{}
		var with []string
		for _, p := range plans {
			if p.talos != nil {
				continue
			}
			hosts[p.hostname] = inventoryHost{m: p.m, groups: p.inGroups()}
			with = append(with, p.hostname+" in "+strings.Join(p.inGroups(), ", "))
		}
		if err := a.matchHosts(ctx, repo, inv.with(hosts), pattern, fmt.Sprintf("--hosts %s matches no host of the inventory with %s; nothing was changed", pattern, strings.Join(with, "; "))); err != nil {
			return nil, nil, err
		}
	}
	// no server is locked: the run takes every server's lock after the
	// question, and one held now would stop it there
	locks, err := a.stateStore().Locks(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, l := range locks {
		for _, p := range plans {
			if l.Key == p.m.Ref() {
				return nil, nil, withExit(exitUsage, fmt.Errorf("%s: %w; nothing was changed", p.ref, &backend.ErrLocked{Key: l.Key, Info: l}))
			}
		}
	}
	return plans, warnings, nil
}

// installAll runs a step of the planned installations side by side,
// parallel at a time, in order, each under its server's lock (unlocks
// releases them) and as a copy of the app whose stderr puts [NAME] in
// front of every line; with --verbose, the copy builds its server's
// provider, so that the API calls are such lines too. The step is the
// installation (installOne), or with planning the plan of a keep-data
// installation (planOne), which the others have none of; planned are
// the outcomes of that step, and an installation that stopped there
// keeps its outcome. A completed installation keeps its lock
// (installOutcome.unlock); an interrupt leaves the installations not
// started yet with its error, their addresses given back and their
// locks let go.
func (a *app) installAll(cmd *cobra.Command, cfg *config.Config, plans []*installPlan, unlocks []func(), r installRun, parallel int, planned []installOutcome, planning bool) []installOutcome {
	ctx := cmd.Context()
	// what the copies share: the state's store, a bad wait said once, and
	// with --verbose the settings of the servers' accounts, resolved once
	// for all of them
	a.stateStore()
	a.waitLimit(waitTimeout)
	settings := map[string]map[string]string{}
	for _, p := range plans {
		acct, ok := cfg.Accounts[p.m.Account]
		if _, done := settings[p.m.Account]; !a.verbose || !ok || done {
			continue
		}
		if s, err := acct.Resolved(); err == nil {
			settings[p.m.Account] = s
		}
	}
	step := (*app).installOne
	if planning {
		step = (*app).planOne
	}
	outcomes := make([]installOutcome, len(plans))
	var todo []int
	for i, p := range plans {
		switch {
		case planning && p.keep == nil:
			// no plan to make: its installation is the next step
		case planned != nil && planned[i].stopped:
			outcomes[i] = planned[i]
		default:
			todo = append(todo, i)
		}
	}
	next := make(chan int)
	go func() {
		for _, i := range todo {
			next <- i
		}
		close(next)
	}()
	var lines sync.Mutex
	var wg sync.WaitGroup
	for range parallel {
		wg.Go(func() {
			for i := range next {
				p := plans[i]
				w := &linePrefix{mu: &lines, w: a.stderr, prefix: "[" + p.ref + "] "}
				sub := *a
				sub.stderr, sub.stdout, sub.isTTY = w, w, nil
				if err := ctx.Err(); err != nil {
					outcomes[i] = installOutcome{result: p.result(r.dryRun), err: err, stopped: true}
					sub.releasePrivate(ctx, []*installPlan{p})
					unlocks[i]()
					w.Flush()
					continue
				}
				if s, ok := settings[p.m.Account]; ok {
					if prov, err := provider.Build(cfg.Accounts[p.m.Account].Type, p.m.Account, s, sub.providerOptions()); err == nil {
						own := *p
						own.prov = prov
						p = &own
					}
				}
				outcomes[i] = step(&sub, cmd, p, r, unlocks[i])
				w.Flush()
			}
		})
	}
	wg.Wait()
	return outcomes
}

// installOne runs one installation of multiinstall under its server's
// lock, which unlock releases: a completed installation keeps it, for its
// provisioning, and so does one of Talos that is on the disk but ended with
// an error (startTalos), for its record; one whose installer did not write the disks gives its
// private address back before it lets the lock go.
func (a *app) installOne(cmd *cobra.Command, p *installPlan, r installRun, unlock func()) installOutcome {
	result, record, err := a.runInstall(cmd, p, r)
	oc := installOutcome{result: result, err: err}
	switch {
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(a.stderr, "ump: interrupted")
	case err != nil:
		fmt.Fprintf(a.stderr, "ump: %v\n", err)
	}
	if record == nil {
		if !result.written {
			a.releasePrivate(cmd.Context(), []*installPlan{p})
		}
		unlock()
		return oc
	}
	oc.record, oc.unlock = &serverRecord{p.m, *record, p.groups, p.private}, unlock
	return oc
}

// planOne makes the plan of one keep-data installation of multiinstall
// under its server's lock, which it keeps for the installation; a plan
// that was refused or failed, and a dry run, end the installation there
// (stopped): the private address goes back and the lock is let go.
func (a *app) planOne(cmd *cobra.Command, p *installPlan, r installRun, unlock func()) installOutcome {
	result, err := a.planKeep(cmd, p, r)
	oc := installOutcome{result: result, err: err, stopped: err != nil || r.dryRun}
	switch {
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(a.stderr, "ump: interrupted")
	case err != nil:
		fmt.Fprintf(a.stderr, "ump: %v\n", err)
	}
	if oc.stopped {
		a.releasePrivate(cmd.Context(), []*installPlan{p})
		unlock()
	}
	return oc
}

// lockServers takes the locks of the planned servers for an operation
// (what), in order, and returns their releases; one it cannot take lets
// go of those it took and stops the run (exit status 3 when another ump
// holds it).
func (a *app) lockServers(ctx context.Context, plans []*installPlan, what string) ([]func(), error) {
	unlocks := make([]func(), 0, len(plans))
	for _, p := range plans {
		unlock, err := a.lockServer(ctx, p.m, what)
		if err != nil {
			for _, u := range unlocks {
				u()
			}
			return nil, withExit(exitCodeFor(err), fmt.Errorf("%s: %w; nothing was changed", p.ref, err))
		}
		unlocks = append(unlocks, unlock)
	}
	return unlocks, nil
}

// linePrefix passes what is written to w a whole line at a time, with
// the prefix in front: the progress of installations side by side, each
// line whole. mu is shared by the writers to w.
type linePrefix struct {
	mu      *sync.Mutex
	w       io.Writer
	prefix  string
	partial []byte
}

func (l *linePrefix) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.partial = append(l.partial, p...)
	for {
		i := bytes.IndexByte(l.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		l.w.Write(append([]byte(l.prefix), l.partial[:i+1]...))
		l.partial = l.partial[i+1:]
	}
}

// Flush passes on a last line without a newline, with one.
func (l *linePrefix) Flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.partial) > 0 {
		l.w.Write(append(append([]byte(l.prefix), l.partial...), '\n'))
		l.partial = nil
	}
}

// installPlanFile is a plan of multiinstall as read: the values for
// every server, and the servers in the file's order, each with its own.
type installPlanFile struct {
	defaults plan.Values
	servers  []planServer
}

type planServer struct {
	name   string
	values plan.Values
}

// planOptions are a server's values as the flags of one installation.
func planOptions(v plan.Values) installOptions {
	str := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	o := installOptions{
		profile: str(v.Profile), layout: str(v.Layout), firewall: str(v.Firewall), os: str(v.OS),
		hostname: str(v.Hostname), privateNetworks: v.PrivateNet, privateIPs: v.PrivateIP,
		timezone: str(v.Timezone), storage: str(v.Storage), via: str(v.Via),
		disks: strings.Join(v.Disks, ","), keyFiles: v.SSHKey, sets: v.Set, users: v.User, userdata: v.Userdata,
		groups: groupFlags(v.Group), ipv6: v.IPv6 != nil && *v.IPv6, mitigations: v.Mitigations != nil && *v.Mitigations,
		keepData: v.KeepData != nil && *v.KeepData, root: str(v.Root), keepRoot: v.KeepRoot != nil && *v.KeepRoot, format: v.Format,
		machineConfig: str(v.MachineConfig), networkFromConfig: v.NetworkFromConfig != nil && *v.NetworkFromConfig, eraseAll: v.EraseAll != nil && *v.EraseAll,
	}
	if o.via == "" {
		o.via = "auto"
	}
	return o
}

// parsePlan reads a plan: a mapping of defaults (the values for every
// server) and servers (each server's name with its values), strictly: one
// document, no other key, no key twice or without a value, no value of
// the wrong kind.
func parsePlan(data []byte) (*installPlanFile, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, more yaml.Node
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("empty; a plan has servers, and defaults for them")
	}
	switch err := dec.Decode(&more); {
	case err == nil:
		return nil, fmt.Errorf("line %d: a plan is one YAML document", more.Line)
	case !errors.Is(err, io.EOF):
		return nil, err
	}
	root := resolveAlias(doc.Content[0])
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: a plan is a mapping of defaults and servers", root.Line)
	}
	p := &installPlanFile{}
	var servers *yaml.Node
	seen := map[string]bool{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], resolveAlias(root.Content[i+1])
		if seen[k.Value] {
			return nil, fmt.Errorf("line %d: %s is given twice", k.Line, k.Value)
		}
		seen[k.Value] = true
		switch k.Value {
		case "defaults":
			var err error
			if p.defaults, err = planEntry(v, "defaults"); err != nil {
				return nil, err
			}
			if p.defaults.PrivateIP != nil {
				line := k.Line
				for j := 0; j+1 < len(v.Content); j += 2 {
					if v.Content[j].Value == "private-ip" {
						line = v.Content[j].Line
					}
				}
				return nil, fmt.Errorf("line %d: defaults: private-ip would give every server the same address; give it per server", line)
			}
		case "servers":
			servers = v
		default:
			return nil, fmt.Errorf("line %d: %s is no part of a plan (defaults, servers)", k.Line, k.Value)
		}
	}
	switch {
	case servers == nil:
		return nil, errors.New("no servers")
	case servers.Kind != yaml.MappingNode:
		return nil, fmt.Errorf("line %d: servers is a mapping of the servers' names to their values", servers.Line)
	case len(servers.Content) == 0:
		return nil, fmt.Errorf("line %d: no servers", servers.Line)
	}
	names := map[string]bool{}
	for i := 0; i+1 < len(servers.Content); i += 2 {
		k, v := servers.Content[i], resolveAlias(servers.Content[i+1])
		name := strings.TrimSpace(k.Value)
		switch {
		case k.Kind != yaml.ScalarNode || name == "":
			return nil, fmt.Errorf("line %d: a server is named by its name, ID, IP address or provider/id", k.Line)
		case names[name]:
			return nil, fmt.Errorf("line %d: server %s is given twice", k.Line, name)
		}
		names[name] = true
		values, err := planEntry(v, "servers."+name)
		if err != nil {
			return nil, err
		}
		p.servers = append(p.servers, planServer{name, values})
	}
	return p, nil
}

// planEntry reads the values of defaults or of a server (where): a
// mapping of the flags' names, or nothing.
func planEntry(n *yaml.Node, where string) (plan.Values, error) {
	var v plan.Values
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		return v, nil
	}
	if n.Kind != yaml.MappingNode {
		return v, fmt.Errorf("line %d: %s is a mapping of reinstall's flags to their values", n.Line, where)
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, val := n.Content[i], resolveAlias(n.Content[i+1])
		switch {
		case !slices.Contains(serverFlags, k.Value):
			return v, fmt.Errorf("line %d: %s: %s is no flag of a server (%s)", k.Line, where, k.Value, strings.Join(serverFlags, ", "))
		case seen[k.Value]:
			return v, fmt.Errorf("line %d: %s: %s is given twice", k.Line, where, k.Value)
		case val.Kind == yaml.ScalarNode && (val.ShortTag() == "!!null" || val.Value == ""):
			return v, fmt.Errorf("line %d: %s: %s has no value", k.Line, where, k.Value)
		}
		seen[k.Value] = true
	}
	if err := n.Decode(&v); err != nil {
		return v, fmt.Errorf("%s: %w", where, err)
	}
	return v, nil
}

// resolveAlias is the node an alias stands for.
func resolveAlias(n *yaml.Node) *yaml.Node {
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}
