// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"gopkg.in/yaml.v3"
)

// testHostKey makes an Ed25519 host key pair.
func testHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// testECDSAHostKey makes an ECDSA P-256 host key pair.
func testECDSAHostKey(t *testing.T) ssh.Signer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestParseFingerprint(t *testing.T) {
	key := testHostKey(t).PublicKey()
	sha := ssh.FingerprintSHA256(key)
	md := ssh.FingerprintLegacyMD5(key)
	for _, c := range []struct {
		in   string
		hash FingerprintHash
		want string
	}{
		{sha, FingerprintSHA256, sha},
		{sha + "=", FingerprintSHA256, sha},
		{" sha256:" + strings.TrimPrefix(sha, "SHA256:") + " ", FingerprintSHA256, sha},
		{md, FingerprintMD5, md},
		{strings.ToUpper(md), FingerprintMD5, md},
		{"MD5:" + md, FingerprintMD5, md},
		{strings.ReplaceAll(md, ":", ""), FingerprintMD5, md},
		{"c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce", FingerprintMD5, "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce"},
	} {
		hash, got, err := ParseFingerprint(c.in)
		if err != nil || hash != c.hash || got != c.want {
			t.Errorf("ParseFingerprint(%q) = %q, %q, %v; want %q, %q", c.in, hash, got, err, c.hash, c.want)
		}
	}
	// the same sum, with the unused low bits of its last character set
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	last := strings.IndexByte(alphabet, sha[len(sha)-1])
	nonCanonical := sha[:len(sha)-1] + string(alphabet[last^1])
	for _, bad := range []string{"", "aa:bb:cc", "SHA256:fake1", "SHA256:", nonCanonical, "zz" + md[2:], "c1e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce:", "MD5:" + sha} {
		if hash, got, err := ParseFingerprint(bad); err == nil {
			t.Errorf("ParseFingerprint(%q) = %q, %q; want an error", bad, hash, got)
		}
	}
}

func TestSSHKeyType(t *testing.T) {
	for _, c := range []struct {
		name string
		bits int
		want string
	}{
		{"ED25519", 256, "ssh-ed25519"},
		{"RSA", 4096, "ssh-rsa"},
		{"rsa", 0, "ssh-rsa"},
		{"DSA", 1024, "ssh-dss"},
		{"ECDSA", 256, "ecdsa-sha2-nistp256"},
		{"ECDSA", 384, "ecdsa-sha2-nistp384"},
		{"ECDSA", 521, "ecdsa-sha2-nistp521"},
		{"ECDSA", 0, ""},
		{"ssh-ed25519", 0, "ssh-ed25519"},
		{"ECDSA-SHA2-NISTP256", 0, "ecdsa-sha2-nistp256"},
		{"X25519", 0, ""},
		{"", 0, ""},
	} {
		if got := SSHKeyType(c.name, c.bits); got != c.want {
			t.Errorf("SSHKeyType(%q, %d) = %q; want %q", c.name, c.bits, got, c.want)
		}
	}
}

func TestNewHostKeyFingerprint(t *testing.T) {
	got := NewHostKeyFingerprint("ED25519", 256, "C1:E4:08:73:DD:F7:E1:46:10:D2:73:8A:A9:5B:2B:CE")
	want := HostKeyFingerprint{Type: "ssh-ed25519", Bits: 256, Fingerprint: "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce", Hash: FingerprintMD5}
	if got != want {
		t.Errorf("Robot's form: %+v; want %+v", got, want)
	}
	// a form ump does not read is kept, without a hash
	got = NewHostKeyFingerprint("RSA", 4096, " aa:bb:cc ")
	want = HostKeyFingerprint{Type: "ssh-rsa", Bits: 4096, Fingerprint: "aa:bb:cc"}
	if got != want {
		t.Errorf("unreadable: %+v; want %+v", got, want)
	}
}

func TestCheckHostKey(t *testing.T) {
	key := testHostKey(t).PublicKey()
	other := testHostKey(t).PublicKey()
	byMD5 := NewHostKeyFingerprint("ED25519", 256, ssh.FingerprintLegacyMD5(key))
	bySHA := NewHostKeyFingerprint("ssh-ed25519", 0, ssh.FingerprintSHA256(key))
	unreadable := NewHostKeyFingerprint("RSA", 4096, "aa:bb:cc")

	for _, fps := range [][]HostKeyFingerprint{{byMD5}, {bySHA}, {unreadable, byMD5}} {
		if err := CheckHostKey(fps, key); err != nil {
			t.Errorf("%+v: %v", fps, err)
		}
		if !fps[len(fps)-1].Matches(key) {
			t.Errorf("%+v does not match its key", fps[len(fps)-1])
		}
	}
	// a fingerprint built by hand, in another case, with MD5: before it
	if !(HostKeyFingerprint{Fingerprint: "MD5:" + strings.ToUpper(ssh.FingerprintLegacyMD5(key)), Hash: FingerprintMD5}).Matches(key) {
		t.Error("an upper-case MD5 fingerprint built by hand does not match")
	}
	// the hash must be the fingerprint's
	if (HostKeyFingerprint{Fingerprint: ssh.FingerprintLegacyMD5(key), Hash: FingerprintSHA256}).Matches(key) {
		t.Error("an MD5 fingerprint marked SHA-256 matches")
	}

	err := CheckHostKey([]HostKeyFingerprint{byMD5, bySHA}, other)
	if !errors.Is(err, ErrHostKeyMismatch) || !strings.Contains(err.Error(), ssh.FingerprintSHA256(other)) || !strings.Contains(err.Error(), ssh.FingerprintLegacyMD5(other)) {
		t.Errorf("another key: %v", err)
	}
	if err := CheckHostKey(nil, key); !errors.Is(err, ErrNoHostKeys) {
		t.Errorf("no fingerprints: %v", err)
	}
	if err := CheckHostKey([]HostKeyFingerprint{unreadable}, key); !errors.Is(err, ErrHostKeyMismatch) || !strings.Contains(err.Error(), "form ump reads") {
		t.Errorf("only unreadable fingerprints: %v", err)
	}
	if err := CheckHostKey([]HostKeyFingerprint{byMD5}, nil); !errors.Is(err, ErrHostKeyMismatch) {
		t.Errorf("no key: %v", err)
	}
	if byMD5.Matches(nil) || unreadable.Matches(key) {
		t.Error("nil key or unreadable fingerprint matches")
	}
}

func TestHostKeyAlgorithms(t *testing.T) {
	ed := HostKeyFingerprint{Type: "ssh-ed25519", Fingerprint: "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:ce", Hash: FingerprintMD5}
	rsa := HostKeyFingerprint{Type: "ssh-rsa", Fingerprint: "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:cf", Hash: FingerprintMD5}
	ec := HostKeyFingerprint{Type: "ecdsa-sha2-nistp384", Fingerprint: "c1:e4:08:73:dd:f7:e1:46:10:d2:73:8a:a9:5b:2b:d0", Hash: FingerprintMD5}
	for _, c := range []struct {
		fps  []HostKeyFingerprint
		want []string
	}{
		{[]HostKeyFingerprint{rsa, ed}, []string{"ssh-ed25519", "rsa-sha2-512", "rsa-sha2-256"}},
		{[]HostKeyFingerprint{ec}, []string{"ecdsa-sha2-nistp384"}},
		// unreadable fingerprints do not count
		{[]HostKeyFingerprint{ed, {Type: "ssh-rsa", Fingerprint: "aa:bb"}}, []string{"ssh-ed25519"}},
		// a type it does not know: the default
		{[]HostKeyFingerprint{ed, {Fingerprint: ed.Fingerprint, Hash: FingerprintMD5}}, nil},
		{nil, nil},
	} {
		if got := HostKeyAlgorithms(c.fps); !reflect.DeepEqual(got, c.want) {
			t.Errorf("HostKeyAlgorithms(%+v) = %v; want %v", c.fps, got, c.want)
		}
	}
}

// handshake runs an SSH handshake against a server with the given host
// keys, on a loopback port, and returns the client's error.
func handshake(t *testing.T, cfg *ssh.ClientConfig, hostKeys ...ssh.Signer) error {
	t.Helper()
	server := &ssh.ServerConfig{NoClientAuth: true}
	for _, k := range hostKeys {
		server.AddHostKey(k)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		conn, chans, reqs, err := ssh.NewServerConn(c, server)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		go func() {
			for ch := range chans {
				ch.Reject(ssh.Prohibited, "no channels")
			}
		}()
		conn.Wait()
	}()
	c, err := net.DialTimeout("tcp", ln.Addr().String(), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(30 * time.Second))
	conn, chans, reqs, err := ssh.NewClientConn(c, "rescue.example", cfg)
	if err == nil {
		ssh.NewClient(conn, chans, reqs).Close()
	}
	<-done
	return err
}

// TestHostKeyCallbackOverSSH: the callback and the algorithms in a real
// handshake. The server has an ECDSA and an Ed25519 key, the provider
// reported the Ed25519 one; x/crypto/ssh asks for ECDSA first, so the
// key is checked only when HostKeyAlgorithms asks for Ed25519.
func TestHostKeyCallbackOverSSH(t *testing.T) {
	ed, ec := testHostKey(t), testECDSAHostKey(t)
	reported := []HostKeyFingerprint{NewHostKeyFingerprint("ED25519", 256, ssh.FingerprintLegacyMD5(ed.PublicKey()))}

	cfg := &ssh.ClientConfig{User: "root", HostKeyCallback: HostKeyCallback(reported), HostKeyAlgorithms: HostKeyAlgorithms(reported)}
	if err := handshake(t, cfg, ec, ed); err != nil {
		t.Errorf("with the reported key's algorithm: %v", err)
	}

	cfg = &ssh.ClientConfig{User: "root", HostKeyCallback: HostKeyCallback(reported)}
	err := handshake(t, cfg, ec, ed)
	if !errors.Is(err, ErrHostKeyMismatch) || !strings.Contains(err.Error(), "rescue.example") || !strings.Contains(err.Error(), "ecdsa-sha2-nistp256") {
		t.Errorf("with the default algorithms: %v", err)
	}

	cfg = &ssh.ClientConfig{User: "root", HostKeyCallback: HostKeyCallback(reported), HostKeyAlgorithms: HostKeyAlgorithms(reported)}
	if err := handshake(t, cfg, testHostKey(t)); !errors.Is(err, ErrHostKeyMismatch) {
		t.Errorf("another server: %v", err)
	}

	cfg = &ssh.ClientConfig{User: "root", HostKeyCallback: HostKeyCallback(nil)}
	if err := handshake(t, cfg, ed); !errors.Is(err, ErrNoHostKeys) {
		t.Errorf("no fingerprints: %v", err)
	}
}

func TestKeyFingerprint(t *testing.T) {
	pub := testHostKey(t).PublicKey()
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " ops@example"
	want := ssh.FingerprintLegacyMD5(pub)
	for _, k := range []PublicKey{
		{Name: "ops", Fingerprint: want},
		{Name: "ops", Fingerprint: strings.ToUpper(want), Data: "ignored"},
		{Name: "ops", Data: line},
	} {
		if got, err := KeyFingerprint(k); err != nil || got != want {
			t.Errorf("KeyFingerprint(%+v) = %q, %v; want %q", k, got, err, want)
		}
	}
	for _, k := range []PublicKey{
		{Name: "ops"},
		{Name: "ops", Fingerprint: ssh.FingerprintSHA256(pub)},
		{Name: "ops", Fingerprint: "../../server"},
		{Name: "ops", Data: "not a key"},
	} {
		if got, err := KeyFingerprint(k); err == nil {
			t.Errorf("KeyFingerprint(%+v) = %q; want an error", k, got)
		}
	}
}

// TestRescueInfoEncoding: the host keys read and the keys registered
// have the same names in JSON and in YAML (ump server rescue -o).
func TestRescueInfoEncoding(t *testing.T) {
	info := RescueInfo{
		HostKeyFingerprints: []HostKeyFingerprint{NewHostKeyFingerprint("ED25519", 256, "C1:E4:08:73:DD:F7:E1:46:10:D2:73:8A:A9:5B:2B:CE")},
		RegisteredKeys:      []string{"0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"},
	}
	js, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	ym, err := yaml.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{string(js), string(ym)} {
		for _, name := range []string{"host_key_fingerprints", "registered_keys", "type", "bits", "fingerprint", "hash"} {
			if !strings.Contains(out, name) {
				t.Errorf("%s lacks %s", out, name)
			}
		}
	}
	var back RescueInfo
	if err := yaml.Unmarshal(ym, &back); err != nil || !reflect.DeepEqual(back.HostKeyFingerprints, info.HostKeyFingerprints) || !reflect.DeepEqual(back.RegisteredKeys, info.RegisteredKeys) {
		t.Errorf("from YAML: %+v, %v", back, err)
	}
}

func TestRegisteredOnly(t *testing.T) {
	if info := RegisteredOnly(nil); info != nil {
		t.Errorf("none registered: %+v", info)
	}
	fps := []string{"0f:1e:2d:3c:4b:5a:69:78:87:96:a5:b4:c3:d2:e1:f0"}
	if info := RegisteredOnly(fps); info == nil || !reflect.DeepEqual(*info, RescueInfo{RegisteredKeys: fps}) {
		t.Errorf("one registered: %+v", info)
	}
}
