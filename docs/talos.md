# Talos

[Talos](https://docs.siderolabs.com/talos/v1.15/overview/what-is-talos.md)
is a Linux system that runs Kubernetes and nothing else. One file, the
**machine configuration**, says all that a machine is. `ump server
reinstall` installs Talos 1.15 or 1.14 on a server and puts your file
there. This page leads from an empty folder to a node that is Ready.

It was tried in virtual machines and [on one server at Hetzner
Cloud](#what-was-tried), not yet on a dedicated server.

- [What Talos is, and what it is not](#what-talos-is-and-what-it-is-not)
- [What you need](#what-you-need)
- [Which disk](#which-disk): read this first, a disk is erased
- [Who can read the machine configuration](#who-can-read-the-machine-configuration)
- [From an empty folder to a Ready node](#from-an-empty-folder-to-a-ready-node)
- [What the last line means](#what-the-last-line-means)
- [A second control plane, and workers](#a-second-control-plane-and-workers)
- [The machine configuration](#the-machine-configuration): what ump checks and changes
- [The network](#the-network), [the open ports](#the-open-ports)
- [Two disks as a mirror](#two-disks-as-a-mirror), [a second disk](#a-second-disk) for your data
- [Changing the configuration later](#changing-the-configuration-later), [versions and upgrades](#versions-and-upgrades), [leaving Talos](#leaving-talos)
- [When it goes wrong](#when-it-goes-wrong)

## What Talos is, and what it is not

- **No SSH, no shell, no users.** A Talos machine is asked and changed
  over its API on port 50000, with the program `talosctl` and a
  certificate. There are no [users](users.md), no [keys](keys.md) and no
  [userdata](userdata.md).
- **The machine configuration says everything else**: the role in the
  cluster, the network, the firewall, the volumes. The profile holds
  the version and the disk, and [refuses the rest](profiles.md#talos).
- **One whole disk, or two as a mirror.** Talos's disk image goes on one
  disk, which is erased. Talos makes its own partitions there. When that
  disk fails, the machine is gone, with its part of the cluster's database.
  On [two disks as a mirror](#two-disks-as-a-mirror) it outlives one of them.
- **With one control plane, keep backups of the database**, on one disk and
  on two: `talosctl etcd snapshot FILE`, and the file on another machine.
- **The clock is UTC.** There is no time zone to set.
- **It registers nowhere by itself**, but for the discovery service that
  a generated configuration names: [see
  below](#from-an-empty-folder-to-a-ready-node).
- **ump leaves it alone afterwards.** `ump ssh`, `ump provision` and the
  inventory have nothing to do there: [see
  below](#what-ump-does-with-a-talos-server).

Take Talos for a machine that shall be a Kubernetes node. For anything
else take one of the [other systems](oses.md).

## What you need

**On your computer:** `talosctl` of the same minor release as the
profile, 1.15 for `talos-1.15` ([its
releases](https://github.com/siderolabs/talos/releases)), and `kubectl`.

**The server:**

| | |
|---|---|
| Processor | amd64 with x86-64-v2, or arm64 with UEFI. Servers of the last ten years have it; a virtual machine may hide it |
| Memory | 2 GB for a control plane, 1 GB for a worker, says Talos. The installation needs about 730 MB of it free in the rescue system |
| Disk | one of 10 GB or more, with sectors of 512 bytes. For [a mirror](#two-disks-as-a-mirror) two such disks of one size |
| Firmware | BIOS or UEFI, with Secure Boot off |
| Network | IPv4: the disk image comes from github.com, which has no IPv6 address. A [storage of your own](#versions-and-upgrades) does without |

**Ports.** ump asks the new system on port 50000, and `kubectl` needs
port 6443. Open both from your computer in a firewall in front of the
server, such as that of Hetzner Cloud or Hetzner Robot. Without port
50000 Talos is installed all the same, but ump cannot see it. For a
machine behind a jump host ([PXE](pxe.md)) ump asks through that host;
`talosctl` needs a way of its own.

**A provider's rescue system** that lets ump in is the way back when an
installation broke off while it wrote, and the way out of Talos later. Some
[providers](isps.md) have none:

- **DigitalOcean and servers added by hand:** then only the provider's
  console or its own reinstallation helps.
- **Vultr and a VPS at OVHcloud:** only [the provider's own
  installation](#what-else-can-touch-a-disk), which erases **every** disk.

**The storage** that ump installs from has to be reached over `https`,
since the [machine configuration](#who-can-read-the-machine-configuration)
is given to an installer that comes from there. The default one is.

## Which disk

**One disk is erased, whole, and Talos goes on it. Or two are, and become
[a mirror](#two-disks-as-a-mirror). The other disks stay as they are.** ump
never picks one of several by itself:

| The server has | You give | What happens |
|---|---|---|
| one disk | nothing | that disk is erased. ump says which one it is before the installer starts |
| several disks | nothing, on a terminal | ump shows the disks once the rescue system runs and asks which one. Two of one size it offers as a mirror too. There is no default |
| several disks | nothing, with `--yes` or `multiinstall` | the installation stops, nothing is written, and the server stays in the rescue system. The refusal has a path for each disk, for `--disks` |
| several disks | `--disks /dev/disk/by-id/NAME` | that disk is erased, the others stay |
| several disks | `--disks` with two such paths, a comma between them | **both** are erased and become a mirror, the others stay |
| several disks | `--erase-all` | **every** disk is erased, and Talos goes on the first of 10 GB or more (NVMe before others), also where two could be a mirror |
| several disks | `--erase-all` and `--disks` | **every** disk is erased, and Talos goes on the one or the two that you name |

**A volume of the provider counts as a disk**, at Hetzner Cloud for
example. So name the system disk there: `--erase-all` erases the volume
too. USB disks and read-only ones do not count.

Look at the disks first. Nothing is written:

```console
$ ump server disks web-01
$ ump server disks web-01 --rescue   # where ump cannot log in: restarts the server into the rescue system
```

**`--disks` takes one disk for Talos, or two, by paths that do not change:**

```console
$ ump ssh web-01 -- ls -l /dev/disk/by-id
```

This lists each disk with its model and serial number, and the name that
the kernel gives it now. Lines that end in `-part1` and the like are
partitions. At Hetzner Cloud a volume has `HC_Volume` in its name. On a
server that ump has not installed, name the login: `ump ssh web-01 --user
root -- ...`.

`/dev/sda` or `/dev/nvme0n1` is refused. The kernel gives such a name anew
at every start, and the installation begins with one: in the rescue system
the same name may be the other disk, with your data on it. A disk without a
serial number has no path there. Take the one under `/dev/disk/by-path` (not
for a mirror), or leave `--disks` out and answer ump's question: the names in
it are those of the rescue system that is about to install.

**A disk that the rescue system does not show is not counted**, for
example one on a controller that it has no driver for. Then a server with
two disks looks like one with one disk.

- Some controllers show their disks late. So the installer counts them half
  a minute after the start of the rescue system at the earliest. Where ump
  sees one disk alone, and does not know that this is all, it looks again
  then.
- When ump has looked at the running system for the first question, it knows
  how many disks there were. Where one is missing, ump names it and asks,
  even when only one is left.
- With `--yes`, with `multiinstall`, and where the running system does not
  let ump in, nobody has looked before. The same holds for a server that is
  in the UMP rescue system already, as a dry run leaves it. Name the disk
  with `--disks` when the server has more than one.

**Stop what writes to a disk that stays**, before you install, and before
a `--dry-run` or `disks --rescue` as well. The provider's rescue system is
entered with a reset. That is no shutdown: to the running system it is
like a power cut.

### What else can touch a disk

- **The machine configuration itself.** A `UserVolumeConfig`, a
  `VolumeConfig`, a `RAIDArrayConfig` or an `LVMVolumeGroupConfig` in it
  can name any disk. Talos then takes the free space there, or the whole
  disk, when it starts. The rows above are about the installation, and say
  nothing of that. Read [a second disk](#a-second-disk) before you name
  one.
- **The provider's own installation.** A VPS at OVHcloud and a server at
  Vultr have no rescue system that lets ump in. When the running system
  does not let ump in either, the only way is that the provider installs
  its own Linux first, which erases every disk. ump does that for Talos
  only with `--erase-all`, and ends without it before anything changes.

The section `install` of the file does **not** touch a disk. Every
generated file has one, as `UnattendedInstallConfig` or
`machine.install`, and it names `/dev/sda`. Talos is installed already
when it reads the file. A disk that is named there stays as it is, even
with `wipe: true`.

### What must not be on a disk that stays

- **An older Talos**, on a disk or in a logical volume. Talos finds its
  partitions by their names (`META`, `STATE`, `EPHEMERAL`), wherever they
  are. The new system would take the old one's configuration, or write to
  its disk. The installer refuses. Erase that disk as well
  (`--erase-all`), or take it out of the server.
- **An old partition table** that names such partitions and that Linux
  does not use any more, because something else lies there now. Talos
  would still use it. The installer refuses, and says how to remove that
  table alone.
- **A volume or an array that cannot be looked into** without a write to
  its disk, such as a volume with snapshots, RAID made by LVM, or an array
  with a journal. The installer refuses, since nobody can say whether a
  Talos is in it. It refuses [a mirror that Talos 1.15
  made](#a-mirror-for-your-data) too.

Another system that can start may stay. The plan says so with `it has a
boot partition, and the firmware may start that system first`. Choose
Talos's disk in the firmware's boot order then.

**Later:** never put a disk with an older Talos into a machine that
runs Talos. The same happens at the next start, and there the installer
does not look. A Talos host must not keep the disks of Talos virtual
machines in logical volumes either, for the same reason.

### The disk in the profile

The [published](../profiles/talos-1.15.yaml)
[profiles](../profiles/talos-1.14.yaml) have their disk layout in them,
one [image part](disk-layouts.md#image-taloss-layout):

```yaml
disks:
  parts:
    - {type: image, target: [first], size: all}
```

`first` is every server's first disk, so it does not count as an answer
where there are several. For servers that are all built alike, copy the
profile to `~/.config/ump/profiles/NAME.yaml`, write NAME into it, and
give a regular expression on the device path that finds one disk. Then
nothing is asked. This one is for servers with one NVMe disk beside SATA
disks:

```yaml
disks:
  parts:
    - {type: image, target: ["^/dev/nvme"], size: all}
```

The expression is held against the names that the kernel gives the disks in
the rescue system. So it can tell kinds of disks apart, and not two of the
same kind: `nvme1n1$` may find the other disk at the next start. An
expression that finds several is refused, with nothing written.

`layouts.yaml`, the file of the named layouts, has no layout for Talos,
because versions of ump up to 0.11 cannot save layouts beside one with
an image part. Your own `layouts.yaml` may have one, under a name you
choose, unless an ump of such a version uses the same file. A layout
that partitions, such as `lvm-linear`, is refused.

## Who can read the machine configuration

The machine configuration of a control plane holds the keys of the
cluster: whoever reads it controls the cluster. That of a worker holds
what a machine needs to join it. ump writes it into no log, no error and
no record, and not into its [state](state.md), nor where the file lies.
This is its way:

| Where | Who can read it there |
|---|---|
| The file on your computer | you, and who may read the file. ump warns when others may |
| On the way to the server | nobody: it goes over SSH |
| The memory of the UMP rescue system | root there. ump removes it when the installer is done, also after a failure, after Ctrl-C and when your terminal is closed. When ump could not, it says so: restart the server then. An ump that is killed (`kill -9`), or whose computer goes down, may leave the file there |
| The partition STATE of Talos's disk | root, and whoever has the disk later: Talos does not encrypt it. Wipe the disk before you give the server back. Of a mirror each disk has it, also the dead one that you send away |
| A `talosctl` with the certificate of an administrator | everything, as `talosctl get machineconfig` shows it |

Two others are trusted with it:

- **Whoever controls the [storage](concepts.md#the-storage)** that ump
  installs from: the installer comes from there and runs as root. So ump
  refuses a storage over plain `http` for Talos, unless it is at a private
  address ([storage](configuration.md#storage)).
- **Whoever answers in place of the server.** ump sends the file only to
  a UMP rescue system that has shown that it is the one this run loaded,
  and stops otherwise ([host keys](keys.md#host-keys-of-rescue-systems)).
  It can be loaded in several ways, and ump names the way before it asks:
  - **From the provider's rescue system**, wherever there is one. Hetzner
    Robot reports the host key of its rescue system, and ump compares it.
    If Robot ever reports none, ump ends, and the file goes nowhere.
    **Hetzner Cloud, OVHcloud and Linode report none**: the first key is
    believed, and ump says so.
  - **From the running system over SSH**, where the provider has no rescue
    system for ump (DigitalOcean, Vultr, a VPS at OVHcloud, servers added
    by hand) or with `--via direct`. Your `ssh` has to know that system's
    host key: log in once (`ump ssh web-01`) and compare the key. Where the
    provider has installed it in the place of a Talos, it is `ump ssh web-01
    --user root`.
  - **Over the network that the machine boots from**, for a machine of
    [`pxe.yaml`](pxe.md). The rescue system reports its own host key there,
    and nothing else says whose it is: **whoever is on that network can
    answer in the machine's place**, and gets the file. ump says so. Boot
    only in a network [that you trust](pxe.md#security).

  Where the provider has to install its own Linux first (only with
  `--erase-all`), nothing reports the key of that: the first one is
  believed, and ump says so.

## From an empty folder to a Ready node

The server is `web-01` with the address 192.0.2.10. `talos-1.15` is
installed; for 1.14 read [versions](#versions-and-upgrades) first.

**1. Make a folder that only you can read.**

```console
$ umask 077
$ mkdir example && cd example
```

**2. Make the machine configuration.**

```console
$ talosctl gen config example https://192.0.2.10:6443
```

This writes three files: `controlplane.yaml`, `worker.yaml` and
`talosconfig`. **Keep all three.** `talosconfig` is the only key to the
machines: without it nobody gets in, and there is no password to reset.
They hold the cluster's secrets, so they do not belong in a repository
as they stand.

The address in the URL stays in the cluster for its life. For more than
one control plane choose it [with care](#a-second-control-plane-and-workers).

**3. Change two things in `controlplane.yaml`**, for a cluster of one:

- Remove the `taints` of `KubeNodeConfig`. They keep normal pods off a
  control plane, and this one is the only node.
- Decide about `DiscoveryServiceConfig`. It registers the machine with
  `discovery.talos.dev`, a service of Sidero Labs, the makers of Talos,
  through which the machines of a cluster find each other. One node does
  not need it: take the document out. With several machines leave it in.

Then have Talos check the file:

```console
$ talosctl validate --mode cloud --config controlplane.yaml
```

**4. Look at the disks**, and decide [which one](#which-disk) is erased, or
whether two of one size become [a mirror](#two-disks-as-a-mirror).

```console
$ ump server disks web-01
```

**5. Look at the plan, if you like.** This erases nothing, but the
server **leaves its running system** for the rescue system, with a reset
like the installation. When the server has several disks, ump asks which
one, as in step 6. When the rescue system does not show a disk that the
running system had, ump says so here, and not again in step 6: name the
disk with `--disks` there.

```console
$ ump server reinstall web-01 --profile talos-1.15 --machine-config controlplane.yaml --dry-run
...
==> machine: amd64, UEFI firmware, 8 CPUs, 64221 MB RAM
==> image: talos-1.15 for amd64 from https://ump.zhurko.de/dl/os/talos-1.15/amd64 (profile talos-1.15, layout inline)
==> system disk: /dev/nvme0n1 (476.9G SSD nvme EXAMPLE SSD 512, serial number EXAMPLE-0001), erased whole
==>   /dev/nvme1n1 (476.9G SSD nvme EXAMPLE SSD 512, serial number EXAMPLE-0002): stays as it is
==> network: 192.0.2.10/32 over 192.0.2.1 on the card 52:54:00:12:34:56, added
==> fetching the manifest
==> system: Talos 1.15.0 (metal, amd64) from https://github.com/siderolabs/talos/releases/download/v1.15.0/metal-amd64.raw.zst
==> fetching talosctl (159 MB) into memory
==> talosctl has the checksum of the manifest
==> machine configuration: 21 KB, valid for Talos 1.15.0
==> dry run: stopping here, no disk was touched
```

`ump server unrescue web-01 --reboot` starts the old system again. Where
the provider has no rescue system it is `ump server reboot web-01 --hard`,
and for a server added by hand `ump ssh web-01 --staging -- systemctl
reboot`. There, do that before you install as well: ump gives the file to
no rescue system that an earlier run loaded.

**6. Install.** A server with one disk loses that disk with the first
answer. When it has several, the second question asks which one. What is on
the disk is gone then. Below the answer is `1`, and the second disk stays as
it is. `1+2` erases both and makes [a mirror](#two-disks-as-a-mirror) of them.

```console
$ ump server reinstall web-01 --profile talos-1.15 --machine-config controlplane.yaml
machine configuration: control plane of the cluster "example", https://192.0.2.10:6443, CA 2884e4c04ba73eb7, 21 KB
host name: web-01, added
way in: the rescue system of Hetzner Robot
Install talos-1.15 (profile talos-1.15 from ~/.config/ump/profiles/talos-1.15.yaml, layout inline) on hetzner-robot/2345 (web-01, 192.0.2.10) as web-01? One disk is erased, the only one or the one you name once the rescue system runs, or two that you choose there for a mirror; the others stay as they are. Control plane of the cluster "example", https://192.0.2.10:6443. [y/N]: y
...
Which disk is Talos installed on? What you choose is erased, and the others stay as they are.
  1+2) a mirror of 1 and 2: both are erased with all that is on them, each gets all of Talos, and one may die
  1) /dev/nvme0n1  512.11 GB NVMe   EXAMPLE SSD 512, serial number EXAMPLE-0001: holds Debian 13, 1.4 GB used
  2) /dev/nvme1n1  512.11 GB NVMe   EXAMPLE SSD 512, serial number EXAMPLE-0002: looks empty
  q) quit
Choice: 1
...
==> writing begins
==> installed: talos-1.15 1.15.0 as web-01 on /dev/nvme0n1; reboot to start it
...
web-01 runs Talos 1.15.0: its certificate is the cluster's.
The first control plane of a new cluster needs, once and on no other: talosctl --talosconfig talosconfig -e 192.0.2.10 -n 192.0.2.10 bootstrap (docs/talos.md).
```

Until the line `==> writing begins` nothing is written to a disk. `q` at
the second question ends it there, and step 5 says how the old system
starts again. With `--disks` the first question names the disk, and there
is no second one.

**7. Start the cluster.** `bootstrap` makes the cluster's database. It
is run **once in the life of the cluster, on one control plane**, and
never again. On a second control plane it makes a second database.

```console
$ export TALOSCONFIG=$PWD/talosconfig
$ talosctl config endpoint 192.0.2.10
$ talosctl config node 192.0.2.10
$ talosctl bootstrap
$ talosctl health --control-plane-nodes 192.0.2.10
```

Right after the start `bootstrap` may be too early: run it again until
it ends without an error. `health` waits until everything runs, one to
two minutes. Without the discovery service (step 3) it cannot find the
nodes, so it is told the control plane. Else it ends with an error at once,
or after 20 minutes, although all is well.

**8. Use it.**

```console
$ talosctl kubeconfig kubeconfig
$ kubectl --kubeconfig kubeconfig get nodes
NAME     STATUS   ROLES           AGE   VERSION
web-01   Ready    control-plane   74s   v1.38.0
```

**9. Fetch the configuration back**, and keep that one for this machine:
your file does not have [what ump wrote into it](#what-ump-changes).

```console
$ talosctl get machineconfig v1alpha1 -o jsonpath='{.spec}' > web-01.yaml
```

## What the last line means

ump asks port 50000 for a certificate. The machine configuration names
the authority that signs it, so nobody else can answer for the machine.

| The last line | What it says | Exit status |
|---|---|---|
| `web-01 runs Talos 1.15.0: its certificate is the cluster's.` | the machine runs with your configuration. Kubernetes runs after `bootstrap` | 0 |
| `web-01 is installed and not confirmed: a worker answers once it reaches its control plane at https://192.0.2.10:6443.` | the disk holds Talos and your configuration, and nobody has seen it run. A worker gets its certificate from a control plane | 0 |
| `Talos does not answer on port 50000 of 192.0.2.10 within 15m: ...` | installed, and [nobody can say more](#talos-does-not-answer) | 5 |
| `the new system is installed, but web-01 runs another one: SSH answers on port 22, and Talos has none; ...` | the firmware started an old system from a disk that stays. Choose Talos's disk in its boot order | 5 |
| `web-01 is installed, but a rescue system still answers at 192.0.2.10 after 15m: ...` | the reboot did not take: `ump server reboot web-01 --hard` | 5 |
| `another cluster's Talos answers at 192.0.2.10` | another machine has the address, or [an older Talos](#what-must-not-be-on-a-disk-that-stays) was started | 1 |
| `web-01 runs Talos without a configuration and can be taken over by anyone who reaches port 50000: ...` | it did not find your file: switch it off, or install it again | 1 |

In all of these the disk holds Talos. The installation is recorded in the
[state](state.md), but not where the old system answers: there the state
stays as it was. `multiinstall` says `no` under `INSTALLED` for each of
them, and `REASON` says that Talos is on the disk. Ctrl-C while ump waits
ends the waiting only (exit status 3), and the installation is recorded.
With `--no-reboot` ump does not wait: the server stays in the rescue
system, and its next start is Talos.

## A second control plane, and workers

[Tried with ump](#what-was-tried): a second control plane and a worker that
join the first one. Not tried: three control planes, and an address in
front of them.

**The address of the cluster comes first.** The URL that you give to
`gen config` is in every file. With the address of `web-01` in it the
cluster depends on `web-01`, however many control planes there are.
Before `gen config`, choose one of these:

- a load balancer for TCP port 6443 in front of all control planes;
- a DNS name with one address for each control plane;
- an address that the control planes share
  ([`Layer2VIPConfig`](https://docs.siderolabs.com/talos/v1.15/networking/advanced/vip.md)),
  where they are in one network without a router between them.

Take three control planes or one. Two are worse than one: the database
stops when either is gone.

**The same file serves every machine of its kind.** ump writes the name
of each server into its copy.

**Each of these commands erases a disk of its server**, as [above](#which-disk).
`multiinstall` asks nobody which one: it is for servers with one disk, or
give `--disks` or `--erase-all`.

```console
$ ump server reinstall web-02 --profile talos-1.15 --machine-config controlplane.yaml
$ ump server reinstall web-03 --profile talos-1.15 --machine-config controlplane.yaml
$ ump server multiinstall web-04 web-05 --profile talos-1.15 --machine-config worker.yaml
```

- **No second `bootstrap`.** The line about it stands behind the
  installation of every control plane, since ump cannot see whether the
  cluster runs already. The others join by themselves.
- **Start with a control plane.** A worker shows a certificate only once
  it reaches one. ump waits for that, for up to 15 minutes (`wait` in the
  [configuration](configuration.md)), and says why. The worker is
  installed by then, and Ctrl-C ends the waiting only.
- **Ask a worker through a control plane.** It refuses to be asked
  directly: `talosctl -e 192.0.2.10 -n 192.0.2.14 version`.

Then tell `talosctl` of all control planes:

```console
$ talosctl config endpoint 192.0.2.10 192.0.2.11 192.0.2.12
```

## The machine configuration

ump makes none. Whoever makes one holds the secrets of the whole
cluster, and ump keeps no secrets of a cluster. It comes from `talosctl
gen config`, or from the Talos provider of Cluster API, which makes one
for each machine.

`--machine-config -` reads it from standard input. That needs `--yes`:
**nobody is asked, and the disk is erased**. [Name it](#which-disk), unless
the server has one only:

```console
$ sops decrypt controlplane.yaml | ump server reinstall web-01 --profile talos-1.15 --machine-config - --disks /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001 --yes
```

### What ump checks

Before anything is touched, ump reads the file. It wants:

- YAML of at most 1 MiB, with one main document (`version: v1alpha1`
  with `machine`). No document is there twice, and no key twice in one
  mapping;
- no YAML anchors, aliases or merge keys: ump edits the file, and an
  edit would move them. Write the values out;
- `machine.type` is `controlplane` or `worker`, and `machine.token` is
  not empty;
- `machine.ca.crt` is the certificate of a certificate authority, in
  date. On a worker `machine.acceptedCAs` may hold it instead. A control
  plane has the authority's key as well;
- no post-quantum keys. `gen config --with-pqc` (1.15) makes them, and
  this version of ump cannot check them: make the configuration without
  `--with-pqc`;
- STATE is not encrypted. Talos takes such a file and leaves STATE plain
  without a word. EPHEMERAL may be encrypted;
- no `persist: false`, which Talos does not take;
- for [a mirror](#two-disks-as-a-mirror): no `RAIDArrayConfig` but the one
  of the name `boot`, which ump writes itself.

What is wrong is said with the name of the key and the line. The value
is never shown, as it may be a secret.

Talos has more rules than these. In the rescue system, before a disk is
touched, `talosctl` of the version that is installed checks the file
against all of them. A key that it does not know stops the installation,
with the key's name. `talosctl validate --mode cloud --config FILE` does
the same on your computer. It prints the values of keys it does not
know, so mind who sees its output.

### What ump changes

The host name and the network, for a mirror its document, and nothing else.
Comments and spacing may change, every other value stays.
A program that uses ump's library can add the provider ID of the node as
well ([library](library.md#talos)).

**The host name.** When the file names the host, that name is the
installation's. When it does not, ump writes the server's name into it,
in the form the file has:

| The file | ump writes |
|---|---|
| has a `HostnameConfig` (made for Talos 1.12 or later) | the name into it, in place of `auto: stable` |
| has `machine.features.stableHostname` or `machine.network.hostname` (older) | `machine.network.hostname` |
| has neither | a `HostnameConfig` |

So one `worker.yaml` serves many servers. Only a name you give yourself
(`--hostname`) that differs from the one in the file is refused.

**The network**, where it is needed, as the next section says.

**The mirror**, where Talos goes on two disks: a `RAIDArrayConfig` with the
name `boot` and the links of both. By it Talos [takes a new disk
in](#replace-a-disk).

## The network

Talos configures its network from the machine configuration. ump adds to
it what the server needs to have its address again:

| The server | ump adds |
|---|---|
| at Hetzner Cloud | nothing. Talos asks Hetzner's metadata service at each start. What the file itself says about the network comes on top, and ump does not check it |
| a machine of [`pxe.yaml`](pxe.md) | what its entry says under `network`: DHCP, or its fixed address and the resolvers |
| anywhere else | the address that the server has in the rescue system, on the card that has it |

Without that Talos would ask for an address over DHCP, which may be
missing, or which the provider may end. For a server with the address
192.0.2.10 this is added to the file:

```yaml
apiVersion: v1alpha1
kind: LinkAliasConfig
name: uplink
selector:
  match: mac(link.permanent_addr) == "52:54:00:12:34:56"
---
apiVersion: v1alpha1
kind: LinkConfig
name: uplink
up: true
addresses:
  - address: 192.0.2.10/32
routes:
  - destination: 192.0.2.1/32
  - gateway: 192.0.2.1
```

At Hetzner Robot the address is a `/32` with a route to the gateway, as
above. Elsewhere it has the size that the rescue system has.

**IPv6** is added too, when the rescue system has a fixed address of that
kind. Its default route has the metric 512 and goes before one that a
router announces, which Talos takes as well. What a router announces needs
nothing. Talos has IPv6 on, and the profile has no switch for it.

**Resolvers** (`dns` of `network` in `pxe.yaml`) go into the file's
`ResolverConfig`, into `machine.network.nameservers` of an older file,
else into a `ResolverConfig` of their own. Resolvers that the file names
itself stay, and then ump adds none.

The name **`uplink`** is the card with the server's address, whatever
the kernel calls it. Use it in your own documents, where ump adds it.
Names such as `eth0` may differ between the rescue system and Talos, and
`uplink` does not.

### A private network

A VLAN on the server's card, such as a vSwitch of Hetzner Robot:

```yaml
apiVersion: v1alpha1
kind: VLANConfig
name: vlan4000
vlanID: 4000
parent: uplink
mtu: 1400
addresses:
  - address: 10.0.1.2/24
```

The address is the machine's own, so each machine has a file of its own
then. For a cluster whose machines talk to each other there, Talos wants
to know which of its addresses to use:

```yaml
apiVersion: v1alpha1
kind: KubeNodeConfig       # change the one that the file has
nodeIP:
  validSubnets: [10.0.1.0/24]
---
apiVersion: v1alpha1
kind: EtcdMemberConfig     # control planes; for Talos 1.14 cluster.etcd.advertisedSubnets
advertisedSubnets: [10.0.1.0/24]
```

See [Talos's page on several
networks](https://docs.siderolabs.com/talos/v1.15/networking/multihoming.md).
The [private networks](networks.md) of ump have no part in this: a
profile for Talos names none.

### A configuration with a network of its own

When the file sets up links itself, the question is whether the server
will have its address again. The first line that fits counts:

| In the file | ump |
|---|---|
| The server's present address, on any link | adds nothing |
| A link or an alias named `uplink`, a bond, a bridge, a VRF, or DHCP, and the present address nowhere | adds nothing and **refuses**, unless `--network-from-config` is given |
| Anything else: VLANs, WireGuard, other cards | adds `uplink` |
| Nothing | adds `uplink` |

ump looks for the address only, not whether Talos will have a link of
that name. A card that the rescue system calls `eth0` may have another
name in Talos, and then the address is lost. Give the card a name with a
`LinkAliasConfig`, and the address to that name.

The one exception is `uplink`. ump makes this name only together with the
network it adds. A file that gives the server's address to `uplink`
itself, for another MTU for example, or to a VLAN or a bridge over it,
must have the `LinkAliasConfig` too. Without it no card has that name,
Talos passes over the address, and the server does not come back. So ump
**refuses** such a file as well.

`--network-from-config` says that the network of the file is right as it
is, although ump cannot see that. If it is wrong, the server does not
come back, and only the provider's rescue system helps.

Talos gives a card **one name only**. When the file has a
`LinkAliasConfig` of its own for the card with the server's address,
`uplink` never appears, and the address with it. Put the address on that
card in the file then, so that the first line of the table holds.

### The open ports

Talos's API (port 50000) and that of Kubernetes (port 6443) answer on
the public address. Both let in only who has a certificate of the
cluster. [Talos's
firewall](https://docs.siderolabs.com/talos/v1.15/networking/ingress-firewall.md)
narrows them to the addresses you come from. It is part of the machine
configuration: one document that blocks, and one for each thing that is
let in:

```yaml
apiVersion: v1alpha1
kind: NetworkDefaultActionConfig
ingress: block
---
apiVersion: v1alpha1
kind: NetworkRuleConfig
name: talos-api
portSelector:
  ports: [50000]
  protocol: tcp
ingress:
  - subnet: 198.51.100.0/24
---
apiVersion: v1alpha1
kind: NetworkRuleConfig
name: kubernetes-api
portSelector:
  ports: [6443]
  protocol: tcp
ingress:
  - subnet: 198.51.100.0/24
  - subnet: 10.244.0.0/16
```

198.51.100.0/24 is where you come from. 10.244.0.0/16 are the cluster's
own pods (`podSubnets` of `KubeNetworkConfig`). **Leave them in**: they
reach the Kubernetes API at the server's address, and without them the
cluster's DNS and every controller in it stop, though perhaps only when
they are started again.

These rules are for a cluster of one. Several machines need more ports
between them:

| Port | From | To |
|---|---|---|
| 6443 tcp | every machine | control planes |
| 50000 tcp | control planes | every machine |
| 50001 tcp | every machine | control planes |
| 2379-2380 tcp | control planes | control planes |
| 10250 tcp | every machine | every machine |
| 4789 udp | every machine | every machine |

The last one is the network of the pods, as `gen config` sets it up
(flannel). A program that listens on the server's own address needs a
rule as well. **A mistake here locks you out**, and there is no SSH to
repair it with. On a running machine try the change first: `talosctl edit
machineconfig --mode=try` takes it back by itself after a minute.

## Two disks as a mirror

Two disks of one size can hold Talos together, as a mirror (Linux's software
RAID 1). Each disk has all of it, also what starts the server. When one
dies, the server runs on, and it starts from the other one alone.

**No real server was tried yet**, only [virtual machines](#what-was-tried).
Nobody has seen whether a server's firmware goes on to the second disk by
itself when the first one is dead.

Know this before you choose it:

- **It is no backup.** What is deleted is gone from both disks. The [copies
  of the database](#what-talos-is-and-what-it-is-not) stay necessary.
- **Nobody tells you when a disk dies.** [Look
  regularly](#see-a-lost-disk): when the second one dies too, all is gone.
- **Never start the server from one disk and then from the other**, not even
  as a test. That [costs files](#never-start-both-halves-alone). When ump says
  that the disks are `not in step`, read [this](#when-the-disks-are-not-in-step)
  before you start or erase anything.
- **It is made when Talos is installed**, and both disks are erased then. A
  Talos that runs on one disk does not become a mirror later.
- **Its makers support the mirror while it runs**: Talos repairs and upgrades
  it by itself. They do not support this way of making it, by another program
  before Talos starts.

### Install on two disks

Look at the disks first, and at their links. Then name both, with a comma
and no space between them:

```console
$ ump server disks web-01
$ ump ssh web-01 -- ls -l /dev/disk/by-id
$ ump server reinstall web-01 --profile talos-1.15 --machine-config controlplane.yaml --disks /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001,/dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0002
```

**Everything on both disks is gone then.** The other disks stay as they are.
With `--erase-all` they are erased as well, and not used.

Without `--disks` ump asks once the rescue system runs, and offers two disks
of one size as a mirror. The answer `1+2` takes both, a number alone takes
one disk. Where more than three pairs fit, ump offers none and points to
`--disks`.

The plan names both disks, and the links by which Talos will know them. A
`--dry-run` shows it and erases nothing:

```
==> system disks: /dev/nvme0n1 (476.9G SSD nvme EXAMPLE SSD 512, serial number EXAMPLE-0001) and /dev/nvme1n1 (476.9G SSD nvme EXAMPLE SSD 512, serial number EXAMPLE-0002), both erased whole, as a mirror of 512 GB
==> repair: Talos knows the two by /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001 and /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0002
```

ump refuses the rest before it writes anything. It wants:

- **Two disks of one size.** They may differ by 64 MiB. The mirror leaves as
  much free at the end, so a new disk may be a little smaller later.
- **A path of its own under `/dev/disk/by-id` for each disk.** Talos knows
  the disk again by it. A disk without a serial number has none, and a path
  under `/dev/disk/by-path` is not enough here.
- **Talos 1.14.5 or newer**, as both published profiles have it. When a disk is
  missing, an older one [starts without its
  configuration](https://github.com/siderolabs/talos/issues/14644), and whoever
  reaches port 50000 takes the server over.
- **No `RAIDArrayConfig` in the file.** ump writes the one of this mirror.
  One for [your data](#a-mirror-for-your-data) goes in after the first start.
- **No array with the name `boot` on a disk that stays**, such as half of an
  old mirror of Talos.

A `VolumeConfig` for `EPHEMERAL` may choose its disk by `system_disk`: that
is the mirror. By `disk.model`, `disk.serial` or `disk.transport` it should
find no disk, since a mirror has none of these. Nobody has tried that.

### See a lost disk

Without one of its disks the node stays Ready, and no message comes. So look
yourself, best every day:

```console
$ talosctl read /proc/mdstat
md127 : active raid1 nvme1n1[1] nvme0n1[0]
      500041728 blocks super 1.0 [2/2] [UU]
```

- **`[2/2] [UU]`**: both disks are there.
- **`[2/1]` with `[U_]` or `[_U]`: one disk is lost.** Its name is missing in
  the line above, or has `(F)` behind it.

With further arrays, for your data, there are more such lines, one pair for
each.

Do not rely on `talosctl get mdarraystatuses`. With Talos 1.15.0 it went on
saying `ready` for up to a minute after a disk had died, and with 1.14.9 as
long as the dead disk was in the server. Once the disk is out, or after a
restart, it says `waiting`, with `matched 1, required 2`. That means that one
disk is lost.

**Do not leave a lost disk in the server.** When the other one dies too, the
server may start from the lost one. It runs with the state of the day it was
lost, and does not say so.

A start with one disk takes about 30 seconds longer, since Talos waits for
the other one. When the server does not start at all, its firmware may be
trying the dead disk only: choose the other one in its boot menu.

### Replace a disk

Talos can run on meanwhile, where the server lets you change disks while it
runs. Else switch it off for step 2.

**1. Find out which disk is dead.** The other one is your only good copy, so
take your time here:

```console
$ talosctl read /proc/mdstat
$ talosctl get disks -o yaml
$ talosctl get machineconfig v1alpha1 -o jsonpath='{.spec}' | grep disk.symlinks
```

- The first command has the name of the disk that runs, for example
  `nvme1n1`. One with `(F)` behind it is dead.
- The second has the serial number and the links (`symlinks`) of each disk
  that Talos sees. Look up the one that runs. With Talos 1.14.9 a SATA disk
  has no serial number there, but its links have it.
- The third has the two links of the mirror. **The one that is not a link of
  the disk that runs belongs to the dead disk**, and the serial number is in
  it.

Compare that number with the label before a disk is pulled, or give it to
the provider.

**2. Take the dead disk out first, then put the new one in.** Beside the dead
one the new one becomes a third place in the mirror, and only work by hand
gets it out again. The new disk has to be:

- of the same size, or smaller by 60 MiB at most;
- with sectors of 512 bytes;
- **empty, without a partition table.** Talos does not take one that has
  partitions. Empty a used one in the rescue system, with the commands under
  [erase one half by hand](#erase-one-half-by-hand): with the path of the new
  disk, never with that of the good one.

Start the server, where it was off. When it does not start, its firmware may
be trying the empty disk only: choose the other one in the boot menu.

**3. Tell Talos the link of the new disk.** Find it under `symlinks`:

```console
$ talosctl get disks -o yaml
```

Take one that begins with `/dev/disk/by-id/` and has the serial number in it.
The numbers under `by-diskseq` are given anew at each start, and a path under
`by-path` names the slot, not the disk.

Write the document of the mirror into a file `mirror.yaml`, with the link of
the disk that runs and that of the new one:

```yaml
apiVersion: v1alpha1
kind: RAIDArrayConfig
name: boot
level: raid1
metadata: "1.0"
provisioning:
  volumeSelector:
    match: "'/dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0002' in disk.symlinks || '/dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0003' in disk.symlinks"
```

**Name these two and no other**: Talos takes each disk that fits and has no
partitions, data on it or not.

```console
$ talosctl patch machineconfig --patch @mirror.yaml
```

**4. Wait for `[UU]`.** Talos copies everything while the server runs, also
what starts it. No restart is needed. `/proc/mdstat` has a line with `recovery`
meanwhile. When none comes, the new disk has partitions, or the link is not its
own. Do nothing to the good disk before `[2/2] [UU]` stands there. In a virtual
machine 12 GiB took about a minute. For 960 GB somebody [reports 80
minutes](https://github.com/siderolabs/talos/issues/15038). `talosctl get
mdarraystatuses` may say `rebuilding` for some seconds more.

**5. Fetch the configuration back again** (step 9 [above](#from-an-empty-folder-to-a-ready-node)).
Your old file still names the dead disk.

### Never start both halves alone

When each disk has run without the other, each has changes that the other has
not. When the server then starts from both, Linux puts the two together all the
same. It copies only a part, says `[UU]` after some seconds, and the disks are
not the same: a file can read differently each time, and what only one disk had
may be gone.

So **erase the disk that was out before it comes back**, whether it was lost,
pulled or only unplugged. The commands stand [below](#erase-one-half-by-hand).
Then Talos copies all of it anew.

**To test the mirror**, do it while nothing depends on the server, and with its
console at hand:

1. Look whether `[UU]` stands there.
2. [Erase one half by hand](#erase-one-half-by-hand), and start the server. It
   has to start from the other disk. Or take the disk out, start, and erase it
   in another machine before you put it back.
3. Wait until `[UU]` stands there again.
4. Only then do the same with the other disk.

**When it does not start in step 2**, its firmware tries the empty disk only. So
it was in virtual machines with BIOS when the first disk of the boot order had
been erased. With UEFI the server started. Choose the other disk in the boot
menu. Then you also know that this server may not start by itself when a disk
has died.

### When the disks are not in step

`ump server disks` can say: `the disks of the array "boot", ... and ..., are not
in step`. Then each disk has run alone, or one of them was away, or the copy to
a new disk is not finished.

**Do not start the server from its disks** before you know which it is. Do not
look with `ump server disks web-01 --rescue` either: after the look that starts
Talos again, from both disks. Bring the server into the rescue system, where it
stays:

```console
$ ump server rescue web-01
```

There **mount nothing of the array**: the first write copies one half over the
other, within seconds. Stop it, and ask both disks. `DISK1` and `DISK2` are their
paths, as `ls -l /dev/disk/by-id` shows them:

```sh
vgchange -an
mdadm --stop --scan
mdadm --examine DISK1 DISK2 | grep -E '^/dev|Recovery Offset|Update Time|Array State'
```

**When the wrong disk is erased, everything is gone.** So go by what stands
there. Behind `Array State` only the two characters after the colon count:

| What the two disks say | What it means | What to do |
|---|---|---|
| one of them has a line `Recovery Offset` | the copy to this disk is not finished, and the other one is your only whole copy. `Update Time` is the same on both | **erase nothing.** Start Talos with `ump server unrescue web-01 --reboot`. It goes on copying by itself. Wait for `[UU]` |
| `Array State` is `AA` on one, with the older `Update Time`, and `A.` or `.A` on the other | the disk with `AA` was away while the other one ran | [erase](#erase-one-half-by-hand) the disk with `AA` |
| `Array State` is `A.` on one and `.A` on the other | each has run alone. The one with the later `Update Time` ran last | when you need nothing from one of them, erase that one. Else save the files first, as below |
| anything else | this page does not know it | erase nothing, and save the files of both, as below |

**To save files from both**, look at one disk at a time. The array has to be
stopped, as above. Open one disk, to read only, with its path for `DISK`:

```sh
mdadm --assemble --readonly --run /dev/md/look DISK
udevadm settle
lsblk -o NAME,SIZE,PARTLABEL /dev/md/look
```

`EPHEMERAL` has the files of the node, the database and the containers. Mount
it with the name that `lsblk` shows on your server, such as `md127p2`, and copy
what you need to another computer:

```sh
mount -o ro,norecovery /dev/md127p2 /mnt
```

Then close it, and do the same with the other disk:

```sh
umount /mnt
mdadm --stop /dev/md/look
```

When it was tried, this changed nothing in the partitions of either disk, only a
few bytes of the array's own records at the end of one. Then keep one of the
two, and erase the other.

**Has the server started from both already?** Then `[UU]` stands there, and
neither ump nor Talos says that anything is wrong. It is chance which disk Linux
copied from, and nobody can say later which one is whole. [Install
again](#install-again-over-a-mirror), and take the database from your copy.

### Erase one half by hand

Log in to the rescue system with `ump server rescue web-01`. It has put the
mirror together by then, and nobody can take a disk out of an array that runs
with these commands. **So stop it first, and look:**

```sh
vgchange -an
mdadm --stop --scan
cat /proc/mdstat
```

(The first line is for logical volumes on the disks, which the rescue system
has started as well.) **Go on only when no array stands there.** When one does
not stop, something still uses it, such as a directory that you have mounted:
leave it, `umount` it, and stop the array again. When that does not help, write
nothing to the disk. Type `exit`, and start the rescue system anew:

```console
$ ump server rescue web-01 --via provider
```

Do not take `ump server reboot` or `ump server unrescue --reboot` for that: they
start Talos, from both disks.

When the array is gone, look twice which disk it is: **the other one is your only
copy until `[UU]` stands there again.** Then, with its path under
`/dev/disk/by-id` for `DISK`, three times:

```sh
mdadm --zero-superblock DISK && dd if=/dev/zero of=DISK bs=1M count=1 conv=fsync && wipefs -a DISK
```

**When it says `Couldn't open ... for write - not zeroing`**, the array still
runs, or something else uses the disk, and nothing was written. Go back to the
three lines above, then run the whole line again.
**Never run the `dd` alone.** The disk has no partition table then and still
belongs to the mirror. Started like that, **the server can run Talos without its
configuration, and whoever reaches port 50000 takes it over.**

`ump server unrescue web-01 --reboot` starts Talos again. It takes the disk in
as a new one. The link is the same, so there is nothing to change in the
configuration. In virtual machines with 12 GiB `[UU]` stood there within two
minutes. When the server does not start, its firmware may be trying the erased
disk only: choose the other one in the boot menu.

These commands take away what starts the disk and what ties it to the mirror.
The rest is still on it, the keys of the cluster too. Before you give a disk
away, overwrite all of it.

### Install again over a mirror

**A new installation erases both disks, and every volume on the mirror.** Name
both again with `--disks`. `--erase-all` alone erases both as well, and puts
Talos on the first disk of 10 GB or more, without a mirror. ump refuses to
take one of them and to leave the other, unless the other is not in the server
any more.

The file that you fetched back has the `RAIDArrayConfig` of this mirror, and
fits these two disks only. For other disks, or for one alone, take that
document out. For a mirror ump writes a new one.

## A second disk

Talos leaves the other disks alone until the configuration gives it one.
A [`UserVolumeConfig`](https://docs.siderolabs.com/talos/v1.15/configure-your-talos-cluster/storage-and-disk-management/disk-management/user.md)
does that. The volume is mounted at `/var/mnt/NAME`:

```yaml
apiVersion: v1alpha1
kind: UserVolumeConfig
name: data
provisioning:
  diskSelector:
    match: "!system_disk && '/dev/disk/by-id/ata-EXAMPLE_HDD_EXAMPLE-0001' in disk.symlinks"
  minSize: 100GiB
```

It stands in the file that you install with, or a running machine gets it
with `talosctl patch machineconfig --patch @FILE`.

**Name the disk exactly, by its link under `/dev/disk/by-id`.** Talos takes
a disk that the expression fits. One that fits too much, such as
`!system_disk` alone, takes a disk with data on it. `talosctl get disks -o
yaml` shows the links of each disk, under `symlinks`. Where no disk has the
link, nothing is written, and `talosctl get volumestatus` says `failed`.

**Do not name it by `disk.serial`.** Talos 1.14.9 has no serial number for a
SATA disk, so the expression finds none. Talos 1.15.0 has it.

When you install Talos again on the system disk, such a disk stays as it
is, and the plan names its volume. With the same `UserVolumeConfig` in the
new file the new system has the volume and its files again.

**This is one copy.** When the disk fails, the data on it is gone. The next
sections say what helps against that, and what does not. ump makes none of
it. Mirrors and logical volumes are Talos's work, by its machine
configuration, and [were tried in virtual machines only](#what-was-tried).

### A mirror for your data

Talos makes a mirror of two whole disks with Linux's software RAID ([its
page on
RAID](https://docs.siderolabs.com/talos/v1.15/configure-your-talos-cluster/storage-and-disk-management/raid.md)).
Two documents, the mirror and the volume on it:

```yaml
apiVersion: v1alpha1
kind: RAIDArrayConfig
name: data
level: raid1
metadata: "1.2"
provisioning:
  volumeSelector:
    match: >-
      '/dev/disk/by-id/ata-EXAMPLE_HDD_EXAMPLE-0001' in disk.symlinks ||
      '/dev/disk/by-id/ata-EXAMPLE_HDD_EXAMPLE-0002' in disk.symlinks
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: data
provisioning:
  diskSelector:
    match: "'/dev/disk/by-id/md-name-talos:data' in disk.symlinks"
  minSize: 100GiB
```

- **It takes two disks beside Talos's own**, three in all. Talos never takes
  its system disk into such a mirror, nor a partition of it. On a server
  with two disks there is none this way: there [Talos itself goes on
  both](#two-disks-as-a-mirror), with all that is stored on the node.
- **Beside a mirror for Talos itself** the first document goes in after the
  first start, with `talosctl patch machineconfig --patch @FILE`. ump
  refuses a file that has it.
- **Name these two disks and no other.** Talos takes each disk that the
  expression fits and that has no partitions, data on it or not.
- **It holds your data**, not the cluster's database, which is on Talos's
  disk. Keep backups of that, and of your data too: a file that is deleted
  is gone from both disks.
- **When the machine starts without one of the disks**, the volume is there
  and can be written. The node is Ready as before, so [look
  yourself](#see-a-lost-disk).
- **A new disk** comes in [as with Talos's own mirror](#replace-a-disk), by
  its link in the first document above, with the machine switched off. It may
  not be smaller at all. This worked with 1.14.9 and 1.15.0, but Talos's page
  does not promise it: there you wipe the mirror and make it again. So have a
  backup first.
- **Never start the machine with one of the two disks and then with the
  other**, and erase a disk that was out before it comes back: [the same
  happens here](#never-start-both-halves-alone).
- **ump cannot install Talos again beside a mirror that Talos 1.15 made.**
  The Linux of UMP's rescue system is older and cannot open it. The
  installer says `the RAID array on ... cannot be looked into without a
  write to its disk`, and nothing is written. What is left is to take the
  two disks out for the installation, or `--erase-all`, which erases them
  and **every** other disk of the server. Neither has been tried with such a
  mirror. One that Talos 1.14 made stays, and the plan names its volume.

### Logical volumes

LVM divides a disk into volumes ([Talos's page on
LVM](https://docs.siderolabs.com/talos/v1.15/configure-your-talos-cluster/storage-and-disk-management/lvm.md)).
A group, a volume in it, and where it is mounted:

```yaml
apiVersion: v1alpha1
kind: LVMVolumeGroupConfig
name: vg0
provisioning:
  volumeSelector:
    match: "'/dev/disk/by-id/ata-EXAMPLE_HDD_EXAMPLE-0001' in disk.symlinks"
---
apiVersion: v1alpha1
kind: LVMLogicalVolumeConfig
name: data
type: linear
provisioning:
  volumeGroup: vg0
  maxSize: 100GiB
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: data
volumeType: disk
provisioning:
  diskSelector:
    match: "'/dev/disk/by-id/dm-name-vg0-data' in disk.symlinks"
```

The last link is `dm-name-GROUP-VOLUME`. Choose names without a hyphen: the
link has each one twice.

- **This is one copy as well**, also when the group has several disks.
- **On the mirror above there are two copies.** Leave the mirror's
  `UserVolumeConfig` out, and take `/dev/disk/by-id/md-name-talos:data` as
  the disk of the group.
- When you install Talos again, a group on a disk without a mirror stays,
  and with the same documents the new system has the volume and its files
  again. The plan does not name the volume. Beside a group on a mirror that
  Talos 1.15 made ump refuses, as above.

### Not with LVM's own mirror

LVM can mirror too (`type: raid1` in the `LVMLogicalVolumeConfig`). Talos
makes such a volume, and while the machine runs it outlives a disk. **After
the next start with a disk missing it does not:**

- **The volume stays off, and the node says Ready.** So it was with 1.14.9
  and 1.15.0. At Talos both are open: [the start with a disk
  missing](https://github.com/siderolabs/talos/issues/14318) and [the
  repair](https://github.com/siderolabs/talos/issues/14317).
- **Only work by hand brought it back:** a `KernelModuleConfig` with the
  name `dm_raid`, and then `chroot /host /sbin/lvm vgchange -ay
  --activationmode degraded GROUP` in a container of `talosctl debug`.
- **Never put `EPHEMERAL` on one**, with a `VolumeConfig` of that name. The
  cluster's database and all containers are there. With one of the two disks
  missing at the start there was no Kubernetes at all, for the 17 minutes
  that it was watched (1.15.0). One disk without a mirror is better, and
  [Talos on two](#two-disks-as-a-mirror) is what you are looking for.
- ump refuses to install Talos beside such a volume.

### Copies on other servers

In a cluster of several servers the storage can keep a copy of each volume
on another server: Longhorn, LINSTOR, Mayastor or Ceph ([Talos's page on
storage](https://docs.siderolabs.com/kubernetes-guides/csi/storage.md)).
That helps when a whole server fails, and two disks in each server are
enough: Talos on the first, the second for the storage. Then none is left for
a mirror. It is not tried yet on servers that ump installed.

## What ump does with a Talos server

- `ump ssh web-01` ends with the `talosctl` command to use instead. With
  `--user` it logs in all the same, for a server where the provider has put
  another system in the place of Talos.
- `ump provision` and the [inventory](inventory.md) leave it out: Ansible
  has nothing to log in to. `ump server reinstall` does not provision
  either, as with `--no-provision`.
- The [state](state.md) records the installation as for every system,
  with the version, the host name and the date. Nothing of the machine
  configuration is in it.
- `ump server show`, `list`, `rename`, `reboot`, `rescue` and `rdns` go
  through the provider, as always.

## Changing the configuration later

The file you started from does not have what ump wrote. A later
`talosctl apply-config` with that file **removes the host name and the
network**, and the server may be gone. On [a mirror](#two-disks-as-a-mirror)
it removes the `RAIDArrayConfig` as well: the mirror runs on, and takes no
new disk any more. So fetch the configuration back once after the
installation (step 9 above), and keep that one.

`talosctl edit machineconfig` and `talosctl patch machineconfig` change
the configuration that the machine has, so they keep what ump wrote.

## Versions and upgrades

`talos-1.15` installs Talos 1.15.0, `talos-1.14` installs 1.14.9.

| The file was made | With `talos-1.15` | With `talos-1.14` |
|---|---|---|
| by `talosctl` 1.15 | fits | refused: it has keys that 1.14 does not know |
| by `talosctl` 1.15 with `--talos-version v1.14 --kubernetes-version 1.37.1` | fits | fits |
| by `talosctl` 1.14, or for a version before it | fits | fits |

A file with keys that the version does not know is refused in the rescue
system, with nothing written.

**Give both options for 1.14.** Without the second one `talosctl` 1.15 writes
Kubernetes 1.38.0 into the file, which is too new for Talos 1.14. Nobody
sees that before the disk is erased, neither ump nor `talosctl validate`:
Talos refuses the file when it starts, and [does not
answer](#talos-does-not-answer).

**Upgrades are `talosctl`'s, not ump's.** `ump server reinstall` erases
the system disk and the cluster's database with it. The image's name
begins with the **platform** that the server was installed for:
`metal-installer`, or `hcloud-installer` for a server at Hetzner Cloud.

```console
$ talosctl upgrade --image factory.talos.dev/metal-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba:v1.15.0
$ talosctl upgrade --image factory.talos.dev/hcloud-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba:v1.15.0
```

Run the one that fits. With the image for `metal` a server at Hetzner
Cloud no longer asks Hetzner's metadata service, which gives it its
network. The long number is the image without extensions.

- With `talosctl` 1.15 `talosctl upgrade --talos-version 1.15.0` is enough
  at Hetzner Cloud. Elsewhere that alone is refused: the image for `metal`
  does not say which extensions it has. Name them: `--schematic-id
  376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba
  --image-factory-host factory.talos.dev --talos-version 1.15.0`.
- Go from one minor release to the next and leave none out.
- A system that does not start goes back to the one before.
- On [a mirror](#two-disks-as-a-mirror) the same command upgrades both
  disks. [Look](#see-a-lost-disk) before it whether both are there: with one
  disk lost no upgrade was tried. Never go back to a version before 1.14.5
  there: ump does not see it, and [such a one](#install-on-two-disks) does not
  bear a lost disk.
- Kubernetes is upgraded on its own, with `talosctl upgrade-k8s`.
- Back up the database first: `talosctl etcd snapshot FILE`.

See [Talos's page on
upgrades](https://docs.siderolabs.com/talos/v1.15/configure-your-talos-cluster/lifecycle-management/upgrading-talos.md).

**Another version.** A profile of your own takes any version whose
manifest is on the storage, with `os: talos-VERSION`. Those that are
there and how to add one to a storage of your own: [Talos in
images/](../images/talos/README.md).

## Leaving Talos

**This erases the machine, and its part of the cluster's database.** Every
system but Talos takes **all disks**, a second one with your data too,
unless `--disks` names some. In a cluster of several, take the machine out
first: `kubectl drain web-01 --ignore-daemonsets`, on a control plane
`talosctl -n 192.0.2.10 etcd leave`, then `kubectl delete node web-01`.

```console
$ ump server reinstall web-01 --profile debian-13
```

Talos lets nobody in over SSH, so ump goes through the provider's rescue
system. Where the provider has none, it is as described
[above](#what-you-need).

When this breaks off after `==> writing begins`, run the same command again
until it ends with `==> installed: ...`. In between the server starts nothing,
or in the first moments still the old Talos with its configuration: the
installer first takes away what starts Talos, from every disk that it erases.

**An installer of v0.14.0 or older, on a storage of your own, does not do
that.** When one of these breaks off after that line, do not start the server
from its disks. What is left of Talos can start without its configuration, and
whoever reaches port 50000 takes the server over. Leave the server in the rescue
system until the installation is done.

## When it goes wrong

**Before the line `==> writing begins`** nothing was written, and the old
system is still there, unless the provider installed its own Linux first.
ump says why it stopped, and also which command starts the old system
again, unless it lost the connection to the installer. The usual reasons:

| ump or the installer says | What to do |
|---|---|
| `Talos needs a machine configuration: --machine-config FILE` | [step 2](#from-an-empty-folder-to-a-ready-node) |
| `the host key of web-01 at 192.0.2.10 is not known on this computer ...` | log in once with the command that ump names, compare the key, run it again. Or leave `--via direct` out, where the provider has a rescue system |
| `--disks /dev/sda: name the disk by its path under /dev/disk/by-id ...` | [which disk](#which-disk) |
| `web-01 is in a UMP rescue system that this run did not load ...` | an earlier run or a dry run left it there. Restart it into its own system ([step 5](#from-an-empty-folder-to-a-ready-node)), then again |
| `... nothing proves that the rescue system at 192.0.2.10 is that of web-01 ...` | another machine may answer there, or the storage is one of your own with an entry script that passes no word on: [host keys](keys.md#host-keys-of-rescue-systems) |
| `Hetzner Robot reported no host key for its rescue system this time ...` | run it again. Or start the old system with the command that ump names, and take `--via direct` |
| `the only way in is the provider's own installation, which erases every disk ...` | `--erase-all`, if every disk may go. Else let ump into the running system |
| `this machine has 2 disks, and Talos takes one ...` | `--disks` with the path that stands there for the disk: [which disk](#which-disk) |
| `--disks names 3 disks ...`, `--disks names one disk twice` | name one disk, or two different ones for a mirror |
| `... a mirror takes two disks of one size ...`, `... has no path of its own below /dev/disk/by-id ...` | [which two disks can be a mirror](#install-on-two-disks). Take another pair, or one disk |
| `... has a RAIDArrayConfig that is not the one of this mirror ...` | take that document out of the file. One for your data goes in after the first start; that of a mirror from earlier, with other disks, is not needed any more |
| `... the RAID array boot is on ..., which would be erased, and on ..., which is left alone: take both, or neither` | an old mirror of Talos is on both disks: [name both](#install-again-over-a-mirror) |
| `a RAID array "boot" is on ..., which is left alone ...` | an old mirror of Talos, or half of one, is on another disk: erase that disk as well (`--erase-all`), or take it out |
| `the array /dev/md127 is in use ...`, `/dev/sdb is in use ...` | somebody has opened the old mirror in the rescue system, or one of its two disks. Leave its directories and `umount` them, then run the command again. Where the provider has a rescue system, that also starts it anew |
| `No mirror is offered: ...` | two disks could be one, and ump says there what is in the way. One disk can be chosen all the same |
| `The installer in the storage makes no mirror for Talos yet ...`, `the installer in the storage is too old for this ...`, `this rescue system cannot make a mirror ...`, `this rescue system makes arrays that Talos 1.14 cannot open ...` | a storage of your own: publish the installer and the rescue system of this version of ump there |
| `... holds the disk of a Talos machine ...`, `... still has an old partition table ...`, `... cannot be looked into ...` | [what must not be on a disk that stays](#what-must-not-be-on-a-disk-that-stays) |
| `the machine configuration sets up the network for ..., and this server has ...` | the file is another server's, or its address is wrong. `--network-from-config` takes it as it is |
| `the machine configuration is not valid for Talos 1.14.9: ...` | the file is for [another version](#versions-and-upgrades), or a key is misspelt |
| `the storage ... is plain http ...` | a storage over `https` |
| `Talos's files need ... MB of free memory ...`, `this processor has no x86-64-v2 ...`, `Secure Boot is on ...` | [what the server needs](#what-you-need) |

**After that line**, when writing Talos failed or Ctrl-C stopped it, the disk
is not usable: the installer cleared its beginning, and it starts nothing. Of a
mirror this holds for both disks. An older Talos on a disk that was only to be
erased does not start any more either. The disks that stay are as they were.
The server is in the rescue system. Run the same command again. Without a
provider's rescue system [another way](#what-you-need) is needed, or none is
left. When you were putting **another system** over Talos, read [leaving
Talos](#leaving-talos).

There is one exception. When the server itself went down right after that line,
by a power cut or a reset, **the old Talos** may still be whole. The server runs
it then, with its old configuration. Run the installation again.

Ctrl-C after `==> the image and the machine configuration are written` may
come too late: Talos is on the disk, and ump did not record it. Run the same
command again there too.

### Talos does not answer

`Talos does not answer on port 50000 of 192.0.2.10 within 15m`: the disk
holds Talos and your configuration. Nobody can say from outside which of
these it is, so look in this order:

1. **A firewall in front of port 50000**, at the provider or on the way
   from you: `nc -vz 192.0.2.10 50000`. Talos runs then, and this is
   enough to be sure: `talosctl --talosconfig talosconfig -e 192.0.2.10
   -n 192.0.2.10 version`. Nothing has to be installed again.
2. **The server's screen**, in the provider's console. Talos shows its
   state there, with the address and the host name. At Hetzner Cloud it
   writes to the screen (`tty1`) and to the serial line (`ttyS0`),
   elsewhere on amd64 to the screen only (`tty0`): a serial console stays
   empty after the boot menu.
3. **A kernel that stands still.** The screen shows the first lines of the
   Linux kernel, with times such as `[    1.436306]`, and no new ones. Talos
   has not read the disk then, so your configuration is not the reason.
   Reset the server once: `ump server reboot web-01 --hard`. An `ump` that
   still waits goes on when Talos answers. [It is rare](#what-was-tried).
4. **The network in the machine configuration**: another address, a card
   by a name that Talos does not have, a firewall rule that leaves you
   out. Correct the file and install again.
5. **A file that Talos refuses when it starts**, such as one with a version
   of Kubernetes that is [too new](#versions-and-upgrades) for it. The screen
   says why, again and again. Correct the file and install again.
6. **The firmware starts nothing, or another disk.** Set the boot order.
   Talos's disk also starts only with the firmware setting that it was
   first started with, BIOS or UEFI, since Talos removes the boot loader
   for the other at its first start.

`ump server rescue web-01` brings the server back into the rescue
system, whatever is on its disks, where the provider has one.

### A worker stays "not confirmed"

It gets its certificate from a control plane. Look whether one runs, at
the address of the cluster's URL, and whether the worker reaches its
ports 6443 and 50001. The worker's screen says `service "apid" to be
"up"` meanwhile. Nothing has to be installed again then.

A worker that has no network, or whose kernel stands still at its start, is
"not confirmed" as well, since ump cannot tell these apart. Its screen shows
whether it has its address. When it has not, go on as under [Talos does not
answer](#talos-does-not-answer).

## What is not possible

- A mirror of three disks, or of two disks of different sizes, and one made
  out of a Talos that runs on one disk already.
- Volumes on Talos's own mirror that outlive a new installation.
- An encrypted STATE partition.
- `--keep-data`: Talos keeps data by leaving the other disks alone.
- `--unattended`: the PXE server would have to keep the machine
  configuration, with its secrets, until the machine fetches it.
- Secure Boot, disks with sectors of 4096 bytes, and keys of `gen config
  --with-pqc`.

## What was tried

In virtual machines, with Talos 1.14.9 and 1.15.0:

- the installation on amd64 with BIOS and UEFI and on arm64 with UEFI,
  on a dedicated server's network and with a stand-in for Hetzner Cloud's
  metadata service;
- the command from the question to the last line, on amd64: through a
  stand-in for Hetzner Robot's rescue system, from a running Debian, and
  over the network with `pxe.yaml`. With it the question about the disk, a
  dry run, Ctrl-C at every stage, and back to Debian;
- a cluster of one node with both versions, from `bootstrap` to Ready and
  through another start, on amd64;
- a second control plane and a worker that joined the first control plane,
  with 1.15.0 on amd64: three nodes Ready;
- the upgrade from 1.14.9 to 1.15.0 on amd64, with `metal-installer`, and
  with `hcloud-installer` beside the stand-in;
- a user volume that is kept over a new installation;
- further disks, small SATA ones, on 1.14.9 with BIOS and 1.15.0 with UEFI:
  a user volume by a link, and by `disk.serial`, which only 1.15.0 found; a
  volume group on one disk; a mirror of two disks, a start without the
  second, an empty disk in its place, and a start with that one alone. The
  files were there every time. After a new installation they were there too,
  but beside the mirror that 1.15.0 had made ump refused to install;
- a volume group on a mirror, with 1.15.0, and a start without one of the
  two disks;
- LVM's own mirror with both versions, and `EPHEMERAL` on one with 1.15.0;
- the refusals above, with the disks compared afterwards.

Talos on a mirror of two disks, in virtual machines too, on amd64, with both
versions where no other is named:

- the installation, starts, each disk alone, the upgrade to 1.15.0, a new
  disk that was 40 MiB smaller in the place of a lost one, and a start from
  that one alone: on NVMe disks with UEFI and on SATA disks with BIOS. After
  the starts and the upgrade both disks held the same;
- the installation over old data, over an old mirror, over half of one, over
  two halves that had both run alone, and on one disk over an old mirror;
- the installer killed after each of its commands that write, over an old
  mirror, also over one that was still being copied to a new disk, and the
  machine started from either disk (1.15.0): the old Talos came up, or the new
  one, or nothing. None came up without its configuration;
- the commands [above](#when-the-disks-are-not-in-step), as they stand there: on
  halves that had each run alone, on one that had been away, and on a copy that
  a power cut had ended, which went on at the next start. One half was erased by
  hand and taken in again. With BIOS the server did not start as long as the
  erased disk was the first in the boot order;
- a used disk with partitions, a volume group and an array on it as the new one.
  Talos left it alone until it was emptied with those commands;
- a disk that gave errors while Talos ran. The node went on, but with a SATA
  disk the Kubernetes API stood still for almost three minutes. The NVMe disk
  was changed while the machine ran, the SATA disk with the machine switched
  off;
- two halves that had both run alone, put together again: a file of 400 MiB
  read differently each time. In another trial what only one half had was gone.

For the last two a script had made the mirror in the rescue system, before the
installer could.

The installer of Debian, killed while it erased a Talos (1.15.0 and 1.14.9), and
the machine started with BIOS and with UEFI: over one disk, a mirror, a mirror
that was still being copied to a new disk, and an array of partitions. The old
Talos came up with its configuration, or nothing did. An installer that does not
take away first what starts Talos left one that started without its
configuration: on one disk and on an array of partitions with UEFI, on a mirror
with both.

On a real server, a small one at Hetzner Cloud (amd64 with BIOS, one
disk, 4 GB of memory):

- from a running Debian 13 through Hetzner's rescue system to Talos
  1.15.0, with the network from Hetzner's metadata service: two minutes
  from the command to the last line. A dry run before it, after which
  Debian started again, and two wrong files, refused;
- `bootstrap` and a Ready node a good minute later, and the node Ready
  again after `talosctl reboot` and after a reset by Hetzner;
- Talos 1.14.9 over that, and the upgrade to 1.15.0 with
  `hcloud-installer`, which kept what was in the cluster;
- a worker whose control plane does not exist: installed and not
  confirmed;
- back to Debian 13;
- more than fifty starts of Talos in one day, most of them of 1.15.0 after a
  reset or out of UMP's rescue system. All but one took about 20 seconds.
  In that one the kernel stood still after 1.4 seconds; a reset helped.

Not tried yet: a dedicated server, a real server with several disks, and so
no mirror on one: whether its firmware starts from the second disk, and how
long the copy to a new disk takes at a real size. A mirror for Talos on
arm64, a disk of a mirror for data that fails while the machine runs, copies
of volumes on other servers, three control planes and an address in front of
them, an upgrade on arm64, a server with IPv6 only.
