// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ofzhur/ump/internal/provider"
)

// at gives the mapping at a path of a document, made where it is missing
// or holds nothing, so that a test can write down what an edit changes.
func (d document) at(path ...string) document {
	for _, key := range path {
		next, _ := d[key].(map[string]any)
		if next == nil {
			next = map[string]any{}
			d[key] = next
		}
		d = next
	}
	return d
}

type document map[string]any

// kindOf is the first document of a kind; "" is the main one.
func kindOf(docs []map[string]any, kind string) document {
	for _, d := range docs {
		if k, _ := d["kind"].(string); k == kind {
			return d
		}
	}
	return nil
}

// TestWithHostname: the name goes where the file has its host name, and
// every other value of it stays.
func TestWithHostname(t *testing.T) {
	ca := goodAuthority(t)
	for _, version := range versions {
		for _, machineType := range []string{ControlPlane, Worker} {
			before := file(t, version, machineType, ca)
			for _, own := range []bool{false, true} {
				c, err := mustParse(t, before).WithHostname("web-01.example.net", own)
				if err != nil {
					t.Errorf("%s %s: %v", version, machineType, err)
					continue
				}
				want := values(t, []byte(before))
				if doc := kindOf(want, "HostnameConfig"); doc != nil {
					delete(doc, "auto")
					doc["hostname"] = "web-01.example.net"
				} else {
					kindOf(want, "").at("machine", "network")["hostname"] = "web-01.example.net"
				}
				if got := values(t, c.Bytes()); !reflect.DeepEqual(got, want) {
					t.Errorf("%s %s: the values after the edit:\n%v\nwant\n%v", version, machineType, got, want)
				}
				if i := c.Info(); i.Hostname != "web-01.example.net" || i.MachineType != machineType || i.Size != len(c.Bytes()) {
					t.Errorf("%s %s: %+v", version, machineType, i)
				}
				if !strings.Contains(string(c.Bytes()), "# ") {
					t.Errorf("%s %s: the comments are gone", version, machineType)
				}
			}
		}
	}
}

// TestHostnamePlaces: each row of the table where the name goes, with the
// files that the releases do not write.
func TestHostnamePlaces(t *testing.T) {
	ca := goodAuthority(t)
	v11, v14 := file(t, "1.11", Worker, ca), file(t, "1.14", Worker, ca)
	const inMain, inDocument = "main", "HostnameConfig"
	hostnameDoc := line(t, v14, "kind: HostnameConfig") + line(t, v14, "auto: stable")
	for _, c := range []struct{ name, data, place string }{
		{"a HostnameConfig with a remark alone", replaced(t, v14, line(t, v14, "auto: stable"), ""), inDocument},
		{"a HostnameConfig that is off", replaced(t, v14, "auto: stable", "auto: off"), inDocument},
		{"stableHostname false", replaced(t, v11, "stableHostname: true", "stableHostname: false"), inMain},
		{"an empty hostname", replaced(t, v14, "---\napiVersion: v1alpha1\n"+hostnameDoc, "") + "", ""},
		{"a network without a value", replaced(t, v11, "    network: {}\n", "    network:\n"), inMain},
		{"no network", replaced(t, v11, "    network: {}\n", ""), inMain},
		{"a network with more in it", replaced(t, v11, "    network: {}\n", "    network:\n        hostname: \"\"\n        nameservers: [192.0.2.53]\n"), inMain},
		{"a network in one line", replaced(t, v11, "    network: {}\n", "    network: {hostname: '', kubespan: {enabled: true}}\n"), inMain},
		{"neither", replaced(t, v11, line(t, v11, "stableHostname:"), ""), inDocument},
		{"neither, and resolvers", replaced(t, replaced(t, v11, line(t, v11, "stableHostname:"), ""), "    network: {}\n", "    network: {nameservers: [192.0.2.53]}\n"), inDocument},
	} {
		if c.place == "" {
			c.place = inDocument // a file of 1.14 without its HostnameConfig
		}
		edited, err := mustParse(t, c.data).WithHostname("web-01", true)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		want := values(t, []byte(c.data))
		doc := kindOf(want, "HostnameConfig")
		switch {
		case c.place == inMain:
			kindOf(want, "").at("machine", "network")["hostname"] = "web-01"
		case doc != nil:
			if doc["auto"] != "off" {
				delete(doc, "auto")
			}
			doc["hostname"] = "web-01"
		default:
			want = append(want, map[string]any{"apiVersion": "v1alpha1", "kind": "HostnameConfig", "hostname": "web-01"})
		}
		if got := values(t, edited.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the values after the edit:\n%v\nwant\n%v", c.name, got, want)
		}
	}

	// a name that YAML reads as something else stays a name
	for _, name := range []string{"123", "on", "null", "true", "1e3", "0x10", "2026-12-17", "y", "web-01"} {
		for _, data := range []string{v11, v14} {
			c, err := mustParse(t, data).WithHostname(name, true)
			if err != nil || c.Info().Hostname != name {
				t.Errorf("%s: %v, %v", name, c, err)
				continue
			}
			got := values(t, c.Bytes())
			if doc := kindOf(got, "HostnameConfig"); doc != nil && doc["hostname"] != any(name) || doc == nil && kindOf(got, "").at("machine", "network")["hostname"] != any(name) {
				t.Errorf("%s: it is no text in the file", name)
			}
		}
	}
	// the rule is the one of ump's other names
	long := strings.Repeat("a", 63)
	for _, name := range []string{"", "Web-01", "web_01", "web-01\nadmin: true", "web-01.", "-web", "web-", "a..b", "web 01", "ü", "web-\u017f", "\u017f", "web-\u212a", long + "a", strings.Repeat("a.", 126) + "ab", "a", long, strings.Repeat("a.", 126) + "a", "web-01.example.net"} {
		_, err := mustParse(t, v14).WithHostname(name, true)
		if (err == nil) != (provider.CheckHostname(name) == nil) {
			t.Errorf("the name %q: %v; ump's rule: %v", name, err, provider.CheckHostname(name))
		}
	}
}

// TestHostnameOfTheFile: the name a file gives is the installation's;
// only another one that the caller gave itself is refused.
func TestHostnameOfTheFile(t *testing.T) {
	ca := goodAuthority(t)
	for what, data := range map[string]string{
		"Cluster API":       clusterAPIFile(t, ca, "node-7"),
		"1.11":              replaced(t, file(t, "1.11", ControlPlane, ca), "    network: {}", "    network: {hostname: node-7}"),
		"1.12":              replaced(t, file(t, "1.12", Worker, ca), "auto: stable", "hostname: node-7"),
		"1.14":              replaced(t, file(t, "1.14", ControlPlane, ca), "auto: stable", "hostname: node-7"),
		"1.14, the old way": replaced(t, file(t, "1.14", ControlPlane, ca), "    certSANs: []\n", "    network: {hostname: node-7}\n"),
	} {
		if what == "1.14, the old way" {
			data = replaced(t, data, "auto: stable", "auto: off")
		}
		c := mustParse(t, data)
		for _, own := range []bool{false, true} {
			for _, name := range []string{"web-01", "node-7"} {
				got, err := c.WithHostname(name, own)
				if own && name == "web-01" {
					if err == nil || !strings.Contains(err.Error(), "names the host itself, and not web-01: leave the name out on one side") || !strings.Contains(err.Error(), "(line ") || strings.Contains(err.Error(), "node-7") {
						t.Errorf("%s, --hostname %s: %v", what, name, err)
					}
					continue
				}
				if err != nil || got.Info().Hostname != "node-7" || string(got.Bytes()) != data {
					t.Errorf("%s, %s (own %v): %+v, %v", what, name, own, got, err)
				}
			}
		}
	}
	c := mustParse(t, clusterAPIFile(t, ca, "Node-7"))
	if got, err := c.WithHostname("node-7", true); err != nil || got.Info().Hostname != "Node-7" {
		t.Errorf("the same name in other letters: %v", err)
	}
}

// TestWithNameservers: the resolvers go where the file has them, a file
// that has its own keeps them, and every other value stays.
func TestWithNameservers(t *testing.T) {
	ca := goodAuthority(t)
	servers := []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53"), netip.MustParseAddr("::ffff:198.51.100.53")}
	plain := []any{"192.0.2.53", "2001:db8::53", "198.51.100.53"}
	entries := []any{map[string]any{"address": "192.0.2.53"}, map[string]any{"address": "2001:db8::53"}, map[string]any{"address": "198.51.100.53"}}
	for _, version := range versions {
		for _, machineType := range []string{ControlPlane, Worker} {
			before := file(t, version, machineType, ca)
			named, err := mustParse(t, before).WithHostname("web-01", false)
			if err != nil {
				t.Fatal(err)
			}
			// after the host name, as an installation does it
			c, err := named.WithNameservers(servers)
			if err != nil {
				t.Errorf("%s %s: %v", version, machineType, err)
				continue
			}
			want := values(t, named.Bytes())
			switch version {
			case "1.14":
				kindOf(want, "ResolverConfig")["nameservers"] = entries
			case "1.12", "1.13":
				want = append(want, map[string]any{"apiVersion": "v1alpha1", "kind": "ResolverConfig", "nameservers": entries})
			default:
				kindOf(want, "").at("machine", "network")["nameservers"] = plain
			}
			if got := values(t, c.Bytes()); !reflect.DeepEqual(got, want) {
				t.Errorf("%s %s: the values after the edit:\n%v\nwant\n%v", version, machineType, got, want)
			}
			again, err := c.WithNameservers([]netip.Addr{netip.MustParseAddr("203.0.113.53")})
			if err != nil || string(again.Bytes()) != string(c.Bytes()) {
				t.Errorf("%s %s: resolvers that are there were changed (%v)", version, machineType, err)
			}
			if same, err := c.WithNameservers(nil); err != nil || string(same.Bytes()) != string(c.Bytes()) {
				t.Errorf("%s %s: no resolvers: %v", version, machineType, err)
			}
		}
	}

	v12 := file(t, "1.12", Worker, ca)
	for _, c := range []struct{ name, data, place string }{
		// Talos refuses a ResolverConfig beside these
		{"search domains in the main document", replaced(t, v12, "    network: {}\n", "    network: {searchDomains: [example.net]}\n"), "main"},
		{"disableSearchDomain", replaced(t, v12, "    network: {}\n", "    network: {disableSearchDomain: true}\n"), "main"},
		{"an empty list", replaced(t, v12, "    network: {}\n", "    network: {nameservers: []}\n"), "main"},
		{"an empty ResolverConfig", v12 + "---\napiVersion: v1alpha1\nkind: ResolverConfig\nnameservers: []\n", "ResolverConfig"},
	} {
		edited, err := mustParse(t, c.data).WithNameservers(servers[:1])
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		want := values(t, []byte(c.data))
		if c.place == "main" {
			kindOf(want, "").at("machine", "network")["nameservers"] = plain[:1]
		} else {
			kindOf(want, "ResolverConfig")["nameservers"] = entries[:1]
		}
		if got := values(t, edited.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the values after the edit:\n%v\nwant\n%v", c.name, got, want)
		}
	}
	c := mustParse(t, v12)
	for _, bad := range []netip.Addr{{}, netip.MustParseAddr("fe80::1%eth0")} {
		if _, err := c.WithNameservers(append(slices.Clone(servers), bad)); err == nil {
			t.Errorf("the resolver %v is taken", bad)
		}
	}
}

// TestEditsKeepHardValues: values that an edit could spoil, because the
// way they are written decides what they are.
func TestEditsKeepHardValues(t *testing.T) {
	ca := goodAuthority(t)
	hard := `    sysctls:
        a: "0123"
        b: 0123
        c: "on"
        d: on
        e: '#no comment'
        f: "line one\nline two\ttab \u0000   \U0001F600"
        g: 1_000
        h: 0x1F
        i: 1.10
        j: "1.10"
        k: ~
        l: "~"
        m: 2026-12-17
        n: ""
        o:
        p: "  spaces  "
        q: !!str 12
        r: !!binary aGVsbG8=
        "key: with colon": 1
        ? "a long key"
        : 2
    files:
        # a remark above
        - content: |
            [plugins]
              # not a remark
              x = "1"

          path: /etc/x # a remark behind
          # a remark below
        - content: |+
            keeps its empty lines


          path: /etc/y
        - content: >-
            folded text
            on two lines

            and a third
          path: /etc/z
        - content: "folded in quotes
            on two lines"
        - {path: /etc/q, content: 'it''s'} # in one line
        -
            path: /etc/r
    nodeLabels: {} # empty
`
	for _, version := range []string{"1.11", "1.14"} {
		before := replaced(t, file(t, version, ControlPlane, ca), "    certSANs: []\n", "    certSANs: []\n"+hard)
		c, err := mustParse(t, before).WithHostname("web-01", true)
		if err != nil {
			t.Fatalf("%s: %v", version, err)
		}
		if c, err = c.WithNameservers([]netip.Addr{netip.MustParseAddr("192.0.2.53")}); err != nil {
			t.Fatalf("%s: %v", version, err)
		}
		want, got := values(t, []byte(before)), values(t, c.Bytes())
		for _, key := range []string{"sysctls", "files", "nodeLabels"} {
			w, g := kindOf(want, "").at("machine")[key], kindOf(got, "").at("machine")[key]
			if w == nil || !reflect.DeepEqual(g, w) {
				t.Errorf("%s: %s after the edits:\n%#v\nwant\n%#v", version, key, g, w)
			}
		}
	}
	// Windows line ends
	crlf := strings.ReplaceAll(file(t, "1.14", Worker, ca), "\n", "\r\n")
	c, err := mustParse(t, crlf).WithHostname("web-01", true)
	if err != nil {
		t.Fatal(err)
	}
	want := values(t, []byte(crlf))
	delete(kindOf(want, "HostnameConfig"), "auto")
	kindOf(want, "HostnameConfig")["hostname"] = "web-01"
	if got := values(t, c.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("Windows line ends: %v\nwant %v", got, want)
	}
}

// TestEncodeComparesValues: what is written is compared with what was
// meant. A file that the YAML library does not write as it was is written
// in a plainer form, and one that cannot be written is not handed on.
func TestEncodeComparesValues(t *testing.T) {
	ca := goodAuthority(t)
	data := replaced(t, file(t, "1.14", Worker, ca), "    certSANs: []\n", "    certSANs: [a, 12, \"12\", on, ~] # a remark\n    files:\n        - content: |+\n\n\n          path: /etc/empty\n")
	docs, err := read([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if first, err := write(docs.all); err != nil {
		t.Fatal(err)
	} else if again, err := read(first); err == nil && sameDocuments(docs.all, again.all) {
		t.Error("the library keeps a block of empty lines now: this test needs another value it loses")
	}
	got, err := docs.encode()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(values(t, got), values(t, []byte(data))) {
		t.Errorf("the values changed:\n%s", got)
	}
	docs.main.Content[1].Value = "\xff"
	if got, err := docs.encode(); got != nil || err == nil || !strings.Contains(err.Error(), "ump cannot write it again with every value as it was") {
		t.Errorf("a value that cannot be written: %v", err)
	}
}
