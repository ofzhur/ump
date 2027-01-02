// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	inst "github.com/ofzhur/ump/internal/install"
	"github.com/ofzhur/ump/pkg/install/installtest"
)

// noMirror in the place of a path is an installer that puts Talos on one disk
// alone (talosStorage), as that of ump v0.14.0.
const noMirror = "talos-mirror"

// talosStorage is a storage with the repository's profiles and layouts, what
// the installer can do and a manifest for each Talos, as images/upload.sh
// publishes them. gone are the paths it does not have.
func talosStorage(t *testing.T, gone ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file := ""
		switch dir, name := path.Split(r.URL.Path); {
		case slices.Contains(gone, r.URL.Path):
		case dir == "/profiles/":
			file = filepath.Join("..", "..", "profiles", name)
		case r.URL.Path == "/install/capabilities.json":
			features := `"exact-disks", "writing-begins", "checked", "keep-plan", "talos"`
			if !slices.Contains(gone, noMirror) {
				features += `, "talos-mirror"`
			}
			fmt.Fprintf(w, `{"format": 1, "features": [%s]}`, features)
			return
		case strings.HasPrefix(dir, "/os/talos-1.") && name == "manifest.json":
			system := strings.Split(dir, "/")[2]
			fmt.Fprintf(w, `{"format": 1, "os": %q, "version": %q, "family": "talos", "platforms": {"metal": {"url": "https://example.com/metal.raw.zst"}, "hcloud": {"url": "https://example.com/hcloud.raw.zst"}}, "talosctl": {"url": "https://example.com/talosctl"}}`,
				system, strings.TrimPrefix(system, "talos-")+".0")
			return
		}
		data, err := os.ReadFile(file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeTalos plays Talos behind the fake ssh: what the commands of an
// installation leave in the memory of UMP's rescue system, what the installer
// says, and what answers on port 50000 of the server once it started from its
// disk.
type fakeTalos struct {
	e       *testEnv
	cluster *installtest.Talos
	// answer is what answers there, answers that of an address
	answer  installtest.TalosAnswer
	answers map[string]installtest.TalosAnswer
	// other is the address of a server that gets another system
	other string
	// after is what answers over SSH after the reboot, in the place of
	// Talos: what is under / of it (inst.RescueProbe); empty: nothing
	after string
	// files are those in the memory of the rescue systems, by address and
	// path
	files map[string]string
	// exit is the installer's exit status and said what it wrote then;
	// uploadExit and fetchExit are those of the commands before it, and
	// cleanExit that of the removal, which removes nothing then
	exit, uploadExit, fetchExit, cleanExit int
	said                                   string
	// exits is exit for the server at an address
	exits map[string]int
	// facts are the installer's record
	facts string
	// before runs before each command of an installation, by its name in
	// connection
	before func(what string)
	// asked runs with each connection to port 50000
	asked func()
	// jumped are the connections to port 50000 through a jump host, dialed
	// all of them
	jumped, dialed int
}

// talosFacts are the record of install.sh for Talos 1.15.0 on a server whose
// address the installer added (images/testdata/talos).
const talosFacts = "os=talos-1.15\nimage_version=1.15.0\ninstalled=2026-10-12T09:00:00Z\nprofile=talos-1.15\nlayout=inline\ndisks=/dev/nvme0n1\nboot_disk=/dev/nvme0n1\nhostname=web-01\ntalos_platform=metal\ninterfaces=uplink=52:54:00:12:34:56\nuplink=uplink\n"

// newTalosEnv is a test environment with web-01, a storage that has Talos, and
// a cluster whose file for a machine of the type lies in the file returned.
func newTalosEnv(t *testing.T, machine string) (*testEnv, string) {
	t.Helper()
	e := newTestEnv(t)
	resetFakePower()
	resetFakeKeys()
	t.Cleanup(func() {
		resetFakePower()
		resetFakeKeys()
	})
	// (what never comes is waited for this long)
	t.Setenv("UMP_WAIT", "1m")
	e.write(testConfig + "storage: " + talosStorage(t).URL + "\n")
	e.writeProfiles()
	return e, e.playTalos(t, machine)
}

// playTalos has the servers of e run Talos once it is on their disks, of a
// cluster whose file for a machine of the type lies in the file returned.
func (e *testEnv) playTalos(t *testing.T, machine string) (file string) {
	t.Helper()
	cluster, err := installtest.NewTalos(machine)
	if err != nil {
		t.Fatal(err)
	}
	e.talos = &fakeTalos{e: e, cluster: cluster, facts: talosFacts, files: map[string]string{}, answers: map[string]installtest.TalosAnswer{}}
	e.onRemote = e.talos.remote
	return e.talos.file(t)
}

// file writes the machine configuration of the cluster, for the user alone.
func (f *fakeTalos) file(t *testing.T) string {
	t.Helper()
	data, err := f.cluster.MachineConfig()
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "machine.yaml")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// named is file with a host name in it.
func (f *fakeTalos) named(t *testing.T, hostname string) string {
	t.Helper()
	name := f.file(t)
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(strings.Replace(string(data), "\ncluster:\n", "\n    network:\n        hostname: "+hostname+"\ncluster:\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

// ownProfile writes a profile of a person's own, that of Talos 1.15 with
// another name.
func ownProfile(t *testing.T, name string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "profiles", "talos-1.15.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ump", "profiles", name+".yaml")
	if err := os.WriteFile(file, []byte(strings.Replace(string(data), "\nname: talos-1.15\n", "\nname: "+name+"\n", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

// remote answers the commands of an installation of Talos (testEnv.onRemote).
func (f *fakeTalos) remote(argv []string, stdin string) (stdout, stderr string, code int, ok bool) {
	_, what, _ := strings.Cut(connection(argv), " ")
	addr, cmd := sshAddr(argv), argv[len(argv)-1]
	spec, config := addr+" "+inst.SpecPath, addr+" "+inst.TalosDir+"/config.yaml"
	if addr == f.other {
		return "", "", 0, false
	}
	if f.before != nil {
		f.before(what)
	}
	switch what {
	case "upload":
		if f.uploadExit == 255 {
			// (the command goes on there without its connection)
			f.files[spec] = stdin
			return "", "Connection reset by peer\n", 255, true
		}
		if f.uploadExit != 0 {
			return "", "sh: cannot create " + inst.SpecPath + ": No space left on device\n", f.uploadExit, true
		}
		f.files[spec] = stdin
		return "", "", 0, true
	case "installer":
		if f.fetchExit != 0 {
			return "", "curl: (22) The requested URL returned error: 404\n", f.fetchExit, true
		}
		return "", "", 0, true
	case "start":
		f.e.installs = append(f.e.installs, cmd)
		if f.files[spec] == "" {
			return "", "install.sh: no specification\ninstall.sh: nothing was written to the disks\n", 2, true
		}
		// (as one that was killed leaves them)
		f.files[config] = f.files[spec]
		exit := f.exit
		if x, ok := f.exits[addr]; ok {
			exit = x
		}
		// (the disks as they are named to it: ump reads none of these lines)
		plan, on := "==> system disk: /dev/nvme0n1 (476G SSD EXAMPLE-1), erased whole\n", "/dev/nvme0n1"
		var s sentTalos
		switch err := json.Unmarshal([]byte(f.files[spec]), &s); {
		case err != nil || (s.Talos.Mirror == true) != (len(s.Disks) == 2):
			return "", "install.sh: a mirror takes two disks, and one disk takes no mirror\ninstall.sh: nothing was written to the disks\n", 2, true
		case s.Talos.Mirror == true:
			plan = "==> system disks: " + s.Disks[0] + " (476G SSD EXAMPLE-1) and " + s.Disks[1] + " (476G SSD EXAMPLE-1), both erased whole, as a mirror of 512 GB\n"
			on = s.Disks[0] + " and " + s.Disks[1] + ", mirrored"
		}
		switch out := "==> machine: amd64, UEFI firmware, 16 CPUs, 64198 MB RAM\n" + plan; {
		case exit != 0:
			return out, f.said, exit, true
		case strings.Contains(cmd, "--dry-run"):
			return out + "==> dry run: stopping here, no disk was touched\n", "", 0, true
		default:
			f.e.installed = true
			return out + "==> writing begins\n==> installed: talos-1.15 1.15.0 as web-01 on " + on + "; reboot to start it\n", "", 0, true
		}
	case "clean":
		if f.cleanExit == 0 {
			delete(f.files, spec)
			delete(f.files, config)
		}
		return "", "", f.cleanExit, true
	case "record":
		return "fact " + strings.ReplaceAll(strings.TrimSpace(f.facts), "\n", "\nfact ") + "\n", "", 0, true
	}
	if !f.e.booted {
		return "", "", 0, false
	}
	if f.after != "" && cmd == inst.RescueProbe {
		return inst.RescueAnswerHead + "\n0\nDebian GNU/Linux 12 (bookworm)\nLinux\n" + f.after, "", 0, true
	}
	return "", "ssh: connect to host " + addr + " port 22: Connection refused\n", 255, true
}

// runs says that the server at addr runs Talos, which has no SSH.
func (f *fakeTalos) runs(addr string) bool {
	if f == nil {
		return false
	}
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	return f.after == "" && f.started(addr)
}

// started says that the server at addr started from the disk that Talos was
// written to. The caller has e.mu.
func (f *fakeTalos) started(addr string) bool {
	if addr == f.other {
		return false
	}
	if f.e.machines != nil {
		m := f.e.machines[addr]
		return m != nil && m.booted
	}
	return f.e.booted
}

// dial is app.dial: port 50000 of a server.
func (f *fakeTalos) dial(_ context.Context, network, address string) (net.Conn, error) {
	if f == nil {
		return nil, fmt.Errorf("no network in tests: %s", address)
	}
	addr, port, _ := net.SplitHostPort(address)
	f.e.mu.Lock()
	defer f.e.mu.Unlock()
	f.dialed++
	if f.asked != nil {
		f.asked()
	}
	answer := f.answer
	if a, ok := f.answers[addr]; ok {
		answer = a
	}
	if network != "tcp" || port != "50000" || !f.started(addr) || f.after != "" || answer == installtest.TalosSilent {
		return nil, errors.New("connection refused")
	}
	cfg := f.tls(answer)
	ours, theirs := net.Pipe()
	go func() {
		defer ours.Close()
		switch answer {
		case installtest.TalosNoTLS:
			io.WriteString(ours, "HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n")
		case installtest.TalosHangs:
			io.Copy(io.Discard, ours)
		default:
			tls.Server(ours, cfg).Handshake()
		}
	}()
	return theirs, nil
}

// through plays the ssh of a connection through a jump host.
func (f *fakeTalos) through(ctx context.Context, address string, stdin io.Reader, stdout io.Writer) (int, error) {
	conn, err := f.dial(ctx, "tcp", address)
	if f != nil {
		f.jumped++
	}
	if err != nil {
		return 255, nil
	}
	defer conn.Close()
	context.AfterFunc(ctx, func() { conn.Close() })
	go io.Copy(conn, stdin)
	io.Copy(stdout, conn)
	return 0, nil
}

// tls is a server that shows what a Talos does that gives the answer.
func (f *fakeTalos) tls(answer installtest.TalosAnswer) *tls.Config {
	f.e.t.Helper()
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), Subject: pkix.Name{CommonName: "web-01"}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		f.e.t.Fatal(err)
	}
	by, signer := &x509.Certificate{}, any(private)
	switch answer {
	case installtest.TalosOpen:
		leaf.Subject.CommonName = "maintenance-service.talos.dev"
	case installtest.TalosOtherCluster:
		by.Subject.Organization = []string{"talos"}
	default:
		if by, err = x509.ParseCertificate(f.cluster.CA.Certificate[0]); err != nil {
			f.e.t.Fatal(err)
		}
		signer = f.cluster.CA.PrivateKey
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, by, public, signer)
	if err != nil {
		f.e.t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: private}}}
}

// leaks says whether a text has a secret of the machine configuration: its
// token as it is, or in base64 wherever it stands in the text that was
// encoded, or the authority's key.
func (f *fakeTalos) leaks(text string) bool {
	secrets := []string{installtest.PlantedToken}
	for i := range 3 {
		b := base64.StdEncoding.EncodeToString([]byte(strings.Repeat(" ", i) + installtest.PlantedToken))
		secrets = append(secrets, b[4:len(b)-4])
	}
	key, err := x509.MarshalPKCS8PrivateKey(f.cluster.CA.PrivateKey)
	if err != nil {
		f.e.t.Fatal(err)
	}
	secrets = append(secrets, base64.StdEncoding.EncodeToString(key))
	return slices.ContainsFunc(secrets, func(s string) bool { return strings.Contains(text, s) })
}

// check runs ump, and looks for the secrets of the machine configuration in
// all it wrote and in every argument and input of its commands but the one
// upload, and for the file's name (secret) in what outlives the run. The
// rescue system has nothing of it after the end.
func (e *testEnv) check(stdin string, tty bool, secret string, args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	e.remoteCalls, e.remoteStdin, e.installs = nil, nil, nil
	fakePower.actions = nil
	stdout, stderr, code = e.run(stdin, tty, args...)
	f := e.talos
	if f.leaks(stdout + stderr) {
		e.t.Errorf("%v: a secret of the machine configuration in ump's output", args)
	}
	for i, argv := range e.remoteCalls {
		if how := connection(argv); f.leaks(strings.Join(argv, " ")) || f.leaks(e.remoteStdin[i]) && how != "pinned upload" {
			e.t.Errorf("%v: a secret of the machine configuration went with %q", args, how)
		}
	}
	for file := range f.files {
		if f.cleanExit == 0 {
			e.t.Errorf("%v: left in the rescue system: %s", args, file)
		}
	}
	filepath.WalkDir(filepath.Dir(e.cfgPath), func(name string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			// (one that was there during the walk only is a lock, or a file
			// before its rename)
			if data, err := os.ReadFile(name); !errors.Is(err, fs.ErrNotExist) && err != nil || f.leaks(string(data)) || secret != "" && strings.Contains(string(data), secret) {
				e.t.Errorf("%v: the machine configuration, or its file's name, is in %s (%v)", args, name, err)
			}
		}
		return nil
	})
	return stdout, stderr, code
}

// nodeDisk is a layout of a person's own with an image part, as an entry
// of layouts.yaml.
const nodeDisk = `
  node-disk:
    description: Talos on the second NVMe disk
    parts:
      - {type: image, target: ["nvme1n1$"], size: all}
`

// addLayout puts an entry at the end of the local layouts.yaml.
func addLayout(t *testing.T, entry string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ump", "profiles", "layouts.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(entry); err != nil {
		t.Fatal(err)
	}
}

// nvmeByID, secondByID and volumeByID name the disks of aside, second and
// customers.
const (
	nvmeByID   = "/dev/disk/by-id/nvme-EXAMPLE_SSD_S4GENA0M100001"
	secondByID = "/dev/disk/by-id/nvme-EXAMPLE_SSD_S4GENA0M100002"
	volumeByID = "/dev/disk/by-id/scsi-0HC_Volume_12345670"
)

// TestTalosProfileCommands: the profiles of Talos are published ones, and one
// of a person's own made from them is checked like every other, with the
// layout it carries or with a named one of the person's. The published layouts
// have none for Talos.
func TestTalosProfileCommands(t *testing.T) {
	e := newTestEnv(t)
	e.write(testConfig + "storage: " + talosStorage(t).URL + "\n")
	out, errOut, code := e.run("", false, "config", "disk-layout", "list")
	if code != 0 || !strings.Contains(out, "\nlvm-linear ") || strings.Contains(out, "image") || strings.Contains(out, "alos") {
		t.Errorf("layouts: code %d, %q\n%s", code, errOut, out)
	}
	if out, _, code := e.run("", false, "config", "os", "list"); code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), " talos-1.14 talos-1.14 (inline) none none published ") || !strings.Contains(out, "talos-1.15 ") {
		t.Errorf("list: code %d\n%s", code, out)
	}
	dir := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "ump", "profiles")
	if out, errOut, code := e.run("", false, "config", "os", "create", "node", "--from", "talos-1.14"); code != 0 {
		t.Fatalf("create: code %d, %q\n%s", code, errOut, out)
	}
	e.editorHook = func(string) error { return nil }
	if out, errOut, code := e.run("", true, "config", "os", "edit", "node"); code != 0 || !strings.Contains(out, "Profile node is valid (talos-1.14, layout inline).\n") {
		t.Errorf("edit: code %d, %q\n%s", code, errOut, out)
	}
	e.editorHook = func(path string) error {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString("timezone: UTC\n")
		return err
	}
	if _, errOut, code := e.run("", true, "config", "os", "edit", "node"); code != 1 || !strings.Contains(errOut, "it is not valid: profile node: timezone: Talos has none") {
		t.Errorf("edit with a time zone: code %d, %q", code, errOut)
	}
	if out, errOut, code := e.run("", false, "config", "os", "list"); code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), " node talos-1.14 (inline) none none yours ") {
		t.Errorf("list with the profile: code %d, %q\n%s", code, errOut, out)
	}
	// a named one: it is listed, an edit of it and of another layout is
	// saved, and a profile names it
	addLayout(t, nodeDisk)
	if out, errOut, code := e.run("", false, "config", "disk-layout", "list"); code != 0 || !strings.Contains(strings.Join(strings.Fields(out), " "), " node-disk 1 (image) ok Talos on the second NVMe disk ") {
		t.Errorf("layouts with one of one's own: code %d, %q\n%s", code, errOut, out)
	}
	for _, name := range []string{"node-disk", "lvm-linear"} {
		e.editorHook = func(path string) error {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			return os.WriteFile(path, []byte(strings.Replace(string(data), "description: ", "description: edited, ", 1)), 0)
		}
		if out, errOut, code := e.run("", true, "config", "disk-layout", "edit", name); code != 0 {
			t.Errorf("edit of %s: code %d, %q\n%s", name, code, errOut, out)
		}
		if out, _, code := e.run("", false, "config", "disk-layout", "get", name); code != 0 || !strings.Contains(out, "description: edited, ") {
			t.Errorf("%s after its edit: code %d\n%s", name, code, out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "named.yaml"), []byte("os: talos-1.14\ndisks: node-disk\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.editorHook = func(string) error { return nil }
	if out, errOut, code := e.run("", true, "config", "os", "edit", "named"); code != 0 || !strings.Contains(out, "Profile named is valid (talos-1.14, layout node-disk).\n") {
		t.Errorf("a profile with the named layout: code %d, %q\n%s", code, errOut, out)
	}
}

// account makes the account one, where web-01 is, one of another provider
// type.
func (e *testEnv) account(providerType string) {
	_, storage, _ := strings.Cut(e.read(), "\nstorage: ")
	e.write("accounts:\n  one:\n    type: " + providerType + "\n    password: s3cret\nstorage: " + storage)
}

// interruptNow interrupts the run, as Ctrl-C does, interruptOn does so with a
// command of an installation (fakeTalos.before), and interruptSoon a moment
// after it.
func (e *testEnv) interruptNow() { e.interrupt() }
func (e *testEnv) interruptOn(command string) func(string) {
	return func(what string) {
		if what == command {
			e.interrupt()
		}
	}
}
func (e *testEnv) interruptSoon(command string) func(string) {
	return func(what string) {
		if what == command {
			time.AfterFunc(20*time.Millisecond, e.interrupt)
		}
	}
}

// provisioned says that a playbook ran.
func (e *testEnv) provisioned() bool { return len(e.ansibleRuns()) > 0 }

// reinstallTalos are the arguments of a reinstall of web-01 with Talos.
func reinstallTalos(file string, more ...string) []string {
	return append([]string{"server", "reinstall", "web-01", "--profile", "talos-1.15", "--machine-config", file, "--account", "one"}, more...)
}

// lacks fails the test for each of the texts that is not in got.
func lacks(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, want := range texts {
		if !strings.Contains(got, want) {
			t.Errorf("%s lacks %q:\n%s", what, want, got)
		}
	}
}

// sent is what the installer got for Talos.
type sentTalos struct {
	Disks []string `json:"disks"`
	Talos struct {
		Platform      string `json:"platform"`
		MachineConfig string `json:"machine_config"`
		Network       string `json:"network"`
		Address       string `json:"address"`
		EraseOthers   bool   `json:"erase_others"`
		Mirror        any    `json:"mirror"` // (nil: not in it)
	} `json:"talos"`
}

func (e *testEnv) sent() (s sentTalos, config string) {
	e.t.Helper()
	for i, argv := range e.remoteCalls {
		if connection(argv) != "pinned upload" {
			continue
		}
		if err := json.Unmarshal([]byte(e.remoteStdin[i]), &s); err != nil {
			e.t.Fatal(err)
		}
		data, err := base64.StdEncoding.DecodeString(s.Talos.MachineConfig)
		if err != nil {
			e.t.Fatal(err)
		}
		return s, string(data)
	}
	return s, ""
}

// installedServers is the state as ump v0.13.1 reads it: strictly, with these
// keys of an installation and no others.
func (e *testEnv) installedServers() map[string]map[string]any {
	e.t.Helper()
	var doc struct {
		Version int            `yaml:"version"`
		Updated string         `yaml:"updated"`
		Manual  map[string]any `yaml:"manual"`
		Servers map[string]struct {
			Installed *struct {
				OS           string            `yaml:"os"`
				ImageVersion string            `yaml:"image_version,omitempty"`
				Kernel       string            `yaml:"kernel,omitempty"`
				Profile      string            `yaml:"profile"`
				Layout       string            `yaml:"layout,omitempty"`
				Hostname     string            `yaml:"hostname,omitempty"`
				Admin        string            `yaml:"admin,omitempty"`
				Interfaces   map[string]string `yaml:"interfaces,omitempty"`
				At           time.Time         `yaml:"at"`
			} `yaml:"installed"`
			Groups     []string         `yaml:"groups"`
			Private    []map[string]any `yaml:"private_networks"`
			StaleFacts bool             `yaml:"stale_facts"`
		} `yaml:"servers"`
	}
	text := e.readState()
	dec := yaml.NewDecoder(strings.NewReader(text))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil && err != io.EOF {
		e.t.Fatalf("ump v0.13.1 does not read the state: %v\n%s", err, text)
	}
	servers := map[string]map[string]any{}
	for ref, s := range doc.Servers {
		if s.Installed == nil {
			continue
		}
		data, _ := yaml.Marshal(s.Installed)
		all := map[string]any{}
		yaml.Unmarshal(data, &all)
		delete(all, "at")
		servers[ref] = all
	}
	return servers
}

// recorded checks what the state says of Talos on web-01, the one server in
// it.
func (e *testEnv) recorded(what string) {
	e.t.Helper()
	want := map[string]any{"os": "talos-1.15", "image_version": "1.15.0", "profile": "talos-1.15", "layout": "inline", "hostname": "web-01", "interfaces": map[string]any{"uplink": "52:54:00:12:34:56"}}
	servers := e.installedServers()
	for _, got := range servers {
		if len(servers) != 1 || !reflect.DeepEqual(got, want) {
			e.t.Errorf("%s: the state has %v, want one with %v", what, servers, want)
		}
	}
	if len(servers) == 0 {
		e.t.Errorf("%s: nothing in the state", what)
	}
}

// TestTalosInstalled: the plan, the question, the commands in their order,
// what the installer gets, the last lines, the JSON result and the state.
func TestTalosInstalled(t *testing.T) {
	const loaded = "unchecked probe, unchecked probe, new look, pinned probe, pinned entry, new version, "
	e, file := newTalosEnv(t, "controlplane")
	out, errOut, code := e.check("y\n", true, file, reinstallTalos(file, "--disks", nvmeByID, "-o", "json")...)
	if want := loaded + "pinned upload, pinned installer, pinned start, pinned clean, pinned record, pinned reboot"; code != 0 || e.connections() != want {
		t.Fatalf("code %d, connections\n%s\nwant\n%s\n%s", code, e.connections(), want, errOut)
	}
	lacks(t, "stderr", errOut,
		"so the first one is believed; the machine configuration, with the keys of the cluster, goes there\nmachine configuration: control plane of the cluster \"example\", https://192.0.2.10:6443, CA ",
		"\nhost name: web-01, added\nway in: the rescue system of provider type fake\n",
		"Install talos-1.15 (profile talos-1.15 from ",
		` on fake/1 (web-01, 203.0.113.10) as web-01? Its disk `+nvmeByID+` is erased; the other disks stay as they are. Control plane of the cluster "example", https://192.0.2.10:6443. [y/N]: `,
		"\nRebooting web-01 into Talos 1.15.0 ...\nWaiting for Talos on 203.0.113.10 to show a certificate of its cluster on port 50000 (up to 1m) ... up after ",
		"\nweb-01 runs Talos 1.15.0: its certificate is the cluster's.\nThe first control plane of a new cluster needs, once and on no other: talosctl --talosconfig talosconfig -e 203.0.113.10 -n 203.0.113.10 bootstrap (docs/talos.md).\n")
	if strings.Contains(errOut, "rovision") || strings.Contains(errOut, "log in as") || e.provisioned() || len(e.forgotHosts) != 0 {
		t.Errorf("Ansible %v, forgotten host keys %v\n%s", e.ansibleCalls, e.forgotHosts, errOut)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(out), &result); err != nil || result["admin"] != nil || result["unconfirmed"] != nil || result["rebooted"] != true || result["provisioned"] != false ||
		!reflect.DeepEqual(result["system"], map[string]any{"name": "Talos (v1.15.0)", "root": ""}) {
		t.Errorf("result: %v\n%s", err, out)
	}
	s, config := e.sent()
	if s.Talos.Platform != "metal" || s.Talos.Network != "add" || s.Talos.Address != "" || s.Talos.EraseOthers || !slices.Equal(s.Disks, []string{nvmeByID}) || !strings.Contains(config, "web-01") {
		t.Errorf("the installer got disks %v, platform %q, network %q, address %q, erase_others %v", s.Disks, s.Talos.Platform, s.Talos.Network, s.Talos.Address, s.Talos.EraseOthers)
	}
	if want := []string{"bash /tmp/ump-install.sh --spec /tmp/ump-install.json --record " + inst.RecordDir}; !slices.Equal(e.installs, want) {
		t.Errorf("installer: %q", e.installs)
	}
	e.recorded("installed")
	noLocks(t, "installed")

	// a second control plane is told the same, and no "Next"; a worker of the
	// cluster is said to need its control plane, and nothing of a bootstrap
	e, file = newTalosEnv(t, "worker")
	_, errOut, code = e.check("", false, file, reinstallTalos(file, "--yes", "--erase-all")...)
	lacks(t, "stderr of a worker", errOut,
		"machine configuration: worker of the cluster \"example\"",
		"\nA worker answers once it reaches its control plane at https://192.0.2.10:6443: up to 1m. It is installed already; Ctrl-C ends the waiting only.\nWaiting for Talos on ",
		"\nweb-01 runs Talos 1.15.0: its certificate is the cluster's.\n")
	if s, _ := e.sent(); code != 0 || strings.Contains(errOut, "bootstrap") || !s.Talos.EraseOthers || len(s.Disks) != 0 {
		t.Errorf("a worker: code %d, %+v\n%s", code, s.Disks, errOut)
	}

	// --no-reboot: installed, recorded, not looked at
	e, file = newTalosEnv(t, "controlplane")
	_, errOut, code = e.check("", false, file, reinstallTalos(file, "--yes", "--no-reboot")...)
	if code != 0 || e.reboots != 0 || e.talos.dialed != 0 || !strings.HasSuffix(errOut, "Installed; web-01 stays in the UMP rescue system, a reboot starts Talos 1.15.0.\n") {
		t.Errorf("--no-reboot: code %d, %d reboots, %d connections\n%s", code, e.reboots, e.talos.dialed, errOut)
	}
	e.recorded("--no-reboot")
}

// TestTalosQuestion: what the question says of the disks and of the way in.
func TestTalosQuestion(t *testing.T) {
	const yes = "Install talos-1.15 "
	volume := customers("sdb", "12345670")
	for _, c := range []struct {
		name  string
		setup func(e *testEnv)
		more  []string
		want  []string
	}{
		{"no disk is named", nil, nil, []string{" as web-01? One disk is erased, the only one or the one you name once the rescue system runs, or two that you choose there for a mirror; the others stay as they are. Control plane of "}},
		{"no disk is named, an installer without the mirror", func(e *testEnv) { e.storage(noMirror) }, nil, []string{" as web-01? One disk is erased: the only one, or the one you name once the rescue system runs; the others stay as they are. Control plane of "}},
		{"two disks", nil, []string{"--disks", secondByID + "," + nvmeByID}, []string{" as web-01? Its disks " + secondByID + " and " + nvmeByID + " are erased and become a mirror; the other disks stay as they are. Control plane of "}},
		{"every disk, and two named", nil, []string{"--erase-all", "--disks", nvmeByID + "," + secondByID}, []string{" as web-01? Every disk of the server is erased; Talos goes on " + nvmeByID + " and " + secondByID + " as a mirror. Control plane of "}},
		{"every disk", nil, []string{"--erase-all"}, []string{" as web-01? Every disk of the server is erased; Talos goes on the first of 10 GB or more. Control plane of "}},
		{"every disk, and one named", nil, []string{"--erase-all", "--disks", nvmeByID}, []string{" as web-01? Every disk of the server is erased; Talos goes on " + nvmeByID + ". Control plane of "}},
		{"a layout that names one", func(e *testEnv) { addLayout(t, nodeDisk) }, []string{"--layout", "node-disk"}, []string{" as web-01? The disk that the layout names in the rescue system (nvme1n1$) is erased; the other disks stay as they are. "}},
		// a volume is said to go where it is certain to
		{"a volume that stays, maybe", func(e *testEnv) { e.disks.answer = aside(true, volume) }, nil, []string{"3.1 GB used. " + yes}},
		{"a volume that stays", func(e *testEnv) { e.disks.answer = aside(true, volume) }, []string{"--disks", nvmeByID}, []string{"3.1 GB used. " + yes}},
		{"a volume that is named", func(e *testEnv) { e.disks.answer = aside(true, volume) }, []string{"--disks", volumeByID}, []string{`holds ext4 "customers", 412 GB used: it is erased too. ` + yes}},
		{"a volume that is named second", func(e *testEnv) { e.disks.answer = aside(true, volume) }, []string{"--disks", nvmeByID + "," + volumeByID}, []string{`holds ext4 "customers", 412 GB used: it is erased too. ` + yes}},
		{"a volume beside a mirror", func(e *testEnv) { e.disks.answer = aside(true, second, volume) }, []string{"--disks", nvmeByID + "," + secondByID}, []string{"3.1 GB used. " + yes}},
		{"a volume among all", func(e *testEnv) { e.disks.answer = aside(true, volume) }, []string{"--erase-all"}, []string{`holds ext4 "customers", 412 GB used: it is erased too. Erase all of it? ` + yes}},
		{"one disk alone", func(e *testEnv) { e.disks.answer = aside(true) }, nil, []string{"3.1 GB used. " + yes}},
		{"a disk by its place", nil, []string{"--disks", "/dev/disk/by-path/pci-0000:01:00.0-nvme-1"}, []string{" as web-01? Its disk /dev/disk/by-path/pci-0000:01:00.0-nvme-1 is erased; the other disks stay as they are. "}},
		{"the provider's installation, maybe", func(e *testEnv) { fakeStock = true; e.account("norescue") }, []string{"--erase-all"}, []string{". Where the running system does not let ump in, the provider installs its own Linux on it first, which erases it. "}},
		{"the provider's installation", func(*testEnv) { fakeStock, fakeKeyless = true, true }, []string{"--erase-all", "--via", "provider"}, []string{". The provider installs its own Linux on it first, which erases it. "}},
		{"the direct way", nil, []string{"--via", "direct"}, []string{"\nway in: the running system over SSH, whose host key this computer has to know\n"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			e.directRoot = true
			t.Cleanup(func() { fakeStock, fakeKeyless = false, false })
			if c.setup != nil {
				c.setup(e)
			}
			_, errOut, code := e.check("n\n", true, file, reinstallTalos(file, c.more...)...)
			if code != exitAborted || len(fakePower.actions) != 0 || len(e.installs) != 0 {
				t.Errorf("code %d, provider %v", code, fakePower.actions)
			}
			lacks(t, "stderr", errOut, c.want...)
		})
	}

	// a provider without a rescue system: Talos cannot be left again there
	e, file := newTalosEnv(t, "controlplane")
	e.account("norescue")
	e.directRoot = true
	_, errOut, code := e.check("n\n", true, file, reinstallTalos(file)...)
	if code != exitAborted {
		t.Errorf("code %d", code)
	}
	lacks(t, "stderr", errOut, " There is no rescue system to fall back on: a failed installation is yours to recover. Talos cannot be left again from here: the next reinstall of this server is the provider's. [y/N]: ",
		"\nway in: the running system over SSH, whose host key this computer has to know\n")
	if strings.Contains(errOut, "installs its own Linux") {
		t.Errorf("the provider's installation is said without --erase-all:\n%s", errOut)
	}
}

// TestTalosRefused: what is refused before anything of the server, or its
// provider, is asked for a change, in the order of the checks.
func TestTalosRefused(t *testing.T) {
	const talos = "Talos needs a machine configuration: --machine-config FILE (docs/talos.md)\n"
	unattended := "an unattended installation of Talos would have to keep the machine configuration, with its secrets, until the machine fetches it: leave --unattended out\n"
	for _, c := range []struct {
		name  string
		setup func(e *testEnv, file string)
		args  []string // FILE stands for the file
		want  string
		code  int
	}{
		{"no file", nil, []string{"--profile", "talos-1.15"}, talos, exitUsage},
		{"no file, by the system", nil, []string{"--os", "talos-1.15"}, talos, exitUsage},
		{"no file, a profile of one's own", func(e *testEnv, _ string) { ownProfile(t, "node") }, []string{"--profile", "node"}, talos, exitUsage},
		{"no file, without a repository", func(e *testEnv, _ string) { os.RemoveAll(e.repo) }, []string{"--profile", "talos-1.15"}, talos, exitUsage},
		{"no such file", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE.gone"}, "machine.yaml.gone: no such file or directory\n", exitUsage},
		{"a file that is none", func(_ *testEnv, file string) {
			os.WriteFile(file, []byte("a: "+installtest.PlantedToken+"\n"), 0o600)
		}, []string{"--profile", "talos-1.15", "--machine-config", "FILE"}, "the machine configuration", exitUsage},
		{"standard input, and a question", nil, []string{"--profile", "talos-1.15", "--machine-config", "-"}, "--machine-config - reads the machine configuration from standard input, where no question can be answered then: add --yes\n", exitUsage},
		{"three disks", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + "," + secondByID + "," + volumeByID}, "ump: --disks names 3 disks, and Talos takes one, or two as a mirror\n", exitUsage},
		{"one disk twice", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + "," + nvmeByID}, "ump: --disks names one disk twice\n", exitUsage},
		{"two disks by the kernel's names", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", "/dev/sda,/dev/sdb"}, "ump: --disks /dev/sda: name the disk by its path under /dev/disk/by-id. The kernel gives names such as /dev/sda anew at every start", exitUsage},
		{"the second one by the kernel's name", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + ",/dev/sdb", "--erase-all"}, "ump: --disks /dev/sdb: name the disk by its path under /dev/disk/by-id. ", exitUsage},
		{"a second one without a name", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + ","}, "ump: --disks " + nvmeByID + ",: name the disk by its path under /dev/disk/by-id. ", exitUsage},
		{"a second one that may be several", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + ",/dev/disk/by-id/nvme-EXAMPLE_*"}, "ump: --disks: \"/dev/disk/by-id/nvme-EXAMPLE_*\" has a blank or a pattern in it: write the paths of both disks of a mirror in full, with nothing but a comma between them\n", exitUsage},
		{"a blank after the comma", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + ", " + secondByID}, "ump: --disks: \" " + secondByID + "\" has a blank or a pattern in it: write the paths of both disks of a mirror in full, ", exitUsage},
		{"a mirror, and an installer without it", func(e *testEnv, _ string) { e.storage(noMirror) }, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + "," + secondByID},
			"/install/capabilities.json lacks talos-mirror). web-01 was not touched\n", exitUsage},
		{"a mirror, and a Talos that is too old for it", nil, []string{"--profile", "talos-1.14", "--machine-config", "FILE", "--disks", nvmeByID + "," + secondByID},
			"/os/talos-1.14/amd64/manifest.json has 1.14.0, which does not start from a mirror that has lost a disk: 1.14.5 is the first that does. web-01 was not touched\n", exitUsage},
		{"a mirror, and an array of the file's own", func(_ *testEnv, file string) { addArray(file, "data") }, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", nvmeByID + "," + secondByID},
			"ump: the machine configuration has a RAIDArrayConfig that is not the one of this mirror: take it out, and add it after the first start. web-01 was not touched\n", exitUsage},
		{"a disk by the kernel's name", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", "/dev/sda"}, "ump: --disks /dev/sda: name the disk by its path under /dev/disk/by-id. The kernel gives names such as /dev/sda anew at every start", exitUsage},
		{"a disk that is no path", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--disks", "nvme-EXAMPLE_1", "--erase-all"}, "ump: --disks nvme-EXAMPLE_1: name the disk by its path under /dev/disk/by-id. ", exitUsage},
		{"keep data", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--keep-data"}, "Talos keeps data by leaving the other disks alone: leave --keep-data out\n", exitUsage},
		{"unattended", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--unattended"}, unattended, exitUsage},
		{"a playbook", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--playbook", "00-base"}, "--hosts and --playbook narrow the provisioning, and Talos has none: ump provision needs SSH\n", exitUsage},
		{"hosts", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--hosts", "web"}, "--hosts and --playbook narrow the provisioning, and Talos has none: ump provision needs SSH\n", exitUsage},
		{"another host name", nil, []string{"--profile", "talos-1.15", "--machine-config", "NAMED", "--hostname", "web-02"}, "", exitUsage},
		{"another system, the file", nil, []string{"--machine-config", "FILE"}, "--machine-config is for Talos alone, and this installs ubuntu-26.04\n", exitUsage},
		{"another system, the network", nil, []string{"--network-from-config"}, "--network-from-config is for Talos alone, and this installs ubuntu-26.04\n", exitUsage},
		{"another system, all disks", nil, []string{"--erase-all"}, "--erase-all is for Talos alone, and this installs ubuntu-26.04\n", exitUsage},
		{"a storage without Talos", func(e *testEnv, _ string) {
			e.write(testConfig + "storage: " + talosStorage(t, "/install/capabilities.json").URL + "\n")
		},
			[]string{"--profile", "talos-1.15", "--machine-config", "FILE"}, ". web-01 was not touched\n", exitUsage},
		{"a storage without this version", func(e *testEnv, _ string) {
			e.write(testConfig + "storage: " + talosStorage(t, "/os/talos-1.15/amd64/manifest.json", "/os/talos-1.15/arm64/manifest.json").URL + "\n")
		}, []string{"--profile", "talos-1.15", "--machine-config", "FILE"}, ". web-01 was not touched\n", exitUsage},
		{"a storage that is silent", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--storage", "https://192.0.2.99/dl"}, ". web-01 was not touched\n", exitGeneric},
		{"plain http", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--storage", "http://192.0.2.99/dl"},
			"the storage http://192.0.2.99/dl is plain http: whoever is on the way could read the machine configuration, with the keys of the cluster. web-01 was not touched\n", exitUsage},
		{"plain http of the rescue image", func(e *testEnv, _ string) {
			e.write(e.read() + "staging: {image: http://192.0.2.99/rescue}\n")
		}, []string{"--profile", "talos-1.15", "--machine-config", "FILE"},
			"the storage http://192.0.2.99/rescue is plain http: whoever is on the way could read the machine configuration, with the keys of the cluster. web-01 was not touched\n", exitUsage},
		// what the profile has no place for
		{"a time zone", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--timezone", "Europe/Berlin"}, "timezone: Talos has none", exitGeneric},
		{"IPv6", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--ipv6"}, "kernel.ipv6: Talos's kernel arguments are part of its image", exitGeneric},
		{"mitigations", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--mitigations"}, "kernel.mitigations: Talos's kernel arguments are part of its image", exitGeneric},
		{"a firewall", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--firewall", "web"}, "firewall: Talos's firewall is in its machine configuration (NetworkDefaultActionConfig, NetworkRuleConfig)", exitGeneric},
		{"a user", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--user", "ump"}, "users: Talos has no users and no SSH; its API takes certificates of the machine configuration (talosctl)", exitGeneric},
		{"userdata", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--userdata", "ubuntu"}, "userdata: Talos runs no scripts; what it should do is in the machine configuration (--machine-config)", exitGeneric},
		{"a layout that partitions", nil, []string{"--profile", "talos-1.15", "--machine-config", "FILE", "--layout", "lvm-linear"}, "layout lvm-linear is for systems that ump partitions: Talos partitions its disk itself; its layout is one image part (docs/talos.md)", exitGeneric},
		{"by the system alone", nil, []string{"--os", "talos-1.15", "--machine-config", "FILE"}, "users: Talos has no users and no SSH", exitGeneric},
		{"another system with its layout", func(*testEnv, string) { addLayout(t, nodeDisk) }, []string{"--layout", "node-disk"}, "layout node-disk is Talos's own disk image, which only Talos takes; ump partitions the disks for ubuntu-26.04 by a layout that says how", exitGeneric},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			named := e.talos.named(t, "node-1")
			if c.setup != nil {
				c.setup(e, file)
			}
			args := []string{"server", "reinstall", "web-01", "--account", "one"}
			if c.name != "standard input, and a question" {
				args = append(args, "--yes")
			}
			for _, a := range c.args {
				args = append(args, strings.NewReplacer("FILE", file, "NAMED", named).Replace(a))
			}
			_, errOut, code := e.check("", false, "", args...)
			if c.want == "" {
				c.want = "web-02"
			}
			if code != c.code && !(c.code == exitGeneric && code == exitUsage) || !strings.Contains(errOut, c.want) {
				t.Errorf("code %d, want %d and %q\n%s", code, c.code, c.want, errOut)
			}
			if len(e.remoteCalls) != 0 || len(fakePower.actions) != 0 || len(e.installedServers()) != 0 {
				t.Errorf("remote calls %v, provider actions %v, state\n%s", e.remoteCalls, fakePower.actions, e.readState())
			}
		})
	}
}

// TestTalosWayIn: each way into the UMP rescue system, the connections it
// makes, and that nothing of the machine configuration goes to a system that
// does not prove that it is the server's.
func TestTalosWayIn(t *testing.T) {
	const (
		rescue    = "new look, pinned probe, pinned entry, new version"
		direct    = "checked probe, checked probe, checked entry, new version"
		erased    = ", pinned upload, pinned installer, pinned start, pinned clean, pinned record, pinned reboot"
		installed = ", pinned disks" + erased
		notThere  = "nothing proves that the rescue system at 203.0.113.10 is that of web-01, and the machine configuration, with the keys of the cluster, did not go there\n"
		before    = "ump: web-01 is in a UMP rescue system that this run did not load, and nothing proves that it is web-01: restart it into its own system first\n"
		unknown   = "ump: the host key of web-01 at 203.0.113.10 is not known on this computer, and the machine configuration, with the keys of the cluster, would go where it leads: log in once (ump ssh web-01), compare the key, run this again\n"
		stockOnly = ": the only way in is the provider's own installation, which erases every disk: --erase-all allows it. Nothing was changed\n"
	)
	stock := func(t *testing.T) {
		fakeStock = true
		t.Cleanup(func() { fakeStock, fakeStockKeys, fakeKeyless = false, "", false })
	}
	for _, c := range []struct {
		name    string
		setup   func(t *testing.T, e *testEnv)
		more    []string
		code    int
		calls   string // empty: not looked at
		via     string // what the provider was asked first, as it starts
		says    string
		nothing bool // the server is as it was
	}{
		{name: "the provider's rescue system", calls: rescue + installed, via: "rescue"},
		{name: "one where the running system lets ump in", setup: func(_ *testing.T, e *testEnv) { e.directRoot = true }, via: "rescue"},
		{name: "no word", setup: func(_ *testing.T, e *testEnv) { e.hk.noWord = true }, code: exitUnreachable, calls: rescue, via: "rescue", says: notThere},
		{name: "a provider that reports host keys, and none this time", setup: func(*testing.T, *testEnv) { fakeReportsKeys = true }, code: exitUnreachable, via: "rescue",
			says: "ump: provider type fake reported no host key for its rescue system this time: " + strings.TrimSuffix(notThere, "\n") + ". Run this again; ump server unrescue web-01 --reboot starts the old system again\n"},
		{name: "another system after the word", setup: func(_ *testing.T, e *testEnv) {
			e.remoteGate = func(_ string, argv []string) {
				if connection(argv) == "pinned upload" {
					e.hk.shows = "another"
				}
			}
		}, code: exitUnreachable, calls: rescue + ", pinned disks, pinned upload", via: "rescue", says: "ump: the system on 203.0.113.10 is not the rescue system this run pinned (it shows another host key): nothing was sent to it. "},

		{name: "direct", setup: func(_ *testing.T, e *testEnv) { e.directRoot = true }, more: []string{"--via", "direct"}, calls: direct + installed},
		{name: "direct, no word", setup: func(_ *testing.T, e *testEnv) { e.directRoot, e.hk.noWord = true, true }, more: []string{"--via", "direct"}, code: exitUnreachable, calls: direct, says: notThere},
		{name: "direct, an unknown host key", setup: func(_ *testing.T, e *testEnv) { e.directRoot, e.hk.unknown = true, true }, more: []string{"--via", "direct"},
			code: exitUnreachable, calls: "checked probe, checked probe, new version", says: unknown, nothing: true},
		{name: "direct, no login", more: []string{"--via", "direct"}, code: exitUnreachable, calls: "checked probe, checked probe", nothing: true},

		// a UMP rescue system that ran before
		{name: "an earlier one, direct", setup: func(_ *testing.T, e *testEnv) { e.inImage = true }, more: []string{"--via", "direct"}, code: exitUnreachable, calls: "checked probe", says: before, nothing: true},
		{name: "an earlier one, direct, its key unknown", setup: func(_ *testing.T, e *testEnv) { e.inImage, e.hk.unknown = true, true }, more: []string{"--via", "direct"},
			code: exitUnreachable, calls: "checked probe, checked probe, new version", says: before, nothing: true},
		{name: "an earlier one, no rescue system", setup: func(_ *testing.T, e *testEnv) { e.account("norescue"); e.inImage = true }, code: exitUnreachable, says: before, nothing: true},
		{name: "an earlier one", setup: func(_ *testing.T, e *testEnv) {
			e.inImage = true
			looks := 0
			e.talos.before = func(what string) {
				if what == "look" {
					if looks++; looks == 3 {
						e.inImage = false // the reset ends it
					}
				}
			}
		}, calls: "new look, pinned probe, new look, pinned probe, new look, pinned probe, new look, pinned probe, pinned entry, new version" + installed, via: "rescue",
			says: "A UMP rescue system that this run did not load answers on 203.0.113.10 still: waiting until the reset ended it (up to "},
		{name: "an earlier one that stays", setup: func(_ *testing.T, e *testEnv) { e.inImage = true }, code: exitUnreachable, via: "rescue",
			says: "after the reset a UMP rescue system that this run did not load still answers at 203.0.113.10, and nothing proves that it is web-01: restart web-01 into its own system and run this again"},

		// the provider's own installation, which erases every disk
		{name: "only the provider's installation", setup: func(t *testing.T, e *testEnv) { stock(t); e.account("norescue"); e.stockRoot = true }, code: exitUnreachable, calls: "checked probe, checked probe",
			says: "no root access to 203.0.113.10 over SSH, and provider type norescue has no rescue system" + stockOnly, nothing: true},
		{name: "the same, all disks", setup: func(t *testing.T, e *testEnv) { stock(t); e.account("norescue"); e.stockRoot = true }, more: []string{"--erase-all"},
			calls: "checked probe, checked probe, unchecked probe, unchecked probe, unchecked entry, new version" + erased, via: "stock:ump",
			says: "way in: the running system over SSH, whose host key this computer has to know, else the provider's own installation\nhost key: nothing reports the one of the provider's own installation, so the first one is believed; the machine configuration, with the keys of the cluster, goes there\n"},
		{name: "the same, no word", setup: func(t *testing.T, e *testEnv) { stock(t); e.account("norescue"); e.stockRoot, e.hk.noWord = true, true }, more: []string{"--erase-all"},
			code: exitUnreachable, via: "stock:ump", says: notThere},
		{name: "the same, a dry run", setup: func(t *testing.T, e *testEnv) { stock(t); e.account("norescue"); e.stockRoot = true }, more: []string{"--erase-all", "--dry-run"}, code: exitUnreachable, nothing: true},
		{name: "the same, an unknown host key", setup: func(t *testing.T, e *testEnv) {
			stock(t)
			e.account("norescue")
			e.directRoot, e.hk.unknown = true, true
		}, more: []string{"--erase-all"}, code: exitUnreachable, says: unknown, nothing: true},
		{name: "the running system before it", setup: func(t *testing.T, e *testEnv) { stock(t); e.account("norescue"); e.directRoot = true }, more: []string{"--erase-all"}, calls: direct + erased},
		{name: "a rescue system without a key", setup: func(t *testing.T, e *testEnv) { stock(t); fakeKeyless, e.stockRoot = true, true }, code: exitUnreachable,
			says: "no root access to 203.0.113.10 over SSH, and the provider's rescue system of web-01 takes no SSH key" + stockOnly, nothing: true},
		{name: "the same, --via provider", setup: func(t *testing.T, e *testEnv) { stock(t); fakeKeyless, e.stockRoot = true, true }, more: []string{"--via", "provider"}, code: exitUnreachable,
			says: "--via provider leaves the running system of 203.0.113.10 aside, and the provider's rescue system of web-01 takes no SSH key" + stockOnly, nothing: true},
		{name: "the same, --via provider, all disks", setup: func(t *testing.T, e *testEnv) { stock(t); fakeKeyless, e.stockRoot = true, true }, more: []string{"--via", "provider", "--erase-all"}, via: "stock:ump",
			says: "\nway in: the provider's own installation\n"},
		{name: "FreeBSD", setup: func(t *testing.T, e *testEnv) { stock(t); e.account("norescue"); e.fb.runs = true }, code: exitUnreachable,
			says: "the running system of web-01 is FreeBSD, from where no kexec leads into the UMP rescue system, and provider type norescue has no rescue system" + stockOnly, nothing: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			t.Setenv("UMP_WAIT", "1m")
			if c.setup != nil {
				c.setup(t, e)
			}
			_, errOut, code := e.check("", false, file, reinstallTalos(file, append(c.more, "--yes")...)...)
			if code != c.code || !strings.Contains(errOut, c.says) || c.calls != "" && e.connections() != c.calls {
				t.Errorf("code %d, want %d, %q and the connections\n%s\nnot\n%s\n%s", code, c.code, c.says, c.calls, e.connections(), errOut)
			}
			for _, argv := range e.remoteCalls {
				// a connection that an ssh configuration shares checks no
				// host key: none stands in for a check, and none is made
				if strings.HasPrefix(connection(argv), "checked ") && !hasOptions(argv, "ControlPath=none") || !hasOptions(argv, "ControlMaster=no") {
					t.Errorf("may be shared: %q", argv)
				}
			}
			if first := strings.Join(fakePower.actions, ","); !strings.HasPrefix(first, c.via) || c.via == "" && first != "" {
				t.Errorf("the provider was asked %q, want %q first", first, c.via)
			}
			uploads, answers := strings.Count(e.connections(), "upload"), len(e.talos.files)
			switch {
			case code == 0:
				e.recorded(c.name)
			case answers != 0 || uploads != strings.Count(c.calls, "upload") || len(e.installs) != 0 || len(e.installedServers()) != 0:
				t.Errorf("%d uploads, %d files, installers %v, state\n%s", uploads, answers, e.installs, e.readState())
			}
			if c.nothing && (len(fakePower.actions) != 0 || strings.Contains(e.connections(), "entry")) {
				t.Errorf("the server was changed: provider %v, connections %s", fakePower.actions, e.connections())
			}
		})
	}
}

// TestTalosChoice: with a terminal and no --yes, a server with several disks
// and nothing that names one is asked about in the rescue system. Without an
// answer, and wherever the disk is clear, nothing is asked.
func TestTalosChoice(t *testing.T) {
	const asked = "Which disk is Talos installed on? It is erased, and the others stay as they are.\n"
	volume := customers("sdb", "12345670")
	two := func(e *testEnv) { e.disks.answer = aside(true, volume) }
	// looks answers each look with the next of the servers, the last one with
	// all that follow
	looks := func(e *testEnv, servers ...func(string) (string, string, int)) {
		e.directRoot = true
		e.disks.answer = func(marker string) (string, string, int) {
			return servers[min(len(e.disks.lines), len(servers))-1](marker)
		}
	}
	one, fails := aside(true), func(string) (string, string, int) { return "", "bash: not found\n", 127 }
	// early is a look at a system that has just started
	early := func(server func(string) (string, string, int)) func(string) (string, string, int) {
		return func(marker string) (string, string, int) {
			stdout, stderr, code := server(marker)
			return strings.Replace(stdout, "\nuptime\t100\n", "\nuptime\t30\n", 1), stderr, code
		}
	}
	const (
		gone = "The running system had 2 disks, and the rescue system shows 1; not there: /dev/sdb 536.87 GB volume Volume, serial number 12345670: holds ext4 \"customers\", 412 GB used.\n" + asked + "  1) /dev/nvme0n1  "
		only = "\nTalos goes on the one disk of web-01: /dev/nvme0n1 512.11 GB NVMe unknown model, serial number S4GENA0M100001: holds Debian 12, 3.1 GB used\nInstalling talos-1.15 "
		late = "\nThe rescue system of web-01 has just started, and may find more disks: ump looks again in "
		back = "Nothing was written to the disks of web-01, which stays in the UMP rescue system (ump ssh web-01 --staging); ump server unrescue web-01 --reboot starts the old system again"
	)
	defer func(d time.Duration) { disksRest = d }(disksRest)
	disksRest = 30*time.Second + 10*time.Millisecond
	for _, c := range []struct {
		name  string
		setup func(e *testEnv)
		stdin string
		more  []string
		disks []string
		asked bool
		code  int
		says  string
	}{
		{"by its number", two, "y\n2\n", nil, []string{"/dev/sdb"}, true, 0,
			asked + "  1) /dev/nvme0n1  512.11 GB NVMe   unknown model, serial number S4GENA0M100001: holds Debian 12, 3.1 GB used\n  2) /dev/sdb      536.87 GB volume Volume, serial number 12345670: holds ext4 \"customers\", 412 GB used\n  q) quit\nChoice: "},
		{"by its name, not at once", two, "y\n\n3\n/dev/nvme0n1\n", nil, []string{"/dev/nvme0n1"}, true, 0, "Choice: Please enter a number between 1 and 2, or q to quit.\nChoice: Please enter a number between 1 and 2, or q to quit.\nChoice: "},
		{"one that quits", two, "y\nq\n", nil, nil, true, exitAborted, back + ".\n"},
		{"a dry run", two, "y\n2\n", []string{"--dry-run"}, []string{"/dev/sdb"}, true, 0, asked},
		{"a dry run, --yes", two, "", []string{"--dry-run", "--yes"}, nil, false, 0, "==> dry run: stopping here, no disk was touched\n"},
		{"--yes", two, "", []string{"--yes"}, nil, false, 0, ""},
		{"--disks", two, "y\n", []string{"--disks", volumeByID}, []string{volumeByID}, false, 0, ""},
		{"--disks with a pattern, for one disk", two, "y\n", []string{"--disks", "/dev/disk/by-id/nvme-EXAMPLE_*"}, []string{"/dev/disk/by-id/nvme-EXAMPLE_*"}, false, 0, " Its disk /dev/disk/by-id/nvme-EXAMPLE_* is erased; the other disks stay as they are. "},
		{"--erase-all", two, "y\n", []string{"--erase-all"}, nil, false, 0, ""},
		{"a layout that names one", func(e *testEnv) { two(e); addLayout(t, nodeDisk) }, "y\n", []string{"--layout", "node-disk"}, nil, false, 0, ""},
		{"one disk", func(e *testEnv) { e.disks.answer = one }, "y\n", nil, nil, false, 0, only},
		{"one disk, --yes", func(e *testEnv) { e.disks.answer = one }, "", []string{"--yes"}, nil, false, 0, only},
		// one that the running system had is not there
		{"one of two", func(e *testEnv) { looks(e, aside(true, volume), one) }, "y\n1\n", nil, []string{"/dev/nvme0n1"}, true, 0, gone},
		{"one of two, and one that quits", func(e *testEnv) { looks(e, aside(true, volume), one) }, "y\nq\n", nil, nil, true, exitAborted, back + ".\n"},
		{"one of two, a dry run", func(e *testEnv) { looks(e, aside(true, volume), one) }, "y\n1\n", []string{"--dry-run"}, []string{"/dev/nvme0n1"}, true, 0, gone},
		{"two, and one is late", func(e *testEnv) { looks(e, aside(true, volume), early(one), aside(true, volume)) }, "y\n2\n", nil, []string{"/dev/sdb"}, true, 0, late},
		{"one is late, and nobody saw it before", func(e *testEnv) { looks(e, fails, early(one), aside(true, volume)) }, "y\n2\n", nil, []string{"/dev/sdb"}, true, 0, late},
		{"one disk soon after the start", func(e *testEnv) { looks(e, early(one)) }, "", []string{"--yes"}, nil, false, 0, late},
		{"two, and no look in the rescue system", func(e *testEnv) { looks(e, aside(true, volume), fails) }, "y\n", nil, nil, false, exitGeneric,
			"web-01 has several disks, and which one Talos goes on cannot be asked: --disks names it. " + back + "\n"},
		{"one disk, a USB stick and one that takes no writes", func(e *testEnv) {
			e.disks.answer = aside(true, "dev sdb size=1048576000 usb=1\nsig sdb status=2\n", "dev sdc size=1048576000 ro=1\nsig sdc status=2\n")
		}, "y\n", nil, nil, false, 0, ""},
		{"disks that cannot be looked at", func(e *testEnv) {
			e.disks.answer = fails
		}, "y\n", nil, nil, false, 0, "What is on the disks of web-01 is not known: "},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			c.setup(e)
			_, errOut, code := e.check(c.stdin, true, file, reinstallTalos(file, c.more...)...)
			if code != c.code || !strings.Contains(errOut, c.says) || strings.Contains(errOut, asked) != c.asked {
				t.Errorf("code %d, want %d and %q\n%s", code, c.code, c.says, errOut)
			}
			if s, _ := e.sent(); len(s.Disks)+len(c.disks) > 0 && !slices.Equal(s.Disks, c.disks) {
				t.Errorf("the installer got the disks %v, want %v", s.Disks, c.disks)
			}
			if c.code != 0 && (len(e.talos.files) != 0 || len(e.installs) != 0 || strings.Contains(e.connections(), "upload")) {
				t.Errorf("connections: %s", e.connections())
			}
		})
	}
}

// TestTalosAnswers: what answers after the reboot, what ump says of it, and
// what the state has then.
func TestTalosAnswers(t *testing.T) {
	const (
		old      = "servers:\n  fake/1:\n    installed: {os: debian-13, profile: debian-13, layout: lvm-linear, hostname: old-01, admin: ump, at: 2026-10-01T09:00:00Z}\n"
		recorded = "web-01 is recorded with talos-1.15, which is on its disk.\n"
		silent   = "ump: Talos does not answer on port 50000 of 203.0.113.10 within "
		waits    = "web-01 is installed and not confirmed: a worker answers once it reaches its control plane at https://192.0.2.10:6443"
	)
	for _, c := range []struct {
		name, machine string
		answer        installtest.TalosAnswer
		after         string // of the system that answers over SSH
		stop          bool
		code          int
		says          string
		keeps         bool // the state stays as it is
	}{
		{name: "a worker, confirmed", machine: "worker", says: "web-01 runs Talos 1.15.0: its certificate is the cluster's.\n"},
		{name: "a silent control plane", machine: "controlplane", answer: installtest.TalosSilent, code: exitUnreachable, says: silent},
		{name: "a silent worker", machine: "worker", answer: installtest.TalosSilent, says: "\n" + waits + ".\n"},
		{name: "a worker that hangs", machine: "worker", answer: installtest.TalosHangs, says: "\n" + waits + ".\n"},
		{name: "a control plane that hangs", machine: "controlplane", answer: installtest.TalosHangs, code: exitUnreachable, says: silent},
		{name: "no TLS", machine: "controlplane", answer: installtest.TalosNoTLS, code: exitUnreachable, says: "; something answers there that is no Talos with a certificate"},
		{name: "a Talos without a configuration", machine: "controlplane", answer: installtest.TalosOpen, code: exitGeneric, says: "ump: web-01 runs Talos without a configuration and can be taken over by anyone who reaches port 50000: switch it off or install it again\n"},
		{name: "a worker without a configuration", machine: "worker", answer: installtest.TalosOpen, code: exitGeneric, says: "ump: web-01 runs Talos without a configuration"},
		{name: "another cluster", machine: "worker", answer: installtest.TalosOtherCluster, code: exitGeneric, says: "ump: another cluster's Talos answers at 203.0.113.10\n"},
		{name: "an old system", machine: "controlplane", answer: installtest.TalosSilent, after: "/dev/sdb1", code: exitUnreachable, keeps: true,
			says: "ump: the new system is installed, but web-01 runs another one: SSH answers on port 22, and Talos has none; an old system on a disk that stays may start first. Choose Talos's disk in the firmware's boot order (the server's console); the state was left as it is\n"},
		{name: "an old system on a worker", machine: "worker", answer: installtest.TalosSilent, after: "/dev/sdb1", code: exitUnreachable, keeps: true, says: "web-01 runs another one"},
		{name: "the rescue system still", machine: "controlplane", answer: installtest.TalosSilent, after: "memory", code: exitUnreachable, says: "ump: web-01 is installed, but a rescue system still answers at 203.0.113.10 after "},
		{name: "Ctrl-C", machine: "worker", answer: installtest.TalosSilent, stop: true, code: exitAborted},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, c.machine)
			e.writeState(old)
			e.talos.answer, e.talos.after = c.answer, c.after
			if c.answer != "" && c.answer != installtest.TalosOpen && !c.stop {
				t.Setenv("UMP_WAIT", "150ms")
			}
			if c.stop {
				e.talos.asked = e.interruptNow
			}
			began := time.Now()
			out, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes", "-o", "json")...)
			if code != c.code || !strings.Contains(errOut, c.says) || time.Since(began) > 30*time.Second {
				t.Errorf("code %d after %s, want %d and %q\n%s", code, time.Since(began), c.code, c.says, errOut)
			}
			if strings.HasSuffix(errOut, recorded) != (c.code != 0 && !c.keeps) && !strings.Contains(errOut, recorded+"ump: ") {
				t.Errorf("recorded or not:\n%s", errOut)
			}
			if c.keeps {
				if old := e.installedServers()["fake/1"]; old["os"] != "debian-13" || old["admin"] != "ump" {
					t.Errorf("the state was changed:\n%s", e.readState())
				}
				return
			}
			e.recorded(c.name)
			var result installResult
			if c.code != 0 {
				if out != "" {
					t.Errorf("a result: %s", out)
				}
			} else if err := json.Unmarshal([]byte(out), &result); err != nil || (result.Unconfirmed == waits) != (c.answer != "") || (result.System == nil) != (c.answer != "") {
				t.Errorf("result: %v\n%s", err, out)
			}
			noLocks(t, c.name)
		})
	}

	// the reboot itself fails: installed and recorded all the same
	e, file := newTalosEnv(t, "controlplane")
	defer func() { fakePower.rebootErr = nil }()
	e.onRemote = func(argv []string, stdin string) (string, string, int, bool) {
		if connection(argv) == "pinned reboot" {
			fakePower.rebootErr = errors.New("the reset button is stuck")
			return "", "Failed to reboot\n", 1, true
		}
		return e.talos.remote(argv, stdin)
	}
	_, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes")...)
	if code != exitGeneric || !strings.HasSuffix(errOut, recorded+"ump: account one: web-01 is installed, but the reboot failed: the reset button is stuck\n") || e.talos.dialed != 0 {
		t.Errorf("a reboot that fails: code %d, asked %d times\n%s", code, e.talos.dialed, errOut)
	}
	e.recorded("a reboot that fails")
}

// TestTalosLeavesNothing: whatever ends the installer, and at whichever
// moment, the machine configuration is removed from the memory of the rescue
// system (check looks for it), and nothing is recorded of a Talos that is not
// there.
func TestTalosLeavesNothing(t *testing.T) {
	const (
		up    = "pinned upload, "
		fetch = up + "pinned installer, "
		start = fetch + "pinned start, "
		back  = "othing was written to the disks of web-01, which stays in the UMP rescue system (ump ssh web-01 --staging); ump server unrescue web-01 --reboot starts the old system again"
		stops = "Interrupted: removing the machine configuration from the memory of the rescue system of web-01 (up to 30s) ...\n"
	)
	for _, c := range []struct {
		name  string
		setup func(e *testEnv, f *fakeTalos)
		code  int
		calls string // from the upload on
		says  string
	}{
		{"the installer refuses", func(_ *testEnv, f *fakeTalos) {
			f.exit, f.said = 2, "install.sh: 2 disks could be the system disk; --disks names one\ninstall.sh: nothing was written to the disks\n"
		}, exitGeneric, start + "pinned clean", "ump: the installer stopped before anything was written to the disks of web-01 (exit status 2, see above); the server stays in the UMP rescue system (ump ssh web-01 --staging). ump server unrescue web-01 --reboot starts the old system again\n"},
		{"the installer fails", func(_ *testEnv, f *fakeTalos) {
			f.exit, f.said = 1, "==> writing begins\ninstall.sh: writing the image failed\n"
		}, exitGeneric, start + "pinned clean", "ump: the installation on web-01 failed (exit status 1, see above); the server stays in the UMP rescue system "},
		{"the connection ends", func(_ *testEnv, f *fakeTalos) { f.exit, f.said = 255, "==> writing begins\nConnection reset by peer\n" }, exitUnreachable, start + "pinned clean", "ump: the connection to 203.0.113.10 ended during the installation; "},
		{"no installer", func(_ *testEnv, f *fakeTalos) { f.fetchExit = 22 }, exitGeneric, fetch + "pinned clean", "; the server must reach the storage. N" + back + "\n"},
		{"the connection ends before the installer is there", func(_ *testEnv, f *fakeTalos) { f.fetchExit = 255 }, exitUnreachable, fetch + "pinned clean", "ump: the connection to 203.0.113.10 ended before the installer was started. N" + back + "\n"},
		{"no room", func(_ *testEnv, f *fakeTalos) { f.uploadExit = 1 }, exitGeneric, up + "pinned clean", "the machine configuration could not be put into the memory of the rescue system of web-01 (exit status 1, see above). N" + back + "\n"},
		{"the connection ends with the upload", func(_ *testEnv, f *fakeTalos) { f.uploadExit = 255 }, exitUnreachable, up + "pinned clean", "N" + back + "\n"},
		{"Ctrl-C with the upload", func(e *testEnv, f *fakeTalos) { f.uploadExit, f.before = 255, e.interruptOn("upload") }, exitAborted, up + "pinned clean", stops + "N" + back + ".\nump: interrupted\n"},
		{"Ctrl-C with the installer's arrival", func(e *testEnv, f *fakeTalos) { f.before = e.interruptOn("installer") }, exitAborted, fetch + "pinned clean", stops + "N" + back + ".\nump: interrupted\n"},
		{"Ctrl-C before it writes", func(e *testEnv, f *fakeTalos) { f.exit, f.before = 255, e.interruptOn("start") }, exitAborted, start + "pinned clean", stops + "As far as the installer came to say, n" + back + ".\nump: interrupted\n"},
		{"Ctrl-C while it writes", func(e *testEnv, f *fakeTalos) {
			f.exit, f.said, f.before = 255, "==> writing begins\n", e.interruptOn("start")
		}, exitAborted, start + "pinned clean", stops + "ump: interrupted\n"},
		// (at a terminal ssh gets it as well, and may be gone first)
		{"Ctrl-C that ends ssh before ump hears of it", func(e *testEnv, f *fakeTalos) {
			f.exit, f.said, f.before = 255, "==> writing begins\n", e.interruptSoon("start")
		}, exitAborted, start + "pinned clean", stops + "ump: interrupted\n"},
		{"Ctrl-C that ends ssh before it is connected", func(e *testEnv, f *fakeTalos) { f.uploadExit, f.before = -1, e.interruptSoon("upload") }, exitAborted, up + "pinned clean", stops + "N" + back + ".\n"},
		{"Ctrl-C while it is removed", func(e *testEnv, f *fakeTalos) { f.exit, f.said, f.before = 2, "", e.interruptOn("clean") }, exitGeneric, start + "pinned clean", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, file := newTalosEnv(t, "controlplane")
			c.setup(e, e.talos)
			_, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes")...)
			_, calls, _ := strings.Cut(e.connections(), "new version, pinned disks, ")
			if code != c.code || calls != c.calls || !strings.Contains(errOut, c.says) || strings.Contains(errOut, "Warning: ") {
				t.Errorf("code %d, want %d, %q and the connections %s, not %s\n%s", code, c.code, c.says, c.calls, calls, errOut)
			}
			if len(e.installedServers()) != 0 || e.reboots != 0 {
				t.Errorf("%d reboots, state\n%s", e.reboots, e.readState())
			}
			clean := e.remoteCalls[len(e.remoteCalls)-1]
			lost := c.calls == up+"pinned clean" && c.name != "no room"
			if later := strings.HasPrefix(clean[len(clean)-1], "sleep 1; "); later != lost {
				t.Errorf("the removal waits: %v", later)
			}
			noLocks(t, c.name)
		})
	}

	// one that cannot be removed: said, and tried twice, and what became of
	// the installation stays as it is
	e, file := newTalosEnv(t, "controlplane")
	e.talos.cleanExit = 1
	_, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes")...)
	if code != 0 || !strings.HasSuffix(e.connections(), ", pinned start, pinned clean, pinned clean, pinned record, pinned reboot") {
		t.Errorf("one that stays: code %d, connections %s\n%s", code, e.connections(), errOut)
	}
	lacks(t, "stderr", errOut, "Warning: the machine configuration may still be in the memory of the rescue system of web-01: restart it.\n")
	e.recorded("one that stays")
}

// TestTalosHoldsSignals: a second Ctrl-C or the like, and an output that nobody
// takes any more, do not end ump before the machine configuration is removed
// from the rescue system. Each is tried in a test binary of its own, for a
// signal that is not held ends all of it.
func TestTalosHoldsSignals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process gets a signal of another")
	}
	signals := map[string]os.Signal{"interrupt": os.Interrupt, "terminated": syscall.SIGTERM, "hangup": syscall.SIGHUP, "broken pipe": nil}
	what := os.Getenv("UMP_TEST_SIGNAL")
	if what == "" {
		for what := range signals {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestTalosHoldsSignals$", "-test.v")
			cmd.Env, cmd.Stderr = append(os.Environ(), "UMP_TEST_SIGNAL="+what), w
			r.Close()
			out, err := cmd.Output()
			w.Close()
			if err != nil || !strings.Contains(string(out), "--- PASS: TestTalosHoldsSignals ") {
				t.Errorf("%s: %v\n%s", what, err, out)
			}
		}
		return
	}
	e, file := newTalosEnv(t, "controlplane")
	first, cleans := e.interruptOn("start"), 0
	e.talos.exit = 255
	e.talos.before = func(step string) {
		first(step)
		if step != "clean" {
			return
		}
		cleans++
		if signals[what] == nil {
			// (standard error is the broken pipe)
			if _, err := os.Stderr.WriteString("removing ...\n"); err == nil {
				t.Error("the pipe is not broken")
			}
			return
		}
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			err = self.Signal(signals[what])
		}
		if err != nil {
			t.Error(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes")...)
	if code != exitAborted || cleans != 1 {
		t.Errorf("code %d, removed %d times\n%s", code, cleans, errOut)
	}
}

// TestHangup: the end of the terminal ends a command as Ctrl-C does, which
// cleans up behind it first; one that was started with nohup goes on.
func TestHangup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process gets a signal of another")
	}
	newTalosEnv(t, "worker")
	// (what this process takes is not ignored in those it starts, also where
	// it was started with nohup itself)
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP)
	defer signal.Stop(hangup)
	for name, c := range map[string]struct {
		argv []string
		code int
		says string
	}{
		"a terminal": {nil, exitAborted, "ump: interrupted\n"},
		"nohup":      {[]string{"sh", "-c", `trap "" HUP; exec "$0" "$@"`}, exitUsage, "ump: the machine configuration "},
	} {
		argv := slices.Concat(c.argv, []string{os.Args[0]}, reinstallTalos("-", "--yes"))
		cmd := exec.Command(argv[0], argv[1:]...)
		var out bytes.Buffer
		cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), "UMP_TEST_MAIN=1"), &out, &out
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// (more than a pipe holds: ump reads it by the time this ends)
		_, err = stdin.Write(bytes.Repeat([]byte("#\n"), 64<<10))
		if err == nil {
			err = cmd.Process.Signal(syscall.SIGHUP)
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		wait := 50 * time.Millisecond
		if c.argv == nil {
			wait = 10 * time.Second // (it has ended by then)
		}
		end := time.AfterFunc(wait, func() { stdin.Close() })
		cmd.Wait()
		end.Stop()
		if code := cmd.ProcessState.ExitCode(); code != c.code || !strings.Contains(out.String(), c.says) {
			t.Errorf("%s: %s, want the exit status %d and %q\n%s", name, cmd.ProcessState, c.code, c.says, out.String())
		}
	}
}

// sshHangs is an ssh for TestHangupTwice: what goes to the host of the state
// runs here, slowly where it releases a lock, and a server never answers. It
// writes down its process.
const sshHangs = `#!/bin/sh
for command; do :; done
case "$*" in
*" state -- sh -c 'rm -rf "*) echo $$ >"$0.releases"; sleep 1 ;;
*" state -- "*) ;;
*) echo $$ >"$0.hangs"; exec sleep 60 ;;
esac
eval "$command"
`

// TestHangupTwice: the shell and the kernel both send a signal when a terminal
// ends. The second one ends neither ump, which releases its lock by then, nor
// the ssh that does it.
func TestHangupTwice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process gets a signal of another")
	}
	e := newTestEnv(t)
	e.write(testConfig)
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP) // (as in TestHangup)
	defer signal.Stop(hangup)
	dir := t.TempDir()
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte(sshHangs), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "--config", e.cfgPath, "server", "rescue", "web-01", "--account", "one", "--via", "direct", "--yes")
	var out bytes.Buffer
	cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), "UMP_TEST_MAIN=1", "UMP_STATE=ssh://state"+dir+"/state", "PATH="+dir+":"+os.Getenv("PATH")), &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stop := time.AfterFunc(30*time.Second, func() { cmd.Process.Kill() })
	defer stop.Stop()
	for _, where := range []string{"hangs", "releases"} {
		pid := 0
		for start := time.Now(); pid == 0 && time.Since(start) < 20*time.Second; time.Sleep(5 * time.Millisecond) {
			data, _ := os.ReadFile(ssh + "." + where)
			fmt.Sscan(string(data), &pid)
		}
		child, err := os.FindProcess(pid)
		if pid == 0 || err != nil {
			t.Errorf("no ssh that %s (%v)", where, err)
			break
		}
		cmd.Process.Signal(syscall.SIGHUP)
		child.Signal(syscall.SIGHUP)
	}
	cmd.Wait()
	locks, err := os.ReadDir(filepath.Join(dir, "state", ".locks"))
	if !cmd.ProcessState.Exited() || err != nil || len(locks) != 0 {
		t.Errorf("%s; locks %v (%v)\n%s", cmd.ProcessState, locks, err, out.String())
	}
}

// TestTalosMachineConfig: where the file comes from, who can read it, and the
// host name in it.
func TestTalosMachineConfig(t *testing.T) {
	e, file := newTalosEnv(t, "controlplane")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, errOut, code := e.check(string(data), false, "", reinstallTalos("-", "--yes")...)
	if _, config := e.sent(); code != 0 || !strings.Contains(config, installtest.PlantedToken) || strings.Contains(errOut, "Warning: others") {
		t.Errorf("standard input: code %d\n%s", code, errOut)
	}
	e.recorded("standard input")

	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	_, errOut, code = e.check("", false, file, reinstallTalos(file, "--yes", "--no-reboot")...)
	if want := "Warning: others on this computer can read " + file + " (mode 0644), and it has the secrets of the cluster in it: chmod 600 " + file + "\n"; code != 0 || !strings.Contains(errOut, want) {
		t.Errorf("a file that others can read: code %d, no %q\n%s", code, want, errOut)
	}

	// the name in the file is the server's, with --hostname the same too
	for _, more := range [][]string{nil, {"--hostname", "node-1"}} {
		e, _ = newTalosEnv(t, "controlplane")
		_, errOut, code = e.check("", false, "", reinstallTalos(e.talos.named(t, "node-1"), append(more, "--yes")...)...)
		if s := e.installedServers()["fake/1"]; code != 0 || s["hostname"] != "node-1" || !strings.Contains(errOut, "\nhost name: node-1, as the machine configuration has it\n") || !strings.Contains(errOut, " on web-01 as node-1 ...\n") {
			t.Errorf("a file that names a host, %v: code %d, %v\n%s", more, code, s, errOut)
		}
	}
}

// TestTalosDryRun: a dry run asks the installer about the machine
// configuration, removes it and records nothing. What it left is the UMP
// rescue system, which the installation after it goes around.
func TestTalosDryRun(t *testing.T) {
	e, file := newTalosEnv(t, "controlplane")
	_, errOut, code := e.check("", false, file, reinstallTalos(file, "--dry-run", "--yes")...)
	if want := "new look, pinned probe, pinned entry, new version, pinned disks, pinned upload, pinned installer, pinned start, pinned clean"; code != 0 || e.connections() != want || e.readState() != "" && len(e.installedServers()) != 0 {
		t.Errorf("dry run: code %d, connections %s\n%s", code, e.connections(), errOut)
	}
	if len(e.installs) != 1 || !strings.HasSuffix(e.installs[0], " --dry-run") {
		t.Errorf("dry run: %q", e.installs)
	}
	lacks(t, "stderr", errOut, "Installation plan for talos-1.15 ", "Dry run done; web-01 stays in the UMP rescue system (ump ssh web-01 --staging).\n")

	// (the reset ends it between two connections)
	e.inImage = true
	e.talos.before = func(what string) {
		if what == "look" {
			e.inImage = false
		}
	}
	_, errOut, code = e.check("", false, file, reinstallTalos(file, "--yes")...)
	if code != 0 || strings.Join(fakePower.actions, ",") != "rescue,reboot:hard,unrescue" {
		t.Errorf("after it: code %d, provider %v\n%s", code, fakePower.actions, errOut)
	}
	e.recorded("after a dry run")
}

// TestTalosElsewhere: the other commands on a server with Talos, by the
// state's record.
func TestTalosElsewhere(t *testing.T) {
	e, file := newTalosEnv(t, "controlplane")
	_, storage, _ := strings.Cut(e.read(), "\nstorage: ")
	e.write("accounts:\n  one:\n    type: fake\n    login: a\n    password: s3cret\nstorage: " + storage)
	// an Ubuntu before it, with a host file, and Talos in its place
	talos := e.talos
	e.talos, e.onRemote = nil, nil
	if _, errOut, code := e.run("", false, "server", "reinstall", "web-01", "--yes", "--no-provision", "--account", "one"); code != 0 || e.hostFile("web-01.yml") == "" {
		t.Fatalf("Ubuntu: code %d\n%s", code, errOut)
	}
	resetFakePower()
	e.talos, e.onRemote = talos, talos.remote
	if _, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes")...); code != 0 {
		t.Fatalf("Talos: code %d\n%s", code, errOut)
	}
	e.recorded("in the place of Ubuntu")

	const noSSH = "ump: web-01 runs Talos, which has no SSH: talosctl -e 203.0.113.10 -n 203.0.113.10 ... Where another system is on it by now: ump ssh web-01 --user root\n"
	for _, args := range [][]string{{"web-01"}, {"web-01", "--", "uptime"}} {
		e.sshCalls = nil
		if _, errOut, code := e.run("", false, append([]string{"ssh", "--account", "one"}, args...)...); code != exitGeneric || errOut != noSSH || len(e.sshCalls) != 0 {
			t.Errorf("ssh %v: code %d, %d connections\n%s", args, code, len(e.sshCalls), errOut)
		}
	}
	// its provider has put its own Linux in the place of Talos: the way that
	// a reinstall names for its host key is one that ump goes
	e.directRoot, e.hk.unknown, e.installed, e.booted, e.talos.before = true, true, false, false, nil
	if _, errOut, code := e.check("", false, file, reinstallTalos(file, "--yes", "--via", "direct")...); code != exitUnreachable || !strings.Contains(errOut, ": log in once (ump ssh web-01 --user root), compare the key, run this again\n") {
		t.Errorf("a Linux in its place: code %d\n%s", code, errOut)
	}
	e.sshCalls = nil
	if _, errOut, code := e.run("", true, "ssh", "web-01", "--user", "root", "--account", "one"); code != 0 || len(e.sshCalls) != 1 || sshOption(e.sshCalls[0], "StrictHostKeyChecking") != "" {
		t.Errorf("ssh --user root: code %d, %q\n%s", code, e.sshCalls, errOut)
	}
	e.directRoot, e.hk.unknown, e.installed, e.booted = false, false, true, true
	e.sshCalls = nil
	if _, errOut, code := e.run("", true, "ssh", "web-01", "--staging", "--account", "one"); code != 0 || len(e.sshCalls) != 1 {
		t.Errorf("ssh --staging: code %d, %d connections\n%s", code, len(e.sshCalls), errOut)
	}

	// no inventory has it
	if out, errOut, code := e.run("", false, "server", "list", "-o", "ansible", "--account", "one"); code != 0 || strings.Contains(out, "web-01") || errOut != "" {
		t.Errorf("the inventory: code %d, %q\n%s", code, errOut, out)
	}
	if out, errOut, code := e.run("", false, "server", "list", "--account", "one"); code != 0 || !strings.Contains(out, "web-01") {
		t.Errorf("the servers: code %d, %q\n%s", code, errOut, out)
	}
	e.ansibleCalls = nil
	if _, errOut, code := e.run("", false, "provision", "--hosts", "web-01", "--yes"); code != exitUsage || errOut != "ump: --hosts web-01 matches no host of the inventory: web-01 runs Talos, which has no SSH, and ump provision leaves it out; nothing ran\n" || e.provisioned() || e.hostFile("web-01.yml") == "" {
		t.Errorf("provision --hosts web-01: code %d\n%s", code, errOut)
	}
	hand := "plugin: ofzhur.ansible.host\ngroups: [common]\nvars:\n  ansible_host: 192.0.2.1\n"
	if err := os.WriteFile(filepath.Join(e.repo, "inventory", "hosts", "hand-01.yml"), []byte(hand), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errOut, code := e.run("", false, "provision", "--yes"); code != 0 || !strings.HasPrefix(errOut, "Removed inventory/hosts/web-01.yml: fake/1 runs Talos, which is in no inventory.\nProvisioning: ") || e.hostFile("web-01.yml") != "" || e.hostFile("hand-01.yml") != hand {
		t.Errorf("provision: code %d\n%s", code, errOut)
	}

	// Talos is left through the provider's rescue system: nobody lets ump in
	resetFakePower()
	e.remoteCalls, e.talos, e.onRemote = nil, nil, nil
	_, errOut, code := e.run("", false, "server", "reinstall", "web-01", "--profile", "debian-13", "--yes", "--no-provision", "--account", "one")
	if s := e.installedServers()["fake/1"]; code != 0 || s["os"] != "debian-13" || s["admin"] != "ump" || !strings.HasPrefix(powered(), "rescue,reboot:hard") || !strings.HasPrefix(e.connections(), "unchecked probe, unchecked probe, new look, ") || e.hostFile("web-01.yml") == "" {
		t.Errorf("Debian: code %d, provider %s, connections %s, state %v\n%s", code, powered(), e.connections(), s, errOut)
	}
}

// TestTalosMultiinstall: several servers with Talos, alone and beside others.
func TestTalosMultiinstall(t *testing.T) {
	multi := func(t *testing.T, machine string) (*testEnv, string) {
		e, file := newTalosEnv(t, machine)
		e.directRoot, e.machines = true, map[string]*fakeMachine{}
		return e, file
	}
	const both = "\"example\", https://192.0.2.10:6443, CA "
	args := func(more ...string) []string {
		return append([]string{"server", "multiinstall", "--account", "one"}, more...)
	}
	talos := func(file string, more ...string) []string {
		return args(append([]string{"web-01", "db-01", "--profile", "talos-1.15", "--machine-config", file, "--via", "direct"}, more...)...)
	}
	perServer := func(e *testEnv) (disks []string) {
		for i, argv := range e.remoteCalls {
			if connection(argv) == "pinned upload" {
				var s sentTalos
				if err := json.Unmarshal([]byte(e.remoteStdin[i]), &s); err != nil {
					t.Fatal(err)
				}
				disks = append(disks, sshAddr(argv)+":"+strings.Join(s.Disks, ","))
			}
		}
		slices.Sort(disks)
		return disks
	}

	t.Run("two control planes", func(t *testing.T) {
		e, file := multi(t, "controlplane")
		// (each has two disks: nobody is asked which)
		e.disks.answer = aside(true, customers("sdb", "12345670"))
		out, errOut, code := e.check("y\n", true, file, talos(file)...)
		if code != 0 || e.provisioned() || strings.Contains(errOut, "rovision") || strings.Contains(errOut, "Which disk") {
			t.Errorf("code %d\n%s", code, errOut)
		}
		lacks(t, "stderr", errOut,
			"\nweb-01: machine configuration: control plane of the cluster "+both,
			"\nweb-01: host name: web-01, added\nweb-01: way in: the running system over SSH, whose host key this computer has to know\nweb-01: Its one disk is erased. Where it has several, the installer stops in the rescue system and writes nothing: --disks names one, --erase-all erases them all.\n",
			"\ndb-01: machine configuration: control plane of the cluster "+both, "\ndb-01: host name: db-01, added\n",
			"\nInstall on these 2 servers? One disk of each is erased; the others stay as they are. [y/N]: ",
			"\n[web-01] web-01 runs Talos 1.15.0: its certificate is the cluster's.\n", "\n[db-01] db-01 runs Talos 1.15.0: its certificate is the cluster's.\n",
			"\n[db-01] The first control plane of a new cluster needs, once and on no other: talosctl --talosconfig talosconfig -e 203.0.113.11 -n 203.0.113.11 bootstrap (docs/talos.md).\n")
		expectRows(t, out, [][]string{{"SERVER", "HOSTNAME", "INSTALLED", "PROVISIONED", "REASON"}, {"web-01", "web-01", "yes", "-"}, {"db-01", "db-01", "yes", "-"}})
		if s := e.installedServers(); len(s) != 2 || s["fake/1"]["os"] != "talos-1.15" || s["fake/2"]["hostname"] != "db-01" {
			t.Errorf("state: %v", s)
		}
		if got := perServer(e); !slices.Equal(got, []string{"203.0.113.10:", "203.0.113.11:"}) {
			t.Errorf("uploads: %v", got)
		}
	})

	t.Run("workers, from standard input", func(t *testing.T) {
		e, file := multi(t, "worker")
		t.Setenv("UMP_WAIT", "300ms")
		e.talos.answers["203.0.113.11"] = installtest.TalosSilent
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		out, errOut, code := e.check(string(data), false, "", talos("-", "--yes", "--disks", nvmeByID)...)
		if code != 0 || !slices.Equal(perServer(e), []string{"203.0.113.10:" + nvmeByID, "203.0.113.11:" + nvmeByID}) {
			t.Errorf("code %d, uploads %v\n%s", code, perServer(e), errOut)
		}
		expectRows(t, out, [][]string{{"SERVER", "HOSTNAME", "INSTALLED", "PROVISIONED", "REASON"}, {"web-01", "web-01", "yes", "-"},
			{"db-01", "db-01", "yes", "-", "db-01 is installed and not confirmed: a worker answers once it reaches its control plane at https://192.0.2.10:6443"}})
	})

	t.Run("one that fails and one of another cluster", func(t *testing.T) {
		e, file := multi(t, "controlplane")
		t.Setenv("UMP_WAIT", "300ms")
		e.talos.answers["203.0.113.10"] = installtest.TalosOtherCluster
		e.talos.exits = map[string]int{"203.0.113.11": 2}
		out, errOut, code := e.check("", false, file, talos(file, "--yes", "-o", "json")...)
		var res multiResult
		if err := json.Unmarshal([]byte(out), &res); err != nil || len(res.Servers) != 2 {
			t.Fatalf("code %d, %v\n%s\n%s", code, err, out, errOut)
		}
		if web, db := res.Servers[0], res.Servers[1]; code != exitGeneric || web.Installed || web.Reason != "another cluster's Talos answers at 203.0.113.10; talos-1.15 is on its disk and recorded" || db.Installed || !strings.HasPrefix(db.Reason, "the installer stopped before anything was written to the disks of db-01 (exit status 2, see above); ") {
			t.Errorf("code %d\n%s\n%s", code, out, errOut)
		}
		// the one is on its disk all the same
		if s := e.installedServers(); len(s) != 1 || s["fake/1"]["os"] != "talos-1.15" {
			t.Errorf("state: %v", s)
		}
	})

	t.Run("Ctrl-C once the disks hold it", func(t *testing.T) {
		e, file := multi(t, "worker")
		e.talos.answers["203.0.113.10"], e.talos.answers["203.0.113.11"] = installtest.TalosSilent, installtest.TalosSilent
		e.talos.asked = func() {
			// (both are asked by then)
			if e.talos.dialed == 4 {
				e.interruptNow()
			}
		}
		out, errOut, code := e.check("", false, file, talos(file, "--yes")...)
		const why = "interrupted; talos-1.15 is on its disk and recorded"
		if code != exitAborted || len(e.installedServers()) != 2 {
			t.Errorf("code %d, state %v\n%s", code, e.installedServers(), errOut)
		}
		expectRows(t, out, [][]string{{"SERVER", "HOSTNAME", "INSTALLED", "PROVISIONED", "REASON"}, {"web-01", "web-01", "no", "-", why}, {"db-01", "db-01", "no", "-", why}})
	})

	t.Run("beside others, from a plan file", func(t *testing.T) {
		e, file := multi(t, "worker")
		plan := writePlan(t, "servers:\n  web-01:\n    profile: debian-13\n  db-01:\n    profile: talos-1.15\n    machine-config: "+file+"\n    network-from-config: true\n    via: direct\n")
		_, errOut, code := e.check("n\n", true, file, args("--plan", plan)...)
		if code != exitAborted || !strings.Contains(errOut, "\nInstall on these 2 servers? Every disk of each is erased, but for db-01 (Talos), where one disk is and the others stay as they are. ") || len(e.installs) != 0 {
			t.Errorf("no: code %d\n%s", code, errOut)
		}
		e.talos.other = "203.0.113.10"
		out, errOut, code := e.check("", false, file, args("--plan", plan, "--yes")...)
		if runs := e.ansibleRuns(); code != 0 || len(runs) != 1 || e.hostFile("web-01.yml") == "" || e.hostFile("db-01.yml") != "" {
			t.Errorf("yes: code %d, runs %v\n%s", code, e.ansibleRuns(), errOut)
		}
		expectRows(t, out, [][]string{{"SERVER", "HOSTNAME", "INSTALLED", "PROVISIONED", "REASON"}, {"web-01", "web-01", "yes", "yes"}, {"db-01", "db-01", "yes", "-"}})
		if s := e.installedServers(); s["fake/1"]["os"] != "debian-13" || s["fake/2"]["os"] != "talos-1.15" {
			t.Errorf("state: %v", s)
		}
		// the other failed: nothing is provisioned, and Talos is not why
		resetFakePower()
		e.ansibleCalls, e.installExitAt = nil, map[string]int{"203.0.113.10": 1}
		_, errOut, code = e.check("", false, file, args("--plan", plan, "--yes")...)
		if code != exitGeneric || e.provisioned() || !strings.Contains(errOut, "Not provisioned: of these servers only Talos is installed, which has no SSH.\n") {
			t.Errorf("the other failed: code %d\n%s", code, errOut)
		}
	})

	t.Run("refused", func(t *testing.T) {
		e, file := multi(t, "worker")
		for _, c := range []struct {
			args []string
			want string
		}{
			{talos(file, "--yes", "--hosts", "web"), "--hosts and --playbook narrow the provisioning, and Talos has none: ump provision needs SSH\n"},
			{talos(file, "--yes", "--disks", "/dev/sda,/dev/sdb,/dev/sdc"), "--disks names 3 disks, and Talos takes one, or two as a mirror\n"},
			{talos(file, "--yes", "--disks", "/dev/sda,/dev/sdb"), "--disks /dev/sda: name the disk by its path under /dev/disk/by-id. "},
			{talos(file, "--yes", "--disks", "/dev/nvme0n1"), "--disks /dev/nvme0n1: name the disk by its path under /dev/disk/by-id. "},
			{talos(e.talos.named(t, "node-1"), "--yes"), "node-1"},
			{talos("-"), "add --yes\n"},
			{args("web-01", "db-01", "--profile", "talos-1.15", "--yes"), "Talos needs a machine configuration: --machine-config FILE (docs/talos.md)\n"},
			{args("web-01", "db-01", "--machine-config", file, "--yes"), "--machine-config is for Talos alone, and this installs ubuntu-26.04\n"},
			{args("--yes", "--plan", writePlan(t, "servers:\n  web-01: {profile: debian-13}\n  db-01: {profile: debian-13, erase-all: true}\n")), "--erase-all is for Talos alone, and this installs debian-13\n"},
			{args("--yes", "--plan", writePlan(t, "servers:\n  web-01: {profile: debian-13}\n  db-01: {profile: talos-1.15}\n")), "Talos needs a machine configuration: --machine-config FILE (docs/talos.md)\n"},
		} {
			_, errOut, code := e.check("", false, "", c.args...)
			if code != exitUsage || !strings.Contains(errOut, c.want) || len(e.remoteCalls) != 0 || len(fakePower.actions) != 0 {
				t.Errorf("%v: code %d, want %q\n%s", c.args, code, c.want, errOut)
			}
		}
	})
}

// TestTalosNetworkBoot: a machine that boots the UMP rescue system over the
// network reports its host keys in, which proves it, and is asked through its
// jump host.
func TestTalosNetworkBoot(t *testing.T) {
	for _, answer := range []installtest.TalosAnswer{installtest.TalosConfirmed, installtest.TalosSilent} {
		t.Run(string("answers "+answer), func(t *testing.T) {
			e := setupFleetPXE(t)
			resetFakePower()
			e.write("storage: " + talosStorage(t).URL + "\n")
			e.writeProfiles()
			startFakePXE(t, e, true)
			keys := pinned(e, "192.0.2.50")
			file := e.playTalos(t, "controlplane")
			t.Setenv("UMP_WAIT", "1m")
			want, says := 0, "\nweb-07 runs Talos 1.15.0: its certificate is the cluster's.\n"
			if answer == installtest.TalosSilent {
				t.Setenv("UMP_WAIT", "2s")
				want, says = exitUnreachable, "ump: Talos does not answer on port 50000 of 192.0.2.17 within 2s: look at the server's console; a firewall in front of that port and the network in the machine configuration are the usual causes\n"
			}
			e.talos.answer = answer
			_, errOut, code := e.check("", false, file, "server", "reinstall", "pxe/web-07", "--profile", "talos-1.15", "--machine-config", file, "--yes")
			if code != want || !strings.Contains(errOut, "\nway in: a network boot of the UMP rescue system\nhost key: the rescue system reports its own over the network that web-07 starts from; whoever is on that network can answer in its place, and gets the machine configuration, with the keys of the cluster\n") || !strings.Contains(errOut, says) || strings.Contains(errOut, "believed") {
				t.Errorf("code %d\n%s", code, errOut)
			}
			for _, argv := range e.remoteCalls {
				if connection(argv) == "pinned upload" && (sshAddr(argv) != "192.0.2.50" || !hasOptions(argv, "ProxyJump=ump@198.51.100.7")) {
					t.Errorf("the upload: %v", argv)
				}
			}
			if s := e.installedServers()["pxe/web-07"]; s["os"] != "talos-1.15" || len(*keys) == 0 || !strings.Contains((*keys)[0], rescueHostKey) || e.talos.jumped == 0 || e.talos.jumped != e.talos.dialed {
				t.Errorf("state %v, pinned %q, %d of %d connections through the jump host", s, *keys, e.talos.jumped, e.talos.dialed)
			}
			// an unattended one is refused before it is armed
			_, errOut, code = e.check("", false, file, "server", "reinstall", "pxe/web-07", "--profile", "talos-1.15", "--machine-config", file, "--yes", "--unattended")
			if code != exitUsage || !strings.Contains(errOut, "until the machine fetches it: leave --unattended out\n") || len(e.remoteCalls) != 0 {
				t.Errorf("--unattended: code %d\n%s", code, errOut)
			}
		})
	}
}

// TestTalosNetworkBootWithoutKeys: a machine that reports in without its host
// keys gets nothing of the machine configuration.
func TestTalosNetworkBootWithoutKeys(t *testing.T) {
	defer func(keys []string) { fakeBootKeys = keys }(fakeBootKeys)
	fakeBootKeys = nil
	t.Run("boot", func(t *testing.T) {
		e := setupFleetPXE(t)
		resetFakePower()
		e.write("storage: " + talosStorage(t).URL + "\n")
		e.writeProfiles()
		startFakePXE(t, e, true)
		file := e.playTalos(t, "controlplane")
		t.Setenv("UMP_WAIT", "1m")
		_, errOut, code := e.check("", false, file, "server", "reinstall", "pxe/web-07", "--profile", "talos-1.15", "--machine-config", file, "--yes")
		if code != exitUnreachable || strings.Contains(e.connections(), "upload") || !strings.HasSuffix(errOut, ": nothing proves that the rescue system at 192.0.2.50 is that of web-07, and the machine configuration, with the keys of the cluster, did not go there\n") || len(e.installedServers()) != 0 {
			t.Errorf("code %d, connections %s, state\n%s\n%s", code, e.connections(), e.readState(), errOut)
		}
	})
}

// TestTalosStanding: no machine of pxe.yaml installs Talos by itself.
func TestTalosStanding(t *testing.T) {
	e := setupUnattended(t, fleetPXE)
	e.write("storage: " + talosStorage(t).URL + "\n")
	e.writeProfiles()
	startFakeRescue(t, e, web07(false))
	writePXE(t, strings.Replace(fleetPXE, "    site: fra1\n", "    site: fra1\n    mode: install\n    profile: talos-1.15\n    disks: [nvme-eui.0025388b91c0a1b2]\n", 1))
	const want = "an unattended installation of Talos would have to keep the machine configuration, with its secrets, until the machine fetches it: ump server reinstall NAME --machine-config FILE installs it; nothing is armed\n"
	if _, errOut, code := e.run("", false, "config", "pxe", "apply", "--yes"); code == 0 || !strings.Contains(errOut, want) || armOf(t, "web-07") != nil {
		t.Errorf("apply: code %d\n%s", code, errOut)
	}
}
