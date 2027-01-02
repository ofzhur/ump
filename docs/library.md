<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# The Go library

ump's provider layer, its profiles, its installation and its look at a
server's disks are a Go library as well, for programs other than the
CLI, such as an inventory service or a Kubernetes controller:

- `github.com/ofzhur/ump/pkg/provider` lists and controls the servers of
  provider accounts (most of this page);
- `github.com/ofzhur/ump/pkg/profile` reads, checks and resolves the
  [OS profiles](profiles.md), and fetches the profiles a storage
  publishes ([profiles](#profiles));
- `github.com/ofzhur/ump/pkg/install` installs a server as `ump server
  reinstall` does, in steps a program records and resumes ([the
  installation](#the-installation));
- `github.com/ofzhur/ump/pkg/disks` says what is on a server's disks, as
  `ump server disks` does, without writing to them ([what is on the
  disks](#what-is-on-the-disks)), and keeps what a person decided may be
  lost there ([a decision about the disks](#a-decision-about-the-disks)).

The first two are the code the CLI runs, not a copy: their names are
aliases of ump's own, so a provider or a profile check fixed for the CLI
is fixed for the library. The CLI uses `pkg/disks` itself. The
installation shares with the CLI the commands it runs on the server and
what their outcomes mean; it talks to the server over SSH itself, where
the CLI runs OpenSSH.

```go
import (
	"github.com/ofzhur/ump/pkg/install"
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
  [below](#capabilities)), and the optional `KeyRegistrar`,
  `KeyRemover`, `Preflight`, `KeylessRescue`, `DiskBooter`,
  `RescueHostKeyReporter`, `RescueRebooter` and `DiskRescue` ([optional
  interfaces](#optional-interfaces)).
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
- **The installation** (`pkg/install`): the steps from the provider's
  rescue system to the new system answering (`EnterProviderRescue`,
  `LoadImage`, `WaitImage`, `CheckDisks` (with a decision about the
  disks), `RunInstaller`, `BootFromDisks`, `Reboot`, `Verify`), a
  `Checkpoint` to record and resume from, the progress, and the SSH
  transport they use (`Dial`) ([the
  installation](#the-installation)); the provider's rescue system
  without an installation (`StartRescue`, `EnterRescue`, `RescueTarget`,
  `LeaveRescue`: [on its own](#the-providers-rescue-system-on-its-own));
  the question what a system runs from (`AskRoot`: [is it the rescue
  system](#is-it-the-rescue-system));
  a wipe of every disk from there (`Wipe`: [wiping
  disks](#wiping-disks)); an erase of the disks that the program names,
  which are read back (`Erase`, `StopErase`: [erasing
  disks](#erasing-disks)); a machine configuration for
  [Talos](#talos) (`MachineConfig`, `ReadMachineConfig`,
  `AcceptUnconfirmed`); and fakes of a server and its provider for a
  program's tests (`pkg/install/installtest`: [testing a
  program](#testing-a-program)).
- **What is on the disks** (`pkg/disks`): the script that looks
  (`Command`, `Script`), `Parse`, which reads its answer into a
  `Survey`, and what a survey says: `Word`, `Sentence`, `DiskSentence`,
  `Shape`, `Hash` and `SameDisk`. `install.Survey` runs it on a
  connection of `Dial` ([what is on the disks](#what-is-on-the-disks)).
- **A decision about the disks** (`pkg/disks`): `Decide` makes one of a
  survey, `Check` compares it with another look, and an installation
  with it (`Installation.Disks`) writes only while nothing would be lost
  but what it lists ([a decision about the
  disks](#a-decision-about-the-disks)). One of its ways replaces the old
  system alone and [keeps the data](#keeping-the-data).

What the CLI does around the providers, the profiles and the
installation is not in the library: the configuration file and its
secret references, the home and its state, the listing cache, the
profiles directory (`~/.config/ump/profiles/`), the private addresses
ump gives out, its locks, `~/.ssh/known_hosts`, its questions and the
provisioning with Ansible. The library reads no file, no home and no
environment.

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
`PowerOff`, `EnableRescue`, `DisableRescue`, `RegisterKey`, `RemoveKey`)
act at once: the library asks no questions, so a program that needs a
confirmation asks for it before the call.

### Optional interfaces

Some providers implement more, without a capability of its own; a type
assertion finds it as well:

| Interface | Method | Implemented by |
|---|---|---|
| `KeyRegistrar` | `RegisterKey`: registers a key at the account, to be chosen for new servers, without a rescue system ([keys at the provider](#keys-at-the-provider)) | `hetzner-robot`, `hetzner-cloud` |
| `KeyRemover` | `RemoveKey`: removes a key `EnableRescue` registered at the account ([keys at the provider](#keys-at-the-provider)) | `hetzner-robot`, `hetzner-cloud` |
| `Preflight` | `Preflight`: a warning per setting at the provider that stands in the way of a rescue system or an installation, none when nothing does | `hetzner-robot` (its firewall lets no DNS answers in, so downloads in the rescue system fail), `pxe` |
| `KeylessRescue` | `RescueTakesNoKey`: the machine's rescue system takes no SSH key, its password goes by mail, so say so before `EnableRescue` | `ovh` (a VPS) |
| `DiskBooter` | `BootFromDisk`: the provider boots the machine with its own kernel unless told otherwise; this switches it to its disks, which takes a reboot through the provider (`Power.Reboot`), not one from inside the machine | `linode` |
| `RescueHostKeyReporter` | `ReportsRescueHostKeys`: the provider reports the host keys of the machine's rescue system when it arms it (`RescueInfo.HostKeyFingerprints`), so a program knows before the arm whether it will have them to check against | `hetzner-robot` |
| `RescueRebooter` | `RescueReboots`: the provider reboots the machine into its rescue system as it arms it (`RescueInfo.Reboots`), so a program that has to shut the running system down does so before the arm | `ovh` (Public Cloud instances), `linode` |
| `DiskRescue` | `InDiskRescue`: the machine runs now a rescue system that runs from a disk of its own, and its own system has ended. From inside such a system looks like the machine's own ([is it the rescue system](#is-it-the-rescue-system)) | `ovh` (Public Cloud instances) |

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
else by the fingerprint of `Data`, in `EnableRescue`, in `RegisterKey`
and in `RemoveKey` alike; a key with neither, or with a fingerprint in
another form, is refused before a request is sent for it.

`RescueInfo.RegisteredKeys` names the keys this `EnableRescue`
registered, by their MD5 fingerprints. A key the account had already is
not among them: `EnableRescue` uses it rather than registering it
twice, whoever registered it. When `EnableRescue` fails after it
registered keys (Robot refuses to arm the rescue system, a rate limit),
it returns a `RescueInfo` with only `RegisteredKeys` set, together with
the error, so a program that keeps track of them does not lose one.

`KeyRegistrar.RegisterKey` registers a key in the same way without a
rescue system, so that it can be chosen for the next server that is
ordered or created:

```go
if kr, ok := p.(provider.KeyRegistrar); ok {
	reg, err := kr.RegisterKey(ctx, provider.PublicKey{Name: "ops", Data: line})
	// reg.Name is the key's name at the provider
}
```

`RegisteredKey` is the key as the provider has it: its `Name` there,
its MD5 `Fingerprint`, and `Created`, whether this call registered it. A
key the account has already stays as it is, under the name it has: a
program that wants a key to stay there calls `RegisterKey` again from
time to time.

- **`hetzner-robot`:** `GET /key`, and `POST /key` for a key the account
  does not have. Both count towards Robot's 200 requests an hour.
- **`hetzner-cloud`:** `GET /ssh_keys?fingerprint=`, and `POST /ssh_keys`
  for a key the project does not have, a second time under another name
  when its own is taken.

The error of a request is an `*APIError`. Its `Status` and `Code` tell a
refusal from a failure that goes away:

| `Status` | `Code` | Means |
|---|---|---|
| 429 at Hetzner Cloud, 403 at Robot | `rate_limit_exceeded`, `RATE_LIMIT_EXCEEDED` | the rate limit: nothing was registered, try again later |
| 401 | | wrong credentials |
| 403 | `resource_limit_exceeded` | the Hetzner Cloud project takes no more keys |
| 403 | any other | the credentials may not register a key: a Hetzner Cloud token with read permission only, which still finds a key that is there |
| 409 | `KEY_ALREADY_EXISTS`, `uniqueness_error` | another caller registered the same key at the same moment, and the next call finds it. Hetzner Cloud also answers this when both names are taken, and ump's message speaks of the name in either case |
| another from 400 to 499 | | the provider does not take the key |
| any other | | an outage, no answer (0, also when the context ended), half an answer (a status from 200 to 299) or one without the key in it (0): the key may be registered all the same, and the next call finds it |

`KeyRemover.RemoveKey` removes a registered key again:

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
`bash` for the others), a ZFS layout against FreeBSD and an image layout
(`Layout.IsImage`) against Talos, and turns each user's key references
into key lines. It returns a `Spec`, or the error the CLI shows
(`profile web: layout "nvme" is not in layouts.yaml`, with the names it
knows). A profile for [Talos](profiles.md#talos) has no users, so its
`Spec` has none either, and the `KeyResolver` is not asked.
`Profile.ResolvePrivate` gives the private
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
  the profile names (every published profile but those of Talos names
  `default`).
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
  `Published` each, with `Name`, `OS`, `Family` (`image`, `nixos`,
  `freebsd` or `talos`), `Archs` (`amd64`, `arm64`: the architectures UMP builds
  the OS for; the index is uploaded as it is in the repository, so a
  storage of your own may hold fewer, and `os/<os>/<arch>/manifest.json`
  is what a storage has), `Description` and `Needs`, and whose `Sets` are
  the files of named entries. `Needs` is what each installation must
  bring beside the profile, empty for most: `NeedsMachineConfig`
  (`machine-config`) is the machine configuration of
  [Talos](talos.md). Show a need you do not know as one you cannot meet,
  not as none. A storage without an index (HTTP 404, or 403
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

## The installation

`pkg/install` installs a server as `ump server reinstall` does ([how a
reinstall runs](concepts.md#how-a-reinstall-runs)): the server goes into
the provider's rescue system, from there into UMP's rescue system, the
installer runs there with the specification, and the server reboots
into the new system, which ump checks. It needs no OpenSSH, no
configuration directory, no home and none of ump's state: it talks to
the server over SSH itself ([the transport](#the-ssh-transport)), and
the program gives it everything else.

```go
in := &install.Installation{
	Provider: p,                         // the account's provider
	Machine:  m,                         // as List returned it
	Spec:     spec,                      // resolved (pkg/profile), with Hostname
	Storage:  profile.DefaultStorage,    // what the server fetches from
	Private:  nil,                       // no private network
	Signers:  []ssh.Signer{key},         // the program's key
	Keys:     []provider.PublicKey{ops}, // more keys for the rescue systems
	Progress: func(step install.Step, line string) { log.Printf("%s: %s", step, line) },
	Record:   save,                      // func(ctx, install.Checkpoint) error
}
cp, err := install.Start(in)               // checks; changes nothing
warnings, err := install.Warnings(ctx, in) // show them with the question
// ask: every disk of the server is erased
err = install.Run(ctx, in, &cp)
// cp.System: what came up; cp.HostKeys.System: its host key
```

### What the program does

- **It asks.** The library asks no questions: without a
  [decision](#a-decision-about-the-disks) the installation erases every
  disk of the server, so a program asks for the confirmation (and
  shows `Warnings`, what the provider says stands in the way, such as
  Hetzner Robot's firewall) before `Run`. `Start` changes nothing and
  refuses what this version does not cover, so a program calls it
  before it asks. The library takes no lock either: one installation
  per server at a time is the program's to keep.
- **It records the checkpoint.** A step calls `Record` with the
  `Checkpoint` right before each side effect (the arm of the rescue
  system, the reset, the jump, the installer, the reboot) and when it is
  done; when `Record` fails, the step stops before the side effect. After
  a restart the program reads its record (`ParseCheckpoint`) and calls
  `Run` with it, which resumes at the step it names.
- **It gives the inputs.** `Spec` is the profile resolved with
  `pkg/profile` ([profiles](#profiles)), with the hostname and, where the
  program knows them, the disks and the uplink; the installation sends a
  copy with `Storage` and `Private` (the server's addresses in its
  private networks; none, and it gets none). The hostname must be a host
  name (lower-case letters, digits and hyphens, with dots between
  labels), and each private entry a network name, an IPv4 network and an
  IPv4 address in it: the installer writes them into the new system's
  files line by line, so `Check` refuses anything else. The
  specification's administrator must take one of the `Signers`: the
  program's `KeyResolver` returns the program's key for the reference
  `ump`. [Talos](#talos) has no users, and takes a machine configuration
  (`MachineConfig`) instead. `RescueImage` is the base URL of UMP's rescue
  image (`Storage` + `/rescue` when empty) and `RescueVersion` pins its version
  (`<RescueImage>/v/<version>`, and another version is refused). Both
  URLs are http or https without a user, a password, a query or a
  fragment (not even a bare `?` or `#`), and an error about one shows
  its scheme, host and path at most, never a credential it held.
  `RunningPort` is the SSH port of the system the server runs (22 when
  zero); every system the installation boots answers on 22.
- **The server must reach the storage.** The server fetches the entry
  script, UMP's rescue image, the installer and the OS image from the
  storage itself, not through the program. A server that cannot fetch
  the entry script or the installer fails with `ErrFetch`; one that
  cannot fetch UMP's rescue image fails with `ErrFailed`, whose message
  carries the script's last line. The installer asks for the OS image
  before it writes, and for the files of its own that it needs: one that
  is not there fails with `ErrRefused`, the disks untouched, and only a
  download that breaks after that with `ErrFailed`. The server may be in the provider's rescue system or in
  UMP's then.
- **It cleans up when it gives up.** A program that gives up before the
  installer may have written the disks (`Checkpoint.MayHaveWritten` is
  false) calls `LeaveRescue` with `in.RescueEntry()` on the provider's
  way: it disarms the provider's rescue system where this checkpoint's
  arm may have gone out and the provider says it is still armed (at some
  providers, OVHcloud's dedicated servers, it stays the boot option
  until disarmed), and records the checkpoint at `done`. Then the
  program resets the server through the provider (`Power.Reboot`),
  which brings back the system on its disks, after the jump on the
  direct way as well. `BootFromDisks` takes no checkpoint of an earlier
  step. Once the installer may have written the disks, the program
  finishes the installation instead. After an error that matches
  `ErrLookAtServer` a person looks first. Where the server runs its own
  system again (`ErrOwnSystem`), `LeaveRescue` is enough and no reset is
  due: it runs from its disks already, and a reset would cut it off with its
  file systems mounted. To restart it, do that from inside, or with
  `RebootSoft`, which asks the system (an OVHcloud dedicated server is reset
  hard with every mode).
- **It stops for a person where the library says so.** An error that
  matches `ErrLookAtServer` says that the step cannot go on by itself
  and that running it again would repeat a side effect that may have
  happened (an arm that may have gone out, a server that still runs, or
  runs again, the system it ran before after the reset, or one that was
  shut down for a reset that may not have gone out). A program that
  resumes by itself stops there and asks a person to look at the server;
  once they have, `Restart` starts the step over. The error says to that
  person what happened and what to look at, and to "start over": give them a
  way to do that, which calls `Restart`, or after `LoadImage` takes a new
  checkpoint. After any other error the checkpoint is one `Run` resumes
  from, once the cause is gone.
- **It starts over where UMP's rescue system cannot prove itself.** Two
  ends of `wait-image` come back as long as the system that answered
  runs, and neither a resume nor `Restart` changes that: `ErrNoHostKey`
  (it shows no word, and `RequireProvedImage` is set), and an
  `ErrWaited` that says it shows another word. A system that runs cannot
  get a [word](#host-keys-on-the-way) later. The program gives up as
  above (`LeaveRescue`, then a reset) and begins again with a new
  checkpoint (`Start` or `FromRunningSystem`). Where the entry script of
  a storage of your own passes no word on, publish the current one
  first. `ErrNoHostKey` of `run-installer` ends the same way.
- **It may wait in short calls.** A program that must not wait minutes
  in one call (a controller) sets the `Waits` short, 30 seconds for
  example, and calls the step again on `ErrWaited`, within a bound of
  its own. A call may take [longer than its wait](#the-steps), by half a
  minute or so. A wait that runs out leaves a checkpoint from which calling
  again repeats nothing that went out. Only where the system a step
  waits to be gone still answers at the end of the wait does it record the
  step before (`wait-image` back to `load-image`, `verify` back to
  `reboot`), and the resumes of those steps repeat nothing that took.
  `Waits.Installer` bounds how long one call follows a detached
  installer (zero: to its end). After a short wait, an
  `ErrLookAtServer` of `enter-provider-rescue` that says the old system
  still answers is a verdict only once the program's own bound has
  passed; before that, the program calls again. `Waits.Shutdown` is no
  such wait: leave it at its 5 minutes. A system that is not down by then
  is `ErrRefused` ([keeping the data](#keeping-the-data)). Leave `Waits.Down`
  at its 90 seconds, or make it longer, where the provider starts the server
  itself as its rescue system is disarmed (OVHcloud's instances): `Reboot` has
  a server reset that answers nothing for so long, also one whose new system
  still boots.
- **It picks UMP's rescue system.** Images with the runner
  (`install-run` in the image's `features`) run the installer detached
  from the SSH session, so a program that restarts reattaches to it.
  Images published before it have none: the installer then runs
  attached to the session, as `ump server reinstall` runs it, and a
  connection lost meanwhile cannot be reattached. `DetachedOnly`
  refuses such an image with `ErrNotCovered` before anything is
  written; pin `RescueVersion` to an image that has the runner.
- **It forwards what it wraps.** A program that wraps the provider (to
  bound its requests per account, say) forwards the interfaces the
  installation looks for with type assertions: `Rescue`, `Power`,
  `DiskBooter`, `KeylessRescue`, `Preflight`, `KeyRemover`,
  `RescueHostKeyReporter`, `RescueRebooter` and `DiskRescue`. A wrapper
  that hides one changes the way: without `RescueHostKeyReporter`, `Start`
  asks for a `RescueHostKey` for Hetzner Robot too; without
  `RescueRebooter`, an installation that [keeps the
  data](#keeping-the-data) cuts the running system of an OVHcloud instance
  off, and stops there; without `DiskRescue`, the rescue system of an
  OVHcloud instance is [not taken](#is-it-the-rescue-system).
  `KeyRegistrar` is for the program alone: the installation's arm
  registers the keys.
- **It removes the keys it does not want kept.** The provider's rescue
  system is armed with the public halves of `Signers` first, which the
  installation gets in with (a provider that takes one key, as
  OVHcloud's dedicated servers do, takes the first), then with `Keys`;
  keys the account did not have are registered there, and
  `Checkpoint.Rescue.RegisteredKeys` names them, for `KeyRemover` once
  the installation is over ([keys at the
  provider](#keys-at-the-provider)).

### The steps

Each step is a function that takes the `Installation` and the
`Checkpoint`, does its part and moves the checkpoint to the next step;
`Run` calls them in turn from the checkpoint's step to `StepDone`, and
stops at the first that fails, the checkpoint saying where.

| Step | Function | What it does | Resumed after its record |
|---|---|---|---|
| `enter-provider-rescue` | `EnterProviderRescue` | reads the running system's host key, arms the provider's rescue system with the keys, shuts the running system down where its [data is kept](#keeping-the-data), resets the server through the provider, waits until the old system is gone and the rescue system lets root in, with its host key checked and [no disk under its `/`](#is-it-the-rescue-system) | an arm that may have gone out (the rescue system is armed) is not sent again: the step fails, and `Restart` arms afresh; where a shutdown may have gone out and a system still answers, the step waits for one that took the command, and starts over; a server that an earlier call shut down is looked at again before the reset, and a rescue system that is not armed any more is armed again; a reset that may have gone out is not sent again |
| `load-image` | `LoadImage` | asks the provider's rescue system once more [what its `/` is on](#is-it-the-rescue-system), and runs the entry script there (`kexec-into-rescue.sh`, fetched into a new private directory, through `sudo` for a user other than root): it downloads UMP's rescue image, checks it and the memory, and jumps into it, with a [word](#host-keys-on-the-way) of this run of the script on the new kernel's command line; on the direct way it first asks whether the user is root or has a `sudo` that asks no password, and whether the system is FreeBSD, and refuses before anything is changed when the jump cannot start there | the jump is done once the system is gone (another host key, or no answer for `Waits.Down`); while it lets the step in, the script runs again, with a new word |
| `wait-image` | `WaitImage` | waits until UMP's rescue system lets root in and says its version (`/etc/ump-rescue-version`) and its word, and pins its host key | waits again; when the wait runs out and the system the image was loaded from still answers, the checkpoint goes back to `load-image` |
| `check-disks` | `CheckDisks` | only with a [decision about the disks](#installing-with-a-decision): looks at the disks in UMP's rescue system and compares them with the decision, and with the way `keep` the installer's plan too; writes nothing | looks again |
| `run-installer` | `RunInstaller` | sends the specification and runs the installer, detached from the SSH session where UMP's rescue system has the runner (`ump-install-run`), and follows its log and its exit status; then reads the installer's record of the new system and pins its host key | a detached run is followed where it goes on, its outcome taken where it ended, and started where its start never reached the server; it is started again, with `wrote` set before, where the server has an ended run of another ID instead and no call read this one's log; a run whose log was read and that is gone fails (`ErrFailed`); another run that goes on is refused (`ErrStillRunning`). An attached run is refused while an installer still runs there (`ErrStillRunning`), else the installer runs again, from the start. A run that ended with 0 and whose record was not read yet (`record_unread`) has its record read, and runs no more |
| `boot-from-disks` | `BootFromDisks` | disarms the provider's rescue system where it is still armed, and switches a `DiskBooter` to the disks | runs again |
| `reboot` | `Reboot` | reboots over SSH, or through the provider (`DiskBooter`, or a reboot over SSH that failed or did not end within half a minute, or no answer for `Waits.Down`); a server that shows the host key of the new system or of the old one runs from its disks already, and is not rebooted, but for a `DiskBooter`; [Talos](#talos) is known by its certificate instead | the reboot is done once UMP's rescue system is gone (another host key, or no answer for `Waits.Down`); while it answers, the step reboots again |
| `verify` | `Verify` | waits until the new system lets the administrator in, with the host key the installer recorded pinned, and reads its name, its root device and `/etc/ump/install`; [Talos](#talos) has to show a certificate of its cluster instead | waits again; when the wait runs out and UMP's rescue system still answers, the checkpoint goes back to `reboot` |

`Start` checks the installation and the way through the provider's
rescue system (a rescue system that takes the keys, a reset, and a way
to check the rescue system's host key), and returns the first
checkpoint, at `enter-provider-rescue`; it asks the provider nothing.
`FromRunningSystem` returns one at `load-image` instead, for the direct
way: the server's running system lets the
program in as root, or as a user whose `sudo` asks no password, and the
program knows its host key (of any type: the one it recorded is asked
for by its type); the jump starts there, without the provider's rescue
system, and when it fails only the provider's console brings the server
back. A running system that is FreeBSD, or whose user is not root and
has no such `sudo`, is refused at `load-image` with nothing changed.

The outcomes of the scripts are those of the CLI. The entry script ends
with the jump, or stops before it: with status 3 when the machine has
too little memory for the image (`ErrNoMemory`, nothing changed), and
without a line of its own when the server could not fetch it
(`ErrFetch`, with the last line the server wrote). The installer's
status is 0 when it is done, 2 when it stopped before anything was
written to the disks
(`ErrRefused`: it refused the specification or the machine, or could not
fetch what it needs), 1 (or another after its own lines) when writing
had begun and the installation failed (`ErrFailed`, the disks may be
half-written), and a connection that ended during it is
`ErrConnectionLost`. The status alone is not believed: a storage may
have an older installer, which could end with 2 after the wipe. A 2
after its line `==> writing begins`, `==> keep-data: writing begins` or
`==> wiping the disks` is `ErrFailed`, and so is a 2 of a run after one
that wrote. A detached run goes on when the
connection is lost: the step dials again for `Waits.Down`, and then
returns `ErrConnectionLost`; the next call follows the run. After a
failure the server stays in UMP's rescue system, and the step runs
again once the cause is gone. A wait that runs out is `ErrWaited`,
with what it last saw wrapped. What a system said of itself, or its host key,
goes before a later try that only failed, for as long as that system is there
([is it the rescue system](#is-it-the-rescue-system)). Each try of a wait (a
login and the short command after it) ends within half a minute, or by the
wait's end when that comes first, but has 15 seconds at least: the last try is
to get in over a slow connection as well. So a wait takes longer than its time
by a pause (`Waits.Poll`), those 15 seconds and a last look at the server of 5
at most, and a server that lets the installation in and never answers holds it
no longer than that. (Where the provider says only then that its rescue system
runs from a disk, one more try follows.) The context ends it at once; a server
that breaks the protocol on purpose can take a second or two of that.

### The checkpoint

A `Checkpoint` is plain data, JSON when marshalled, and holds no secret
(no password, no private key):

```json
{"format":1,"server":"hetzner-robot/321","step":"load-image","way":"provider",
 "address":"203.0.113.10","user":"root",
 "image_word":"84e0c0eafaa95a34...",
 "host_keys":{"running":"ssh-ed25519 AAAA...","rescue":"ssh-ed25519 AAAA..."},
 "rescue":{"host_key_fingerprints":[{"type":"ssh-ed25519","bits":256,"fingerprint":"c1:e4:08:...","hash":"md5"}],
           "registered_keys":["c1:e4:08:..."],"was_up":true}}
```

- `format` is `CheckpointFormat` (1), `CheckpointFormatDisks` (2) for
  an installation with a [decision about the
  disks](#installing-with-a-decision) until its installer is done, or
  `CheckpointFormatTalos` (3) for one of [Talos](#talos), at every step.
  The JSON is the same. `server` is the machine's `Ref`: a step refuses the
  checkpoint of another server or another step (`ErrCheckpoint`).
- `step` is the step to run next (`done` at the end; `in-rescue` for an
  entry into the [provider's rescue
  system](#the-providers-rescue-system-on-its-own)), and `started` says
  that its side effect may have happened: the record was made right
  before it. `phase` is where `enter-provider-rescue` stands (`arm`,
  `shutdown`, `reset`, `wait`).
- `way` is `provider` or `direct`; `address` and `user` are where the
  server answers and who logs in there, `image_version` the version of
  UMP's rescue system.
- `image_word` is the SHA-256 (64 lower-case hex digits) of the word the
  entry script was given last. The word itself is in no checkpoint.
- `host_keys` are the host keys pinned on the way, in `authorized_keys`
  form ([host keys on the way](#host-keys-on-the-way)), and
  `image_proved` in it says that the key of UMP's rescue system
  (`image`) is proved.
- `rescue` is what the provider said when it armed its rescue system,
  and `armed` that this checkpoint's arm may have gone out and was not
  seen disarmed (`LeaveRescue` disarms it); `halted` in it that the
  running system took the command to shut down, and `down` that it is
  down, so that the server runs nothing until it is reset; `disk_boot`
  says that the reboot goes through the provider; `system` is what
  `Verify` read: `name`, `root`, `admin` and the `facts` of
  `/etc/ump/install`. Of [Talos](#talos) it has the `name` and the `facts`
  of the installer's record, and `unconfirmed` where nobody could ask it.
- `run` is the installer's run: its `id` (a new one per start),
  `detached`, `offset` (how far its log was read, always at the end of
  a line), `ended`, and `record_unread` (it ended with 0, and its
  record is still to be read: the next call reads it, and runs the
  installer no more).
- `wrote` says that the installer wrote to the disks, or may have. It is
  recorded as soon as the installer's line that writing begins is read,
  also when the run ends in a later call; when a run ended with another
  status than 2; when UMP's rescue system no longer has the run, or has
  another one in its place; and when the connection of an attached run
  broke. It stays, also after `Restart`, which sets it where the
  installer was started and nobody read the end of its run.
  `MayHaveWritten` answers from it, from the step and
  `started`, and from `wipe`, whether the disks may differ from what they
  were: a program asks that before it starts the old system again. What
  is not known counts as written. A checkpoint without `wrote` (an older
  version's) is read by its step.
- `disks` is what `CheckDisks` found: the `decision`'s hash, the
  `boot_id` of UMP's rescue system, and the `targets`, 64 at most, each
  with its `path`, `use` (`system` or `erase`), `size`, and where it has
  them `serial`, `serial_kind` and `wwid`, and with the GUID that its new
  partition table gets (`table`). With the way `keep` it has no tables,
  but the hash of the installer's `plan`, the old `root` as the installer
  is told it, and the `places` that are formatted. It is dropped once the
  installer ended with 0.
- `talos` is what is kept of the machine configuration of
  [Talos](#talos), none of it a secret: `config`, the SHA-256 of
  `MachineConfig` as the program gave it (with a `ProviderID` that of the file,
  a zero byte and the ID), and once the installer is done the
  `platform` (`metal` or `hcloud`), the `machine` (`controlplane` or
  `worker`), the `endpoint` of its cluster and the certificates of its
  authorities (`cas`, DER in base64, 4 KiB at most).
- `recorded` is the installer's record of the new system: its
  `host_keys` (one per type) and the `facts` of `/etc/ump/install`,
  which `Verify`'s `system.facts` replace. A key in `recorded` is one
  the installer wrote; a `host_keys.system` that is not there was taken
  on first use.
- `wipe` is the wipe of the server's disks ([wiping
  disks](#wiping-disks)): `started` (recorded right before the wipe
  runs; the disks may be partly wiped), `done` (the signatures of every
  disk removed), and `disks`, 64 at most, each with its `path` (under
  `/dev`, of letters, digits and `. _ + : / -` only), `size` in bytes,
  `model` and `serial` (as `lsblk` tells them), `signatures` (`removed`
  or `failed`) and `discard` (`done`, `unsupported`, `missing` or
  `failed`). An erase ([erasing disks](#erasing-disks)) sets `started`
  alone; how far it is stands in its own record.
- A checkpoint of format 1 without `wipe`, `disks`, `image_word` or
  `image_proved` reads as before: at `wait-image`, one without
  `image_word` has no word to compare, as if the system showed none. An
  older version of the library ignores the fields it does not know. It
  does not know decisions about the disks either, and its installer would
  erase every disk: it refuses format 2 (`ErrCheckpoint`). One before
  v0.14.0 refuses format 3 in the same way.
- A checkpoint marshals to `MaxCheckpointSize` (12 KiB) at most, so a
  program's own fields fit beside it in its record. The library keeps
  host keys of 1 KiB at most, and the facts to 4 KiB (2 KiB for Talos):
  whole facts are dropped, the last key first, and values are cut at 512
  bytes. A wipe of many disks keeps their models and serial numbers while
  they fit: past that, they are dropped, the last disk's first. Of the
  disks of a decision the WWIDs are dropped in the same way, where a disk
  has a serial number.

A step that resumes does not repeat a side effect that must not run
twice when it cannot tell whether it happened: a reset that may have
gone out is not sent again, nor an arm of the rescue system (at
OVHcloud's instances the arm reboots the server). When the wait after
the reset runs out and the server still runs its old system, when a system
answers after the reset that [runs from a disk](#is-it-the-rescue-system) or
is FreeBSD (`ErrOwnSystem` as well), or when the rescue system is found
armed, the error matches `ErrLookAtServer`: a person looks at the server,
and `Restart` then starts the step over (call it only when you know the side
effect did not happen, or may run again).

A step that resumes takes its side effect for done only on a definite
answer: the system it ran on shows another host key, or answers
nothing for `Waits.Down`; a login that failed for a moment is tried
again. When the wait of the next step then still meets that system
(`wait-image` the system the image was loaded from, `verify` UMP's
rescue system), the side effect did not take: the step records the
checkpoint back at the step before, so that a resume repeats it. At the
end of `wait-image` the server is asked once more for a key of the type
of that system's pinned key, so that a system with keys of several
types is recognised also when the key pinned for it is not the one it
shows first.

### Installing with a decision

Without more, the installation erases the disks that `Spec.Disks` names,
or every disk, whatever is on them. The names are those of UMP's rescue
system. A name of the kernel's, such as `/dev/sda`, can be another disk there
than in the system that ran before, and without a decision the library does
not compare them, as `ump server reinstall` does: put a path under
`/dev/disk/by-id` into `Spec.Disks` ([`Disk.Path`](#the-same-disk-the-same-thing)),
or give a decision. With a [decision about the
disks](#a-decision-about-the-disks) it erases the disks of the decision
alone, and only while nothing would be lost but what the decision lists:

```go
in.Disks = d                       // *disks.Decision; Spec.Disks stays empty
in.Surveyed = func(s *disks.Survey) { /* keep it, also when it passes */ }
err := in.CheckStorage(ctx)        // before anything is restarted
cp, err := install.Start(in)
err = install.Run(ctx, in, &cp)
var changed *install.DisksChanged
if errors.As(err, &changed) {
	// nothing was written by this call: show changed.Differences, and ask again
	// with changed.Survey
}
```

- **The storage needs an installer that can do this.** `CheckStorage`
  asks it from the program, not from the server
  (`<Storage>/install/capabilities.json`, 10 seconds and 64 KiB at
  most, with `StorageClient` where that is set). An installer that is
  too old, or a storage without the file, is `ErrNotCovered` (`the
  installer in the storage is too old for this: publish ump v0.11.1 or
  newer (...)`), a storage that does not answer `ErrStorage`: ask again.
  For [Talos](#talos) it asks for the image as well.
  `EnterProviderRescue`, and `LoadImage` on the direct way, ask too,
  before their first side effect.
- **`check-disks` looks again**, in UMP's rescue system, right before the
  installer runs, and compares (`Check`, `Targets`). With a difference the
  installation ends with `*DisksChanged`: it has the `Differences` and the
  `Survey`, and matches `ErrRefused` and `ErrChanged`. That call wrote
  nothing, but an earlier run may have: `Checkpoint.MayHaveWritten` says
  so. The server stays in UMP's rescue system.
- **The installer compares once more**, right before its first write: each
  disk's size, serial number and WWID, and the boot
  ([`--checked`](../install/README.md#checked-disks)). Where something is
  different, it ends with status 2 (`ErrRefused`).
- **`RunInstaller` looks again before another run**: when an installer
  ran since `check-disks`, or when `Disks` is another decision than the
  one that was checked. It fails as `CheckDisks` does, and
  `MayHaveWritten` is true then where an earlier run wrote.
- `Surveyed` gets each look in UMP's rescue system, before its outcome is
  recorded. `DetachedOnly` and `RequireProvedImage` hold with a decision,
  whatever they are set to. Ways of a decision that this version does not
  know are `ErrNotCovered`.
- **The way `keep`** replaces the old system and leaves the rest: [below](#keeping-the-data).
- **Trying again after a failure.** An installation that goes on with its
  own checkpoint knows what it wrote to. One with a new checkpoint is told
  by `Half`: the program keeps `Checkpoint.Written()` of the record from
  before the installer started, and passes it on when `MayHaveWritten` is
  true. An attempt that stopped before it wrote changes nothing about
  that: the program keeps the `Half` that it passed to it for the next
  one, until an installation with this decision is done. `MayHaveWritten`
  speaks of its own checkpoint only: with a `Half` the disks were written
  already. What the failed attempt left on those disks may then be lost
  too, while their partition tables have the GUIDs that it gave them, or
  are not there. The disks of an installer that stopped before it wrote
  anything are no such disks.
- **An old system on a disk that stays may start first.** When `Verify`
  waits in vain, and the server shows the host key of the system that it
  ran before, the error matches `ErrOldSystem` beside `ErrWaited`.

Until the installer is done, the checkpoint has format 2
(`CheckpointFormatDisks`). An older version of the library refuses it at
every step (`ErrCheckpoint`) and writes nothing, and so does this version
where the `Installation` has no `Disks`. `Checkpoint.Validate` and
`ParseCheckpoint` read the formats 1, 2 and 3.

### Keeping the data

With a decision of the way `keep` the installation replaces the old
system and leaves everything else on the disks: what `ump server
reinstall --keep-data` does ([keeping the data](keep-data.md)). The old
root is formatted, and a `/boot` of its own. Volume groups, arrays and
every other partition and volume stay, and the new system mounts them
where the old one's `/etc/fstab` has them. The new system is one of the
Ubuntu and Debian images.

```go
d, plan := survey.Decide(disks.Wish{Way: disks.WayKeep})
// show plan.Gone, plan.Stays and plan.Warnings, and ask
in.Disks = d
in.RunningUser = "admin"                // who may shut the running system down; root when empty
in.RunningHostKey = ssh.FixedHostKey(k) // the server's host key, where the program knows it
in.Planned = func(text []byte) { /* keep the installer's plan */ }
cp, err := install.Start(in)
err = install.Run(ctx, in, &cp)
```

- **It is no backup.** What is on the old root is lost: `/etc`, `/root`,
  home directories there, a database under `/var/lib`. The plan's
  warnings name the known folders with data in them. With
  `KeepWish.KeepRoot` the root is not formatted, and the old system's
  files are in `/old-root-DATE` afterwards. Everything else stays on the
  same disks, where a mistake or a broken disk still reaches it: have a
  copy of what matters.
- **The layout of the profile is not applied**, only its file system for
  `/`.
- **The running system is shut down before the reset** (the phase
  `shutdown`), so that its file systems are unmounted. `RunningUser` logs
  in on `RunningPort`, as root or with a `sudo` that asks no password, and
  with a host key that `RunningHostKey` takes ([host keys on the
  way](#host-keys-on-the-way)). The system is down when it took the command
  (its exit status, or a port that refuses connections since) and nothing
  answered after that for `Waits.Quiet`, 10 seconds. It has
  `Waits.Shutdown` for that, 5 minutes. A server that is off needs no
  shutdown. One that somebody restarts meanwhile, into the rescue system
  that is armed, needs no reset, where the provider reports that system's
  host keys. From there until the reset the server runs nothing: a program
  that gives up then resets it, as after every step before the installer.
- **A server that was not shut down is not reset.** Where its system lets
  nobody in, or is not down after `Waits.Shutdown`, the step ends with
  `ErrRefused`, and the rescue system is disarmed. The system may still go
  down after that, as may one that went silent before anything said that
  it took the command. Then nothing answers there, and every further call
  is refused until somebody switches the server off or resets it. Where
  there is no way to the server from here, nothing is known about it: the
  step ends with `ErrWaited` and keeps its place.
- **Another call looks again.** A system that took the command and still
  answers has `Waits.Shutdown` to go down. Between the shutdown and the
  reset of a later call somebody may have started the old system. So that
  call looks for `Waits.Down` whether the server is still down, and shuts
  down what runs there. Where the provider's rescue system runs already, and
  the provider reported its host keys, it goes on without a reset. After
  `Restart` the step looks in the same way, then arms and resets again. A
  server that starts and is silent for longer than that looks like one that
  is down.
- **It is reset only while the rescue system is armed:** a reset without it
  starts the old system. A start in between may use the arm up, somebody
  may disarm it, and Hetzner's runs out after an hour. So the step asks the
  provider (`RescueEnabled`) right before the reset. Where nothing is armed,
  it looks again whether the server is still down, and arms once more. Where
  the provider denies that arm too, the step ends with `ErrWaited`, and
  where it does not answer, with its error. The server is not reset then,
  and stays down; another call goes on from there. A provider of your own
  has to answer `RescueEnabled` truthfully; its answer may lag behind the
  arm by `Waits.Down`.
- **A `Dial` of your own** is asked whether the server is down: a timeout
  and "no route to host" are silence, and "connection refused" is a kernel
  that runs. Any other error, and one that names another address (a jump
  host's), says nothing about the server.
- **At a provider that reboots the server as it arms its rescue system**
  (`RescueRebooter`) the shutdown comes before the arm. Where the rescue
  system is on already, the step switches it off first, which starts the
  system on the disks. That one has `Waits.Shutdown` to come up, and is shut
  down before the arm. Where an earlier attempt formatted the root already,
  no system comes up that lets anybody in: the step ends with `ErrRefused`,
  and says to switch the server off. Once somebody did, another call goes
  on.
- **Only through the provider's rescue system.** The jump from the
  running system (`FromRunningSystem`) would end it without a shutdown,
  and is `ErrNotCovered`.
- **The storage needs one feature more**, `keep-plan`. `CheckStorage` asks
  for it.
- **`check-disks` has the installer plan first.** After the look and its
  comparison the installer runs in UMP's rescue system with `--plan`, 3
  minutes at most. It brings volume groups up to find the old system, and
  writes nothing else. `Planned` gets its plan, JSON of 128 KiB at most,
  which holds no secret. Then `Covers` compares it with the decision: what
  the installer would format, where it would put a boot loader and what it
  would mount. With a difference the installation ends with
  `*DisksChanged`. An installer that makes no plan for this server ([what
  is refused](keep-data.md#what-is-refused)) ends it with `ErrRefused`.
- **`run-installer` confirms that plan** by its hash (`--confirm`). The
  installer plans again, and ends with status 2 where its plan is another
  one now (`ErrRefused`).
- **Trying again after a failure.** Before it destroys anything, the
  installer saves what it needs of the old system ([after a
  failure](keep-data.md#after-a-failure)). The same installation, called
  again, looks and plans again and goes on from there. One with a new
  checkpoint is told by `Half`, as [above](#installing-with-a-decision).
  Go on with the program's own checkpoint where it has one: a new one
  resets the server.
- **Where what the installer saved is gone** (the rescue system started
  again while the root was being formatted) or damaged, the library cannot
  go on. Each call ends with `*DisksChanged`: `the installer finds no old
  system on ...`. `ump server reinstall --keep-data --root DEVICE` installs
  onto the root then, [without the old system's other
  volumes](keep-data.md#after-a-failure): they stay as they are.
- **Afterwards** `Decision.After` compares a look at the new system with
  the decision. `missing` is a volume that is not there, and
  `not-mounted` one that is there and unchanged, but not mounted at its
  place:

  ```go
  s, err := install.Survey(ctx, c, disks.Options{}) // c is logged in to the new system
  for _, x := range d.After(s) {
      log.Print(x.Text)
  }
  ```

Files on what stays keep their numeric owners, which may be other
accounts in the new system ([users and
owners](keep-data.md#users-and-owners)).

### Talos

[Talos](talos.md) is a Linux system that runs Kubernetes and nothing else.
It has no SSH and no users. One file, the **machine configuration**, says what
the machine is, and it holds the keys of a cluster. `pkg/install` writes
Talos's image and this file to one disk, or to [two as a
mirror](#talos-on-two-disks), and then asks Talos's own API on port
50000 whether the server is there. The command does the same with `ump server
reinstall --machine-config`.

```go
info, err := install.ReadMachineConfig(data) // a form says at once what is wrong with the file
// info.MachineType, info.Cluster, info.Hostname: what it is for
in.Spec = spec          // of the profile talos-1.15, with Hostname
in.MachineConfig = data // []byte, as `talosctl gen config` wrote it
in.ProviderID = "meshi://hetzner-robot/2345678" // of its node, where the program's cluster needs one
in.Disks = d            // *disks.Decision, with one disk for the system
err = in.CheckStorage(ctx)
cp, err := install.Start(in)
err = install.Run(ctx, in, &cp)
if err == nil && cp.System.Unconfirmed != "" {
	// installed, and nobody could ask it yet: only with a worker
}
```

- **The storage needs an installer and an image.** Its `install.sh` has to
  have the feature `talos`, and `os/<OS>/<arch>/manifest.json` has to be
  there for the machine. `CheckStorage` asks for both, for one architecture
  at least where `Machine.Arch` is empty. What is missing is `ErrNotCovered`,
  and beside it `ErrNotInStorage` where it is the image: another installer is
  no help then.
- **`Check` reads the file**, and refuses what would leave a server that
  nobody can reach. `ReadMachineConfig` refuses the same of the file alone.
  Their errors name keys, kinds and lines, and no value ([what is
  checked](talos.md#what-ump-checks)). A file with the keys of `gen config
  --with-pqc` is refused as well: this version could not check the certificate
  of its server.
- **[It finishes the file](talos.md#what-ump-changes):** the host name of
  `Spec` where the file has none, the resolvers of the specification's
  uplink, and the server's network where the file sets none up. A name in the
  file that is not the one of `Spec` is refused. So is a network without the
  server's address (`ErrMachineConfigNetwork`, beside `ErrNotCovered`), unless
  `NetworkFromConfig` says that it is right. A file that sets up no network
  gets the server's with that as well.
- **`ProviderID` is the node's provider ID**, `spec.providerID` of the Node in
  Kubernetes. Cluster API finds the node of a machine by it, and so may any
  program. The kubelet registers its node with it, so nobody has to set it in
  the cluster. Empty, and nothing is added. The ID goes where the file
  configures the kubelet: into `config` of its `KubeletConfig` (Talos 1.14 and
  newer), or into `machine.kubelet.extraConfig` where the file has no such
  document. Every other value stays, and so does the order of the file. Comments
  and spacing may change, as with the host name: a comment can move to another
  line or get lost.
  - A file that has the same ID stays as it is, also where it gives it as the
    kubelet's argument (`extraArgs`, `provider-id`). Another ID in it is refused
    by `Check`, before anything restarts: the error names the place and neither
    of the two. A node cannot change its ID later.
  - `Check` refuses an ID that is blank, one with more than 512 characters and
    one with a character that cannot be printed, such as a line break. The ID
    is written as it was given.
  - With an ID `Check` also refuses a file with both a `KubeletConfig` and
    `machine.kubelet`, which Talos does not take, and one with a
    `KubeCredentialProviderConfig` and neither of the two.
  - The ID is no secret. `Progress` says that it was added, or that the file has
    it.
  - With another system than Talos an ID is refused, not ignored.
- **It needs a decision about the disks** that gives the system one disk. A
  decision of the way `disks` with two of them is `ErrNotCovered`, unless they
  are to be [a mirror](#talos-on-two-disks). With the way
  `erase`, or `disks.Blind`, the layout of the profile says which disk
  Talos gets, and the others are erased and not used. The way `keep` is
  refused: Talos cannot be put into existing partitions.
- **A check with stand-ins.** `Check` looks for the machine configuration
  last, but for the decision: `ErrNeedsMachineConfig` says that everything
  else is right.
- **The file stays out of everything the library writes.** No secret of it is
  in a line of `Progress`, an error, a checkpoint or an argument of a command.
  What is said of it is what `MachineConfigInfo` has: the type of the machine,
  names, the address of the cluster and fingerprints. `MachineConfig` prints
  and marshals as its size (`(machine configuration, 13 KB)`).
- **The file is in the memory of UMP's rescue system** while the installer
  runs. It goes there over SSH, once that system proved its host key. The step
  removes it when the installer ended or did not start, also after a failure
  and when the context ended. That takes a moment, and a minute or so where the
  server stopped answering. Where the step cannot remove it, its error or a
  warning says so, and a restart of the server does it. A call that ends while
  the installer runs leaves the file there: call again. The disk of the server
  holds it afterwards, for Talos.
- **No plain `http`.** The installer comes from the storage and reads the file.
  A `Storage` or a `RescueImage` with `http` is refused, unless its host is
  `localhost` or a loopback, private or link-local address.
- **The checkpoint belongs to the file**, and to the `ProviderID`. Until the
  installer is done, a step refuses another machine configuration or another ID
  than the installation began with (`ErrCheckpoint`). After that it needs
  neither: a program can forget the file.
- **`Verify` believes a certificate**, not an open port. One of the authorities
  in the file (`machine.ca`, `machine.acceptedCAs`) signed it, and the server
  proved that it has the key. `Dial` of the `Installation` makes the
  connection. The program must reach port 50000 of the server.

| What answers on port 50000 | How `Verify` ends |
|---|---|
| Talos with a certificate of its cluster | done: `System.Name` is `Talos (v1.15.0)`, `Root` and `Admin` are empty |
| Talos without a machine configuration | `ErrTalosOpen`, at once: anyone who reaches the port can take the server over. Switch it off, or install it again |
| the Talos of another cluster | `ErrWaited` when the wait is over |
| nothing, or something else, on a control plane | `ErrWaited`. A firewall in front of the port and the network in the file are the usual causes |
| the same on a worker | `ErrUnconfirmed`, beside `ErrWaited` |

In place of the last two, the checkpoint goes back to `reboot` where the server
still runs UMP's rescue system, and a server that started its old system is
`ErrOldSystem`, as with every system. Talos has no SSH. So a server that shows
any other SSH host key is `ErrWaited` alone, also for a worker: it runs the
provider's rescue system, or a system that nobody knew of.

**A worker shows its certificate only after it reached its control plane.** Until
then nobody can ask it, and its silence is neither a failure nor a proof. A
program with short waits calls `Verify` again on `ErrWaited`, as always. When
its own time is over and the error matches `ErrUnconfirmed`, it calls
`AcceptUnconfirmed`: the installation is done, and `System.Unconfirmed` says
why nobody confirmed it. `Run` does that by itself after `Waits.System`.
`AcceptUnconfirmed` asks nobody, so it is for that error alone. To know more
later, a program gives the finished checkpoint to `Verify` again: once the
worker answers, `System.Unconfirmed` is empty, and until then the checkpoint
stays as it is.

The facts of Talos have two that the library adds: `talos_machine`, the type of
the machine, and `talos_ca_sha256`, the SHA-256 of its first authority. Where
the machine is one of Hetzner Cloud, it gets Talos's image for that cloud,
which asks the provider for its network.

#### Talos on two disks

Two disks of one size can hold Talos as a mirror (Linux's software RAID 1):
each has all of it, and either may die. It is no backup, and nothing tells
anybody when a disk is lost.

```go
s, err := install.Survey(ctx, c, disks.Options{}) // of the server as it runs
pairs := s.MirrorPairs()                          // [][2]string: the keys of the disks that can be one
d, plan := s.DecideFor(disks.Wish{Way: disks.WayDisks, Disks: uses}, // both of a pair with the use system
	disks.Needs{OS: "talos-1.15", Family: "talos", Mirror: true})
in.Disks, in.TalosMirror = d, true
err = in.CheckStorage(ctx) // also: does this installer make mirrors?
```

- **A program asks for it twice.** `Needs.Mirror` lets two disks of the way
  `disks` pass, and `Installation.TalosMirror` makes a mirror of them. Without
  the first the plan has a problem, without the second `Check` refuses the
  decision (`ErrNotCovered`), both in the words of a version that knows no
  mirror. With `TalosMirror`, one disk or three are refused, and so is the way
  `erase`: a person names the two.
- **`MirrorPairs`** is for a form that offers it. The sizes of the two may
  differ by 64 MiB (`MirrorRoom`), each has 10 GB or more and a serial number
  or a WWID, and none is a USB disk, read-only, a volume of the provider or a
  disk that ump does not install on. What they hold does not count.
  `DecideFor` says what is wrong with two others. It takes one kind of pair that
  is not offered: with a volume of the provider, which a person may choose.
- **The storage needs an installer that has the feature `talos-mirror`**
  besides `talos`, and Talos 1.14.5 or newer: an older one does not start from a
  mirror that has lost a disk. `CheckStorage` asks for both where `TalosMirror`
  is set, also before there is a decision, so that a form offers no mirror that
  this storage cannot make.
- **Some things only the installer checks**, in the rescue system: both disks need
  sectors of 512 bytes and a path of their own below `/dev/disk/by-id`. It
  refuses others before it writes anything (`ErrRefused`), but the server was
  restarted by then.
- **The file** may have no `RAIDArrayConfig` but one of the name `boot`. The
  installer adds that one, by which Talos takes a new disk in later, and
  takes a file that has it from an earlier installation. `Check` refuses the
  others; `MachineConfigInfo.Arrays` has their names.
- **The facts** name both disks in `disks`, with a comma between them, and the
  array in `talos_mirror` (its UUID, 32 hexadecimal digits). It is the GUID
  that the first disk has in the checkpoint, without the dashes. So the next
  attempt with the same decision knows the disks of one that was killed, which
  have no partition table of their own.

### Host keys on the way

Every login of the installation but one checks the server's host key. The
one is the login that shuts the running system down before the reset, where
its [data is kept](#keeping-the-data). It holds the server to the key that
it showed before the arm. Where none could be read then, and on port 22
beside another `RunningPort`, it holds it to the one that it shows at that
login, and keeps that one: it tells the old system from the rescue system
after the reset. The step may start over while the rescue system of an
earlier attempt runs, so the keys that the server showed before count as
well (`Rescue.EarlierHostKeys`, 8 at most). The login sends no password, and
nothing but the commands for the shutdown. Nobody checked the key, though.
Another machine that answers at the address, and lets the keys in, could be
shut down in the server's place, and the server reset while it runs. So give
`RunningHostKey` where the program knows the server's key, from the login of
its look at the disks at the latest: `Client.HostKey` has it (where that is
an `*ssh.Certificate`, take its `Key`: the callback gets plain keys only). A
key that it refuses is no obstacle where the server has another one, of
another type, that it takes. With none that it takes the step ends with
`ErrRefused` and the callback's error, and the server is not reset. It is
asked about whatever runs there, also about UMP's rescue system where an
earlier installation left the server in it (`Checkpoint.HostKeys.Image`).
The provider's own rescue system, of an earlier attempt that did not get in,
has a key that nobody knows: then somebody starts the server from its disks,
or switches it off, and the next call goes on. The others:

- **The provider's rescue system:** against the fingerprints the
  provider reported (`HostKeyCallback` of the [host keys](#host-keys)).
  Hetzner Cloud and OVHcloud report none: `RescueHostKey` checks the
  key then, and trusting the first key is the program's choice. Without
  either, `Start` refuses the way with `ErrNoHostKey` before anything is
  armed. Should a provider that reports them report none for an arm,
  the rescue system is disarmed again and the step fails with
  `ErrNoHostKey`, also when the program gave a `RescueHostKey`, which is
  not taken in their place: before the reset, or, at a provider that
  reboots into its rescue system as it arms it, after that reboot. Where the
  data is kept, a `RescueHostKey` should refuse the keys that the program
  knows as the server's own: after the reset the server may start its old
  system again. Of a server that was off at first only [what its `/` is
  on](#is-it-the-rescue-system) tells that one from the rescue system, and
  not every system can say it. `RescueHostKey` is asked at every try of the
  wait, before it is known what answers: one that keeps the first key it
  sees and refuses every other may keep that of the old system, and then
  refuses the rescue system.
- **UMP's rescue system** makes new host keys when it boots, and
  nothing reports them before. It proves its key by a word instead:
  `LoadImage` makes 16 random bytes for each run of the entry script and
  passes them as `-c ump.nonce=WORD`, over the connection whose host key
  is checked already, and the script puts them on the kernel command
  line of the system it loads. `WaitImage` takes the key the server
  shows for one login, which runs only the command that says the version
  and the word:

  | The first login shows | Then |
  |---|---|
  | the word | the key is pinned, and proved (`host_keys.image_proved`) |
  | another word | another run loaded this system, or an earlier run of the script by this installation (a `load-image` that was resumed while the first script still worked): its key is not taken, and the wait goes on. At its end the error (`ErrWaited`) says `the system on 203.0.113.10 was not loaded by this installation (it shows another word); its host key was not taken` |
  | no word: an entry script that passes none on (`-c`, of a storage of your own), or another system | the first key that answers is believed and pinned, and a progress line warns. With `RequireProvedImage`: `ErrNoHostKey`, and nothing is sent |

  `ImageHostKey` checks the key as well where the program has a way: a
  key it refuses is not taken, with the word or without, and one it
  accepts needs no word, but another word is refused all the same.
- **`RequireProvedImage`** is for a program that nobody watches: no
  installation goes on with a key that is only believed. `RunInstaller`
  checks it again before it sends anything of the specification (its
  users, its user data), so that it holds for a checkpoint that was
  recorded without it: a key that was believed is refused with
  `ErrNoHostKey`, unless `ImageHostKey` accepts it, which is asked about
  the pinned key then.
- **What the word does not cover:** it is as good as the connection it
  went through. Where `RescueHostKey` takes the first key (Hetzner Cloud
  reports none), somebody on the way who answered in that system's place
  learns the word. On the direct way the running system learns it:
  somebody who broke into that system can stand in for UMP's rescue
  system. The word is an argument of the entry script and on the rescue
  system's `/proc/cmdline`, so users of the two systems can read it;
  after the first login it opens nothing. `Progress`, `Output`, errors
  and the checkpoint do not hold it: should the entry script print it,
  `…` stands there.
- **The new system's key comes from the installer's record.** The
  installer writes the new system's host keys into its record
  (`--record`); once it ended with 0, `RunInstaller` reads them
  (`recorded`) and pins the Ed25519 key, else the ECDSA key, else the
  RSA key. `Verify` logs in with it pinned and does not ask
  `SystemHostKey`; a server that shows another key until the wait ends
  fails with `the server shows a host key the installer did not
  record`. A record without keys leaves the first use: `SystemHostKey`
  checks the key where the program has a way, else the first key that
  lets the administrator in is taken, and a progress line says so. A
  record that cannot be read (the connection ends as it is read) is no
  record without keys: the step reads it again for `Waits.Down`, then
  stays at `run-installer`, and the next call reads it, without running
  the installer again.
- The running system's key is read before the reset, and a key of a
  system that should be gone (the running system, the provider's rescue
  system, UMP's once the new system is awaited) is refused: a server
  that still shows one has not changed yet, and the step waits on. Any
  key the provider reported for its rescue system counts as that
  system's.
- **Key types:** a server has host keys of several types (OpenSSH makes
  RSA, ECDSA and Ed25519 ones) and shows the one the client asks for
  first. A pinned key is asked for by its type, so the server shows
  that one; where nothing is pinned yet, Ed25519 is asked for first, so
  that a system shows the same key each time. The provider's rescue
  system is asked for the types the provider reported.

### Is it the rescue system

A host key that `RescueHostKey` takes does not say which system shows it.
Where the reset did not take, or the server does not enter the rescue
system, its own system starts from its disks, and may let the installation
in with a key that nobody knows. The jump into UMP's rescue system would
end that one with its file systems mounted. So the system that answers is
asked what its `/` is on, before its key is pinned and before anything
else is run there: on a first call, on one that resumes, and by `LoadImage`
again before it loads the image, for a checkpoint of an older version may
hold a key that was pinned without the question. The question reads
`/proc/self/mountinfo` and changes nothing. A login that fails and one that
brings no answer say nothing of the system: the wait asks again, to its end,
and `LoadImage` fails before it changes anything, and asks again at the next
call (`ErrNoAnswer`, beside `ErrWaited` where a wait ends so). What a system
writes before its answer, as root's `.bashrc` may, is passed over. The survey
of the disks refuses by the same rule (`ErrNotInMemory`).

The last definite answer counts at the end of the wait: that the system runs
from a disk, or its host key, by which it is the one from before the reset. A
later try that fails, or runs out of time, does not take it back, and a later
answer replaces it. That the system cannot tell is no definite answer: one that
said that it runs from a disk is not taken when it cannot tell any more. The
answer holds for that system alone. The wait takes the system for gone where
the server refuses a connection, or takes none within a try (10 seconds), and
where another host key is shown. What the end then says is what the last try
met. An error of `Dial` that says nothing of the server, such as one of a jump
host, leaves the answer as it is.

`wait-image` and `verify` keep the last answer for their error alone. Whether
they go back to the step before is decided by what answers at the end of the
wait: the jump or the reboot may have taken since an earlier answer.

Look at the server before giving up after such an end. Where it runs its own
system (`ErrOwnSystem`), `LeaveRescue` is enough, [without a
reset](#what-the-program-does). Where the provider's rescue system runs from a
disk there after all (the provider could not be asked, which is `ErrNoAnswer`
and not `ErrOwnSystem`, or a wrapper hides `DiskRescue`), the reset is due as
after every other step. A system whose host key is none of those that the
provider reported was not logged in to, and may be the server's own as well
(`provider.ErrHostKeyMismatch`): ask it with `AskRoot` before a reset.

| `/` is | The system |
|---|---|
| a `tmpfs`, `ramfs` or `rootfs`, comes over NFS, or is an overlay that writes to one of these; or an overlay that hides where it writes to, with no disk mounted at all | is the rescue system |
| on a disk, by its device (LVM, RAID, btrfs and others with it) or as ZFS; an overlay that writes to a disk, or has a layer on one (`overlayroot`, ostree); in memory with `/usr` or `/nix` on a disk (`systemd.volatile=yes`, NixOS) | is not the rescue system. It may be the one from before the reset, which has yet to go down: the wait goes on, and a progress line says so. At its end the error matches `ErrWaited`, `ErrLookAtServer` and `ErrOwnSystem`. No key was pinned and nothing was changed there. `LoadImage` fails with `ErrLookAtServer` and `ErrOwnSystem` at once |
| something else: an overlay that hides where it writes to, with a disk mounted beside it; an overlay that writes nowhere; aufs; a squashfs or another file system on a loop; or the system does not say it (it has no `awk`, or its mounts cannot be read) | is taken, unless it said before in the same wait that it runs from a disk: it may well be the rescue system, and refusing it would leave no way in. Where the provider reported no host key that proves it, a progress line warns, with what `/` is and the key. Compare the key with the one on the server's console, or have `RescueHostKey` refuse the keys you know as the server's own |

The rescue mode of OVHcloud's Public Cloud instances is the exception: it
runs from a disk of its own, and the instance's own disk is the second one.
There the provider is asked (`DiskRescue`), and a system that answers after
it said yes is taken.

A program asks the same question with `AskRoot`, of any system that it can log
in to, such as the one that answers after a wait in vain:

```go
c, err := install.Dial(ctx, install.Target{
	Address: "203.0.113.10", User: "root", Signers: []ssh.Signer{key},
	// The key that it shows. For an RSA key: rsa-sha2-512 and rsa-sha2-256.
	HostKeyCallback:   ssh.FixedHostKey(shown),
	HostKeyAlgorithms: []string{shown.Type()},
	Dial:              dial,
})
if err != nil {
	return err // of the login: ErrAuth, a connection that failed
}
defer c.Close()
a, err := install.AskRoot(ctx, c)
switch {
case err != nil:                      // ErrNoAnswer: it may be asked again
case a.Place == install.RootOnDisk:   // a.On: "ext4 on /dev/sda1"
case a.Place == install.RootInMemory: // a rescue system
case a.Place == install.RootUnknown:  // it cannot tell: a.On says why
}
```

The question is asked once, and has half a minute of its own after the login,
which `Target.Timeout` bounds (10 seconds). It changes nothing, and any user can
ask it. `System` and `Kernel` are the system's name and kernel: `FreeBSD` cannot
tell, and is no rescue system of a provider. `AskRoot` does not ask the
provider: where that has a `DiskRescue`, `RootOnDisk` may be its rescue system.

### Progress

`Progress` gets the installation's own messages and the `==> ` lines of
the entry script and the installer, with the step (`run-installer: ==>
partitioning /dev/nvme0n1`); `Output` gets everything the two scripts
write, as it comes. Neither gets a password or a private key. The
library keeps no more of what a server writes than it needs: a line is
read up to 64 KiB, and goes to `Progress` or into an error up to 1 KiB;
what a server says of itself is kept short in the checkpoint as well
(a version of 64 characters at most, the new system's name and root
device up to 256, 64 of its facts and 4 KiB of them).

### The SSH transport

The steps log in with `Dial`, on `golang.org/x/crypto/ssh`, and never
run an ssh program, so the library works where there is none (a
container image without OpenSSH). A program can use it for its own
logins:

```go
c, err := install.Dial(ctx, install.Target{
	Address:         "203.0.113.10",   // port 22 unless given
	User:            "root",
	Signers:         []ssh.Signer{key},
	Password:        password,         // tried after the keys
	HostKeyCallback: ssh.FixedHostKey(known),
})
status, err := c.Run(ctx, "uname -a", nil, os.Stdout, os.Stderr)
```

- **Logins:** the keys first, then the password, and keyboard-interactive
  answered with the password. The password is never logged nor put into
  an error. A login the server refused matches `ErrAuth`, and says which
  ways were tried.
- **Host keys:** `HostKeyCallback` is required; its error comes back
  wrapped (`errors.Is` finds it). `Client.HostKey` is the key the
  server showed. SSH exchanges keys again on a long connection: a server
  that shows another host key then has it checked by your callback as
  well, in a goroutine of the connection, and its error ends the
  connection.
- **Commands:** `Run` takes the command's stdin (nil: none) and its
  stdout and stderr, and returns its exit status; a status other than 0
  is no error, and a command a signal ended has 128 plus its number.
  When the connection ends before the status came (a kexec, a reboot, a
  network failure), `Run` returns `ErrConnectionLost` and -1, so a lost
  connection is told apart from a command that failed with 255. A
  server that is up and refuses the session or the command (`sshd`'s
  `MaxSessions`, a refused exec request) gives a plain error and -1, not
  `ErrConnectionLost`: the command did not run, and the error does not
  repeat it. When
  the context ends first, `Run` returns its error: a command that runs
  is left, its session closed; while the server has not yet opened the
  session or started the command, the connection is closed, since
  nothing else ends that wait. `Run` returns a second or two after the
  context's end at the latest, whatever the server does, and writes
  nothing to stdout and stderr then. `Output` keeps `MaxOutput` (64
  KiB) of stdout and leaves a command that writes more, with
  `ErrOutputTooLong`.
- **Keepalives:** a request every 5 seconds (`KeepAlive`), and one left
  unanswered for three of them ends the connection, as the CLI's
  OpenSSH does with `ServerAliveInterval=5` and `ServerAliveCountMax=3`:
  a kexec that cuts the connection without a word is noticed in
  seconds. `Timeout` bounds the connection and the login (10 seconds),
  `Dial` makes the TCP connection. When the timeout or the context
  ends the login, the connection is closed, so it ends also on a
  connection that takes no deadline (the channel of a jump host's
  `x/crypto/ssh` client). `Dial` returns within a second then; it takes
  longer only where your own `HostKeyCallback` or `Target.Dial` does.
  `Close` returns within a second as well.
- **Servers that break the protocol** on purpose hold no call longer
  than that, and may send 256 KiB until the login is done. A server that
  takes no answers after it is read slowly from 3 MiB on, until the
  keepalives end the connection. `x/crypto/ssh` can be brought to keep
  what came last until the program ends: up to 5 MiB of a connection
  that was logged in (more than 90 once it carried 64 GiB), 256 KiB of
  one that was not, and 512 KiB of each try of a wait. No ordinary server
  does that.

`ump`'s own commands still run OpenSSH, so that your `~/.ssh/config`,
`ProxyJump` and agent keep working there.

### Not covered yet

This version refuses, with an error that matches `ErrNotCovered`:

- a layout with an image part for another system than [Talos](#talos), and
  Talos with a layout that partitions, or without a decision about the disks;
- FreeBSD, which installs in two steps through the UMP FreeBSD rescue
  system the first step writes to the disks;
- keeping the data without a decision (`KeepData`, or a layout named
  `keep-data`), and [with one](#keeping-the-data) from the running system,
  or with NixOS, Arch Linux or CachyOS as the new system;
- unattended installations, which a machine runs by itself at its next
  boot (`Unattended`);
- a server whose way in is the provider's stock installation, which
  erases it first: one with no rescue system, or one that takes no key,
  at a provider that can reinstall (Vultr, an OVHcloud VPS);
- a rescue system set up with a private key file: Linode's, through the
  Lish console;
- a network boot of UMP's rescue system (PXE);
- a machine behind a jump host, unless `Dial` reaches it.

`ump server reinstall` does all of these but the first, and it puts NixOS, Arch
Linux and CachyOS into no existing partitions either. [Talos](talos.md) it
installs without a decision, on the disk that a person names, or on two as a
mirror, and neither unattended nor with the data kept. `Start` refuses
them before anything is done, as it refuses a provider with no rescue system
or no reset (DigitalOcean) with a plain error; `FromRunningSystem` needs
neither, and goes from a running system that lets the installation in.
The installer's dry run, an
installation that stays in the rescue system (`--no-reboot`), the check
of the OS's architecture against the storage before anything is done
and the provisioning afterwards are the CLI's as well; the installer
still checks the architecture before it touches a disk.

## The provider's rescue system on its own

A program that needs the provider's rescue system without an
installation (to look at the hardware, say, or to [wipe the
disks](#wiping-disks)) enters it with a `RescueEntry`, the way an
installation enters it:

```go
e := &install.RescueEntry{
	Provider: p,                 // needs Rescue and Power
	Machine:  m,                 // as List returned it
	Signers:  []ssh.Signer{key}, // root logs in with it
	Record:   save,              // func(ctx, install.Checkpoint) error
}
cp, err := install.StartRescue(e)      // checks; changes nothing
err = install.EnterRescue(ctx, e, &cp) // arm, reset, wait: cp.Step is in-rescue
t, err := cp.RescueTarget(key)         // the login, its host key pinned
c, err := install.Dial(ctx, t)
status, err := c.Run(ctx, "lsblk -J", nil, os.Stdout, os.Stderr)
err = install.LeaveRescue(ctx, e, &cp) // disarms its own arm; cp.Step is done
// then boot the server from its disks (Power.Reboot), or switch it off
```

- **The entry** has the provider, the machine, the `Signers` root logs
  in with (required), more `Keys` for the rescue system,
  `RescueHostKey`, `Dial`, `RunningPort`, the `Waits` (`Rescue`, `Down`
  and `Poll`), `Record` and `Progress`, as an `Installation` has them. It
  has no specification and no password. `Check` checks it as `Start`
  checks an installation's way through the provider's rescue system
  (`ErrNotCovered`, `ErrNoHostKey`), and `StartRescue` returns the
  first checkpoint, at `enter-provider-rescue`; neither asks the
  provider anything.
- **`EnterRescue`** runs what `EnterProviderRescue` runs: it reads the
  running system's host key, arms the rescue system, resets the server,
  waits until the old system is gone and the rescue system lets root
  in, with its host key checked and [no disk under its
  `/`](#is-it-the-rescue-system), and records the checkpoint before the
  arm and before the reset. A resume sends neither twice; the keys the
  arm registered are recorded, also when it fails, and the provider's
  password is never kept. It ends at `in-rescue`, with the rescue
  system's host key pinned (`host_keys.rescue`); called there, it
  returns at once.
- **`ArmedBefore`** says what the entry does with a rescue system
  someone else armed, by hand or by another program. `RefuseArmed`, the
  zero value, fails with `ErrArmedBefore` before anything changes, and
  the arm stays. `ReplaceArmed` disarms it and arms it with the entry's
  keys, as an installation does. The checkpoint's own arm
  (`rescue.armed`) is no one else's: after `Restart`, the entry
  replaces it either way. An arm the provider refused (an `APIError`
  with a client error's status, such as a rate limit or a token that
  may only read, or a server error's, such as 500 or 503) armed
  nothing: the checkpoint says so, and calling again is safe. An answer
  of success that did not read (2xx) or a gateway's error (502, 504)
  may follow an arm that went out: the arm stays the checkpoint's own,
  and `LeaveRescue` disarms it.
- **`RescueTarget`** is the login the checkpoint pinned: its address
  (port 22) and user, the signers given, a host key callback that takes
  `host_keys.rescue` only, and the host key algorithms of its type
  (`rsa-sha2-512` and `rsa-sha2-256` for an RSA key). The program sets
  `Dial` where it needs one and runs its own commands. At another step
  than `in-rescue` it fails with `ErrCheckpoint`.
- **`LeaveRescue`** takes a checkpoint of the provider's way at any
  step. It disarms the rescue system only where this checkpoint's arm
  may have gone out and the provider says it is still armed, never one
  someone else armed, and records the checkpoint at `done`. It neither
  resets nor powers the server: the program boots it from its disks or
  switches it off. It may run again.

`EnterProviderRescue` runs the same code with `ReplaceArmed`, and goes
on to `load-image`; `Installation.RescueEntry` returns the entry it
uses.

## Wiping disks

`Wipe` erases every disk of a server from the provider's rescue system,
for a program that gives back a server it installed. The entry enters
the rescue system ([on its own](#the-providers-rescue-system-on-its-own)),
`Wipe` runs there, and `LeaveRescue` leaves it:

```go
cp, err := install.StartRescue(e)      // checks; changes nothing
err = install.EnterRescue(ctx, e, &cp) // cp.Step is in-rescue
err = install.Wipe(ctx, e, &cp)        // cp.Wipe: started, done, the disks
err = install.LeaveRescue(ctx, e, &cp) // cp.Step is done
// then switch the server off (Power.PowerOff): its disks boot nothing
```

A `Wipe` that is cut off over a Talos leaves one that is whole, or none that
starts: what starts it goes first, on all disks. That matters because a Talos
that starts without its configuration is open to everybody. It is the same with
every system that starts from an EFI system partition or a BIOS boot partition.
One that a BIOS starts from an MBR has neither: there the partitions go first and
the MBR last, and a wipe that is cut off may leave one that still begins to
start. Where the disks held secrets, as those of a Talos node do, take
[`Erase`](#erasing-disks) all the same: it reads back what it erased.

- **How it runs.** `Wipe` logs in as root at the checkpoint's address
  on port 22, with the rescue system's host key pinned
  (`host_keys.rescue`) and asked for by its type, and runs a POSIX shell
  script there (`sh -s`). It uses the entry's `Machine`, `Signers`,
  `Dial`, `Record` and `Progress`, so a program passes the entry it
  entered with. It refuses with `ErrCheckpoint` a checkpoint of another
  server, one at another step than `in-rescue`, and one without the
  rescue system's host key. The CLI has no wipe.
- **Which disks.** The disks the installer takes when the specification
  names none: every whole disk that is not read-only, not a loop, RAM,
  zram, optical, floppy, network block, md or device-mapper device, and
  not on USB (an install medium or virtual media). A Hetzner Cloud
  Volume attached to the server is a disk there, and is wiped with the
  server's own disk: detach a volume to keep it. At most 64.
- **It refuses before anything changes** (`ErrRefused`, with the reason;
  the checkpoint stays as it was): when it does not run as root, when
  the rescue system has no `wipefs`, `lsblk` or `findmnt`, when there is
  no disk or more than 64, when a mount on `/` is on one of the disks
  (also one of the devices of a file system on several) or on ZFS, and
  when `findmnt` does not say what `/` is mounted from. The provider's
  rescue system must run from memory.
- **It frees the disks first**, each step where its tool exists: swap on
  them is switched off, what is mounted from them is unmounted (lazily),
  ZFS pools are exported, LVM volume groups deactivated, md arrays
  stopped, and device-mapper mappings on them removed.
- **What starts the old system goes first**, on all disks, before the
  rest of any: zeros over the first MiB of each EFI system partition and
  each BIOS boot partition, and of Talos's `BOOT`, each written through
  to the disk before the next. They are the places that
  [`Erase`](#erasing-disks) finds, also on both disks of a mirror. A place
  that takes no zeros is named in `Progress` (`ump-wipe: /dev/sda takes no
  zeros at byte ...`), and the wipe goes on: until it is done, the old system
  may start from that disk. This needs `dd` and `od`, which are in GNU
  coreutils and in BusyBox. Without them the wipe says so and goes on.
- **It locks the disks** (`flock`) from there to its end, so that udev does
  not start an array or a volume group from them again. Without `flock`, or
  when something else keeps a disk locked for 30 seconds, it goes on and
  stops what comes back. A volume group that comes back even later keeps its
  disk busy, and the discard fails.
- **Then, disk by disk:** `wipefs -af` on each partition, then on the
  disk, and `wipefs -n` must list nothing afterwards; then `blkdiscard`
  where the disk takes a discard (its `discard_max_bytes` in sysfs is
  not 0) and the rescue system has `blkdiscard`. `Progress` gets the
  wipe's own messages and a line per disk, with `StepWipe` (`wipe`),
  which is no step of the installation: `==> wiped /dev/nvme0n1 476.9G
  SAMSUNG MZVL2512HCJQ-00B00: signatures removed; discarded`, or why
  not.
- **What comes of it.** A wipe that removed the signatures of every disk
  is done. A discard that failed, or that the disk or the rescue system
  does not support, is reported, not a failure. Signatures left on a
  disk fail with `ErrFailed`, which names the disk and the wipe's line
  about it; the other disks, if any, are wiped. A connection that ended
  during the wipe is `ErrConnectionLost`. Another exit status, and
  output the library cannot read or that does not fit the exit status,
  are `ErrFailed`. In these cases the disks may be partly wiped. A login
  that fails (a key the rescue system refuses, `ErrAuth`; another host
  key than the pinned one; a rescue system that does not answer)
  changes and records nothing.
- **It records, and may run again.** The checkpoint is recorded with
  `wipe.started` right before the script runs, and with its result
  after (`done`, `disks`). Called again, also after a restart that
  resumes from its record, `Wipe` runs the script again: wiping wiped
  disks changes nothing more.

What a wipe removes, and what it leaves:

- `wipefs` removes the signatures it knows: the partition tables (both
  GPT headers), and the labels of file systems, swap, RAID (md) and LVM.
  Nothing then finds a partition, a file system or an array on the
  disks, and an installer starts on blank disks. It does not overwrite
  the data.
- `blkdiscard` tells an SSD, an NVMe disk or a virtual disk that takes
  it that all its blocks are unused. They then usually read as zeros,
  but a discard does not promise that the flash is cleared, and a virtual
  disk may leave a few blocks of 64 KiB as they were. A wipe does not look.
- It is no secure erase. On hard disks, which take no discard, the data
  stays on the platters, readable to anyone who reads the raw disk. On
  SSDs, the flash may keep data a discard freed. The drive's own secure
  erase (ATA Secure Erase, NVMe Format or Sanitize) clears it, and a
  wipe does not run it.
- Where the disks held secrets, take [`Erase`](#erasing-disks): it reads
  back what it erased, and overwrites a disk that still has something.

## Erasing disks

`Erase` erases the disks that a program names and reads them back, in the
provider's rescue system. It is for servers that kept secrets: `Wipe`
leaves them on a disk that knows no discard, and on one that takes a
discard and does nothing with it, or not with all of it. A Talos node has
its keys in small partitions of its disk, for example. The CLI has no erase.

```go
err = install.EnterRescue(ctx, e, &cp) // cp.Step is in-rescue

job := install.EraseJob{
	Disks:  decision.Write, // which disks: disks.DiskRef
	Record: record,         // empty for a new erase
	Save: func(ctx context.Context, r string) error {
		record = r
		return db.SaveErase(ctx, server, r) // your own storage
	},
}
for {
	s, err := install.Erase(ctx, e, &cp, job) // returns at once
	if err == nil && s.Finished {
		break // look at s.Disks: some may be Missing
	}
	// s.Unbootable: nothing starts from the disks any more. s.Done of
	// s.Total bytes. err says what is wrong; the next call tries again,
	// but ErrRefused and ErrFailed may need somebody
	time.Sleep(time.Minute)
	job.Record = record
}
err = install.LeaveRescue(ctx, e, &cp)
```

- **It runs by itself.** To overwrite a large hard disk takes many hours.
  `Erase` starts a process in the rescue system and returns; each further
  call looks how far it is. `Progress` gets its lines with `StepErase`
  (`erase`), which is no step of the installation. A call takes seconds, or a few minutes where
  it has to look at the disks first and one of them is slow.
- **Which disks.** Those in `Disks` and no others, 64 at most. Each is
  found by its serial number or WWID and its size, whatever the kernel
  calls it now. One that has neither is found by its partition table
  (`DiskRef.Table`), of which there is a second one at its end while the
  erase is at the beginning. Once both are gone it is found only while no
  other disk without a serial number has its size, and only when its first
  MiB is empty, as the erase left it.
  A disk that is not there has `Missing` with a `Reason`; the others are
  erased. When it comes back, a later call erases it. A disk that may be
  there, and that nothing tells from another one, is not `Missing`: its
  phase is `failed` with a `Reason`, nothing is written to it, and neither
  `Unbootable` nor `Finished` is true.
- **The order.** It looks where the partitions are and where on the disk
  there is data, and `Save` gets that first: when `Save` fails, nothing is
  written. Then:
  1. What the rescue system opened on these disks is closed: swap,
     mounts, ZFS pools, md arrays, volume groups.
  2. What starts the old system is overwritten with zeros on all disks:
     the first MiB of each EFI system partition and each BIOS boot
     partition, and of Talos's `BOOT`. They are found in the GPT or the
     MBR of the disk, and in the GPT that a partition begins with that is
     half of a mirror. Everything else stays as it was until all disks are
     through this step. So an erase that is cut off leaves an old system
     that is whole, or none that starts: a Talos that starts without its
     configuration would let everybody in, and one on a mirror starts from
     either disk. The exception is a disk that hangs in this step for more
     than ten minutes, or takes no zeros there: the others go on, and the
     old system may start from that disk until `Unbootable` is true. A
     Talos may then be open to everybody.
  3. The first and the last MiB of all disks are overwritten with zeros,
     then every partition of 256 MiB at most, and all of it is read back.
     Now `Unbootable` is true: no firmware finds a system, and the machine
     configuration of a Talos node with its keys is gone. (The kernel
     shows no partitions of disks that are a mirror as a whole while it is
     open: there the keys go with the next step.)
  4. Each disk is discarded as a whole, all of them side by side, told to
     keep that, and read back: every byte of it. What is not empty is
     overwritten with zeros.
- **A discard counts only when it is read back**, from the disk and not
  from the kernel's memory of it. A quick look comes first: at the small
  partitions as a whole, the first and the last 4 MiB, up to 32 places that
  held data before, and more than 64 others all over the disk. When one byte
  there is not zero, the whole disk is overwritten with zeros at once. Else
  every byte of the disk is read. A virtual disk may take a discard and leave
  a few blocks of 64 KiB as they were, where no quick look finds them. So
  every piece of 4 MiB that is not empty, or cannot be read, is overwritten
  and read again. With more than 16 of them in one GiB, or one that does not
  become empty, the disk is overwritten from there to its end, and that one is
  read once more.
- **Every byte is overwritten, without that reading,** where the disk or the
  rescue system knows no discard, and where nothing would prove one in a quick
  look, because none of the places is known to hold data right before it: a
  disk whose first MiB was empty already, more than 32 small partitions, a
  record that was lost, an overwrite that was cut off, or a disk where the
  only data that the look found was what the second step overwrites, as in an
  EFI system partition of more than 256 MiB with next to nothing in it. An SSD
  that was blank is therefore overwritten once. At the end such a disk gets
  the quick look and no other: it has confirmed each write.
- **How long it takes.** To overwrite a disk takes as long as it needs to
  write all of itself. A discard takes seconds to minutes, and the reading
  after it as long as the disk needs to read all of itself: 1 TB takes about
  33 minutes at 500 MB/s, and 8 at 2 GB/s. The disks are read side by side. A
  rescue system reads with the `dd` of GNU, which tells by itself whether a
  block is empty, 13 GB in a second on the machine where this was measured.
  With a `dd` that cannot do that, as BusyBox's, it was between 0.2 and 0.5
  GB in a second, and a fast disk waits for it. Pieces that are not empty add
  something to that, with 16 of them in each GiB two thirds.
- **The record** is text of 16 KiB at most (`MaxEraseRecord`): where the
  partitions were, which places held data, and how far the erase came. Of
  what was on a disk it has the GUID of the partition table and nothing
  else. Give each call what `Save` got last. `Save` is called when a call
  sees that the erase came further, not at the moment when it does. The
  checkpoint gets `wipe.started` before the first write, as for `Wipe`.
- **Whatever breaks, the next call goes on.** At most one erase runs on a
  server. A second caller looks at the one that runs. After a connection
  that broke, or a program that died, the erase goes on by itself. After a
  restart of the rescue system the next call starts it from the record. Enter
  it again with a new checkpoint (`StartRescue`): with one that is at
  `in-rescue` already, `EnterRescue` returns at once. Finished disks are not
  touched again, and what was overwritten is not overwritten twice, up to the
  last GiB. A disk that was being read is read from its beginning, and not
  discarded again. When only the record was lost, a call with an empty one
  takes over what the rescue system still knows.
- **`StopErase`** ends an erase. It returns nil only when nothing writes
  any more, and a start that was asked for before it does not begin
  afterwards. Call it before you reset the server or leave the rescue
  system while an erase may run. `Erase` goes on after it.
- **It refuses with `ErrRefused` before it writes:**
  - A tool is missing. It needs root, `flock`, `setsid` and `blockdev`
    (util-linux), `od`, `tail` and `ls`, and a `dd` that can read past the
    kernel's memory (GNU coreutils). It takes `swapoff`, `umount`, `zpool`,
    `mdadm` and `dmsetup` only where there is something to close.
  - None of the disks is there, one is read-only or a member of a
    multipath device, or `/` is on one.
  - Something uses a disk: a program that has a file of it open, or a
    partition to write to it; a mount in another namespace; a file system
    on another disk whose journal it has; another mount over one of its own.
  - An array, a volume, a btrfs or a ZFS pool lies on a disk too that the
    job does not name. It is not closed, for the other disk would keep
    half of it. Name both, or close it yourself.
  - What closes something does not come back within a minute, as `umount`
    on a disk that does not answer.
  - Somebody wrote to a disk since: to one that was erased, or a new
    partition table to one whose erase was asked for or was half-way. That
    takes a new erase, with an empty record.
- **What fails.** A place that cannot be read after a discard is
  overwritten. Where a disk takes no zeros, that MiB is left out and all the
  rest is overwritten. After 16 such places in one GiB the rest of that GiB
  is left out too, and after 64 in a row the disk is given up. At the end
  its phase is `failed`, and the `Reason` says how much is left and where it
  begins. A disk that does not read back empty after it was overwritten is
  `failed` too: where that is a place that the reading after the discard had
  found, the `Reason` names it in the same way. The others are finished, and
  the error is `ErrFailed`. The next call tries that disk again, from the first
  such place, and the disk is not done before that place takes its zeros and
  reads back empty.
- **What hangs.** A disk that does not answer any more holds up no other:
  after two minutes a look counts it as one that cannot be read, and the
  erase of the others begins and goes on without it; after ten minutes
  where the erase has begun. The erase as a whole does not end then, and
  the phase of that disk stays what it was; `StopErase` ends the erase,
  once the disk lets go. What starts the old system may still be on it:
  until `Unbootable` is true the server may start from there. While
  somebody's start waits for something, the other calls find nothing new;
  after five minutes they say with `ErrFailed` what it waits for, and so
  does `StopErase`.

A disk that is done is erased and reads back empty: after a discard every
byte of it was read, and where it was overwritten the disk has confirmed each
write, and the places of the quick look were read. More than that nobody
should say: a drive may keep copies in blocks that it replaced or put
aside, and only the drive's own secure erase reaches those.

## What is on the disks

`pkg/disks` looks at the disks of a server and says what is there. A
look writes nothing, starts no service, opens no encryption and replays
no journal. On a connection of [`Dial`](#the-ssh-transport):

```go
s, err := install.Survey(ctx, c, disks.Options{})
fmt.Println(s.Word(), "-", s.Sentence())
// has-data - Debian 13, and a volume group "data" with 3 volumes, at least 752 GB used
```

`install.Survey` returns a wrapped `ErrOutputTooLong` when the server
answers more than `disks.MaxOutput`, and waits 15 seconds longer than
the limit of the look.

There is no SSH in `pkg/disks`. A program with a transport of its own
runs `Command` with the script on its standard input, and gives the
output to `Parse`:

```go
marker := disks.NewMarker()                // a new one for each look
script := disks.Script(marker, options)    // the standard input of disks.Command
// read at most disks.MaxOutput bytes of the standard output, then
s, err := disks.Parse(marker, output)
```

- **`Command`** runs the script with `sh` as root, or through `sudo`
  where that asks for no password, or else as the user that logged in,
  who sees little. Nothing is stored on the server.
- **The script** (`install/survey.sh`) is POSIX shell for dash, busybox
  and bash 4. It uses the programs that the server has. A missing
  `blkid` is noted, and so are missing LVM tools where the disks have
  LVM; without the others sizes stay unknown (-1).
- **What leaves the server:** no contents of files and no command
  lines. The script's output names the host, the volumes, labels, mount
  points and measured folders, the sources in `/etc/fstab` (without what
  stands before an `@`), and the containers in `/etc/crypttab` with the
  paths of their key files and headers. Mount options that the script
  does not know are replaced. The sources and the paths of keys are only
  in the output, not in the `Survey`: do not log the output. Of the
  sources a `Survey` has only the names that stand for no single device of
  the server (`SystemMount.Names`, and `System.ScratchNames` from the
  crypttab).
- **`Options`:** `Rescue` says that the server runs a rescue system
  which the program started itself. Only then are arrays started and
  volumes activated, read-only, and file systems mounted, read-only
  and without their journal; all of it is taken back, also after a
  signal. An array or a volume that would write to the disks all the same
  (one with a journal, a mirrored one, one whose move was cut off) stays
  closed, and a note of the survey says so. The script refuses where `/`
  is not in memory, or cannot be seen to be
  ([the rule](#is-it-the-rescue-system)) (`ErrNotInMemory`), and
  where ump installs a system at that moment (`ErrInstallerRunning`). Do not start an installation during a look:
  nothing keeps the two apart then. `Folders` adds the sizes of the 64
  largest folders on the root, two levels deep, without what lies on
  other file systems, subvolumes and data sets. `Limit` is the time that
  the script has: a minute unless given, three in the rescue system
  (`Options.Time`). `DisksOnly` asks only which disks there are, with their
  names and identities. That takes a second, and no disk is read. The
  survey has `From` `FromDisks` then, its word is `NotLooked`, and no
  decision comes from it.
- **`Parse`** accepts only the output of a whole look with this marker.
  It cleans every name: valid UTF-8, no control or formatting
  characters, at most 128 characters, 64 for models and serial
  numbers and 256 for paths. Its errors name the section and the line,
  never what it says. A server that does not run Linux is
  `ErrNotLinux`.
- **Limits:** at most 64 disks and 512 things. Over that, `Things` is
  empty, `TooMany` is their number, and `Sentence` says so. A `Survey` as
  JSON has at most `MaxSurvey` bytes (256 KiB). An output with more
  records of one kind than any server has is an error.

### The survey

`Disks` are the disks, `Things` what lies on them: partitions, arrays,
volumes, containers, snapshots and whole disks that hold something, each
with the keys of what it lies on (`On`). `Groups` are what stays whole
or goes whole: volume groups, arrays, btrfs over several disks, ZFS
pools, bcache sets and Ceph OSDs, with what is missing of them.
`Thing.Needs` names what a thing needs elsewhere: an external journal, a
detached LUKS header, the volume with its key file, a cache. `Notes` say
what could not be told, or is odd.

One note is a warning: `NoteApart`. All the disks of a mirror over whole disks
are there, and they are not in step, because one ran without the other or is
still being copied. The first write to such an array copies one over the
other, so a program mounts nothing of it. The array counts as one with a disk
missing (`Group.Missing`). Where the system that runs has mounted something of
it, that has happened already, and the note is `NoteMissing`. The sentence is
longer than the other notes, up to 512 characters.

`Thing.Folders` are the folders on a system's root with data in them,
and with `Options.Folders` the largest others too, such as `/usr`.
`Folder.Data` tells them apart: only those where it is true count for
the word. A size of -1 says that the folder could not be measured whole,
for example because it holds a subvolume; it counts as data then.

**The word** (`Survey.Word`, and `Disk.Word` for one disk) is the first
of these that is true:

| Word | Means | Before something is written there |
|---|---|---|
| `NotLooked` | no look, one without root, or a survey with another `format` | look, or ask a person |
| `HasData` | a file system, an array or a group that is not the system's; a folder with data on its root (`KnownFolders`); or more than 10 GiB used | ask a person |
| `CannotTell` | something could not be read or recognised: unknown bytes, a locked container, a closed volume, a missing program, the end of the time | ask a person: it counts as data |
| `OldSystem` | only a system, what it starts from, swap and what carries them | ask a person |
| `Blank` | no signature, no partition table, and the first and last 4 MiB and 64 samples of 1 MiB between them were all read and are all zero | nothing |

A disk with a partition table and nothing in it is `CannotTell`. Its
note says whether there are bytes beside the table, as a deleted
partition leaves them. An LVM physical volume that no volume group uses
is `CannotTell` as well. `Disk.Samples` is the checksum of the samples
of a disk without signature and table; it is empty when one of them
could not be read.

Volumes of the provider, USB disks and read-only disks do not change the
word of the server. They have a word of their own and a note, and
`DiskSentence` says what one of them holds: `sdb, a volume of the
provider (537 GB), holds ext4 "customers", 412 GB used`. A decision
leaves them alone unless it names them; an installation without a
decision and without `Spec.Disks` erases every disk but USB and read-only
ones, so a program that asks before it shows these sentences too.

What lies on no known disk, such as an encrypted container in a file or a
volume group on a loop device, counts for the word: data in it is
`HasData`, a closed one `CannotTell`.

`Sentence` says it for people in at most 256 characters, with the names
of the server in double quotes. `Shape` is the same for servers that
look alike. `Hash` is the same for two looks between which nothing came,
went or moved, if both are from the same kind of system (`Survey.From`:
running or rescue) with the same volumes and containers open. Names of
devices, mounts, used sizes and times are not in it. The running and the
rescue system can open different volumes, so their hashes differ: to
compare the two, use `SameDisk` and the identities of the things.

### The same disk, the same thing

The names of devices (`sda`) are good for one boot only. `Survey.Boot`
identifies it. `Disk.Key` is made of the disk's strongest identity and
its size, and is the same in other looks. For a disk without any
identity it is made of the kernel's name and is good for this boot only:
use `SameDisk` to find a disk again.

- **A disk is known by all its identities** (`Disk.IDs`): serial
  numbers by where they were read (`serial-nvme`, `serial-vpd`,
  `serial-udev`), WWIDs by their type (`wwid-naa`, `wwid-eui`,
  `wwid-nguid`, `wwid-uuid`), the number of its NVMe namespace (`nsid`)
  and the GUID of its partition table (`table`). Placeholders such as
  `0123456789` are left out. `s.SameDisk(d, t)` finds the disk of
  another survey `t` that is `d`: the size is equal, no kind that both
  have differs, and a serial number or a WWID is equal. Where neither
  has one, the partition table or the contents have to be the same. It
  returns false when none fits, and when more than one does: write
  nothing then. A disk with a new partition table is not the same disk
  by this rule.
- **A name from an earlier look** can be checked: `s.Named("/dev/sda")` is
  the disk with that name in one look, and `d.Same(e)` says whether two
  disks of two looks are one, by size, serial number and WWID, and not by the
  partition table. `known` is false where neither has such a number, or
  another disk has the same one (`SeenAs`), and nothing else differs. `d.Path()` is the path that names the disk in every
  system, one of `Disk.Links` (under `/dev/disk/by-id`, else
  `/dev/disk/by-path`); it is empty where udev made none. `Links` are not in
  the JSON. Nor is `Survey.InMemory`, which says that a rescue system answered:
  the names in it are not those in the installed system.
- **One disk under several names** is told by its WWID, or by its serial
  number and size: `SeenAs` has the other names, and `Unusable` says why
  ump does not install on it (`multipath`, `firmware RAID`).
- **A thing has two identities.** `Contents` says what it is: the UUID
  of the file system, the LUKS container, the volume or the array; a
  physical volume of LVM also has the UUID of its volume group (`vg`).
  `Place` says where it is: the partition's GUID, and the disk with the
  first sector. With the same contents at another place it has moved;
  with other contents at the same place it is another thing.

### A decision about the disks

A `Decision` says what may be lost on a server's disks and what must
stay. A person makes it once, looking at a survey, and a program keeps it
as JSON. Right before something is written, it is compared with a new
look. All of it is computed: no clock, no network, no SSH.

```go
d, plan := s.Decide(disks.Wish{Way: disks.WayDisks, Disks: []disks.DiskWish{
	{Key: nvme0, Use: disks.UseSystem},
	{Key: nvme1, Use: disks.UseSystem},
	{Key: sda, Use: disks.UseLeave},
}})
// d is nil where plan.Problems has something; plan.Gone, plan.Stays and
// plan.Warnings are for the person who decides
differences := d.Check(later, nil) // none: nothing is lost but what d lists
```

- **`Wish`** is what a form sends. The way `erase` takes every disk but
  volumes of the provider, USB disks and read-only ones; `Volumes` names
  the volumes that are erased too. The way `disks` has a use for each
  disk of the survey: `system`, `erase` (erased, and not used) or
  `leave`. A disk without one is a problem, and nobody means all disks by
  forgetting one. The way `keep` replaces the old system alone
  (`Wish.Keep`): `Root` picks the old root where the survey shows several
  old systems, `KeepRoot` keeps its files, and `Format` names further
  volumes of its fstab to format.
- **`DecideFor`** takes besides what system is to be installed (`Needs`):
  one that cannot be put into existing partitions is a problem then
  (`Needs.NoKeep`), and so is a second disk for [Talos](#talos), unless
  `Needs.Mirror` says that the program makes [a mirror](#talos-on-two-disks) of
  the two. Where `Needs.Unpacked` says how large the system is
  unpacked (`unpacked_mb` of the image's manifest), a root with little
  room for it is a warning.
- **`Plan`** says it in words: the disks, what is `Gone`, what `Stays`,
  the `Warnings` and the `Problems`, each with the field of the wish and
  the key of the disk. Not possible are: a volume group, an array or
  another group of which one disk goes and another stays; something that
  stays and needs something that goes, such as its journal; disks that
  cannot be told apart and have different uses; a disk that ump does not
  install on (`Unusable`, read-only or USB); single disks where there is
  too much to list. An encrypted volume whose key file is erased is the
  exception: it is listed as gone, with a warning, also when its own disk
  stays.
- **What lies on a disk that nobody can tell**, in a file or on a physical
  volume that was not found, is listed as gone, and its text says that it
  is lost if its disk is erased. Where a disk stays there is a warning too
  (`WarnDisk`). `Loses` is true then, and a new one is a difference. The
  same holds with the way `keep`, where such a file may lie on the old
  root: it is lost if that is replaced.
- **`Decision`** lists the disks that may be written to (`Write`), and
  the things that go and stay, with all their identities. All of it comes
  from the survey. It does not depend on the system that is to be
  installed. `Loses` says whether anything known, or anything that nobody
  could look into, is lost with it. `Hash` is the same for two decisions
  that say the same; it protects nothing. `ParseDecision` reads the JSON:
  64 KiB at most, and a field that it does not know is an error.
- **`Blind`** is a decision about a server that nobody could look at. Its
  way is `erase`, and `Allow` says what the server may hold when it is
  looked at: nothing (`ifBlank`), an old system alone (`ifOldSystem`), or
  whatever is there (`anything`).
- **`Check`** compares by identity, never by the names of devices: a
  disk or a volume that has another name now is the same one. Something
  new on a disk that goes, other contents at a listed place, a thing that
  holds much more than it did (more than a quarter and 5 GB, or more than
  100 GB), one that is mounted now and nobody used, something missing of
  what stays, a disk that is gone, another machine, and disks that could
  not be read: each is a `Difference` with a `Code`, a `Text` for people
  and the `Key`. So are something that stays and needs something that goes
  or lies partly on a disk that goes (`needs`), disks that cannot be told
  apart (`not-apart`), a disk that ump does not install on (`unusable`),
  and a server that holds more than a decision of `Blind` allows
  (`not-blank`). The codes are the constants `Diff...`. With any of them,
  write nothing and ask again.
- **`Targets`** finds the disks of the decision in a look, with their
  paths in that boot. `Written` is what a failed installation left there:
  as the last argument of `Check` and `Targets` it covers what is on
  those disks while their partition tables have the GUIDs that the
  installation gave them, or are not there. A mirror of whole disks has such a
  GUID as the UUID of its array, and the disks have no table. Then the array is
  covered while it has a table with such a GUID or nothing with a name in it,
  and nothing else is on the disks: what a person put there since is reported.
  Of disks without a serial
  number and a WWID, one without a table counts only while there are no
  more of its size than the installation wrote to. Such a disk is known by
  its partition table or by what is on it; where that is nothing but
  unknown bytes, by being the only disk of its size with unknown bytes.
- **`After`** compares with a look after the installation: what was to
  stay and is not there, or `unread`, when the look cannot be compared.
  What lay in something that is closed now, such as a volume in a locked
  container, is not missing while the container is there. One whose header
  is on another disk is there while both are. With the way `keep` it is
  also what the new system does not mount at its place (`not-mounted`).
- **The way `keep`** lists as gone what is formatted, and as staying
  everything else of which it is known where it lies, also what the old
  system did not mount. `Decision.Keep`
  has the old root, what else is formatted, and the places where the rest
  is expected (`Mounts`): `At` in the new system, `Was` in the old one
  where that is another (`/var` is found at `/var.old`), and `Needs`
  (`unlock`) where somebody has to open it first. The disks in `Write` have
  the use `system` here too, and none of them is erased: only what is in
  `Gone` is formatted, and some disks get nothing but a boot loader
  (`PlanDisk.Text` says which). The way is not possible where
  no old system was found or several were, where a group of the root or of
  a kept volume lacks a disk, and for what the installer [does not
  replace](keep-data.md#what-is-refused) as far as a look can tell.
  `ParseKeepPlan` reads the installer's plan, and `Covers` compares it
  with the decision, from a look of the same boot. What it does not know
  in the plan is a difference (`plan`). `Replaced` says how the installer
  is told the old root.

`Thing.Inactive` says that a volume or an array is not active: nobody
could look into it. Everything inside a closed container or an inactive
volume goes with it, whatever it is; the plan says so.

An installation takes the decision as `Installation.Disks`
([installing with a decision](#installing-with-a-decision)).

## Testing a program

`pkg/install/installtest` plays a server and its provider for a
program's tests, with no network and no `testing.T`:

```go
m, err := installtest.Start(installtest.Options{})
defer m.Close()
p := installtest.NewProvider(m)
in := &install.Installation{Provider: p, Machine: m.Listed(), Dial: m.Dial /* , ... */}
```

- **`Machine`** is an SSH server on 127.0.0.1 that plays the server's
  running system, its provider's rescue system, UMP's rescue system
  (the version file, the word of the entry script's arguments, the
  script's markers and exit statuses, the runner, the installer run
  attached, the record) and the installed system (the administrator's
  login and what `Verify` asks). Each has
  its own Ed25519 and ECDSA host keys and its own authorized keys; each
  boot of a rescue system makes new host keys, and the installation the
  new system's, which go into the record. `Dial` routes the machine's
  address to it: give it as the `Dial` of the installation or the
  entry.
- **`Provider`** wraps a machine as its provider: `Rescue`, `Power`,
  `KeyRegistrar`, `KeyRemover`, `RescueHostKeyReporter`,
  `RescueRebooter` and `DiskRescue`. `Report` says how an arm reports the
  rescue system's host keys: as Hetzner Robot does (MD5, ECDSA before
  Ed25519; the zero value), as SHA256, in a form nothing reads, for other
  keys, or not at all, as Hetzner Cloud. Its
  `RescueInfo` carries `PlantedPassword` and the keys it registered,
  also when the arm fails, so that a test checks the password appears
  nowhere the program writes. `RegisterKey` and `RemoveKey` refuse a key
  without an MD5 fingerprint to find it by, and `RegisterKey` refuses one
  that the account does not have when its `Data` is missing, as at
  Hetzner. `Fail` makes the next call of a method fail: an `APIError` of
  429 or 403 before the action, or `ErrActionAccepted` after it.
- **A program's own fake of its provider** (a fake API) drives the
  machine from outside instead: `Arm` arms the rescue system and
  returns the host keys it will show, for the fake to report, and
  `Disarm`, `Armed`, `Reset`, `PowerOn`, `PowerOff` and `Power` do the
  rest. A reset or a power-on boots the armed rescue system once (the
  arm is used up), else the disks; a boot refuses a few dials first.
- **`Options`** are the knobs: the image's version, and an image
  without the runner; the outcomes of the entry script and of the
  installer (refused, failed, a fetch that failed, a lost connection),
  with the lines `install.sh` has for each, `==> writing begins` among
  those of one that wrote;
  how long a detached run takes; a record without keys; a reset that
  does not take; a server that starts its disks although the rescue system
  is armed (`RescueDoesNotStart`: with `Off`, nobody knows the key of what
  answers); what the rescue system says of its `/` (`RescueRoot`: in
  memory, on a disk of its own, or nothing); the running system's port;
  UMP's rescue system without a word (`NoWord`, as an entry script that
  passes none on leaves it) or with another one (`OtherWord`, as a system
  that somebody else loaded).
  `Exec` answers the commands the machine does not know, such as a
  program's own script in the provider's rescue system.
- **The wipe:** the provider's rescue system knows the wipe script by
  its first line and answers it as `Options.Wipe` (a `WipeAnswer`) says:
  the disks it reports (`DefaultDisks`, an NVMe SSD and a hard disk,
  when none are given) and its exit status (0; 1 with the disks whose
  `Signatures` is `failed`; 2, a refusal with its `Reason`, which
  changes nothing), or a connection that drops half-way (`Drop`). A
  wipe that ran leaves nothing to boot on the disks.
- **The erase:** the provider's rescue system plays `Erase` and
  `StopErase` too, on the disks of `SetDisks`. `Options.Erase` (an
  `EraseAnswer`) says how many calls after the first one find it running
  (`Looks`; none when zero, and below zero it never ends by itself), why it
  is refused (`Refuse`), which disks cannot be erased (`Fail`), and that a
  disk does not come to the end of a write (`Stuck`), so that `StopErase`
  fails. A reset ends the erase that runs, as the server does.
- **The disks:** every system answers the look of `install.Survey` from a
  description in the shape of a `Survey`. `SetDisks` sets it,
  `DefaultSurvey` is what a machine has that nobody set
  (`DefaultDisks`, with Ubuntu on the first), and `Disks` says what is
  there now: the installer and the wipe change it. A test changes the
  disks between two looks with `SetDisks`, and takes one out with
  `LoseDisk`. A description that a look could not say again is refused,
  such as snapshots, caches and things that need others elsewhere.
  `Options.OldInstaller` is an installer that does not know `--checked`
  and `--keep-data`, whatever the storage says; `Options.OldSystemStarts`
  starts the old system after an installation.
- **Keeping the data:** with an old system in the description the
  installer makes its plan for `--keep-data` from it, and does what the
  plan says when it is confirmed. `LVMSurvey` is such a server: Debian 12
  on LVM, and a volume group `data` on two more disks. `Options.Plan`
  changes a plan before it is written, to plan what nobody decided. A
  shutdown of the running system takes `Options.ShutdownTime`
  (`SystemStopping`, then `SystemHalted`), and is the effect `shutdown`. A
  server that is halted or off answers nothing, and a connection to it
  runs out of time. `Provider.RescueReboots` is true where the machine
  reboots as it is armed (`Provider.ArmReboots`). The rescue system is on
  there until `DisableRescue`, which resets the machine too. Subvolumes and
  locked containers are not played.
- **Talos:** `NewTalos` makes a cluster with an authority of its own, and
  `Options.Talos` takes it. Its `MachineConfig` is a file for the
  installation, with `PlantedToken` in it, so that a test checks that this
  appears nowhere the program writes. `Answer` says what answers on port 50000
  after the installation: Talos with its certificate (the zero value,
  `TalosConfirmed`), nothing (`TalosSilent`), a Talos without a configuration
  (`TalosOpen`) or of another cluster (`TalosOtherCluster`), a server that
  shows the right certificate without its key (`TalosReplay`), one that
  speaks no TLS or says nothing (`TalosNoTLS`, `TalosHangs`), or a disk that
  does not start (`TalosNoTable`). SSH does not answer then. `Files` is what
  UMP's rescue system has in memory of what the program sent: the installer of
  the fake leaves it, as one does that was killed, so that a test sees who
  removes it. Of a mirror a look sees the array over the two disks, `boot`, and
  unknown bytes in it. The storage of the test says what the installer can do,
  so its `capabilities.json` needs `talos-mirror`.
- **What a test reads:** the side effects in order (`Effects`: arm,
  disarm, shutdown, reset, power-on, power-off, entry, install, reboot,
  wipe, erase), the specification the installer got (`Spec`), and each system's
  host keys (`HostKeys`). `Record` hands the machine the program's last record of
  the checkpoint; from then on, a side effect that comes without its
  record ahead of it is listed in `Problems` (a wipe and an erase need
  `wipe.started` at `in-rescue`).

installtest does not import `pkg/install`, so the library's own tests
use it as well.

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
- **`ErrNotCovered`**, **`ErrWaited`**, **`ErrNoMemory`**,
  **`ErrFetch`**, **`ErrRefused`**, **`ErrFailed`**,
  **`ErrStillRunning`**, **`ErrNoHostKey`**, **`ErrLookAtServer`**,
  **`ErrOwnSystem`**, **`ErrNoAnswer`**, **`ErrArmedBefore`** and
  **`ErrCheckpoint`** (`pkg/install`) come from
  the installation's steps, the entry into the provider's rescue system
  and the wipe and the [erase](#erasing-disks) of the disks, and
  **`ErrConnectionLost`**, **`ErrAuth`** and **`ErrOutputTooLong`** from
  its transport as well. The installer's `ErrRefused` says that nothing
  was written to the disks. The wipe's are `ErrRefused` (nothing changed),
  `ErrFailed` (signatures left on the disks it names, another exit
  status, or output it cannot read), `ErrConnectionLost` (call again),
  `ErrCheckpoint`, and `ErrAuth` from its login (nothing changed).
  `enter-provider-rescue` ends with `ErrRefused` where a server whose data
  is kept was not shut down: it was not reset, except where the provider
  rebooted it as it armed its rescue system and does not implement
  `RescueRebooter` (the error says so).
  Where [another system than the rescue
  system](#is-it-the-rescue-system) answers, these tell the ends apart:

  | The end | `ErrWaited` | `ErrLookAtServer` | `ErrOwnSystem` | `ErrNoAnswer` |
  |---|---|---|---|---|
  | the wait for the rescue system: a system that runs from a disk | yes | yes | yes | |
  | the same, and the provider could not say whether its rescue system does | yes | yes | | yes |
  | the same wait: the host key of the system that ran before. It may be a rescue system; `AskRoot` asks it | yes | yes | | |
  | the same wait: FreeBSD, at once | | yes | yes | |
  | the same wait: a system that did not say what it runs from | yes | | | yes |
  | the same wait: a host key that is none of those the provider reported (Hetzner Robot); it matches `provider.ErrHostKeyMismatch`. Nothing logged in to it, and it may be the server's own system: `AskRoot` asks it before a reset | yes | | | |
  | the same wait: nothing let the program in | yes | | | |
  | `LoadImage`: a system that runs from a disk | | yes | yes | |
  | `LoadImage`: it, or the provider, did not say | | | | yes |

  Nothing was changed on the server in any of these. After `ErrNoAnswer` the
  same call may be made again.
  With a [decision about the disks](#installing-with-a-decision) there
  are three more: **`ErrChanged`** (beside `ErrRefused`; `*DisksChanged`
  says what is different; that call wrote nothing, but an earlier run may
  have: `Checkpoint.MayHaveWritten` says so), **`ErrStorage`** (the
  storage did not say whether its installer is new enough) and
  **`ErrOldSystem`** (beside `ErrWaited`: the server started the system
  that it ran before).
  With [Talos](#talos) there are five more: **`ErrNeedsMachineConfig`** (the
  installation has no `MachineConfig`), **`ErrMachineConfigNetwork`** (beside
  `ErrNotCovered`: its network leaves the server without its address),
  **`ErrNotInStorage`** (beside `ErrNotCovered`: the storage does not have this
  version of Talos for the machine), **`ErrTalosOpen`** (Talos runs without
  a configuration, and takes one from anyone) and **`ErrUnconfirmed`** (beside
  `ErrWaited`: a worker is installed, and nobody can ask it yet).
  They are wrapped; test with `errors.Is`. See [the
  installation](#the-installation) and [wiping disks](#wiping-disks).
- **`ErrNotInMemory`**, **`ErrInstallerRunning`** and
  **`ErrNotLinux`** (`pkg/disks`) come from `Parse`: the script refused
  to look from a system that is no rescue system, while ump installs a
  system there, or where Linux does not run. Test with `errors.Is`. See
  [what is on the disks](#what-is-on-the-disks).
- A machine whose `ID` the provider cannot read (not a number where the
  provider numbers its servers) is refused before any request, with a
  plain error.

## Stability

The library is versioned with ump: the module's release tags are its
versions, and there is no separate promise for it. ump is not at 1.0
yet, so a release can change these names, and the profile format with
them; its release notes say how. Pin a version in `go.mod` and update
deliberately. What `pkg/provider`, `pkg/profile`, `pkg/install` and
`pkg/disks` do not export is not part of the library, even where ump's
own packages have it. A checkpoint carries its `format`: a version that
changes it says so in its release notes, and reads the formats before it
or refuses them with `ErrCheckpoint`. A `Survey` carries a `format` as
well: one with another format than this version's `disks.Format` counts
as not looked at (`Word` is `NotLooked`).

New in v0.15.1. Nothing that was there changed its name, and there are no
new names.

In `pkg/install`, [`Erase`](#erasing-disks) reads every byte of a disk that it
discarded, and overwrites what is not empty. v0.15.0 read some places only, and
called a virtual disk done that still had something elsewhere. Its discard leaves
29 blocks of 64 KiB on a full disk of 38 GiB at Hetzner Cloud, each at the end of
a GiB. So a disk that took a discard from v0.15.0 is not proven empty. Where that
matters, and the disk has been empty since, enter the rescue system again with a
new checkpoint (`StartRescue`), which restarts the server, and erase the disk
with an empty record: it is overwritten as a whole then. Without the restart
nothing is erased: the rescue system still knows that v0.15.0 called the disk
done, and `Erase` takes that over. A disk that is in use again loses all that is
on it now. An erase takes longer now by the time that it takes to read such a
disk once, and `Done` begins at 0 again when the reading begins
(`EraseReadBack`). The record has the same format, and the storage needs nothing
new. An erase that v0.15.0 started, and that still runs, ends as v0.15.0 has it.

In `pkg/install`, [`Wipe`](#wiping-disks) takes away first what starts the old
system, on all disks. Its refusals, its results and the checkpoint are as they
were, and the storage needs nothing new for it.

`first` in the layout of [Talos](#talos) is the first disk of 10 GB or more.
Before, it was the first of 4 GiB or more, and Talos does not go on one of less
than 10 GB: such a server was refused although its next disk would do. The
library gives the installer the disk by its name, so every `install.sh` with the
feature `talos` takes the one that the library says, or refuses it. Where no
disk has 10 GB, the library refuses it itself (`ErrRefused`).

New in v0.15.0. Nothing that was there changed its name.

In `pkg/install`, [Talos](#talos): `Installation.ProviderID`. A program that does
not set it installs as before, and its checkpoints are the same. v0.14.0 knows no
such ID, and refuses a checkpoint that was begun with one until the installer is
done (`ErrCheckpoint`). The storage needs nothing new for it.

[Talos on two disks](#talos-on-two-disks) as a mirror. In `pkg/disks`:
`Needs.Mirror`, `Survey.MirrorPairs`, `MirrorRoom` and `NoteApart`. In
`pkg/install`: `Installation.TalosMirror` and `MachineConfigInfo.Arrays`.

A program that sets neither `Needs.Mirror` nor `TalosMirror` installs as before,
and two disks for Talos are refused in the same words. No format changed. v0.14.0
reads the decision, the survey and the checkpoint of a mirror, and does not go
on with it, because the decision has two disks (`ErrNotCovered`). A mirror needs
a storage whose `install.sh` has the feature `talos-mirror`. In `pkg/disks`, a
look at a mirror whose disks are not in step has the note `NoteApart` where it
had `NoteMissing`, whatever system is on it, unless the system that runs has
mounted something of it. `Check` and `Targets` take an array over whole disks
for what an earlier attempt left, where its UUID is one of `Written.Tables` and
the disks hold nothing else.

[Erasing disks](#erasing-disks). In `pkg/install`: `Erase` and `StopErase`, with
`EraseJob`, `EraseState`, `ErasedDisk`, `ErasePhase` and its values,
`StepErase` and `MaxEraseRecord`. In `pkg/install/installtest`: `Options.Erase` with
`EraseAnswer`. `Wipe` is as it was, no format changed, and the storage needs
nothing new for it.

An installation over an old Talos that is cut off leaves none that is open to
everybody, where the storage has the `install.sh` of this version. No feature
names that; a storage with the feature `talos-mirror` has it.

New in v0.14.0. Nothing that was there changed its name.

In `pkg/install`, [Talos](#talos): `Installation.MachineConfig` with the type
`MachineConfig`, `Installation.NetworkFromConfig`, `ReadMachineConfig` with
`MachineConfigInfo`, `AcceptUnconfirmed`, `ErrNeedsMachineConfig`,
`ErrMachineConfigNetwork`, `ErrNotInStorage`, `ErrTalosOpen` and
`ErrUnconfirmed`, `CheckpointFormatTalos`,
`Checkpoint.Talos` (`TalosCheckpoint`) and `System.Unconfirmed`. In
`pkg/install/installtest`: `Options.Talos` with `Talos`, `NewTalos` and
`TalosAnswer`, `PlantedToken` and `Machine.Files`.

A program that sets none of these installs every other system as before, and its
checkpoints are the same. The installer's specification is for root alone in
UMP's rescue system now, whatever is installed. For Talos without a machine
configuration `Check` and `Start` end with `ErrNeedsMachineConfig` where v0.13.1
had `ErrNotCovered`. Talos needs a storage whose `install.sh` has the feature
`talos`, and that has the version for the machine. A checkpoint of Talos has
format 3 from its first step to its last: v0.13.1 refuses it (`ErrCheckpoint`)
and changes nothing. In `pkg/disks`, `Survey.DecideFor` for Talos refuses more
than one disk for the system. `Builtin()` and the storage's index have two
profiles more, `talos-1.15` and `talos-1.14`, the first ones with something in
`Needs`.

In `pkg/disks`, [names of disks](#the-same-disk-the-same-thing):
`Options.DisksOnly` with `FromDisks`, `Survey.Named`, `Survey.InMemory`,
`Disk.Same`, `Disk.Path` and `Disk.Links`. `ump server reinstall` compares the kernel's names in
`--disks` with them. An installation of the library with such names in
`Spec.Disks` does what it did.

New in v0.13.1. Nothing that was there changed its name, and there are no
new names.

In `pkg/install`, a call returns a second or two after the end of its context
at the latest, whatever the server does ([the SSH
transport](#the-ssh-transport)). In v0.13.0 a server that breaks the SSH
protocol on purpose could hold `Run` and `Output` for good, and with them
`AskRoot`, `Survey` and every step of an installation. `Run` writes nothing to
stdout and stderr once it returned, where a command that the context left could
still write before. In `pkg/provider`, `EnableRescue` for a Linode instance ends
in the same way: it did not when Linode's console gateway stopped answering. It
gives up after the 5 minutes that it has for the console.

The library needs `golang.org/x/crypto` v0.61.0, where v0.13.0 needed v0.58.0:
there a server whose host key was accepted could end the whole program with a
panic in `Dial`. The new version knows no DSA keys any more: a server that has
no other host key cannot be logged in to, and a DSA key among the `Keys` is
refused.

Two changes concern ump itself. The iPXE scripts of [`ump pxe`](pxe.md) end in
`exit 1` where a machine is to start from its disk, so that UEFI does not stop
in its menu. A build of the [rescue image](../images/rescue/README.md) or of a
[base image](../images/base/README.md) never removes the UEFI boot entries of
the machine it runs on.

New in v0.13.0. Nothing that was there changed its name.

In `pkg/provider`: `KeyRegistrar` with `RegisteredKey`, which registers a
key at the account without a rescue system. In `pkg/install/installtest`:
`Provider.RegisterKey`; `Provider.RemoveKey` refuses a key without an MD5
fingerprint, as Hetzner does.

A system that runs from a disk is not taken for the provider's rescue
system ([is it the rescue system](#is-it-the-rescue-system)). In
`pkg/provider`: `DiskRescue`, which a program's wrapper has to pass on for
OVHcloud's instances. In `pkg/install/installtest`:
`Options.RescueDoesNotStart` and `Options.RescueRoot` with `Root`, and
`Provider.InDiskRescue`. The survey of the disks (`pkg/disks`) refuses two
more systems as not in memory: an overlay with a layer on a disk, and a `/`
in memory with `/usr` or `/nix` on a disk. That second one does not apply to
UMP's own rescue system, where the installer of a NixOS mounts the new
system's `/nix`. `EnterRescue` at `in-rescue` returns at once, as before: a
checkpoint that v0.12.0 brought there was not asked the question.

In `pkg/install` besides: `ErrOwnSystem` and `ErrNoAnswer`, which tell that the
server runs its own system, and that a system did not say what it runs from
([errors](#errors)); `AskRoot` with `RootAnswer` and `RootPlace`
(`RootUnknown`, `RootInMemory`, `RootOnDisk`), the question on its own. A wait
keeps what a system said of itself, or its host key, when later tries only
fail, and says so at its end; whether `WaitImage` and `Verify` go back to the
step before is decided by what answers then, as in v0.12.0. The last try has 15
seconds at least, where v0.12.0 gave it what was left, or one second: a call
with a short wait may take [that much longer](#the-steps). The texts of
`ErrLookAtServer` and of the errors around it say "start over" where they named
`Checkpoint.Restart`, for a program shows them to people.

New in v0.12.0. Nothing that was there changed its name.

[Keeping the data](#keeping-the-data). In `pkg/disks`: `WayKeep`, `Keep`,
`KeepWish`, `Mount`, `NeedsUnlock`, `Decision.Keep`, `Wish.Keep`,
`Item.At`, `Written.Places`, `Needs` and `Survey.DecideFor`,
`Decision.Covers` with `KeepPlan` and `ParseKeepPlan`,
`Decision.Replaced`, the differences `DiffPlan` and `DiffNotMounted`, and
of a `System` its `Subvol`, its `Mounts` (`SystemMount`), `Scratch` and
`ScratchNames`. In `pkg/install`: `Installation.Planned`, `RunningUser`
and `RunningHostKey`, `Waits.Shutdown` and `Waits.Quiet`, `PhaseShutdown`,
`Rescue.Halted`, `Rescue.Down` and `Rescue.EarlierHostKeys`, and `Plan`,
`Root` and `Places` of `CheckedDisks`. In `pkg/provider`:
`RescueRebooter`. In `pkg/install/installtest`: `LVMSurvey`, `Options.Plan`,
`Options.ShutdownTime`, `SystemStopping`, `SystemHalted` and
`Provider.RescueReboots`; a machine that is off lets connections run out
of time, where v0.11.1 refused them, an arm changes the keys of the next
rescue system alone, and with `Provider.ArmReboots` the rescue system is on
until `DisableRescue`, which resets the machine, where v0.11.1 had it used
up by the boot. It needs a storage whose `install.sh`
has the feature `keep-plan` as well. A version that does not know the phase
`shutdown` refuses such a checkpoint (`ErrCheckpoint`), and changes nothing.
With every way, `Reboot` leaves a server alone that was started from its disks
since the installer was done, by somebody or by the provider as its rescue
system was disarmed (OVHcloud's instances). It has to show a host key the
checkpoint knows as the new system's or the old one's, within `Waits.Down`; with
the way `keep`, any key does where one of these is not known. v0.11.1 had the
provider reset it. A server that answers nothing for so long is reset still, and
a `DiskBooter` reboots every server as before.

New in v0.11.1. Nothing that was there changed its name.

The package `pkg/disks`, and `install.Survey` ([what is on the
disks](#what-is-on-the-disks)).

Installing with a [decision about the
disks](#installing-with-a-decision), in `pkg/install`:
`Installation.Disks`, `Half`, `Surveyed`, `StorageClient` and
`CheckStorage`; the step `check-disks` (`StepCheckDisks`, `CheckDisks`);
`Checkpoint.Disks` and `Checkpoint.Written`; `CheckpointFormatDisks`, the
format of such an installation's checkpoints, which v0.11.0 refuses;
`DisksChanged`, `ErrChanged`, `ErrStorage` and `ErrOldSystem`. In
`pkg/profile`, `Spec` has `Erase`, `Expect` and `TableGUIDs`, which only
the installation fills: it replaces what a program puts there. In
`pkg/install/installtest`: `SetDisks`, `Disks`, `LoseDisk`,
`DefaultSurvey`, `Options.OldInstaller` and `Options.OldSystemStarts`.
A program that sets no `Disks` installs as before, with any installer;
one that does needs a storage whose `install.sh` has the feature
[`checked`](../install/README.md#what-an-installer-can-do).

In `pkg/install`: `Checkpoint.ImageWord`, `HostKeys.ImageProved` and
`Installation.RequireProvedImage`, and in `pkg/install/installtest`
`Options.NoWord` and `Options.OtherWord` ([host keys on the
way](#host-keys-on-the-way)). A program that sets none of them installs
as before, with UMP's rescue system checked by its word.
`install.Start` refuses Talos with `ErrNotCovered`.

Also in `pkg/install`:

- `Checkpoint.Wrote` (`wrote` in the JSON; the format stays 1, and
  v0.11.0 ignores it) and `Checkpoint.MayHaveWritten`.
- An installer that ends with status 2 after it wrote, or after a run
  that wrote, is `ErrFailed`, not `ErrRefused`. `ErrRefused` covers every
  end before the first write, where v0.11.0 had `ErrFailed` for a
  manifest that could not be fetched: the installer that the storage
  serves says so by its status.

In `pkg/profile`:

- `Published.Needs` and the constant `NeedsMachineConfig`;
- the family `talos` of `Family` and `Published.Family`. A program that
  handles the families one by one meets it when a storage lists a
  profile for Talos, and has to refuse a family it does not know;
- the part type `image` of a `Layout`, and `Layout.IsImage`. The
  published `layouts.yaml` has none, since v0.11.0 and older refuse it:
  the profile `talos-1.14` holds its layout itself;
- `Layout.Validate`, and with it the check of a profile, refuses an
  `ext4`, `xfs`, `btrfs` or `vfat` part without a mountpoint, which no
  installer could install.
