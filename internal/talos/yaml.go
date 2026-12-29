// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"bytes"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// The limits of a file. Talos 1.14 writes about 30 documents, none of
// them deeper than 10.
const (
	maxDocuments = 64
	maxDepth     = 64
)

// fail is an error about the file as a whole ("is empty"), and failKey
// one about a part of it ("machine.token is missing"). Their arguments
// are names of keys and kinds, line numbers and words of this package,
// never a value.
func fail(format string, args ...any) error {
	return errors.New("the machine configuration " + fmt.Sprintf(format, args...))
}

func failKey(format string, args ...any) error {
	return errors.New("the machine configuration: " + fmt.Sprintf(format, args...))
}

// at is where a node is, for an error: " (line 12)", or nothing for a
// key that is not there.
func at(n *yaml.Node) string {
	if n == nil || n.Line == 0 {
		return ""
	}
	return fmt.Sprintf(" (line %d)", n.Line)
}

// documents are the documents of a file that hold something, in order:
// the main one, and the others by their kind.
type documents struct {
	all  []*yaml.Node // the document nodes
	main *yaml.Node   // the mapping with version and machine
	kind map[string][]*yaml.Node
	// authorities are the certificates that authority read, in order
	authorities []*x509.Certificate
}

// kindName is how Talos names its kinds. Another word is not repeated in
// an error: it may be anything that stands in a broken file.
var kindName = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,60}Config$`)

// libraryLine is the line number that the YAML library's errors begin
// with. The rest of such an error quotes the file.
var libraryLine = regexp.MustCompile(`^yaml: line ([0-9]{1,9}):`)

// read takes the file apart into its documents and checks its form: what
// ump can edit without a doubt about what it changed, and no more than
// the limits.
func read(data []byte) (d *documents, err error) {
	switch {
	case len(data) > MaxSize:
		return nil, fail("has %d bytes; ump takes 1 MiB at most", len(data))
	case len(bytes.TrimSpace(data)) == 0:
		return nil, fail("is empty")
	case !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0:
		return nil, fail("is not text in UTF-8")
	}
	// the library turns its own panics into errors; one that it does not
	// expect would print what it was reading
	defer func() {
		if recover() != nil {
			d, err = nil, fail("cannot be read as YAML")
		}
	}()
	d = &documents{kind: map[string][]*yaml.Node{}}
	seen := map[[2]string]*yaml.Node{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for n := 1; ; n++ {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, yamlError(err)
		}
		if n > maxDocuments {
			return nil, fail("has more than %d documents", maxDocuments)
		}
		if err := checkForm(&doc, 0); err != nil {
			return nil, err
		}
		if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || isNull(doc.Content[0]) {
			continue // nothing between two ---, which Talos passes over too
		}
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode {
			return nil, failKey("document %d%s is not a mapping", n, at(root))
		}
		d.all = append(d.all, &doc)
		r := &reader{}
		if get(root, "kind") == nil {
			if get(root, "version") == nil && get(root, "machine") == nil {
				return nil, failKey("document %d%s has no kind, and is no main document either (version: v1alpha1 with machine)", n, at(root))
			}
			if d.main != nil {
				return nil, fail("has two main documents (lines %d and %d): one file is one machine", d.main.Line, root.Line)
			}
			d.main = root
			continue
		}
		kind, name := r.text(root, "kind", "kind"), r.text(root, "name", "name")
		if r.err != nil {
			return nil, r.err
		}
		what := kind
		if !kindName.MatchString(kind) {
			what = fmt.Sprintf("document %d", n)
		}
		key := [2]string{kind, name}
		if first := seen[key]; first != nil {
			return nil, fail("has the same document twice (%s, lines %d and %d)", what, first.Line, root.Line)
		}
		seen[key] = root
		d.kind[kind] = append(d.kind[kind], root)
	}
	if d.main == nil {
		return nil, errIncomplete
	}
	r := &reader{}
	if version := r.text(d.main, "version", "version"); r.err != nil {
		return nil, r.err
	} else if version != "v1alpha1" {
		return nil, failKey("its main document%s has another version than v1alpha1, or none", at(d.main))
	}
	if get(d.main, "machine") == nil {
		return nil, errIncomplete
	}
	// Talos has one of each; a second one, under a name, would be passed
	// over by what reads the first
	for _, kind := range []string{"HostnameConfig", "ResolverConfig", "KubeClusterConfig"} {
		if list := d.kind[kind]; len(list) > 1 {
			return nil, fail("has %s twice (lines %d and %d)", kind, list[0].Line, list[1].Line)
		}
	}
	return d, nil
}

// yamlError is an error of the YAML library without its text.
func yamlError(err error) error {
	if strings.Contains(err.Error(), "unknown anchor") {
		return errAliases("")
	}
	where := ""
	if m := libraryLine.FindStringSubmatch(err.Error()); m != nil {
		where = " near line " + m[1]
	}
	return fail("is not valid YAML%s (the text is not shown: it may hold a secret)", where)
}

func errAliases(where string) error {
	return fail("has YAML aliases%s: ump edits the file, and an edit would move them; write the values out", where)
}

// checkForm refuses what an edit could not be sure of: aliases, a key
// twice in one mapping (which of them counts?), keys that are not text;
// and more than maxDepth levels.
func checkForm(n *yaml.Node, depth int) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return errAliases(at(n))
	}
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		if depth++; depth > maxDepth {
			return fail("is nested deeper than %d levels%s", maxDepth, at(n))
		}
	}
	if n.Kind == yaml.MappingNode {
		keys := make(map[string]bool, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			switch {
			case k.Kind == yaml.AliasNode || k.Anchor != "" || k.Kind == yaml.ScalarNode && k.ShortTag() == "!!merge":
				return errAliases(at(k))
			case k.Kind != yaml.ScalarNode || isNull(k):
				return fail("has a key that is not text%s", at(k))
			case keys[k.Value]:
				return fail("has a key twice in one mapping%s", at(k))
			}
			keys[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if err := checkForm(c, depth); err != nil {
			return err
		}
	}
	return nil
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

// get is the value of a key of a mapping; nil when the key is not there,
// holds nothing, or n is nil or no mapping.
func get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			if isNull(n.Content[i+1]) {
				return nil
			}
			return n.Content[i+1]
		}
	}
	return nil
}

// reader takes values of the kind ump expects out of the documents and
// keeps the first error. A path is the key's name in that error.
type reader struct{ err error }

func (r *reader) value(n *yaml.Node, key, path string, kind yaml.Kind, what string) *yaml.Node {
	v := get(n, key)
	if v == nil || r.err != nil {
		return nil
	}
	if v.Kind != kind {
		r.err = failKey("%s%s is not %s", path, at(v), what)
		return nil
	}
	return v
}

func (r *reader) mapping(n *yaml.Node, key, path string) *yaml.Node {
	return r.value(n, key, path, yaml.MappingNode, "a mapping")
}

func (r *reader) list(n *yaml.Node, key, path string) *yaml.Node {
	return r.value(n, key, path, yaml.SequenceNode, "a list")
}

func (r *reader) text(n *yaml.Node, key, path string) string {
	if v := r.value(n, key, path, yaml.ScalarNode, "text"); v != nil {
		return v.Value
	}
	return ""
}

// truth is a switch as Talos reads one (true, yes, on, ...), nil when it
// is not set.
func (r *reader) truth(n *yaml.Node, key, path string) *bool {
	v := r.value(n, key, path, yaml.ScalarNode, "true or false")
	if v == nil {
		return nil
	}
	var b bool
	if v.Decode(&b) != nil {
		r.err = failKey("%s%s is not true or false", path, at(v))
		return nil
	}
	return &b
}

// encode writes the documents as one file, and is sure of it: what it
// wrote is read again and compared value by value. The library does not
// keep every value in the form it was written in (a block of empty lines
// is one it loses), so the file is written in the plainest form when the
// first try differs.
func (d *documents) encode() ([]byte, error) {
	for _, plainly := range []bool{false, true} {
		if plainly {
			for _, doc := range d.all {
				plain(doc)
			}
		}
		data, err := write(d.all)
		if err != nil {
			continue
		}
		again, err := read(data)
		if err == nil && sameDocuments(d.all, again.all) {
			return data, nil
		}
	}
	return nil, failKey("ump cannot write it again with every value as it was; make the change in the file yourself")
}

func write(docs []*yaml.Node) (data []byte, err error) {
	defer func() {
		if recover() != nil {
			data, err = nil, errors.New("the YAML library stopped")
		}
	}()
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(4) // as talosctl writes
	for _, doc := range docs {
		if err := enc.Encode(doc); err != nil {
			return nil, err
		}
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// plain takes the comments from a node and what is below it, and writes
// text in double quotes and everything else as blocks.
func plain(n *yaml.Node) {
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	if n.Kind != yaml.ScalarNode {
		n.Style = 0
	} else if n.ShortTag() == "!!str" {
		n.Tag, n.Style = "!!str", yaml.DoubleQuotedStyle
	}
	for _, c := range n.Content {
		plain(c)
	}
}

func sameDocuments(a, b []*yaml.Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !same(a[i], b[i]) {
			return false
		}
	}
	return true
}

// same compares two nodes by what they say: kinds, values and their
// types, not how they are written.
func same(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || len(a.Content) != len(b.Content) {
		return false
	}
	if a.Kind == yaml.ScalarNode && (a.Value != b.Value || a.ShortTag() != b.ShortTag()) {
		return false
	}
	for i := range a.Content {
		if !same(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}
