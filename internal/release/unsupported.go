//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"context"
	"errors"
	"io"
)

func execute(context.Context, request) (any, error) {
	return nil, errors.New("static release rehearsals require Linux")
}

func executeLocal(ctx context.Context, q request, _ io.Reader) (any, error) {
	return execute(ctx, q)
}
