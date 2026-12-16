<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# The Go library

ump's provider layer and its profiles are a Go library as well, for
programs other than the CLI, such as an inventory service or a
Kubernetes controller:

- `github.com/ofzhur/ump/pkg/provider` lists and controls the servers of
  provider accounts (most of this page);
- `github.com/ofzhur/ump/pkg/profile` reads, checks and resolves the
  [OS profiles](profiles.md), and fetches the profiles a storage
  publishes ([profiles](#profiles)).

Both are the code the CLI runs, not a copy: their names are aliases of
ump's own, so a provider or a profile check fixed for the CLI is fixed
for the library.

```go
import (
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
	_ "github.com/ofzhur/ump/pkg/provider/all" // registers the provider types
)
```

## What it offers

- **The machine model:** `Machine` (provider, account, ID, name, kind,
  architecture, addresses, location, product, status, labels, price),
  `Kind`, `Price`, and `Bytes` and `DecimalBytes`, sizes in bytes that
  print human-readable, 1024-based and 1000-based.
- **The provider types and the registry:** `Types`, `TypeNames`,
  `Lookup` and `Build`. A `Type` names its kind, its capabilities and
  its settings (`Fields`).
- **The capability interfaces** a provider implements, checked with type
  assertions: `Inventory`, `Describer`, `Renamer`, `ReverseDNS`,
  `Power`, `Rescue` and `HardwareReporter` (see
  [below](#capabilities)), and the optional `KeyRemover`, `Preflight`
  and `KeylessRescue` ([optional interfaces](#optional-interfaces)).
- **Rescue host keys:** `RescueInfo.HostKeyFingerprints`,
  `CheckHostKey`, `HostKeyCallback` and `HostKeyAlgorithms`, which check
  the host key of a rescue system against the fingerprints its provider
  reported ([host keys](#host-keys)).
- **Reverse DNS names:** `PTRName`, the check of a name that `ump
  server rdns set` makes ([reverse DNS](#reverse-dns)).
- **Errors:** `APIError`, `IsNotFound`, `ErrHardwareUnknown`,
  `AcceptedError`, `ErrActionAccepted`, `ErrNoHostKeys`,
  `ErrHostKeyMismatch`, `FieldError` and `UnknownTypeError` (see
  [errors](#errors)).
- **Profiles** (`pkg/profile`): `Profile` with `Parse`, the named
  entries with `ParseLayouts`, `ParseFirewalls`, `ParseNetworks`,
  `ParseUsers` and `ParseUserdata`, the installer's `Spec` that
  `Profile.Resolve` makes with a `KeyResolver`, and `Storage`, which
  fetches the catalogue of published profiles, the named entries and a
  profile from a storage ([profiles](#profiles)).

What the CLI does around the providers and the profiles is not in the
library: the configuration file and its secret references, the home and
its state, the listing cache, the profiles directory
(`~/.config/ump/profiles/`), the private addresses ump gives out, the
rescue image and the installation. The library reads no file, no home
and no environment.

## Building a provider

A provider is one account of a provider type, built from the type's
settings with `Build`:

```go
p, err := provider.Build("hetzner-cloud", "main", map[string]string{
	"token": token,
}, provider.Options{})
```

The settings are those of the type's `Fields`, by `Key`, with the
secrets resolved: the token itself, not a reference to a file or a
command as in ump's configuration. `Build` checks them as `ump config
isp add` does: a required setting missing, a value outside a field's
`Choices` and a key the type does not know are each a `*FieldError`; a
type that is not registered is an `*UnknownTypeError`. The settings of
the two Hetzner types:

| Type | Settings |
|---|---|
| `hetzner-cloud` | `token`: a project's API token |
| `hetzner-robot` | `login` (`#ws+...`) and `password`: the Robot web service user |

`ump config isp types` prints every type's settings, and
`Type.Fields` carries the same with their labels and help. The API
types other than `ovh` also have a hidden setting `url`, the API's base
URL, which an account leaves out; tests point it at a fake of the API,
and a proxy can stand in for the provider there. `ovh` has no `url`:
its `endpoint` takes a URL as well as `ovh-eu`, `ovh-ca` or `ovh-us`.

`Options` hand the provider its dependencies:

- `HTTPClient` sends every request; nil is a client with a timeout of
  a minute. Either way a request whose TLS handshake fails is sent
  again.
- `Logf`, when set, receives a line per request: the method, the URL,
  the answer's status and the time it took. Authorization headers are
  never logged.
- `Manual` and `PXE` are for the types `manual` and `pxe`, which list
  what ump's home holds rather than an API; a program without a home
  leaves those two types out.

A `Provider` stands for one account and is meant to be kept: build one
per account and use it for every call. Some keep what they fetched
(the Robot provider its last listing, the account's reverse DNS
entries for ten minutes and the product catalog for six hours), which
saves requests against APIs that count them.
The providers of the two Hetzner types may be used from several
goroutines at once.

## Capabilities

`Capabilities` names what a provider can do, for display; a program
checks for a capability with a type assertion on its interface:

```go
inv, ok := p.(provider.Inventory)
if !ok {
	return fmt.Errorf("%s cannot list servers", p.Type())
}
machines, err := inv.List(ctx)
```

| Capability | Interface | Methods |
|---|---|---|
| `inventory` | `Inventory` | `List`: the account's machines |
| `describe` | `Describer` | `Describe`: the machine and the provider's facts about it, in named sections |
| `rename` | `Renamer` | `Rename`: the name the machine has at the provider |
| `rdns` | `ReverseDNS` | `PTRs`, `SetPTR`: the reverse DNS entries of the machine's addresses |
| `power` | `Power` | `PowerState`, `Reboot` (`RebootSoft`, `RebootHard`, `RebootPowerCycle`), `PowerOn`, `PowerOff` |
| `rescue` | `Rescue` | `RescueEnabled`, `EnableRescue` (arms the provider's rescue system for the next boot; the caller reboots), `DisableRescue` |
| `hardware` | `HardwareReporter` | `Hardware`: what the provider says about the machine's hardware |

The capabilities of each type are in [provider
accounts](providers.md#provider-types), and what each does per provider
in [ISPs](isps.md). A listing can also be `Partial` (it left out kinds
of machines the credentials may not list: `Skipped` names them) and a
provider a `Warner` (`Warnings` says what its last listing lacked).

The methods take the `Machine` as `List` returned it; they need its
`ID`, and some read more of it (an address to check, the product). The
methods that change something (`Rename`, `SetPTR`, `Reboot`, `PowerOn`,
`PowerOff`, `EnableRescue`, `DisableRescue`, `RemoveKey`) act at once:
the library asks no questions, so a program that needs a confirmation
asks for it before the call.

### Optional interfaces

Some providers implement more, without a capability of its own; a type
assertion finds it as well:

| Interface | Method | Implemented by |
|---|---|---|
| `KeyRemover` | `RemoveKey`: removes a key `EnableRescue` registered at the account ([keys at the provider](#keys-at-the-provider)) | `hetzner-robot`, `hetzner-cloud` |
| `Preflight` | `Preflight`: a warning per setting at the provider that stands in the way of a rescue system or an installation, none when nothing does | `hetzner-robot` (its firewall lets no DNS answers in, so downloads in the rescue system fail), `pxe` |
| `KeylessRescue` | `RescueTakesNoKey`: the machine's rescue system takes no SSH key, its password goes by mail, so say so before `EnableRescue` | `ovh` (a VPS) |

### Actions the provider accepted

Some providers run an action in the background and ump follows it to
the end: `hetzner-cloud` sends the action (`POST
/servers/{id}/actions/reboot`) and asks how it goes (`GET
/servers/actions/{id}`) until it is done, `digitalocean` the same. When
the provider accepted the action but asking how it goes failed (the
rate limit, a network error, the context's end), the action may still
run or may have done its work. Such an error is an `*AcceptedError`,
not the `*APIError` of the failed request:

```go
err := pw.Reboot(ctx, m, provider.RebootHard)
var apiErr *provider.APIError
switch {
case errors.Is(err, provider.ErrActionAccepted):
	// the reboot went out: do not send it again, look at the machine
case errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests:
	// refused for the rate limit: nothing happened, try again later
case err != nil:
	return err
}
```

An `*AcceptedError` holds the `Action` the provider accepted, the
`Step` that failed after (empty: waiting for the action to finish) and
that failure in `Err`. It does not unwrap to `Err`, so `errors.As` finds
no `*APIError` in it: a program that sends a request again after a rate
limit does not reboot a machine twice. Only the context's end stays
visible: when it cut the waiting short, `errors.Is` finds
`context.Canceled` or `context.DeadlineExceeded` as well. The error
reads `hetzner-cloud: action reboot was accepted, but waiting for it to
finish failed: rate limit exceeded (rate_limit_exceeded, HTTP 429)`.

A call of several steps is accepted once its first action went
through: `hetzner-cloud`'s power cycle is a `poweroff` and a `poweron`,
and when the `poweron` fails the server is off. `hetzner-robot` runs a
reset when it answers the request (`POST /reset/{number}` has nothing
to follow), so an error of a reboot, a start or a stop there is a
refusal and nothing was done; only its power cycle, a long press of the
power button, a wait until the server is off and a short press, fails
with an `*AcceptedError` after the long press. `Rename` is a single
request on both Hetzner types. A request that got no answer at all (an
`*APIError` with `Status` 0) leaves open whether the provider took it,
on every type. `EnableRescue` on `hetzner-cloud` returns the rescue
system's password only when the action finished: after an
`*AcceptedError` the rescue system may be armed with a password the
caller did not get.

## Rescue systems

`Rescue.EnableRescue` arms the provider's rescue system for the next
boot, and the caller reboots the machine (`Power.Reboot`) unless
`RescueInfo.Reboots` says the provider does. `RescueInfo` says how to
log in: `Address`, `User` and, where the provider issues one,
`Password`. Hetzner Robot issues a password only when it is given no
keys; Hetzner Cloud always does. `DisableRescue` disarms the rescue
system again.

### Host keys

A provider's rescue system makes new SSH host keys at every boot, so a
program cannot know them from an earlier login. Some providers report
them when they arm the rescue system:

- **`hetzner-robot`** reports each host key with Robot's name for its
  type (`RSA`, `ECDSA`, `ED25519`, `DSA`), its size in bits and its
  fingerprint. Robot's documentation gives the fingerprint as MD5 in
  colon-hex form, the form Robot identifies registered keys by
  (`c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce`). ump reads a
  `SHA256:` fingerprint as well, should Robot send one.
- **`hetzner-cloud`** reports none, and neither do the other types'
  rescue systems at the provider. A login there cannot check the host
  key: trusting the first key that answers is the caller's choice, and
  a password sent then goes to whoever answers. UMP's rescue system on
  a `pxe` machine reports its host keys itself when it reports in to
  the PXE server, not in `RescueInfo`
  ([PXE serving](pxe.md#how-a-machine-boots)).

`RescueInfo.HostKeys` holds them as text for a person to compare,
Robot's type name and the fingerprint (`ED25519 c1:e4:08:...`).
`RescueInfo.HostKeyFingerprints` holds them read, a
`HostKeyFingerprint` each: `Type`, the key's SSH type (`ssh-ed25519`,
`ssh-rsa`, `ecdsa-sha2-nistp256`; empty when the provider's name for it
is not known), `Bits`, `Fingerprint`, and `Hash`, `md5` or `sha256`
(empty when the fingerprint is in no form ump reads, and then it matches
no key). In JSON:

```json
{"type":"ssh-ed25519","bits":256,"fingerprint":"c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce","hash":"md5"}
```

`HostKeyCallback` makes the host key check of
`golang.org/x/crypto/ssh` from them. `HostKeyAlgorithms` asks the server
for a key of a type the provider reported: a server with keys of several
types shows one of its choice, and x/crypto/ssh asks for ECDSA before
Ed25519.

```go
info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: keys})
// reboot, wait until the old system no longer answers
cfg := &ssh.ClientConfig{
	User:              info.User,
	Auth:              []ssh.AuthMethod{ssh.PublicKeys(signer)},
	HostKeyCallback:   provider.HostKeyCallback(info.HostKeyFingerprints),
	HostKeyAlgorithms: provider.HostKeyAlgorithms(info.HostKeyFingerprints),
}
client, err := ssh.Dial("tcp", net.JoinHostPort(info.Address, "22"), cfg)
```

The callback accepts a key when its fingerprint, made with the same
hash, is one of those reported; the fingerprint covers the key's type
too. Any other key is refused with an error that matches
`ErrHostKeyMismatch` and names the key the server showed (its type and
its SHA256 and MD5 fingerprints). When the provider reported none, every
key is refused with `ErrNoHostKeys`. Both are wrapped, also in the
handshake error of x/crypto/ssh: test with `errors.Is`. `CheckHostKey`
makes the same check for one key, `HostKeyFingerprint.Matches` for one
fingerprint. `ParseFingerprint` reads a fingerprint in either form
(`SHA256:` and base64; MD5 in colon-hex, with or without `MD5:`) and
writes it as `ssh.FingerprintSHA256` and `ssh.FingerprintLegacyMD5` do.

### Keys at the provider

`EnableRescue` puts `RescueOptions.Keys` into the rescue system.
`hetzner-robot` and `hetzner-cloud` take only keys registered at the
account, so a key they do not have yet is registered first, under its
`Name`: in Robot's key management, or as an SSH key of the Cloud
project (with part of the fingerprint added when the name is taken).
It stays there. A `PublicKey` holds `Data`, the `authorized_keys` line,
and `Fingerprint`, its MD5 fingerprint in colon-hex form
(`ssh.FingerprintLegacyMD5`). Both types find a key by `Fingerprint`,
else by the fingerprint of `Data`, in `EnableRescue` and in
`RemoveKey` alike; a key with neither, or with a fingerprint in another
form, is refused before a request is sent for it.

`RescueInfo.RegisteredKeys` names the keys this `EnableRescue`
registered, by their MD5 fingerprints. A key the account had already is
not among them: `EnableRescue` uses it rather than registering it
twice, whoever registered it. When `EnableRescue` fails after it
registered keys (Robot refuses to arm the rescue system, a rate limit),
it returns a `RescueInfo` with only `RegisteredKeys` set, together with
the error, so a program that keeps track of them does not lose one.

`KeyRemover.RemoveKey` removes such a key again:

```go
if kr, ok := p.(provider.KeyRemover); ok {
	for _, fp := range info.RegisteredKeys {
		err = errors.Join(err, kr.RemoveKey(ctx, provider.PublicKey{Fingerprint: fp}))
	}
}
```

- **`hetzner-robot`:** `DELETE /key/{fingerprint}`, one request.
- **`hetzner-cloud`:** `GET /ssh_keys?fingerprint=`, then `DELETE
  /ssh_keys/{id}`. A token with read permission only is refused.

`RemoveKey` removes the account's key with the fingerprint whoever
registered it, so pass only keys that `RegisteredKeys` named, not one
that people use too. A key the account does not have is not an error.
Remove a key only when no rescue system armed with it is still to
boot: whether one armed before keeps the key is up to the provider.
ump's CLI removes no key ([keys](keys.md#keys-in-rescue-systems)).

## Reverse DNS

`ReverseDNS.PTRs` lists the PTR entries of a machine's public
addresses, the primary IPv4 first. `SetPTR` sets the entry of one
address; an empty name removes it, and Hetzner Cloud then shows its
default again.

- **`hetzner-cloud`** reads the server (`GET /servers/{id}`) at every
  call.
- **`hetzner-robot`** reads the account's whole list (`GET /rdns`) and
  keeps it for ten minutes: a provider that is kept sees an entry
  changed elsewhere (Robot's web interface, another program) within ten
  minutes, and while Robot answers it asks for the list at most once in
  ten minutes. After `SetPTR` the list is dropped and the next call
  reads it again; a read that started before `SetPTR` was done is not
  kept, as it may not have the change. When a read fails (a rate limit,
  an outage, no answer within two minutes), Robot is not asked again
  for a minute: the calls meanwhile get the list read before, or the
  failure when there is none. Calls at the same time share one read,
  and each waits for it only as long as its own context lets it: a call
  that gives up gets an error that wraps its context's and leaves the
  read to the others. The provider's other calls do not wait for a
  read.

`SetPTR` sends the name as it is given. `PTRName` checks a name as `ump
server rdns set` does and returns it as `SetPTR` takes it: one dot at
the end is dropped (`web-01.example.net.`), and what is left must be a
host name, labels of lower-case letters, digits and hyphens with dots
between them, each 1 to 63 characters that neither start nor end with
a hyphen, at most 253 characters in all. Upper-case letters are refused,
not lowered. The empty name is refused as well: to remove an entry, pass
`""` to `SetPTR` itself.

```go
name, err := provider.PTRName(input)
if err != nil {
	return err // invalid name "Web_01": use lower-case letters, digits and hyphens, with dots between labels
}
err = rd.SetPTR(ctx, m, netip.MustParseAddr(m.IPv4), name)
```

## Hardware

`HardwareReporter.Hardware` says what hardware a machine has as its
provider states it, without logging in to the machine:

```go
if hr, ok := p.(provider.HardwareReporter); ok {
	hw, err := hr.Hardware(ctx, m)
	switch {
	case errors.Is(err, provider.ErrHardwareUnknown):
		// the provider does not say
	case err != nil:
		return err
	default:
		fmt.Println(hw.CPU.Model, hw.CPU.Cores, hw.Memory, hw.Disks)
	}
}
```

A `Hardware` holds `Source` (where the facts come from: `api` or
`catalog`), `Arch` (`amd64`, `arm64`), `CPU` (`Model`, `Cores`,
`Threads`, and `Type`, `shared` or `dedicated`, for a cloud server's
vCPUs), `Memory`, `Disks` (one per disk, each with `Size` and `Type`,
`nvme`, `ssd` or `hdd`) and `Description`, the provider's own text the
facts were read from. A fact the provider does not state is left empty.
In JSON:

```json
{"source":"catalog","arch":"amd64","cpu":{"model":"AMD Ryzen 5 3600","cores":6},
 "memory":68719476736,"disks":[{"size":512000000000,"type":"nvme"},{"size":512000000000,"type":"nvme"}],
 "description":["AMD Ryzen 5 3600 Hexa-Core","64 GB DDR4 RAM","2 x 512 GB NVMe SSD"]}
```

Sizes are bytes, converted from the provider's figures by the rule
each is sold by:

- **Memory is 1024-based.** Providers quote RAM in GB that are GiB:
  `64 GB DDR4 RAM` is 64 × 2^30 bytes, a cloud server type's 4 GB are
  4 × 2^30.
- **Disk sizes are 1000-based**, as drives are sold: `512 GB NVMe SSD`
  is 512 × 10^9 bytes, `3.84 TB` is 3.84 × 10^12, a cloud server's
  40 GB disk is 40 × 10^9. A size is the quoted capacity, not a
  measurement; the block device the system sees can be a little
  larger.

`Bytes` prints in 1024-based units, which suits memory (`64 GB`); a
`Disk` prints as it is sold (`512 GB nvme`).

The sections of `Describe` follow the same rule for `hetzner-cloud`:
its disks (`primary_disk` in Server, `disk` in Type) are
`DecimalBytes`, 40 × 10^9 bytes for a 40 GB disk as in `Hardware`,
which print 1000-based (`40 GB`) and are a plain number in JSON; its
memory is `Bytes`. The other types' sections still give their API's
disk sizes 1024-based, as `Bytes`.

Per provider:

- **`hetzner-cloud`** reads the server (`GET /servers/{id}`, a request
  per call): the server type's vCPUs and their type, its memory and
  architecture, and the server's local disk, an NVMe SSD, at the size of
  its primary disk (which stays as it was when the server was rescaled
  without its disk). Hetzner names no CPU model. `Source` is `api`.
- **`hetzner-robot`** reads Robot's product catalog (`GET
  /order/server/product`), the description of the server's product, a
  line per component (`AMD Ryzen 5 3600 Hexa-Core`, `64 GB DDR4 RAM`,
  `2 x 512 GB NVMe SSD`). Robot allows 200 requests an hour, so a
  provider asks for the catalog at most once in six hours, and keeps a
  refusal of it (HTTP 401, 403, 404) as long. Another failure (the
  rate limit, a server error, no answer within two minutes) is kept
  for a minute, and meanwhile the catalog fetched before, if there is
  one, still serves. Callers at the same time share one request, and
  each waits for it only as long as its own context lets it: a caller
  that gives up gets an error that wraps its context's and leaves the
  request to the others. The product is the machine's `Product` as the
  listing has it, else the server's own record, and it is found in the
  catalog by ID or by name, ignoring case, spaces and hyphens.
  The CPU line gives the model (without ® and ™) and the cores, in words
  (`Hexa-Core`) or figures (`14-Core`, `16 Cores`); threads only where
  the line states them. A drive line gives a disk per drive. The
  architecture is `arm64` for the RX line (Ampere), else `amd64`. Lines
  that are none of these (a graphics card, a port) are in `Description`
  only. `Source` is `catalog`. The catalog describes the product as it
  is sold: a drive added to a server later is not in it. A server bought
  at the server auction, and a product no longer sold, are not in the
  catalog: their hardware is unknown, as is a product whose description
  names no CPU, memory or disk. `ump server show` prints the
  same facts in its section Hardware.

The other types do not report hardware yet.

## Profiles

`pkg/profile` is ump's [OS profiles](profiles.md), the YAML that says
what a server becomes when ump installs it, as a library: a program
reads profiles and the files of named entries they refer to, checks
them, and resolves a profile into the specification the installer
takes, without ump's configuration, home or profiles directory. It
also fetches the profiles a storage publishes, with their catalogue.

### Reading and resolving

```go
p, err := profile.Parse(data)                   // a profile, NAME.yaml
layouts, err := profile.ParseLayouts(data)      // layouts.yaml
firewalls, err := profile.ParseFirewalls(data)  // firewalls.yaml
networks, err := profile.ParseNetworks(data)    // networks.yaml
users, err := profile.ParseUsers(data)          // users.yaml
userdata, err := profile.ParseUserdata(data)    // userdata.yaml

spec, err := p.Resolve(layouts, firewalls, users, userdata, keys)
```

The files are read as the CLI reads them: a field that is not known is
an error, as in a profile file. `Profile.Resolve` checks the profile
(`Validate`), takes its layout and its firewall (inline, or by name
from the named entries), resolves its users and its userdata, checks
the userdata's type against the OS's `Family` (`nix` for `nixos`,
`bash` for the others) and a ZFS layout against FreeBSD, and turns each
user's key references into key lines. It returns a `Spec`, or the error
the CLI shows (`profile web: layout "nvme" is not in layouts.yaml`, with
the names it knows). `Profile.ResolvePrivate` gives the private
networks the profile names, looked up in the networks. `Profile.Set`
applies overrides to a copy, as `--set` of `ump server reinstall` does
(`p.Set([]string{"kernel.ipv6=true", "disks=lvm-raid1"})`), and checks
the result as a profile again.

**Keys.** A user's keys are references, and the caller says what each
means: `Resolve` hands every reference to the `KeyResolver` (`ump`,
`local`, `agent`, a named key, a file, a key line) and takes the lines
it returns, each an `authorized_keys` line (`IsKeyLine`). The published
user `ump` has the references `ump`, UMP's own key in the CLI, and
`local`, the public keys next to your `~/.ssh/id_*`: a program returns
its own key for `ump` and nothing for `local`. A user whose references
give no key at all is an error.

**What the caller fills in.** The `Spec` holds the profile's part; the
machine's part is the caller's, as `ump server reinstall` fills it in:

- `Hostname`, the new system's host name, and `Storage`, the storage
  URL the installer fetches the OS image from.
- `Disks`, the disks the installer may use (device paths); empty is
  every local disk, NVMe first.
- `Network.PrivateNetworks`, a `PrivateSpec` per private network the
  profile names (the network, its CIDR and the server's address in
  it), and `Network.Private`, the first of them, for installers from
  before several networks. The CLI gives the addresses out of ump's
  state. `Resolve` does not read the profile's private networks: a
  program that gives out no addresses leaves both fields empty, and the
  server gets no private network. `ResolvePrivate` says which networks
  the profile names (the published profiles name `default`).
- `Network.Uplink`, where the program knows the uplink: an
  `UplinkSpec` with the interface's MAC, its IPv4 and IPv6 as an
  `UplinkAddress` each (`UplinkStatic` with the address and gateway,
  `UplinkDHCP`, `UplinkAuto`, `UplinkNone`) and the resolvers;
  `Spec.ValidateUplink` checks it. Without one the installer
  configures the uplink as the rescue system has it.

`Spec.JSON` renders what the installer reads (`install.sh --spec`), and
`Spec.Admin` names the user ump logs in as afterwards.

### Published profiles

`Storage` fetches the published profiles from a storage, the base URL
ump fetches everything below ([`storage`](configuration.md#storage) in
ump's configuration; `DefaultStorage` is the project's,
`https://ump.zhurko.de/dl`), with the caller's `*http.Client` (nil is a
client with a timeout of 30 seconds) and context:

```go
st := profile.Storage{URL: profile.DefaultStorage, Client: client}
cat, err := st.Catalogue(ctx)               // profiles/index.json
sets, err := st.Sets(ctx)                   // the five files of named entries
p, err := st.Profile(ctx, "ubuntu-26.04")   // profiles/ubuntu-26.04.yaml
spec, err := sets.Resolve(p, keys)
```

- **`Catalogue`** reads the storage's [index](profiles.md#the-index-on-the-storage),
  `profiles/index.json`: a `Catalogue` whose `Profiles` are a
  `Published` each, with `Name`, `OS`, `Family` (`image`, `nixos` or
  `freebsd`), `Archs` (`amd64`, `arm64`: the architectures UMP builds
  the OS for; the index is uploaded as it is in the repository, so a
  storage of your own may hold fewer, and `os/<os>/<arch>/manifest.json`
  is what a storage has) and `Description`, and whose `Sets` are the
  files of named entries. A storage without an index (HTTP 404, or 403
  as an S3 bucket answers for a file it does not have when it may not
  be listed) gives `Builtin()` instead, with `Builtin` set: the
  catalogue this ump was built with, the published profiles the CLI
  knows, with what ump's source says of each. That storage's own files may differ; `Profile`
  fetches what it has. Any other failure is an error, and so is an
  answer that is no index (a bot challenge's web page, a JSON object
  without the list `profiles`, a name that is no profile name).
- **`Sets`** reads `layouts.yaml`, `firewalls.yaml`, `networks.yaml`,
  `users.yaml` and `userdata.yaml` into a `Sets`. They are read, not
  checked: `Sets.Resolve` and `Sets.ResolvePrivate` resolve a profile
  with them and check the entries it names. A file that is missing is
  an error.
- **`Profile`** reads `profiles/NAME.yaml` as `Parse` does; a profile
  without a name of its own gets `NAME`. A name that is no profile name
  (`IsProfileName`: lower-case letters, digits, `.`, `_` and `-`,
  starting with a letter or a digit, and not `layouts`, `firewalls`,
  `networks`, `users` or `userdata`) is refused before any request.

Every call fetches again: the library keeps nothing, in memory or on
disk, so a program that wants a cache keeps its own. An answer larger
than `MaxFileSize` (1 MiB) is an error that wraps `ErrTooLarge`, not
cut short, and a file the storage does not have (HTTP 404) one that
wraps `ErrNotFound`; errors name the URL of the file. The storage is
read only: what a profile installs comes from the same storage later,
when the installer runs.

The storage URL is http or https without a user, a password, a query
or a fragment. A URL with a user or password is refused before any
request, and the error does not repeat it, so that no error carries
the password. A storage that asks for credentials gets them from the
client: a `Transport` that sets the `Authorization` header on a clone
of each request (with `SetBasicAuth`, or a token).

## Errors

- **`*APIError`** is a provider API's refusal or failure: `Provider`,
  the HTTP `Status` (0 when no answer came), the provider's `Code` and
  a `Message`. `IsNotFound` reports whether it is the API's 404, the
  answer that the provider has no such thing: asked for a machine by its
  ID, the machine is gone.
- **`*AcceptedError`** comes from a call whose action the provider
  accepted when what came after failed: waiting for the action, or a
  later step of the call. It matches **`ErrActionAccepted`** with
  `errors.Is` and does not unwrap to the failure, which is in its `Err`.
  See [actions the provider accepted](#actions-the-provider-accepted).
- **`ErrHardwareUnknown`** comes from `Hardware` when the provider does
  not say what hardware the machine has. The error returned wraps it
  with the reason (the catalog does not list the product or names no
  hardware for it, Robot refused the catalog), so test for it with
  `errors.Is`, not with `==`.
- **`ErrNoHostKeys`** and **`ErrHostKeyMismatch`** come from
  `CheckHostKey` and the callback of `HostKeyCallback`: the provider
  reported no host keys, or the server's key is none of those it
  reported. They are wrapped; test with `errors.Is`. See [host
  keys](#host-keys).
- **`*FieldError`** and **`*UnknownTypeError`** come from `Build`.
- **`ErrNotFound`** and **`ErrTooLarge`** (`pkg/profile`) come from
  `Storage`: the storage has no such file, or its answer is larger
  than `MaxFileSize`. They are wrapped; test with `errors.Is`. See
  [published profiles](#published-profiles).
- A machine whose `ID` the provider cannot read (not a number where the
  provider numbers its servers) is refused before any request, with a
  plain error.

## Stability

The library is versioned with ump: the module's release tags are its
versions, and there is no separate promise for it. ump is not at 1.0
yet, so a release can change these names, and the profile format with
them; its release notes say how. Pin a version in `go.mod` and update
deliberately. What `pkg/provider` and `pkg/profile` do not export is not
part of the library, even where ump's own packages have it.
