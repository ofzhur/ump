// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Uplink is the name that ump gives the card of the server's address in
// the network it adds (a LinkAliasConfig). A machine configuration can
// use it, as the parent of a VLAN for example. One that has the server's
// address itself gets no network, and so must name the card as well.
const Uplink = "uplink"

// NetworkAction is what becomes of the server's network.
type NetworkAction string

const (
	// NetworkKeep: the file has the server's address, and nothing is
	// added.
	NetworkKeep NetworkAction = "keep"
	// NetworkRefuse: the file sets up the network itself and does not
	// have the address, or has it on Uplink and names no card so. Nothing
	// is installed, unless the person says that the file's network is right
	// (--network-from-config); then nothing is added.
	NetworkRefuse NetworkAction = "refuse"
	// NetworkAdd: the server's card and address are added, as Uplink.
	NetworkAdd NetworkAction = "add"
)

// NetworkAnswer is what becomes of the server's network with a machine
// configuration, and what to say of it.
type NetworkAnswer struct {
	Action NetworkAction
	// Text is the plan's line for NetworkKeep and the reason for
	// NetworkRefuse. It is empty for NetworkAdd, whose line names the
	// card, which only the installer knows.
	Text string
	// Warning is what can still go wrong with NetworkAdd; mostly empty.
	Warning string
}

// network is what the file says of the network.
type network struct {
	set         bool         // it sets up links, names for cards or DHCP
	addresses   []netip.Addr // of every link, but for those of lost
	lost        []netip.Addr // of Uplink and the links over it, when nothing in the file has that name
	itself      bool         // a link named uplink, a bond, a bridge, a VRF or DHCP
	aliases     bool         // it gives cards names, but for uplink
	nameservers bool
}

// links are the kinds of documents that set up a link and give it
// addresses.
var links = []string{"LinkConfig", "VLANConfig", "MacVLANConfig", "VXLANConfig", "BondConfig", "BridgeConfig", "DummyLinkConfig", "WireguardConfig", "VRFConfig", "VethConfig"}

// linkAddress is an address that the file gives, and the link it gives
// it to; that has no name where the older form selects a card.
type linkAddress struct {
	link    string
	address netip.Addr
}

// stack is which links of a file stand on which others, by name: a VLAN, a
// MACVLAN and a VXLAN on their parent, a bond, a bridge and a VRF on their
// links.
type stack struct {
	above map[string][]string // the links that stand on one
	below map[string]int      // on how many one stands
}

func (s stack) put(link string, on ...string) {
	if link == "" {
		return
	}
	for _, b := range on {
		s.above[b] = append(s.above[b], link)
	}
	s.below[link] += len(on)
}

// without are the links that lead nowhere when one is not there: that
// one, and each that stands on such links alone. It uses the stack up.
func (s stack) without(link string) map[string]bool {
	gone := map[string]bool{link: true}
	for next := []string{link}; len(next) > 0; next = next[1:] {
		for _, name := range s.above[next[0]] {
			if s.below[name]--; s.below[name] == 0 && !gone[name] {
				gone[name] = true
				next = append(next, name)
			}
		}
	}
	return gone
}

// network reads what the documents and the main document's older form
// (machine.network.interfaces) say of the network.
func (d *documents) network() (network, error) {
	var w network
	r := &reader{}
	var found []linkAddress
	address := func(link string, n *yaml.Node) {
		if a, ok := parseAddress(n); ok {
			found = append(found, linkAddress{link, a})
		}
	}
	addresses := func(link string, n *yaml.Node, path string) {
		if list := r.list(n, "addresses", path); list != nil {
			for _, a := range list.Content {
				// a list of mappings in the documents, of text in the older form
				if a.Kind == yaml.MappingNode {
					a = get(a, "address")
				}
				address(link, a)
			}
		}
	}
	// named: something in the file has the name Uplink, a card by a
	// LinkAliasConfig or a link that the file makes
	named := false
	on := stack{map[string][]string{}, map[string]int{}}
	onList := func(link string, n *yaml.Node, key, path string) {
		if list := r.list(n, key, path); list != nil {
			for _, l := range list.Content {
				on.put(link, l.Value)
			}
		}
	}
	for _, kind := range links {
		for _, doc := range d.kind[kind] {
			w.set = true
			name := r.text(doc, "name", kind+": name")
			addresses(name, doc, kind+": addresses")
			named = named || name == Uplink && kind != "LinkConfig"
			switch kind {
			case "VLANConfig", "MacVLANConfig", "VXLANConfig":
				on.put(name, r.text(doc, "parent", kind+": parent"))
			case "BondConfig", "BridgeConfig", "VRFConfig":
				onList(name, doc, "links", kind+": links")
			case "VethConfig":
				peer := r.mapping(doc, "peer", kind+": peer")
				other := r.text(peer, "name", kind+": peer.name")
				addresses(other, peer, kind+": peer.addresses")
				w.itself, named = w.itself || other == Uplink, named || other == Uplink
			}
			w.itself = w.itself || name == Uplink || kind == "BondConfig" || kind == "BridgeConfig" || kind == "VRFConfig"
		}
	}
	for _, doc := range d.kind["LinkAliasConfig"] {
		w.set = true
		if r.text(doc, "name", "LinkAliasConfig: name") == Uplink {
			w.itself, named = true, true
		} else {
			w.aliases = true
		}
	}
	for _, kind := range []string{"DHCPv4Config", "DHCPv6Config"} {
		if len(d.kind[kind]) > 0 {
			w.set, w.itself = true, true
		}
	}

	const path = "machine.network.interfaces"
	old := r.mapping(r.mapping(d.main, "machine", "machine"), "network", "machine.network")
	if list := r.list(old, "interfaces", path); list != nil {
		for i, n := range list.Content {
			at := fmt.Sprintf("%s[%d]", path, i)
			if ignore := r.truth(n, "ignore", at+".ignore"); ignore != nil && *ignore {
				continue // Talos leaves the card alone, and so its address
			}
			w.set = true
			name := r.text(n, "interface", at+".interface")
			addresses(name, n, at+".addresses")
			address(name, get(n, "cidr"))
			bond, bridge := get(n, "bond"), get(n, "bridge")
			onList(name, bond, "interfaces", at+".bond.interfaces")
			onList(name, bond, "deviceSelectors", at+".bond.deviceSelectors")
			onList(name, bridge, "interfaces", at+".bridge.interfaces")
			// or the card names its bridge
			if master := r.text(r.mapping(n, "bridgePort", at+".bridgePort"), "master", at+".bridgePort.master"); master != "" {
				on.put(master, name)
			}
			made := bond != nil || bridge != nil || get(n, "wireguard") != nil || isOn(r.truth(n, "dummy", at+".dummy"))
			named = named || name == Uplink && made
			w.itself = w.itself || name == Uplink || isOn(r.truth(n, "dhcp", at+".dhcp")) || bond != nil || bridge != nil || get(n, "bridgePort") != nil
			if vlans := r.list(n, "vlans", at+".vlans"); vlans != nil {
				for j, v := range vlans.Content {
					at := fmt.Sprintf("%s.vlans[%d]", at, j)
					// (over the interface, so it is there when that one is)
					addresses(name, v, at+".addresses")
					address(name, get(v, "cidr"))
					w.itself = w.itself || isOn(r.truth(v, "dhcp", at+".dhcp"))
					// the name that Talos gives it, for a bridge over it
					if id := r.text(v, "vlanId", at+".vlanId"); id != "" {
						on.put(name+"."+id, name)
					}
				}
			}
		}
	}

	if list := r.list(old, "nameservers", "machine.network.nameservers"); list != nil {
		w.nameservers = len(list.Content) > 0
	}
	for _, doc := range d.kind["ResolverConfig"] {
		if list := r.list(doc, "nameservers", "ResolverConfig: nameservers"); list != nil {
			w.nameservers = w.nameservers || len(list.Content) > 0
		}
	}

	var gone map[string]bool
	if !named {
		gone = on.without(Uplink)
	}
	for _, f := range found {
		if gone[f.link] {
			w.lost = append(w.lost, f.address)
		} else {
			w.addresses = append(w.addresses, f.address)
		}
	}
	return w, r.err
}

func isOn(b *bool) bool { return b != nil && *b }

// parseAddress is the address of a link, which stands there with its
// prefix or, in the older form, also without. One that is neither is for
// talosctl to refuse.
func parseAddress(n *yaml.Node) (netip.Addr, bool) {
	if n == nil || n.Kind != yaml.ScalarNode {
		return netip.Addr{}, false
	}
	s, _, _ := strings.Cut(strings.TrimSpace(n.Value), "/")
	a, err := netip.ParseAddr(s)
	return bare(a), err == nil
}

func bare(a netip.Addr) netip.Addr { return a.Unmap().WithZone("") }

// Network says what becomes of the network of a server that answers at
// the address present today. The question is whether it will have that
// address again: a server that was installed and does not come back is
// worse than one that was not touched.
//
// At Hetzner Cloud, where Talos's image asks the metadata service,
// nothing is added whatever the answer; that is the caller's to know.
func (c *MachineConfig) Network(present netip.Addr) NetworkAnswer {
	w := c.c.network
	present = bare(present)
	server := "the server's address"
	if present.IsValid() {
		server = present.String()
		if slices.Contains(w.addresses, present) {
			return NetworkAnswer{Action: NetworkKeep, Text: "network: as the machine configuration has it (" + server + ")"}
		}
		if slices.Contains(w.lost, present) {
			// Talos passes over the address of a link that is not there
			return NetworkAnswer{Action: NetworkRefuse, Text: "the machine configuration gives " + server + " to " + Uplink +
				", or to a link over it, and has no LinkAliasConfig that gives a card this name: the server may not come back. " +
				"Add one for its card, or say that its network is right as it is (--network-from-config)"}
		}
	}
	if w.itself {
		return NetworkAnswer{Action: NetworkRefuse, Text: "the machine configuration sets up the network itself and does not name " + server +
			": the server may not come back. Give the address to one of its links, or say that its network is right as it is (--network-from-config)"}
	}
	answer := NetworkAnswer{Action: NetworkAdd}
	if w.aliases {
		// Talos gives a card one name, by the first LinkAliasConfig that
		// fits it. Which card that is, an expression says that ump does
		// not evaluate
		answer.Warning = "the machine configuration names cards itself (LinkAliasConfig), and Talos gives a card one name only: if it names the card of " + server +
			", the network that ump adds may not come up. Give the address to that card in the machine configuration"
	}
	return answer
}
