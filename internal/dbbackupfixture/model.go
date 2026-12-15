// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package dbbackupfixture verifies a small detached pg_dump subset and
// rehearses its logical data in an anonymous, isolated SQLite database.
// No script, command, database pathname or connection URL is input.
package dbbackupfixture

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	SourceSchema  = "noust-pg-backup-fixture/v1"
	PlanSchema    = "noust-pg-backup-check/v1"
	ReceiptSchema = "noust-pg-copy-rehearsal/v1"
	DatabaseName  = "noust_fixture"
	MaxStored     = 512 << 10
	MaxExpanded   = 1 << 20
	MaxSnapshot   = 1 << 20
	MaxRows       = 512
	MaxLabel      = 256
)

var (
	ErrRoot     = errors.New("expected a new or sealed synthetic directory beneath an owned private /tmp parent")
	ErrMetadata = errors.New("expected complete canonical synthetic backup metadata")
	ErrEvidence = errors.New("dump differs from its declared checksum or byte count")
	ErrCodec    = errors.New("dump has invalid, ambiguous or out-of-bounds compression")
	ErrFormat   = errors.New("dump is not in the offline PostgreSQL plain-format fixture subset")
	ErrShape    = errors.New("expected PostgreSQL dump header and completion trailer")
	ErrProfile  = errors.New("dump is not the supported single-table synthetic COPY fixture")
	ErrReview   = errors.New("existing review does not match the exact checked fixture")
	ErrRestore  = errors.New("disposable logical restore rehearsal did not complete")
	hex256      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type Metadata struct {
	Schema        string `json:"schema"`
	Engine        string `json:"engine"`
	Database      string `json:"database"`
	Origin        string `json:"origin"`
	Stamp         string `json:"stamp"`
	FileName      string `json:"file_name"`
	Compression   string `json:"compression"`
	StoredBytes   int    `json:"stored_bytes"`
	StoredSHA256  string `json:"stored_sha256"`
	ExpandedBytes int    `json:"expanded_bytes"`
	Rows          int    `json:"rows"`
}

func ValidDigest(hex string) bool { return hex256.MatchString(hex) }

func (m Metadata) check() error {
	if m.Schema != SourceSchema || m.Engine != "postgresql" || m.Database != DatabaseName ||
		m.StoredBytes < 1 || m.StoredBytes > MaxStored || m.ExpandedBytes < 1 || m.ExpandedBytes > MaxExpanded ||
		m.Rows < 0 || m.Rows > MaxRows || !ValidDigest(m.StoredSHA256) || m.StoredSHA256 == strings.Repeat("0", 64) {
		return ErrMetadata
	}
	stamp, err := time.Parse("20060102_150405", m.Stamp)
	if err != nil || stamp.Year() < 1 || stamp.Format("20060102_150405") != m.Stamp {
		return ErrMetadata
	}
	switch m.Origin {
	case "unknown", "manual", "scheduled", "safety":
	default:
		return ErrMetadata
	}
	name := DatabaseName + "_" + m.Stamp + ".sql"
	switch m.Compression {
	case "plain":
		if m.StoredBytes != m.ExpandedBytes {
			return ErrMetadata
		}
	case "gzip":
		name += ".gz"
	default:
		return ErrMetadata
	}
	if m.FileName != name {
		return ErrMetadata
	}
	return nil
}

type Row struct {
	ID    int     `json:"id"`
	Label *string `json:"label"`
}

// Plan is exact, current consistency evidence. It neither authenticates
// the backup producer nor says that PostgreSQL has restored this backup.
type Plan struct {
	Schema       string   `json:"schema"`
	Method       string   `json:"method"`
	Metadata     Metadata `json:"metadata"`
	PlainSHA256  string   `json:"plain_sha256"`
	RowsSHA256   string   `json:"rows_sha256"`
	ReviewSHA256 string   `json:"review_sha256"`
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func structuredDigest(scope string, v any) string {
	b, _ := json.Marshal(v)
	return digest(append([]byte(scope+"\x00"), b...))
}

func rowDigest(rows []Row) string { return structuredDigest("noust/pg-fixture-rows/v1", rows) }

const checkMethod = "plain_pg_dump_header_trailer_and_typed_copy"

func (p Plan) seal() string {
	p.ReviewSHA256 = ""
	return structuredDigest("noust/pg-fixture-review/v1", p)
}

func (p Plan) valid() bool {
	return p.Schema == PlanSchema && p.Method == checkMethod && p.Metadata.check() == nil &&
		ValidDigest(p.PlainSHA256) && ValidDigest(p.RowsSHA256) && p.ReviewSHA256 == p.seal() &&
		(p.Metadata.Compression != "plain" || p.PlainSHA256 == p.Metadata.StoredSHA256)
}

// Receipt proves a read-back through fixed SQL and binds the resulting
// small SQLite image. A read-back of the receipt never loads SQLite bytes
// from disk into an engine. No Postgres engine was started or addressed.
type Receipt struct {
	Schema         string `json:"schema"`
	Method         string `json:"method"`
	Plan           Plan   `json:"plan"`
	SnapshotBytes  int    `json:"snapshot_bytes"`
	SnapshotSHA256 string `json:"snapshot_sha256"`
	RootSHA256     string `json:"private_root_sha256"`
	ReceiptSHA256  string `json:"receipt_sha256"`
}

const restoreMethod = "isolated_sqlite_typed_copy_rehearsal"

func (p Receipt) seal() string {
	p.ReceiptSHA256 = ""
	return structuredDigest("noust/pg-fixture-receipt/v1", p)
}
