//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package releasesupervisor

import (
	"context"
	"io"
)

func Run(context.Context, Approval, io.Writer) error { return ErrBoundary }

func RunWithFailureRecovery(context.Context, Approval, io.Writer) error { return ErrBoundary }
