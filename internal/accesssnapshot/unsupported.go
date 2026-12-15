// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux || !cgo

package accesssnapshot

import "context"

func load(context.Context, Request) (Snapshot, error) { return Snapshot{}, ErrInvalid }
