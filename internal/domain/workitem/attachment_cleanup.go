package workitem

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"ones.local/backend/internal/platform/filestore"
)

const attachmentCleanupBatchSize = 32

// CleanupWorkItemAttachments reclaims objects and their metadata once an
// abandoned upload expires or the attachment is removed from its field.
func (s *Service) CleanupWorkItemAttachments(ctx context.Context) (int64, error) {
	if s.files == nil {
		return 0, nil
	}
	var removed int64
	var deleteErrors []error
	for range attachmentCleanupBatchSize {
		found, deleted := false, false
		var deleteErr error
		err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			var tenantID, projectID, id, key string
			var finalSweepAt time.Time
			var finalSweep bool
			// A PUT begun before its signature expires may finish afterward.
			// Keep a tombstone for a second sweep one hour after that expiry.
			err := tx.QueryRowContext(ctx, `SELECT tenant_id, project_id, id, external_file_id,
				upload_expires_at + interval '1 hour', upload_expires_at + interval '1 hour' <= statement_timestamp()
				FROM project_attachments WHERE recycle_at <= statement_timestamp()
				ORDER BY recycle_at, tenant_id, project_id, id LIMIT 1 FOR UPDATE SKIP LOCKED`).
				Scan(&tenantID, &projectID, &id, &key, &finalSweepAt, &finalSweep)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			found = true
			// Hold only this metadata row until Delete returns. Confirmation
			// and claiming cannot revive an object once this lock is held.
			deleteCtx, cancel := context.WithTimeout(ctx, attachmentStorageTimeout)
			deleteErr = s.files.Delete(deleteCtx, key)
			cancel()
			if errors.Is(deleteErr, filestore.ErrNotFound) {
				deleteErr = nil
			}
			if deleteErr != nil {
				_, err = tx.ExecContext(ctx, `UPDATE project_attachments SET recycle_at = statement_timestamp() + interval '1 minute'
					WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, tenantID, projectID, id)
				return err
			}
			if !finalSweep {
				_, err = tx.ExecContext(ctx, `UPDATE project_attachments SET recycle_at = $4
					WHERE (tenant_id, project_id, id) = ($1, $2, $3)`, tenantID, projectID, id, finalSweepAt)
				return err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM project_attachments WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
				tenantID, projectID, id)
			deleted = err == nil
			return err
		})
		if deleteErr != nil {
			deleteErrors = append(deleteErrors, deleteErr)
		}
		if err != nil {
			return removed, errors.Join(append(deleteErrors, err)...)
		}
		if !found {
			break
		}
		if deleted {
			removed++
		}
	}
	return removed, errors.Join(deleteErrors...)
}
