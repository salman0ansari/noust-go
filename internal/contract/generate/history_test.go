// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"testing"
)

func TestHistoryContractIsNarrowerThanProduction(t *testing.T) {
	raw, ledger := render(read("../../../panel/openapi.json"))
	doc := parse(raw)
	paths := doc["paths"].(object)
	schemas := doc["components"].(object)["schemas"].(object)
	for _, key := range []string{"DeliveryListResponse", "DeliveryModel", "SweepResponse"} {
		if _, ok := schemas[key]; ok {
			t.Fatalf("production %s leaked", key)
		}
	}
	for _, key := range []string{deliveryPath, notesPath, changesPath} {
		routes := paths[key].(object)
		op := routes["get"].(object)
		if len(routes) != 1 || op["security"] != nil || op["x-noust-permission"] != nil || op["x-noust-upstream-permission"] == nil {
			t.Fatalf("private viewer GET only: %s", key)
		}
		if _, ok := op["responses"].(object)["200"].(object)["headers"].(object); !ok {
			t.Fatalf("missing provenance: %s", key)
		}
	}
	if schemas["ReleaseNotesOut"].(object)["properties"].(object)["url"].(object)["const"] != "" {
		t.Fatal("online notes URL")
	}
	if schemas["RecordedDeliveryHistory"].(object)["properties"].(object)["snapshot"].(object)["const"] != true {
		t.Fatal("missing snapshot label")
	}
	record := schemas["RecordedDelivery"].(object)
	fields := record["properties"].(object)
	if len(fields) != 8 || len(record["required"].([]any)) != 8 || record["additionalProperties"] != false || fields["can_retry"].(object)["const"] != false {
		t.Fatal("delivery projection must be a strict non-retryable allowlist")
	}
	for _, name := range []string{"id", "state", "attempts", "created_at", "updated_at", "next_attempt_at", "held_for", "can_retry"} {
		if fields[name] == nil {
			t.Fatalf("delivery metadata missing %s", name)
		}
	}
	for _, path := range []string{"/api/notifications/deliveries/sweep", "/api/notifications/deliveries/{delivery_id}/retry", "/api/system/update"} {
		if paths[path] != nil {
			t.Fatalf("unexpected live route %s", path)
		}
	}
	for mode, want := range map[string]int{"snapshot": 20, "snapshot-opt-in": 2, "viewer": 7, "reference": 4, "discovery": 1, "unsupported": 1223} {
		if got := bytes.Count(ledger, []byte("\t"+mode+"\t")); got != want {
			t.Fatalf("%s: got %d, want %d", mode, got, want)
		}
	}
}
