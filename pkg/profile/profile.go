// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package profile is ump's OS profiles as a Go library: the YAML profiles
// that say what a server becomes when ump installs it, the files of
// named entries they refer to (disk layouts, firewalls, private
// networks, users, userdata), the specification the installer takes,
// and the catalogue of the profiles a storage publishes, for programs
// other than the ump CLI that list, check and resolve profiles (a
// Kubernetes controller that installs servers).
//
// It is the same code the CLI runs: the names here are aliases of ump's
// own. Fetch the catalogue, the named entries and a profile from a
// storage, then resolve the profile into the installer's specification:
//
//	st := profile.Storage{URL: profile.DefaultStorage, Client: client}
//	cat, err := st.Catalogue(ctx)     // the published profiles
//	sets, err := st.Sets(ctx)         // layouts.yaml, firewalls.yaml, ...
//	p, err := st.Profile(ctx, "ubuntu-26.04")
//	spec, err := sets.Resolve(p, keys) // keys: a KeyResolver
//	spec.Hostname, spec.Storage = "web-01", profile.DefaultStorage
//	data, err := spec.JSON()           // what the installer reads
//
// The specification has no private network until the caller fills one
// in: ResolvePrivate names the networks the profile wants an address in.
// Parse and the ParseLayouts family read profiles and named entries a
// program keeps itself. The library reads no configuration file, no home
// and no environment, and keeps nothing on disk. See docs/library.md.
package profile

import (
	iprof "github.com/ofzhur/ump/internal/profile"
)

// Profiles, the named entries they refer to, and the specification.
type (
	// Profile is a profile as written in YAML: the OS, the disk layout,
	// the users, the userdata, the firewall, the kernel switches and the
	// network choices, each either named (an entry of a named file) or
	// inline. Resolve turns it into the specification; ResolvePrivate
	// gives the private networks it names, for the caller's PrivateSpec;
	// Validate checks it apart from the keys; Set applies overrides
	// (FIELD=VALUE) to a copy.
	Profile = iprof.Profile
	// Layout is a disk layout: an entry of layouts.yaml, or a profile's
	// inline one.
	Layout = iprof.Layout
	// Firewall is an input policy and what it lets in: an entry of
	// firewalls.yaml, or a profile's inline one.
	Firewall = iprof.Firewall
	// User is an account of the new system with its key references: an
	// entry of users.yaml, or a profile's inline one.
	User = iprof.User
	// Userdata is what runs in the new system before its first boot: an
	// entry of userdata.yaml, or a profile's inline one.
	Userdata = iprof.Userdata
	// PrivateNetwork is an entry of networks.yaml: an IPv4 network in
	// which every server ump installs in it gets an address of its own.
	PrivateNetwork = iprof.PrivateNetwork
	// PrivateNetworks are the private networks a profile names
	// (Profile.Network.Private), in order; PrivateNetworks{NoPrivateNetwork}
	// is none.
	PrivateNetworks = iprof.PrivateNetworks
	// KeyResolver turns a key reference of a user (ump, local, agent, a
	// named key, a file, a key line) into public key lines. The caller
	// decides what each reference means: the published user ump has the
	// references ump and local.
	KeyResolver = iprof.KeyResolver
	// Spec is what the installer takes: the profile with its layout,
	// firewall, users and userdata resolved, for the caller to fill in
	// with the machine's own values (Hostname, Storage, Disks, Network);
	// JSON renders it. Admin is the user ump logs in as afterwards.
	Spec = iprof.Spec
	// PrivateSpec is the server's address in one of its private
	// networks, as the caller fills it into Spec.Network.
	PrivateSpec = iprof.PrivateSpec
	// UplinkSpec is the installed system's uplink where the caller knows
	// it (Spec.Network.Uplink; Spec.ValidateUplink checks it). Without
	// one the installer configures the uplink as the rescue system has
	// it.
	UplinkSpec = iprof.UplinkSpec
	// UplinkAddress is how an uplink gets an address of one family.
	UplinkAddress = iprof.UplinkAddress
	// ExpectSpec and ExpectedDisk are what the installer compares the
	// machine with before it writes (Spec.Expect); pkg/install fills them
	// in.
	ExpectSpec   = iprof.ExpectSpec
	ExpectedDisk = iprof.ExpectedDisk
)

// NoPrivateNetwork is what a profile says for no private network.
const NoPrivateNetwork = iprof.NoPrivateNetwork

// The modes of an uplink's address family (UplinkAddress.Mode).
const (
	UplinkStatic = iprof.UplinkStatic
	UplinkDHCP   = iprof.UplinkDHCP
	UplinkAuto   = iprof.UplinkAuto
	UplinkNone   = iprof.UplinkNone
)

// Parse reads a profile from YAML, as ump reads a profile file: a field
// it does not know is an error. It fills in the defaults; Resolve
// checks the rest.
func Parse(data []byte) (*Profile, error) { return iprof.Parse(data) }

// ParseLayouts reads layouts.yaml: the named disk layouts.
func ParseLayouts(data []byte) (map[string]*Layout, error) { return iprof.ParseLayouts(data) }

// ParseFirewalls reads firewalls.yaml: the named firewalls.
func ParseFirewalls(data []byte) (map[string]*Firewall, error) { return iprof.ParseFirewalls(data) }

// ParseNetworks reads networks.yaml: the named private networks.
func ParseNetworks(data []byte) (map[string]*PrivateNetwork, error) {
	return iprof.ParseNetworks(data)
}

// ParseUsers reads users.yaml: the named users.
func ParseUsers(data []byte) (map[string]*User, error) { return iprof.ParseUsers(data) }

// ParseUserdata reads userdata.yaml: the named userdata.
func ParseUserdata(data []byte) (map[string]*Userdata, error) { return iprof.ParseUserdata(data) }

// Family is the kind of system an OS (a profile's os, an image name)
// installs: nixos for the nixos-* images, freebsd for the freebsd-*
// ones, talos for the talos-* ones, image for the rest. It decides the
// userdata a profile takes (nix or bash; none for Talos) and its layouts
// (ZFS for FreeBSD only, an image part for Talos only).
func Family(os string) string { return iprof.Family(os) }

// IsKeyLine reports whether s is an authorized_keys line, as a
// KeyResolver's lines must be.
func IsKeyLine(s string) bool { return iprof.IsKeyLine(s) }

// IsProfileName reports whether s can name a profile on a storage.
func IsProfileName(s string) bool { return iprof.IsProfileName(s) }

// The catalogue of published profiles, and a storage to fetch from.
type (
	// Catalogue is the index of the profiles a storage publishes
	// (profiles/index.json there): each profile with its OS, family,
	// architectures, description and needs, and the files of named
	// entries. Builtin says it is the one this ump was built with.
	Catalogue = iprof.Catalogue
	// Published is one profile of a catalogue. Its Needs are what each
	// installation must bring beside the profile (NeedsMachineConfig).
	Published = iprof.Published
	// Storage fetches the catalogue, the named entries and profiles
	// from a storage's base URL with the caller's HTTP client. The URL
	// has no user or password; credentials go in the client's
	// transport.
	Storage = iprof.Storage
	// Sets are the named entries of a storage, file by file; their
	// Resolve and ResolvePrivate resolve a profile with them.
	Sets = iprof.Sets
)

// NeedsMachineConfig, in Published.Needs, says that each installation
// needs a machine configuration: Talos has no other settings.
const NeedsMachineConfig = iprof.NeedsMachineConfig

// DefaultStorage is the project's storage, ump's default.
const DefaultStorage = iprof.DefaultStorage

// MaxFileSize is the most Storage reads of one file (1 MiB).
const MaxFileSize = iprof.MaxFileSize

var (
	// ErrNotFound is wrapped by Storage's errors when the storage has no
	// such file (HTTP 404): test with errors.Is.
	ErrNotFound = iprof.ErrNotFound
	// ErrTooLarge is wrapped by Storage's errors when an answer is
	// larger than MaxFileSize: test with errors.Is.
	ErrTooLarge = iprof.ErrTooLarge
)

// ParseCatalogue reads and checks an index (profiles/index.json).
func ParseCatalogue(data []byte) (*Catalogue, error) { return iprof.ParseCatalogue(data) }

// Builtin is the catalogue this ump was built with, the profiles UMP
// publishes, which Storage.Catalogue gives for a storage without an
// index. Each call returns a copy of its own.
func Builtin() *Catalogue { return iprof.Builtin() }
