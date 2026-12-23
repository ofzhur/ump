package hetznercloud

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/internal/provider"
)

func page(id int, name string, next string) string {
	return fmt.Sprintf(`{"servers":[{"id":%d,"name":"%s","status":"running",
      "public_net":{"ipv4":{"ip":"198.51.100.%d"},"ipv6":{"ip":"2001:db8:c0ff:ee%d::/64"}},
      "server_type":{"name":"cx22","architecture":"x86","deprecated":false,"prices":[{"location":"fsn1","price_monthly":{"net":"3.7900000000","gross":"4.5101000000"}},{"location":"nbg1","price_monthly":{"net":"3.7900000000","gross":"4.5101000000"}}]},
      "datacenter":null,"location":{"name":"fsn1","description":"Falkenstein DC Park 1","city":"Falkenstein","country":"DE","network_zone":"eu-central"},
      "labels":{"env":"prod"},"rescue_enabled":false}],
      "meta":{"pagination":{"page":%d,"per_page":50,"next_page":%s,"total_entries":2}}}`, id, name, id, id, id, next)
}

func TestListServersPaginates(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"code":"unauthorized","message":"unable to authenticate"}}`))
			return
		}
		if r.URL.Path != "/servers" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		pages = append(pages, r.URL.Query().Get("page"))
		switch r.URL.Query().Get("page") {
		case "1":
			w.Write([]byte(page(1, "edge-01", "2")))
		case "2":
			w.Write([]byte(page(2, "edge-02", "null")))
		default:
			t.Errorf("unexpected page %q", r.URL.Query().Get("page"))
		}
	}))
	defer srv.Close()
	p, err := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	ms, err := p.(provider.Inventory).List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || len(ms) != 2 {
		t.Fatalf("pages %v, machines %d", pages, len(ms))
	}
	want := provider.Machine{Provider: "hetzner-cloud", Account: "hc", ID: "1", Name: "edge-01", Kind: provider.KindCloud, Arch: "amd64",
		IPv4: "198.51.100.1", IPv6: "2001:db8:c0ff:ee1::/64", Location: "fsn1", Product: "cx22", Status: "running",
		Labels: map[string]string{"env": "prod"}, Price: &provider.Price{Amount: 3.79, Currency: "EUR", Period: "month", Source: "provider", Note: "net"}}
	got := ms[0]
	if got.Labels["env"] != "prod" {
		t.Errorf("labels not mapped: %v", got.Labels)
	}
	got.Labels, want.Labels = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("machine 0:\n got %+v\nwant %+v", got, want)
	}
}

func TestUnauthorized(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"code":"unauthorized","message":"unable to authenticate"}}`))
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "bad", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	_, err := p.(provider.Inventory).List(context.Background())
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 401 || apiErr.Code != "unauthorized" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNoPublicNet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"servers":[{"id":7,"name":"private","status":"off","public_net":{"ipv4":null,"ipv6":null},
		  "server_type":{"name":"cax11"},"datacenter":{"name":"hel1-dc2","location":{"name":"hel1"}},"location":{"name":"hel1"},"labels":{}}],
		  "meta":{"pagination":{"page":1,"next_page":null}}}`))
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	ms, err := p.(provider.Inventory).List(context.Background())
	if err != nil || len(ms) != 1 {
		t.Fatalf("got %v, %v", ms, err)
	}
	if ms[0].IPv4 != "" || ms[0].IPv6 != "" || ms[0].Labels != nil || ms[0].Status != "off" || ms[0].Location != "hel1-dc2" {
		t.Errorf("unexpected machine: %+v", ms[0])
	}
}

// TestPriceWithDatacenter: the type's prices are per location ("fsn1"),
// while the machine's Location is the datacenter ("fsn1-dc14") where the
// API sends one; the price is found by the location all the same.
func TestPriceWithDatacenter(t *testing.T) {
	const server = `{"id":%d,"name":"edge-0%d","status":"running","public_net":{"ipv4":{"ip":"198.51.100.%d"},"ipv6":null},
	  "server_type":{"name":"cx22","architecture":"x86","prices":[
	    {"location":"fsn1","price_monthly":{"net":"3.7900000000","gross":"4.5101000000"}},
	    {"location":"hel1","price_monthly":{"net":"4.1500000000","gross":"4.9385000000"}}]},
	  "datacenter":%s,"location":%s,"labels":{}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/servers":
			fmt.Fprintf(w, `{"servers":[`+server+`,`+server+`],"meta":{"pagination":{"page":1,"next_page":null}}}`,
				1, 1, 1, `{"name":"fsn1-dc14","location":{"name":"fsn1"}}`, `{"name":"fsn1"}`,
				2, 2, 2, `{"name":"HEL1-DC2","location":{"name":"HEL1"}}`, `null`)
		case "/servers/1":
			fmt.Fprintf(w, `{"server":`+server+`}`, 1, 1, 1, `{"name":"fsn1-dc14","location":{"name":"fsn1"}}`, `{"name":"fsn1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	ms, err := p.(provider.Inventory).List(context.Background())
	if err != nil || len(ms) != 2 {
		t.Fatalf("got %v, %v", ms, err)
	}
	for i, want := range []struct {
		location string
		price    float64
	}{{"fsn1-dc14", 3.79}, {"hel1-dc2", 4.15}} {
		m := ms[i]
		if m.Location != want.location || m.Price == nil || m.Price.Amount != want.price {
			t.Errorf("machine %s: location %q, price %+v; want %q, %v", m.ID, m.Location, m.Price, want.location, want.price)
		}
	}
	d, err := p.(provider.Describer).Describe(context.Background(), provider.Machine{ID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Location != "fsn1-dc14" || d.Price == nil || d.Price.Amount != 3.79 {
		t.Errorf("described: location %q, price %+v", d.Location, d.Price)
	}
}

const serverDetailJSON = `{"server":{"id":42,"name":"edge-01","status":"running","created":"2026-01-02T03:04:05+00:00",
  "public_net":{"ipv4":{"ip":"198.51.100.1","blocked":false,"dns_ptr":"edge-01.example.net"},
    "ipv6":{"ip":"2001:db8:c0ff:ee1::/64","blocked":false,"dns_ptr":[{"ip":"2001:db8:c0ff:ee1::1","dns_ptr":"edge-01.example.net"}]},
    "floating_ips":[7],"firewalls":[{"id":3,"status":"applied"}]},
  "private_net":[{"network":99,"ip":"10.0.1.5","alias_ips":[],"mac_address":"86:00:00:2a:7d:e0"}],
  "server_type":{"name":"cx22","description":"CX22","cores":2,"memory":4.0,"disk":40,"cpu_type":"shared","architecture":"x86"},
  "datacenter":{"name":"fsn1-dc14","description":"Falkenstein 1 virtual DC 14","location":{"name":"fsn1","city":"Falkenstein","country":"DE","network_zone":"eu-central"}},
  "image":{"id":1,"name":"debian-12","description":"Debian 12","os_flavor":"debian","os_version":"12","type":"system"},
  "iso":null,"volumes":[11,12],"protection":{"delete":true,"rebuild":true},"labels":{"env":"prod"},
  "rescue_enabled":false,"locked":false,"backup_window":"22-02","placement_group":null,"primary_disk_size":40,
  "included_traffic":21990232555520,"outgoing_traffic":123,"ingoing_traffic":null}}`

func TestDescribe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/servers/42" {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(serverDetailJSON))
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	d, err := p.(provider.Describer).Describe(context.Background(), provider.Machine{ID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "edge-01" || d.Labels["env"] != "prod" || d.Location != "fsn1-dc14" {
		t.Errorf("machine: %+v", d.Machine)
	}
	want := map[string]any{
		"Server/backup_window": "22-02", "Server/placement_group": nil, "Server/volumes": []string{"11", "12"},
		"Server/primary_disk": provider.DecimalBytes(40_000_000_000), "Type/disk": provider.DecimalBytes(40_000_000_000),
		"Type/memory": provider.Bytes(4 << 30), "Type/cores": 2, "Type/cpu_type": "shared",
		"Image/name": "Debian 12", "Image/os_version": "12", "Image/iso": nil,
		"Location/location": "fsn1", "Location/datacenter": "fsn1-dc14", "Location/city": "Falkenstein", "Location/network_zone": "eu-central",
		"Network/ipv4_dns_ptr": "edge-01.example.net", "Network/ipv6_dns_ptr": []string{"2001:db8:c0ff:ee1::1 edge-01.example.net"},
		"Network/floating_ips": []string{"7"}, "Network/private_networks": []string{"10.0.1.5 on network 99 (86:00:00:2a:7d:e0)"},
		"Network/firewalls": []string{"3 (applied)"},
		"Traffic/included":  provider.Bytes(21990232555520), "Traffic/ingoing": nil,
		"Protection/delete": true,
	}
	for path, w := range want {
		if got := field(d, path); !reflect.DeepEqual(got, w) {
			t.Errorf("%s: got %#v (%T), want %#v", path, got, got, w)
		}
	}
	// disks print as they are sold, 1000-based, like Hardware's; memory
	// 1024-based
	if got := fmt.Sprint(field(d, "Server/primary_disk")); got != "40 GB" {
		t.Errorf("primary disk prints %q", got)
	}
	if got := fmt.Sprint(field(d, "Type/memory")); got != "4 GB" {
		t.Errorf("memory prints %q", got)
	}
	if _, err := p.(provider.Describer).Describe(context.Background(), provider.Machine{ID: "x"}); err == nil {
		t.Error("non-numeric ID accepted")
	}
}

func field(d *provider.Details, path string) any {
	section, key, _ := strings.Cut(path, "/")
	for _, s := range d.Sections {
		if s.Name != section {
			continue
		}
		for _, it := range s.Items {
			if it.Key == key {
				return it.Value
			}
		}
	}
	return nil
}

func TestRename(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/servers/42" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Name != "prod-edge-01" {
			t.Errorf("body: %+v %v", body, err)
		}
		if body.Name == "prod-edge-01" && r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		w.Write([]byte(strings.Replace(serverDetailJSON, `"name":"edge-01"`, `"name":"prod-edge-01"`, 1)))
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	m, err := p.(provider.Renamer).Rename(context.Background(), provider.Machine{ID: "42"}, "prod-edge-01")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "prod-edge-01" || m.ID != "42" || m.Labels["env"] != "prod" {
		t.Errorf("renamed machine: %+v", m)
	}
}

func TestRenameConflict(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":{"code":"uniqueness_error","message":"server name is already used"}}`))
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	_, err := p.(provider.Renamer).Rename(context.Background(), provider.Machine{ID: "42"}, "taken")
	if err == nil || err.Error() != "hetzner-cloud: the name is already used in this project (uniqueness_error, HTTP 409)" {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestReverseDNS(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/servers/42":
			w.Write([]byte(serverDetailJSON))
		case r.Method == http.MethodPost && r.URL.Path == "/servers/42/actions/change_dns_ptr":
			var body struct {
				IP     string  `json:"ip"`
				DNSPtr *string `json:"dns_ptr"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			ptr := "<null>"
			if body.DNSPtr != nil {
				ptr = *body.DNSPtr
			}
			got = append(got, body.IP+"="+ptr)
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"action":{"id":1,"status":"success"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	rd := p.(provider.ReverseDNS)
	m := provider.Machine{ID: "42"}
	ptrs, err := rd.PTRs(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.PTR{{IP: "198.51.100.1", Name: "edge-01.example.net"}, {IP: "2001:db8:c0ff:ee1::1", Name: "edge-01.example.net"}}
	if !reflect.DeepEqual(ptrs, want) {
		t.Errorf("PTRs: got %+v, want %+v", ptrs, want)
	}
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("198.51.100.1"), "new.example.net"); err != nil {
		t.Fatal(err)
	}
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("2001:db8:c0ff:ee1::5"), ""); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "198.51.100.1=new.example.net,2001:db8:c0ff:ee1::5=<null>" {
		t.Errorf("actions: %v", got)
	}
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("203.0.113.9"), "x"); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Errorf("foreign address: %v", err)
	}
}

func TestPowerAndRescue(t *testing.T) {
	actionPoll = time.Millisecond
	var log []string
	rescue := false
	keys := map[string]int64{"0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0": 7}
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/servers/42":
			body := serverDetailJSON
			if rescue {
				body = strings.Replace(body, `"rescue_enabled":false`, `"rescue_enabled":true`, 1)
			}
			w.Write([]byte(body))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/servers/actions/"):
			polls++
			status := "running"
			if polls >= 2 {
				status = "success"
			}
			w.Write([]byte(`{"action":{"id":900,"command":"reset_server","status":"` + status + `","progress":50}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/ssh_keys":
			fp := r.URL.Query().Get("fingerprint")
			if id, ok := keys[fp]; ok {
				w.Write([]byte(fmt.Sprintf(`{"ssh_keys":[{"id":%d,"name":"k","fingerprint":"%s"}]}`, id, fp)))
				return
			}
			w.Write([]byte(`{"ssh_keys":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/ssh_keys":
			var body struct {
				Name, PublicKey string `json:"-"`
				N               string `json:"name"`
				P               string `json:"public_key"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if body.N == "laptop" {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":{"code":"uniqueness_error","message":"name taken"}}`))
				return
			}
			keys["d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81"] = 8
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"ssh_key":{"id":8,"name":"` + body.N + `","fingerprint":"d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81"}}`))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/servers/42/actions/"):
			action := strings.TrimPrefix(r.URL.Path, "/servers/42/actions/")
			switch action {
			case "enable_rescue":
				var body struct {
					Type    string  `json:"type"`
					SSHKeys []int64 `json:"ssh_keys"`
				}
				json.NewDecoder(r.Body).Decode(&body)
				if body.Type != "linux64" || len(body.SSHKeys) != 2 {
					t.Errorf("enable_rescue body: %+v", body)
				}
				rescue = true
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"action":{"id":901,"command":"enable_rescue","status":"success","progress":100},"root_password":"s3cret"}`))
			case "disable_rescue":
				rescue = false
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"action":{"id":902,"command":"disable_rescue","status":"success","progress":100}}`))
			case "reset":
				polls = 0
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"action":{"id":900,"command":"reset_server","status":"running","progress":0}}`))
			case "reboot", "poweroff", "poweron", "shutdown":
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"action":{"id":903,"command":"` + action + `","status":"success","progress":100}}`))
			default:
				t.Errorf("unexpected action %s", action)
				http.NotFound(w, r)
			}
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	pw := p.(provider.Power)
	m := provider.Machine{ID: "42", IPv4: "198.51.100.1"}

	if st, err := pw.PowerState(context.Background(), m); err != nil || st != provider.PowerOn {
		t.Errorf("PowerState: %v %v", st, err)
	}
	if err := pw.Reboot(context.Background(), m, provider.RebootHard); err != nil {
		t.Fatal(err)
	}
	if polls < 2 {
		t.Errorf("reset action not polled to completion: %d polls", polls)
	}
	if err := pw.Reboot(context.Background(), m, provider.RebootSoft); err != nil {
		t.Fatal(err)
	}
	if err := pw.Reboot(context.Background(), m, provider.RebootPowerCycle); err != nil {
		t.Fatal(err)
	}
	if err := pw.PowerOff(context.Background(), m, false); err != nil {
		t.Fatal(err)
	}
	if err := pw.PowerOn(context.Background(), m); err != nil {
		t.Fatal(err)
	}

	rs := p.(provider.Rescue)
	if on, _ := rs.RescueEnabled(context.Background(), m); on {
		t.Error("rescue reported enabled")
	}
	info, err := rs.EnableRescue(context.Background(), m, provider.RescueOptions{Keys: []provider.PublicKey{
		{Name: "ops", Fingerprint: "0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0", Data: "ssh-rsa AAAA..."},
		{Name: "laptop", Fingerprint: "d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81", Data: "ssh-ed25519 AAAA..."},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if info.Password != "s3cret" || info.User != "root" || info.Address != "198.51.100.1" {
		t.Errorf("rescue info: %+v", info)
	}
	// ops was there already, laptop was registered
	if want := []string{"d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81"}; !reflect.DeepEqual(info.RegisteredKeys, want) {
		t.Errorf("RegisteredKeys: %q; want %q", info.RegisteredKeys, want)
	}
	if on, _ := rs.RescueEnabled(context.Background(), m); !on {
		t.Error("rescue not enabled")
	}
	if err := rs.DisableRescue(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if err := rs.DisableRescue(context.Background(), m); err != nil {
		t.Errorf("disable when already disabled: %v", err)
	}
	joined := strings.Join(log, "\n")
	for _, want := range []string{"POST /servers/42/actions/reset", "POST /servers/42/actions/reboot", "POST /servers/42/actions/poweroff", "POST /servers/42/actions/poweron",
		"POST /servers/42/actions/shutdown", "GET /ssh_keys?fingerprint=0f%3A1e", "POST /ssh_keys", "POST /servers/42/actions/enable_rescue", "POST /servers/42/actions/disable_rescue"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing request %q in:\n%s", want, joined)
		}
	}
	if strings.Count(joined, "POST /ssh_keys") != 2 {
		t.Errorf("the clashing key name should be retried once:\n%s", joined)
	}
	if strings.Count(joined, "POST /servers/42/actions/disable_rescue") != 1 {
		t.Errorf("disable_rescue should run once:\n%s", joined)
	}
}

func TestHardware(t *testing.T) {
	status := http.StatusOK
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.Method != http.MethodGet || r.URL.Path != "/servers/42" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			w.Write([]byte(`{"error":{"code":"not_found","message":"server with ID '42' not found"}}`))
			return
		}
		w.Write([]byte(serverDetailJSON))
	}))
	defer srv.Close()
	p, err := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	hr, ok := p.(provider.HardwareReporter)
	if !ok {
		t.Fatal("hetzner-cloud does not implement provider.HardwareReporter")
	}
	if !hasCapability(p, provider.CapHardware) || !hasCapability(Type, provider.CapHardware) {
		t.Errorf("capabilities without hardware: %v", p.Capabilities())
	}
	hw, err := hr.Hardware(context.Background(), provider.Machine{ID: "42"})
	if err != nil {
		t.Fatal(err)
	}
	want := &provider.Hardware{
		Source:      provider.HardwareFromAPI,
		Arch:        "amd64",
		CPU:         provider.CPU{Cores: 2, Type: "shared"},
		Memory:      4 << 30,
		Disks:       []provider.Disk{{Size: 40_000_000_000, Type: provider.DiskNVMe}},
		Description: []string{"CX22"},
	}
	if !reflect.DeepEqual(hw, want) {
		t.Errorf("hardware:\n got %+v\nwant %+v", hw, want)
	}
	if len(requests) != 1 {
		t.Errorf("requests: %v", requests)
	}

	if _, err := hr.Hardware(context.Background(), provider.Machine{ID: "edge-01"}); err == nil || !strings.Contains(err.Error(), "not a server ID") {
		t.Errorf("non-numeric ID: %v", err)
	}
	status = http.StatusNotFound
	if _, err := hr.Hardware(context.Background(), provider.Machine{ID: "42"}); !provider.IsNotFound(err) || errors.Is(err, provider.ErrHardwareUnknown) {
		t.Errorf("a server the project no longer has: %v", err)
	}
}

func TestHardwareFromServerType(t *testing.T) {
	for _, c := range []struct {
		name        string
		typ         string // the server_type object
		primaryDisk int
		want        *provider.Hardware
	}{
		{
			name: "arm",
			typ:  `{"name":"cax21","description":"CAX21","cores":4,"memory":8.0,"disk":80,"cpu_type":"shared","storage_type":"local","architecture":"arm"}`,
			want: &provider.Hardware{Source: "api", Arch: "arm64", CPU: provider.CPU{Cores: 4, Type: "shared"}, Memory: 8 << 30,
				Disks: []provider.Disk{{Size: 80e9, Type: "nvme"}}, Description: []string{"CAX21"}},
		},
		{
			name: "dedicated vCPUs",
			typ:  `{"name":"ccx13","description":"CCX13 Dedicated CPU","cores":2,"memory":8,"disk":80,"cpu_type":"dedicated","storage_type":"local","architecture":"x86"}`,
			want: &provider.Hardware{Source: "api", Arch: "amd64", CPU: provider.CPU{Cores: 2, Type: "dedicated"}, Memory: 8 << 30,
				Disks: []provider.Disk{{Size: 80e9, Type: "nvme"}}, Description: []string{"CCX13 Dedicated CPU"}},
		},
		{
			name:        "rescaled without the disk",
			typ:         `{"name":"cpx31","description":"CPX 31","cores":4,"memory":8,"disk":160,"cpu_type":"shared","architecture":"x86"}`,
			primaryDisk: 80,
			want: &provider.Hardware{Source: "api", Arch: "amd64", CPU: provider.CPU{Cores: 4, Type: "shared"}, Memory: 8 << 30,
				Disks: []provider.Disk{{Size: 80e9, Type: "nvme"}}, Description: []string{"CPX 31"}},
		},
		{
			name: "fractional memory, network storage",
			typ:  `{"name":"cx11-ceph","description":"CX11 Network","cores":1,"memory":0.5,"disk":20,"cpu_type":"shared","storage_type":"network","architecture":"x86"}`,
			want: &provider.Hardware{Source: "api", Arch: "amd64", CPU: provider.CPU{Cores: 1, Type: "shared"}, Memory: 512 << 20,
				Disks: []provider.Disk{{Size: 20e9}}, Description: []string{"CX11 Network"}},
		},
		{
			name: "unknown architecture, no description",
			typ:  `{"name":"zz1","cores":1,"memory":1,"disk":10,"cpu_type":"shared","architecture":"riscv"}`,
			want: &provider.Hardware{Source: "api", CPU: provider.CPU{Cores: 1, Type: "shared"}, Memory: 1 << 30,
				Disks: []provider.Disk{{Size: 10e9, Type: "nvme"}}},
		},
		{name: "a type that says nothing", typ: `{"name":"cx22"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var st ServerType
			if err := json.Unmarshal([]byte(c.typ), &st); err != nil {
				t.Fatal(err)
			}
			hw, err := hardware(st, c.primaryDisk)
			if c.want == nil {
				if !errors.Is(err, provider.ErrHardwareUnknown) {
					t.Fatalf("got %+v, %v; want ErrHardwareUnknown", hw, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(hw, c.want) {
				t.Errorf("\n got %+v\nwant %+v", hw, c.want)
			}
		})
	}
}

// newKey is a new public key without its fingerprint, and the fingerprint.
func newKey(t *testing.T) (provider.PublicKey, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	return provider.PublicKey{Name: "meshi", Data: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))}, ssh.FingerprintLegacyMD5(pub)
}

// TestEnableRescueKeys: a key given by its public key alone is looked up
// by the fingerprint of its data, and registered only when the project
// does not have it, under another name when its own is taken;
// RescueInfo.RegisteredKeys names the registered ones, also when arming
// fails after. A key without a fingerprint to find it by is refused
// before any request.
func TestEnableRescueKeys(t *testing.T) {
	known, knownFP := newKey(t)
	fresh, freshFP := newKey(t)
	other, otherFP := newKey(t)
	keys := map[string]int64{knownFP: 7} // fingerprint: ID
	names := map[string]bool{"meshi": true}
	var log []string
	refuseArm := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/ssh_keys":
			fp := r.URL.Query().Get("fingerprint")
			if fp == "" {
				t.Errorf("a lookup without a fingerprint: %s", r.URL.RequestURI())
			}
			if id, ok := keys[fp]; ok {
				fmt.Fprintf(w, `{"ssh_keys":[{"id":%d,"name":"meshi","fingerprint":"%s"}]}`, id, fp)
				return
			}
			w.Write([]byte(`{"ssh_keys":[]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/ssh_keys":
			var body struct {
				Name      string `json:"name"`
				PublicKey string `json:"public_key"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(body.PublicKey))
			if err != nil {
				t.Errorf("public_key %q: %v", body.PublicKey, err)
				http.NotFound(w, r)
				return
			}
			fp := ssh.FingerprintLegacyMD5(pub)
			if names[body.Name] {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":{"code":"uniqueness_error","message":"SSH key with the same name already exists"}}`))
				return
			}
			if want := "meshi-" + strings.ReplaceAll(fp, ":", "")[:8]; body.Name != want {
				t.Errorf("name %q; want %q", body.Name, want)
			}
			names[body.Name] = true
			keys[fp] = int64(10 + len(keys))
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"ssh_key":{"id":%d,"name":"%s","fingerprint":"%s"}}`, keys[fp], body.Name, fp)
		case r.Method == http.MethodPost && r.URL.Path == "/servers/42/actions/enable_rescue":
			if refuseArm {
				w.WriteHeader(http.StatusLocked)
				w.Write([]byte(`{"error":{"code":"locked","message":"server is locked"}}`))
				return
			}
			var body struct {
				SSHKeys []int64 `json:"ssh_keys"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if want := []int64{7, keys[freshFP]}; !reflect.DeepEqual(body.SSHKeys, want) {
				t.Errorf("ssh_keys: %v; want %v", body.SSHKeys, want)
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"action":{"id":901,"command":"enable_rescue","status":"success","progress":100},"root_password":"s3cret"}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	rs := p.(provider.Rescue)
	m := provider.Machine{ID: "42", IPv4: "198.51.100.1"}
	ctx := context.Background()
	info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{known, fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{freshFP}; !reflect.DeepEqual(info.RegisteredKeys, want) {
		t.Errorf("RegisteredKeys: %q; want %q", info.RegisteredKeys, want)
	}
	wantLog := []string{"GET /ssh_keys?fingerprint=" + url.QueryEscape(knownFP), "GET /ssh_keys?fingerprint=" + url.QueryEscape(freshFP),
		"POST /ssh_keys", "POST /ssh_keys", "POST /servers/42/actions/enable_rescue"}
	if !reflect.DeepEqual(log, wantLog) {
		t.Errorf("requests: %q; want %q", log, wantLog)
	}

	// arming refused after a key was registered: the key is reported
	refuseArm = true
	info, err = rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{known, other}})
	if err == nil {
		t.Fatal("arming refused: no error")
	}
	if info == nil || !reflect.DeepEqual(info.RegisteredKeys, []string{otherFP}) || info.Password != "" {
		t.Errorf("arming refused: %+v", info)
	}
	// nothing registered before the failure: no RescueInfo
	if info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{known}}); err == nil || info != nil {
		t.Errorf("arming refused, nothing registered: %+v, %v", info, err)
	}

	before := len(log)
	for _, bad := range []provider.PublicKey{{Name: "x"}, {Name: "x", Data: "ssh-ed25519 not-base64"}, {Name: "x", Fingerprint: "SHA256:" + strings.Repeat("A", 43)}} {
		if _, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{bad}}); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	if len(log) != before {
		t.Errorf("requests for keys without an MD5 fingerprint: %v", log[before:])
	}
}

// TestRegisterKey: a key the project does not have is registered (GET
// /ssh_keys?fingerprint=, POST /ssh_keys), under another name when its own
// is taken; one it has is found, also with a token that may only read, and
// keeps the name it has there. Refusals and failures are told apart by the
// *APIError.
func TestRegisterKey(t *testing.T) {
	key, keyFP := newKey(t)
	names := map[string]string{} // fingerprint: name
	var log, posted []string
	var list, post func(w http.ResponseWriter) // the answers in place of the usual ones
	refuse := func(status int, code string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":{"code":"%s","message":"no"}}`, code)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/ssh_keys":
			fp := r.URL.Query().Get("fingerprint")
			name, ok := names[fp]
			switch {
			case list != nil:
				list(w)
			case ok:
				fmt.Fprintf(w, `{"ssh_keys":[{"id":7,"name":"%s","fingerprint":"%s"}]}`, name, fp)
			default:
				w.Write([]byte(`{"ssh_keys":[]}`))
			}
		case r.Method == http.MethodPost && r.URL.Path == "/ssh_keys":
			var body struct {
				Name      string `json:"name"`
				PublicKey string `json:"public_key"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			if body.PublicKey != key.Data {
				t.Errorf("public_key %q; want %q", body.PublicKey, key.Data)
			}
			posted = append(posted, body.Name)
			if post != nil {
				post(w)
				return
			}
			for fp, name := range names {
				if name == body.Name || fp == keyFP {
					refuse(http.StatusConflict, "uniqueness_error")(w)
					return
				}
			}
			names[keyFP] = body.Name
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"ssh_key":{"id":8,"name":"%s","fingerprint":"%s"}}`, body.Name, keyFP)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	kr, ok := p.(provider.KeyRegistrar)
	if !ok {
		t.Fatal("the Cloud provider is no KeyRegistrar")
	}
	ctx := context.Background()
	const get, add = "GET /ssh_keys", "POST /ssh_keys"
	register := func(what string, want provider.RegisteredKey, requests ...string) {
		t.Helper()
		log = nil
		got, err := kr.RegisterKey(ctx, key)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v; want %+v", what, got, err, want)
		}
		if !reflect.DeepEqual(log, requests) {
			t.Errorf("%s: requests %q; want %q", what, log, requests)
		}
	}
	var apiErr *provider.APIError
	fails := func(what string, status int, code string, requests ...string) {
		t.Helper()
		log = nil
		got, err := kr.RegisterKey(ctx, key)
		if !errors.As(err, &apiErr) || apiErr.Status != status || apiErr.Code != code || got != (provider.RegisteredKey{}) {
			t.Errorf("%s: %+v, %v; want HTTP %d %s", what, got, err, status, code)
		}
		if !reflect.DeepEqual(log, requests) {
			t.Errorf("%s: requests %q; want %q", what, log, requests)
		}
	}

	// refused: nothing is registered
	list = refuse(http.StatusUnauthorized, "unauthorized")
	fails("a wrong token", http.StatusUnauthorized, "unauthorized", get)
	list = refuse(http.StatusTooManyRequests, "rate_limit_exceeded")
	fails("the rate limit", http.StatusTooManyRequests, "rate_limit_exceeded", get)
	list = refuse(http.StatusServiceUnavailable, "unavailable")
	fails("an outage", http.StatusServiceUnavailable, "unavailable", get)
	list, post = nil, refuse(http.StatusForbidden, "resource_limit_exceeded")
	fails("a full project", http.StatusForbidden, "resource_limit_exceeded", get, add)
	// a token that may only read is refused for a key that is missing, and
	// finds one a person added
	post = refuse(http.StatusForbidden, "forbidden")
	fails("a token with read permission", http.StatusForbidden, "forbidden", get, add)
	names[keyFP] = "laptop"
	register("a token with read permission, the key is there", provider.RegisteredKey{Name: "laptop", Fingerprint: keyFP}, get)
	// another caller registers the key between the look and the request
	delete(names, keyFP)
	post = func(w http.ResponseWriter) {
		names[keyFP] = "theirs"
		refuse(http.StatusConflict, "uniqueness_error")(w)
	}
	fails("two callers", http.StatusConflict, "uniqueness_error", get, add, add)
	register("the call after", provider.RegisteredKey{Name: "theirs", Fingerprint: keyFP}, get)
	// the project gets the key, and the answer is cut short
	delete(names, keyFP)
	post = func(w http.ResponseWriter) {
		names[keyFP] = "meshi"
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"ssh_key":`))
	}
	fails("half an answer", http.StatusCreated, "", get, add)
	register("the call after half an answer", provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP}, get)
	// the project gets the key, and the answer does not have it
	delete(names, keyFP)
	post = func(w http.ResponseWriter) {
		names[keyFP] = "meshi"
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("{}"))
	}
	fails("an answer without the key", 0, "", get, add)
	register("the call after an answer without the key", provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP}, get)

	delete(names, keyFP)
	post = nil
	register("a new key", provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP, Created: true}, get, add)
	register("the same again", provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP}, get)
	delete(names, keyFP)
	names["0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"] = "meshi"
	posted = nil
	second := "meshi-" + strings.ReplaceAll(keyFP, ":", "")[:8]
	register("the name is taken", provider.RegisteredKey{Name: second, Fingerprint: keyFP, Created: true}, get, add, add)
	if want := []string{"meshi", second}; !reflect.DeepEqual(posted, want) {
		t.Errorf("names tried: %q; want %q", posted, want)
	}

	log = nil
	for _, bad := range []provider.PublicKey{{Name: "x"}, {Name: "x", Data: "ssh-ed25519 not-base64"}, {Name: "x", Fingerprint: "SHA256:" + strings.Repeat("A", 43)}} {
		if _, err := kr.RegisterKey(ctx, bad); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	if len(log) != 0 {
		t.Errorf("requests for keys without an MD5 fingerprint: %v", log)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := kr.RegisterKey(ctx, key); !errors.As(err, &apiErr) || apiErr.Status != 0 {
		t.Errorf("the context's end: %v", err)
	}
}

// TestRemoveKey: the project's key with the fingerprint is found (GET
// /ssh_keys?fingerprint=) and deleted (DELETE /ssh_keys/{id}, 204); a key
// the project does not have is no error, and a token that may only read
// is refused.
func TestRemoveKey(t *testing.T) {
	keys := map[string]int64{"0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0": 7, "d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81": 8}
	var log []string
	readOnly, goneMeanwhile := false, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/ssh_keys":
			fp := r.URL.Query().Get("fingerprint")
			if id, ok := keys[fp]; ok {
				fmt.Fprintf(w, `{"ssh_keys":[{"id":%d,"name":"ump-staging_ed25519","fingerprint":"%s","public_key":"ssh-ed25519 AAAA"}]}`, id, fp)
				return
			}
			w.Write([]byte(`{"ssh_keys":[]}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/ssh_keys/"):
			if readOnly {
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"error":{"code":"forbidden","message":"insufficient permissions"}}`))
				return
			}
			if goneMeanwhile {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"code":"not_found","message":"ssh_key not found"}}`))
				return
			}
			for fp, id := range keys {
				if r.URL.Path == "/ssh_keys/"+strconv.FormatInt(id, 10) {
					delete(keys, fp)
				}
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	kr, ok := p.(provider.KeyRemover)
	if !ok {
		t.Fatal("the Cloud provider is no KeyRemover")
	}
	ctx := context.Background()
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "ops", Fingerprint: "0F:1E:2D:3C:4B:5A:69:78:87:96:A5:B4:C3:D2:E1:F0"}); err != nil {
		t.Errorf("a project key: %v", err)
	}
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "ops", Fingerprint: "0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"}); err != nil {
		t.Errorf("a key already gone: %v", err)
	}
	if _, ok := keys["0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"]; ok || len(keys) != 1 {
		t.Errorf("keys left: %v", keys)
	}
	before := len(log)
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "x", Fingerprint: "SHA256:nope"}); err == nil || len(log) != before {
		t.Errorf("not an MD5 fingerprint: %v, requests %v", err, log[before:])
	}
	readOnly = true
	var apiErr *provider.APIError
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "laptop", Fingerprint: "d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81"}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
		t.Errorf("read-only token: %v", err)
	}
	readOnly, goneMeanwhile = false, true
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "laptop", Fingerprint: "d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81"}); err != nil {
		t.Errorf("deleted between the lookup and the delete: %v", err)
	}
	want := []string{
		"GET /ssh_keys?fingerprint=0f%3A1e%3A2d%3A3c%3A4b%3A5a%3A69%3A78%3A87%3A96%3Aa5%3Ab4%3Ac3%3Ad2%3Ae1%3Af0", "DELETE /ssh_keys/7",
		"GET /ssh_keys?fingerprint=0f%3A1e%3A2d%3A3c%3A4b%3A5a%3A69%3A78%3A87%3A96%3Aa5%3Ab4%3Ac3%3Ad2%3Ae1%3Af0",
		"GET /ssh_keys?fingerprint=d7%3A0b%3Add%3A9a%3A1b%3A64%3Acf%3A90%3A82%3A28%3Ae2%3A50%3Af2%3Adc%3Abf%3A81", "DELETE /ssh_keys/8",
		"GET /ssh_keys?fingerprint=d7%3A0b%3Add%3A9a%3A1b%3A64%3Acf%3A90%3A82%3A28%3Ae2%3A50%3Af2%3Adc%3Abf%3A81", "DELETE /ssh_keys/8",
	}
	if !reflect.DeepEqual(log, want) {
		t.Errorf("requests:\n%s", strings.Join(log, "\n"))
	}
}

// TestRescueReportsNoHostKeys: Hetzner Cloud reports no host keys for
// its rescue system, so there is nothing to check a key against.
func TestRescueReportsNoHostKeys(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/servers/42/actions/enable_rescue" {
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"action":{"id":901,"command":"enable_rescue","status":"success","progress":100},"root_password":"s3cret"}`))
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	info, err := p.(provider.Rescue).EnableRescue(context.Background(), provider.Machine{ID: "42", IPv4: "198.51.100.1"}, provider.RescueOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(info.HostKeys) != 0 || len(info.HostKeyFingerprints) != 0 {
		t.Errorf("host keys: %+v", info)
	}
	if err := provider.CheckHostKey(info.HostKeyFingerprints, nil); !errors.Is(err, provider.ErrNoHostKeys) {
		t.Errorf("CheckHostKey: %v", err)
	}
}

// hasCapability reports whether a provider or a type names the capability.
func hasCapability(v any, c provider.Capability) bool {
	var caps []provider.Capability
	switch x := v.(type) {
	case provider.Provider:
		caps = x.Capabilities()
	case provider.Type:
		caps = x.Capabilities
	}
	for _, have := range caps {
		if have == c {
			return true
		}
	}
	return false
}

// TestDescribeGone: asked for a server it no longer has, the API answers
// 404, which tells ump that the server is gone (provider.IsNotFound);
// another failure does not.
func TestDescribeGone(t *testing.T) {
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/servers/42") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(status)
		if status == http.StatusNotFound {
			w.Write([]byte(`{"error":{"code":"not_found","message":"server with ID '42' not found"}}`))
		}
	}))
	defer srv.Close()
	p, err := Type.New("a", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	m := provider.Machine{ID: "42"}
	if _, err := p.(provider.Describer).Describe(context.Background(), m); !provider.IsNotFound(err) {
		t.Errorf("404: %v", err)
	}
	status = http.StatusInternalServerError
	if _, err := p.(provider.Describer).Describe(context.Background(), m); err == nil || provider.IsNotFound(err) {
		t.Errorf("500: %v", err)
	}
}

// TestActionAcceptedThenWaitFails: once Hetzner accepted an action, a
// failure while waiting for it (here the rate limit) is no refusal: the
// error is an AcceptedError that does not unwrap to the API error, so a
// caller that sends refused requests again does not reboot twice. A
// refusal of the action itself stays the API error.
func TestActionAcceptedThenWaitFails(t *testing.T) {
	old := actionPoll
	actionPoll = time.Millisecond
	t.Cleanup(func() { actionPoll = old })
	posts := map[string]int{}
	refuse := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/servers/42/actions/"):
			action := strings.TrimPrefix(r.URL.Path, "/servers/42/actions/")
			posts[action]++
			if refuse[action] {
				w.WriteHeader(http.StatusTooManyRequests)
				w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"limit of 3600 requests per hour reached"}}`))
				return
			}
			status := "running"
			if action == "poweroff" {
				status = "success"
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"action":{"id":900,"command":"%s","status":"%s","progress":0}}`, action, status)
		case r.Method == http.MethodGet && r.URL.Path == "/servers/actions/900":
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error":{"code":"rate_limit_exceeded","message":"limit of 3600 requests per hour reached"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p, _ := Type.New("hc", map[string]string{"token": "tok", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	pw := p.(provider.Power)
	m := provider.Machine{ID: "42"}
	ctx := context.Background()

	checkAccepted := func(what string, err error, action, step string) {
		t.Helper()
		var accepted *provider.AcceptedError
		var apiErr *provider.APIError
		switch {
		case !errors.Is(err, provider.ErrActionAccepted) || !errors.As(err, &accepted):
			t.Errorf("%s: %v; want an AcceptedError", what, err)
		case accepted.Action != action || accepted.Step != step:
			t.Errorf("%s: action %q, step %q", what, accepted.Action, accepted.Step)
		case errors.As(err, &apiErr):
			t.Errorf("%s: the accepted action's error unwraps to %v", what, apiErr)
		case !errors.As(accepted.Err, &apiErr) || apiErr.Status != http.StatusTooManyRequests:
			t.Errorf("%s: the waiting error is %v", what, accepted.Err)
		}
	}

	err := pw.Reboot(ctx, m, provider.RebootSoft)
	checkAccepted("reboot", err, "reboot", "")
	if want := "hetzner-cloud: action reboot was accepted, but waiting for it to finish failed: rate limit exceeded (rate_limit_exceeded, HTTP 429)"; err == nil || err.Error() != want {
		t.Errorf("reboot: %v\nwant %s", err, want)
	}
	checkAccepted("reset", pw.Reboot(ctx, m, provider.RebootHard), "reset", "")
	checkAccepted("power on", pw.PowerOn(ctx, m), "poweron", "")
	checkAccepted("shutdown", pw.PowerOff(ctx, m, false), "shutdown", "")
	// a power cycle whose poweroff went through and whose poweron Hetzner
	// refused is accepted as well: the server is off now
	refuse["poweron"] = true
	checkAccepted("power cycle", pw.Reboot(ctx, m, provider.RebootPowerCycle), "poweroff", "switching the power on again")

	// a refused action is the API's refusal
	refuse["reboot"] = true
	err = pw.Reboot(ctx, m, provider.RebootSoft)
	var apiErr *provider.APIError
	if errors.Is(err, provider.ErrActionAccepted) || !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
		t.Errorf("refused reboot: %v", err)
	}
	if posts["reboot"] != 2 || posts["reset"] != 1 || posts["poweron"] != 2 || posts["shutdown"] != 1 || posts["poweroff"] != 1 {
		t.Errorf("actions sent: %v", posts)
	}

	// the context's end while waiting: accepted, and the action is not sent again
	refuse["reboot"] = false
	actionPoll = time.Hour
	cctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	err = pw.Reboot(cctx, m, provider.RebootSoft)
	var accepted *provider.AcceptedError
	if !errors.As(err, &accepted) || !errors.Is(accepted.Err, context.DeadlineExceeded) {
		t.Errorf("reboot cut short: %v", err)
	}
	if posts["reboot"] != 3 {
		t.Errorf("reboots sent: %d", posts["reboot"])
	}
}
