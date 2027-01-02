// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/internal/talos"
	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

// MachineConfig is the text of a machine configuration of Talos, with the
// keys of its cluster in it. However it is printed or marshalled by itself
// or in an exported field, it gives its size and nothing else. In a field
// that is not exported fmt cannot ask it, and prints the bytes.
type MachineConfig []byte

func (c MachineConfig) String() string { return talos.Instead(len(c)) }

// GoString is String, for %#v.
func (c MachineConfig) GoString() string { return c.String() }

// Format writes String for every verb: %x of the text would be the text.
func (c MachineConfig) Format(f fmt.State, _ rune) { io.WriteString(f, c.String()) }

// MarshalJSON gives String, so that a record or an event that got an
// Installation by mistake does not hold the keys. Nothing reads it back.
func (c MachineConfig) MarshalJSON() ([]byte, error) { return json.Marshal(c.String()) }

// MarshalText gives String, as MarshalJSON does.
func (c MachineConfig) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

// MachineConfigInfo is what may be said of a machine configuration:
// nothing in it is a secret.
type MachineConfigInfo = talos.Info

// ReadMachineConfig reads a machine configuration and says what it is for:
// the type of machine, the cluster, its host name and authorities. It
// refuses what Check refuses of the file alone, so that a form can say so
// at once. Its errors name keys, kinds and lines of the file, and no value
// of it.
func ReadMachineConfig(data []byte) (*MachineConfigInfo, error) {
	c, err := talos.Parse(data)
	if err != nil {
		return nil, err
	}
	i := c.Info()
	return &i, nil
}

var (
	// ErrNeedsMachineConfig is matched by the error of an installation of
	// Talos without a machine configuration (Installation.MachineConfig).
	// Check looks for it last but for the decision about the disks, so
	// that a program without the file learns that the rest is right.
	ErrNeedsMachineConfig = errors.New("Talos needs a machine configuration")
	// ErrTalosOpen is matched by the error of Verify when the server runs
	// Talos without a configuration: it takes one from anyone who reaches
	// its port 50000. Somebody has to switch it off, or install it again.
	ErrTalosOpen = errors.New("Talos runs without a configuration, open to anyone")
	// ErrUnconfirmed is matched, beside ErrWaited, by the error of Verify
	// for a Talos worker that does not answer: it is installed, and nobody
	// can ask it before it reaches its control plane. That is no failure,
	// and no proof either. A program calls Verify again for as long as it
	// wants to wait, then AcceptUnconfirmed. Run does that by itself.
	ErrUnconfirmed = errors.New("installed, and nobody can ask it yet")
	// ErrMachineConfigNetwork is matched, beside ErrNotCovered, by the error
	// of a machine configuration whose network would leave the server without
	// its address. Correct the file, or say that it is right
	// (Installation.NetworkFromConfig).
	ErrMachineConfigNetwork = errors.New("the network of the machine configuration leaves the server without its address")
	// ErrNotInStorage is matched, beside ErrNotCovered, by the error of
	// CheckStorage for a storage that does not have the version of Talos for
	// the machine. It has to be published there; another installer is no
	// help.
	ErrNotInStorage = errors.New("the storage does not have this system for the machine")
)

// TalosCheckpoint is what the checkpoint of an installation of Talos keeps
// of its machine configuration (Checkpoint.Talos): nothing in it is a
// secret.
type TalosCheckpoint struct {
	// Config is the SHA-256 of Installation.MachineConfig as it was given,
	// in hexadecimal digits; with a ProviderID, of the file, a zero byte and
	// the ID. Up to the end of the installer a step refuses another one, and
	// so does a version of ump that would leave the ID out.
	Config string `json:"config"`
	// Platform is metal or hcloud: which of Talos's images the server got.
	// It and the rest are there once the installer is done.
	Platform string `json:"platform,omitempty"`
	// Machine is controlplane or worker, and Endpoint the URL of the
	// cluster's Kubernetes API; empty where the configuration has none.
	Machine  string `json:"machine,omitempty"`
	Endpoint string `json:"endpoint,omitempty"`
	// CAs are the certificates of the authorities that sign the machine's
	// own (DER in base64): Verify knows the server by them.
	CAs []string `json:"cas,omitempty"`
}

const (
	// maxTalosCAs is the most that the authorities take in a checkpoint.
	// One of Talos's takes less than 1 KiB.
	maxTalosCAs = 4 << 10
	// maxTalosFacts is maxFactsSize for Talos, whose record is short, so
	// that a checkpoint has room for the authorities as well.
	maxTalosFacts = 2 << 10
)

// The facts that the library adds to the installer's record.
const (
	factTalosMachine = "talos_machine"   // controlplane or worker
	factTalosCA      = "talos_ca_sha256" // of the first of TalosCheckpoint.CAs
)

// certificates are the CAs.
func (t *TalosCheckpoint) certificates() ([]*x509.Certificate, error) {
	var all []*x509.Certificate
	for i, c := range t.CAs {
		der, err := base64.StdEncoding.DecodeString(c)
		if err != nil {
			return nil, fmt.Errorf("authority %d is no base64", i+1)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("authority %d is no certificate", i+1)
		}
		all = append(all, cert)
	}
	return all, nil
}

// validate checks what a checkpoint keeps of Talos. installed says that
// the installer is done, so that everything has to be there.
func (t *TalosCheckpoint) validate(installed bool) error {
	size := 0
	for _, c := range t.CAs {
		size += len(c)
	}
	switch {
	case !planForm.MatchString(t.Config):
		return errors.New("no SHA-256 of a machine configuration")
	case !slices.Contains([]string{"", "metal", "hcloud"}, t.Platform):
		return fmt.Errorf("unknown platform %q", clip(t.Platform, maxField))
	case !slices.Contains([]string{"", talos.ControlPlane, talos.Worker}, t.Machine):
		return fmt.Errorf("unknown type of machine %q", clip(t.Machine, maxField))
	case installed && (t.Machine == "" || len(t.CAs) == 0):
		return errors.New("it does not say how to know the server again")
	case size > maxTalosCAs:
		return fmt.Errorf("the authorities take %d bytes, more than %d", size, maxTalosCAs)
	}
	_, err := t.certificates()
	return err
}

// isTalos says whether the specification installs Talos.
func (in *Installation) isTalos() bool { return profile.Family(in.Spec.OS) == "talos" }

// checkTalos is Check for Talos. installed leaves out what only the
// installer needs: the machine configuration and the disk.
func (in *Installation) checkTalos(installed bool) error {
	spec := in.Spec
	if spec.Layout == nil || !spec.Layout.IsImage() {
		return fmt.Errorf("%w: Talos (%s) with a layout that is not its own: it takes one image part", ErrNotCovered, spec.OS)
	}
	if err := spec.Layout.Validate(); err != nil {
		return fmt.Errorf("install: %w", err)
	}
	// (storageURL took both)
	for _, u := range []string{in.Storage, in.RescueImage} {
		if err := iinst.PlainStorage(u); err != nil {
			return fmt.Errorf("install: %w", err)
		}
	}
	switch d := in.Disks; {
	case d == nil:
	case in.TalosMirror && d.Way != disks.WayDisks:
		return fmt.Errorf("%w: TalosMirror with a decision of the way %q: the way %s names its two disks", ErrNotCovered, clip(d.Way, maxField), disks.WayDisks)
	case in.TalosMirror:
		if n := len(systemDisks(d)); n != 2 {
			return fmt.Errorf("%w: TalosMirror takes two disks for the system, and the decision has %d", ErrNotCovered, n)
		}
	case d.Way == disks.WayDisks:
		if on := systemDisks(d); len(on) > 1 {
			what := "both"
			if len(on) > 2 {
				what = "all"
			}
			return fmt.Errorf("%w: Talos takes one disk: %s and %s are %s chosen for it", ErrNotCovered, strings.Join(on[:len(on)-1], ", "), on[len(on)-1], what)
		}
	}
	if in.ProviderID != "" && !installed {
		if err := talos.CheckProviderID(in.ProviderID); err != nil {
			return fmt.Errorf("install: %w (ProviderID)", err)
		}
	}
	switch {
	case installed:
		return nil
	case len(in.MachineConfig) > 0:
		if _, err := in.planTalos(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("install: %w (MachineConfig)", ErrNeedsMachineConfig)
	}
	switch {
	case in.Disks != nil:
		return nil
	case in.TalosMirror:
		return fmt.Errorf("%w: TalosMirror takes two disks: say which (Disks)", ErrNotCovered)
	}
	return fmt.Errorf("%w: Talos takes one disk: say which (Disks)", ErrNotCovered)
}

// systemDisks are the disks that a decision has for the new system, by
// their serial numbers, or by their sizes where they have none.
func systemDisks(d *disks.Decision) []string {
	var on []string
	for _, r := range d.Write {
		if r.Use != disks.UseSystem {
			continue
		}
		name := "a disk of " + provider.DecimalBytes(r.Size).String()
		for _, i := range r.IDs {
			if i.Kind == disks.IDSerialVPD || i.Kind == disks.IDSerialNVMe || i.Kind == disks.IDSerialUdev {
				name = clip(i.Value, maxField)
				break
			}
		}
		on = append(on, name)
	}
	return on
}

// mirrorArray is the name of the array that install.sh makes for Talos's
// mirror. It adds a RAIDArrayConfig of this name, by which Talos takes a new
// disk in later.
const mirrorArray = "boot"

// planTalos finishes the machine configuration for the server. Its errors
// hold no value of the file.
func (in *Installation) planTalos() (*iinst.TalosPlan, error) {
	c, err := talos.Parse(in.MachineConfig)
	if err != nil {
		return nil, fmt.Errorf("install: %w", err)
	}
	// (the specification's host name is the caller's own)
	o := iinst.TalosOptions{Provider: in.Machine.Provider, Hostname: in.Spec.Hostname, OwnHostname: true, NetworkFromConfig: in.NetworkFromConfig, ProviderID: in.ProviderID}
	o.Address, _ = netip.ParseAddr(in.address())
	if u := in.Spec.Network.Uplink; u != nil {
		o.Nameservers = iinst.Resolvers(u.DNS)
	}
	plan, err := iinst.PlanTalos(c, o)
	if refused := (*iinst.TalosNetworkError)(nil); errors.As(err, &refused) {
		// (the sentence names the command's flag)
		return nil, &worded{ErrNotCovered.Error() + ": " + strings.ReplaceAll(refused.Text, "--network-from-config", "NetworkFromConfig"), []error{ErrNotCovered, ErrMachineConfigNetwork}}
	}
	if err != nil {
		return nil, fmt.Errorf("install: %w", err)
	}
	size := 0
	for _, c := range encodedCAs(plan) {
		size += len(c)
	}
	if size > maxTalosCAs {
		return nil, fmt.Errorf("install: the authorities of the machine configuration (machine.ca, machine.acceptedCAs) take %d bytes, more than a checkpoint keeps (%d)", size, maxTalosCAs)
	}
	// (whether an array "boot" is the one of these two disks, from an
	// earlier installation, only the installer sees: it knows their names)
	if arrays := plan.Info().Arrays; in.TalosMirror && len(arrays) > 0 && !slices.Equal(arrays, []string{mirrorArray}) {
		return nil, errors.New("install: the machine configuration has a RAIDArrayConfig that is not the one of this mirror: take it out, and add it after the first start")
	}
	plan.SetMirror(in.TalosMirror)
	return plan, nil
}

// encodedCAs are the plan's authorities as a checkpoint keeps them.
func encodedCAs(plan *iinst.TalosPlan) []string {
	var all []string
	for _, c := range plan.Authorities() {
		all = append(all, base64.StdEncoding.EncodeToString(c.Raw))
	}
	return all
}

// configSum is TalosCheckpoint.Config. (No machine configuration has a zero
// byte: talos.Parse.)
func (in *Installation) configSum() string {
	text := []byte(in.MachineConfig)
	if in.ProviderID != "" {
		text = slices.Concat(text, []byte{0}, []byte(in.ProviderID))
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

// sameTalos refuses a checkpoint of another system than the
// installation's, and until the installer is done one that was started
// with another machine configuration or provider ID: the server would become
// another machine than the one that was agreed to.
func (in *Installation) sameTalos(cp *Checkpoint) error {
	switch {
	case in.isTalos() != (cp.Talos != nil):
		what := "is"
		if cp.Talos == nil {
			what = "is not"
		}
		return fmt.Errorf("%w: it %s of an installation of Talos, and the Installation's system is %s", ErrCheckpoint, what, in.Spec.OS)
	case cp.Talos != nil && !cp.installed() && cp.Talos.Config != in.configSum():
		what := "another machine configuration"
		if in.ProviderID != "" {
			what += " or provider ID"
		}
		return fmt.Errorf("%w: it was started with %s", ErrCheckpoint, what)
	}
	return nil
}

// installed says that the installer is done.
func (cp *Checkpoint) installed() bool { return !cp.Step.upToInstaller() || cp.recordOnly() }

// fill puts the rest of what a checkpoint keeps of Talos into it, once the
// installer is done.
func (t *TalosCheckpoint) fill(plan *iinst.TalosPlan) {
	i := plan.Info()
	t.Platform, t.Machine, t.Endpoint, t.CAs = plan.Platform(), i.MachineType, i.Endpoint, encodedCAs(plan)
}

// facts are the installer's record with what the library adds of the
// machine configuration.
func (t *TalosCheckpoint) facts(recorded map[string]string) map[string]string {
	facts := keptWithin(recorded, maxTalosFacts)
	if facts == nil {
		facts = map[string]string{}
	}
	facts[factTalosMachine] = t.Machine
	if len(t.CAs) > 0 {
		if der, err := base64.StdEncoding.DecodeString(t.CAs[0]); err == nil {
			sum := sha256.Sum256(der)
			facts[factTalosCA] = hex.EncodeToString(sum[:])
		}
	}
	return facts
}

// checkManifest asks whether the storage has the Talos of the specification
// for the machine, below base. A machine whose architecture the provider
// does not say is one that the rescue system will tell: one that the storage
// has is enough then.
func (in *Installation) checkManifest(base string, ask func(string) ([]byte, string, error)) error {
	archs := []string{"amd64", "arm64"}
	if in.Machine.Arch != "" {
		archs = []string{in.Machine.Arch}
	}
	var first error
	platform := iinst.TalosPlatform(in.Machine.Provider)
	for _, arch := range archs {
		address := base + "/" + url.PathEscape(arch) + "/manifest.json"
		data, lacks, err := ask(address)
		if err != nil {
			return err
		}
		if lacks == "" {
			if lacks = manifestLacks(data, platform, in.TalosMirror); lacks == "" {
				return nil
			}
		}
		if first == nil {
			what := strings.TrimPrefix(in.Spec.OS, "talos-") + " for " + arch
			if in.TalosMirror && manifestLacks(data, platform, false) == "" {
				// (it has one, which is good enough for one disk)
				what += " that can be a mirror"
			}
			first = &worded{"the storage has no Talos " + what + ": " + address + " " + lacks, []error{ErrNotCovered, ErrNotInStorage}}
		}
	}
	return first
}

// mirrorFrom is the first Talos that starts from a mirror that has lost a
// disk. An older one waits for that disk for ever, in its maintenance mode,
// which is open to everybody.
var mirrorFrom = []int{1, 14, 5}

// talosVersion is the version of a manifest as install.sh takes it.
var talosVersion = regexp.MustCompile(`^[0-9][0-9A-Za-z.+-]{0,63}$`)

// startsFromHalf says whether a version is mirrorFrom or newer. It compares
// the three numbers, as install.sh does: 1.15.0-beta.0 counts as 1.15.0.
func startsFromHalf(version string) bool {
	numbers := make([]int, len(mirrorFrom))
	for i, n := range strings.FieldsFunc(version, func(c rune) bool { return strings.ContainsRune(".+-", c) }) {
		if i < len(numbers) {
			numbers[i], _ = strconv.Atoi(n)
		}
	}
	return slices.Compare(numbers, mirrorFrom) >= 0
}

// manifestLacks says what a manifest lacks for an image of Talos for the
// platform, and for a mirror where it is to be one; empty where it has
// everything. What it is otherwise the installer checks.
func manifestLacks(data []byte, platform string, mirror bool) string {
	type file struct {
		URL string `json:"url"`
	}
	var m struct {
		Family      string          `json:"family"`
		Version     any             `json:"version"` // (only a mirror asks for it)
		Unsupported string          `json:"unsupported"`
		Platforms   map[string]file `json:"platforms"`
		Talosctl    file            `json:"talosctl"`
	}
	unread := json.Unmarshal(data, &m) != nil
	version, _ := m.Version.(string)
	switch {
	case unread:
		return "says nothing that can be read"
	case m.Unsupported != "":
		return "says: " + clip(strings.Map(shown, m.Unsupported), maxShown)
	case m.Family != "talos":
		return "is no manifest of Talos"
	case m.Platforms[platform].URL == "":
		return "has no image for " + platform
	case m.Talosctl.URL == "":
		return "has no talosctl"
	case mirror && !talosVersion.MatchString(version):
		return "names no version"
	case mirror && !startsFromHalf(version):
		return "has " + version + ", which does not start from a mirror that has lost a disk: 1.14.5 is the first that does"
	}
	return ""
}

// firstDisk is the size from which a disk counts as the first one: the
// smallest that Talos takes. The installer has the same size (tl_least), but
// does not choose again: it gets the disk by its name, and refuses one that is
// too small for it.
const firstDisk = 10_000_000_000

// talosTarget is which of the disks, which are in the installer's order,
// Talos goes on by the layout of the specification: the installer's rule.
func talosTarget(layout *profile.Layout, all []disks.Target) (int, error) {
	target := layout.Parts[0].Target[0] // (Check: one part with one target)
	if target == "first" {
		if at := slices.IndexFunc(all, func(t disks.Target) bool { return t.Size >= firstDisk }); at >= 0 {
			return at, nil
		}
		var small []string
		for _, t := range all {
			small = append(small, fmt.Sprintf("%s (%d GB)", t.Path, t.Size/1_000_000_000))
		}
		return 0, fmt.Errorf("none of its disks has the %d GB that Talos needs: %s", firstDisk/1_000_000_000, strings.Join(small, ", "))
	}
	fits := func(path string) bool { return path == target }
	if !diskPath.MatchString(target) {
		re, err := regexp.Compile(target)
		if err != nil {
			return 0, fmt.Errorf("the layout's target %q is no regular expression", clip(target, maxField))
		}
		fits = re.MatchString
	}
	at, found := 0, []string{}
	for i, t := range all {
		if fits(t.Path) {
			at, found = i, append(found, t.Path)
		}
	}
	switch len(found) {
	case 1:
		return at, nil
	case 0:
		return 0, fmt.Errorf("the layout's target %q fits none of its disks", clip(target, maxField))
	}
	return 0, fmt.Errorf("the layout's target %q fits several of its disks (%s), and Talos takes one", clip(target, maxField), strings.Join(found, ", "))
}

// shareOut gives Talos one of the disks that are erased whole; the others
// are erased and not used.
func (in *Installation) shareOut(t *disks.Targets) error {
	if !in.isTalos() || in.Disks.Way != disks.WayErase || len(t.System) < 2 {
		return nil
	}
	i, err := talosTarget(in.Spec.Layout, t.System)
	if err != nil {
		return fmt.Errorf("%w: %s: %w; nothing was written", ErrRefused, in.Machine.Name, err)
	}
	all := t.System
	t.System = []disks.Target{all[i]}
	t.Erase = slices.Concat(all[:i], all[i+1:], t.Erase)
	return nil
}

// clean takes the machine configuration out of the memory of UMP's rescue
// system with command (iinst.TalosClean, or TalosCleanSent), where the
// checkpoint is Talos's, before anything is recorded of the run: a program
// that ends in between does it again when it resumes. It goes on where ctx
// ended, and dials again where the connection is lost. What it returns is
// what came of the run, with a word on a file that may still be there.
func (r *runner) clean(ctx context.Context, command string, outcome error) error {
	if r.cp.Talos == nil {
		return outcome
	}
	switch err := r.remove(ctx, command); {
	case err == nil:
		return outcome
	case outcome == nil:
		r.in.say(StepRunInstaller, "warning: %s.", iinst.TalosLeft(r.in.Machine.Name))
		return nil
	}
	return r.left(outcome)
}

// left is the outcome with the word on a file that may still be there.
func (r *runner) left(outcome error) error {
	return fmt.Errorf("%w; %s", outcome, iinst.TalosLeft(r.in.Machine.Name))
}

// remove runs the command that takes the machine configuration out of the
// memory.
func (r *runner) remove(ctx context.Context, command string) error {
	return r.still(ctx, func(ctx context.Context) error {
		status, err := r.c.Run(ctx, command, nil, nil, nil)
		if err == nil && status != 0 {
			err = fmt.Errorf("exit status %d", status)
		}
		return err
	})
}

// still runs f, which asks UMP's rescue system, where ctx ended too, and once
// more over a new connection where it fails (iinst.Still).
func (r *runner) still(ctx context.Context, f func(context.Context) error) error {
	return iinst.Still(ctx, func(ctx context.Context) error {
		err := r.connect(ctx)
		if err == nil {
			err = f(ctx)
		}
		if err != nil {
			r.drop()
		}
		return err
	})
}

// verifyTalos is Verify for Talos, which has no SSH: its API shows a
// certificate, and one of the cluster's authorities signed it.
func (in *Installation) verifyTalos(ctx context.Context, cp *Checkpoint) error {
	const step = StepVerify
	name, w := in.Machine.Name, in.Waits.withDefaults()
	cas, err := cp.Talos.certificates()
	if err != nil {
		return fmt.Errorf("%w: talos: %w", ErrCheckpoint, err)
	}
	also := ""
	if cp.Talos.Machine == talos.Worker {
		also = "; " + cp.Talos.waitsFor()
	}
	in.say(step, "Waiting for Talos on %s to show a certificate of its cluster on port %d (up to %s)%s.", cp.Address, iinst.TalosPort, fmtWait(w.System), also)
	start := time.Now()
	answer, err := iinst.AwaitTalos(ctx, in.dialTalos(cp.Address), cas, start.Add(w.System), w.Poll)
	switch {
	case err != nil:
		return err
	case answer == iinst.TalosConfirmed:
		cp.takeTalos("")
		in.say(step, "%s is up after %s: %s, hostname %s; its certificate is the cluster's.", name, time.Since(start).Round(time.Second), cp.System.Name, in.Spec.Hostname)
		return in.next(ctx, cp, StepDone)
	case answer == iinst.TalosOpen:
		return &worded{iinst.TalosIsOpen(name), []error{ErrTalosOpen}}
	}
	return in.noTalos(ctx, cp, answer)
}

// dialTalos makes the connections on which the server at addr is asked.
func (in *Installation) dialTalos(addr string) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		return in.RescueEntry().dialer()(ctx, "tcp", hostPort(addr, iinst.TalosPort))
	}
}

// noTalos is the error of a wait in which Talos did not show itself:
// what answers there instead, as far as the last try and a look at the
// server's SSH can tell. Talos has none, so whatever has is another system,
// also one whose host key nobody knows, and then a worker is no silent one.
func (in *Installation) noTalos(ctx context.Context, cp *Checkpoint, answer iinst.TalosAnswer) error {
	name, wait := in.Machine.Name, fmtWait(in.Waits.withDefaults().System)
	port := sshPort
	var key ssh.PublicKey
	if answer != iinst.TalosOtherCluster {
		if key = in.scanHostKey(ctx, cp.Address, port, hostKeyPreference); key == nil && in.runningPort() != port {
			port = in.runningPort()
			key = in.scanHostKey(ctx, cp.Address, port, hostKeyPreference)
		}
	}
	switch {
	case answer == iinst.TalosOtherCluster:
		return &worded{iinst.TalosIsOther(cp.Address), []error{ErrWaited}}
	case key != nil && port == sshPort && in.stillShows(ctx, cp.Address, port, cp.HostKeys.Image):
		// the reboot did not take: a resume reboots again
		cp.Step, cp.Started = StepReboot, false
		return errors.Join(fmt.Errorf("%w: Talos does not answer on port %d of %s within %s, and UMP's rescue system still answers there: the reboot did not take; the checkpoint is back at %s, which reboots it again", ErrWaited, iinst.TalosPort, cp.Address, wait, StepReboot), in.record(ctx, cp))
	case key != nil && in.stillShows(ctx, cp.Address, in.runningPort(), cp.HostKeys.Running):
		return in.oldSystem()
	case ctx.Err() != nil:
		return ctx.Err()
	case key != nil:
		var gone *errGoneSystem
		errors.As(refusing(map[string]string{sysRescue: cp.HostKeys.Rescue}, cp.Rescue, nil)("", nil, key), &gone)
		switch {
		case gone == nil:
			return &worded{iinst.TalosIsNot(name, port), []error{ErrWaited}}
		case gone.system == sysRunning:
			return in.oldSystem()
		}
		return &worded{"the new system is installed, but " + name + " runs " + gone.system, []error{ErrWaited}}
	case cp.Talos.Machine == talos.Worker:
		return &worded{name + " is installed; " + cp.Talos.waitsFor(), []error{ErrUnconfirmed, ErrWaited}}
	}
	return &worded{iinst.TalosIsSilent(cp.Address, wait, answer), []error{ErrWaited}}
}

// waitsFor says why nobody can ask a worker yet.
func (t *TalosCheckpoint) waitsFor() string { return iinst.TalosWaits(t.Endpoint) }

// takeTalos puts what is known of the new system into the checkpoint; the
// facts are the installer's record, which nobody can read again.
func (cp *Checkpoint) takeTalos(unconfirmed string) {
	s := &System{Name: "Talos", Unconfirmed: unconfirmed}
	switch {
	case cp.System != nil: // (asked again: confirmAgain)
		s.Facts = cp.System.Facts
	case cp.Recorded != nil:
		s.Facts, cp.Recorded.Facts = cp.Recorded.Facts, nil
	}
	if v := s.Facts["image_version"]; v != "" {
		s.Name = "Talos (v" + clip(v, maxField) + ")"
	}
	cp.System = s
}

// confirmAgain is Verify for a worker that was taken without an answer
// (AcceptUnconfirmed). The checkpoint stays done until it answers.
func (in *Installation) confirmAgain(ctx context.Context, cp *Checkpoint) error {
	again := *cp
	again.Step = StepVerify
	err := Verify(ctx, in, &again)
	if again.Step != StepVerify {
		*cp = again
	}
	return err
}

// AcceptUnconfirmed ends the installation of a Talos worker at StepVerify:
// nobody could ask it, and the program does not wait any longer.
// System.Unconfirmed says why. It is for the error ErrUnconfirmed that the
// call of Verify right before gave, and for no other: it asks nobody, so it
// would take a server that runs another system as well. It takes no other
// checkpoint (ErrCheckpoint). Next: done; Verify asks such a worker again
// later, when the program wants to know.
func AcceptUnconfirmed(ctx context.Context, in *Installation, cp *Checkpoint) error {
	const step = StepVerify
	if err := in.begin(cp, step); err != nil {
		return err
	}
	if cp.Talos == nil || cp.Talos.Machine != talos.Worker {
		return fmt.Errorf("%w: only a worker of Talos is taken without an answer", ErrCheckpoint)
	}
	cp.takeTalos(cp.Talos.waitsFor())
	in.say(step, "%s is installed and not confirmed: %s.", in.Machine.Name, cp.System.Unconfirmed)
	return in.next(ctx, cp, StepDone)
}
