// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

// These DTOs mirror src/noust/web/api/{apps,deployments}.py. Keep nullable
// values explicit, including unavailable live data and withheld fields.
// In particular, the API must never serialize the database rows directly.
type AppFilter struct {
	Team, Project, Environment, Tag string
}

type AppList struct {
	Apps  []AppInfo `json:"apps"`
	Total int       `json:"total"`
}

type AppInfo struct {
	// Stored values for CLI inventory; none represents a live service probe.
	StoredStatus string  `json:"-"`
	DeployedAt   *string `json:"-"`
	IsStatic     bool    `json:"-"`
	SSLEnabled   bool    `json:"-"`

	Name               string          `json:"name"`
	Domain             string          `json:"domain"`
	Status             string          `json:"status"`
	Active             bool            `json:"active"`
	Enabled            bool            `json:"enabled"`
	PID                *int            `json:"pid"`
	Uptime             *string         `json:"uptime"`
	Port               *int            `json:"port"`
	ServingPort        *int            `json:"serving_port"`
	AppType            string          `json:"app_type"`
	Path               string          `json:"path"`
	Source             *string         `json:"source"`
	Branch             *string         `json:"branch"`
	FollowTags         *string         `json:"follow_tags"`
	Layout             string          `json:"layout"`
	KeepReleases       int             `json:"keep_releases"`
	BuildCommand       []string        `json:"build_command"`
	StartCommand       *string         `json:"start_command"`
	MemoryMaxMB        *int            `json:"memory_max_mb"`
	CPUQuotaPercent    *int            `json:"cpu_quota_percent"`
	TasksMax           *int            `json:"tasks_max"`
	HealthPath         *string         `json:"health_path"`
	HealthExpect       *string         `json:"health_expect"`
	HealthTimeout      *int            `json:"health_timeout"`
	WebhookEnabled     bool            `json:"webhook_enabled"`
	Unit               *string         `json:"unit"`
	RunAs              *string         `json:"run_as"`
	LastDeployment     *LastDeployment `json:"last_deployment"`
	ZeroDowntime       bool            `json:"zero_downtime"`
	PreviewParent      *string         `json:"preview_parent"`
	BackupBeforeUpdate bool            `json:"backup_before_update"`
	Team               *string         `json:"team"`
	Project            *string         `json:"project"`
	Environment        *string         `json:"environment"`
	Tags               []string        `json:"tags"`
}

type LastDeployment struct {
	ID         int64   `json:"id"`
	Status     string  `json:"status"`
	FinishedAt *string `json:"finished_at"`
	GitCommit  *string `json:"git_commit"`
	Cancelled  bool    `json:"cancelled"`
}

const (
	DefaultPageLimit = 50
	MaxPageLimit     = 200
)

type DeploymentFilter struct {
	Domain, Status, Trigger string
	Limit                   int
	BeforeID                *int64
}

type DeploymentList struct {
	Items        []Deployment `json:"items"`
	Total        int          `json:"total"`
	NextBeforeID *int64       `json:"next_before_id"`
}

type Deployment struct {
	ID                        int64      `json:"id"`
	Domain                    string     `json:"domain"`
	Status                    string     `json:"status"`
	TriggeredBy               string     `json:"triggered_by"`
	StartedBy                 *string    `json:"started_by"`
	GitCommit                 *string    `json:"git_commit"`
	GitBranch                 *string    `json:"git_branch"`
	StartedAt                 *string    `json:"started_at"`
	FinishedAt                *string    `json:"finished_at"`
	DurationS                 *float64   `json:"duration_s"`
	Error                     *string    `json:"error"`
	HasLog                    bool       `json:"has_log"`
	JobID                     *string    `json:"job_id"`
	ReleaseID                 *string    `json:"release_id"`
	CommitMessage             *string    `json:"commit_message"`
	SnapshotBackup            *string    `json:"snapshot_backup"`
	RollbackAvailable         bool       `json:"rollback_available"`
	RollbackUnavailableReason *string    `json:"rollback_unavailable_reason"`
	RollbackMethod            *string    `json:"rollback_method"`
	SchemaChanged             bool       `json:"schema_changed"`
	SchemaChangedBetween      []int64    `json:"schema_changed_between"`
	Hooks                     []struct{} `json:"hooks"`
	Warnings                  *string    `json:"warnings"`
	Cancelled                 bool       `json:"cancelled"`
	CancelledAt               *string    `json:"cancelled_at"`
	CancelledBy               *string    `json:"cancelled_by"`
	CertificateState          *string    `json:"certificate_state"`
	CertificateOutput         *string    `json:"certificate_output"`
}
