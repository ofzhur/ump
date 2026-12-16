// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package profiles holds the index of the profiles ump publishes,
// index.json beside this file: images/upload.sh puts it on the storage
// as profiles/index.json, and ump builds it in, as the list it knows when
// a storage has no index. One source for both; the YAML files beside it
// are not built in. Only internal/profile should use it: programs take
// the catalogue from pkg/profile (Builtin).
package profiles

import _ "embed"

//go:embed index.json
var index string

// Index is index.json as it is in the repository, read only.
// internal/profile reads it (ParseCatalogue, Builtin); nothing else
// should.
func Index() string { return index }
