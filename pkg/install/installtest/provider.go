// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"context"
	"errors"
	"slices"
	"sort"
	"sync"

	"golang.org/x/crypto/ssh"

	iprov "github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/provider"
)

// Report says how Provider reports the host keys of the rescue system
// when it arms it (RescueInfo.HostKeyFingerprints).
type Report int

const (
	// ReportMD5: as Hetzner Robot reports them, MD5 in colon-hex form,
	// the ECDSA key before the Ed25519 key. The zero value.
	ReportMD5 Report = iota
	// ReportSHA256: SHA256 fingerprints.
	ReportSHA256
	// ReportUnreadable: fingerprints in a form nothing reads.
	ReportUnreadable
	// ReportWrongKeys: the fingerprints of other keys than the rescue
	// system shows.
	ReportWrongKeys
	// ReportNothing: none, as Hetzner Cloud; ReportsRescueHostKeys says
	// so.
	ReportNothing
)

// Provider is the provider of a Machine: provider.Provider,
// provider.Rescue, provider.Power, provider.KeyRegistrar,
// provider.KeyRemover, provider.RescueHostKeyReporter,
// provider.RescueRebooter and provider.DiskRescue. Its account keeps the
// keys an arm or RegisterKey registers, until RemoveKey. Set its fields
// before it is used.
type Provider struct {
	// Machine is the server.
	Machine *Machine
	// Report is how an arm reports the rescue system's host keys.
	Report Report
	// ArmReboots: the arm reboots the server into the rescue system
	// itself (RescueInfo.Reboots), as OVHcloud's instances do. The rescue
	// system is a mode of the server then: RescueEnabled says that it is on,
	// also once the server runs it, until DisableRescue, which resets the
	// server too.
	ArmReboots bool

	mu      sync.Mutex
	on      bool // the mode of ArmReboots
	fail    map[string][]error
	account map[string]string // the keys' names by their fingerprints
	calls   []string
}

// NewProvider returns the provider of m, reporting as Hetzner Robot.
func NewProvider(m *Machine) *Provider {
	return &Provider{Machine: m}
}

// Fail makes the next call of the method named (RescueEnabled,
// EnableRescue, DisableRescue, InDiskRescue, PowerState, Reboot, PowerOn,
// PowerOff, RegisterKey, RemoveKey) fail with err, once; errors given for one
// method come in order. An error that matches provider.ErrActionAccepted comes after
// the action took effect, as from a provider that accepted it; any
// other comes before, and nothing happens (a *provider.APIError of 429
// or 403, for one). An EnableRescue that fails registers the keys first
// and returns them with PlantedPassword all the same.
func (p *Provider) Fail(method string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fail == nil {
		p.fail = map[string][]error{}
	}
	p.fail[method] = append(p.fail[method], err)
}

// Calls are the methods called so far that reach the provider, in order.
func (p *Provider) Calls() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

// AccountKeys are the MD5 fingerprints of the keys the account has,
// those the arms and RegisterKey registered and RemoveKey did not remove.
func (p *Provider) AccountKeys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var keys []string
	for k := range p.account {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// call notes a call and returns the error the test gave for it.
func (p *Provider) call(ctx context.Context, method string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, method)
	errs := p.fail[method]
	if len(errs) == 0 {
		return nil
	}
	p.fail[method] = errs[1:]
	return errs[0]
}

// Type is the machine's provider type (Options.Provider).
func (p *Provider) Type() string { return p.Machine.Listed().Provider }

// Account is the machine's account (Options.Account).
func (p *Provider) Account() string { return p.Machine.Listed().Account }

// Capabilities are rescue and power.
func (p *Provider) Capabilities() []provider.Capability {
	return []provider.Capability{provider.CapRescue, provider.CapPower}
}

// ReportsRescueHostKeys says whether an arm reports the rescue system's
// host keys: not with ReportNothing.
func (p *Provider) ReportsRescueHostKeys(provider.Machine) bool {
	return p.Report != ReportNothing
}

// RescueReboots says whether an arm reboots the server: with ArmReboots.
func (p *Provider) RescueReboots(provider.Machine) bool { return p.ArmReboots }

// setMode sets the mode of ArmReboots and says whether it was on.
func (p *Provider) setMode(on bool) (was bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	was, p.on = p.on, on
	return was
}

// RescueEnabled says whether the rescue system is armed, or with ArmReboots
// on.
func (p *Provider) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	if err := p.call(ctx, "RescueEnabled"); err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return false, err
	}
	if p.ArmReboots {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.on, nil
	}
	return p.Machine.Armed(), nil
}

// EnableRescue registers the keys the account does not have, and arms
// the rescue system with them (Machine.Arm).
func (p *Provider) EnableRescue(ctx context.Context, m provider.Machine, opts provider.RescueOptions) (*provider.RescueInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var lines, registered []string
	for _, k := range opts.Keys {
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Data))
		if err != nil {
			return nil, &provider.APIError{Provider: p.Type(), Status: 422, Message: "invalid key " + k.Name}
		}
		lines = append(lines, k.Data)
		fp := ssh.FingerprintLegacyMD5(pk)
		if _, created := p.register(fp, k.Name); created {
			registered = append(registered, fp)
		}
	}
	err := p.call(ctx, "EnableRescue")
	if err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return &provider.RescueInfo{Password: PlantedPassword, RegisteredKeys: registered}, err
	}
	keys, aerr := p.Machine.Arm(lines)
	if aerr != nil {
		return &provider.RescueInfo{Password: PlantedPassword, RegisteredKeys: registered}, aerr
	}
	info := &provider.RescueInfo{
		Address: p.Machine.Address(), User: "root", Password: PlantedPassword, Note: "the root password is " + PlantedPassword,
		RegisteredKeys: registered, Reboots: p.ArmReboots,
	}
	ed, ec := keys[0], keys[1]
	if p.Report == ReportWrongKeys {
		other, oerr := newHostKeys()
		if oerr != nil {
			return info, oerr
		}
		ed, ec = other.ed.PublicKey(), other.ec.PublicKey()
	}
	switch p.Report {
	case ReportMD5, ReportWrongKeys:
		info.HostKeys = []string{"ECDSA " + ssh.FingerprintLegacyMD5(ec), "ED25519 " + ssh.FingerprintLegacyMD5(ed)}
		info.HostKeyFingerprints = []provider.HostKeyFingerprint{
			{Type: ssh.KeyAlgoECDSA256, Bits: 256, Fingerprint: ssh.FingerprintLegacyMD5(ec), Hash: provider.FingerprintMD5},
			{Type: ssh.KeyAlgoED25519, Bits: 256, Fingerprint: ssh.FingerprintLegacyMD5(ed), Hash: provider.FingerprintMD5},
		}
	case ReportSHA256:
		info.HostKeys = []string{"ECDSA " + ssh.FingerprintSHA256(ec), "ED25519 " + ssh.FingerprintSHA256(ed)}
		info.HostKeyFingerprints = []provider.HostKeyFingerprint{
			{Type: ssh.KeyAlgoECDSA256, Bits: 256, Fingerprint: ssh.FingerprintSHA256(ec), Hash: provider.FingerprintSHA256},
			{Type: ssh.KeyAlgoED25519, Bits: 256, Fingerprint: ssh.FingerprintSHA256(ed), Hash: provider.FingerprintSHA256},
		}
	case ReportUnreadable:
		info.HostKeys = []string{"ED25519 not-a-fingerprint"}
		info.HostKeyFingerprints = []provider.HostKeyFingerprint{{Type: ssh.KeyAlgoED25519, Bits: 256, Fingerprint: "not-a-fingerprint"}}
	}
	if p.ArmReboots {
		p.setMode(true)
		p.Machine.Reset()
	}
	return info, err
}

// DisableRescue disarms the rescue system. With ArmReboots it resets a
// server whose rescue system is on.
func (p *Provider) DisableRescue(ctx context.Context, m provider.Machine) error {
	err := p.call(ctx, "DisableRescue")
	if err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return err
	}
	p.Machine.Disarm()
	if p.setMode(false) {
		p.Machine.Reset()
	}
	return err
}

// InDiskRescue says whether the machine runs the rescue system now, and that
// one runs from a disk (RootOnDisk). A machine with another one is not asked:
// Calls does not have it.
func (p *Provider) InDiskRescue(ctx context.Context, m provider.Machine) (bool, error) {
	if !p.Machine.diskRescue() {
		return false, nil
	}
	if err := p.call(ctx, "InDiskRescue"); err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return false, err
	}
	return p.Machine.System() == SystemRescue, nil
}

// PowerState is the machine's power.
func (p *Provider) PowerState(ctx context.Context, m provider.Machine) (provider.PowerState, error) {
	if err := p.call(ctx, "PowerState"); err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return provider.PowerUnknown, err
	}
	return p.Machine.Power(), nil
}

// Reboot resets the machine (Machine.Reset), whatever the mode.
func (p *Provider) Reboot(ctx context.Context, m provider.Machine, mode provider.RebootMode) error {
	err := p.call(ctx, "Reboot")
	if err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return err
	}
	p.Machine.Reset()
	return err
}

// PowerOn switches the machine on.
func (p *Provider) PowerOn(ctx context.Context, m provider.Machine) error {
	err := p.call(ctx, "PowerOn")
	if err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return err
	}
	p.Machine.PowerOn()
	return err
}

// PowerOff switches the machine off.
func (p *Provider) PowerOff(ctx context.Context, m provider.Machine, hard bool) error {
	err := p.call(ctx, "PowerOff")
	if err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return err
	}
	p.Machine.PowerOff()
	return err
}

// register puts a key into the account unless it is there, and returns
// the name the account has for it and whether this call put it there.
func (p *Provider) register(fp, name string) (have string, created bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if have, ok := p.account[fp]; ok {
		return have, false
	}
	if p.account == nil {
		p.account = map[string]string{}
	}
	p.account[fp] = name
	return name, true
}

// RegisterKey registers a key at the account; one it has stays as it is,
// under the name it has there. As at Hetzner, a key without an MD5
// fingerprint to find it by is refused before the provider is asked, and
// one the account does not have is refused without its Data.
func (p *Provider) RegisterKey(ctx context.Context, key provider.PublicKey) (provider.RegisteredKey, error) {
	fp, err := iprov.KeyFingerprint(key)
	if err != nil {
		return provider.RegisteredKey{}, err
	}
	err = p.call(ctx, "RegisterKey")
	if err != nil && !errors.Is(err, provider.ErrActionAccepted) {
		return provider.RegisteredKey{}, err
	}
	if _, _, _, _, perr := ssh.ParseAuthorizedKey([]byte(key.Data)); perr != nil && !slices.Contains(p.AccountKeys(), fp) {
		return provider.RegisteredKey{}, &provider.APIError{Provider: p.Type(), Status: 422, Message: "invalid key " + key.Name}
	}
	name, created := p.register(fp, key.Name)
	if err != nil {
		return provider.RegisteredKey{}, err
	}
	return provider.RegisteredKey{Name: name, Fingerprint: fp, Created: created}, nil
}

// RemoveKey removes a key from the account; one it does not have is no
// error, and one without an MD5 fingerprint to find it by is refused
// before the provider is asked.
func (p *Provider) RemoveKey(ctx context.Context, key provider.PublicKey) error {
	fp, err := iprov.KeyFingerprint(key)
	if err != nil {
		return err
	}
	if err := p.call(ctx, "RemoveKey"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.account, fp)
	return nil
}

// The interfaces Provider has.
var (
	_ provider.Rescue                = (*Provider)(nil)
	_ provider.Power                 = (*Provider)(nil)
	_ provider.KeyRegistrar          = (*Provider)(nil)
	_ provider.KeyRemover            = (*Provider)(nil)
	_ provider.RescueHostKeyReporter = (*Provider)(nil)
	_ provider.RescueRebooter        = (*Provider)(nil)
	_ provider.DiskRescue            = (*Provider)(nil)
)
