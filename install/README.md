# The UMP installer

[`install.sh`](install.sh) puts an operating system on a machine's disks
from a [UMP base image](../images/base/README.md), or NixOS with
`nixos-install` (see [NixOS](../docs/oses.md#nixos)), the way a specification
says. It runs as root in the [UMP rescue
system](../images/rescue/README.md), where no disk is in use, and
refuses to run anywhere else unless told to with `--force`, because it
erases every disk of the machine it runs on. `ump server reinstall` renders the
specification from a [profile](../docs/profiles.md), fetches the
installer from the storage and runs it there with the specification on
its stdin; it can be run by hand just the same, with a specification
file or with the flags alone (which give the `lvm-linear` layout with
root and the keys of a file). With `--keep-data` it erases no disk: it
replaces the old system and leaves its data, see [Keeping the
data](#keeping-the-data). FreeBSD it does not install itself: it plans
it, and puts the rescue system on the disks that does, see
[FreeBSD](#freebsd). Talos comes as a disk image of its own, which goes
to one disk, or to two as a mirror, with the machine configuration
beside it, see [Talos](#talos).

[`survey.sh`](survey.sh) is no installer: it looks at the disks of a
server for `ump server disks` and the Go library (`pkg/disks`), and
writes nothing. It is compiled into them (`embed.go`) and goes to the
server over SSH with each look, so it is not in the storage, and
nothing is uploaded when it changes. [`erase.sh`](erase.sh) goes the same
way: it is the erase of the library
([erasing disks](../docs/library.md#erasing-disks)).

## What it does

1. **Looks at the machine:** architecture, firmware (UEFI or BIOS), the
   disks (whole devices that are not removable media, RAM or loop
   devices, and not on USB; NVMe first, so `first` in a layout is an
   NVMe disk when there is one), the network of the rescue system (the
   address, gateway and MAC that `ump server rescue` carried over on the kernel
   command line, or what is configured), unless the specification gives
   the uplink (`network.uplink`, below). The disks of the specification
   (`disks`; every disk without it) are **chosen**: they are erased. The
   others are **left alone**: nothing on them is unmounted, stopped or
   written to, swap on them stays on, and one that cannot be read (a
   dead disk) is no reason to stop. A chosen disk that cannot be read is
   refused. So is a disk that the machine has under two names, because
   two paths lead to it, and a member of a multipath device or of a RAID
   set of the firmware ([what to do then](../docs/disk-layouts.md#disks-the-installer-refuses)).
2. **Plans the layout** against the disks: every partition with its
   number and size per disk, every md array (with a number that no other
   array of the machine has, `md0` when that is free), every volume group
   and volume. It stops here, and names the layout and the part, at

   - a target that matches no disk, two parts taking the rest of one
     disk, an md or raid level with too few members, a file system
     without a mountpoint, a UEFI machine without an `efi` part, a BIOS
     machine without a `bios` part;
   - partitions, or the volumes of a group, whose sizes do not fit, with
     what the raid levels of the volumes cost, and a part that takes the
     rest when nothing is left for it;
   - a volume group, an md array or a btrfs that lies on a chosen disk
     and on one that is left alone (take both, or neither), and a new
     volume group with the name of one on a disk that is left alone.

   Where a sum cannot be exact (LVM's own space, rounding), it lets the
   layout through. Prints the plan, with the users, userdata and
   firewall: a chosen disk that no part uses is `erased, not used`, every
   other one `left alone`. `--dry-run` stops here.
3. **Fetches the manifest** of the image, and asks the servers for every
   file that the system cannot be installed without after the wipe (the
   image, or the archives its manifest names; for NixOS also UMP's
   module and its two scripts on the storage), so that a missing one
   costs no disk. A server that does not answer is a refusal after a
   few minutes. The root, whatever its size is in the layout, must be
   able to hold twice the unpacked system, where the manifest says how
   big that is. `--dry-run` has stopped by then: it checks none of this.
4. **Releases and wipes the disks:** swap on the chosen disks off,
   everything mounted from them unmounted, volume groups that lie on
   them alone deactivated. Up to here nothing was written. Then the line `==>
   writing begins`. An old Talos on these disks first loses what starts
   it, on every disk, before its configuration goes: the first MiB of
   each partition of its boot loader is zeroed. A run that is cut off
   leaves a Talos that still has its configuration, or one that does not
   start. (One without it would be open to everybody.) A disk that does
   not take these zeros ends the run, and the rest of the old Talos stays
   then, with its configuration. Then the md arrays that lie on chosen
   disks alone are wiped and stopped, and the signatures inside the old
   partitions, the partition tables and the signatures of the disks
   themselves are cleared.
5. **Builds the layout:** GPT partitions (the one that takes the rest of
   a disk last), md arrays (`mdadm --create`, metadata 1.2; what an old
   array at the same place held is wiped from the new one), file systems
   (ext4 without the `orphan_file` and `metadata_csum_seed` features,
   which the GRUB of Ubuntu 22.04 cannot read; xfs, btrfs, vfat, swap),
   physical volumes, volume groups and
   logical volumes (striped, mirrored, raid5, raid6, raid10 or linear;
   striping over a single physical volume becomes linear). Mirrored and
   parity volumes synchronise in the background after the first boot.
   `/boot` stays a plain partition on purpose: the boot loader never has
   to read LVM or md.
6. **Mounts** root, then the other mountpoints by depth, and **unpacks
   the image** straight from the download into them, checking the
   archive's SHA-256 against the manifest. The manifest's `family` decides
   what follows: steps 7 to 11 are for an image (Ubuntu); for `nixos` the
   installer writes the profile, what it found on the machine and the
   firewall ruleset next to UMP's NixOS module ([`nixos/ump.nix`](nixos/ump.nix)),
   with the userdata as NixOS modules, and runs `nixos-install` from the
   manifest's channel instead (see [NixOS](../docs/oses.md#how-the-installation-runs));
   for `freebsd` the installer builds no layout and unpacks nothing: the
   steps from 5 on are another system's ([FreeBSD](#freebsd)). For
   `talos` only the first three steps are like these ([Talos](#talos)).
7. **Configures the machine:** hostname, `/etc/fstab` by UUID (swap
   included), a netplan file with every wired interface matched by MAC
   and, unless the profile says `network: {rename: false}`, renamed
   uniformly (`ext01`, ... for the uplink and the interfaces with a
   public address, `int01`, ... for the rest), the uplink with the
   static address and on-link gateway, or DHCP when nothing is known,
   or as `network.uplink` says, the others up without an address,
   IPv6 only when the profile keeps it, resolvers 1.1.1.1 and 8.8.8.8
   unless `network.uplink` names others or those of the lease,
   the kernel command line (`mitigations=off ipv6.disable=1` unless the
   profile keeps them, the profile's extra, and `kho=off`: the kernel's
   kexec handover would reserve up to half the memory of a small machine
   for live updates, and stop ump from re-entering its rescue system),
   time zone, a fresh machine id and SSH host keys.
8. **Users:** every user is created with its shell, groups (created
   when missing) and keys, and `sudo: true` makes it a member of `sudo`
   with a `NOPASSWD` drop-in, since no passwords are set. Root logs in
   over SSH only when the profile lists it (`PermitRootLogin
   prohibit-password` in `/etc/ssh/sshd_config.d/10-ump-root.conf`);
   otherwise the image's `PermitRootLogin no` stands, and the
   administrator (the first sudo user, `ump` in the default profile) is
   the way in, for ump as well.
9. **Userdata:** `nftables` is installed from the Ubuntu archive when
   the firewall needs it and the image lacks it; then every entry of
   the profile's `userdata` is written to `/etc/ump/userdata/NN-NAME.sh`
   in the new system and run there in order, as root in a chroot, with
   the rescue system's resolver and no service started (`policy-rc.d`).
   The output goes to `/var/log/ump-userdata.log` of the new system; a
   failing script stops the installation with its output shown.
10. **Firewall:** with `policy: drop`, `/etc/nftables.conf` is written
    and `nftables.service` enabled: input drop, with the loopback
    interface, established and related connections and the allowed
    entries accepted; output accept; forward accept, except that a new
    connection coming in on an external interface (`ext*`) is held to
    the same allowed entries, matched on the port it was addressed to
    (`ct original proto-dst`, since the port a container publishes is
    rewritten by DNAT before the forward hook). So containers and
    virtual machines reach out freely, and a port Docker publishes with
    `-p` is reachable from outside only when the profile allows it,
    whatever rules the container engine adds (their chains and UMP's
    are evaluated both; a drop in either is final).
11. **Installs the boot loader:** GRUB on the EFI removable path
    (`EFI/BOOT/BOOT*.EFI`), which every firmware tries without a boot
    entry, and without writing one, so the firmware's boot order stays as
    the provider set it, with its network boot (which is how rescue
    systems get in) ahead of the disk; on amd64 also the BIOS loader into
    the BIOS boot partition of every disk that has one, so the disk boots
    either way. With md arrays or raid volumes, `mdadm.conf` is written
    and the initramfs rebuilt first. Then `update-grub`.
12. Writes `/etc/ump/install` (what was installed, when, on which disks,
    which profile and layout, the administrator, the interfaces with
    their MAC addresses, the private networks and addresses the
    specification gives, `private=` (`default:10.0.0.1,db:10.0.1.1`)
    and, of the first network, `private_network=` and
    `private_address=`, which no interface carries yet; with
    `network.uplink` also `network=` and `network6=`, how the uplink
    gets its addresses, and `dns=`, its resolvers or `dhcp`) and
    `/etc/ump/spec.json` (the specification); with `--record DIR` it
    copies `/etc/ump/install` and the new system's SSH host keys (the
    public ones; on NixOS made now rather than at the first boot) into
    DIR, for whoever runs it unattended (the [rescue system's
    installation runner](../images/rescue/README.md#booting-over-the-network))
    to report. Then it unmounts everything and
    reports; `ump server reinstall` then reboots the machine and waits for the
    new system.

## Usage

```
install.sh --spec FILE [--record DIR] [--checked] [--dry-run] [--force]
install.sh --spec FILE --keep-data [--root DEVICE] [--keep-root] [--format MOUNTPOINT]...
           (--dry-run | --plan FILE | --confirm HASH) [--record DIR]
install.sh --storage URL --hostname NAME [--os ubuntu-26.04] [--disks /dev/sda,/dev/sdb]
           [--keys FILE] [--ipv6] [--mitigations] [--timezone ZONE] [--record DIR] [--dry-run] [--force]
```

The specification is JSON with the fields of a resolved profile (`os`,
`hostname`, `timezone`, `storage`, `kernel`, `layout` with its parts,
`disks`, `users` with key lines, `userdata` with scripts, `firewall`,
`network` with `rename` and, where the server has them,
`private_networks`: its addresses in its [private
networks](../docs/networks.md), in order, each as `network`, `cidr` and
`address`, and `private`, the first, which a specification of ump
v0.5.0 has alone, and `uplink` where the provider knows the machine's
network, below);
`ump server reinstall` writes it, and `/etc/ump/spec.json` of an installed system
is one to start from. Without `--spec`, the flags give the `lvm-linear`
layout with root alone (which then logs in over SSH, since it is the
only user): `--storage` is the base URL that serves
`os/<os>/<arch>/manifest.json` and `rootfs.tar.zst` (see [the storage
layout](../images/rescue/README.md#your-own-storage)), `--keys` defaults
to `/root/.ssh/authorized_keys`, which is where `ump server rescue` put UMP's
key and yours. By hand, from the rescue system:

```console
# curl -fsSL https://ump.zhurko.de/dl/install/install.sh -o /tmp/install.sh
# bash /tmp/install.sh --storage https://ump.zhurko.de/dl --hostname web-01 --dry-run
# bash /tmp/install.sh --storage https://ump.zhurko.de/dl --hostname web-01 && systemctl reboot
```

The exit status says what became of the disks, in the same way for a
layout, with `--keep-data`, for FreeBSD and for Talos:

| Status | What it means |
|---|---|
| 0 | done: the machine is ready to reboot |
| 2 | nothing was written to the disks: a refusal, or anything that failed before the first write (a wrong option, not the rescue system, a missing tool, a layout that does not fit, an image that cannot be fetched). The last line on stderr is `install.sh: nothing was written to the disks`, whatever ended the run |
| 1 | writing had begun, and the installation failed: the disks may be half-written |

The reason is on stderr either way. The line `==> writing begins` on
stdout comes right before the first write. A failed installation leaves
the machine in the rescue system, with whatever was mounted unmounted
again. An installer from before this one could end with 2 after it wrote:
whoever reads the status of one that may be older (below) takes a 2
after the line `==> wiping the disks` for a failure.

### Checked disks

A program that looked at the disks of the machine before passes
`--checked`, and says in the specification which disks it saw. The
installer then writes to those disks alone, and only while they are the
ones that were seen. Three fields belong to it:

```json
{"disks": ["/dev/nvme0n1"],
 "erase": ["/dev/sda"],
 "expect": {"boot_id": "6b1c0a3e-5d0c-4b7e-9d53-2a8f0f1f6c11",
            "disks": [{"path": "/dev/nvme0n1", "size": 512110190592, "serial": "S4GENA0M100001"},
                      {"path": "/dev/sda", "size": 4000787030016, "serial": "V1G0AAAA", "wwid": "naa.5000cca0000000c1"}]},
 "table_guids": {"/dev/nvme0n1": "0f9c1d52-3a57-4c0e-8a0b-7d3f6f0c2b91"}}
```

| Field | What it means |
|---|---|
| `expect` | the id of the boot in which the disks were looked at (`/proc/sys/kernel/random/boot_id`: the kernel may give the disks other names in the next one), and what each disk of `disks` and `erase` is: its size in bytes, and its serial number and WWID where it has them |
| `erase` | disks that are wiped and not used: no part of the layout goes there |
| `table_guids` | the GUID that the new partition table of a disk gets, so that a later look knows the disk again |

The installer compares when it makes the plan, and again right before
`==> writing begins`. Where something is different, it ends with status
2, and says what: `the machine is not the one that was checked: /dev/sda
has the serial number v1g0bbbb now, not v1g0aaaa`. The disks are whole
paths (`/dev/sda`), all of them are named, and `expect` has each of them.
Without `--checked` a specification with one of the three fields is
refused, and so is `--checked` with `--keep-data`. An installer that does
not know `--checked` refuses the argument, with status 2 as well. The
specification that the new system keeps (`/etc/ump/spec.json`) is without
the three fields.

`ump server reinstall` does not use it yet. ump's library does, where a
program installs with a [decision about the
disks](../docs/library.md#installing-with-a-decision).

### What an installer can do

[`capabilities.json`](capabilities.json) lies beside `install.sh` on the
storage and says what that installer can do, for a program that has to
know before it runs it:

```json
{"format": 1, "features": ["exact-disks", "writing-begins", "checked", "keep-plan", "talos", "talos-mirror"]}
```

| Feature | What it means |
|---|---|
| `exact-disks` | a target that is a whole device path (`/dev/sda`) is compared as text and means that disk alone, not `/dev/sdaa` too; and only the chosen disks are touched |
| `writing-begins` | the line `==> writing begins` comes right before the first write, and the exit status is 2 before it and 1 after it, whatever failed |
| `checked` | it knows `--checked` with `expect`, `erase` and `table_guids` ([checked disks](#checked-disks)) |
| `keep-plan` | it knows `--keep-data` with `--plan` and `--confirm`, and its plans are of version 1 ([keeping the data](#keeping-the-data)) |
| `talos` | it installs Talos, and knows the part `talos` of the specification as it is described [below](#the-part-talos) |
| `talos-mirror` | it knows `mirror` in that part, and puts Talos on [two disks as a mirror](#talos-on-two-disks) |

The header of `install.sh` names the same words (`# Features:`). A
storage without the file has an older installer, which promises none of
this. A program that installs with a decision about the disks needs the
first three, and one that [keeps the
data](../docs/library.md#keeping-the-data) needs `keep-plan` as well:
publish `install.sh` and `capabilities.json` of this version on
your storage first (`images/upload.sh scripts`). The file goes up after
`install.sh`, so it never promises what the script beside it cannot do
yet.

[`images/test-install-guards.sh`](../images/test-install-guards.sh)
(`make install-guards-test`, part of `make check`) checks what a layout
installation does to which disk without a machine: the plan, the
refusal or the commands that would write, for the disks of
[`images/testdata/install-guards`](../images/testdata/install-guards),
the status of every end before and after the first write, the files it
asks for before it, what `--checked` refuses, and the plans of the
published layouts.
[`images/test-disks.sh`](../images/test-disks.sh) (`make disks-test`)
runs the installer in the rescue system in QEMU, on new disk files: an
array named `md0` that is kept, a disk with two paths, LVM on RAID
installed over itself, a file system without a mountpoint, an image the
storage does not have, a volume group on a used and an unused disk, a
copy of a used disk, a dead disk. Five cases install with a decision
about the disks, which ump's library makes and checks there (they need
Go): beside a volume group on the other disks, with the names of two
disks swapped after the decision, with a volume that was added after
it, which is refused, and twice with the data kept: the library shuts a
Debian 13 on a mirror down, which has its `/var` on a volume of its own
and PostgreSQL's folder on a volume group on two more disks, and the
new system has the same files at the same place, once with the old
root formatted and once with `--keep-root`. Each disk that is left
alone, and every disk after a refusal, must be byte for byte what it
was.

## Keeping the data

`--keep-data` (or `keep_data` in the specification) is a second way to
install: the old system is replaced, its data stays. No disk is wiped,
no partition table, array or volume group is touched, and the layout of
the specification is not applied. `ump server reinstall --keep-data`
runs it twice, for the plan and for the installation, and asks in
between ([keeping the data](../docs/keep-data.md)). The steps 2, 4 and
5 above do not run; what runs instead:

1. **Finds the old system**, reading only: arrays are assembled
   read-only and volume groups activated, every ext4, xfs and btrfs file
   system (on btrfs every subvolume) is mounted read-only without its
   journal and looked at, its device read-only meanwhile, so that a file
   system a reset left unclean is read as the disk has it and nothing
   its driver would note reaches the disk (the plan says when the old
   root is such). An old system is one that holds `/etc/fstab`
   and `/etc/os-release` and whose fstab mounts that very file system
   (and subvolume) at `/`: a copy of a root on a data volume, or a
   snapshot, names another root and is none. Exactly one is the root;
   with several, or none, `--root DEVICE` says which (a device, a
   volume's path, `UUID=...`, `DEVICE:SUBVOLUME` on btrfs). LUKS
   containers are not opened, ZFS pools not imported, and USB and
   removable disks not searched. What a journal alone holds is not
   seen: an xfs root that was not unmounted cleanly shows no `/etc`
   without its log, and the refusal then names the file system and says
   how its log is replayed (mounted once in the rescue system: a write
   that is the operator's to make). A file system that cannot be looked
   at is named too.
2. **Reads its `/etc/fstab`**, `/etc/crypttab`, `/etc/mdadm/mdadm.conf`
   and `/etc/hostid`, finds the device of every entry (`UUID=`,
   `LABEL=`, `PARTUUID=`, `PARTLABEL=`, `/dev/disk/by-...`,
   `/dev/mapper/...`, `/dev/VG/LV`, kernel names, an array by the name
   the old `mdadm.conf` gave it) and decides:

   | Entry of the old fstab | What becomes of it |
   |---|---|
   | `/` | formatted, with the file system the layout of the specification gives `/` (ext4, xfs or btrfs; else ext4). In a btrfs subvolume: the subvolume is deleted, with those inside it, and made anew; the rest of the file system stays. With `--keep-root` the root is not formatted: the old system moves into `/old-root-DATE` on the same file system (a subvolume is renamed `NAME-old-DATE`), whence it cannot be started again, and the new one is unpacked beside it |
   | `/boot` | formatted (ext4, its label kept), the new `/boot`; an EFI system partition mounted there is the ESP. One smaller than 300 MB is left as it is, unused, and `/boot` is on the root, where GRUB reads that (a partition, a linear volume or an md array, with an ext4 file system); else refused |
   | `/boot/efi`, `/efi` | the ESP: not formatted, mounted at `/boot/efi`, the new boot loader added; a boot loader of the old system on it (a directory under `EFI` with a file that names the old root or `/boot`) is renamed `...-old-DATE`, so that the firmware's entry for it leads nowhere. Not in the fstab: the ESP is found by its partition type. Under BIOS it stays an entry like any other |
   | `/usr` (and `/bin`, `/sbin`, `/lib*`, `/etc/...`) | left as it is, not mounted by the new system; a bind mount or network file system there likewise |
   | `/var`, `/var/lib`, `/var/cache` | kept, mounted at `/var.old` (`/var/lib.old`, ...): the new system's own is on the root; a bind mount or network file system there likewise. `--format /var` formats it and makes it the new `/var` |
   | swap | used as it is; a swap file went with the root |
   | anything else on a device: data volumes, `/home`, `/srv/...` | kept: the same line in the new fstab, the mountpoint made. `--format MOUNTPOINT` formats a local one (ext4, xfs, btrfs, vfat: the type it had, ext4 for ext2 and ext3, its label kept, no `subvol=` in its new line) and mounts it there again. With `nofail`: a file system the new system may not mount (reiserfs, whatever is not ext2/3/4, xfs, btrfs, vfat, exfat, f2fs, iso9660, udf, squashfs), and one on a USB or removable disk |
   | without a device: network file systems, tmpfs and the kernel's own | kept as they are. A bind mount whose source went with the old root or a formatted volume gets an empty directory there; one whose source is on a volume that is set aside names it under its new place. A loop mount of a file, or an overlay over directories, that went with the root is dropped. A ZFS dataset, and a type the installer does not know, get `nofail` |
   | an entry whose device is not there, or holds another file system than the fstab says | dropped, with a warning |

   **A device named as the old kernel named it** (`/dev/sdb1`,
   `/dev/nvme0n1p3`, `/dev/md0` without an entry in the old
   `mdadm.conf`, `/dev/dm-3`) may be another device here. Such an entry
   is never formatted unproven: `/boot` is the old one when it holds a
   `vmlinuz-VERSION` for a `VERSION` the old root has modules of, else
   the plan is refused; `--format` of such an entry is refused; an ESP
   must be one by its partition type. A kept one is named by its UUID
   in the new fstab and has a warning that says what the name is here
   (file system, label, size). When the root's own kernel name does not
   lead to the root (`--root` named it), the names are known to be
   another machine's: every other entry named so is dropped, a `/boot`
   among them refuses the plan. The remedy the refusals name: `UUID=`
   or `LABEL=` in the old `/etc/fstab`.

   **crypttab**: an entry whose device is there is carried over (one
   named as the kernel named it by its UUID, or its `PARTUUID`). Not
   those that systemd makes anew at every boot (`swap`, `tmp`, a key
   from `/dev/urandom`) when the device holds a file system now, is on
   a USB disk, or can only be named as the kernel names it: they are
   dropped with a warning, and the fstab entries on them too. The
   documented setup with a small file system in front (`offset=`, named
   by its `LABEL=` or `UUID=`) is kept. Those that are kept have a
   section of their own in the plan, MADE ANEW AT EVERY BOOT, with
   their options. An entry that is no LUKS container (and not `plain`)
   is dropped.

   Devices the old fstab does not name (other volume groups, unmounted
   volumes, ZFS and LUKS members, other disks) are not touched and
   listed as such.
3. **Prints the plan** (FORMAT with sizes and labels, KEEP, MADE ANEW
   AT EVERY BOOT, ASIDE, UNUSED, UNTOUCHED, LOST: what the old root
   holds beyond the system itself, with sizes; WARNINGS) and its hash.
   `--dry-run` stops here; `--plan FILE` also writes the plan as JSON
   (its last line then: `==> the plan is made: stopping here, no disk
   was touched; --confirm with its hash installs it`).
   A machine it will not do is refused here, with status 2, the reason
   and what to do about it: no old system or several, an encrypted root
   (LUKS data volumes are kept), a ZFS root, a root on a USB or
   removable disk, a read-only root, `/boot` or ESP, a btrfs root it
   cannot read with certainty (the default subvolume unnamed in the
   fstab, the top of a file system other entries mount subvolumes of,
   `/boot` in a subvolume of it, several devices), a btrfs root at the
   top that holds subvolumes other than the system's own
   (`var/lib/machines`, `var/lib/portables`, the layers of Docker and
   Podman: those go with it and are named in WARNINGS; any other is
   data, and `--keep-root` keeps the file system), a root too small
   (twice the image; `lvextend -r` in the rescue system) or, with
   `--keep-root`, too full or with an immutable entry at its top, a
   `/boot` mounted twice, elsewhere too or encrypted, no ESP on a UEFI
   machine or one that is no plain partition, under BIOS a GPT without
   a BIOS boot partition or an MBR disk whose first partition starts
   before sector 2048 (GRUB has no room; the disks that only carry an
   old GRUB are left alone with a warning instead), `--format` of the
   file system the root, `/boot` or the ESP is on, of a volume mounted
   twice, read-only, on a USB disk or named as the kernel named it,
   disks in use, an fstab or crypttab field that names several devices,
   NixOS and Arch Linux as the new system. When unsure, it refuses.
4. **Writes only with `--confirm HASH`**, the hash of the plan that was
   shown: the installer finds everything again, and when the plan it
   makes now has another hash (a disk changed, another option, another
   image on the storage: its version and checksum are in the plan), it
   refuses. `format()` makes anew only a device the confirmed plan
   names, once, and only while it holds the UUID the plan saw; the
   functions that wipe and partition end at once in this mode; a plan
   that would format what the root or the ESP is on is refused once
   more before the first write. Arrays the installer assembled
   read-only are made writable when it writes to them: those under the
   root, `/boot`, the ESP, a formatted volume and a kept `/home`.

   Before the first step that destroys, what a second attempt needs of
   the old system is saved at the top of the root's file system, in
   `/.ump-keep-data`: its fstab (devices named as the kernel named
   them, and those that are formatted, by their UUIDs), crypttab with
   its key files (mode 700, the root's alone), `mdadm.conf`, the host
   ID, the plan that was confirmed, a state (how far the installation
   came) and checksums; written under another name, synced, then
   renamed. Where the root itself is formatted, these are in the rescue
   system's memory (`/run/ump-keep-data`) until the new file system has
   them, and an installation that fails in between is picked up from
   there by the next run in the same rescue system. Every other mkfs is
   written down first, with the UUID the new file system gets
   (`formats`), so that the saved fstab's entry is found again whether
   the mkfs ran or not.
5. **Installs** as above (steps 6 to 12), with these differences: the
   new `/etc/fstab` is the root, `/boot`, the ESP, swap, then the kept
   entries in their old order with their old options (a device named as
   the kernel did, `/dev/sdb1`, by its UUID); `/etc/crypttab` is the
   old one's entries that are carried over, with the key files that
   were on the old root copied over (path, owner and mode kept), and
   `nofail` in crypttab and fstab for a volume that cannot be opened
   unattended (a passphrase, a key elsewhere, a key file that does not
   open it); `cryptsetup` is installed for them,
   `thin-provisioning-tools`, `nfs-common` and `cifs-utils` where kept
   volumes need them, on Ubuntu `zfsutils-linux` when ZFS members are
   there (with the old `/etc/hostid` and pool cache, so that the pools
   import at boot; elsewhere they are left for the operator);
   `mdadm.conf` names the arrays that are there, each by its UUID and
   under the name the old `mdadm.conf` gave it, and the initramfs is
   rebuilt; a kept `/home` (or `/root`) is mounted for the users'
   section, so that the profile's users and keys are on it: a home
   directory that is there goes to the user of its name, who gets the
   ID it belongs to when that is free (its files change owner
   otherwise), the old `authorized_keys` saved beside the new; a user
   without one gets an ID that no other home directory there belongs
   to. A `/home` or `/root` the installer cannot mount (encrypted, of
   the network, a ZFS dataset or pool, a file system it does not know)
   would cover the home directories it makes on the root: the users'
   keys are then also in `/etc/ssh/authorized_keys/NAME`, which sshd
   reads besides (`sshd_config.d/20-ump-keep-data.conf`), and the plan
   says so. The new system's `findmnt --verify` reads the new fstab,
   and what it finds wrong is a warning. Under BIOS GRUB goes onto
   every disk under `/boot`, and is tried on every other disk that
   carries GRUB's boot code and has room for it (not USB or removable
   ones), where a failure is a warning. `/etc/ump/install` gets
   `keep_data=`, `keep_root=`, `keep_plan=` (the hash), `old_system=`,
   `formatted=`, `kept=` and `aside=` (`DEVICE:MOUNTPOINT` each), and
   the plan is `/etc/ump/keep-data.json` (with `--record DIR` also
   `DIR/keep-data.json`). `/.ump-keep-data` is removed.

The exit status is the one of every installation
([usage](#usage)): 0 done; 2 nothing was written; 1 writing had begun.
After a 1 the old root is gone or moved, and the volumes the plan keeps
hold their data. (The line `==> keep-data: writing begins` comes beside
`==> writing begins`.) A
second run then plans from what the first saved (`resumed` in the
plan): the old fstab, with `/boot` and the other formatted volumes
found by the UUIDs written down. With `--keep-root` a move that failed
half-way is carried on into the same `/old-root-DATE`; when the old
system was aside already, what the failed attempt unpacked goes into
`/failed-install-DATE` (a subvolume: `NAME-failed-DATE`), which can be
removed. A second plan that keeps less than the first did says so
(`shrunk`, with a warning that names what is missing), and one whose
saved files are damaged is refused: `--root DEVICE` then installs onto
the root without the old system's other volumes (`root.known` is
false).

In the specification:

```json
"keep_data": {"root": "/dev/vg0/root", "keep_root": false, "format": ["/var"], "confirm": "HASH"}
```

all four optional (`"keep_data": {}` is `--keep-data` alone); the flags
add to it. `disks` must be empty. The plan as JSON (`--plan FILE`,
`/etc/ump/keep-data.json`):

| Key | What |
|---|---|
| `version`, `os`, `image`, `firmware`, `arch`, `options` | 1; the system to install; its image as the manifest names it (`version`, `sha256` of the root file system's archive); `uefi` or `bios`; the options as given (`root`, `keep_root`, `format`) |
| `resumed`, `shrunk` | `true` (absent otherwise): a second attempt after an interrupted one, planned from what that saved; and one that keeps less than the plan the first was confirmed with |
| `old` | the old system: `system` (its `PRETTY_NAME`), `hostname`, `fstab_sha256` |
| `root` | `device`, `subvolume`, `filesystem` (the new one), `was`, `uuid`, `size_mb`, `by` (`detection` or `option`), `known` (`false`, absent otherwise: `--root` names a device with no old system on it), `free_mb` where the file system stays |
| `candidates` | every old system found: `device`, `subvolume`, `system`, `hostname`, `consistent` (its fstab mounts it at `/`), `resume`, `ram` (`true`: read from the rescue system's memory) |
| `boot` | `esp`, `boot` (a separate `/boot`), `bios_disks`, `bios_optional` (those of them that only carry GRUB now), `disk`, `disks` |
| `format` | what is made anew: `device`, `filesystem`, `mountpoint`, `how` (`mkfs`, or `subvolume` with `subvolume`), `was`, `uuid`, `label` (what it has now), `size_mb` |
| `keep` | `device` (null for an entry without one, then `spec`), `filesystem`, `mountpoint`, `uuid`, `note` |
| `volatile` | crypttab's volumes that are made anew at every boot: `device`, `filesystem`, `mountpoint`, `name`, `source`, `options`, `how` (`swap`, `tmp`, `a random key`) |
| `aside` | `device`, `filesystem`, `from`, `mountpoint` (with `DATE` for the time of the installation), `uuid`, `how` (`mounted`, `moved`, `renamed`) |
| `unused`, `untouched` | `device` (or `spec`), `filesystem`, `mountpoint`, `uuid`, `note`; `device`, `filesystem`, `label`, `size_mb`, `note` |
| `dropped`, `lost` | `spec`, `mountpoint`, `reason`; `path`, `mb` |
| `crypttab` | the new crypttab: `name`, `device`, `source`, `keyfile`, `options` |
| `packages`, `warnings` | package names; sentences |
| `entries` | the old fstab, entry by entry, with `device` and `action` (`root`, `boot`, `esp`, `swap`, `keep`, `text`, `aside`, `format`, `unused`, `drop`) |
| `hash` | sha256 of the plan without `hash`, as `jq -cS` prints it |

The plan and what the installer prints have no secret of the old tables:
of a source that is no device what stands before its last `@` is replaced
by `…` (`https://…@files.example.net/dav`), and so are the options of the
fstab and the crypttab that the installer does not know to be harmless,
and a key in the crypttab that is no path. The new fstab and crypttab have
all of it.

A refusal with `--plan FILE` writes `{"version": 1, "refused": "why"}`,
with `candidates` when `--root` would decide.

[`images/test-keep-plan.sh`](../images/test-keep-plan.sh) (`make
keep-plan-test`, part of `make check`) makes the plan, the fstab and
the crypttab for the machines of
[`images/testdata/keep-data`](../images/testdata/keep-data) (`lsblk`'s
output, the old root's files) without a machine and compares, and
checks the guards: `format()` with devices in and out of the plan, the
whole-disk functions in keep mode, what `kd_write` runs for a plan,
command by command, in a directory that stands for the root's file
system (fresh, and after an interrupted attempt), and where the script
has its commands that erase, delete, move and overwrite. There every
function that looks at a disk is replaced by a reader of the case;
[`images/test-keep-loop.sh`](../images/test-keep-loop.sh) (`make
keep-loop-test`: as root on Linux, else in a privileged container)
runs them, and `kd_write`, on file systems in loop devices: looks at
ext4, xfs and btrfs that were not unmounted cleanly leave them byte for
byte, and installations made to fail while the root is formatted,
during the move aside of `--keep-root` and between the deletion of a
btrfs root subvolume and the new one are picked up by the next plan.
[`images/test-keep-data.sh`](../images/test-keep-data.sh) (`make
keep-data-test`) runs that test in the rescue system and reinstalls
machines in QEMU: an old system with LVM, a separate `/var`, a `/home`
volume and a plain partition, switched off without a shutdown, then
`--keep-root` and `--format`, a ZFS pool on Ubuntu, a root on md RAID1
with arrays that nothing assembled, `/home` on a LUKS volume and an
encrypted swap over a file system, btrfs subvolumes with the root's the
default one, a second attempt with `--format /var` after a failed one,
and the refusals; around every run the kept devices are read whole and
must not differ by a byte, around every plan and refusal the whole
disks. `FIRMWARE=bios` (amd64) runs the first machine, `--keep-root`
and a machine with an MBR partition table started by BIOS.

Not in this version: an encrypted or ZFS root, NixOS, Arch Linux and
CachyOS as the new system, a second ESP (the one found gets the boot
loader; the others stay as they are, and the plan says so), opening
LUKS volumes during the installation (a kept `/home` inside one does
not get the profile's users: their keys are outside it), replaying the
log of a file system that was not unmounted cleanly.

## FreeBSD

FreeBSD is installed with FreeBSD's own tools, in a rescue system of
its own: the UMP FreeBSD rescue system, which runs from memory, and its
installer (`install/freebsd/install.sh` on the storage). Nothing jumps
from Linux into a FreeBSD kernel, so that system is started by the
firmware, from a disk, and `install.sh` is what puts it there. For a
specification whose layout has a `zfs` part (a [ZFS
layout](../docs/disk-layouts.md#zfs-freebsds-layouts): FreeBSD's root is
a pool) it runs the steps 1 to 4 above as for every system, and then
stages the installation instead of making it:

1. **Plans** the layout against the disks, in the Linux rescue system's
   names, as for every system: the partitions per disk, the pool with
   its name (the zfs part's `name`, `zroot` without one), the way its
   disks are joined (the part's `raid`: none or 0 a stripe, 1 a mirror,
   5 raidz, 6 raidz2) and the disks under it, the disks that get the
   boot image. Refused here, before anything is fetched: a layout that
   breaks the rules of a ZFS layout (a second pool, a pool that is not
   the root or has a name ZFS does not take, a raid level a pool has
   not, an md or lvm part or a file system beside it), a pool with too
   few disks (a mirror needs 2, raidz 3, raidz2 4), a UEFI machine
   without an `efi` part or a BIOS machine without a `bios` part, a
   first disk with 4096-byte logical sectors (the boot image's
   partition table is laid out for 512), a rescue system without keys
   for root, which nobody could log in to afterwards, and `--record`:
   the record is made where the installation ends, by the installer
   for FreeBSD. And what that
   installer would refuse, when the disks are wiped already: two parts
   of a kind on a disk, an `efi` part under 33 MiB, parts that do not
   fit their disk, and a disk left alone (`--disks`) that holds a
   member of a pool with the new pool's name (FreeBSD takes its root
   pool by name, and started the old one) or a partition with a GPT
   label the installation makes (`boot0`, `efi0`, `swap0`, `zfs0`,
   ...). In the plan a `bios` part is 512K whatever the layout
   says (FreeBSD's `freebsd-boot` partition), a share of a disk (`20%`)
   is worked out, and the kernel command line gives way to the loader
   tunables the profile's kernel section means on FreeBSD. `--dry-run`
   stops here.
2. **Shows the boot log of an earlier attempt:** a FreeBSD rescue
   system that was started leaves `ump/boot.log` on its boot partition
   (interfaces, routes, the network and storage devices with their
   drivers, the kernel's messages), whether it reached the network or
   not. Found on a disk, it is printed under `==> a FreeBSD rescue
   system was here and left its boot log (DEVICE):`, also by a dry run
   and for whatever system is installed next, so the second attempt
   says why the first did not answer; a boot partition without a log
   says that too (the firmware did not start the disk, or the kernel
   did not come as far as its rc scripts). The partition is mounted
   read-only for it.
3. **Fetches the manifests:** the system's (`family` `freebsd`, with the
   checksums of `base.txz`, `kernel.txz` and `packages.tar`, and
   `rescue`, the name of the rescue image it is installed from) and
   that image's, `rescue/NAME/ARCH/manifest.json` of the same storage
   (`system` `freebsd`, `boot-config` among its `features`, the
   checksum of `disk.img.zst`, `memory_mb`, `disk_mb`). Refused here: a
   layout without a zfs part for FreeBSD, a ZFS layout for another
   system, a storage without that rescue image, a machine with less
   memory than `memory_mb` (the rescue system and the installation run
   from memory), a pool that would not hold twice the system.
4. **Releases and wipes the disks**, as for every system: from here on
   the old system is gone.
5. **Writes the boot image** `disk.img.zst` to the start of every disk
   of the plan that can carry it (512-byte logical sectors and at least
   4 GiB, and the first disk; not a disk the plan puts no partition
   on), straight from the download, its SHA-256 compared with the
   manifest's; moves the image's backup partition table to the end of
   the disk and gives disk and partitions GUIDs of their own (`sgdisk
   -e -G`). Whichever of those disks the firmware tries, it finds the
   FreeBSD rescue system.
6. **Writes the boot config** into the directory `ump` of the image's
   FAT partition (GPT label `umpboot`) on each of them:

   | File | What |
   |---|---|
   | `cmdline` | one line of the words [the rescue images take at boot](../images/rescue/README.md#configuration-at-boot): `ump.hostname=` (the rescue system's own), `ump.mac=`, `ump.ip=ADDRESS/PREFIX,GATEWAY` and `ump.ip6=` (the uplink as this rescue system has it: the FreeBSD one answers where this one did, whatever the specification gives the new system), `ump.dns=` (the resolvers it was started with; those of a lease by their addresses), `ump.boot-mac=` (a network boot's), `ump.time=` (the clock, in seconds since 1970) |
   | `authorized_keys` | root's keys here, without comments: what opens this rescue system opens that one |
   | `plan.json` | the plan, below |

   No secret is among them: the specification goes to the installer
   for FreeBSD over SSH, as it came here.
7. Ends with `==> staged: the UMP FreeBSD rescue system is on the
   disks, with its boot config; a reboot starts it, and the installation
   goes on there`, where an installation ends with `==> installed:`.
   The caller reboots the machine, waits for the FreeBSD rescue system
   and runs its installer there with the same specification.

The exit status is the one of every installation
([usage](#usage)): 0 done, which is staged here; 2 nothing was written;
1 writing had begun. After a 1 (a download that broke, a checksum that
does not match) the disks are wiped, and the same command again is the
way on.

The plan travels because the two systems name the disks differently
(`/dev/nvme0n1` here is `nda0` there). `plan.json`:

```json
{
  "version": 1,
  "firmware": "uefi",
  "boot_disk": "/dev/nvme0n1",
  "disks": [
    {"name": "/dev/nvme0n1", "size": 512110190592, "serial": "S4EWNX0N123456", "wwn": "eui.0025388b01234567",
     "parts": [{"index": 1, "kind": "bios", "size": "512K"}, {"index": 2, "kind": "efi", "size": "512M"},
               {"index": 3, "kind": "swap", "size": "2G"}, {"index": 4, "kind": "zfs", "size": "rest"}]},
    {"name": "/dev/nvme1n1", "size": 512110190592, "serial": "S4EWNX0N123457", "wwn": "eui.0025388b01234568", "parts": ["..."]}
  ],
  "left": [{"name": "/dev/sda", "size": 4000787030016, "serial": "ZC1A2B3C"}],
  "pool": {"name": "zroot", "vdev": "mirror", "mountpoint": "/"}
}
```

| Key | What |
|---|---|
| `version` | 1 |
| `firmware` | `uefi` or `bios`, as this rescue system was started |
| `boot_disk` | the disk `first` means |
| `disks` | the disks of the installation, all of them wiped here, in the installer's order (NVMe first, then by name): `name` (the Linux path), `size` in bytes (`blockdev --getsize64`), `serial` and `wwn` (as `lsblk` tells them, without blanks around; empty where the disk tells none), and `parts` in the order they are made, by number, the one that takes the rest last: `index` (the partition number), `kind` (`bios`, `efi`, `swap`, `zfs`), `size` (a number with `K`, `M`, `G` or `T`, binary units, or `rest`). A disk no part of the layout matches has no parts, and stays empty |
| `left` | every other disk of the machine, those `--disks` leaves alone: `name`, `size`, `serial`. The installer for FreeBSD must not take one of them for a disk of the plan, and refuses where it cannot tell them apart |
| `pool` | `name`, `vdev` (`stripe`, `mirror`, `raidz` or `raidz2`, from the zfs part's `raid`; the installer for FreeBSD takes `raidz3` too, which no layout asks for in this version), `mountpoint` (`/`) |

[`images/test-freebsd-plan.sh`](../images/test-freebsd-plan.sh) (`make
freebsd-plan-test`, part of `make check`) plans the machines of
[`images/testdata/freebsd`](../images/testdata/freebsd) (`lsblk`'s
output, the rescue system's own start, the storage's manifests) without
a machine and compares the plan, `cmdline`, `authorized_keys` and
`plan.json`, or the refusal with its status; then what the staging
runs, command by command, and that a checksum which does not match
stops it. [`images/test-install.sh`](../images/test-install.sh)
`freebsd-15.1` runs the whole chain in QEMU: the dry run, around which
every disk is read whole and must not differ by a byte, the staging,
the FreeBSD rescue system started by the firmware with its settings
from the boot config, its installer, and the new system; `SECOND=1` a
second attempt after a rescue system that nobody reached, whose boot
log the next run must show, `SPARE=10` a disk the specification leaves
out, which must be as it was at the end.

## Talos

Talos has no installer that runs in a rescue system, no users, no SSH and
no package manager. It comes as a disk image, and one file configures it,
the machine configuration. That file holds the keys of a cluster. A Talos
that starts without it waits on port 50000 for anybody who sends one. So
the installer puts the file on the disk before the disk can start: into a
partition named `STATE`, where Talos looks for it at its first start.

1. **Takes the specification apart.** The machine configuration goes
   from the file into a file in memory and never into a variable, an
   argument or a message. Everything it makes for Talos is below
   `/run/ump-talos`, a file system in memory for root alone. Every end
   of the run removes that directory and the specification's file, also a
   refusal and a dry run.
2. **Chooses one disk** (or two, for [a mirror](#talos-on-two-disks)):
   the one of `disks`; without it the only disk there is. With several
   disks and none named it refuses, unless `erase_others` is `true`:
   then Talos goes to the first that has 10 GB, and every other disk is
   erased. All other disks stay as they are. The plan has the serial
   number of each disk, or its WWID, so that two equal ones can be told
   apart.

   Some controllers show their disks seconds after SSH answers. A disk
   that is there before them would count as the only one, and an older
   Talos on a later one would not be seen. So the installer lists the
   disks 30 seconds after the start of the rescue system at the earliest,
   once udev is at rest.

   The refusal has a path for each disk, for `--disks` or `disks`: the
   one below `/dev/disk/by-id` with the serial number in it, or another
   one there, or else the one below `/dev/disk/by-path`. It leaves out a
   path that two disks share, since that may lead to either. The kernel
   gives a name such as `/dev/sda` anew at every start. It stands there
   only for a disk that has no path.
3. **Looks at the machine**: a processor of the level x86-64-v2, or an
   arm64 machine with UEFI; no Secure Boot; a disk of 10 GB or more with
   sectors of 512 bytes; enough memory for the larger of the two files
   and 512 MB.
4. **Looks for an older Talos** on the disks that stay. Talos finds its
   partitions by their names (`META`, `STATE`, `EPHEMERAL`) on every
   device it sees, also in a logical volume that is a virtual machine's
   disk. Beside such a disk the new Talos would take the old
   configuration, or write to the old disk. So the installer refuses, and
   names the device. For this look it starts arrays and logical volumes,
   without a write to a disk, and stops them again. One that cannot be
   started without a write is a refusal too, because nobody can say what
   it holds: a RAID volume, a mirror, a volume with snapshots, one that
   `pvmove` was moving, a thin one whose pool lies on such a volume or
   behind a cache, an array with a journal or a partial parity log, or one
   whose shape was being changed. So is an array that does not start, such
   as one that Talos 1.15 made (its Linux is newer than the rescue
   system's), and a disk that cannot be read. User volumes of Talos (`u-…`)
   stay, and the plan names them.

   A disk that got a new partition table or a file system may still hold
   an old one, which Linux does not use any more: a GPT without the MBR
   in front of it, or its second copy at the end of the disk. Talos uses
   it all the same, and would write to what lies there now. So the
   installer looks for these too, and refuses where one names a partition
   of Talos (there also `u-…`, `r-…` and `s-…`). Its message has the
   commands that take that table away and nothing else.
5. **Adds the network** to the configuration where the specification
   says so: the uplink, matched by its MAC address, with the address that
   the rescue system has or that `network.uplink` gives. The default route
   of a fixed IPv6 address has the metric 512. Talos also takes the one
   that a router announces, with the metric 1024. Two of the same metric
   do not go together: where the router's is there first, Linux refuses
   Talos's own.
6. **Fetches `talosctl`** of the version that is installed, checks its
   sum, and lets it judge the configuration (`talosctl validate`). What
   `talosctl` says may repeat a value of the file, so the installer passes
   on only the names of keys, the numbers of lines and sentences it
   knows. `--dry-run` stops here.
7. **Fetches the image**, checks its sum, and makes the partition table
   and the file system of `STATE` in memory. Up to here nothing was
   written.
8. **Writes**, after `==> writing begins`: first what starts an old Talos
   goes from every disk that is erased, as with other systems ([step
   4](#what-it-does)), and then the rest of the old system. Then it writes the
   image without its first MiB, then `STATE`, reads `STATE` back from the
   disk and compares it. The two copies of the partition table come last.
   Until then no firmware finds anything to start.

If a step after `==> writing begins` fails, or a signal ends the run, the
installer clears the first and the last MiB of the disk. The disk starts
nothing then, and the exit status is 1. What starts an old Talos goes from
the disks that are only erased too. Where one of them does not take that,
it loses its partition table as well.

An old mirror of Talos on the chosen disks goes before anything else on
them, whether the rescue system could start it or not. If somebody still
uses it, or one of its two disks alone, the installer refuses before the
first write.

The new system has no `/etc/ump`. What was installed stands in the
record alone (`--record DIR`, the file `install`), with two lines more
than for other systems: `talos_platform` and `talos_schematic`.

### Talos on two disks

With `"mirror": true` and two disks in `disks`, Talos goes onto a mirror: a
RAID 1 of Linux over both whole disks. Each disk holds everything, also
what starts the server. So the server goes on, and starts again, when one
of the two is lost. Talos has done this since 1.14.5.

What is different from one disk:

- **The disks.** They have the same size, or differ by 64 MiB at most, and
  each has a path of its own below `/dev/disk/by-id`. The mirror leaves
  64 MiB of the smaller disk free, so that a new disk may be a little
  smaller. No disk that stays may hold an array with the name `boot`. And
  nobody may use the two: a shell in a directory of an old system there is
  enough for a refusal.
- **The configuration.** It gets a document `RAIDArrayConfig` with the name
  `boot` and the paths of both disks. By that Talos takes a new disk into
  the mirror once its path stands there in the place of the old one's. A
  configuration that has this document already, such as one that was
  fetched from the server, stays as it is. Any other `RAIDArrayConfig` is
  a refusal: an array for other disks is added after the first start.
- **The test before the first write.** The installer makes a small mirror
  in memory. A rescue system that cannot make one, or makes one that Talos
  cannot open, is a refusal. `--dry-run` ends before that.
- **The writing.** The image and `STATE` go through the mirror to both
  disks. Then the mirror is stopped, and the installer reads `STATE` back
  from each disk. The partition tables come last, one disk after the other.
- **The files of the boot loader.** `systemd-boot` writes to the disk that
  it starts from, at each start, and the two halves would differ after
  that. So the installer makes its two files `loader/random-seed` and
  `loader/boot-secret-mixin` and marks them read-only, as Talos 1.15 does
  on its own mirrors.

The order of the writes keeps one rule: there is no moment in which both
disks have the superblock of the array and only one has a partition table.
Linux would make the mirror from the two then, and Talos would find no
configuration on it and wait for anybody who sends one. So of an old mirror,
once nothing starts it any more, each disk loses first its superblock and
then its table. Of a new one the second disk gets its superblock back when
both tables are there. A run that is cut off leaves disks that start
nothing, or a Talos that has its configuration.

If a step fails or a signal ends the run, both disks lose their superblocks
and tables. Where a disk does not take the write that erases its superblock,
its table stays too, and the installer says that this disk may still start.

The record has both disks in `disks`, and one line more: `talos_mirror`,
the UUID of the array.

### The part `talos`

```json
"talos": {
  "platform": "metal", "machine_config": "bWFjaGluZToK", "network": "add",
  "address": "", "host_route": true, "erase_others": false, "volume_labels": [],
  "mirror": false
}
```

| Field | Meaning |
|---|---|
| `platform` | the image of the manifest: `metal`, or `hcloud` for Hetzner Cloud, where Talos gets its network from the metadata service |
| `machine_config` | the machine configuration in base64, on one line, at most 1 MiB of it |
| `network` | `add`: the installer adds the uplink to the configuration. `keep`: the configuration has the network, or the platform does (`hcloud`) |
| `address` | with `keep`: the address the configuration sets up. The installer refuses when this server does not have it. Empty: nobody looks |
| `host_route` | with `add`: the IPv4 address gets the prefix `/32`, and the gateway a route of its own, as Hetzner Robot's network needs it |
| `erase_others` | every other disk is erased too. Not with `--checked`, where `erase` names them |
| `volume_labels` | more names of partitions that must not be on a disk that stays, because the configuration has volumes with these names |
| `mirror` | the two disks of `disks` become [a mirror](#talos-on-two-disks). An installer without the feature `talos-mirror` refuses this field |

An unknown field is a refusal. The layout is one part, `{"type": "image",
"target": ["first"], "size": "all"}`. `users`, `userdata`, `firewall` and
the time zone are not looked at. The specification must be a file: with
this part it cannot come through a pipe. `--keep-data` is refused, since
leaving the other disks alone is how Talos keeps data.

The storage has a manifest for each version and architecture, which
[`images/talos/build.sh`](../images/talos/README.md) writes. The two files
come from Talos's own servers.

[`images/test-talos-plan.sh`](../images/test-talos-plan.sh) (`make
talos-plan-test`, part of `make check`) runs the installer with stub
commands on the machines of
[`images/testdata/talos`](../images/testdata/talos): the choice of the
disk, the refusals, the order of the writes, and what a failure or a
signal at each step leaves. It looks for a secret of the test's
configuration in everything the run prints and leaves.
[`images/test-talos.sh`](../images/test-talos.sh) (`make talos-test`)
installs the real Talos in QEMU and starts it.

## The uplink of the specification

A machine whose provider knows its network (a PXE machine, from
`pxe.yaml`) gets `network.uplink` in its specification, and the
installer configures that instead of what the rescue system has:

```json
"uplink": {
  "mac": "0c:c4:7a:aa:bb:11",
  "ipv4": {"mode": "static", "address": "192.0.2.17/24", "gateway": "192.0.2.1"},
  "ipv6": {"mode": "none"},
  "dns": ["192.0.2.53", "192.0.2.54"]
}
```

| Field | Meaning |
|---|---|
| `mac` | the uplink (`ext01`); without it, the interface the rescue system reaches the network through. An interface the machine lacks stops the installation |
| `ipv4` | `static` with `address` (with its prefix length) and `gateway` (on-link; none: no default route), `dhcp` (with the MAC as the client identifier, as iPXE and the rescue system send it), or `none` |
| `ipv6` | `static` likewise, `auto` (router advertisements, an EUI-64 address), or `none`; only when the profile keeps IPv6 |
| `dns` | the resolvers, in netplan, networkd or NixOS and in resolved's configuration; without it 1.1.1.1 and 8.8.8.8. With `ipv4` `dhcp` these alone: the lease's are ignored (netplan `dhcp4-overrides`, networkd `UseDNS=no`) |
| `dns_from_dhcp` | `true`: the resolvers of the lease (or of router advertisements), none written |

Without `network.uplink` the installer writes what it always has,
byte for byte; [`images/test-network.sh`](../images/test-network.sh)
(`make network-test`, part of `make check`) checks that and every
uplink, for every renderer, without a machine, and `UPLINK=dhcp` or
`UPLINK=static` of [`images/test-install.sh`](../images/test-install.sh)
on a machine in QEMU. An installer from before `network.uplink`
ignores it.

## Turning IPv6 or the mitigations back on

The defaults trade the CPU vulnerability mitigations and IPv6 for speed.
On an installed system, edit `/etc/default/grub.d/ump-cmdline.cfg`
(remove `mitigations=off` or `ipv6.disable=1`), run `update-grub`, for
IPv6 add the address and the default route to `/etc/netplan/10-ump.yaml`
(`netplan apply` or `netplan try`), and reboot. `ump server reinstall
--mitigations --ipv6` installs with both on, as does `kernel: {mitigations:
true, ipv6: true}` in the [profile](../docs/profiles.md).

## FreeBSD

FreeBSD has an installer of its own, [`freebsd/install.sh`](freebsd/install.sh):
it runs in the UMP FreeBSD rescue system with the same specification
and installs the release's distribution sets with the root on ZFS, with
FreeBSD's tools. [freebsd/README.md](freebsd/README.md) describes it:
the steps, the plan it takes from this installer, what of the
specification applies there, the exit statuses.
