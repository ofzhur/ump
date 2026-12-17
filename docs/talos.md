# Talos

[Talos](https://docs.siderolabs.com/talos/v1.14/overview/what-is-talos.md)
is a Linux system that runs Kubernetes and nothing else. One file, the
**machine configuration**, says all that a machine is. This page is for
a person with one server: what Talos is, where that file comes from,
the way to a cluster of one machine, and what can go wrong on it.

**This version of ump does not install Talos yet.** It has the
[profile](profiles.md#talos) with its [disk layout](#which-disk), and
the code that reads, checks and finishes a machine configuration, which
no command uses yet. `ump server reinstall` refuses the profile before
it touches the server. The flags `--machine-config` and
`--network-from-config` below come with the installation.

## What Talos is, and what it is not

- **No SSH, no shell, no users.** A Talos machine is asked and changed
  over its API on port 50000, with the program `talosctl` and a
  certificate. `ump ssh` has nothing to log in to, and there are no
  [users](users.md), no [keys](keys.md) and no
  [userdata](userdata.md).
- **The machine configuration says everything else**: the role in the
  cluster, the network, the firewall, the volumes. The profile holds
  the version and the disk, and [refuses the rest](profiles.md#talos).
- **One whole disk.** Talos's disk image goes on one disk, which is
  erased. Talos makes its own partitions there. The other disks stay as
  they are. The profile says [which disk](#which-disk).
- **No RAID for the system disk.** When that disk fails, the machine is
  gone, with its part of the cluster's database. A cluster of several
  machines replaces a machine, not a disk. With one machine, keep
  backups of the database (`talosctl etcd snapshot FILE`).
- **The clock is UTC.** There is no time zone to set.
- **It registers nowhere by itself**, but for the discovery service that
  a generated configuration names: [see
  below](#from-one-server-to-a-cluster-of-one).

Take Talos for a machine that shall be a Kubernetes node. For anything
else take one of the [other systems](oses.md).

## Which disk

The [published profile](../profiles/talos-1.14.yaml) has its disk layout
in it, one [image part](disk-layouts.md#image-taloss-layout):

```yaml
disks:
  parts:
    - {type: image, target: [first], size: all}
```

**The disk it names is erased, whole.** `first` is the first disk, NVMe
before others ([the order](disk-layouts.md#the-disks)). For another disk
copy the profile to `~/.config/ump/profiles/NAME.yaml`, write NAME into
it, and give a regular expression on the device path that finds one
disk:

```yaml
disks:
  parts:
    - {type: image, target: ["nvme1n1$"], size: all}
```

`layouts.yaml`, the file of the named layouts, has no layout for Talos,
because versions of ump up to 0.11 cannot save layouts beside one with
an image part. Your own `layouts.yaml` may have one, under a name you
choose, unless an ump of such a version uses the same file. A layout
that partitions, such as `lvm-linear`, is refused.

## The machine configuration

ump makes none. Whoever makes one holds the secrets of the whole
cluster, and ump keeps no secrets of a cluster. It comes from one of
these:

- `talosctl gen config NAME https://ADDRESS:6443` writes three files:
  `controlplane.yaml`, `worker.yaml` and `talosconfig`. Take `talosctl`
  of the same minor release as the profile, 1.14.
- The Talos provider of Cluster API makes one for each machine.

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
- STATE is not encrypted, since ump writes that partition. EPHEMERAL may
  be;
- no `persist: false`, which Talos does not take.

A file that lacks one of these would leave a machine that waits for a
configuration, or one that nobody can reach. What is wrong is said with
the name of the key and the line. The value is never shown, as it may
be a secret.

Talos has more rules than these. `talosctl validate --mode cloud
--config FILE` checks them all. Run it after you changed the file by
hand. It prints the values of keys it does not know, so mind who sees
its output.

### What ump changes

The host name and the network, and nothing else. Comments and spacing
may change, every other value stays.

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

**The network**, where it is needed: the server's address and the
resolvers of its uplink. See [below](#the-network).

### Who can read it

The machine configuration of a control plane holds the keys of the
cluster. ump keeps it nowhere: not in its state, not in a log. It can
be read by:

- whoever has the file on your computer;
- whoever controls the [storage](concepts.md#the-storage) that ump
  installs from: the installer comes from there and runs as root;
- whoever has the disk later. Talos keeps the configuration in the
  partition STATE, readable by root only and not encrypted. Wipe the
  disk before you give the server back.

## From one server to a cluster of one

The server is `web-01` with the address 192.0.2.10. The steps from
`talosctl bootstrap` on were tried with Talos in a container, not yet
on a server that ump installed.

**1. Make the configuration.**

```console
$ talosctl gen config example https://192.0.2.10:6443 --output-dir example
```

Keep the directory `example`. It holds the only key to the machine:
without it nobody gets in, and there is no password to reset. It holds
the cluster's secrets too, so it does not belong in a repository as it
stands.

**2. Change two things in `example/controlplane.yaml`.**

- Remove the `taints` of `KubeNodeConfig`. They keep normal pods off a
  control plane, and this one is the only node.
- Decide about `DiscoveryServiceConfig`. It registers the machine with
  `discovery.talos.dev`, a service of Sidero Labs, the makers of Talos,
  through which the machines of a cluster find each other. One node does
  not need it: take the document out.

**3. Install.** The server's system disk is erased.

```console
$ ump server reinstall web-01 --profile talos-1.14 --machine-config example/controlplane.yaml
```

**4. Start the cluster.** `talosctl bootstrap` makes the cluster's
database. It is run **once in the life of the cluster**, on one control
plane, and never again.

```console
$ export TALOSCONFIG=example/talosconfig
$ talosctl config endpoint 192.0.2.10 && talosctl config node 192.0.2.10
$ talosctl bootstrap
$ talosctl health
```

**5. Use it.**

```console
$ talosctl kubeconfig example/kubeconfig
$ kubectl --kubeconfig example/kubeconfig get nodes
```

### The open ports

Talos's API (port 50000) and that of Kubernetes (port 6443) answer on
the public address. Both let in only who has a certificate of the
cluster. [Talos's
firewall](https://docs.siderolabs.com/talos/v1.14/networking/ingress-firewall.md)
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

These rules are for a cluster of one. Several nodes need more ports
between them; Talos's page lists them. A program that listens on the
server's own address needs a rule as well. **A mistake here locks you
out**, and there is no SSH to repair it with. On a running machine try
the change first: `talosctl edit machineconfig --mode=try` takes it back
by itself after a minute.

### A second disk

Talos leaves the other disks alone until the configuration gives it one.
A [`UserVolumeConfig`](https://docs.siderolabs.com/talos/v1.14/configure-your-talos-cluster/storage-and-disk-management/disk-management/user.md)
does that. The volume is mounted at `/var/mnt/NAME`:

```yaml
apiVersion: v1alpha1
kind: UserVolumeConfig
name: data
provisioning:
  diskSelector:
    match: '!system_disk && disk.serial == "EXAMPLE-1234"'
  minSize: 100GiB
```

**Name the disk exactly.** Talos takes a disk that the expression fits.
One that fits too much, such as `!system_disk` alone, takes a disk with
data on it. `talosctl get disks` shows the disks with their serial
numbers.

### Disks of virtual machines

A Talos host must not keep the disks of Talos virtual machines in
logical volumes. Talos finds its partitions by their names (`META`,
`STATE`, `EPHEMERAL`), on any disk and in any logical volume it sees. At
its next start the host may take the partitions of a virtual machine for
its own.

## The network

Talos configures its network from the machine configuration. Without one
it asks for an address over DHCP. At Hetzner Cloud that works, and ump
adds nothing there. On other servers DHCP may be missing, or the
provider may end it, so ump adds the server's address, as the rescue
system has it, to the file:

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

Where the server's uplink names resolvers (`dns` of `network` in
[`pxe.yaml`](pxe.md)), ump adds them too. They go where the host name's
rule puts them: into the file's `ResolverConfig`, into
`machine.network.nameservers` of an older file, else into a
`ResolverConfig` of their own. Resolvers that the file names itself stay,
and then ump adds none.

The name **`uplink`** is the card with the server's address, whatever
the kernel calls it. Use it in your own documents. Names such as `eth0`
may differ between the rescue system and Talos, and `uplink` does not. A
VLAN on the server's card:

```yaml
apiVersion: v1alpha1
kind: VLANConfig
name: vlan4000
vlanID: 4000
parent: uplink
addresses:
  - address: 10.0.1.2/24
```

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

## Changing the configuration later

The file you started from does not have what ump wrote. A later
`talosctl apply-config` with that file **removes the host name and the
network**, and the server may be gone. So fetch the configuration back
once after the installation, and keep that one:

```console
$ talosctl get machineconfig v1alpha1 -o jsonpath='{.spec}' > example/web-01.yaml
```

`talosctl edit machineconfig` and `talosctl patch machineconfig` change
the configuration that the machine has, so they keep what ump wrote.

## Upgrades

Upgrades are `talosctl`'s, not ump's. `ump server reinstall` erases the
system disk and the cluster's database with it.

The image's name begins with the **platform** that the server was
installed for: `metal-installer` for dedicated servers and other
machines, `hcloud-installer` for a server at Hetzner Cloud.

```console
$ talosctl upgrade --image factory.talos.dev/metal-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba:v1.14.8
$ talosctl upgrade --image factory.talos.dev/hcloud-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba:v1.14.8
```

Run the one that fits. With the image for `metal` a server at Hetzner
Cloud no longer asks Hetzner's metadata service, which gave it its IPv6
address. The long number is the image without extensions. Go from one minor
release to the next and leave none out. A system that does not start
goes back to the one before. Kubernetes is upgraded on its own, with
`talosctl upgrade-k8s`. See [Talos's page on
upgrades](https://docs.siderolabs.com/talos/v1.14/configure-your-talos-cluster/lifecycle-management/upgrading-talos.md).

## What is not possible

- RAID for the system disk.
- An encrypted STATE partition.
- `--keep-data`: Talos keeps data by leaving the other disks alone.
  Without the flag only its own disk is erased.
- `--unattended`: the PXE server would have to keep the machine
  configuration, with its secrets, until the machine fetches it.
