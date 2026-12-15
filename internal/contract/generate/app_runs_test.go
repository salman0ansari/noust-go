// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/salman0ansari/noust-go/internal/state"
)

func TestRecordedAppRunsContract(t *testing.T) {
	raw, _ := render(read("../../../panel/openapi.json"))
	doc := parse(raw)
	paths := doc["paths"].(object)
	methods := paths[appRunsPath].(object)
	op := methods["get"].(object)
	if len(methods) != 1 || op["security"] != nil || op["x-noust-permission"] != nil ||
		op["x-noust-upstream-permission"] != "apps.read" || op["x-noust-go-mode"] != "snapshot" ||
		op["x-noust-go-authority"] != "authenticated local snapshot viewer" || len(op["parameters"].([]any)) != 1 {
		t.Fatal("expected one protected read with no extra controls")
	}
	responses := op["responses"].(object)
	for _, code := range []string{"200", "400", "404", "503", "default"} {
		ref := responses[code].(object)["content"].(object)["application/json"].(object)["schema"].(object)["$ref"]
		want := "#/components/schemas/ErrorResponse"
		if code == "200" {
			want = "#/components/schemas/RecordedAppRuns"
		}
		if ref != want {
			t.Fatalf("wrong %s schema", code)
		}
	}
	source := responses["200"].(object)["headers"].(object)["X-Noust-App-Runs-Source"].(object)
	if source["required"] != true || source["schema"].(object)["const"] != "snapshot" {
		t.Fatal("missing snapshot provenance")
	}
	schemas := doc["components"].(object)["schemas"].(object)
	model := schemas["RecordedAppRuns"].(object)
	fields := model["properties"].(object)
	required := model["required"].([]any)
	body, err := json.Marshal(state.AppRuns{})
	if err != nil {
		t.Fatal(err)
	}
	keys := parse(body)
	if schemas["AppRunsResponse"] != nil || len(fields) != 4 || len(required) != 4 || len(keys) != 4 ||
		model["additionalProperties"] != false || fields["image"].(object)["type"] != "null" || keys["image"] != nil {
		t.Fatal("registry data or an extra field could be exposed")
	}
	for _, key := range []string{"domain", "form", "via", "image"} {
		if _, ok := keys[key]; !ok || !slices.Contains(required, any(key)) || fields[key] == nil {
			t.Fatalf("required %s missing", key)
		}
	}
	variants := fields["via"].(object)["anyOf"].([]any)
	if !reflect.DeepEqual(variants[0].(object)["enum"], []any{"compose", "dockerfile", "railpack", "image"}) ||
		variants[1].(object)["type"] != "null" || len(model["oneOf"].([]any)) != 2 {
		t.Fatal("run methods drifted")
	}
}
