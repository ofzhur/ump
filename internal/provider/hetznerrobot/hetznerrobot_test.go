package hetznerrobot

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/internal/provider"
)

const serversJSON = `[
  {"server": {"server_ip": "203.0.113.10", "server_ipv6_net": "2001:db8:111:4221::", "server_number": 321,
    "server_name": "web-01", "product": "AX41-NVMe", "dc": "NBG1-DC1", "traffic": "unlimited", "status": "ready",
    "cancelled": false, "paid_until": "2026-11-01", "ip": ["203.0.113.10"],
    "subnet": [{"ip": "2001:db8:111:4221::", "mask": "64"}], "linked_storagebox": null}},
  {"server": {"server_ip": "203.0.113.11", "server_ipv6_net": "", "server_number": 322,
    "server_name": "", "product": "Server Auction", "dc": "HEL1-DC12", "traffic": "unlimited", "status": "in process",
    "cancelled": true, "paid_until": "2026-10-09", "ip": ["203.0.113.11"], "subnet": [], "linked_storagebox": null}}
]`

func newTestServer(t *testing.T, handler http.HandlerFunc) (*httptest.Server, provider.Inventory) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	p, err := Type.New("main", map[string]string{"login": "#ws+user", "password": "pass", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return srv, p.(provider.Inventory)
}

func TestListServers(t *testing.T) {
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "#ws+user" || pass != "pass" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"status":401,"code":"UNAUTHORIZED","message":"Unauthorized"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/server":
			w.Write([]byte(serversJSON))
		case "/reset/321":
			// the power state is asked per server (the cancelled 322 is not asked)
			w.Write([]byte(`{"reset": {"server_ip": "203.0.113.10", "server_number": 321, "type": ["sw", "hw", "man"], "operating_status": "running"}}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	})
	ms, err := inv.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 {
		t.Fatalf("got %d machines, want 2", len(ms))
	}
	want := provider.Machine{Provider: "hetzner-robot", Account: "main", ID: "321", Name: "web-01", Kind: provider.KindBareMetal,
		IPv4: "203.0.113.10", IPv6: "2001:db8:111:4221::/64", Location: "nbg1-dc1", Product: "AX41-NVMe", Status: "running"}
	if !reflect.DeepEqual(ms[0], want) {
		t.Errorf("machine 0:\n got %+v\nwant %+v", ms[0], want)
	}
	if ms[1].Name != "322" || ms[1].Status != "cancelled" || ms[1].IPv6 != "" || ms[1].Location != "hel1-dc12" {
		t.Errorf("machine 1: %+v", ms[1])
	}
}

func TestListStatusWithoutPowerState(t *testing.T) {
	for _, c := range []struct {
		name, reset string
		code        int
		want        string
	}{
		{"off", `{"reset": {"server_number": 321, "operating_status": "shut off"}}`, 200, "off"},
		{"not supported", `{"reset": {"server_number": 321, "operating_status": "not supported"}}`, 200, "ready"},
		{"call refused", `{"error":{"status":403,"code":"RATE_LIMIT_EXCEEDED","message":"limit"}}`, 403, "ready"},
	} {
		_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/reset/321" {
				w.WriteHeader(c.code)
				w.Write([]byte(c.reset))
				return
			}
			w.Write([]byte(serversJSON))
		})
		ms, err := inv.List(context.Background())
		if err != nil || ms[0].Status != c.want || ms[1].Status != "cancelled" {
			t.Errorf("%s: %v, statuses %s/%s, want %s/cancelled", c.name, err, ms[0].Status, ms[1].Status, c.want)
		}
	}
}

func TestUnauthorized(t *testing.T) {
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":{"status":401,"code":"UNAUTHORIZED","message":"Unauthorized"}}`))
	})
	_, err := inv.List(context.Background())
	var apiErr *provider.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected APIError, got %v", err)
	}
	if apiErr.Status != 401 || apiErr.Code != "UNAUTHORIZED" {
		t.Errorf("unexpected error: %+v", apiErr)
	}
	if want := "hetzner-robot: authentication failed (check the web service login and password) (UNAUTHORIZED, HTTP 401)"; err.Error() != want {
		t.Errorf("got %q, want %q", err.Error(), want)
	}
}

func TestNoServers(t *testing.T) {
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"status":404,"code":"SERVER_NOT_FOUND","message":"No servers found"}}`))
	})
	ms, err := inv.List(context.Background())
	if err != nil || len(ms) != 0 {
		t.Errorf("got %v, %v; want empty list without error", ms, err)
	}
}

func TestRateLimit(t *testing.T) {
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":{"status":403,"code":"RATE_LIMIT_EXCEEDED","message":"rate limit exceeded"}}`))
	})
	_, err := inv.List(context.Background())
	if err == nil || err.Error() != "hetzner-robot: rate limit exceeded (the Robot API allows 200 requests per hour) (RATE_LIMIT_EXCEEDED, HTTP 403)" {
		t.Errorf("unexpected error: %v", err)
	}
}

const serverDetailJSON = `{"server": {"server_ip": "203.0.113.10", "server_ipv6_net": "2001:db8:111:4221::", "server_number": 321,
  "server_name": "web-01", "product": "AX41-NVMe", "dc": "NBG1-DC1", "traffic": "unlimited", "status": "ready",
  "cancelled": false, "paid_until": "2026-11-01", "ip": ["203.0.113.10", "203.0.113.50"],
  "subnet": [{"ip": "2001:db8:111:4221::", "mask": "64"}], "reset": true, "rescue": true, "vnc": false,
  "windows": false, "plesk": false, "cpanel": false, "wol": true, "hot_swap": true, "linked_storagebox": 12345}}`

func TestDescribe(t *testing.T) {
	resetStatus := http.StatusOK
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/server/321":
			w.Write([]byte(serverDetailJSON))
		case "/reset/321":
			if resetStatus != http.StatusOK {
				w.WriteHeader(resetStatus)
				w.Write([]byte(`{"error":{"status":404,"code":"RESET_NOT_AVAILABLE","message":"Reset not available"}}`))
				return
			}
			w.Write([]byte(`{"reset":{"server_ip":"203.0.113.10","server_number":321,"type":["sw","hw","man"],"operating_status":"running"}}`))
		case "/boot/321/rescue":
			w.Write([]byte(`{"rescue":{"server_ip":"203.0.113.10","server_number":321,"os":["linux","linuxold","vkvm"],"arch":[64],
			  "active":true,"password":"secret","authorized_key":[{"key":{"name":"laptop","fingerprint":"aa:bb","type":"ED25519","size":256}}],"host_key":[]}}`))
		case "/order/server/product":
			w.Write([]byte(catalogJSON))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	d, err := inv.(provider.Describer).Describe(context.Background(), provider.Machine{ID: "321"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != "web-01" || d.IPv6 != "2001:db8:111:4221::/64" || d.Account != "main" {
		t.Errorf("machine: %+v", d.Machine)
	}
	names := []string{}
	for _, s := range d.Sections {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "Contract,Hardware,Addresses,Features,Power,Rescue" {
		t.Fatalf("sections: %v", names)
	}
	want := map[string]any{
		"Contract/paid_until": "2026-11-01", "Contract/linked_storagebox": 12345,
		"Hardware/cpu": "AMD Ryzen 5 3600", "Hardware/disks": []string{"512 GB nvme", "512 GB nvme"},
		"Addresses/additional_ips": []string{"203.0.113.50"}, "Addresses/subnets": []string{"2001:db8:111:4221::/64"},
		"Features/wol": true, "Features/vnc": false,
		"Power/state": "running", "Power/reset_types": []string{"sw", "hw", "man"},
		"Rescue/active": true, "Rescue/architectures": []string{"64"}, "Rescue/authorized_keys": []string{"laptop (aa:bb)"},
	}
	for path, w := range want {
		if got := field(d, path); !reflect.DeepEqual(got, w) {
			t.Errorf("%s: got %#v, want %#v", path, got, w)
		}
	}
	for _, s := range d.Sections {
		for _, it := range s.Items {
			if strings.Contains(strings.ToLower(it.Key), "password") {
				t.Errorf("rescue password must not be described: %s/%s", s.Name, it.Key)
			}
		}
	}

	resetStatus = http.StatusNotFound
	d, err = inv.(provider.Describer).Describe(context.Background(), provider.Machine{ID: "321"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range d.Sections {
		if s.Name == "Power" {
			t.Error("Power section present although reset is not available")
		}
	}
	if _, err := inv.(provider.Describer).Describe(context.Background(), provider.Machine{ID: "web"}); err == nil {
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
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/server/321" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/x-www-form-urlencoded" {
			t.Errorf("content type %q", ct)
		}
		if err := r.ParseForm(); err != nil || r.PostForm.Get("server_name") != "prod-web-01" {
			t.Errorf("form: %v %v", r.PostForm, err)
		}
		w.Write([]byte(strings.Replace(serverDetailJSON, `"server_name": "web-01"`, `"server_name": "prod-web-01"`, 1)))
	})
	m, err := inv.(provider.Renamer).Rename(context.Background(), provider.Machine{ID: "321"}, "prod-web-01")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "prod-web-01" || m.ID != "321" || m.Account != "main" {
		t.Errorf("renamed machine: %+v", m)
	}
	if _, err := inv.(provider.Renamer).Rename(context.Background(), provider.Machine{ID: "x"}, "n"); err == nil {
		t.Error("non-numeric ID accepted")
	}
}

func TestRenameRejected(t *testing.T) {
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"status":400,"code":"INVALID_INPUT","message":"invalid input","invalid":["server_name"]}}`))
	})
	_, err := inv.(provider.Renamer).Rename(context.Background(), provider.Machine{ID: "321"}, "bad name")
	if err == nil || err.Error() != "hetzner-robot: the Robot API rejected the input: invalid input (INVALID_INPUT, HTTP 400)" {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestReverseDNS(t *testing.T) {
	entries := map[string]string{"203.0.113.10": "web-01.example.net", "2001:db8:111:4221::2": "web-01-v6.example.net", "198.51.100.9": "other.example.net"}
	var log []string
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/server/321":
			w.Write([]byte(serverDetailJSON))
		case r.Method == http.MethodGet && r.URL.Path == "/rdns":
			var items []string
			for ip, ptr := range entries {
				items = append(items, `{"rdns":{"ip":"`+ip+`","ptr":"`+ptr+`"}}`)
			}
			w.Write([]byte("[" + strings.Join(items, ",") + "]"))
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/rdns/"):
			ip := strings.TrimPrefix(r.URL.Path, "/rdns/")
			if _, ok := entries[ip]; !ok {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"status":404,"code":"RDNS_NOT_FOUND","message":"rdns not found"}}`))
				return
			}
			r.ParseForm()
			entries[ip] = r.PostForm.Get("ptr")
			w.Write([]byte(`{"rdns":{"ip":"` + ip + `","ptr":"` + entries[ip] + `"}}`))
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/rdns/"):
			ip := strings.TrimPrefix(r.URL.Path, "/rdns/")
			r.ParseForm()
			entries[ip] = r.PostForm.Get("ptr")
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"rdns":{"ip":"` + ip + `","ptr":"` + entries[ip] + `"}}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/rdns/"):
			ip := strings.TrimPrefix(r.URL.Path, "/rdns/")
			if _, ok := entries[ip]; !ok {
				w.WriteHeader(http.StatusNotFound)
				w.Write([]byte(`{"error":{"status":404,"code":"RDNS_NOT_FOUND","message":"rdns not found"}}`))
				return
			}
			delete(entries, ip)
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	rd := inv.(provider.ReverseDNS)
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	ptrs, err := rd.PTRs(context.Background(), m)
	if err != nil {
		t.Fatal(err)
	}
	want := []provider.PTR{{IP: "203.0.113.10", Name: "web-01.example.net"}, {IP: "2001:db8:111:4221::2", Name: "web-01-v6.example.net"}}
	if !reflect.DeepEqual(ptrs, want) {
		t.Errorf("PTRs: got %+v, want %+v", ptrs, want)
	}

	// a new entry on an additional IP goes through POST, then PUT
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("203.0.113.50"), "extra.example.net"); err != nil {
		t.Fatal(err)
	}
	if entries["203.0.113.50"] != "extra.example.net" {
		t.Errorf("entry not created: %v", entries)
	}
	// an existing entry is updated with POST alone
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("203.0.113.10"), "new.example.net"); err != nil {
		t.Fatal(err)
	}
	// removal, and removal of a missing entry
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("2001:db8:111:4221::2"), ""); err != nil {
		t.Fatal(err)
	}
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("2001:db8:111:4221::7"), ""); err != nil {
		t.Fatal(err)
	}
	if entries["203.0.113.10"] != "new.example.net" || entries["2001:db8:111:4221::2"] != "" {
		t.Errorf("entries after updates: %v", entries)
	}
	// a foreign address is refused before any call
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("198.51.100.9"), "x.example.net"); err == nil || !strings.Contains(err.Error(), "does not belong") {
		t.Errorf("foreign address: %v", err)
	}
	// the entry list is fetched again after a change
	ptrs, _ = rd.PTRs(context.Background(), m)
	if ptrs[0].Name != "new.example.net" || len(ptrs) != 2 || ptrs[1].IP != "203.0.113.50" {
		t.Errorf("PTRs after changes: %+v", ptrs)
	}
	count := map[string]int{}
	for _, l := range log {
		count[l]++
	}
	if count["GET /rdns"] != 2 || count["PUT /rdns/203.0.113.50"] != 1 || count["POST /rdns/203.0.113.50"] != 1 || count["POST /rdns/203.0.113.10"] != 1 {
		t.Errorf("requests: %v", log)
	}
}

func TestPowerAndRescue(t *testing.T) {
	powerPoll = time.Millisecond
	status := "running"
	rescueActive := false
	keys := []string{"0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"}
	var resets []string
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/reset/321":
			w.Write([]byte(`{"reset":{"server_ip":"203.0.113.10","server_number":321,"type":["sw","hw","power","power_long","man"],"operating_status":"` + status + `"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/reset/321":
			r.ParseForm()
			typ := r.PostForm.Get("type")
			resets = append(resets, typ)
			switch typ {
			case "power_long":
				status = "shut off"
			case "power":
				if status == "shut off" {
					status = "running"
				} else {
					status = "shut off"
				}
			}
			w.Write([]byte(`{"reset":{"server_ip":"203.0.113.10","server_number":321,"type":"` + typ + `"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/boot/321/rescue":
			w.Write([]byte(`{"rescue":{"server_ip":"203.0.113.10","server_number":321,"os":["linux","vkvm"],"arch":[64],"active":` + fmt.Sprint(rescueActive) + `,"password":null,"authorized_key":[],"host_key":[]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/boot/321/rescue":
			r.ParseForm()
			if r.PostForm.Get("os") != "linux" || len(r.PostForm["authorized_key[]"]) != 2 {
				t.Errorf("rescue form: %v", r.PostForm)
			}
			rescueActive = true
			w.Write([]byte(`{"rescue":{"server_ip":"203.0.113.10","server_number":321,"os":"linux","arch":64,"active":true,"password":"r3scue","authorized_key":[],
			  "host_key":[{"key":{"fingerprint":"aa:bb:cc","type":"ED25519","size":256}}]}}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/boot/321/rescue":
			rescueActive = false
			w.Write([]byte(`{"rescue":{"server_ip":"203.0.113.10","server_number":321,"active":false}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/key":
			var items []string
			for _, fp := range keys {
				items = append(items, `{"key":{"name":"k","fingerprint":"`+fp+`","type":"ED25519","size":256,"data":"ssh-ed25519 AAAA"}}`)
			}
			w.Write([]byte("[" + strings.Join(items, ",") + "]"))
		case r.Method == http.MethodPost && r.URL.Path == "/key":
			r.ParseForm()
			if r.PostForm.Get("name") != "laptop" || !strings.HasPrefix(r.PostForm.Get("data"), "ssh-ed25519 ") {
				t.Errorf("key form: %v", r.PostForm)
			}
			keys = append(keys, "d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81")
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"key":{"name":"laptop","fingerprint":"d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81","type":"ED25519","size":256,"data":"ssh-ed25519 AAAA"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	pw := inv.(provider.Power)
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	if st, err := pw.PowerState(context.Background(), m); err != nil || st != provider.PowerOn {
		t.Errorf("PowerState: %v %v", st, err)
	}
	if err := pw.Reboot(context.Background(), m, provider.RebootSoft); err != nil {
		t.Fatal(err)
	}
	if err := pw.Reboot(context.Background(), m, provider.RebootHard); err != nil {
		t.Fatal(err)
	}
	if err := pw.Reboot(context.Background(), m, provider.RebootPowerCycle); err != nil {
		t.Fatal(err)
	}
	if err := pw.PowerOff(context.Background(), m, true); err != nil {
		t.Fatal(err)
	}
	// off now: a hard reboot becomes a power-on, power off is a no-op
	if err := pw.Reboot(context.Background(), m, provider.RebootHard); err != nil {
		t.Fatal(err)
	}
	if err := pw.PowerOff(context.Background(), m, false); err != nil {
		t.Fatal(err)
	}
	if err := pw.PowerOn(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(resets, ","); got != "sw,hw,power_long,power,power_long,power,power,power" {
		t.Errorf("resets: %s", got)
	}

	rs := inv.(provider.Rescue)
	if on, _ := rs.RescueEnabled(context.Background(), m); on {
		t.Error("rescue reported active")
	}
	info, err := rs.EnableRescue(context.Background(), m, provider.RescueOptions{Keys: []provider.PublicKey{
		{Name: "ops", Fingerprint: "0F:1E:2D:3C:4B:5A:69:78:87:96:A5:B4:C3:D2:E1:F0", Data: "ssh-rsa AAAA"},
		{Name: "laptop", Fingerprint: "d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81", Data: "ssh-ed25519 AAAA test"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if info.Password != "r3scue" || info.Address != "203.0.113.10" || info.User != "root" || strings.Join(info.HostKeys, ",") != "ED25519 aa:bb:cc" {
		t.Errorf("rescue info: %+v", info)
	}
	// ops was there already, laptop was registered
	if want := []string{"d7:0b:dd:9a:1b:64:cf:90:82:28:e2:50:f2:dc:bf:81"}; !reflect.DeepEqual(info.RegisteredKeys, want) {
		t.Errorf("RegisteredKeys: %q; want %q", info.RegisteredKeys, want)
	}
	if on, _ := rs.RescueEnabled(context.Background(), m); !on {
		t.Error("rescue not active")
	}
	if err := rs.DisableRescue(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if err := rs.DisableRescue(context.Background(), m); err != nil {
		t.Errorf("disable when inactive: %v", err)
	}
	if len(keys) != 2 {
		t.Errorf("keys registered: %v", keys)
	}
}

// TestRescueHostKeys: Robot reports the rescue system's host keys as its
// key type, size and MD5 fingerprint; RescueInfo keeps them as text and
// read, and the key the rescue system shows is checked against them.
func TestRescueHostKeys(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	fp := strings.ToUpper(ssh.FingerprintLegacyMD5(hostKey.PublicKey()))
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/boot/321/rescue":
			w.Write([]byte(`{"rescue":{"server_ip":"203.0.113.10","server_number":321,"os":"linux","arch":64,"active":true,"password":null,"authorized_key":[],
			  "host_key":[{"key":{"fingerprint":"c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce","type":"RSA","size":4096}},
			    {"key":{"fingerprint":"` + fp + `","type":"ED25519","size":256}},
			    {"key":{"fingerprint":"","type":"DSA","size":1024}}]}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	info, err := inv.(provider.Rescue).EnableRescue(context.Background(), m, provider.RescueOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"RSA c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce", "ED25519 " + fp, "DSA"}; !reflect.DeepEqual(info.HostKeys, want) {
		t.Errorf("HostKeys: %q; want %q", info.HostKeys, want)
	}
	want := []provider.HostKeyFingerprint{
		{Type: "ssh-rsa", Bits: 4096, Fingerprint: "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce", Hash: provider.FingerprintMD5},
		{Type: "ssh-ed25519", Bits: 256, Fingerprint: strings.ToLower(fp), Hash: provider.FingerprintMD5},
	}
	if !reflect.DeepEqual(info.HostKeyFingerprints, want) {
		t.Errorf("HostKeyFingerprints:\n got %+v\nwant %+v", info.HostKeyFingerprints, want)
	}
	if err := provider.CheckHostKey(info.HostKeyFingerprints, hostKey.PublicKey()); err != nil {
		t.Errorf("the rescue system's key: %v", err)
	}
	if got := provider.HostKeyAlgorithms(info.HostKeyFingerprints); !reflect.DeepEqual(got, []string{"ssh-ed25519", "rsa-sha2-512", "rsa-sha2-256"}) {
		t.Errorf("HostKeyAlgorithms: %v", got)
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

// TestEnableRescueKeys: a key given by its public key alone is found by
// the fingerprint of its data and registered only when the account does
// not have it; RescueInfo.RegisteredKeys names the registered ones, also
// when arming fails after. A key without a fingerprint to find it by is
// refused before any request.
func TestEnableRescueKeys(t *testing.T) {
	known, knownFP := newKey(t)
	fresh, freshFP := newKey(t)
	other, otherFP := newKey(t)
	keys := map[string]string{knownFP: known.Data} // fingerprint: data
	var log []string
	refuseArm := false
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/key":
			var items []string
			for fp, data := range keys {
				items = append(items, `{"key":{"name":"k","fingerprint":"`+fp+`","type":"ED25519","size":256,"data":"`+data+`"}}`)
			}
			w.Write([]byte("[" + strings.Join(items, ",") + "]"))
		case r.Method == http.MethodPost && r.URL.Path == "/key":
			r.ParseForm()
			pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(r.PostForm.Get("data")))
			if err != nil {
				t.Errorf("key form: %v", r.PostForm)
				http.NotFound(w, r)
				return
			}
			fp := ssh.FingerprintLegacyMD5(pub)
			if _, ok := keys[fp]; ok {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":{"status":409,"code":"KEY_ALREADY_EXISTS","message":"key already exists"}}`))
				return
			}
			keys[fp] = r.PostForm.Get("data")
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"key":{"name":"` + r.PostForm.Get("name") + `","fingerprint":"` + fp + `","type":"ED25519","size":256,"data":"` + keys[fp] + `"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/boot/321/rescue":
			if refuseArm {
				w.WriteHeader(http.StatusConflict)
				w.Write([]byte(`{"error":{"status":409,"code":"BOOT_ALREADY_ENABLED","message":"another boot option is active"}}`))
				return
			}
			r.ParseForm()
			if got, want := r.PostForm["authorized_key[]"], []string{knownFP, freshFP}; !reflect.DeepEqual(got, want) {
				t.Errorf("authorized_key[]: %q; want %q", got, want)
			}
			w.Write([]byte(`{"rescue":{"server_ip":"203.0.113.10","server_number":321,"os":"linux","arch":64,"active":true,"password":null,"authorized_key":[],"host_key":[]}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	rs := inv.(provider.Rescue)
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	ctx := context.Background()
	info, err := rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{known, fresh}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{freshFP}; !reflect.DeepEqual(info.RegisteredKeys, want) {
		t.Errorf("RegisteredKeys: %q; want %q", info.RegisteredKeys, want)
	}
	if want := []string{"GET /key", "GET /key", "POST /key", "POST /boot/321/rescue"}; !reflect.DeepEqual(log, want) {
		t.Errorf("requests: %q; want %q", log, want)
	}

	// arming refused after a key was registered: the key is reported
	refuseArm = true
	info, err = rs.EnableRescue(ctx, m, provider.RescueOptions{Keys: []provider.PublicKey{known, other}})
	if err == nil {
		t.Fatal("arming refused: no error")
	}
	if info == nil || !reflect.DeepEqual(info.RegisteredKeys, []string{otherFP}) || info.Address != "" || info.Password != "" {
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

// TestRegisterKey: a key the account does not have is registered (GET
// /key, POST /key), also as the first one, where Robot answers the list
// with 404; one it has is found by its fingerprint and keeps the name it
// has there. Refusals and failures are told apart by the *APIError.
func TestRegisterKey(t *testing.T) {
	const upperFP = "0F:1E:2D:3C:4B:5A:69:78:87:96:A5:B4:C3:D2:E1:F0"
	key, keyFP := newKey(t)
	var keys []Key
	var log []string
	var list, post func(w http.ResponseWriter) // the answers in place of the usual ones
	refuse := func(status int, code string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":{"status":%d,"code":"%s","message":"no"}}`, status, code)
		}
	}
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/key":
			switch {
			case list != nil:
				list(w)
				return
			case len(keys) == 0:
				refuse(http.StatusNotFound, "NOT_FOUND")(w)
				return
			}
			var items []string
			for _, k := range keys {
				items = append(items, `{"key":{"name":"`+k.Name+`","fingerprint":"`+k.Fingerprint+`","type":"ED25519","size":256}}`)
			}
			w.Write([]byte("[" + strings.Join(items, ",") + "]"))
		case r.Method == http.MethodPost && r.URL.Path == "/key":
			if post != nil {
				post(w)
				return
			}
			r.ParseForm()
			if r.PostForm.Get("data") != key.Data {
				t.Errorf("key form: %v", r.PostForm)
			}
			keys = append(keys, Key{Name: r.PostForm.Get("name"), Fingerprint: keyFP})
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"key":{"name":"%s","fingerprint":"%s","type":"ED25519","size":256}}`, r.PostForm.Get("name"), keyFP)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	kr, ok := inv.(provider.KeyRegistrar)
	if !ok {
		t.Fatal("the Robot provider is no KeyRegistrar")
	}
	ctx := context.Background()
	register := func(what string, k provider.PublicKey, want provider.RegisteredKey, requests ...string) {
		t.Helper()
		log = nil
		got, err := kr.RegisterKey(ctx, k)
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
	list = refuse(http.StatusUnauthorized, "UNAUTHORIZED")
	fails("a wrong password", http.StatusUnauthorized, "UNAUTHORIZED", "GET /key")
	list = refuse(http.StatusForbidden, "RATE_LIMIT_EXCEEDED")
	fails("the rate limit", http.StatusForbidden, "RATE_LIMIT_EXCEEDED", "GET /key")
	list = refuse(http.StatusServiceUnavailable, "UNAVAILABLE")
	fails("an outage", http.StatusServiceUnavailable, "UNAVAILABLE", "GET /key")
	list, post = nil, refuse(http.StatusBadRequest, "INVALID_INPUT")
	fails("a refused key", http.StatusBadRequest, "INVALID_INPUT", "GET /key", "POST /key")
	// another caller registers the key between the look and the request
	post = func(w http.ResponseWriter) {
		keys = append(keys, Key{Name: "theirs", Fingerprint: keyFP})
		refuse(http.StatusConflict, "KEY_ALREADY_EXISTS")(w)
	}
	fails("two callers", http.StatusConflict, "KEY_ALREADY_EXISTS", "GET /key", "POST /key")
	register("the call after", key, provider.RegisteredKey{Name: "theirs", Fingerprint: keyFP}, "GET /key")
	// Robot registers the key, and its answer is cut short
	keys = nil
	post = func(w http.ResponseWriter) {
		keys = append(keys, Key{Name: "meshi", Fingerprint: keyFP})
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"key":`))
	}
	fails("half an answer", http.StatusCreated, "", "GET /key", "POST /key")
	register("the call after half an answer", key, provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP}, "GET /key")
	// Robot registers the key, and its answer does not have the key
	for _, answer := range []string{"", "{}"} {
		keys = nil
		post = func(w http.ResponseWriter) {
			keys = append(keys, Key{Name: "meshi", Fingerprint: keyFP})
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(answer))
		}
		fails(fmt.Sprintf("the answer %q", answer), 0, "", "GET /key", "POST /key")
		register(fmt.Sprintf("the call after the answer %q", answer), key, provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP}, "GET /key")
	}

	keys, post = nil, nil
	register("the first key", key, provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP, Created: true}, "GET /key", "POST /key")
	register("the same again", key, provider.RegisteredKey{Name: "meshi", Fingerprint: keyFP}, "GET /key")
	keys = append(keys, Key{Name: "laptop", Fingerprint: upperFP})
	register("under another name", provider.PublicKey{Name: "meshi", Fingerprint: strings.ToLower(upperFP)},
		provider.RegisteredKey{Name: "laptop", Fingerprint: strings.ToLower(upperFP)}, "GET /key")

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

// TestRemoveKey: DELETE /key/{fingerprint}, a request each; a key the
// account does not have is no error, a fingerprint that is none is
// refused before any request.
func TestRemoveKey(t *testing.T) {
	keys := map[string]bool{"0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0": true}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(priv.Public())
	if err != nil {
		t.Fatal(err)
	}
	keys[ssh.FingerprintLegacyMD5(pub)] = true
	var log []string
	refuse := false
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		log = append(log, r.Method+" "+r.URL.Path)
		fp, ok := strings.CutPrefix(r.URL.Path, "/key/")
		switch {
		case refuse:
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":{"status":401,"code":"UNAUTHORIZED","message":"Unauthorized"}}`))
		case r.Method == http.MethodDelete && ok && keys[fp]:
			delete(keys, fp)
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodDelete && ok:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":{"status":404,"code":"NOT_FOUND","message":"Key not found"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	kr, ok := inv.(provider.KeyRemover)
	if !ok {
		t.Fatal("the Robot provider is no KeyRemover")
	}
	ctx := context.Background()
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "ops", Fingerprint: "0F:1E:2D:3C:4B:5A:69:78:87:96:A5:B4:C3:D2:E1:F0"}); err != nil {
		t.Errorf("a registered key: %v", err)
	}
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "ops", Fingerprint: "0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"}); err != nil {
		t.Errorf("a key already gone: %v", err)
	}
	// by its public key alone
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "meshi", Data: string(ssh.MarshalAuthorizedKey(pub))}); err != nil {
		t.Errorf("by its data: %v", err)
	}
	if len(keys) != 0 {
		t.Errorf("keys left: %v", keys)
	}
	before := len(log)
	for _, bad := range []provider.PublicKey{{Name: "x"}, {Name: "x", Fingerprint: "../server/321"}, {Name: "x", Fingerprint: ssh.FingerprintSHA256(pub)}} {
		if err := kr.RemoveKey(ctx, bad); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	if len(log) != before {
		t.Errorf("requests for keys without an MD5 fingerprint: %v", log[before:])
	}
	refuse = true
	var apiErr *provider.APIError
	if err := kr.RemoveKey(ctx, provider.PublicKey{Name: "ops", Data: string(ssh.MarshalAuthorizedKey(pub))}); !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnauthorized {
		t.Errorf("refused: %v", err)
	}
	wantLog := []string{"DELETE /key/0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0", "DELETE /key/0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0",
		"DELETE /key/" + ssh.FingerprintLegacyMD5(pub), "DELETE /key/" + ssh.FingerprintLegacyMD5(pub)}
	if !reflect.DeepEqual(log, wantLog) {
		t.Errorf("requests:\n%s", strings.Join(log, "\n"))
	}
}

// TestReverseDNSExpires: the account's entries are kept for rdnsTTL, so
// a provider that is kept sees an entry changed elsewhere after that. A
// failed fetch is kept for rdnsRetry: the entries fetched before serve
// meanwhile, or the failure when SetPTR dropped them, and Robot is not
// asked again before. A caller whose context has ended asks nothing and
// leaves nothing behind.
func TestReverseDNSExpires(t *testing.T) {
	clock := fakeClock(t)
	ptr := "web-01.example.net"
	lists := 0
	refuse := false
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/server/321":
			w.Write([]byte(serverDetailJSON))
		case r.Method == http.MethodGet && r.URL.Path == "/rdns":
			lists++
			if refuse {
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"error":{"status":403,"code":"RATE_LIMIT_EXCEEDED","message":"Rate limit exceeded"}}`))
				return
			}
			w.Write([]byte(`[{"rdns":{"ip":"203.0.113.10","ptr":"` + ptr + `"}}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/rdns/203.0.113.10":
			r.ParseForm()
			ptr = r.PostForm.Get("ptr")
			w.Write([]byte(`{"rdns":{"ip":"203.0.113.10","ptr":"` + ptr + `"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	rd := inv.(provider.ReverseDNS)
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	name := func() string {
		t.Helper()
		ptrs, err := rd.PTRs(context.Background(), m)
		if err != nil {
			t.Fatal(err)
		}
		return ptrs[0].Name
	}
	rateLimited := func(err error) bool {
		var apiErr *provider.APIError
		return errors.As(err, &apiErr) && apiErr.Code == "RATE_LIMIT_EXCEEDED"
	}
	if got := name(); got != "web-01.example.net" || lists != 1 {
		t.Fatalf("first: %q after %d lists", got, lists)
	}
	ptr = "changed.example.net" // in Robot's web interface
	*clock = clock.Add(rdnsTTL - time.Second)
	if got := name(); got != "web-01.example.net" || lists != 1 {
		t.Errorf("within the TTL: %q after %d lists", got, lists)
	}
	*clock = clock.Add(time.Second)
	if got := name(); got != "changed.example.net" || lists != 2 {
		t.Errorf("after the TTL: %q after %d lists", got, lists)
	}

	// refused after the TTL: the entries fetched before serve, and Robot
	// is asked again only after rdnsRetry
	ptr = "third.example.net"
	refuse = true
	*clock = clock.Add(rdnsTTL)
	if got := name(); got != "changed.example.net" || lists != 3 {
		t.Errorf("refused: %q after %d lists", got, lists)
	}
	*clock = clock.Add(rdnsRetry - time.Second)
	if got := name(); got != "changed.example.net" || lists != 3 {
		t.Errorf("within the retry: %q after %d lists", got, lists)
	}
	refuse = false
	*clock = clock.Add(time.Second)
	if got := name(); got != "third.example.net" || lists != 4 {
		t.Errorf("after the retry: %q after %d lists", got, lists)
	}

	// SetPTR drops the entries: a refusal then is the error, kept for
	// rdnsRetry without another request
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("203.0.113.10"), "fourth.example.net"); err != nil {
		t.Fatal(err)
	}
	refuse = true
	if _, err := rd.PTRs(context.Background(), m); !rateLimited(err) || lists != 5 {
		t.Errorf("refused after SetPTR: %v after %d lists", err, lists)
	}
	*clock = clock.Add(rdnsRetry - time.Second)
	if _, err := rd.PTRs(context.Background(), m); !rateLimited(err) || lists != 5 {
		t.Errorf("within the retry after SetPTR: %v after %d lists", err, lists)
	}
	refuse = false
	*clock = clock.Add(time.Second)
	if got := name(); got != "fourth.example.net" || lists != 6 {
		t.Errorf("after the retry after SetPTR: %q after %d lists", got, lists)
	}

	// the caller's context ended: nothing is kept, the next call asks
	*clock = clock.Add(rdnsTTL)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := lists
	if _, err := inv.(*Provider).allRDNS(ctx); !errors.Is(err, context.Canceled) || lists != before {
		t.Errorf("cancelled: %v after %d lists, %d before", err, lists, before)
	}
	if got := name(); got != "fourth.example.net" || lists != before+1 {
		t.Errorf("after a cancelled fetch: %q after %d lists, %d before", got, lists, before)
	}
}

// TestSetPTRDropsEntriesAfterTheChange: a lookup while SetPTR's change
// is in flight fetches the list without the change, so SetPTR drops the
// entries once the change is done, not before; the next lookup has it.
func TestSetPTRDropsEntriesAfterTheChange(t *testing.T) {
	fakeClock(t)
	var mu sync.Mutex
	ptr := "old.example.net"
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	var rd provider.ReverseDNS
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/server/321":
			w.Write([]byte(serverDetailJSON))
		case r.Method == http.MethodGet && r.URL.Path == "/rdns":
			mu.Lock()
			current := ptr
			mu.Unlock()
			w.Write([]byte(`[{"rdns":{"ip":"203.0.113.10","ptr":"` + current + `"}}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/rdns/203.0.113.10":
			// another lookup while the change is in flight
			during := make(chan string)
			go func() {
				ptrs, err := rd.PTRs(context.Background(), m)
				if err != nil {
					t.Errorf("PTRs during the change: %v", err)
					during <- ""
					return
				}
				during <- ptrs[0].Name
			}()
			if got := <-during; got != "old.example.net" {
				t.Errorf("during the change: %q", got)
			}
			r.ParseForm()
			mu.Lock()
			ptr = r.PostForm.Get("ptr")
			mu.Unlock()
			w.Write([]byte(`{"rdns":{"ip":"203.0.113.10","ptr":"` + r.PostForm.Get("ptr") + `"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	rd = inv.(provider.ReverseDNS)
	if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("203.0.113.10"), "new.example.net"); err != nil {
		t.Fatal(err)
	}
	ptrs, err := rd.PTRs(context.Background(), m)
	if err != nil || ptrs[0].Name != "new.example.net" {
		t.Errorf("after SetPTR: %+v, %v", ptrs, err)
	}
}

// robotWithSlowRDNS fakes Robot with the server 321 in its listing, its
// power state and its record, and the reverse DNS entries of its IPv4
// address; ptr is the name Robot has, and POST /rdns sets it. The first
// GET /rdns, or every one when all is true, reports its arrival on
// arrived and answers with the name as it was then once release is
// closed. It returns the provider and the count of GET /rdns.
func robotWithSlowRDNS(t *testing.T, ptr string, all bool, arrived, release chan struct{}) (provider.Inventory, func() int) {
	t.Helper()
	var mu sync.Mutex
	lists := 0
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/server":
			w.Write([]byte(serversJSON))
		case r.URL.Path == "/reset/321":
			w.Write([]byte(`{"reset": {"server_number": 321, "operating_status": "running"}}`))
		case r.URL.Path == "/server/321":
			w.Write([]byte(serverDetailJSON))
		case r.Method == http.MethodGet && r.URL.Path == "/rdns":
			mu.Lock()
			lists++
			slow, current := all || lists == 1, ptr
			mu.Unlock()
			if slow {
				arrived <- struct{}{}
				<-release
			}
			w.Write([]byte(`[{"rdns":{"ip":"203.0.113.10","ptr":"` + current + `"}}]`))
		case r.Method == http.MethodPost && r.URL.Path == "/rdns/203.0.113.10":
			r.ParseForm()
			mu.Lock()
			ptr = r.PostForm.Get("ptr")
			mu.Unlock()
			w.Write([]byte(`{"rdns":{"ip":"203.0.113.10","ptr":"` + r.PostForm.Get("ptr") + `"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	return inv, func() int {
		mu.Lock()
		defer mu.Unlock()
		return lists
	}
}

// TestReverseDNSFetchKeepsNoOneWaiting: while a fetch of the reverse DNS
// entries hangs, the provider's other calls (a server lookup, a listing,
// a change of an entry) do not wait for it, and a lookup whose context
// ends returns at once with its context's error; the lookup that waits
// gets the entries, and all of them cost one request.
func TestReverseDNSFetchKeepsNoOneWaiting(t *testing.T) {
	fakeClock(t)
	arrived, release := make(chan struct{}, 10), make(chan struct{})
	inv, lists := robotWithSlowRDNS(t, "web-01.example.net", false, arrived, release)
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	p := inv.(*Provider)
	rd := inv.(provider.ReverseDNS)
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}

	first := make(chan error, 1)
	go func() {
		ptrs, err := rd.PTRs(context.Background(), m)
		if err == nil && ptrs[0].Name != "web-01.example.net" {
			err = fmt.Errorf("got %+v", ptrs)
		}
		first <- err
	}()
	<-arrived

	within := func(what string, call func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- call(ctx) }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", what, err)
			}
		case <-time.After(2 * time.Second):
			t.Errorf("%s waits for the fetch of the reverse DNS entries", what)
			unblock()
			<-done
		}
	}
	within("a server lookup", func(ctx context.Context) error {
		_, err := p.server(ctx, m)
		return err
	})
	within("a listing", func(ctx context.Context) error {
		_, err := inv.List(ctx)
		return err
	})

	// lookups that give up: one with a deadline, one cancelled
	timed, cancelTimed := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelTimed()
	canceled, cancel := context.WithCancel(context.Background())
	results := make(chan error, 2)
	for _, ctx := range []context.Context{timed, canceled} {
		go func() {
			_, err := rd.PTRs(ctx, m)
			results <- err
		}()
	}
	cancel()
	for range 2 {
		select {
		case err := <-results:
			if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				t.Errorf("a lookup whose context ended: %v; want its context's error", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("a lookup whose context ended still waits for another lookup's fetch")
			unblock()
		}
	}

	// a change goes through, and the fetch that started before keeps
	// nothing (see TestSetPTRDuringFetch)
	within("a change of an entry", func(ctx context.Context) error {
		return rd.SetPTR(ctx, m, netip.MustParseAddr("203.0.113.10"), "other.example.net")
	})

	unblock()
	if err := <-first; err != nil {
		t.Errorf("the lookup that waited: %v", err)
	}
	if n := lists(); n != 1 {
		t.Errorf("%d GET /rdns, want 1", n)
	}
}

// TestSetPTRDuringFetch: a fetch of the reverse DNS entries that started
// before a SetPTR was done may not have the change, so it keeps nothing:
// the lookup that started it gets its list, and the next lookup asks
// Robot again and has the change, whether the fetch ended before then or
// still hangs. A fetch that ends late does not replace newer entries.
func TestSetPTRDuringFetch(t *testing.T) {
	for _, c := range []struct {
		name      string
		endsFirst bool
	}{
		{"the fetch ends before the next lookup", true},
		{"the fetch still hangs at the next lookup", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fakeClock(t)
			arrived, release := make(chan struct{}, 10), make(chan struct{})
			inv, lists := robotWithSlowRDNS(t, "old.example.net", false, arrived, release)
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			t.Cleanup(unblock)
			rd := inv.(provider.ReverseDNS)
			m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
			name := func(when string) string {
				t.Helper()
				ptrs, err := rd.PTRs(context.Background(), m)
				if err != nil {
					t.Fatalf("%s: %v", when, err)
				}
				return ptrs[0].Name
			}

			first := make(chan string, 1)
			go func() {
				ptrs, err := rd.PTRs(context.Background(), m)
				if err != nil {
					t.Errorf("the lookup that started the fetch: %v", err)
					first <- ""
					return
				}
				first <- ptrs[0].Name
			}()
			<-arrived
			if err := rd.SetPTR(context.Background(), m, netip.MustParseAddr("203.0.113.10"), "new.example.net"); err != nil {
				t.Fatal(err)
			}
			if c.endsFirst {
				unblock()
				if got := <-first; got != "old.example.net" {
					t.Errorf("the lookup that started the fetch: %q, want its list's", got)
				}
			}
			if got := name("next"); got != "new.example.net" || lists() != 2 {
				t.Errorf("next lookup: %q after %d GET /rdns, want the change after 2", got, lists())
			}
			if !c.endsFirst {
				unblock()
				if got := <-first; got != "old.example.net" {
					t.Errorf("the lookup that started the fetch: %q, want its list's", got)
				}
			}
			if got := name("then"); got != "new.example.net" || lists() != 2 {
				t.Errorf("then: %q after %d GET /rdns, want the change kept", got, lists())
			}
		})
	}
}

// TestReverseDNSFetchTimeout: a fetch of the reverse DNS entries has a
// time limit of its own, so that lookups without a deadline do not wait
// for ever on an API that does not answer; its failure is kept like
// another.
func TestReverseDNSFetchTimeout(t *testing.T) {
	fakeClock(t)
	saved := rdnsFetchTimeout
	rdnsFetchTimeout = 50 * time.Millisecond
	t.Cleanup(func() { rdnsFetchTimeout = saved })
	arrived, release := make(chan struct{}, 10), make(chan struct{})
	inv, lists := robotWithSlowRDNS(t, "web-01.example.net", true, arrived, release)
	t.Cleanup(func() { close(release) })
	rd := inv.(provider.ReverseDNS)
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	done := make(chan error, 1)
	go func() {
		_, err := rd.PTRs(context.Background(), m)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a fetch that hangs gave entries")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a fetch that hangs is not given up")
	}
	if _, err := rd.PTRs(context.Background(), m); err == nil || lists() != 1 {
		t.Errorf("again: %v after %d GET /rdns; want the kept failure", err, lists())
	}
}

func TestPreflightFirewall(t *testing.T) {
	// the rules of a firewall that lets TCP answers in but no UDP ones
	tcpOnly := `{"ip_version": "ipv4", "name": "tcp_established", "tcp_flags": "ack", "action": "accept"},
	  {"ip_version": "ipv4", "name": "ssh", "dst_port": "22", "protocol": "tcp", "action": "accept"},
	  {"ip_version": "ipv4", "name": "icmp", "protocol": "icmp", "action": "accept"}`
	for _, tc := range []struct {
		name, status, rules string
		warn                bool
	}{
		{"udp answers dropped", "active", tcpOnly, true},
		{"disabled", "disabled", tcpOnly, false},
		{"source port 53", "active", tcpOnly + `, {"name": "dns", "src_port": "53", "protocol": "udp", "action": "accept"}`, false},
		{"ephemeral ports", "active", tcpOnly + `, {"name": "ephemeral", "dst_port": "32768-65535", "protocol": "udp", "action": "accept"}`, false},
		{"too few ports", "active", tcpOnly + `, {"name": "some", "dst_port": "40000-65535", "protocol": "udp", "action": "accept"}`, true},
		{"one resolver only", "active", tcpOnly + `, {"name": "dns", "src_ip": "1.1.1.1/32", "src_port": "53", "protocol": "udp", "action": "accept"}`, true},
		{"discard", "active", tcpOnly + `, {"name": "all", "action": "discard"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/firewall/321" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.Write([]byte(`{"firewall": {"server_number": 321, "status": "` + tc.status + `", "rules": {"input": [` + tc.rules + `], "output": []}}}`))
			})
			p, err := Type.New("main", map[string]string{"login": "#ws+user", "password": "pass", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
			if err != nil {
				t.Fatal(err)
			}
			m := provider.Machine{Provider: TypeName, Account: "main", ID: "321", Name: "web-01"}
			warnings, err := p.(provider.Preflight).Preflight(context.Background(), m)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(warnings) > 0; got != tc.warn {
				t.Fatalf("warnings %q, want a warning: %v", warnings, tc.warn)
			}
			if tc.warn && !strings.Contains(warnings[0], "source port 53") {
				t.Errorf("the warning names no remedy: %q", warnings[0])
			}
		})
	}
}

func TestPreflightNoFirewall(t *testing.T) {
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"status":404,"code":"NOT_FOUND","message":"Not found"}}`))
	})
	warnings, err := inv.(provider.Preflight).Preflight(context.Background(), provider.Machine{ID: "321"})
	if err != nil || len(warnings) != 0 {
		t.Fatalf("Preflight = %q, %v; want nothing", warnings, err)
	}
}

// TestDescribeGone: asked for a server it no longer has, the API answers
// 404, which tells ump that the server is gone (provider.IsNotFound);
// another failure does not.
func TestDescribeGone(t *testing.T) {
	status := http.StatusNotFound
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/server/321") {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.WriteHeader(status)
		if status == http.StatusNotFound {
			w.Write([]byte(`{"error":{"status":404,"code":"SERVER_NOT_FOUND","message":"Server not found"}}`))
		}
	}))
	defer srv.Close()
	p, err := Type.New("a", map[string]string{"login": "#ws+user", "password": "pass", "url": srv.URL}, provider.Options{HTTPClient: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	m := provider.Machine{ID: "321"}
	if _, err := p.(provider.Describer).Describe(context.Background(), m); !provider.IsNotFound(err) {
		t.Errorf("404: %v", err)
	}
	status = http.StatusInternalServerError
	if _, err := p.(provider.Describer).Describe(context.Background(), m); err == nil || provider.IsNotFound(err) {
		t.Errorf("500: %v", err)
	}
}

// TestResetRefusedOrPowerCycleAccepted: Robot runs a reset when it
// answers, so a refused reset (the rate limit) is the API's refusal and
// nothing happened. A power cycle whose long press went through and
// whose next step failed is an AcceptedError, which does not unwrap to
// the rate limit.
func TestResetRefusedOrPowerCycleAccepted(t *testing.T) {
	powerPoll = time.Millisecond
	status := "running"
	limited := map[string]bool{}
	var resets []string
	rateLimit := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":{"status":403,"code":"RATE_LIMIT_EXCEEDED","message":"Rate limit exceeded","max_request":200,"interval":3600}}`))
	}
	_, inv := newTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/reset/321":
			if limited["GET"] {
				rateLimit(w)
				return
			}
			w.Write([]byte(`{"reset":{"server_ip":"203.0.113.10","server_number":321,"type":["sw","hw","power","power_long","man"],"operating_status":"` + status + `"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/reset/321":
			r.ParseForm()
			typ := r.PostForm.Get("type")
			if limited[typ] {
				rateLimit(w)
				return
			}
			resets = append(resets, typ)
			if typ == "power_long" {
				status = "shut off"
				limited["GET"] = limited["GET after power_long"]
			}
			w.Write([]byte(`{"reset":{"server_ip":"203.0.113.10","server_number":321,"type":"` + typ + `"}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	pw := inv.(provider.Power)
	m := provider.Machine{ID: "321", IPv4: "203.0.113.10"}
	ctx := context.Background()

	limited["hw"] = true
	err := pw.Reboot(ctx, m, provider.RebootHard)
	var apiErr *provider.APIError
	if errors.Is(err, provider.ErrActionAccepted) || !errors.As(err, &apiErr) || apiErr.Code != "RATE_LIMIT_EXCEEDED" {
		t.Errorf("refused reset: %v", err)
	}

	limited["power"] = true
	err = pw.Reboot(ctx, m, provider.RebootPowerCycle)
	var accepted *provider.AcceptedError
	if !errors.As(err, &accepted) || accepted.Action != "reset power_long" || accepted.Step != "switching the server on again" || errors.As(err, &apiErr) {
		t.Errorf("power cycle refused after the long press: %v", err)
	}
	if want := "hetzner-robot: action reset power_long was accepted, but switching the server on again failed: rate limit exceeded (the Robot API allows 200 requests per hour) (RATE_LIMIT_EXCEEDED, HTTP 403)"; err == nil || err.Error() != want {
		t.Errorf("message: %v\nwant %s", err, want)
	}

	status, limited["power"], limited["GET after power_long"] = "running", false, true
	err = pw.Reboot(ctx, m, provider.RebootPowerCycle)
	if !errors.As(err, &accepted) || accepted.Step != "waiting for the server to switch off" || errors.As(err, &apiErr) {
		t.Errorf("power cycle whose wait was refused: %v", err)
	}
	if got := strings.Join(resets, ","); got != "power_long,power_long" {
		t.Errorf("resets: %s", got)
	}
}
