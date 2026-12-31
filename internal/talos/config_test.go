// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestParse: the files of Talos 1.6 to 1.14, of a control plane and of a
// worker, are taken, and Info says of them what may be said.
func TestParse(t *testing.T) {
	ca := goodAuthority(t)
	sum := sha256.Sum256(ca.der)
	for _, version := range versions {
		for _, machineType := range []string{ControlPlane, Worker} {
			data := file(t, version, machineType, ca)
			c, err := Parse([]byte(data))
			if err != nil {
				t.Errorf("%s %s: %v", version, machineType, err)
				continue
			}
			want := Info{MachineType: machineType, Cluster: "example", Endpoint: "https://192.0.2.10:6443", CAFingerprint: hex.EncodeToString(sum[:]), Size: len(data)}
			if version == "1.6" && machineType == Worker {
				want.Cluster = ""
			}
			if got := c.Info(); !reflect.DeepEqual(got, want) {
				t.Errorf("%s %s: %+v, want %+v", version, machineType, got, want)
			}
			if string(c.Bytes()) != data {
				t.Errorf("%s %s: Bytes is not the file", version, machineType)
			}
		}
	}

	// Bytes and Info are copies
	c := mustParse(t, file(t, "1.14", ControlPlane, ca)+"---\napiVersion: v1alpha1\nkind: VolumeConfig\nname: ETCD\nprovisioning:\n    minSize: 10GiB\n---\nkind: RAIDArrayConfig\nname: data\n")
	c.Bytes()[0] = '#'
	c.Info().VolumeLabels[0], c.Info().Arrays[0] = "changed", "changed"
	if c.Bytes()[0] == '#' || c.Info().VolumeLabels[0] != "ETCD" || c.Info().Arrays[0] != "data" {
		t.Error("a caller changed the configuration")
	}
}

// TestInfo: what stands in other places of a file, or only in some.
func TestInfo(t *testing.T) {
	ca, second := goodAuthority(t), goodAuthority(t)
	base := file(t, "1.14", Worker, ca)
	sum := sha256.Sum256(second.der)
	for _, c := range []struct {
		name, data string
		check      func(Info) bool
	}{
		{"a host name", replaced(t, base, "auto: stable", "hostname: node-7.example.net"), func(i Info) bool { return i.Hostname == "node-7.example.net" }},
		{"a host name of Cluster API", clusterAPIFile(t, ca, "Node-8"), func(i Info) bool { return i.Hostname == "Node-8" && i.Cluster == "capi" }},
		{"an endpoint with more in it", replaced(t, base, "endpoint: https://192.0.2.10:6443", "endpoint: https://user:word@192.0.2.10:6443/path?token=word#word"), func(i Info) bool { return i.Endpoint == "https://192.0.2.10:6443" }},
		{"an endpoint that is none", replaced(t, base, "endpoint: https://192.0.2.10:6443", "endpoint: 192.0.2.10"), func(i Info) bool { return i.Endpoint == "" }},
		{"a name that is no word", replaced(t, base, "clusterName: example", `clusterName: "a\nb"`), func(i Info) bool { return i.Cluster == "" }},
		{"volumes", base + "---\nkind: VolumeConfig\nname: CRI\nprovisioning: {minSize: 1GiB}\n---\nkind: VolumeConfig\nname: LOG\nmount: {secure: true}\n---\nkind: VolumeConfig\nname: STATE\n" +
			"---\nkind: VolumeConfig\nname: ETCD\nprovisioning: {diskSelector: {match: system_disk}}\n---\nkind: UserVolumeConfig\nname: data\nprovisioning: {minSize: 1GiB}\n",
			func(i Info) bool { return slices.Equal(i.VolumeLabels, []string{"CRI", "ETCD"}) && i.Arrays == nil }},
		{"an array", base + "---\napiVersion: v1alpha1\nkind: RAIDArrayConfig\nname: boot\nlevel: raid1\nmetadata: \"1.0\"\nprovisioning:\n  volumeSelector:\n    match: \"'/dev/disk/by-id/a' in disk.symlinks\"\n",
			func(i Info) bool { return slices.Equal(i.Arrays, []string{"boot"}) && i.VolumeLabels == nil }},
		{"arrays, some with no name that can be said", base + "---\nkind: RAIDArrayConfig\nname: 'data'\n---\nkind: RAIDArrayConfig\n---\nkind: RAIDArrayConfig\nname: \"a\\nb\"\n---\nkind: \"RAIDArrayConfig\"\nname: 7\n",
			func(i Info) bool { return slices.Equal(i.Arrays, []string{"data", "", "", "7"}) }},
		{"an encrypted EPHEMERAL", replaced(t, base, "name: EPHEMERAL\n", "name: EPHEMERAL\nencryption: {provider: luks2, keys: [{slot: 0, nodeID: {}}]}\n"), func(i Info) bool { return i.VolumeLabels == nil }},
		{"an encrypted EPHEMERAL of an older file", replaced(t, file(t, "1.9", Worker, ca), "    registries: {}\n", "    registries: {}\n    systemDiskEncryption:\n        ephemeral: {provider: luks2, keys: [{slot: 0, nodeID: {}}]}\n        state:\n"), func(i Info) bool { return i.MachineType == Worker }},
		{"a second authority", replaced(t, base, "    certSANs: []\n", "    acceptedCAs:\n        - crt: "+second.crt+"\n"), func(i Info) bool { return len(i.AcceptedCAs) == 1 && i.CAFingerprint != i.AcceptedCAs[0] }},
		{"accepted authorities alone", replaced(t, base, "    ca:\n        crt: "+ca.crt+"\n        key: \"\"\n", "    acceptedCAs: [{crt: "+second.crt+"}]\n"), func(i Info) bool {
			return i.CAFingerprint == "" && slices.Equal(i.AcceptedCAs, []string{hex.EncodeToString(sum[:])})
		}},
		{"persist yes", replaced(t, base, "persist: true", "persist: yes"), func(i Info) bool { return i.MachineType == Worker }},
		{"no persist", replaced(t, base, "persist: true\n", ""), func(i Info) bool { return i.MachineType == Worker }},
		{"nothing between two lines", strings.Replace(base, "---\n", "---\n---\n# a remark\n---\n", 1), func(i Info) bool { return i.Cluster == "example" }},
		{"the main document last", "kind: HostnameConfig\nhostname: web-01\n---\n" + file(t, "1.11", ControlPlane, ca), func(i Info) bool { return i.Hostname == "web-01" }},
	} {
		got, err := Parse([]byte(c.data))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !c.check(got.Info()) {
			t.Errorf("%s: %+v", c.name, got.Info())
		}
	}
}

// TestParseRefuses: what cannot be installed, or not be edited, is
// refused with the key it is at.
func TestParseRefuses(t *testing.T) {
	now := time.Now()
	ca, other := goodAuthority(t), goodAuthority(t)
	old := newAuthority(t, now.Add(-48*time.Hour), now.Add(-time.Hour), true)
	later := newAuthority(t, now.Add(time.Hour), now.Add(48*time.Hour), true)
	server := newAuthority(t, now.Add(-time.Hour), now.Add(time.Hour), false)
	cp, worker, cp11 := file(t, "1.14", ControlPlane, ca), file(t, "1.14", Worker, ca), file(t, "1.11", ControlPlane, ca)
	crt := "        crt: " + ca.crt + "\n"
	const state = "the machine configuration encrypts STATE, which ump writes: leave STATE out of the encryption; EPHEMERAL may be encrypted"
	for _, c := range []struct{ name, data, want string }{
		{"nothing", " \n\n", "the machine configuration is empty"},
		{"only comments", "# nothing\n---\n# still nothing\n", "the machine configuration is not complete: no document has version: v1alpha1 and machine, and Talos would wait in its maintenance mode"},
		{"too large", cp + "#" + strings.Repeat("x", MaxSize) + "\n", "ump takes 1 MiB at most"},
		{"not text", cp + "# \xff\n", "is not text in UTF-8"},
		{"a NUL", cp + "# \x00\n", "is not text in UTF-8"},
		{"not YAML", replaced(t, cp, "    certSANs: []", "    certSANs: ["), "is not valid YAML near line "},
		{"a tab", replaced(t, cp, "    certSANs: []", "\tcertSANs: []"), "is not valid YAML near line "},
		{"a list", "- version: v1alpha1\n", "document 1 (line 1) is not a mapping"},
		{"a word", cp + "---\nword\n", "is not a mapping"},

		{"an anchor", replaced(t, cp, "certSANs: []", "certSANs: &sans []"), "has YAML aliases (line 10)"},
		{"an alias", replaced(t, replaced(t, cp, "certSANs: []", "certSANs: &sans []"), "nodeIP: {}", "nodeIP: *sans"), "has YAML aliases"},
		{"an unknown alias", replaced(t, cp, "certSANs: []", "certSANs: *sans"), "has YAML aliases"},
		{"a merge key", replaced(t, cp, "certSANs: []", "<<: {certSANs: []}"), "has YAML aliases (line 10)"},
		{"an alias as a key", replaced(t, cp, "certSANs: []", "certSANs: &k x\n    *k : y"), "has YAML aliases (line 11)"},
		{"a key that is a list", replaced(t, cp, "certSANs: []", "[a]: b"), "has a key that is not text (line 10)"},
		{"a key that is nothing", replaced(t, cp, "certSANs: []", "? "), "has a key that is not text (line 10)"},
		{"a key twice", replaced(t, cp, "    certSANs: []\n", "    certSANs: []\n    certSANs: []\n"), "has a key twice in one mapping (line 11)"},
		{"too deep", replaced(t, cp, "certSANs: []", "certSANs: "+strings.Repeat("[", 70)+strings.Repeat("]", 70)), "is nested deeper than 64 levels (line 10)"},
		{"too many documents", cp + strings.Repeat("---\n", 64), "has more than 64 documents"},
		{"two main documents", cp + "---\n" + cp11, "has two main documents (lines 1 and "},
		{"a document twice", cp + "---\napiVersion: v1alpha1\nkind: KubeAuthorizerConfig\nname: node\n", "has the same document twice (KubeAuthorizerConfig, lines "},
		{"a kind twice", cp + "---\napiVersion: v1alpha1\nkind: ResolverConfig\nname: second\n", "has ResolverConfig twice (lines "},
		{"a host name document twice", cp + "---\nkind: HostnameConfig\nname: second\nhostname: web-01\n", "has HostnameConfig twice (lines "},
		{"a document without a kind", cp + "---\napiVersion: v1alpha1\nhostname: web-01\n", "has no kind, and is no main document either (version: v1alpha1 with machine)"},
		{"a talosconfig", "context: example\ncontexts: {}\n", "document 1 (line 1) has no kind, and is no main document either"},
		{"a kind that is a list", cp + "---\nkind: [HostnameConfig]\n", "kind (line "},

		{"no main document", "apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: web-01\n", "is not complete: no document has version: v1alpha1 and machine"},
		{"no machine", "version: v1alpha1\ncluster: {}\n", "is not complete"},
		{"an empty machine", "version: v1alpha1\nmachine:\n", "is not complete"},
		{"a machine that is text", "version: v1alpha1\nmachine: web-01\n", "machine (line 2) is not a mapping"},
		{"another version", replaced(t, cp, "version: v1alpha1 #", "version: v1beta1 #"), "its main document (line 1) has another version than v1alpha1, or none"},
		{"no version", replaced(t, cp, line(t, cp, "version:"), ""), "its main document (line 1) has another version than v1alpha1, or none"},

		{"no type", replaced(t, cp, line(t, cp, "type: controlplane"), ""), "machine.type is neither controlplane nor worker"},
		{"another type", replaced(t, cp, "type: controlplane #", "type: init #"), "machine.type is neither controlplane nor worker (line 5)"},
		{"no token", replaced(t, cp, line(t, cp, "token:"), ""), "machine.token is missing or empty"},
		{"an empty token", replaced(t, cp, line(t, cp, "token:"), "    token: \"\"\n"), "machine.token is missing or empty (line 6)"},
		{"a token of spaces", replaced(t, cp, line(t, cp, "token:"), "    token: \"  \"\n"), "machine.token is missing or empty (line 6)"},
		{"a misspelt token", replaced(t, cp, line(t, cp, "token:"), "    tokn: x\n"), "machine.token is missing or empty"},
		{"persist false", replaced(t, cp, "persist: true", "persist: false"), "persist: false (line 3) is nothing Talos takes"},
		{"persist no", replaced(t, cp, "persist: true", "persist: no"), "persist: false (line 3) is nothing Talos takes"},
		{"persist perhaps", replaced(t, cp, "persist: true", "persist: perhaps"), "persist (line 3) is not true or false"},

		{"no authority", replaced(t, cp, "    ca:\n"+crt+"        key: "+ca.key+"\n", ""), "machine.ca.crt is missing or empty"},
		{"an empty authority", replaced(t, worker, crt, "        crt: \"\"\n"), "machine.ca.crt is missing or empty"},
		{"an authority that is no base64", replaced(t, cp, crt, "        crt: '%%%'\n"), "machine.ca.crt (line 8) is not base64"},
		{"an authority that is no PEM", replaced(t, cp, crt, "        crt: "+b64([]byte("certificate"))+"\n"), "machine.ca.crt (line 8) is not a certificate in PEM"},
		{"an authority that is a key", replaced(t, cp, crt, "        crt: "+ca.key+"\n"), "machine.ca.crt (line 8) is not a certificate in PEM"},
		{"an authority that is no certificate", replaced(t, cp, crt, "        crt: "+b64(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("no")}))+"\n"), "machine.ca.crt (line 8) is not a certificate"},
		{"two authorities in one", replaced(t, cp, crt, "        crt: "+b64([]byte(ca.pem+other.pem))+"\n"), "machine.ca.crt (line 8) has more behind its first certificate"},
		{"a worker's two authorities in one", replaced(t, worker, crt, "        crt: "+b64([]byte(ca.pem+"\n"+other.pem))+"\n"), "machine.ca.crt (line 8) has more behind its first certificate"},
		{"two accepted authorities in one", replaced(t, worker, "    certSANs: []\n", "    acceptedCAs: [{crt: "+b64([]byte(other.pem+ca.pem))+"}]\n"), "machine.acceptedCAs[0].crt (line 10) has more behind its first certificate"},
		{"a server's certificate", file(t, "1.14", ControlPlane, server), "machine.ca.crt (line 8) is a certificate, but not of a certificate authority"},
		{"an authority out of date", file(t, "1.14", ControlPlane, old), "machine.ca.crt (line 8) is out of date"},
		{"a worker's authority out of date", file(t, "1.9", Worker, old), "is out of date"},
		{"an authority of tomorrow", file(t, "1.14", Worker, later), "machine.ca.crt (line 8) is not valid yet"},
		{"no key", replaced(t, cp, "        key: "+ca.key+"\n", ""), "machine.ca.key is missing or empty: a control plane signs"},
		{"an empty key", replaced(t, cp, "        key: "+ca.key+"\n", "        key: \"\"\n"), "machine.ca.key is missing or empty"},
		{"another's key", replaced(t, cp, "        key: "+ca.key+"\n", "        key: "+other.key+"\n"), "machine.ca.key (line 9) is not the private key of machine.ca.crt"},
		{"a key that is no base64", replaced(t, cp, "        key: "+ca.key+"\n", "        key: '%%%'\n"), "machine.ca.key (line 9) is not base64"},
		{"a control plane with accepted authorities alone", replaced(t, replaced(t, cp, crt, ""), "    certSANs: []\n", "    acceptedCAs: [{crt: "+other.crt+"}]\n"), "machine.ca.crt is missing or empty"},
		{"accepted authorities out of date", replaced(t, replaced(t, worker, crt, ""), "    certSANs: []\n", "    acceptedCAs: [{crt: "+old.crt+"}]\n"), "machine.ca.crt is missing or empty"},
		{"an accepted authority that is none", replaced(t, worker, "    certSANs: []\n", "    acceptedCAs: [{crt: "+other.crt+"}, {crt: "+server.crt+"}]\n"), "machine.acceptedCAs[1].crt (line 10) is a certificate, but not of a certificate authority"},
		{"an accepted authority that is text", replaced(t, worker, "    certSANs: []\n", "    acceptedCAs: [x]\n"), "machine.acceptedCAs[0] (line 10) is not a mapping"},
		{"accepted authorities that are no list", replaced(t, worker, "    certSANs: []\n", "    acceptedCAs: {}\n"), "machine.acceptedCAs (line 10) is not a list"},

		{"STATE encrypted", cp + "---\napiVersion: v1alpha1\nkind: VolumeConfig\nname: STATE\nencryption:\n    provider: luks2\n    keys: [{slot: 0, nodeID: {}}]\n", state},
		{"STATE encrypted in an older file", replaced(t, cp11, "    registries: {}\n", "    registries: {}\n    systemDiskEncryption:\n        state: {provider: luks2, keys: [{slot: 0, nodeID: {}}]}\n"), state},
		{"two host names", replaced(t, cp11, "    network: {}", "    network: {hostname: web-01}") + "---\nkind: HostnameConfig\nhostname: web-02\n", "names the host twice: in HostnameConfig (line "},
		{"a host name that is none", replaced(t, cp, "auto: stable", "hostname: web_01"), "HostnameConfig: hostname (line "},
		{"a host name with a letter like s", replaced(t, cp, "auto: stable", "hostname: web-\u017f"), "HostnameConfig: hostname (line "},
		{"a host name with a letter like k", replaced(t, cp, "auto: stable", "hostname: \u212a8s-01"), "HostnameConfig: hostname (line "},
		{"a host name that is long", replaced(t, cp11, "    network: {}", "    network: {hostname: "+strings.Repeat("a.", 127)+"a}"), "machine.network.hostname (line "},
		{"a network that is text", replaced(t, cp11, "    network: {}", "    network: dhcp"), "machine.network (line "},
		{"interfaces that are no list", replaced(t, cp11, "    network: {}", "    network: {interfaces: {}}"), "machine.network.interfaces (line "},
	} {
		got, err := Parse([]byte(c.data))
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "the machine configuration") {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
		if got != nil {
			t.Errorf("%s: a configuration beside the error", c.name)
		}
	}

	// empty lines behind a certificate are nothing
	if _, err := Parse([]byte(replaced(t, cp, crt, "        crt: "+b64([]byte(ca.pem+"\n \n"))+"\n"))); err != nil {
		t.Errorf("an authority with empty lines behind it: %v", err)
	}
	// a worker whose own authority is out of date, with a new one beside it
	// (a cluster that changes its authority)
	if _, err := Parse([]byte(replaced(t, file(t, "1.14", Worker, old), "    certSANs: []\n", "    acceptedCAs: [{crt: "+old.crt+"}, {crt: "+other.crt+"}]\n"))); err != nil {
		t.Errorf("a worker with a new authority beside the old: %v", err)
	}
}
