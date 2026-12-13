// Copyright 2026 Oleg Zhurko
// Author: Oleg Zhurko <oleg@zhurko.de>
// SPDX-License-Identifier: Apache-2.0

// Package all registers every provider type ump ships, as the CLI has
// them. Import it for its side effect:
//
//	import _ "github.com/ofzhur/ump/pkg/provider/all"
//
// The types manual and pxe list what ump's home holds (Options.Manual,
// Options.PXE), not an API; a program without a home leaves them out.
package all

import _ "github.com/ofzhur/ump/internal/provider/all" // registers the types
