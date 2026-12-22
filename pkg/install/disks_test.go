// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"github.com/ofzhur/ump/pkg/disks"
	"github.com/ofzhur/ump/pkg/install/installtest"
	"github.com/ofzhur/ump/pkg/profile"
)

// capabilities is install/capabilities.json, as it is published beside the
// installer.
func capabilities(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../install/capabilities.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// storageWith is the base URL of a storage that answers for
// install/capabilities.json with this status and text, and counts.
func storageWith(t *testing.T, status int, text string) (url string, asked *atomic.Int32) {
	t.Helper()
	asked = &atomic.Int32{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/dl/install/capabilities.json" || r.Method != http.MethodGet {
			t.Errorf("the storage is asked for %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(status)
		io.WriteString(w, text)
	}))
	t.Cleanup(s.Close)
	return s.URL + "/dl", asked
}

// archive is the machine of these tests: the old system on nvme0n1, nothing
// on sda, and files that must stay on sdb.
func archive() *disks.Survey {
	s := installtest.DefaultSurvey()
	s.Disks = append(s.Disks, disks.Disk{Key: "sdb", Name: "sdb", Model: "ST4000NM0035-1V4107", Size: 4000787030016, Kind: disks.DiskHDD,
		IDs: []disks.Identity{{Kind: disks.IDNAA, Value: "5000c500a1b2c3e5"}, {Kind: disks.IDSerialVPD, Value: "zc1fghij"}}})
	s.Things = append(s.Things, disks.Thing{Key: "files", On: []string{"sdb"}, Kind: disks.KindWholeDisk, Name: "sdb", Holds: "ext4", Label: "archive", Size: 4000787030016, Used: 812 << 30,
		Contents: []disks.Identity{{Kind: disks.IDFS, Value: "f1a2b3c4-5d6e-4f70-8192-a3b4c5d6e7f8"}}})
	return s
}

// decided is a decision about the disks as they are now: what is done with
// each, by the kernel's names.
func decided(t *testing.T, m *installtest.Machine, uses map[string]string) *disks.Decision {
	t.Helper()
	s := m.Disks()
	w := disks.Wish{Way: disks.WayDisks}
	if uses == nil {
		w.Way = disks.WayErase
	}
	for _, d := range s.Disks {
		if use := uses[d.Name]; use != "" {
			w.Disks = append(w.Disks, disks.DiskWish{Key: d.Key, Use: use})
		}
	}
	d, plan := s.Decide(w)
	if d == nil {
		t.Fatalf("no decision: %+v", plan.Problems)
	}
	return d
}

// newDisksRig is a rig with the machine's disks as archive describes them,
// a storage whose installer knows --checked, and the decision to put the
// system on nvme0n1, to erase sda and to leave sdb alone.
func newDisksRig(t *testing.T, opts installtest.Options) *rig {
	t.Helper()
	r := newRig(t, opts)
	if err := r.m.SetDisks(archive()); err != nil {
		t.Fatal(err)
	}
	r.in.Storage, _ = storageWith(t, http.StatusOK, capabilities(t))
	r.in.Disks = decided(t, r.m, map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseErase, "sdb": disks.UseLeave})
	return r
}

// disk is a disk of the machine as a look says it now.
func (r *rig) disk(name string) *disks.Disk {
	r.t.Helper()
	s := r.m.Disks()
	for i := range s.Disks {
		if s.Disks[i].Name == name {
			return &s.Disks[i]
		}
	}
	r.t.Fatalf("no disk %s", name)
	return nil
}

// untouched checks that nothing was written: nobody began to, and a look
// says what it said.
func (r *rig) untouched(before *disks.Survey) {
	r.t.Helper()
	if r.count("install") != 0 || r.m.Disks().Hash() != before.Hash() {
		r.t.Errorf("something was written: %s", r.effects())
	}
}

// TestInstallWithADecision: a whole installation, through the provider's
// rescue system and from the running one, with a disk chosen, one erased
// and one left alone, and with everything erased.
func TestInstallWithADecision(t *testing.T) {
	for _, way := range []string{WayProvider, WayDirect} {
		for _, everything := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%v", way, everything), func(t *testing.T) {
				r := newDisksRig(t, installtest.Options{})
				if everything {
					r.in.Disks = decided(t, r.m, nil)
				}
				// what a caller puts there counts nothing
				r.in.Spec.Erase, r.in.Spec.TableGUIDs = []string{"/dev/sdb"}, map[string]string{"/dev/sdb": newGUID()}
				r.in.Spec.Expect = &profile.ExpectSpec{BootID: "planted"}
				var seen []*disks.Survey
				r.in.Surveyed = func(s *disks.Survey) {
					seen = append(seen, s)
					if step := r.last().Step; step != StepCheckDisks {
						t.Errorf("the look came after the record of %s", step)
					}
				}
				cp, err := Start(r.in)
				if way == WayDirect {
					r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
					cp, err = FromRunningSystem(r.in, "root", r.m.HostKey(installtest.SystemRunning))
				}
				if err != nil {
					t.Fatal(err)
				}
				if err := Run(context.Background(), r.in, &cp); err != nil {
					t.Fatalf("%v\n%s", err, r.lines())
				}
				if cp.Step != StepDone || cp.Disks != nil || cp.Written() != nil || len(seen) != 1 || r.count("install") != 1 {
					t.Errorf("done: %+v, %d looks, %s", cp, len(seen), r.effects())
				}

				// the disks of the decision as they were checked, in the records
				// and in the specification
				var at *CheckedDisks
				for _, c := range r.records {
					if c.Step == StepRunInstaller && c.Disks != nil {
						at = c.Disks
						if c.Written() == nil || !c.HostKeys.ImageProved {
							t.Errorf("the record before the installer: %+v", c)
						}
					}
					if c.Step == StepBootFromDisks && c.Disks != nil {
						t.Errorf("the disks stay in the checkpoint: %+v", c.Disks)
					}
				}
				var spec profile.Spec
				if err := json.Unmarshal(r.m.Spec(), &spec); err != nil || at == nil || spec.Expect == nil {
					t.Fatalf("the specification: %v\n%s", err, r.m.Spec())
				}
				want, erase := []string{"/dev/nvme0n1"}, []string{"/dev/sda"}
				if everything {
					want, erase = []string{"/dev/nvme0n1", "/dev/sda", "/dev/sdb"}, nil
				}
				if !slices.Equal(spec.Disks, want) || !slices.Equal(spec.Erase, erase) || spec.Expect.BootID != seen[0].Boot || len(spec.Expect.Disks) != len(want)+len(erase) || len(spec.TableGUIDs) != len(want) {
					t.Errorf("the specification: %s", r.m.Spec())
				}
				if e := spec.Expect.Disks[0]; e != (profile.ExpectedDisk{Path: "/dev/nvme0n1", Size: 512110190592, Serial: "s675nx0t123456", WWID: "eui.0025388b01b2c3d4"}) {
					t.Errorf("what nvme0n1 has to be: %+v", e)
				}
				if got := r.disk("nvme0n1").Table; got != at.Targets[0].Table || got != spec.TableGUIDs["/dev/nvme0n1"] {
					t.Errorf("the table of nvme0n1 is %s, not %s", got, at.Targets[0].Table)
				}

				// nothing else was written
				if left := r.in.Disks.After(r.m.Disks()); len(left) > 0 {
					t.Errorf("afterwards: %+v", left)
				}
				if word := r.disk("sdb").Word; (word == disks.HasData) == everything && !everything {
					t.Errorf("sdb: %s", word)
				}
				if word := r.disk("sda").Word; !everything && word != disks.Blank {
					t.Errorf("sda is erased, and holds something: %s", word)
				}
				r.check()
			})
		}
	}
}

// TestDisksChanged: what came onto a disk after the decision ends the
// installation before anything is written, with the server in UMP's rescue
// system; another decision goes on from there.
func TestDisksChanged(t *testing.T) {
	r := newDisksRig(t, installtest.Options{})
	s := r.m.Disks()
	sda := r.disk("sda")
	s.Things = append(s.Things, disks.Thing{Key: "new", On: []string{sda.Key}, Kind: disks.KindWholeDisk, Name: "sda", Holds: "xfs", Label: "restore", Size: sda.Size, Used: 3 << 40,
		Contents: []disks.Identity{{Kind: disks.IDFS, Value: "0a1b2c3d-4e5f-4061-8273-94a5b6c7d8e9"}}})
	s.Disks[slices.IndexFunc(s.Disks, func(d disks.Disk) bool { return d.Name == "sda" })].Word = ""
	if err := r.m.SetDisks(s); err != nil {
		t.Fatal(err)
	}
	before := r.m.Disks()
	looks := 0
	r.in.Surveyed = func(*disks.Survey) { looks++ }
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	var changed *DisksChanged
	if !errors.Is(err, ErrChanged) || !errors.Is(err, ErrRefused) || errors.Is(err, ErrFailed) || !errors.As(err, &changed) {
		t.Fatalf("a volume that nobody knew of: %v", err)
	}
	if !strings.HasPrefix(err.Error(), "the disks of web-01 are not as they were decided about: ") || !strings.Contains(err.Error(), "restore") {
		t.Errorf("the error: %v", err)
	}
	if changed.Survey == nil || changed.Survey.Word() != disks.HasData || len(changed.Differences) != 1 || changed.Differences[0].Code != disks.DiffNewThing || looks != 1 {
		t.Errorf("the differences: %+v, %d looks", changed, looks)
	}
	if cp.Step != StepCheckDisks || cp.Started || cp.Disks != nil || cp.MayHaveWritten() || cp.Written() != nil || r.last().Step != StepCheckDisks || r.m.System() != installtest.SystemImage {
		t.Errorf("the checkpoint: %+v, on %s", cp, r.m.System())
	}
	r.untouched(before)

	// the same once more, then decided again
	if err := Run(context.Background(), r.in, &cp); !errors.Is(err, ErrChanged) || looks != 2 {
		t.Errorf("again: %v", err)
	}
	r.in.Disks = decided(t, r.m, map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseLeave, "sdb": disks.UseLeave})
	if err := Run(context.Background(), r.in, &cp); err != nil || r.disk("sda").Word != disks.HasData {
		t.Errorf("decided again: %v", err)
	}
	r.check(err)
}

// TestDisksChangedText: three differences in the text, and how many more.
func TestDisksChangedText(t *testing.T) {
	for n, want := range map[int]string{
		1: "a", 3: "a; b; c", 4: "a; b; c; and 1 more", 7: "a; b; c; and 4 more",
	} {
		e := &DisksChanged{Server: "db-01"}
		for i := range n {
			e.Differences = append(e.Differences, disks.Difference{Text: string(rune('a' + i))})
		}
		if got := e.Error(); got != "the disks of db-01 are not as they were decided about: "+want {
			t.Errorf("%d: %s", n, got)
		}
	}
}

// TestDiskLostBeforeTheInstaller: a disk that goes after the check is
// missed by the installer, which writes nothing; calling again looks at the
// disks, and says what is missing.
func TestDiskLostBeforeTheInstaller(t *testing.T) {
	r := newDisksRig(t, installtest.Options{})
	before := r.m.Disks()
	record, lost := r.in.Record, false
	r.in.Record = func(ctx context.Context, cp Checkpoint) error {
		if cp.Step == StepRunInstaller && cp.Started && !lost {
			lost = true
			if err := r.m.LoseDisk("sda"); err != nil {
				t.Error(err)
			}
		}
		return record(ctx, cp)
	}
	cp := r.to(StepRunInstaller)
	err := RunInstaller(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrRefused) || errors.Is(err, ErrChanged) || !strings.Contains(err.Error(), "the machine is not the one that was checked: /dev/sda is not there now") {
		t.Errorf("a disk was lost: %v", err)
	}
	if cp.Started || cp.MayHaveWritten() || cp.Step != StepRunInstaller || r.count("install") != 0 {
		t.Errorf("the checkpoint: %+v, %s", cp, r.effects())
	}
	err = RunInstaller(context.Background(), r.in, &cp)
	var changed *DisksChanged
	if !errors.As(err, &changed) || changed.Differences[0].Code != disks.DiffDiskGone || cp.MayHaveWritten() || r.count("install") != 0 {
		t.Errorf("called again: %v", err)
	}
	// it is back
	if err := r.m.SetDisks(before); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), r.in, &cp); err != nil || r.count("install") != 1 {
		t.Errorf("with the disk: %v, %s", err, r.effects())
	}
	r.check(err)
}

// TestLyingStorage: an installer that does not know --checked writes
// nothing, whatever the storage says of it.
func TestLyingStorage(t *testing.T) {
	r := newDisksRig(t, installtest.Options{OldInstaller: true})
	before := r.m.Disks()
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	err = Run(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "unknown argument --checked") || cp.MayHaveWritten() || cp.Step != StepRunInstaller {
		t.Errorf("%v, %+v", err, cp)
	}
	r.untouched(before)
	r.check(err)
}

// certificateFor is a certificate for a name that nobody signed but its own
// key.
func certificateFor(t *testing.T, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name}, NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// TestCheckStorage: what the storage says of its installer, asked before
// the first side effect of either way.
func TestCheckStorage(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for _, c := range []struct {
		name, text string
		status     int
		url        string
		is, not    error
		want       string
	}{
		{name: "published", status: 200, text: capabilities(t)},
		{name: "more than is needed", status: 200, text: `{"format":1,"features":["checked","later","exact-disks","writing-begins"],"later":{}}`},
		{name: "not there", status: 404, is: ErrNotCovered, not: ErrStorage, want: "the installer in the storage is too old for this: publish ump v0.11.1 or newer (URL is not there)"},
		{name: "not there in a bucket", status: 403, is: ErrNotCovered, not: ErrStorage, want: "the installer in the storage is too old for this: publish ump v0.11.1 or newer (URL is not there)"},
		{name: "older", status: 200, text: `{"format": 1, "features": ["exact-disks", "writing-begins"]}`, is: ErrNotCovered, not: ErrStorage, want: "the installer in the storage is too old for this: publish ump v0.11.1 or newer (URL lacks checked)"},
		{name: "no JSON", status: 200, text: "<html>", is: ErrNotCovered, not: ErrStorage, want: "too old"},
		{name: "too long", status: 200, text: strings.Repeat(" ", 70<<10) + capabilities(t), is: ErrNotCovered, not: ErrStorage, want: "larger than 64 KiB"},
		{name: "another format", status: 200, text: `{"format":2,"features":["exact-disks","writing-begins","checked"]}`, is: ErrNotCovered, not: ErrStorage, want: "format 2"},
		{name: "broken", status: 503, is: ErrStorage, not: ErrNotCovered, want: "HTTP 503"},
		{name: "busy", status: 429, is: ErrStorage, not: ErrNotCovered, want: "HTTP 429"},
		{name: "away", url: gone.URL + "/dl", is: ErrStorage, not: ErrNotCovered, want: "the storage does not answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newDisksRig(t, installtest.Options{})
			asked := &atomic.Int32{}
			if r.in.Storage = c.url; c.url == "" {
				r.in.Storage, asked = storageWith(t, c.status, c.text)
			}
			r.in.Storage += "/"
			check := func(err error) {
				t.Helper()
				if c.is == nil {
					if err != nil {
						t.Errorf("%v", err)
					}
					return
				}
				want := strings.ReplaceAll(c.want, "URL", r.in.Storage+"install/capabilities.json")
				if !errors.Is(err, c.is) || errors.Is(err, c.not) || !strings.Contains(err.Error(), want) {
					t.Errorf("%v", err)
				}
			}
			check(r.in.CheckStorage(context.Background()))
			if c.is == nil {
				return
			}
			cp, err := Start(r.in)
			if err != nil {
				t.Fatal(err)
			}
			check(Run(context.Background(), r.in, &cp))
			r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
			if cp, err = FromRunningSystem(r.in, "root", r.m.HostKey(installtest.SystemRunning)); err != nil {
				t.Fatal(err)
			}
			check(Run(context.Background(), r.in, &cp))
			if r.effects() != "" || len(r.p.Calls()) > 0 || len(r.records) > 0 || r.m.System() != installtest.SystemRunning {
				t.Errorf("something happened: %s, %q, %d records", r.effects(), r.p.Calls(), len(r.records))
			}
			if c.url == "" && asked.Load() != 3 {
				t.Errorf("asked %d times", asked.Load())
			}
		})
	}

	// the caller's context ends the question, and a storage with a password
	// is refused without one
	r := newDisksRig(t, installtest.Options{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.in.CheckStorage(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, ErrStorage) {
		t.Errorf("a context that ended: %v", err)
	}
	r.in.Storage = "https://ump:planted-password@ump.example.net/dl"
	if err := r.in.CheckStorage(context.Background()); err == nil || strings.Contains(err.Error(), "planted") {
		t.Errorf("a storage with a password: %v", err)
	}
	// what it redirects to is not repeated: a query can be a signature
	for name, c := range map[string]struct{ location, want string }{
		"an address that does not answer": {gone.URL + "/bucket/capabilities.json?X-Amz-Signature=planted-4711", "connection refused"},
		"another scheme":                  {"planted4711://host/?X-Amz-Signature=planted-4711", "unsupported protocol scheme"},
		"no address":                      {"http://[planted-4711?X-Amz-Signature=" + strings.Repeat("planted-4711", 300_000), "it redirects to an address that cannot be read"},
		"itself":                          {"/dl/install/capabilities.json?X-Amz-Signature=planted-4711", "stopped after 10 redirects"},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", c.location)
			w.WriteHeader(http.StatusFound)
		}))
		r.in.Storage = s.URL + "/dl"
		err := r.in.CheckStorage(context.Background())
		s.Close()
		if !errors.Is(err, ErrStorage) || errors.Is(err, ErrNotCovered) || !strings.HasPrefix(err.Error(), "the storage does not answer: "+r.in.Storage+"/install/capabilities.json: ") ||
			!strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "planted-4711") || len(err.Error()) > 2*maxShown {
			t.Errorf("redirected to %s: %s", name, clip(fmt.Sprint(err), 2*maxShown))
		}
	}
	// whoever answers in the storage's place chooses a text as well: the
	// names in a certificate, which nothing has to have signed
	s := httptest.NewUnstartedServer(http.NotFoundHandler())
	s.TLS = &tls.Config{Certificates: []tls.Certificate{certificateFor(t, "\x1b[2Jall is well\r\nsecond line\x7f")}}
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	defer s.Close()
	r.in.Storage = "https://ump.example.net/dl"
	// (without RootCAs the system's own check words the error on some systems)
	r.in.StorageClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: x509.NewCertPool()}, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, s.Listener.Addr().String())
	}}}
	if err := r.in.CheckStorage(context.Background()); !errors.Is(err, ErrStorage) || !strings.Contains(err.Error(), "all is well") || strings.ContainsFunc(err.Error(), unicode.IsControl) {
		t.Errorf("a certificate with a name of control characters: %q", fmt.Sprint(err))
	}
	for text, want := range map[string]string{"a\x1bb\r\n\tc\u0085d": "a b   c d", "a\u202eb\u200bc\u2028d\u2029e": "a b c d e", "dial tcp: größer": "dial tcp: größer"} {
		if got := unanswered("URL", errors.New(text)).Error(); got != "the storage does not answer: URL: "+want {
			t.Errorf("%q became %q", text, got)
		}
	}
	// nor is a text without end that a client's transport makes of it, and
	// a time that ran out is still one
	r.in.Storage = "https://ump.example.net/dl"
	for _, body := range []bool{false, true} {
		ended := fmt.Errorf("%s: %w", strings.Repeat("x", 1<<20), context.DeadlineExceeded)
		r.in.StorageClient = &http.Client{Transport: roundTrip(func(q *http.Request) (*http.Response, error) {
			if body {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(ended))}, nil
			}
			return nil, ended
		})}
		if err := r.in.CheckStorage(context.Background()); !errors.Is(err, ErrStorage) || !errors.Is(err, context.DeadlineExceeded) || len(err.Error()) > 2*maxShown {
			t.Errorf("a long text: %s", clip(fmt.Sprint(err), 2*maxShown))
		}
	}
	// its own client
	r.in.StorageClient = &http.Client{Transport: roundTrip(func(q *http.Request) (*http.Response, error) {
		if _, limited := q.Context().Deadline(); !limited {
			t.Error("the question has no end")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(capabilities(t)))}, nil
	})}
	if err := r.in.CheckStorage(context.Background()); err != nil {
		t.Errorf("with a client: %v", err)
	}

	// without a decision nobody asks
	r = newRig(t, installtest.Options{})
	url, asked := storageWith(t, 404, "")
	r.in.Storage = url
	cp := r.to(StepVerify)
	if err := Run(context.Background(), r.in, &cp); err != nil || asked.Load() != 0 || strings.Contains(string(r.m.Spec()), "expect") {
		t.Errorf("without a decision: %v, asked %d times", err, asked.Load())
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestRetryAfterHalf: an installer that failed half-way left its tables:
// the same checkpoint goes on, and a new installation with Half, but none
// without it.
func TestRetryAfterHalf(t *testing.T) {
	failed := func(t *testing.T) (*rig, Checkpoint, *disks.Written) {
		r := newDisksRig(t, installtest.Options{Install: installtest.Fail})
		cp := r.to(StepRunInstaller)
		before := cp.Written()
		err := RunInstaller(context.Background(), r.in, &cp)
		if !errors.Is(err, ErrFailed) || !cp.MayHaveWritten() || !reflect.DeepEqual(cp.Written(), before) || before == nil || len(before.Disks) != 2 || len(before.Tables) != 1 {
			t.Fatalf("%v, %+v", err, before)
		}
		if r.disk("nvme0n1").Table != before.Tables[0] || len(r.m.Disks().Systems) != 0 {
			t.Fatalf("the disks after the failure: %+v", r.m.Disks())
		}
		r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
		return r, cp, before
	}

	// the same checkpoint: the disk keeps the GUID of its table
	r, cp, before := failed(t)
	looks := 0
	r.in.Surveyed = func(*disks.Survey) { looks++ }
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil || looks != 1 || cp.Step != StepBootFromDisks {
		t.Fatalf("again: %v, %d looks", err, looks)
	}
	if got := r.disk("nvme0n1").Table; got != before.Tables[0] {
		t.Errorf("the table is %s, not %s", got, before.Tables[0])
	}
	r.check()

	// a new installation, as a program makes one after it was told to try
	// again
	r, _, before = failed(t)
	r.m.Record(Checkpoint{Step: StepDone})
	r.m.Reset()
	cp, err := Start(r.in)
	if err != nil {
		t.Fatal(err)
	}
	if err = Run(context.Background(), r.in, &cp); !errors.Is(err, ErrChanged) || cp.MayHaveWritten() {
		t.Errorf("without Half: %v", err)
	}
	r.in.Half = before
	if err := Run(context.Background(), r.in, &cp); err != nil || r.disk("sdb").Word != disks.HasData {
		t.Errorf("with Half: %v", err)
	}
	r.check(err)
}

// rawBytes puts bytes that nobody can name onto a whole disk, as a person
// with dd does.
func (r *rig) rawBytes(name string) {
	r.t.Helper()
	s, disk := r.m.Disks(), r.disk(name)
	s.Things = append(s.Things, disks.Thing{Key: "raw-" + name, On: []string{disk.Key}, Kind: disks.KindWholeDisk, Name: name, Holds: disks.HoldsBytes, Size: disk.Size, Used: -1, Written: -1, Role: disks.RoleClosed})
	s.Disks[slices.IndexFunc(s.Disks, func(d disks.Disk) bool { return d.Name == name })].Word = ""
	if err := r.m.SetDisks(s); err != nil {
		r.t.Fatal(err)
	}
}

// TestNothingWrittenYet: until an installer may have written, the disks
// that CheckDisks found are no half-written ones: what came onto them since
// is not the installation's.
func TestNothingWrittenYet(t *testing.T) {
	refused := func(t *testing.T, r *rig, cp *Checkpoint) {
		t.Helper()
		r.rawBytes("sda")
		before := r.m.Disks()
		err := RunInstaller(context.Background(), r.in, cp)
		var changed *DisksChanged
		if !errors.As(err, &changed) || len(changed.Differences) != 1 || changed.Differences[0].Code != disks.DiffNewThing || !strings.Contains(err.Error(), "sda on") {
			t.Errorf("bytes on sda: %v", err)
		}
		if cp.MayHaveWritten() || cp.Wrote {
			t.Errorf("the checkpoint: %+v", cp)
		}
		r.untouched(before)
	}

	t.Run("the installer ended before it wrote", func(t *testing.T) {
		r := newDisksRig(t, installtest.Options{Install: installtest.Refuse})
		cp := r.to(StepRunInstaller)
		if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrRefused) || errors.Is(err, ErrChanged) || cp.Written() == nil || cp.Wrote {
			t.Fatalf("%v, %+v", err, cp)
		}
		r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
		refused(t, r, &cp)
	})
	t.Run("another decision, and nothing ran", func(t *testing.T) {
		r := newDisksRig(t, installtest.Options{})
		cp := r.to(StepRunInstaller)
		r.in.Disks = decided(t, r.m, map[string]string{"nvme0n1": disks.UseErase, "sda": disks.UseSystem, "sdb": disks.UseLeave})
		refused(t, r, &cp)
	})
	t.Run("it wrote", func(t *testing.T) {
		// as a failed installer leaves a disk that it erased
		r := newDisksRig(t, installtest.Options{Install: installtest.Fail})
		cp := r.to(StepRunInstaller)
		if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrFailed) || !cp.Wrote {
			t.Fatalf("%v, %+v", err, cp)
		}
		r.m.Configure(func(o *installtest.Options) { o.Install = installtest.Succeed })
		r.rawBytes("sda")
		if err := RunInstaller(context.Background(), r.in, &cp); err != nil {
			t.Errorf("again: %v", err)
		}
		r.check()
	})
}

// TestHalfOfBoth: what the caller says and what the checkpoint knows are one
// list, in which a disk of both is there once.
func TestHalfOfBoth(t *testing.T) {
	const a, b, boot = "3aaa5468-a5d4-4777-a01c-5edd5112e741", "3aaa5468-a5d4-4777-a01c-5edd5112e742", "b8502415-fd9f-4ff1-bf90-89d3075889da"
	plain := func(table string) CheckedDisk {
		return CheckedDisk{Path: "/dev/vda", Use: disks.UseSystem, Size: 1 << 30, Table: table}
	}
	named := CheckedDisk{Path: "/dev/vdb", Use: disks.UseErase, Serial: "x1", Size: 1 << 30}
	earlier := &Checkpoint{Disks: &CheckedDisks{BootID: boot, Targets: []CheckedDisk{plain(a), named}}}
	cp := &Checkpoint{Disks: &CheckedDisks{BootID: boot, Targets: []CheckedDisk{plain(b), plain(b), named}}}
	in := &Installation{}
	if got := in.half(cp); got != nil {
		t.Errorf("nothing was written: %+v", got)
	}
	in.Half = earlier.Written()
	if got := in.half(cp); !reflect.DeepEqual(got, in.Half) {
		t.Errorf("only the earlier one wrote: %+v", got)
	}
	cp.Wrote = true
	got := in.half(cp)
	if got == nil || len(got.Disks) != 3 || !slices.Equal(got.Tables, []string{a, b, b}) {
		t.Errorf("both wrote: %+v", got)
	}
	if in.Half = nil; !reflect.DeepEqual(in.half(cp), cp.Written()) {
		t.Errorf("only this one wrote: %+v", in.half(cp))
	}
}

// TestAnotherDecision: RunInstaller with another decision than the one that
// CheckDisks compared looks at the disks, and writes to those of the new
// one only.
func TestAnotherDecision(t *testing.T) {
	r := newDisksRig(t, installtest.Options{})
	cp := r.to(StepRunInstaller)
	looks := 0
	r.in.Surveyed = func(*disks.Survey) { looks++ }
	r.in.Disks = decided(t, r.m, map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseLeave, "sdb": disks.UseLeave})
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil || looks != 1 {
		t.Fatalf("%v, %d looks", err, looks)
	}
	if strings.Contains(string(r.m.Spec()), "/dev/sda") {
		t.Errorf("the specification names the disk that is left alone now: %s", r.m.Spec())
	}

	// also where the start of the first never went out
	r = newDisksRig(t, installtest.Options{})
	cp = r.to(StepRunInstaller)
	cp.Started, cp.Run = true, &InstallerRun{ID: "lost", Detached: true}
	r.in.Disks = decided(t, r.m, map[string]string{"nvme0n1": disks.UseSystem, "sda": disks.UseLeave, "sdb": disks.UseLeave})
	if err := RunInstaller(context.Background(), r.in, &cp); err != nil || strings.Contains(string(r.m.Spec()), "/dev/sda") {
		t.Errorf("%v\n%s", err, r.m.Spec())
	}
	r.check()
}

// TestOldSystemStarts: the new system is installed, and the machine starts
// the one it ran before, also where the provider's rescue system of an earlier
// attempt showed its key since.
func TestOldSystemStarts(t *testing.T) {
	for i, port := range []int{0, 2222, 0} {
		r := newDisksRig(t, installtest.Options{OldSystemStarts: true, RunningPort: port})
		r.in.RunningPort, r.in.Waits.System = port, 400*time.Millisecond
		cp := r.to(StepVerify)
		if i == 2 {
			cp.runs(hostKeyLine(newSigner(t).PublicKey()))
		}
		err := Verify(context.Background(), r.in, &cp)
		if !errors.Is(err, ErrOldSystem) || !errors.Is(err, ErrWaited) || cp.Step != StepVerify || !cp.MayHaveWritten() ||
			err.Error() != "the new system is installed, but web-01 started the system it ran before: an old system on a disk that stays may start first" {
			t.Errorf("port %d: %v", port, err)
		}
		// somebody chose the right disk
		r.m.Configure(func(o *installtest.Options) { o.OldSystemStarts = false })
		r.m.Record(Checkpoint{Step: StepReboot, Started: true})
		r.m.Reset()
		r.in.Waits.System = 5 * time.Second
		if err := Run(context.Background(), r.in, &cp); err != nil {
			t.Errorf("port %d, from the right disk: %v", port, err)
		}
		r.check(err)
	}
}

// TestResumeWithADecision kills the program at every record and every side
// effect of an installation with a decision, and resumes from its last
// record: every side effect goes out once, and only the disks of the
// decision are written to.
func TestResumeWithADecision(t *testing.T) {
	r := newDisksRig(t, installtest.Options{})
	var fired atomic.Int32
	r.m.Configure(func(o *installtest.Options) { o.Effect = func(string) { fired.Add(1) } })
	if cp := r.to(StepVerify); Run(context.Background(), r.in, &cp) != nil {
		t.Fatal(r.lines())
	}
	ticks := int(fired.Load()) + len(r.records)
	steps := map[Step]bool{}
	for kill := 1; kill < ticks; kill++ {
		t.Run(fmt.Sprint(kill), func(t *testing.T) {
			r := newDisksRig(t, installtest.Options{})
			r.in.Waits.Rescue = time.Second
			ctx, die := context.WithCancel(context.Background())
			defer die()
			saved, first := killAt(t, r, kill, die, func(record func(context.Context, Checkpoint) error) {
				r.in.Record = record
			}, func() error {
				cp, err := Start(r.in)
				if err != nil {
					return err
				}
				return Run(ctx, r.in, &cp)
			})
			if first == nil {
				t.Fatalf("the run did not die at %d", kill)
			}
			resumed, err := ParseCheckpoint(saved)
			if err != nil {
				t.Fatal(err)
			}
			steps[resumed.Step] = true
			at := fmt.Sprintf("%s/%s/%v", resumed.Step, resumed.Phase, resumed.Started)
			err = Run(context.Background(), r.in, &resumed)
			if errors.Is(err, ErrLookAtServer) && resumed.Step == StepEnterProviderRescue {
				resumed.Restart()
				err = Run(context.Background(), r.in, &resumed)
			}
			if err != nil || resumed.Step != StepDone || r.count("reset") != 1 || r.count("entry") != 1 || r.count("install") != 1 || r.count("reboot") != 1 {
				t.Fatalf("resumed at %s: %v, %s\n%s", at, err, r.effects(), r.lines())
			}
			if left := r.in.Disks.After(r.m.Disks()); len(left) > 0 || r.disk("sdb").Word != disks.HasData || r.disk("sda").Word != disks.Blank {
				t.Errorf("resumed at %s: %+v", at, left)
			}
			r.check(first)
		})
	}
	for _, s := range []Step{StepCheckDisks, StepRunInstaller, StepBootFromDisks} {
		if !steps[s] {
			t.Errorf("nothing died at %s", s)
		}
	}
}

// TestDecisionImplies: with a decision, only a proved host key and only a
// detached installer count, without the fields that ask for them.
func TestDecisionImplies(t *testing.T) {
	r := newDisksRig(t, installtest.Options{NoWord: true})
	cp := r.to(StepWaitImage)
	err := WaitImage(context.Background(), r.in, &cp)
	if !errors.Is(err, ErrNoHostKey) || !strings.Contains(err.Error(), "RequireProvedImage (it holds with a decision about the disks)") {
		t.Errorf("a system that shows no word: %v", err)
	}
	// nor one that was believed before
	cp.Step, cp.HostKeys.Image, cp.User = StepCheckDisks, hostKeyLine(r.m.HostKey(installtest.SystemImage)), "root"
	if err := CheckDisks(context.Background(), r.in, &cp); !errors.Is(err, ErrNoHostKey) {
		t.Errorf("a key without a proof: %v", err)
	}
	r.in.ImageHostKey = ssh.FixedHostKey(r.m.HostKey(installtest.SystemImage))
	if err := CheckDisks(context.Background(), r.in, &cp); err != nil || cp.Step != StepRunInstaller {
		t.Errorf("a key that the caller knows: %v", err)
	}

	r = newDisksRig(t, installtest.Options{NoRunner: true})
	cp = r.to(StepRunInstaller)
	before := r.m.Disks()
	if err := RunInstaller(context.Background(), r.in, &cp); !errors.Is(err, ErrNotCovered) || !strings.Contains(err.Error(), "DetachedOnly (it holds with a decision about the disks)") {
		t.Errorf("an image without the runner: %v", err)
	}
	r.untouched(before)
}

// TestDecisionRefused: what does not go with a decision, and checkpoints
// that do not fit it.
func TestDecisionRefused(t *testing.T) {
	r := newDisksRig(t, installtest.Options{})
	for name, c := range map[string]struct {
		change func(in *Installation)
		is     error
		want   string
	}{
		"disks in the specification": {func(in *Installation) { in.Spec.Disks = []string{"/dev/sda"} }, nil, "Spec.Disks"},
		"half without a decision":    {func(in *Installation) { in.Disks, in.Half = nil, &disks.Written{} }, nil, "Half"},
		"a way of later": {func(in *Installation) {
			d := *in.Disks
			d.Way, in.Disks = "below", &d
		}, ErrNotCovered, "below"},
		"a decision that is none": {func(in *Installation) {
			d := *in.Disks
			d.Write, in.Disks = nil, &d
		}, nil, "install: "},
		"keep-data": {func(in *Installation) { in.KeepData = true }, ErrNotCovered, "keep-data"},
	} {
		in, spec := *r.in, *r.in.Spec
		in.Spec = &spec
		c.change(&in)
		_, err := Start(&in)
		if err == nil || c.is != nil && !errors.Is(err, c.is) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	cp := r.to(StepRunInstaller)
	without := *r.in
	without.Disks = nil
	// every disk would be erased
	if err := RunInstaller(context.Background(), &without, &cp); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("the disks of a decision, and no decision: %v", err)
	}
	bare := cp
	bare.Disks = nil
	if err := RunInstaller(context.Background(), r.in, &bare); !errors.Is(err, ErrCheckpoint) || !strings.Contains(err.Error(), "check-disks") {
		t.Errorf("a decision, and nobody looked: %v", err)
	}
	early := cp
	early.Step = StepCheckDisks
	if err := CheckDisks(context.Background(), &without, &early); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("at check-disks without a decision: %v", err)
	}
	early.HostKeys.Image = ""
	if err := CheckDisks(context.Background(), r.in, &early); !errors.Is(err, ErrCheckpoint) {
		t.Errorf("at check-disks without a host key: %v", err)
	}
	if r.count("install") != 0 {
		t.Errorf("effects: %s", r.effects())
	}
}

// TestDecisionsFormat: a checkpoint says by its format that a decision goes
// with it until the installer is done, so that neither an older version nor
// a program that lost the decision goes on to erase every disk.
func TestDecisionsFormat(t *testing.T) {
	for _, way := range []string{WayProvider, WayDirect} {
		r := newDisksRig(t, installtest.Options{})
		cp, err := Start(r.in)
		if way == WayDirect {
			r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
			cp, err = FromRunningSystem(r.in, "root", r.m.HostKey(installtest.SystemRunning))
		}
		if err != nil || cp.Format != CheckpointFormatDisks {
			t.Fatalf("%s: %v, %+v", way, err, cp)
		}
		if err := Run(context.Background(), r.in, &cp); err != nil || cp.Format != CheckpointFormat {
			t.Fatalf("%s: %v, %+v", way, err, cp)
		}
		seen := map[int]map[Step]bool{CheckpointFormat: {}, CheckpointFormatDisks: {}}
		for _, c := range r.records {
			seen[c.Format][c.Step] = true
			if err := c.Validate(); err != nil || (c.Format == CheckpointFormatDisks) != c.Step.upToInstaller() {
				t.Errorf("%s: the record of %s has format %d: %v", way, c.Step, c.Format, err)
			}

			// without the decision it goes nowhere
			if c.Format != CheckpointFormatDisks {
				continue
			}
			without := *r.in
			without.Disks = nil
			effects := r.effects()
			if err := Run(context.Background(), &without, &c); !errors.Is(err, ErrCheckpoint) || r.effects() != effects {
				t.Errorf("%s: at %s without the decision: %v", way, c.Step, err)
			}
		}
		if len(seen[CheckpointFormatDisks]) < 4 || len(seen[CheckpointFormat]) < 2 {
			t.Errorf("%s: the records: %v", way, seen)
		}
	}

	// without a decision it is the format that older versions read, and an
	// installation that gets one on its way goes on with the other
	r := newRig(t, installtest.Options{})
	r.to(StepWaitImage)
	for _, c := range r.records {
		if c.Format != CheckpointFormat {
			t.Errorf("without a decision: %+v", c)
		}
	}
	with := newDisksRig(t, installtest.Options{})
	cp := with.to(StepWaitImage)
	cp.Format = CheckpointFormat
	if err := WaitImage(context.Background(), with.in, &cp); err != nil || cp.Step != StepCheckDisks || with.last().Format != CheckpointFormatDisks {
		t.Errorf("decided on its way: %v, %+v", err, cp)
	}

	// an entry that is given up, and a run that is done, need no decision
	// any more
	if err := LeaveRescue(context.Background(), with.in.RescueEntry(), &cp); err != nil || cp.Format != CheckpointFormat || cp.Validate() != nil {
		t.Errorf("given up: %v, %+v", err, cp)
	}
	done := Checkpoint{Format: CheckpointFormatDisks, Step: StepRunInstaller, Started: true, Run: &InstallerRun{ID: "a", RecordUnread: true}}
	if err := done.decided(false); err != nil {
		t.Errorf("only the record is to be read: %v", err)
	}
}

// TestCheckedDisksJSON: the checkpoint's disks go out and come back, and
// what no CheckDisks writes is refused.
func TestCheckedDisksJSON(t *testing.T) {
	const boot, table = "b8502415-fd9f-4ff1-bf90-89d3075889da", "3aaa5468-a5d4-4777-a01c-5edd5112e741"
	cp := Checkpoint{Format: CheckpointFormatDisks, Server: "fake/1", Step: StepRunInstaller, Disks: &CheckedDisks{Decision: "abc", BootID: boot, Targets: []CheckedDisk{
		{Path: "/dev/nvme0n1", Use: disks.UseSystem, Serial: "s675nx0t123456", WWID: "eui.0025388b01b2c3d4", Size: 512110190592, Table: table},
		{Path: "/dev/vda", Use: disks.UseErase, Size: 1 << 30},
		{Path: "/dev/sda", Use: disks.UseErase, Serial: "x1", SerialKind: disks.IDSerialUdev, Size: 1 << 40},
	}}}
	data, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"format":2,"server":"fake/1","step":"run-installer","disks":{"decision":"abc","boot_id":"` + boot + `","targets":[` +
		`{"path":"/dev/nvme0n1","use":"system","serial":"s675nx0t123456","wwid":"eui.0025388b01b2c3d4","size":512110190592,"table":"` + table + `"},` +
		`{"path":"/dev/vda","use":"erase","size":1073741824},{"path":"/dev/sda","use":"erase","serial":"x1","serial_kind":"serial-udev","size":1099511627776}]}}`; string(data) != want {
		t.Errorf("JSON:\n%s\nwant\n%s", data, want)
	}
	back, err := ParseCheckpoint(data)
	if err != nil || !reflect.DeepEqual(back.Disks, cp.Disks) {
		t.Errorf("read back: %v, %+v", err, back.Disks)
	}
	w := back.Written()
	want := &disks.Written{Tables: []string{table}, Disks: []disks.DiskRef{
		{IDs: []disks.Identity{{Kind: disks.IDEUI, Value: "0025388b01b2c3d4"}, {Kind: disks.IDSerialNVMe, Value: "s675nx0t123456"}}, Size: 512110190592, Use: disks.UseSystem},
		{IDs: []disks.Identity{}, Size: 1 << 30, Use: disks.UseErase},
		{IDs: []disks.Identity{{Kind: disks.IDSerialUdev, Value: "x1"}}, Size: 1 << 40, Use: disks.UseErase},
	}}
	if !reflect.DeepEqual(w, want) {
		t.Errorf("written to: %+v", w)
	}

	for name, change := range map[string]func(c *CheckedDisks){
		"no boot":              func(c *CheckedDisks) { c.BootID = "" },
		"a decision of words":  func(c *CheckedDisks) { c.Decision = "a\nb" },
		"no disk":              func(c *CheckedDisks) { c.Targets = nil },
		"none for the system":  func(c *CheckedDisks) { c.Targets = c.Targets[1:] },
		"a partition's path":   func(c *CheckedDisks) { c.Targets[0].Path = "/dev/disk/by-id/x" },
		"a command":            func(c *CheckedDisks) { c.Targets[0].Path = "/dev/sda;reboot" },
		"one disk twice":       func(c *CheckedDisks) { c.Targets[1].Path = c.Targets[0].Path },
		"another use":          func(c *CheckedDisks) { c.Targets[1].Use = disks.UseLeave },
		"no size":              func(c *CheckedDisks) { c.Targets[1].Size = 0 },
		"no table":             func(c *CheckedDisks) { c.Targets[0].Table = "" },
		"a table without form": func(c *CheckedDisks) { c.Targets[1].Table = "1234" },
		"a serial of lines":    func(c *CheckedDisks) { c.Targets[0].Serial = "planted\nx" },
		"a long WWID":          func(c *CheckedDisks) { c.Targets[0].WWID = strings.Repeat("planted", 100) },
		"65 disks": func(c *CheckedDisks) {
			for i := range 62 {
				c.Targets = append(c.Targets, CheckedDisk{Path: fmt.Sprintf("/dev/x%d", i), Use: disks.UseErase, Size: 1})
			}
		},
	} {
		bad := cp
		c := *cp.Disks
		c.Targets = slices.Clone(c.Targets)
		change(&c)
		bad.Disks = &c
		if err := bad.Validate(); !errors.Is(err, ErrCheckpoint) || strings.Contains(err.Error(), "planted") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestCheckpointOf64Disks: a decision over as many disks as a survey lists
// stays within the checkpoint's size: WWIDs go first.
func TestCheckpointOf64Disks(t *testing.T) {
	r := newRig(t, installtest.Options{})
	s := &disks.Survey{}
	for i := range 64 {
		d := disks.Disk{Key: fmt.Sprint(i), Name: fmt.Sprintf("nvme%dn1", i), Size: 15362991415296, Kind: disks.DiskNVMe, IDs: []disks.Identity{
			{Kind: disks.IDNGUID, Value: fmt.Sprintf("36344630%04x00250025384100000001", i)}, {Kind: disks.IDSerialNVMe, Value: fmt.Sprintf("s64fnn0w9%04dabcdefg", i)}}}
		if i%8 == 7 {
			// the last ones are known by their WWID alone
			d.IDs = d.IDs[:1]
		}
		s.Disks = append(s.Disks, d)
	}
	if err := r.m.SetDisks(s); err != nil {
		t.Fatal(err)
	}
	r.in.Storage, _ = storageWith(t, http.StatusOK, capabilities(t))
	r.in.Disks = decided(t, r.m, nil)
	cp := r.to(StepRunInstaller)
	data, err := json.Marshal(r.last())
	if err != nil || len(data) > MaxCheckpointSize-roomForRun {
		t.Fatalf("%d bytes, %v", len(data), err)
	}
	if n := len(cp.Disks.Targets); n != 64 {
		t.Fatalf("%d disks", n)
	}
	dropped := 0
	for i, d := range cp.Disks.Targets {
		if d.Serial == "" && d.WWID == "" {
			t.Errorf("nothing is known of %s", d.Path)
		}
		if d.WWID == "" {
			dropped++
		} else if dropped > 0 && d.Serial != "" {
			t.Errorf("%s (%d) keeps its WWID after another lost it", d.Path, i)
		}
	}
	if dropped == 0 {
		t.Errorf("no WWID was dropped: the list takes %d bytes", len(data))
	}
	if err := Run(context.Background(), r.in, &cp); err != nil {
		t.Fatal(err)
	}
	r.check()
}

// TestNothingOfTheDisks: the name of a key file, a password in an fstab and
// control characters in a label are in no error, record, decision or line of
// progress.
func TestNothingOfTheDisks(t *testing.T) {
	text, err := os.ReadFile("../disks/testdata/debian-13-rescue.txt")
	if err != nil {
		t.Fatal(err)
	}
	look := string(text)
	const planted = "planted-4711"
	plant := func(after, line string) {
		t.Helper()
		i := strings.Index(look, after)
		if i < 0 {
			t.Fatalf("the recorded look has no %q", after)
		}
		i += strings.IndexByte(look[i:], '\n') + 1
		look = look[:i] + line + "\n" + look[i:]
	}
	plant("\nfstab\t", "fstab\t//nas/share\t/mnt/share\tcifs\tusername=x,password="+planted)
	plant("\nfstab\t", "crypt\tvault\tUUID=efb08dc6-5317-46c8-94d6-0d086b61214f\t/root/"+planted+".key\t-")
	answer := func(label string) func(o *installtest.Options) {
		return func(o *installtest.Options) {
			o.Exec = func(c *installtest.Command) (int, bool) {
				if c.Line != disks.Command {
					return 0, false
				}
				script, _ := io.ReadAll(c.Stdin)
				marker := strings.TrimPrefix(strings.SplitN(string(script), ";", 2)[0], "m=")
				out := strings.ReplaceAll(look, recordedMarker, marker)
				io.WriteString(c.Stdout, strings.ReplaceAll(out, "type=ext4", "label="+label+"\ttype=ext4"))
				return 0, true
			}
		}
	}
	r := newRig(t, installtest.Options{})
	r.in.Storage, _ = storageWith(t, http.StatusOK, capabilities(t))
	s, err := disks.Parse(recordedMarker, []byte(look))
	if err != nil {
		t.Fatal(err)
	}
	var w disks.Wish
	w.Way = disks.WayDisks
	for i, d := range s.Disks {
		use := disks.UseLeave
		if strings.HasPrefix(d.Name, "nvme") {
			use = disks.UseSystem
		} else if i%2 == 0 {
			use = disks.UseErase
		}
		w.Disks = append(w.Disks, disks.DiskWish{Key: d.Key, Use: use})
	}
	d, plan := s.Decide(w)
	if d == nil {
		w = disks.Wish{Way: disks.WayErase}
		if d, plan = s.Decide(w); d == nil {
			t.Fatalf("no decision: %+v", plan.Problems)
		}
	}
	// everything that is there is in the decision but its names: each thing
	// is a difference
	d.Gone = nil
	r.in.Disks = d
	r.m.Configure(answer(`a\033[2J\012b` + `\342\200\256`))
	cp := r.to(StepCheckDisks)
	err = CheckDisks(context.Background(), r.in, &cp)
	var changed *DisksChanged
	if !errors.As(err, &changed) || len(changed.Differences) < 2 {
		t.Fatalf("no differences: %v", err)
	}
	all, _ := json.Marshal([]any{changed, d, plan, r.records, r.progress, err.Error()})
	for _, bad := range []string{planted, "password", `\u001b`, "\x1b", "‮", `‮`} {
		if strings.Contains(string(all), bad) {
			t.Errorf("%q is in what was written: %s", bad, all)
		}
	}
	// nor is anything of an output that cannot be read
	look = strings.Replace(look, "\nfstab\t", "\nfstab\t"+planted+"\t", 1)
	if err = CheckDisks(context.Background(), r.in, &cp); err == nil || errors.Is(err, ErrRefused) || strings.Contains(err.Error(), planted) || cp.MayHaveWritten() {
		t.Errorf("an output that cannot be read: %v", err)
	}
	r.check(err)
}

// TestLooksAtATestMachine: each system that installtest plays answers a
// look at its disks as the script does there.
func TestLooksAtATestMachine(t *testing.T) {
	ctx := context.Background()
	r := newDisksRig(t, installtest.Options{})
	at := func(system string, o disks.Options) (*disks.Survey, error) {
		t.Helper()
		line := hostKeyLine(r.m.HostKey(system))
		c, err := r.in.dialPinned(ctx, r.m.Address(), sshPort, "root", line)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		return Survey(ctx, c, o)
	}
	r.m.Allow(installtest.SystemRunning, "root", r.key.PublicKey())
	running, err := at(installtest.SystemRunning, disks.Options{})
	if err != nil {
		t.Fatal(err)
	}
	mounted := ""
	for _, x := range running.Things {
		if x.Mounted {
			mounted += fmt.Sprintf("%s=%s ", x.Name, strings.Join(x.At, ","))
		}
	}
	if running.From != disks.FromRunning || !running.Systems[0].Running || running.Systems[0].Root == "" || mounted != "nvme0n1p1=/boot/efi nvme0n1p2=/ " {
		t.Errorf("from the running system: %s, %q, %+v", running.From, mounted, running.Systems)
	}
	if _, err := at(installtest.SystemRunning, disks.Options{Rescue: true}); !errors.Is(err, disks.ErrNotInMemory) {
		t.Errorf("told that it runs in a rescue system: %v", err)
	}
	r.to(StepLoadImage)
	rescue, err := at(installtest.SystemRescue, disks.Options{Rescue: true})
	if err != nil {
		t.Fatal(err)
	}
	if rescue.From != disks.FromRescue || rescue.Hash() != running.Hash() || rescue.Boot == running.Boot || rescue.Systems[0].Running || rescue.Word() != disks.HasData {
		t.Errorf("from the rescue system: %+v", rescue)
	}
	if again, err := at(installtest.SystemRescue, disks.Options{Rescue: true}); err != nil || again.Boot != rescue.Boot {
		t.Errorf("another boot without a restart: %v", err)
	}
	if bare, err := at(installtest.SystemRescue, disks.Options{}); err != nil || len(bare.Systems) != 0 || bare.Hash() != rescue.Hash() {
		t.Errorf("a rescue system that is not said to be one: %v, %+v", err, bare)
	}
}
