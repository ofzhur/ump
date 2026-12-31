// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/asn1"
	"encoding/pem"
	"math/big"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

func seeds(f *testing.F) {
	ca := goodAuthority(f)
	f.Add([]byte(file(f, "1.9", Worker, ca)))
	f.Add([]byte(file(f, "1.14", ControlPlane, ca)))
	f.Add([]byte(file(f, "1.14", Worker, ca) + kubeletDocument("config: {}\n")))
	f.Add([]byte(clusterAPIFile(f, ca, "node-7")))
	f.Add([]byte(secretFile(f)))
	// small files in many ways of writing, from which a fuzzer gets further
	for _, s := range []string{
		"version: v1alpha1\nmachine:\n    a: [b, 'c', \"d\\te\"] # f\n    # g\n    h: |\n        i # j\n\n    k: >-\n        l\n        m\n# n\n",
		"# a\nversion: v1alpha1 # b\n\n# c\nmachine: # d\n  # e\n  - # f\n    g: h # i\n    # j\n  -\n    - k\n# l\n---\nkind: X # m\n",
		"{version: v1alpha1, machine: {a: 1, b: ~, ? c : d, \"e\": !!str 1}} # f\n",
		"version: \"v1alpha1\"\nmachine:\n- a: |+\n    b\n\n  c: d\n- e\n-\n...\n---\nkind: X\nname: \"\\u2028\\0\"\n",
	} {
		f.Add([]byte(s))
	}
	for _, s := range []string{"", "---\n---\n", "a: &a [*a]\n", "<<: {}\n", "? [a]\n: b\n", "version: v1alpha1\nmachine: {}\n", "%YAML 1.1\n---\na: |2\n  b\n", "\ufeffkind: HostnameConfig\n", "- {a: b, ? c}\n", "a: !!int x\n",
		"{version: v1alpha1,machine: {?}}"} {
		f.Add([]byte(s))
	}
}

// FuzzParse: whatever the file, Parse ends without a panic and says in
// its error nothing of it. One that does not come back is ended by the
// fuzzer, which gives an input ten seconds.
func FuzzParse(f *testing.F) {
	seeds(f)
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := Parse(data)
		if (c == nil) != (err != nil) {
			t.Fatalf("%v and %v", c, err)
		}
		if err != nil {
			if !strings.HasPrefix(err.Error(), "the machine configuration") {
				t.Errorf("the error %q", err)
			}
			return
		}
		if string(c.Bytes()) != string(data) || c.Info().Size != len(data) {
			t.Error("Bytes is not the file")
		}
	})
}

// FuzzEdits: a file that Parse takes is edited without a panic, and a
// file that comes out has the values that went in, but for the host name,
// the resolvers and the provider ID. A file is also written again without an edit, which
// needs no certificate authority: no fuzzer finds one.
func FuzzEdits(f *testing.F) {
	seeds(f)
	servers := []netip.Addr{netip.MustParseAddr("192.0.2.53"), netip.MustParseAddr("2001:db8::53")}
	f.Fuzz(func(t *testing.T, data []byte) {
		docs, err := read(data)
		if err != nil {
			return
		}
		docs.network()
		if c, err := Parse(data); err == nil {
			c.Network(netip.MustParseAddr("192.0.2.10"))
			named, err := c.WithHostname("web-01", false)
			if err == nil && named.Info().Hostname == "" {
				t.Error("no host name after the edit")
			}
			if err == nil {
				named.WithNameservers(servers)
			}
			// (it stands in the file then, or the file was refused for it)
			if with, err := c.WithProviderID(providerID); err == nil {
				if again, err := with.WithProviderID(providerID); err != nil || again != with {
					t.Errorf("the provider ID is not in the file after the edit: %v", err)
				}
			}
		}
		again, err := docs.encode()
		if err != nil {
			// (one that grows over the limit cannot be read again)
			if len(data) < MaxSize/16 {
				t.Errorf("%v:\n%q", err, data)
			}
			return
		}
		before, err := read(data)
		if err != nil {
			t.Fatal("the file is read once and not twice")
		}
		after, err := read(again)
		if err != nil || !sameDocuments(before.all, after.all) {
			t.Errorf("the values changed (%v)", err)
		}
	})
}

// TestHostileFiles: files of the largest size that are made to be slow
// are taken or refused. How long each took is in the test's log (-v) and
// decides nothing; work that grows with the square of the size runs into
// the time limit of go test.
func TestHostileFiles(t *testing.T) {
	ca := goodAuthority(t)
	cp := file(t, "1.14", ControlPlane, ca)
	fill := func(s string) string { return strings.Repeat(s, (MaxSize-len(cp)-64)/len(s)) }
	lines := func(make func(int) string) string {
		var b strings.Builder
		for i := 0; ; i++ {
			next := make(i)
			if b.Len()+len(next) > MaxSize-len(cp)-64 {
				return b.String()
			}
			b.WriteString(next)
		}
	}
	number := func(i int) string { return strings.Repeat("k", 1+i%7) + time.Duration(i).String() }
	for name, data := range map[string]string{
		"open lists":             "a: " + fill("["),
		"open mappings":          "a: " + fill("{a: "),
		"open mappings of keys":  fill("{"),
		"questions":              fill("? "),
		"dashes":                 fill("- "),
		"list in list":           lines(func(i int) string { return strings.Repeat(" ", i%9000) + "-\n" }),
		"open quotes":            cp + "x: \"" + fill("\\\""),
		"a long word":            cp + "---\nkind: " + fill("x") + "\n",
		"comments":               cp + fill("#\n"),
		"comments apart":         cp + fill("# x\n\n"),
		"comments further in":    cp + lines(func(i int) string { return strings.Repeat(" ", i%200) + "# x\n" }),
		"comments behind values": cp + "x:\n" + fill("- a # b\n# c\n\n"),
		"many keys":              cp + "---\nkind: X\n" + lines(func(i int) string { return number(i) + ": 1\n" }),
		"many keys in one line":  cp + "---\nkind: X\nx: {" + lines(func(i int) string { return number(i) + ": 1, " }) + "}\n",
		"many entries":           cp + "---\nkind: X\nx: [" + fill("a, ") + "]\n",
		"many empty entries":     cp + "---\nkind: X\nx:\n" + fill("-\n"),
		"many anchors":           cp + "---\nkind: X\nx: [" + lines(func(i int) string { return "&" + number(i) + " a, " }) + "]\n",
		"aliases of aliases":     "a: &a [x,x,x,x,x,x,x,x,x]\n" + lines(func(i int) string { return "b: [*a,*a,*a,*a,*a,*a,*a,*a]\n" }),
		"many documents":         cp + fill("---\n"),
		"many tags":              cp + "---\nkind: X\nx: [" + fill("!!str a, ") + "]\n",
		"many directives":        fill("%TAG ! !\n") + "---\n" + cp,
		"a folded text":          cp + "---\nkind: X\nx: >\n" + fill("  a\n\n"),
		"a literal text":         cp + "---\nkind: X\nx: |\n" + fill("  # a\n"),
		"line ends":              cp + fill("\r"),
		"spaces":                 cp + fill(" "),
	} {
		if len(data) > MaxSize {
			t.Fatalf("%s: %d bytes are not read at all", name, len(data))
		}
		start := time.Now()
		c, err := Parse([]byte(data))
		if err == nil {
			c, err = c.WithHostname("web-01", true)
		}
		if err == nil {
			if got := c.Info().Hostname; got != "web-01" {
				t.Errorf("%s: host name %q", name, got)
			}
		}
		t.Logf("%-24s %8v  %v", name, time.Since(start).Round(time.Millisecond), err)
	}
	// and twice the same file is twice the same
	a, b := mustParse(t, cp), mustParse(t, cp)
	if !reflect.DeepEqual(a.Info(), b.Info()) {
		t.Error("two readings of one file differ")
	}
}

// TestHostileKey: a key that is slow to read is refused by its size. An
// RSA key without the values that are optional (dP, dQ, qInv) has them
// computed while it is read: minutes for this one, of 70 KB, and days for
// one that fills the file. Nothing in it need be right for that.
func TestHostileKey(t *testing.T) {
	ca := goodAuthority(t)
	cp := file(t, "1.14", ControlPlane, ca)
	number := func(bits int) *big.Int {
		b := make([]byte, bits/8)
		rand.Read(b)
		b[0], b[len(b)-1] = b[0]|0x80, b[len(b)-1]|1
		return new(big.Int).SetBytes(b)
	}
	key := func(bits int) string {
		p, q := number(bits/2), number(bits/2)
		der, err := asn1.Marshal(struct {
			Version int
			N       *big.Int
			E       int
			D, P, Q *big.Int
		}{0, new(big.Int).Mul(p, q), 65537, number(bits), p, q})
		if err != nil {
			t.Fatal(err)
		}
		return b64(pem.EncodeToMemory(&pem.Block{Type: "RSA " + "PRIVATE KEY", Bytes: der}))
	}
	for bits, want := range map[int]string{
		98304: "machine.ca.key (line 9) is larger than any key of a certificate authority",
		8192:  "machine.ca.key (line 9) is not the private key of machine.ca.crt",
	} {
		data := replaced(t, cp, "        key: "+ca.key+"\n", "        key: "+key(bits)+"\n")
		if _, err := Parse([]byte(data)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a key of %d bits: %v, want %q", bits, err, want)
		}
	}
	// an authority with a right key of RSA is taken
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	mustParse(t, file(t, "1.14", ControlPlane, authorityOf(t, private.Public(), private, time.Now().Add(-time.Hour), time.Now().Add(time.Hour), true)))
}
