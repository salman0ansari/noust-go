// SPDX-License-Identifier: AGPL-3.0-or-later

package freshschema

import (
	"context"
	"database/sql"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

// MoveTrial describes only the synthetic app and its followers. These
// identifiers cannot select anything on a user's existing installation.
type MoveTrial struct {
	SchemaVersion     int        `json:"schema_version"`
	ApplicationTables int        `json:"application_tables"`
	Record            MoveRecord `json:"record"`
}

// CheckedMoveTrial verifies a forward move and a separate, explicit undo
// against the same disposable store. It never opens an operator's snapshot.
// No report survives an error, cancellation or failed connection close.
func CheckedMoveTrial(ctx context.Context, target appshape.Creation) (MoveTrial, error) {
	if !target.Valid() {
		return MoveTrial{}, ErrCheck
	}
	var record MoveRecord
	report, err := checkedMemory(ctx, func(c *sql.Conn) error {
		var err error
		record, err = moveStore(ctx, c, target)
		return err
	})
	if err != nil {
		return MoveTrial{}, err
	}
	if !record.Restored || record.Moved != record.Undone || record.From == record.To ||
		record.From.TeamID != record.To.TeamID || report.Accounts != 0 || report.Grants != 0 {
		return MoveTrial{}, ErrCheck
	}
	return MoveTrial{
		SchemaVersion:     report.SchemaVersion,
		ApplicationTables: report.ApplicationTables,
		Record:            record,
	}, nil
}
