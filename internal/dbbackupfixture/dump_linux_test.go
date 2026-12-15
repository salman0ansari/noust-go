// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux && cgo

package dbbackupfixture

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestPinnedPostgreSQLBackupVerification(t *testing.T) {
	var fixture struct {
		Cases []struct {
			Name, Compression, Checksum, Stricter string
			GoError                               string `json:"go_error"`
			SizeDelta                             int    `json:"size_delta"`
			Expanded, Count                       int
			Rows                                  []Row
			Stored                                []byte
			Python                                struct {
				OK                  bool
				Method              string
				ObservedSize        int    `json:"observed_size"`
				DetectedPlainFormat string `json:"detected_plain_format"`
			}
		}
		ReferenceRestore map[string]struct {
			OK           bool
			Trace        []string
			DatabaseLeft bool `json:"database_left"`
		} `json:"reference_restore"`
	}
	raw, err := os.ReadFile("testdata/cases.json")
	mustDB(t, err)
	mustDB(t, json.Unmarshal(raw, &fixture))
	if len(fixture.Cases) != 30 {
		t.Fatal("unexpected reference coverage")
	}
	goErrors := map[string]error{"codec": ErrCodec, "evidence": ErrEvidence, "format": ErrFormat,
		"metadata": ErrMetadata, "profile": ErrProfile, "shape": ErrShape}
	for _, row := range fixture.Cases {
		t.Run(row.Name, func(t *testing.T) {
			m := Metadata{Schema: SourceSchema, Engine: "postgresql", Database: DatabaseName,
				Origin: "manual", Stamp: seedStamp, FileName: DatabaseName + "_" + seedStamp + ".sql",
				Compression: row.Compression, StoredBytes: len(row.Stored) + row.SizeDelta,
				StoredSHA256: digest(row.Stored), ExpandedBytes: row.Expanded, Rows: row.Count}
			if row.Compression == "gzip" {
				m.FileName += ".gz"
			}
			switch row.Checksum {
			case "absent":
				m.StoredSHA256 = ""
			case "wrong":
				m.StoredSHA256 = strings.Repeat("a", 64)
			}
			p, rows, err := checkBytes(context.Background(), m, row.Stored)
			if row.GoError != "" {
				if !errors.Is(err, goErrors[row.GoError]) || (row.Stricter != "") != row.Python.OK ||
					p != (Plan{}) || rows != nil {
					t.Fatalf("wrong fixture refusal: expected=%s got=%v; reference %+v", row.GoError, err, row.Python)
				}
				if err == ErrFormat && (row.Python.Method != "pg_restore --list" ||
					row.Python.DetectedPlainFormat != "custom" && row.Python.DetectedPlainFormat != "tar") {
					t.Fatal("binary classification did not match pinned signature")
				}
				return
			}
			mustDB(t, err)
			if !row.Python.OK || row.Python.Method != "trailer" || row.Python.ObservedSize != m.StoredBytes ||
				!p.valid() || !reflect.DeepEqual(rows, row.Rows) || rowDigest(rows) != p.RowsSHA256 {
				t.Fatalf("wrong verified projection: %+v %v", p, rows)
			}
			snapshot, err := inMemoryRestore(context.Background(), rows, p.RowsSHA256)
			mustDB(t, err)
			if len(snapshot) < 100 {
				t.Fatal("accepted source did not reach actual fixed-grammar database load")
			}
		})
	}
	ok := fixture.ReferenceRestore["loaded"]
	fail := fixture.ReferenceRestore["cleanup_failure"]
	already := fixture.ReferenceRestore["collisions"]
	if !ok.OK || ok.DatabaseLeft || fail.OK || !fail.DatabaseLeft || already.OK ||
		!reflect.DeepEqual(ok.Trace, []string{"exists", "load", "read_back", "drop_own_temporary"}) ||
		!reflect.DeepEqual(already.Trace, []string{"exists", "exists", "exists", "exists", "exists"}) {
		t.Fatal("pinned temporary restore reference does not describe isolation and cleanup")
	}
}
