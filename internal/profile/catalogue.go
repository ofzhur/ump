// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/ofzhur/ump/profiles"
)

// The files of named entries the profiles refer to, which a storage
// publishes beside them, in the order ump fetches them.
const (
	LayoutsFile   = "layouts.yaml"
	FirewallsFile = "firewalls.yaml"
	NetworksFile  = "networks.yaml"
	UsersFile     = "users.yaml"
	UserdataFile  = "userdata.yaml"
)

// IndexFile is the catalogue's file below profiles/ on the storage.
const IndexFile = "index.json"

// SetFiles are the files of named entries: layouts.yaml, firewalls.yaml,
// networks.yaml, users.yaml and userdata.yaml.
func SetFiles() []string {
	return []string{LayoutsFile, FirewallsFile, NetworksFile, UsersFile, UserdataFile}
}

// Catalogue is the index of the profiles a storage publishes,
// profiles/index.json there: each published profile with its OS, the
// OS's family and architectures and its description, and the files of
// named entries beside them.
type Catalogue struct {
	Profiles []Published `json:"profiles"`
	Sets     []string    `json:"sets"`
	// Builtin is set on the catalogue ump knows by itself (Builtin), and
	// on what a storage without an index gives (Storage.Catalogue). It
	// is never in the file.
	Builtin bool `json:"-"`
}

// Published is one profile of a catalogue. Name is the profile's name,
// its file is NAME.yaml below profiles/. OS is the image it installs,
// Family the OS's family as Family says (image, nixos, freebsd, talos),
// Archs the architectures UMP builds the OS for (amd64, arm64; another
// storage may hold fewer, os/OS/ARCH/manifest.json says what it has),
// Description the profile's own, one line, and Needs what each
// installation must bring beside the profile, so that a program need not
// know which systems want something: NeedsMachineConfig, or a word of a
// later ump. A program that does not know a need cannot install the
// profile.
type Published struct {
	Name        string   `json:"name"`
	OS          string   `json:"os"`
	Family      string   `json:"family"`
	Archs       []string `json:"archs"`
	Description string   `json:"description,omitempty"`
	Needs       []string `json:"needs,omitempty"`
}

var (
	archName = regexp.MustCompile(`^[a-z0-9_]+$`)
	setFile  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*\.yaml$`)
	needWord = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
)

// IsProfileName reports whether s can name a profile: lower-case
// letters, digits, '.', '_' and '-', starting with a letter or digit,
// and not the name of a file of named entries (layouts, ...).
func IsProfileName(s string) bool {
	return nameRe.MatchString(s) && !slices.Contains(SetFiles(), s+".yaml")
}

// ParseCatalogue reads an index (profiles/index.json) and checks it: a
// JSON object with the list profiles (empty is an index that lists
// none; without the list it is no index), a profile name, an image name,
// an architecture and a need each in the form ump takes, every profile
// once, and the named files as plain file names. Fields it does not know
// are ignored, so that an index with more is still read.
func ParseCatalogue(data []byte) (*Catalogue, error) {
	var c Catalogue
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return nil, errors.New("not a profile index: not a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("not a profile index: %w", err)
	}
	if dec.More() {
		return nil, errors.New("not a profile index: more after the JSON object")
	}
	// "profiles": [] decodes to an empty list, an object without it
	// (another JSON answer, a misspelt key) to none
	if c.Profiles == nil {
		return nil, errors.New("not a profile index: no list profiles")
	}
	seen := map[string]bool{}
	for i, p := range c.Profiles {
		at := fmt.Sprintf("profile %d", i+1)
		if p.Name != "" {
			at = "profile " + p.Name
		}
		switch {
		case !IsProfileName(p.Name):
			return nil, fmt.Errorf("%s: %q is not a profile name", at, p.Name)
		case seen[p.Name]:
			return nil, fmt.Errorf("%s is listed twice", at)
		case p.OS == "" || strings.ContainsAny(p.OS, "/ \\"):
			return nil, fmt.Errorf("%s: os %q is not an image name", at, p.OS)
		case strings.ContainsAny(p.Description, "\r\n"):
			return nil, fmt.Errorf("%s: the description is more than one line", at)
		}
		for _, a := range p.Archs {
			if !archName.MatchString(a) {
				return nil, fmt.Errorf("%s: %q is not an architecture", at, a)
			}
		}
		for _, n := range p.Needs {
			if !needWord.MatchString(n) {
				return nil, fmt.Errorf("%s: needs %q is not a word like %s", at, n, NeedsMachineConfig)
			}
		}
		seen[p.Name] = true
	}
	for _, f := range c.Sets {
		if !setFile.MatchString(f) {
			return nil, fmt.Errorf("named file %q is not a file name ending in .yaml", f)
		}
	}
	return &c, nil
}

var builtin = sync.OnceValues(func() (*Catalogue, error) {
	return ParseCatalogue([]byte(profiles.Index()))
})

// Builtin is the catalogue this ump was built with: profiles/index.json
// of its source, the profiles UMP publishes. Storage.Catalogue gives it
// for a storage without an index. Each call returns a copy of its own.
func Builtin() *Catalogue {
	c, err := builtin()
	if err != nil {
		// the tests read the same file
		panic("profiles/index.json: " + err.Error())
	}
	out := &Catalogue{Sets: slices.Clone(c.Sets), Builtin: true}
	for _, p := range c.Profiles {
		p.Archs = slices.Clone(p.Archs)
		p.Needs = slices.Clone(p.Needs)
		out.Profiles = append(out.Profiles, p)
	}
	return out
}

// Names are the names of the catalogue's profiles, in its order.
func (c *Catalogue) Names() []string {
	names := make([]string, 0, len(c.Profiles))
	for _, p := range c.Profiles {
		names = append(names, p.Name)
	}
	return names
}

// Lookup finds a profile of the catalogue by name.
func (c *Catalogue) Lookup(name string) (Published, bool) {
	for _, p := range c.Profiles {
		if p.Name == name {
			return p, true
		}
	}
	return Published{}, false
}
