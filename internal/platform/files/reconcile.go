package files

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/platform/jobs"
)

// reconcile never infers ownership from a bucket prefix. An empty or replaced
// database must not turn a routine inventory scan into a bucket purge.
func (c Client) reconciliation(db *sql.DB, inventory filestore.Inventory) jobs.Queue {
	return jobs.Periodic("file_reconcile", 24*time.Hour, func(ctx context.Context) (int64, error) {
		var mismatched int64
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT q.tenant_id,q.project_id FROM file_quotas q LEFT JOIN file_uploads u USING (tenant_id,project_id)
 GROUP BY q.tenant_id,q.project_id,q.reserved_bytes,q.used_bytes
 HAVING q.reserved_bytes<>coalesce(sum(u.size_bytes) FILTER (WHERE u.charge='reserved'),0)
 OR q.used_bytes<>coalesce(sum(u.size_bytes) FILTER (WHERE u.charge='used'),0)
 ) AS discrepancies`).Scan(&mismatched)
		if err != nil {
			return 0, err
		}
		var unknown, reclaimed int64
		visit := func(page []filestore.Source) error {
			keys := make([]string, len(page))
			for i, s := range page {
				keys[i] = s.Key
			}
			rows, err := db.QueryContext(ctx, `SELECT object_key,state,coalesce(mpu_id,'') FROM file_uploads WHERE object_key=ANY($1::text[])`, keys)
			if err != nil {
				return err
			}
			defer rows.Close()
			type owner struct{ state, mpu string }
			known := make(map[string]owner, len(page))
			for rows.Next() {
				var key string
				var o owner
				if err := rows.Scan(&key, &o.state, &o.mpu); err != nil {
					return err
				}
				known[key] = o
			}
			if err := rows.Err(); err != nil {
				return err
			}
			for _, s := range page {
				o, ok := known[s.Key]
				switch {
				case !ok:
					unknown++
					continue
				case s.MPU != "":
					// Opening may still adopt any exact-key MPU. Once pinned, the
					// selected ID never changes. GC owns in-progress retirements.
					if o.state == "opening" || o.state == "discarding" || (s.MPU == o.mpu && (o.state == "uploading" || o.state == "sealing")) {
						continue
					}
					if err := abortAll(ctx, c.Store, s.Key, []string{s.MPU}); err != nil {
						return err
					}
				case o.state == "discarded":
					// The key is never reused. A late Complete cannot trigger a second refund.
					if err := c.Store.Delete(ctx, s.Key); err != nil && !errors.Is(err, filestore.ErrNotFound) {
						return err
					}
					exists, err := c.Store.Exists(ctx, s.Key)
					if err != nil {
						return err
					}
					if exists {
						return errors.New("late file deletion not yet visible")
					}
				default:
					continue
				}
				reclaimed++
			}
			return nil
		}
		if err = inventory.ScanSources(ctx, visit); err != nil {
			return reclaimed, err
		}
		if finder, ok := c.Store.(filestore.UploadFinder); ok {
			if err = scanRecentUploads(ctx, db, finder, visit); err != nil {
				return reclaimed, err
			}
		}
		if mismatched != 0 || unknown != 0 {
			slog.WarnContext(ctx, "file inventory needs manual review", "quota_discrepancies", mismatched, "unrecognized_sources", unknown)
			return reclaimed, errors.New("file inventory discrepancy")
		}
		return reclaimed, nil
	})
}

// Some MinIO releases can only list an MPU by its exact key. Cover the
// session lifetime plus one extra daily scan for delayed writes. The bucket
// lifecycle aborts incomplete uploads even if the database is unavailable.
func scanRecentUploads(ctx context.Context, db *sql.DB, finder filestore.UploadFinder, visit func([]filestore.Source) error) error {
	var after string
	for {
		rows, err := db.QueryContext(ctx, `SELECT object_key FROM file_uploads
 WHERE object_key>$1 AND created_at>now()-interval '48 hours'
 AND state NOT IN ('opening','discarding') ORDER BY object_key LIMIT 200`, after)
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			if err := rows.Scan(&after); err != nil {
				rows.Close()
				return err
			}
			keys = append(keys, after)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		var page []filestore.Source
		for _, key := range keys {
			ids, err := finder.ListUploads(ctx, key)
			if err != nil {
				return err
			}
			for _, id := range ids {
				page = append(page, filestore.Source{Key: key, MPU: id})
			}
		}
		if len(page) > 0 {
			if err := visit(page); err != nil {
				return err
			}
		}
		if len(keys) < 200 {
			return nil
		}
	}
}
