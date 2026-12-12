<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# The provider library

ump's provider layer is a Go library as well: the package
`github.com/ofzhur/ump/pkg/provider`, for programs other than the CLI
that list and control the servers of provider accounts, such as an
inventory service or a Kubernetes controller. It is the code the CLI
runs, not a copy: its names are aliases of ump's own, so a provider
fixed for the CLI is fixed for the library.

```go
import (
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
  [below](#capabilities)).
- **Errors:** `APIError`, `IsNotFound`, `ErrHardwareUnknown`,
  `AcceptedError`, `ErrActionAccepted`, `FieldError` and
  `UnknownTypeError` (see [errors](#errors)).

What the CLI does around the providers is not in the library: the
configuration file and its secret references, the home and its state,
the listing cache, the rescue image and the installation. The library
reads no file, no home and no environment.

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
(the Robot provider its last listing, its reverse DNS entries and the
product catalog), which saves requests against APIs that count them.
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
`PowerOff`, `EnableRescue`, `DisableRescue`) act at once: the library
asks no questions, so a program that needs a confirmation asks for it
before the call.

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
- **`*FieldError`** and **`*UnknownTypeError`** come from `Build`.
- A machine whose `ID` the provider cannot read (not a number where the
  provider numbers its servers) is refused before any request, with a
  plain error.

## Stability

The library is versioned with ump: the module's release tags are its
versions, and there is no separate promise for it. ump is not at 1.0
yet, so a release can change these names; its release notes say how.
Pin a version in `go.mod` and update deliberately. What `pkg/provider`
does not export is not part of the library, even where ump's own
packages have it.
