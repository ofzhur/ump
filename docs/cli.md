# CLI

Everything happens to servers: `ump server ...` lists, shows, installs and
controls them, `ump ssh` logs in, `ump config isp` sets [provider
accounts](providers.md) up, and `ump config os`, `disk-layout` and
`firewall` manage the [profiles](profiles.md), [disk
layouts](disk-layouts.md) and [firewalls](firewalls.md). `ump --help`
and `ump COMMAND --help` say the same at the terminal.

## Conventions

- Servers are addressed by a **server reference**: `provider/id`, a
  provider ID, a name or an IP address (see
  [concepts](concepts.md#servers-and-references)). Several references
  can be given where it makes sense. Names need not be unique: `list`
  lists every match (with a note on stderr), commands that act on one
  server ask which one is meant on a terminal and otherwise fail with
  the candidates; `provider/id` and `--account` disambiguate.
- Every listing supports `-o table|wide|json|yaml`. JSON output is stable
  and meant for scripting.
- Destructive commands (reinstall, rescue, reboot, stop, delete) ask for
  confirmation on a terminal; `--yes` skips the question and is required
  without one.
- Global flags: `--config <file|dir>`, `--account <name>` (repeatable),
  `-v/--verbose` (log the API requests to stderr).
- UMP never prompts when stdin is not a terminal. It fails with exit
  code 3 and says what was needed.

## Overview

```
ump
├── server (s, srv)
│   ├── list (ls, l)  [ref...] [-o table|wide|json|yaml|name|ansible] [--no-headers] [--diff] [--since <t>] [--cached] [--refresh]
│   │                                                  all servers of all accounts (--account to restrict);
│   │                                                  what changed since the last listing; the cached listing;
│   │                                                  the Ansible inventory of the servers ump installed
│   ├── show (v, view) <ref>... [-o text|json|yaml]    everything the provider knows about a server
│   ├── disks        <ref> [--rescue [--yes]] [--folders] [-o table|json|yaml]   what is on a server's disks, without writing to them
│   ├── reinstall (install) <ref> [--profile <name|file>] [--layout <name>] [--firewall <name>] [--os <name>] [--hostname <name>] [--private-network <list>|none]... [--private-ip [<network>=]<addr>]... [--user <name>[:<key>,...]]... [--userdata <list>]... [--ssh-key <ref>]... [--set <field>=<value>]... [--ipv6] [--mitigations] [--disks <list>] [--timezone <zone>] [--storage <url>] [--group <list>]... [--hosts <pattern>] [--playbook <list>]... [--no-provision] [--via auto|direct|provider] [--keep-data [--root <device>] [--keep-root] [--format <mountpoint>]...] [--machine-config <file> [--network-from-config] [--erase-all]] [--unattended [--no-wait [--armed-for <d>]]] [--dry-run] [--no-reboot] [--yes] [-o json|yaml]
│   ├── multiinstall (parallel-install) <ref>... | --plan <file> [reinstall's flags of a server] [--parallel <n>] [--hosts <pattern>] [--playbook <list>]... [--no-provision] [--unattended [--no-wait [--armed-for <d>]]] [--dry-run] [--yes] [-o json|yaml]
│   │                                                  several servers at once, each as reinstall does, then one provisioning run
│   ├── rescue       <ref> [--image <url>] [--via auto|direct|provider] [--no-image] [--ssh-key <ref>]... [--no-reboot] [--no-wait] [--no-connect] [--force] [--yes] [-- command]
│   ├── unrescue     <ref> [--reboot] [--wait] [--yes]
│   ├── reboot       <ref> [--hard|--power-cycle] [--wait] [--yes]
│   ├── start        <ref> [--wait]
│   ├── stop         <ref> [--hard] [--yes]
│   ├── rename       <ref> <new-name> [--force]        set the name at the provider (hostname at the next install)
│   ├── rdns (ptr)
│   │   ├── get      [ref...] [-o table|json|yaml]     reverse DNS entries of servers' public addresses
│   │   ├── set      <ref> [ptr-name] [--ip <addr>]    set the PTR of the primary IPv4 (or --ip); default: the server name
│   │   └── delete   <ref> [--ip <addr>]               remove the PTR
│   ├── set          <ref> [--profile <name> | --clear] [--price <amount> [--currency <cur>] [--period month|hour] | --clear-price] [--attr k=v]... [--unset-attr k]... [--group <list>]... [--ungroup <list>]... [--private-network <list>|none]... [--private-ip [<network>=]<addr>]...
│   │                                                  what ump remembers about a server: profile, price, your attributes, groups, private addresses
│   ├── add (a, new) <name> --ipv4 <addr> [--ipv6 <addr>] [--location <s>] [--product <s>] [--kind bare-metal|cloud] [--note <s>]
│   │                                                  a server by hand, without a provider API (account "manual")
│   └── remove (rm, d) <name> [--yes]                  forget a server added by hand
├── provision        [--hosts <pattern>] [--playbook <list>]... [--yes] [-o json|yaml] [-- ansible-args]
│                                                      the playbooks of the infrastructure repository on the fleet, after recording the unattended installations that ended
├── ssh              <ref> [--user <name>] [--staging] [-- command]
├── config (c, cfg)                                    each entity prints its help when called bare
│   ├── isp (i, provider, account)                     the accounts
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the accounts: type, servers, settings, where the secrets come from
│   │   ├── get      (g, show) <name> [-o json|yaml]   one account: type, settings, where its secrets come from
│   │   ├── types                                      provider types and their settings
│   │   ├── add      (a, new, create) [<type> <name> --set k=v ...]   the wizard on a terminal: type, name, credentials, test; with arguments the non-interactive form (CI, agents)
│   │   ├── edit     (e) [<name>]                      that account alone in your editor, or the whole configuration file; checked afterwards
│   │   ├── remove   (rm, d, delete) <name>
│   │   └── test     (t) [<name>...]                   check credentials and API access
│   ├── os (o, profile)                                the profiles
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the profiles in ~/.config/ump/profiles
│   │   ├── get      (g, show) <name>                  print one
│   │   ├── create   (c, new, add) [<name>] [--from <name>]   the wizard on a terminal (name, image, layout, firewall, users, ...); --from copies one
│   │   ├── edit     (e) <name>                        your editor, then a check
│   │   ├── delete   (d, rm, remove) <name> [--yes]
│   │   ├── update   (up)                              refresh the published profiles and entries; yours are kept
│   │   └── default  (def) [<name>]                    show or set the default profile
│   ├── disk-layout (dl, layout)                    the named layouts of layouts.yaml
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the layouts, with their parts and whether they are valid
│   │   ├── get      (g, show) <name>                  print one
│   │   ├── create   (c, new, add) [<name>] [--from <name>]   copy one into the file and open it in your editor; asks on a terminal
│   │   ├── edit     (e) [<name>]                      that layout alone in your editor, or all of layouts.yaml; checked afterwards
│   │   └── delete   (d, rm, remove) <name> [--yes]
│   ├── firewall (fw)                               the named firewalls of firewalls.yaml
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the firewalls, with their policy and what they allow
│   │   ├── get      (g, show) <name>                  print one
│   │   ├── create   (c, new, add) [<name>] [--from <name>]   copy one into the file and open it in your editor; asks on a terminal
│   │   ├── edit     (e) [<name>]                      that firewall alone in your editor, or all of firewalls.yaml; checked afterwards
│   │   └── delete   (d, rm, remove) <name> [--yes]
│   ├── network (net)                               the named private networks of networks.yaml
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the networks, with their CIDR, addresses and reserved ones
│   │   ├── get      (g, show) <name>                  print one
│   │   ├── create   (c, new, add) [<name>] [--from <name>]   copy one into the file and open it in your editor; asks on a terminal
│   │   ├── edit     (e) [<name>]                      that network alone in your editor, or all of networks.yaml; checked afterwards
│   │   └── delete   (d, rm, remove) <name> [--yes]
│   ├── user (u)                                    the named users of users.yaml
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the users, with sudo, shell, keys
│   │   ├── get      (g, show) <name>                  print one
│   │   ├── create   (c, new, add) [<name>] [--from <name>]   copy one into the file and open it in your editor; asks on a terminal
│   │   ├── edit     (e) [<name>]                      that user alone in your editor, or all of users.yaml; checked afterwards
│   │   └── delete   (d, rm, remove) <name> [--yes]
│   ├── userdata (ud)                                  the named userdata of userdata.yaml: what runs in a new system before its first boot
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the entries, with type, lines and whether they are valid
│   │   ├── get      (g, show) <name>                  print one
│   │   ├── create   (c, new, add) [<name>] [--from <name>]   copy one into the file and open it in your editor; asks on a terminal
│   │   ├── edit     (e) [<name>]                      that entry alone in your editor, or all of userdata.yaml; checked afterwards
│   │   └── delete   (d, rm, remove) <name> [--yes]
│   ├── pxe (px)                                       the machines ump boots over the network (pxe.yaml), and their sites
│   │   ├── list     (ls, l) [-o wide|json|yaml]       the machines, with site, MAC, status, profile, address and when a PXE server saw them
│   │   ├── get      (g, show) <name> [--merged]       print one, or with the values of defaults and of its site
│   │   ├── create   (c, new, add) <name> --mac <mac> [--site <s>] [--mode local|rescue|install] [--set <k>=<v>]   add one; in your editor on a terminal without --mac
│   │   ├── edit     (e) [<name>]                      that machine alone in your editor, or all of pxe.yaml; checked and applied afterwards
│   │   ├── delete   (d, rm, remove) <name> [--yes]    from pxe.yaml, the state and its site
│   │   └── apply    [--yes]                           check pxe.yaml, render what the PXE servers of each site serve, arm the standing installations
│   ├── state (st)                                     the state backend: the local directory, or one shared by a team
│   │   ├── view     (v, show)                         which backend, the mirror, what the state holds
│   │   ├── setup    (configure, edit)                 the wizard on a terminal: pick a backend, migrate the state there
│   │   ├── set      --url <url> [backend flags]       point ump at a backend as it is
│   │   ├── migrate  --to <url> [backend flags] [--force]   copy the state there and point ump at it
│   │   ├── clear                                      the local directory again
│   │   ├── pull | push [--force]                      the mirror and the backend, by hand
│   │   ├── test     (t)                               does the backend answer?
│   │   ├── locks                                      the locks held: the servers', the fleet's
│   │   └── unlock   <server>|fleet                    release one
│   └── key (k)                                        UMP's own key and the named keys
│       ├── list     (ls, l) [-o wide|json|yaml]       ump and the named keys, with fingerprints; wide adds the public key lines
│       ├── get      (g, show) [<name>] [-o json|yaml]   a public key with its fingerprints: ump (UMP's own, the default) or a named one
│       ├── add      (a, new, create) [<name>] (--file <f>|--line <l>|--agent)   keep a public key under a name; asks on a terminal
│       ├── edit     (e) [<name>]                      that key alone in your editor, or all of keys.yaml; checked afterwards
│       ├── remove   (rm, d, delete) <name>
│       └── roll     [--no-servers] [--drop-old] [--yes]  a new key pair for UMP; every server ump installed gets it and loses the old one
├── pxe                                                the PXE server of a site, and what the PXE servers see
│   ├── serve        [--site <name>] [--http <addr>] [--url <url>] [--tftp <addr>] [--ipxe-dir <dir>] [--data <dir>] [--cache <dir>] [--poll <d>] [--install-timeout <d>] [--check]
│   │                                                  the PXE server: chain mode, the rescue system, unattended installations, optional read-only TFTP of the iPXE binaries
│   ├── status       [name|mac...] [--unknown] [--log <name>] [-o table|wide|json|yaml]   the servers of each site, the machines and their last boots
│   ├── disarm       <name>... [-o json|yaml]          take an armed network boot back
│   └── unit         [--check] [--exec <path>]         the server's systemd unit (or its check's), as the packages install it
├── completion
└── version
```

## `ump server list`

```
ump server list [NAME|ID|IP|PROVIDER/ID ...] [--account <name>...]
                [-o table|wide|json|yaml|name|ansible] [--no-headers]
```

Lists dedicated servers and cloud instances from every configured account
(`--account` restricts it), queried in parallel. Positional arguments
select single servers by name, provider ID, IP address (an address inside
the machine's IPv6 prefix matches too) or `provider/id`. An account whose
API fails is reported on stderr, the others are still listed, and the exit
code is 4. A reference that matches nothing gives exit code 1. A
server of the state that every account of its provider type, asked
completely, leaves out, and that the account which listed it before,
asked for it alone, no longer has, is gone: ump forgets it, with its
private addresses, and says so on stderr
([state](state.md#servers-gone-from-their-providers)); `--cached` and
a listing served from the cache forget nothing.

`-o json` is a plain array of machines with stable field names:

```json
[
  {
    "provider": "hetzner-robot",
    "account": "hrobot",
    "id": "123456",
    "name": "web-01",
    "kind": "bare-metal",
    "ipv4": "203.0.113.10",
    "ipv6": "2001:db8:1:2::/64",
    "location": "fsn1-dc7",
    "product": "AX41-NVMe",
    "status": "running",
    "labels": {"env": "prod"}
  }
]
```

`status` is the machine's power state where the provider tells it
(`running`, `off`), else the provider's own status, lower-cased
(`ready`, `cancelled`, `active`, ...); `location` is the datacenter or region,
lower-cased; `labels` are present where the provider has them. `os` is
the operating system ump installed last (`ubuntu-26.04`) and
`installed_at` when, from the [state](state.md); `<none>` in the table
for a server ump never installed. `groups` are the Ansible groups ump
put the server in, as in the inventory: `common` first, then those of
`--group` ([provisioning](provisioning.md)); none for a server ump never
installed. `profile` and `layout` are the profile and the disk layout of
that installation (`inline` when the profile carried its own layout).
`private_networks` are the server's addresses in its [private
networks](networks.md), in their order, each with the network and its
CIDR, and `private_network` and `private_address` those of the first;
the table has the addresses as `PRIVATE-IPV4`, right after `IPV4`
(comma-separated). `-o wide` adds the ID, IPv6, product, kind, profile,
layout and attributes columns (the ID right after the provider, the
profile and the layout after the groups); the price is in the default table; `-o name`
prints `provider/id` per line. `defaults.output` in the configuration
sets the default format. `price` comes from the provider's API where it
tells (Hetzner Cloud) or from `ump server set --price`; `attributes`
from `ump server set --attr`; see [inventory](inventory.md).

`-o ansible` prints the Ansible inventory of the servers ump installed
(the state has their installation), in the JSON of an inventory
script, for the inventory plugin `ofzhur.ansible.ump`: each server under
the hostname of its installation, in `common` and its groups, with the
variables of its host file (`ansible_host`, `ump_admin`, `ump_ref`,
`ump_os`, `ump_private_networks`, ...;
[provisioning](provisioning.md#ump-as-the-inventory)).
`--account`, references and `--cached` select as for the other
formats, and the exit code is the same. A server with
[Talos](talos.md) is not in it: Ansible has nothing to log in to there.
A server without an address or
a valid hostname, or whose hostname a later installation took, is left
out with a note on stderr; nothing else goes there but a server ump
forgot or kept although no listing has it, and what is wrong (the
plugin warns with them).

```json
{
  "_meta": {"hostvars": {"web-01": {"ansible_host": "203.0.113.10", "ump_admin": "ump", "ump_ref": "hetzner-robot/123456", "...": "..."}}},
  "all": {"children": ["common", "web"]},
  "common": {"hosts": ["web-01"]},
  "web": {"hosts": ["web-01"]}
}
```

All accounts are asked in parallel. On a terminal, the table is drawn
while they answer: each account's servers appear as soon as it answered,
with a line naming the accounts still being asked, and the finished
table replaces the drawing. In a pipe, with `-o json`, `yaml` or `name`
and with `-v`, the output is printed once, when every account answered.

### The listing cache and `--diff`

A listing a provider confirmed less than the cache TTL ago is served
from the cache without asking it: 5 minutes by default, `cache_ttl` in
the [configuration](configuration.md) or `UMP_CACHE_TTL` for one run
(`1m`, `30s`; `0` asks every time). The commands that look a server up
(`show`, `ssh`, `reboot`, `reinstall`, ...) use the cache the same way. A
command that changes a server (`reinstall`, `install`, `rescue`,
`unrescue`, `start`, `stop`, `reboot`, `rename`, `rdns set`) makes the
listings of its account ask the provider again, until 3 minutes after it
finished, because a provider shows some changes only after a while (a
server switched off runs on for a minute); adding, replacing or removing
an account drops its cached listing. `--refresh` asks the providers
anyway. A provider that does not answer (offline, its API down; a
connection must be up within 10 seconds) is listed from its last
listing in the cache, whatever its age, with a note saying when that
was; the exit code still says the account could not be listed (4). The cache lives in the home, so with a shared [state
backend](state.md) it is shared too: a listing or a change made by
someone else's ump counts here as well, and when two list at the same
moment the newer listing wins without a conflict being reported. A
change made in a provider's own console shows when the TTL ran out.

Every successful listing of an account (by `list`, `show` or `config isp
test`) is recorded under `~/.cache/ump/listings/<config>/<account>/`. A
new snapshot is written only when the listing changed, so the cache holds
the history of observed states (the newest 50 per account), and deleting
it is always safe.

```
ump server list --diff                  # since the previous listing
ump server list --since 7d              # since the state as of a week ago (also 12h, 2026-10-01, RFC 3339)
ump server list --cached [ref...]       # the last listing, however old, without any API call
ump server list --refresh               # ask the providers even when the cached listing is fresh
```

`--diff` lists the current servers, compares them with the previous
snapshot of each account and prints only what changed, with a `CHANGE`
column (`added`, `removed`, `changed`) and a `DETAILS` column naming the
changed fields (`status: ready → off`); removed servers show their last
known state. A one-line summary goes to stderr (`1 added, 0 removed, 1
changed, 3 unchanged since 2026-10-05 09:00 CEST.`), as does a note for an
account that has no earlier snapshot. `-o name` prints `+`, `-` or `~`
before each reference; `-o json` and `-o yaml` print a report:

```json
{
  "accounts": [{"account": "hrobot", "compared": true, "since": "2026-10-05T07:00:00Z"}],
  "changes": [
    {"change": "added", "machine": {"provider": "hetzner-robot", "id": "123457", "...": "..."}},
    {"change": "changed", "fields": ["status"], "before": {"...": "..."}, "machine": {"...": "..."}},
    {"change": "removed", "machine": {"...": "..."}}
  ],
  "unchanged": 3
}
```

The exit code does not depend on whether something changed; it is 4 when
an account could not be listed, as for a plain listing.

## `ump server show`

```
ump server show NAME|ID|IP|PROVIDER/ID ... [--account <name>...] [-o text|json|yaml]
```

Finds each server across the configured accounts with the same references
as `list`. A name that matches several servers is asked about on a
terminal (the question goes to stderr, so `-o json` output stays clean);
without a terminal the command fails with the candidates, and
`provider/id` or `--account` picks one. Prints the common fields followed
by everything the provider reports about it, grouped in sections:

| Provider | Sections |
|---|---|
| `hetzner-robot` | Contract (product, traffic, paid until, cancellation, storage box), Hardware (CPU, cores, memory, disks, architecture and the catalog's description of the product, from Robot's product catalog; none for a product the catalog does not list or describe), Addresses, Features (reset, rescue, VNC, ...), Power (state and reset types from `/reset`), Rescue (active, systems, authorized keys from `/boot/rescue`) |
| `hetzner-cloud` | Server (created, locked, rescue, backups, volumes), Type, Image, Location, Network (PTR records, floating IPs, private networks, firewalls), Traffic, Protection |
| `ovh` dedicated | Server, Location, Boot (boot option, root device, rescue mail), Addresses, Service (creation, expiration, renewal), Hardware (memory, CPU, disks, boot mode) |
| `ovh` instance | Instance (created, plan, billing), Flavor, Image, Addresses, Access (SSH key), Project |

A section whose extra API call fails is kept with an `error` field, so a
partial description stays honest. `-o json` and `-o yaml` always print an
array; each element has the machine fields of `server list` plus
`details`, a list of `{"name": ..., "fields": {...}}` with typed values
(sizes in bytes as numbers, booleans as booleans):

```console
$ ump server show web-01 -o json | jq '.[0].details[] | select(.name == "Power").fields'
{
  "state": "running",
  "reset_types": ["sw", "hw", "man"]
}
```

Exit codes: 1 when a reference matched nothing or was ambiguous without a
terminal, 3 when the question was left with `q`, 4 when a provider call
failed or an account could not be listed.

## `ump server rename`

```
ump server rename NAME|ID|IP|PROVIDER/ID NEW-NAME [--force] [-o json|yaml|name]
```

Sets the name the server is known by at its provider: the server name at
Hetzner Robot and Hetzner Cloud, the instance name of an OVHcloud Public
Cloud instance (OVHcloud dedicated servers cannot be renamed through the
API, and the command says so), the label at Linode and Vultr, the
droplet name at DigitalOcean (which also sets the droplet's reverse DNS
when the name is a fully qualified domain name).
The name is a label at the provider: the hostname of an installed
operating system does not change. UMP uses the provider name as the
machine name everywhere, including the hostname it sets when it installs
the machine, so the new name has to be a valid hostname (lower-case
letters, digits and hyphens, dots between labels).

A name that another listed server already has is refused, so that renames
do not create the duplicates that make references ambiguous; `--force`
renames anyway. The server reference is resolved like for `show`
(duplicates are asked about on a terminal). Without `-o` the result is
one sentence; `-o json` prints the renamed server as `list` would. Exit
codes: 1 for not found, ambiguous without a terminal, a name in use, or a
provider that cannot rename; 2 for an invalid name; 4 when the provider
refused.

Reverse DNS is not touched; see `ump server rdns set`.

## Reverse DNS: `ump server rdns`

```
ump server rdns get [NAME|ID|IP|PROVIDER/ID ...] [-o table|json|yaml]
ump server rdns set NAME|ID|IP|PROVIDER/ID [PTR-NAME] [--ip <address>] [-o json|yaml]
ump server rdns delete NAME|ID|IP|PROVIDER/ID [--ip <address>]
```

`rdns get` lists the reverse DNS (PTR) entries of servers' public
addresses: the primary IPv4 always, plus every other address of the
server that has an entry (an IPv6 address in the server's prefix, an
additional IP). `rdns set` sets the entry of the primary IPv4, or of the
address given with `--ip`, which must belong to the server; without a
PTR name the server's name is used, which is the convention: the machine
name is the hostname is the reverse DNS. A PTR name is a host name,
lower-case letters, digits and hyphens with dots between labels; a dot
at the end is dropped (the [provider library](library.md#reverse-dns)
checks names the same way). `rdns delete` removes the entry; Hetzner
Cloud then shows its default again.

Providers differ: Hetzner Robot and Hetzner Cloud accept any name;
OVHcloud checks that the name resolves to the address first, so create
the forward record before setting the PTR there, and so does Linode;
Vultr sets reverse DNS for instances, not for bare metal servers;
DigitalOcean has no reverse DNS API and derives it from the droplet name. Providers without
reverse DNS support are noted on stderr by `rdns get` and refused with
exit code 1 by `set` and `delete`. `ump config isp types` shows which
capabilities each provider type has.

## Power: `ump server reboot|start|stop`

```
ump server reboot REF [--hard | --power-cycle] [--wait] [--yes]
ump server start REF [--wait]
ump server stop REF [--hard] [--yes]
```

`reboot` asks the operating system to reboot (ACPI) unless `--hard`
resets the machine or `--power-cycle` cuts the power and switches it on
again; a server that is switched off is switched on instead. `stop` asks
the operating system to shut down unless `--hard` cuts the power. The
commands return when the provider accepted the action (Hetzner Cloud
actions are followed to completion); `--wait` then waits until SSH stops
answering and answers again (exit code 5 after 15 minutes, or the
`wait` of the [configuration](configuration.md); the line says the
limit and marks each minute waited). When the provider accepted the
action but following it failed, for example on the API's rate limit,
the error says so (`hetzner-cloud: action reboot was accepted, but
waiting for it to finish failed: ...`, exit code 4): the action may
have run, so look at the server before you run the command again.

Rebooting and stopping are disruptive: on a terminal they ask for
confirmation, without one they need `--yes` (exit code 3 otherwise), as
the [safety model](concepts.md#safety) says. Provider differences:
Hetzner Robot presses the power button for on and off and has no reset
for a switched-off server; OVHcloud dedicated servers know one reboot (a
hardware reset) and cannot be switched on or off through the API; Vultr
has one reboot and stops by halting (no ACPI shutdown in its API);
Linode has one reboot, and its shutdown powers off what does not stop
in time.

## Rescue: `ump server rescue|unrescue`

```
ump server rescue REF [--image URL] [--via auto|direct|provider] [--no-image] [--ssh-key REF]... [--no-reboot] [--no-wait] [--no-connect] [--force] [--yes] [-o json|yaml] [-- COMMAND...]
ump server unrescue REF [--reboot] [--wait] [--yes]
```

`rescue` brings the server into UMP's own rescue system, the Debian image
from [`images/rescue/`](../images/rescue/README.md) that runs from RAM
with the disks untouched, waits until it answers and hands the terminal
over to `ssh`, so you land in its root shell; exiting it returns to your
shell. With a command after `--`, the command runs there instead and its
exit status becomes ump's, which is the form for scripts and agents
(`ump server rescue web-01 --yes -- lsblk`). `--no-connect` prints the
`ssh` command instead, as does a terminal-less run without a command;
`-o json` prints the details (address, the way the server got there and
the image version, the provider's password where it issues one, the
host key fingerprints where it reports them, as text in `host_keys` and
read in `host_key_fingerprints`, the keys it registered at the provider
for this in `registered_keys`, the `ssh` command) without connecting.

`rescue` never erases a server. Where the provider has no rescue
system for ump (DigitalOcean, Vultr, servers added by hand),
the only way is the jump over SSH from the running system, and when
that jump fails nothing but the provider's console brings the server
back; so `rescue` refuses it with exit code 3 unless `--force` is
given (a server that already runs the UMP rescue system is connected
to either way), and stops with exit code 5 when the running system
does not let UMP in. Only `reinstall`, which erases the server anyway
and asks once, makes the jump without `--force` and may have the
provider rebuild the server first.

How the server gets there depends on what answers, and ump says so on
the way:

1. The server already runs the UMP rescue system: ump connects as it is.
2. The running system lets UMP in over SSH as root, or as a sudo user
   where root cannot log in (ump tries root, then the administrator of
   the profile set for the server, then `ump`, the default profile's),
   with UMP's own key (see [`ump config key`](#ump-config-key)) or your
   own keys: ump has
   the server fetch the entry script from the image's base URL and run
   it; the script downloads the image, carries the address, gateway,
   DNS, hostname and keys over and kexecs into it, with no reboot
   through the provider. The running system is not shut down; its file
   systems are synced and remounted read-only first.
3. Otherwise the provider's rescue system is enabled with UMP's key,
   the keys chosen with `ump config key rescue` and any `--ssh-key`
   references (registering keys the provider does not know yet), the
   server is reset into it, and once it answers ump reports it and loads
   the image from there the same way.

A server that runs [FreeBSD](oses.md#leaving-freebsd-again), or the
UMP FreeBSD rescue system an installation left it in, lets UMP in at
step 2 and still cannot take it: no kexec leads from FreeBSD into a
Linux. ump says so (`yes (FreeBSD 15.1-RELEASE, as ump with sudo); the
running system is FreeBSD, which cannot jump into the UMP rescue
system.`) and goes on with step 3. With `--via direct`, and where the
provider has no rescue system, it stops with exit code 5 and nothing
changed. The UMP rescue system is a Linux without ZFS: it reaches the
disks of a FreeBSD server, and cannot import its pool.

The same keys go into the UMP rescue system. With none but UMP's, a
boxed warning comes first; see [keys in rescue
systems](keys.md#keys-in-rescue-systems).

The terminal is handed over only once the UMP rescue system answers with
its version. `--via direct` or `--via provider` forces one way (the
first fails when there is no root access instead of rebooting the
server); `--no-image` stops in the provider's rescue system, for the
provider's own tools such as `installimage`. The script and the image
come from the base URL in the configuration (`staging.image`, default
the image published for this project) or `--image`; the server must
reach it, and [`images/rescue/README.md`](../images/rescue/README.md)
says what to serve there for a storage of your own.

`--no-reboot` only arms the provider's rescue system for the next boot,
`--no-wait` returns right after the reset; both stop at the provider's
rescue system and print the `ssh` command for later. Rescue systems have
a fresh host key every boot. ump takes it at a first login, pins it for
the run, and checks it where it can: the provider's rescue system by the
fingerprints the provider reports (Hetzner Robot), UMP's by a word it
was loaded with. Where nothing reports one (Hetzner Cloud) the plan says
that the first key is believed ([host keys of rescue
systems](keys.md#host-keys-of-rescue-systems)). A system that does not take
UMP's key after the reset is looked at again for a minute and a half, and
then reported together with the commands to load the image by hand. It may
be a rescue system that only issues a password, or the server's own system
again: where the provider reported no host key, compare the one in the
message with the server's console before you run them. Every
wait prints its limit (15 minutes unless `wait` in the configuration or
`UMP_WAIT` says otherwise) and marks each minute waited. Exit status 5
means the server did not answer in time: no root access with `--via
direct`, or the rescue system never came up after the kexec (reset the
server with `ump server reboot --hard` and look at its console). It also
means that a rescue system is [not the one ump
expects](troubleshooting.md#a-rescue-system-is-not-the-one-ump-expects).
A rescue kernel that crashes reboots by itself after 30 seconds, into
the system on the disk. [Troubleshooting](troubleshooting.md) says how
to find out what went wrong without a console.

A machine of [`pxe.yaml`](#ump-config-pxe), `pxe/NAME`, has a network
boot of UMP's rescue system for step 3. ump arms it for the wait and
waits up to 30 seconds for a PXE server of the machine's site to take
the arm (the note says whether one did), reboots the running system
over SSH where it lets UMP in (`--via provider`), else asks you to
power-cycle the machine, and waits for the rescue system to report in
to the PXE server. It connects at the address the rescue system
reported, which serves this run only, with the host keys it reported
pinned for the run. When the wait ends without that, the arm goes
(exit code 5). `--no-image` changes nothing, as the rescue system is
UMP's; `--no-reboot` and `--no-wait` arm the boot for a day and leave
the reboot to you. `unrescue` disarms it; a machine whose mode is
`rescue` boots it at every boot until `pxe.yaml` says `local`.

`unrescue` disables the provider's rescue system so that the next boot
is from disk, and with `--reboot` resets the server now. The UMP rescue
system itself runs from RAM, so a reset leaves it; whether that boots
from disk depends on the provider: Hetzner clears its rescue flag once
its rescue system has booted, OVHcloud dedicated servers keep rescue as
their boot option until `unrescue`.

## What is on the disks: `ump server disks`

```
ump server disks REF [--rescue [--yes]] [--folders] [-o table|json|yaml]
```

`disks` looks at the disks of a server and says what is on them, before
you reinstall it for example. Looking writes nothing.

```console
$ ump server disks db-01
db-01 has data: Debian 13, and a volume group "data" with 3 volumes, at least 752 GB used. Up 214 days.

DISK      KIND   SIZE        SERIAL           ON IT
nvme0n1   NVMe   512.11 GB   S4GENA0M100001   Debian 13 (mirror with nvme1n1), 12.4 GB used
nvme1n1   NVMe   512.11 GB   S4GENA0M100002   Debian 13 (mirror with nvme0n1), 12.4 GB used
sda       HDD    4 TB        V1G0AAAA         volume group "data"
sdb       HDD    4 TB        V1G0BBBB         volume group "data"

THING         ON                 KIND   SIZE        USED      MOUNTED               WRITTEN
nvme0n1p1     nvme0n1            vfat   536.87 MB   6.29 MB   /boot/efi             -
md0           nvme0n1, nvme1n1   ext4   511 GB      12.4 GB   /                     less than a minute ago
data/pg       sda, sdb           xfs    1.5 TB      280 GB    /var/lib/postgresql   -
data/backup   sda, sdb           ext4   3 TB        460 GB    -                     1 day ago
data/vault    sda                LUKS   200 GB      -         -                     -

Cannot tell: "data/vault" is encrypted and locked.
```

The first line has one of five words for the server, the first that is
true (in `-o json` each disk has its own in `word`):

| The line says | Word | Means |
|---|---|---|
| not looked at | `not-looked` | the login is not root and has no sudo |
| has data | `has-data` | a file system, an array or a group that is not the system's own, or a folder with data on the system's root: `/srv`, `/data`, `/var/www`, those of databases and containers under `/var/lib` over 1 MiB, `/home`, `/root` and `/opt` over 64 MiB; or a system that uses more than 10 GiB |
| may have data | `cannot-tell` | something could not be read or recognised: unknown bytes, a locked container, a volume that is not active, a program the server lacks. Count it as data |
| has only its system | `old-system` | `/`, `/boot`, the EFI partition, swap and what carries them, and nothing else |
| looks empty | `blank` | no signature and no partition table, and samples from the whole disk were all read and are all zero |

Volumes of the provider, USB disks and read-only disks are listed, but
do not change the word. (An installation without `--disks` erases the
volumes of the provider too; the question of `reinstall` says so.) "At
least" before a size says that something there could not be measured. A
place with `(fstab)` is where a system's `/etc/fstab` mounts a file system
that is not mounted now. WRITTEN is when an ext file system that is not
mounted was last written to. For a mounted one it only says whether
something was written during the look; `-` means not known, not never.
"Cannot tell" and "Note" lines say what is missing or odd: a locked
container, an array without one of its disks, a mirror whose disks are not
in step, one disk under two names, bytes beside an empty partition table.

**From the running system** (the default) ump logs in as root or as a
sudo user, as `rescue` does, and runs a script there that takes a
minute at most. It mounts, starts and opens nothing, and no file stays
on the server. No contents of files leave the server. What ump reads
over SSH names the host, its volumes, labels and mount points with their
sources, the folders above with their sizes, and the containers in
`/etc/crypttab` with the paths of their key files and headers; those
paths and the sources are printed in no format. A folder on which
something else is mounted (NFS, an automount) is not touched. Where a
file server that does not answer is mounted inside one, the look waits
up to 15 seconds for that folder and counts it as data; its `du` ends
when the file server answers. `--folders` adds the names and sizes of
the folders up to two levels deep on the root, the 64 largest, measured
for 20 seconds at most. It passes over what is mounted there, and waits
for such a file server as well, until that time is over. A login that is
neither root nor has sudo sees little: ump says so, and names
`--rescue`.

**`--rescue`** looks from the UMP rescue system, which sees more:
volumes that the running system has not activated, and the file systems
it has not mounted. The server restarts twice, so ump asks first
(`--yes` answers). It goes into the rescue system the way [`--keep-data
--dry-run`](keep-data.md) does. A running Linux is not shut down for it:
where ump gets in, its file systems are synced and set read-only before
the jump, otherwise the provider resets it as it runs ([what that
means](keep-data.md#before)). First stop the services that write to its
disks. The look takes up to three minutes. Then the server starts its
own system again: the provider's rescue system is disabled where it is
still armed, and the server is reset. ump then waits until its SSH
answers, if it answered before. The look starts arrays and activates
volumes read-only, mounts file systems read-only without replaying
their journals, and takes all of it back. It opens no encryption and
imports no ZFS pool. What writes when it is started stays closed, and
the output says so: RAID, mirrored and cached volumes of LVM, those with
snapshots, one that `pvmove` was moving, a thin one whose pool lies on
such a volume, and an array with a journal or a partial parity log, or
one whose shape was being changed.

When the look fails, the server is restarted all the same. So it is
when the provider has reset it and the UMP rescue system does not come
up, whether or not the provider's rescue system did. After a jump from
the running system ump waits for the rescue system; when that does not
come up in time, ump restarts nothing, because it may still come, and
names the command that starts the old system. It does the same after an
interrupt (Ctrl-C), which leaves the server where it is, and where a
system answers after the reset whose host key is not that of the
provider's rescue system ([host keys of rescue
systems](keys.md#host-keys-of-rescue-systems)), or that does not say what
it runs from: the server may have started from its disks again. Where the
server is seen to run its own system again, ump restarts nothing either,
and there is nothing to start. When a system that ump looks at again goes
down, and nothing answers within the wait after it, the server is
restarted.

A server that is in the UMP rescue system already is looked at there,
with or without `--rescue`, and stays there. In the rescue system the
look takes the server's [lock](state.md#how-the-mirror-works): while
another ump works on the server it is refused with exit code 3. An
installation that was started from another computer, by a program with
the library or over the network is found on the server, and the look is
refused with exit code 3 too, as it would start the arrays and volumes
under the installer. It is found only where it runs when the look
begins: do not start one during a look. Where the provider has no rescue
system for ump (DigitalOcean, Vultr, servers added by hand), `--rescue`
stops with exit code 3: `ump server rescue REF --force --no-connect`
takes the risk of the jump, and `ump server disks REF` then looks from
there. A server that runs FreeBSD is not looked at from its running
system.

`-o json` and `yaml` print the whole look, as the library's `Survey` has
it ([what is on the disks](library.md#what-is-on-the-disks)): every disk
with its identities, every partition, volume and container, the groups,
what one needs of another, and the notes. The word for the whole server
is not in it: it has the word of each disk, and disks of the kinds
`volume` and `usb` and read-only ones do not count for the server.

## Install: `ump server reinstall`

```
ump server reinstall REF [--profile NAME|FILE] [--layout NAME] [--firewall NAME] [--os NAME] [--hostname NAME] [--private-network LIST|none]... [--private-ip [NETWORK=]ADDR]... [--user NAME[:KEY,...]]... [--userdata LIST]... [--ssh-key REF]... [--set FIELD=VALUE]... [--ipv6] [--mitigations] [--disks LIST] [--timezone ZONE] [--storage URL] [--group LIST]... [--hosts PATTERN] [--playbook LIST]... [--no-provision] [--via auto|direct|provider] [--dry-run] [--no-reboot] [--yes] [-o json|yaml]
ump server reinstall REF --keep-data [--root DEVICE] [--keep-root] [--format MOUNTPOINT]... [reinstall's other flags but --layout, --disks and --unattended]
ump server reinstall REF --unattended [--no-wait [--armed-for DURATION]] [reinstall's other flags but --via and --no-reboot]
ump server reinstall REF --profile talos-1.15 --machine-config FILE|- [--network-from-config] [--disks DISK[,DISK]] [--erase-all] [reinstall's flags that Talos takes, below]
```

Puts an operating system on the server's disks from a [UMP base
image](../images/base/README.md) the way a [profile](profiles.md)
says, and boots it. A server whose provider rescue system takes no SSH
key (an OVHcloud VPS), or whose provider has none and whose running
system does not let UMP in (Vultr), is first reinstalled by the
provider with its stock Linux and UMP's key, which `reinstall` may do
since it erases the server anyway; `rescue` never does. Where the
provider can do neither (DigitalOcean, servers added by hand), the
running system must let UMP in before the installation, with one of
your keys or UMP's; without that, `reinstall` stops before it changes
anything. So does an OS the storage has no image of for the machine's
architecture (Arch Linux or CachyOS on arm64), told by the provider or the running
system; when neither tells, ump warns and asks. The profile (`--profile`, default `default`: a file
of that name in `~/.config/ump/profiles/`, else the published one, or a
path) names the image, the disk layout (by name from `layouts.yaml`, or
its own), the users with their keys, the userdata that runs in the new
system and what the firewall lets in. The server is
brought into the UMP rescue system the way `rescue` does it (as it is
when it runs it already, by a kexec from the running system when that
lets UMP in as root, else through the provider's rescue system); the
[installer](../install/README.md) is fetched from the storage and run
there with the resolved profile, with its progress shown; the server is
rebooted into the new system; ump waits until it answers over SSH with
UMP's key, reports what came up and [provisions](provisioning.md) the
fleet with it:

```console
$ ump server reinstall web-01
host key: Hetzner Cloud reports none for its rescue system, so the first one is believed
Checking root access to 203.0.113.10 over SSH ... yes (Ubuntu 24.04.3 LTS).
Looking at the disks of web-01 (up to 17s; nothing is written) ... done after 1s.
web-01 has only its system: Ubuntu 24.04 only, 2.1 GB used. Erase all of it? Install ubuntu-26.04 on hetzner-cloud/123 (web-01, 203.0.113.10) as web-01? Every disk of the server is erased. Then ump provision runs 00-base on the fleet. [y/N] y
Checking root access to 203.0.113.10 over SSH ... yes (Ubuntu 24.04.3 LTS).
Loading the UMP rescue image from https://ump.zhurko.de/dl/rescue on web-01, without the provider's rescue system.
...
Waiting for the UMP rescue system on 203.0.113.10 ... up after 11s (ump-rescue 2026.10.13).
Its host key SHA256:... is pinned for this run: it has the word it was loaded with.
Installing ubuntu-26.04 on web-01 as web-01 ...
Provisioning after the first boot: 00-base on the fleet.
==> machine: amd64, BIOS firmware, 2 CPUs, 937 MB RAM
==> disks (1): /dev/sda (19.1G SSD)
==> layout lvm-linear: /dev/sda gets 1 MiB BIOS boot, 512 MiB EFI (vfat), 1 GiB /boot (ext4) and the rest as LVM; ...
...
==> installed: ubuntu-26.04 2026.10.13 (kernel 7.0.0-39-generic) as web-01 on vg0/root (17000 MB over 1 disk(s)); reboot to start it
Rebooting web-01 into ubuntu-26.04 ...
Waiting for SSH on 203.0.113.10 to go down ... down after 4s.
Waiting for SSH on 203.0.113.10 ... up after 18s.
web-01 is up: Ubuntu 26.04 LTS, hostname web-01, root on /dev/mapper/vg0-root; log in as ump (ump ssh web-01).
Wrote inventory/hosts/web-01.yml: web-01 in common.
Provisioning: 00-base on the fleet (4 hosts) ...
...
web-01 is provisioned. Provisioned 4 hosts, 1 changed.
```

The question says what would be lost, as [`ump server
disks`](#what-is-on-the-disks-ump-server-disks) says it: `db-01 has
data: Debian 13, and a volume group "data" with 3 volumes, at least 752
GB used. Erase all of it?` For that ump looks at the disks before it
asks, where the running system lets it in as root or an administrator
with sudo. The login and the look take 20 seconds at most in all, and
nothing is written. Where they do not work, or take longer, the question
is without that sentence: look from the rescue system then (`ump server
disks REF --rescue`). With `--disks` and `--unattended`, which leave
disks alone, the question says what is there and does not ask about all
of it.

A volume of the provider does not change the word of the server, but an
installation without `--disks` erases it like any other disk that is
neither USB nor read-only. The question names the first three that hold
something: `web-01 has only its system: Debian 13 only, 2.1 GB used. sdb,
a volume of the provider (537 GB), holds ext4 "customers", 412 GB used: it
is erased too. Erase all of it?` With `--unattended` it names those that
were among the disks of the machine's last network boot. Choose the disks
with `--disks`, or detach the volume first.

There is no such look with `--yes`, `--dry-run` and `--keep-data`, with
[`multiinstall`](#install-several-ump-server-multiinstall), on FreeBSD, or
in UMP's rescue system.

`--disks` takes paths under `/dev/disk/by-id`, which stay, and the
kernel's names, such as `/dev/sda`. The kernel gives those anew at every
start, and in the rescue system `/dev/sda` can be another disk. ump reads
which disk it is in the running system, also with `--yes` and
`--dry-run`, and compares it in the rescue system before the installer
starts:

```
/dev/sda is 42.95 GB virtual QEMU HARDDISK, serial number 100000001, as in the running system.
```

When it is another disk, ump stops with exit status 1, and nothing is written:

```
ump: /dev/sda is 10.74 GB volume Volume, serial number 103000001 in the rescue system, and in the running system it was another disk: 42.95 GB virtual QEMU HARDDISK, serial number 100000001. That one is /dev/sdb now, and /dev/disk/by-id/scsi-0QEMU_QEMU_HARDDISK_100000001 in every system: name it so. The kernel gives such names anew at every start. Nothing was written to the disks of web-01, which stays in the UMP rescue system (ump ssh web-01 --staging); ump server reboot web-01 --hard starts the old system again
```

The same command again is refused as well, as long as the server stays in that
rescue system.

Where ump cannot read the installed system, for example because it does not let
ump in, the names are those of the rescue system. The question says so, and
so does the line before the installation: [names of
disks](disk-layouts.md#names-of-disks).

Every disk of the server is erased. The default profile's layout,
`lvm-linear`, puts the boot partitions on the first disk and makes every
disk a physical volume of one volume group, with root as one linear
volume over all of it; `lvm-striped`, `lvm-raid1` and `lvm-example` are
the other published [layouts](disk-layouts.md), and a profile can carry
its own (`--disks` limits the disks). The new system gets the server's
name as hostname (a PXE machine its `hostname` in `pxe.yaml`;
`--hostname` for another; it must be a valid one), the
address, gateway and interface of the rescue system (which `rescue`
carried over from the running system), uniform interface names (`ext01`,
`int01`, ...; see [the profiles](profiles.md#interface-names)), resolvers
1.1.1.1 and 8.8.8.8, the profile's users with their keys (the default:
the sudo user `ump` with UMP's key and your `~/.ssh/id_*.pub` keys, and
no root login over SSH; `agent` in a profile takes what `ssh-add -L`
lists), the time zone, and a kernel command
line with `mitigations=off`, `ipv6.disable=1` and `kho=off` (the kernel's
kexec handover reserves memory for live updates and gets in the way of
ump's own re-entry). The first two cost performance and most servers
need neither; the profile's `kernel` section, `--mitigations` and
`--ipv6` keep them on, and [the installer's
README](../install/README.md#turning-ipv6-or-the-mitigations-back-on)
says how to turn them on later.

The flags override the profile for one installation: `--layout`,
`--firewall`, `--os`, `--timezone`, `--ipv6`, `--mitigations` and
`--disks`; `--user` (repeatable) replaces the users, each with sudo:
`NAME:KEY[,KEY...]` with those [key references](keys.md#key-references),
`NAME` alone as it is in `users.yaml`. The first, `root` aside, is the
administrator, the user ump logs in as, and gets UMP's key when it
lacks it; `root` takes its keys alone, as in a profile, and is the
administrator only when it is the only one. `--ssh-key` adds keys (any
key reference) to the administrator and to the rescue system on the
way; `--userdata NAME,...` (repeatable) replaces the userdata with
entries of `userdata.yaml`, in order. `--set FIELD=VALUE` overrides any
other field, after the other flags ([overrides](profiles.md#overrides)).
`--storage` names another storage than the configured one for the
installer, the images, the profiles and the rescue image.

The server gets an address in each of the profile's [private
networks](networks.md) (the published profiles name `default`,
`10.0.0.0/24`; a profile without `network.private` gives none), or of
those of `--private-network NAME[,NAME]` (repeatable, in order; `none`:
no address, and those it had are free again): in each, the one of
`--private-ip NETWORK=ADDR` (repeatable; `ADDR` alone when the server is
in one network), else the one it has in that network, else the lowest
free one, never the network's own or broadcast address, a reserved one
or another server's (in any network that has it). The addresses are
checked with everything else (exit status 2, naming the server that has
one), shown in the question and the progress, recorded in the state
once the question is answered, in a read-modify-write that stops the
reinstall when another ump gave one, or changed the server's, meanwhile
(exit status 2, nothing touched), given back, under the server's lock,
when the installation fails before the installer wrote the disks (once
it wrote them, the addresses are the new system's), and handed to the
installer (`/etc/ump/install` records them) and to the inventory
(`ump_private_networks`, and `ump_private_address`,
`ump_private_network` and `ump_private_cidr` of the first network).
The installation itself configures no interface with them.

After the first boot ump [provisions](provisioning.md) from the
infrastructure repository it runs in: it needs `ansible.cfg`,
`inventory/` and a playbook in `playbooks/` in the current directory and
`ansible-playbook` in `PATH`, and stops with exit status 2 before it
touches anything when one is missing. The server is in the group
`common` and the groups of `--group` (repeatable, or comma-separated;
lower-case letters, digits and `_`; not `all`, `ungrouped`, `localhost`
or `_meta`). The playbooks pass `ansible-playbook --syntax-check` first;
a hostname that is a group of a server or of the inventory, a group
that is another host of the inventory (`ansible-inventory --list`), a
host file of the hostname that ump did not write for this server (no
`ump_ref`, or another server's) and a world-writable repository stop the
reinstall too, and so does `--hosts` that matches no host of the
inventory with the server in it. Where a file of `inventory/` points to
host files in a storage (`inventory/hosts.yml` with `url:`), they are
there: ump reads and writes them with the collection's credentials from
`[ofzhur_storage]` of `ansible.cfg`, never those of its state ([host
files in a storage](provisioning.md#host-files-in-a-storage)), and
refuses the pointer beside host files in `inventory/hosts/` or beside
ump as the inventory. Once the new system answers, ump records it and
runs `ump provision`: the host files of every server it installed, then
every `playbooks/*.yml` on the whole fleet, each host logged in to as
its administrator with UMP's key only (`IdentitiesOnly`); `--hosts
PATTERN` and `--playbook NAME` narrow it (`--hosts web-01` for the new
server alone), and the reinstall's question covers it. Where a file of
`inventory/` says `plugin: ofzhur.ansible.ump`, ump is the inventory: no
host file is written, and one of the server in `inventory/hosts/` stops
the reinstall up front, as does the hostname as another host of the
inventory. A successful installation records the groups with the server,
none without `--group` (the disks were wiped). `--no-provision` needs no
layout and runs nothing; where the layout is there, the host file is
still written, under the fleet's lock, once `ansible-inventory` has
checked the names, and the next `ump provision` includes the server.
When ump cannot record the installation, it prints the record to add to
`state.yaml` by hand and provisions nothing (exit status 6): the
inventory would have the old one.

`--dry-run` makes the checks, brings the server into the rescue system,
prints the installer's plan (machine, every partition, array and volume
per disk, network, users, userdata, firewall) and the playbooks, and
leaves it there without touching a disk or the inventory; a layout that
[does not fit the disks](disk-layouts.md#rules) stops there too. (Whether
the storage has the image, and whether the root can hold it, only the
installation itself checks, before it writes.) `--no-reboot` installs, records the installation and leaves the
server in the rescue system, not provisioned: `ump provision --hosts
HOSTNAME` after the reboot (when ump is the inventory, the server is in
it already). `-o json` prints the result (the profile and layout, the
way in, the hostname, what answered after the reboot, `groups` as in
the inventory, `private_networks` with `private_network` and
`private_address` of the first, `playbooks`,
`provisioned`, and `provision`, the result of `ump provision`).

Exit status 1 means that the installation failed; the server stays in
the rescue system, `ump ssh REF --staging` gets there. The installer's
output says why, and its own exit status what became of the disks: 0
done; 2 nothing was written; 1 writing had begun. After a 2 ump says
`the installer stopped before anything was written to the disks of
REF`: this run left them as they were, and the old system is there
still, unless an earlier attempt had begun to write. Every other failure
of the installer may have left them half-written; an older installer that ends
with 2 after it said that it wipes the disks is such a failure too. Exit
status 5 means that the new system did not answer after the reboot
(look at the server's console), 6 that the provisioning did not
complete: the server is installed and recorded; fix what Ansible reports
about the hosts it
names and run `ump provision`. The server is provisioned when its own
line of the recap has nothing failed or unreachable, also in a run that
failed on other hosts (`provisioned: true`, exit status 6 still).
Providers that keep their rescue system as the boot option (OVHcloud)
have it disabled before the reboot. Asks for confirmation on a
terminal; without one, `--yes` is required.

`--keep-data` replaces the old system and keeps its data ([keeping the
data](keep-data.md)): no disk is wiped or partitioned and the
profile's layout is not applied. The question says so (`Reinstall ...?
Its data is kept: no disk is wiped. The running system is shut down
(not always cleanly: services that write to the volumes that are kept
are best stopped first) and the server boots the rescue system, where
the installer finds the old system and plans what it formats and what
it keeps; nothing is written to a disk until you confirm that plan.`).
Then the server goes into the rescue system: on the direct way the
running system ends with the kexec, its file systems synced and
remounted read-only, its services not stopped; with `--via provider`
it is shut down over SSH first where it lets UMP in (`systemctl halt`,
five minutes at most), and reset as it runs, with a line that says so,
where it does not. There the installer finds the old system, reading
only, and prints its plan: what it formats (the old root, a separate
`/boot`), what it keeps and mounts where it was (every other volume of
the old fstab, a separate `/var` at `/var.old`), what it leaves unused
and untouched, what the old root holds that is lost, and the plan's
hash. A second question is about that plan (`Install ubuntu-26.04 on
db-01 as the plan above says (plan 85baa9654455)? What it lists under
FORMAT and LOST is lost.`), and the installer then writes only when the
plan it makes anew has the same hash. `--root DEVICE` names the old
root where the installer finds several old systems or none (a device,
`UUID=...`, `DEVICE:SUBVOLUME` on btrfs); `--keep-root` formats nothing
but a separate `/boot` and moves the old system into `/old-root-DATE`
on its file system; `--format MOUNTPOINT` (repeatable) formats one more
volume of the old fstab and mounts it there again (`/var`: the new
`/var`). `--yes` answers both questions, the second for a plan whose
old system the installer found by itself, or that `--root` names and
the installer knows as one; not for a plan whose `root.known` is false
(no old system where `--root` points) or that is `shrunk` (it keeps
less than the plan of an installation that failed did): exit status 3,
nothing written. `--dry-run` stops after the plan (the running system
goes down for it too, and the server stays in the rescue system); `-o
json` carries the plan under `keep_data`, with `layout` `keep-data`.
Refused before the server is touched (exit status 2): `--keep-data`
with `--layout`, `--disks` or `--unattended`, `--root`, `--keep-root`
or `--format` without it, and a profile whose OS is NixOS, Arch Linux,
CachyOS or FreeBSD. The way into the rescue system is never a provider's own
reinstall with a stock Linux, which erases the disks: where that would
be the only way, the running system must let UMP in (exit status 5
otherwise, nothing changed). A plan that is declined and an installer
that stops before anything was written, whatever the reason (its exit
status 2), leave the disks as they were: exit status 3, the server in
the rescue system, its private addresses given back, and a line that
says how the old system starts again (`ump server
unrescue REF --reboot` where the provider's rescue system is still the
boot option, `ump server reboot REF --hard` where it is not, both when
the provider does not say, a reboot from within the rescue system
where the provider has no power control). What fails with nothing
written is exit status 1 with the same line: an installer that could
not be fetched, a plan file that cannot be read back or is not the plan
that was shown, and an older installer that failed before its line `==>
keep-data: writing begins` with another status than 2. An installation
that fails after that line is exit status 1 too: the old
root is gone or moved aside, the volumes the plan keeps hold their
data, and the same command again recovers, with a new plan and a new
question. The state records the installation with `layout:
keep-data`, in a field every ump reads, and nothing else of it; `ump
server show` and `ump server list -o wide` show that layout, and the
old root and the plan are on the server (`/etc/ump/install`,
`/etc/ump/keep-data.json`).

**FreeBSD** (`--profile freebsd-15.1` or `freebsd-14.5`, with a [ZFS
layout](disk-layouts.md#zfs-freebsds-layouts): `zfs`, `zfs-mirror`,
`zfs-raidz` or one of yours; [FreeBSD](oses.md#freebsd)) is installed
in two steps, each from a rescue system of its own, and ump drives
both:

1. The installer in the UMP rescue system plans as for every system,
   wipes the disks and writes the boot image of the UMP FreeBSD rescue
   system to them, with its settings. Its last line is `==> staged:`,
   where another system has `==> installed:`.
2. ump has the provider start the server from its disks, now and not
   after the installation: a rescue system that stays the boot option
   is disabled, a provider that starts a kernel of its own is switched
   to the disks.
3. ump reboots the server (through the provider where step 2 needs
   that, or the reboot over SSH fails) and waits until the FreeBSD
   rescue system answers where the UMP rescue system did, as root with
   UMP's key, with its version and `FreeBSD`: `Waiting for the UMP
   FreeBSD rescue system on 203.0.113.10 (up to 15m) ... up after 44s
   (ump-rescue 2026.11.26, FreeBSD 15.1-RELEASE).` The wait is the
   configured one (`wait`, `UMP_WAIT`).
4. The [installer for FreeBSD](../install/freebsd/README.md) is fetched
   from the storage (`install/freebsd/install.sh`, with `fetch`, a
   failed fetch tried again for half a minute) and run there with the
   same specification, the keys put into root's first.
5. ump reboots the server (`shutdown -r now`), waits for the new
   system and logs in as the administrator, as after any installation.

| Flag | With FreeBSD |
|---|---|
| `--dry-run` | the plan of step 1, with the pool; nothing is written and the server stays in the UMP rescue system. What only FreeBSD could say (a disk it does not see) is not in it |
| `--no-reboot` | the reboot of step 3 happens, it is part of the installation; the last one does not: `Installed; web-01 stays in the UMP FreeBSD rescue system, a reboot starts freebsd-15.1.` |
| `--layout NAME` | a ZFS layout; another is refused (exit status 1), as a ZFS layout is for another system |
| `--ipv6`, `--mitigations` | the profile's switches, with [FreeBSD's meaning](profiles.md#freebsd) |
| `--userdata` | entries of type `bash`; a `nix` one is refused (exit status 1) |
| `--keep-data`, `--unattended` | refused before the server is touched (exit status 2) |
| the others | as for every system |

An installation that stops after step 1 has wiped the disks, and what
ump says names what they hold then:

- **The FreeBSD rescue system does not answer within the wait** (exit
  status 5): `the UMP FreeBSD rescue system on 203.0.113.10 did not
  answer within 15m. The disks of web-01 hold that rescue system and
  nothing else: the old system is gone, and freebsd-15.1 is not
  installed.` The same command again, or one with another profile,
  starts over through the provider's rescue system; its installer
  prints the boot log the FreeBSD rescue system left on a disk, when it
  came as far as its network, also with `--dry-run`
  ([troubleshooting](troubleshooting.md#the-freebsd-rescue-system-does-not-answer)).
- **The installer for FreeBSD stops before it writes** (its exit status
  2; ump's 1): nothing more was written, and the server stays in the
  FreeBSD rescue system, whose image is all the disks hold. `ump ssh REF
  --staging` gets there.
- **The installer for FreeBSD fails** (its exit status 1; ump's 1), or
  **the connection to it ends** (ump's 5): the server stays in the
  FreeBSD rescue system, and a reboot finds no system on its disks.
- **The installer could not be fetched** (ump's 1): the server must
  reach the storage from the FreeBSD rescue system too.

The private addresses are the server's once step 1 ended well, or
lost its connection after the installer's line `==> releasing the
disks`: whatever happens in the steps after it, they stay. No kexec
leads from FreeBSD
into the UMP rescue system, so every next attempt, and every later
reinstall of the server to whatever system, goes through the provider's
rescue system, with a line that says so; `--via direct` ends with exit
status 5. Where the provider has none, `reinstall` has it put its stock
Linux on the server first where it can (Vultr), and ends with exit
status 5 where it cannot (DigitalOcean, a server added by hand): there
FreeBSD is installed the direct way once, and the question says what
that means (`There is no rescue system to fall back on: a failed
installation is yours to recover. FreeBSD cannot be left again from
here: the next reinstall of this server is the provider's.`).

**Talos** (`--profile talos-1.15` or `talos-1.14`, or a profile of yours
with `os: talos-...`; [Talos](talos.md) has the whole way) goes on **one
disk**, which is erased whole, or on two of one size as [a
mirror](talos.md#two-disks-as-a-mirror), which are both erased. The other
disks stay as they are. It needs a machine configuration, a file that holds
the keys of the cluster:

| Flag | With Talos |
|---|---|
| `--machine-config FILE` | the machine configuration, required. `-` reads it from standard input, and needs `--yes`, since the question cannot be answered then |
| `--network-from-config` | the network that the file sets up is right as it is, although ump cannot see the server's address in it ([the network](talos.md#a-configuration-with-a-network-of-its-own)) |
| `--erase-all` | erases every disk of the server. Talos goes on the first one of 10 GB or more, or on that of `--disks`, or on the two of `--disks` as a mirror |
| `--disks DISK` | the disk that Talos gets, by a path that does not change: `/dev/disk/by-id/...` or `/dev/disk/by-path/...`. `/dev/sda` is refused, since in the rescue system it may be [another disk](talos.md#which-disk) |
| `--disks DISK,DISK` | two disks of one size, by such paths, which become [a mirror](talos.md#two-disks-as-a-mirror): each gets all of Talos, and one may die. Write both paths in full, with nothing but a comma between them. Three are refused, and one disk named twice |
| `--hostname NAME` | the host name. Without it the one in the file, else the server's. One that differs from the file's is refused |
| `--dry-run` | the installer's plan. The machine configuration is checked and removed again, no disk is touched, and the server stays in the rescue system |
| `--no-reboot` | installed and recorded; the server stays in the rescue system, and its next start is Talos |
| `--keep-data`, `--unattended` | refused before the server is touched (exit status 2) |
| `--playbook`, `--hosts` | refused (exit status 2): Talos is never provisioned, as with `--no-provision` |
| `--user`, `--ssh-key`, `--userdata`, `--firewall`, `--timezone`, `--ipv6`, `--mitigations` | refused with the reason: [Talos has none of these](profiles.md#talos) |

`--machine-config`, `--network-from-config` and `--erase-all` are refused
with another system than Talos.

Before the server restarts, ump reads the file and [checks
it](talos.md#what-ump-checks), and asks the storage for the version and for
an installer that knows Talos. It says what the file is, in lines without a
secret, and asks:

```console
$ ump server reinstall web-01 --profile talos-1.15 --machine-config controlplane.yaml --disks /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001
machine configuration: control plane of the cluster "example", https://192.0.2.10:6443, CA 2884e4c04ba73eb7, 21 KB
host name: web-01, added
way in: the rescue system of Hetzner Robot
Install talos-1.15 (profile talos-1.15 from ~/.config/ump/profiles/talos-1.15.yaml, layout inline) on hetzner-robot/2345 (web-01, 192.0.2.10) as web-01? Its disk /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001 is erased; the other disks stay as they are. Control plane of the cluster "example", https://192.0.2.10:6443. [y/N]:
```

With two disks it says `Its disks ... and ... are erased and become a
mirror; the other disks stay as they are.` For a mirror the storage has to
have an installer that makes one, and Talos 1.14.5 or newer. The file may have
no `RAIDArrayConfig`, but for the one named `boot` that an earlier mirror left
in it. Else ump ends before the server restarts (exit status 2). The rest the
installer checks [in the rescue system](talos.md#two-disks-as-a-mirror).

Without `--disks` and `--erase-all` the question says `One disk is erased,
the only one or the one you name once the rescue system runs, or two that you
choose there for a mirror; the others stay as they are.` Where the storage or
the file rules a mirror out, it says `One disk is erased: the only one, or the
one you name once the rescue system runs; the others stay as they are.` Once
the rescue system runs, ump shows the disks of a server that has several, with
size, model, serial number and what is on each, and asks:

```console
Which disk is Talos installed on? What you choose is erased, and the others stay as they are.
  1+2) a mirror of 1 and 2: both are erased with all that is on them, each gets all of Talos, and one may die
  1) /dev/nvme0n1  512.11 GB NVMe   EXAMPLE SSD 512, serial number EXAMPLE-0001: holds Debian 13, 1.4 GB used
  2) /dev/nvme1n1  512.11 GB NVMe   EXAMPLE SSD 512, serial number EXAMPLE-0002: looks empty
  q) quit
Choice:
```

`1+2` is the mirror, and `1` alone is one disk. There is no default, and
leaving the question writes nothing (exit status 3). `--dry-run` asks as well.
A mirror is offered where two disks have one size (within 64 MiB), 10 GB or
more and a serial number each, and are no volumes of the provider. Four disks
of one size could be six mirrors: then ump offers none, and says that
`--disks` names the two. Where no two disks fit, or two would and the storage
or the file rules a mirror out, ump says why and asks for one disk. A storage
that did not answer about the mirror before the restart is asked once more.

Without these two flags nobody is asked with `--yes` and with `multiinstall`:
on a server with several disks the installation ends there, with nothing
written (exit status 1). A layout of yours that finds the disk by its name
answers the question too ([which disk](talos.md#the-disk-in-the-profile)). Of
a server with one disk ump says which one it is, and goes on. It asks there
too when the running system had more disks than the rescue system
[shows](talos.md#which-disk).

The way into the rescue system is stricter than for other systems, since the
file goes there: [who can read it](talos.md#who-can-read-the-machine-configuration).
`--via auto` takes the provider's rescue system where there is one, and the
running system only where there is none. These end with exit status 5 and
leave the server as it was:

- on the direct way, a running system whose host key your `ssh` does not
  know;
- a UMP rescue system that an earlier run loaded, where the provider has no
  rescue system or `--via direct` is given;
- a server whose only way in is the provider's own installation, which
  erases every disk. `--erase-all` allows it.

A rescue system that does not prove that it is the one this run loaded gets
nothing of the file either (exit status 5). Nor does that of Hetzner Robot, if
Robot ever reports no host key for it. The server stays in it.

After the reboot ump asks port 50000 for a certificate of the cluster, for
as long as it waits for other systems over SSH (`wait`, 15 minutes). The
last line and the exit status say what it found ([what the last line
means](talos.md#what-the-last-line-means)): 0 for a certificate of the
cluster, and for a worker that nobody can ask yet (`unconfirmed` in `-o
json`); 5 when nothing answers, or a rescue system or the old system does;
1 for a Talos without a configuration, or another cluster's; 3 when Ctrl-C
ended the waiting. The installation is recorded in all of these but where
the old system answers. After a mirror a line says how you see whether both
disks are there, since nothing tells you when one dies. It is missing where
the old system answers, or a Talos that is not this one.

On a machine of `pxe.yaml`, the new system configures the network the
machine's entry gives (`network`: a static address or DHCP, its DNS),
not the one the rescue system has, and that may not overlap the
server's private networks (exit code 2). ump waits for the new system
at the machine's own address, the static one or `address:` (a DHCP
server's reservation), never one learned at boot, so a machine with
neither is refused.

`--unattended` has the machine install by itself, at its next boot,
without ump's SSH session ([unattended
installations](pxe.md#unattended-installations); PXE machines alone,
exit status 2 for others, and for a FreeBSD profile, whose two steps
ump drives over SSH): ump renders and checks the installation as
above, says which disks it may erase (`--disks` by stable names, else
those its last network boot reported, else blank ones alone), asks once
(`Erase pxe/web-07 (web-07, 192.0.2.17) at its next boot and install
... unattended as web-07?`), and arms it under the server's lock with
the private addresses reserved. Then it reboots the running system over
SSH when that lets UMP in, else says to power-cycle the machine, follows
the installation for up to an hour (the configured `wait` when longer),
checks the new system at the machine's own address with the host keys
the installation reported pinned (one that reported none is not
recorded), and only then records it, puts those keys into
`~/.ssh/known_hosts` and provisions, as above. `--no-wait` returns once
armed (for two hours, `--armed-for`), and the next `ump provision`
records it; `--dry-run` arms nothing. An installation armed for the
machine, or one that installed and waits to be recorded, is replaced by
any reinstall of it, which its question says; one that a boot claimed
and writes refuses it (exit status 3), and so does one that came after
the question. A failed or refused installation records nothing and
gives the private addresses back (exit status 1); one that no boot
claimed within the wait is disarmed and gives them back (exit status
5), one that a boot claimed goes on (exit status 5, `ump pxe status
--log NAME` follows it). `-o json` says `"via": "unattended"`, and with
`--no-wait` the arm (`armed`).

## Install several: `ump server multiinstall`

```
ump server multiinstall REF... [--profile NAME|FILE] [--layout NAME] [--firewall NAME] [--os NAME] [--hostname NAME] [--private-network LIST|none]... [--private-ip [NETWORK=]ADDR]... [--user NAME[:KEY,...]]... [--userdata LIST]... [--ssh-key REF]... [--set FIELD=VALUE]... [--ipv6] [--mitigations] [--disks LIST] [--timezone ZONE] [--storage URL] [--group LIST]... [--via auto|direct|provider] [--keep-data [--root DEVICE] [--keep-root] [--format MOUNTPOINT]...] [--machine-config FILE [--network-from-config] [--erase-all]] [--parallel N] [--hosts PATTERN] [--playbook LIST]... [--no-provision] [--unattended [--no-wait [--armed-for DURATION]]] [--dry-run] [--yes] [-o json|yaml]
ump server multiinstall --plan FILE [--parallel N] [--hosts PATTERN] [--playbook LIST]... [--no-provision] [--unattended [--no-wait [--armed-for DURATION]]] [--dry-run] [--yes] [-o json|yaml]
```

Installs several servers at once (alias `parallel-install`), each the
way `reinstall` installs one, and provisions them with one run of `ump
provision`. Named on the command line, the servers share the values of
`reinstall`'s flags that concern a server (those above before
`--parallel`); a plan file gives each its own:

```yaml
# fleet.yaml
defaults:                    # for every server
  profile: web
  group: [web]
servers:                     # each over the defaults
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
    ipv6: true
```

The keys are the flags' names: `profile`, `layout`, `firewall`, `os`,
`hostname`, `private-network`, `private-ip`, `timezone`, `disks`,
`ssh-key`, `set`, `user`, `userdata`, `group`, `ipv6`, `mitigations`,
`via`, `storage`, `keep-data`, `root`, `keep-root`, `format`,
`machine-config`, `network-from-config` and `erase-all`; a
repeatable flag (and `disks`) takes a list or one value, `ipv6`,
`mitigations`, `keep-data`, `keep-root`, `network-from-config` and
`erase-all` take `true` or `false`. A
server is named as on the command line (name, ID, IP address,
`provider/id`); its value of a key replaces that of `defaults`, a list
as a whole (`group: []`: none but `common`). The file is read
strictly: a second YAML document, another key, a key or a server
given twice, a key without a value, or a value of the wrong kind is
refused with its line, and so is one of these flags on the command line
beside `--plan`. `private-network` is a list of networks (or `none`),
`private-ip` a list of `NETWORK=ADDR` (or one `ADDR`, for a server in
one network); `private-ip` gives one server its addresses: it is
refused in `defaults`, and `--private-ip` with more than one server on
the command line.

Every check comes before any server is touched, and a failure is exit
status 2 with nothing changed: each server is resolved, once (two
references to one server are refused); its profile, layout, firewall,
users, userdata and keys resolve as for `reinstall`; an OS the storage
has no image of for its architecture is refused where the provider tells
the architecture, and warned about where it does not; the hostnames are
unique among the servers, none is a group of another server (new, or in
the state), and none collides with the inventory, as for `reinstall`;
the [private addresses](networks.md#addresses), one per network of a
server, are each one server's alone, the other servers of the run
included (those the servers keep first, then those given by hand,
refused when another server of the run keeps it, then the lowest free
ones, in order); the Ansible layout and
the playbooks pass, and `--hosts` matches a host of the inventory with
every new host in it; and no server is locked. Then one table and one question; without a terminal,
`--yes` is required. The question does not say what is on the disks, as
that of `reinstall` does: look at each server with [`ump server disks
REF`](#what-is-on-the-disks-ump-server-disks) first. A name such as `/dev/sda`
in `--disks`, or in the plan's `disks`, is [compared](disk-layouts.md#names-of-disks)
for each server. One that is refused does not stop the others.

[Talos](talos.md) goes on several servers with one file, where that names no
host. Nobody is asked which disk of a server is erased: give `--disks` or
`--erase-all` (in the plan `disks` or `erase-all`), or install servers with
one disk. Two in `disks` become a mirror. Before the question ump says of
each server what the file is, the way in and which disk goes, or which two.
The ones with Talos are left out of the provisioning (`-` in the table), and
`REASON` has the words for a worker that is not confirmed yet. A server that
ended with an error, or was interrupted, once its disk held Talos has `no`
under `INSTALLED`: `REASON` says that Talos is on its disk, or on both, and
whether that is recorded.

```console
$ ump server multiinstall --plan fleet.yaml
host key: Hetzner Cloud reports none for its rescue system, so the first one is believed
SERVER   PROVIDER             OS             LAYOUT       HOSTNAME            PRIVATE-IPV4          GROUPS
web-01   hetzner-cloud/1001   ubuntu-26.04   lvm-linear   web-01              10.0.0.1              common,web
web-02   hetzner-cloud/1002   ubuntu-26.04   lvm-raid1    web-02              10.0.0.2              common,web
db-01    hetzner-robot/2345   debian-13      lvm-linear   db-01.example.net   10.0.0.10,10.0.1.10   common,db,backup
Install on these 3 servers? Every disk of each is erased. Then ump provision runs 00-base, 10-web on the fleet. [y/N] y
Provisioning after the installations: 00-base, 10-web on the fleet.
Installing 3 servers, all at once ...
[web-01] Checking root access to 203.0.113.10 over SSH ... yes (Ubuntu 24.04.3 LTS).
[db-01] Checking root access to 203.0.113.30 over SSH ... no (tried root, oleg, ump).
[db-01] Going through the provider's rescue system.
...
[web-02] web-02 is up: Ubuntu 26.04 LTS, hostname web-02, root on /dev/md/root; log in as ump (ump ssh web-02).
...
Wrote inventory/hosts/db-01.example.net.yml: db-01.example.net in common, db, backup.
Wrote inventory/hosts/web-01.yml: web-01 in common, web.
Wrote inventory/hosts/web-02.yml: web-02 in common, web.
Provisioning: 00-base, 10-web on the fleet (5 hosts) ...
...
Provisioned 5 hosts, 3 changed.
SERVER   HOSTNAME            INSTALLED   PROVISIONED   REASON
web-01   web-01              yes         yes
web-02   web-02              yes         yes
db-01    db-01.example.net   yes         yes
```

Once the question is answered, ump takes every server's lock, as
`reinstall` takes its one: a lock another ump took meanwhile stops the
run (exit status 3), with the locks taken let go and nothing touched,
and while the run holds a server's lock, `ump server set --private-ip`
or `--private-network` on it is refused (exit status 3). Then the
private addresses are recorded in one change of the state; an address
another ump gave meanwhile, or a server's that changed meanwhile, stops
them all, with nothing touched (exit status 2). The installations run
side by side, `--parallel N` at a time (default: all), each under its
server's lock, which a failed one lets go and an installed server keeps
through the provisioning; every line of their progress is whole, with
its server in front. A failed installation does not stop the others; its
server stays where it stopped, as with `reinstall` (after a failed
installer, in the UMP rescue system), and, when the installer did not
write the disks, gives its new private addresses back before it lets
the lock go. Once all are done, ump records the servers it installed, in one
change of the state, and runs `ump provision` once, under the fleet's
lock: the host files of every server it installed, then the playbooks on
the fleet, or on the hosts of `--hosts` (`--playbook` narrows them). A
server whose installation failed is in that run as the inventory had it
before. Each new server is provisioned by its own line of the recap.
`--no-provision` runs nothing, and writes the host files where the
layout is there, under the fleet's lock. `--dry-run` brings every server
into the rescue system and prints each installer's plan, side by side;
nothing is erased, recorded or provisioned. An interrupt stops the
installations; those that completed are recorded, and the next `ump
provision` includes them; those not started give their private addresses
back and let their locks go.

`--unattended` installs every server as `reinstall --unattended` does
one: the table, each server's disks and one question, then all armed
under their locks (which go once they are armed), their private
addresses reserved together, as they were planned, the installations
waited for side by side and each new system checked, then the records
and the one run of `ump provision`. A plan's `via` other than `auto` is refused
with it, and so is a server whose provider has no unattended
installations; `--parallel` changes nothing, the machines install by
themselves. `--no-wait` returns once all are armed (`armed` in the
summary; the next `ump provision` records them).

A server with `--keep-data` (`keep-data: true` in a plan) [keeps its
data](keep-data.md#several-servers) as with `reinstall --keep-data`,
and says `keep-data` under LAYOUT in the table; the question names
them (`Install on these 3 servers? Every disk of each is erased, but
for db-01 (keep-data): there the running system is shut down (not
always cleanly: ...), the installer plans in the rescue system, and
nothing is written to a disk until you confirm the plans; the other
installations start after that.`; `Reinstall these 2 servers? Their
data is kept: ...` where all keep it). Those servers go first: each
into the rescue system, their plans made side by side (`--parallel` at
a time) with nothing written. One question then covers
the plans (`Install on web-01, db-01 as their plans above say? What
each lists under FORMAT and LOST is lost.`; `--yes` answers it where
reinstall's `--yes` would take each of the plans, and ends the run as
a no does where it would not), and only after it the installations
start, those of the servers that are wiped too. A no ends the run with nothing written to any server (exit
status 3; the locks let go, the private addresses given back, a line
per server that says how its old system starts again). A server whose
plan the installer refused, or could not make, is a failed installation
with the reason in the summary; the others go on. `--dry-run` makes the
plans alone. Not with `--unattended` (exit status 2).

A server that gets [FreeBSD](#install-ump-server-reinstall) (a FreeBSD
profile for it in a plan, or for all) is installed in its two steps
beside the others, its lines under its name like theirs; one whose
second step fails is a failed installation with the reason in the
summary, and keeps its private addresses, since its disks were
written. On providers without a rescue system the question names the
servers FreeBSD goes to (`FreeBSD cannot be left again from db-01: the
next reinstall of this server is the provider's.`). Not with
`--unattended` or `keep-data` (exit status 2).

The summary on stdout says per server whether it was installed (`dry-run`
for a plan alone, `armed` for an installation not waited for) and
provisioned (`-` where nothing ran for it), and why not; `-o json`
prints `servers`, each the result of `reinstall -o json` with
`installed` and `reason`, and `provision`, the result of the run.
Exit status 1 means an installation failed, 6 that the provisioning did
not complete (on any host, named as by `ump provision`), 2 or 3 that it
could not run (`--hosts` matching nothing once the host files were
written, the fleet's lock), 0 that all went well; a failed installation
comes first.

## Provision: `ump provision`

```console
$ ump provision                                     # every playbook on the fleet
$ ump provision --hosts web-01                      # on one server
$ ump provision --hosts web --playbook 10-web       # some hosts, some playbooks
$ ump provision --hosts 'all:!lab-*' -- --check --diff
```

Converges the fleet from the infrastructure repository ump runs in, with
the same layout and checks as `reinstall`: every `playbooks/*.yml`, in
file-name order, on the hosts its plays name. `--playbook NAME` (the
file name without `.yml`; repeatable, or comma-separated) runs those
alone, `--hosts PATTERN` (an Ansible host pattern) the hosts it matches
alone; arguments after `--` go to `ansible-playbook` (not `--limit` or
`--inventory`, in any form). Under the fleet's lock, one run at a time
(another waits for it up to the configured `wait`, then exit status 3),
ump checks the names and that `--hosts` matches a host of the inventory
as it will be (else exit status 2, nothing written), writes the host
files of every server it installed (into `inventory/hosts/`, or the
storage `inventory/hosts.yml` points to; none when ump is the
inventory), and runs the playbooks as one, every host logged in to as
its administrator (`ump_admin`) with UMP's key. It prints `Provisioned 4
hosts, 1 changed.`; `-o json` the recap per host (`ok`, `changed`,
`unreachable`, `failed`, `skipped`, `rescued`, `ignored`), `failed`,
`unreachable` and `exit_status`. Exit status 6 names the hosts that
failed or were unreachable. Without `--hosts` it asks on a terminal (the
whole fleet); without one, `--yes` is required. See
[provisioning](provisioning.md).

Before the run, ump records the [unattended
installations](pxe.md#unattended-installations) that ended since: each
that installed, once SSH at the machine's own address answers as its
administrator with UMP's key and the host keys the installation
reported pinned (its arm and outcome go then, and the run includes it),
each that failed giving its private addresses back, each whose arm
expired before a boot claimed it disarmed, giving them back too. What
it cannot record yet (the new system does not answer, another ump holds
the server's lock) it says, and the next run tries again; so it says
each that failed or did not report, which `ump pxe disarm NAME` clears.
None of it stops the run.

## `ump server set`, `add` and `remove`

```
ump server set REF [--profile NAME | --clear] [--price AMOUNT [--currency CUR] [--period month|hour] | --clear-price] [--attr KEY=VALUE]... [--unset-attr KEY]... [--group LIST]... [--ungroup LIST]... [--private-network LIST|none]... [--private-ip [NETWORK=]ADDR]...
ump server add NAME --ipv4 ADDR [--ipv6 ADDR] [--location S] [--product S] [--kind bare-metal|cloud] [--note S]
ump server remove NAME [--yes]
```

`set` writes what ump cannot learn from the provider into the
[state](state.md#the-state-document) (`servers:`): the profile a server is reinstalled
with (`--clear` forgets it), its price where the API does not say
(`--price`, default currency `EUR` and period `month`; it wins over the
API's price; `--clear-price` forgets it), and attributes of your own
(`--attr owner=alice`, repeatable; `--unset-attr` forgets one). Price
and attributes show in `ump server list -o wide` and `ump server show`
and travel in `-o json`. `--group` and `--ungroup` (repeatable, or
comma-separated) add groups to a server ump installed and take them
away; it prints them, `common` first, and runs nothing: the next `ump
provision` applies them. A group that is the server's hostname, or,
from the infrastructure repository, another host of its inventory
(`ansible-inventory`), is refused, and so is a server ump did not
install (exit status 2). `--private-network NAME[,NAME]` (repeatable)
replaces the [private networks](networks.md) of a server ump installed,
in order, each with the address the server has there, else the lowest
free one; `--private-network none` takes them all away. `--private-ip
NETWORK=ADDR` (repeatable; `ADDR` alone for a server in one network)
gives it that address in one of its networks, those of
`--private-network` or else those it has. The addresses are checked as
for `reinstall`, within the state's read-modify-write (exit status 2,
naming the server that has one), under the server's lock (exit status 3
while an installation holds it, or an unattended one is armed for it or
writes); nothing runs, the next `ump provision` writes the host file
with them.

`add` puts a server no provider lists into the [state](state.md#the-state-document)
(`manual:`), listed by the account `manual` of provider type `manual`;
`remove` forgets it. Such a server has no rescue system behind it: `ump
server rescue` and `reinstall` work when its running system lets UMP in
over SSH, and a failed installation is yours to recover, which ump says
before erasing anything. See [inventory](inventory.md).

## `ump ssh`

```
ump ssh REF [--user <name>] [--staging] [-- COMMAND...]
```

Resolves the server and starts the local `ssh` client against its primary
address: an interactive session, or the command after `--`, whose exit
status becomes ump's. UMP's own key is offered together with your own
keys (the agent's and the usual `~/.ssh/id_*` files), so a machine that
knows only UMP's key is reachable too; your SSH configuration applies.
`--staging` connects the way UMP does to rescue and staging systems: with
UMP's key alone and without host key checks, because those systems have
a fresh host key every boot (a rescue system seen through a known address
needs `--staging` for that reason).

A server on which ump installed [Talos](talos.md) has no SSH: `ump ssh`
ends with the `talosctl` command to use instead (exit status 1).
`--staging` still reaches its rescue system, and `--user root` another
system that its provider has put there since.

A machine behind a jump host, a PXE site's `jump`, is reached through it
as ssh's `ProxyJump`, by ump's own SSH (`ump ssh`, the rescue system,
reinstall and its check of the new system) and by Ansible (the host's
`ansible_ssh_common_args`). ssh offers the jump host the keys of your
own SSH setup, the agent's, `~/.ssh/id_*` and `~/.ssh/config`, not
UMP's key.

Provider differences: Hetzner Robot takes the fingerprints of keys
registered at the account and issues a password only without keys;
Hetzner Cloud takes project keys and always issues a password; OVHcloud
dedicated servers take one rescue SSH key and mail the password to the
rescue mail address otherwise; OVHcloud Public Cloud instances are
rebooted into rescue mode by OVHcloud itself, with the instance's own
keys and a returned password.

## The PXE server: `ump pxe serve|status|disarm|unit`

```
ump pxe serve [--site NAME] [--http ADDR] [--url URL] [--tftp ADDR] [--ipxe-dir DIR] [--data DIR] [--cache DIR] [--poll DURATION] [--install-timeout DURATION] [--check]
ump pxe status [NAME|MAC...] [--unknown] [--log NAME] [-o table|wide|json|yaml]
ump pxe disarm NAME... [-o json|yaml]
ump pxe unit [--check] [--exec PATH]
```

[PXE serving](pxe.md) describes the whole: sites, jump hosts, the DHCP
server's recipes, troubleshooting.

`serve` is the PXE server of a site of [`pxe.yaml`](#ump-config-pxe), a
private network whose DHCP server hands out the addresses and points
the machines' firmware at an iPXE binary and iPXE at
`http://HOST:8067/boot.ipxe`: chain mode, with no DHCP in ump. A machine
gets its disk (iPXE exits to the next boot entry) or UMP's rescue
system, its kernel and initrd over HTTP from the rescue image of
`staging.image`, verified against its manifest and cached, with a boot
config in front: the hostname, root's keys, DHCP on the interface it
booted from. An armed rescue boots once and is consumed when its initrd
was sent completely; a standing `mode: rescue` whose rescue system
said no hello after three boots in 30 minutes gets the disk for the
rest of them. An armed installation goes to one boot of the machine,
which claims it ([unattended installations](pxe.md#unattended-installations));
from its outcome on the machine boots its disk. Every failure ends in
the disk.

The server reads `.pxe/<site>/` in the backend of the home every
`--poll` (10 s; `UMP_STATE` and the credential variables, else the home
of the user it runs as) and nothing else of it, not `pxe.yaml`:
`site.json`, which `ump config pxe apply` renders, and the arms. It
writes the outcomes of the arms it consumed or claimed, the end of each
installation's log and its status; its journal in `--data` holds the
arms, boots and installations it has while the backend does not answer,
and across a restart, with the installations' logs (the last five per
machine). `--install-timeout` (2h) is how long an installation may
write before it counts as interrupted. `--http` is where it listens
(`:8067`; on a host with public addresses, give the private network's),
`--url` where the machines reach it when that is not the address they
asked. `--tftp` serves the iPXE binaries read-only over TFTP on an
address of its own (RFC 1350 with `blksize`, `tsize` and `timeout`;
port 69 needs root or `CAP_NET_BIND_SERVICE`) from `--ipxe-dir`, by
default the distribution's ipxe package: `/usr/lib/ipxe` (Debian,
Ubuntu) or `/usr/share/ipxe` (Fedora, RHEL, Arch). Every flag can come
from the environment as `UMP_PXE_` and its name (`UMP_PXE_SITE`,
`UMP_PXE_IPXE_DIR`). `--check` reads, fetches, verifies and binds, then
exits; SIGTERM stops the server after the transfers under way. It logs
one line per event to stderr, `-v` every request.

`status` shows the servers of each site (whether they run and serve the
`site.json` in the backend, what they warn of) and the machines: their
status, what they got at their last network boot and why the disk when
their arm or mode says otherwise, the address iPXE had and (`-o wide`)
their rescue system's from its hello. Learned addresses are never where
ump connects but for an armed boot. `--unknown` lists the MACs without a
machine a server saw (sites with `unknown: local`), `--log NAME` a
machine's installation log as its server pushed it (the last megabyte,
every ten seconds while it runs), else the end its report carried, and
how the installation stands on stderr. `disarm` removes a machine's arm;
an installation that is being written stays (exit code 3), and one that
installed keeps its arm until the next `ump provision` records it. The
arm of an unattended installation goes under the server's lock, with
the private addresses it reserved when it wrote nothing (no boot claimed
it, or it failed), and with its outcome when it failed or did not
report; the outcome of an installation whose arm is gone goes too.

`unit` prints `ump-pxe@.service`, the server as a systemd service for
the site its instance names, or with `--check` `ump-pxe-check@.service`,
its check with the same settings: the units of the deb and rpm
packages, for a hand install, with `--exec` naming where ump is
(default `/usr/bin/ump`). Under systemd the server also takes the
backend's secrets from credentials of their names ([as a
service](pxe.md#as-a-service)).

## `ump config`

Every entity of `ump config` answers the same verbs: `list` (with `-o
table|wide|json|yaml`; `wide` adds what the table holds back, where
there is anything, and `json` and `yaml` print the entries as data),
`get NAME` (`show` and `g` are the same) prints one, `create` or `add`
makes one, `edit [NAME]` opens one entry or the whole file, `delete` or
`remove` takes one away.

```
ump config isp         list|types|add|remove|test
ump config os          list|get|create|edit|delete|update|default
ump config disk-layout list|get|create|edit|delete
ump config firewall    list|get|create|edit|delete
ump config network     list|get|create|edit|delete
ump config user        list|get|create|edit|delete
ump config userdata    list|get|create|edit|delete
ump config key         show|list|add|remove
ump config pxe         list|get|create|edit|delete|apply
ump config state       view|setup|set|migrate|clear|pull|push|test|locks|unlock
```

An entity called without a verb prints its help. The verbs have the
same short forms under every entity, and the entities short names of
their own, so `ump c o ls` is `ump config os list`:

| Long | Short |
|---|---|
| `config` | `c`, `cfg` |
| `isp` | `i`, `provider`, `account` |
| `os` | `o`, `profile` |
| `disk-layout` | `dl`, `layout` |
| `firewall` | `fw` |
| `network` | `net` |
| `user` | `u` |
| `userdata` | `ud` |
| `key` | `k` |
| `pxe` | `px` |
| `state` | `st` |
| `list` | `ls`, `l` |
| `get NAME` | `g`, `show` |
| `view` | `v`, `show` |
| `create` | `c`, `new`, `add` |
| `add` | `a`, `new`, `create` |
| `edit` | `e` |
| `delete` | `d`, `rm`, `remove` |
| `remove` | `rm`, `d`, `delete` |
| `update` | `up` |
| `default` | `def` |
| `test` | `t` |

`ump server` is `s` or `srv`, its `show` also `v` or `view`, and its
`add` and `remove` take the short forms above.

`ump config isp` is the [provider accounts](providers.md): `list` shows
them in a table (type, the servers the last listing found, settings,
and where each secret comes from; `-o wide` spells the references out),
`add` is the wizard on a terminal and the non-interactive form with
arguments. A command group refuses an unknown word with exit code 2.
`ump config os` is the [profiles](profiles.md): the first run
downloads the published profiles, layouts, firewalls, networks, users
and userdata into `~/.config/ump/profiles`, `list` shows what is there
(the default marked with `*`, the private networks of each, and whether
each is published or yours), `get` prints one,
`create [NAME]` asks on a terminal what the profile should hold (the
name when none is given; the image, from the storage's `os/index.json`; the disk layout; the
firewall; the users from `users.yaml`, a new one defined on the spot;
the kernel switches; the time zone; the userdata; the interface names)
and writes it, or with `--from NAME` copies another
profile and opens it in your editor, `edit NAME` opens it and checks it
afterwards (an invalid profile is kept, with the problem named; a
published profile is refused, make your own from it), `delete NAME`
removes it, `update` fetches the published profiles (`ubuntu-26.04`,
`ubuntu-24.04`, `ubuntu-22.04`, `debian-13`, `debian-12`, `nixos-25.11`, `archlinux`, `cachyos`, `freebsd-15.1`, `freebsd-14.5`) and the published entries of
`layouts.yaml`, `firewalls.yaml`, `users.yaml` and `userdata.yaml`
again, replacing them and keeping yours, and adds the published
networks `networks.yaml` lacks, keeping the others, a published one you
changed included (one that would overlap yours is left out),
`default [NAME]` shows or sets the default profile. `ump server set
REF --profile NAME` remembers which profile a server is reinstalled with
(`servers:` in the configuration file), `--clear` forgets it.
`ump config disk-layout` (`dl`) is the same for the named [disk
layouts](disk-layouts.md) in `layouts.yaml` that profiles refer to:
`list` shows each with its parts and whether it is valid, `get` prints
one, `create NAME
--from NAME` copies an entry (the file's comments survive) and opens
it in your editor (on a terminal it asks for the name and the entry to
start from when they are not given), `edit NAME` opens that layout
alone and puts it back when it is valid, the others untouched, `edit`
without a name opens the whole file and checks every layout afterwards,
`delete` removes one. `ump config firewall`
(`fw`) is the same for the named [firewalls](firewalls.md) in
`firewalls.yaml` (`default`: ICMP and SSH; `web`: plus HTTP and HTTPS;
`open`: none), which a profile names in its `firewall` field; `ump
server reinstall --firewall NAME` picks one for an installation. `ump
config network` (`net`) is the same for the named [private
networks](networks.md) in `networks.yaml` (`default`: `10.0.0.0/24`),
which a profile names in `network.private` (one, a list, or `none` for
no address); a
new one may not be called `none`, networks may not overlap (`create`
warns about a copy until its `cidr` changes, `edit` refuses it), `list`
shows each network's CIDR, the addresses it gives and the reserved
ones, and `ump server reinstall --private-network NAME[,NAME]` picks
them for an installation. `ump
config user` (`u`) is the same for the named [users](profiles.md#users)
in `users.yaml` (`ump`, the administrator UMP provides), which a
profile lists by name in `users`, and `ump config userdata` (`ud`) for
the named [userdata](userdata.md) in `userdata.yaml` (`ubuntu`, what
every Ubuntu gets), the scripts a profile lists in `userdata` to run
in the new system before its first boot.

Without arguments and on a terminal, `ump config isp add` is an
interactive wizard. On a fresh system it first asks whether everything
should stay in `~/.config/ump` on this machine, and runs the backend
wizard (`ump config state setup`) when the answer is no, so that a team's
first account lands in the shared state. Then it asks for the provider type, an account name and
the credentials; the secrets become files under `secrets/` in the state,
readable only by you, wherever it lives (environment variables or
a command such as `pass show ...` are for the non-interactive form
below), then it tests the credentials with one API call and writes the
account to the configuration. For OVHcloud it can request a consumer key for you and hand
you the validation URL. `q` at any menu or yes/no question leaves the
wizard, and Ctrl-C aborts at any prompt; an account is written only after
its test passed (or you chose to save it anyway), so leaving never saves a
half-entered account. Without a terminal it refuses with exit code 3.

`ump config isp add <type> <name> --set KEY=VALUE ...` is the
non-interactive form. A value is plain text or a secret reference: `env:NAME`,
`file:PATH`, `command:CMD`. The credentials are tested before saving
unless `--no-test` is given; `ump config isp types` lists the settings of
every provider type. `view` shows the configuration with plaintext
secrets redacted (references are shown as they are), `test` checks every
account, `remove` deletes an account together with the secret files the
wizard created for it.

### `ump config pxe`

The machines ump boots over the network ([PXE serving](pxe.md)), in
`pxe.yaml` in the home:
each with its MACs, its site, its standing mode (`local`, the disk,
`rescue`, UMP's rescue system at every boot, or `install`, an
unattended installation once), its installed system's network and
reinstall's values for it, under `defaults` and its site's values. A
site's `jump` is the host SSH to its machines goes through, ump's and
Ansible's (ssh's `ProxyJump`): `[user@]host[:port]`, several
separated by commas; a host that is an ump server's name stands for its
administrator at its address, as `ump ssh` logs in there. The machines
are the servers `pxe/NAME` of the account `pxe`, which comes by itself,
listed from `pxe.yaml` (never from the listing cache) with what their
PXE servers report: the status (`local`, `rescue`, `armed rescue`,
...), the architecture and the product. Only a configured address (a
static `network.ipv4` or `address:`) is theirs; one without is left out
of the inventory. A machine a hand edit took out of `pxe.yaml` stays in
the state until `delete`, which `apply` says.
`list` shows each with its status and when a PXE server of its site saw
it, `get NAME [--merged]` prints one as written or with what it gets
from above, `create NAME --mac MAC [--site S] [--mode M] [--set
KEY=VALUE]` adds one (in your editor on a terminal without `--mac`),
`edit [NAME] [--yes]` opens one or the whole file, saved once valid (a
machine taken out of it leaves the fleet as with `delete`, asked
first), `delete NAME` removes it, also one already gone from the file,
with its state entry and what its site holds of it. Each of them ends
with `apply`, which checks the file and renders `site.json`, what the
PXE servers of each site serve, into the backend (`.pxe/<site>/`); a
hand edit of `pxe.yaml` reaches no server before it. `apply` also arms
the installation of each machine with `mode: install` that ump has no
installation of and that has no arm or outcome, after listing them with
the disks they may erase and one question (`apply --yes` answers it;
the other verbs ask on a terminal, and without one nothing is armed,
exit code 3); the next `ump provision` records it. An invalid
`pxe.yaml` is exit code 2, a change of the site or MACs of a machine
whose boot is armed exit code 3 (in every save and `apply`; `ump pxe
disarm` first), servers that do not take the new `site.json` within 30
seconds exit code 5.

### `ump config state`

[The state backend](state.md): `view`, `setup` (on a terminal, a
wizard that picks a backend and, when this machine holds state, offers
to migrate it there; a backend that holds state is used as it is),
`set --url URL` (use a backend as it is, from flags), `migrate --to
URL` (copy the state there first), `clear` (the local directory again),
`pull` and `push` for the mirror by hand, `test`, and `locks` and
`unlock SERVER|fleet` for the locks that `reinstall` and `rescue` take
of a server, and `provision` of the fleet. `UMP_STATE` in the
environment names the backend ahead of the pointer file.

### `ump config key`

UMP has its own SSH key pair, generated on first use (by `ump config key
show` or the first `ump server rescue`) at `~/.config/ump/staging_ed25519`, or at the
path set as `staging.key` in the configuration. It is what rescue
systems and installed systems are reached with, so it works whatever
personal keys are around. `ump config key get` prints the public key and
its fingerprints (`-o json` for scripts); put the public key wherever
UMP should be able to log in. The subcommands keep more public keys
under names in `~/.config/ump/keys.yaml`, for the `keys` of
[users](keys.md): `add NAME --file FILE` (every key line of the
file; a second one becomes `NAME-2`), `add NAME --line 'ssh-... AAAA...'`,
`add NAME --agent` (what `ssh-add -L` lists), `add` alone on a terminal
(asks for the name and where the key comes from), `list` (with `ump`, UMP's
own) and `remove NAME`. The names `ump`, `local` and `agent` are taken.
`rescue REF...` chooses the keys that go into every rescue system next
to UMP's (`staging.keys`), `rescue` alone shows them, `rescue --clear`
drops them; see [keys in rescue systems](keys.md#keys-in-rescue-systems).

## Examples

```console
# set up provider accounts interactively, or without a terminal:
$ ump config isp add
$ ump config isp add hetzner-robot main --set login=env:HROBOT_USER --set password=env:HROBOT_PASS
$ ump config isp test main

# what do I have?
$ ump server list
$ ump server list -o wide --account main
$ ump server list -o json | jq '.[] | select(.status=="off")'
$ ump server show web-01
$ ump server rename web-01 prod-web-01
$ ump server rdns set prod-web-01 prod-web-01.example.net
$ ump server reboot prod-web-01 --wait
$ ump server disks prod-web-01             # what is on its disks, without writing to them
$ ump server rescue prod-web-01            # into a root shell of the rescue system
$ ump server rescue prod-web-01 --yes -- lsblk
$ ump server unrescue prod-web-01 --reboot
$ ump ssh prod-web-01 -- uptime

# reinstall one server
$ ump server reinstall web-01 --dry-run            # the plan on that machine, nothing erased
$ ump server reinstall web-01                      # the profile set for it, else default
$ ump server reinstall web-01 --profile web --layout lvm-raid1 --firewall web
$ ump server reinstall web-01 --user oleg:local --userdata ubuntu,web
$ ump server set web-01 --profile web              # from now on without --profile

# several at once, then one provisioning run
$ ump server multiinstall web-01 web-02 --group web --dry-run
$ ump server multiinstall --plan fleet.yaml --parallel 4

# Talos (docs/talos.md)
$ ump server reinstall web-01 --profile talos-1.15 --machine-config controlplane.yaml --disks /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001
$ ump server reinstall web-01 --profile talos-1.15 --machine-config controlplane.yaml --disks /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001,/dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0002   # a mirror

# without a terminal (CI, agents): --yes, and -o json for the result
$ ump server reinstall hetzner-cloud/234567 --yes -o json
$ ump server rescue web-01 --yes -- lsblk

# the profiles and what they refer to
$ ump config os list
$ ump config os create web                         # from default, then your editor
$ ump config disk-layout get lvm-raid1
$ ump config firewall create mail --from default
```

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | generic error, including a failed installation (the server stays in the rescue system; with FreeBSD that is the UMP FreeBSD rescue system once the first step staged it, and the message says what the disks hold). The message says when the installer stopped before anything was written to the disks (its own status 2). With `--keep-data` it says whether the installer began to write: after it did, the old root is gone or moved aside and the volumes the plan keeps hold their data; nothing was written when the installer could not be fetched, the plan file could not be read back, was a refusal, or had no hash or not the hash the installer printed, or an older installer failed with another status than 2 before its line `==> keep-data: writing begins` |
| 2 | usage or validation error |
| 3 | aborted: the question was answered no or left, Ctrl-C or the end of the terminal stopped the command (under `nohup` it goes on), or there was no terminal and no `--yes`; with `--keep-data` also an installer that stopped before anything was written (its status 2: it refused the machine or the plan, or failed before its first write), and a plan `--yes` does not accept: nothing failed, nothing was written; with `disks --rescue` also a server without a provider's rescue system, and with `disks` in the rescue system one that another ump works on |
| 4 | provider API error, or an account that could not be listed |
| 5 | the server did not answer in time (rescue system, the UMP FreeBSD rescue system of an installation of FreeBSD, reboot, new system, Talos on port 50000), or there is no way in that may carry the machine configuration of Talos, or the connection to it ended while the installer ran, or a rescue system showed another host key or another word than ump expects, or it runs FreeBSD and the provider's rescue system is no way (`--via direct`, no such system); with `--keep-data` the message says whether the installer had begun to write; with `disks` no login got in, or the connection ended during the look |
| 6 | provisioning failed: Ansible did not complete; the hosts that failed or were unreachable are named (after a reinstall, the server is installed and recorded) |
