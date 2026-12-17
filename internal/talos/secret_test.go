// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// planted is a secret that must come out nowhere. It is also a word that
// YAML takes as a key, a kind, a tag or an anchor.
const planted = "Planted0Secret0"

// holds reports whether a text has the secret, as it is or as base64 of a
// part of it.
func holds(s string) bool {
	return strings.Contains(s, planted) || strings.Contains(strings.ToLower(s), strings.ToLower(planted)) || strings.Contains(s, b64([]byte(planted))[:20])
}

// everyForm is a value as each way of printing or keeping it gives it:
// alone, behind a pointer and inside of other values.
func everyForm(v any) []string {
	var all []string
	type inside struct {
		Exported any
		hidden   any
		List     []any
		Map      map[string]any
	}
	in := inside{Exported: v, hidden: v, List: []any{v}, Map: map[string]any{"k": v}}
	for _, x := range []any{v, &v, in, &in, []any{v}, map[string]any{"k": v}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T", "% x", "%40.5v", "%!"} {
			all = append(all, fmt.Sprintf(verb, x))
		}
		all = append(all, fmt.Sprint(x), fmt.Sprintln(x))
		if data, err := json.Marshal(x); err == nil {
			all = append(all, string(data))
		}
		if data, err := yaml.Marshal(x); err == nil {
			all = append(all, string(data))
		}
		var log bytes.Buffer
		slog.New(slog.NewTextHandler(&log, nil)).Info("x", "v", x)
		slog.New(slog.NewJSONHandler(&log, nil)).Info("x", "v", x)
		all = append(all, log.String())
	}
	return all
}

// TestSecretInNoError: a file that is refused has the secret at one
// place, and the error has it in no form, down to the first error.
func TestSecretInNoError(t *testing.T) {
	ca := goodAuthority(t)
	cp, cp11 := file(t, "1.14", ControlPlane, ca), file(t, "1.11", ControlPlane, ca)
	crt, key, tokenLine := "        crt: "+ca.crt+"\n", "        key: "+ca.key+"\n", line(t, cp, "token:")
	inPEM := func(kind string) string {
		return b64(pem.EncodeToMemory(&pem.Block{Type: kind, Headers: map[string]string{"Note": planted}, Bytes: []byte(planted)}))
	}
	for name, data := range map[string]string{
		"a token that is not closed":     replaced(t, cp, tokenLine, "    token: \""+planted+"\n"),
		"a token without a colon":        replaced(t, cp, tokenLine, "    token "+planted+"\n"),
		"a token that is a mapping":      replaced(t, cp, tokenLine, "    token: {"+planted+": "+planted+"}\n"),
		"a token that is a list":         replaced(t, cp, tokenLine, "    token: ["+planted+"]\n"),
		"a token twice":                  replaced(t, cp, tokenLine, "    token: "+planted+"\n    token: "+planted+"\n"),
		"a token that is an alias":       replaced(t, cp, tokenLine, "    token: *"+planted+"\n"),
		"a token with an anchor":         replaced(t, cp, tokenLine, "    token: &"+planted+" "+planted+"\n"),
		"a token with a tag":             replaced(t, cp, tokenLine, "    token: !"+planted+"!x "+planted+"\n"),
		"a token with a bad escape":      replaced(t, cp, tokenLine, "    token: \""+planted+"\\z\"\n"),
		"a token after a %":              replaced(t, cp, tokenLine, "    token: %"+planted+"\n"),
		"an unknown key and no token":    replaced(t, cp, tokenLine, "    "+planted+": "+planted+"\n"),
		"an unknown key twice":           replaced(t, cp, "    certSANs: []\n", "    "+planted+": 1\n    "+planted+": "+planted+"\n"),
		"a merge key":                    replaced(t, cp, "    certSANs: []\n", "    <<: {"+planted+": "+planted+"}\n"),
		"a type":                         replaced(t, cp, "type: controlplane #", "type: "+planted+" #"),
		"a version":                      replaced(t, cp, "version: v1alpha1 #", "version: "+planted+" #"),
		"persist":                        replaced(t, cp, "persist: true", "persist: "+planted),
		"a certificate":                  replaced(t, cp, crt, "        crt: "+planted+"-\n"),
		"a certificate in base64":        replaced(t, cp, crt, "        crt: "+b64([]byte(planted))+"\n"),
		"a certificate in PEM":           replaced(t, cp, crt, "        crt: "+inPEM("CERTIFICATE")+"\n"),
		"a certificate of another kind":  replaced(t, cp, crt, "        crt: "+inPEM(planted)+"\n"),
		"a key":                          replaced(t, cp, key, "        key: "+planted+"-\n"),
		"a key in base64":                replaced(t, cp, key, "        key: "+b64([]byte(planted))+"\n"),
		"a key in PEM":                   replaced(t, cp, key, "        key: "+inPEM("PRIVATE"+" KEY")+"\n"),
		"a key that is a list":           replaced(t, cp, key, "        key: ["+planted+"]\n"),
		"an accepted authority":          replaced(t, cp, "    certSANs: []\n", "    acceptedCAs: [{crt: "+planted+"}]\n"),
		"accepted authorities":           replaced(t, cp, "    certSANs: []\n", "    acceptedCAs: "+planted+"\n"),
		"a passphrase of STATE":          cp + "---\nkind: VolumeConfig\nname: STATE\nencryption: {provider: luks2, keys: [{static: {passphrase: " + planted + "}}]}\n",
		"a passphrase in an older file":  replaced(t, cp11, "    registries: {}\n", "    systemDiskEncryption: {state: {keys: [{static: {passphrase: "+planted+"}}]}}\n"),
		"an encryption that is text":     cp + "---\nkind: VolumeConfig\nname: " + planted + "\nencryption: " + planted + "\n",
		"a host name":                    replaced(t, cp, "auto: stable", "hostname: "+planted+"_"),
		"a host name that is a list":     replaced(t, cp, "auto: stable", "hostname: ["+planted+"]"),
		"two host names":                 replaced(t, cp11, "    network: {}", "    network: {hostname: "+planted+"}") + "---\nkind: HostnameConfig\nhostname: " + planted + "\n",
		"a cluster name that is a list":  replaced(t, cp, "clusterName: example", "clusterName: ["+planted+"]"),
		"a kind twice":                   cp + "---\nkind: " + planted + "\nname: " + planted + "\n---\nkind: " + planted + "\nname: " + planted + "\n",
		"a kind that is a mapping":       cp + "---\nkind: {" + planted + ": " + planted + "}\n",
		"a document that is text":        cp + "---\n" + planted + "\n",
		"a document that is a list":      cp + "---\n- " + planted + "\n",
		"a document without a kind":      cp + "---\n" + planted + ": " + planted + "\n",
		"a directive":                    "%" + planted + " 1\n---\n" + cp,
		"a tag's handle":                 "%TAG ! " + planted + "\n---\n" + cp + "---\n" + planted + "\n",
		"an address that is a mapping":   cp + "---\nkind: LinkConfig\nname: {" + planted + ": 1}\n",
		"interfaces":                     replaced(t, cp11, "    network: {}", "    network: {interfaces: "+planted+"}"),
		"a switch of an interface":       replaced(t, cp11, "    network: {}", "    network: {interfaces: [{dhcp: "+planted+"}]}"),
		"a nesting too deep":             replaced(t, cp, "certSANs: []", "certSANs: "+strings.Repeat("["+planted+", ", 70)+strings.Repeat("]", 70)),
		"a file that is not text":        cp + planted + ": \xff\n",
		"a file that is too large":       cp + "#" + strings.Repeat(planted, MaxSize/len(planted)+1) + "\n",
		"a private key and nothing else": planted,
	} {
		c, err := Parse([]byte(data))
		if err == nil || c != nil {
			t.Errorf("%s: taken", name)
			continue
		}
		for e := err; e != nil; e = errors.Unwrap(e) {
			for _, s := range append(everyForm(e), e.Error()) {
				if holds(s) {
					t.Errorf("%s: the error holds the secret: %s", name, s)
					break
				}
			}
		}
	}
}

// secretFile is a file that is taken, with the secret at every place that
// may hold one.
func secretFile(t testing.TB) string {
	ca := goodAuthority(t)
	s := file(t, "1.14", ControlPlane, ca)
	s = replaced(t, s, line(t, s, "token:"), "    token: "+planted+" # "+planted+"\n    "+planted+": "+planted+"\n")
	s = replaced(t, s, "clusterSecret: ", "clusterSecret: "+planted)
	s = replaced(t, s, "endpoint: https://192.0.2.10:6443", "endpoint: https://"+planted+":"+planted+"@192.0.2.10:6443/"+planted+"?token="+planted)
	s = replaced(t, s, "name: EPHEMERAL\n", "name: EPHEMERAL\nencryption: {provider: luks2, keys: [{slot: 0, static: {passphrase: "+planted+"}}]}\n")
	return s + "---\nkind: WireguardConfig\nname: wg0\nprivateKey: " + planted + "\npeers: [{publicKey: x, presharedKey: " + planted + "}]\n" +
		"---\nkind: " + planted + "\nname: " + planted + "\n"
}

// TestSecretInNoPrint: a configuration that was taken gives its size in
// every way of printing it, and Info, the answers and the edits' errors
// have nothing of its secrets either.
func TestSecretInNoPrint(t *testing.T) {
	data := secretFile(t)
	c := mustParse(t, data)
	named, err := c.WithHostname("web-01", true)
	if err != nil {
		t.Fatal(err)
	}
	_, refused := named.WithHostname("web-02", true)
	if refused == nil {
		t.Fatal("another host name is taken")
	}
	if !holds(string(named.Bytes())) {
		t.Fatal("the edit lost the secret")
	}
	_, badName := c.WithHostname("web_01", true)
	_, badResolver := c.WithNameservers([]netip.Addr{{}})
	for what, v := range map[string]any{
		"the configuration": c, "its value": *c, "the edited one": named, "Info": c.Info(), "the network": c.Network(netip.MustParseAddr("192.0.2.10")),
		"the refused name": refused, "the bad name": badName, "the bad resolver": badResolver,
	} {
		for _, s := range everyForm(v) {
			if holds(s) {
				t.Errorf("%s holds the secret: %s", what, s)
				break
			}
		}
	}
	want := fmt.Sprintf("(machine configuration, %d KB)", (len(data)+500)/1000)
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%x", "%d"} {
		if got := fmt.Sprintf(format, c); got != want {
			t.Errorf("%s: %s, want %s", format, got, want)
		}
	}
	if got, err := json.Marshal(map[string]any{"c": c, "v": *c}); err != nil || string(got) != `{"c":"`+want+`","v":"`+want+`"}` {
		t.Errorf("JSON: %s, %v", got, err)
	}
	if got := (MachineConfig{}).String(); got != "(machine configuration, 0 bytes)" {
		t.Errorf("an empty one: %s", got)
	}
	if got := (MachineConfig{c: &content{data: make([]byte, 11_400)}}).String(); got != "(machine configuration, 11 KB)" {
		t.Errorf("11 KB: %s", got)
	}
}

// TestSecretInNoPanic: what a program that stops writes of the
// configuration it was holding. The test runs itself for it.
func TestSecretInNoPanic(t *testing.T) {
	const mode = "UMP_TEST_PANIC_WITH"
	if how := os.Getenv(mode); how != "" {
		c := mustParse(t, secretFile(t))
		switch how {
		case "value":
			panic(*c)
		case "pointer":
			panic(c)
		default:
			panic(fmt.Errorf("with %v: %w", c, errors.New(c.String())))
		}
	}
	for _, how := range []string{"value", "pointer", "error"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestSecretInNoPanic$")
		cmd.Env = append(os.Environ(), mode+"="+how, "GOTRACEBACK=all")
		out, err := cmd.CombinedOutput()
		if err == nil || !bytes.Contains(out, []byte("panic: ")) || !bytes.Contains(out, []byte("(machine configuration, ")) {
			t.Errorf("%s: no panic (%v):\n%s", how, err, out)
		}
		if holds(string(out)) {
			t.Errorf("%s: the panic holds the secret:\n%s", how, out)
		}
	}
}

// bytesCallers are the functions outside of this package that read the
// text of a machine configuration, as "package.function" without the
// module's name. There is to be one: the function that builds the
// installer's input. Nothing does yet.
var bytesCallers = []string{}

const (
	module      = "github.com/ofzhur/ump/"
	bytesMethod = "(*" + module + "internal/talos.MachineConfig).Bytes"
)

// TestBytesCallers: no other function of the module calls Bytes of a
// machine configuration, wherever it has it from: it may be a field of
// another package's struct, in a file that does not import this one. So
// the packages are read with their types. The go command gives their
// files, and what the compiler wrote of the packages they import.
func TestBytesCallers(t *testing.T) {
	root := filepath.Join("..", "..")
	// go test keeps the result of a test until something changes that the
	// test itself read. What the go command reads for it does not count, so
	// a new file would not: the directories are read here for that alone
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	// (no version: git may refuse a checkout that belongs to another user)
	list := exec.Command("go", "list", "-buildvcs=false", "-export", "-deps", "-json=ImportPath,Dir,GoFiles,Export", "./...")
	list.Dir = root
	var problem bytes.Buffer
	list.Stderr = &problem
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, &problem)
	}
	type listed struct {
		ImportPath, Dir, Export string
		GoFiles                 []string
	}
	var own []listed
	compiled := map[string]string{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listed
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		compiled[p.ImportPath] = p.Export
		if strings.HasPrefix(p.ImportPath, module) && p.ImportPath != module+"internal/talos" {
			own = append(own, p)
		}
	}
	files := token.NewFileSet()
	checked := importerOf{map[string]*types.Package{}, importer.ForCompiler(files, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(compiled[path])
	})}

	var found []string
	for _, p := range own {
		var sources []any
		for _, name := range p.GoFiles {
			sources = append(sources, filepath.Join(p.Dir, name))
		}
		_, callers := callersOfBytes(t, files, checked, p.ImportPath, sources...)
		found = append(found, callers...)
	}
	if len(own) < 10 || !slices.ContainsFunc(own, func(p listed) bool { return p.ImportPath == module+"internal/cli" }) {
		t.Errorf("only %d packages were looked at", len(own))
	}
	if !slices.Equal(found, bytesCallers) {
		t.Errorf("functions that call Bytes beside internal/talos: %q, want %q.\nBytes gives every key of a cluster: only the function that builds the installer's input may call it", found, bytesCallers)
	}

	// the search itself: with the import and without it, and the Bytes of
	// something else
	install, got := callersOfBytes(t, files, checked, module+"x/install", []byte(`package install
import "github.com/ofzhur/ump/internal/talos"
type Installation struct { MachineConfig *talos.MachineConfig }
type embedded struct { *talos.MachineConfig }
func a(c *talos.MachineConfig) { c.Bytes() }
func b(c *talos.MachineConfig) any { f := c.Bytes; return f }
func c(c *talos.MachineConfig) { c.Info() }
func d(c embedded) { c.Bytes() }
var e = (*talos.MachineConfig).Bytes
`))
	if want := []string{"x/install.a", "x/install.b", "x/install.d", "x/install.(a variable)"}; !slices.Equal(got, want) {
		t.Errorf("the search finds %q, want %q", got, want)
	}
	checked.own[install.Path()] = install
	_, got = callersOfBytes(t, files, checked, module+"x/cli", []byte(`package cli
import (
	"bytes"
	"log"
	"github.com/ofzhur/ump/x/install"
)
func record(in *install.Installation) { log.Printf("%s", in.MachineConfig.Bytes()) }
func other(b *bytes.Buffer) { log.Printf("%s", b.Bytes()) }
`))
	if want := []string{"x/cli.record"}; !slices.Equal(got, want) {
		t.Errorf("the search finds %q, want %q", got, want)
	}
}

// importerOf gives the packages that a test made, and the compiled ones.
type importerOf struct {
	own      map[string]*types.Package
	compiled types.Importer
}

func (i importerOf) Import(path string) (*types.Package, error) {
	if p := i.own[path]; p != nil {
		return p, nil
	}
	return i.compiled.Import(path)
}

// callersOfBytes are the functions of a package that name the method
// Bytes of a machine configuration. A source is a file's name or its
// text.
func callersOfBytes(t *testing.T, files *token.FileSet, packages types.Importer, path string, sources ...any) (*types.Package, []string) {
	t.Helper()
	var parsed []*ast.File
	for n, source := range sources {
		name, isName := source.(string)
		if !isName {
			name = fmt.Sprintf("%s/%d.go", path, n)
		} else {
			source = nil
		}
		f, err := parser.ParseFile(files, name, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
	}
	info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
	pkg, err := (&types.Config{Importer: packages}).Check(path, files, parsed, info)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	var found []string
	for _, f := range parsed {
		for _, decl := range f.Decls {
			name := "(a variable)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				name = fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if s, ok := n.(*ast.SelectorExpr); ok && info.Selections[s] != nil {
					if fn, ok := info.Selections[s].Obj().(*types.Func); ok && fn.FullName() == bytesMethod {
						found = append(found, strings.TrimPrefix(path, module)+"."+name)
					}
				}
				return true
			})
		}
	}
	return pkg, slices.Compact(found)
}
