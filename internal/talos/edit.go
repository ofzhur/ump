// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"fmt"
	"net/netip"
	"strings"

	"gopkg.in/yaml.v3"
)

// hostname is the host name the file gives, with the key it is at. Talos
// takes one of the two places.
func (d *documents) hostname() (name, where string, err error) {
	r := &reader{}
	machine := r.mapping(d.main, "machine", "machine")
	network := r.mapping(machine, "network", "machine.network")
	name, where = r.text(network, "hostname", "machine.network.hostname"), "machine.network.hostname"+at(get(network, "hostname"))
	for _, doc := range d.kind["HostnameConfig"] {
		own := r.text(doc, "hostname", "HostnameConfig: hostname")
		if own == "" {
			continue
		}
		if name != "" {
			return "", "", fail("names the host twice: in HostnameConfig%s and in %s; Talos takes one of them", at(get(doc, "hostname")), where)
		}
		name, where = own, "HostnameConfig: hostname"+at(get(doc, "hostname"))
	}
	return name, where, r.err
}

// hostnameInMain reports whether the file has what decides the host name
// in its main document, as Talos wrote it before 1.12 and Cluster API's
// provider does for an older talosVersion. Beside it Talos refuses a
// HostnameConfig, and a server that finds both at its first start does
// not come back.
func (d *documents) hostnameInMain() bool {
	machine := get(d.main, "machine")
	return has(get(machine, "features"), "stableHostname") || has(get(machine, "network"), "hostname")
}

// resolversInMain is the same for the resolvers: the file is an older
// one, or it has there what Talos refuses beside a ResolverConfig.
func (d *documents) resolversInMain() bool {
	network := get(get(d.main, "machine"), "network")
	return d.hostnameInMain() || has(network, "nameservers") || has(network, "searchDomains") || has(network, "disableSearchDomain")
}

// WithHostname gives the machine its host name, in the form the file is
// written in: into its HostnameConfig in place of auto: stable, into
// machine.network.hostname of an older file, else as a HostnameConfig of
// its own.
//
// A file that names the host itself is returned as it is, and
// Info().Hostname is the name of the installation, so that one file may
// serve many servers or be made for one. Own says that the caller gave
// the name itself, and did not only take the server's: then another name
// in the file is an error.
func (c *MachineConfig) WithHostname(name string, own bool) (*MachineConfig, error) {
	if !isHostName(name) || name != strings.ToLower(name) {
		return nil, fmt.Errorf("invalid host name %q: lower-case letters, digits and hyphens, with dots between labels", name)
	}
	if c.c.info.Hostname != "" {
		if own && !strings.EqualFold(name, c.c.info.Hostname) {
			docs, err := read(c.c.data)
			if err != nil {
				return nil, err
			}
			_, where, _ := docs.hostname()
			return nil, failKey("%s names the host itself, and not %s: leave the name out on one side", where, name)
		}
		return c, nil
	}
	return c.edit(func(d *documents) {
		switch list := d.kind["HostnameConfig"]; {
		case len(list) > 0:
			// (auto: off does not stand against a name)
			if auto := get(list[0], "auto"); auto == nil || auto.Value != "off" {
				drop(list[0], "auto")
			}
			set(list[0], "hostname", text(name))
		case d.hostnameInMain():
			set(d.machineNetwork(), "hostname", text(name))
		default:
			d.add("HostnameConfig", "hostname", text(name))
		}
	})
}

// WithNameservers gives the machine the resolvers of its network, by the
// same rule: into its ResolverConfig, into machine.network.nameservers
// of an older file, else as a ResolverConfig of its own. A file that
// names resolvers keeps them, as it keeps its host name.
func (c *MachineConfig) WithNameservers(servers []netip.Addr) (*MachineConfig, error) {
	for _, s := range servers {
		if !s.IsValid() || s.Zone() != "" {
			return nil, failKey("the resolver %q cannot go into it: an address without a zone", s)
		}
	}
	if len(servers) == 0 || c.c.network.nameservers {
		return c, nil
	}
	return c.edit(func(d *documents) {
		plain, entries := &yaml.Node{Kind: yaml.SequenceNode}, &yaml.Node{Kind: yaml.SequenceNode}
		for _, s := range servers {
			address := s.Unmap().String()
			plain.Content = append(plain.Content, text(address))
			entry := &yaml.Node{Kind: yaml.MappingNode}
			set(entry, "address", text(address))
			entries.Content = append(entries.Content, entry)
		}
		switch list := d.kind["ResolverConfig"]; {
		case len(list) > 0:
			set(list[0], "nameservers", entries)
		case d.resolversInMain():
			set(d.machineNetwork(), "nameservers", plain)
		default:
			d.add("ResolverConfig", "nameservers", entries)
		}
	})
}

// edit changes the documents and reads the result as Parse does: what
// comes out is checked as what came in.
func (c *MachineConfig) edit(change func(*documents)) (*MachineConfig, error) {
	docs, err := read(c.c.data)
	if err != nil {
		return nil, err
	}
	change(docs)
	data, err := docs.encode()
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// machineNetwork is the mapping machine.network of the main document,
// made when it is not there.
func (d *documents) machineNetwork() *yaml.Node {
	machine := get(d.main, "machine")
	if n := get(machine, "network"); n != nil {
		return n
	}
	n := &yaml.Node{Kind: yaml.MappingNode}
	set(machine, "network", n)
	return n
}

// add puts a document of a kind behind the others.
func (d *documents) add(kind, key string, value *yaml.Node) {
	root := &yaml.Node{Kind: yaml.MappingNode}
	set(root, "apiVersion", text("v1alpha1"))
	set(root, "kind", text(kind))
	set(root, key, value)
	d.all = append(d.all, &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}})
	d.kind[kind] = append(d.kind[kind], root)
}

func text(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }

// has reports whether a mapping has a key, whatever it holds.
func has(n *yaml.Node, key string) bool { return index(n, key) >= 0 }

func index(n *yaml.Node, key string) int {
	if n == nil || n.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return i
		}
	}
	return -1
}

func set(n *yaml.Node, key string, value *yaml.Node) {
	if i := index(n, key); i >= 0 {
		n.Content[i+1] = value
		return
	}
	if len(n.Content) == 0 {
		n.Style = 0 // {} becomes a block
	}
	n.Content = append(n.Content, text(key), value)
}

func drop(n *yaml.Node, key string) {
	if i := index(n, key); i >= 0 {
		n.Content = append(n.Content[:i:i], n.Content[i+2:]...)
	}
}
