// Package hetznercloud integrates Hetzner Cloud servers through the Cloud
// API (https://docs.hetzner.cloud/).
//
// The client is hand-written over the REST API rather than using the
// official SDK, which pulls in Prometheus and protobuf for a listing that
// needs one paginated call.
package hetznercloud

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ofzhur/ump/internal/provider"
)

// TypeName is the provider type name used in config.yaml.
const TypeName = "hetzner-cloud"

// DefaultBaseURL is the Hetzner Cloud API endpoint.
const DefaultBaseURL = "https://api.hetzner.cloud/v1"

const perPage = 50

// Type is the provider type description, registered by provider/all.
var Type = provider.Type{
	Name:         TypeName,
	Kind:         provider.KindCloud,
	Description:  "Hetzner Cloud servers",
	Capabilities: capabilities,
	Fields: []provider.Field{
		{
			Key:      "token",
			Label:    "API token",
			Help:     "a project API token; read permission is enough for listing (Cloud Console: project → Security → API tokens)",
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

// RescueType is the rescue system Hetzner Cloud boots.
const RescueType = "linux64"

// actionPoll is how often a running action is checked.
var actionPoll = time.Second

// Provider is a configured Hetzner Cloud project.
type Provider struct {
	account string
	client  *Client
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
			Token:     settings["token"],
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

func (p *Provider) serverID(m provider.Machine) (int64, error) {
	id, err := strconv.ParseInt(m.ID, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a server ID", TypeName, m.ID)
	}
	return id, nil
}

// PowerState implements provider.Power from the server status.
func (p *Provider) PowerState(ctx context.Context, m provider.Machine) (provider.PowerState, error) {
	id, err := p.serverID(m)
	if err != nil {
		return provider.PowerUnknown, err
	}
	s, err := p.client.GetServer(ctx, id)
	if err != nil {
		return provider.PowerUnknown, err
	}
	switch s.Status {
	case "running":
		return provider.PowerOn, nil
	case "off":
		return provider.PowerOff, nil
	}
	return provider.PowerUnknown, nil
}

// Reboot implements provider.Power with the reboot (ACPI), reset or
// poweroff+poweron actions; it returns when the action completed. Once
// Hetzner accepted an action, a failure after (waiting for it, or the
// poweron of a power cycle) is a *provider.AcceptedError.
func (p *Provider) Reboot(ctx context.Context, m provider.Machine, mode provider.RebootMode) error {
	id, err := p.serverID(m)
	if err != nil {
		return err
	}
	switch mode {
	case provider.RebootSoft:
		return p.client.RunServerAction(ctx, id, "reboot")
	case provider.RebootPowerCycle:
		if err := p.client.RunServerAction(ctx, id, "poweroff"); err != nil {
			return err
		}
		return provider.Accepted(TypeName, "poweroff", "switching the power on again", p.client.RunServerAction(ctx, id, "poweron"))
	}
	return p.client.RunServerAction(ctx, id, "reset")
}

// PowerOn implements provider.Power.
func (p *Provider) PowerOn(ctx context.Context, m provider.Machine) error {
	id, err := p.serverID(m)
	if err != nil {
		return err
	}
	return p.client.RunServerAction(ctx, id, "poweron")
}

// PowerOff implements provider.Power: shutdown (ACPI) or poweroff.
func (p *Provider) PowerOff(ctx context.Context, m provider.Machine, hard bool) error {
	id, err := p.serverID(m)
	if err != nil {
		return err
	}
	if hard {
		return p.client.RunServerAction(ctx, id, "poweroff")
	}
	return p.client.RunServerAction(ctx, id, "shutdown")
}

// RescueEnabled implements provider.Rescue.
func (p *Provider) RescueEnabled(ctx context.Context, m provider.Machine) (bool, error) {
	id, err := p.serverID(m)
	if err != nil {
		return false, err
	}
	s, err := p.client.GetServer(ctx, id)
	if err != nil {
		return false, err
	}
	return s.RescueEnabled, nil
}

// EnableRescue implements provider.Rescue: the keys are registered in
// the project when their fingerprints are unknown, then the rescue
// system is armed for the next boot. The root password Hetzner issues is
// returned; the caller reboots the machine. RescueInfo.RegisteredKeys
// names the keys registered, also when a later step fails.
func (p *Provider) EnableRescue(ctx context.Context, m provider.Machine, opts provider.RescueOptions) (*provider.RescueInfo, error) {
	id, err := p.serverID(m)
	if err != nil {
		return nil, err
	}
	var keyIDs []int64
	var registered []string
	for _, k := range opts.Keys {
		key, created, err := p.client.EnsureSSHKey(ctx, k)
		if err != nil {
			return provider.RegisteredOnly(registered), err
		}
		keyIDs = append(keyIDs, key.ID)
		if created {
			fp, _ := provider.KeyFingerprint(k) // EnsureSSHKey read it already
			registered = append(registered, fp)
		}
	}
	password, err := p.client.EnableRescue(ctx, id, keyIDs)
	if err != nil {
		return provider.RegisteredOnly(registered), err
	}
	return &provider.RescueInfo{Address: m.IPv4, User: "root", Password: password, RegisteredKeys: registered}, nil
}

// RegisterKey implements provider.KeyRegistrar: the key is looked up by
// its fingerprint (GET /ssh_keys?fingerprint=) and registered when the
// project does not have it (POST /ssh_keys, a second time under another
// name when its own is taken). A token with read permission only finds a
// key that is there and is refused for one that is not.
func (p *Provider) RegisterKey(ctx context.Context, k provider.PublicKey) (provider.RegisteredKey, error) {
	key, created, err := p.client.EnsureSSHKey(ctx, k)
	if err != nil {
		return provider.RegisteredKey{}, err
	}
	if key.Fingerprint == "" { // an empty answer, say: nothing tells whether the key is there
		return provider.RegisteredKey{}, &provider.APIError{Provider: TypeName, Message: "unexpected response: no key in it"}
	}
	return provider.RegisteredKey{Name: key.Name, Fingerprint: strings.ToLower(key.Fingerprint), Created: created}, nil
}

// RemoveKey implements provider.KeyRemover: the project's SSH key with
// the key's fingerprint (GET /ssh_keys?fingerprint=) is deleted (DELETE
// /ssh_keys/{id}). A token with read permission only is refused.
func (p *Provider) RemoveKey(ctx context.Context, k provider.PublicKey) error {
	fp, err := provider.KeyFingerprint(k)
	if err != nil {
		return fmt.Errorf("%s: %w", TypeName, err)
	}
	keys, err := p.client.SSHKeysByFingerprint(ctx, fp)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := p.client.DeleteSSHKey(ctx, key.ID); err != nil {
			return err
		}
	}
	return nil
}

// DisableRescue implements provider.Rescue.
func (p *Provider) DisableRescue(ctx context.Context, m provider.Machine) error {
	id, err := p.serverID(m)
	if err != nil {
		return err
	}
	enabled, err := p.RescueEnabled(ctx, m)
	if err != nil || !enabled {
		return err
	}
	return p.client.RunServerAction(ctx, id, "disable_rescue")
}

// PTRs implements provider.ReverseDNS. Hetzner Cloud always has an entry
// for the IPv4 (its default points to clients.your-server.de).
func (p *Provider) PTRs(ctx context.Context, m provider.Machine) ([]provider.PTR, error) {
	id, err := strconv.ParseInt(m.ID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%s: %q is not a server ID", TypeName, m.ID)
	}
	s, err := p.client.GetServer(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []provider.PTR
	if s.PublicNet.IPv4 != nil {
		out = append(out, provider.PTR{IP: s.PublicNet.IPv4.IP, Name: s.PublicNet.IPv4.ptrV4()})
	}
	if s.PublicNet.IPv6 != nil {
		for _, e := range s.PublicNet.IPv6.ptrV6Entries() {
			out = append(out, provider.PTR{IP: e.IP, Name: e.DNSPtr})
		}
	}
	return out, nil
}

// SetPTR implements provider.ReverseDNS with the change_dns_ptr action.
// An empty name resets the entry to Hetzner's default.
func (p *Provider) SetPTR(ctx context.Context, m provider.Machine, ip netip.Addr, name string) error {
	id, err := strconv.ParseInt(m.ID, 10, 64)
	if err != nil {
		return fmt.Errorf("%s: %q is not a server ID", TypeName, m.ID)
	}
	s, err := p.client.GetServer(ctx, id)
	if err != nil {
		return err
	}
	var singles, prefixes []string
	if s.PublicNet.IPv4 != nil {
		singles = append(singles, s.PublicNet.IPv4.IP)
	}
	if s.PublicNet.IPv6 != nil {
		prefixes = append(prefixes, s.PublicNet.IPv6.IP)
	}
	if !provider.Contains(ip, singles, prefixes) {
		return fmt.Errorf("%s: address %s does not belong to server %s", TypeName, ip, m.ID)
	}
	var ptr *string
	if name != "" {
		ptr = &name
	}
	return p.client.ChangeDNSPtr(ctx, id, ip.String(), ptr)
}

// Rename implements provider.Renamer. Hetzner Cloud requires names to be
// unique within the project and valid hostnames.
func (p *Provider) Rename(ctx context.Context, m provider.Machine, name string) (provider.Machine, error) {
	id, err := strconv.ParseInt(m.ID, 10, 64)
	if err != nil {
		return provider.Machine{}, fmt.Errorf("%s: %q is not a server ID", TypeName, m.ID)
	}
	s, err := p.client.UpdateServer(ctx, id, name)
	if err != nil {
		return provider.Machine{}, err
	}
	return p.machine(*s), nil
}

// Describe implements provider.Describer from GET /servers/{id}. Memory
// GB are 1024-based (provider.Bytes), disk GB 1000-based
// (provider.DecimalBytes), as in Hardware.
func (p *Provider) Describe(ctx context.Context, m provider.Machine) (*provider.Details, error) {
	id, err := strconv.ParseInt(m.ID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%s: %q is not a server ID", TypeName, m.ID)
	}
	s, err := p.client.GetServer(ctx, id)
	if err != nil {
		return nil, err
	}
	d := &provider.Details{Machine: p.machine(*s)}

	server := provider.Section{Name: "Server"}
	var backup, placement any
	if s.BackupWindow != nil && *s.BackupWindow != "" {
		backup = *s.BackupWindow
	}
	if s.PlacementGroup != nil {
		placement = s.PlacementGroup.Name
	}
	server.Add("created", s.Created).Add("locked", s.Locked).Add("rescue_enabled", s.RescueEnabled).
		Add("backup_window", backup).Add("placement_group", placement).Add("volumes", ids(s.Volumes)).
		Add("primary_disk", provider.DecimalBytes(s.PrimaryDiskSize)*1_000_000_000)

	typ := provider.Section{Name: "Type"}
	typ.Add("name", s.ServerType.Name).Add("description", s.ServerType.Description).Add("cores", s.ServerType.Cores).
		Add("memory", provider.Bytes(s.ServerType.Memory*float64(1<<30))).Add("disk", provider.DecimalBytes(s.ServerType.Disk)*1_000_000_000).
		Add("cpu_type", s.ServerType.CPUType).Add("architecture", s.ServerType.Architecture)

	image := provider.Section{Name: "Image"}
	if s.Image != nil {
		name := s.Image.Description
		if name == "" {
			name = s.Image.Name
		}
		image.Add("name", name).Add("os_flavor", s.Image.OSFlavor).Add("os_version", s.Image.OSVersion).Add("type", s.Image.Type)
	} else {
		image.Add("name", nil)
	}
	var iso any
	if s.ISO != nil {
		iso = s.ISO.Name
	}
	image.Add("iso", iso)

	loc := s.location()
	location := provider.Section{Name: "Location"}
	var datacenter any
	if s.Datacenter != nil && s.Datacenter.Name != "" {
		datacenter = s.Datacenter.Name
	}
	location.Add("location", loc.Name).Add("datacenter", datacenter).Add("description", loc.Description).
		Add("city", loc.City).Add("country", loc.Country).Add("network_zone", loc.NetworkZone)

	network := provider.Section{Name: "Network"}
	if v4 := s.PublicNet.IPv4; v4 != nil {
		network.Add("ipv4", v4.IP).AddLabeled("ipv4_dns_ptr", "IPv4 DNS PTR", v4.ptrV4()).AddLabeled("ipv4_blocked", "IPv4 blocked", v4.Blocked)
	} else {
		network.Add("ipv4", nil)
	}
	if v6 := s.PublicNet.IPv6; v6 != nil {
		network.Add("ipv6", v6.IP).AddLabeled("ipv6_dns_ptr", "IPv6 DNS PTR", v6.ptrV6()).AddLabeled("ipv6_blocked", "IPv6 blocked", v6.Blocked)
	} else {
		network.Add("ipv6", nil)
	}
	private, firewalls := []string{}, []string{}
	for _, n := range s.PrivateNet {
		private = append(private, fmt.Sprintf("%s on network %d (%s)", n.IP, n.Network, n.MACAddress))
	}
	for _, f := range s.PublicNet.Firewalls {
		firewalls = append(firewalls, fmt.Sprintf("%d (%s)", f.ID, f.Status))
	}
	network.AddLabeled("floating_ips", "Floating IPs", ids(s.PublicNet.FloatingIPs)).Add("private_networks", private).Add("firewalls", firewalls)

	traffic := provider.Section{Name: "Traffic"}
	traffic.Add("included", bytesOrNil(s.IncludedTraffic)).Add("outgoing", bytesOrNil(s.OutgoingTraffic)).Add("ingoing", bytesOrNil(s.IngoingTraffic))

	protection := provider.Section{Name: "Protection"}
	protection.Add("delete", s.Protection.Delete).Add("rebuild", s.Protection.Rebuild)

	d.Sections = append(d.Sections, server, typ, image, location, network, traffic, protection)
	return d, nil
}

// Hardware implements provider.HardwareReporter from GET /servers/{id}:
// the server type's vCPUs and their type (shared, dedicated), its memory
// and architecture, and the server's local disk. Hetzner Cloud's local
// disks are NVMe SSDs; the disk is the server's primary disk, which stays
// at its size when the server was rescaled without its disk, else the
// type's. Hetzner names no CPU model.
func (p *Provider) Hardware(ctx context.Context, m provider.Machine) (*provider.Hardware, error) {
	id, err := p.serverID(m)
	if err != nil {
		return nil, err
	}
	s, err := p.client.GetServer(ctx, id)
	if err != nil {
		return nil, err
	}
	return hardware(s.ServerType, s.PrimaryDiskSize)
}

// hardware reads a server type, and the size of the server's primary
// disk in GB (0: the type's), into provider.Hardware: memory GB are
// 1024-based, disk GB 1000-based (see provider.Hardware).
func hardware(t ServerType, primaryDiskGB int) (*provider.Hardware, error) {
	disk := primaryDiskGB
	if disk <= 0 {
		disk = t.Disk
	}
	if t.Cores <= 0 && t.Memory <= 0 && disk <= 0 {
		return nil, provider.ErrHardwareUnknown
	}
	hw := &provider.Hardware{
		Source: provider.HardwareFromAPI,
		Arch:   map[string]string{"x86": "amd64", "arm": "arm64"}[t.Architecture],
		CPU:    provider.CPU{Cores: t.Cores, Type: t.CPUType},
		Memory: provider.Bytes(math.Round(t.Memory * (1 << 30))),
	}
	if disk > 0 {
		d := provider.Disk{Size: provider.Bytes(disk) * 1_000_000_000}
		// the types of old had their disk on network storage (Ceph)
		if t.StorageType != "network" {
			d.Type = provider.DiskNVMe
		}
		hw.Disks = []provider.Disk{d}
	}
	if t.Description != "" {
		hw.Description = []string{t.Description}
	}
	return hw, nil
}

func ids(list []int64) []string {
	out := make([]string, 0, len(list))
	for _, id := range list {
		out = append(out, strconv.FormatInt(id, 10))
	}
	return out
}

func bytesOrNil(v *int64) any {
	if v == nil {
		return nil
	}
	return provider.Bytes(*v)
}

// List implements provider.Inventory.
func (p *Provider) List(ctx context.Context) ([]provider.Machine, error) {
	servers, err := p.client.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]provider.Machine, 0, len(servers))
	for _, s := range servers {
		out = append(out, p.machine(s))
	}
	return out, nil
}

func (p *Provider) machine(s Server) provider.Machine {
	m := provider.Machine{
		Provider: TypeName,
		Account:  p.account,
		ID:       strconv.FormatInt(s.ID, 10),
		Name:     s.Name,
		Kind:     provider.KindCloud,
		Arch:     map[string]string{"x86": "amd64", "arm": "arm64"}[s.ServerType.Architecture],
		Location: strings.ToLower(s.location().Name),
		Product:  s.ServerType.Name,
		Status:   strings.ToLower(s.Status),
	}
	if s.Datacenter != nil && s.Datacenter.Name != "" {
		m.Location = strings.ToLower(s.Datacenter.Name)
	}
	if s.PublicNet.IPv4 != nil {
		m.IPv4 = s.PublicNet.IPv4.IP
	}
	if s.PublicNet.IPv6 != nil {
		m.IPv6 = s.PublicNet.IPv6.IP
	}
	if len(s.Labels) > 0 {
		m.Labels = make(map[string]string, len(s.Labels))
		for k, v := range s.Labels {
			m.Labels[k] = v
		}
	}
	// the server's record carries its type's prices per location, for
	// retired types too (which the catalog no longer lists); they name
	// the location (fsn1), not the datacenter m.Location may be
	place := s.location().Name
	for _, pr := range s.ServerType.Prices {
		if place != "" && strings.EqualFold(pr.Location, place) {
			if v, err := strconv.ParseFloat(pr.PriceMonthly.Net, 64); err == nil {
				m.Price = &provider.Price{Amount: v, Currency: "EUR", Period: "month", Source: "provider", Note: "net"}
			}
		}
	}
	return m
}

// Server is a cloud server as returned by GET /servers and GET /servers/{id}.
type Server struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"`
	Created   string `json:"created"`
	PublicNet struct {
		IPv4        *IPInfo `json:"ipv4"`
		IPv6        *IPInfo `json:"ipv6"`
		FloatingIPs []int64 `json:"floating_ips"`
		Firewalls   []struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"firewalls"`
	} `json:"public_net"`
	PrivateNet []struct {
		Network    int64  `json:"network"`
		IP         string `json:"ip"`
		MACAddress string `json:"mac_address"`
	} `json:"private_net"`
	ServerType ServerType `json:"server_type"`
	// Datacenter is null in current API responses; Location carries the
	// place. Both are read so that older responses still work.
	Datacenter *struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Location    Location `json:"location"`
	} `json:"datacenter"`
	Location Location `json:"location"`
	Image    *struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		OSFlavor    string `json:"os_flavor"`
		OSVersion   string `json:"os_version"`
		Type        string `json:"type"`
	} `json:"image"`
	ISO *struct {
		Name string `json:"name"`
	} `json:"iso"`
	Volumes    []int64 `json:"volumes"`
	Protection struct {
		Delete  bool `json:"delete"`
		Rebuild bool `json:"rebuild"`
	} `json:"protection"`
	Labels         map[string]string `json:"labels"`
	RescueEnabled  bool              `json:"rescue_enabled"`
	Locked         bool              `json:"locked"`
	BackupWindow   *string           `json:"backup_window"`
	PlacementGroup *struct {
		Name string `json:"name"`
	} `json:"placement_group"`
	PrimaryDiskSize int    `json:"primary_disk_size"`
	IncludedTraffic *int64 `json:"included_traffic"`
	OutgoingTraffic *int64 `json:"outgoing_traffic"`
	IngoingTraffic  *int64 `json:"ingoing_traffic"`
}

// ServerType is a server's type as GET /servers carries it: its vCPUs,
// memory in GB (GiB), disk in GB, CPU type (shared, dedicated) and
// architecture (x86, arm).
type ServerType struct {
	Name         string  `json:"name"`
	Description  string  `json:"description"`
	Cores        int     `json:"cores"`
	Memory       float64 `json:"memory"`
	Disk         int     `json:"disk"`
	CPUType      string  `json:"cpu_type"`
	StorageType  string  `json:"storage_type"`
	Architecture string  `json:"architecture"`
	Prices       []struct {
		Location     string `json:"location"`
		PriceMonthly struct {
			Net string `json:"net"`
		} `json:"price_monthly"`
	} `json:"prices"`
}

// Location is a Hetzner Cloud location such as fsn1.
type Location struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	City        string `json:"city"`
	Country     string `json:"country"`
	NetworkZone string `json:"network_zone"`
}

// location returns the server's location, from the datacenter when the
// API still sends one.
func (s *Server) location() Location {
	if s.Datacenter != nil && s.Datacenter.Location.Name != "" {
		return s.Datacenter.Location
	}
	return s.Location
}

// IPInfo is a public address assignment. DNSPtr is a string for IPv4
// and a list of {ip, dns_ptr} for IPv6.
type IPInfo struct {
	IP      string          `json:"ip"`
	Blocked bool            `json:"blocked"`
	DNSPtr  json.RawMessage `json:"dns_ptr"`
}

func (i *IPInfo) ptrV4() string {
	var s string
	_ = json.Unmarshal(i.DNSPtr, &s)
	return s
}

type ptrEntry struct {
	IP     string `json:"ip"`
	DNSPtr string `json:"dns_ptr"`
}

func (i *IPInfo) ptrV6Entries() []ptrEntry {
	var entries []ptrEntry
	_ = json.Unmarshal(i.DNSPtr, &entries)
	return entries
}

func (i *IPInfo) ptrV6() []string {
	entries := i.ptrV6Entries()
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.IP+" "+e.DNSPtr)
	}
	return out
}

// Client is a minimal Hetzner Cloud API client.
type Client struct {
	BaseURL   string
	Token     string
	UserAgent string
	HTTP      *http.Client
}

// ListServers returns all servers of the project, following pagination.
func (c *Client) ListServers(ctx context.Context) ([]Server, error) {
	var out []Server
	for page := 1; page > 0; {
		var resp struct {
			Servers []Server `json:"servers"`
			Meta    struct {
				Pagination struct {
					NextPage *int `json:"next_page"`
				} `json:"pagination"`
			} `json:"meta"`
		}
		path := "/servers?page=" + strconv.Itoa(page) + "&per_page=" + strconv.Itoa(perPage)
		if err := c.get(ctx, path, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Servers...)
		if resp.Meta.Pagination.NextPage == nil || *resp.Meta.Pagination.NextPage <= page {
			break
		}
		page = *resp.Meta.Pagination.NextPage
	}
	return out, nil
}

// GetServer returns one server.
func (c *Client) GetServer(ctx context.Context, id int64) (*Server, error) {
	var raw struct {
		Server Server `json:"server"`
	}
	if err := c.get(ctx, "/servers/"+strconv.FormatInt(id, 10), &raw); err != nil {
		return nil, err
	}
	return &raw.Server, nil
}

// UpdateServer sets the server name (PUT /servers/{id}).
func (c *Client) UpdateServer(ctx context.Context, id int64, name string) (*Server, error) {
	var raw struct {
		Server Server `json:"server"`
	}
	body := struct {
		Name string `json:"name"`
	}{Name: name}
	if err := c.do(ctx, http.MethodPut, "/servers/"+strconv.FormatInt(id, 10), body, &raw); err != nil {
		return nil, err
	}
	return &raw.Server, nil
}

// Action is an asynchronous Hetzner Cloud operation.
type Action struct {
	ID       int64  `json:"id"`
	Command  string `json:"command"`
	Status   string `json:"status"`
	Progress int    `json:"progress"`
	Error    *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// SSHKey is a public key registered in the project.
type SSHKey struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	PublicKey   string `json:"public_key"`
}

// RunServerAction starts a server action without body and waits for it.
// A refusal of the action is an *provider.APIError; once Hetzner accepted
// it, a failure to wait for it (a rate limit or a network error while
// polling, the context's end) is a *provider.AcceptedError, and the
// action's own failure an *provider.APIError again.
func (c *Client) RunServerAction(ctx context.Context, id int64, name string) error {
	var raw struct {
		Action Action `json:"action"`
	}
	if err := c.do(ctx, http.MethodPost, "/servers/"+strconv.FormatInt(id, 10)+"/actions/"+name, struct{}{}, &raw); err != nil {
		return err
	}
	return c.waitAction(ctx, name, raw.Action)
}

// WaitAction polls an action until it succeeded or failed. The action
// is one Hetzner accepted: a failure to poll it, or the context's end, is
// a *provider.AcceptedError.
func (c *Client) WaitAction(ctx context.Context, a Action) error {
	return c.waitAction(ctx, a.Command, a)
}

// waitAction is WaitAction for an action started as name.
func (c *Client) waitAction(ctx context.Context, name string, a Action) error {
	if name == "" {
		name = strconv.FormatInt(a.ID, 10)
	}
	for a.Status == "running" {
		select {
		case <-ctx.Done():
			return provider.Accepted(TypeName, name, "", ctx.Err())
		case <-time.After(actionPoll):
		}
		var raw struct {
			Action Action `json:"action"`
		}
		if err := c.get(ctx, "/servers/actions/"+strconv.FormatInt(a.ID, 10), &raw); err != nil {
			return provider.Accepted(TypeName, name, "", err)
		}
		a = raw.Action
	}
	if a.Status == "error" {
		msg := "failed"
		if a.Error != nil {
			msg = a.Error.Message
		}
		return &provider.APIError{Provider: TypeName, Code: errorCode(a), Message: "action " + a.Command + " " + msg}
	}
	return nil
}

func errorCode(a Action) string {
	if a.Error != nil {
		return a.Error.Code
	}
	return ""
}

// EnableRescue arms the rescue system with the given project keys and
// returns the root password.
func (c *Client) EnableRescue(ctx context.Context, id int64, keyIDs []int64) (string, error) {
	body := struct {
		Type    string  `json:"type"`
		SSHKeys []int64 `json:"ssh_keys,omitempty"`
	}{Type: RescueType, SSHKeys: keyIDs}
	var raw struct {
		Action       Action `json:"action"`
		RootPassword string `json:"root_password"`
	}
	if err := c.do(ctx, http.MethodPost, "/servers/"+strconv.FormatInt(id, 10)+"/actions/enable_rescue", body, &raw); err != nil {
		return "", err
	}
	if err := c.waitAction(ctx, "enable_rescue", raw.Action); err != nil {
		return "", err
	}
	return raw.RootPassword, nil
}

// EnsureSSHKey returns the project key with k's MD5 fingerprint (its
// Fingerprint, else that of its Data) as the project has it, registering
// k when it is missing; created says that it did. A name clash is
// resolved by appending part of the fingerprint. A key without a
// fingerprint to find it by is refused before any request.
func (c *Client) EnsureSSHKey(ctx context.Context, k provider.PublicKey) (key SSHKey, created bool, err error) {
	fp, err := provider.KeyFingerprint(k)
	if err != nil {
		return SSHKey{}, false, fmt.Errorf("%s: %w", TypeName, err)
	}
	have, err := c.SSHKeysByFingerprint(ctx, fp)
	if err != nil {
		return SSHKey{}, false, err
	}
	if len(have) > 0 {
		return have[0], false, nil
	}
	name := k.Name
	for attempt := 0; ; attempt++ {
		body := struct {
			Name      string `json:"name"`
			PublicKey string `json:"public_key"`
		}{Name: name, PublicKey: k.Data}
		var answer struct {
			SSHKey SSHKey `json:"ssh_key"`
		}
		err := c.do(ctx, http.MethodPost, "/ssh_keys", body, &answer)
		if err == nil {
			return answer.SSHKey, true, nil
		}
		var apiErr *provider.APIError
		if attempt == 0 && errors.As(err, &apiErr) && apiErr.Code == "uniqueness_error" {
			name = k.Name + "-" + strings.ReplaceAll(fp, ":", "")[:8]
			continue
		}
		return SSHKey{}, false, err
	}
}

// SSHKeysByFingerprint returns the project's keys with the given MD5
// fingerprint (GET /ssh_keys?fingerprint=): one, or none.
func (c *Client) SSHKeysByFingerprint(ctx context.Context, fingerprint string) ([]SSHKey, error) {
	var raw struct {
		SSHKeys []SSHKey `json:"ssh_keys"`
	}
	if err := c.get(ctx, "/ssh_keys?fingerprint="+url.QueryEscape(fingerprint), &raw); err != nil {
		return nil, err
	}
	return raw.SSHKeys, nil
}

// DeleteSSHKey deletes a key of the project (DELETE /ssh_keys/{id}); a
// key the project does not have is not an error.
func (c *Client) DeleteSSHKey(ctx context.Context, id int64) error {
	err := c.do(ctx, http.MethodDelete, "/ssh_keys/"+strconv.FormatInt(id, 10), nil, nil)
	if provider.IsNotFound(err) {
		return nil
	}
	return err
}

// ChangeDNSPtr sets the reverse DNS entry of one of the server's
// addresses (POST /servers/{id}/actions/change_dns_ptr); nil resets it.
func (c *Client) ChangeDNSPtr(ctx context.Context, id int64, ip string, ptr *string) error {
	body := struct {
		IP     string  `json:"ip"`
		DNSPtr *string `json:"dns_ptr"`
	}{IP: ip, DNSPtr: ptr}
	var raw struct {
		Action struct {
			ID     int64  `json:"id"`
			Status string `json:"status"`
		} `json:"action"`
	}
	return c.do(ctx, http.MethodPost, "/servers/"+strconv.FormatInt(id, 10)+"/actions/change_dns_ptr", body, &raw)
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return &provider.APIError{Provider: TypeName, Message: "encoding request: " + err.Error()}
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.BaseURL, "/")+path, body)
	if err != nil {
		return &provider.APIError{Provider: TypeName, Message: err.Error()}
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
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
	if out == nil {
		return nil // a request without an answer to read (DELETE: 204)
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
		apiErr.Message = "authentication failed (check the API token)"
	case apiErr.Code == "uniqueness_error":
		apiErr.Message = "the name is already used in this project"
	case apiErr.Code == "locked":
		apiErr.Message = "the server is locked by another action; try again later"
	case apiErr.Code == "invalid_input" && e.Error.Message != "":
		apiErr.Message = e.Error.Message
	case status == http.StatusTooManyRequests:
		apiErr.Message = "rate limit exceeded"
	case apiErr.Message == "":
		apiErr.Message = http.StatusText(status)
	}
	return apiErr
}
