// SPDX-License-Identifier: AGPL-3.0-or-later

package main

const appRunsPath = "/api/apps/{domain}/runs"

// The snapshot contains configuration, not an active image or a machine.
// Keep the names expected by the bundled overview, but never import the
// production response model which permits a private image reference.
func appRunsSchema(schemas object) {
	schemas["RecordedAppRuns"] = object{
		"type": "object", "additionalProperties": false,
		"required": []string{"domain", "form", "via", "image"},
		"properties": object{
			"domain": object{"type": "string", "maxLength": 253},
			"form":   object{"type": "string", "enum": []string{"server", "container"}},
			"via": object{"anyOf": []any{
				object{"type": "string", "enum": []string{"compose", "dockerfile", "railpack", "image"}},
				object{"type": "null"},
			}},
			"image": object{"type": "null", "description": "Always withheld, including for registry-backed applications."},
		},
		"oneOf": []any{
			object{"properties": object{"form": object{"const": "server"}, "via": object{"type": "null"}}},
			object{"properties": object{"form": object{"const": "container"}, "via": object{"type": "string"}}},
		},
	}
}

func appRunsOperation(path string, op object) {
	if path != appRunsPath {
		return
	}
	op["summary"] = "Read the recorded application run form"
	op["x-noust-upstream-permission"] = op["x-noust-permission"]
	delete(op, "x-noust-permission")
	op["x-noust-go-authority"] = "authenticated local snapshot viewer"
	responses := op["responses"].(object)
	ok := responses["200"].(object)
	ok["headers"] = object{"X-Noust-App-Runs-Source": object{"required": true, "schema": object{"type": "string", "const": "snapshot"}}}
	ok["content"].(object)["application/json"].(object)["schema"] = object{"$ref": "#/components/schemas/RecordedAppRuns"}
	for status, note := range map[string]string{
		"400": "Invalid application name or no run form for an adopted or unknown app.",
		"404": "No application with this primary name.",
		"503": "Snapshot ownership or stored configuration could not be verified.",
	} {
		responses[status] = object{"description": note, "content": responses["default"].(object)["content"]}
	}
}
