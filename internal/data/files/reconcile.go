package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

type sourceOwner struct{ state, mpu string }

const reconciliationInterval = 24 * time.Hour

func (o sourceOwner) orphan(src filestore.Source) bool {
	if src.MPU == "" {
		return o.state == "discarded"
	}
	// Opening can still adopt any MPU. A pinned ID is never replaced,
	// and a pending retirement belongs exclusively to GC.
	if o.state == "opening" || o.state == "discarding" {
		return false
	}
	return src.MPU != o.mpu || (o.state != "uploading" && o.state != "sealing")
}

// reconcile never infers ownership from a bucket prefix. An empty or replaced
// database must not turn a routine inventory scan into a bucket purge.
func (c Client) reconciliation(db *sql.DB, inventory filestore.Inventory) jobrunner.Queue {
	return jobrunner.Periodic("file_reconcile", reconciliationInterval, func(ctx context.Context) (int64, error) {
		var mismatched int64
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT q.tenant_id,q.project_id FROM file_quotas q LEFT JOIN file_uploads u USING (tenant_id,project_id)
 GROUP BY q.tenant_id,q.project_id,q.reserved_bytes,q.used_bytes,q.derived_bytes
 HAVING q.reserved_bytes<>coalesce(sum(u.size_bytes) FILTER (WHERE u.charge='reserved'),0)
 OR q.used_bytes<>coalesce(sum(u.size_bytes) FILTER (WHERE u.charge='used'),0)
 OR q.derived_bytes<>coalesce(sum(u.derived_bytes+u.cleanup_derived_bytes) FILTER (WHERE u.charge='used'),0)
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
			known := make(map[string]sourceOwner, len(page))
			for rows.Next() {
				var key string
				var o sourceOwner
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
				if !ok {
					unknown++
					continue
				}
				if o.orphan(s) {
					cleaned, err := c.reclaim(ctx, db, s)
					if err != nil {
						return err
					}
					if cleaned {
						reclaimed++
					}
				}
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
 WHERE object_key>$1 AND expires_at>=now()-$2::bigint*interval '1 microsecond'
 AND state NOT IN ('opening','discarding') ORDER BY object_key LIMIT 200`, after, reconciliationInterval.Microseconds())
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

// Inventory is a read-only hint. Only known leftovers get a lease. Separate
// keys prevent an abandoned MPU from blocking cleanup of the final object.
func (c Client) reclaim(ctx context.Context, db *sql.DB, src filestore.Source) (bool, error) {
	store := jobs.NewStore(db, jobs.Policy{MaxAttempts: 4})
	admit, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	tx, err := db.BeginTx(admit, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	key := jobs.Key{Queue: "file_reconcile"}
	var o sourceOwner
	err = tx.QueryRowContext(admit, `SELECT tenant_id,project_id,id,state,coalesce(mpu_id,'')
 FROM file_uploads WHERE object_key=$1 FOR UPDATE SKIP LOCKED`, src.Key).Scan(&key.TenantID, &key.ScopeID, &key.ID, &o.state, &o.mpu)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || !o.orphan(src) {
		return false, err
	}
	if src.MPU != "" {
		hash := sha256.Sum256([]byte(src.MPU))
		key.ID += "." + hex.EncodeToString(hash[:])
	}
	lease, err := store.ClaimTx(admit, tx, key, time.Time{})
	if err != nil || lease == nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	// Bound this single cleanup below the normal lease duration. No accounting
	// or owner transition is permitted here, even on a repeated inventory page.
	op, stop := context.WithTimeout(ctx, 20*time.Second)
	opErr := c.deleteLeftover(op, src)
	stop()
	settle, finish := jobrunner.SettlementContext(ctx)
	defer finish()
	outcome, err := db.BeginTx(settle, nil)
	if err != nil {
		return false, err
	}
	defer outcome.Rollback()
	if opErr != nil {
		if _, err = store.FailTx(settle, outcome, lease, "file_reconcile_failed"); err != nil {
			return false, err
		}
	} else if err = store.Complete(settle, outcome, lease); err != nil {
		return false, err
	}
	if err = outcome.Commit(); err != nil {
		return false, err
	}
	return opErr == nil, opErr
}

func (c Client) deleteLeftover(ctx context.Context, src filestore.Source) error {
	if src.MPU != "" {
		return abortAll(ctx, c.Store, src.Key, []string{src.MPU})
	}
	if err := c.Store.Delete(ctx, src.Key); err != nil && !errors.Is(err, filestorebiz.ErrNotFound) {
		return err
	}
	exists, err := c.Store.Exists(ctx, src.Key)
	if err != nil {
		return err
	}
	if exists {
		return errors.New("late file deletion not yet visible")
	}
	return nil
}
