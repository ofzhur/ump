# When a command fails

The output of `reinstall` and `rescue` names each step, so the last line
printed says where it stopped. Read it before anything else. The full
guide is docs/troubleshooting.md of the ump repository.

## By exit code

| Code | Signature | Next step |
|---|---|---|
| 1 | `the installer stopped before anything was written to the disks of NAME (exit status 2, see above)` | this attempt wrote nothing: the old system is there still, unless an earlier attempt failed after `==> writing begins`. The installer's `install.sh:` line above says why: a layout whose targets match no disk or that does not fit, too few disks for a RAID level, firmware without the layout's `bios`/`efi` part, a volume group on a disk that is used and on one that is not, a disk it does not install on (dead, with two paths, in a RAID set of the firmware: docs/disk-layouts.md "Disks the installer refuses"), an image the storage does not have (a dry-run does not look for it). Change the profile or the flags with the human, then a new dry-run and approval. Or, when this was the first attempt, `ump server unrescue NAME --reboot` starts the old system again |
| 1 | `the installation on NAME failed (exit status N, see above); the server stays in the UMP rescue system` | the disks may be half-written: do not reboot it; read the installer's `==>` lines above; look with `ump ssh NAME --staging -- lsblk -f` (read-only); fix the profile or layout (a Change, with the human), then a new dry-run and approval |
| 1 | `/dev/sda is ... in the rescue system, and in the running system it was another disk: ...`, or `/dev/sdb is not there in the rescue system: ...` | nothing was written. The kernel's name in `--disks` means another disk after the restart. Do not repeat the command, and do not take the name that the disk has now: take the path under `/dev/disk/by-id` that the message has for the disk that was meant, show it to the human with its size and serial number, then a new dry-run and approval. The message also says how the old system starts again |
| 1 | `could not fetch the installer from ...` | the server cannot reach the storage: its network or the storage URL (`staging.image`, `--storage`) |
| 1 | FreeBSD: `the installer for FreeBSD stopped before it wrote anything (exit status 2, see above); NAME stays in the UMP FreeBSD rescue system` | the disks are wiped and hold that rescue system alone; read the installer's `install.sh:` line above (a disk it does not see, a user name FreeBSD's base has, a time zone); fix the profile with the human, then the same reinstall, which goes through the provider's rescue system again: a new plan and approval |
| 1 | FreeBSD: `the installation on NAME failed in the UMP FreeBSD rescue system (exit status N, see above); the server stays there ... a reboot finds no system on its disks` | read the installer's lines above; look with `ump ssh NAME --staging -- gpart show` (read-only; it is FreeBSD: `geom disk list`, `zpool import`, no `lsblk`); do not reboot it; the next attempt is a new reinstall with the human's go |
| 1 | Talos: `this machine has N disks, and Talos takes one: name it ...` | nothing was written. Ask the human which disk, then `--disks` with the path that the line has for it; `--erase-all` only when they say that every disk goes |
| 1 | Talos: `... holds the disk of a Talos machine ...`, `... still has an old partition table ...` | nothing was written. A disk that stays holds an older Talos: the human decides whether it is erased or taken out (docs/talos.md "What must not be on a disk that stays") |
| 1 | Talos: `the machine configuration is not valid for Talos ...` | nothing was written. The file is for another version, or a key is misspelt: the human changes it |
| 1 | Talos: `NAME runs Talos without a configuration and can be taken over by anyone who reaches port 50000` | tell the human at once: switch it off or install it again |
| 1 | `ump needs a temporary directory for the host keys of the rescue system: ...; nothing was changed on NAME` | the machine ump runs on cannot write its temporary directory (full, read-only, a wrong `TMPDIR`): make room or set `TMPDIR` to a directory that exists, then the same command |
| 1 | a reference matched nothing, or several without a terminal | `ump server list` for the right `provider/id`, or `--account` |
| 2 | a missing `ansible.cfg`, `inventory/` or playbook; a playbook that does not parse; a hostname that is a group; `--hosts` matching nothing; a host file ump did not write | fix the repository (a commit) or run from its root; `--no-provision` installs without it |
| 2 | a private address in use, or one another ump gave meanwhile | `ump config network list`; pick another with the human |
| 3 | no terminal and no `--yes` | the command needs a go: get it, then add `--yes` |
| 3 | a lock: another ump installs or rescues the server, or provisions the fleet | `ump config state locks`; wait; `unlock` only when that ump died, with the human's go |
| 3 | `rescue` refused at DigitalOcean, Vultr or a manual server | there is no provider rescue system to fall back on; `--force` is the human's decision |
| 3 | `kexec-into-rescue.sh` reports too little memory | the server keeps running what it ran; the provider's rescue system (`--via provider`) may have more |
| 4 | an account could not be listed, or the provider refused a call | `ump config isp test NAME`; credentials and API access are the human's |
| 5 | `Waiting for the UMP rescue system ...` ran out | the jump happened and nothing answers: network driver, kernel hang; host-down.md, docs/troubleshooting.md "The rescue system does not answer" |
| 5 | `the rescue system of NAME shows the host key ..., and PROVIDER reported others`, `the system on ADDR was not loaded by this run`, or `the system on ADDR is not the rescue system this run pinned` | another system answers at the address; nothing was sent to it. Do not log in there, do not retry more than once: report it to the human; docs/troubleshooting.md "A rescue system is not the one ump expects" |
| 5 | `the rescue system of NAME showed no host key to compare with those PROVIDER reported`, or `... ended the first login before it showed a host key` | the connection ended too early, nothing was sent: run it again once; when it stays so, report it to the human |
| 5 | `after the reset a system that runs from a disk answers on ADDR (...), not the provider's rescue system`, or `after the reset FreeBSD answers at ADDR` | the server started its own system again; nothing was changed there. Tell the human: its console and boot order come first, then the same command again, or `ump server unrescue NAME` where the message names it (without `--reboot`: that system runs); docs/troubleshooting.md "A rescue system is not the one ump expects" |
| 5 | `after the reset the system that answers on ADDR did not say what it runs from (...)`, or `the system that answers on ADDR did not accept UMP's key, so it was not asked what it runs from` | it may be the server's own system, so ump did not go on; nothing was changed there. Tell the human: its console comes first, then the same command again; docs/troubleshooting.md "A rescue system is not the one ump expects" |
| 5 | FreeBSD: `the UMP FreeBSD rescue system on ADDR did not answer within ... The disks of NAME hold that rescue system and nothing else` | the first step wiped the disks and the firmware did not bring the second rescue system up, or nothing reaches it: no system is left. Tell the human at once. `ump server reinstall NAME --profile ... --dry-run` goes through the provider's rescue system and prints the boot log that rescue system left (`==> a FreeBSD rescue system was here and left its boot log`), or says that it left none; docs/troubleshooting.md "The FreeBSD rescue system does not answer" |
| 5 | `the running system of NAME is FreeBSD, and no kexec leads from FreeBSD into the UMP rescue system` (also `NAME runs the UMP FreeBSD rescue system ...`) | with `--via direct`: drop it, ump then goes through the provider's rescue system; with `provider type ... has no rescue system`: ump has no way in, and leaving FreeBSD there is the provider's (console, its own rescue system, a rebuild), the human's to do |
| 5 | Talos: `the host key of NAME at ADDR is not known on this computer` | the human logs in once (with the command in the message) and compares the key; or `--via provider`. Never accept it for them |
| 5 | Talos: `NAME is in a UMP rescue system that this run did not load` | reboot it into its own system (a Change), then the same command |
| 5 | Talos: `the only way in is the provider's own installation, which erases every disk` | nothing was changed. `--erase-all` is the human's decision |
| 5 | Talos: `the new system is installed, but NAME runs another one: SSH answers on port 22, and Talos has none` | the firmware started an old system from a disk that stays, and the state still has the old installation. The human chooses Talos's disk in the boot order, at the server's console |
| 5 | Talos: `a rescue system still answers at ADDR after ...: the reboot did not take` | it is installed and recorded. Reboot once more: `ump server reboot REF --hard` (a Change) |
| 5 | Talos: `Talos does not answer on port 50000 of ADDR within ...` | it is installed. A firewall in front of the port comes first, then the console and the network in the machine configuration: docs/talos.md "Talos does not answer". Do not install again before that |
| 5 | `Waiting for SSH on ...` after the reboot ran out | the new system does not answer: host-down.md; from a rescue system check the network configuration, the firewall, the boot loader (docs/troubleshooting.md "The installed system does not boot") |
| 5 | no root access with `--via direct` | the running system does not let UMP in; without `--via direct` ump goes through the provider's rescue system |
| 6 | `provisioning failed on HOST (failed\|unreachable)` | the server is installed and recorded; fix what Ansible reports, then `ump provision --hosts HOST` |
| 6 | the record could not be written (ump prints it for `state.yaml`) | hand the printed record to the human; nothing was provisioned |

## Getting a server back to a known state

- **The system on its disk**: `ump server unrescue NAME --reboot --yes`.
- **The provider's rescue system**: `ump server rescue NAME --via
  provider --no-image --yes`; nothing is written to the disks.
- **A hard reset**: `ump server reboot NAME --hard --yes`.
- **The console**: the provider's web panel, for the human.

Each is a Change: propose it, with what it does to what the server runs.

## What not to do

- Do not debug by writing to the disks of a server that failed to boot
  without a go: they are as the installer left them, and the evidence is
  there.
- Do not retry a failed reinstall in a loop: the second failure says
  nothing the first did not, and each run is a reboot.
- Do not reboot a server that an installation of FreeBSD left in the
  UMP FreeBSD rescue system after a failure: it runs from memory, and
  the disks may hold nothing that starts.
- Do not edit `state.yaml` or a host file to make a check pass.
