// SPDX-License-Identifier: AGPL-3.0-or-later

// Package contract publishes only the implemented snapshot API surface.
package contract

import (
	_ "embed"
	"net/http"
)

//go:generate go run ./generate

//go:embed openapi.json
var schema []byte

// Serve is mounted behind the same credential and version gate as other reads.
func Serve(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(schema)
}
