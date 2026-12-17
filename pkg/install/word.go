// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"fmt"

	iinst "github.com/ofzhur/ump/internal/install"
)

// imageProof is what the first login to UMP's rescue system says of it.
type imageProof int

const (
	// imageProved: it shows the word LoadImage passed on.
	imageProved imageProof = iota
	// imageForeign: it shows another word, so another run of an entry
	// script loaded it.
	imageForeign
	// imageSilent: it shows no word, or the checkpoint has none to
	// compare one with.
	imageSilent
)

// proof compares the word the system shows with the one the checkpoint
// has the hash of.
func (cp *Checkpoint) proof(word string) imageProof {
	switch {
	case word == "" || cp.ImageWord == "":
		return imageSilent
	case iinst.WordHash(word) == cp.ImageWord:
		return imageProved
	}
	return imageForeign
}

// unproved is why the host key of UMP's rescue system is not proved,
// where its first login showed no word to compare.
func (cp *Checkpoint) unproved() string {
	if cp.ImageWord == "" {
		return "the checkpoint is of a version of this library that passed no word to the entry script"
	}
	return "the entry script of the storage passes no word on"
}

// checkProved refuses to go on over c, the connection to UMP's rescue
// system with its pinned host key, where RequireProvedImage, or a decision
// about the disks, asks for a proved key and this one is not: the
// checkpoint's key was believed, by a call without either. ImageHostKey may
// accept it. It is asked here too, since the checkpoint does not say
// whether it was there when the key was pinned.
func (in *Installation) checkProved(cp *Checkpoint, c *Client) error {
	if !in.provedOnly() || cp.HostKeys.ImageProved {
		return nil
	}
	if in.ImageHostKey != nil {
		err := in.ImageHostKey(hostPort(cp.Address, sshPort), c.client.RemoteAddr(), c.hostKey)
		if err != nil {
			return fmt.Errorf("%w: the host key of UMP's rescue system on %s was pinned without a proof, and ImageHostKey refuses it; nothing of the specification was sent: start the installation over: %w", ErrNoHostKey, cp.Address, err)
		}
		return nil
	}
	return fmt.Errorf("%w: the host key of UMP's rescue system on %s was pinned without a proof, and %s takes none of that kind; nothing of the specification was sent: start the installation over", ErrNoHostKey, cp.Address, holds("RequireProvedImage", in.RequireProvedImage))
}
