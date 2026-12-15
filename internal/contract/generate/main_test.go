// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"testing"
)

func TestGeneratedContractMatchesPythonInventory(t *testing.T) {
	schema, ledger := render(read("../../../panel/openapi.json"))
	if !bytes.Equal(schema, read("../openapi.json")) || !bytes.Equal(ledger, read("../../../docs/go-api-coverage.tsv")) {
		t.Fatal("run go generate ./internal/contract and review changes")
	}
	if rows := bytes.Count(ledger, []byte("\n")) - 1; rows != 1257 {
		t.Fatalf("upstream changed: review %d operations", rows)
	}
}
