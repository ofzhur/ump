// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package sshconn

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"net"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// raw is a server that sends what a test wants, packet by packet, where
// x/crypto's own server keeps to the protocol. It knows one algorithm of each
// kind.
type raw struct {
	net.Conn
	in   *bufio.Reader
	out  bytes.Buffer // what the next send sends
	read *gcm         // nil: in the clear
	seal *gcm
}

// gcm is aes128-gcm@openssh.com in one direction.
type gcm struct {
	cipher.AEAD
	nonce []byte
}

func (g *gcm) next() []byte {
	nonce := bytes.Clone(g.nonce)
	binary.BigEndian.PutUint64(g.nonce[4:], binary.BigEndian.Uint64(g.nonce[4:])+1)
	return nonce
}

// put adds a packet to what the next send sends.
func (r *raw) put(payload []byte) {
	padding := 16 - (1+len(payload))%16 + 16
	packet := append([]byte{byte(padding)}, payload...)
	packet = append(packet, make([]byte, padding)...)
	length := binary.BigEndian.AppendUint32(nil, uint32(len(packet)))
	if r.seal != nil {
		packet = r.seal.Seal(nil, r.seal.next(), packet, length)
	}
	r.out.Write(length)
	r.out.Write(packet)
}

// send sends the packets put before in one piece.
func (r *raw) send() error {
	_, err := r.Write(r.out.Bytes())
	r.out.Reset()
	return err
}

// packet is the next packet of the client.
func (r *raw) packet() ([]byte, error) {
	length := make([]byte, 4)
	if _, err := io.ReadFull(r.in, length); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint32(length))
	if r.read != nil {
		n += r.read.Overhead()
	}
	packet := make([]byte, n)
	if _, err := io.ReadFull(r.in, packet); err != nil {
		return nil, err
	}
	if r.read != nil {
		var err error
		if packet, err = r.read.Open(nil, r.read.next(), packet, length); err != nil {
			return nil, err
		}
	}
	return packet[1 : len(packet)-int(packet[0])], nil
}

// kexInit offers algorithms (RFC 4253, section 7.1).
type kexInit struct {
	Cookie                                 [16]byte `sshtype:"20"`
	KeyExchanges, HostKeys                 []string
	CiphersIn, CiphersOut, MACsIn, MACsOut []string
	CompressionIn, CompressionOut          []string
	LanguagesIn, LanguagesOut              []string
	Follows                                bool
	Reserved                               uint32
}

var newKeys = []byte{21}

// greet exchanges versions and keys with the client, until the server's
// NEWKEYS, which is put and not sent.
func (r *raw) greet(key ssh.Signer) error {
	const version = "SSH-2.0-raw"
	r.out.WriteString(version + "\r\n")
	one := func(s string) []string { return []string{s} }
	mine := ssh.Marshal(kexInit{
		KeyExchanges: one(ssh.KeyExchangeCurve25519), HostKeys: one(key.PublicKey().Type()),
		CiphersIn: one(ssh.CipherAES128GCM), CiphersOut: one(ssh.CipherAES128GCM),
		CompressionIn: one("none"), CompressionOut: one("none"),
	})
	r.put(mine)
	if err := r.send(); err != nil {
		return err
	}
	theirVersion, err := r.in.ReadString('\n')
	if err != nil {
		return err
	}
	theirs, err := r.packet()
	if err != nil {
		return err
	}
	request, err := r.packet()
	if err != nil {
		return err
	}
	var asked struct {
		Key []byte `sshtype:"30"`
	}
	if err := ssh.Unmarshal(request, &asked); err != nil {
		return err
	}
	public, err := ecdh.X25519().NewPublicKey(asked.Key)
	if err != nil {
		return err
	}
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	shared, err := private.ECDH(public)
	if err != nil {
		return err
	}
	secret := new(big.Int).SetBytes(shared)
	hash := sha256.Sum256(ssh.Marshal(struct {
		Client, Server                                        string
		ClientInit, ServerInit, HostKey, ClientKey, ServerKey []byte
		Secret                                                *big.Int
	}{strings.TrimSpace(theirVersion), version, theirs, mine, key.PublicKey().Marshal(), asked.Key, private.PublicKey().Bytes(), secret}))
	signature, err := key.Sign(rand.Reader, hash[:])
	if err != nil {
		return err
	}
	r.put(ssh.Marshal(struct {
		HostKey        []byte `sshtype:"31"`
		Key, Signature []byte
	}{key.PublicKey().Marshal(), private.PublicKey().Bytes(), ssh.Marshal(signature)}))
	r.put(newKeys)
	direction := func(nonce, key string) *gcm {
		material := func(letter string, n int) []byte {
			sum := sha256.Sum256(append(ssh.Marshal(struct{ Secret *big.Int }{secret}), string(hash[:])+letter+string(hash[:])...))
			return sum[:n]
		}
		block, err := aes.NewCipher(material(key, 16))
		if err != nil {
			panic(err)
		}
		aead, err := cipher.NewGCM(block)
		if err != nil {
			panic(err)
		}
		return &gcm{aead, material(nonce, 12)}
	}
	r.seal, r.read = direction("B", "D"), direction("A", "C")
	return nil
}

// letIn lets the client in, whoever it is.
func (r *raw) letIn() error {
	if err := r.send(); err != nil {
		return err
	}
	read := r.read
	r.read = nil // (its NEWKEYS)
	if _, err := r.packet(); err != nil {
		return err
	}
	r.read = read
	if _, err := r.packet(); err != nil {
		return err
	}
	r.put(ssh.Marshal(struct {
		Service string `sshtype:"6"`
	}{"ssh-userauth"}))
	if err := r.send(); err != nil {
		return err
	}
	if _, err := r.packet(); err != nil {
		return err
	}
	r.put([]byte{52})
	return r.send()
}

// logInRaw logs in to a raw server that does what serve says.
func logInRaw(t *testing.T, serve func(*raw) error) (*Client, error) {
	t.Helper()
	client, server := pair(t)
	served := make(chan error, 1)
	key := newKey(t)
	go func() {
		r := &raw{Conn: server, in: bufio.NewReader(server)}
		err := r.greet(key)
		if err == nil {
			err = serve(r)
		}
		served <- err
	}()
	var c *Client
	var err error
	returns(t, "Login", func() {
		c, err = Login(t.Context(), client, "192.0.2.1:22", &ssh.ClientConfig{HostKeyCallback: ssh.FixedHostKey(key.PublicKey())})
	})
	if err := <-served; err != nil {
		t.Fatalf("the server: %v", err)
	}
	return c, err
}

// TestNewKeysAtOnce: a server that asks for new keys before the client looked
// at the first ones, and has no algorithm for them, is refused. x/crypto
// v0.58.0 panicked there, and the program with it. (One processor makes x/crypto
// read both before it looks.)
func TestNewKeysAtOnce(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	for range 10 {
		c, err := logInRaw(t, func(r *raw) error {
			r.put(ssh.Marshal(kexInit{}))
			return r.send()
		})
		if c != nil || !errors.As(err, new(*ssh.AlgorithmNegotiationError)) {
			t.Fatalf("got %v, %v", c, err)
		}
	}
}

// TestSessionAfterEnd: no session waits for a server that broke the protocol
// with more packets behind that than x/crypto takes: it notices the end, and
// does not notice that the connection is closed. In v0.58.0 a session that was
// opened then waited for good.
func TestSessionAfterEnd(t *testing.T) {
	c, err := logInRaw(t, func(r *raw) error {
		if err := r.letIn(); err != nil {
			return err
		}
		for range 100 {
			r.put([]byte{255})
		}
		return r.send()
	})
	if err != nil {
		t.Fatal(err)
	}
	returns(t, "the end", func() { <-c.conn.ended })
	for _, when := range []string{"before", "after"} {
		returns(t, "NewSession "+when+" Close", func() {
			if s, err := c.NewSession(); s != nil || err != io.EOF {
				t.Errorf("%s Close: got %v, %v, want %v", when, s, err, io.EOF)
			}
		})
		returns(t, "Close", func() { c.Close() })
	}
}
