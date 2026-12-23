// Package hetznerrobot integrates Hetzner's dedicated servers through the
// Robot web service (https://robot.hetzner.com/doc/webservice/en.html).
//
// The client is hand-written over the REST API: UMP needs a handful of
// calls, and the API is simple (HTTP basic auth, JSON). Keep in mind that
// Robot allows only 200 requests per hour per account.
package hetznerrobot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ofzhur/ump/internal/provider"
)

// TypeName is the provider type name used in config.yaml.
const TypeName = "hetzner-robot"

// DefaultBaseURL is the Robot web service endpoint.
const DefaultBaseURL = "https://robot-ws.your-server.de"

// Type is the provider type description, registered by provider/all.
var Type = provider.Type{
	Name:         TypeName,
	Kind:         provider.KindBareMetal,
	Description:  "Hetzner dedicated servers (Robot web service)",
	Capabilities: capabilities,
	Fields: []provider.Field{
		{
			Key:      "login",
			Label:    "Web service login",
			Help:     "the Robot web service user, e.g. #ws+AbCdEfGh (Robot: Settings → Web service and app settings)",
			Required: true,
		},
		{
			Key:      "password",
			Label:    "Web service password",
			Secret:   true,
			Required: true,
		},
		{
			Key:     "url",
			Label:   "API base URL",
			Default: DefaultBaseURL,
			Hidden:  true,
		},
	},
	New: newProvider,
}

var capabilities = []provider.Capability{provider.CapInventory, provider.CapDescribe, provider.CapRename, provider.CapReverseDNS, provider.CapPower, provider.CapRescue, provider.CapHardware}

// RescueOS is the rescue system Robot boots.
const RescueOS = "linux"

// powerPoll is how often the power state is checked while waiting for a
// power cycle.
var powerPoll = 3 * time.Second

// Provider is a configured Hetzner Robot account.
type Provider struct {
	account string
	client  *Client

	mu      sync.Mutex
	servers map[int]Server // from the last listing, so PTRs needs no second lookup

	rdns    rdnsCache    // the account's reverse DNS entries, for PTRs
	catalog catalogCache // the product catalog, for Hardware
}

func newProvider(account string, settings map[string]string, opts provider.Options) (provider.Provider, error) {
	base := settings["url"]
	if base == "" {
		base = DefaultBaseURL
	}
	return &Provider{
		account: account,
		client: &Client{
			BaseURL:   base,
			Login:     settings["login"],
			Password:  settings["password"],
			HTTP:      opts.Client(),
			UserAgent: opts.UserAgent,
		},
	}, nil
}

// Type implements provider.Provider.
func (p *Provider) Type() string { return TypeName }

// Account implements provider.Provider.
func (p *Provider) Account() string { return p.account }

// Capabilities implements provider.Provider.
func (p *Provider) Capabilities() []provider.Capability { return capabilities }

// server returns the listing data of a server, from the last listing or
// by looking it up.
func (p *Provider) server(ctx context.Context, m provider.Machine) (Server, error) {
	number, err := strconv.Atoi(m.ID)
	if err != nil {
		return Server{}, fmt.Errorf("%s: %q is not a server number", TypeName, m.ID)
	}
	p.mu.Lock()
	s, ok := p.servers[number]
	p.mu.Unlock()
	if ok {
		return s, nil
	}
	d, err := p.client.GetServer(ctx, number)
	if err != nil {
		return Server{}, err
	}
	return d.Server, nil
}

// addresses returns the single addresses and the prefixes of a server.
func addresses(s Server) (singles, prefixes []string) {
	singles = append(singles, s.ServerIP)
	singles = append(singles, s.IP...)
	for _, sn := range s.Subnet {
		prefixes = append(prefixes, sn.IP+"/"+sn.Mask)
	}
	if s.ServerIPv6Net != "" {
		prefixes = append(prefixes, s.ServerIPv6Net+"/64")
	}
	return singles, prefixes
}

func (p *Provider) number(m provider.Machine) (int, error) {
	n, err := strconv.Atoi(m.ID)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a server number", TypeName, m.ID)
	}
	return n, nil
}

// PowerState implements provider.Power from GET /reset.
func (p *Provider) PowerState(ctx context.Context, m provider.Machine) (provider.PowerState, error) {
	n, err := p.number(m)
	if err != nil {
		return provider.PowerUnknown, err
	}
	r, err := p.client.GetReset(ctx, n)
	if err != nil {
		return provider.PowerUnknown, err
	}
	return powerState(r.OperatingStatus), nil
}

func powerState(operatingStatus string) provider.PowerState {
	switch operatingStatus {
	case "running":
		return provider.PowerOn
	case "shut off":
		return provider.PowerOff
	}
	return provider.PowerUnknown
}

// Reboot implements provider.Power. A hardware or software reset does
// nothing on a server that is switched off, so one that is off is
// switched on instead. A power cycle is a long press of the power button,
// a wait until the server is off, and a short press.
//
// Robot runs a reset when it answers the request (POST /reset has no job
// to wait for), so an error of one reset is a refusal: nothing was done.
// The power cycle's steps after the long press, which Robot carried out,
// fail with a *provider.AcceptedError.
func (p *Provider) Reboot(ctx context.Context, m provider.Machine, mode provider.RebootMode) error {
	n, err := p.number(m)
	if err != nil {
		return err
	}
	r, err := p.client.GetReset(ctx, n)
	if err != nil {
		return err
	}
	if powerState(r.OperatingStatus) == provider.PowerOff {
		return p.client.Reset(ctx, n, "power")
	}
	switch mode {
	case provider.RebootSoft:
		return p.client.Reset(ctx, n, "sw")
	case provider.RebootPowerCycle:
		if err := p.client.Reset(ctx, n, "power_long"); err != nil {
			return err
		}
		if err := p.waitPower(ctx, n, provider.PowerOff); err != nil {
			return provider.Accepted(TypeName, "reset power_long", "waiting for the server to switch off", err)
		}
		return provider.Accepted(TypeName, "reset power_long", "switching the server on again", p.client.Reset(ctx, n, "power"))
	}
	return p.client.Reset(ctx, n, "hw")
}

// PowerOn implements provider.Power with a short press of the power button.
func (p *Provider) PowerOn(ctx context.Context, m provider.Machine) error {
	n, err := p.number(m)
	if err != nil {
		return err
	}
	r, err := p.client.GetReset(ctx, n)
	if err != nil {
		return err
	}
	if powerState(r.OperatingStatus) == provider.PowerOn {
		return nil
	}
	return p.client.Reset(ctx, n, "power")
}

// PowerOff implements provider.Power: a short press of the power button
// asks the operating system to shut down, a long press cuts the power.
func (p *Provider) PowerOff(ctx context.Context, m provider.Machine, hard bool) error {
	n, err := p.number(m)
	if err != nil {
		return err
	}
	r, err := p.client.GetReset(ctx, n)
	if err != nil {
		return err
	}
	if powerState(r.OperatingStatus) == provider.PowerOff {
		return nil
	}
	if hard {
		return p.client.Reset(ctx, n, "power_long")
	}
	return p.client.Reset(ctx, n, "power")
}

func (p *Provider) waitPower(ctx context.Context, n int, want provider.PowerState) error {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		r, err := p.client.GetReset(ctx, n)
		if err != nil {
			return err
		}
		if powerState(r.OperatingStatus) == want {
			return nil
		}
		if time.Now().After(deadline) {
			return &provider.APIError{Provider: TypeName, Message: fmt.Sprintf("server %d did not reach power state %s in time", n, want)}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(powerPoll):
		}
	}
}

// RescueEnabled implements provider.Rescue.
func (p *Provider) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	n, err := p.number(m)
	if err != nil {
		return false, err
	}
	r, err := p.client.GetRescue(ctx, n)
	if err != nil {
		return false, err
	}
	return r.Active, nil
}

// EnableRescue implements provider.Rescue: keys unknown to the account
// are registered first, because Robot only takes fingerprints of
// registered keys; then the rescue system is armed for the next boot.
// RescueInfo.RegisteredKeys names the keys registered, also when a
// later step fails.
func (p *Provider) EnableRescue(ctx context.Context, m provider.Machine, opts provider.RescueOptions) (*provider.RescueInfo, error) {
	n, err := p.number(m)
	if err != nil {
		return nil, err
	}
	var fingerprints, registered []string
	for _, k := range opts.Keys {
		key, created, err := p.client.EnsureKey(ctx, k)
		if err != nil {
			return provider.RegisteredOnly(registered), err
		}
		fingerprints = append(fingerprints, key.Fingerprint)
		if created {
			registered = append(registered, key.Fingerprint)
		}
	}
	r, err := p.client.EnableRescue(ctx, n, fingerprints)
	if err != nil {
		return provider.RegisteredOnly(registered), err
	}
	info := &provider.RescueInfo{Address: m.IPv4, User: "root", Password: r.Password, RegisteredKeys: registered}
	if info.Address == "" {
		info.Address = r.ServerIP
	}
	for _, hk := range r.HostKey {
		info.HostKeys = append(info.HostKeys, strings.TrimSpace(hk.Key.Type+" "+hk.Key.Fingerprint))
		if strings.TrimSpace(hk.Key.Fingerprint) != "" {
			info.HostKeyFingerprints = append(info.HostKeyFingerprints, provider.NewHostKeyFingerprint(hk.Key.Type, hk.Key.Size, hk.Key.Fingerprint))
		}
	}
	return info, nil
}

// ReportsRescueHostKeys implements provider.RescueHostKeyReporter:
// arming the rescue system answers with its host keys' fingerprints.
func (p *Provider) ReportsRescueHostKeys(m provider.Machine) bool { return true }

// RegisterKey implements provider.KeyRegistrar: the account's keys are
// listed (GET /key), and a key that is not among them is registered in
// Robot's key management (POST /key). One request for a key the account
// has, two for one it does not.
func (p *Provider) RegisterKey(ctx context.Context, k provider.PublicKey) (provider.RegisteredKey, error) {
	key, created, err := p.client.EnsureKey(ctx, k)
	if err != nil {
		return provider.RegisteredKey{}, err
	}
	if key.Fingerprint == "" { // an empty answer, say: nothing tells whether the key is there
		return provider.RegisteredKey{}, &provider.APIError{Provider: TypeName, Message: "unexpected response: no key in it"}
	}
	return provider.RegisteredKey{Name: key.Name, Fingerprint: strings.ToLower(key.Fingerprint), Created: created}, nil
}

// RemoveKey implements provider.KeyRemover: DELETE /key/{fingerprint}
// removes the key from Robot's key management, one request.
func (p *Provider) RemoveKey(ctx context.Context, k provider.PublicKey) error {
	fp, err := provider.KeyFingerprint(k)
	if err != nil {
		return fmt.Errorf("%s: %w", TypeName, err)
	}
	return p.client.DeleteKey(ctx, fp)
}

// DisableRescue implements provider.Rescue.
func (p *Provider) DisableRescue(ctx context.Context, m provider.Machine) error {
	n, err := p.number(m)
	if err != nil {
		return err
	}
	r, err := p.client.GetRescue(ctx, n)
	if err != nil || !r.Active {
		return err
	}
	return p.client.DisableRescue(ctx, n)
}

// PTRs implements provider.ReverseDNS from the account-wide entry list.
func (p *Provider) PTRs(ctx context.Context, m provider.Machine) ([]provider.PTR, error) {
	s, err := p.server(ctx, m)
	if err != nil {
		return nil, err
	}
	entries, err := p.allRDNS(ctx)
	if err != nil {
		return nil, err
	}
	singles, prefixes := addresses(s)
	byIP := map[string]string{}
	for _, e := range entries {
		if a, err := netip.ParseAddr(e.IP); err == nil && provider.Contains(a, singles, prefixes) {
			byIP[a.String()] = e.PTR
		}
	}
	out := []provider.PTR{{IP: s.ServerIP, Name: byIP[s.ServerIP]}}
	delete(byIP, s.ServerIP)
	others := make([]string, 0, len(byIP))
	for ip := range byIP {
		others = append(others, ip)
	}
	sort.Strings(others)
	for _, ip := range others {
		out = append(out, provider.PTR{IP: ip, Name: byIP[ip]})
	}
	return out, nil
}

// SetPTR implements provider.ReverseDNS.
func (p *Provider) SetPTR(ctx context.Context, m provider.Machine, ip netip.Addr, name string) error {
	s, err := p.server(ctx, m)
	if err != nil {
		return err
	}
	if singles, prefixes := addresses(s); !provider.Contains(ip, singles, prefixes) {
		return fmt.Errorf("%s: address %s does not belong to server %s", TypeName, ip, m.ID)
	}
	// the entries are dropped after the change, also when it failed (it
	// may have gone through), and not before it is done: a list fetched
	// meanwhile may not have it yet, and a fetch that started before
	// keeps nothing (rdnsCache)
	defer p.rdns.drop()
	if name == "" {
		return p.client.DeleteRDNS(ctx, ip.String())
	}
	return p.client.SetRDNS(ctx, ip.String(), name)
}

// rdnsTTL is how long a Provider keeps the account's reverse DNS
// entries before it asks Robot again, so that a program that keeps the
// provider sees entries changed elsewhere (Robot's web interface,
// another program) without spending a request per lookup.
var rdnsTTL = 10 * time.Minute

// rdnsRetry is how long a Provider waits after a failed fetch of the
// reverse DNS entries (a rate limit, an outage) before it asks Robot
// again, as for the product catalog, so that lookups of a fleet one
// after another do not each spend a request.
var rdnsRetry = time.Minute

// rdnsFetchTimeout bounds a fetch of the reverse DNS entries, which goes
// on when the caller that started it gives up: callers without a
// deadline, and an HTTP client without a timeout, do not wait for ever.
var rdnsFetchTimeout = 2 * time.Minute

// rdnsCache is the account's reverse DNS entries as a Provider last
// fetched them, or why it has none; valid until until. It has a lock of
// its own, never held during a request, so that a fetch keeps no other
// call of the Provider waiting. As for the product catalog, one fetch
// runs at a time and the callers at the same time wait for it. SetPTR
// drops the entries (drop) and counts gen up, so that a fetch that
// started before the change was done keeps nothing: its list may not
// have the change.
type rdnsCache struct {
	mu       sync.Mutex
	entries  []RDNS
	ok       bool // entries were fetched since the last drop
	err      error
	until    time.Time // zero: Robot is asked at the next call
	gen      uint64    // drops so far
	fetching *rdnsFetch
}

// rdnsFetch is one fetch of the reverse DNS entries and what it gives its
// callers; done is closed when it has ended.
type rdnsFetch struct {
	done    chan struct{}
	entries []RDNS
	err     error
}

// drop forgets the entries and a fetch in flight: the next call asks
// Robot again.
func (c *rdnsCache) drop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries, c.ok, c.err, c.until = nil, false, nil, time.Time{}
	c.gen++
	c.fetching = nil
}

// allRDNS returns the account's reverse DNS entries (GET /rdns), from
// the last fetch while it is younger than rdnsTTL and SetPTR changed
// nothing since. A failed fetch (no answer within rdnsFetchTimeout
// included) is kept for rdnsRetry, during which the entries fetched
// before, if any, are returned in its place. The fetch does not end with
// the context of the caller that started it: each caller waits for it
// only as long as its own context lets it, and one that leaves early
// leaves the fetch to the others.
func (p *Provider) allRDNS(ctx context.Context) ([]RDNS, error) {
	c := &p.rdns
	c.mu.Lock()
	if now().Before(c.until) {
		defer c.mu.Unlock()
		return c.entries, c.err
	}
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("%s: reverse DNS entries: %w", TypeName, err)
	}
	f := c.fetching
	if f == nil {
		f = &rdnsFetch{done: make(chan struct{})}
		c.fetching = f
		go p.fetchRDNS(context.WithoutCancel(ctx), f, c.gen)
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.entries, f.err
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: waiting for the reverse DNS entries: %w", TypeName, ctx.Err())
	}
}

// fetchRDNS asks Robot for the reverse DNS entries, keeps the result in
// the cache (see allRDNS) unless the entries were dropped since gen, and
// closes f.done. A fetch whose entries were dropped meanwhile gives its
// callers what it got, as they asked before the change was done.
func (p *Provider) fetchRDNS(ctx context.Context, f *rdnsFetch, gen uint64) {
	ctx, cancel := context.WithTimeout(ctx, rdnsFetchTimeout)
	defer cancel()
	entries, err := p.client.ListRDNS(ctx)
	c := &p.rdns
	c.mu.Lock()
	defer c.mu.Unlock()
	defer close(f.done)
	if c.fetching == f {
		c.fetching = nil
	}
	if c.gen != gen {
		f.entries, f.err = entries, err
		return
	}
	switch {
	case err == nil:
		c.entries, c.ok, c.err, c.until = entries, true, nil, now().Add(rdnsTTL)
	case c.ok:
		// for now: the entries fetched before serve until Robot is asked again
		c.err, c.until = nil, now().Add(rdnsRetry)
	default:
		c.err, c.until = err, now().Add(rdnsRetry)
	}
	f.entries, f.err = c.entries, c.err
}

// Preflight implements provider.Preflight: the Robot firewall is
// stateless, so a server behind an active one gets no UDP answers unless
// a rule lets them in. DNS answers from resolvers outside Hetzner (UMP's
// systems use public ones) then never arrive: lookups time out until
// systemd-resolved falls back to TCP, a minute or more after every boot,
// and downloads of the installation fail meanwhile.
func (p *Provider) Preflight(ctx context.Context, m provider.Machine) ([]string, error) {
	n, err := p.number(m)
	if err != nil {
		return nil, err
	}
	fw, err := p.client.GetFirewall(ctx, n)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	if fw.Status != "active" || acceptsDNSAnswers(fw.Rules.Input) {
		return nil, nil
	}
	return []string{fmt.Sprintf("the Robot firewall of %s lets no UDP answers in, so DNS lookups of resolvers outside Hetzner time out in the rescue system and the new system until they fall back to TCP, and downloads of the installation can fail; add an input rule (protocol udp, source port 53, accept) at Robot, Firewall", m.Ref())}, nil
}

// acceptsDNSAnswers reports whether a stateless rule list accepts UDP
// from any address's port 53 to the ephemeral ports Linux uses.
func acceptsDNSAnswers(rules []FirewallRule) bool {
	for _, r := range rules {
		if r.Action != "accept" || r.SrcIP != "" || r.DstIP != "" || r.TCPFlags != "" {
			continue
		}
		if r.IPVersion != "" && r.IPVersion != "ipv4" {
			continue
		}
		if r.Protocol != "" && r.Protocol != "udp" {
			continue
		}
		if portsCover(r.SrcPort, 53, 53) && portsCover(r.DstPort, 32768, 60999) {
			return true
		}
	}
	return false
}

// portsCover reports whether a Robot port list ("53", "80,443",
// "32768-65535"; empty for every port) contains all of lo-hi.
func portsCover(list string, lo, hi int) bool {
	if list == "" {
		return true
	}
	for _, item := range strings.Split(list, ",") {
		a, b, isRange := strings.Cut(strings.TrimSpace(item), "-")
		from, err := strconv.Atoi(a)
		if err != nil {
			continue
		}
		to := from
		if isRange {
			if to, err = strconv.Atoi(b); err != nil {
				continue
			}
		}
		if from <= lo && hi <= to {
			return true
		}
	}
	return false
}

// Rename implements provider.Renamer by setting the Robot server name.
func (p *Provider) Rename(ctx context.Context, m provider.Machine, name string) (provider.Machine, error) {
	number, err := strconv.Atoi(m.ID)
	if err != nil {
		return provider.Machine{}, fmt.Errorf("%s: %q is not a server number", TypeName, m.ID)
	}
	s, err := p.client.RenameServer(ctx, number, name)
	if err != nil {
		return provider.Machine{}, err
	}
	return p.machine(s.Server), nil
}

// Describe implements provider.Describer: the server's contract, the
// hardware of its product where the product catalog describes it (see
// Hardware), its addresses and features, and when the server supports
// them its power state (GET /reset) and rescue system state (GET
// /boot/rescue).
func (p *Provider) Describe(ctx context.Context, m provider.Machine) (*provider.Details, error) {
	number, err := strconv.Atoi(m.ID)
	if err != nil {
		return nil, fmt.Errorf("%s: %q is not a server number", TypeName, m.ID)
	}
	s, err := p.client.GetServer(ctx, number)
	if err != nil {
		return nil, err
	}
	d := &provider.Details{Machine: p.machine(s.Server)}

	contract := provider.Section{Name: "Contract"}
	contract.Add("product", s.Product).Add("datacenter", s.DC).Add("traffic", s.Traffic).
		Add("paid_until", s.PaidUntil).Add("cancelled", s.Cancelled).Add("status", s.Status)
	var storagebox any
	if s.LinkedStoragebox != nil {
		storagebox = *s.LinkedStoragebox
	}
	contract.Add("linked_storagebox", storagebox)
	d.Sections = append(d.Sections, contract)

	// a product the catalog does not describe (an auction server) has no
	// hardware section
	if hw, err := p.hardware(ctx, s.Product); err == nil {
		d.Sections = append(d.Sections, hardwareSection(hw))
	} else if !errors.Is(err, provider.ErrHardwareUnknown) {
		d.Sections = append(d.Sections, provider.ErrorSection("Hardware", err))
	}

	extra, subnets := []string{}, []string{}
	for _, ip := range s.IP {
		if ip != s.ServerIP {
			extra = append(extra, ip)
		}
	}
	for _, sn := range s.Subnet {
		subnets = append(subnets, sn.IP+"/"+sn.Mask)
	}
	addresses := provider.Section{Name: "Addresses"}
	addresses.AddLabeled("primary_ip", "Primary IP", s.ServerIP).AddLabeled("additional_ips", "Additional IPs", extra).Add("subnets", subnets)

	features := provider.Section{Name: "Features"}
	features.Add("reset", s.Reset).Add("rescue", s.Rescue).Add("vnc", s.VNC).Add("windows", s.Windows).
		Add("plesk", s.Plesk).Add("cpanel", s.CPanel).Add("wol", s.WOL).Add("hot_swap", s.HotSwap)
	d.Sections = append(d.Sections, addresses, features)

	if r, err := p.client.GetReset(ctx, number); err == nil {
		power := provider.Section{Name: "Power"}
		power.Add("state", r.OperatingStatus).Add("reset_types", nonNil(r.Type))
		d.Sections = append(d.Sections, power)
	} else if !isNotFound(err) {
		d.Sections = append(d.Sections, provider.ErrorSection("Power", err))
	}
	if r, err := p.client.GetRescue(ctx, number); err == nil {
		keys := []string{}
		for _, k := range r.AuthorizedKey {
			keys = append(keys, k.Key.Name+" ("+k.Key.Fingerprint+")")
		}
		rescue := provider.Section{Name: "Rescue"}
		rescue.Add("active", r.Active).Add("systems", r.Systems()).Add("architectures", r.Architectures()).Add("authorized_keys", keys)
		d.Sections = append(d.Sections, rescue)
	} else if !isNotFound(err) {
		d.Sections = append(d.Sections, provider.ErrorSection("Rescue", err))
	}
	return d, nil
}

func isNotFound(err error) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// List implements provider.Inventory. A server's status is its power
// state (running, off) where Robot knows it, else Robot's own status of
// the server (ready, in process), which is about the contract, not the
// machine. The power state is in GET /reset/{number} only (the list GET
// /reset leaves it out), so it is asked per ready server, a few at a
// time; the first refusal (Robot limits its API per hour) stops the
// asking, and the servers not asked keep Robot's status.
func (p *Provider) List(ctx context.Context) ([]provider.Machine, error) {
	servers, err := p.client.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	power := p.powerStates(ctx, servers)
	out := make([]provider.Machine, 0, len(servers))
	p.mu.Lock()
	p.servers = make(map[int]Server, len(servers))
	for _, s := range servers {
		p.servers[s.ServerNumber] = s
	}
	p.mu.Unlock()
	for _, s := range servers {
		m := p.machine(s)
		if m.Status == "ready" {
			switch powerState(power[s.ServerNumber]) {
			case provider.PowerOn:
				m.Status = "running"
			case provider.PowerOff:
				m.Status = "off"
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// powerParallel is how many power states are asked at once.
const powerParallel = 4

// powerStates asks Robot for the power state of every ready server
// (operating_status of GET /reset/{number}), powerParallel at a time,
// and stops at the first error; it returns what it got, by number.
func (p *Provider) powerStates(ctx context.Context, servers []Server) map[int]string {
	var (
		mu      sync.Mutex
		out     = map[int]string{}
		stopped bool
		wg      sync.WaitGroup
		slots   = make(chan struct{}, powerParallel)
	)
	for _, s := range servers {
		if !strings.EqualFold(s.Status, "ready") || s.Cancelled {
			continue
		}
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			mu.Lock()
			skip := stopped
			mu.Unlock()
			if skip || ctx.Err() != nil {
				return
			}
			r, err := p.client.GetReset(ctx, n)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				stopped = true
				return
			}
			out[n] = r.OperatingStatus
		}(s.ServerNumber)
	}
	wg.Wait()
	return out
}

func (p *Provider) machine(s Server) provider.Machine {
	m := provider.Machine{
		Provider: TypeName,
		Account:  p.account,
		ID:       strconv.Itoa(s.ServerNumber),
		Name:     s.ServerName,
		Kind:     provider.KindBareMetal,
		Location: strings.ToLower(s.DC),
		Product:  s.Product,
		Status:   strings.ToLower(s.Status),
	}
	// Hetzner's Ampere servers are the RX line; of the others Robot says
	// nothing that tells
	if strings.HasPrefix(strings.ToUpper(s.Product), "RX") {
		m.Arch = "arm64"
	}
	if m.Name == "" {
		m.Name = m.ID
	}
	if strings.Contains(s.ServerIP, ":") {
		m.IPv6 = s.ServerIP
	} else {
		m.IPv4 = s.ServerIP
	}
	for _, sn := range s.Subnet {
		if strings.Contains(sn.IP, ":") {
			m.IPv6 = sn.IP + "/" + sn.Mask
			break
		}
	}
	if m.IPv6 == "" && s.ServerIPv6Net != "" {
		m.IPv6 = s.ServerIPv6Net + "/64"
	}
	if s.Cancelled {
		m.Status = "cancelled"
	}
	return m
}

// Server is a dedicated server as returned by GET /server.
type Server struct {
	ServerIP      string   `json:"server_ip"`
	ServerIPv6Net string   `json:"server_ipv6_net"`
	ServerNumber  int      `json:"server_number"`
	ServerName    string   `json:"server_name"`
	Product       string   `json:"product"`
	DC            string   `json:"dc"`
	Traffic       string   `json:"traffic"`
	Status        string   `json:"status"`
	Cancelled     bool     `json:"cancelled"`
	PaidUntil     string   `json:"paid_until"`
	IP            []string `json:"ip"`
	Subnet        []Subnet `json:"subnet"`
}

// ServerDetail is GET /server/{server-number}: the listing fields plus
// which features the server supports.
type ServerDetail struct {
	Server
	Reset            bool `json:"reset"`
	Rescue           bool `json:"rescue"`
	VNC              bool `json:"vnc"`
	Windows          bool `json:"windows"`
	Plesk            bool `json:"plesk"`
	CPanel           bool `json:"cpanel"`
	WOL              bool `json:"wol"`
	HotSwap          bool `json:"hot_swap"`
	LinkedStoragebox *int `json:"linked_storagebox"`
}

// ResetInfo is GET /reset/{server-number}: the reset types the server
// supports and its power state ("running", "shut off", "not supported").
type ResetInfo struct {
	Type            []string `json:"type"`
	OperatingStatus string   `json:"operating_status"`
}

// RescueInfo is GET /boot/{server-number}/rescue, and the answer to
// enabling it (then with the generated password). OS and Arch are the
// lists of options while the rescue system is inactive and the chosen
// values once it is active; Systems and Architectures read both.
type RescueInfo struct {
	ServerIP      string `json:"server_ip"`
	OS            any    `json:"os"`
	Arch          any    `json:"arch"`
	Active        bool   `json:"active"`
	Password      string `json:"password"`
	AuthorizedKey []struct {
		Key struct {
			Name        string `json:"name"`
			Fingerprint string `json:"fingerprint"`
			Type        string `json:"type"`
			Size        int    `json:"size"`
		} `json:"key"`
	} `json:"authorized_key"`
	HostKey []struct {
		Key struct {
			Fingerprint string `json:"fingerprint"`
			Type        string `json:"type"`
			Size        int    `json:"size"`
		} `json:"key"`
	} `json:"host_key"`
}

// Key is an SSH public key registered at the account (GET /key).
type Key struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type"`
	Size        int    `json:"size"`
	Data        string `json:"data"`
}

// RDNS is one reverse DNS entry of the account (GET /rdns).
type RDNS struct {
	IP  string `json:"ip"`
	PTR string `json:"ptr"`
}

// Systems returns the rescue operating systems (available, or the active one).
func (r *RescueInfo) Systems() []string { return anyStrings(r.OS) }

// Architectures returns the rescue architectures (available, or the active one).
func (r *RescueInfo) Architectures() []string { return anyStrings(r.Arch) }

func anyStrings(v any) []string {
	switch x := v.(type) {
	case nil:
		return []string{}
	case string:
		return []string{x}
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			out = append(out, anyString(e))
		}
		return out
	}
	return []string{anyString(v)}
}

func anyString(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

// Subnet is an address block assigned to a server.
type Subnet struct {
	IP   string `json:"ip"`
	Mask string `json:"mask"`
}

// Client is a minimal Robot web service client.
type Client struct {
	BaseURL   string
	Login     string
	Password  string
	UserAgent string
	HTTP      *http.Client
}

// ListServers returns all servers of the account.
func (c *Client) ListServers(ctx context.Context) ([]Server, error) {
	var raw []struct {
		Server Server `json:"server"`
	}
	if err := c.get(ctx, "/server", &raw); err != nil {
		var apiErr *provider.APIError
		// Robot answers 404 SERVER_NOT_FOUND for an account without servers.
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound && apiErr.Code == "SERVER_NOT_FOUND" {
			return nil, nil
		}
		return nil, err
	}
	out := make([]Server, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.Server)
	}
	return out, nil
}

// GetServer returns one server with its feature flags.
func (c *Client) GetServer(ctx context.Context, number int) (*ServerDetail, error) {
	var raw struct {
		Server ServerDetail `json:"server"`
	}
	if err := c.get(ctx, "/server/"+strconv.Itoa(number), &raw); err != nil {
		return nil, err
	}
	return &raw.Server, nil
}

// GetReset returns the reset options and power state of a server.
func (c *Client) GetReset(ctx context.Context, number int) (*ResetInfo, error) {
	var raw struct {
		Reset ResetInfo `json:"reset"`
	}
	if err := c.get(ctx, "/reset/"+strconv.Itoa(number), &raw); err != nil {
		return nil, err
	}
	return &raw.Reset, nil
}

// GetRescue returns the rescue system state of a server.
func (c *Client) GetRescue(ctx context.Context, number int) (*RescueInfo, error) {
	var raw struct {
		Rescue RescueInfo `json:"rescue"`
	}
	if err := c.get(ctx, "/boot/"+strconv.Itoa(number)+"/rescue", &raw); err != nil {
		return nil, err
	}
	return &raw.Rescue, nil
}

// Firewall is the Robot firewall of a server (GET /firewall/{server-number}).
type Firewall struct {
	Status string `json:"status"`
	Rules  struct {
		Input []FirewallRule `json:"input"`
	} `json:"rules"`
}

// FirewallRule is one rule of a Robot firewall; empty fields match
// everything.
type FirewallRule struct {
	Name      string `json:"name"`
	IPVersion string `json:"ip_version"`
	SrcIP     string `json:"src_ip"`
	DstIP     string `json:"dst_ip"`
	SrcPort   string `json:"src_port"`
	DstPort   string `json:"dst_port"`
	Protocol  string `json:"protocol"`
	TCPFlags  string `json:"tcp_flags"`
	Action    string `json:"action"`
}

// GetFirewall returns the firewall of a server.
func (c *Client) GetFirewall(ctx context.Context, number int) (*Firewall, error) {
	var raw struct {
		Firewall Firewall `json:"firewall"`
	}
	if err := c.get(ctx, "/firewall/"+strconv.Itoa(number), &raw); err != nil {
		return nil, err
	}
	return &raw.Firewall, nil
}

// RenameServer sets the server name (POST /server/{server-number}).
func (c *Client) RenameServer(ctx context.Context, number int, name string) (*ServerDetail, error) {
	var raw struct {
		Server ServerDetail `json:"server"`
	}
	if err := c.postForm(ctx, "/server/"+strconv.Itoa(number), url.Values{"server_name": {name}}, &raw); err != nil {
		return nil, err
	}
	return &raw.Server, nil
}

// Reset triggers a reset of the given type: sw, hw, power, power_long.
// "man" (a technician) is deliberately not offered.
func (c *Client) Reset(ctx context.Context, number int, typ string) error {
	return c.postForm(ctx, "/reset/"+strconv.Itoa(number), url.Values{"type": {typ}}, nil)
}

// ListKeys returns the SSH keys registered at the account.
func (c *Client) ListKeys(ctx context.Context) ([]Key, error) {
	var raw []struct {
		Key Key `json:"key"`
	}
	if err := c.get(ctx, "/key", &raw); err != nil {
		if isCode(err, http.StatusNotFound, "NOT_FOUND") {
			return nil, nil
		}
		return nil, err
	}
	out := make([]Key, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.Key)
	}
	return out, nil
}

// EnsureKey returns the registered key with k's MD5 fingerprint (its
// Fingerprint, else that of its Data) as Robot has it, registering k
// when the account does not have it yet; created says that it did. A
// key without a fingerprint to find it by is refused before any request.
func (c *Client) EnsureKey(ctx context.Context, k provider.PublicKey) (key Key, created bool, err error) {
	fp, err := provider.KeyFingerprint(k)
	if err != nil {
		return Key{}, false, fmt.Errorf("%s: %w", TypeName, err)
	}
	keys, err := c.ListKeys(ctx)
	if err != nil {
		return Key{}, false, err
	}
	for _, have := range keys {
		if strings.EqualFold(have.Fingerprint, fp) {
			return have, false, nil
		}
	}
	var raw struct {
		Key Key `json:"key"`
	}
	if err := c.postForm(ctx, "/key", url.Values{"name": {k.Name}, "data": {k.Data}}, &raw); err != nil {
		return Key{}, false, err
	}
	return raw.Key, true, nil
}

// DeleteKey removes a key from the account's key management (DELETE
// /key/{fingerprint}); a key the account does not have is not an error.
func (c *Client) DeleteKey(ctx context.Context, fingerprint string) error {
	err := c.do(ctx, http.MethodDelete, "/key/"+url.PathEscape(fingerprint), "", nil, nil)
	if isNotFound(err) {
		return nil
	}
	return err
}

// EnableRescue arms the rescue system (POST /boot/{n}/rescue) with the
// fingerprints of registered keys; without keys Robot generates a
// password, which the answer carries.
func (c *Client) EnableRescue(ctx context.Context, number int, fingerprints []string) (*RescueInfo, error) {
	form := url.Values{"os": {RescueOS}}
	for _, fp := range fingerprints {
		form.Add("authorized_key[]", fp)
	}
	var raw struct {
		Rescue RescueInfo `json:"rescue"`
	}
	if err := c.postForm(ctx, "/boot/"+strconv.Itoa(number)+"/rescue", form, &raw); err != nil {
		return nil, err
	}
	return &raw.Rescue, nil
}

// DisableRescue disarms the rescue system (DELETE /boot/{n}/rescue).
func (c *Client) DisableRescue(ctx context.Context, number int) error {
	return c.do(ctx, http.MethodDelete, "/boot/"+strconv.Itoa(number)+"/rescue", "", nil, nil)
}

// ListRDNS returns every reverse DNS entry of the account.
func (c *Client) ListRDNS(ctx context.Context) ([]RDNS, error) {
	var raw []struct {
		RDNS RDNS `json:"rdns"`
	}
	if err := c.get(ctx, "/rdns", &raw); err != nil {
		if isCode(err, http.StatusNotFound, "RDNS_NOT_FOUND") {
			return nil, nil
		}
		return nil, err
	}
	out := make([]RDNS, 0, len(raw))
	for _, r := range raw {
		out = append(out, r.RDNS)
	}
	return out, nil
}

// SetRDNS creates or updates the reverse DNS entry of an address.
func (c *Client) SetRDNS(ctx context.Context, ip, ptr string) error {
	form := url.Values{"ptr": {ptr}}
	err := c.postForm(ctx, "/rdns/"+url.PathEscape(ip), form, nil)
	if isCode(err, http.StatusNotFound, "RDNS_NOT_FOUND") {
		// no entry yet: the Robot wants PUT for creation
		return c.do(ctx, http.MethodPut, "/rdns/"+url.PathEscape(ip), "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), nil)
	}
	return err
}

// DeleteRDNS removes the reverse DNS entry of an address; a missing entry
// is not an error.
func (c *Client) DeleteRDNS(ctx context.Context, ip string) error {
	err := c.do(ctx, http.MethodDelete, "/rdns/"+url.PathEscape(ip), "", nil, nil)
	if isCode(err, http.StatusNotFound, "RDNS_NOT_FOUND") {
		return nil
	}
	return err
}

func isCode(err error, status int, code string) bool {
	var apiErr *provider.APIError
	return errors.As(err, &apiErr) && apiErr.Status == status && apiErr.Code == code
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, "", nil, out)
}

// postForm sends form-encoded data, which is what the Robot API expects
// for writes.
func (c *Client) postForm(ctx context.Context, path string, form url.Values, out any) error {
	return c.do(ctx, http.MethodPost, path, "application/x-www-form-urlencoded", strings.NewReader(form.Encode()), out)
}

func (c *Client) do(ctx context.Context, method, path, contentType string, body io.Reader, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, body)
	if err != nil {
		return &provider.APIError{Provider: TypeName, Message: err.Error()}
	}
	req.SetBasicAuth(c.Login, c.Password)
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return &provider.APIError{Provider: TypeName, Message: err.Error()}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return &provider.APIError{Provider: TypeName, Status: resp.StatusCode, Message: "reading response: " + err.Error()}
	}
	if resp.StatusCode/100 != 2 {
		return parseError(resp.StatusCode, data)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &provider.APIError{Provider: TypeName, Status: resp.StatusCode, Message: "unexpected response: " + err.Error()}
	}
	return nil
}

func parseError(status int, body []byte) error {
	apiErr := &provider.APIError{Provider: TypeName, Status: status}
	var e struct {
		Error struct {
			Status  int    `json:"status"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.Code != "" {
		apiErr.Code = e.Error.Code
		apiErr.Message = e.Error.Message
	}
	switch {
	case status == http.StatusUnauthorized:
		apiErr.Message = "authentication failed (check the web service login and password)"
	case apiErr.Code == "INVALID_INPUT":
		apiErr.Message = "the Robot API rejected the input"
		if e.Error.Message != "" {
			apiErr.Message += ": " + e.Error.Message
		}
	case apiErr.Code == "IP_NOT_FOUND":
		apiErr.Message = "the address is not assigned to this account"
	case apiErr.Code == "RESET_MANUAL_ACTIVE":
		apiErr.Message = "a manual reset is already in progress"
	case apiErr.Code == "RESET_FAILED":
		apiErr.Message = "the reset failed at Hetzner; try again or contact support"
	case apiErr.Code == "BOOT_ALREADY_ENABLED":
		apiErr.Message = "another boot option is already active; disable it first"
	case apiErr.Code == "RATE_LIMIT_EXCEEDED":
		apiErr.Message = "rate limit exceeded (the Robot API allows 200 requests per hour)"
	case apiErr.Message == "":
		apiErr.Message = http.StatusText(status)
	}
	return apiErr
}
