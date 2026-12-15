// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package hetznerrobot

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/internal/provider"
)

// catalogJSON is GET /order/server/product as Robot answers it, shortened
// to four products.
const catalogJSON = `[
  {"product": {"id": "AX41-NVMe", "name": "Dedicated Server AX41-NVMe",
    "description": ["AMD Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"],
    "traffic": "unlimited", "dist": ["Rescue system"], "arch": [64], "lang": ["en"], "location": ["FSN1", "NBG1", "HEL1"],
    "prices": [{"location": "FSN1", "price": {"net": "39.0000", "gross": "46.4100"}, "price_setup": {"net": "0.0000", "gross": "0.0000"}}],
    "orderable_addons": []}},
  {"product": {"id": "RX170", "name": "Dedicated Server RX170",
    "description": ["Ampere® Altra® Q80-30 80-core", "128 GB DDR4 ECC RAM", "2 x 960 GB NVMe SSD"],
    "traffic": "unlimited", "dist": [], "arch": [64], "lang": ["en"], "location": ["FSN1"], "prices": [], "orderable_addons": []}},
  {"product": {"id": "EX101-X", "name": "Dedicated Server EX101",
    "description": ["Intel® Core™ i9-13900 24-Core (Hybrid)", "64 GB DDR5 ECC", "2 x 1.92 TB NVMe SSD Datacenter Edition"],
    "traffic": "unlimited", "dist": [], "arch": [64], "lang": ["en"], "location": ["FSN1"], "prices": [], "orderable_addons": []}},
  {"product": {"id": "SX65", "name": "Dedicated Server SX65",
    "description": ["AMD Ryzen™ 7 3700X Octa-Core", "64 GB DDR4 ECC RAM", "2 x 1 TB NVMe SSD", "4 x 22 TB SATA Enterprise Hard Drive"],
    "traffic": "unlimited", "dist": [], "arch": [64], "lang": ["en"], "location": ["FSN1"], "prices": [], "orderable_addons": []}}
]`

// fakeClock replaces the clock of the catalog and reverse DNS caches for
// a test.
func fakeClock(t *testing.T) *time.Time {
	t.Helper()
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	saved := now
	now = func() time.Time { return at }
	t.Cleanup(func() { now = saved })
	return &at
}

// robotWithCatalog fakes Robot with the catalog, the server 321 (an
// AX41-NVMe) and the server 322 (from the auction); catalog says how the
// catalog is answered. It returns the provider and the count of requests
// by path.
func robotWithCatalog(t *testing.T, catalog func(w http.ResponseWriter)) (provider.Provider, func(path string) int) {
	t.Helper()
	var mu sync.Mutex
	requests := map[string]int{}
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/order/server/product":
			catalog(w)
		case "/server/321":
			w.Write([]byte(serverDetailJSON))
		case "/server/322":
			w.Write([]byte(`{"server": {"server_ip": "203.0.113.11", "server_number": 322, "server_name": "", "product": "Server Auction", "dc": "HEL1-DC12", "status": "ready"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	return inv, func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return requests[path]
	}
}

func serveCatalog(w http.ResponseWriter) { w.Write([]byte(catalogJSON)) }

func TestHardware(t *testing.T) {
	clock := fakeClock(t)
	p, count := robotWithCatalog(t, serveCatalog)
	hr, ok := p.(provider.HardwareReporter)
	if !ok {
		t.Fatal("hetzner-robot does not implement provider.HardwareReporter")
	}
	found := false
	for _, c := range p.Capabilities() {
		found = found || c == provider.CapHardware
	}
	if !found {
		t.Errorf("capabilities without hardware: %v", p.Capabilities())
	}
	ctx := context.Background()

	ax41 := &provider.Hardware{
		Source: provider.HardwareFromCatalog,
		Arch:   "amd64",
		CPU:    provider.CPU{Model: "AMD Ryzen 5 3600", Cores: 6},
		Memory: 64 << 30,
		Disks: []provider.Disk{
			{Size: 512_000_000_000, Type: provider.DiskNVMe},
			{Size: 512_000_000_000, Type: provider.DiskNVMe},
		},
		Description: []string{"AMD Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"},
	}
	for _, c := range []struct {
		name    string
		m       provider.Machine
		want    *provider.Hardware
		model   string // else
		arch    string
		unknown bool
	}{
		{name: "the listing's product", m: provider.Machine{ID: "321", Product: "AX41-NVMe"}, want: ax41},
		{name: "spelt otherwise", m: provider.Machine{ID: "321", Product: "ax41 nvme"}, want: ax41},
		{name: "the server's record", m: provider.Machine{ID: "321"}, want: ax41},
		{name: "by the name", m: provider.Machine{ID: "323", Product: "EX101"}, model: "Intel Core i9-13900", arch: "amd64"},
		{name: "by the ID", m: provider.Machine{ID: "323", Product: "EX101-X"}, model: "Intel Core i9-13900", arch: "amd64"},
		{name: "Ampere", m: provider.Machine{ID: "324", Product: "RX170"}, model: "Ampere Altra Q80-30", arch: "arm64"},
		{name: "auction", m: provider.Machine{ID: "322", Product: "Server Auction"}, unknown: true},
		{name: "auction, the server's record", m: provider.Machine{ID: "322"}, unknown: true},
	} {
		hw, err := hr.Hardware(ctx, c.m)
		switch {
		case c.unknown:
			if !errors.Is(err, provider.ErrHardwareUnknown) || hw != nil {
				t.Errorf("%s: got %+v, %v; want ErrHardwareUnknown", c.name, hw, err)
			}
		case err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != nil:
			if !reflect.DeepEqual(hw, c.want) {
				t.Errorf("%s:\n got %+v\nwant %+v", c.name, hw, c.want)
			}
		case hw.CPU.Model != c.model || hw.Arch != c.arch || hw.Source != provider.HardwareFromCatalog:
			t.Errorf("%s: got %+v", c.name, hw)
		}
	}
	if _, err := hr.Hardware(ctx, provider.Machine{ID: "web-01", Product: "AX41-NVMe"}); err == nil || !strings.Contains(err.Error(), "not a server number") {
		t.Errorf("non-numeric ID: %v", err)
	}
	if n := count("/order/server/product"); n != 1 {
		t.Errorf("the catalog was fetched %d times, want once", n)
	}
	if count("/server/321") != 1 || count("/server/322") != 1 {
		t.Errorf("servers looked up: 321 %d times, 322 %d times; want once each", count("/server/321"), count("/server/322"))
	}

	// within the TTL the catalog is not asked again; after it, it is
	*clock = clock.Add(catalogTTL - time.Second)
	if _, err := hr.Hardware(ctx, provider.Machine{ID: "321", Product: "AX41-NVMe"}); err != nil || count("/order/server/product") != 1 {
		t.Errorf("before the TTL: %v, %d catalog requests", err, count("/order/server/product"))
	}
	*clock = clock.Add(2 * time.Second)
	if _, err := hr.Hardware(ctx, provider.Machine{ID: "321", Product: "AX41-NVMe"}); err != nil || count("/order/server/product") != 2 {
		t.Errorf("after the TTL: %v, %d catalog requests", err, count("/order/server/product"))
	}
}

func TestHardwareCatalogRefused(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
		// refused: ErrHardwareUnknown for the TTL; else the API's error for catalogRetry
		refused bool
	}{
		{"unauthorized", http.StatusUnauthorized, `{"error":{"status":401,"code":"UNAUTHORIZED","message":"Unauthorized"}}`, true},
		{"forbidden", http.StatusForbidden, `{"error":{"status":403,"code":"FORBIDDEN","message":"Forbidden"}}`, true},
		{"not found", http.StatusNotFound, `{"error":{"status":404,"code":"NOT_FOUND","message":"Not found"}}`, true},
		{"rate limit", http.StatusForbidden, `{"error":{"status":403,"code":"RATE_LIMIT_EXCEEDED","message":"rate limit exceeded"}}`, false},
		{"server error", http.StatusInternalServerError, `{"error":{"status":500,"code":"INTERNAL_ERROR","message":"Internal error"}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := fakeClock(t)
			p, count := robotWithCatalog(t, func(w http.ResponseWriter) {
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			})
			hr := p.(provider.HardwareReporter)
			m := provider.Machine{ID: "321", Product: "AX41-NVMe"}
			check := func(when string, wantRequests int) {
				t.Helper()
				hw, err := hr.Hardware(context.Background(), m)
				var apiErr *provider.APIError
				switch {
				case hw != nil || err == nil:
					t.Errorf("%s: got %+v, %v; want an error", when, hw, err)
				case c.refused && !errors.Is(err, provider.ErrHardwareUnknown):
					t.Errorf("%s: %v; want ErrHardwareUnknown", when, err)
				case !c.refused && (errors.Is(err, provider.ErrHardwareUnknown) || !errors.As(err, &apiErr) || apiErr.Status != c.status):
					t.Errorf("%s: %v; want the API's error", when, err)
				}
				if n := count("/order/server/product"); n != wantRequests {
					t.Errorf("%s: %d catalog requests, want %d", when, n, wantRequests)
				}
			}
			check("first", 1)
			check("again", 1)
			keep := catalogRetry
			if c.refused {
				keep = catalogTTL
			}
			*clock = clock.Add(keep - time.Second)
			check("before it expires", 1)
			*clock = clock.Add(2 * time.Second)
			check("after it expired", 2)
		})
	}
}

// TestHardwareCatalogOnce: the servers of a fleet asked at the same time
// share one request for the catalog.
func TestHardwareCatalogOnce(t *testing.T) {
	fakeClock(t)
	p, count := robotWithCatalog(t, func(w http.ResponseWriter) {
		time.Sleep(20 * time.Millisecond)
		serveCatalog(w)
	})
	hr := p.(provider.HardwareReporter)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := hr.Hardware(context.Background(), provider.Machine{ID: "321", Product: "SX65"}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n := count("/order/server/product"); n != 1 {
		t.Errorf("%d catalog requests, want 1", n)
	}
}

// TestHardwareCanceled: a request the caller gave up on is not kept.
func TestHardwareCanceled(t *testing.T) {
	fakeClock(t)
	p, count := robotWithCatalog(t, serveCatalog)
	hr := p.(provider.HardwareReporter)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hr.Hardware(ctx, provider.Machine{ID: "321", Product: "AX41-NVMe"}); err == nil {
		t.Fatal("a canceled context went through")
	}
	if _, err := hr.Hardware(context.Background(), provider.Machine{ID: "321", Product: "AX41-NVMe"}); err != nil {
		t.Errorf("after a canceled request: %v", err)
	}
	if n := count("/order/server/product"); n != 1 {
		t.Errorf("%d catalog requests, want 1 (the canceled one never left)", n)
	}
}

func TestDescribeHardware(t *testing.T) {
	fakeClock(t)
	for _, c := range []struct {
		name    string
		catalog func(w http.ResponseWriter)
		product string
		want    []string // the sections
		check   map[string]any
	}{
		{
			name: "described", catalog: serveCatalog, product: "AX41-NVMe",
			want: []string{"Contract", "Hardware", "Addresses", "Features"},
			check: map[string]any{
				"Hardware/cpu": "AMD Ryzen 5 3600", "Hardware/cores": 6, "Hardware/threads": nil,
				"Hardware/memory": provider.Bytes(64 << 30), "Hardware/disks": []string{"512 GB nvme", "512 GB nvme"},
				"Hardware/architecture": "amd64",
				"Hardware/catalog":      []string{"AMD Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"},
			},
		},
		{name: "auction", catalog: serveCatalog, product: "Server Auction", want: []string{"Contract", "Addresses", "Features"}},
		{
			name: "catalog refused",
			catalog: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"error":{"status":403,"code":"FORBIDDEN","message":"Forbidden"}}`))
			},
			product: "AX41-NVMe", want: []string{"Contract", "Addresses", "Features"},
		},
		{
			name: "catalog failed",
			catalog: func(w http.ResponseWriter) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			product: "AX41-NVMe", want: []string{"Contract", "Hardware", "Addresses", "Features"},
			check: map[string]any{"Hardware/error": "hetzner-robot: Internal Server Error (HTTP 500)"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/server/321":
					w.Write([]byte(strings.Replace(serverDetailJSON, `"product": "AX41-NVMe"`, `"product": "`+c.product+`"`, 1)))
				case "/order/server/product":
					c.catalog(w)
				default:
					// no power state, no rescue system
					w.WriteHeader(http.StatusNotFound)
					w.Write([]byte(`{"error":{"status":404,"code":"NOT_FOUND","message":"Not found"}}`))
				}
			})
			d, err := inv.(provider.Describer).Describe(context.Background(), provider.Machine{ID: "321"})
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, s := range d.Sections {
				names = append(names, s.Name)
			}
			if !reflect.DeepEqual(names, c.want) {
				t.Fatalf("sections %v, want %v", names, c.want)
			}
			for path, w := range c.check {
				if got := field(d, path); !reflect.DeepEqual(got, w) {
					t.Errorf("%s: got %#v, want %#v", path, got, w)
				}
			}
		})
	}
}

func TestParseCPU(t *testing.T) {
	for _, c := range []struct {
		line string
		want provider.CPU
	}{
		{"AMD Ryzen 5 3600 Hexa-Core", provider.CPU{Model: "AMD Ryzen 5 3600", Cores: 6}},
		{"Intel® Core™ i7-6700 Quad-Core Skylake", provider.CPU{Model: "Intel Core i7-6700", Cores: 4}},
		{"Intel® Xeon® E-2176G Hexa-Core Coffee Lake incl. Hyper-Threading Technology", provider.CPU{Model: "Intel Xeon E-2176G", Cores: 6}},
		{"Intel Core i7-8700 Hexa Core", provider.CPU{Model: "Intel Core i7-8700", Cores: 6}},
		{"AMD Ryzen™ 7 7700 Octa-Core \"Raphael\" (Zen4)", provider.CPU{Model: "AMD Ryzen 7 7700", Cores: 8}},
		{"Intel(R) Xeon(R) W-2145 Octa-Core", provider.CPU{Model: "Intel Xeon W-2145", Cores: 8}},
		{"Intel® Xeon® E5-1650 v4 Deca-Core", provider.CPU{Model: "Intel Xeon E5-1650 v4", Cores: 10}},
		{"AMD Ryzen 9 3900 Dodeca-Core", provider.CPU{Model: "AMD Ryzen 9 3900", Cores: 12}},
		{"AMD Ryzen 9 5950X Hexadeca-Core", provider.CPU{Model: "AMD Ryzen 9 5950X", Cores: 16}},
		{"Intel® Core™ i5-13500 14-Core (Hybrid)", provider.CPU{Model: "Intel Core i5-13500", Cores: 14}},
		{"AMD EPYC™ 7502P 32-Core \"Rome\" (Zen2)", provider.CPU{Model: "AMD EPYC 7502P", Cores: 32}},
		{"AMD Ryzen™ 9 5950X 16 Cores / 32 Threads", provider.CPU{Model: "AMD Ryzen 9 5950X", Cores: 16, Threads: 32}},
		{"AMD Ryzen 9 7950X3D (16 Cores, 32 Threads)", provider.CPU{Model: "AMD Ryzen 9 7950X3D", Cores: 16, Threads: 32}},
		{"Ampere® Altra® Q80-30 80-core", provider.CPU{Model: "Ampere Altra Q80-30", Cores: 80}},
		{"2 x Intel® Xeon® Gold 6130 16-Core", provider.CPU{Model: "Intel Xeon Gold 6130", Cores: 32}},
		{"Intel Xeon E3-1275v6", provider.CPU{Model: "Intel Xeon E3-1275v6"}},
	} {
		got, ok := parseCPU(strings.Join(strings.Fields(trademarks.Replace(c.line)), " "))
		if !ok || got != c.want {
			t.Errorf("%q: got %+v (%v), want %+v", c.line, got, ok, c.want)
		}
	}
	for _, line := range []string{"Unlimited traffic", "1 Gbit/s port", "Hardware RAID controller"} {
		if got, ok := parseCPU(line); ok {
			t.Errorf("%q taken for a CPU: %+v", line, got)
		}
	}
}

func TestParseDescription(t *testing.T) {
	const (
		gib = 1 << 30
		gb  = 1_000_000_000
		tb  = 1_000_000_000_000
	)
	disks := func(n int, size provider.Bytes, typ string) []provider.Disk {
		out := make([]provider.Disk, n)
		for i := range out {
			out[i] = provider.Disk{Size: size, Type: typ}
		}
		return out
	}
	for _, c := range []struct {
		name   string
		lines  []string
		cpu    provider.CPU
		memory provider.Bytes
		disks  []provider.Disk
	}{
		{
			name:   "AX41-NVMe",
			lines:  []string{"AMD Ryzen 5 3600 Hexa-Core", "64 GB DDR4 RAM", "2 x 512 GB NVMe SSD"},
			cpu:    provider.CPU{Model: "AMD Ryzen 5 3600", Cores: 6},
			memory: 64 * gib, disks: disks(2, 512*gb, "nvme"),
		},
		{
			name:   "ECC memory, hard drives",
			lines:  []string{"Intel® Xeon® E-2276G Hexa-Core", "128 GB DDR4 ECC RAM", "2 x 16 TB SATA Enterprise Hard Drive"},
			cpu:    provider.CPU{Model: "Intel Xeon E-2276G", Cores: 6},
			memory: 128 * gib, disks: disks(2, 16*tb, "hdd"),
		},
		{
			name:   "a terabyte of memory, one datacenter SSD",
			lines:  []string{"AMD EPYC™ 9454P 48-Core \"Genoa\" (Zen4)", "1 TB DDR5 ECC", "1.92 TB NVMe SSD Datacenter Edition"},
			cpu:    provider.CPU{Model: "AMD EPYC 9454P", Cores: 48},
			memory: 1 << 40, disks: disks(1, 1920*gb, "nvme"),
		},
		{
			name:   "two kinds of disks",
			lines:  []string{"AMD Ryzen™ 7 3700X Octa-Core", "64 GB DDR4 ECC RAM", "4 x 3.84 TB NVMe SSD", "2 x 2 TB SATA HDD"},
			cpu:    provider.CPU{Model: "AMD Ryzen 7 3700X", Cores: 8},
			memory: 64 * gib, disks: append(disks(4, 3840*gb, "nvme"), disks(2, 2*tb, "hdd")...),
		},
		{
			name:   "SATA SSDs, modules, a decimal comma",
			lines:  []string{"Intel Core i7-6700 Quad-Core", "4 x 16 GB DDR4", "2 x 480 GB SATA SSD", "1 x 1,92 TB NVMe SSD"},
			cpu:    provider.CPU{Model: "Intel Core i7-6700", Cores: 4},
			memory: 64 * gib, disks: append(disks(2, 480*gb, "ssd"), disks(1, 1920*gb, "nvme")...),
		},
		{
			name:   "a drive of no stated type, no space before the unit",
			lines:  []string{"2 x 4TB SATA", "32GB DDR4 RAM"},
			memory: 32 * gib, disks: disks(2, 4*tb, ""),
		},
		{
			name: "a graphics card and other lines",
			lines: []string{"Intel® Core™ i9-13900 24-Core (Hybrid)", "NVIDIA RTX™ 4000 SFF Ada Generation", "20 GB GDDR6 ECC graphics memory",
				"64 GB DDR5 ECC", "2 x 1.92 TB NVMe SSD Datacenter Edition", "1 Gbit/s port", "100 GB Backup Space", "Unlimited traffic", ""},
			cpu:    provider.CPU{Model: "Intel Core i9-13900", Cores: 24},
			memory: 64 * gib, disks: disks(2, 1920*gb, "nvme"),
		},
		{name: "nothing to read", lines: []string{"Server Auction", "Unlimited traffic"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			hw := parseDescription(c.lines)
			var want []string
			for _, l := range c.lines {
				if l != "" {
					want = append(want, l)
				}
			}
			if hw.Source != provider.HardwareFromCatalog || hw.CPU != c.cpu || hw.Memory != c.memory ||
				!reflect.DeepEqual(hw.Disks, c.disks) || !reflect.DeepEqual(hw.Description, want) {
				t.Errorf("\n got %+v\nwant cpu %+v, memory %d, disks %+v, description %q", hw, c.cpu, c.memory, c.disks, want)
			}
		})
	}
}

func TestProductKey(t *testing.T) {
	products := indexProducts([]Product{
		{ID: "AX41-NVMe", Name: "Dedicated Server AX41-NVMe"},
		{ID: "EX101-X", Name: "DEDICATED SERVER EX101"},
		// a name that is another product's ID does not take its place
		{ID: "AX41", Name: "Dedicated Server AX41-NVMe"},
	})
	for product, want := range map[string]string{
		"AX41-NVMe": "AX41-NVMe", "ax41 nvme": "AX41-NVMe", "AX41NVMe": "AX41-NVMe", " AX41 - NVMe ": "AX41-NVMe",
		"EX101": "EX101-X", "ex101-x": "EX101-X", "AX41": "AX41",
		"Server Auction": "", "Dedicated Server": "",
	} {
		if got := products[productKey(product)].ID; got != want {
			t.Errorf("%q: found %q, want %q", product, got, want)
		}
	}
}

// TestHardwareCatalogWaitersLeave: while a fetch of the catalog hangs, a
// caller whose context ends returns at once instead of waiting for it.
func TestHardwareCatalogWaitersLeave(t *testing.T) {
	fakeClock(t)
	arrived, release := make(chan struct{}, 10), make(chan struct{})
	p, count := robotWithCatalog(t, func(w http.ResponseWriter) {
		arrived <- struct{}{}
		<-release
		serveCatalog(w)
	})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	hr := p.(provider.HardwareReporter)
	m := provider.Machine{ID: "321", Product: "AX41-NVMe"}

	first := make(chan error, 1)
	go func() {
		_, err := hr.Hardware(context.Background(), m)
		first <- err
	}()
	<-arrived

	// a caller with a deadline, and one that gives up
	timed, cancelTimed := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelTimed()
	canceled, cancel := context.WithCancel(context.Background())
	results := make(chan error, 2)
	for _, ctx := range []context.Context{timed, canceled} {
		go func() {
			_, err := hr.Hardware(ctx, m)
			results <- err
		}()
	}
	cancel()
	for range 2 {
		select {
		case err := <-results:
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				t.Errorf("a caller whose context ended: %v; want its context's error", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("a caller whose context ended still waits for another caller's fetch")
			unblock()
		}
	}

	unblock()
	if err := <-first; err != nil {
		t.Errorf("the caller that waited: %v", err)
	}
	if n := count("/order/server/product"); n != 1 {
		t.Errorf("%d catalog requests, want 1", n)
	}
}

// TestHardwareCatalogFirstCallerLeaves: the caller whose call started the
// fetch gives up; the fetch goes on, and the callers that wait get its
// catalog without a second request.
func TestHardwareCatalogFirstCallerLeaves(t *testing.T) {
	fakeClock(t)
	arrived, release := make(chan struct{}, 10), make(chan struct{})
	p, count := robotWithCatalog(t, func(w http.ResponseWriter) {
		arrived <- struct{}{}
		<-release
		serveCatalog(w)
	})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	hr := p.(provider.HardwareReporter)
	m := provider.Machine{ID: "321", Product: "AX41-NVMe"}

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() {
		_, err := hr.Hardware(ctx, m)
		first <- err
	}()
	<-arrived
	second := make(chan error, 1)
	go func() {
		_, err := hr.Hardware(context.Background(), m)
		second <- err
	}()
	cancel()
	select {
	case err := <-first:
		if err == nil {
			t.Error("the caller that gave up got the catalog")
		}
	case <-time.After(2 * time.Second):
		t.Error("the caller that gave up still waits")
	}
	unblock()
	if err := <-second; err != nil {
		t.Errorf("the caller that waited: %v", err)
	}
	if n := count("/order/server/product"); n != 1 {
		t.Errorf("%d catalog requests, want 1", n)
	}
	if _, err := hr.Hardware(context.Background(), m); err != nil || count("/order/server/product") != 1 {
		t.Errorf("afterwards: %v, %d catalog requests", err, count("/order/server/product"))
	}
}

// TestHardwareCatalogFetchTimeout: a fetch has a time limit of its own,
// so that callers without a deadline do not wait for ever on an API that
// does not answer; its failure is kept like another.
func TestHardwareCatalogFetchTimeout(t *testing.T) {
	fakeClock(t)
	saved := catalogFetchTimeout
	catalogFetchTimeout = 50 * time.Millisecond
	t.Cleanup(func() { catalogFetchTimeout = saved })
	release := make(chan struct{})
	p, count := robotWithCatalog(t, func(w http.ResponseWriter) {
		<-release
		serveCatalog(w)
	})
	t.Cleanup(func() { close(release) })
	hr := p.(provider.HardwareReporter)
	m := provider.Machine{ID: "321", Product: "AX41-NVMe"}
	done := make(chan error, 1)
	go func() {
		_, err := hr.Hardware(context.Background(), m)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, provider.ErrHardwareUnknown) {
			t.Errorf("got %v; want the failed request", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a fetch that hangs is not given up")
	}
	if _, err := hr.Hardware(context.Background(), m); err == nil || count("/order/server/product") != 1 {
		t.Errorf("again: %v, %d catalog requests; want the kept failure", err, count("/order/server/product"))
	}
}

// TestHardwareCatalogKeptOnFailure: when the catalog is due again and
// Robot fails for now, the catalog fetched before is still used, and Robot
// is asked again after catalogRetry; a refusal is not a failure for now,
// and drops it.
func TestHardwareCatalogKeptOnFailure(t *testing.T) {
	clock := fakeClock(t)
	var mu sync.Mutex
	status, body := http.StatusOK, catalogJSON
	set := func(s int, b string) {
		mu.Lock()
		defer mu.Unlock()
		status, body = s, b
	}
	p, count := robotWithCatalog(t, func(w http.ResponseWriter) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
		w.Write([]byte(body))
	})
	hr := p.(provider.HardwareReporter)
	m := provider.Machine{ID: "321", Product: "AX41-NVMe"}
	check := func(when string, requests int, ok bool) {
		t.Helper()
		hw, err := hr.Hardware(context.Background(), m)
		switch {
		case ok && (err != nil || hw.CPU.Model != "AMD Ryzen 5 3600"):
			t.Errorf("%s: %+v, %v; want the AX41-NVMe", when, hw, err)
		case !ok && !errors.Is(err, provider.ErrHardwareUnknown):
			t.Errorf("%s: %+v, %v; want ErrHardwareUnknown", when, hw, err)
		}
		if n := count("/order/server/product"); n != requests {
			t.Errorf("%s: %d catalog requests, want %d", when, n, requests)
		}
	}
	check("fetched", 1, true)
	set(http.StatusInternalServerError, `{"error":{"status":500,"code":"INTERNAL_ERROR","message":"Internal error"}}`)
	*clock = clock.Add(catalogTTL + time.Second)
	check("due, Robot fails", 2, true)
	check("within the retry", 2, true)
	set(http.StatusForbidden, `{"error":{"status":403,"code":"RATE_LIMIT_EXCEEDED","message":"rate limit exceeded"}}`)
	*clock = clock.Add(catalogRetry + time.Second)
	check("after the retry, rate limited", 3, true)
	set(http.StatusOK, catalogJSON)
	*clock = clock.Add(catalogRetry + time.Second)
	check("after the retry, fetched", 4, true)
	*clock = clock.Add(catalogRetry + time.Second)
	check("fresh again", 4, true)
	set(http.StatusUnauthorized, `{"error":{"status":401,"code":"UNAUTHORIZED","message":"Unauthorized"}}`)
	*clock = clock.Add(catalogTTL + time.Second)
	check("due, refused", 5, false)
}

// TestHardwareDescriptionSaysNothing: a product the catalog lists with a
// description that names no hardware is ErrHardwareUnknown, not hardware
// without facts.
func TestHardwareDescriptionSaysNothing(t *testing.T) {
	fakeClock(t)
	p, _ := robotWithCatalog(t, func(w http.ResponseWriter) {
		w.Write([]byte(`[
		  {"product": {"id": "XY1", "name": "Dedicated Server XY1", "description": []}},
		  {"product": {"id": "XY2", "name": "Dedicated Server XY2", "description": ["Configurable server", "Unlimited traffic"]}},
		  {"product": {"id": "XY3", "name": "Dedicated Server XY3", "description": ["2 x 4 TB SATA HDD"]}}
		]`))
	})
	hr := p.(provider.HardwareReporter)
	for _, product := range []string{"XY1", "XY2"} {
		if hw, err := hr.Hardware(context.Background(), provider.Machine{ID: "321", Product: product}); !errors.Is(err, provider.ErrHardwareUnknown) || hw != nil {
			t.Errorf("%s: %+v, %v; want ErrHardwareUnknown", product, hw, err)
		}
	}
	// one fact is enough
	if hw, err := hr.Hardware(context.Background(), provider.Machine{ID: "321", Product: "XY3"}); err != nil || len(hw.Disks) != 2 {
		t.Errorf("XY3: %+v, %v", hw, err)
	}
}
