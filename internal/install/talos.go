// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ofzhur/ump/internal/sshconn"
	"github.com/ofzhur/ump/internal/talos"
)

// Talos differs from the systems that ump configures: its installer gets
// a machine configuration, with the keys of a cluster in it, and once it
// runs it has no SSH. What the CLI and the library need for both is here.

// TalosDir is where the installer keeps what it makes for Talos: the
// machine configuration among it, in memory.
const TalosDir = "/run/ump-talos"

// TalosClean takes the machine configuration out of the memory of UMP's
// rescue system, wherever a run left it: the installer does that itself,
// but not one that was killed, nor one that never started. Its status is 0
// when nothing is left.
const TalosClean = `umount -R -l ` + TalosDir + ` 2>/dev/null; rm -rf ` + TalosDir + ` ` + SpecPath + `; [ ! -e ` + TalosDir + ` ] && [ ! -e ` + SpecPath + ` ]`

// TalosCleanSent removes the file alone, where another run goes on, whose
// TalosDir it is.
const TalosCleanSent = "rm -f " + SpecPath

// TalosCleanTime is how long either may take. They also run where the
// installation was called off, so that no Ctrl-C leaves the file behind.
const TalosCleanTime = 30 * time.Second

// TalosLeft says that TalosClean may have failed on a server.
func TalosLeft(server string) string {
	return "the machine configuration may still be in the memory of the rescue system of " + server + ": restart it"
}

// writeSpec writes the installer's specification from stdin to SpecPath,
// for root alone: a Talos's holds the keys of its cluster, another
// system's what its userdata holds. The file is made anew, so that one
// that was there does not hand its mode or its owner on.
const writeSpec = "rm -f " + SpecPath + " && (umask 077; cat > " + SpecPath + ")"

// TalosOptions are what ump knows of an installation of Talos beside its
// machine configuration.
type TalosOptions struct {
	Provider          string       // the machine's provider type
	Address           netip.Addr   // where the server answers today
	Hostname          string       // the installation's
	OwnHostname       bool         // the caller gave it itself
	Nameservers       []netip.Addr // of network.uplink
	NetworkFromConfig bool         // the network that the file sets up is right
	EraseOthers       bool         // the other disks are erased as well
}

// talosPart is the part talos of the specification, install.sh's input.
// No other type has it: callers print and keep specifications.
type talosPart struct {
	Platform      string   `json:"platform"`
	MachineConfig string   `json:"machine_config"`
	Network       string   `json:"network"`
	Address       string   `json:"address"`
	HostRoute     bool     `json:"host_route"`
	EraseOthers   bool     `json:"erase_others"`
	VolumeLabels  []string `json:"volume_labels"`
}

// TalosPlan is what the installer gets for Talos: the finished machine
// configuration, and what becomes of the server's network.
type TalosPlan struct {
	part   talosPart // without the configuration, which Input puts in
	config *talos.MachineConfig
	name   string
	says   []string
}

// TalosNetworkError says that the machine configuration sets up a network
// with which the server may not come back (talos.NetworkRefuse).
type TalosNetworkError struct{ Text string }

func (e *TalosNetworkError) Error() string { return e.Text }

// PlanTalos finishes a machine configuration for one server: its host name
// and resolvers, and whether the installer adds the server's network.
func PlanTalos(c *talos.MachineConfig, o TalosOptions) (*TalosPlan, error) {
	given := c.Info()
	c, err := c.WithHostname(o.Hostname, o.OwnHostname)
	if err != nil {
		return nil, err
	}
	if c, err = c.WithNameservers(o.Nameservers); err != nil {
		return nil, err
	}
	p := &TalosPlan{
		part: talosPart{Platform: TalosPlatform(o.Provider), Network: "keep", EraseOthers: o.EraseOthers, VolumeLabels: given.VolumeLabels},
		// (c is a pointer: whatever prints a plan prints no file)
		config: c, name: c.Info().Hostname,
		says: []string{describeTalos(given)},
	}
	if p.part.VolumeLabels == nil {
		p.part.VolumeLabels = []string{}
	}
	if given.Hostname == "" {
		p.says = append(p.says, "host name: "+p.name+", added")
	} else {
		p.says = append(p.says, "host name: "+p.name+", as the machine configuration has it")
	}
	switch {
	case p.part.Platform == "hcloud":
		// Talos's image asks Hetzner Cloud's metadata service itself
	default:
		n := c.Network(o.Address)
		switch {
		case o.NetworkFromConfig && n.Action != talos.NetworkAdd:
			// (without the address the installer does not look for it either.
			// A file that sets up no network has none that could be right)
			p.says = append(p.says, "network: as the machine configuration has it")
		case n.Action == talos.NetworkRefuse:
			return nil, &TalosNetworkError{n.Text}
		case n.Action == talos.NetworkKeep:
			p.part.Address = o.Address.Unmap().WithZone("").String()
			p.says = append(p.says, n.Text)
		default:
			// a gateway outside of the server's network is what Hetzner's
			// dedicated servers have: they answer to their own address alone
			p.part.Network, p.part.HostRoute = "add", o.Provider == "hetzner-robot"
			if n.Warning != "" {
				p.says = append(p.says, n.Warning)
			}
		}
	}
	return p, nil
}

// TalosPlatform is which of Talos's images a provider's servers get:
// Hetzner Cloud's, which asks for its network, or the one for metal.
func TalosPlatform(providerType string) string {
	if providerType == "hetzner-cloud" {
		return "hcloud"
	}
	return "metal"
}

// describeTalos is a line about a machine configuration for a person: the
// file's own size, and what names its cluster.
func describeTalos(i talos.Info) string {
	what := "machine configuration: " + map[string]string{talos.ControlPlane: "control plane", talos.Worker: "worker"}[i.MachineType]
	if i.Cluster != "" {
		what += fmt.Sprintf(" of the cluster %q", i.Cluster)
	}
	if i.Endpoint != "" {
		what += ", " + i.Endpoint
	}
	ca := i.CAFingerprint
	if ca == "" && len(i.AcceptedCAs) > 0 {
		ca = i.AcceptedCAs[0]
	}
	if len(ca) > 16 {
		what += ", CA " + ca[:16]
	}
	return what + ", " + talos.SizeText(i.Size)
}

// Platform is which of Talos's images the server gets (TalosPlatform).
func (p *TalosPlan) Platform() string { return p.part.Platform }

// Hostname is the name that the machine gets: the one of its machine
// configuration, else the installation's.
func (p *TalosPlan) Hostname() string { return p.name }

// Info is what may be said of the finished machine configuration.
func (p *TalosPlan) Info() talos.Info { return p.config.Info() }

// Authorities are the certificates of the authorities that sign the
// machine's own (talos.MachineConfig.Authorities).
func (p *TalosPlan) Authorities() []*x509.Certificate { return p.config.Authorities() }

// Says are lines for the person who installs. They hold no secret.
func (p *TalosPlan) Says() []string { return slices.Clone(p.says) }

// Input is the installer's input: a specification with the part talos in
// it, and so with the machine configuration. It is for the standard input
// of the command that writes SpecPath and for nothing else: no line, no
// record, no error and no argument may hold it.
func (p *TalosPlan) Input(spec []byte) ([]byte, error) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(spec, &all); err != nil || all == nil {
		return nil, errors.New("the specification for the installer is no JSON object")
	}
	part := p.part
	part.MachineConfig = base64.StdEncoding.EncodeToString(p.config.Bytes())
	data, err := json.Marshal(part)
	if err != nil {
		return nil, errors.New("the machine configuration cannot be put into the specification")
	}
	all["talos"] = data
	return json.MarshalIndent(all, "", "  ")
}

// PlainStorage refuses a storage that a server reaches over plain http:
// the installer comes from there, and it reads the keys of a cluster. It
// takes one in the network of the server's owner, by its address.
func PlainStorage(storage string) error {
	u, err := url.Parse(storage)
	if err != nil || u.Scheme != "http" {
		return nil // what is no URL is refused elsewhere
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); strings.EqualFold(host, "localhost") ||
		err == nil && (ip.Unmap().IsLoopback() || ip.Unmap().IsPrivate() || ip.Unmap().IsLinkLocalUnicast()) {
		return nil
	}
	return fmt.Errorf("the storage %s is plain http: whoever is on the way could read the machine configuration, with the keys of the cluster",
		&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path})
}

// TalosPort is where Talos's API answers, the only thing that does.
const TalosPort = 50000

// TalosTry is the longest that one try to ask it takes.
const TalosTry = 15 * time.Second

// maxTalosSends is the most that a server may send in a try. A handshake
// has a few KiB.
const maxTalosSends = 1 << 20

// TalosAnswer is what answers on TalosPort.
type TalosAnswer int

const (
	// TalosNothing: no connection came about. AskTalos never says so.
	TalosNothing TalosAnswer = iota
	// TalosElse: something that is no Talos with a certificate: it speaks
	// no TLS, ends the handshake or never does, or has any other
	// certificate.
	TalosElse
	// TalosConfirmed: the Talos of one of the authorities.
	TalosConfirmed
	// TalosOpen: a Talos that has no machine configuration, and takes one
	// from anyone who sends it.
	TalosOpen
	// TalosOtherCluster: the Talos of another authority.
	TalosOtherCluster
)

// AskTalos makes one handshake on nc and says who answers. It ends with
// ctx, and after TalosTry, whatever the server does, and closes nc.
//
// Only a complete handshake counts: before that a server has shown a
// certificate, and not that it has its key, and the certificate of a
// control plane is there for everybody who asks. (Talos speaks TLS 1.3, in
// which it is complete here before the server refuses us, who have no
// certificate.) Neither names nor times are looked at: the authority is
// the cluster's own, the address was reached by its number, and the clocks
// of the server, of whoever made the authority and of this computer are
// three.
func AskTalos(ctx context.Context, nc net.Conn, cas []*x509.Certificate) TalosAnswer {
	ctx, cancel := context.WithTimeout(ctx, TalosTry)
	defer cancel()
	// (a jump host's channel takes no deadline, and may not end when it is
	// closed: internal/sshconn)
	defer sshconn.Soon(func() { nc.Close() })
	conn := tls.Client(sshconn.Bounded(nc, maxTalosSends), &tls.Config{InsecureSkipVerify: true})
	var err error
	if !sshconn.Ends(ctx, func() { err = conn.HandshakeContext(ctx) }) || err != nil {
		return TalosElse
	}
	chain := conn.ConnectionState().PeerCertificates
	if len(chain) == 0 {
		return TalosElse
	}
	return talosOf(chain[0], cas)
}

// maintenanceName is the subject of the certificate that a Talos without a
// machine configuration makes for itself.
const maintenanceName = "CN=maintenance-service.talos.dev"

// talosOf says whose certificate a server showed that has its key.
func talosOf(leaf *x509.Certificate, cas []*x509.Certificate) TalosAnswer {
	for _, ca := range cas {
		if leaf.CheckSignatureFrom(ca) == nil {
			// (the authority signs those of its people as well)
			if !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageServerAuth) {
				return TalosElse
			}
			return TalosConfirmed
		}
	}
	issuer := leaf.Issuer.String()
	switch {
	case issuer == "" && leaf.Subject.String() == maintenanceName:
		return TalosOpen
	case issuer == "O=talos":
		return TalosOtherCluster
	}
	return TalosElse
}
