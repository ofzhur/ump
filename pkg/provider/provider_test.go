// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/pkg/provider"
	_ "github.com/ofzhur/ump/pkg/provider/all"
)

// cloudServer is a Hetzner Cloud server as GET /servers lists it.
const cloudServer = `{"id":42,"name":"edge-01","status":"running",
  "public_net":{"ipv4":{"ip":"198.51.100.1"},"ipv6":{"ip":"2001:db8:c0ff:ee1::/64"}},
  "server_type":{"name":"cx22","description":"CX22","cores":2,"memory":4.0,"disk":40,"cpu_type":"shared","storage_type":"local","architecture":"x86"},
  "location":{"name":"fsn1"},"labels":{},"primary_disk_size":40}`

// fakeHetznerCloud answers the listing and the server 42; any other
// server is not found.
func fakeHetznerCloud() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/servers":
			fmt.Fprint(w, `{"servers":[`+cloudServer+`],"meta":{"pagination":{"page":1,"next_page":null}}}`)
		case "/servers/42":
			fmt.Fprint(w, `{"server":`+cloudServer+`}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"not_found","message":"not found"}}`)
		}
	}))
}

// Example lists a Hetzner Cloud project and asks for the hardware of its
// servers. The url setting points the provider at a fake of the API; an
// account leaves it out.
func Example() {
	api := fakeHetznerCloud()
	defer api.Close()

	ctx := context.Background()
	p, err := provider.Build("hetzner-cloud", "main", map[string]string{"token": "example-token", "url": api.URL}, provider.Options{})
	if err != nil {
		fmt.Println(err)
		return
	}
	inv, ok := p.(provider.Inventory)
	if !ok {
		fmt.Println("cannot list")
		return
	}
	machines, err := inv.List(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	hr, canTell := p.(provider.HardwareReporter)
	for _, m := range machines {
		fmt.Println(m.Ref(), m.Name, m.Product, m.Arch, m.IPv4)
		if !canTell {
			continue
		}
		hw, err := hr.Hardware(ctx, m)
		if errors.Is(err, provider.ErrHardwareUnknown) {
			continue
		} else if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Printf("%d vCPUs (%s), %s memory, disks %v, from the %s\n", hw.CPU.Cores, hw.CPU.Type, hw.Memory, hw.Disks, hw.Source)
	}
	// Output:
	// hetzner-cloud/42 edge-01 cx22 amd64 198.51.100.1
	// 2 vCPUs (shared), 4 GB memory, disks [40 GB nvme], from the api
}

func TestRegisteredTypes(t *testing.T) {
	names := provider.TypeNames()
	for _, want := range []string{"hetzner-cloud", "hetzner-robot"} {
		if !slices.Contains(names, want) {
			t.Errorf("type %s not registered by pkg/provider/all: %v", want, names)
		}
		typ, ok := provider.Lookup(want)
		if !ok {
			t.Fatalf("Lookup(%q) found nothing", want)
		}
		if !slices.Contains(typ.Capabilities, provider.CapHardware) {
			t.Errorf("%s: capabilities %v without %s", want, typ.Capabilities, provider.CapHardware)
		}
		if f, ok := typ.Field("url"); !ok || !f.Hidden {
			t.Errorf("%s: the url setting is missing or not hidden: %+v", want, f)
		}
	}
	if len(provider.Types()) != len(names) {
		t.Errorf("Types and TypeNames disagree")
	}
}

// TestAPITypesTakeABaseURL: as docs/library.md says, the API types other
// than ovh have a hidden setting url; ovh has none, and its endpoint takes
// a URL instead.
func TestAPITypesTakeABaseURL(t *testing.T) {
	for _, typ := range provider.Types() {
		if typ.HomeListed {
			continue // manual and pxe: no API
		}
		if typ.Name == "ovh" {
			continue
		}
		if f, ok := typ.Field("url"); !ok || !f.Hidden {
			t.Errorf("%s: the url setting is missing or not hidden: %+v", typ.Name, f)
		}
	}
	ovh := map[string]string{"application_key": "ak", "application_secret": "as", "consumer_key": "ck"}
	ovh["url"] = "https://proxy.example"
	var field *provider.FieldError
	if _, err := provider.Build("ovh", "main", ovh, provider.Options{}); !errors.As(err, &field) || field.Key != "url" {
		t.Errorf("ovh with url: %v; want a FieldError for url", err)
	}
	delete(ovh, "url")
	ovh["endpoint"] = "https://proxy.example"
	if _, err := provider.Build("ovh", "main", ovh, provider.Options{}); err != nil {
		t.Errorf("ovh with a URL for its endpoint: %v", err)
	}
}

func TestBuildErrors(t *testing.T) {
	_, err := provider.Build("no-such-type", "main", nil, provider.Options{})
	var unknown *provider.UnknownTypeError
	if !errors.As(err, &unknown) || unknown.Name != "no-such-type" {
		t.Errorf("unknown type: %v", err)
	}
	_, err = provider.Build("hetzner-cloud", "main", map[string]string{}, provider.Options{})
	var field *provider.FieldError
	if !errors.As(err, &field) || field.Key != "token" {
		t.Errorf("missing token: %v", err)
	}
	_, err = provider.Build("hetzner-cloud", "main", map[string]string{"token": "t", "colour": "blue"}, provider.Options{})
	if !errors.As(err, &field) || field.Key != "colour" {
		t.Errorf("unknown setting: %v", err)
	}
}

func TestHardwareThroughFacade(t *testing.T) {
	api := fakeHetznerCloud()
	defer api.Close()
	p, err := provider.Build("hetzner-cloud", "main", map[string]string{"token": "tok", "url": api.URL}, provider.Options{HTTPClient: api.Client()})
	if err != nil {
		t.Fatal(err)
	}
	if p.Type() != "hetzner-cloud" || p.Account() != "main" || !slices.Contains(p.Capabilities(), provider.CapHardware) {
		t.Errorf("provider: %s %s %v", p.Type(), p.Account(), p.Capabilities())
	}
	machines, err := p.(provider.Inventory).List(context.Background())
	if err != nil || len(machines) != 1 {
		t.Fatalf("List: %v, %v", machines, err)
	}
	var m provider.Machine = machines[0]
	if m.Kind != provider.KindCloud {
		t.Errorf("kind %s", m.Kind)
	}
	hr := p.(provider.HardwareReporter)
	hw, err := hr.Hardware(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	want := &provider.Hardware{
		Source:      provider.HardwareFromAPI,
		Arch:        "amd64",
		CPU:         provider.CPU{Cores: 2, Type: "shared"},
		Memory:      provider.Bytes(4 << 30),
		Disks:       []provider.Disk{{Size: 40_000_000_000, Type: provider.DiskNVMe}},
		Description: []string{"CX22"},
	}
	if !reflect.DeepEqual(hw, want) {
		t.Errorf("hardware:\n got %+v\nwant %+v", hw, want)
	}

	_, err = hr.Hardware(context.Background(), provider.Machine{ID: "7"})
	var apiErr *provider.APIError
	if !provider.IsNotFound(err) || !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
		t.Errorf("a server the project does not have: %v", err)
	}
}

// TestHardwareUnknownThroughFacade: Robot's catalog does not list a
// server bought at the auction; the error is ErrHardwareUnknown.
func TestHardwareUnknownThroughFacade(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/order/server/product":
			fmt.Fprint(w, `[{"product":{"id":"AX41-NVMe","name":"Dedicated Server AX41-NVMe",
			  "description":["AMD Ryzen 5 3600 Hexa-Core","64 GB DDR4 RAM","2 x 512 GB NVMe SSD"]}}]`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	p, err := provider.Build("hetzner-robot", "main", map[string]string{"login": "#ws+example", "password": "pw", "url": api.URL}, provider.Options{HTTPClient: api.Client()})
	if err != nil {
		t.Fatal(err)
	}
	hr := p.(provider.HardwareReporter)
	hw, err := hr.Hardware(context.Background(), provider.Machine{ID: "321", Product: "AX41-NVMe"})
	if err != nil || hw.Source != provider.HardwareFromCatalog || hw.CPU.Cores != 6 || len(hw.Disks) != 2 || hw.Disks[0].Type != provider.DiskNVMe {
		t.Errorf("AX41-NVMe: %+v, %v", hw, err)
	}
	if _, err := hr.Hardware(context.Background(), provider.Machine{ID: "322", Product: "Server Auction"}); !errors.Is(err, provider.ErrHardwareUnknown) {
		t.Errorf("auction server: %v; want ErrHardwareUnknown", err)
	}
}

// TestAcceptedThroughFacade: Hetzner Cloud accepted the reboot, and the
// caller stopped waiting for it; the error says so (ErrActionAccepted,
// *AcceptedError) and is no *APIError, so it is not taken for a refusal.
func TestAcceptedThroughFacade(t *testing.T) {
	reboots := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/servers/42/actions/reboot":
			reboots++
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"action":{"id":900,"command":"reboot_server","status":"running","progress":0}}`)
		default:
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"code":"rate_limit_exceeded","message":"limit reached"}}`)
		}
	}))
	defer api.Close()
	p, err := provider.Build("hetzner-cloud", "main", map[string]string{"token": "tok", "url": api.URL}, provider.Options{HTTPClient: api.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = p.(provider.Power).Reboot(ctx, provider.Machine{ID: "42"}, provider.RebootSoft)
	var accepted *provider.AcceptedError
	var apiErr *provider.APIError
	if !errors.Is(err, provider.ErrActionAccepted) || !errors.As(err, &accepted) || accepted.Action != "reboot" || errors.As(err, &apiErr) {
		t.Errorf("reboot: %v", err)
	}
	if reboots != 1 {
		t.Errorf("%d reboots sent", reboots)
	}
}

func TestDecimalBytesThroughFacade(t *testing.T) {
	if got := fmt.Sprint(provider.DecimalBytes(40_000_000_000)); got != "40 GB" {
		t.Errorf("DecimalBytes prints %q", got)
	}
}

// TestOptionalInterfacesThroughFacade: the optional interfaces are
// exported, and the providers that have them are found by a type
// assertion.
func TestOptionalInterfacesThroughFacade(t *testing.T) {
	build := func(typ string, settings map[string]string) provider.Provider {
		t.Helper()
		p, err := provider.Build(typ, "main", settings, provider.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	robot := build("hetzner-robot", map[string]string{"login": "#ws+example", "password": "pw"})
	cloud := build("hetzner-cloud", map[string]string{"token": "tok"})
	ovh := build("ovh", map[string]string{"application_key": "ak", "application_secret": "as", "consumer_key": "ck"})
	for _, p := range []provider.Provider{robot, cloud} {
		if _, ok := p.(provider.KeyRemover); !ok {
			t.Errorf("%s is no KeyRemover", p.Type())
		}
		if _, ok := p.(provider.KeyRegistrar); !ok {
			t.Errorf("%s is no KeyRegistrar", p.Type())
		}
	}
	if _, ok := robot.(provider.Preflight); !ok {
		t.Error("hetzner-robot is no Preflight")
	}
	kr, ok := ovh.(provider.KeylessRescue)
	if !ok {
		t.Fatal("ovh is no KeylessRescue")
	}
	if kr.RescueTakesNoKey(provider.Machine{ID: "ns1.example", Kind: provider.KindBareMetal}) {
		t.Error("an OVHcloud dedicated server's rescue system takes a key")
	}
}

// TestRescueHostKeysThroughFacade: Robot arms the rescue system and
// reports its host keys; the callback built from them accepts that key
// and no other; the key the account had is not reported as registered,
// RegisterKey finds it, and RemoveKey removes it.
func TestRescueHostKeysThroughFacade(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherKey, _ := ssh.NewPublicKey(other.Public())
	const keyFP = "0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"
	removed := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/key":
			fmt.Fprint(w, `[{"key":{"name":"meshi","fingerprint":"`+keyFP+`","type":"ED25519","size":256,"data":"ssh-ed25519 AAAA"}}]`)
		case r.Method == http.MethodPost && r.URL.Path == "/boot/321/rescue":
			fmt.Fprint(w, `{"rescue":{"server_ip":"203.0.113.10","server_number":321,"os":"linux","arch":64,"active":true,"password":null,
			  "authorized_key":[{"key":{"name":"meshi","fingerprint":"`+keyFP+`","type":"ED25519","size":256}}],
			  "host_key":[{"key":{"fingerprint":"`+ssh.FingerprintLegacyMD5(hostKey)+`","type":"ED25519","size":256}}]}}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/key/"+keyFP:
			removed = true
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()
	p, err := provider.Build("hetzner-robot", "main", map[string]string{"login": "#ws+example", "password": "pw", "url": api.URL}, provider.Options{HTTPClient: api.Client()})
	if err != nil {
		t.Fatal(err)
	}
	key := provider.PublicKey{Name: "meshi", Data: "ssh-ed25519 AAAA", Fingerprint: keyFP}
	info, err := p.(provider.Rescue).EnableRescue(context.Background(), provider.Machine{ID: "321", IPv4: "203.0.113.10"}, provider.RescueOptions{Keys: []provider.PublicKey{key}})
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.HostKeyFingerprint{{Type: "ssh-ed25519", Bits: 256, Fingerprint: ssh.FingerprintLegacyMD5(hostKey), Hash: provider.FingerprintMD5}}
	if !reflect.DeepEqual(info.HostKeyFingerprints, want) {
		t.Errorf("HostKeyFingerprints: %+v", info.HostKeyFingerprints)
	}
	if len(info.RegisteredKeys) != 0 {
		t.Errorf("RegisteredKeys of a key the account had: %q", info.RegisteredKeys)
	}
	cfg := &ssh.ClientConfig{
		User:              info.User,
		HostKeyCallback:   provider.HostKeyCallback(info.HostKeyFingerprints),
		HostKeyAlgorithms: provider.HostKeyAlgorithms(info.HostKeyFingerprints),
	}
	if err := cfg.HostKeyCallback("203.0.113.10:22", nil, hostKey); err != nil {
		t.Errorf("the reported key: %v", err)
	}
	if err := cfg.HostKeyCallback("203.0.113.10:22", nil, otherKey); !errors.Is(err, provider.ErrHostKeyMismatch) {
		t.Errorf("another key: %v", err)
	}
	if !reflect.DeepEqual(cfg.HostKeyAlgorithms, []string{ssh.KeyAlgoED25519}) {
		t.Errorf("HostKeyAlgorithms: %v", cfg.HostKeyAlgorithms)
	}
	if err := provider.CheckHostKey(nil, hostKey); !errors.Is(err, provider.ErrNoHostKeys) {
		t.Errorf("no fingerprints: %v", err)
	}
	if hash, fp, err := provider.ParseFingerprint(strings.ToUpper(keyFP)); err != nil || hash != provider.FingerprintMD5 || fp != keyFP {
		t.Errorf("ParseFingerprint: %s %s %v", hash, fp, err)
	}
	if reg, err := p.(provider.KeyRegistrar).RegisterKey(context.Background(), key); err != nil || reg != (provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP}) {
		t.Errorf("RegisterKey: %+v, %v", reg, err)
	}
	if err := p.(provider.KeyRemover).RemoveKey(context.Background(), key); err != nil || !removed {
		t.Errorf("RemoveKey: %v (removed %v)", err, removed)
	}
}

func TestPTRNameThroughFacade(t *testing.T) {
	if name, err := provider.PTRName("web-01.example.net."); err != nil || name != "web-01.example.net" {
		t.Errorf("PTRName: %q, %v", name, err)
	}
	if _, err := provider.PTRName("Web_01"); err == nil {
		t.Error("PTRName accepted Web_01")
	}
}
