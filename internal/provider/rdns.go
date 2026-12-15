package provider

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// CapReverseDNS is implemented by providers that manage the reverse DNS
// (PTR) entries of a machine's public addresses (see ReverseDNS).
const CapReverseDNS Capability = "rdns"

// PTR is the reverse DNS entry of one address. An empty Name means the
// address has no entry.
type PTR struct {
	IP   string `json:"ip" yaml:"ip"`
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
}

// ReverseDNS is implemented by providers that manage PTR records.
type ReverseDNS interface {
	Provider
	// PTRs returns the reverse DNS entries of the machine's public
	// addresses: the primary IPv4 first (with an empty name when it has
	// none), then every other address of the machine that has an entry.
	PTRs(ctx context.Context, m Machine) ([]PTR, error)
	// SetPTR sets the reverse DNS entry of one of the machine's addresses.
	// An empty name removes the entry; providers with a default entry
	// then show that again. An address that does not belong to the
	// machine is refused.
	SetPTR(ctx context.Context, m Machine, ip netip.Addr, name string) error
}

// Contains reports whether addr is one of the single addresses or inside
// one of the prefixes ("a.b.c.d/nn", "2001:db8::/64").
func Contains(addr netip.Addr, singles []string, prefixes []string) bool {
	for _, s := range singles {
		if a, err := netip.ParseAddr(s); err == nil && a == addr {
			return true
		}
	}
	for _, p := range prefixes {
		if pfx, err := netip.ParsePrefix(p); err == nil && pfx.Contains(addr) {
			return true
		}
	}
	return false
}

// hostnameLabel is one label of a host name.
var hostnameLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// CheckHostname reports why name is not a host name as ump takes one,
// nil when it is: DNS labels of lower-case letters, digits and hyphens,
// 1 to 63 characters each that neither start nor end with a hyphen,
// joined by dots, at most 253 characters in all, without a dot at the
// end. ump's CLI takes server names, hostnames and reverse DNS names by
// this rule.
func CheckHostname(name string) error {
	if name == "" || len(name) > 253 {
		return fmt.Errorf("invalid name %q: 1 to 253 characters", name)
	}
	for _, label := range strings.Split(name, ".") {
		if !hostnameLabel.MatchString(label) {
			return fmt.Errorf("invalid name %q: use lower-case letters, digits and hyphens, with dots between labels", name)
		}
	}
	return nil
}

// PTRName checks a name for a reverse DNS entry as ump's CLI does and
// returns it as SetPTR takes it: one dot at the end, as in a zone file
// ("web-01.example.net."), is dropped, and what is left must be a host
// name (see CheckHostname). The empty name, with which SetPTR removes an
// entry, is refused: it is no name to check.
func PTRName(name string) (string, error) {
	trimmed := strings.TrimSuffix(name, ".")
	if err := CheckHostname(trimmed); err != nil {
		return "", err
	}
	return trimmed, nil
}
