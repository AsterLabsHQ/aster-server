package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"

	"ones.local/backend/internal/authzsql"
)

const replaceLinkOperation = "replace_link"

func linkReplacementDigest(relationID string, input ReplaceLinkInput) ([32]byte, error) {
	request := struct {
		RelationID string           `json:"relationId"`
		Input      ReplaceLinkInput `json:"input"`
	}{RelationID: relationID, Input: input}
	encoded, err := json.Marshal(request)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

// Recheck access to both endpoints before disclosing a saved result or a
// conflicting request hash.
func replayLinkReplacement(ctx context.Context, access recordAccess, scope idempotencyReceiptScope, digest [sha256.Size]byte) (Link, bool, error) {
	receipt, err := lookupIdempotencyReceipt(ctx, access.tx, scope)
	if err != nil || receipt == nil {
		return Link{}, false, err
	}
	var previous Link
	if err := json.Unmarshal(receipt.response, &previous); err != nil {
		return Link{}, false, err
	}
	definition, err := validateLink(ctx, access, previous, false)
	if err != nil {
		return Link{}, false, err
	}
	if err := requireLinkReplayRead(ctx, access); err != nil {
		return Link{}, false, err
	}
	if definition.Hierarchy && !access.admin {
		if err := access.checkRecordVisibility(ctx, previous.SourceID, authzsql.Active); err != nil {
			return Link{}, false, err
		}
		if err := access.checkRecordVisibility(ctx, previous.TargetID, authzsql.Active); err != nil {
			return Link{}, false, err
		}
	}
	if err := receipt.requireHash(digest, idempotencyConflictMessage); err != nil {
		return Link{}, false, err
	}
	return previous, true, nil
}
