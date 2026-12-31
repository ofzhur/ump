// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package installtest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"slices"
	"strings"
	"time"

	iinst "github.com/ofzhur/ump/internal/install"
)

// PlantedToken is a secret in Talos.MachineConfig, as a real file has
// several: a test checks that it appears nowhere a program writes, neither
// as it is nor in base64.
const PlantedToken = "planted.Talos-Secret-0815"

// Talos is the cluster whose machine the server becomes, and what shows
// itself there (Options.Talos).
type Talos struct {
	// CA is the authority of the cluster's machines with its private key:
	// machine.ca of the machine configuration.
	CA tls.Certificate
	// Machine is controlplane or worker.
	Machine string
	// Answer is what answers on port 50000 once the installed system runs.
	Answer TalosAnswer
}

// TalosAnswer is what answers on port 50000 of a server with Talos on its
// disks (Talos.Answer). Talos has no SSH, whatever answers there.
type TalosAnswer string

const (
	// TalosConfirmed: Talos, with a certificate that the cluster's authority
	// signed. It refuses who has none, after the handshake. The zero value.
	TalosConfirmed TalosAnswer = ""
	// TalosSilent: nothing. So is a worker that did not reach its control
	// plane yet, and a server behind a firewall.
	TalosSilent TalosAnswer = "silent"
	// TalosOpen: a Talos without a machine configuration, which takes one
	// from anyone.
	TalosOpen TalosAnswer = "open"
	// TalosOtherCluster: a Talos whose certificate another authority signed.
	TalosOtherCluster TalosAnswer = "other cluster"
	// TalosReplay: somebody with the certificate of TalosConfirmed, which
	// everybody can read there, and without its key.
	TalosReplay TalosAnswer = "replay"
	// TalosNoTLS: a server of another kind.
	TalosNoTLS TalosAnswer = "no TLS"
	// TalosHangs: a server that takes the connection and says nothing.
	TalosHangs TalosAnswer = "hangs"
	// TalosNoTable: the server starts nothing: its disk has no partition
	// table.
	TalosNoTable TalosAnswer = "no table"
)

// NewTalos makes a cluster with an authority of its own, for a machine of
// the type controlplane or worker.
func NewTalos(machine string) (*Talos, error) {
	ca, err := newAuthority()
	if err != nil {
		return nil, fmt.Errorf("installtest: an authority: %w", err)
	}
	return &Talos{CA: ca, Machine: machine}, nil
}

// MachineConfig is a machine configuration of the cluster for the server,
// which the installation takes (install.Installation.MachineConfig): it has
// PlantedToken, on a control plane the authority's key as well, no host name
// and no network. The cluster is example, at https://192.0.2.10:6443.
func (t *Talos) MachineConfig() ([]byte, error) {
	encoded := func(kind string, der []byte) string {
		return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	key := ""
	if t.Machine != "worker" {
		der, err := x509.MarshalPKCS8PrivateKey(t.CA.PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("installtest: the authority's key: %w", err)
		}
		key = encoded("PRIVATE"+" KEY", der)
	}
	return fmt.Appendf(nil, `version: v1alpha1
persist: true
machine:
    type: %s
    token: %s
    ca:
        crt: %s
        key: "%s"
cluster:
    token: %s
    clusterName: example
    controlPlane:
        endpoint: https://192.0.2.10:6443
`, t.Machine, PlantedToken, encoded("CERTIFICATE", t.CA.Certificate[0]), key, PlantedToken), nil
}

// newAuthority makes an authority as Talos's own are.
func newAuthority() (tls.Certificate, error) {
	return sign(nil, &x509.Certificate{
		Subject:               pkix.Name{Organization: []string{"talos"}},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
	})
}

// sign makes a key, and its certificate by the authority; without one it
// signs itself.
func sign(ca *tls.Certificate, template *x509.Certificate) (tls.Certificate, error) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	if template.SerialNumber, err = rand.Int(rand.Reader, big.NewInt(1<<62)); err != nil {
		return tls.Certificate{}, err
	}
	template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour)
	parent, signer := template, any(private)
	if ca != nil {
		if parent, err = x509.ParseCertificate(ca.Certificate[0]); err != nil {
			return tls.Certificate{}, err
		}
		signer = ca.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, public, signer)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: private}, nil
}

// server is the TLS configuration of a server that gives the answer. A
// Talos makes its certificate anew at each start.
func (t *Talos) server(address string) (*tls.Config, error) {
	leaf := &x509.Certificate{
		Subject:     pkix.Name{CommonName: "web-01"},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses: []net.IP{net.ParseIP(address)},
	}
	by, clients := &t.CA, tls.RequireAnyClientCert
	switch t.Answer {
	case TalosOpen:
		// (its authority has no name, and it asks nobody who he is)
		nobody, err := sign(nil, &x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
		if err != nil {
			return nil, err
		}
		by, clients = &nobody, tls.NoClientCert
		leaf.Subject = pkix.Name{CommonName: "maintenance-service.talos.dev"}
	case TalosOtherCluster:
		other, err := newAuthority()
		if err != nil {
			return nil, err
		}
		by = &other
	}
	cert, err := sign(by, leaf)
	if err != nil {
		return nil, err
	}
	if t.Answer == TalosReplay {
		_, another, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		cert.PrivateKey = another
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: clients, MinVersion: tls.VersionTLS13}, nil
}

// talosLocked is the Talos that runs on the machine now; nil when it runs
// something else.
func (m *Machine) talosLocked() *Talos {
	if m.system != SystemInstalled || m.inst == nil || !m.inst.spec.isTalos() {
		return nil
	}
	if m.opts.Talos == nil {
		return &Talos{Answer: TalosSilent}
	}
	t := *m.opts.Talos
	return &t
}

// serveTalos takes the connections to port 50000.
func (m *Machine) serveTalos() {
	for {
		conn, err := m.api.Accept()
		if err != nil {
			return
		}
		m.mu.Lock()
		t := m.talosLocked()
		if m.closed || t == nil || t.Answer == TalosSilent {
			m.mu.Unlock()
			conn.Close()
			continue
		}
		m.conns[conn] = true
		address := m.addressLocked()
		m.mu.Unlock()
		go func() {
			defer func() {
				m.mu.Lock()
				delete(m.conns, conn)
				m.mu.Unlock()
				conn.Close()
			}()
			switch t.Answer {
			case TalosNoTLS:
				io.WriteString(conn, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
			case TalosHangs:
				io.Copy(io.Discard, conn)
			default:
				cfg, err := t.server(address)
				if err != nil {
					m.mu.Lock()
					m.problems = append(m.problems, "installtest: Talos's certificate: "+err.Error())
					m.mu.Unlock()
					return
				}
				if c := tls.Server(conn, cfg); c.Handshake() == nil {
					io.Copy(io.Discard, c)
				}
			}
		}()
	}
}

// configFile is where the installer keeps the machine configuration while
// it runs.
const configFile = iinst.TalosDir + "/config.yaml"

// Files are what UMP's rescue system has in its memory of what the program
// sent to the installer, by their paths: /tmp/ump-install.json, and for
// Talos the machine configuration below /run/ump-talos from the installer's
// start on. The installer of the Machine leaves both, as one does that was
// killed, so that a test sees who removes them. A boot forgets them.
func (m *Machine) Files() map[string][]byte {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.files)
}

// clean runs iinst.TalosClean, or iinst.TalosCleanSent.
func (m *Machine) clean(all bool) result {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, iinst.SpecPath)
	if all {
		delete(m.files, configFile)
	}
	return result{}
}

// talosSpec is the part talos of the installer's specification.
type talosSpec struct {
	Platform      *string   `json:"platform"`
	MachineConfig []byte    `json:"machine_config"`
	Network       *string   `json:"network"`
	Address       string    `json:"address"`
	HostRoute     bool      `json:"host_route"`
	EraseOthers   bool      `json:"erase_others"`
	VolumeLabels  *[]string `json:"volume_labels"`
	Mirror        bool      `json:"mirror"`
}

// isTalos says whether the specification is Talos's.
func (s installSpec) isTalos() bool { return strings.HasPrefix(s.OS, "talos") }

// isMirror says whether it puts Talos on two disks as a mirror.
func (s installSpec) isMirror() bool {
	p, _ := s.talosPart(false)
	return p != nil && p.Mirror
}

// talosPart reads the part talos, and says why the installer refuses it, as
// install.sh words it; empty when it does not.
func (s installSpec) talosPart(checked bool) (*talosSpec, string) {
	const bad = "install.sh: the part talos: "
	switch {
	case s.isTalos() && s.Talos == nil:
		return nil, "install.sh: Talos needs a newer ump: this one sends no machine configuration"
	case s.Talos == nil:
		return nil, ""
	case !s.isTalos():
		return nil, "install.sh: the specification has a part talos, and " + s.OS + " is not Talos"
	}
	var p talosSpec
	d := json.NewDecoder(strings.NewReader(string(s.Talos)))
	d.DisallowUnknownFields()
	switch err := d.Decode(&p); {
	case err != nil:
		return nil, bad + "it has a field that this installer does not know, or a value of another type"
	case p.Platform == nil || !slices.Contains([]string{"metal", "hcloud"}, *p.Platform):
		return nil, bad + "platform is not metal or hcloud"
	case len(p.MachineConfig) == 0:
		return nil, bad + "machine_config is not a text in base64"
	case p.Network == nil || !slices.Contains([]string{"add", "keep"}, *p.Network) || *p.Network == "add" && *p.Platform == "hcloud":
		return nil, bad + "network is not add or keep"
	case p.VolumeLabels == nil:
		return nil, bad + "volume_labels is not a list"
	case p.EraseOthers && checked:
		return nil, "install.sh: erase_others does not go with --checked: erase names the disks"
	case p.Mirror && len(s.Disks) != 2:
		return nil, fmt.Sprintf("install.sh: a mirror takes two disks, and the specification names %d", len(s.Disks))
	case checked && !p.Mirror && len(s.Disks) != 1:
		return nil, "install.sh: Talos takes one disk, and the specification names " + fmt.Sprint(len(s.Disks))
	}
	return &p, ""
}

// talosSchematic is the one of Talos's own images.
const talosSchematic = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"

// talosFacts are the installer's record of a Talos. array is the UUID of its
// mirror.
func talosFacts(spec installSpec, array string) map[string]string {
	p, _ := spec.talosPart(false)
	if p == nil {
		return nil // (refused before)
	}
	disk := "/dev/nvme0n1"
	if len(spec.Disks) > 0 {
		disk = spec.Disks[0]
	}
	facts := map[string]string{
		"os": spec.OS, "image_version": strings.TrimPrefix(spec.OS, "talos-") + ".0", "installed": "2026-12-29T12:00:00Z",
		"layout": "inline", "disks": disk, "boot_disk": disk, "hostname": spec.Hostname,
		"talos_platform": *p.Platform, "talos_schematic": talosSchematic,
	}
	if p.Mirror {
		facts["disks"], facts["talos_mirror"] = strings.Join(spec.Disks, ","), array
	}
	if *p.Network == "add" {
		facts["interfaces"], facts["uplink"] = "uplink=52:54:00:12:34:56", "uplink"
	}
	return facts
}

// The installer's lines for Talos, by its outcome.
var (
	linesTalos       = []string{"==> fetching talosctl (159 MB) into memory", "==> machine configuration: 13 KB, valid", "==> writing begins", "==> the image and the machine configuration are written, and the configuration reads back the same; the partition table comes last", "==> installed; reboot to start it"}
	linesTalosFailed = []string{"==> machine configuration: 13 KB, valid", "==> writing begins", "install.sh: writing the image failed"}
)

// linesOf are the lines of an installer that installs, and of one that fails
// after it began to write.
func linesOf(spec installSpec, keep *keepPlan) (done, failed []string) {
	switch {
	case keep != nil:
		return linesKept, linesKeepFailed
	case spec.isTalos():
		return linesTalos, linesTalosFailed
	}
	return linesDone, linesFailed
}
