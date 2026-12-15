// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !linux

package staticbuild

import "context"

func Inspect(context.Context, string, []byte) (Plan, error) { return Plan{}, ErrPlatform }

func Prepare(context.Context, string, []byte, string, string) (Plan, error) {
	return Plan{}, ErrPlatform
}

func Verify(context.Context, string, string) (Plan, error) { return Plan{}, ErrPlatform }

func PlanReuse(context.Context, ReuseInput) (ReuseDecision, error) {
	return ReuseDecision{}, ErrPlatform
}

func StageReuse(context.Context, ReuseInput, string, string) (StagedReuse, error) {
	return StagedReuse{}, ErrPlatform
}

func VerifyStagedReuse(context.Context, string, string) (StagedReuse, error) {
	return StagedReuse{}, ErrPlatform
}
