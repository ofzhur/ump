// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package talos reads a Talos machine configuration, checks what must
// hold before a server is touched, and finishes it: the host name, the
// resolvers, and whether the server's network must be added. It makes
// none, and it knows no more of Talos than that. Talos's own check of the
// file is talosctl validate, which the installer runs in the rescue
// system; Parse does not stand in for it.
//
// A machine configuration holds the keys of a cluster. So no error of
// this package holds a value of the file, only names of keys and kinds
// and line numbers; MachineConfig prints as its size; and nothing here is
// written, logged or kept.
package talos

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// MaxSize is the largest machine configuration ump takes: 1 MiB.
const MaxSize = 1 << 20

// maxKey is the largest private key of an authority in PEM that is
// looked at. Talos's own have 200 bytes, one of RSA with 8192 bits has
// 6400. The time to read an RSA key grows with the third power of its
// size, whatever is in it: one that fills the file would take days.
const maxKey = 8 << 10

// The types of a machine.
const (
	ControlPlane = "controlplane"
	Worker       = "worker"
)

// MachineConfig is a machine configuration that Parse took: the file's
// text with what ump knows of it. However it is printed or marshalled, it
// gives its size and nothing else; Bytes is the text. What it holds is
// behind a pointer, so that a struct with one in a field that fmt cannot
// ask for its String prints an address.
type MachineConfig struct {
	c *content
}

type content struct {
	data        []byte
	info        Info
	authorities []*x509.Certificate
	network     network
}

// Info is what may be said of a machine configuration in a plan, a
// record or a status: nothing in it is a secret.
type Info struct {
	// MachineType is ControlPlane or Worker.
	MachineType string
	// Cluster is the cluster's name and Endpoint the URL of its
	// Kubernetes API, without a user, a path or a query. Both are empty
	// where the file does not say; a worker's file from before Talos 1.14
	// has no name.
	Cluster  string
	Endpoint string
	// Hostname is the host name the file gives the machine; empty when it
	// gives none.
	Hostname string
	// CAFingerprint is the SHA-256 of the certificate of machine.ca, in
	// hexadecimal digits: whose certificates the machine's API takes. It
	// is empty for a worker that has machine.acceptedCAs only.
	CAFingerprint string
	// AcceptedCAs are the same of machine.acceptedCAs, in order.
	AcceptedCAs []string
	// Size is the file's size in bytes.
	Size int
	// SetsNetwork says that the file sets up links of its own: link
	// documents, names for cards, DHCP, or machine.network.interfaces.
	SetsNetwork bool
	// VolumeLabels are the partitions that Talos looks for by name
	// because of the file (VolumeConfig with provisioning: ETCD, CRI,
	// ...), beside META, STATE and EPHEMERAL, which every Talos has.
	VolumeLabels []string
	// Arrays are the names of the file's software RAIDs, one of every
	// RAIDArrayConfig, in order. A name that cannot be printed, or none, is
	// an empty text.
	Arrays []string
}

func (c MachineConfig) String() string {
	if c.c == nil {
		return Instead(0)
	}
	return Instead(len(c.c.data))
}

// Instead is what stands for the text of a machine configuration of a
// size wherever one is printed.
func Instead(size int) string { return "(machine configuration, " + SizeText(size) + ")" }

// SizeText is a file's size for people: 850 bytes, 13 KB.
func SizeText(size int) string {
	if size < 1000 {
		return fmt.Sprintf("%d bytes", size)
	}
	return fmt.Sprintf("%d KB", (size+500)/1000)
}

// GoString is String, for %#v.
func (c MachineConfig) GoString() string { return c.String() }

// Format writes String for every verb: %x of the text would be the text.
func (c MachineConfig) Format(f fmt.State, _ rune) { io.WriteString(f, c.String()) }

// MarshalJSON gives String, so that a record or an event that got a
// machine configuration by mistake does not hold it.
func (c MachineConfig) MarshalJSON() ([]byte, error) { return json.Marshal(c.String()) }

// MarshalYAML gives String, as MarshalJSON does.
func (c MachineConfig) MarshalYAML() (any, error) { return c.String(), nil }

// Info is what may be said of the configuration.
func (c *MachineConfig) Info() Info {
	i := c.c.info
	i.AcceptedCAs = slices.Clone(i.AcceptedCAs)
	i.VolumeLabels = slices.Clone(i.VolumeLabels)
	i.Arrays = slices.Clone(i.Arrays)
	return i
}

// Authorities are the certificates of the authorities whose certificates
// the machine's API takes, and one of which signed its own: that of
// machine.ca, then those of machine.acceptedCAs. They are public.
func (c *MachineConfig) Authorities() []*x509.Certificate { return slices.Clone(c.c.authorities) }

// Bytes is the text of the configuration, with every key of it. It is
// for the function that builds the installer's input and for no other;
// TestBytesCallers has the list.
func (c *MachineConfig) Bytes() []byte { return bytes.Clone(c.c.data) }

// Parse reads a machine configuration and checks what must hold before
// anything is touched: one YAML file of at most MaxSize, in the form ump
// can edit, with one main document, a token, a certificate authority in
// date (with its key on a control plane), and nothing that the
// installation cannot give: an encrypted STATE, persist: false. What else
// Talos wants of the file, talosctl validate says.
func Parse(data []byte) (*MachineConfig, error) { return parse(data, time.Now()) }

func parse(data []byte, now time.Time) (*MachineConfig, error) {
	docs, err := read(data)
	if err != nil {
		return nil, err
	}
	c := &content{data: bytes.Clone(data)}
	if c.info, err = docs.info(now); err != nil {
		return nil, err
	}
	c.authorities = docs.authorities
	if c.network, err = docs.network(); err != nil {
		return nil, err
	}
	c.info.Size = len(data)
	c.info.SetsNetwork = c.network.set
	return &MachineConfig{c: c}, nil
}

// volumeLabel is how Talos names its volumes; another name is not
// repeated.
var volumeLabel = regexp.MustCompile(`^[A-Z][A-Z0-9_-]{0,35}$`)

// (both cases are written out: (?i) takes letters that are not ASCII for
// k and s)
var hostName = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// isHostName reports whether Talos takes a name for a host. ump's own
// rule (provider.CheckHostname) is the same with small letters only.
func isHostName(s string) bool { return len(s) <= 253 && hostName.MatchString(s) }

// info checks the documents and takes from them what may be said.
func (d *documents) info(now time.Time) (Info, error) {
	var i Info
	r := &reader{}
	machine := r.mapping(d.main, "machine", "machine")
	if r.err != nil {
		return i, r.err
	}
	if machine == nil {
		return i, errIncomplete
	}

	i.MachineType = r.text(machine, "type", "machine.type")
	if r.err == nil && i.MachineType != ControlPlane && i.MachineType != Worker {
		return Info{}, failKey("machine.type is neither controlplane nor worker%s", at(get(machine, "type")))
	}
	if token := r.text(machine, "token", "machine.token"); r.err == nil && strings.TrimSpace(token) == "" {
		return Info{}, failKey("machine.token is missing or empty%s: without it the machine cannot join its cluster", at(get(machine, "token")))
	}
	if persist := r.truth(d.main, "persist", "persist"); r.err == nil && persist != nil && !*persist {
		return Info{}, failKey("persist: false%s is nothing Talos takes: it would not keep its configuration; take the line out", at(get(d.main, "persist")))
	}
	encryption := r.mapping(machine, "systemDiskEncryption", "machine.systemDiskEncryption")
	if r.err != nil {
		return Info{}, r.err
	}
	if get(encryption, "state") != nil {
		return Info{}, errStateEncrypted
	}
	for _, v := range d.kind["VolumeConfig"] {
		name := r.text(v, "name", "VolumeConfig: name")
		spec := r.mapping(v, "encryption", "VolumeConfig: encryption")
		provisioning := r.mapping(v, "provisioning", "VolumeConfig: provisioning")
		if r.err != nil {
			return Info{}, r.err
		}
		if name == "STATE" && spec != nil && len(spec.Content) > 0 {
			return Info{}, errStateEncrypted
		}
		if provisioning != nil && len(provisioning.Content) > 0 && volumeLabel.MatchString(name) && name != "META" && name != "STATE" && name != "EPHEMERAL" {
			i.VolumeLabels = append(i.VolumeLabels, name)
		}
	}
	for _, a := range d.kind["RAIDArrayConfig"] {
		i.Arrays = append(i.Arrays, printable(r.text(a, "name", "name")))
	}
	if err := d.authority(&i, machine, now); err != nil {
		return Info{}, err
	}

	name, where, err := d.hostname()
	if err != nil {
		return Info{}, err
	}
	if name != "" && !isHostName(name) {
		return Info{}, failKey("%s is not a host name: letters, digits and hyphens, with dots between labels", where)
	}
	i.Hostname = name

	// the cluster's name and endpoint: a document of their own since
	// Talos 1.14, in the main document before
	cluster := r.mapping(d.main, "cluster", "cluster")
	controlPlane := r.mapping(cluster, "controlPlane", "cluster.controlPlane")
	i.Cluster = r.text(cluster, "clusterName", "cluster.clusterName")
	endpoint := r.text(controlPlane, "endpoint", "cluster.controlPlane.endpoint")
	for _, k := range d.kind["KubeClusterConfig"] {
		if s := r.text(k, "clusterName", "KubeClusterConfig: clusterName"); s != "" {
			i.Cluster = s
		}
		if s := r.text(k, "endpoint", "KubeClusterConfig: endpoint"); s != "" {
			endpoint = s
		}
	}
	if r.err != nil {
		return Info{}, r.err
	}
	i.Cluster, i.Endpoint = printable(i.Cluster), bareURL(endpoint)
	return i, nil
}

var (
	errStateEncrypted = errors.New("the machine configuration encrypts STATE, which ump writes: leave STATE out of the encryption; EPHEMERAL may be encrypted")
	errIncomplete     = fail("is not complete: no document has version: v1alpha1 and machine, and Talos would wait in its maintenance mode for one that has")
)

// authority checks the certificate authority the machine's API trusts:
// machine.ca with its key on a control plane, which signs with it;
// machine.ca or machine.acceptedCAs on a worker. A file without one is
// what Talos takes for a machine that is still to be configured.
func (d *documents) authority(i *Info, machine *yaml.Node, now time.Time) error {
	r := &reader{}
	ca := r.mapping(machine, "ca", "machine.ca")
	crt := r.text(ca, "crt", "machine.ca.crt")
	key := r.text(ca, "key", "machine.ca.key")
	accepted := r.list(machine, "acceptedCAs", "machine.acceptedCAs")
	if r.err != nil {
		return r.err
	}
	var problem error
	var chain []byte
	if strings.TrimSpace(crt) != "" {
		cert, pemData, err := certificate(crt)
		if err != nil {
			return failKey("machine.ca.crt%s %v", at(get(ca, "crt")), err)
		}
		if err := inDate(cert, now); err != nil {
			problem = failKey("machine.ca.crt%s %v", at(get(ca, "crt")), err)
		}
		i.CAFingerprint, chain = fingerprint(cert), pemData
		d.authorities = append(d.authorities, cert)
	} else {
		problem = failKey("machine.ca.crt is missing or empty: the machine's API would trust nobody")
	}
	inDateAccepted := false
	if accepted != nil {
		for n, entry := range accepted.Content {
			name := fmt.Sprintf("machine.acceptedCAs[%d]", n)
			if entry.Kind != yaml.MappingNode {
				return failKey("%s%s is not a mapping", name, at(entry))
			}
			text := r.text(entry, "crt", name+".crt")
			if r.err != nil {
				return r.err
			}
			cert, _, err := certificate(text)
			if err != nil {
				return failKey("%s.crt%s %v", name, at(entry), err)
			}
			i.AcceptedCAs = append(i.AcceptedCAs, fingerprint(cert))
			d.authorities = append(d.authorities, cert)
			inDateAccepted = inDateAccepted || inDate(cert, now) == nil
		}
	}
	if i.MachineType == Worker && inDateAccepted {
		return nil
	}
	if problem != nil || i.MachineType == Worker {
		return problem
	}
	if strings.TrimSpace(key) == "" {
		return failKey("machine.ca.key is missing or empty: a control plane signs the certificates of the cluster's machines with it")
	}
	keyPEM, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil {
		return failKey("machine.ca.key%s is not base64", at(get(ca, "key")))
	}
	if len(keyPEM) > maxKey {
		return failKey("machine.ca.key%s is larger than any key of a certificate authority", at(get(ca, "key")))
	}
	// (the errors of crypto/tls say nothing that this does not)
	if _, err := tls.X509KeyPair(chain, keyPEM); err != nil {
		return failKey("machine.ca.key%s is not the private key of machine.ca.crt", at(get(ca, "key")))
	}
	return nil
}

// certificate reads a certificate authority as Talos keeps one: base64
// over PEM, and one certificate: whoever loads the text trusts every one
// in it, and the fingerprint would name the first alone. Its errors are
// the end of a sentence about the key it is at.
func certificate(text string) (*x509.Certificate, []byte, error) {
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return nil, nil, errors.New("is not base64")
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, nil, errors.New("is not a certificate in PEM")
	}
	if len(bytes.TrimSpace(rest)) > 0 {
		return nil, nil, errors.New("has more behind its first certificate: a further authority is an entry of its own in machine.acceptedCAs")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, errors.New("is not a certificate")
	}
	if !cert.BasicConstraintsValid || !cert.IsCA {
		return nil, nil, errors.New("is a certificate, but not of a certificate authority")
	}
	// Whoever cannot read the key can check nothing that it signed: ump
	// would not know the machine again once it runs
	if cert.PublicKeyAlgorithm == x509.UnknownPublicKeyAlgorithm {
		return nil, nil, errors.New("has a key of a kind that this version of ump cannot check, as gen config --with-pqc makes them: make the configuration without it")
	}
	return cert, pem.EncodeToMemory(block), nil
}

func inDate(cert *x509.Certificate, now time.Time) error {
	switch {
	case now.After(cert.NotAfter):
		return errors.New("is out of date: the certificate authority has ended")
	case now.Before(cert.NotBefore):
		return errors.New("is not valid yet (or the clock of this computer is wrong)")
	}
	return nil
}

func fingerprint(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.Raw)
	return hex.EncodeToString(sum[:])
}

// printable is a name as a plan may show it, empty when it is none.
func printable(s string) string {
	if len(s) > 253 || !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return ""
	}
	return s
}

// bareURL is the scheme, the host and the port of a URL, empty when it
// has none: what else stands in it, a password even, is not for a plan.
func bareURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return printable((&url.URL{Scheme: u.Scheme, Host: u.Host}).String())
}
