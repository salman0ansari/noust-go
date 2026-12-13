//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import "context"

func execute(context.Context, request) (report, error) { return report{}, errPath }
