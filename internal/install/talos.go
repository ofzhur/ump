// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/internal/provider"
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

// Exec runs a shell command in UMP's rescue system, with stdin where it is
// not nil, and gives its exit status.
type Exec func(ctx context.Context, command string, stdin io.Reader) (status int, err error)

// SendTalos sends the keys and data, what Talos's installer gets
// (TalosPlan.Input), and fetches the installer: PrepareCommand's status and
// error. A command goes on in UMP's rescue system when its call is called
// off, and writes the file it was sent even after a later command removed
// it. So the file has a command of its own, which comes to its end also where
// ctx ends meanwhile, within last; over is false where it did not.
func SendTalos(ctx context.Context, run Exec, storage string, keys []provider.PublicKey, data []byte, last time.Duration) (status int, over bool, err error) {
	if err := ctx.Err(); err != nil {
		return -1, true, err
	}
	octx, stop := Outlasting(ctx, last)
	defer stop()
	status, err = run(octx, UploadCommand(keys), bytes.NewReader(data))
	switch {
	case octx.Err() != nil:
		return -1, false, ctx.Err()
	case err != nil && ctx.Err() != nil:
		return -1, true, ctx.Err()
	case err == nil && status == 0:
		status, err = run(ctx, FetchCommand(storage), nil)
	}
	return status, true, err
}

// Outlasting is a context that ends last after ctx: for a command that has
// to come to its end where the installation is called off.
func Outlasting(ctx context.Context, last time.Duration) (context.Context, context.CancelFunc) {
	octx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() {
		pause(octx, last)
		cancel()
	})
	return octx, func() { stop(); cancel() }
}

// Still runs try, which asks UMP's rescue system, where ctx ended too, and
// once more where it fails. It takes TalosCleanTime at most.
func Still(ctx context.Context, try func(context.Context) error) error {
	var err error
	for range 2 {
		tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), TalosCleanTime/2)
		err = try(tctx)
		cancel()
		if err == nil {
			return nil
		}
	}
	return err
}

// pause waits for d, or until ctx ends.
func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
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
	ProviderID        string       // of the machine's node; empty: none is added
}

// Resolvers are the addresses of an uplink's resolvers (TalosOptions).
func Resolvers(dns []string) []netip.Addr {
	var all []netip.Addr
	for _, s := range dns {
		if a, err := netip.ParseAddr(s); err == nil { // (ValidateUplink refuses others)
			all = append(all, a)
		}
	}
	return all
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
	// Mirror is left out where it is off: an installer from before it
	// refuses a key that it does not know, and gets today's input.
	Mirror bool `json:"mirror,omitempty"`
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

// PlanTalos finishes a machine configuration for one server: its host name,
// its resolvers and its node's provider ID, and whether the installer adds the
// server's network.
func PlanTalos(c *talos.MachineConfig, o TalosOptions) (*TalosPlan, error) {
	given := c.Info()
	c, err := c.WithHostname(o.Hostname, o.OwnHostname)
	if err != nil {
		return nil, err
	}
	if c, err = c.WithNameservers(o.Nameservers); err != nil {
		return nil, err
	}
	providerID := ""
	if o.ProviderID != "" {
		before := c
		if c, err = c.WithProviderID(o.ProviderID); err != nil {
			return nil, err
		}
		providerID = "provider ID: added"
		if c == before {
			providerID = "provider ID: as the machine configuration has it"
		}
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
	if providerID != "" {
		p.says = append(p.says, providerID)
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

// SetMirror says, before Input, whether the installer makes the two disks
// for the system a mirror.
func (p *TalosPlan) SetMirror(on bool) { p.part.Mirror = on }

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

// TalosWaits says why nobody can ask a worker yet; endpoint is the URL of the
// cluster's Kubernetes API, or empty.
func TalosWaits(endpoint string) string {
	where := ""
	if endpoint != "" {
		where = " at " + endpoint
	}
	return "a worker answers once it reaches its control plane" + where
}

// TalosIsOpen, TalosIsOther and TalosIsSilent say what is wrong where the
// cluster's Talos does not answer: one without a configuration does on
// server, another cluster's at address, or none within wait.
func TalosIsOpen(server string) string {
	return server + " runs Talos without a configuration and can be taken over by anyone who reaches port " + strconv.Itoa(TalosPort) + ": switch it off or install it again"
}

func TalosIsOther(address string) string {
	return "another cluster's Talos answers at " + address
}

func TalosIsSilent(address, wait string, answer TalosAnswer) string {
	also := ""
	if answer == TalosElse {
		also = "; something answers there that is no Talos with a certificate"
	}
	return fmt.Sprintf("Talos does not answer on port %d of %s within %s: look at the server's console; a firewall in front of that port and the network in the machine configuration are the usual causes%s", TalosPort, address, wait, also)
}

// TalosIsNot says that another system answers over SSH on port, where Talos
// was installed: Talos has none.
func TalosIsNot(server string, port int) string {
	return fmt.Sprintf("the new system is installed, but %s runs another one: SSH answers on port %d, and Talos has none; an old system on a disk that stays may start first", server, port)
}

// AwaitTalos asks who answers on TalosPort, over connections of dial, until
// the cluster's Talos does, or one without a configuration, or the deadline
// comes: every poll, and once at least. The answer is that of the last try
// that the deadline did not cut short. An error is ctx's.
func AwaitTalos(ctx context.Context, dial func(context.Context) (net.Conn, error), cas []*x509.Certificate, deadline time.Time, poll time.Duration) (TalosAnswer, error) {
	last := TalosNothing
	for {
		answer, whole := TryTalos(ctx, dial, cas, deadline)
		if whole || last == TalosNothing {
			// (a try that the end of the wait cut short says less than the
			// one before it)
			last = answer
		}
		if answer == TalosConfirmed || answer == TalosOpen {
			return answer, nil
		}
		if err := pause(ctx, max(0, min(poll, time.Until(deadline)))); err != nil {
			return last, err
		}
		if !time.Now().Before(deadline) {
			return last, nil
		}
	}
}

// TryTalos is one try to ask who answers. It ends at the deadline at the
// latest; whole says that it did not have to.
func TryTalos(ctx context.Context, dial func(context.Context) (net.Conn, error), cas []*x509.Certificate, deadline time.Time) (answer TalosAnswer, whole bool) {
	end := time.Now().Add(TalosTry)
	short := end.After(deadline)
	if short {
		end = deadline
	}
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	if conn, err := dial(ctx); err == nil {
		answer = AskTalos(ctx, conn, cas)
	}
	// (a dial that ran into the deadline may be back before ctx notices it)
	return answer, !short || ctx.Err() == nil && time.Now().Before(end)
}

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
