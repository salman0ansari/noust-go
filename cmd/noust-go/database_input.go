// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	db "github.com/salman0ansari/noust-go/internal/dbplan"
)

// The wire format is a small, synthetic evidence record, not a connection
// profile. The only account evidence is a derived role name and flags.
type databaseFixture struct {
	Format    string            `json:"format"`
	Synthetic bool              `json:"synthetic"`
	Operation string            `json:"operation"`
	Request   db.Request        `json:"request"`
	Inventory databaseInventory `json:"inventory"`
	Dump      *db.Dump          `json:"dump,omitempty"`
}

type databaseInventory struct {
	Administrator bool                `json:"administrator"`
	Complete      bool                `json:"complete"`
	Owner         db.Owner            `json:"owner"`
	Domain        string              `json:"domain"`
	Engine        string              `json:"engine"`
	Installed     bool                `json:"installed"`
	Running       bool                `json:"running"`
	Version       string              `json:"version"`
	Roles         []db.Role           `json:"roles"`
	Records       []databaseLedgerRow `json:"records"`
	Databases     []db.Database       `json:"databases"`
}

type databaseLedgerRow struct {
	Name  string   `json:"name"`
	Role  string   `json:"role"`
	Owner db.Owner `json:"owner"`
}

func (i databaseInventory) facts() db.Inventory {
	rows := make([]db.Record, len(i.Records))
	for n, row := range i.Records {
		rows[n] = db.Record{Name: row.Name, Username: row.Role, Owner: row.Owner}
	}
	return db.Inventory{
		Administrator: i.Administrator, Complete: i.Complete, Owner: i.Owner, Domain: i.Domain, Engine: i.Engine,
		Installed: i.Installed, Running: i.Running, Version: i.Version, Roles: i.Roles, Records: rows, Databases: i.Databases,
	}
}

// Walk the standard decoder's tokens against the bounded, typed shape.
// Consume each expected key exactly once, in any order. encoding/json's
// default struct decoder alone silently accepts duplicates and folded keys,
// and can turn missing evidence (e.g. elevated) into a false negative.
func exactDatabaseValue(dec *json.Decoder, expected any) bool {
	tok, err := dec.Token()
	if err != nil || tok == nil {
		return false
	}
	switch shape := expected.(type) {
	case map[string]any:
		if tok != json.Delim('{') {
			return false
		}
		for dec.More() {
			key, err := dec.Token()
			text, isText := key.(string)
			value, exists := shape[text]
			if err != nil || !isText || !exists || !exactDatabaseValue(dec, value) {
				return false
			}
			delete(shape, text)
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim('}') && len(shape) == 0
	case []any:
		if tok != json.Delim('[') {
			return false
		}
		for _, item := range shape {
			if !dec.More() || !exactDatabaseValue(dec, item) {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim(']')
	default:
		return tok == expected
	}
}

func parseDatabaseFixture(raw []byte) (databaseFixture, bool) {
	var f databaseFixture
	if len(raw) == 0 || len(raw) > databaseLimit || !utf8.Valid(raw) || json.Unmarshal(raw, &f) != nil ||
		f.Format != "noust-db-lab-v1" || !f.Synthetic ||
		!(f.Operation == "provision" && f.Dump == nil || f.Operation == "restore-copy" && f.Dump != nil) {
		return databaseFixture{}, false
	}
	i := f.Inventory
	if len(i.Roles) > 1 || len(i.Databases) > 1 || len(i.Records) > 1 || f.Dump != nil && len(f.Dump.Occupied) > db.MaxCandidates {
		return databaseFixture{}, false
	}
	canonical, err := json.Marshal(f)
	if err != nil {
		return databaseFixture{}, false
	}
	defer clear(canonical)
	var expected any
	shape := json.NewDecoder(bytes.NewReader(canonical))
	shape.UseNumber()
	input := json.NewDecoder(bytes.NewReader(raw))
	input.UseNumber()
	// Unmarshal already required a single document, including trailing data.
	if shape.Decode(&expected) != nil || !exactDatabaseValue(input, expected) {
		return databaseFixture{}, false
	}
	return f, true
}
