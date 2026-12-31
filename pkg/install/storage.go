// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
)

// ErrStorage is matched when this program could not ask the storage
// whether its installer is new enough (CheckStorage): it does not answer,
// or with an error of its own. Asking again may help. Nothing was changed.
var ErrStorage = errors.New("the storage does not answer")

// installerFeatures are what the installer in the storage must be able to
// do for an installation with a decision about the disks.
var installerFeatures = []string{"exact-disks", "writing-begins", "checked"}

// keepFeature is what it must be able to do besides for the way keep,
// talosFeature for Talos, and mirrorFeature as well for Talos on two disks.
const (
	keepFeature   = "keep-plan"
	talosFeature  = "talos"
	mirrorFeature = "talos-mirror"
)

const (
	// storageTimeout is how long CheckStorage waits for the storage, and
	// maxStorageFile how much it reads of a file.
	storageTimeout = 10 * time.Second
	maxStorageFile = 64 << 10
)

// worded is an error with a text of its own that matches others.
type worded struct {
	text string
	as   []error
}

func (e *worded) Error() string   { return e.text }
func (e *worded) Unwrap() []error { return e.as }

// unanswered is the error of a storage that did not answer at address. An
// address that it redirected to is not in the text, since the query of one
// may be a signature that opens the file. Whoever answers there chooses
// parts of the text, such as the names in a certificate: it is one line
// without control characters.
func unanswered(address string, err error) error {
	for ue := (*url.Error)(nil); errors.As(err, &ue) && ue.Err != nil; {
		err = ue.Err
	}
	why := err.Error()
	if strings.Contains(why, "parse Location header") {
		why = "it redirects to an address that cannot be read"
	}
	as := []error{ErrStorage}
	for _, end := range []error{context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, end) {
			as = append(as, end)
		}
	}
	return &worded{ErrStorage.Error() + ": " + address + ": " + clip(strings.Map(shown, why), maxShown), as}
}

// shown is a character of a text from outside, and a blank for those that
// would change how the rest of it is shown: control characters, the marks
// of direction and other invisible ones, and the ends of lines.
func shown(c rune) rune {
	if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) || c == '\u2028' || c == '\u2029' {
		return ' '
	}
	return c
}

// CheckStorage asks the storage whether its installer can do what an
// installation with a decision about the disks needs
// (<Storage>/install/capabilities.json), a mirror for Talos among it
// (TalosMirror), and for Talos whether the storage has the version of the
// specification for the machine (<Storage>/os/<OS>/<arch>/manifest.json; for
// one arch at least where Machine.Arch is empty), which has to be 1.14.5 or
// newer for a mirror. A program calls it before it restarts anything: an
// installer that is too old, or a version that is not there, is
// ErrNotCovered, a storage that does not answer ErrStorage.
// EnterProviderRescue, and LoadImage on the direct way, call it by themselves
// before their first side effect when Disks is set. It asks from this
// program, not from the server.
func (in *Installation) CheckStorage(ctx context.Context) error {
	base, err := storageURL(in.Storage)
	if err != nil {
		return err
	}
	whole := ctx
	ctx, cancel := context.WithTimeout(ctx, storageTimeout)
	defer cancel()
	ask := func(address string) ([]byte, string, error) {
		data, lacks, err := in.fetch(ctx, address)
		if err != nil && whole.Err() != nil {
			err = whole.Err()
		}
		return data, lacks, err
	}
	if err := in.checkInstaller(base+"/install/capabilities.json", ask); err != nil || !in.isTalos() {
		return err
	}
	return in.checkManifest(base+"/os/"+url.PathEscape(in.Spec.OS), ask)
}

// fetch reads a small file of the storage. lacks says what is wrong with one
// that is there in no use: "is not there", or that it is too large. err is a
// storage that does not answer.
func (in *Installation) fetch(ctx context.Context, address string) (data []byte, lacks string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, "", errors.New("install: the storage URL cannot be read")
	}
	client := in.StorageClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", unanswered(address, err)
	}
	defer resp.Body.Close()
	switch code := resp.StatusCode; {
	case code == http.StatusOK:
	case code == http.StatusNotFound, code == http.StatusGone, code == http.StatusForbidden:
		// (403: what a bucket answers for a file it does not have, when it
		// may not be listed)
		return nil, "is not there", nil
	default:
		return nil, "", fmt.Errorf("%w: %s: HTTP %d", ErrStorage, address, code)
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxStorageFile+1))
	switch {
	case err != nil:
		return nil, "", unanswered(address, err)
	case len(data) > maxStorageFile:
		return nil, fmt.Sprintf("is larger than %d KiB", maxStorageFile>>10), nil
	}
	return data, "", nil
}

// checkInstaller asks what the installer in the storage can do.
func (in *Installation) checkInstaller(address string, ask func(string) ([]byte, string, error)) error {
	features, publish := installerFeatures, "ump v0.11.1 or newer"
	var also []string
	switch {
	case in.keeps():
		also = []string{keepFeature}
	case in.isTalos() && in.TalosMirror:
		also = []string{talosFeature, mirrorFeature}
	case in.isTalos():
		also = []string{talosFeature}
	}
	if also != nil {
		features, publish = slices.Concat(features, also), "the installer of this version of ump, or of a newer one"
	}
	old := func(why string) error {
		return &worded{"the installer in the storage is too old for this: publish " + publish + " (" + address + " " + why + ")", []error{ErrNotCovered}}
	}
	data, lacks, err := ask(address)
	switch {
	case err != nil:
		return err
	case lacks != "":
		return old(lacks)
	}
	var file struct {
		Format   int      `json:"format"`
		Features []string `json:"features"`
	}
	if json.Unmarshal(data, &file) != nil || file.Format < 1 {
		return old("says nothing that can be read")
	}
	if file.Format != 1 {
		return fmt.Errorf("%w: %s has format %d, and this version reads format 1", ErrNotCovered, address, file.Format)
	}
	var missing []string
	for _, f := range features {
		if !slices.Contains(file.Features, f) {
			missing = append(missing, f)
		}
	}
	if missing != nil {
		return old("lacks " + strings.Join(missing, ", "))
	}
	return nil
}
