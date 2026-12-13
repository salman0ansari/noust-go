// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"reflect"
	"strings"
	"testing"

	"github.com/salman0ansari/noust-go/internal/state"
)

func TestTriggerContractOnlyDescribesRecordedData(t *testing.T) {
	raw, _ := render(read("../../../panel/openapi.json"))
	doc := parse(raw)
	paths := doc["paths"].(object)
	schemas := doc["components"].(object)["schemas"].(object)
	for _, name := range []string{"SourceOptionsResponse", "UpdateScheduleOut", "WebhookReceivedResponse"} {
		if schemas[name] != nil {
			t.Fatalf("live model exposed: %s", name)
		}
	}
	for path, name := range map[string]string{sourceOptionsPath: "CapturedSourceOptions", schedulePath: "CapturedUpdateSchedule", receiptsPath: "CapturedWebhookReceipts"} {
		methods := paths[path].(object)
		op := methods["get"].(object)
		success := op["responses"].(object)["200"].(object)
		response := success["content"].(object)["application/json"].(object)["schema"].(object)
		header := success["headers"].(object)["X-Noust-App-Trigger-Source"].(object)
		if len(methods) != 1 || op["security"] != nil || op["x-noust-permission"] != nil || response["$ref"] != "#/components/schemas/"+name || header["required"] != true || header["schema"].(object)["const"] != "snapshot" {
			t.Fatalf("bad read boundary for %s", path)
		}
		opt := false
		for _, raw := range op["parameters"].([]any) {
			param := raw.(object)
			if param["name"] == "snapshot" {
				if opt || param["required"] != true || param["in"] != "query" || param["schema"].(object)["const"] != "1" {
					t.Fatal("snapshot must be explicit")
				}
				opt = true
			}
		}
		if opt != (path != receiptsPath) || opt != (op["x-noust-go-mode"] == "snapshot-opt-in") {
			t.Fatalf("bad opt-in for %s", name)
		}
	}
	for name, dto := range map[string]any{
		"CapturedSourceOptions":   state.AppSourceOptions{},
		"CapturedUpdateSchedule":  state.AppUpdateSchedule{},
		"CapturedWebhookReceipt":  state.WebhookReceipt{},
		"CapturedWebhookReceipts": state.WebhookReceipts{},
	} {
		schema := schemas[name].(object)
		props := schema["properties"].(object)
		typ := reflect.TypeOf(dto)
		n := typ.NumField()
		for i := 0; i < typ.NumField(); i++ {
			tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
			if tag == "" || props[tag] == nil {
				t.Fatalf("missing %s.%s", name, tag)
			}
		}
		if name == "CapturedSourceOptions" || name == "CapturedUpdateSchedule" {
			n += 2
			if props["snapshot"].(object)["const"] != true || props["editable"].(object)["const"] != false {
				t.Fatal("configured as editor")
			}
		}
		if schema["additionalProperties"] != false || len(props) != n || len(schema["required"].([]any)) != n {
			t.Fatalf("projection %s not closed", name)
		}
	}
	for schema, fields := range map[string][]string{"CapturedWebhookReceipt": {"branch", "detail", "job_id", "delivery_id"}, "CapturedUpdateSchedule": {"last_detail", "next_run"}} {
		for _, key := range fields {
			if schemas[schema].(object)["properties"].(object)[key].(object)["type"] != "null" {
				t.Fatalf("%s.%s may expose untrusted data", schema, key)
			}
		}
	}
}
