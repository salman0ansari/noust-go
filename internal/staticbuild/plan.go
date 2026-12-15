// SPDX-License-Identifier: AGPL-3.0-or-later

package staticbuild

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
)

const Version = "noust-static-artifact/v1"

const (
	Ready    = "ready"
	External = "external_steps_required"
)

var (
	ErrRoot     = errors.New("expected a detached private /tmp tree")
	ErrArtifact = errors.New("selected output is not a verified static sample")
	ErrExternal = errors.New("effective build needs external steps; no output was prepared")
	ErrReview   = errors.New("artifact differs from the exact reviewed plan")
	ErrPlatform = errors.New("static artifact preparation requires Linux")
	hex256      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Artifact is the release-format tree fingerprint and independently
// verified index. It is an observation of bytes, not a publisher signature.
type Artifact struct {
	TreeSHA256  string `json:"tree_sha256"`
	IndexSHA256 string `json:"index_sha256"`
	Files       int    `json:"files"`
	Bytes       int    `json:"bytes"`
}

// Plan binds the selected, normalized build block and captured output.
// Full raw documents, arguments, and absolute paths are never in the report.
type Plan struct {
	Schema         string    `json:"schema"`
	Status         string    `json:"status"`
	Source         string    `json:"source"`
	Document       string    `json:"document,omitempty"`
	DocumentSHA256 string    `json:"document_sha256,omitempty"`
	BuildSHA256    string    `json:"build_sha256"`
	Base           string    `json:"base_directory"`
	Publish        string    `json:"publish_directory,omitempty"`
	Output         string    `json:"output_directory,omitempty"`
	Runtime        string    `json:"runtime,omitempty"`
	Cache          *bool     `json:"cache"`
	Timeout        *int      `json:"timeout"`
	Declared       []string  `json:"declared_keys"`
	Required       []string  `json:"external_steps"`
	Artifact       *Artifact `json:"artifact,omitempty"`
	ReviewSHA256   string    `json:"review_sha256"`
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func planDigest(p Plan) string {
	p.ReviewSHA256 = ""
	raw, _ := json.Marshal(p) // only fixed concrete fields
	return digest(append([]byte("noust/static-build-plan/v1\x00"), raw...))
}

func ValidDigest(s string) bool { return hex256.MatchString(s) }
