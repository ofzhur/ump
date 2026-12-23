package provider

import (
	"context"
	"io"
	"time"

	"github.com/ofzhur/ump/internal/profile"
)

// CapRescue is implemented by providers whose machines can boot a rescue
// system that UMP reaches over SSH (see Rescue).
const CapRescue Capability = "rescue"

// PublicKey is an SSH public key to put into the rescue system, or to
// register at the account (KeyRegistrar).
type PublicKey struct {
	// Name is used when the key has to be registered at the provider.
	Name string
	// Data is the authorized_keys line: type, base64 blob, comment.
	Data string
	// Fingerprint is the MD5 fingerprint in colon-hex form, which is how
	// the providers identify registered keys. When it is empty, the
	// providers that keep keys (Hetzner Robot and Cloud) work it out
	// from Data.
	Fingerprint string
}

// RescueOptions configure the rescue system.
type RescueOptions struct {
	Keys []PublicKey
	// Identity is the path of UMP's private key, for a provider that sets
	// the rescue system up through a console gateway reached over SSH
	// (Linode's Lish).
	Identity string
	// NoReboot asks to only arm the rescue system for the next boot; a
	// provider whose rescue system starts with a reboot refuses it.
	NoReboot bool
	// Wait is how long the caller waits for the rescue system: a
	// provider that arms a boot of it (PXE) arms it for that long; zero
	// is the provider's default.
	Wait time.Duration
}

// RescueInfo describes an enabled rescue system.
type RescueInfo struct {
	// Address is where SSH answers once the machine booted the rescue
	// system; the machine's primary IPv4 unless the provider says otherwise.
	Address string `json:"address,omitempty"`
	// User is the login name in the rescue system.
	User string `json:"user,omitempty"`
	// Password is the password the provider issued, if any.
	Password string `json:"password,omitempty"`
	// Note is a provider hint for the operator, e.g. where a password went.
	Note string `json:"note,omitempty"`
	// Reboots is set when the provider reboots the machine into the
	// rescue system itself, so the caller must not reboot it again.
	Reboots bool `json:"reboots,omitempty"`
	// Ready is set when EnableRescue returns only once the rescue system
	// answers on SSH, so the caller must not wait for the machine to go
	// down first.
	Ready bool `json:"-"`
	// HostKeys are the fingerprints of the rescue system's SSH host keys
	// when the provider reports them, for the operator to compare: the
	// provider's name for the key type, a space and the fingerprint as
	// the provider gives it (Hetzner Robot: "ED25519 c1:e4:08:...").
	HostKeys []string `json:"host_keys,omitempty"`
	// HostKeyFingerprints are the same host keys read: each one's SSH
	// type, its fingerprint and the hash that made it, to check the
	// rescue system's host key against (CheckHostKey, HostKeyCallback).
	// Empty when the provider reports none (Hetzner Cloud).
	HostKeyFingerprints []HostKeyFingerprint `json:"host_key_fingerprints,omitempty" yaml:"host_key_fingerprints,omitempty"`
	// RegisteredKeys are the MD5 fingerprints, in colon-hex form, of the
	// keys of RescueOptions.Keys that this call registered at the
	// account (Hetzner Robot's key management, a Hetzner Cloud project's
	// SSH keys). A key the account had already is not among them: these
	// are the keys to pass to KeyRemover.RemoveKey. When EnableRescue
	// fails after it registered keys, it returns a RescueInfo with only
	// this field set, together with the error.
	RegisteredKeys []string `json:"registered_keys,omitempty" yaml:"registered_keys,omitempty"`
	// Arm is the network boot armed for the rescue system, which
	// RescueWaiter.WaitRescue waits for (PXE).
	Arm string `json:"arm,omitempty"`
	// Until is when an armed boot expires (PXE).
	Until *time.Time `json:"until,omitempty"`
}

// RegisteredOnly returns what an EnableRescue that failed returns with
// its error: nil, or a RescueInfo that names only the keys it registered
// before the failure (RescueInfo.RegisteredKeys).
func RegisteredOnly(fingerprints []string) *RescueInfo {
	if len(fingerprints) == 0 {
		return nil
	}
	return &RescueInfo{RegisteredKeys: fingerprints}
}

// Rescue is implemented by providers that can boot a machine into a
// rescue system. EnableRescue only arms it for the next boot; the caller
// reboots the machine. RescueEnabled says whether it is armed: an
// installation that shut the machine down to keep its data does not reset
// it otherwise.
type Rescue interface {
	Provider
	RescueEnabled(ctx context.Context, m Machine) (bool, error)
	EnableRescue(ctx context.Context, m Machine, opts RescueOptions) (*RescueInfo, error)
	DisableRescue(ctx context.Context, m Machine) error
}

// KeyRemover is implemented by providers that keep the SSH keys
// EnableRescue registers at the account (Hetzner Robot's key
// management, a Hetzner Cloud project's SSH keys), to remove one again.
// The keys stay there otherwise.
type KeyRemover interface {
	// RemoveKey removes the account's key with the key's MD5
	// fingerprint (its Fingerprint, else the fingerprint of its Data),
	// whoever registered it: EnableRescue uses a key the account has
	// already rather than registering it again, so pass only the keys
	// RescueInfo.RegisteredKeys names. A key the account does not have
	// is not an error. Remove a key only when no rescue system armed
	// with it is still to boot: whether one armed before keeps the key
	// is up to the provider.
	RemoveKey(ctx context.Context, key PublicKey) error
}

// KeyRegistrar is implemented by providers that keep the account's SSH
// keys, to be chosen for new servers and rescue systems (Hetzner Robot's
// key management, a Hetzner Cloud project's SSH keys), to register one
// without arming a rescue system.
type KeyRegistrar interface {
	// RegisterKey sees to it that the account has the key. A key it has
	// already, under whatever name, is found by its MD5 fingerprint (the
	// key's Fingerprint, else the fingerprint of its Data) and stays as
	// it is; credentials that may only read are enough for that. When
	// two callers register the same key at the same moment, both may
	// find it missing, and the provider refuses the second one (an
	// *APIError, HTTP 409): the account has the key then, and the next
	// call finds it.
	RegisterKey(ctx context.Context, key PublicKey) (RegisteredKey, error)
}

// RegisteredKey is a key as the provider has it.
type RegisteredKey struct {
	// Name is the name the provider has for the key: the one it was
	// registered under before, or PublicKey.Name, with part of the
	// fingerprint added when that name was taken (Hetzner Cloud).
	Name string
	// Fingerprint is the MD5 fingerprint in lower-case colon-hex form,
	// as ssh.FingerprintLegacyMD5 makes it.
	Fingerprint string
	// Created is set when this call registered the key.
	Created bool
}

// RescueWaiter is implemented by providers whose rescue system says when
// it is up (PXE: it reports in to the PXE server), so the caller waits
// for that, not for an SSH port, and needs no Power: the machine
// boots the rescue system at its next boot, which the caller asks for
// over SSH or of the operator. WaitRescue returns where the rescue
// system answers, for this session only (an address it was given at
// boot), and its SSH host keys (type and key) to pin for the session;
// it writes what it learns meanwhile to progress, a line each, and
// ends with the context. When it gives up it disarms the boot.
type RescueWaiter interface {
	WaitRescue(ctx context.Context, m Machine, info *RescueInfo, progress io.Writer) (address string, hostKeys []string, err error)
}

// Uplinker is implemented by providers that know the uplink the
// installed system configures (PXE: pxe.yaml's network of the machine),
// which then goes into the installer's specification instead of what
// the rescue system has.
type Uplinker interface {
	Uplink(ctx context.Context, m Machine) (*profile.UplinkSpec, error)
}

// Hostnamer is implemented by providers that know the hostname of a
// machine's systems when it is not its name (PXE: pxe.yaml's
// hostname, its rescue system's too), which an installation takes
// unless told otherwise.
type Hostnamer interface {
	Hostname(m Machine) string
}

// StockInstall is the result of StockInstaller.InstallStock.
type StockInstall struct {
	// Image is the provider's image that was installed.
	Image string
	// Address is where SSH answers once the machine runs it.
	Address string
	// Wait is how long the machine may take to let UMP in after the
	// call returned; zero means the caller's default.
	Wait time.Duration
	// Keys says which keys root takes on the new system when they are
	// not UMP's (the provider re-adds the keys the machine was created
	// with); empty means UMP's.
	Keys string
}

// StockInstaller is implemented by providers that can put one of their
// own stock Linux images on a machine with UMP's key for root (or, where
// the provider takes no key, the keys the machine was created with),
// which erases the machine. It is the way in for machines whose rescue system
// takes no key, or whose provider has none, when the running system
// does not let UMP in: ump server reinstall, which erases the machine
// anyway, may use it; nothing else may.
type StockInstaller interface {
	InstallStock(ctx context.Context, m Machine, keys []PublicKey) (*StockInstall, error)
}

// DiskBooter is implemented by providers that boot a machine with their
// own kernel or boot loader unless told otherwise (Linode's GRUB 2 mode
// reads the configuration from a bare file system). A system ump
// installed brings its own boot loader on partitioned disks, so after an
// installation the machine is switched to boot from its disks. The
// switch takes effect with a reboot through the provider's API, not
// with one from inside the machine.
type DiskBooter interface {
	BootFromDisk(ctx context.Context, m Machine) error
}

// KeylessRescue is implemented by providers whose rescue system, for some
// machines, cannot be given an SSH key (the password goes by mail), so
// that the caller can say so before enabling it.
type KeylessRescue interface {
	// RescueTakesNoKey reports whether the machine's rescue system can
	// only be entered with a password UMP does not get.
	RescueTakesNoKey(m Machine) bool
}

// IdentityRescue is implemented by providers whose rescue system is set
// up with UMP's private key file (RescueOptions.Identity: Linode's,
// through the Lish console), so that a caller that has no such file (a
// program using the installation library) can refuse before it arms
// one.
type IdentityRescue interface {
	// RescueNeedsIdentity reports whether EnableRescue needs
	// RescueOptions.Identity for the machine.
	RescueNeedsIdentity(m Machine) bool
}

// RescueHostKeyReporter is implemented by providers that report the host
// keys of the rescue system when they arm it
// (RescueInfo.HostKeyFingerprints: Hetzner Robot), so that a caller
// knows before the arm whether it will have them to check the rescue
// system's key against.
type RescueHostKeyReporter interface {
	// ReportsRescueHostKeys reports whether EnableRescue reports the
	// host keys of the machine's rescue system.
	ReportsRescueHostKeys(m Machine) bool
}

// RescueRebooter is implemented by providers that reboot some machines
// into their rescue system as they arm it (RescueInfo.Reboots: OVHcloud's
// instances, Linode), so that a caller that has to shut the running system
// down first knows before the arm that nothing comes between the two.
type RescueRebooter interface {
	// RescueReboots reports whether EnableRescue reboots the machine.
	RescueReboots(m Machine) bool
}

// DiskRescue is implemented by providers some of whose machines run their
// rescue system from a disk of its own (OVHcloud's instances: the rescue
// image is the first disk then, and the instance's own the second). From
// inside such a system looks like the machine's own, which runs from a disk
// too. Every other rescue system that takes a key runs in memory, and a
// system that runs from a disk is not taken for one. (OVHcloud's VPS have one
// on a disk as well; ump's key does not get in there.)
type DiskRescue interface {
	// InDiskRescue reports whether the machine runs such a rescue system
	// now: its own system has ended by then. An arm that is under way is no
	// yes. It is false, without a question to the provider, for a machine
	// whose rescue system runs in memory, or takes no key.
	InDiskRescue(ctx context.Context, m Machine) (bool, error)
}

// Preflight is implemented by providers whose settings can stand in the
// way of a rescue system or an installation, such as a firewall at the
// provider. Preflight returns one warning per finding, none when nothing
// stands in the way.
type Preflight interface {
	Preflight(ctx context.Context, m Machine) ([]string, error)
}

// InstallChecker is implemented by providers whose settings can keep a
// new system from ever starting (PXE: a machine that boots UMP's rescue
// system at every boot). CheckInstall says why, nil when nothing does;
// ump refuses the installation before it asks.
type InstallChecker interface {
	CheckInstall(ctx context.Context, m Machine) error
}
