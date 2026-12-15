// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// FingerprintHash says how the fingerprint of an SSH key was made.
type FingerprintHash string

const (
	// FingerprintMD5 is the legacy fingerprint: the MD5 sum of the key as
	// lower-case hex bytes between colons ("c1:e4:08:..."), as
	// ssh.FingerprintLegacyMD5 makes it. Hetzner identifies keys by it.
	FingerprintMD5 FingerprintHash = "md5"
	// FingerprintSHA256 is the fingerprint ssh-keygen shows: "SHA256:"
	// and the SHA-256 sum of the key in base64 without padding, as
	// ssh.FingerprintSHA256 makes it.
	FingerprintSHA256 FingerprintHash = "sha256"
)

// HostKeyFingerprint is an SSH host key as a provider reports it: its
// type and its fingerprint, not the key itself.
type HostKeyFingerprint struct {
	// Type is the key's type as ssh.PublicKey.Type names it
	// (ssh-ed25519, ssh-rsa, ecdsa-sha2-nistp256, ...), empty when the
	// provider's name for it is not known.
	Type string `json:"type,omitempty" yaml:"type,omitempty"`
	// Bits is the key's size in bits, where the provider says.
	Bits int `json:"bits,omitempty" yaml:"bits,omitempty"`
	// Fingerprint is the fingerprint in the form Hash names (MD5 as
	// lower-case colon-hex, SHA-256 as "SHA256:" and base64 without
	// padding), or as the provider gave it when Hash is empty.
	Fingerprint string `json:"fingerprint" yaml:"fingerprint"`
	// Hash is how the fingerprint was made; empty when its form is not
	// one ump reads, and then it matches no key.
	Hash FingerprintHash `json:"hash,omitempty" yaml:"hash,omitempty"`
}

var (
	// ErrNoHostKeys is returned by CheckHostKey when the provider
	// reported no host key fingerprints to check a key against (Hetzner
	// Cloud reports none).
	ErrNoHostKeys = errors.New("the provider reported no host key fingerprints")
	// ErrHostKeyMismatch is returned by CheckHostKey when the host key
	// a server shows is none of those the provider reported.
	ErrHostKeyMismatch = errors.New("the host key is none of those the provider reported")
)

// NewHostKeyFingerprint reads a host key fingerprint as a provider
// reports it: its name for the key type ("ED25519", "RSA", "ECDSA" with
// the size in bits, or an SSH type such as "ssh-ed25519"), the size and
// the fingerprint (see ParseFingerprint). A fingerprint in a form ump
// does not read is kept as it is, without a Hash.
func NewHostKeyFingerprint(keyType string, bits int, fingerprint string) HostKeyFingerprint {
	hk := HostKeyFingerprint{Type: SSHKeyType(keyType, bits), Bits: bits, Fingerprint: strings.TrimSpace(fingerprint)}
	if hash, fp, err := ParseFingerprint(fingerprint); err == nil {
		hk.Hash, hk.Fingerprint = hash, fp
	}
	return hk
}

// SSHKeyType returns the SSH type of a key from a provider's name for
// it ("ED25519", "RSA", "DSA", "ECDSA" with the size in bits telling
// the curve; any case), or the name itself when it is an SSH type
// already ("ssh-ed25519"). It returns "" for a name it does not know,
// and for ECDSA without a size it knows.
func SSHKeyType(name string, bits int) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "ed25519":
		return ssh.KeyAlgoED25519
	case "rsa":
		return ssh.KeyAlgoRSA
	case "dsa", "dss":
		return ssh.InsecureKeyAlgoDSA
	case "ecdsa":
		switch bits {
		case 256:
			return ssh.KeyAlgoECDSA256
		case 384:
			return ssh.KeyAlgoECDSA384
		case 521:
			return ssh.KeyAlgoECDSA521
		}
		return ""
	case ssh.KeyAlgoED25519, ssh.KeyAlgoRSA, ssh.InsecureKeyAlgoDSA, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
		return n
	}
	return ""
}

// ParseFingerprint reads the fingerprint of an SSH key in the forms
// ssh-keygen shows: "SHA256:" and base64 (padded or not), or MD5 as 16
// hex bytes between colons, with or without "MD5:" before them (32 hex
// digits without colons are read too). It returns the hash that made it
// and the fingerprint as ssh.FingerprintSHA256 and
// ssh.FingerprintLegacyMD5 write theirs, so that the two compare as
// strings.
func ParseFingerprint(s string) (FingerprintHash, string, error) {
	s = strings.TrimSpace(s)
	if rest, ok := cutPrefixFold(s, "SHA256:"); ok {
		sum, err := base64.RawStdEncoding.Strict().DecodeString(strings.TrimRight(rest, "="))
		if err != nil || len(sum) != sha256.Size {
			return "", "", fmt.Errorf("%q is not a SHA-256 fingerprint", s)
		}
		return FingerprintSHA256, "SHA256:" + base64.RawStdEncoding.EncodeToString(sum), nil
	}
	digits, _ := cutPrefixFold(s, "MD5:")
	if len(digits) == 3*md5.Size-1 {
		for i := 2; i < len(digits); i += 3 {
			if digits[i] != ':' {
				return "", "", fmt.Errorf("%q is not a fingerprint (MD5 as colon-hex, or SHA256:...)", s)
			}
		}
		digits = strings.ReplaceAll(digits, ":", "")
	}
	sum, err := hex.DecodeString(digits)
	if err != nil || len(sum) != md5.Size {
		return "", "", fmt.Errorf("%q is not a fingerprint (MD5 as colon-hex, or SHA256:...)", s)
	}
	return FingerprintMD5, colonHex(sum), nil
}

// cutPrefixFold is strings.CutPrefix ignoring case; without the prefix
// it returns s.
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return s, false
}

// colonHex writes bytes as lower-case hex between colons.
func colonHex(b []byte) string {
	h := hex.EncodeToString(b)
	parts := make([]string, 0, len(b))
	for i := 0; i+2 <= len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

// Matches reports whether key is the host key this fingerprint stands
// for. The fingerprint is made from the whole key, its type included,
// so Type is not compared. A fingerprint without a Hash, or not in the
// form its Hash names, matches nothing.
func (f HostKeyFingerprint) Matches(key ssh.PublicKey) bool {
	if key == nil || f.Hash == "" {
		return false
	}
	hash, fp, err := ParseFingerprint(f.Fingerprint)
	if err != nil || hash != f.Hash {
		return false
	}
	if hash == FingerprintMD5 {
		return ssh.FingerprintLegacyMD5(key) == fp
	}
	return ssh.FingerprintSHA256(key) == fp
}

// CheckHostKey checks the host key a server shows against the
// fingerprints its provider reported: nil when it is one of them,
// ErrNoHostKeys when there are none to check against, and
// ErrHostKeyMismatch (wrapped, with the key's type and fingerprints)
// otherwise, also when none of the fingerprints is in a form ump reads.
func CheckHostKey(fingerprints []HostKeyFingerprint, key ssh.PublicKey) error {
	if len(fingerprints) == 0 {
		return ErrNoHostKeys
	}
	if key == nil {
		return fmt.Errorf("%w: the server showed no host key", ErrHostKeyMismatch)
	}
	readable := false
	for _, f := range fingerprints {
		if f.Matches(key) {
			return nil
		}
		readable = readable || f.Hash != ""
	}
	shown := fmt.Sprintf("%s %s (MD5 %s)", key.Type(), ssh.FingerprintSHA256(key), ssh.FingerprintLegacyMD5(key))
	if !readable {
		return fmt.Errorf("%w: the server showed %s, and none of the reported fingerprints is in a form ump reads", ErrHostKeyMismatch, shown)
	}
	return fmt.Errorf("%w: the server showed %s", ErrHostKeyMismatch, shown)
}

// HostKeyCallback returns an ssh.HostKeyCallback for
// ssh.ClientConfig.HostKeyCallback that accepts only a host key the
// fingerprints stand for (see CheckHostKey); the error names the host.
// With no fingerprints it accepts no key.
func HostKeyCallback(fingerprints []HostKeyFingerprint) ssh.HostKeyCallback {
	fingerprints = slices.Clone(fingerprints)
	return func(hostname string, _ net.Addr, key ssh.PublicKey) error {
		if err := CheckHostKey(fingerprints, key); err != nil {
			return fmt.Errorf("%s: %w", hostname, err)
		}
		return nil
	}
}

// hostKeyAlgorithms are the host key algorithms that ask a server for a
// key of each type.
var hostKeyAlgorithms = map[string][]string{
	ssh.KeyAlgoED25519:     {ssh.KeyAlgoED25519},
	ssh.KeyAlgoECDSA256:    {ssh.KeyAlgoECDSA256},
	ssh.KeyAlgoECDSA384:    {ssh.KeyAlgoECDSA384},
	ssh.KeyAlgoECDSA521:    {ssh.KeyAlgoECDSA521},
	ssh.KeyAlgoRSA:         {ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
	ssh.InsecureKeyAlgoDSA: {ssh.InsecureKeyAlgoDSA},
}

// hostKeyTypes is the order HostKeyAlgorithms offers the key types in.
var hostKeyTypes = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSA, ssh.InsecureKeyAlgoDSA}

// HostKeyAlgorithms returns the host key algorithms, for
// ssh.ClientConfig.HostKeyAlgorithms, of the key types the fingerprints
// name, so that a server with keys of several types shows one that can
// be checked. It returns nil, the library's default, when no
// fingerprint can be checked or one of them has a type it does not know.
func HostKeyAlgorithms(fingerprints []HostKeyFingerprint) []string {
	types := map[string]bool{}
	for _, f := range fingerprints {
		if f.Hash == "" {
			continue
		}
		if _, ok := hostKeyAlgorithms[f.Type]; !ok {
			return nil
		}
		types[f.Type] = true
	}
	var out []string
	for _, t := range hostKeyTypes {
		if types[t] {
			out = append(out, hostKeyAlgorithms[t]...)
		}
	}
	return out
}

// KeyFingerprint returns the MD5 fingerprint of a key in lower-case
// colon-hex, the form the providers identify registered keys by: its
// Fingerprint, which must be one, or when that is empty the fingerprint
// of its Data.
func KeyFingerprint(k PublicKey) (string, error) {
	what := "key"
	if k.Name != "" {
		what += " " + k.Name
	}
	if strings.TrimSpace(k.Fingerprint) != "" {
		hash, fp, err := ParseFingerprint(k.Fingerprint)
		if err != nil || hash != FingerprintMD5 {
			return "", fmt.Errorf("%s: %q is not an MD5 fingerprint in colon-hex form", what, k.Fingerprint)
		}
		return fp, nil
	}
	if strings.TrimSpace(k.Data) == "" {
		return "", fmt.Errorf("%s: neither a fingerprint nor the public key", what)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Data))
	if err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	return ssh.FingerprintLegacyMD5(pub), nil
}
