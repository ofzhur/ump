// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package install holds the scripts of this directory that are compiled
// into ump. install.sh and what belongs to it are not among them: the
// storage serves those (README.md).
package install

import _ "embed"

// Survey is survey.sh, the look at a server's disks: pkg/disks sends it
// and reads its answer.
//
//go:embed survey.sh
var Survey string

// Erase is erase.sh, the erase of a server's disks: internal/install sends
// it, for pkg/install's Erase.
//
//go:embed erase.sh
var Erase string
