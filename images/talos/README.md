# Talos

ump builds no image of [Talos](https://www.talos.dev/) and keeps no copy
of one. A server fetches the disk image and `talosctl` from Talos's own
servers when it is installed. What the storage has is a manifest for
each architecture: where the two files are, how large they are, and
which SHA-256 they must have. [`build.sh`](build.sh) writes it.

```console
$ images/talos/build.sh 1.15.0
$ OS_LIST=talos-1.15 images/upload.sh os
```

The first command writes `images/talos/out/talos-1.15/amd64/manifest.json`
and the one for arm64, the second one puts them on your storage as
`os/talos-1.15/<arch>/manifest.json`. A patch release (1.15.1) is a new
manifest at the same place and needs nothing else.

`build.sh` needs `curl`, `jq` and
[`cosign`](https://github.com/sigstore/cosign), and about 250 MB in the
temporary directory.

| Entry of the manifest | Where the file is | Where its sum is from |
|---|---|---|
| `platforms.metal` | the release on GitHub | `sha256sum.txt` of the release; `cosign` checks that Talos's own release workflow signed it |
| `platforms.hcloud`, for Hetzner Cloud | Talos's Image Factory, which makes it on demand | `build.sh` fetches the file once and takes its sum; nobody signs it |
| `talosctl` | the release on GitHub | as `metal` |

Without `cosign` the script stops. `UNSIGNED=1` goes on without it, and
the manifest says so in its `note`.

A storage of your own may hold copies of the files: change the `url` in
the manifest. The sums stay, so the server notices a file that is another
one. A server that has only IPv6 needs that, because `github.com` has no
IPv6 address.

## A new minor version

Before the manifests of a new minor version (1.16) go to a storage, the
installer has to pass its test with them:

```console
$ images/talos/build.sh 1.16.0
$ images/test-talos.sh talos-1.16
```

[`images/test-talos.sh`](../test-talos.sh) installs Talos in QEMU with
the real files, starts it, and asks it for its certificate, its host name
and its address. It also breaks the installation off at each step and
looks at what the disk starts then. The cases whose names begin with
`mirror-` do the same with two disks as a mirror, and also start each disk
alone, upgrade Talos, and put a new disk in the place of a lost one.
`other-kill` breaks off an installation of Debian over an old Talos. The
test needs Linux with `/dev/kvm` to be fast, and the [rescue image](../rescue/README.md) in `images/rescue/out`.
Its head lists the cases. For arm64 on another processor it runs one case
in emulation, which takes about 20 minutes.

All cases of one version take about 5 hours on a machine with four cores,
and up to 20 GB in `/tmp`. The mirror needs 3 hours of that, `mirror-kill`
alone 2 hours, and `other-kill` 35 minutes. Name cases to run only
those. `STEPS=1/3` does every third command of `mirror-term` and
`mirror-kill`; run `2/3` and `3/3` too, on other machines if you like:

```console
$ STEPS=1/3 images/test-talos.sh talos-1.16 mirror-kill
```

If it fails, the version stays out: no manifest and no profile.

How the installation works is in the [installer's
README](../../install/README.md#talos).
