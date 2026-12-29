// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"net/netip"
	"strings"
	"testing"
)

// TestNetwork: each row of the table, in both forms of a file, with the
// server's address in it and not, for IPv4 and IPv6.
func TestNetwork(t *testing.T) {
	ca := goodAuthority(t)
	const (
		v4, v6     = "192.0.2.10", "2001:db8::10"
		keep4      = "network: as the machine configuration has it (192.0.2.10)"
		keep6      = "network: as the machine configuration has it (2001:db8::10)"
		refused    = "the machine configuration sets up the network itself and does not name "
		mayNotCome = ": the server may not come back. "
	)
	doc := func(kind, name, more string) string {
		return "---\napiVersion: v1alpha1\nkind: " + kind + "\nname: " + name + "\n" + more
	}
	const here4, here6 = "addresses:\n    - address: 192.0.2.10/32\n", "addresses:\n    - address: 192.0.2.99/24\n    - address: 2001:DB8:0::10/64\n"
	const elsewhere = "addresses:\n    - address: 10.0.0.7/24\n    - address: 2001:db8:1::7/64\n"
	const other = "    network:\n        interfaces:\n            - interface: eth1\n              "

	for _, c := range []struct {
		name, docs string // documents behind a file of 1.14
		network    string // or machine.network of one of 1.11
		want4      NetworkAction
		want6      NetworkAction
		set        bool
	}{
		// the server's address, in any link
		{"a link with the address", doc("LinkConfig", "eth0", here4), "", NetworkKeep, NetworkAdd, true},
		{"a link with the IPv6 address", doc("LinkConfig", "eth0", here6), "", NetworkAdd, NetworkKeep, true},
		{"uplink with both addresses", doc("LinkAliasConfig", "uplink", "selector: {match: 'true'}\n") + doc("LinkConfig", "uplink", here4+"    - address: 2001:db8::10/64\n"), "", NetworkKeep, NetworkKeep, true},
		{"a bond with the address", doc("BondConfig", "bond0", "links: [eth0, eth1]\n"+here4), "", NetworkKeep, NetworkRefuse, true},
		{"a VLAN with the address", doc("VLANConfig", "eth0.100", "vlanID: 100\nparent: eth0\n"+here4), "", NetworkKeep, NetworkAdd, true},
		{"a MACVLAN with the address", doc("MacVLANConfig", "mac0", "parent: eth0\nmode: bridge\n"+here4), "", NetworkKeep, NetworkAdd, true},
		{"a VXLAN with the address", doc("VXLANConfig", "vx0", "vni: 100\nparent: eth0\n"+here4), "", NetworkKeep, NetworkAdd, true},
		{"DHCP on one card, the address on another", doc("DHCPv4Config", "eth1", "") + doc("LinkConfig", "eth0", here4), "", NetworkKeep, NetworkRefuse, true},
		{"the peer of a veth", doc("VethConfig", "veth0", "peer:\n  name: veth1\n  addresses: [{address: 192.0.2.10/31}]\n"), "", NetworkKeep, NetworkAdd, true},
		{"interfaces with the address", "", other + "addresses: [192.0.2.10/32, \"2001:db8::10/64\"]\n", NetworkKeep, NetworkKeep, true},
		{"interfaces with the address and no prefix", "", other + "addresses: [192.0.2.10]\n", NetworkKeep, NetworkAdd, true},
		{"interfaces with cidr", "", other + "cidr: 192.0.2.10/26\n", NetworkKeep, NetworkAdd, true},
		{"interfaces with a VLAN", "", other + "dhcp: true\n              vlans: [{vlanId: 5, addresses: [\"2001:db8::10/64\"]}]\n", NetworkRefuse, NetworkKeep, true},
		{"interfaces with a VLAN's cidr", "", other + "vlans: [{vlanId: 5, cidr: 192.0.2.10/26}]\n", NetworkKeep, NetworkAdd, true},

		// a network of its own without the address
		{"an alias uplink", doc("LinkAliasConfig", "uplink", "selector: {match: 'true'}\n"), "", NetworkRefuse, NetworkRefuse, true},
		{"a link uplink", doc("LinkConfig", "uplink", elsewhere), "", NetworkRefuse, NetworkRefuse, true},
		{"a veth uplink", doc("VethConfig", "veth0", "peer: {name: uplink}\n"), "", NetworkRefuse, NetworkRefuse, true},
		{"a bond", doc("BondConfig", "bond0", "links: [eth0, eth1]\n"+elsewhere), "", NetworkRefuse, NetworkRefuse, true},
		{"a bridge", doc("BridgeConfig", "br0", "links: [eth0]\n"), "", NetworkRefuse, NetworkRefuse, true},
		{"a VRF", doc("VRFConfig", "blue", "links: [eth1]\ntable: 100\n"), "", NetworkRefuse, NetworkRefuse, true},
		{"DHCP", doc("DHCPv4Config", "eth0", ""), "", NetworkRefuse, NetworkRefuse, true},
		{"DHCP over IPv6", doc("DHCPv6Config", "eth0", ""), "", NetworkRefuse, NetworkRefuse, true},
		{"interfaces with DHCP", "", other + "dhcp: true\n", NetworkRefuse, NetworkRefuse, true},
		{"interfaces with DHCP on a VLAN", "", other + "vlans: [{vlanId: 5, dhcp: yes}]\n", NetworkRefuse, NetworkRefuse, true},
		{"interfaces with a bond", "", other + "bond: {interfaces: [eth0, eth1], mode: 802.3ad}\n", NetworkRefuse, NetworkRefuse, true},
		{"interfaces with a bridge", "", other + "bridge: {interfaces: [eth0]}\n", NetworkRefuse, NetworkRefuse, true},
		{"interfaces with a bridge's port", "", other + "bridgePort: {master: br0}\n", NetworkRefuse, NetworkRefuse, true},
		{"interfaces that name uplink", "", "    network: {interfaces: [{interface: uplink, mtu: 1400}]}\n", NetworkRefuse, NetworkRefuse, true},

		// anything else
		{"a VLAN over uplink", doc("VLANConfig", "uplink.100", "vlanID: 100\nparent: uplink\n"+elsewhere), "", NetworkAdd, NetworkAdd, true},
		{"a MACVLAN over uplink", doc("MacVLANConfig", "mac0", "parent: uplink\nmode: bridge\n"+elsewhere), "", NetworkAdd, NetworkAdd, true},
		{"a VXLAN over uplink", doc("VXLANConfig", "vx0", "vni: 100\nparent: uplink\n"+elsewhere), "", NetworkAdd, NetworkAdd, true},
		{"WireGuard", doc("WireguardConfig", "wg0", elsewhere), "", NetworkAdd, NetworkAdd, true},
		{"a dummy link", doc("DummyLinkConfig", "dummy0", elsewhere), "", NetworkAdd, NetworkAdd, true},
		{"another card", doc("LinkConfig", "eth1", elsewhere), "", NetworkAdd, NetworkAdd, true},
		{"interfaces of another card", "", other + "addresses: [10.0.0.7/24]\n              dhcp: false\n", NetworkAdd, NetworkAdd, true},
		{"an address that only begins like it", doc("LinkConfig", "eth1", "addresses:\n    - address: 192.0.2.100/24\n    - address: 2001:db8::100/64\n"), "", NetworkAdd, NetworkAdd, true},
		{"the address as a gateway", doc("LinkConfig", "eth1", "routes:\n    - gateway: 192.0.2.10\n"), "", NetworkAdd, NetworkAdd, true},
		{"a card that Talos leaves alone", "", other + "ignore: true\n              addresses: [192.0.2.10/32]\n", NetworkAdd, NetworkAdd, false},

		// nothing
		{"nothing", "", "", NetworkAdd, NetworkAdd, false},
		{"the settings of a card", doc("EthernetConfig", "eth0", "features: {tx-checksumming: true}\n"), "", NetworkAdd, NetworkAdd, false},
		{"nothing in an older file", "", "    network: {}\n", NetworkAdd, NetworkAdd, false},
		{"resolvers alone", "", "    network: {nameservers: [192.0.2.10]}\n", NetworkAdd, NetworkAdd, false},
	} {
		data := file(t, "1.14", Worker, ca) + c.docs
		if c.network != "" {
			data = replaced(t, file(t, "1.11", ControlPlane, ca), "    network: {}\n", c.network)
		}
		cfg, err := Parse([]byte(data))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if cfg.Info().SetsNetwork != c.set {
			t.Errorf("%s: SetsNetwork %v", c.name, cfg.Info().SetsNetwork)
		}
		for _, a := range []struct {
			address, keep string
			want          NetworkAction
		}{{v4, keep4, c.want4}, {v6, keep6, c.want6}, {"::ffff:" + v4, keep4, c.want4}} {
			got := cfg.Network(netip.MustParseAddr(a.address))
			if got.Action != a.want {
				t.Errorf("%s, the server at %s: %s, want %s", c.name, a.address, got.Action, a.want)
			}
			switch got.Action {
			case NetworkKeep:
				if got.Text != a.keep {
					t.Errorf("%s: %q, want %q", c.name, got.Text, a.keep)
				}
			case NetworkRefuse:
				if want := refused + strings.TrimPrefix(a.address, "::ffff:") + mayNotCome; !strings.HasPrefix(got.Text, want) || !strings.Contains(got.Text, "--network-from-config") {
					t.Errorf("%s: %q, want %q...", c.name, got.Text, want)
				}
			case NetworkAdd:
				if got.Text != "" {
					t.Errorf("%s: %q", c.name, got.Text)
				}
			}
			if got.Warning != "" {
				t.Errorf("%s: a warning: %s", c.name, got.Warning)
			}
		}
	}
}

// TestNetworkOnUplink: a file that gives the server's address to uplink,
// or to a link over it, keeps its network only when it also says what
// uplink is. ump does not add the name there, and Talos passes over the
// address of a link that is not there.
func TestNetworkOnUplink(t *testing.T) {
	ca := goodAuthority(t)
	const (
		here    = "addresses: [{address: 192.0.2.10/32}, {address: 2001:db8::10/64}]\n"
		alias   = "---\nkind: LinkAliasConfig\nname: uplink\nselector: {match: 'true'}\n"
		mtu     = "---\nkind: LinkConfig\nname: uplink\nmtu: 1400\n"
		refused = " to uplink, or to a link over it, and has no LinkAliasConfig that gives a card this name: the server may not come back. "
	)
	for _, c := range []struct {
		name, docs string // documents behind a file of 1.14
		interfaces string // or machine.network.interfaces of one of 1.11
		bare       NetworkAction
		named      NetworkAction // with the alias behind it
	}{
		{"uplink with another MTU", mtu + here, "", NetworkRefuse, NetworkKeep},
		{"a VLAN", "---\nkind: VLANConfig\nname: vlan5\nvlanID: 5\nparent: uplink\n" + here, "", NetworkRefuse, NetworkKeep},
		{"a MACVLAN", "---\nkind: MacVLANConfig\nname: mac0\nparent: uplink\n" + here, "", NetworkRefuse, NetworkKeep},
		{"a VXLAN", "---\nkind: VXLANConfig\nname: vx0\nvni: 5\nparent: uplink\n" + here, "", NetworkRefuse, NetworkKeep},
		{"a bridge", "---\nkind: BridgeConfig\nname: br0\nlinks: [uplink]\n" + here, "", NetworkRefuse, NetworkKeep},
		{"a VRF", "---\nkind: VRFConfig\nname: blue\nlinks: [uplink]\ntable: 100\n" + here, "", NetworkRefuse, NetworkKeep},
		{"a VLAN over a bridge over a bond", "---\nkind: VLANConfig\nname: vlan5\nparent: br0\n" + here + "---\nkind: BridgeConfig\nname: br0\nlinks: [bond0]\n---\nkind: BondConfig\nname: bond0\nlinks: [uplink]\n", "", NetworkRefuse, NetworkKeep},
		{"an older file", "", "[{interface: uplink, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]", NetworkRefuse, NetworkKeep},
		{"a VLAN of an older file", "", "[{interface: uplink, vlans: [{vlanId: 5, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]}]", NetworkRefuse, NetworkKeep},
		{"a bond of an older file", "", "[{interface: bond0, bond: {interfaces: [uplink]}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]", NetworkRefuse, NetworkKeep},
		{"a bridge of an older file", "", "[{interface: br0, bridge: {interfaces: [uplink]}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]", NetworkRefuse, NetworkKeep},
		{"a bridge of an older file that the card names", "", "[{interface: uplink, bridgePort: {master: br0}}, {interface: br0, bridge: {stp: {enabled: false}}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]", NetworkRefuse, NetworkKeep},
		{"a bridge of an older file over a VLAN", "", "[{interface: br0, bridge: {interfaces: [uplink.5]}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}, {interface: uplink, vlans: [{vlanId: 5}]}]", NetworkRefuse, NetworkKeep},

		// the address is on a link that is there without the name too
		{"the address on another card as well", mtu + here + "---\nkind: LinkConfig\nname: eth0\n" + here, "", NetworkKeep, NetworkKeep},
		{"a bond with a second card", "---\nkind: BondConfig\nname: bond0\nlinks: [uplink, eth1]\n" + here, "", NetworkKeep, NetworkKeep},
		{"a bond without links", "---\nkind: BondConfig\nname: bond0\n" + here, "", NetworkKeep, NetworkKeep},
		{"a VLAN over another card", "---\nkind: VLANConfig\nname: vlan5\nparent: eth0\n" + here + mtu, "", NetworkKeep, NetworkKeep},
		{"a bond of an older file that also selects cards", "", "[{interface: bond0, bond: {interfaces: [uplink], deviceSelectors: [{driver: igb}]}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]", NetworkKeep, NetworkKeep},
		{"a bridge of an older file that a selected card names too", "", "[{interface: uplink, bridgePort: {master: br0}}, {deviceSelector: {driver: igb}, bridgePort: {master: br0}}, {interface: br0, bridge: {}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]", NetworkKeep, NetworkKeep},
		{"a card that an older file selects", "", "[{deviceSelector: {driver: igb}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}, {interface: uplink, mtu: 1400}]", NetworkKeep, NetworkKeep},
		// and the file makes a link of that name
		{"a bond uplink", "---\nkind: BondConfig\nname: uplink\nlinks: [eth0, eth1]\n" + here, "", NetworkKeep, NetworkKeep},
		{"a VLAN uplink", "---\nkind: VLANConfig\nname: uplink\nvlanID: 5\nparent: eth0\n" + here, "", NetworkKeep, NetworkKeep},
		{"the peer uplink", "---\nkind: VethConfig\nname: veth0\npeer: {name: uplink, addresses: [{address: 192.0.2.10/32}, {address: 2001:db8::10/64}]}\n", "", NetworkKeep, NetworkKeep},
		{"a bond uplink of an older file", "", "[{interface: uplink, bond: {interfaces: [eth0, eth1]}, addresses: [192.0.2.10/32, \"2001:db8::10/64\"]}]", NetworkKeep, NetworkKeep},
	} {
		data := file(t, "1.14", Worker, ca) + c.docs
		if c.interfaces != "" {
			data = replaced(t, file(t, "1.11", Worker, ca), "    network: {}\n", "    network: {interfaces: "+c.interfaces+"}\n")
		}
		for _, with := range []struct {
			what, data string
			want       NetworkAction
		}{{"", data, c.bare}, {", with the alias", data + alias, c.named}} {
			for _, address := range []string{"192.0.2.10", "2001:db8::10"} {
				got := mustParse(t, with.data).Network(netip.MustParseAddr(address))
				if got.Action != with.want {
					t.Errorf("%s%s, the server at %s: %s, want %s", c.name, with.what, address, got.Action, with.want)
				}
				if got.Action == NetworkRefuse && (!strings.HasPrefix(got.Text, "the machine configuration gives "+address+refused) || !strings.Contains(got.Text, "--network-from-config")) {
					t.Errorf("%s%s: %q", c.name, with.what, got.Text)
				}
			}
		}
	}
}

// TestNetworkWarnsOfNames: Talos gives a card one name. A file that gives
// cards names can take the server's card away from uplink, which ump
// cannot see; so it says so.
func TestNetworkWarnsOfNames(t *testing.T) {
	ca := goodAuthority(t)
	alias := "---\napiVersion: v1alpha1\nkind: LinkAliasConfig\nname: lan\nselector:\n    match: link.driver == \"igb\"\n"
	c := mustParse(t, file(t, "1.14", Worker, ca)+alias)
	got := c.Network(netip.MustParseAddr("192.0.2.10"))
	if got.Action != NetworkAdd || !strings.Contains(got.Warning, "Talos gives a card one name only: if it names the card of 192.0.2.10, the network that ump adds may not come up") {
		t.Errorf("%+v", got)
	}
	// with the address in the file nothing is added, and nothing to warn of
	c = mustParse(t, file(t, "1.14", Worker, ca)+alias+"---\napiVersion: v1alpha1\nkind: LinkConfig\nname: lan\naddresses: [{address: 192.0.2.10/32}]\n")
	if got := c.Network(netip.MustParseAddr("192.0.2.10")); got.Action != NetworkKeep || got.Warning != "" {
		t.Errorf("%+v", got)
	}
	// a server whose address is not known
	if got := c.Network(netip.Addr{}); got.Action != NetworkAdd || !strings.Contains(got.Warning, "the card of the server's address") {
		t.Errorf("%+v", got)
	}
}
