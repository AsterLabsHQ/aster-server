package schema

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

const legacyAttachmentContentType = "application/octet-stream"

// LegacyAttachment identifies the immutable object that replaces a database body.
type LegacyAttachment struct {
	Key         string
	SizeBytes   int64
	ContentType string
	SHA256      string
}

// AttachmentImportFunc stores and verifies the object, accepting an existing
// object only if its body and metadata match.
type AttachmentImportFunc func(context.Context, LegacyAttachment, io.Reader) error

func evacuateAttachmentBodies(ctx context.Context, tx *sql.Tx, importAttachment AttachmentImportFunc) error {
	// Hold the lock until the columns are contracted so an older writer cannot
	// add or change a body between verification and the schema change.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE project_attachments IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	// Advance a single scan without accumulating payloads or revisiting earlier
	// index entries as this transaction updates the pending rows.
	if _, err := tx.ExecContext(ctx, `DECLARE legacy_attachment_bodies NO SCROLL CURSOR FOR
		SELECT tenant_id, project_id, id, size_bytes, sha256, content
		FROM project_attachments WHERE external_file_id IS NULL ORDER BY tenant_id, project_id, id`); err != nil {
		return err
	}
	for {
		var tenantID, projectID, id string
		var size int64
		var checksum, content []byte
		err := tx.QueryRowContext(ctx, `FETCH NEXT FROM legacy_attachment_bodies`).
			Scan(&tenantID, &projectID, &id, &size, &checksum, &content)
		if errors.Is(err, sql.ErrNoRows) {
			_, err := tx.ExecContext(ctx, `CLOSE legacy_attachment_bodies`)
			return err
		}
		if err != nil {
			return err
		}
		if importAttachment == nil {
			return errors.New("existing attachment bodies require a configured external attachment store")
		}
		digest := sha256.Sum256(content)
		if int64(len(content)) != size || !bytes.Equal(digest[:], checksum) {
			return fmt.Errorf("stored body failed checksum or size verification for attachment %q", id)
		}
		keyInput := strings.Join([]string{tenantID, projectID, id, string(checksum)}, "\x00")
		keyHash := sha256.Sum256([]byte(keyInput))
		legacy := LegacyAttachment{
			Key:         "attachments/legacy/" + hex.EncodeToString(keyHash[:]),
			SizeBytes:   size,
			ContentType: legacyAttachmentContentType,
			SHA256:      hex.EncodeToString(checksum),
		}
		if err := importAttachment(ctx, legacy, bytes.NewReader(content)); err != nil {
			return fmt.Errorf("import body for attachment %q: %w", id, err)
		}
		result, err := tx.ExecContext(ctx, `UPDATE project_attachments
			SET external_file_id = $4, content_type = $5, upload_expires_at = expires_at,
				confirmed_at = uploaded_at, recycle_at = CASE WHEN record_id IS NULL THEN expires_at END
			WHERE tenant_id = $1 AND project_id = $2 AND id = $3 AND external_file_id IS NULL`,
			tenantID, projectID, id, legacy.Key, legacy.ContentType)
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if updated != 1 {
			return fmt.Errorf("expected exactly one metadata update for attachment %q, updated %d", id, updated)
		}
	}
}
