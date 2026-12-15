// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import "sort"

const (
	sourceOptionsPath = "/api/apps/{domain}/source-options"
	schedulePath      = "/api/apps/{domain}/update-schedule"
	receiptsPath      = "/api/apps/{domain}/webhook/received"
)

// Model only allowlisted values that can leave the snapshot. In particular,
// the two settings reads cannot populate an editor or be round-tripped.
func triggerSchemas(schemas object) {
	closed := func(fields object) object {
		names := make([]string, 0, len(fields))
		for k := range fields {
			names = append(names, k)
		}
		sort.Strings(names)
		return object{"type": "object", "properties": fields, "required": names, "additionalProperties": false}
	}
	withheld := object{"type": "null"}
	optional := func(field object) object { return object{"anyOf": []any{field, withheld}} }
	oneOf := func(choices ...string) object { return object{"type": "string", "enum": choices} }
	settings := func(fields object) object {
		fields["snapshot"] = object{"type": "boolean", "const": true}
		fields["editable"] = object{"type": "boolean", "const": false}
		fields["domain"] = object{"type": "string"}
		return closed(fields)
	}
	boolean := object{"type": "boolean"}
	id := object{"type": "integer", "minimum": 1, "maximum": 9007199254740991}
	stamp := object{"type": "string", "maxLength": 32}
	schemas["CapturedSourceOptions"] = settings(object{
		"submodules": boolean, "shallow": boolean, "skip_markers": boolean, "customised": boolean,
		"lfs":              oneOf("auto", "on", "off"),
		"watch_path_count": object{"type": "integer", "minimum": 0, "maximum": 100},
		"watch_paths":      object{"description": "Null means patterns were withheld. An empty array means there are none.", "anyOf": []any{withheld, object{"type": "array", "maxItems": 0}}},
	})
	schemas["CapturedUpdateSchedule"] = settings(object{
		"scheduled": boolean, "enabled": boolean, "backup_first": boolean, "only_if_new": boolean,
		"calendar": optional(object{"type": "string", "maxLength": 128}),
		"next_run": withheld, "last_detail": withheld, "last_run_at": optional(stamp),
		"last_outcome":       optional(oneOf("updated", "nothing_new", "held", "backup_failed", "failed")),
		"last_deployment_id": optional(id),
		"aliases":            closed(object{"hourly": object{"type": "string"}, "daily": object{"type": "string"}, "weekly": object{"type": "string"}, "monthly": object{"type": "string"}}),
	})
	schemas["CapturedWebhookReceipt"] = closed(object{
		"id": id, "count": id, "received_at": stamp,
		"provider": optional(oneOf("github", "github-app", "gitlab", "gitea", "forgejo", "gogs", "bitbucket")),
		"event":    optional(oneOf("push", "ping", "pull_request", "release", "tag_push", "merge_request", "repo:push", "Push Hook", "Tag Push Hook", "Merge Request Hook")),
		"outcome":  oneOf("deploy_started", "preview_started", "ping", "ignored_branch", "ignored_tag", "ignored_event", "ignored_pull_request", "ignored_skip", "ignored_paths", "ignored_paused", "ignored_frozen", "duplicate", "bad_signature", "locked", "queue_full"),
		"branch":   withheld, "detail": withheld, "job_id": withheld, "delivery_id": withheld,
	})
	schemas["CapturedWebhookReceipts"] = closed(object{
		"domain": object{"type": "string"},
		"items":  object{"type": "array", "maxItems": 100, "items": object{"$ref": "#/components/schemas/CapturedWebhookReceipt"}},
		"total":  object{"type": "integer", "minimum": 0, "maximum": 100, "description": "Number of returned rows, not the sum of folded events."},
	})
}

func triggerOperation(path string, op object) {
	schema := ""
	switch path {
	case sourceOptionsPath:
		schema = "CapturedSourceOptions"
	case schedulePath:
		schema = "CapturedUpdateSchedule"
	case receiptsPath:
		schema = "CapturedWebhookReceipts"
	default:
		return
	}
	if path != receiptsPath {
		op["parameters"] = append(op["parameters"].([]any), object{
			"in": "query", "name": "snapshot", "required": true,
			"description": "Pass snapshot=1 exactly once. Omission keeps this live editor route unavailable.",
			"schema":      object{"type": "string", "const": "1"},
		})
	}
	op["x-noust-upstream-permission"] = op["x-noust-permission"]
	delete(op, "x-noust-permission")
	op["x-noust-go-authority"] = "authenticated local snapshot viewer"
	ok := op["responses"].(object)["200"].(object)
	ok["headers"] = object{"X-Noust-App-Trigger-Source": object{"required": true, "schema": object{"type": "string", "const": "snapshot"}}}
	ok["content"].(object)["application/json"].(object)["schema"] = object{"$ref": "#/components/schemas/" + schema}
}
