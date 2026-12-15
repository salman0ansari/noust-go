// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !linux

package staticbuild

import "context"

func Inspect(context.Context, string, []byte) (Plan, error) { return Plan{}, ErrPlatform }

func Prepare(context.Context, string, []byte, string, string) (Plan, error) {
	return Plan{}, ErrPlatform
}

func Verify(context.Context, string, string) (Plan, error) { return Plan{}, ErrPlatform }
