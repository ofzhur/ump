# Roadmap

## Where it stands

As of December 2026, ump does what the [README](../README.md) and the
[quickstart](quickstart.md) describe:

- **Providers:** Hetzner Robot, Hetzner Cloud and OVHcloud (dedicated
  servers, VPS, Public Cloud instances), with listing, details, rename,
  reverse DNS, power, rescue and reinstall for all of them; Linode
  (instances) the same, its rescue mode set up for SSH through the Lish
  console; Vultr (instances, bare metal) with the same except a
  provider rescue, so it is installed over SSH, after Vultr's own
  reinstall with UMP's key when SSH does not let UMP in; DigitalOcean
  (droplets) with listing, details, rename, power and an install over
  SSH, which needs SSH access to the droplet beforehand; the account
  wizard and the non-interactive form, secret references, the listing
  cache with `--diff`, `--since` and `--cached`.
- **The rescue system:** UMP's own rescue image for amd64 and arm64,
  entered by `kexec` from a running system that lets UMP in as root or
  from the provider's rescue system; `ump server rescue` and `unrescue`.
- **What is on the disks:** `ump server disks` looks at a server's disks
  from the running system or the rescue system and says whether data is
  on them, without writing; the same for other programs (`pkg/disks`)
  ([disks](cli.md#what-is-on-the-disks-ump-server-disks)). `ump server
  reinstall` says it in its question. Programs can keep what a person
  decided may be lost, and the installation compares it with the disks
  right before the first write
  ([decisions](library.md#a-decision-about-the-disks)); with one that
  keeps the data the old system alone is replaced, after it was shut
  down ([keeping the data](library.md#keeping-the-data)). `ump server
  reinstall` does not ask for such a decision yet.
- **Network boot:** machines without a provider, your own or on an
  ISP's private network, in `pxe.yaml` (`ump config pxe`), booted into
  UMP's rescue system over the network by `ump pxe serve`, the PXE
  server of their site, behind the site's DHCP server (chain mode, BIOS
  and UEFI on amd64, UEFI on arm64), with an optional read-only TFTP
  server for the iPXE binaries; `ump server rescue` and `reinstall` as
  at any provider, through a site's jump host for SSH and Ansible; the
  server as a systemd service per site, disabled until enabled, from
  the deb and rpm packages or written by hand with `ump pxe unit`, and
  on a host of the fleet through the collection's role `ump_pxe`
  ([PXE serving](pxe.md)).
- **Unattended installations:** `reinstall --unattended` and
  `multiinstall --unattended` of PXE machines, and a standing `mode:
  install` armed by `ump config pxe apply` with a yes: the
  specification confirmed on your machine and handed to one boot, the
  disks it may erase pinned, seen at a boot or blank, and the
  installation recorded only once ump reached the new system with its
  reported host keys pinned (the waiting reinstall, else the next `ump
  provision`).
- **Installation:** `ump server reinstall` from profiles, with named and
  inline disk layouts (partitions, md, LVM with striping, mirroring and
  parity), users and keys, userdata scripts, nftables firewalls that also hold
  the ports containers publish, uniform interface names, the kernel
  command line, UEFI and BIOS boot; `--dry-run`; Ubuntu 26.04, 24.04
  and 22.04 and Debian 13 and 12 from UMP's base images, NixOS 25.11,
  Arch Linux and CachyOS (experimental); several servers side by side,
  from their names or a plan file, with `ump server multiinstall`;
  `ump ssh`.
- **Talos**, the system for Kubernetes, 1.15 and 1.14 on amd64 and arm64:
  its own disk image on one disk, or on [two as a
  mirror](talos.md#two-disks-as-a-mirror), the other disks left alone, with
  the machine configuration that you bring, checked before the server is
  touched and again before a disk is written ([Talos](talos.md)); the
  same through the library ([Talos](library.md#talos)). Shown in QEMU
  and on one server at Hetzner Cloud, on no dedicated server yet; the
  mirror in QEMU alone.
- **FreeBSD:** 15.1 and 14.5 from the release's distribution sets in
  the storage, with the root on ZFS (one disk, a stripe, a mirror, a
  raidz), installed in two steps through a second rescue system, the
  UMP FreeBSD rescue system, which the first step writes to the disks
  and the machine's firmware starts; the same profiles, users, keys,
  interface names and firewall rules (pf); the collection's `base`
  from ofzhur.ansible 0.8.0 on. Shown in QEMU (arm64 and emulated
  amd64, UEFI and BIOS); no real server has been installed yet
  ([FreeBSD](oses.md#freebsd)).
- **What is on the disks**, since v0.11.1: `ump server disks` says what a
  server's disks hold, from its running system or with `--rescue` from
  the UMP rescue system, and writes nothing on them; `ump server
  reinstall` says it before it asks ([what is on
  the disks](cli.md#what-is-on-the-disks-ump-server-disks)). The installer finds out what cannot
  work before it writes, and its exit status says whether it wrote. For
  programs there is `pkg/disks`: a decision about what may be erased,
  which `pkg/install` checks again right before the first write
  ([installing with a decision](library.md#installing-with-a-decision)).
- **Keeping the data:** `ump server reinstall --keep-data` (and
  `multiinstall`) replaces the old system and leaves its data: the old
  root found from its own fstab, formatted or with `--keep-root` moved
  aside, every other volume kept and mounted where it was (plain
  partitions, LVM, md, LUKS data volumes, btrfs subvolumes, ZFS pools),
  a plan with a hash shown and confirmed before anything is written;
  Ubuntu and Debian as the new system ([keeping the
  data](keep-data.md)). Since v0.12.0 programs can do the same with the
  library: a decision that names what is replaced and what stays, the
  running system shut down before the reset, and the installer's own
  plan compared with the decision before the first write ([keeping the
  data](library.md#keeping-the-data)).
- **Provisioning:** Ansible from the infrastructure repository: `ump
  server reinstall` (`--group`) puts the server into the inventory, as
  a host file in the repository or in a central storage, or with ump as
  the inventory (`ump server list -o ansible`), and `ump provision`
  (also after every reinstall) runs the repository's playbooks over the
  fleet, each play on the hosts its `hosts:` names, one run at a time,
  every host logged in to as its administrator; the collection
  [ofzhur.ansible](https://github.com/ofzhur/ansible) brings the users
  and keys, and its fact cache `ofzhur.ansible.facts` keeps the facts
  in a central storage ([provisioning](provisioning.md)).
- **Configuration objects:** `ump config os`, `disk-layout`,
  `firewall`, `network`, `user` and `userdata` with list, get, create,
  edit and delete each, and `key`; the published defaults downloaded on
  first use.
- **Private networks:** every server ump installs gets an address in
  each of its private networks (`default`, `10.0.0.0/24`, or several),
  the lowest free one or one given by hand, kept across reinstalls,
  never another server's and free again once the server is gone from
  its provider, in the state and the inventory
  (`ump_private_networks`) ([private networks](networks.md)); the
  collection's role `wireguard` connects them, a mesh per network with
  isolation by group ([mesh roles](networks.md#mesh-roles)).
- **Distribution:** `get.sh` and the binaries for Linux, macOS and
  Windows on the storage, deb and rpm packages there and with the
  GitHub releases, `make release`.
- **The Go library**, since v0.11.0: the providers as a Go library for
  other programs (`pkg/provider`), with the hardware Hetzner Cloud's server
  types and Hetzner Robot's product catalog state, the check of a rescue
  system's host key against the fingerprints Hetzner Robot reports, the
  removal of keys registered for a rescue at Hetzner Robot and Cloud,
  Hetzner Robot's reverse DNS entries read again after ten minutes, and
  the CLI's check of reverse DNS names ([provider library](library.md)).
  The profiles as a library too (`pkg/profile`): reading, checking and
  resolving them into the installer's specification, and the profiles
  a storage publishes, with an index of them on the storage
  ([published profiles](library.md#published-profiles)). And the
  installation (`pkg/install`): `ump server reinstall`'s way through the
  provider's rescue system (or from the running system), UMP's rescue
  system, the installer, the reboot and the check of the new system, as
  steps a program records with a checkpoint and resumes after a
  restart, on an SSH transport of its own without OpenSSH, every host
  key checked or pinned on the way ([the
  installation](library.md#the-installation)), and UMP's rescue system
  known by a word it was loaded with, as in the CLI ([host keys of
  rescue systems](keys.md#host-keys-of-rescue-systems)). The installer
  runs detached in UMP's rescue system (`ump-install-run`), with its log and
  its exit status kept there, so that a program that restarts
  reattaches to it instead of starting it again, and the new system's
  host keys come from the installer's record, pinned before the reboot.
  The provider's rescue system on its own, entered and left without an
  installation ([on its
  own](library.md#the-providers-rescue-system-on-its-own)), and a wipe
  of every disk from there, recorded and resumable like the
  installation's steps: what starts the old system first, then `wipefs`
  and `blkdiscard`, which is no secure erase ([wiping
  disks](library.md#wiping-disks)). An erase of chosen disks that reads
  them back, and overwrites those that still have something ([erasing
  disks](library.md#erasing-disks)). And fakes of a server and its
  provider for a program's tests
  ([installtest](library.md#testing-a-program)).

## Next

- **The installation library, the rest.** FreeBSD's two steps,
  Linode's rescue system (set up through the Lish console
  with a key file) and the providers' stock installations through the
  library ([not covered yet](library.md#not-covered-yet)).
- **PXE serving, the rest.** Power control (Wake-on-LAN, then Redfish
  and IPMI); ump's own iPXE builds where a distribution's fails; VLANs
  and bonds for the installed system; adopting machines the PXE servers
  saw without an entry.
- **Provider uplinks.** The providers' private networks (OVHcloud
  vRack, Hetzner vSwitch and Cloud Networks, Vultr, Linode and
  DigitalOcean VPCs) as uplinks of the private network, so that servers
  of one provider and location talk over it and the mesh tunnels only
  between providers or locations ([provider
  uplinks](networks.md#provider-uplinks)).
- **Servers that pull.** The collection's role that sets up
  `ansible-pull` on a timer, with a deploy key, the facts in a central
  storage (`ofzhur.ansible.facts`) and the server's own secrets, so
  that a server provisioned by ump stays configured
  ([provisioning](provisioning.md#servers-that-pull)).
- **Talos on real servers.** A dedicated server with several disks, and the
  mirror on it: whether its firmware starts from the second disk when the
  first is dead, and how long the copy to a new disk takes. A cluster of
  more than one node ([what was tried](talos.md#what-was-tried)).
- **More images.** Ubuntu, Debian, NixOS, Arch Linux, CachyOS and
  FreeBSD are there; cloud-init images may follow, with a userdata type
  of their own.
- **FreeBSD, the rest.** Real machines: every provider's firmware and
  the hardware of dedicated servers, which QEMU stands in for so far,
  and a check of a machine's network card and disk controller against
  FreeBSD's drivers before the disks are wiped. Then what the first
  version leaves out: the operator's tools, message of the day and
  prompt; `freebsd-update` at installation; the FreeBSD rescue system
  for `ump server rescue`, without a write to a disk; a way from a
  running FreeBSD into the rescue system, without which a server whose
  provider has no rescue system cannot be reinstalled by ump again;
  `--unattended` for PXE machines; `--keep-data` with a pool that is
  kept; the collection's roles `firewall` (pf) and `wireguard` on
  FreeBSD; pools beside the root pool, encryption, disks with 4096-byte
  sectors.
- **Layouts.** LUKS with remote unlock, btrfs subvolumes.
- **Keeping the data, the rest.** An encrypted root and a ZFS root;
  NixOS, Arch Linux, CachyOS and FreeBSD as the new system; LUKS volumes opened
  during the installation; unattended installations that keep the
  data; a shutdown of the running system before the kexec of the direct
  way, which today syncs and remounts read-only and stops no service;
  runs on dedicated servers: so far it ran in QEMU and on one cloud
  server ([what was tested](keep-data.md#tests)).
- **Network.** IPv6 addresses from the provider's network information
  where the rescue system cannot see them; bonds and VLANs.
- **A way into locked-out servers.** At DigitalOcean (and for servers
  added by hand) ump installs only what it can log into: DigitalOcean
  puts SSH keys on a droplet only at creation, and its rebuild and
  recovery ISO take those same keys. An automatic way in for droplets
  that let nobody in (for example through a custom image, or the
  recovery console) may come in a later release.
- **More providers.** Scaleway bare metal (rescue), clouds without a
  rescue system such as AWS and GCP (the direct way from a stock image),
  own hardware through Redfish virtual media (PXE is there), and a
  static list of SSH hosts as the universal fallback. The provider interface is in
  place; see [adding a provider type](providers.md#adding-a-provider-type).
- **Servers at the ISP.** Creating and deleting cloud instances, and
  ordering and cancelling bare-metal servers where the ISP's API allows
  it: the instances of Hetzner Cloud, DigitalOcean, Linode, Vultr and
  OVHcloud; Hetzner Robot (new servers and the server auction),
  OVHcloud's dedicated servers, Vultr bare metal and Scaleway Elastic
  Metal; AWS EC2 and GCP with their providers. It lives in the library,
  like everything else, and the command line offers it; meshi orders and
  deletes through the same functions. An order is sent once, also when a
  program stops midway. A deletion or a cancellation loses the disks, so
  it follows the same decisions about the disks as an install. Terraform
  stays a way for those who keep their servers there.
- **Configuration management.** Handing an installed machine over to the
  tool that keeps it configured (Ansible, Salt, Puppet, NixOS's own
  deployments), with the facts ump knows about it (provider, profile,
  addresses, interfaces, groups, attributes) as its inventory; Ansible
  is there ([provisioning](provisioning.md)). It becomes the third kind of
  [platform](platforms.md), next to providers and operating systems.
  [Next steps](next-steps.md) describes the repository it is meant for.
- **The skill.** Packaged operating knowledge for AI agents that run a
  fleet with ump, Terraform and Ansible, with an approval step that stays
  human. [The design outline](skill.md) is written, and a first skill
  for today's commands is in [`skills/ump/`](../skills/ump/SKILL.md);
  the tool-side pieces the outline needs (a plan with a hash, a
  separate approval command, an inventory export, `ump skill install`
  with the skill embedded in the binary) are not.

## Open questions

- **A separate approval for destructive runs.** Today a reinstall asks on
  a terminal or takes `--yes`. An agent workflow wants a plan recorded
  with a hash, approved by a human in a separate step and consumed by the
  install; whether that is a TTY-only command, a signed comment or a CI
  environment gate is open.
- **Stock images as an alternative to UMP's own.** The base image gives
  identical content everywhere; a provider's stock cloud image would be
  less work to keep current. Possibly both, with the profile choosing.
- **ZFS.** Popular on bare metal; licensing and distribution support
  differ. Possibly as an optional feature of a Debian or Ubuntu image.
- **License.** Apache License 2.0, since v0.3.0.
