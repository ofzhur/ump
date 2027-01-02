# Disk layouts

A disk layout says how the disks of a server are partitioned and what
goes on them: partitions, md RAID arrays, LVM volume groups and volumes,
file systems and mount points, for FreeBSD a ZFS pool, or for Talos its
own disk image on a whole disk. It is written once, independent of a
particular machine, and applied to whatever disks a server has: `first`
and regular expressions on the device path pick the disks, `rest` takes
whatever space there is.

```console
$ ump config disk-layout list
NAME          PARTS                                STATE   DESCRIPTION
lvm-example   9 (slice,slice,slice,slice,slice,lvm,lvm,lvm,lvm)   ok      two volume groups, NVMe for the system (mirrored root, striped home and swap) and SATA for data
lvm-linear    5 (slice,slice,slice,slice,lvm)      ok      every disk in one volume group, root as one linear volume over all of them; the first disk carries the boot partitions
lvm-raid1     6 (slice,slice,slice,slice,lvm,lvm)  ok      the NVMe disks in one volume group, root mirrored (raid1), swap striped; boot partitions on every disk
lvm-striped   6 (slice,slice,slice,slice,lvm,lvm)  ok      the NVMe disks in one volume group, root and swap striped over all of them; boot partitions on every disk
zfs           4 (slice,slice,slice,zfs)            ok      FreeBSD, every disk in one ZFS pool, striped; the first disk carries the boot partitions and swap
zfs-mirror    4 (slice,slice,slice,zfs)            ok      FreeBSD, every disk in one mirrored ZFS pool; boot partitions and swap on every disk
zfs-raidz     4 (slice,slice,slice,zfs)            ok      FreeBSD, every disk in one raidz ZFS pool (one disk may fail); boot partitions and swap on every disk
```

The `lvm-*` layouts are for the Linux systems that ump partitions, the
`zfs*` ones for FreeBSD: [which system takes
which](#which-system-takes-which-layout). [Talos](talos.md) has its
layout [in its profile](#image-taloss-layout).

## Where layouts live

Named layouts are the entries of `layouts.yaml` in the profiles
directory, `~/.config/ump/profiles/layouts.yaml`; the first use downloads
the published [`layouts.yaml`](../profiles/layouts.yaml) there (see
[profiles](profiles.md#where-profiles-live)). A [profile](profiles.md)
names one in its `disks` field, or carries a layout of its own under
`disks:` with the same shape (`description` and `parts`). `ump server
reinstall --layout NAME` picks a named one for one installation.

```yaml
layouts:
  lvm-linear:
    description: every disk in one volume group, root as one linear volume over all of them; the first disk carries the boot partitions
    parts:
      - {type: slice, target: [first], size: 1M, filesystem: bios}
      - {type: slice, target: [first], size: 512M, filesystem: efi, mountpoint: /boot/efi}
      - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
      - {type: slice, target: [".*"], size: rest, filesystem: lvm, vg: vg0}
      - {type: lvm, vg: vg0, name: root, size: rest, filesystem: ext4, mountpoint: /}
```

## The disks

The installer sees every whole block device of the machine that is not
removable media, a RAM or loop device, or attached over USB (an install
medium, virtual media), and orders them NVMe first, then the rest by
name. **Every one of them is erased**, whether a part targets it or not,
unless `ump server reinstall --disks DISK,DISK` names the disks
to use ([by which names](#names-of-disks)); the others are then left
alone: nothing on them is unmounted, stopped or written to. The plan says which is which: a disk that no part
uses and that is erased all the same is `erased, not used`, one that is
not named `left alone`. Some disks the installer
[refuses](#disks-the-installer-refuses). (The layout of Talos is the
exception: it is for [one disk](#image-taloss-layout), or for two as a
mirror, and the others stay as they are.) `first` is the first disk in
that order of at least 4 GiB, so an NVMe disk when there is one, and
never a small helper disk such as a Linode's 512 MB swap disk, whatever
name the kernel gave it on this boot (the first disk when none is that
big); it carries the boot partitions in the published layouts and
`/boot` in all of them. For Talos it is the first disk of at least 10 GB,
which Talos needs, and a server without one is refused.

A layout is applied in the rescue system, where no disk is in use, and
planned in full before anything is touched: `ump server reinstall
--dry-run` prints the plan, with every partition, array and volume per
disk and its size. A ZFS layout is planned there too, with the same
disks under the same names (`nvme.*` and `sd.*` are Linux's device
paths, also in a layout for FreeBSD), and made by the installer for
FreeBSD, which finds each disk of the plan again by its serial number
and size ([ZFS: FreeBSD's layouts](#zfs-freebsds-layouts)).

### Names of disks

The kernel gives names such as `/dev/sda` and `/dev/nvme0n1` anew at
every start, and an installation begins with one: in the rescue system
`/dev/sda` can be another disk than in the running system. So name a disk
in `--disks` best by a path that stays. Those under `/dev/disk/by-id` have
its model and its serial number:

```console
$ ump ssh web-01 -- ls -l /dev/disk/by-id     # on a server that ump did not install: --user root
```

A name such as `/dev/sda` is allowed too, but not for [Talos](talos.md#which-disk).
It means the disk that has the name in the running system. ump reads the
size, the serial number and the WWID of that disk there, before the server
leaves it. In the rescue system, before the installer starts, the same name
has to be the same disk. A `--dry-run` compares too.

| In the rescue system | What happens |
|---|---|
| the name is the same disk | ump says so in one line, and goes on |
| the name is another disk, or no disk 30 seconds after the start | ump stops with exit status 1, and nothing is written. The message says which disk was meant, its path under `/dev/disk/by-id`, and how the old system starts again |
| the name is a disk with the same serial number and another size | ump stops too: a disk may have been enlarged, or two disks have one number |
| the running system had more disks with the serial number of this one than the rescue system has | ump stops too: this may be the other one |
| the disk has neither a serial number nor a WWID, as some virtual ones, or another disk has the same number | the size and the place where it is connected are compared. Where they do not differ, ump says that it cannot tell more, and goes on |
| ump could not read the installed system: it does not let ump in as root or with sudo, it is FreeBSD, it did not answer in time (10 seconds at most), or the server was in a rescue system already | the names are those of the rescue system. ump says which disks they are: size, model and serial number. Where it starts another rescue system, they have to be the same disks there |

Names that only changed places are refused too, although `--disks
/dev/nvme0n1,/dev/nvme1n1` still names the same two disks: a layout may give
the first one something else than the second. Other names under `/dev`, such as
`/dev/block/8:0`, cannot be compared. ump says so in a line, and goes on.

A refusal leaves the server in the rescue system, and there ump notes what the
names were. So the same command again is refused again, until the server
starts anew. Take the path that the message has. A run that ends earlier, by
Ctrl-C for example, while it waits for the rescue system, leaves no note. ump
says then which disk each name was, and its path: name it so in the next run.

After a `--dry-run` that was not refused, the server is in the rescue system
as well. A name that this run did not have is the rescue system's in the
next command: take it from the plan.

ump compares the names in `--disks` alone. The `target` of a
[part](#parts) is matched in the rescue system, against each disk as
`--disks` names it, and without `--disks` against the names that the disks have
there. A path under `/dev/disk/by-id` fits `first`, `.*` and an expression on
that path (`nvme.*` fits `/dev/disk/by-id/nvme-...`), but not `sd.*` or
`/dev/sda`: the installer stops with `no disk matches`, and nothing is written.
Change the target then, to `first` or `.*` for example.

On a server whose disks are not alike, a layout that gives each its own part
by the kernel's names, or by `first`, can meet them the other way round. Give
the installation one disk with `--disks`, or look at the plan (`--dry-run`) and
install from the rescue system that made it: the names do not change before the
next start.

### Disks the installer refuses

The installer stops before anything is written when one of the disks it
is to use is one of these. `--disks` with the other disks of the server
is a way past each of them.

| The disk | What to do |
|---|---|
| **cannot be read** (`/dev/sda cannot be read`): it is dead, or the machine lost it | name the other disks with `--disks`; have the disk replaced |
| has **two paths** (`/dev/sdc and /dev/sdd are one disk`), or is a member of a multipath device: the machine sees one disk twice, and a layout would use it twice | the installer does not install on such disks; name local ones |
| is a member of a **RAID set of the firmware** (`isw_raid_member`, Intel's; `ddf_raid_member`) | when the set is in use, dissolve it in the firmware's setup first. Often it is left over from an earlier use of the disks: log in to the rescue system (`ump ssh NAME --staging`), stop what it found of the set (`mdadm --stop --scan`) and clear each of its disks (`wipefs -a /dev/sda`). Either way what is on these disks is lost |

Two disks of one size with the same serial number count as two paths to
one, unless each has a WWID of its own, as most disks have.

## Without a layout: keeping the data

`ump server reinstall --keep-data` applies no layout and erases no
disk: the installer finds the old system, formats its root (and a
separate `/boot`) and mounts every other volume of the old `/etc/fstab`
where it was, LVM, md, LUKS, btrfs subvolumes and ZFS pools included.
The profile's layout then says one thing only, the file system of the
new root (the one it gives `/`: ext4, xfs or btrfs), and `--layout` and
`--disks` are refused. Such an installation is recorded and listed with
the layout `keep-data`, a name that is taken: `ump config disk-layout
create keep-data` and a layout of that name in `layouts.yaml` are
refused. [Keeping the data](keep-data.md) has the rules.

## Parts

A layout is a list of **parts**, applied in order. There are five kinds,
three for the Linux systems, the fourth for FreeBSD and the fifth for
Talos:

- a **slice** makes one partition on every disk its target matches, with
  a file system and a mount point, or as a physical volume of a volume
  group;
- an **md** part makes a partition of the given size on every matching
  disk and one md RAID array over them, with a file system or as a
  physical volume;
- an **lvm** part makes a logical volume in a volume group that an
  earlier slice or md part created;
- a **zfs** part makes a partition on every matching disk and one ZFS
  pool over them, the root of a FreeBSD system. It has fields of its
  own: [ZFS: FreeBSD's layouts](#zfs-freebsds-layouts);
- an **image** part is one whole disk with the disk image of Talos,
  which brings its own partitions. It stands alone in its layout:
  [Image: Talos's layout](#image-taloss-layout).

| Field | slice | md | lvm |
|---|---|---|---|
| `target` | the disks, as `--disks` names them, else by their [names in the rescue system](#names-of-disks): `first` (the first disk of at least 4 GiB; for Talos of 10 GB), a whole device path (`/dev/sda`: that disk alone), or a regular expression on the device path (`nvme.*`, `sd.*`, `.*`); a list, each disk once | same | |
| `index` | the partition number, 1–128 (default: the next free one). The published layouts put the boot partitions at 127 and 128 on every disk, so the data partitions start at 1 | | |
| `size` | `1M`, `512M`, `1G`, `8G` (also `K`, `T`), `20%` of the disk, or `rest` | the member partition on each disk, same forms | `8G`, `20%` of the volume group, or `rest` |
| `raid` | | the md level: 0, 1, 4, 5, 6, 10 | 0 (striped over the physical volumes), 1 (mirrored), 5, 6, 10; absent: linear |
| `filesystem` | `ext4`, `xfs`, `btrfs`, `vfat`, `swap`, `efi`, `bios`, `lvm` (a physical volume of `vg`), `none` | same, except `efi` and `bios` | `ext4`, `xfs`, `btrfs`, `swap` |
| `mountpoint` | where it is mounted; `ext4`, `xfs`, `btrfs` and `vfat` need one, `efi` needs `/boot/efi`; none for `swap`, `bios`, `lvm`, `none` | same | same |
| `vg` | the volume group this physical volume joins (`filesystem: lvm`) | same | the volume group of the volume |
| `name` | | | the volume's name (`vg0/root`) |
| `label` | a file system label | same | same |

Sizes are binary units. At most one part takes the `rest` of a disk, and
it is made last so that the fixed sizes come first. md arrays get
metadata 1.2 and numbers that no other array of the machine has (`md0`
when that is free; the plan shows them); a striped (`raid: 0`) volume
over a single physical volume becomes linear. Mirrored and parity
volumes synchronise in the background
after the first boot.

### Rules

What makes a layout valid, checked by `ump config disk-layout edit` and
before an installation (a layout with an image part has [rules of its
own](#image-taloss-layout)):

- exactly one part is mounted at `/`;
- when root is on an md array or a logical volume, `/boot` is a slice of
  its own: the boot loader reads plain partitions only, never LVM or md;
- an `efi` part has `mountpoint: /boot/efi`; `efi` and `bios` are
  slices, never on md, and never a logical volume;
- an `ext4`, `xfs`, `btrfs` or `vfat` part has a mountpoint;
- a `slice` or `md` part has a target; an `md` part has a raid level;
- a part with `filesystem: lvm` names its `vg`; an `lvm` part names a
  `vg` that an earlier part created, and a `name`;
- no mount point is used twice.

What the installer checks against the machine, before anything is
written to a disk:

- a target matches at least one disk (a layout on `nvme.*` stops on a
  machine without NVMe);
- an md level, an lvm raid level or a pool's raid level has enough
  members;
- the partitions of a disk fit on it, and the volumes of a group in it,
  with what their raid levels cost; only one part takes the rest of a
  disk, and something is left for it;
- the root can hold twice the unpacked system, whatever size the layout
  gives it;
- a UEFI machine has an `efi` part and a BIOS machine on amd64 a `bios`
  part;
- with `--disks`: no volume group, RAID array or btrfs lies on a disk
  that is used and on one that is left alone (`the volume group data is
  on /dev/sdb, which would be erased, and on /dev/sdc, which is left
  alone: take both, or neither`), and a new volume group does not have
  the name of one on a disk that is left alone, nor of one on a copy of a
  disk that is used;
- no disk that is used is one of those [the installer
  refuses](#disks-the-installer-refuses);
- the storage has the system's image.

`--dry-run` makes all of these checks but two: whether the storage has
the image, and whether the root can hold it, only the installation
itself looks at, right before it writes.

What stops there leaves the disks as they were, and ump says so. LVM's
own space and rounding are not counted: a layout that fits but for a
few megabytes can still fail when its volumes are made.

GRUB goes on the EFI removable path (so the firmware's boot order, with
the provider's network boot first, stays as it is) and, on amd64, into
the BIOS boot
partition of every disk that has one, so every such disk boots either
way.

## ZFS: FreeBSD's layouts

FreeBSD is installed with its root on ZFS, and a layout for it has a
**zfs** part: one partition (`freebsd-zfs`) on every disk its target
matches, and one pool over them.

| Field | Meaning |
|---|---|
| `type: zfs` | the part |
| `target` | the disks, as for a slice |
| `size` | the pool's partition on each disk, in a slice's forms; `rest` in the published layouts |
| `name` | the pool's name; `zroot` when absent |
| `raid` | how the disks are joined, in the numbers of md and LVM: absent or `0` a stripe (every disk a device of its own, no redundancy), `1` a mirror, `5` raidz, `6` raidz2 (one device over all the disks, which survives the loss of one disk, with raidz2 of two) |
| `mountpoint` | `/`: the pool is the root |
| `filesystem` | absent, or `zfs` |

What makes such a layout valid, beside the [rules](#rules) above:

- it has one zfs part, mounted at `/`: the root pool is the only pool
  made;
- beside it there are only slices with `filesystem` `efi` (at
  `/boot/efi`), `bios` and `swap`: FreeBSD takes no md part, no LVM and
  none of ext4, xfs, btrfs and vfat, and its loader reads the pool, so
  there is no `/boot`;
- an `efi` part of a fixed size has 33 MiB at least, for its FAT32;
- a zfs part has no `index`, `label` or `vg`; its `raid` is 0, 1, 5 or
  6, and any other number is refused (raidz3 has none: no layout makes
  it in this version);
- a pool's name starts with a small letter and goes on with small
  letters, digits, `-` and `_`; it does not begin with one of ZFS's own
  words (`mirror`, `raidz`, `draid`, `spare`, `log`, `cache`,
  `special`, `dedup`).

Against the machine, before any disk is touched: a mirror needs 2
disks, raidz 3 and raidz2 4; a UEFI machine an `efi` part, a BIOS
machine a `bios` part; a disk gets one part of a kind (one `efi`, one
`swap`), and its parts fit on it; the pool must hold twice
the installed system; and the first disk (`first`) has 512-byte logical
sectors, since the FreeBSD rescue system the installation goes through
starts from it (a disk with 4096-byte logical sectors there is refused
in this version). A disk that `--disks` leaves alone must not hold a
member of a pool with the new pool's name (FreeBSD takes its root pool
by name, and would start the old one), nor a partition with a GPT
label the installation makes (`boot0`, `efi0`, `swap0`, `zfs0`, and so
on for the second disk): put such a disk into the installation, or
give the pool another name.

A `bios` slice is FreeBSD's `freebsd-boot` partition here and 512 KiB
whatever the layout says: its boot code is loaded whole, and FreeBSD
wants the partition under 545 KiB. The published layouts say `512K`.
The pool is made with 4 KiB blocks (`ashift=12`) and lz4 compression,
its members named by GPT labels (`zfs0`, `zfs1`, ...); the root is the
boot environment `POOL/ROOT/default`, with FreeBSD's usual datasets
beside it (`home`, `tmp`, `var/log`, ...). Swap is a plain partition on
every disk that has the slice, not mirrored; every `efi` partition gets
FreeBSD's loader, so a mirror starts from whichever disk is left.

## Image: Talos's layout

[Talos](talos.md) comes as a disk image with partitions of its own, and
it takes a whole disk. Its layout is one **image** part and nothing
else. The profiles [`talos-1.15` and `talos-1.14`](profiles.md#talos)
carry it:

```yaml
disks:
  parts:
    - {type: image, target: [first], size: all}
```

| Field | Meaning |
|---|---|
| `type: image` | the part |
| `target` | one entry: `first`, or a regular expression on the device path that finds one disk |
| `size` | `all`: the whole disk |

No other field is taken, and no other part: `an image part is the whole
disk: it stands alone in its layout`. A list of disks is refused, also
for [a mirror of two](talos.md#two-disks-as-a-mirror). The layout stays the
same for it: you name the two disks when you install, with `--disks` or in
the answer to ump's question. What further disks are good for is in [a
second disk](talos.md#a-second-disk). What Talos goes on is erased whole, and
the other disks stay as they are, unless `--erase-all` is given.
`target: ["^/dev/nvme"]` takes the one disk that this expression
finds, by its name in the rescue system. The kernel gives the numbers in
these names anew at every start, so no expression tells two disks of a kind
apart.
`first` names a disk only where the server has one disk: with several,
`--disks`, `--erase-all` or an answer to ump's question says which
([which disk](talos.md#which-disk)).

No published layout has an image part, because versions of ump up to
0.11 cannot save layouts beside one. In your own `layouts.yaml` it works
like any other, under a name you choose, unless an ump of such a version
uses the same file.


## Which system takes which layout

| System | Layouts |
|---|---|
| Ubuntu, Debian, NixOS, Arch Linux, CachyOS | those of slices, md and lvm parts: `lvm-linear`, `lvm-striped`, `lvm-raid1`, `lvm-example`, and yours |
| FreeBSD | those with a zfs part: `zfs`, `zfs-mirror`, `zfs-raidz`, and yours |
| Talos | those with an image part: the one in its profile, and yours |

The other way round is refused before the server is touched, by name:
`--layout zfs-mirror` for Ubuntu ("layout zfs-mirror is a ZFS layout,
which only FreeBSD takes"), `--layout lvm-raid1` for FreeBSD ("layout
lvm-raid1 has md, LVM or Linux file systems, which freebsd-15.1 does
not take"), and `--os freebsd-15.1` over a profile whose layout is one
of the others: take the FreeBSD profile instead. So is a layout that
partitions for Talos ("layout lvm-linear is for systems that ump
partitions: Talos partitions its disk itself; its layout is one image
part (docs/talos.md)"), and one with an image part for any other system
("layout inline is Talos's own disk image, which only Talos takes"; a
layout that a profile carries has the name `inline`).

## The published layouts

The four `lvm-*` layouts put a 1 MiB BIOS boot partition, a 512 MiB EFI
system partition and a 1 GiB ext4 `/boot` on plain partitions; they
differ in where the boot partitions go and how the rest is used. The
three `zfs*` layouts, FreeBSD's, follow them.

### `lvm-linear`

The default. Every disk becomes a physical volume of `vg0`, and root is
one linear volume over all of it; the boot partitions sit on the first
disk only. Fits any machine with one or more disks of any kind; the
simplest way to use all the space, with no redundancy and no swap.

```yaml
parts:
  - {type: slice, target: [first], size: 1M, filesystem: bios}
  - {type: slice, target: [first], size: 512M, filesystem: efi, mountpoint: /boot/efi}
  - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
  - {type: slice, target: [".*"], size: rest, filesystem: lvm, vg: vg0}
  - {type: lvm, vg: vg0, name: root, size: rest, filesystem: ext4, mountpoint: /}
```

### `lvm-striped`

The NVMe disks in one volume group `data`; 8 GiB of swap and root striped
over all of them. Boot partitions (127 and 128) on every disk, `/boot` on
the first. For machines with several NVMe disks where speed matters more
than redundancy; needs at least one NVMe disk.

```yaml
parts:
  - {type: slice, target: [".*"], index: 127, size: 1M, filesystem: bios}
  - {type: slice, target: [".*"], index: 128, size: 512M, filesystem: efi, mountpoint: /boot/efi}
  - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
  - {type: slice, target: ["nvme.*"], size: rest, filesystem: lvm, vg: data}
  - {type: lvm, vg: data, name: swap, size: 8G, raid: 0, filesystem: swap}
  - {type: lvm, vg: data, name: root, size: rest, raid: 0, filesystem: ext4, mountpoint: /}
```

### `lvm-raid1`

As `lvm-striped`, but root is mirrored (LVM raid1) while swap stays
striped. The usual choice for a dedicated server with two NVMe disks:
root survives the loss of one disk, and the boot loader is on both.

```yaml
parts:
  - {type: slice, target: [".*"], index: 127, size: 1M, filesystem: bios}
  - {type: slice, target: [".*"], index: 128, size: 512M, filesystem: efi, mountpoint: /boot/efi}
  - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
  - {type: slice, target: ["nvme.*"], size: rest, filesystem: lvm, vg: data}
  - {type: lvm, vg: data, name: swap, size: 8G, raid: 0, filesystem: swap}
  - {type: lvm, vg: data, name: root, size: rest, raid: 1, filesystem: ext4, mountpoint: /}
```

### `lvm-example`

Two volume groups: `vg1` on the NVMe disks for the system (16 GiB
striped swap, 100 GiB mirrored root, the rest striped as `/home`) and
`vg2` on the SATA disks for `/data`. A template for machines that mix
fast and large disks; needs both kinds.

```yaml
parts:
  - {type: slice, target: [".*"], index: 127, size: 1M, filesystem: bios}
  - {type: slice, target: [".*"], index: 128, size: 512M, filesystem: efi, mountpoint: /boot/efi}
  - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
  - {type: slice, target: ["nvme.*"], size: rest, filesystem: lvm, vg: vg1}
  - {type: slice, target: ["sd.*"], size: rest, filesystem: lvm, vg: vg2}
  - {type: lvm, vg: vg1, name: swap, size: 16G, raid: 0, filesystem: swap}
  - {type: lvm, vg: vg1, name: root, size: 100G, raid: 1, filesystem: ext4, mountpoint: /}
  - {type: lvm, vg: vg1, name: home, size: rest, raid: 0, filesystem: ext4, mountpoint: /home}
  - {type: lvm, vg: vg2, name: data, size: rest, filesystem: ext4, mountpoint: /data}
```

### `zfs`

FreeBSD's default, and to it what `lvm-linear` is to the Linux systems:
every disk in one pool, striped, no redundancy; a 512 KiB boot
partition, a 512 MiB EFI system partition and 2 GiB of swap on the
first disk. Fits any machine with one or more disks; a small second
disk (a Linode's swap disk) becomes a small device of the pool.

```yaml
parts:
  - {type: slice, target: [first], size: 512K, filesystem: bios}
  - {type: slice, target: [first], size: 512M, filesystem: efi, mountpoint: /boot/efi}
  - {type: slice, target: [first], size: 2G, filesystem: swap}
  - {type: zfs, target: [".*"], size: rest, name: zroot, mountpoint: /}
```

### `zfs-mirror`

Every disk in one mirrored pool; boot partitions and 2 GiB of swap on
every disk. The usual choice for a dedicated server with two NVMe
disks, as `lvm-raid1` is for the Linux systems: the pool survives the
loss of one disk, and the machine starts from the other. Needs two
disks; on a machine with other disks beside the pair, name the pair with
`--disks`, best by [paths that stay](#names-of-disks), or make a layout on
`nvme.*`.

```yaml
parts:
  - {type: slice, target: [".*"], size: 512K, filesystem: bios}
  - {type: slice, target: [".*"], size: 512M, filesystem: efi, mountpoint: /boot/efi}
  - {type: slice, target: [".*"], size: 2G, filesystem: swap}
  - {type: zfs, target: [".*"], size: rest, name: zroot, raid: 1, mountpoint: /}
```

### `zfs-raidz`

As `zfs-mirror`, with the disks in one raidz device: the space of all
disks but one, and one disk may fail. Needs three disks.

```yaml
parts:
  - {type: slice, target: [".*"], size: 512K, filesystem: bios}
  - {type: slice, target: [".*"], size: 512M, filesystem: efi, mountpoint: /boot/efi}
  - {type: slice, target: [".*"], size: 2G, filesystem: swap}
  - {type: zfs, target: [".*"], size: rest, name: zroot, raid: 5, mountpoint: /}
```

## Managing layouts

```
ump config disk-layout list                          # the layouts, their parts and whether they are valid
ump config disk-layout get NAME                      # print one
ump config disk-layout create [NAME] [--from NAME]   # copy an entry (default: lvm-linear), then your editor on it; asks on a terminal
ump config disk-layout edit [NAME]                   # your editor on that layout alone, or on all of layouts.yaml; checked afterwards
ump config disk-layout delete NAME [--yes]
```

`create` and `delete` edit `layouts.yaml` in place; its comments survive.
`edit NAME` opens that layout alone, in a file of its own: when the
editor returns it is checked and put back into `layouts.yaml`, the other
layouts and the comments untouched; an invalid edit saves nothing, is
offered again on a terminal, and is kept where ump says otherwise.
`edit` without a name opens the whole file, checks every layout when
the editor returns and keeps the file either way, naming the problem. The command is also `dl` or `layout`,
and the verbs have the short forms of every `ump config` entity (`ump
c dl ls`); see the [CLI reference](cli.md#ump-config).

## Using a layout

```yaml
# in a profile
disks: lvm-raid1
```

```console
$ ump server reinstall web-01 --layout lvm-raid1             # for one installation
$ ump server reinstall web-01 --layout lvm-raid1 --dry-run   # the plan on that machine, nothing erased
$ ump server reinstall web-01 --disks /dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0001,/dev/disk/by-id/nvme-EXAMPLE_SSD_512_EXAMPLE-0002   # leave the other disks alone
```

An inline layout in a profile has the same fields:

```yaml
disks:
  description: one disk, no LVM
  parts:
    - {type: slice, target: [first], size: 1M, filesystem: bios}
    - {type: slice, target: [first], size: 512M, filesystem: efi, mountpoint: /boot/efi}
    - {type: slice, target: [first], size: rest, filesystem: ext4, mountpoint: /}
```

Root on a plain partition needs no separate `/boot`.

## Examples

**Root on an md RAID1 over the NVMe disks, no LVM.** The md part makes a
partition on every NVMe disk and one array over them:

```yaml
md-raid1:
  description: root on an md raid1 over the NVMe disks
  parts:
    - {type: slice, target: [".*"], index: 127, size: 1M, filesystem: bios}
    - {type: slice, target: [".*"], index: 128, size: 512M, filesystem: efi, mountpoint: /boot/efi}
    - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
    - {type: md, target: ["nvme.*"], size: rest, raid: 1, filesystem: ext4, mountpoint: /}
```

**md RAID1 underneath LVM.** The array becomes the physical volume, and
the volumes are plain (linear) on top of it:

```yaml
md-lvm:
  description: an md raid1 over two disks as the one physical volume of vg0
  parts:
    - {type: slice, target: [".*"], index: 127, size: 1M, filesystem: bios}
    - {type: slice, target: [".*"], index: 128, size: 512M, filesystem: efi, mountpoint: /boot/efi}
    - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
    - {type: md, target: [".*"], size: rest, raid: 1, filesystem: lvm, vg: vg0}
    - {type: lvm, vg: vg0, name: swap, size: 8G, filesystem: swap}
    - {type: lvm, vg: vg0, name: root, size: 50G, filesystem: ext4, mountpoint: /}
    - {type: lvm, vg: vg0, name: var, size: rest, filesystem: xfs, mountpoint: /var}
```

**A separate data disk.** Percentages are of the containing disk or
volume group:

```yaml
system-and-data:
  description: the system on the first disk, every other disk as one xfs volume at /data
  parts:
    - {type: slice, target: [first], size: 1M, filesystem: bios}
    - {type: slice, target: [first], size: 512M, filesystem: efi, mountpoint: /boot/efi}
    - {type: slice, target: [first], size: 1G, filesystem: ext4, mountpoint: /boot}
    - {type: slice, target: [first], size: rest, filesystem: lvm, vg: vg0}
    - {type: slice, target: ["sd[b-z]"], size: rest, filesystem: lvm, vg: data}
    - {type: lvm, vg: vg0, name: root, size: 40%, filesystem: ext4, mountpoint: /}
    - {type: lvm, vg: vg0, name: home, size: rest, filesystem: ext4, mountpoint: /home}
    - {type: lvm, vg: data, name: data, size: rest, raid: 0, filesystem: xfs, mountpoint: /data}
```

**FreeBSD on a mirror of the NVMe disks.** A zfs part with `raid: 1`,
and the boot partitions and swap on the pool's disks; the other disks
are erased and stay empty, unless `--disks` names the pair:

```yaml
zfs-nvme-mirror:
  description: FreeBSD, the NVMe disks in one mirrored pool with 8 GiB of swap on each
  parts:
    - {type: slice, target: ["nvme.*"], size: 512K, filesystem: bios}
    - {type: slice, target: ["nvme.*"], size: 512M, filesystem: efi, mountpoint: /boot/efi}
    - {type: slice, target: ["nvme.*"], size: 8G, filesystem: swap}
    - {type: zfs, target: ["nvme.*"], size: rest, name: zroot, raid: 1, mountpoint: /}
```

Targets are regular expressions on the whole device path, as `--disks` has
it, or else the [rescue system](#names-of-disks), so `sd[b-z]`
matches `/dev/sdb` to `/dev/sdz` and `first` is the first disk however
it is named. An expression has no end of its own: `sda` also matches
`/dev/sdaa`, on a machine with that many disks. A target that is a whole
path, `/dev/sda`, is no expression and means that disk alone (so
`/dev/nvme` is none; `/dev/nvme.*` is every NVMe disk). Mind that
a target can match a disk twice over two parts that both take `rest`;
the installer stops there.
