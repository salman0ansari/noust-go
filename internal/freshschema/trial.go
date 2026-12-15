// SPDX-License-Identifier: AGPL-3.0-or-later

package freshschema

import (
	"context"
	"database/sql"

	"github.com/salman0ansari/noust-go/internal/appshape"
)

// Trial is a registration readback, not a deployment, authorization,
// saved identifier or reference to an existing installation.
type Trial struct {
	SchemaVersion     int         `json:"schema_version"`
	ApplicationTables int         `json:"application_tables"`
	Record            TrialRecord `json:"record"`
}

// CheckedTrial starts from the canonical, unmodified seed on every call.
// The bootstrap and the registration are separate transactions. All trial
// writes are atomic within the second transaction, which is discarded with
// its in-memory database before any result can leave this package.
func CheckedTrial(ctx context.Context, req appshape.Creation) (Trial, error) {
	if !req.Valid() {
		return Trial{}, ErrCheck
	}
	var record TrialRecord
	report, err := checkedMemory(ctx, func(c *sql.Conn) error {
		var err error
		record, err = trialStore(ctx, c, req)
		return err
	})
	if err != nil {
		return Trial{}, err
	}
	return Trial{
		SchemaVersion:     report.SchemaVersion,
		ApplicationTables: report.ApplicationTables,
		Record:            record,
	}, nil
}
