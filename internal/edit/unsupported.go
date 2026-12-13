//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package edit

import (
	"context"
	"fmt"
	"io"
)

func (DemoPin) Owners(context.Context) (DemoOwners, error) { return DemoOwners{}, errDemo }

func (DemoPin) StaticOwners(context.Context) (StaticOwners, error) { return StaticOwners{}, errDemo }

func execute(context.Context, request) (report, error) { return report{}, errPath }

func rehearsal(_ context.Context, _, _ string, _, stderr io.Writer) int {
	fmt.Fprintln(stderr, "Schema rehearsal requires an ordinary Linux account.")
	return 1
}
