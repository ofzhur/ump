// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const providerID = "meshi://hetzner-robot/2345678"

// lineNumber is a line of the file that an error names.
var lineNumber = regexp.MustCompile(`((?:line|lines|and) )[0-9]+`)

// kubeletDocument is a KubeletConfig as talosctl writes it, with its
// comments; the rest of the document is put in place of the config.
func kubeletDocument(config string) string {
	return "---\napiVersion: v1alpha1\nkind: KubeletConfig\nimage: ghcr.io/siderolabs/kubelet:v1.38.0 # The image of the kubelet.\n" + config +
		"defaultRuntimeSeccompProfileEnabled: true\n\n# # The arguments of the kubelet.\n# extraArgs:\n#     key: value\n"
}

// added are the lines that b has more than a, whose own lines have to be in
// b, all of them and in their order.
func added(t *testing.T, a, b string) []string {
	t.Helper()
	var more []string
	old := strings.Split(a, "\n")
	for l := range strings.SplitSeq(b, "\n") {
		if len(old) > 0 && l == old[0] {
			old = old[1:]
		} else {
			more = append(more, l)
		}
	}
	if len(old) > 0 {
		t.Errorf("a line is gone or somewhere else: %q", old[0])
	}
	return more
}

// TestWithProviderID: the ID goes where the file of each version has its
// kubelet, every other value stays, and so do the comments and the order.
func TestWithProviderID(t *testing.T) {
	type sample struct{ name, data string }
	var files []sample
	ca := goodAuthority(t)
	for _, machineType := range []string{ControlPlane, Worker} {
		for _, version := range versions {
			files = append(files, sample{version + " " + machineType, file(t, version, machineType, ca)})
		}
		files = append(files, sample{"with a KubeletConfig, " + machineType, file(t, "1.14", machineType, ca) + kubeletDocument("config: {}\n")})
		for _, release := range []string{"1.14.9", "1.15.0"} {
			files = append(files, sample{"of " + release + ", " + machineType, generated(t, release, machineType, authorityFor(t, release))})
		}
	}
	files = append(files, sample{"Cluster API's", clusterAPIFile(t, ca, "node-7")})
	for _, f := range files {
		// after the host name, as an installation does it
		before, err := mustParse(t, f.data).WithHostname("web-01", false)
		if err != nil {
			t.Fatal(err)
		}
		// (as an edit writes the file, whatever it changes)
		plain, err := before.edit(func(*documents) {})
		if err != nil {
			t.Fatal(err)
		}
		c, err := before.WithProviderID(providerID)
		if err != nil {
			t.Errorf("%s: %v", f.name, err)
			continue
		}
		want := values(t, before.Bytes())
		if doc := kindOf(want, "KubeletConfig"); doc != nil {
			doc.at("config")["providerID"] = providerID
		} else {
			kindOf(want, "").at("machine", "kubelet", "extraConfig")["providerID"] = providerID
		}
		if got := values(t, c.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the values after the edit:\n%v\nwant\n%v", f.name, got, want)
		}
		for _, l := range added(t, strings.Replace(string(plain.Bytes()), "\nconfig: {}\n", "\nconfig:\n", 1), string(c.Bytes())) {
			// (an empty one parts it from a comment)
			if l = strings.TrimSpace(l); l != "" && l != "kubelet:" && l != "extraConfig:" && l != `providerID: "`+providerID+`"` {
				t.Errorf("%s: a new line %q", f.name, l)
			}
		}
		if i := c.Info(); i.Hostname != before.Info().Hostname || i.Size != len(c.Bytes()) {
			t.Errorf("%s: %+v", f.name, i)
		}
		// the same once more changes nothing, and another one is refused
		if again, err := c.WithProviderID(providerID); err != nil || again != c {
			t.Errorf("%s: the same ID again: %v", f.name, err)
		}
		if _, err := c.WithProviderID(providerID + "9"); err == nil || !strings.HasSuffix(err.Error(), " is another provider ID than the installation's: leave it out on one side") {
			t.Errorf("%s: another ID: %v", f.name, err)
		}
	}
}

// TestProviderIDPlaces: the forms that the releases do not write.
func TestProviderIDPlaces(t *testing.T) {
	ca := goodAuthority(t)
	v11, v14 := file(t, "1.11", Worker, ca), file(t, "1.14", Worker, ca)
	image := line(t, v11, "image: ")
	old := func(kubelet string) string {
		i, j := strings.Index(v11, "    kubelet:\n"), strings.Index(v11, "    # Provides machine specific network")
		return v11[:i] + kubelet + v11[j:]
	}
	for _, c := range []struct {
		name, data string
		inDocument bool
	}{
		{"no config", v14 + kubeletDocument(""), true},
		{"a config without a value", v14 + kubeletDocument("config:\n"), true},
		{"a config with more in it", v14 + kubeletDocument("config:\n    # how many\n    maxPods: 200 # pods\n    providerID: \"\"\n"), true},
		{"a config in one line", v14 + kubeletDocument("config: {maxPods: 200}\n"), true},
		{"an ID without a value", v14 + kubeletDocument("config:\n    providerID:\n    maxPods: 200\n"), true},
		{"arguments", v14 + kubeletDocument("config: {}\nextraArgs: {node-labels: a=b, provider-id: \"\", provider_id: }\n"), true},
		{"a machine.kubelet without a value beside it", replaced(t, v14, "    certSANs: []\n", "    kubelet:\n") + kubeletDocument("config: {}\n"), true},
		{"credentials beside it", v14 + kubeletDocument("config: {}\n") + "---\napiVersion: v1alpha1\nkind: KubeCredentialProviderConfig\n", true},
		{"no kubelet", old(""), false},
		{"a kubelet without a value", old("    kubelet:\n"), false},
		{"an empty kubelet", old("    kubelet: {}\n"), false},
		{"an extraConfig without a value", old("    kubelet:\n" + image + "        extraConfig:\n"), false},
		{"an extraConfig with more in it", old("    kubelet:\n" + image + "        extraConfig: {maxPods: 200, providerID: ''}\n"), false},
		{"a kubelet in one line", old("    kubelet: {extraArgs: {node-labels: a=b}}\n"), false},
	} {
		edited, err := mustParse(t, c.data).WithProviderID(providerID)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		want := values(t, []byte(c.data))
		if c.inDocument {
			kindOf(want, "KubeletConfig").at("config")["providerID"] = providerID
		} else {
			kindOf(want, "").at("machine", "kubelet", "extraConfig")["providerID"] = providerID
		}
		if got := values(t, edited.Bytes()); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the values after the edit:\n%v\nwant\n%v", c.name, got, want)
		}
	}

	// what YAML would read as something else, or not at all, stays a text
	for _, id := range []string{"123", "on", "null", "~", "1e3", "0x10", "0o7", "2026-12-31", "y", "<<", "a: b", "a #b", "- a", "*a", "&a", "%a", "'", `"`, `\n`, "{a}", " a ", "ü://é", strings.Repeat("a b", 170) + "ä?"} {
		for _, data := range []string{v11, v14 + kubeletDocument("config: {}\n")} {
			c, err := mustParse(t, data).WithProviderID(id)
			if err != nil {
				t.Errorf("%q: %v", id, err)
				continue
			}
			docs := values(t, c.Bytes())
			config := kindOf(docs, "").at("machine", "kubelet", "extraConfig")
			if doc := kindOf(docs, "KubeletConfig"); doc != nil {
				config = doc.at("config")
			}
			if config["providerID"] != any(id) {
				t.Errorf("%q: the file has %#v", id, config["providerID"])
			}
			if again, err := c.WithProviderID(id); err != nil || again != c {
				t.Errorf("%q: the same ID again: %v", id, err)
			}
		}
	}
}

// TestProviderIDOfTheFile: the same ID in the file is kept, wherever the
// kubelet takes it from; what is refused is named by its place, and the
// error has nothing of the file.
func TestProviderIDOfTheFile(t *testing.T) {
	ca := goodAuthority(t)
	v11, v14 := file(t, "1.11", ControlPlane, ca), file(t, "1.14", ControlPlane, ca)
	const seccomp = "        defaultRuntimeSeccompProfileEnabled: true\n"
	old := func(more string) string { return replaced(t, v11, seccomp, seccomp+more) }
	const (
		same    = " # as the installation has it\n"
		another = " is another provider ID than the installation's: leave it out on one side"
	)
	for _, c := range []struct{ name, data, refused string }{
		{"in the document", v14 + kubeletDocument("config: {providerID: 'meshi://hetzner-robot/2345678'}"+same), ""},
		{"in the older form", old("        extraConfig:\n            providerID: meshi://hetzner-robot/2345678" + same), ""},
		{"as an argument", v14 + kubeletDocument("config: {}\nextraArgs: {provider-id: meshi://hetzner-robot/2345678}"+same), ""},
		{"as an argument in a list", v14 + kubeletDocument("extraArgs: {provider_id: [meshi://hetzner-robot/2345678]}"+same), ""},
		{"as an argument in the older form", old("        extraArgs: {provider-id: meshi://hetzner-robot/2345678}" + same), ""},
		{"at both places", v14 + kubeletDocument("config: {providerID: meshi://hetzner-robot/2345678}\nextraArgs: {provider-id: meshi://hetzner-robot/2345678}"+same), ""},

		{"another in the document", v14 + kubeletDocument("config:\n    providerID: "+planted+"\n"), "KubeletConfig: config.providerID (line N)" + another},
		{"another in the older form", old("        extraConfig:\n            providerID: " + planted + "\n"), "machine.kubelet.extraConfig.providerID (line N)" + another},
		{"another argument", v14 + kubeletDocument("extraArgs:\n    provider-id: "+planted+"\n"), "KubeletConfig: extraArgs.provider-id (line N)" + another},
		{"another argument beside the same", v14 + kubeletDocument("config: {providerID: meshi://hetzner-robot/2345678}\nextraArgs:\n    provider_id: "+planted+"\n"), "KubeletConfig: extraArgs.provider-id (line N)" + another},
		{"another argument in the older form", old("        extraArgs:\n            provider-id: [meshi://hetzner-robot/2345678, " + planted + "]\n"), "machine.kubelet.extraArgs.provider-id (line N)" + another},
		{"an argument that takes the ID away", v14 + kubeletDocument("extraArgs: {provider-id: ['']}\n"), "KubeletConfig: extraArgs.provider-id (line N)" + another},
		{"in capitals", v14 + kubeletDocument("config: {providerID: MESHI://hetzner-robot/2345678}\n"), "KubeletConfig: config.providerID (line N)" + another},

		{"an ID that is a mapping", v14 + kubeletDocument("config: {providerID: {"+planted+": 1}}\n"), "KubeletConfig: config.providerID (line N) is not text"},
		{"an ID that is a number", old("        extraConfig: {providerID: 2345678}\n"), "machine.kubelet.extraConfig.providerID (line N) is not text: put it in quotes"},
		{"an argument that is a mapping", v14 + kubeletDocument("extraArgs: {provider-id: {"+planted+": 1}}\n"), "KubeletConfig: extraArgs.provider-id (line N) is not text"},
		{"a config that is text", v14 + kubeletDocument("config: "+planted+"\n"), "KubeletConfig: config (line N) is not a mapping"},
		{"arguments that are a list", v14 + kubeletDocument("extraArgs: ["+planted+"]\n"), "KubeletConfig: extraArgs (line N) is not a mapping"},
		{"an extraConfig that is a list", old("        extraConfig: [" + planted + "]\n"), "machine.kubelet.extraConfig (line N) is not a mapping"},
		{"a kubelet that is text", replaced(t, v14, "    certSANs: []\n", "    kubelet: "+planted+"\n"), "machine.kubelet (line N) is not a mapping"},

		{"both forms", replaced(t, v14, "    certSANs: []\n", "    kubelet: {extraConfig: {providerID: "+planted+"}}\n") + kubeletDocument("config: {}\n"),
			"the machine configuration configures the kubelet twice: in KubeletConfig (line N) and in machine.kubelet (line N); Talos takes one of them"},
		{"both forms, and one is empty", replaced(t, v14, "    certSANs: []\n", "    kubelet: {}\n") + kubeletDocument("config: {}\n"),
			"the machine configuration configures the kubelet twice: in KubeletConfig (line N) and in machine.kubelet (line N); Talos takes one of them"},
		{"the document twice", v14 + kubeletDocument("config: {}\n") + "---\nkind: KubeletConfig\nname: " + planted + "\n",
			"the machine configuration has KubeletConfig twice (lines N and N)"},
		{"credentials alone", v14 + "---\napiVersion: v1alpha1\nkind: KubeCredentialProviderConfig\n",
			"the machine configuration has a KubeCredentialProviderConfig (line N) and no KubeletConfig: add one. The provider ID has no other place, since Talos takes no machine.kubelet beside the first"},
	} {
		before := mustParse(t, c.data)
		got, err := before.WithProviderID(providerID)
		if c.refused == "" {
			if err != nil || got != before || string(got.Bytes()) != c.data {
				t.Errorf("%s: %v, or the file changed", c.name, err)
			}
			continue
		}
		want := c.refused
		if !strings.HasPrefix(want, "the machine configuration") {
			want = "the machine configuration: " + want
		}
		if err == nil || got != nil || lineNumber.ReplaceAllString(err.Error(), "${1}N") != want {
			t.Errorf("%s: %v, want %q", c.name, err, want)
			continue
		}
		for e := err; e != nil; e = errors.Unwrap(e) {
			for _, s := range append(everyForm(e), e.Error()) {
				if holds(s) || strings.Contains(s, "2345678") {
					t.Errorf("%s: the error holds a value: %s", c.name, s)
					break
				}
			}
		}
	}
}

// TestCheckProviderID: what no node gets, and that an error does not
// repeat it.
func TestCheckProviderID(t *testing.T) {
	c := mustParse(t, file(t, "1.14", Worker, goodAuthority(t)))
	for id, want := range map[string]string{
		"":                             "is empty",
		" \t\n":                        "is empty",
		"\u00a0":                       "is empty",
		planted + "\n":                 "has a character that cannot be printed",
		planted + "\x00":               "has a character that cannot be printed",
		planted + "\x7f":               "has a character that cannot be printed",
		planted + "\u0085a":            "has a character that cannot be printed",
		planted + "\u2028a":            "has a character that cannot be printed",
		planted + "\u200b":             "has a character that cannot be printed",
		planted + "\xff":               "has a character that cannot be printed",
		planted + "\t1":                "has a character that cannot be printed",
		strings.Repeat("a", 513):       "has 513 characters, more than 512",
		strings.Repeat("ä", 513):       "has 513 characters, more than 512",
		strings.Repeat("a", 512):       "",
		strings.Repeat("ä", 512):       "",
		"a":                            "",
		"meshi://hetzner-cloud/1":      "",
		"aws:///eu-central-1a/i-00001": "",
	} {
		err := CheckProviderID(id)
		if (err == nil) != (want == "") || err != nil && (err.Error() != "the provider ID "+want || holds(err.Error())) {
			t.Errorf("%.20q: %v, want %q", id, err, want)
		}
		if _, edit := c.WithProviderID(id); (edit == nil) != (err == nil) || err != nil && edit.Error() != err.Error() {
			t.Errorf("%.20q: the edit says %v, and the check %v", id, edit, err)
		}
	}
}
