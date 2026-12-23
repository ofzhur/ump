// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package provider is ump's provider layer as a Go library: the Machine
// model, the capability interfaces a provider implements and the registry
// of provider types, for programs other than the ump CLI that list and
// control the servers of provider accounts (an inventory service, a
// Kubernetes controller).
//
// It is the same code the CLI runs: the names here are aliases of ump's
// own. Register the provider types first, by importing
// github.com/ofzhur/ump/pkg/provider/all for its side effect, then build
// a provider for an account with Build and check what it can do with
// type assertions:
//
//	p, err := provider.Build("hetzner-cloud", "main", map[string]string{"token": token}, provider.Options{})
//	inv, ok := p.(provider.Inventory)
//	machines, err := inv.List(ctx)
//	if hw, ok := p.(provider.HardwareReporter); ok {
//		facts, err := hw.Hardware(ctx, machines[0])
//	}
//
// Settings are the provider type's fields (Type.Fields) with their
// secrets resolved: the library reads no configuration file, no home and
// no environment. See docs/library.md.
package provider

import (
	"golang.org/x/crypto/ssh"

	iprov "github.com/ofzhur/ump/internal/provider"
)

// The machine model.
type (
	// Machine is ump's provider-independent description of a server.
	Machine = iprov.Machine
	// Kind says what sort of machine a provider or a machine is.
	Kind = iprov.Kind
	// Price is what a machine costs per period.
	Price = iprov.Price
	// Private is a machine's address in one of ump's private networks.
	Private = iprov.Private
	// Bytes is a size in bytes that prints human-readable, 1024-based.
	Bytes = iprov.Bytes
	// DecimalBytes is a size in bytes that prints 1000-based, as disks
	// are sold.
	DecimalBytes = iprov.DecimalBytes
)

// Kinds of machines.
const (
	KindBareMetal = iprov.KindBareMetal
	KindCloud     = iprov.KindCloud
	KindMixed     = iprov.KindMixed
)

// Providers, their types and the registry.
type (
	// Provider is a configured account of a provider type.
	Provider = iprov.Provider
	// Capability names what a provider can do.
	Capability = iprov.Capability
	// Type describes a provider type: its settings and its constructor.
	Type = iprov.Type
	// Field is one setting of a provider type.
	Field = iprov.Field
	// Options are the dependencies handed to a provider: its HTTP
	// client, the agent string it sends, a logger.
	Options = iprov.Options
)

// Capabilities.
const (
	CapInventory  = iprov.CapInventory
	CapDescribe   = iprov.CapDescribe
	CapRename     = iprov.CapRename
	CapPower      = iprov.CapPower
	CapRescue     = iprov.CapRescue
	CapReverseDNS = iprov.CapReverseDNS
	CapHardware   = iprov.CapHardware
)

// Build validates settings for the named provider type and builds the
// provider for an account. Settings hold the type's fields with their
// secrets resolved.
func Build(typeName, account string, settings map[string]string, opts Options) (Provider, error) {
	return iprov.Build(typeName, account, settings, opts)
}

// Lookup returns the registered provider type of that name.
func Lookup(name string) (Type, bool) { return iprov.Lookup(name) }

// Types returns the registered provider types, sorted by name.
func Types() []Type { return iprov.Types() }

// TypeNames returns the names of the registered provider types, sorted.
func TypeNames() []string { return iprov.TypeNames() }

// SortMachines orders machines by provider, account and name.
func SortMachines(ms []Machine) { iprov.SortMachines(ms) }

// The capability interfaces; a provider implements those its
// Capabilities name.
type (
	// Inventory lists an account's machines.
	Inventory = iprov.Inventory
	// Partial is implemented by providers whose listing can leave out
	// kinds of machines the credentials may not list.
	Partial = iprov.Partial
	// Warner is implemented by providers whose listing can go through
	// with less than it should know.
	Warner = iprov.Warner
	// Describer reports everything the provider knows about a machine.
	Describer = iprov.Describer
	// Details is a machine with provider-specific facts in sections.
	Details = iprov.Details
	// Section is a named group of facts.
	Section = iprov.Section
	// Item is one fact of a section.
	Item = iprov.Item
	// Renamer sets the name a machine is known by at the provider.
	Renamer = iprov.Renamer
	// Power reboots a machine and switches its power.
	Power = iprov.Power
	// PowerState is what the provider reports about a machine's power.
	PowerState = iprov.PowerState
	// RebootMode says how a machine is rebooted.
	RebootMode = iprov.RebootMode
	// Rescue boots a machine into the provider's rescue system.
	Rescue = iprov.Rescue
	// RescueOptions configure the rescue system.
	RescueOptions = iprov.RescueOptions
	// RescueInfo describes an enabled rescue system.
	RescueInfo = iprov.RescueInfo
	// PublicKey is an SSH public key for the rescue system, or to
	// register at the account.
	PublicKey = iprov.PublicKey
	// ReverseDNS manages the PTR records of a machine's addresses.
	ReverseDNS = iprov.ReverseDNS
	// PTR is the reverse DNS entry of one address.
	PTR = iprov.PTR
	// HardwareReporter says what hardware a machine has.
	HardwareReporter = iprov.HardwareReporter
	// Hardware is what a provider says about a machine's hardware.
	Hardware = iprov.Hardware
	// CPU describes a machine's processor.
	CPU = iprov.CPU
	// Disk is one local disk.
	Disk = iprov.Disk
)

// Optional interfaces: found by a type assertion as the capability
// interfaces are, without a capability of their own.
type (
	// KeyRemover removes a key EnableRescue registered at the account.
	KeyRemover = iprov.KeyRemover
	// KeyRegistrar registers a key at the account, to be chosen for new
	// servers, without arming a rescue system.
	KeyRegistrar = iprov.KeyRegistrar
	// RegisteredKey is a key as the provider has it: its name there, its
	// fingerprint and whether the call registered it.
	RegisteredKey = iprov.RegisteredKey
	// KeylessRescue says whether a machine's rescue system takes no
	// SSH key, so that a caller can say so before enabling it.
	KeylessRescue = iprov.KeylessRescue
	// RescueRebooter says whether the provider reboots a machine into its
	// rescue system as it arms it (RescueInfo.Reboots).
	RescueRebooter = iprov.RescueRebooter
	// DiskRescue says whether a machine runs now a rescue system that runs
	// from a disk of its own (OVHcloud's instances), which looks like the
	// machine's own system from inside.
	DiskRescue = iprov.DiskRescue
	// Preflight warns of the provider's settings that stand in the way
	// of a rescue system or an installation (a firewall at the
	// provider).
	Preflight = iprov.Preflight
	// DiskBooter switches a machine whose provider boots it with its own
	// kernel or boot loader to boot from its disks; the switch takes
	// effect with a reboot through the provider.
	DiskBooter = iprov.DiskBooter
	// RescueHostKeyReporter says whether the provider reports the host
	// keys of a machine's rescue system when it arms it
	// (RescueInfo.HostKeyFingerprints: Hetzner Robot), so that a caller
	// knows before the arm whether it will have them to check against.
	RescueHostKeyReporter = iprov.RescueHostKeyReporter
)

// Power states and reboot modes.
const (
	PowerOn      = iprov.PowerOn
	PowerOff     = iprov.PowerOff
	PowerUnknown = iprov.PowerUnknown

	RebootSoft       = iprov.RebootSoft
	RebootHard       = iprov.RebootHard
	RebootPowerCycle = iprov.RebootPowerCycle
)

// Hardware sources and disk types.
const (
	HardwareFromAPI     = iprov.HardwareFromAPI
	HardwareFromCatalog = iprov.HardwareFromCatalog

	DiskNVMe = iprov.DiskNVMe
	DiskSSD  = iprov.DiskSSD
	DiskHDD  = iprov.DiskHDD
)

// Host keys a provider reports for its rescue system, and the check of
// a server's host key against them.
type (
	// HostKeyFingerprint is an SSH host key as a provider reports it:
	// its type and its fingerprint (RescueInfo.HostKeyFingerprints).
	HostKeyFingerprint = iprov.HostKeyFingerprint
	// FingerprintHash says how a fingerprint was made.
	FingerprintHash = iprov.FingerprintHash
)

// Fingerprint hashes.
const (
	FingerprintMD5    = iprov.FingerprintMD5
	FingerprintSHA256 = iprov.FingerprintSHA256
)

var (
	// ErrNoHostKeys is returned by CheckHostKey when the provider
	// reported no host key fingerprints (Hetzner Cloud reports none).
	ErrNoHostKeys = iprov.ErrNoHostKeys
	// ErrHostKeyMismatch is returned by CheckHostKey when the server's
	// host key is none of those the provider reported.
	ErrHostKeyMismatch = iprov.ErrHostKeyMismatch
)

// ParseFingerprint reads an SSH key fingerprint, "SHA256:" and base64
// or MD5 in colon-hex form, and returns its hash and the fingerprint as
// ssh.FingerprintSHA256 and ssh.FingerprintLegacyMD5 write theirs.
func ParseFingerprint(s string) (FingerprintHash, string, error) { return iprov.ParseFingerprint(s) }

// CheckHostKey checks a server's host key against the fingerprints its
// provider reported: nil when it is one of them, else an error that
// matches ErrNoHostKeys or ErrHostKeyMismatch (errors.Is).
func CheckHostKey(fingerprints []HostKeyFingerprint, key ssh.PublicKey) error {
	return iprov.CheckHostKey(fingerprints, key)
}

// HostKeyCallback returns an ssh.HostKeyCallback that accepts only a
// host key the fingerprints stand for (CheckHostKey); with none it
// accepts no key.
func HostKeyCallback(fingerprints []HostKeyFingerprint) ssh.HostKeyCallback {
	return iprov.HostKeyCallback(fingerprints)
}

// HostKeyAlgorithms returns the host key algorithms of the key types the
// fingerprints name, for ssh.ClientConfig.HostKeyAlgorithms, so that the
// server shows a key that can be checked; nil (the default) when a type
// is not known.
func HostKeyAlgorithms(fingerprints []HostKeyFingerprint) []string {
	return iprov.HostKeyAlgorithms(fingerprints)
}

// PTRName checks a name for a reverse DNS entry as ump's CLI does and
// returns it as ReverseDNS.SetPTR takes it: one dot at the end dropped,
// the rest a host name of lower-case letters, digits and hyphens, with
// dots between labels. The empty name, which removes an entry, is
// refused.
func PTRName(name string) (string, error) { return iprov.PTRName(name) }

// ErrHardwareUnknown is returned by HardwareReporter.Hardware when the
// provider does not say what hardware the machine has, wrapped with the
// reason: test for it with errors.Is.
var ErrHardwareUnknown = iprov.ErrHardwareUnknown

// ErrActionAccepted is matched (errors.Is) by the error of a call whose
// action the provider accepted when what came after failed, such as
// waiting for the action to finish: the action may have run, so it is
// not to be sent again as if it had been refused. The error is an
// *AcceptedError.
var ErrActionAccepted = iprov.ErrActionAccepted

// Errors.
type (
	// APIError is a provider API's refusal or failure.
	APIError = iprov.APIError
	// FieldError reports a problem with one setting.
	FieldError = iprov.FieldError
	// UnknownTypeError is returned for a provider type not registered.
	UnknownTypeError = iprov.UnknownTypeError
	// AcceptedError is returned when the provider accepted an action
	// (a reboot, a reset, a power change) but what came after failed:
	// waiting for it to finish, or a later step of the call. It does not
	// unwrap to that error, so a rate limit while waiting is not taken
	// for a refusal.
	AcceptedError = iprov.AcceptedError
)

// IsNotFound reports whether err is the provider's answer that it has no
// such thing (HTTP 404).
func IsNotFound(err error) bool { return iprov.IsNotFound(err) }
