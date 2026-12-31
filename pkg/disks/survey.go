// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package disks

// Format is the form of a Survey that this package writes and reads. A
// Survey with another one counts as "not looked at".
const Format = 1

// Where a look was made from (Survey.From).
const (
	FromRunning = "running"
	FromRescue  = "rescue"
	// FromDisks: only the disks were asked for (Options.DisksOnly), in one of
	// the two.
	FromDisks = "disks"
)

// The most disks and things that a Survey lists one by one. Over that it
// says how many there are and lists none (Survey.TooMany).
const (
	maxDisks  = 64
	maxThings = 512
)

// Survey is what a look found.
type Survey struct {
	// Format is 1.
	Format int `json:"format"`
	// From is the system that the look ran in: running, rescue; or disks,
	// where it asked for nothing but these.
	From string `json:"from"`
	// Root says that the look read the disks as root. Without it only what
	// every user can see is here, and Word is not-looked.
	Root bool `json:"root"`
	// InMemory says that the / of the system that answered is in memory: it is
	// a rescue system, and not the one on the disks, whose kernel may name them
	// otherwise. It is not in the JSON.
	InMemory bool `json:"-"`
	// Boot identifies the boot: the names of devices are good for this
	// one only.
	Boot string `json:"boot"`
	// Uptime is in seconds.
	Uptime int64 `json:"uptime"`
	// Machine is what the firmware says about the machine.
	Machine Machine `json:"machine"`
	// Arch is amd64 or arm64, else what the kernel calls it.
	Arch string `json:"arch"`
	// Firmware is uefi or bios.
	Firmware string `json:"firmware"`
	// Systems are the operating systems found: the one that runs, or from
	// a rescue system every one on the disks.
	Systems []System `json:"systems"`
	// Disks are the disks, at most 64.
	Disks []Disk `json:"disks"`
	// Things are what lies on them, at most 512, from the bottom up.
	Things []Thing `json:"things"`
	// Groups hold things together that only work as a whole.
	Groups []Group `json:"groups"`
	// Notes are what could not be told, and what is odd.
	Notes []Note `json:"notes"`
	// TooMany is the number of things when they are over the limit: Things
	// and Groups are empty then (and Disks, when there are over 64).
	TooMany int `json:"too_many,omitempty"`
}

// Machine is what the firmware (DMI) says about the machine, without
// placeholders such as "To be filled by O.E.M.".
type Machine struct {
	Vendor  string `json:"vendor,omitempty"`
	Product string `json:"product,omitempty"`
	Serial  string `json:"serial,omitempty"`
	UUID    string `json:"uuid,omitempty"`
}

// System is an operating system on the disks.
type System struct {
	// Name is the name with the version: "Debian 13".
	Name string `json:"name"`
	// ID and Version are those of its os-release.
	ID      string `json:"id,omitempty"`
	Version string `json:"version,omitempty"`
	// HostName is the name it has or gives itself.
	HostName string `json:"host_name,omitempty"`
	// Root is the key of the thing with its root file system; empty when
	// that is none of the things.
	Root string `json:"root,omitempty"`
	// Running says that it is the system that answered.
	Running bool `json:"running"`
	// Subvol is the subvolume that its root is, on a btrfs, without a slash
	// before it; empty when it is the whole file system.
	Subvol string `json:"subvol,omitempty"`
	// Mounts are the lines of its fstab that name a device.
	Mounts []SystemMount `json:"mounts,omitempty"`
	// Scratch are the keys of the things that it makes anew at each start,
	// with a random key: encrypted swap and /tmp.
	Scratch []string `json:"scratch,omitempty"`
	// ScratchNames are the names of others of that sort, for which the look
	// could not tell what they stand for: the names that the system's own
	// kernel gives to disks say nothing in another system.
	ScratchNames []string `json:"scratch_names,omitempty"`
}

// Identity is one of the names by which a disk or a thing is known again.
type Identity struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

// The kinds of identities: of disks, of the contents of things, and of
// their place. A physical volume of LVM has its own UUID and that of its
// group, which the other physical volumes of the group have too.
const (
	IDSerialNVMe = "serial-nvme"
	IDSerialVPD  = "serial-vpd"
	IDSerialUdev = "serial-udev"
	IDNAA        = "wwid-naa"
	IDEUI        = "wwid-eui"
	IDNGUID      = "wwid-nguid"
	IDUUID       = "wwid-uuid"
	IDNamespace  = "nsid"
	IDTable      = "table"

	IDFS          = "fs"
	IDLUKS        = "luks"
	IDVolume      = "lv"
	IDGroup       = "vg"
	IDPV          = "pv"
	IDArray       = "md"
	IDBtrfsDevice = "btrfs-dev"

	IDPartition = "part"
	IDStart     = "start"
)

// The kinds of disks.
const (
	DiskNVMe    = "nvme"
	DiskSSD     = "ssd"
	DiskHDD     = "hdd"
	DiskVolume  = "volume"
	DiskUSB     = "usb"
	DiskVirtual = "virtual"
	DiskRAID    = "raid-controller"
)

// Why ump installs on no such disk (Disk.Unusable).
const (
	UnusableMultipath = "multipath"
	UnusableFirmware  = "firmware RAID"
)

// Disk is a disk of the server.
type Disk struct {
	// Key stands for the disk within this survey. It is made of the
	// disk's strongest identity and its size, so it is the same in other
	// looks. For a disk without any identity it is made of the kernel's
	// name and is good for this boot only: use SameDisk to find a disk
	// again.
	Key string `json:"key"`
	// Name is the kernel's, for this boot: nvme0n1.
	Name  string `json:"name"`
	Model string `json:"model,omitempty"`
	// IDs are all the disk is known by.
	IDs  []Identity `json:"ids"`
	Size int64      `json:"size"`
	// Kind is nvme, ssd, hdd, volume, usb, virtual or raid-controller.
	Kind     string `json:"kind"`
	ReadOnly bool   `json:"read_only"`
	// SeenAs are further names of what is the same disk, at most 16.
	SeenAs []string `json:"seen_as,omitempty"`
	// Unusable says why ump does not install on it: "multipath",
	// "firmware RAID"; empty otherwise.
	Unusable string `json:"unusable,omitempty"`
	// Word is the word (Survey.Word) for this disk alone.
	Word string `json:"word"`
	// Samples is the checksum of the samples of a disk without a
	// signature and without a partition table; empty when one of them
	// could not be read, or the server has no sha256sum.
	Samples string `json:"samples,omitempty"`
	// Table is the GUID of its partition table (GPT).
	Table string `json:"table,omitempty"`
	// Links are its paths below /dev/disk/by-id and /dev/disk/by-path, as
	// udev has them in this look, without those that another disk of the
	// survey has too. They are not in the JSON of a survey, and none is there
	// where the system has no udev or more than 64 disks.
	Links []string `json:"-"`
	// sole is, for a disk with SeenAs, the serial number that the kernel has of
	// it, where no other disk of the survey has the same: some makers give every
	// NVMe drive of a series one EUI-64 or NGUID, and newer kernels leave that
	// out (Same).
	sole string
}

// The kinds of things.
const (
	KindPartition = "partition"
	KindArray     = "array"
	KindVolume    = "volume"
	KindContainer = "container"
	KindSnapshot  = "snapshot"
	KindWholeDisk = "whole-disk"
)

// HoldsBytes is Thing.Holds of a thing that holds something which nothing
// here knows, or which could not be read.
const HoldsBytes = "bytes"

// The roles of things.
const (
	// RoleSystem: the root file system of a system.
	RoleSystem = "system"
	// RoleBoot: what the machine starts from.
	RoleBoot = "boot"
	RoleSwap = "swap"
	// RoleData: a file system that is none of these, or anything else
	// with a name.
	RoleData = "data"
	// RoleClosed: nothing could look into it. It counts as data.
	RoleClosed = "closed"
	// RoleCarrier: other things of the survey, or a group, lie on it.
	RoleCarrier = "carrier"
	// RoleEmpty: nothing is on it.
	RoleEmpty = "empty"
)

// Thing is something that lies on the disks and can be lost with them.
type Thing struct {
	// Key is t1, t2 …: good within one survey.
	Key string `json:"key"`
	// On are the keys of what it lies on: disks or other things.
	On []string `json:"on"`
	// Kind is partition, array, volume, container, snapshot or
	// whole-disk.
	Kind string `json:"kind"`
	// Name is sda1, data/pg, md0.
	Name string `json:"name"`
	// Contents are the identities of what is in it, Place those of where
	// it is.
	Contents []Identity `json:"contents,omitempty"`
	Place    []Identity `json:"place,omitempty"`
	// Holds is what is in it: ext4, xfs, LVM2_member …, "bytes" when that
	// is not known, empty when it is nothing.
	Holds string `json:"holds"`
	Label string `json:"label,omitempty"`
	// Start and Size are in bytes; Used is -1 when it is not known.
	Start int64 `json:"start"`
	Size  int64 `json:"size"`
	Used  int64 `json:"used"`
	// At are the places where it is mounted now, then those where a
	// system's fstab mounts it.
	At      []string `json:"at,omitempty"`
	Mounted bool     `json:"mounted"`
	// Written is how many seconds ago it was last written to, by the
	// server's clock: known of an ext file system that is not mounted.
	// For one that is mounted it is 0 when something was written during
	// the look. Otherwise it is -1, which means not known, not never.
	Written int64 `json:"written"`
	// Role is system, boot, swap, data, closed, carrier or empty.
	Role string `json:"role"`
	// Inactive says that it is a volume or an array that is not active:
	// its identity is known, and nothing could look into it.
	Inactive bool `json:"inactive,omitempty"`
	// Needs are the keys of what it needs elsewhere: the journal or the
	// LUKS header on another device, the volume with its key file.
	Needs []string `json:"needs,omitempty"`
	// Folders are, on the root of a system, the known data folders and the
	// places where more of the root's file system is mounted that hold
	// more than a system alone puts there, and with Options.Folders also
	// the largest others, two levels deep.
	Folders []Folder `json:"folders,omitempty"`
}

// Folder is a folder on a system's root file system.
type Folder struct {
	Path string `json:"path"`
	// Size is -1 when it could not be measured whole.
	Size int64 `json:"size"`
	// Data says that it counts as data for the word. /usr and the like,
	// which are only there with Options.Folders, do not.
	Data bool `json:"data"`
}

// The kinds of groups.
const (
	GroupLVM    = "lvm"
	GroupArray  = "md"
	GroupBtrfs  = "btrfs"
	GroupZFS    = "zfs"
	GroupBcache = "bcache"
	GroupCeph   = "ceph"
)

// Group is a set of things that stays whole or goes whole.
type Group struct {
	// Kind is lvm, md, btrfs, zfs, bcache or ceph.
	Kind string `json:"kind"`
	Name string `json:"name"`
	UUID string `json:"uuid,omitempty"`
	// Level is that of an array: raid1.
	Level string `json:"level,omitempty"`
	// Size and Free are in bytes; -1 when they are not known.
	Size int64 `json:"size"`
	Free int64 `json:"free"`
	// Disks are the keys of the disks it lies on.
	Disks []string `json:"disks"`
	// Members are the keys of the things that it consists of, and of
	// those that it holds.
	Members []string `json:"members"`
	// Missing is how many of its disks are not here.
	Missing int `json:"missing"`
}

// The codes of notes.
const (
	// NoteLimit: the look did not end in its time, so there may be more.
	NoteLimit = "limit"
	// NoteNotRoot: the look did not run as root.
	NoteNotRoot = "not-root"
	// NoteTooMany: what is there is over the limit of a survey.
	NoteTooMany = "too-many"
	// NoteLocked: encrypted and not opened.
	NoteLocked = "locked"
	// NoteBytes: bytes that no signature explains, or several do.
	NoteBytes = "bytes"
	// NoteUnread: it could not be read, or not whole, or the metadata of
	// the volume group that it is a part of is missing or damaged.
	NoteUnread = "unread"
	// NoteClosed: a volume or an array that is not active.
	NoteClosed = "closed"
	// NoteTool: the server lacks the program that could look into it.
	NoteTool = "tool"
	// NoteUnlisted: the physical volumes, the groups or the volumes of LVM
	// could not be listed, so there may be more.
	NoteUnlisted = "unlisted"
	// NoteUsed: how much a system's root holds is not known, or a boot
	// partition of more than 10 GiB.
	NoteUsed = "used"
	// NoteTable: a partition table, and nothing in it.
	NoteTable = "table"
	// NoteUnused: a disk is a physical volume of LVM, and no volume group
	// uses it.
	NoteUnused = "unused"
	// NoteMissing: a part of a group, or what something needs, is not
	// here, or a ZFS pool is not whole.
	NoteMissing = "missing"
	// NoteApart: the disks of a mirror are all here, and not all of them in
	// step: one may hold what the others have not. Where the system that runs
	// has mounted something of it, the note is NoteMissing.
	NoteApart = "apart"
	// NoteTwice: one disk under several names.
	NoteTwice = "twice"
	// NoteClone: two things with the same identity on different disks.
	NoteClone = "clone"
	// NoteAside: a disk that is never chosen by itself holds something.
	NoteAside = "aside"
	// NoteCut: a list of the server was longer than is read.
	NoteCut = "cut"
	// NoteMore: there are further notes.
	NoteMore = "more"
)

// Note says in words what could not be told about a thing or a disk, or
// what is odd about it.
type Note struct {
	Code string `json:"code"`
	Text string `json:"text"`
	// Key is the thing or the disk; empty when it is the whole look.
	Key string `json:"key,omitempty"`
}

// hidden says whether a disk is never chosen by itself: a volume of the
// provider, a USB disk, a read-only one. What is on it does not decide the
// server's word.
func (d *Disk) hidden() bool {
	return d.ReadOnly || d.Kind == DiskVolume || d.Kind == DiskUSB
}

// id returns the value of the first identity of a kind.
func id(ids []Identity, kind string) string {
	for _, i := range ids {
		if i.Kind == kind {
			return i.Value
		}
	}
	return ""
}
