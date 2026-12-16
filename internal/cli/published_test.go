// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"slices"
	"testing"

	"github.com/ofzhur/ump/internal/config"
	"github.com/ofzhur/ump/internal/profile"
)

// TestPublishedListIsTheIndex: the CLI's published profiles are those of
// profiles/index.json, which upload.sh puts on the storage; its named
// files are the catalogue's; and the default profile is the first
// published one.
func TestPublishedListIsTheIndex(t *testing.T) {
	c := profile.Builtin()
	if !slices.Equal(publishedProfiles, c.Names()) || len(publishedProfiles) == 0 {
		t.Errorf("published profiles %v, index %v", publishedProfiles, c.Names())
	}
	var files []string
	for _, set := range namedFiles {
		files = append(files, set.file)
	}
	if !slices.Equal(files, profile.SetFiles()) || !slices.Equal(files, c.Sets) {
		t.Errorf("named files %v, library %v, index %v", files, profile.SetFiles(), c.Sets)
	}
	if !isPublishedProfile(config.DefaultProfile) || publishedProfiles[0] != config.DefaultProfile {
		t.Errorf("the default profile %s is not the first published one: %v", config.DefaultProfile, publishedProfiles)
	}
	for _, f := range profileFiles {
		name := f[:len(f)-len(".yaml")]
		if !isPublishedProfile(name) && !slices.Contains(profile.SetFiles(), f) {
			t.Errorf("the first run downloads %s, which is neither published nor named", f)
		}
	}
}
