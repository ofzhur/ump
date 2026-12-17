// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
)

// UMP's rescue system makes new host keys at every boot, and nothing
// reports them. What proves them is a word: random, new for each run of
// the entry script, passed to it over the connection to the system the
// image is loaded from, whose host key is known, and from there on the
// rescue system's kernel command line. The system that shows the word
// at its first login is the one that was loaded, and no other system can
// know it.

// wordParameter is the parameter of the kernel command line that holds
// the word. The kernel and systemd leave a parameter with a dot that
// they do not know alone.
const wordParameter = "ump.nonce="

// wordLength is the length of a word: 16 random bytes in lower-case hex.
const wordLength = 32

// VersionCommand asks a machine for the version of the UMP rescue
// system it runs (the file exists only there), and for the word it was
// loaded with, as "word <word>" on a second line: that one parameter of
// the kernel command line and nothing else of it. Its exit status says
// nothing; ParseVersion reads what it writes.
const VersionCommand = `cat /etc/ump-rescue-version; tr ' ' '\n' </proc/cmdline | sed -n 's/^ump\.nonce=\([0-9a-f]\{32\}\)$/word \1/p' | head -n 1`

// maxVersion is the longest version of UMP's rescue system taken.
const maxVersion = 64

// VersionName says whether s can be a version of UMP's rescue system,
// which is a name in a URL path too: letters, digits, dots, hyphens and
// underscores.
func VersionName(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return s != "" && s != "." && s != ".."
}

// Version is s where it is a version (VersionName) of maxVersion bytes
// at most, else empty: what a system says of itself goes into messages
// before anything proved which system it is, so nothing else is taken
// for one.
func Version(s string) string {
	if len(s) > maxVersion || !VersionName(s) {
		return ""
	}
	return s
}

// ParseVersion reads the answer to VersionCommand: the version, empty
// where the machine runs no UMP rescue system or names none (Version),
// and the word the system was loaded with, empty where it was passed
// none.
func ParseVersion(out string) (version, word string) {
	out = strings.TrimSpace(out)
	i := strings.LastIndexByte(out, '\n') + 1
	if w, ok := strings.CutPrefix(out[i:], "word "); ok && isWord(w) {
		out, word = strings.TrimSpace(out[:i]), w
	}
	return Version(out), word
}

// NewWord is the word of one run of the entry script.
func NewWord() string {
	b := make([]byte, wordLength/2)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// WordCmdline is the kernel command line that passes the word on: the
// entry script's -c (EntryScriptCommand).
func WordCmdline(word string) string { return wordParameter + word }

// WordHash is what may be kept of a word: its SHA-256 in lower-case
// hex.
func WordHash(word string) string {
	sum := sha256.Sum256([]byte(word))
	return hex.EncodeToString(sum[:])
}

// IsWordHash says whether s can be a WordHash.
func IsWordHash(s string) bool { return isHex(s, 2*sha256.Size) }

// isWord says whether s can be a word.
func isWord(s string) bool { return isHex(s, wordLength) }

// isHex says whether s is n lower-case hex digits.
func isHex(s string, n int) bool {
	return len(s) == n && strings.Trim(s, "0123456789abcdef") == ""
}

// WordFilter passes on what is written to it, with the word replaced by
// "…", also where it comes in parts: the output of an entry script that
// prints the kernel command line it was given. The end of a write that
// can be the beginning of the word waits for the next one; Flush passes
// it on. It is not safe for use by two writers at a time.
type WordFilter struct {
	w    io.Writer
	word []byte
	held []byte
}

// NewWordFilter is a WordFilter for the word that writes to w.
func NewWordFilter(w io.Writer, word string) *WordFilter {
	return &WordFilter{w: w, word: []byte(word)}
}

func (f *WordFilter) Write(p []byte) (int, error) {
	out := bytes.ReplaceAll(append(f.held, p...), f.word, []byte("…"))
	keep := min(len(f.word)-1, len(out))
	for ; keep > 0 && !bytes.HasPrefix(f.word, out[len(out)-keep:]); keep-- {
	}
	f.held = bytes.Clone(out[len(out)-keep:])
	if len(out) > keep {
		if _, err := f.w.Write(out[:len(out)-keep]); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush passes on what waits.
func (f *WordFilter) Flush() error {
	if len(f.held) == 0 {
		return nil
	}
	held := f.held
	f.held = nil
	_, err := f.w.Write(held)
	return err
}
