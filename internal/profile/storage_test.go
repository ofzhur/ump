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
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeStorage serves files below /dl/profiles/ as a storage does, and
// records the paths asked for. A file's content "STATUS 403" is answered
// with that status; "HUGE" with more than MaxFileSize bytes and a
// Content-Length, "HUGE-STREAM" with as many without one.
type fakeStorage struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string]string
	asked []string
}

func newFakeStorage(t *testing.T, files map[string]string) *fakeStorage {
	t.Helper()
	s := &fakeStorage{files: files}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, r.URL.Path)
		data, ok := s.files[strings.TrimPrefix(r.URL.Path, "/dl/profiles/")]
		s.mu.Unlock()
		switch {
		case r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/dl/profiles/"):
			http.Error(w, "no", http.StatusBadRequest)
		case !ok:
			http.NotFound(w, r)
		case data == "STATUS 403":
			http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
		case data == "STATUS 500":
			http.Error(w, "down", http.StatusInternalServerError)
		case data == "HUGE":
			// one write this large goes out chunked unless the length is set
			w.Header().Set("Content-Length", strconv.Itoa(MaxFileSize+1))
			w.Write([]byte(strings.Repeat("#", MaxFileSize+1)))
		case data == "HUGE-STREAM":
			for range MaxFileSize/1024 + 1 {
				w.Write([]byte(strings.Repeat("#", 1024)))
				w.(http.Flusher).Flush()
			}
		default:
			w.Write([]byte(data))
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *fakeStorage) storage() Storage { return Storage{URL: s.URL + "/dl/", Client: s.Client()} }

func (s *fakeStorage) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

// repoFiles are the repository's published files, by name.
func repoFiles(t *testing.T) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "profiles", "*.yaml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no published files: %v", err)
	}
	paths = append(paths, filepath.Join("..", "..", "profiles", IndexFile))
	files := map[string]string{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(p)] = string(data)
	}
	return files
}

func TestStorageCatalogue(t *testing.T) {
	ctx := context.Background()
	files := repoFiles(t)
	files[IndexFile] = `{"profiles": [{"name": "web", "os": "ubuntu-26.04", "family": "image", "archs": ["amd64"], "description": "Web servers"}], "sets": ["layouts.yaml"]}`
	s := newFakeStorage(t, files)
	c, err := s.storage().Catalogue(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if c.Builtin || !slices.Equal(c.Names(), []string{"web"}) || !slices.Equal(c.Sets, []string{"layouts.yaml"}) {
		t.Errorf("index present: %+v", c)
	}
	if got := s.requests(); !slices.Equal(got, []string{"/dl/profiles/index.json"}) {
		t.Errorf("requests %v", got)
	}

	// a storage without an index: the built-in catalogue, also where an
	// S3 bucket answers 403 for what it does not have
	for _, missing := range []string{"", "STATUS 403"} {
		files := repoFiles(t)
		delete(files, IndexFile)
		if missing != "" {
			files[IndexFile] = missing
		}
		c, err := newFakeStorage(t, files).storage().Catalogue(ctx)
		if err != nil {
			t.Fatalf("index %q: %v", missing, err)
		}
		if !c.Builtin || !slices.Equal(c.Names(), Builtin().Names()) || !slices.Equal(c.Sets, SetFiles()) {
			t.Errorf("index %q: %+v", missing, c)
		}
	}

	// anything else is an error, not the built-in catalogue
	for content, want := range map[string]string{
		"STATUS 500":                                  "/dl/profiles/index.json: HTTP 500",
		"<html>a challenge":                           "/dl/profiles/index.json: not a profile index: not a JSON object",
		`{"message": "Access Denied"}`:                "/dl/profiles/index.json: not a profile index: no list profiles",
		`{"profiles": [{"name": "../x", "os": "a"}]}`: `"../x" is not a profile name`,
		"HUGE":        "/dl/profiles/index.json: the answer is larger than 1 MiB",
		"HUGE-STREAM": "/dl/profiles/index.json: the answer is larger than 1 MiB",
	} {
		files := repoFiles(t)
		files[IndexFile] = content
		c, err := newFakeStorage(t, files).storage().Catalogue(ctx)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("index %.20q: %+v, %v; want %q", content, c, err, want)
		}
		if strings.HasPrefix(content, "HUGE") && !errors.Is(err, ErrTooLarge) {
			t.Errorf("index %s: %v is not ErrTooLarge", content, err)
		}
	}
}

func TestStorageProfile(t *testing.T) {
	ctx := context.Background()
	files := repoFiles(t)
	files["noname.yaml"] = "os: debian-13\ndisks: lvm-linear\nusers: [ump]\n"
	files["broken.yaml"] = "name: broken\nos: debian-13\ndisks: lvm-linear\nusers: [ump]\nkernal: {ipv6: true}\n"
	files["huge.yaml"] = "HUGE"
	files["stream.yaml"] = "HUGE-STREAM"
	files["denied.yaml"] = "STATUS 403"
	s := newFakeStorage(t, files)
	st := s.storage()

	p, err := st.Profile(ctx, "ubuntu-26.04")
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "ubuntu-26.04" || p.OS != "ubuntu-26.04" || p.Timezone != "UTC" {
		t.Errorf("profile %+v", p)
	}
	if p, err := st.Profile(ctx, "noname"); err != nil || p.Name != "noname" {
		t.Errorf("a profile without a name: %+v, %v", p, err)
	}
	_, err = st.Profile(ctx, "broken")
	if err == nil || !strings.Contains(err.Error(), "profile broken: "+s.URL+"/dl/profiles/broken.yaml: ") || !strings.Contains(err.Error(), "field kernal not found") {
		t.Errorf("a profile that fails to parse: %v", err)
	}
	_, err = st.Profile(ctx, "nope")
	if !errors.Is(err, ErrNotFound) || err.Error() != "profile nope: "+s.URL+"/dl/profiles/nope.yaml: HTTP 404 (not on the storage)" {
		t.Errorf("a profile the storage does not have: %v", err)
	}
	if _, err = st.Profile(ctx, "denied"); err == nil || errors.Is(err, ErrNotFound) || !strings.HasSuffix(err.Error(), "denied.yaml: HTTP 403") {
		t.Errorf("a profile the storage refuses: %v", err)
	}
	for _, name := range []string{"huge", "stream"} {
		if _, err = st.Profile(ctx, name); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// names that are no profile names go nowhere
	before := len(s.requests())
	for _, name := range []string{"", "../index", "a/b", "Web", "layouts", "userdata", "ubuntu-26.04.yaml/x"} {
		if _, err := st.Profile(ctx, name); err == nil || !strings.Contains(err.Error(), "is not a profile name") {
			t.Errorf("%q: %v", name, err)
		}
	}
	if got := s.requests(); len(got) != before {
		t.Errorf("requests for names that are not profile names: %v", got[before:])
	}
}

func TestStorageSets(t *testing.T) {
	ctx := context.Background()
	s := newFakeStorage(t, repoFiles(t))
	st := s.storage()
	sets, err := st.Sets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := repoSets(t)
	if len(sets.Layouts) != len(want.Layouts) || len(sets.Firewalls) != len(want.Firewalls) || len(sets.Networks) != len(want.Networks) ||
		len(sets.Users) != len(want.Users) || len(sets.Userdata) != len(want.Userdata) || sets.Users["ump"] == nil || sets.Networks["default"] == nil {
		t.Errorf("sets %+v", sets)
	}
	var got []string
	for _, r := range s.requests() {
		got = append(got, strings.TrimPrefix(r, "/dl/profiles/"))
	}
	if !slices.Equal(got, SetFiles()) {
		t.Errorf("requests %v", got)
	}
	p, err := st.Profile(ctx, "debian-13")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := sets.Resolve(p, fakeResolver)
	if err != nil {
		t.Fatal(err)
	}
	if spec.OS != "debian-13" || spec.Layout.Name != "lvm-linear" || spec.Firewall.Policy != "drop" || spec.Admin() != "ump" || len(spec.Userdata) != 1 {
		t.Errorf("spec %+v", spec)
	}
	if networks, err := sets.ResolvePrivate(p); err != nil || len(networks) != 1 || networks[0].CIDR != "10.0.0.0/24" {
		t.Errorf("private networks %v, %v", networks, err)
	}

	// a file that fails to parse, one that is missing, one too large
	for file, content := range map[string]string{UsersFile: "users:\n  ump:\n    keys: [ump]\n    uid: 1000\n", NetworksFile: "", LayoutsFile: "HUGE"} {
		files := repoFiles(t)
		if content == "" {
			delete(files, file)
		} else {
			files[file] = content
		}
		bad := newFakeStorage(t, files)
		_, err := bad.storage().Sets(ctx)
		if err == nil || !strings.Contains(err.Error(), bad.URL+"/dl/profiles/"+file+": ") {
			t.Errorf("%s %.10q: %v", file, content, err)
		}
		if content == "" && !errors.Is(err, ErrNotFound) {
			t.Errorf("%s missing: %v is not ErrNotFound", file, err)
		}
	}
}

func TestStorageURLAndClient(t *testing.T) {
	ctx := context.Background()
	for _, u := range []string{"", "/", "ftp://example.net/dl", "example.net/dl", "https:///dl", "https://example.net/dl?x=1", "https://example.net/dl#x", "https://example.net/dl?", "https://example.net/dl#", "https://example.net/dl/?", "https://exa mple.net"} {
		_, err := Storage{URL: u}.Catalogue(ctx)
		if err == nil || !strings.Contains(err.Error(), "storage URL") {
			t.Errorf("%q: %v", u, err)
		}
	}
	s := newFakeStorage(t, repoFiles(t))
	// without a client of its own, the default one; with a trailing slash
	// or without
	for _, st := range []Storage{{URL: s.URL + "/dl"}, {URL: s.URL + "/dl///"}} {
		if c, err := st.Catalogue(ctx); err != nil || c.Builtin {
			t.Errorf("%s: %+v, %v", st.URL, c, err)
		}
	}
	// the caller's client sends the requests
	var sent []string
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.URL.String())
		return http.DefaultTransport.RoundTrip(r)
	})}
	if _, err := (Storage{URL: s.URL + "/dl", Client: client}).Profile(ctx, "archlinux"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sent, []string{s.URL + "/dl/profiles/archlinux.yaml"}) {
		t.Errorf("the caller's client sent %v", sent)
	}
	// the caller's context
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.storage().Sets(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if _, err := s.storage().Catalogue(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled catalogue: %v", err)
	}
}

// TestStorageURLCredentials: a storage URL with a user or password is
// refused before any request, and no error repeats the password, nor a
// token in a query or fragment. Credentials go in the client's
// transport, and then no error carries them either.
func TestStorageURLCredentials(t *testing.T) {
	ctx := context.Background()
	const secret = "s3cr3t-planted"
	files := repoFiles(t)
	files[IndexFile] = "STATUS 500"
	files["broken.yaml"] = "name: broken\nos: debian-13\nkernal: {}\n"
	s := newFakeStorage(t, files)
	host := strings.TrimPrefix(s.URL, "http://")
	hostname, _, _ := strings.Cut(host, ":")
	// what a failure prints, without the secret
	hide := func(v any) string { return strings.ReplaceAll(fmt.Sprint(v), secret, "SECRET") }
	for _, c := range []struct{ url, want string }{
		{"http://reader:" + secret + "@" + host + "/dl", "storage URL http://" + host + "/dl: a user or password in the URL is not sent"},
		{"http://" + secret + "@" + host + "/dl/", "storage URL http://" + host + "/dl: a user or password in the URL is not sent"},
		{"http://reader:" + secret + "@" + host + "/dl?token=" + secret, "storage URL http://" + host + "/dl: a user or password in the URL is not sent"},
		{"http://reader:" + secret + "@" + hostname + ":bad/dl", `storage URL: not a URL: invalid port ":bad" after host`},
		{"http://reader:" + secret + "@exa mple.net/dl", "storage URL: not a URL: invalid character"},
		{"http://" + host + "/dl?token=" + secret, "storage URL http://" + host + "/dl: an http or https URL without a query or fragment is needed"},
		{"http://" + host + "/dl#" + secret, "storage URL http://" + host + "/dl: an http or https URL without a query or fragment is needed"},
		{"ftp://reader:" + secret + "@" + host + "/dl", "storage URL ftp://" + host + "/dl: a user or password in the URL is not sent"},
	} {
		st := Storage{URL: c.url, Client: s.Client()}
		for call, f := range map[string]func() error{
			"Catalogue": func() error { _, err := st.Catalogue(ctx); return err },
			"Sets":      func() error { _, err := st.Sets(ctx); return err },
			"Profile":   func() error { _, err := st.Profile(ctx, "debian-13"); return err },
		} {
			err := f()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s with %s: %s; want %q", call, hide(c.url), hide(err), c.want)
			} else if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "reader") {
				t.Errorf("%s: the error carries the URL's credentials: %s", call, hide(err))
			}
		}
	}
	if got := s.requests(); len(got) != 0 {
		t.Errorf("requests for URLs that are refused: %v", got)
	}

	// the way that works: the client's transport sets the header
	var auth []string
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.SetBasicAuth("reader", secret)
		auth = append(auth, r.Header.Get("Authorization"))
		return http.DefaultTransport.RoundTrip(r)
	})}
	st := Storage{URL: s.URL + "/dl", Client: client}
	if _, err := st.Profile(ctx, "debian-13"); err != nil {
		t.Fatal(err)
	}
	_, err := st.Catalogue(ctx)
	_, err2 := st.Profile(ctx, "broken")
	_, err3 := st.Profile(ctx, "nope")
	for _, err := range []error{err, err2, err3} {
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "reader") {
			t.Errorf("credentials from the transport: %s", hide(err))
		}
	}
	if len(auth) != 4 || !strings.HasPrefix(auth[0], "Basic ") {
		t.Errorf("Authorization headers sent: %d", len(auth))
	}
}

// TestStorageDeclaredLength: an answer whose Content-Length is larger
// than MaxFileSize is refused before its body is read.
func TestStorageDeclaredLength(t *testing.T) {
	body := &countingBody{}
	client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, ContentLength: MaxFileSize + 1, Body: body, Request: r}, nil
	})}
	_, err := Storage{URL: "https://example.net/dl", Client: client}.Catalogue(context.Background())
	if !errors.Is(err, ErrTooLarge) || err.Error() != "https://example.net/dl/profiles/index.json: the answer is larger than 1 MiB" {
		t.Errorf("declared length: %v", err)
	}
	if body.read != 0 || !body.closed {
		t.Errorf("the body was read %d times, closed %v; want not read, closed", body.read, body.closed)
	}
}

// countingBody is a body that counts its reads and gives nothing.
type countingBody struct {
	read   int
	closed bool
}

func (b *countingBody) Read([]byte) (int, error) { b.read++; return 0, io.EOF }
func (b *countingBody) Close() error             { b.closed = true; return nil }

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
