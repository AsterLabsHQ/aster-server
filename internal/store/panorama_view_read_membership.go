package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

// A fixed view's settings version follows only pins visible to the caller.
// Reuse the record query predicates so source filters and record visibility
// are enforced before the membership fingerprint is computed.
func panoramaVisibleMembershipFingerprint(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource) (string, int, error) {
	records, err := panoramaVisibleFixedMembers(ctx, tx, sources)
	if err != nil || len(records) == 0 {
		return "", 0, err
	}
	state, err := json.Marshal(records)
	if err != nil {
		return "", 0, err
	}
	return recordQueryChecksum(state), len(records), nil
}
