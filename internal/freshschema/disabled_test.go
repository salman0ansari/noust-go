// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !cgo

package freshschema

import (
	"context"
	"testing"
)

func TestUnavailableWithoutSQLite(t *testing.T) {
	if got, err := Check(context.Background()); err != ErrCheck || got != (Report{}) {
		t.Fatal("reported success without SQLite")
	}
}
