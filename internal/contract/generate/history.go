// SPDX-License-Identifier: AGPL-3.0-or-later

package main

// These authenticated projections intentionally have different capabilities
// from the live server. Describe only what a caller can actually observe.
const (
	deliveryPath = "/api/notifications/deliveries"
	notesPath    = "/api/system/release-notes"
	changesPath  = "/api/system/changelog"
)

func recordedStates() []string { return []string{"retrying", "held", "sent", "failed"} }

func historySchemas(schemas object) {
	// Never import the provider's delivery model. Its destination, subject,
	// payload, failure details and retry capabilities do not exist here.
	fields := object{
		"id":              object{"type": "integer", "minimum": 1},
		"state":           object{"type": "string", "enum": recordedStates()},
		"attempts":        object{"type": "integer", "minimum": 0},
		"created_at":      object{"type": "number"},
		"updated_at":      object{"type": "number"},
		"next_attempt_at": object{"anyOf": []any{object{"type": "number"}, object{"type": "null"}}},
		"held_for":        object{"anyOf": []any{object{"type": "string", "enum": []string{"quiet", "flood", "summary"}}, object{"type": "null"}}},
		"can_retry":       object{"type": "boolean", "const": false},
	}
	schemas["RecordedDelivery"] = object{
		"type": "object", "properties": fields, "additionalProperties": false,
		"required": []string{"id", "state", "attempts", "created_at", "updated_at", "next_attempt_at", "held_for", "can_retry"},
	}
	counts := object{}
	for _, k := range recordedStates() {
		counts[k] = object{"type": "integer", "minimum": 0}
	}
	schemas["RecordedDeliveryHistory"] = object{
		"type": "object", "additionalProperties": false, "required": []string{"snapshot", "items", "counts"},
		"properties": object{
			"snapshot": object{"type": "boolean", "const": true},
			"items":    object{"type": "array", "maxItems": 500, "items": object{"$ref": "#/components/schemas/RecordedDelivery"}},
			"counts": object{"type": "object", "properties": counts, "required": recordedStates(), "additionalProperties": false,
				"description": "Totals from the entire captured ledger, not just this filtered page."},
		},
	}
	changelog := schemas["ChangelogOut"].(object)
	changelog["properties"].(object)["current_version"] = object{"type": "string", "const": "4.3.0", "description": "Upstream package version, not the viewer version."}
	release := schemas["ReleaseNotesOut"].(object)
	release["properties"].(object)["url"] = object{"type": "string", "const": "", "description": "No external lookup or release link."}
	release["required"] = []string{"version", "available", "entry", "url", "reason"}
}

func historyOperation(path string, op object) {
	if path != deliveryPath && path != changesPath && path != notesPath {
		return
	}
	// This credential is an operator of the snapshot only. Do not claim
	// that the viewer can read live server settings or update a machine.
	op["x-noust-upstream-permission"] = op["x-noust-permission"]
	delete(op, "x-noust-permission")
	op["x-noust-go-authority"] = "authenticated local snapshot viewer"
	responses := op["responses"].(object)
	ok := responses["200"].(object)
	header, value := "X-Noust-Notes-Source", "bundled-upstream"
	if path == deliveryPath {
		header, value = "X-Noust-Notification-Source", "snapshot"
		ok["content"].(object)["application/json"].(object)["schema"] = object{"$ref": "#/components/schemas/RecordedDeliveryHistory"}
		for _, raw := range op["parameters"].([]any) {
			p := raw.(object)
			switch p["name"] {
			case "state":
				p["schema"] = object{"type": "string", "enum": recordedStates()}
			case "channel":
				p["description"] = "Exact instance label, used only to narrow the results. Channel names are never returned."
				p["schema"] = object{"type": "string", "pattern": "^[a-z][a-z0-9_-]{0,31}$"}
			}
		}
	}
	ok["headers"] = object{header: object{"required": true, "schema": object{"type": "string", "const": value}}}
	for _, code := range []string{"400", "401", "422", "503"} {
		responses[code] = responses["default"]
	}
}
