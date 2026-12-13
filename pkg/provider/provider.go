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

import iprov "github.com/ofzhur/ump/internal/provider"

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
	// PublicKey is an SSH public key for the rescue system.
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
