# UMP — Universal Machine Provisioner

UMP is a set of related tools around one command line tool, `ump`, which
puts **the same operating system, in the same shape, on any server**: a
dedicated server rented from a bare metal provider, a VM in a public
cloud or a machine of your own booted over the network, from one profile
that says what the machine should become. *Universal* means just that:
any machine, whatever the provider, installed the same way.

Every provider has its own API, its own rescue system, its own stock
images and its own way of doing networking. UMP hides all of that behind
one CLI. `ump server list` shows the servers of every configured account;
`ump server reinstall NAME` boots a server into UMP's own rescue system,
erases its disks and installs an operating system (Ubuntu, Debian,
NixOS, Arch Linux, CachyOS, FreeBSD or Talos) the way a profile says, or with
`--keep-data` replaces the old system alone and keeps its data volumes
where they were; `ump ssh NAME` logs in. The result is a homogeneous fleet: the same
base system, disk layout, users and keys, firewall and interface names on
every machine, whatever it is and wherever it runs, ready for Ansible or
whatever configures it from there.

The same listing is the **inventory** of that fleet: one table over all
providers, in JSON for whatever consumes it (Ansible as its inventory
among them), with what changed since the last look, with the servers'
prices (from the API where it tells, set by hand where it does not) and
facts of your own, and with servers no provider lists added by hand. A
provisioner that already knows every machine needs no second tool to
count them. See [inventory](docs/inventory.md).
Everything ump keeps, the accounts and secrets, the profiles, its key,
the state of the servers and the listing cache, is one directory, its
[home](docs/state.md): yours alone in `~/.config/ump`, or behind a
backend of your choice (a directory, SSH, S3, R2, HTTP, Consul, Vault)
that a team shares, mirrored on each machine and locked per server.

```console
$ curl -fsSL https://ump.zhurko.de/dl/get.sh | sh   # Linux or macOS, amd64 or arm64
$ ump config isp add                             # add a provider account (wizard)
$ ump server list                                # every server of every account
$ ump config os create mine --from ubuntu-26.04   # your profile: image, disks, users, firewall
$ ump server reinstall web-01 --dry-run --no-provision   # the plan on that machine, nothing erased
$ ump server reinstall web-01 --no-provision     # erase, install, reboot, verify
$ ump ssh web-01
$ cd ~/src/infra                                 # your infrastructure repository (Ansible)
$ ump server reinstall web-02 --group web        # install, then provision: common, web
$ ump server multiinstall --plan fleet.yaml      # several at once, each its own, then one run
```

The [quickstart](docs/quickstart.md) walks through these with their
output. Once a day ump says when a newer release is published, and the
same one-liner updates it; the scripts, images and profiles it uses come
from the storage at every use, so they are current without a new binary.

## The tools

The command line tool is one of several that belong together. The last
two have repositories of their own.

| Tool | What it is |
|---|---|
| [The CLI](docs/cli.md) | `ump`: lists, installs, rescues, powers and provisions your servers |
| [The Go library](docs/library.md) | the providers (`pkg/provider`), the profiles (`pkg/profile`), the installation (`pkg/install`) and the look at a server's disks (`pkg/disks`) for other programs |
| [The PXE server](docs/pxe.md) | `ump pxe serve`: boots machines of your own into UMP's rescue system over a private network |
| [The rescue system](images/rescue/README.md), [the installer](install/README.md), [the OS images](images/base/README.md) | what a server fetches from UMP's storage when it is installed; this project builds and publishes them |
| [ofzhur.ansible](https://github.com/ofzhur/ansible) | the Ansible collection for what follows the installation: users and keys, a firewall, a WireGuard mesh, and plugins that read the inventory from ump |
| [meshi](https://github.com/ofzhur/meshi) | a Cluster API infrastructure provider that keeps an inventory of rented servers (Hetzner so far) in Kubernetes and operates them, with ump's provider layer as a library; it does not provision clusters yet |

## Platforms

What ump works with: the providers whose machines it finds and controls,
the operating systems it puts on them, and the configuration management
that takes over from there. See [platforms](docs/platforms.md).

**Providers.** Every account's machines are listed together, with their
prices where the provider says them; ump shows, renames, powers and
reinstalls them and sets their reverse DNS:

| Provider | Type | Servers | Rescue system for ump |
|---|---|---|---|
| Hetzner Robot | `hetzner-robot` | dedicated servers | yes |
| Hetzner Cloud | `hetzner-cloud` | the servers of a project | yes |
| OVHcloud | `ovh` | dedicated servers, VPS and Public Cloud instances | yes |
| DigitalOcean | `digitalocean` | droplets | no: ump must be able to log in before it installs |
| Linode (Akamai) | `linode` | cloud instances | yes: Linode's rescue mode, set up through its console |
| Vultr | `vultr` | cloud instances and bare metal servers | no: Vultr reinstalls with UMP's key when needed |
| by hand | `manual` | any machine with an address (`ump server add`) | no: ump must be able to log in |
| network boot | `pxe` | your own machines on a private network (`pxe.yaml`) | yes: a network boot from `ump pxe serve` |

Several accounts per provider are fine. [ISPs](docs/isps.md) says
what each does in detail, [provider accounts](docs/providers.md) how to
set them up. The providers are a Go library too, for programs that list
and control servers without the CLI, with the hardware the Hetzner APIs
state, and so are the profiles and the installation ([Go
library](docs/library.md)). Machines without a
provider, your own or on an ISP's private network, boot UMP's rescue
system over the network from `ump pxe serve`, the PXE server of their
site, to which the site's DHCP server points them ([PXE
serving](docs/pxe.md)).

**Operating systems.** Server systems out of the box, the same on every
machine, for amd64 and arm64, booting from UEFI and, on amd64, BIOS:
Ubuntu 26.04 (the default), 24.04 and 22.04 LTS and Debian 13 and 12,
prebuilt by UMP with LVM, md, netplan, SSH and the tools a server needs,
and nothing that does not belong there (no cloud-init, no snaps); and
NixOS 25.11,
installed from NixOS's public servers and its stable channel, with the
profile as NixOS modules; and, on amd64, Arch Linux and CachyOS
(experimental), rolling, installed with `pacstrap` from their mirrors.
Each gets the
same disks, users and keys, interface names, firewall and message of
the day. FreeBSD 15.1 and 14.5 are new: the release's own distribution
sets with the root on ZFS, the same users, keys, interface names and
firewall rules (as pf), installed through a second rescue system that
is FreeBSD itself; shown in QEMU so far, on no real server yet, and
without some of what the others have
([FreeBSD](docs/oses.md#freebsd)). Talos 1.15 and 1.14, the system for
Kubernetes, is new too and shown in QEMU so far: its own disk image on
one disk, or on two as a mirror, the others left alone, with a machine
configuration that you bring in place of users, firewall and userdata
([Talos](docs/talos.md)). See [operating systems](docs/oses.md).

**Provisioning** follows the installation: run from the root of your
infrastructure repository, `ump server reinstall` puts the new server
into its Ansible inventory, in the group `common` and the groups of
`--group`, and runs the repository's playbooks over the fleet, each
play on the hosts its `hosts:` names, with the collection
[ofzhur.ansible](https://github.com/ofzhur/ansible) for users and keys
first. `ump provision` converges the fleet at any time (`--hosts` for
some of it), one run at a time, logging in as each server's
administrator; you log in as yourself. The inventory is a host file per
server, or ump itself (`ump server list -o ansible`, read by the plugin
`ofzhur.ansible.ump`). `--no-provision` installs only. With the facts
in a central storage (the fact cache `ofzhur.ansible.facts`: S3, R2,
Consul, Vault, SSH), servers can also pull the repository themselves
([provisioning](docs/provisioning.md)).

## The objects

Nine kinds of things are configured, all as YAML in `~/.config/ump/`,
each with its own `ump config` command (`list`, `get`, `create`,
`edit`, `delete`; `create` and `add` ask their questions on a terminal;
`edit NAME` opens that one entry in your editor, `edit` alone the whole
file):

| Object | Command | What it is |
|---|---|---|
| [Provider accounts](docs/providers.md) | `ump config isp` | credentials for a provider API; secrets as references to files, environment variables or commands, so that they need not be in the configuration itself |
| [OS profiles](docs/profiles.md) | `ump config os` | what a server becomes: image, disk layout, users and keys, userdata, firewall, kernel command line |
| [Disk layouts](docs/disk-layouts.md) | `ump config disk-layout` | partitions, md arrays, volume groups and volumes, written once and applied to whatever disks a server has |
| [Firewalls](docs/firewalls.md) | `ump config firewall` | the input policy and the allowed ports, on the host and for the ports containers publish |
| [Private networks](docs/networks.md) | `ump config network` | an IPv4 network in which every server ump installs gets an address of its own, kept across reinstalls, for the roles that connect the servers |
| [Users](docs/users.md) | `ump config user` | the accounts of an installed system: sudo, groups, shell, keys; listed by name in profiles, the first with sudo is the administrator |
| [Userdata](docs/userdata.md) | `ump config userdata` | what a freshly installed system gets on top of the profile: a script for Ubuntu, Debian, Arch Linux, CachyOS and FreeBSD, a NixOS module for NixOS; listed by name in profiles |
| [Keys](docs/keys.md) | `ump config key` | UMP's own SSH key, and public keys kept under names for the users |
| [PXE machines](docs/pxe.md) | `ump config pxe` | the machines ump boots over the network: their MACs, sites and jump hosts, how they boot, their installed system's network |

The first use downloads the published defaults: the profiles
`ubuntu-26.04` (the default: Ubuntu 26.04 on every disk as one volume
group, the sudo user `ump` with your keys, ICMP and SSH open),
`ubuntu-24.04`, `ubuntu-22.04`, `debian-13`, `debian-12`,
`nixos-25.11` (NixOS from its
stable channel, see [NixOS](docs/oses.md#nixos)), `archlinux` (Arch
Linux from its mirrors, see [Arch Linux](docs/oses.md#arch-linux)) and
`cachyos` (experimental: Arch with CachyOS's x86-64-v3 packages, see
[CachyOS](docs/oses.md#cachyos)), `freebsd-15.1` and `freebsd-14.5`
(FreeBSD with its root on ZFS, see [FreeBSD](docs/oses.md#freebsd)),
`talos-1.15` and `talos-1.14` (Talos on one disk, or on two as a mirror,
see [Talos](docs/talos.md)),
the layouts `lvm-linear`,
`lvm-striped`, `lvm-raid1` and `lvm-example`, and for FreeBSD `zfs`,
`zfs-mirror` and `zfs-raidz`, the firewalls `default`,
`web` and `open`, the private network `default` (`10.0.0.0/24`, which
every published profile but those of Talos names) and the user `ump`. They are templates: make your own
from them (`ump config os create`, `ump config user create`, ...), and
`ump config os update` refreshes the published ones while keeping yours.

## How an installation works

1. ump looks the server up at its provider and resolves the profile on
   your machine: the layout, the firewall, the users' keys.
2. The server is brought into **UMP's rescue system**, a Debian that runs
   from RAM with the disks untouched: by a `kexec` from the running system
   when that lets UMP in as root, else through the provider's rescue
   system and a `kexec` from there. Either way the environment is the same
   at every provider.
3. The **installer** is fetched from the storage and run there with the
   resolved profile: it plans every partition, array and volume against
   the disks it finds, wipes the disks, builds the layout, unpacks the
   image, and configures what depends on the machine (hostname, network
   with uniform interface names, users and keys, userdata, firewall, boot
   loader for UEFI and BIOS).
4. The server reboots into the new system; ump waits until it answers
   over SSH with UMP's key and reports what came up.

[Talos](docs/talos.md) goes on one disk alone, or on [two as a
mirror](docs/talos.md#two-disks-as-a-mirror), and has no SSH: ump asks it
for a certificate of its cluster instead.

`--dry-run` stops after the plan. Everything the server fetches (the
rescue image, the installer, the profiles, the OS image) comes from one
**storage**, `https://ump.zhurko.de/dl` by default, which can be [one of your
own](images/rescue/README.md#your-own-storage).

## Documentation

**Getting started**

| Document | Contents |
|---|---|
| [Quickstart](docs/quickstart.md) | install ump, decide where it keeps its things, add an account, look at the defaults, dry-run and reinstall a server, log in |
| [Concepts](docs/concepts.md) | the vocabulary and how the pieces fit, briefly |
| [Inventory](docs/inventory.md) | the listing as the inventory of the fleet: formats, the Ansible inventory, what changed, prices, attributes, servers added by hand |
| [The state backend](docs/state.md) | where ump keeps everything: the local directory, or a backend shared by a team (a directory, SSH, S3, R2, HTTP, Consul, Vault), the setup wizard and migration, the mirror, locks per server |
| [Unus mundus](docs/unus-mundus.md) | ump's first name and the idea behind its design: what *unus mundus* means, where it comes from (Dorn, Jung, Pauli), what it stands for in ump and what it does not claim |

**Objects**

| Document | Contents |
|---|---|
| [Provider accounts](docs/providers.md) | the provider types, their credentials, the wizard and the non-interactive form, secrets |
| [OS profiles](docs/profiles.md) | every field of a profile, the default profile, users, keys and the administrator, managing and using profiles |
| [Disk layouts](docs/disk-layouts.md) | parts, sizes and rules, the published layouts, examples with md and LVM |
| [Keeping the data](docs/keep-data.md) | `reinstall --keep-data`: the old system replaced, its volumes kept and mounted where they were; what to do before, what is formatted, kept, set aside and left untouched, the plan and its two questions, LVM, md, LUKS, btrfs and ZFS, what is refused and what to do then, the way back, recovery after a failure |
| [Firewalls](docs/firewalls.md) | policy and allowed entries, forwarded ports of containers, the published firewalls |
| [Private networks](docs/networks.md) | the networks, the default one, servers in several, addresses given automatically or by hand, kept and never shared; the inventory variables for a mesh per network; uplinks apart from them; provider uplinks (vRack, vSwitch, VPC) |
| [Users](docs/users.md) | the fields of a user, the administrator and root, the published user, managing and using users |
| [Userdata](docs/userdata.md) | what a new system gets on top of its profile: fields, how it runs, the published entries, managing and using them |
| [Keys](docs/keys.md) | UMP's own key, the key references, named keys and how they reach a server |

**Platforms**

| Document | Contents |
|---|---|
| [Platforms](docs/platforms.md) | what ump works with: providers, operating systems, configuration management (Ansible) |
| [ISPs](docs/isps.md) | what each provider type does in detail: IDs, prices, power, reverse DNS, the way into a rescue system, what reinstall needs |
| [PXE serving](docs/pxe.md) | machines booted over the network on a private network: `pxe.yaml`, sites and jump hosts, unattended installations, `ump pxe serve`, the DHCP server's recipes (dnsmasq, ISC dhcpd, Kea), troubleshooting |
| [Operating systems](docs/oses.md) | what ump installs out of the box: Ubuntu 26.04, 24.04, 22.04, Debian 13, 12, NixOS 25.11, Arch Linux and CachyOS (experimental), FreeBSD 15.1 and 14.5 and Talos 1.15 and 1.14 (new, shown in QEMU), what every system gets, how each is installed, NixOS configuration and userdata as modules, FreeBSD's two rescue systems and what is not there yet |
| [Talos](docs/talos.md) | the system for Kubernetes, from an empty folder to a Ready node: which disk is erased, two disks as a mirror and what to do when one dies, who can read the machine configuration, what ump checks and changes in it, more control planes and workers, the network, upgrades, what to do when it goes wrong |
| [Benchmarks](docs/benchmarks.md) | the eight systems on one bare-metal server: installation times, tuning, CPU, memory, disk, network and HTTP results |
| [Base images](images/base/README.md) | the Ubuntu and Debian systems UMP builds, what they hold and their defaults |

**Reference**

| Document | Contents |
|---|---|
| [CLI](docs/cli.md) | every command with its flags, output formats and exit codes |
| [Configuration](docs/configuration.md) | `config.yaml`, where everything lives, secret references, the storage and UMP's key |
| [Rescue image](images/rescue/README.md) | UMP's own rescue system and how it is built, published and entered; the layout of the storage |
| [Provisioning](docs/provisioning.md) | after the installation: groups and playbooks (`--group`, `ump provision`, `ump server set --group`), the infrastructure repository, the inventory (host files in the repository or in a storage, or ump itself), ump's logins and yours, the fleet's lock, Ansible with the collection ofzhur.ansible, facts in a central storage and servers that pull |
| [Next steps](docs/next-steps.md) | after the first installations (draft): an infrastructure repository, security profiles, advanced configurations, and professional help |
| [Troubleshooting](docs/troubleshooting.md) | when the rescue system does not answer or the installed system does not boot: getting a server back, finding out without a console, a case study, contributing fixes |
| [Installer](install/README.md) | what runs in the rescue system: disks, md and LVM, the system, users, userdata, firewall, the boot loader |
| [Published profiles](profiles/README.md) | the directory the published profiles, layouts, firewalls, networks, users and userdata come from, with their index |
| [Go library](docs/library.md) | ump's providers (`pkg/provider`), profiles (`pkg/profile`), installation (`pkg/install`) and look at a server's disks (`pkg/disks`) as a Go library for other programs: building a provider from settings, listing, capabilities by type assertion, hardware facts and their units, reading and resolving profiles, the published profiles of a storage, installing a server in steps with a checkpoint, the provider's rescue system on its own (`RescueEntry`), a wipe of every disk from there (`Wipe`; no secure erase), what is on the disks without writing to them, a decision about the disks that is checked right before the first write, fakes of a server and its provider for a program's tests (`pkg/install/installtest`), the SSH transport, errors, stability |
| [Roadmap](docs/roadmap.md) | what is there, what comes next, open questions |
| [Skill](docs/skill.md) | operating a fleet and its Ansible repository with an AI agent: the skill for today's commands in [skills/ump](skills/ump/SKILL.md), and the design outline of what it grows into |

## Principles

- **A CLI is enough.** No database, no central state: one static
  binary, a configuration directory, the provider APIs and the machine
  itself. The provider APIs are the inventory; ump caches listings only
  to show what changed. ump's one daemon is optional: the PXE server,
  which serves what the CLI armed, reports what it saw and decides
  nothing.
- **"Rescue → partition → unpack → configure → reboot" is universal.**
  Every provider can get a machine into some Linux with SSH. UMP uses
  that once, to get into its own rescue system, and from there the work
  is identical everywhere.
- **Provider differences belong at the edges.** A provider answers a few
  questions: which servers exist, how to reset them, how to get into a
  rescue system. Its quirks stay in its package.
- **Declarative inputs, a visible plan, explicit confirmation.** Profiles,
  layouts and firewalls are checked when edited; `--dry-run` shows the
  plan on the machine; nothing destructive happens without a yes, and
  nothing prompts without a terminal.
- **Usable by scripts and agents as by people.** `-o json` everywhere,
  stable exit codes, `--yes` where something is destructive, secret
  references instead of secrets.

## Non-goals

- Being a configuration management tool. UMP stops at "reachable,
  consistent base system" and hands off to Ansible: it puts the server
  into the inventory and runs the playbooks, Ansible does the rest.
- Lifecycle orchestration of fleets (autoscaling, scheduling,
  reconciliation loops). The command line tool is an operator's tool,
  not a control plane; meshi, which runs in Kubernetes, is a separate
  program.
- Ordering, billing or contract management at providers.
- Replacing Terraform for cloud resources. UMP is happy to take over
  instances that something else created.

## The name

UMP stands for Universal Machine Provisioner. It was first the Unus
Mundus Provisioner: *unus mundus* is Latin for "one world", the idea
that the many things of the world rest on one underlying unity. The
name changed, the idea still describes the design: beneath many
providers, one rescue system, one profile, one inventory and one state.
Where it comes from, and what it does not claim: [unus
mundus](docs/unus-mundus.md).

## Author

UMP is made by Oleg Zhurko <oleg@zhurko.de>, a DevOps and infrastructure
engineer, as a learning and research project; there is no paid
installation, support or consulting around it. Issues and pull requests
are welcome here (see [contributing](CONTRIBUTING.md); security problems
go privately, see [security](SECURITY.md)).

## License

Apache License 2.0; see [LICENSE](LICENSE) and [NOTICE](NOTICE). Use it,
change it, ship it, commercially or not; keep the license and the
notice with copies, and name your changes. The images it installs stay
under their own licenses (Ubuntu, Debian, FreeBSD and the software in
them).
