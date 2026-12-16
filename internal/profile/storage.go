// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package profile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultStorage is where this project publishes its images, scripts and
// profiles: ump's storage unless its configuration names another.
const DefaultStorage = "https://ump.zhurko.de/dl"

// MaxFileSize is the most Storage reads of one file, 1 MiB: a larger
// answer is an error (ErrTooLarge), not cut short.
const MaxFileSize = 1 << 20

var (
	// ErrNotFound is what Storage's errors wrap when the storage has no
	// such file (HTTP 404).
	ErrNotFound = errors.New("not on the storage")
	// ErrTooLarge is what they wrap when the storage's answer is larger
	// than MaxFileSize.
	ErrTooLarge = errors.New("the answer is larger than 1 MiB")
)

// defaultClient fetches when a Storage has no client of its own.
var defaultClient = &http.Client{Timeout: 30 * time.Second}

// Storage reads the published profiles from a storage, the base URL ump
// fetches everything below (its storage setting): the catalogue, the
// files of named entries and a profile by name, below URL/profiles/. It
// reads nothing else and writes nothing: no configuration, no home, no
// cache. Every call fetches again, and a Storage may be used from
// several goroutines at once.
type Storage struct {
	// URL is the storage's base URL, http or https without a user, a
	// password, a query or a fragment, such as DefaultStorage; a
	// trailing slash is dropped. A URL with a user or password is
	// refused before any request, so that no error carries the
	// password: a storage that asks for credentials gets them from
	// Client, whose Transport sets the header.
	URL string
	// Client sends the requests; nil is a client with a timeout of 30
	// seconds.
	Client *http.Client
}

// Sets are the named entries of a storage, file by file: what the
// profiles name as their disks, firewall, private networks, users and
// userdata. They are read, not checked: Resolve and ResolvePrivate check
// the entries a profile names.
type Sets struct {
	Layouts   map[string]*Layout
	Firewalls map[string]*Firewall
	Networks  map[string]*PrivateNetwork
	Users     map[string]*User
	Userdata  map[string]*Userdata
}

// Resolve is p.Resolve with the entries of the sets: the specification
// the installer takes, for the caller to fill in (see Resolve).
func (s *Sets) Resolve(p *Profile, keys KeyResolver) (*Spec, error) {
	return p.Resolve(s.Layouts, s.Firewalls, s.Users, s.Userdata, keys)
}

// ResolvePrivate is p.ResolvePrivate with the networks of the sets.
func (s *Sets) ResolvePrivate(p *Profile) ([]*PrivateNetwork, error) {
	return p.ResolvePrivate(s.Networks)
}

// Catalogue fetches the storage's index, profiles/index.json. A storage
// without one (HTTP 404, or 403 as an S3 bucket answers for a file it
// does not have when it may not be listed) gives the catalogue this ump
// was built with (Builtin), with Builtin set: the names the CLI knows,
// with what this ump's source says of each; the storage's own files may
// differ, and Profile fetches what it has. Any other failure is an
// error, as is an index that is not one.
func (s Storage) Catalogue(ctx context.Context) (*Catalogue, error) {
	u, err := s.fileURL(IndexFile)
	if err != nil {
		return nil, err
	}
	data, status, err := s.get(ctx, u)
	if err != nil && (status == http.StatusNotFound || status == http.StatusForbidden) {
		return Builtin(), nil
	}
	if err != nil {
		return nil, err
	}
	c, err := ParseCatalogue(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", u, err)
	}
	return c, nil
}

// Profile fetches the profile NAME, profiles/NAME.yaml, and reads it as
// Parse does; a profile without a name of its own gets NAME. It is not
// checked yet: Resolve does that. A name that is not a profile name is
// refused before any request. A profile the storage does not have is an
// error that wraps ErrNotFound.
func (s Storage) Profile(ctx context.Context, name string) (*Profile, error) {
	if !IsProfileName(name) {
		return nil, fmt.Errorf("%q is not a profile name (lower-case letters, digits, '.', '_' and '-', not layouts, firewalls, networks, users or userdata)", name)
	}
	u, err := s.fileURL(name + ".yaml")
	if err != nil {
		return nil, err
	}
	data, _, err := s.get(ctx, u)
	if err != nil {
		return nil, fmt.Errorf("profile %s: %w", name, err)
	}
	p, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("profile %s: %s: %w", name, u, err)
	}
	if p.Name == "" {
		p.Name = name
	}
	return p, nil
}

// Sets fetches the five files of named entries, layouts.yaml,
// firewalls.yaml, networks.yaml, users.yaml and userdata.yaml, and
// reads each as ParseLayouts, ParseFirewalls, ParseNetworks, ParseUsers
// and ParseUserdata do. A file that is missing or cannot be read is an
// error that names it.
func (s Storage) Sets(ctx context.Context) (*Sets, error) {
	var sets Sets
	for _, f := range SetFiles() {
		u, err := s.fileURL(f)
		if err != nil {
			return nil, err
		}
		data, _, err := s.get(ctx, u)
		if err != nil {
			return nil, err
		}
		switch f {
		case LayoutsFile:
			sets.Layouts, err = ParseLayouts(data)
		case FirewallsFile:
			sets.Firewalls, err = ParseFirewalls(data)
		case NetworksFile:
			sets.Networks, err = ParseNetworks(data)
		case UsersFile:
			sets.Users, err = ParseUsers(data)
		case UserdataFile:
			sets.Userdata, err = ParseUserdata(data)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", u, err)
		}
	}
	return &sets, nil
}

// fileURL is the URL of a file below profiles/ on the storage. Its
// errors do not repeat the URL as given: a password or a token in it
// would end up in them. With a user or password refused here, no
// request URL, and so no error that names one, carries a password.
func (s Storage) fileURL(file string) (string, error) {
	base := strings.TrimRight(s.URL, "/")
	if base == "" {
		return "", errors.New("no storage URL (DefaultStorage is the project's)")
	}
	u, err := url.Parse(base)
	if err != nil {
		// a *url.Error repeats the URL; what is wrong with it is enough
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return "", fmt.Errorf("storage URL: not a URL: %v", err)
	}
	// the URL as errors show it: scheme, host and path, without a user,
	// a password, a query or a fragment
	shown := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()
	if u.User != nil {
		return "", fmt.Errorf("storage URL %s: a user or password in the URL is not sent; authenticate in the client's transport", shown)
	}
	// a bare '?' or '#' parses to an empty query or fragment, and would
	// turn what is appended into one
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(base, "?#") {
		return "", fmt.Errorf("storage URL %s: an http or https URL without a query or fragment is needed", shown)
	}
	return base + "/profiles/" + file, nil
}

// get fetches a file of at most MaxFileSize. The status is the answer's
// when one came, also with the error of an answer other than 200.
func (s Storage) get(ctx context.Context, u string) ([]byte, int, error) {
	client := s.Client
	if client == nil {
		client = defaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, resp.StatusCode, fmt.Errorf("%s: HTTP %d (%w)", u, resp.StatusCode, ErrNotFound)
	case resp.StatusCode != http.StatusOK:
		return nil, resp.StatusCode, fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	case resp.ContentLength > MaxFileSize:
		return nil, resp.StatusCode, fmt.Errorf("%s: %w", u, ErrTooLarge)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxFileSize+1))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("%s: %w", u, err)
	}
	if len(data) > MaxFileSize {
		return nil, resp.StatusCode, fmt.Errorf("%s: %w", u, ErrTooLarge)
	}
	return data, resp.StatusCode, nil
}
