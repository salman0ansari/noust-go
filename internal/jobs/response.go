// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package jobs

import (
	"strings"

	"github.com/salman0ansari/noust-go/internal/state"
)

// Keep the JobResponse wire shape, even where the operator's snapshot
// deliberately withholds private data or cannot report live queue state.
type JobListResponse struct {
	Jobs   []JobResponse `json:"jobs"`
	Total  int           `json:"total"`
	Active int           `json:"active"`
}

type JobResponse struct {
	ID                  string            `json:"id"`
	Type                string            `json:"type"`
	Name                string            `json:"name"`
	Description         string            `json:"description"`
	Status              string            `json:"status"`
	Progress            int               `json:"progress"`
	TotalSteps          int               `json:"total_steps"`
	CurrentStep         string            `json:"current_step"`
	CurrentStepCoded    *CodedText        `json:"current_step_coded"`
	CreatedAt           string            `json:"created_at"`
	StartedAt           *string           `json:"started_at"`
	CompletedAt         *string           `json:"completed_at"`
	Result              map[string]int64  `json:"result"`
	Error               *string           `json:"error"`
	ErrorCoded          *CodedText        `json:"error_coded"`
	ErrorOutput         *string           `json:"error_output"`
	Logs                []struct{}        `json:"logs"`
	Metadata            map[string]string `json:"metadata"`
	Title               CodedText         `json:"title"`
	Actor               *string           `json:"actor"`
	DeploymentID        *int64            `json:"deployment_id"`
	State               string            `json:"state"`
	QueuePosition       *int              `json:"queue_position"`
	WaitingFor          *string           `json:"waiting_for"`
	Cancellable         bool              `json:"cancellable"`
	CancelBlockedReason *string           `json:"cancel_blocked_reason"`
	CancelRequested     bool              `json:"cancel_requested"`
}

type CodedText struct {
	Code   string            `json:"code"`
	Params map[string]string `json:"params"`
}

func response(j state.JobRecord) JobResponse {
	out := JobResponse{
		ID: j.ID, Type: j.Type, Status: j.Status, State: state.JobState(j.Status),
		Progress: j.Progress, TotalSteps: j.TotalSteps, DeploymentID: j.DeploymentID,
		CreatedAt: j.CreatedAt, StartedAt: j.StartedAt, CompletedAt: j.CompletedAt,
		Metadata: map[string]string{}, Logs: []struct{}{},
	}
	if j.DeploymentID != nil {
		out.Result = map[string]int64{"deployment_id": *j.DeploymentID}
	}
	if j.Domain != "" {
		out.Metadata["domain"] = j.Domain
	}
	if j.Status == "pending" || j.Status == "running" {
		out.CurrentStep = "Snapshot only; live progress is unavailable"
	}
	if _, ok := titles[j.Type]; !ok {
		// The type column is open text. Don't echo unrecognized values.
		out.Type = "custom"
	}
	out.Name, out.Title = title(out.Type, j.Domain)
	return out
}

// The subset of core/job_titles.py and core/server_text.py derivable
// from type and domain alone. Never parse a database name, command,
// destination or other private subject back out of a stored name.
type wording struct{ code, text string }
type pair struct{ general, app wording }

func general(code, text string) pair {
	return pair{general: wording{code, text}}
}

func forApp(kind, fallback, specific string) pair {
	return pair{wording{kind + "_any", fallback}, wording{kind, specific}}
}

var titles = map[string]pair{
	"deploy":              forApp("deploy", "Deploy an application", "Deploy {domain}"),
	"update":              forApp("update", "Update an application", "Update {domain}"),
	"backup":              forApp("backup", "Back up an application", "Back up {domain}"),
	"restore":             forApp("restore", "Restore a backup", "Restore a backup into {domain}"),
	"rollback":            forApp("rollback", "Roll back an application", "Roll back {domain}"),
	"push":                general("push_any", "Send a backup to its destination"),
	"cert_create":         forApp("cert_create", "Get a certificate", "Get a certificate for {domain}"),
	"cert_renew":          {wording{"cert_renew_all", "Renew the certificates that are due"}, wording{"cert_renew", "Renew the certificate of {domain}"}},
	"service_action":      general("service_action", "Restart services"),
	"site_action":         general("site_action", "Change a site"),
	"delete":              forApp("delete", "Delete an application", "Delete {domain}"),
	"migrate":             forApp("migrate", "Move an application onto the release layout", "Move {domain} onto the release layout"),
	"zero_downtime":       forApp("zero_downtime", "Change zero-downtime activation", "Change zero-downtime activation for {domain}"),
	"sandbox_test":        forApp("sandbox_test", "Try an application in the build sandbox", "Try {domain} in the build sandbox"),
	"identity_migrate":    forApp("identity_migrate", "Give an application its own system account", "Give {domain} its own system account"),
	"cloudflared_install": general("cloudflared_install", "Install cloudflared"),
	"hardening":           forApp("hardening", "Change the sandbox of an application", "Change the sandbox of {domain}"),
	"tuning":              forApp("tuning", "Tune an application", "Tune {domain}"),
	"disk":                forApp("disk", "Measure the disk use of an application", "Measure the disk use of {domain}"),
	"replicas":            forApp("replicas", "Change the copies of an application", "Change the copies of {domain}"),
	"os_refresh":          general("os_refresh", "Refresh the package lists"),
	"os_update":           general("os_update", "Update the system"),
	"cleanup":             general("cleanup", "Clean up the server"),
	"swap":                general("swap", "Change the swap file"),
	"disk_scan":           general("disk_scan", "Measure what takes disk space"),
	"server_action":       general("server_action", "Run a server task"),
	"server_security":     general("server_security", "Run a security task"),
	"database":            {wording{"database", "Run a database task"}, wording{"database_of_app", "Work on a database of {domain}"}},
	"fleet":               general("fleet", "Run an action across the fleet"),
	"node_enroll":         general("node_enroll_any", "Enroll a server"),
	"node_provision":      general("node_provision_any", "Create a server"),
	"self_update":         general("self_update", "Update Noust"),
	"app_exec":            forApp("app_exec", "Run a command in an application", "Run a command in {domain}"),
	"manifest":            general("manifest", "Apply a manifest"),
	"custom":              {wording{"custom", "Run a task"}, wording{"custom_of_app", "Run a task for {domain}"}},
}

func title(kind, domain string) (string, CodedText) {
	options := titles[kind]
	chosen := options.general
	params := map[string]string{}
	switch {
	case kind == "cert_create" && domain == "acme":
		chosen = wording{"cert_acme_account", "Register the ACME account"}
	case kind == "cert_renew" && domain == "all":
		// The sentinel "all" means every certificate that is due.
	case domain != "" && options.app.code != "":
		chosen = options.app
		params["domain"] = domain
	}
	return strings.ReplaceAll(chosen.text, "{domain}", domain),
		CodedText{Code: "jobs.title." + chosen.code, Params: params}
}
