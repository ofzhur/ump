// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// generated is what talosctl gen config of a release writes for a type of
// machine (testdata/gen-*.yaml, without its comments), with new keys: the
// release's own kind for the machines' authority.
func generated(t testing.TB, release, machineType string, ca authority) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "gen-"+release+"-"+machineType+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(ca.key)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	for l := range strings.Lines(string(data)) {
		blank := l[:len(l)-len(strings.TrimLeft(l, " "))]
		for name, value := range map[string]string{"{PEM}": ca.pem, "{PEM KEY}": string(key)} {
			l = strings.Replace(l, name, strings.ReplaceAll(strings.TrimSpace(value), "\n", "\n"+blank), 1)
		}
		out.WriteString(l)
	}
	return strings.NewReplacer("{TOKEN}", randomText(t), "{SECRET}", randomText(t), "{CRT}", ca.crt, "{KEY}", ca.key).Replace(out.String())
}

// authorityFor is an authority as a release makes one: Ed25519 up to 1.14,
// ECDSA with P-384 since 1.15.
func authorityFor(t testing.TB, release string) authority {
	t.Helper()
	if release == "1.14.9" {
		return goodAuthority(t)
	}
	private, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return authorityOf(t, private.Public(), private, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour), true)
}

// TestGenerated: the files of both releases that ump installs are taken as
// they are, and the edits change nothing else of them.
func TestGenerated(t *testing.T) {
	for _, release := range []string{"1.14.9", "1.15.0"} {
		ca := authorityFor(t, release)
		sum := sha256.Sum256(ca.der)
		for _, machineType := range []string{ControlPlane, Worker} {
			data := generated(t, release, machineType, ca)
			c, err := Parse([]byte(data))
			if err != nil {
				t.Errorf("%s %s: %v", release, machineType, err)
				continue
			}
			want := Info{MachineType: machineType, Cluster: "example", Endpoint: "https://192.0.2.10:6443", CAFingerprint: hex.EncodeToString(sum[:]), Size: len(data)}
			if got := c.Info(); !reflect.DeepEqual(got, want) {
				t.Errorf("%s %s: %+v, want %+v", release, machineType, got, want)
			}
			if a := c.Authorities(); len(a) != 1 || !bytes.Equal(a[0].Raw, ca.der) {
				t.Errorf("%s %s: %d authorities, want the file's", release, machineType, len(a))
			}
			if n := c.Network(netip.MustParseAddr("192.0.2.10")); n.Action != NetworkAdd || n.Warning != "" {
				t.Errorf("%s %s: the network: %+v", release, machineType, n)
			}
			edited, err := c.WithHostname("web-01", true)
			if err == nil {
				edited, err = edited.WithNameservers([]netip.Addr{netip.MustParseAddr("192.0.2.53")})
			}
			if err != nil {
				t.Errorf("%s %s: %v", release, machineType, err)
				continue
			}
			after := values(t, []byte(data))
			delete(kindOf(after, "HostnameConfig"), "auto")
			kindOf(after, "HostnameConfig")["hostname"] = "web-01"
			kindOf(after, "ResolverConfig")["nameservers"] = []any{map[string]any{"address": "192.0.2.53"}}
			if got := values(t, edited.Bytes()); !reflect.DeepEqual(got, after) {
				t.Errorf("%s %s: the values after the edits:\n%v\nwant\n%v", release, machineType, got, after)
			}
			if a := edited.Authorities(); len(a) != 1 || !bytes.Equal(a[0].Raw, ca.der) {
				t.Errorf("%s %s: the edits lost the authority", release, machineType)
			}
		}
	}
}

// TestAuthorities: the machine's own authority comes first, then the
// accepted ones, and a caller cannot change the list.
func TestAuthorities(t *testing.T) {
	ca, second, third := goodAuthority(t), authorityFor(t, "1.15.0"), goodAuthority(t)
	base := file(t, "1.14", Worker, ca)
	accepted := "    acceptedCAs: [{crt: " + second.crt + "}, {crt: " + third.crt + "}]\n"
	for _, c := range []struct {
		name, data string
		want       [][]byte
	}{
		{"machine.ca", base, [][]byte{ca.der}},
		{"both", replaced(t, base, "    certSANs: []\n", accepted), [][]byte{ca.der, second.der, third.der}},
		{"machine.acceptedCAs", replaced(t, base, "    ca:\n        crt: "+ca.crt+"\n        key: \"\"\n", accepted), [][]byte{second.der, third.der}},
	} {
		m := mustParse(t, c.data)
		m.Authorities()[0] = nil
		var got [][]byte
		for _, a := range m.Authorities() {
			got = append(got, a.Raw)
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %d authorities, want %d, or another order", c.name, len(got), len(c.want))
		}
	}
}

// unreadable is a certificate whose key is of a kind that Go does not
// know: as of ML-DSA, which gen config --with-pqc of Talos 1.15 takes. It
// is one of Ed25519 with a number in place of that name.
func unreadable(t testing.TB, ca authority) string {
	t.Helper()
	der := bytes.ReplaceAll(ca.der, []byte{0x06, 0x03, 0x2b, 0x65, 0x70}, []byte{0x06, 0x03, 0x2b, 0x65, 0x7f})
	if cert, err := x509.ParseCertificate(der); err != nil || cert.PublicKeyAlgorithm != x509.UnknownPublicKeyAlgorithm {
		t.Fatalf("the certificate is read: %v", err)
	}
	return b64(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// TestUnreadableAuthority: a machine whose certificates nobody here could
// check is not installed, whatever its type.
func TestUnreadableAuthority(t *testing.T) {
	const why = " has a key of a kind that this version of ump cannot check, as gen config --with-pqc makes them: make the configuration without it"
	ca, second := goodAuthority(t), goodAuthority(t)
	for _, machineType := range []string{ControlPlane, Worker} {
		data := file(t, "1.14", machineType, ca)
		for _, c := range []struct{ name, data, want string }{
			{"machine.ca", replaced(t, data, "        crt: "+ca.crt+"\n", "        crt: "+unreadable(t, ca)+"\n"), "the machine configuration: machine.ca.crt (line 8)" + why},
			{"machine.acceptedCAs", replaced(t, data, "    certSANs: []\n", "    acceptedCAs: [{crt: "+second.crt+"}, {crt: "+unreadable(t, second)+"}]\n"), "the machine configuration: machine.acceptedCAs[1].crt (line 10)" + why},
		} {
			if m, err := Parse([]byte(c.data)); m != nil || err == nil || err.Error() != c.want {
				t.Errorf("%s, %s: %v, want %q", machineType, c.name, err, c.want)
			}
		}
	}
}
