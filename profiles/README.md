# Published profiles

This directory holds the profiles, the disk layouts, the firewalls, the
private networks, the users and the userdata that ump publishes: `make upload` puts them under `profiles/` of the storage
(`https://ump.zhurko.de/dl/profiles/` for this project's). The first
`ump config os`, `disk-layout`, `firewall`, `network`, `user` or `userdata` command downloads them into
`~/.config/ump/profiles/`, where they are yours to edit; a profile that
is not there is still fetched from the storage by name, so `ump server
reinstall NAME` works with the published `ubuntu-26.04` out of the box.

| File | What it holds | Documentation |
|---|---|---|
| [`ubuntu-26.04.yaml`](ubuntu-26.04.yaml), [`ubuntu-24.04.yaml`](ubuntu-24.04.yaml), [`ubuntu-22.04.yaml`](ubuntu-22.04.yaml) | the published profiles, `ubuntu-26.04` the default: Ubuntu 26.04 on every disk as one linear volume group, the sudo user `ump` with your keys, ICMP and SSH open | [OS profiles](../docs/profiles.md) |
| [`debian-13.yaml`](debian-13.yaml), [`debian-12.yaml`](debian-12.yaml) | the same for Debian 13 and 12, with the userdata `debian` | [Operating systems](../docs/oses.md#debian) |
| [`nixos-25.11.yaml`](nixos-25.11.yaml) | the same for NixOS 25.11 from its stable channel, with the userdata `nixos` | [NixOS](../docs/oses.md#nixos) |
| [`archlinux.yaml`](archlinux.yaml) | the same for Arch Linux, the rolling release from its mirrors (amd64 only), with the userdata `archlinux` | [Arch Linux](../docs/oses.md#arch-linux) |
| [`cachyos.yaml`](cachyos.yaml) | the same for CachyOS, Arch Linux with CachyOS's x86-64-v3 packages and server kernel (amd64 only), with the userdata `cachyos` | [CachyOS](../docs/oses.md#cachyos) |
| [`freebsd-15.1.yaml`](freebsd-15.1.yaml), [`freebsd-14.5.yaml`](freebsd-14.5.yaml) | the same for FreeBSD 15.1 and 14.5, from the release's distribution sets, on every disk as one ZFS pool (the layout `zfs`), with the userdata `freebsd` | [FreeBSD's layouts](../docs/disk-layouts.md#zfs-freebsds-layouts) |
| [`talos-1.15.yaml`](talos-1.15.yaml), [`talos-1.14.yaml`](talos-1.14.yaml) | Talos 1.15 and 1.14 on one disk, or on two as a mirror when the installation names two, the other disks left alone, with the disk layout in the profile and nothing else: each installation brings a machine configuration | [Talos](../docs/talos.md) |
| [`layouts.yaml`](layouts.yaml) | the named disk layouts `lvm-linear`, `lvm-striped`, `lvm-raid1` and `lvm-example`, and FreeBSD's, `zfs`, `zfs-mirror` and `zfs-raidz` | [Disk layouts](../docs/disk-layouts.md) |
| [`firewalls.yaml`](firewalls.yaml) | the named firewalls `default`, `web` and `open` | [Firewalls](../docs/firewalls.md) |
| [`networks.yaml`](networks.yaml) | the named private network `default`, `10.0.0.0/24`, which every published profile but those of Talos names | [Private networks](../docs/networks.md) |
| [`users.yaml`](users.yaml) | the named user `ump`, the administrator UMP provides | [Users](../docs/users.md) |
| [`userdata.yaml`](userdata.yaml) | the named userdata `ubuntu`, `debian`, `archlinux`, `cachyos` and `freebsd` (the scripts each of those systems runs before its first boot) and `nixos` (the module every NixOS gets), which do nothing yet | [Userdata](../docs/userdata.md) |
| [`index.json`](index.json) | the index of the published profiles: each one's name, OS, family, architectures and description, and the named files; uploaded with them, after them, and built into ump as its list of published profiles | [The index on the storage](../docs/profiles.md#the-index-on-the-storage) |
| [`profiles.go`](profiles.go) | builds `index.json` into ump (the Go package `github.com/ofzhur/ump/profiles`); not uploaded | [The Go library](../docs/library.md#published-profiles) |

A change here reaches every ump without a local copy of the file at the
next `make upload`; the installer that consumes the resolved profile is
described in [`install/README.md`](../install/README.md).

`layouts.yaml` is read by every version of ump in use, and one that does
not know a part type in it saves no edit of any layout. So a layout with
a new part type goes into the profile that needs it, as Talos's image
part does: versions up to 0.11 do not know that one. `go test
./internal/profile` fails for a part type in `layouts.yaml` that v0.11.0
does not know.

A new profile goes into `index.json` as well, with its name, its `os`,
the family `Family` gives that OS (`image`, `nixos`, `freebsd`,
`talos`), the architectures its image is built for and its description,
word for word, and with `needs` where each installation must bring more
than the profile (`["machine-config"]` for Talos): `go test
./internal/profile` compares the index with the files and fails for a
profile it lacks. A profile that is to be published without being listed
(fetched by name only) goes instead into `unlisted` in
[`catalogue_test.go`](../internal/profile/catalogue_test.go), with why.
