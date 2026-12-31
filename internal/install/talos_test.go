// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ofzhur/ump/internal/talos"
)

// plantedToken is a secret of the machine configurations here. It must come
// out nowhere but in the installer's input.
const plantedToken = "Planted0Talos0Token"

// holdsToken says whether a text has the secret, as it is or as base64 of a
// text with it.
func holdsToken(s string) bool {
	for i := range 3 {
		b := base64.StdEncoding.EncodeToString([]byte(strings.Repeat(" ", i) + plantedToken))
		if strings.Contains(s, b[4:len(b)-4]) {
			return true
		}
	}
	return strings.Contains(s, plantedToken) || strings.Contains(s, hex.EncodeToString([]byte(plantedToken)))
}

// talosCA is an authority of machines with its key, and a certificate that
// it signed.
type talosCA struct {
	cert *x509.Certificate
	key  ed25519.PrivateKey
}

// certify makes a certificate by the authority; without one it signs itself.
func certify(t *testing.T, by *talosCA, c x509.Certificate) *talosCA {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c.SerialNumber = big.NewInt(time.Now().UnixNano())
	if c.NotAfter.IsZero() {
		c.NotBefore, c.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	}
	parent := &talosCA{cert: &c, key: private}
	if by != nil {
		parent = by
	}
	der, err := x509.CreateCertificate(rand.Reader, &c, parent.cert, public, parent.key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &talosCA{cert: cert, key: private}
}

func newTalosCA(t *testing.T) *talosCA {
	return certify(t, nil, x509.Certificate{Subject: pkix.Name{Organization: []string{"talos"}}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
}

// file is a machine configuration of the authority; more stands below its
// machine.
func (a *talosCA) file(t *testing.T, machineType, more string) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(a.key)
	if err != nil {
		t.Fatal(err)
	}
	encoded := func(kind string, der []byte) string {
		return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	return "version: v1alpha1\nmachine:\n    type: " + machineType + "\n    token: " + plantedToken + "\n    ca:\n        crt: " + encoded("CERTIFICATE", a.cert.Raw) +
		"\n        key: " + encoded("PRIVATE"+" KEY", der) + "\n" + more + "cluster:\n    clusterName: example\n    controlPlane:\n        endpoint: https://192.0.2.10:6443\n"
}

func parseTalos(t *testing.T, data string) *talos.MachineConfig {
	t.Helper()
	c, err := talos.Parse([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// partOf is the part talos of an input, with the machine configuration
// beside it.
func partOf(t *testing.T, input []byte) (part map[string]any, config string) {
	t.Helper()
	var all struct{ Talos map[string]any }
	if err := json.Unmarshal(input, &all); err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.Strict().DecodeString(all.Talos["machine_config"].(string))
	if err != nil {
		t.Fatal(err)
	}
	delete(all.Talos, "machine_config")
	return all.Talos, string(data)
}

// TestTalosInput: the installer's input is the examples that install.sh is
// tested with, but for the machine configuration: Talos on one disk, and as a
// mirror on two.
func TestTalosInput(t *testing.T) {
	for file, mirror := range map[string]bool{"talos-spec.json": false, "talos-spec-mirror.json": true} {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", file))
			if err != nil {
				t.Fatal(err)
			}
			var want map[string]any
			if err := json.Unmarshal(data, &want); err != nil {
				t.Fatal(err)
			}
			spec := map[string]any{}
			for k, v := range want {
				if k != "talos" {
					spec[k] = v
				}
			}
			given, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := PlanTalos(parseTalos(t, newTalosCA(t).file(t, talos.ControlPlane, "")), TalosOptions{Provider: "hetzner-robot", Address: netip.MustParseAddr("192.0.2.10"), Hostname: "web-01"})
			if err != nil {
				t.Fatal(err)
			}
			plan.SetMirror(!mirror) // (the last word counts)
			plan.SetMirror(mirror)
			input, err := plan.Input(given)
			if err != nil {
				t.Fatal(err)
			}
			if _, config := partOf(t, input); config != string(plan.config.Bytes()) || !strings.Contains(config, "web-01") {
				t.Errorf("the machine configuration of the input is not the finished one:\n%s", config)
			}
			var got map[string]any
			if err := json.Unmarshal(input, &got); err != nil {
				t.Fatal(err)
			}
			part := got["talos"].(map[string]any)
			part["machine_config"] = "bWFjaGluZToK"
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the input:\n%v\nwant\n%v", got, want)
			}
			// an installer from before the mirror refuses a field that it does
			// not know
			if _, there := part["mirror"]; there != mirror {
				t.Errorf("mirror is in the input: %v", there)
			}
			for _, bad := range []string{"", "[]", "null", "{"} {
				if _, err := plan.Input([]byte(bad)); err == nil {
					t.Errorf("a specification %q is taken", bad)
				}
			}
		})
	}
}

// TestTalosExamples: install.sh and this package are tested with the same
// examples, byte for byte.
func TestTalosExamples(t *testing.T) {
	for ours, theirs := range map[string]string{"talos-spec.json": "spec.json", "talos-spec-mirror.json": "spec-mirror.json"} {
		a, err := os.ReadFile(filepath.Join("testdata", ours))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join("..", "..", "images", "testdata", "talos", theirs))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("images/testdata/talos/%s and internal/install/testdata/%s differ", theirs, ours)
		}
	}
}

// TestPlanTalos: what becomes of the server's network and name, by the
// provider and the file, and what is said of it.
func TestPlanTalos(t *testing.T) {
	ca := newTalosCA(t)
	server := netip.MustParseAddr("192.0.2.10")
	const (
		static  = "    network:\n        interfaces:\n            - interface: eth0\n              addresses: [192.0.2.10/24]\n              routes: [{network: 0.0.0.0/0, gateway: 192.0.2.1}]\n"
		other   = "    network:\n        interfaces:\n            - interface: eth0\n              dhcp: true\n"
		named   = "    network:\n        hostname: node-7\n"
		vlan    = "---\napiVersion: v1alpha1\nkind: VLANConfig\nname: uplink.4000\nvlanID: 4000\nparent: uplink\naddresses: [{address: 10.0.0.2/24}]\n"
		kubelet = "    kubelet:\n        extraConfig: {providerID: meshi://hetzner-robot/2345678}\n"
		volumes = "---\napiVersion: v1alpha1\nkind: VolumeConfig\nname: ETCD\nprovisioning: {minSize: 1GiB}\n"
	)
	for _, c := range []struct {
		name, config string
		o            TalosOptions
		want         string // the part without the file, as JSON
		hostname     string
		says         []string // after the line about the file
	}{
		{"hetzner-robot", ca.file(t, talos.ControlPlane, ""), TalosOptions{Provider: "hetzner-robot", Address: server},
			`{"platform":"metal","network":"add","address":"","host_route":true,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added"}},
		{"another provider", ca.file(t, talos.Worker, ""), TalosOptions{Provider: "ovhcloud", Address: server, EraseOthers: true},
			`{"platform":"metal","network":"add","address":"","host_route":false,"erase_others":true,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added"}},
		{"hetzner-cloud", ca.file(t, talos.ControlPlane, other), TalosOptions{Provider: "hetzner-cloud", Address: server},
			`{"platform":"hcloud","network":"keep","address":"","host_route":false,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added"}},
		{"a network of the file's own", ca.file(t, talos.ControlPlane, static), TalosOptions{Provider: "hetzner-robot", Address: server},
			`{"platform":"metal","network":"keep","address":"192.0.2.10","host_route":false,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added", "network: "}},
		{"another network that is right", ca.file(t, talos.ControlPlane, other), TalosOptions{Provider: "hetzner-robot", Address: server, NetworkFromConfig: true},
			`{"platform":"metal","network":"keep","address":"","host_route":false,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added", "network: as the machine configuration has it"}},
		{"its own network that is right", ca.file(t, talos.ControlPlane, static), TalosOptions{Provider: "hetzner-robot", Address: server, NetworkFromConfig: true},
			`{"platform":"metal","network":"keep","address":"","host_route":false,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added", "network: as the machine configuration has it"}},
		{"no network that could be right", ca.file(t, talos.Worker, ""), TalosOptions{Provider: "hetzner-robot", Address: server, NetworkFromConfig: true},
			`{"platform":"metal","network":"add","address":"","host_route":true,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added"}},
		{"a VLAN over the card that is added", ca.file(t, talos.Worker, "") + vlan, TalosOptions{Provider: "hetzner-robot", Address: server, NetworkFromConfig: true},
			`{"platform":"metal","network":"add","address":"","host_route":true,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added"}},
		{"a host name of the file's own", ca.file(t, talos.ControlPlane, named) + volumes, TalosOptions{Provider: "pxe", Address: server, Nameservers: []netip.Addr{netip.MustParseAddr("192.0.2.53")}},
			`{"platform":"metal","network":"add","address":"","host_route":false,"erase_others":false,"volume_labels":["ETCD"]}`, "node-7", []string{"host name: node-7, as the machine configuration has it"}},
		{"a provider ID", ca.file(t, talos.ControlPlane, static), TalosOptions{Provider: "hetzner-robot", Address: server, ProviderID: "meshi://hetzner-robot/2345678"},
			`{"platform":"metal","network":"keep","address":"192.0.2.10","host_route":false,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added", "provider ID: added", "network: "}},
		{"a provider ID that the file has", ca.file(t, talos.Worker, kubelet), TalosOptions{Provider: "pxe", Address: server, ProviderID: "meshi://hetzner-robot/2345678"},
			`{"platform":"metal","network":"add","address":"","host_route":false,"erase_others":false,"volume_labels":[]}`, "web-01", []string{"host name: web-01, added", "provider ID: as the machine configuration has it"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.o.Hostname = "web-01"
			config := parseTalos(t, c.config)
			plan, err := PlanTalos(config, c.o)
			if err != nil {
				t.Fatal(err)
			}
			input, err := plan.Input([]byte("{}"))
			if err != nil {
				t.Fatal(err)
			}
			part, text := partOf(t, input)
			if got, _ := json.Marshal(part); !sameJSON(t, string(got), c.want) {
				t.Errorf("the part: %s, want %s", got, c.want)
			}
			if plan.Hostname() != c.hostname || parseTalos(t, text).Info().Hostname != c.hostname || plan.Info().Hostname != c.hostname {
				t.Errorf("the host name is %s, and %s in the file", plan.Hostname(), parseTalos(t, text).Info().Hostname)
			}
			if len(c.o.Nameservers) > 0 != strings.Contains(text, "192.0.2.53") {
				t.Errorf("the resolvers in the file:\n%s", text)
			}
			if (c.o.ProviderID != "") != strings.Contains(text, "meshi://hetzner-robot/2345678") {
				t.Errorf("the provider ID in the file:\n%s", text)
			}
			if plan.Platform() != part["platform"] || len(plan.Authorities()) != 1 || !plan.Authorities()[0].Equal(ca.cert) {
				t.Errorf("platform %s, %d authorities", plan.Platform(), len(plan.Authorities()))
			}
			says := plan.Says()
			kind := map[string]string{talos.ControlPlane: "control plane", talos.Worker: "worker"}[config.Info().MachineType]
			if want := `machine configuration: ` + kind + ` of the cluster "example", https://192.0.2.10:6443, CA ` + config.Info().CAFingerprint[:16] + ", " + talos.SizeText(len(c.config)); says[0] != want {
				t.Errorf("says %q, want %q", says[0], want)
			}
			if len(says) != len(c.says)+1 {
				t.Fatalf("says %q", says)
			}
			for i, want := range c.says {
				if !strings.HasPrefix(says[i+1], want) || strings.HasSuffix(want, " ") && strings.TrimSpace(says[i+1]) == strings.TrimSpace(want) {
					t.Errorf("says %q, want %q", says[i+1], want)
				}
			}
			// the plan, however it is printed, and its lines hold no secret
			out, _ := json.Marshal(plan)
			for _, s := range append(says, fmt.Sprintf("%v %+v %#v %+v", plan, plan, plan, *plan), string(out)) {
				if holdsToken(s) {
					t.Errorf("the plan shows a secret: %s", s)
				}
			}
			if !holdsToken(string(input)) {
				t.Error("the input lacks the token: the search finds nothing")
			}
		})
	}

	// a network that leaves the server without its address
	_, err := PlanTalos(parseTalos(t, ca.file(t, talos.ControlPlane, other)), TalosOptions{Provider: "hetzner-robot", Address: server, Hostname: "web-01"})
	if refused := (*TalosNetworkError)(nil); !errors.As(err, &refused) || refused.Text != err.Error() || !strings.Contains(err.Error(), "--network-from-config") {
		t.Errorf("a network without the server's address: %v", err)
	}
	// another name than the caller gave
	if _, err := PlanTalos(parseTalos(t, ca.file(t, talos.ControlPlane, named)), TalosOptions{Provider: "pxe", Address: server, Hostname: "web-01", OwnHostname: true}); err == nil || holdsToken(err.Error()) {
		t.Errorf("another host name: %v", err)
	}
	// another provider ID than the caller's
	if _, err := PlanTalos(parseTalos(t, ca.file(t, talos.ControlPlane, kubelet)), TalosOptions{Provider: "pxe", Address: server, Hostname: "web-01", ProviderID: "meshi://hetzner-robot/1"}); err == nil || !strings.Contains(err.Error(), "machine.kubelet.extraConfig.providerID (line ") || strings.Contains(err.Error(), "://") {
		t.Errorf("another provider ID: %v", err)
	}
}

// sameJSON says whether two texts hold the same.
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		t.Fatalf("no JSON: %s, %s", a, b)
	}
	return reflect.DeepEqual(x, y)
}

// TestTalosCommands: the texts of the commands, and what they do in a shell.
func TestTalosCommands(t *testing.T) {
	if TalosClean != `umount -R -l /run/ump-talos 2>/dev/null; rm -rf /run/ump-talos /tmp/ump-install.json; [ ! -e /run/ump-talos ] && [ ! -e /tmp/ump-install.json ]` {
		t.Errorf("TalosClean: %s", TalosClean)
	}
	if TalosCleanSent != "rm -f /tmp/ump-install.json" {
		t.Errorf("TalosCleanSent: %s", TalosCleanSent)
	}
	dir := t.TempDir()
	file, talosDir := filepath.Join(dir, "ump-install.json"), filepath.Join(dir, "ump-talos")
	if err := os.WriteFile(filepath.Join(dir, "umount"), []byte("#!/bin/sh\necho not mounted >&2\nexit 32\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sh := func(command, stdin string) error {
		cmd := exec.Command("sh", "-c", strings.NewReplacer(TalosDir, talosDir, SpecPath, file).Replace(command))
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if len(out) > 0 {
			t.Errorf("%s says %s", command, out)
		}
		return err
	}
	// the file is root's alone, whatever was there and whatever the login's
	// umask is
	if err := os.WriteFile(file, []byte("of an earlier run"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := sh("umask 022; "+writeSpec, "{}"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(file); info.Mode().Perm() != 0o600 || string(data) != "{}" {
		t.Errorf("the file has the mode %v and holds %q", info.Mode().Perm(), data)
	}
	for _, command := range []string{InstallerCommand("https://ump.example.net/dl", nil, "", nil), PrepareCommand("https://ump.example.net/dl", nil), UploadCommand(nil)} {
		if !strings.Contains(command, "rm -f /tmp/ump-install.json && (umask 077; cat > /tmp/ump-install.json)") {
			t.Errorf("the file is written another way: %s", command)
		}
	}
	// both go, also when there is nothing
	if err := os.MkdirAll(filepath.Join(talosDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := sh(TalosClean, ""); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{file, talosDir} {
			if _, err := os.Lstat(path); err == nil {
				t.Errorf("%s is still there", path)
			}
		}
	}
	// what cannot be removed is no success
	if err := os.MkdirAll(talosDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "rm"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := sh(TalosClean, ""); err == nil {
		t.Error("the directory is still there, and the command says that it is not")
	}
	if got := TalosLeft("web-01"); got != "the machine configuration may still be in the memory of the rescue system of web-01: restart it" {
		t.Error(got)
	}
}

func TestPlainStorage(t *testing.T) {
	for _, ok := range []string{
		"", "https://storage.example.com/ump", "http://localhost:8080/dl", "http://LOCALHOST", "http://127.0.0.1/dl", "http://[::1]:80", "http://10.0.0.5/dl",
		"http://172.16.0.1", "http://192.168.1.2:9000/ump", "http://169.254.1.1", "http://[fd00::1]/dl", "http://[fe80::1]/dl", "http://[::ffff:10.0.0.5]/dl",
	} {
		if err := PlainStorage(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, refused := range []string{"http://storage.example.com/ump", "HTTP://storage.example.com/ump", "http://192.0.2.1/dl", "http://172.32.0.1", "http://[2001:db8::1]/dl", "http://localhost.example.com", "http://10.example.com", "http://0.0.0.0"} {
		if err := PlainStorage(refused); err == nil {
			t.Errorf("%s is taken", refused)
		}
	}
	err := PlainStorage("http://user:" + plantedToken + "@storage.example.com/ump?t=" + plantedToken)
	if want := "the storage http://storage.example.com/ump is plain http: whoever is on the way could read the machine configuration, with the keys of the cluster"; err == nil || err.Error() != want {
		t.Errorf("%v, want %s", err, want)
	}
}

// mute is a connection that takes no deadline and does not end when it is
// closed, as a jump host's channel may not.
type mute struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (m *mute) SetDeadline(time.Time) error      { return nil }
func (m *mute) SetReadDeadline(time.Time) error  { return nil }
func (m *mute) SetWriteDeadline(time.Time) error { return nil }
func (m *mute) Close() error                     { m.once.Do(func() { close(m.closed) }); return nil }

// TestAskTalos: who answers, by the certificate and by whether the server
// has its key.
func TestAskTalos(t *testing.T) {
	ca, second := newTalosCA(t), newTalosCA(t)
	server := x509.Certificate{Subject: pkix.Name{CommonName: "web-01"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leaf := func(by *talosCA, change func(c *x509.Certificate)) *talosCA {
		c := server
		if change != nil {
			change(&c)
		}
		return certify(t, by, c)
	}
	open := func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "maintenance-service.talos.dev"} }
	nameless := certify(t, nil, x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
	web := certify(t, nil, x509.Certificate{Subject: pkix.Name{Organization: []string{"Example"}}, IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
	theirs := leaf(ca, nil)
	speaksTLS := func(cert *talosCA, key ed25519.PrivateKey, change func(*tls.Config)) func(net.Conn) {
		cfg := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert.cert.Raw}, PrivateKey: key}}, ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS13}
		if change != nil {
			change(cfg)
		}
		return func(nc net.Conn) {
			c := tls.Server(nc, cfg)
			err := c.Handshake()
			if n := len(c.ConnectionState().PeerCertificates); n > 0 {
				t.Errorf("the server got %d certificates", n)
			}
			if err == nil {
				if data, _ := io.ReadAll(c); len(data) > 0 {
					t.Errorf("the server got %q", data)
				}
			}
		}
	}
	answers := func(cert *talosCA) func(net.Conn) { return speaksTLS(cert, cert.key, nil) }
	says := func(s string) func(net.Conn) { return func(nc net.Conn) { io.WriteString(nc, s) } }
	for _, c := range []struct {
		name  string
		serve func(net.Conn)
		want  TalosAnswer
	}{
		{"the first authority's", answers(leaf(ca, nil)), TalosConfirmed},
		{"an accepted authority's", answers(leaf(second, nil)), TalosConfirmed},
		{"out of date by this computer's clock", answers(leaf(ca, func(c *x509.Certificate) {
			c.NotBefore, c.NotAfter = time.Now().Add(-48*time.Hour), time.Now().Add(-47*time.Hour)
		})), TalosConfirmed},
		{"a server that asks for no certificate", speaksTLS(theirs, theirs.key, func(c *tls.Config) { c.ClientAuth = tls.NoClientCert }), TalosConfirmed},
		{"a person's", answers(leaf(ca, func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} })), TalosElse},
		{"one with nobody's use", answers(leaf(ca, func(c *x509.Certificate) { c.ExtKeyUsage = nil })), TalosElse},
		{"without its key", speaksTLS(theirs, second.key, nil), TalosElse},
		{"without its key, in TLS 1.2", speaksTLS(theirs, second.key, func(c *tls.Config) {
			c.ClientAuth, c.MinVersion, c.MaxVersion = tls.NoClientCert, tls.VersionTLS12, tls.VersionTLS12
		}), TalosElse},
		{"without a configuration", answers(leaf(nameless, open)), TalosOpen},
		{"without a configuration, as it calls itself", answers(leaf(newTalosCA(t), open)), TalosOtherCluster},
		{"a nameless authority's", answers(leaf(nameless, nil)), TalosElse},
		{"another cluster's", answers(leaf(newTalosCA(t), nil)), TalosOtherCluster},
		{"a web server's", answers(leaf(web, nil)), TalosElse},
		{"the end of the connection", func(net.Conn) {}, TalosElse},
		{"no TLS", says("SSH-2.0-OpenSSH_9.6\r\n"), TalosElse},
		{"nonsense without end", func(nc net.Conn) {
			for _, err := nc.Write(bytes.Repeat([]byte{22, 3, 3, 0, 1}, 1000)); err == nil; _, err = nc.Write(make([]byte, 4096)) {
			}
		}, TalosElse},
	} {
		t.Run(c.name, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			served := make(chan struct{})
			go func() {
				defer close(served)
				nc, err := ln.Accept()
				if err != nil {
					return
				}
				defer nc.Close()
				nc.SetDeadline(time.Now().Add(10 * time.Second))
				c.serve(nc)
			}()
			nc, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			if got := AskTalos(context.Background(), nc, []*x509.Certificate{ca.cert, second.cert}); got != c.want {
				t.Errorf("%d answers, want %d", got, c.want)
			}
			<-served
		})
	}
}

// slowClose is a connection whose Close does not come back.
type slowClose struct {
	net.Conn
	closes, over chan struct{}
}

func (c slowClose) Close() error { close(c.closes); <-c.over; return nil }

// TestAskTalosCloses: whoever asks does not wait for the end of the
// connection.
func TestAskTalosCloses(t *testing.T) {
	client, server := net.Pipe()
	server.Close()
	c := slowClose{client, make(chan struct{}), make(chan struct{})}
	defer close(c.over)
	answered := make(chan TalosAnswer, 1)
	go func() { answered <- AskTalos(context.Background(), c, nil) }()
	select {
	case got := <-answered:
		if got != TalosElse {
			t.Errorf("%d answers", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it waits for the end of the connection")
	}
	<-c.closes
}

// counted is a server that takes everything, and sends what is left.
type counted struct {
	net.Conn
	left io.Reader
	sent int
}

func (c *counted) Read(b []byte) (int, error) {
	n, err := c.left.Read(b)
	c.sent += n
	return n, err
}
func (c *counted) Write(b []byte) (int, error)      { return len(b), nil }
func (c *counted) Close() error                     { return nil }
func (c *counted) SetDeadline(time.Time) error      { return nil }
func (c *counted) SetReadDeadline(time.Time) error  { return nil }
func (c *counted) SetWriteDeadline(time.Time) error { return nil }

// TestAskTalosBound: a server cannot have a try read more than its bound. TLS
// bounds a certificate, and not in how many records of one byte it comes.
func TestAskTalosBound(t *testing.T) {
	record := func(b []byte) []byte { return append([]byte{22, 3, 3, byte(len(b) >> 8), byte(len(b))}, b...) }
	// a server's hello in TLS 1.2, and the head of a certificate of 256 KiB
	hello := append([]byte{2, 0, 0, 38, 3, 3}, bytes.Repeat([]byte{7}, 32)...)
	hello = append(hello, 0, 0xc0, 0x2b, 0)
	sends := append(record(hello), record([]byte{11, 4, 0, 0})...)
	c := &counted{left: io.MultiReader(bytes.NewReader(sends), bytes.NewReader(bytes.Repeat(record([]byte{0}), 1<<18)))}
	if got := AskTalos(context.Background(), c, nil); got != TalosElse || c.sent != maxTalosSends {
		t.Errorf("%d answers, and %d bytes were read", got, c.sent)
	}
}

// TestAskTalosEnds: a server that takes the connection and never comes to an
// end holds a try no longer than its context, over a connection that has no
// deadline and does not end by being closed.
func TestAskTalosEnds(t *testing.T) {
	ca := newTalosCA(t)
	for name, serve := range map[string]func(net.Conn){
		"says nothing": func(nc net.Conn) { io.Copy(io.Discard, nc) },
		"one byte at a time": func(nc net.Conn) {
			// (a record of TLS that is announced with 16 KiB)
			for _, b := range append([]byte{22, 3, 3, 64, 0, 2, 0, 63, 0, 3, 3}, make([]byte, 1<<14)...) {
				if _, err := nc.Write([]byte{b}); err != nil {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		},
		"reads nothing": func(nc net.Conn) { time.Sleep(3 * time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			client, server := net.Pipe()
			go func() {
				defer server.Close()
				serve(server)
			}()
			defer client.Close()
			m := &mute{Conn: client, closed: make(chan struct{})}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			start := time.Now()
			if got := AskTalos(ctx, m, []*x509.Certificate{ca.cert}); got != TalosElse {
				t.Errorf("%d answers", got)
			}
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("the try took %v", d)
			}
			select {
			case <-m.closed:
			case <-time.After(2 * time.Second):
				t.Error("the connection was not closed")
			}
		})
	}
}
