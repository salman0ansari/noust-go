// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !cgo

package freshschema

import (
	"context"
	"testing"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

func TestUnavailableWithoutSQLite(t *testing.T) {
	if got, err := Check(context.Background()); err != ErrCheck || got != (Report{}) {
		t.Fatal("reported success without SQLite")
	}
	req := appshape.Creation{Team: "default", Project: "shop", Environment: "production", Domain: "shop.test"}
	if got, err := CheckedTrial(context.Background(), req); err != ErrCheck || got != (Trial{}) {
		t.Fatal("reported successful trial without SQLite")
	}
	req.Domain = "shop.example.test"
	if got, err := CheckedMoveTrial(context.Background(), req); err != ErrCheck || got != (MoveTrial{}) {
		t.Fatal("reported a successful move without SQLite")
	}
}
