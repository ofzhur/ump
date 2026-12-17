# OS profiles

A profile says what a server becomes when `ump server reinstall` installs
it: which operating system image, which [disk layout](disk-layouts.md),
which users with which SSH keys, which [userdata](userdata.md) runs in
the new system, what the [firewall](firewalls.md) lets in, the kernel
command line, the interface names and the [private
networks](networks.md) the server gets an address in. It is one YAML
file per profile.

```console
$ ump config os list
    NAME           OS             DISKS        USERS     FIREWALL   PRIVATE   FROM        DESCRIPTION
*   ubuntu-26.04   ubuntu-26.04   lvm-linear   ump       default    default   published   Ubuntu 26.04 on every disk as one linear volume group; the sudo user ump with your keys, no root over SSH; ICMP and SSH open, nothing else.
    ubuntu-24.04   ubuntu-24.04   lvm-linear   ump       default    default   published   Ubuntu 24.04 on every disk ...
    ubuntu-22.04   ubuntu-22.04   lvm-linear   ump       default    default   published   Ubuntu 22.04 on every disk ...
    web            ubuntu-26.04   lvm-raid1    ump,ops   web        default   yours       Web servers
* the default (ump config os default NAME changes it); published profiles are replaced by ump config os update, make your own with ump config os create NAME --from ubuntu-26.04
```

## Where profiles live

Profiles are files in the profiles directory next to the configuration,
`~/.config/ump/profiles/` (`$XDG_CONFIG_HOME/ump/profiles/` when that is
set), one `NAME.yaml` per profile, plus the files of named entries
the profiles refer to: `layouts.yaml` with the [disk
layouts](disk-layouts.md), `firewalls.yaml` with the
[firewalls](firewalls.md), `networks.yaml` with the [private
networks](networks.md), `users.yaml` with the [users](#users) and
`userdata.yaml` with the [userdata](userdata.md).
The first command that needs the directory creates it and downloads
the published files from the storage, so that there is always
something to look at and start from.

**Published and yours.** The published profiles
([`ubuntu-26.04.yaml`](../profiles/ubuntu-26.04.yaml),
[`ubuntu-24.04.yaml`](../profiles/ubuntu-24.04.yaml),
[`ubuntu-22.04.yaml`](../profiles/ubuntu-22.04.yaml),
[`debian-13.yaml`](../profiles/debian-13.yaml),
[`debian-12.yaml`](../profiles/debian-12.yaml): the same profile with
each image and the userdata of its distribution; [`nixos-25.11.yaml`](../profiles/nixos-25.11.yaml) and
[`archlinux.yaml`](../profiles/archlinux.yaml), the same for NixOS, Arch Linux and CachyOS;
[`freebsd-15.1.yaml`](../profiles/freebsd-15.1.yaml) and
[`freebsd-14.5.yaml`](../profiles/freebsd-14.5.yaml), the same for
FreeBSD, with a ZFS layout) and the published entries of the named files (the
layouts `lvm-*` and `zfs*`, the firewalls `default`, `web` and `open`, the network
`default`, the user `ump`) are templates: `ump config os update` fetches them again and
replaces them, which is why `ump config os edit` refuses a published
profile. Make your own instead: `ump config os create NAME` (guided) or
`ump config os create NAME --from ubuntu-26.04` (a copy), `ump config
disk-layout create`, `ump config firewall create`, `ump config network
create`, `ump config user create`. Everything with a name of your own is yours and never touched
by an update; `ump config os list` says which is which in its `FROM`
column. (An entry of yours in a named file under a published name is
replaced by the update too, so give yours their own names. In
`networks.yaml` the update only adds the published networks it lacks:
an edited `default` survives updates, since the servers' addresses were
given in it.)

[`talos-1.14.yaml`](../profiles/talos-1.14.yaml) is there as well, but
not listed: this version of ump does not install [Talos](#talos) yet.

When `ump server reinstall` needs the profile `NAME`, it takes, in this
order:

1. the file itself, when `--profile` is a path (it contains a `/` or ends
   in `.yaml`);
2. `~/.config/ump/profiles/NAME.yaml`;
3. `profiles/NAME.yaml` on the storage (`https://ump.zhurko.de/dl` by
   default, see [configuration](configuration.md#storage)).

Which profile a server is installed with: `--profile`, else the profile
set for the server with `ump server set NAME --profile NAME` (kept in
the configuration file), else the **default profile**: `ubuntu-26.04`
until you change it with `ump config os default NAME`; `ump config os
list` marks it with `*`.

### The index on the storage

With the profiles, `images/upload.sh profiles` (and `make upload`)
publishes an index of them, `profiles/index.json`: each published
profile with its OS, the OS's family (`image`, `nixos`, `freebsd`,
`talos`), the architectures UMP builds the OS for and the profile's
description, and the files of named entries. `needs` lists what each
installation must bring beside the profile: `["machine-config"]` for a
system that wants a machine configuration, as [Talos](talos.md) does. It
is absent for the others, and an ump that does not know it ignores it.
No profile listed today has it. The index is uploaded as it is in the
repository, so a storage of your own may hold the OS for fewer
architectures; `os/<os>/<arch>/manifest.json` is what a storage has.

```json
{
  "profiles": [
    {
      "name": "ubuntu-26.04",
      "os": "ubuntu-26.04",
      "family": "image",
      "archs": ["amd64", "arm64"],
      "description": "Ubuntu 26.04 on every disk as one linear volume group; ..."
    }
  ],
  "sets": ["layouts.yaml", "firewalls.yaml", "networks.yaml", "users.yaml", "userdata.yaml"]
}
```

The index is [`profiles/index.json`](../profiles/index.json) of the
repository, uploaded after the files it names. ump is built with the
same file: its names are the published profiles ump knows, those that
`ump config os update` fetches and `ump config os list` calls
published. ump itself does not read the storage's index. Programs read
it through the [library](library.md#published-profiles); for a storage
that has no index, such as one published by an older `upload.sh`, they
get the list built into ump instead.

## The default profile

[`ubuntu-26.04.yaml`](../profiles/ubuntu-26.04.yaml) is what you get
without changing anything:

```yaml
name: ubuntu-26.04
description: Ubuntu 26.04 on every disk as one linear volume group; the sudo user ump with your keys, no root over SSH; ICMP and SSH open, nothing else.

os: ubuntu-26.04
timezone: UTC

kernel:
  mitigations: false   # mitigations=off: the CPU vulnerability mitigations cost performance
  ipv6: false          # ipv6.disable=1: turn it on when the server needs IPv6
  extra: ""

disks: lvm-linear      # a layout from layouts.yaml, or an inline one

users: [ump]           # users from users.yaml: ump is the administrator, sudo without a
                       # password, UMP's key and the public keys next to your ~/.ssh/id_*

userdata: [ubuntu]     # entries from userdata.yaml, run in the new system before its first boot

firewall: default      # a firewall from firewalls.yaml, or an inline one

network:
  rename: true         # uniform interface names: ext01, ... and int01, ...
  private: default     # an address of its own in 10.0.0.0/24, from networks.yaml
```

Installed with it, a server runs the [UMP Ubuntu 26.04 base
image](../images/base/README.md) with every disk in one volume group
and root as one linear volume over all of it (the
[`lvm-linear`](disk-layouts.md#lvm-linear) layout), the server's name as
hostname, the address and gateway it had before as a static netplan
configuration on `ext01`, the resolvers 1.1.1.1 and 8.8.8.8, UTC, the
sudo user `ump` with UMP's key and your own public keys, no root login
over SSH and no passwords anywhere, an nftables firewall that lets ICMP
and SSH in and nothing else ([`default`](firewalls.md#the-published-firewalls)),
a kernel command line with `mitigations=off`, `ipv6.disable=1` and
`kho=off`, and an address of its own in the private network `default`
(`10.0.0.0/24`), in its host file for the roles that use it. The image brings `tuned` with the `throughput-performance`
profile, the `performance` CPU governor, no cloud-init and no snaps; its
[README](../images/base/README.md#defaults) lists the rest.

To make it yours, create a profile from it: `ump config os create mine
--from ubuntu-26.04`, then `ump config os default mine`. The usual
first changes are your own users (`ump config user create`), `kernel.ipv6:
true` for servers that need IPv6, and a firewall for the server's role.

## Choosing the operating system

The image is the profile's `os` field: the name of a directory under
`os/` on the storage, which holds one archive per architecture (see
[the base images](../images/base/README.md); NixOS has a manifest only,
see [operating systems](oses.md#nixos)). The storage
publishes:

| `os` | Release | Profile published with it |
|---|---|---|
| `ubuntu-26.04` | Ubuntu 26.04 LTS (resolute) | `ubuntu-26.04`, the default |
| `ubuntu-24.04` | Ubuntu 24.04 LTS (noble) | `ubuntu-24.04` |
| `ubuntu-22.04` | Ubuntu 22.04 LTS (jammy) | `ubuntu-22.04` |
| `debian-13` | Debian 13 (trixie) | `debian-13` |
| `debian-12` | Debian 12 (bookworm) | `debian-12` |
| `nixos-25.11` | NixOS 25.11 from its stable channel, installed by `nixos-install` (see [NixOS](oses.md#nixos)) | `nixos-25.11` |
| `archlinux` | Arch Linux, the rolling release, installed by `pacstrap` from its mirrors, amd64 only (see [Arch Linux](oses.md#arch-linux)) | `archlinux` |
| `cachyos` | CachyOS, experimental: Arch Linux with CachyOS's x86-64-v3 packages and server kernel, amd64 only (see [CachyOS](oses.md#cachyos)) | `cachyos` |
| `freebsd-15.1` | FreeBSD 15.1, from its release's distribution sets, with its root on ZFS (see [its layouts](disk-layouts.md#zfs-freebsds-layouts)) | `freebsd-15.1` |
| `freebsd-14.5` | FreeBSD 14.5, the same | `freebsd-14.5` |

The published Ubuntu profiles are the same apart from the image, and
the NixOS one apart from the image and its userdata (`nixos`, a NixOS
module, where the Ubuntu profiles have `ubuntu`, a script). The FreeBSD
profiles differ in the image, the userdata (`freebsd`, a script) and
the layout: `zfs`, where the others have `lvm-linear`
([below](#freebsd)). A system or release is chosen in one of three
ways:

- **A profile per release:** `ump server reinstall NAME --profile
  ubuntu-24.04`, or `ump server set NAME --profile ubuntu-24.04` once,
  after which every reinstall of that server takes it.
- **Your own profile:** `ump config os create NAME` asks which image
  (the list comes from the storage's `os/index.json`), or set `os:` in
  a copy of a published profile; `ump config os default NAME` then
  makes it the default.
- **For one installation:** `ump server reinstall NAME --os
  ubuntu-22.04` overrides the profile's image and changes nothing else
  (between Ubuntu and NixOS the userdata must change too, and between
  FreeBSD and the others the layout, so take the other profile
  instead).

More images come later; [the storage
layout](../images/rescue/README.md#your-own-storage) says what an image
directory must hold, and anything that follows it works with any `os`
name (`ump config os create` takes "another name" for it).

### FreeBSD

[`freebsd-15.1.yaml`](../profiles/freebsd-15.1.yaml) is [the default
profile](#the-default-profile) with FreeBSD's image, the layout `zfs`
and the userdata `freebsd`; no field is new, and a few mean what
FreeBSD has in their place:

| Field | On FreeBSD |
|---|---|
| `os` | a name that starts with `freebsd`: that is how ump tells the system's kind before it has seen the image |
| `disks` | a [ZFS layout](disk-layouts.md#zfs-freebsds-layouts): `zfs` (every disk in one pool), `zfs-mirror`, `zfs-raidz`, or one of yours with a zfs part. Any other layout is refused, as a ZFS layout is for every other system |
| `kernel.mitigations` | `false` turns page table isolation off on amd64 (`vm.pmap.pti=0` in `/boot/loader.conf`); `true` leaves FreeBSD's defaults |
| `kernel.ipv6` | `false` gives the server no IPv6 address (FreeBSD's kernel has IPv6 built in, and nothing switches it off); `true` configures the uplink's |
| `kernel.extra` | loader tunables, `NAME=VALUE` separated by spaces, for `/boot/loader.conf` |
| `users[].shell` | `/bin/bash`, the default, is `/usr/local/bin/bash` there: bash comes from a package, as sudo does. A shell FreeBSD has neither in its base nor under `/usr/local/bin` stops the installation |
| `users[].sudo` | a member of `wheel`, with the `NOPASSWD` drop-in under `/usr/local/etc/sudoers.d` |
| `userdata` | entries of type `bash`, run by `/usr/local/bin/bash` in the new system: `pkg install`, `sysrc` |
| `firewall` | the same rules, written as `/etc/pf.conf` |
| `network.rename` | `ext01`, `int01`, ... as everywhere, bound to the MAC addresses |

### Talos

[`talos-1.14.yaml`](../profiles/talos-1.14.yaml) says which system and
which disk, and nothing else:

```yaml
name: talos-1.14
description: Talos 1.14, the system for Kubernetes, on one disk; no SSH and no users. Each installation needs a machine configuration.

os: talos-1.14

disks:
  parts:
    - {type: image, target: [first], size: all}
```

The layout is in the profile itself, not in `layouts.yaml`: [which
disk](talos.md#which-disk) says why, what is erased, and how a copy
chooses another disk.

Everything else is in the **machine configuration**, a file that each
installation brings ([Talos](talos.md)). So a field that Talos would
never see is refused, in a profile and with `--set`, instead of being
dropped:

| Field | For Talos |
|---|---|
| `name`, `description` | as everywhere |
| `os` | a name that starts with `talos` |
| `disks` | a layout of one [image part](disk-layouts.md#image-taloss-layout): the profile's own, or a name from your `layouts.yaml`. Another is refused: `layout lvm-linear is for systems that ump partitions: Talos partitions its disk itself; its layout is one image part (docs/talos.md)` |
| `users` | refused: `Talos has no users and no SSH; its API takes certificates of the machine configuration (talosctl)` |
| `userdata` | refused: `Talos runs no scripts; what it should do is in the machine configuration (--machine-config)` |
| `firewall` | refused: `Talos's firewall is in its machine configuration (NetworkDefaultActionConfig, NetworkRuleConfig)` |
| `timezone` | refused: `Talos has none`. Its clock is UTC |
| `kernel.mitigations`, `kernel.ipv6`, `kernel.extra` | refused: `Talos's kernel arguments are part of its image`. ump's `mitigations=off` is not applied |
| `network.rename` | refused: `Talos names its interfaces itself` |
| `network.private` | as everywhere: the server's address is kept in ump's state. No interface is set up for it. The published profile names no network |

This version of ump reads and checks the profile and does not install
it: `ump server reinstall` refuses it before the server is touched (exit
status 2). Its index does not list it, so `ump config os list` does not
show it and `ump config os update` does not fetch it.

## Fields

```yaml
name: ubuntu-26.04            # optional; the file name otherwise
description: ...              # optional; shown by ump config os list
os: ubuntu-26.04              # the image: os/<os>/<arch>/ on the storage
timezone: UTC                 # optional; UTC
kernel:                       # optional; both switches off unless set
  mitigations: false          # mitigations=off on the kernel command line when false or absent
  ipv6: false                 # ipv6.disable=1 when false or absent
  extra: ""                   # anything else for the kernel command line
disks: lvm-linear             # a layout name from layouts.yaml, or an inline layout; with reinstall --keep-data only the root's file system is taken from it
users:
  - ump                       # a user from users.yaml (ump config user), by name
  - name: ops                 # or an inline user, with the same fields
    sudo: true                # member of sudo without a password; the first such user is the administrator
    shell: /bin/bash          # optional; /bin/bash
    groups: [adm]             # optional; created when missing
    keys: [ump, local]        # at least one key reference (see Keys)
  - name: root                # only when listed does root log in over SSH, with keys only
    keys: [ump]
userdata: [ubuntu, web]       # optional; entries from userdata.yaml, or inline ones, run in order
                              # as root in the new system before its first boot
firewall: default             # a firewall name from firewalls.yaml, or an inline one;
                              # absent: no firewall
network:                      # optional
  rename: true                # uniform interface names; false keeps the kernel's
  private: default            # a private network from networks.yaml, a list of them, or none (also when absent)
```

| Field | Meaning |
|---|---|
| `name` | The profile's name. Optional: the file name without `.yaml` otherwise. |
| `description` | One line, shown by `ump config os list` and recorded on the installed system. |
| `os` | The image to install, a directory name under `os/` on the storage; `ubuntu-26.04` is the one published. No `/` or spaces. |
| `timezone` | The time zone of the new system (`Europe/Berlin`, ...). Default `UTC`. |
| `kernel.mitigations` | `true` keeps the CPU vulnerability mitigations on. Default off, `mitigations=off`. What it means on FreeBSD: [FreeBSD](#freebsd). |
| `kernel.ipv6` | `true` keeps IPv6 on and configures the server's IPv6 address. Default off, `ipv6.disable=1`. |
| `kernel.extra` | Anything else for the kernel command line, as one string. `kho=off` is always added: the kernel's kexec handover would reserve memory and keep ump from re-entering its rescue system. On FreeBSD loader tunables. |
| `disks` | The [disk layout](disk-layouts.md): a name from `layouts.yaml`, or a mapping with `parts` (an inline layout, with the same fields as a named one). Required. FreeBSD takes the ZFS layouts, Talos one with an image part, the other systems the others. |
| `users` | The accounts of the new system, in order: names from `users.yaml`, inline users, or both. At least one, no name twice, and one of them must be able to administer the system (below). [Talos](#talos) has none. |
| `users[].name` | Lower-case letters, digits, `_` and `-`, up to 32 characters, starting with a letter or `_`. `root` is allowed and special. In `users.yaml` the entry's key is the name. |
| `users[].sudo` | `true` makes the user a member of `sudo` with a `NOPASSWD` drop-in, since no passwords are set. |
| `users[].shell` | A path. Default `/bin/bash`, which the image ships with a colored prompt and completion; another shell needs its package, installed by userdata. On FreeBSD `/bin/bash` is the package's `/usr/local/bin/bash`. |
| `users[].groups` | Extra groups, created when missing. |
| `users[].keys` | Key references (below). Every user needs at least one: without a password, a user without keys could not log in. |
| `userdata` | What runs in the new system before its first boot, in order: names from `userdata.yaml`, inline entries (`{name: web, script: "..."}`), or both. See [userdata](userdata.md). |
| `firewall` | A name from `firewalls.yaml`, or an inline [firewall](firewalls.md) (`{policy: drop, allow: [icmp, ssh]}`). Absent means no firewall. |
| `network.rename` | `true` (the default) names the interfaces uniformly: `ext01`, `ext02`, ... for the ones with a public address, `int01`, ... for the rest; `false` keeps the kernel's names. See [interface names](#interface-names). |
| `network.private` | The [private networks](networks.md) the server gets an address in: a name from `networks.yaml`, a list of names (`[default, db]`: an address in each, the first network first), or `none`. Absent means `none`, so profiles from before stay as they were; every published profile but Talos's says `default`. |

Unknown fields are an error, so a typo in a field name is caught by
`ump config os edit`, not at installation. The `provision` section of
older profiles is accepted and ignored: `ump server reinstall`
provisions from the infrastructure repository, unless `--no-provision`
([provisioning](provisioning.md)). [Talos](#talos) refuses most of these
fields.

### Users

[Users](users.md) are objects of their own: [`users.yaml`](../profiles/users.yaml)
next to the profiles holds them by name, with `description`, `sudo`,
`groups`, `shell` and `keys`, and a profile lists the names it wants
(`users: [ump, ops]`), so the same user goes into any number of
profiles and is changed in one place. A profile may also carry inline
users, with `name` and the same fields, for what belongs to that profile
alone, and mix both. The published entry is `ump`, the administrator
UMP provides (sudo without a password, bash, `keys: [ump, local]`);
`ump config os update` replaces it and keeps the users you added.

```console
$ ump config user list
NAME   SUDO   SHELL      KEYS         STATE   DESCRIPTION
ump    yes    /bin/bash  ump, local   ok      the administrator UMP provides
$ ump config user create ops --from ump      # then your editor on ops
$ ump config user get ops
$ ump config user edit ops                   # ops alone, checked and put back
$ ump config user edit                       # the whole file, checked afterwards
$ ump config user delete ops
```

`ump config user create` alone asks for the name and the user to start
from on a terminal, and `ump config os create` defines a user on the spot when you name one it
does not know.

### The administrator and root

No passwords are set on an installed system, so every user needs at least
one key, and SSH is the only way in. One user must be able to administer
the system: the first user with `sudo: true` is the **administrator**,
the user ump logs in as afterwards (`ump ssh NAME` without `--user`, the
check after an installation, and the direct way back into the rescue
system) and the one you use day to day. `root` counts as the
administrator only when no user has sudo and root is listed with keys.

Root cannot log in over SSH unless the profile lists `root` as a user;
then it logs in with keys only, never with a password
(`PermitRootLogin prohibit-password`). Root remains the user of the
rescue system, which is how ump installs the machine.

### Keys

A [key](keys.md) reference in `users[].keys` is one of:

| Reference | Meaning |
|---|---|
| `ump` | UMP's own key (`ump config key`), which is how ump reaches the server afterwards. Give it to the administrator. |
| `local` | the public keys next to your `~/.ssh/id_*` files (`id_ed25519.pub`, `id_rsa.pub`, ...); nothing when there are none |
| `agent` | every key your ssh-agent holds (`ssh-add -L`); an error when it holds none |
| a key name | a key kept under that name with `ump config key add NAME` (below) |
| a path | a file with one key per line, `~` allowed (`~/.ssh/ops.pub`) |
| a key line | `ssh-ed25519 AAAA... comment`, as it stands, inlined |

Named keys live in `~/.config/ump/keys.yaml`, so a user can carry
several people's keys without files lying around, and the same key goes
to any user by name:

```console
$ ump config key add oleg --file ~/.ssh/id_ed25519.pub
$ ump config key add laptop --line 'ssh-ed25519 AAAA... oleg@laptop'
$ ump config key add work --agent          # every key the agent holds: work, work-2, ...
$ ump config key list                      # ump (UMP's own) and the named ones, with fingerprints
$ ump config key remove laptop
```

References are resolved on your machine when the profile is used, so
`local` and `agent` mean the keys of whoever runs `ump server reinstall`.
A user whose references together yield no key is an error before any
disk is touched (`agent` is one by itself when the agent holds nothing).
`ump server reinstall --ssh-key FILE` adds the keys of a file to the
administrator for one installation.

### Interface names

With `network.rename` on, the installer names the wired interfaces of the
machine uniformly instead of leaving the kernel's `enp0s3`, `eno1` or
`eth0`: `ext01`, `ext02`, ... for the interfaces with a public address
(the uplink the rescue system came in on first, then the others in the
kernel's order) and `int01`, `int02`, ... for the rest, whether they
carry a private address or nothing. The names are bound to the MAC
addresses in `/etc/netplan/10-ump.yaml` (`set-name`), so they survive
reboots and kernel upgrades, and `/etc/ump/install` lists them
(`interfaces=ext01=aa:bb:... int01=...`). Only the uplink is configured;
the others are up without an address, ready for your netplan. The
[firewall](firewalls.md) uses the `ext*` names to tell outside traffic
apart. `rename: false` keeps the kernel's names, with the uplink matched
by MAC as before.

## Managing profiles

```
ump config os list                         # the profiles in ~/.config/ump/profiles, with os, layout, users, firewall, private networks
ump config os get NAME                     # print one
ump config os create [NAME]                # on a terminal: the wizard (the name, then the questions below), then the file is written
ump config os create NAME --from NAME      # copy one instead, rename it, open it in your editor
ump config os edit NAME                    # your editor ($VISUAL, $EDITOR, else vi), then a check
ump config os delete NAME [--yes]
ump config os update                       # refresh the published profiles and the published entries of the named files; yours are kept, and so is an edited network
ump config os default [NAME]               # show or set the default profile
```

`create [NAME]` on a terminal asks for the name when none is given,
then, with the default profile's answers preselected: the image (listed from the storage with kernel and build
date, or another name), the disk layout and the firewall by name, the
users by name from `users.yaml` (a name it does not know is defined on
the spot: sudo, shell, keys, description, and kept there), the
mitigations and IPv6 switches, the time zone, the userdata by name
from `userdata.yaml`, the interface naming and a description; the
private network is `default` (where `networks.yaml` has it), changed in
the file. It checks the result like an
installation would, writes the file, prints it and offers your editor.
`--from NAME` copies a profile instead, and without a terminal that is
the only form.

`edit` and `create --from` check the file when the editor returns: the YAML, the
fields, the layout (an inline one, or that the named one exists in
`layouts.yaml` and is valid), the firewall and the private networks
likewise, and that an administrator and keys are there. An invalid profile is kept, with the
problem named, so nothing is lost; fix it with another `edit`. What is
not checked until an installation: that the key references yield keys,
and that the image exists on the storage.

`ump config os` is also `o` or `profile`, and the verbs have the short
forms of every `ump config` entity (`ump c o ls`); see the [CLI
reference](cli.md#ump-config).

### Checks

A profile is valid when:

- `os` is set and looks like an image name;
- `disks` names a layout or holds one, and the layout passes [its
  checks](disk-layouts.md#rules); a FreeBSD profile (`os: freebsd-...`)
  has a [ZFS layout](disk-layouts.md#zfs-freebsds-layouts), a Talos
  profile (`os: talos-...`) an [image
  layout](disk-layouts.md#image-taloss-layout), and no other profile has
  one of these;
- a Talos profile has none of the fields that [Talos refuses](#talos).
  Of the rest of this list only `network.private` is for it;
- there is at least one user, no user twice, every named user exists in
  `users.yaml`, every user has at least one key reference, names and
  groups are valid, shells are paths;
- a user has `sudo: true`, or `root` is listed;
- package names look like Debian package names;
- an inline firewall passes [its checks](firewalls.md#fields); a named
  one exists in `firewalls.yaml`;
- `network.private` is `none`, or networks of `networks.yaml`, each
  once, that pass [their checks](networks.md#fields).

## Using a profile

```console
$ ump server reinstall web-01                       # the profile set for web-01, else the default profile
$ ump server reinstall web-01 --profile web         # a named profile
$ ump server reinstall web-01 --profile ./web.yaml  # a file
$ ump server set web-01 --profile web               # remember it: reinstall takes it from now on
$ ump server set web-01 --clear
```

`ump server reinstall --dry-run` brings the server into the rescue system
and prints what the profile resolves to on that machine: every partition,
array and volume per disk, the network, the users, userdata and
firewall, and the playbooks the fleet is [provisioned](provisioning.md)
with afterwards, without touching a disk.

### Overrides

The flags of `ump server reinstall` override a profile for one
installation:

| Flag | Overrides |
|---|---|
| `--layout NAME` | `disks`, with a layout from `layouts.yaml` (for FreeBSD a ZFS one, for Talos one with an image part, for the other systems one of the others) |
| `--firewall NAME` | `firewall`, with a firewall from `firewalls.yaml` |
| `--os NAME` | `os` |
| `--timezone ZONE` | `timezone` |
| `--ipv6` | `kernel.ipv6: true` |
| `--mitigations` | `kernel.mitigations: true` |
| `--user NAME:KEY[,KEY...]`, `--user NAME` | `users`, with these users in order (repeatable), each with sudo: with those key references, or as in `users.yaml` (below) |
| `--userdata NAME[,NAME...]` | `userdata`, with these entries of `userdata.yaml` in order (repeatable) |
| `--ssh-key REF` | adds the reference's keys to the administrator (repeatable) |
| `--disks /dev/sda,/dev/sdb` | the disks the layout is applied to (default: every disk of the server) |
| `--hostname NAME` | the hostname (default: the server's name at the provider) |
| `--private-network NAME[,NAME...]`, `none` | `network.private`, with these networks in order (repeatable) |
| `--private-ip NETWORK=ADDR`, `--private-ip ADDR` | the server's address in that private network, or in its only one (repeatable; default: the one it has there, else the lowest free one; see [addresses](networks.md#addresses)) |
| `--set FIELD=VALUE` | any field, by its path in the YAML, with the value as YAML (repeatable) |

Every other field has no flag of its own and is overridden with
`--set`: `--set kernel.extra=quiet`, `--set users[0].shell=/bin/bash`,
`--set users[ump].keys='[ump, agent]'`, `--set 'users[+]={name: ops,
sudo: true, keys: [local]}'`, `--set 'userdata[+]={name: x, script:
"..."}'`, `--set userdata=[]` (no userdata), `--set
network.rename=false`; an unknown field is refused like in a profile
file. `--set` comes after the other flags, in the order given, so it
changes what they made: `--user ops:local --set users[ops].shell=/bin/zsh`.

`--user` replaces the profile's users: `--user oleg:local,~/.ssh/oleg.pub`
is `oleg` with those [key references](#keys) (split from the name at the
first `:`, from each other at `,`), `--user ops` is `ops` as it is in
`users.yaml` (an error when it is not there). Each gets sudo without a
password. The first, `root` aside, is the administrator, the user ump
logs in as, and gets UMP's key (`ump`) when its references lack it, so
that ump can check and provision the new system; `--ssh-key` adds to its
keys. `root` follows [its rules](#the-administrator-and-root): it takes
its keys alone, no sudo, and is the administrator only when it is the
only `--user`. A name given twice is an error.

The resolved profile travels to the installer as a JSON specification and
stays on the installed system as `/etc/ump/spec.json` (mode 0600);
`/etc/ump/install` records the essentials in `key=value` lines: the
image and its version, when it was installed, the profile and layout, the
disks, the boot disk, root, hostname, administrator, interfaces, whether
IPv6 and the mitigations are on, the firewall policy, the userdata, and
the private networks and addresses.
The message of the day shows the profile too.

## Example: a web server profile

```console
$ ump config os create web
```

```yaml
name: web
description: like ubuntu-26.04, with a second administrator, HTTP and HTTPS open, and IPv6

os: ubuntu-26.04
timezone: Europe/Berlin

kernel:
  ipv6: true

disks: lvm-raid1               # mirrored root on the NVMe disks

users:
  - ump                        # from users.yaml
  - ops                        # yours in users.yaml: ump config user create ops --from ump
  - name: deploy               # inline: only this profile has it
    groups: [www-data]
    keys: [deploy]             # a named key: ump config key add deploy --file ~/.ssh/deploy.pub

userdata: [ubuntu, web]        # ubuntu: what every Ubuntu gets; web: yours, ump config userdata create web

firewall: web                  # ICMP, SSH, HTTP, HTTPS
```

The administrator here is `ops`, the first user with sudo. `ump ssh
web-01` logs in as `ops` once the server has the profile set (`ump server
set web-01 --profile web`); until then, `ump ssh web-01 --user ops`.
