// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"bytes"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"io"
	"math/big"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// versions are the releases whose machine configurations the tests make:
// the first that is still seen, up to the one the profile installs.
var versions = []string{"1.6", "1.7", "1.8", "1.9", "1.10", "1.11", "1.12", "1.13", "1.14"}

// authority is a certificate authority made for one test: its
// certificate and key as a machine configuration holds them.
type authority struct {
	crt, key string // base64 over PEM
	pem      string
	der      []byte
}

// newAuthority makes a certificate with a new key, as Talos makes its own
// (Ed25519), that counts from one time to another; ca false makes one
// that is no authority.
func newAuthority(t testing.TB, from, to time.Time, ca bool) authority {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return authorityOf(t, public, private, from, to, ca)
}

// authorityOf is newAuthority with a key of any kind.
func authorityOf(t testing.TB, public crypto.PublicKey, private crypto.Signer, from, to time.Time, ca bool) authority {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{Organization: []string{"talos"}},
		NotBefore: from, NotAfter: to, BasicConstraintsValid: true, IsCA: ca,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, private)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	// (Talos writes its own word before PRIVATE KEY)
	word := ""
	if _, ok := private.(ed25519.PrivateKey); ok {
		word = "ED25519 "
	}
	key := pem.EncodeToMemory(&pem.Block{Type: word + "PRIVATE KEY", Bytes: pkcs8})
	return authority{crt: b64(crt), key: b64(key), pem: string(crt), der: der}
}

func goodAuthority(t testing.TB) authority {
	return newAuthority(t, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour), true)
}

func b64(data []byte) string { return base64.StdEncoding.EncodeToString(data) }

// randomText is a new secret of a file: a token, a cluster's secret.
func randomText(t testing.TB) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// file is a machine configuration as talosctl gen config writes it for a
// version, with new keys and the comments it puts beside them.
func file(t testing.TB, version, machineType string, ca authority) string {
	t.Helper()
	key := `""`
	if machineType == ControlPlane {
		key = ca.key
	}
	token, id, secret := randomText(t), randomText(t), randomText(t)
	r := strings.NewReplacer("{TYPE}", machineType, "{TOKEN}", token, "{CRT}", ca.crt, "{KEY}", key, "{ID}", id, "{SECRET}", secret,
		"{PEM}", strings.ReplaceAll(strings.TrimSpace(ca.pem), "\n", "\n        "))
	if version == "1.14" {
		s := r.Replace(file114)
		if machineType == ControlPlane {
			s += r.Replace(file114ControlPlane)
		}
		return s
	}
	s := r.Replace(fileBefore114)
	switch version {
	case "1.12", "1.13":
		s = strings.Replace(s, "        stableHostname: true # Enable stable default hostname.\n", "", 1)
		s += "---\napiVersion: v1alpha1\nkind: HostnameConfig\nauto: stable # A method to automatically generate a hostname for the machine.\n\n# # A static hostname to set for the machine.\n# hostname: controlplane1\n"
	case "1.6":
		if machineType == Worker {
			s = strings.Replace(s, "    clusterName: example # Configures the cluster's name.\n", "", 1)
		}
	}
	return s
}

const fileBefore114 = `version: v1alpha1 # Indicates the schema used to decode the contents.
debug: false # Enable verbose logging to the console.
persist: true
# Provides machine specific configuration options.
machine:
    type: {TYPE} # Defines the role of the machine within the cluster.
    token: {TOKEN} # The token is used by a machine to join the PKI of the cluster.
    # The root certificate authority of the PKI.
    ca:
        crt: {CRT}
        key: {KEY}
    # Extra certificate subject alternative names for the machine's certificate.
    certSANs: []
    #   # Uncomment this to enable SANs.
    #   - 10.0.0.10

    # Used to provide additional options to the kubelet.
    kubelet:
        image: ghcr.io/siderolabs/kubelet:v1.29.0 # The image field is an optional reference to an alternative kubelet image.
        defaultRuntimeSeccompProfileEnabled: true

        # # The extraArgs field is used to provide additional flags to the kubelet.
        # extraArgs:
        #     key: value
    # Provides machine specific network configuration options.
    network: {}
    # # interfaces is used to define the network interface configuration.
    # interfaces:
    #     - interface: enp0s1 # The interface name.
    #       addresses:
    #         - 192.168.2.0/24

    # Used to provide instructions for installations.
    install:
        disk: /dev/sda # The disk used for installations.
        wipe: false
    # Used to configure the machine's container image registry mirrors.
    registries: {}
    # Features describe individual Talos features that can be switched on or off.
    features:
        rbac: true # Enable role-based access control (RBAC).
        stableHostname: true # Enable stable default hostname.
        kubePrism:
            enabled: true
            port: 7445
# Provides cluster specific configuration options.
cluster:
    id: {ID} # Globally unique identifier for this cluster (base64 encoded random 32 bytes).
    secret: {SECRET}
    controlPlane:
        endpoint: https://192.0.2.10:6443 # Endpoint is the canonical controlplane endpoint.
    clusterName: example # Configures the cluster's name.
    network:
        dnsDomain: cluster.local
        podSubnets:
            - 10.244.0.0/16
    token: {SECRET}
    ca:
        crt: {CRT}
        key: {KEY}
    # A list of inline Kubernetes manifests.
    inlineManifests:
        - name: motd
          contents: |-
            apiVersion: v1
            kind: ConfigMap # not a comment of this file
            data:
                motd: "two  spaces and a tab:	."
`

const file114 = `version: v1alpha1 # Indicates the schema used to decode the contents.
debug: false
persist: true
machine:
    type: {TYPE} # Defines the role of the machine within the cluster.
    token: {TOKEN}
    ca:
        crt: {CRT}
        key: {KEY}
    certSANs: []
    features:
        diskQuotaSupport: true

    # # Configures the logging system.
    # logging:
    #     destinations: []
cluster:
    token: {SECRET}
---
apiVersion: v1alpha1
kind: DiscoveryServiceConfig
name: default
endpoint: https://discovery.talos.dev/ # The discovery service endpoint.
---
apiVersion: v1alpha1
kind: DiscoveryIdentityConfig
clusterID: {ID}
clusterSecret: {SECRET}
---
apiVersion: v1alpha1
kind: ResolverConfig
# Configuration for host DNS resolver.
hostDNS:
    enabled: true # Enable host DNS caching resolver.
    forwardKubeDNSToHost: true

# # A list of nameservers to use for DNS resolution.
# nameservers:
#     - address: 10.0.0.1
---
apiVersion: v1alpha1
kind: VolumeConfig
name: EPHEMERAL
mount:
    secure: true
---
apiVersion: v1alpha1
kind: HostnameConfig
auto: stable # A method to automatically generate a hostname for the machine.

# # A static hostname to set for the machine.
# hostname: controlplane1
---
apiVersion: v1alpha1
kind: KubeClusterConfig
clusterName: example
endpoint: https://192.0.2.10:6443
---
apiVersion: v1alpha1
kind: KubeNodeConfig
nodeIP: {}
labels:
    node.kubernetes.io/exclude-from-external-load-balancers: ""
taints:
    node-role.kubernetes.io/control-plane: NoSchedule
`

const file114ControlPlane = `---
apiVersion: v1alpha1
kind: KubeAPIServerCAConfig
issuingCA:
    cert: |
        {PEM}
---
apiVersion: v1alpha1
kind: KubeAuthorizerConfig
name: node
type: Node
---
apiVersion: v1alpha1
kind: KubeAuthorizerConfig
name: rbac
type: RBAC
`

// clusterAPIFile is a file as Cluster API's Talos provider makes one for
// an older talosVersion: no comments, the keys in another order, and the
// machine's name in the old place.
func clusterAPIFile(t testing.TB, ca authority, hostname string) string {
	t.Helper()
	return "version: v1alpha1\nmachine:\n  type: worker\n  token: " + randomText(t) + "\n  ca:\n    crt: " + ca.crt + "\n    key: \"\"\n" +
		"  network:\n    hostname: " + hostname + "\n  features:\n    stableHostname: true\n" +
		"cluster:\n  controlPlane:\n    endpoint: https://192.0.2.10:6443\n  clusterName: capi\n"
}

// replaced is s with one piece of it exchanged, which must be there.
func replaced(t testing.TB, s, old, with string) string {
	t.Helper()
	if strings.Count(s, old) != 1 {
		t.Fatalf("%q is in the file %d times", old, strings.Count(s, old))
	}
	return strings.Replace(s, old, with, 1)
}

// line is the first line of the file that begins with a text, spaces
// aside, with its line end.
func line(t testing.TB, s, prefix string) string {
	t.Helper()
	for l := range strings.Lines(s) {
		if strings.HasPrefix(strings.TrimLeft(l, " "), prefix) {
			return l
		}
	}
	t.Fatalf("no line %q", prefix)
	return ""
}

// values are the documents of a file as plain maps and lists, read
// without this package: what the edits may not change.
func values(t testing.TB, data []byte) []map[string]any {
	t.Helper()
	var all []map[string]any
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if err == io.EOF {
			return all
		}
		if err != nil {
			t.Fatalf("the file is not read again: %v", err)
		}
		if doc != nil {
			all = append(all, doc)
		}
	}
}

func mustParse(t testing.TB, s string) *MachineConfig {
	t.Helper()
	c, err := Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
