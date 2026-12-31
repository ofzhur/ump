// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package talos

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// maxProviderID is the most characters that a provider ID may have, the
// limit of Cluster API's machines. Kubernetes itself has none.
const maxProviderID = 512

// CheckProviderID refuses a provider ID that is none. Its errors do not
// repeat it.
func CheckProviderID(id string) error {
	switch {
	case strings.TrimSpace(id) == "":
		return errors.New("the provider ID is empty")
	case !utf8.ValidString(id) || strings.ContainsFunc(id, func(r rune) bool { return !unicode.IsPrint(r) }):
		return errors.New("the provider ID has a character that cannot be printed")
	case utf8.RuneCountInString(id) > maxProviderID:
		return fmt.Errorf("the provider ID has %d characters, more than %d", utf8.RuneCountInString(id), maxProviderID)
	}
	return nil
}

// WithProviderID gives the machine's node its provider ID: the kubelet
// registers the node with it (spec.providerID). It goes where the file
// configures the kubelet: into the KubeletConfig that Talos writes since
// 1.14, else into machine.kubelet.extraConfig, which every version takes.
//
// A file that has the same ID is returned as it is. Another one in it is
// an error, since a node keeps the ID that it was registered with.
func (c *MachineConfig) WithProviderID(id string) (*MachineConfig, error) {
	if err := CheckProviderID(id); err != nil {
		return nil, err
	}
	docs, err := read(c.c.data)
	if err != nil {
		return nil, err
	}
	k, err := docs.kubelet()
	if err != nil {
		return nil, err
	}
	if there, err := k.hasProviderID(id); err != nil {
		return nil, err
	} else if there {
		return c, nil
	}
	return c.edit(func(d *documents) {
		k, _ := d.kubelet() // (the same file as above)
		if k.root == nil {
			k.root = &yaml.Node{Kind: yaml.MappingNode}
			set(get(d.main, "machine"), "kubelet", k.root)
		}
		settings := get(k.root, k.settings)
		if settings == nil {
			settings = &yaml.Node{Kind: yaml.MappingNode}
			set(k.root, k.settings, settings)
		}
		// (in quotes: Talos hands these settings on by the type that YAML
		// gives them, and the kubelet takes text alone)
		value := text(id)
		value.Style = yaml.DoubleQuotedStyle
		set(settings, "providerID", value)
	})
}

// kubelet is the place where a file configures the kubelet.
type kubelet struct {
	root     *yaml.Node // the KubeletConfig or machine.kubelet; nil: neither is there
	name     string     // what the keys in it begin with, in an error
	settings string     // the key of the kubelet's own configuration
}

// kubelet finds the place. Talos refuses a file that has both, also where
// machine.kubelet is empty ({}). Where there is none it is machine.kubelet:
// a KubeletConfig has to name an image, and Talos has one of its own then.
func (d *documents) kubelet() (kubelet, error) {
	r := &reader{}
	old := r.mapping(r.mapping(d.main, "machine", "machine"), "kubelet", "machine.kubelet")
	if r.err != nil {
		return kubelet{}, r.err
	}
	list := d.kind["KubeletConfig"]
	switch {
	case len(list) > 1:
		return kubelet{}, fail("has KubeletConfig twice (lines %d and %d)", list[0].Line, list[1].Line)
	case len(list) == 1 && old != nil:
		return kubelet{}, fail("configures the kubelet twice: in KubeletConfig%s and in machine.kubelet%s; Talos takes one of them", at(list[0]), at(old))
	case len(list) == 1:
		return kubelet{list[0], "KubeletConfig: ", "config"}, nil
	}
	if doc := d.kind["KubeCredentialProviderConfig"]; len(doc) > 0 && old == nil {
		return kubelet{}, fail("has a KubeCredentialProviderConfig%s and no KubeletConfig: add one. The provider ID has no other place, since Talos takes no machine.kubelet beside the first", at(doc[0]))
	}
	return kubelet{old, "machine.kubelet.", "extraConfig"}, nil
}

// hasProviderID reports whether the node gets this provider ID from the
// file already: by the kubelet's configuration, or by its argument, which
// goes before that. Another one is an error, and so is one that the
// kubelet would not read.
func (k kubelet) hasProviderID(id string) (bool, error) {
	r := &reader{}
	found := false
	check := func(n *yaml.Node, name string) {
		switch {
		case r.err != nil:
		case n.Kind != yaml.ScalarNode:
			r.err = failKey("%s%s is not text", name, at(n))
		case n.Value != id:
			r.err = failKey("%s%s is another provider ID than the installation's: leave it out on one side", name, at(n))
		default:
			found = true
		}
	}
	none := func(n *yaml.Node) bool { return isNull(n) || n.Kind == yaml.ScalarNode && n.Value == "" }

	if n := get(r.mapping(k.root, k.settings, k.name+k.settings), "providerID"); n != nil && !none(n) {
		name := k.name + k.settings + ".providerID"
		if n.Kind == yaml.ScalarNode && n.ShortTag() != "!!str" {
			return false, failKey("%s%s is not text: put it in quotes", name, at(n))
		}
		check(n, name)
	}
	if args := r.mapping(k.root, "extraArgs", k.name+"extraArgs"); args != nil {
		for i := 0; i+1 < len(args.Content); i += 2 {
			// (the kubelet takes a _ for a -)
			if n := args.Content[i+1]; strings.ReplaceAll(args.Content[i].Value, "_", "-") != "provider-id" || none(n) {
				continue
			} else if name := k.name + "extraArgs.provider-id"; n.Kind == yaml.SequenceNode {
				for _, one := range n.Content {
					check(one, name)
				}
			} else {
				check(n, name)
			}
		}
	}
	return found, r.err
}
