// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

// Command generate derives the viewer schema and the explicit gap ledger
// from the checked-in Noust 4.3 OpenAPI. No server, credentials or network.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/salman0ansari/noust-go/internal/gate"
)

type object = map[string]any

type entry struct {
	Mode, Note string
	Public     bool
}

func coverage() map[string]entry {
	routes := map[string]entry{}
	add := func(method, mode string, public bool, note string, paths ...string) {
		for _, path := range paths {
			key := method + " /api/" + path
			if _, ok := routes[key]; ok {
				panic("duplicate operation: " + key)
			}
			routes[key] = entry{mode, note, public}
		}
	}
	add("GET", "snapshot", false, "Whole-inventory view; no service probes, secrets or commands.", "apps", "apps/{domain}")
	add("GET", "snapshot-opt-in", false, "Requires snapshot=1. Read-only source options; no pattern strings or write capability.", "apps/{domain}/source-options")
	add("GET", "snapshot-opt-in", false, "Requires snapshot=1. Saved intent, not timer status. No next run, execution or live editor.", "apps/{domain}/update-schedule")
	add("GET", "snapshot", false, "Recorded run form only. No process check, image reference, release lookup or container access.", "apps/{domain}/runs")
	add("GET", "snapshot", false, "Captured inbound outcomes only. No IDs from providers, branch, message, job ID, replay or hook execution.", "apps/{domain}/webhook/received")
	add("GET", "snapshot", false, "Tags as captured, with application ownership filters only where supported.", "tags", "apps/{domain}/tags")
	add("GET", "snapshot", false, "Redacted history; no logs, live checks, rollback or webhook execution.", "deployments", "deployments/{deployment_id}", "apps/{domain}/webhook/deliveries")
	add("GET", "snapshot", false, "User-independent organization metadata; no account memberships or authorization decisions.", "teams", "teams/mine", "teams/{team}", "teams/{team}/projects", "teams/{team}/projects/{project}/environments", "projects", "environments")
	add("GET", "snapshot", false, "Captured role metadata, never permission to perform an action.", "auth/roles")
	add("GET", "snapshot", false, "Redacted job history. Active means pending or running at snapshot time, not live progress.", "jobs", "jobs/active", "jobs/{job_id}")
	add("GET", "snapshot", false, "Recorded delivery state, attempts and timestamps only. No channel details, message, error, send, retry or sweep.", "notifications/deliveries")
	add("GET", "reference", false, "Bundled upstream changelog, newest first. No live version or update check.", "system/changelog")
	add("GET", "reference", false, "Exact bundled version only. Other versions are unavailable; no release URL or network lookup.", "system/release-notes")
	add("GET", "reference", false, "4.3 display metadata; does not enable deployers or role changes.", "apps/types", "teams/roles")
	add("GET", "viewer", true, "Viewer capabilities only; no production sign-in configuration.", "auth/oidc/providers", "auth/sign-in/appearance", "auth/session")
	add("POST", "viewer", true, "Issue a memory-only browser session using the separate viewer token. No account or MFA sign-in.", "auth/login")
	add("GET", "viewer", false, "Inspect this viewer's ephemeral credential or sessions only.", "auth/verify", "auth/sessions")
	add("POST", "viewer", false, "Revoke the current viewer session. Cookie and bearer sessions require X-Noust-CSRF.", "auth/logout")
	add("DELETE", "viewer", false, "Sign out one other live session of this local viewer by its displayed 12-lowercase-hex prefix. Requires an issued session and CSRF; no production account or token changes.", "auth/sessions/{sid_prefix}")
	add("POST", "viewer", false, "Sign out other live sessions of this local viewer without ending the caller. Requires an issued session and CSRF; no production account or token changes.", "auth/sessions/revoke-others")
	add("GET", "discovery", false, "This restricted interface. Original upstream operations are not all available.", "openapi.json")
	return routes
}

func parse(data []byte) object {
	var x object
	if err := json.Unmarshal(data, &x); err != nil {
		panic(err)
	}
	return x
}

// Do not carry descriptions of production side effects, credentials or
// application capabilities into the read-only viewer's OpenAPI.
func narrowSchemas(doc object) {
	schemas := doc["components"].(object)["schemas"].(object)
	historySchemas(schemas)
	triggerSchemas(schemas)
	appRunsSchema(schemas)
	schemas["LoginRequest"] = object{
		"type": "object", "properties": object{
			"token":  object{"type": "string", "maxLength": 512, "writeOnly": true},
			"bearer": object{"type": "boolean", "default": false},
		}, "required": []string{"token"}, "additionalProperties": false,
	}
	schemas["SessionInfo"].(object)["properties"].(object)["csrf_cookie"].(object)["default"] = "noust_go_csrf"
	schemas["RevokedResponse"] = object{
		"type": "object", "required": []string{"success", "revoked"}, "additionalProperties": false,
		"properties": object{"success": object{"type": "boolean"}, "revoked": sessionPrefixSchema()},
	}
	selected := object{}
	var visit func(any)
	visit = func(value any) {
		switch current := value.(type) {
		case object:
			if ref, ok := current["$ref"].(string); ok {
				name, standard := strings.CutPrefix(ref, "#/components/schemas/")
				if !standard || schemas[name] == nil {
					panic("unknown component: " + ref)
				}
				if _, done := selected[name]; !done {
					body := schemas[name].(object)
					delete(body, "description")
					selected[name] = body
					visit(body)
				}
			}
			for _, field := range current {
				visit(field)
			}
		case []any:
			for _, field := range current {
				visit(field)
			}
		}
	}
	visit(doc["paths"])
	doc["components"] = object{
		"schemas": selected,
		"securitySchemes": object{
			"viewerToken":         object{"type": "http", "scheme": "bearer"},
			"viewerSession":       object{"type": "apiKey", "in": "cookie", "name": "noust_go_session"},
			"viewerSessionBearer": object{"type": "http", "scheme": "bearer", "description": "A token issued by viewer sign-in, not the raw viewer credential."},
		},
	}
	doc["security"] = []object{{"viewerToken": []string{}}, {"viewerSession": []string{}}}
}

func sessionPrefixSchema() object {
	return object{"type": "string", "minLength": 12, "maxLength": 12, "pattern": "^[0-9a-f]{12}$"}
}

func viewerRevocation(path string, op object) {
	if path != "/api/auth/sessions/{sid_prefix}" && path != "/api/auth/sessions/revoke-others" {
		return
	}
	op["security"] = []object{{"viewerSession": []string{}}, {"viewerSessionBearer": []string{}}}
	params := []object{{
		"in": "header", "name": "X-Noust-CSRF", "required": true,
		"description": "Required for the issued session, including one presented as Bearer.",
		"schema":      object{"type": "string"},
	}}
	if path == "/api/auth/sessions/{sid_prefix}" {
		params = append(params, object{
			"in": "path", "name": "sid_prefix", "required": true,
			"description": "The exact prefix displayed for another active session.", "schema": sessionPrefixSchema(),
		})
	}
	op["parameters"] = params
}

func render(data []byte) (schema, ledger []byte) {
	doc := parse(data)
	info := doc["info"].(object)
	info["title"] = "Noust Go snapshot viewer"
	info["description"] = "Read-only v18 snapshots, separate local viewer credential. Only these operations are available. Use /api or /api/v1. No live services or deployment mutations."
	info["x-noust-version"] = gate.Version
	info["license"] = object{"name": "AGPL-3.0-or-later", "url": "https://www.gnu.org/licenses/agpl-3.0.html"}
	routes := coverage()
	inventory := []string{}
	selected := object{}
	for path, raw := range doc["paths"].(object) {
		operations := raw.(object)
		for method, rawOp := range operations {
			switch method {
			case "get", "post", "put", "patch", "delete", "head", "options", "trace":
			default:
				continue
			}
			key := strings.ToUpper(method) + " " + path
			spec, ok := routes[key]
			if !ok {
				spec.Mode, spec.Note = "unsupported", "Not ported"
			}
			inventory = append(inventory, path+"\t"+strings.ToUpper(method)+"\t"+spec.Mode+"\t"+spec.Note)
			if !ok {
				continue
			}
			delete(routes, key)
			op := rawOp.(object)
			op["description"] = spec.Note
			op["x-noust-go-mode"] = spec.Mode
			if spec.Public {
				op["security"] = []object{}
			}
			responses := op["responses"].(object)
			delete(responses, "422")
			responses["default"] = object{"description": "Request refused", "content": object{"application/json": object{"schema": object{"$ref": "#/components/schemas/ErrorResponse"}}}}
			historyOperation(path, op)
			triggerOperation(path, op)
			appRunsOperation(path, op)
			viewerRevocation(path, op)
			if path == "/api/auth/logout" {
				op["parameters"] = []object{{"in": "header", "name": "X-Noust-CSRF", "description": "Required for a session, including one presented as Bearer.", "schema": object{"type": "string"}}}
			}
			if _, exists := selected[path]; !exists {
				selected[path] = object{}
			}
			selected[path].(object)[method] = op
		}
	}
	if len(routes) > 0 {
		panic(fmt.Sprintf("unknown operations: %v", routes))
	}
	doc["paths"] = selected
	narrowSchemas(doc)
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		panic(err)
	}
	sort.Strings(inventory)
	text := "path\tmethod\tgo_mode\tlimitations\n" + strings.Join(inventory, "\n") + "\n"
	return append(body, '\n'), []byte(text)
}

func read(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	return data
}

func main() {
	check := flag.Bool("check", false, "fail if either generated file is out of date")
	flag.Parse()
	schema, ledger := render(read("../../panel/openapi.json"))
	for name, data := range map[string][]byte{"openapi.json": schema, "../../docs/go-api-coverage.tsv": ledger} {
		if *check {
			if !bytes.Equal(read(name), data) {
				panic("regenerate " + name)
			}
		} else if err := os.WriteFile(name, data, 0644); err != nil {
			panic(err)
		}
	}
}
