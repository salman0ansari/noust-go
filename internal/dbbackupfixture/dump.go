// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package dbbackupfixture

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	pgHeader  = "-- PostgreSQL database dump"
	pgTrailer = "-- PostgreSQL database dump complete"
	pgCreate  = "CREATE TABLE public.noust_fixture_rows ("
	pgCopy    = "COPY public.noust_fixture_rows (id, label) FROM stdin;"
)

var (
	restriction = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
	decimal     = regexp.MustCompile(`^[1-9][0-9]{0,9}$`)
)

func expanded(source []byte, m Metadata) ([]byte, error) {
	if m.Compression == "plain" {
		return source, nil
	}
	buffer := bytes.NewReader(source)
	z, err := gzip.NewReader(buffer)
	if err != nil {
		return nil, ErrCodec
	}
	z.Multistream(false)
	// Read to EOF to verify the gzip footer as well as the exact expanded
	// limit. The underlying byte reader also exposes any trailing member.
	b, err := io.ReadAll(io.LimitReader(z, int64(m.ExpandedBytes)+1))
	closeErr := z.Close()
	if err != nil || closeErr != nil || buffer.Len() != 0 || len(b) != m.ExpandedBytes {
		return nil, ErrCodec
	}
	return b, nil
}

func checkBytes(ctx context.Context, m Metadata, stored []byte) (Plan, []Row, error) {
	if ctx == nil || ctx.Err() != nil {
		return Plan{}, nil, ErrProfile
	}
	if err := m.check(); err != nil {
		return Plan{}, nil, err
	}
	if len(stored) != m.StoredBytes || digest(stored) != m.StoredSHA256 {
		return Plan{}, nil, ErrEvidence
	}
	plain, err := expanded(stored, m)
	if err != nil {
		return Plan{}, nil, err
	}
	if len(plain) != m.ExpandedBytes {
		return Plan{}, nil, ErrEvidence
	}
	rows, err := parseFixture(ctx, plain)
	if err != nil {
		return Plan{}, nil, err
	}
	if len(rows) != m.Rows {
		return Plan{}, nil, ErrEvidence
	}
	p := Plan{Schema: PlanSchema, Method: checkMethod, Metadata: m,
		PlainSHA256: digest(plain), RowsSHA256: rowDigest(rows)}
	p.ReviewSHA256 = p.seal()
	return p, rows, nil
}

// Recognize the fixed plaintext projection only. Nothing in this file is a
// general SQL lexer or a promise that a dump is safe to give to psql.
func parseFixture(ctx context.Context, raw []byte) ([]Row, error) {
	if bytes.HasPrefix(raw, []byte("PGDMP")) || len(raw) >= 262 && string(raw[257:262]) == "ustar" {
		return nil, ErrFormat
	}
	if len(raw) == 0 || len(raw) > MaxExpanded || !utf8.Valid(raw) || bytes.ContainsRune(raw, 0) ||
		!bytes.Contains(raw[:min(2048, len(raw))], []byte(pgHeader)) ||
		!bytes.Contains(raw[max(0, len(raw)-(16<<10)):], []byte(pgTrailer)) {
		return nil, ErrShape
	}
	if raw[len(raw)-1] != '\n' {
		return nil, ErrProfile
	}
	rows := make([]Row, 0)
	ids := make(map[int]bool)
	header, trailer := false, false
	startCopy, endCopy := false, false
	ddl, restrictionClosed := 0, false
	key := ""
	for _, rawLine := range bytes.Split(raw[:len(raw)-1], []byte{'\n'}) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := strings.TrimSuffix(string(rawLine), "\r")
		if len(line) > 2048 || strings.ContainsRune(line, '\r') {
			return nil, ErrProfile
		}
		if startCopy && !endCopy {
			if line == `\.` {
				endCopy = true
				continue
			}
			idText, labelText, ok := strings.Cut(line, "\t")
			if !ok || strings.ContainsRune(labelText, '\t') || !decimal.MatchString(idText) || len(rows) == MaxRows {
				return nil, ErrProfile
			}
			id64, err := strconv.ParseInt(idText, 10, 32)
			id := int(id64)
			value, ok := copyLabel(labelText)
			if err != nil || ids[id] || !ok {
				return nil, ErrProfile
			}
			ids[id] = true
			rows = append(rows, Row{ID: id, Label: value})
			continue
		}
		if ddl > 0 && ddl < 4 {
			if line != [...]string{"", "    id integer NOT NULL,", "    label text", ");"}[ddl] {
				return nil, ErrProfile
			}
			ddl++
			continue
		}
		switch {
		case line == pgHeader:
			if header {
				return nil, ErrProfile
			}
			header = true
		case line == pgTrailer:
			if !endCopy || trailer {
				return nil, ErrProfile
			}
			trailer = true
		case strings.HasPrefix(line, "--") || strings.TrimSpace(line) == "":
		case strings.HasPrefix(line, `\restrict `):
			value := strings.TrimPrefix(line, `\restrict `)
			if !header || ddl != 0 || key != "" || !restriction.MatchString(value) {
				return nil, ErrProfile
			}
			key = value
		case strings.HasPrefix(line, `\unrestrict `):
			if !trailer || restrictionClosed || key == "" || strings.TrimPrefix(line, `\unrestrict `) != key {
				return nil, ErrProfile
			}
			restrictionClosed = true
		case line == pgCreate:
			if !header || ddl != 0 {
				return nil, ErrProfile
			}
			ddl = 1
		case line == pgCopy:
			if ddl != 4 || startCopy || trailer {
				return nil, ErrProfile
			}
			startCopy = true
		default:
			if !header || ddl != 0 || !pgBoilerplate(line) {
				return nil, ErrProfile
			}
		}
	}
	if !header || !trailer || !endCopy || key != "" && !restrictionClosed {
		return nil, ErrProfile
	}
	slices.SortFunc(rows, func(a, b Row) int { return a.ID - b.ID })
	return rows, nil
}

func pgBoilerplate(line string) bool {
	switch line {
	case "SET statement_timeout = 0;", "SET lock_timeout = 0;", "SET idle_in_transaction_session_timeout = 0;",
		"SET transaction_timeout = 0;", "SET client_encoding = 'UTF8';", "SET standard_conforming_strings = on;",
		"SELECT pg_catalog.set_config('search_path', '', false);", "SET check_function_bodies = false;",
		"SET xmloption = content;", "SET client_min_messages = warning;", "SET row_security = off;",
		"SET default_tablespace = '';", "SET default_table_access_method = heap;":
		return true
	}
	return false
}

func copyLabel(raw string) (*string, bool) {
	if raw == `\N` {
		return nil, true
	}
	b := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c == '\\' {
			i++
			if i == len(raw) {
				return nil, false
			}
			switch raw[i] {
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'v':
				c = '\v'
			case '\\':
				c = '\\'
			default:
				return nil, false
			}
		}
		b = append(b, c)
		if len(b) > MaxLabel {
			return nil, false
		}
	}
	value := string(b)
	return &value, true
}
