//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"io"
)

func serveLocalRelease(context.Context, releaseCheckRequest, io.Writer) bool { return false }

func serveReloadLocalRelease(context.Context, releaseCheckRequest, io.Writer) bool { return false }
