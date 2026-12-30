// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package profile_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	iprof "github.com/ofzhur/ump/internal/profile"
	"github.com/ofzhur/ump/pkg/profile"
)

// storageFiles are the repository's profiles/ as the project's storage
// serves them, with the changes made: a file given in addition or
// instead, or, with an empty content, left out.
func storageFiles(change map[string]string) (map[string][]byte, error) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "profiles", "*.*"))
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, p := range paths {
		if ext := filepath.Ext(p); ext != ".yaml" && ext != ".json" {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		files[filepath.Base(p)] = data
	}
	for f, content := range change {
		if content == "" {
			delete(files, f)
		} else {
			files[f] = []byte(content)
		}
	}
	return files, nil
}

// serve answers GET <URL>/dl/profiles/FILE with the files, each with its
// Content-Length, as a static file server does.
func serve(files map[string][]byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := files[strings.TrimPrefix(r.URL.Path, "/dl/profiles/")]
		if !ok || !strings.HasPrefix(r.URL.Path, "/dl/profiles/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
	}))
}

// fakeStorage serves the repository's profiles/ with the changes made,
// until the test ends.
func fakeStorage(t *testing.T, change map[string]string) *httptest.Server {
	t.Helper()
	files, err := storageFiles(change)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(files)
	t.Cleanup(srv.Close)
	return srv
}

// keys stands in for a program's key resolver: its own key for the
// reference ump, nothing for the others (local, the keys next to ump's
// own ~/.ssh/id_*, means nothing to a program).
func keys(ref string) ([]string, error) {
	if ref == "ump" {
		return []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOiy2Pa5thF4H4bUQ5+xccU90Xt+8VpqYwHR9OKucTeN controller"}, nil
	}
	return nil, nil
}

// Example lists the profiles a storage publishes, fetches one with the
// named entries and resolves it into what the installer reads. The
// storage here is a fake that serves the repository's profiles/; a
// program passes its storage's URL (DefaultStorage is the project's).
func Example() {
	files, err := storageFiles(nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	srv := serve(files)
	defer srv.Close()

	ctx := context.Background()
	st := profile.Storage{URL: srv.URL + "/dl", Client: srv.Client()}
	cat, err := st.Catalogue(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, p := range cat.Profiles[:3] {
		fmt.Println(p.Name, p.OS, p.Family, p.Archs)
	}
	sets, err := st.Sets(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	p, err := st.Profile(ctx, "debian-13")
	if err != nil {
		fmt.Println(err)
		return
	}
	spec, err := sets.Resolve(p, keys)
	if err != nil {
		fmt.Println(err)
		return
	}
	spec.Hostname, spec.Storage = "web-01", profile.DefaultStorage
	fmt.Println(spec.OS, spec.Layout.Name, spec.Admin(), spec.Users[0].Keys[0][:11], spec.Firewall.Policy)
	// the private networks the profile names; a program that gives out
	// no addresses in them leaves Spec.Network's private fields empty
	private, err := sets.ResolvePrivate(p)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, n := range private {
		fmt.Println(n.Name, n.CIDR)
	}
	data, err := spec.JSON()
	if err != nil {
		fmt.Println(err)
		return
	}
	var back map[string]any
	json.Unmarshal(data, &back)
	fmt.Println(back["hostname"], back["storage"])
	// Output:
	// ubuntu-26.04 ubuntu-26.04 image [amd64 arm64]
	// ubuntu-24.04 ubuntu-24.04 image [amd64 arm64]
	// ubuntu-22.04 ubuntu-22.04 image [amd64 arm64]
	// debian-13 lvm-linear ump ssh-ed25519 drop
	// default 10.0.0.0/24
	// web-01 https://ump.zhurko.de/dl
}

// TestAliases: the names of pkg/profile are ump's own, not copies, so
// that a value goes either way and an error matches with errors.Is.
func TestAliases(t *testing.T) {
	for _, c := range []struct {
		name      string
		pub, priv any
	}{
		{"Profile", profile.Profile{}, iprof.Profile{}},
		{"Layout", profile.Layout{}, iprof.Layout{}},
		{"Firewall", profile.Firewall{}, iprof.Firewall{}},
		{"User", profile.User{}, iprof.User{}},
		{"Userdata", profile.Userdata{}, iprof.Userdata{}},
		{"PrivateNetwork", profile.PrivateNetwork{}, iprof.PrivateNetwork{}},
		{"PrivateNetworks", profile.PrivateNetworks{}, iprof.PrivateNetworks{}},
		{"KeyResolver", profile.KeyResolver(nil), iprof.KeyResolver(nil)},
		{"Spec", profile.Spec{}, iprof.Spec{}},
		{"PrivateSpec", profile.PrivateSpec{}, iprof.PrivateSpec{}},
		{"UplinkSpec", profile.UplinkSpec{}, iprof.UplinkSpec{}},
		{"UplinkAddress", profile.UplinkAddress{}, iprof.UplinkAddress{}},
		{"ExpectSpec", profile.ExpectSpec{}, iprof.ExpectSpec{}},
		{"ExpectedDisk", profile.ExpectedDisk{}, iprof.ExpectedDisk{}},
		{"Catalogue", profile.Catalogue{}, iprof.Catalogue{}},
		{"Published", profile.Published{}, iprof.Published{}},
		{"Storage", profile.Storage{}, iprof.Storage{}},
		{"Sets", profile.Sets{}, iprof.Sets{}},
	} {
		if reflect.TypeOf(c.pub) != reflect.TypeOf(c.priv) {
			t.Errorf("%s is %T, not internal/profile's %T", c.name, c.pub, c.priv)
		}
	}
	if profile.NoPrivateNetwork != iprof.NoPrivateNetwork || profile.DefaultStorage != iprof.DefaultStorage || profile.MaxFileSize != iprof.MaxFileSize ||
		profile.UplinkStatic != iprof.UplinkStatic || profile.UplinkDHCP != iprof.UplinkDHCP || profile.UplinkAuto != iprof.UplinkAuto || profile.UplinkNone != iprof.UplinkNone {
		t.Error("constants differ from internal/profile's")
	}
	if profile.ErrNotFound != iprof.ErrNotFound || profile.ErrTooLarge != iprof.ErrTooLarge {
		t.Error("errors differ from internal/profile's")
	}
	if profile.Family("nixos-25.11") != "nixos" || profile.Family("freebsd-15.1") != "freebsd" || profile.Family("debian-13") != "image" {
		t.Error("Family")
	}
	if !profile.IsKeyLine("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOiy2Pa5thF4H4bUQ5+xccU90Xt+8VpqYwHR9OKucTeN x") || profile.IsKeyLine("ump") {
		t.Error("IsKeyLine")
	}
	if !profile.IsProfileName("web") || profile.IsProfileName("layouts") {
		t.Error("IsProfileName")
	}
	if !reflect.DeepEqual(profile.Builtin(), iprof.Builtin()) || !profile.Builtin().Builtin {
		t.Error("Builtin")
	}
}

// TestParseAndResolveThroughFacade: the parse functions and the methods
// a program takes a profile to its specification with, on the
// repository's files, as a program reads files of its own.
func TestParseAndResolveThroughFacade(t *testing.T) {
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("..", "..", "profiles", name))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	layouts, err := profile.ParseLayouts(read("layouts.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	firewalls, err := profile.ParseFirewalls(read("firewalls.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	networks, err := profile.ParseNetworks(read("networks.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	users, err := profile.ParseUsers(read("users.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	userdata, err := profile.ParseUserdata(read("userdata.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cat, err := profile.ParseCatalogue(read("index.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range cat.Profiles {
		p, err := profile.Parse(read(e.Name + ".yaml"))
		if err != nil {
			t.Fatalf("%s: %v", e.Name, err)
		}
		spec, err := p.Resolve(layouts, firewalls, users, userdata, keys)
		if err != nil {
			t.Errorf("%s: %v", e.Name, err)
			continue
		}
		private, err := p.ResolvePrivate(networks)
		if e.Family == "talos" {
			// its machine configuration has the networks, and the users
			if err != nil || len(private) != 0 || spec.Admin() != "" || len(spec.Users) != 0 || !slices.Equal(e.Needs, []string{"machine-config"}) {
				t.Errorf("%s: private networks %v, %v, administrator %q, needs %v", e.Name, private, err, spec.Admin(), e.Needs)
			}
			continue
		}
		if err != nil || len(private) != 1 {
			t.Errorf("%s: private networks %v, %v", e.Name, private, err)
			continue
		}
		// the caller fills in what is the machine's
		spec.Hostname, spec.Storage, spec.Disks = "web-01", profile.DefaultStorage, []string{"/dev/sda"}
		spec.Network.PrivateNetworks = []profile.PrivateSpec{{Network: private[0].Name, CIDR: private[0].CIDR, Address: "10.0.0.7"}}
		spec.Network.Private = &spec.Network.PrivateNetworks[0]
		spec.Network.Uplink = &profile.UplinkSpec{IPv4: profile.UplinkAddress{Mode: profile.UplinkDHCP}, IPv6: profile.UplinkAddress{Mode: profile.UplinkNone}}
		if err := spec.ValidateUplink(); err != nil {
			t.Errorf("%s: uplink: %v", e.Name, err)
		}
		data, err := spec.JSON()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"address": "10.0.0.7"`) || !strings.Contains(string(data), `"mode": "dhcp"`) || spec.OS != e.OS || profile.Family(spec.OS) != e.Family {
			t.Errorf("%s: spec\n%s", e.Name, data)
		}
	}
	// what Resolve refuses, it refuses here as well
	p, _ := profile.Parse(read("ubuntu-26.04.yaml"))
	if _, err := p.Resolve(nil, firewalls, users, userdata, keys); err == nil || !strings.Contains(err.Error(), `layout "lvm-linear" is not in layouts.yaml`) {
		t.Errorf("no layouts: %v", err)
	}
	if _, err := p.Resolve(layouts, firewalls, users, userdata, func(string) ([]string, error) { return nil, nil }); err == nil || !strings.Contains(err.Error(), "gave no key") {
		t.Errorf("no keys: %v", err)
	}
}

// TestStorageThroughFacade: a storage with an index, one without, a
// profile that fails to parse and answers that are too large.
func TestStorageThroughFacade(t *testing.T) {
	ctx := context.Background()
	index := `{"profiles": [{"name": "web", "os": "ubuntu-26.04", "family": "image", "archs": ["amd64"], "description": "Web servers"}], "sets": ["layouts.yaml"]}`
	srv := fakeStorage(t, map[string]string{"index.json": index, "web.yaml": "name: web\nos: ubuntu-26.04\ndisks: lvm-raid1\nusers: [ump]\nfirewal: web\n"})
	st := profile.Storage{URL: srv.URL + "/dl", Client: srv.Client()}
	cat, err := st.Catalogue(ctx)
	if err != nil || cat.Builtin || !slices.Equal(cat.Names(), []string{"web"}) {
		t.Errorf("index present: %+v, %v", cat, err)
	}
	if _, err := st.Profile(ctx, "web"); err == nil || !strings.Contains(err.Error(), "field firewal not found") {
		t.Errorf("a profile that fails to parse: %v", err)
	}
	if _, err := st.Profile(ctx, "nope"); !errors.Is(err, profile.ErrNotFound) {
		t.Errorf("a profile the storage does not have: %v", err)
	}

	srv = fakeStorage(t, map[string]string{"index.json": ""})
	st = profile.Storage{URL: srv.URL + "/dl", Client: srv.Client()}
	cat, err = st.Catalogue(ctx)
	if err != nil || !cat.Builtin || !slices.Equal(cat.Names(), profile.Builtin().Names()) {
		t.Errorf("index missing: %+v, %v", cat, err)
	}
	for _, name := range cat.Names() {
		if _, err := st.Profile(ctx, name); err != nil {
			t.Errorf("built-in %s on a storage without an index: %v", name, err)
		}
	}

	huge := strings.Repeat("#", profile.MaxFileSize+1)
	srv = fakeStorage(t, map[string]string{"index.json": huge, "firewalls.yaml": huge, "web.yaml": huge})
	st = profile.Storage{URL: srv.URL + "/dl", Client: srv.Client()}
	if _, err := st.Catalogue(ctx); !errors.Is(err, profile.ErrTooLarge) {
		t.Errorf("index too large: %v", err)
	}
	if _, err := st.Sets(ctx); !errors.Is(err, profile.ErrTooLarge) || !strings.Contains(err.Error(), "firewalls.yaml") {
		t.Errorf("firewalls.yaml too large: %v", err)
	}
	if _, err := st.Profile(ctx, "web"); !errors.Is(err, profile.ErrTooLarge) {
		t.Errorf("profile too large: %v", err)
	}
}

// TestImportBoundary: pkg/profile is for programs without ump's CLI,
// configuration, home or state, so none of those may be among what it
// compiles in (go list -deps).
func TestImportBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("runs go list")
	}
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	out, err := exec.Command(gobin, "list", "-deps", "github.com/ofzhur/ump/pkg/profile").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, "github.com/ofzhur/ump/internal/profile") {
		t.Fatalf("go list -deps: %v", deps)
	}
	for _, d := range deps {
		switch {
		case strings.HasPrefix(d, "github.com/ofzhur/ump/") && !slices.Contains([]string{
			"github.com/ofzhur/ump/pkg/profile", "github.com/ofzhur/ump/internal/profile", "github.com/ofzhur/ump/profiles",
		}, d):
			t.Errorf("pkg/profile compiles in %s; it may have internal/profile and profiles only (not the CLI, the configuration, the state or the keys)", d)
		case d == "os/user", strings.HasPrefix(d, "github.com/spf13/"):
			t.Errorf("pkg/profile compiles in %s", d)
		}
	}
}
