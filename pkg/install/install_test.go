// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	iinst "github.com/ofzhur/ump/internal/install"
	iprof "github.com/ofzhur/ump/internal/profile"
	iprov "github.com/ofzhur/ump/internal/provider"
	"github.com/ofzhur/ump/pkg/profile"
	"github.com/ofzhur/ump/pkg/provider"
)

func TestInstallThroughTheProvider(t *testing.T) {
	s := newSetup(t)
	cp, err := Start(s.in)
	if err != nil {
		t.Fatal(err)
	}
	if cp.Step != StepEnterProviderRescue || cp.Way != WayProvider || cp.Address != machineIP || cp.Server != "fake/1" {
		t.Fatalf("start: %+v", cp)
	}
	if err := Run(context.Background(), s.in, &cp); err != nil {
		t.Fatalf("run: %v\n%s", err, s.lines())
	}
	if cp.Step != StepDone || cp.Started {
		t.Errorf("end: %+v", cp)
	}
	// every side effect once, in order, each after its record
	if got := strings.Join(s.m.effects, ","); got != "arm,reset,entry,install,disarm,reboot" {
		t.Errorf("effects: %s", got)
	}
	// what the steps learned
	if cp.ImageVersion != "2026.12.01" || cp.User != "root" || cp.System == nil || cp.System.Name != "Ubuntu 26.04 LTS" || cp.System.Root != "/dev/mapper/vg0-root" || cp.System.Admin != "ump" || cp.System.Facts["image_version"] != "2026.11.01" || cp.System.Facts["interfaces"] != "eth0=52:54:00:12:34:56" {
		t.Errorf("learned: %+v %+v", cp, cp.System)
	}
	keys := []string{cp.HostKeys.Running, cp.HostKeys.Rescue, cp.HostKeys.Image, cp.HostKeys.System}
	for i, k := range keys {
		if k == "" || slices.Index(keys, k) != i {
			t.Errorf("host keys not pinned apart: %+v", cp.HostKeys)
			break
		}
	}
	if cp.HostKeys.System != hostKeyLine(s.m.hostKeys[stInstalled].PublicKey()) || cp.HostKeys.Running != hostKeyLine(s.m.hostKeys[stRunning].PublicKey()) {
		t.Errorf("host keys: %+v", cp.HostKeys)
	}
	if cp.Rescue == nil || !cp.Rescue.WasUp || len(cp.Rescue.RegisteredKeys) != 1 || len(cp.Rescue.HostKeyFingerprints) != 2 {
		t.Errorf("rescue: %+v", cp.Rescue)
	}
	// every system shows keys of two types: the Ed25519 one was pinned,
	// and asked for again each time
	for name, k := range map[string]string{"running": cp.HostKeys.Running, "rescue": cp.HostKeys.Rescue, "image": cp.HostKeys.Image, "system": cp.HostKeys.System} {
		if !strings.HasPrefix(k, "ssh-ed25519 ") {
			t.Errorf("host key %s: %s", name, k)
		}
	}
	// the rescue image got the keys, the installation's first, the
	// hostname and the image's URL
	if len(s.m.entries) != 1 || !strings.Contains(s.m.entries[0], "-u https://ump.example.net/dl/rescue -H web-01 -K '"+hostKeyLine(s.key.PublicKey())+"' -K 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFMuCiD2rTA/oSMVg0nhlB+wcM4K0BBRvt44SxPJz6W2 ops@example'") || strings.HasPrefix(s.m.entries[0], "sudo") {
		t.Errorf("entry: %v", s.m.entries)
	}
	// the installer got the specification with the storage and the
	// private networks
	var spec profile.Spec
	if err := json.Unmarshal(s.m.spec, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Storage != "https://ump.example.net/dl" || spec.Hostname != "web-01" || len(spec.Network.PrivateNetworks) != 1 || spec.Network.Private == nil || spec.Network.Private.Address != "10.0.0.5" {
		t.Errorf("spec: %s", s.m.spec)
	}
	if s.in.Spec.Storage != "" || s.in.Spec.Network.Private != nil {
		t.Errorf("the caller's specification was changed: %+v", s.in.Spec)
	}
	// the progress: ump's own messages and the scripts' "==> " lines
	lines := s.lines()
	for _, want := range []string{
		"enter-provider-rescue: Arming the provider's rescue system of web-01.",
		"enter-provider-rescue: Resetting web-01 into the provider's rescue system.",
		"enter-provider-rescue: Waiting for SSH on 203.0.113.10 to go down (up to 200ms).",
		"load-image: Loading UMP's rescue image from https://ump.example.net/dl/rescue on web-01.",
		"load-image: ==> verifying checksums",
		"wait-image: UMP's rescue system on 203.0.113.10 is up after",
		"run-installer: Installing ubuntu-26.04 on web-01 as web-01.",
		"run-installer: ==> partitioning /dev/nvme0n1",
		"run-installer: ==> done",
		"boot-from-disks: Telling the provider to start web-01 from its disks.",
		"reboot: Rebooting web-01 into ubuntu-26.04.",
		"verify: web-01 is up after",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("progress lacks %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "booting into the UMP rescue system; reconnect") == false {
		t.Errorf("progress lacks the jump:\n%s", lines)
	}
	if !strings.Contains(s.output.String(), "==> unpacking ubuntu-26.04\n") {
		t.Errorf("output: %q", s.output.String())
	}
	// a record before each side effect, and one at each step's end
	var steps []string
	for _, r := range s.records {
		steps = append(steps, fmt.Sprintf("%s/%s/%v", r.Step, r.Phase, r.Started))
	}
	want := "enter-provider-rescue/arm/true,enter-provider-rescue/reset/false,enter-provider-rescue/reset/true,enter-provider-rescue/wait/true,load-image//false,load-image//true,wait-image//false,run-installer//false,run-installer//true,boot-from-disks//false,boot-from-disks//true,reboot//false,reboot//true,verify//false,done//false"
	if got := strings.Join(steps, ","); got != want {
		t.Errorf("records:\n%s\nwant\n%s", got, want)
	}
	s.noSecrets()
}

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		name    string
		change  func(in *Installation)
		covered bool
		want    string
	}{
		{"FreeBSD", func(in *Installation) { in.Spec.OS = "freebsd-15.1" }, false, "FreeBSD (freebsd-15.1) installs in two steps"},
		{"ZFS", func(in *Installation) {
			in.Spec.Layout = &profile.Layout{Name: "zfs", Parts: []iprof.Part{{Type: "zfs"}}}
		}, false, "installs in two steps"},
		{"Talos with the partitions of another system", func(in *Installation) { in.Spec.OS = "talos-1.14" }, false, "Talos (talos-1.14) with a layout that is not its own: it takes one image part"},
		{"an image layout", func(in *Installation) {
			in.Spec.Layout = &profile.Layout{Name: "inline", Parts: []iprof.Part{{Type: "image"}}}
		}, false, "ubuntu-26.04 with a layout that takes a finished image, as Talos alone is installed"},
		{"a machine configuration for another system", func(in *Installation) { in.MachineConfig = []byte("version: v1alpha1\n") }, true, "install: a machine configuration (MachineConfig, NetworkFromConfig) is Talos's, and the specification's OS is ubuntu-26.04"},
		{"a network of one", func(in *Installation) { in.NetworkFromConfig = true }, true, "is Talos's, and the specification's OS is ubuntu-26.04"},
		{"a provider ID for another system", func(in *Installation) { in.ProviderID = "meshi://hetzner-robot/2345678" }, true, "install: a provider ID (ProviderID) goes into the machine configuration of Talos, and the specification's OS is ubuntu-26.04"},
		{"keep-data", func(in *Installation) { in.KeepData = true }, false, "keep-data"},
		{"keep-data layout", func(in *Installation) { in.Spec.Layout = &profile.Layout{Name: "keep-data"} }, false, "keep-data"},
		{"unattended", func(in *Installation) { in.Unattended = true }, false, "unattended installation"},
		{"jump host", func(in *Installation) { in.Machine.Jump = "jump.example.net"; in.Dial = nil }, false, "jump host"},
		{"no signer", func(in *Installation) { in.Signers = nil }, true, "no key to log in with"},
		{"no spec", func(in *Installation) { in.Spec = nil }, true, "no specification"},
		{"no hostname", func(in *Installation) { in.Spec.Hostname = "" }, true, "no hostname"},
		{"no address", func(in *Installation) { in.Machine.IPv4 = "" }, true, "no public address"},
		{"a prefix", func(in *Installation) { in.Machine.IPv4, in.Machine.IPv6 = "", "2001:db8::/64" }, true, "no single address"},
		{"storage with a password", func(in *Installation) { in.Storage = "https://user:" + plantedPassword + "@ump.example.net/dl" }, true, "storage URL https://ump.example.net/dl: it holds a user or a password"},
		{"storage ftp", func(in *Installation) { in.Storage = "ftp://ump.example.net/dl" }, true, "no http or https URL"},
		{"storage with a bare query", func(in *Installation) { in.Storage = "https://ump.example.net/dl?" }, true, "storage URL https://ump.example.net/dl: no query or fragment"},
		{"storage with a bare fragment", func(in *Installation) { in.Storage = "https://ump.example.net/dl#" }, true, "storage URL https://ump.example.net/dl: no query or fragment"},
		{"storage with a token in the query", func(in *Installation) { in.Storage = "https://ump.example.net/dl?token=" + plantedPassword }, true, "storage URL https://ump.example.net/dl: no query or fragment"},
		{"storage with a token in the fragment", func(in *Installation) { in.Storage = "https://ump.example.net/dl#" + plantedPassword }, true, "storage URL https://ump.example.net/dl: no query or fragment"},
		{"storage without a scheme", func(in *Installation) { in.Storage = "deploy:" + plantedPassword + "@ump.example.net/dl" }, true, "install: the storage URL is no http or https URL"},
		{"rescue image with a token in the query", func(in *Installation) { in.RescueImage = "https://ump.example.net/rescue?token=" + plantedPassword }, true, "rescue image: install: storage URL https://ump.example.net/rescue: no query or fragment"},
		{"rescue image with a token in the fragment", func(in *Installation) { in.RescueImage = "https://ump.example.net/rescue/#" + plantedPassword }, true, "rescue image: install: storage URL https://ump.example.net/rescue/: no query or fragment"},
		{"rescue image with a bare query", func(in *Installation) { in.RescueImage = "https://ump.example.net/rescue?" }, true, "no query or fragment"},
		{"rescue image with a password", func(in *Installation) {
			in.RescueImage = "https://deploy:" + plantedPassword + "@ump.example.net/rescue"
		}, true, "rescue image: install: storage URL https://ump.example.net/rescue: it holds a user or a password"},
		{"rescue image without a scheme", func(in *Installation) { in.RescueImage = "deploy:" + plantedPassword + "@ump.example.net/rescue" }, true, "rescue image: install: the storage URL is no http or https URL"},
		{"hostname with a newline", func(in *Installation) { in.Spec.Hostname = "web-01\n203.0.113.66 deb.debian.org" }, true, "the specification's hostname"},
		{"hostname with a space", func(in *Installation) { in.Spec.Hostname = "web 01" }, true, "the specification's hostname"},
		{"private network name with a newline", func(in *Installation) { in.Private[0].Network = "default\nadmin=evil" }, true, `private network 1: "default\nadmin=evil" is no network name`},
		{"private address with a newline", func(in *Installation) { in.Private[0].Address = "10.0.0.5\nadmin=evil" }, true, `private network default: address "10.0.0.5\nadmin=evil" is no IPv4 address in 10.0.0.0/24`},
		{"private address with a space", func(in *Installation) { in.Private[0].Address = "10.0.0.5 10.0.0.6" }, true, "is no IPv4 address in 10.0.0.0/24"},
		{"private address outside", func(in *Installation) { in.Private[0].Address = "10.0.1.5" }, true, `address "10.0.1.5" is no IPv4 address in 10.0.0.0/24`},
		{"private cidr IPv6", func(in *Installation) { in.Private[0].CIDR = "fd00::/64" }, true, `cidr "fd00::/64" is no IPv4 network`},
		{"private cidr with a newline", func(in *Installation) { in.Private[0].CIDR = "10.0.0.0/24\nx" }, true, "is no IPv4 network"},
		{"rescue version", func(in *Installation) { in.RescueVersion = "../x" }, true, "rescue image version"},
		{"admin without the key", func(in *Installation) {
			in.Spec.Users = []profile.User{{Name: "ops", Sudo: true, Keys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFMuCiD2rTA/oSMVg0nhlB+wcM4K0BBRvt44SxPJz6W2 ops"}}}
		}, true, "administrator ops of the specification has none of the installation's keys"},
		{"no admin", func(in *Installation) { in.Spec.Users = []profile.User{{Name: "web", Keys: []string{"x"}}} }, true, "no administrator"},
		{"bad key", func(in *Installation) { in.Keys = []provider.PublicKey{{Name: "broken", Data: "ssh-ed25519 nope"}} }, true, `key "broken"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSetup(t)
			c.change(s.in)
			_, err := Start(s.in)
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrNotCovered) == c.covered {
				t.Errorf("err = %v, want %q (not covered: %v)", err, c.want, !c.covered)
			}
			if err != nil && (strings.Contains(err.Error(), plantedPassword) || strings.Contains(err.Error(), "deploy")) {
				t.Errorf("the error holds the password or the user: %v", err)
			}
			if len(s.m.effects) != 0 {
				t.Errorf("effects: %v", s.m.effects)
			}
		})
	}
	// root alone is the administrator, when it has the key
	s := newSetup(t)
	s.in.Spec.Users = []profile.User{{Name: "root", Keys: []string{hostKeyLine(s.key.PublicKey())}}}
	if _, err := Start(s.in); err != nil {
		t.Errorf("root as the administrator: %v", err)
	}
}

// pxeProvider boots UMP's rescue system over the network.
type pxeProvider struct{ *fakeProvider }

func (pxeProvider) WaitRescue(ctx context.Context, m iprov.Machine, info *iprov.RescueInfo, progress io.Writer) (string, []string, error) {
	return "", nil, errors.New("no")
}

// stockProvider has no rescue system, and a stock installation.
type stockProvider struct{ p *fakeProvider }

func (s stockProvider) Type() string                        { return "stock" }
func (s stockProvider) Account() string                     { return "one" }
func (s stockProvider) Capabilities() []provider.Capability { return nil }
func (s stockProvider) InstallStock(ctx context.Context, m iprov.Machine, keys []iprov.PublicKey) (*iprov.StockInstall, error) {
	return nil, errors.New("no")
}

// keylessProvider's rescue system takes no key.
type keylessProvider struct{ *fakeProvider }

func (keylessProvider) RescueTakesNoKey(m provider.Machine) bool { return true }

// keylessStock's rescue system takes no key, and it has a stock
// installation.
type keylessStock struct{ keylessProvider }

func (keylessStock) InstallStock(ctx context.Context, m iprov.Machine, keys []iprov.PublicKey) (*iprov.StockInstall, error) {
	return nil, errors.New("no")
}

// lishProvider's rescue system is set up with a private key file, as
// Linode's is, and it has a stock installation.
type lishProvider struct{ *fakeProvider }

func (lishProvider) RescueNeedsIdentity(m provider.Machine) bool { return true }
func (lishProvider) InstallStock(ctx context.Context, m iprov.Machine, keys []iprov.PublicKey) (*iprov.StockInstall, error) {
	return nil, errors.New("no")
}

// silentProvider reports no host keys for its rescue system, as
// Hetzner Cloud and OVHcloud do.
type silentProvider struct{ *fakeProvider }

func (silentProvider) ReportsRescueHostKeys(provider.Machine) bool { return false }

// TestProviderWays: Start refuses a provider whose way in this version
// does not cover, before anything is asked or done, and
// EnterProviderRescue refuses it with a checkpoint made before.
func TestProviderWays(t *testing.T) {
	for _, c := range []struct {
		name    string
		prov    func(p *fakeProvider) provider.Provider
		covered bool
		want    string
	}{
		{"network boot", func(p *fakeProvider) provider.Provider { return pxeProvider{p} }, false, "boots UMP's rescue system over the network"},
		{"stock without rescue", func(p *fakeProvider) provider.Provider { return stockProvider{p} }, false, "the provider's stock installation"},
		{"stock, keyless rescue", func(p *fakeProvider) provider.Provider { return keylessStock{keylessProvider{p}} }, false, "the provider's stock installation"},
		{"rescue through a console", func(p *fakeProvider) provider.Provider { return lishProvider{p} }, false, "set up through a console with a private key file (Linode's Lish)"},
		{"keyless rescue", func(p *fakeProvider) provider.Provider { return keylessProvider{p} }, true, "takes no SSH key"},
		{"no rescue", func(p *fakeProvider) provider.Provider { return stockProvider{p}.withoutStock() }, true, "has no rescue system"},
		{"no reset", func(p *fakeProvider) provider.Provider { return rescueOnly{p} }, true, "cannot reset"},
		{"no host keys", func(p *fakeProvider) provider.Provider { return silentProvider{p} }, true, "reports no host keys for the rescue system of web-01, and the installation has no RescueHostKey to check one with; nothing was armed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSetup(t)
			cp, err := Start(s.in)
			if err != nil {
				t.Fatal(err)
			}
			s.in.Provider = c.prov(s.p)
			_, err = Start(s.in)
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrNotCovered) == c.covered {
				t.Errorf("start: err = %v, want %q (not covered: %v)", err, c.want, !c.covered)
			}
			if c.name == "no host keys" && !errors.Is(err, ErrNoHostKey) {
				t.Errorf("start: %v is no ErrNoHostKey", err)
			}
			// a checkpoint made before: refused all the same
			err = EnterProviderRescue(context.Background(), s.in, &cp)
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrNotCovered) == c.covered {
				t.Errorf("step: err = %v, want %q (not covered: %v)", err, c.want, !c.covered)
			}
			if len(s.m.effects) != 0 || len(s.records) != 0 {
				t.Errorf("effects %v, records %d", s.m.effects, len(s.records))
			}
		})
	}
	// a RescueHostKey makes a provider that reports no host keys a way in
	s := newSetup(t)
	s.in.Provider = silentProvider{s.p}
	s.in.RescueHostKey = ssh.InsecureIgnoreHostKey()
	if _, err := Start(s.in); err != nil {
		t.Errorf("no host keys, with RescueHostKey: %v", err)
	}
}

// noRescue is a provider with nothing but its name.
type noRescue struct{}

func (noRescue) Type() string                        { return "bare" }
func (noRescue) Account() string                     { return "one" }
func (noRescue) Capabilities() []provider.Capability { return nil }

func (s stockProvider) withoutStock() provider.Provider { return noRescue{} }

func TestRescueHostKeys(t *testing.T) {
	ctx := context.Background()
	// the provider reports another key than the rescue system shows: it
	// is not let in, and the wait says why
	s := newSetup(t)
	s.p.wrongKey = true
	s.in.Waits.Rescue = 300 * time.Millisecond
	cp, _ := Start(s.in)
	err := EnterProviderRescue(ctx, s.in, &cp)
	if !errors.Is(err, ErrWaited) || !errors.Is(err, provider.ErrHostKeyMismatch) {
		t.Errorf("another key: %v", err)
	}
	if cp.HostKeys.Rescue != "" || cp.Phase != PhaseWait {
		t.Errorf("another key: %+v", cp)
	}

	// a provider that reports no fingerprints, and no RescueHostKey:
	// refused before anything is armed
	s = newSetup(t)
	s.p.fingerprints = false
	if _, err := Start(s.in); !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "nothing was armed") || len(s.m.effects) != 0 {
		t.Errorf("no fingerprints: %v, %v", err, s.m.effects)
	}

	// a provider that says it reports them, and whose arm reports none:
	// disarmed before the reset
	s = newSetup(t)
	s.p.fingerprints, s.p.promises = false, true
	cp, _ = Start(s.in)
	err = EnterProviderRescue(ctx, s.in, &cp)
	if !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "the rescue system was disarmed, nothing was reset") {
		t.Errorf("no fingerprints after the arm: %v", err)
	}
	if got := strings.Join(s.m.effects, ","); got != "arm,disarm" || s.m.armed {
		t.Errorf("no fingerprints after the arm: effects %s", got)
	}
	if cp.Phase != "" || cp.Started || cp.Step != StepEnterProviderRescue {
		t.Errorf("no fingerprints after the arm: %+v", cp)
	}
	// the same at a provider whose arm reboots the server: the error
	// says that it rebooted
	s = newSetup(t)
	s.p.fingerprints, s.p.promises, s.p.reboots = false, true, true
	cp, _ = Start(s.in)
	err = EnterProviderRescue(ctx, s.in, &cp)
	if !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "the provider rebooted web-01 into its rescue system as it armed it, and the rescue system was disarmed again") || strings.Contains(err.Error(), "nothing was reset") {
		t.Errorf("no fingerprints after a rebooting arm: %v", err)
	}
	if got := strings.Join(s.m.effects, ","); got != "arm,reset,disarm" {
		t.Errorf("no fingerprints after a rebooting arm: effects %s", got)
	}
	// the same with a RescueHostKey: it is not taken in place of the
	// fingerprints a provider that reports them did not report
	s = newSetup(t)
	s.p.fingerprints, s.p.promises = false, true
	asked := false
	s.in.RescueHostKey = func(string, net.Addr, ssh.PublicKey) error {
		asked = true
		return nil
	}
	cp, err = Start(s.in)
	if err != nil {
		t.Fatal(err)
	}
	err = EnterProviderRescue(ctx, s.in, &cp)
	if !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "reports the host keys of its rescue systems, and reported none for the rescue system of web-01") || !strings.Contains(err.Error(), "the rescue system was disarmed, nothing was reset") {
		t.Errorf("no fingerprints after the arm, with RescueHostKey: %v", err)
	}
	if got := strings.Join(s.m.effects, ","); got != "arm,disarm" || s.m.armed || asked || s.p.resets != 0 {
		t.Errorf("no fingerprints after the arm, with RescueHostKey: effects %s, asked %v", got, asked)
	}
	// and a checkpoint that waits for such a rescue system is refused too
	cp.Phase, cp.Started, cp.Rescue = PhaseWait, true, &Rescue{}
	if err := EnterProviderRescue(ctx, s.in, &cp); !errors.Is(err, ErrNoHostKey) || asked {
		t.Errorf("waiting without fingerprints, with RescueHostKey: %v", err)
	}

	// no fingerprints, and a RescueHostKey that takes any key: the key of
	// the system that ran before is refused all the same, so a running
	// system that stays up is not taken for the rescue system
	s = newSetup(t)
	s.p.fingerprints = false
	s.in.RescueHostKey = ssh.InsecureIgnoreHostKey()
	s.m.resetTo = stRunning
	s.in.Waits.Rescue = 300 * time.Millisecond
	cp, _ = Start(s.in)
	// the running system takes the key as root too
	s.m.mu.Lock()
	s.m.allowLocked(stRunning, "root", s.key.PublicKey())
	s.m.mu.Unlock()
	err = EnterProviderRescue(ctx, s.in, &cp)
	if !errors.Is(err, ErrWaited) || !errors.Is(err, ErrLookAtServer) || errors.Is(err, ErrOwnSystem) || !strings.Contains(err.Error(), "still runs the system it ran before") || !strings.Contains(err.Error(), "look at the server, then start over, which arms the rescue system and resets the server again") || strings.Contains(err.Error(), "Checkpoint") {
		t.Errorf("the old system stays: %v", err)
	}
	// once the server is reset for real, the step started over goes on
	s.m.mu.Lock()
	s.m.resetTo = ""
	s.m.mu.Unlock()
	cp.Restart()
	if err := EnterProviderRescue(ctx, s.in, &cp); err != nil {
		t.Fatalf("started over: %v\n%s", err, s.lines())
	}
	if cp.Step != StepLoadImage || cp.HostKeys.Rescue != hostKeyLine(s.m.hostKeys[stRescue].PublicKey()) {
		t.Errorf("started over: %+v", cp)
	}
	if got := strings.Join(s.m.effects, ","); got != "arm,reset,disarm,arm,reset" || !strings.Contains(s.lines(), "The rescue system of web-01 was armed before; it is disarmed, to arm it with the installation's keys.") {
		t.Errorf("started over: effects %s", got)
	}
	s.noSecrets(err)

	// after the reset the server starts FreeBSD from its disks again, and
	// it did not answer before (no key to refuse it by): a person looks
	s = newSetup(t)
	s.p.fingerprints = false
	s.in.RescueHostKey = ssh.InsecureIgnoreHostKey()
	s.m.state, s.m.downDials, s.m.resetTo, s.m.runningOS = stDown, 1000, stRunning, "FreeBSD 14.3-RELEASE"
	s.m.mu.Lock()
	s.m.allowLocked(stRunning, "root", s.key.PublicKey())
	s.m.mu.Unlock()
	cp, _ = Start(s.in)
	err = EnterProviderRescue(ctx, s.in, &cp)
	if !errors.Is(err, ErrLookAtServer) || !errors.Is(err, ErrOwnSystem) || errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "after the reset FreeBSD answers at 203.0.113.10") || strings.Contains(err.Error(), "Checkpoint") || cp.HostKeys.Rescue != "" || cp.Step != StepEnterProviderRescue {
		t.Errorf("FreeBSD after the reset: %v, %+v", err, cp)
	}
}

func TestEnterProviderRescueFailures(t *testing.T) {
	ctx := context.Background()
	// the arm fails after it registered a key: the key is recorded
	s := newSetup(t)
	s.p.enableErr = &provider.APIError{Provider: "fake", Status: 409, Message: "conflict"}
	cp, _ := Start(s.in)
	err := EnterProviderRescue(ctx, s.in, &cp)
	if err == nil || !strings.Contains(err.Error(), "account one: ") || len(s.m.effects) != 0 {
		t.Errorf("arm refused: %v, %v", err, s.m.effects)
	}
	if last := s.last(); last.Rescue == nil || len(last.Rescue.RegisteredKeys) != 1 || last.Phase != PhaseArm || !last.Started {
		t.Errorf("arm refused: recorded %+v", last)
	}
	// resumed: the rescue system is not armed, so nothing is disarmed
	s.p.enableErr = nil
	if err := EnterProviderRescue(ctx, s.in, &cp); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.m.effects, ","); got != "arm,reset" || len(cp.Rescue.RegisteredKeys) != 2 {
		t.Errorf("resumed: %s, %v", got, cp.Rescue.RegisteredKeys)
	}

	// the provider refuses the reset: nothing was reset, the step may
	// send it again
	s = newSetup(t)
	s.p.resetErr = &provider.APIError{Provider: "fake", Status: 503, Message: "busy"}
	cp, _ = Start(s.in)
	err = EnterProviderRescue(ctx, s.in, &cp)
	if err == nil || !strings.Contains(err.Error(), "the rescue system is armed, but the reset failed") || cp.Phase != PhaseReset || cp.Started {
		t.Errorf("reset refused: %v, %+v", err, cp)
	}
	s.p.resetErr = nil
	if err := EnterProviderRescue(ctx, s.in, &cp); err != nil || s.p.resets != 1 {
		t.Errorf("reset refused, then sent: %v, %d", err, s.p.resets)
	}

	// no answer to the reset: it may have gone out, and is not sent again
	s = newSetup(t)
	s.p.resetErr = &provider.APIError{Provider: "fake", Status: 0, Message: "timeout"}
	cp, _ = Start(s.in)
	err = EnterProviderRescue(ctx, s.in, &cp)
	if err == nil || cp.Phase != PhaseReset || !cp.Started {
		t.Errorf("reset unanswered: %v, %+v", err, cp)
	}

	// a provider that reboots into its rescue system itself
	s = newSetup(t)
	s.p.reboots = true
	cp, _ = Start(s.in)
	if err := EnterProviderRescue(ctx, s.in, &cp); err != nil || s.p.resets != 0 || cp.Step != StepLoadImage {
		t.Errorf("rebooted by the provider: %v, %d, %+v", err, s.p.resets, cp)
	}
	if !strings.Contains(s.lines(), "The provider reboots web-01 into its rescue system itself.") {
		t.Errorf("rebooted by the provider:\n%s", s.lines())
	}

	// a server that answers nothing before: no wait for it to go down
	s = newSetup(t)
	s.m.state, s.m.downDials = stDown, 1000
	cp, _ = Start(s.in)
	if err := EnterProviderRescue(ctx, s.in, &cp); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s.lines(), "to go down") || cp.HostKeys.Running != "" {
		t.Errorf("down before:\n%s", s.lines())
	}
}

// toImage runs the installation up to the step.
func toStep(t *testing.T, s *setup, step Step) Checkpoint {
	t.Helper()
	cp, err := Start(s.in)
	if err != nil {
		t.Fatal(err)
	}
	for cp.Step != step {
		var run func(context.Context, *Installation, *Checkpoint) error
		switch cp.Step {
		case StepEnterProviderRescue:
			run = EnterProviderRescue
		case StepLoadImage:
			run = LoadImage
		case StepWaitImage:
			run = WaitImage
		case StepRunInstaller:
			run = RunInstaller
		case StepBootFromDisks:
			run = BootFromDisks
		case StepReboot:
			run = Reboot
		default:
			t.Fatalf("no step %s", step)
		}
		if err := run(context.Background(), s.in, &cp); err != nil {
			t.Fatalf("%s: %v", cp.Step, err)
		}
	}
	return cp
}

func TestLoadImageOutcomes(t *testing.T) {
	for _, c := range []struct {
		mode    string
		is      error
		want    string
		started bool
	}{
		{"memory", ErrNoMemory, "the rescue image does not fit the memory of 203.0.113.10: this machine has 900 MB of memory; the UMP rescue image needs 1400 MB to boot", false},
		{"noscript", ErrFetch, "203.0.113.10 could not fetch the entry script from https://ump.example.net/dl/rescue/kexec-into-rescue.sh (exit status 22): curl: (22) The requested URL returned error: 403; the server must reach the image's base URL", false},
		{"fail", ErrFailed, "loading the rescue image on 203.0.113.10 failed (exit status 1): download failed: https://ump.example.net/rescue/v/1999.01.01/amd64/manifest.json (HTTP 404)", false},
		{"nojump", ErrFailed, "the entry script on 203.0.113.10 ended without booting the rescue image", false},
		{"lost", ErrConnectionLost, "the connection to 203.0.113.10 ended before the rescue image was loaded", true},
	} {
		t.Run(c.mode, func(t *testing.T) {
			s := newSetup(t)
			cp := toStep(t, s, StepLoadImage)
			s.m.entry = c.mode
			err := LoadImage(context.Background(), s.in, &cp)
			if !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
			if cp.Step != StepLoadImage || cp.Started != c.started || s.last().Started != c.started {
				t.Errorf("checkpoint: %+v", cp)
			}
			// the step runs again once the cause is gone
			s.m.entry = ""
			if err := LoadImage(context.Background(), s.in, &cp); err != nil || cp.Step != StepWaitImage {
				t.Errorf("again: %v, %+v", err, cp)
			}
		})
	}
}

func TestRunInstallerOutcomes(t *testing.T) {
	for _, c := range []struct {
		mode    string
		is      error
		want    string
		started bool
	}{
		{"refuse", ErrRefused, "the installer stopped before anything was written to the disks (exit status 2): install.sh: no disk matches the layout lvm-raid1 (it needs 2, the machine has 1); the server stays in UMP's rescue system", false},
		{"missing", ErrFetch, "203.0.113.10 could not fetch the installer from https://ump.example.net/dl/install/install.sh (exit status 22); the server must reach the storage", false},
		{"fail", ErrFailed, "the installation on web-01 failed (exit status 1): install.sh: mkfs.ext4 /dev/vg0/root failed; the server stays in UMP's rescue system", true},
		{"fail4", ErrFailed, "the installation on web-01 failed (exit status 4); the server stays in UMP's rescue system", true},
		{"lost", ErrConnectionLost, "the connection to 203.0.113.10 ended during the installation; the server is in UMP's rescue system, and its disks may be written", true},
	} {
		t.Run(c.mode, func(t *testing.T) {
			s := newSetup(t)
			cp := toStep(t, s, StepRunInstaller)
			s.m.install = c.mode
			err := RunInstaller(context.Background(), s.in, &cp)
			if !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v\nwant %q", err, c.want)
			}
			if cp.Step != StepRunInstaller || cp.Started != c.started || s.last().Started != c.started || cp.Wrote != c.started || s.last().Wrote != c.started || cp.MayHaveWritten() != c.started {
				t.Errorf("checkpoint: %+v", cp)
			}
			// resumed while an installer still runs there: refused
			if c.started {
				s.m.stillRunning = true
				if err := RunInstaller(context.Background(), s.in, &cp); !errors.Is(err, ErrStillRunning) {
					t.Errorf("still running: %v", err)
				}
				s.m.stillRunning = false
			}
			s.m.install = ""
			if err := RunInstaller(context.Background(), s.in, &cp); err != nil || cp.Step != StepBootFromDisks {
				t.Errorf("again: %v, %+v", err, cp)
			}
			if c.started && !strings.Contains(s.lines(), "The installer of an earlier run on 203.0.113.10 is over; it runs again, from the start.") {
				t.Errorf("again:\n%s", s.lines())
			}
		})
	}
}

func TestRebootWays(t *testing.T) {
	ctx := context.Background()
	// a provider that boots its own kernel unless switched: switched,
	// and the reboot goes through the provider
	s := newSetup(t)
	s.in.Provider = diskBootProvider{s.p}
	if err := runAll(ctx, s); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.m.effects, ","); got != "arm,reset,entry,install,disarm,disk-boot,reset" {
		t.Errorf("disk boot: %s", got)
	}
	if s.last().DiskBoot != true {
		t.Errorf("disk boot: %+v", s.last())
	}

	// the reboot over SSH fails: the provider resets the server
	s = newSetup(t)
	s.m.sshReboot = "fail"
	if err := runAll(ctx, s); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.m.effects, ","); got != "arm,reset,entry,install,disarm,reset" || !strings.Contains(s.lines(), "The reboot over SSH failed; the provider resets web-01.") {
		t.Errorf("reboot fallback: %s\n%s", got, s.lines())
	}

	// UMP's rescue system refuses to run the reboot (its exec request is
	// answered no): no lost connection, so the provider resets the server
	s = newSetup(t)
	cp := toStep(t, s, StepReboot)
	s.m.mu.Lock()
	s.m.refuse = iinst.RebootCommand
	s.m.mu.Unlock()
	if err := Reboot(ctx, s.in, &cp); err != nil || cp.Step != StepVerify || s.p.resets != 2 || s.m.count("reboot") != 0 || !strings.Contains(s.lines(), "The reboot over SSH failed; the provider resets web-01.") {
		t.Errorf("reboot refused: %v, %+v, %d resets, %v", err, cp, s.p.resets, s.m.effects)
	}
	if err := Verify(ctx, s.in, &cp); err != nil || cp.Step != StepDone {
		t.Errorf("reboot refused, verify: %v, %+v", err, cp)
	}

	// the new system does not come: the wait says so
	s = newSetup(t)
	cp = toStep(t, s, StepVerify)
	s.m.mu.Lock()
	s.m.goDownLocked(stImage, 0)
	s.m.mu.Unlock()
	s.in.Waits.System = 200 * time.Millisecond
	err := Verify(ctx, s.in, &cp)
	if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "did not let ump in with the installation's keys within 200ms") || !strings.Contains(err.Error(), "UMP's rescue system") {
		t.Errorf("no new system: %v", err)
	}
}

// TestRebootStartedAlready: once the installer is done, somebody may start
// the server before the step does. The new system is not reset as it runs,
// also where it boots still, or has no host key of the image's type; the
// provider's rescue system is, for the server would stay in it.
func TestRebootStartedAlready(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name     string
		dials    int // that get no answer first
		ecdsa    bool
		recorded bool   // the new system's host key
		started  string // what runs then
		down     time.Duration
		want     string // effects after the installer
	}{
		{"it runs", 0, false, true, stInstalled, time.Minute, "disarm"},
		{"it boots", 3, false, true, stInstalled, time.Minute, "disarm"},
		{"a host key of another type", 0, true, true, stInstalled, 200 * time.Millisecond, "disarm"},
		{"the way is gone for a moment", 3, false, true, stImage, time.Minute, "disarm,reboot"},
		{"the provider's rescue system runs", 0, false, true, stRescue, time.Minute, "disarm,reset"},
		{"nothing answers", 1 << 30, false, true, "", 200 * time.Millisecond, "disarm,reset"},
		{"no host key was recorded", 0, false, false, stInstalled, time.Minute, "disarm,reset"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSetup(t)
			cp := toStep(t, s, StepReboot)
			s.in.Waits.Down = c.down
			s.m.mu.Lock()
			if c.ecdsa {
				s.m.hostKeys[stInstalled] = s.m.ecdsaKeys[stInstalled]
			}
			if c.recorded {
				cp.HostKeys.System = hostKeyLine(s.m.hostKeys[stInstalled].PublicKey())
			}
			s.m.goDownLocked(c.started, c.dials)
			s.m.mu.Unlock()
			if err := Reboot(ctx, s.in, &cp); err != nil || cp.Step != StepVerify {
				t.Fatalf("%v, step %s\n%s", err, cp.Step, s.lines())
			}
			got := strings.Join(s.m.effects, ",")
			if got != "arm,reset,entry,install,"+c.want {
				t.Errorf("effects: %s\n%s", got, s.lines())
			}
			if said := strings.Contains(s.lines(), "web-01 was started already."); said != (c.want == "disarm") {
				t.Errorf("lines:\n%s", s.lines())
			}
		})
	}
}

// runAll runs a setup's installation from the start.
func runAll(ctx context.Context, s *setup) error {
	cp, err := Start(s.in)
	if err != nil {
		return err
	}
	return Run(ctx, s.in, &cp)
}

func TestFromRunningSystem(t *testing.T) {
	s := newSetup(t)
	// the running system lets the installation in as ump, with sudo
	s.m.mu.Lock()
	s.m.allowLocked(stRunning, "ump", s.key.PublicKey())
	s.m.mu.Unlock()
	if _, err := FromRunningSystem(s.in, "ump", nil); err == nil {
		t.Errorf("no host key: no error")
	}
	cp, err := FromRunningSystem(s.in, "ump", s.m.hostKeys[stRunning].PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if cp.Step != StepLoadImage || cp.Way != WayDirect || cp.User != "ump" {
		t.Fatalf("checkpoint: %+v", cp)
	}
	if err := EnterProviderRescue(context.Background(), s.in, &cp); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("the provider's step on the direct way: %v", err)
	}
	if err := Run(context.Background(), s.in, &cp); err != nil {
		t.Fatalf("%v\n%s", err, s.lines())
	}
	if got := strings.Join(s.m.effects, ","); got != "entry,install,reboot" {
		t.Errorf("effects: %s", got)
	}
	if len(s.m.entries) != 1 || !strings.HasPrefix(s.m.entries[0], "sudo -n sh -c ") {
		t.Errorf("entry: %v", s.m.entries)
	}
	// another host key than the caller knows: refused
	s = newSetup(t)
	s.m.mu.Lock()
	s.m.allowLocked(stRunning, "root", s.key.PublicKey())
	s.m.mu.Unlock()
	cp, _ = FromRunningSystem(s.in, "", newSigner(t).PublicKey())
	if err := LoadImage(context.Background(), s.in, &cp); err == nil || !strings.Contains(err.Error(), "does not let the installation in as root") || len(s.m.effects) != 0 {
		t.Errorf("another host key: %v", err)
	}
}

// TestFromRunningSystemRefused: the running system on the direct way is
// asked whether the jump can start there, and refused before anything
// is changed when it cannot; a script that fails without a line of its
// own says what the server said.
func TestFromRunningSystemRefused(t *testing.T) {
	ctx := context.Background()
	direct := func(t *testing.T, user string) (*setup, Checkpoint) {
		s := newSetup(t)
		s.m.mu.Lock()
		s.m.allowLocked(stRunning, user, s.key.PublicKey())
		s.m.mu.Unlock()
		cp, err := FromRunningSystem(s.in, user, s.m.hostKeys[stRunning].PublicKey())
		if err != nil {
			t.Fatal(err)
		}
		return s, cp
	}
	for _, c := range []struct {
		name, user, os string
		noSudo         bool
		want           string
	}{
		{"sudo asks a password", "ubuntu", "", true, "the running system on 203.0.113.10 lets the installation in as ubuntu, who is not root and has no sudo that asks no password; nothing was changed"},
		{"FreeBSD", "root", "FreeBSD 14.3-RELEASE", false, "the running system on 203.0.113.10 is FreeBSD, and no kexec leads from it into UMP's rescue system; nothing was changed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, cp := direct(t, c.user)
			s.m.noSudo = c.noSudo
			if c.os != "" {
				s.m.runningOS = c.os
			}
			err := LoadImage(ctx, s.in, &cp)
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrFetch) {
				t.Errorf("err = %v\nwant %q", err, c.want)
			}
			if len(s.m.entries) != 0 || len(s.records) != 0 || cp.Started || cp.Step != StepLoadImage {
				t.Errorf("entries %v, records %d, %+v", s.m.entries, len(s.records), cp)
			}
		})
	}
	// the probe passes, and the script's sudo asks a password all the
	// same: the server's line is in the error
	s, cp := direct(t, "ubuntu")
	s.m.entry = "sudo"
	err := LoadImage(ctx, s.in, &cp)
	if !errors.Is(err, ErrFetch) || !strings.Contains(err.Error(), "(exit status 1): sudo: a password is required;") || cp.Started {
		t.Errorf("sudo in the script: %v, %+v", err, cp)
	}
}

// TestRunningPort: the running system's port (RunningPort) is dialled
// for that system alone; the provider's rescue system, UMP's and the new
// system answer on 22.
func TestRunningPort(t *testing.T) {
	ctx := context.Background()
	// the direct way
	s := newSetup(t)
	s.m.runningPort, s.in.RunningPort = 2222, 2222
	s.m.mu.Lock()
	s.m.allowLocked(stRunning, "root", s.key.PublicKey())
	s.m.mu.Unlock()
	cp, err := FromRunningSystem(s.in, "root", s.m.hostKeys[stRunning].PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, s.in, &cp); err != nil || cp.Step != StepDone {
		t.Fatalf("direct: %v, %+v\n%s", err, cp, s.lines())
	}
	// the provider's way: the running system's key is read on its port,
	// and its going down is awaited there
	s = newSetup(t)
	s.m.runningPort, s.in.RunningPort = 2222, 2222
	if err := runAll(ctx, s); err != nil {
		t.Fatalf("provider: %v\n%s", err, s.lines())
	}
	if last := s.last(); last.HostKeys.Running != hostKeyLine(s.m.hostKeys[stRunning].PublicKey()) || last.Rescue == nil || !last.Rescue.WasUp || !strings.Contains(s.lines(), "Waiting for SSH on 203.0.113.10 to go down") {
		t.Errorf("provider: %+v\n%s", last, s.lines())
	}
	// without it, the running system on another port is not reached
	s = newSetup(t)
	s.m.runningPort = 2222
	s.m.mu.Lock()
	s.m.allowLocked(stRunning, "root", s.key.PublicKey())
	s.m.mu.Unlock()
	cp, _ = FromRunningSystem(s.in, "root", s.m.hostKeys[stRunning].PublicKey())
	if err := LoadImage(ctx, s.in, &cp); err == nil || !strings.Contains(err.Error(), "does not let the installation in") || len(s.m.effects) != 0 {
		t.Errorf("no RunningPort: %v", err)
	}
}

func TestRescueVersion(t *testing.T) {
	s := newSetup(t)
	s.in.RescueVersion = "2026.12.01"
	s.in.RescueImage = "https://mirror.example.org/ump/rescue/"
	cp := toStep(t, s, StepRunInstaller)
	if !strings.Contains(s.m.entries[0], `d=$(mktemp -d) || exit 1; f="$d/kexec-into-rescue.sh"; `) || !strings.Contains(s.m.entries[0], "https://mirror.example.org/ump/rescue/kexec-into-rescue.sh -o") || !strings.Contains(s.m.entries[0], "-u https://mirror.example.org/ump/rescue/v/2026.12.01 ") {
		t.Errorf("entry: %s", s.m.entries[0])
	}
	if cp.ImageVersion != "2026.12.01" {
		t.Errorf("version: %+v", cp)
	}
	// another version answers: refused
	s = newSetup(t)
	s.in.RescueVersion = "2026.01.01"
	cp = toStep(t, s, StepWaitImage)
	if err := WaitImage(context.Background(), s.in, &cp); err == nil || !strings.Contains(err.Error(), "is version 2026.12.01, not 2026.01.01") {
		t.Errorf("another version: %v", err)
	}
}

// TestResume stops the installation at each record and after each side
// effect, as a program that dies there, and resumes from the last
// checkpoint it recorded, read back from its JSON: the installation
// ends, and no reset or reboot is sent twice. A step that cannot tell
// whether its side effect went out fails, and the program starts it
// over (Checkpoint.Restart) as a person would after a look at the
// server; until then nothing more happens. Once with a provider whose
// reset the installation sends, once with one whose arm reboots the
// server itself.
func TestResume(t *testing.T) {
	for _, reboots := range []bool{false, true} {
		name := "reset"
		if reboots {
			name = "reboots"
		}
		t.Run(name, func(t *testing.T) { testResume(t, reboots) })
	}
}

func testResume(t *testing.T, reboots bool) {
	// how many records and side effects a run has
	s := newSetup(t)
	s.p.reboots = reboots
	var fired atomic.Int32
	s.m.effect = func(string) { fired.Add(1) }
	if err := runAll(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	ticks := int(fired.Load()) + len(s.records)
	for kill := 1; kill <= ticks; kill++ {
		t.Run(fmt.Sprint(kill), func(t *testing.T) {
			s := newSetup(t)
			s.p.reboots = reboots
			ctx, die := context.WithCancel(context.Background())
			var mu sync.Mutex
			n, dead := 0, false
			var saved []byte
			tick := func(what string) {
				mu.Lock()
				defer mu.Unlock()
				n++
				if n == kill {
					dead = true
					die()
				}
			}
			record := s.in.Record
			s.in.Record = func(ctx context.Context, cp Checkpoint) error {
				mu.Lock()
				if dead {
					mu.Unlock()
					return errors.New("dead")
				}
				mu.Unlock()
				if err := record(ctx, cp); err != nil {
					return err
				}
				data, _ := json.Marshal(cp)
				mu.Lock()
				saved = data
				mu.Unlock()
				tick("record")
				return nil
			}
			s.m.effect = func(name string) { tick(name) }
			cp, err := Start(s.in)
			if err != nil {
				t.Fatal(err)
			}
			first := Run(ctx, s.in, &cp)
			if first == nil {
				// it died after its last record
				if kill != ticks || cp.Step != StepDone {
					t.Fatalf("the run did not die at %d: %+v", kill, cp)
				}
				return
			}
			// a new program reads the record and goes on
			s.m.effect = nil
			s.in.Record = record
			resumed, err := ParseCheckpoint(saved)
			if err != nil {
				t.Fatal(err)
			}
			at := fmt.Sprintf("%s/%s/%v", resumed.Step, resumed.Phase, resumed.Started)
			before := len(s.m.effects)
			err = Run(context.Background(), s.in, &resumed)
			restarted := false
			if errors.Is(err, ErrLookAtServer) {
				// a reset that was recorded and never sent, or an arm that
				// may have gone out: nothing more was done, and the program
				// starts the step over
				t.Logf("resumed at %s: %v; started over", at, err)
				if resumed.Step != StepEnterProviderRescue {
					t.Errorf("resumed at %s: a look at the server asked for at %s", at, resumed.Step)
				}
				if !errors.Is(err, ErrWaited) && len(s.m.effects) != before {
					t.Errorf("resumed at %s: the step did more before it failed: %v", at, s.m.effects[before:])
				}
				restarted = true
				resumed.Restart()
				err = Run(context.Background(), s.in, &resumed)
			}
			if err != nil {
				t.Fatalf("resumed at %s: %v\n%s", at, err, s.lines())
			}
			t.Logf("killed at %d, resumed at %s: effects %v", kill, at, s.m.effects)
			if resumed.Step != StepDone || resumed.System == nil {
				t.Errorf("resumed at %s: %+v", at, resumed)
			}
			// the reset into the rescue system: sent by the installation
			// once, or by the arm, once more where the program started an
			// arm over that may have gone out
			resets, wantResets := s.p.resets, 1
			if reboots {
				resets, wantResets = s.m.count("reset"), 1
				if restarted && s.m.count("arm") == 2 {
					wantResets = 2
				}
			}
			if resets != wantResets || s.m.count("reboot") != 1 || s.m.count("entry") != 1 || s.m.count("install") > 2 {
				t.Errorf("resumed at %s: effects %v", at, s.m.effects)
			}
			s.noSecrets(first)
		})
	}
}

func TestCheckpointJSON(t *testing.T) {
	key := newSigner(t).PublicKey()
	cp := Checkpoint{
		Format: CheckpointFormat, Server: "hetzner-robot/321", Step: StepEnterProviderRescue, Started: true, Phase: PhaseReset, Way: WayProvider,
		Address: machineIP, User: "root", ImageVersion: "2026.12.01",
		HostKeys: HostKeys{Running: hostKeyLine(key)},
		Rescue:   &Rescue{HostKeyFingerprints: []provider.HostKeyFingerprint{{Type: "ssh-ed25519", Bits: 256, Fingerprint: "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce", Hash: provider.FingerprintMD5}}, RegisteredKeys: []string{"c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce"}, WasUp: true},
		DiskBoot: true,
		System:   &System{Name: "Ubuntu 26.04 LTS", Root: "/dev/md0", Admin: "ump", Facts: map[string]string{"image_version": "2026.11.01"}},
	}
	data, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseCheckpoint(data)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := json.Marshal(back)
	if string(again) != string(data) {
		t.Errorf("round trip:\n%s\n%s", data, again)
	}
	for _, want := range []string{`"format":1`, `"server":"hetzner-robot/321"`, `"step":"enter-provider-rescue"`, `"started":true`, `"phase":"reset"`, `"way":"provider"`, `"address":"203.0.113.10"`, `"user":"root"`, `"image_version":"2026.12.01"`, `"host_keys":{"running":"ssh-ed25519 `, `"host_key_fingerprints":[{"type":"ssh-ed25519","bits":256,"fingerprint":"c1:e4:`, `"registered_keys":["c1:e4:`, `"was_up":true`, `"disk_boot":true`, `"facts":{"image_version":"2026.11.01"}`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("JSON lacks %s: %s", want, data)
		}
	}
	// the first checkpoint, small
	s := newSetup(t)
	start, _ := Start(s.in)
	data, _ = json.Marshal(start)
	if string(data) != `{"format":1,"server":"fake/1","step":"enter-provider-rescue","way":"provider","address":"203.0.113.10","user":"root"}` {
		t.Errorf("start: %s", data)
	}
	// what does not fit
	for _, c := range []struct{ json, want string }{
		{`{`, "does not fit"},
		{`{"format":4,"server":"a/1","step":"verify"}`, "format 4, this version reads the formats 1, 2 and 3"},
		{`{"format":3,"server":"a/1","step":"verify"}`, "format 3 and what is kept of Talos belong together"},
		{`{"format":0,"server":"a/1","step":"verify"}`, "format 0"},
		{`{"format":2,"server":"a/1","step":"verify"}`, "format 2 does not go with step verify"},
		{`{"format":1,"step":"verify"}`, "names no server"},
		{`{"format":1,"server":"a/1","step":"install"}`, `unknown step "install"`},
		{`{"format":1,"server":"a/1","step":"verify","phase":"reset"}`, "phase reset belongs to step enter-provider-rescue"},
		{`{"format":1,"server":"a/1","step":"enter-provider-rescue","phase":"later"}`, `unknown phase "later"`},
		{`{"format":1,"server":"a/1","step":"verify","way":"sideways"}`, `unknown way "sideways"`},
		{`{"format":1,"server":"a/1","step":"verify","host_keys":{"image":"ssh-ed25519 nope"}}`, "host key image"},
	} {
		if _, err := ParseCheckpoint([]byte(c.json)); !errors.Is(err, ErrCheckpoint) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.json, err, c.want)
		}
	}
	// a step refuses another server's checkpoint, and another step's
	other := start
	other.Server = "fake/2"
	if err := EnterProviderRescue(context.Background(), s.in, &other); !errors.Is(err, ErrCheckpoint) || !strings.Contains(err.Error(), "it is of fake/2, the installation of fake/1") {
		t.Errorf("another server: %v", err)
	}
	if err := Verify(context.Background(), s.in, &start); !errors.Is(err, ErrCheckpoint) || !strings.Contains(err.Error(), "at step enter-provider-rescue, not verify") {
		t.Errorf("another step: %v", err)
	}
	if len(s.m.effects) != 0 {
		t.Errorf("effects: %v", s.m.effects)
	}
	// Restart
	cp.Restart()
	if cp.Started || cp.Phase != "" {
		t.Errorf("restart: %+v", cp)
	}
	// Run with a checkpoint at the end does nothing
	done := Checkpoint{Format: 1, Server: "fake/1", Step: StepDone}
	if err := Run(context.Background(), s.in, &done); err != nil {
		t.Errorf("done: %v", err)
	}
}

// preflightProvider warns of its firewall.
type preflightProvider struct{ *fakeProvider }

func (preflightProvider) Preflight(ctx context.Context, m provider.Machine) ([]string, error) {
	return []string{"the firewall of web-01 lets no DNS answers in"}, nil
}

func TestWarnings(t *testing.T) {
	s := newSetup(t)
	if w, err := Warnings(context.Background(), s.in); err != nil || len(w) != 0 {
		t.Errorf("no preflight: %v, %v", w, err)
	}
	s.in.Provider = preflightProvider{s.p}
	if w, err := Warnings(context.Background(), s.in); err != nil || len(w) != 1 || w[0] != "the firewall of web-01 lets no DNS answers in" {
		t.Errorf("preflight: %v, %v", w, err)
	}
}

func TestKeys(t *testing.T) {
	s := newSetup(t)
	// the signers' first, which the installation gets in with, then
	// Keys
	keys := s.in.keys()
	if len(keys) != 2 || keys[1].Name != "ops" || keys[0].Data != hostKeyLine(s.key.PublicKey()) || keys[0].Fingerprint != ssh.FingerprintLegacyMD5(s.key.PublicKey()) || !strings.HasPrefix(keys[0].Name, "ump-install-") {
		t.Errorf("keys: %+v", keys)
	}
	// a signer whose key is among Keys is not added again, and comes
	// first with the name Keys gives it
	s.in.Keys = append(s.in.Keys, provider.PublicKey{Name: "mine", Data: hostKeyLine(s.key.PublicKey()) + " me@laptop"})
	if keys := s.in.keys(); len(keys) != 2 || keys[0].Name != "mine" || keys[1].Name != "ops" {
		t.Errorf("keys: %+v", keys)
	}
	// a rescue system that takes the first key alone (OVHcloud's
	// dedicated servers) lets the installation in
	s = newSetup(t)
	s.p.firstKeyOnly = true
	if err := runAll(context.Background(), s); err != nil {
		t.Fatalf("first key only: %v\n%s", err, s.lines())
	}
}

// TestImportBoundary: pkg/install compiles in no part of the CLI, its
// configuration, state or home, no cobra, and does not run programs
// (no os/exec: it never runs ssh).
func TestImportBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	out, err := exec.Command(gobin, "list", "-deps", "github.com/ofzhur/ump/pkg/install").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, "golang.org/x/crypto/ssh") {
		t.Fatalf("go list -deps: %v", deps)
	}
	allowed := []string{
		"github.com/ofzhur/ump/pkg/install", "github.com/ofzhur/ump/internal/install",
		"github.com/ofzhur/ump/pkg/provider", "github.com/ofzhur/ump/internal/provider",
		"github.com/ofzhur/ump/pkg/profile", "github.com/ofzhur/ump/internal/profile",
		"github.com/ofzhur/ump/profiles",
		"github.com/ofzhur/ump/pkg/disks", "github.com/ofzhur/ump/install",
		"github.com/ofzhur/ump/internal/sshconn", "github.com/ofzhur/ump/internal/talos",
	}
	for _, d := range deps {
		switch {
		case strings.HasPrefix(d, "github.com/ofzhur/ump/") && !slices.Contains(allowed, d):
			t.Errorf("pkg/install compiles in %s; it may have the library and what it is made of only (not the CLI, the configuration, the state, the home or the keys)", d)
		case d == "os/exec", d == "os/user", strings.HasPrefix(d, "github.com/spf13/"):
			t.Errorf("pkg/install compiles in %s", d)
		}
	}
}

// sanity: the fake machine's dial refuses other hosts.
func TestFakeDial(t *testing.T) {
	m := newMachine(t)
	if _, err := m.dial(context.Background(), "tcp", net.JoinHostPort("192.0.2.1", "22")); err == nil {
		t.Errorf("another host: no error")
	}
}

// TestHostKeyTypes: a pinned host key is asked for by its type, so that
// a system with keys of several types shows the pinned one; where none
// is pinned, Ed25519 is asked for first (TestInstallThroughTheProvider
// pins Ed25519 keys of systems that have ECDSA keys as well).
func TestHostKeyTypes(t *testing.T) {
	// the direct way, with the running system's ECDSA key recorded
	s := newSetup(t)
	s.m.mu.Lock()
	s.m.allowLocked(stRunning, "root", s.key.PublicKey())
	running := s.m.ecdsaKeys[stRunning].PublicKey()
	s.m.mu.Unlock()
	cp, err := FromRunningSystem(s.in, "root", running)
	if err != nil {
		t.Fatal(err)
	}
	if err := LoadImage(context.Background(), s.in, &cp); err != nil || cp.Step != StepWaitImage {
		t.Errorf("the running system's ECDSA key pinned: %v, %+v", err, cp)
	}
	// the algorithms asked for a pinned key
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaPub, err := ssh.NewPublicKey(&rsaKey.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for line, want := range map[string][]string{
		hostKeyLine(newSigner(t).PublicKey()): {ssh.KeyAlgoED25519},
		hostKeyLine(running):                  {ssh.KeyAlgoECDSA256},
		hostKeyLine(rsaPub):                   {ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA},
		"nonsense":                            nil,
	} {
		if got := algorithmsFor(line); !slices.Equal(got, want) {
			t.Errorf("algorithmsFor(%.20s) = %v, want %v", line, got, want)
		}
	}
	if hostKeyPreference[0] != ssh.KeyAlgoED25519 {
		t.Errorf("preference: %v", hostKeyPreference)
	}
	known := append(ssh.SupportedAlgorithms().HostKeys, ssh.InsecureAlgorithms().HostKeys...)
	for _, a := range hostKeyPreference {
		if !slices.Contains(known, a) {
			t.Errorf("the preference has %s, which x/crypto/ssh does not know", a)
		}
	}
	// any key the provider reported for its rescue system is refused as
	// that system's, also one of another type than the one pinned
	reported := newECDSASigner(t).PublicKey()
	check := refusing(nil, &Rescue{HostKeyFingerprints: []provider.HostKeyFingerprint{{Type: ssh.KeyAlgoECDSA256, Fingerprint: ssh.FingerprintLegacyMD5(reported), Hash: provider.FingerprintMD5}}}, nil)
	var gone *errGoneSystem
	if err := check("x", nil, reported); !errors.As(err, &gone) || gone.system != sysRescue {
		t.Errorf("a reported key: %v", err)
	}
	if err := check("x", nil, newSigner(t).PublicKey()); err != nil {
		t.Errorf("another key: %v", err)
	}
}

// TestResumeOnlyOnAnAnswer: a step that resumes after its record takes
// its side effect for done only once the system it ran on is gone (it
// shows another key, or nothing answers for Waits.Down), not after a
// dial that failed for a moment; and a wait that then meets that system
// again takes the checkpoint back to the step, so that a resume repeats
// the side effect.
func TestResumeOnlyOnAnAnswer(t *testing.T) {
	ctx := context.Background()
	failFor := func(s *setup, d time.Duration) {
		s.m.mu.Lock()
		s.m.failUntil = time.Now().Add(d)
		s.m.mu.Unlock()
	}
	// load-image: the network fails for a moment, and the provider's
	// rescue system still runs: the entry script runs
	s := newSetup(t)
	cp := toStep(t, s, StepLoadImage)
	cp.Started = true
	failFor(s, 50*time.Millisecond)
	if err := LoadImage(ctx, s.in, &cp); err != nil || cp.Step != StepWaitImage || s.m.count("entry") != 1 || strings.Contains(s.lines(), "went out") {
		t.Errorf("load-image, a moment: %v, %+v, %v\n%s", err, cp, s.m.effects, s.lines())
	}

	// reboot: the same, and UMP's rescue system still answers: rebooted
	s = newSetup(t)
	cp = toStep(t, s, StepReboot)
	cp.Started = true
	failFor(s, 50*time.Millisecond)
	if err := Reboot(ctx, s.in, &cp); err != nil || cp.Step != StepVerify || s.m.count("reboot") != 1 || !strings.Contains(s.lines(), "UMP's rescue system on 203.0.113.10 still answers: the reboot of an earlier run did not take.") {
		t.Errorf("reboot, a moment: %v, %+v, %v\n%s", err, cp, s.m.effects, s.lines())
	}

	// reboot: nothing answers for longer than Waits.Down: taken for gone;
	// Verify meets UMP's rescue system and takes the checkpoint back to
	// the reboot, which the resume sends
	s = newSetup(t)
	s.in.Waits.System = 300 * time.Millisecond
	cp = toStep(t, s, StepReboot)
	cp.Started = true
	failFor(s, s.in.Waits.Down+100*time.Millisecond)
	err := Run(ctx, s.in, &cp)
	if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "UMP's rescue system still answers there: the reboot did not take; the checkpoint is back at reboot") || cp.Step != StepReboot || cp.Started || s.last().Step != StepReboot || s.m.count("reboot") != 0 {
		t.Errorf("reboot, long: %v, %+v, %v", err, cp, s.m.effects)
	}
	if err := Run(ctx, s.in, &cp); err != nil || cp.Step != StepDone || s.m.count("reboot") != 1 {
		t.Errorf("reboot, resumed: %v, %+v, %v", err, cp, s.m.effects)
	}

	// load-image: the same with the jump; WaitImage meets the provider's
	// rescue system and takes the checkpoint back to load-image
	s = newSetup(t)
	s.in.Waits.Image = 300 * time.Millisecond
	cp = toStep(t, s, StepLoadImage)
	cp.Started = true
	failFor(s, s.in.Waits.Down+100*time.Millisecond)
	err = Run(ctx, s.in, &cp)
	if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "the provider's rescue system still answers there: the jump did not take; the checkpoint is back at load-image") || cp.Step != StepLoadImage || cp.Started || s.m.count("entry") != 0 {
		t.Errorf("load-image, long: %v, %+v, %v", err, cp, s.m.effects)
	}
	if err := Run(ctx, s.in, &cp); err != nil || cp.Step != StepDone || s.m.count("entry") != 1 {
		t.Errorf("load-image, resumed: %v, %+v, %v", err, cp, s.m.effects)
	}

	// the direct way, with the running system's ECDSA key recorded (as
	// Dial reads it with x/crypto/ssh's default order): the running
	// system shows its Ed25519 key when Ed25519 is asked for first, and is
	// recognised all the same once the wait runs out
	direct := func(t *testing.T) (*setup, Checkpoint) {
		s := newSetup(t)
		s.in.Waits.Image = 300 * time.Millisecond
		s.m.mu.Lock()
		s.m.allowLocked(stRunning, "root", s.key.PublicKey())
		running := s.m.ecdsaKeys[stRunning].PublicKey()
		s.m.mu.Unlock()
		cp, err := FromRunningSystem(s.in, "root", running)
		if err != nil {
			t.Fatal(err)
		}
		return s, cp
	}
	t.Run("direct, the jump fails after its marker", func(t *testing.T) {
		s, cp := direct(t)
		s.m.entry = "marker"
		err := Run(ctx, s.in, &cp)
		if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "the system the server ran before still answers there: the jump did not take; the checkpoint is back at load-image") || cp.Step != StepLoadImage || cp.Started || s.last().Step != StepLoadImage || s.m.count("entry") != 0 {
			t.Errorf("%v, %+v, %v", err, cp, s.m.effects)
		}
		s.m.entry = ""
		if err := Run(ctx, s.in, &cp); err != nil || cp.Step != StepDone || s.m.count("entry") != 1 {
			t.Errorf("resumed: %v, %+v, %v", err, cp, s.m.effects)
		}
	})
	t.Run("direct, resumed while the network is down", func(t *testing.T) {
		s, cp := direct(t)
		cp.Started = true
		failFor(s, s.in.Waits.Down+100*time.Millisecond)
		err := Run(ctx, s.in, &cp)
		if !errors.Is(err, ErrWaited) || !strings.Contains(err.Error(), "the system the server ran before still answers there: the jump did not take; the checkpoint is back at load-image") || cp.Step != StepLoadImage || cp.Started || s.last().Step != StepLoadImage || s.m.count("entry") != 0 {
			t.Errorf("%v, %+v, %v", err, cp, s.m.effects)
		}
		if err := Run(ctx, s.in, &cp); err != nil || cp.Step != StepDone || s.m.count("entry") != 1 {
			t.Errorf("resumed: %v, %+v, %v", err, cp, s.m.effects)
		}
	})
	// a server that answers with another key of the same type, at the
	// wait's end, is not taken for the system the image was loaded from
	t.Run("direct, another system", func(t *testing.T) {
		s, cp := direct(t)
		s.m.entry = "marker"
		if err := LoadImage(ctx, s.in, &cp); err != nil || cp.Step != StepWaitImage {
			t.Fatalf("load-image: %v, %+v", err, cp)
		}
		s.m.mu.Lock()
		s.m.ecdsaKeys[stRunning] = newECDSASigner(t)
		s.m.mu.Unlock()
		err := WaitImage(ctx, s.in, &cp)
		if !errors.Is(err, ErrWaited) || strings.Contains(err.Error(), "the jump did not take") || cp.Step != StepWaitImage {
			t.Errorf("%v, %+v", err, cp)
		}
	})
}

// TestArmResumed: a step that resumes after the record before the arm
// and cannot tell whether the arm went out does not arm again.
func TestArmResumed(t *testing.T) {
	ctx := context.Background()
	s := newSetup(t)
	cp, _ := Start(s.in)
	cp.Phase, cp.Started = PhaseArm, true
	s.p.enabledErr = &provider.APIError{Provider: "fake", Status: 503, Message: "busy"}
	err := EnterProviderRescue(ctx, s.in, &cp)
	if err == nil || !strings.Contains(err.Error(), "whether the arm of an earlier run went out cannot be told") || len(s.m.effects) != 0 {
		t.Errorf("unknown: %v, %v", err, s.m.effects)
	}
	// a failure of the provider's API, which a retry resolves: no look
	// at the server
	if errors.Is(err, ErrLookAtServer) {
		t.Errorf("unknown: %v is ErrLookAtServer", err)
	}
	// armed: refused until the program starts the step over
	s.p.enabledErr = nil
	s.m.mu.Lock()
	s.m.armed = true
	s.m.mu.Unlock()
	err = EnterProviderRescue(ctx, s.in, &cp)
	if !errors.Is(err, ErrLookAtServer) || errors.Is(err, ErrOwnSystem) || !strings.Contains(err.Error(), "the arm of an earlier run may have gone out") || !strings.Contains(err.Error(), "look at the server, then start over") || strings.Contains(err.Error(), "Checkpoint") || len(s.m.effects) != 0 {
		t.Errorf("armed: %v, %v", err, s.m.effects)
	}
	// retried without the restart: the same
	if err := EnterProviderRescue(ctx, s.in, &cp); !errors.Is(err, ErrLookAtServer) || len(s.m.effects) != 0 {
		t.Errorf("armed, retried: %v, %v", err, s.m.effects)
	}
	cp.Restart()
	if err := EnterProviderRescue(ctx, s.in, &cp); err != nil || strings.Join(s.m.effects, ",") != "disarm,arm,reset" {
		t.Errorf("started over: %v, %v", err, s.m.effects)
	}
}

// TestOutputBounds: what a server writes costs the installation bounded
// memory, and what it keeps of it (the checkpoint, Progress, errors) is
// short.
func TestOutputBounds(t *testing.T) {
	// a line without end is kept to maxLine, and what goes to Progress
	// and into an error to maxShown
	var progress []string
	w := &lineWriter{progress: func(l string) { progress = append(progress, l) }}
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	for i := 0; i < 64; i++ {
		w.Write(chunk)
		if len(w.partial) > maxLine {
			t.Fatalf("a line without end is kept whole: %d bytes", len(w.partial))
		}
	}
	w.Write([]byte("\n==> " + strings.Repeat("y", 4<<10) + "\n" + iinst.BootMarker + "; reconnect\nlast"))
	w.flush()
	if !w.marker || !w.progressed || w.installer || w.entry(255) != iinst.EntryJumped {
		t.Errorf("flags: %+v", w)
	}
	if len(progress) != 2 || !strings.HasPrefix(progress[1], iinst.BootMarker) {
		t.Errorf("progress: %d lines", len(progress))
	}
	for _, l := range append(progress, w.tail...) {
		if len(l) > maxShown+3 {
			t.Errorf("a line of %d bytes kept", len(l))
		}
	}
	if w.last() != ": last" {
		t.Errorf("last: %q", w.last())
	}

	// WaitImage: a version file that floods, or a version too long, is
	// not taken
	s := newSetup(t)
	s.in.Waits.Image = 200 * time.Millisecond
	cp := toStep(t, s, StepWaitImage)
	for _, v := range []string{strings.Repeat("9", 1<<20), strings.Repeat("9", 100)} {
		s.m.mu.Lock()
		s.m.version = v
		s.m.mu.Unlock()
		err := WaitImage(context.Background(), s.in, &cp)
		if !errors.Is(err, ErrWaited) || cp.ImageVersion != "" || cp.Step != StepWaitImage {
			t.Errorf("version of %d bytes: %v, %+v", len(v), err, cp)
		}
		if len(v) > MaxOutput && !errors.Is(err, ErrOutputTooLong) {
			t.Errorf("version of %d bytes: %v", len(v), err)
		}
		if len(v) < MaxOutput && !strings.Contains(err.Error(), "runs no UMP rescue system") {
			t.Errorf("version of %d bytes: %v", len(v), err)
		}
		if len(s.lines()) > 4<<10 {
			t.Errorf("progress of %d bytes", len(s.lines()))
		}
	}

	// what Verify keeps of the new system
	facts := map[string]string{}
	for i := 0; i < 100; i++ {
		facts[fmt.Sprintf("k%03d", i)] = strings.Repeat("v", 2000)
	}
	got := systemFacts(facts)
	if len(got) != maxFacts || got["k000"] == "" || got["k099"] != "" || len(got["k000"]) != maxShown+3 {
		t.Errorf("facts: %d, %d", len(got), len(got["k000"]))
	}
	if systemFacts(map[string]string{}) != nil {
		t.Errorf("no facts: not nil")
	}
	if got := clip(strings.Repeat("ä", 10), 5); got != "ää..." {
		t.Errorf("clip: %q", got)
	}
}

// TestWaitsBoundTheirTries: a server that lets the installation in and
// never ends the command does not hold a wait, or a step's command,
// past its bound. (TestLaterWaitsLastAnswer has the last try of a wait.)
func TestWaitsBoundTheirTries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	old := probeTimeout
	probeTimeout = 300 * time.Millisecond
	t.Cleanup(func() { probeTimeout = old })
	s := newSetup(t)
	s.in.Waits.Image = 500 * time.Millisecond
	cp := toStep(t, s, StepWaitImage)
	s.m.mu.Lock()
	s.m.hang = iinst.VersionCommand
	s.m.mu.Unlock()
	start := time.Now()
	if err := WaitImage(ctx, s.in, &cp); !errors.Is(err, ErrWaited) || time.Since(start) > 5*time.Second {
		t.Errorf("wait-image: %v after %s", err, time.Since(start))
	}

	// the reboot over SSH that does not end: the provider resets the
	// server
	s = newSetup(t)
	cp = toStep(t, s, StepReboot)
	s.m.mu.Lock()
	s.m.hang = iinst.RebootCommand
	s.m.mu.Unlock()
	start = time.Now()
	if err := Reboot(ctx, s.in, &cp); err != nil || s.p.resets != 2 || time.Since(start) > 5*time.Second || !strings.Contains(s.lines(), "The reboot over SSH failed; the provider resets web-01.") {
		t.Errorf("reboot: %v, %d resets after %s", err, s.p.resets, time.Since(start))
	}
	// whether an installer still runs, when that does not end: an error,
	// in time
	s = newSetup(t)
	cp = toStep(t, s, StepRunInstaller)
	cp.Started = true
	s.m.mu.Lock()
	s.m.hang = installerRunning
	s.m.mu.Unlock()
	start = time.Now()
	if err := RunInstaller(ctx, s.in, &cp); err == nil || !strings.Contains(err.Error(), "cannot be told") || time.Since(start) > 5*time.Second || s.m.count("install") != 0 {
		t.Errorf("run-installer: %v after %s", err, time.Since(start))
	}
}
