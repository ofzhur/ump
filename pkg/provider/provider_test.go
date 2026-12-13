// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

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
