package files

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
)

// ErrNotClaimable intentionally does not disclose the current owner.
var ErrNotClaimable = errors.New("file upload is not claimable")

// LockQuotaTx serializes allocations and transfers before locking individual uploads.
func LockQuotaTx(ctx context.Context, tx *sql.Tx, tenant, project string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO file_quotas(tenant_id,project_id) VALUES ($1,$2)
 ON CONFLICT (tenant_id,project_id) DO NOTHING`, tenant, project)
	if err != nil {
		return err
	}
	var used int64
	return tx.QueryRowContext(ctx, `SELECT used_bytes FROM file_quotas WHERE tenant_id=$1 AND project_id=$2 FOR UPDATE`, tenant, project).Scan(&used)
}

// ConsumeVerifiedTx and the caller's direct business reference must commit together.
func ConsumeVerifiedTx(ctx context.Context, tx *sql.Tx, tenant, project, id, member, installation, kind string, grant ...int64) error {
	if (member == "") == (installation == "") {
		return ErrNotClaimable
	}
	var auth int64
	if installation != "" {
		if len(grant) != 1 || grant[0] <= 0 {
			return ErrNotClaimable
		}
		auth = grant[0]
	}
	if err := LockQuotaTx(ctx, tx, tenant, project); err != nil {
		return err
	}
	var size int64
	err := tx.QueryRowContext(ctx, `UPDATE file_uploads SET state='committed',charge='used',revision=revision+1
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND state='verified' AND expires_at>clock_timestamp()
 AND member_id IS NOT DISTINCT FROM NULLIF($4,'') AND installation_id IS NOT DISTINCT FROM NULLIF($5,'')
 AND authorization_id IS NOT DISTINCT FROM NULLIF($6::bigint,0) RETURNING size_bytes`, tenant, project, id, member, installation, auth).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		// Only the original uploader may learn that the upload has been used.
		var consumed bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM file_uploads
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND state='committed'
 AND member_id IS NOT DISTINCT FROM NULLIF($4,'') AND installation_id IS NOT DISTINCT FROM NULLIF($5,'')
 AND authorization_id IS NOT DISTINCT FROM NULLIF($6::bigint,0))`, tenant, project, id, member, installation, auth).Scan(&consumed)
		if err != nil {
			return err
		}
		if consumed {
			return errs.Conflict("upload_consumed", "该上传已经被使用")
		}
		return ErrNotClaimable
	}
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO file_objects (tenant_id,project_id,id,use_kind) VALUES ($1,$2,$3,$4)`, tenant, project, id, kind); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE file_quotas SET reserved_bytes=reserved_bytes-$3,used_bytes=used_bytes+$3 WHERE tenant_id=$1 AND project_id=$2`, tenant, project, size)
	return err
}

// RetireTx runs after the direct binding has been removed. FK checks prevent
// retirement while another reference remains. GC refunds only after deletion.
func RetireTx(ctx context.Context, tx *sql.Tx, tenant, project, id string) error {
	if err := LockQuotaTx(ctx, tx, tenant, project); err != nil {
		return err
	}
	var key string
	err := tx.QueryRowContext(ctx, `UPDATE file_uploads SET state='discarding', revision=revision+1,
 cleanup_derived_bytes=derived_bytes,derived_bytes=0,
 delete_after=clock_timestamp()+make_interval(secs=>$4)
 WHERE tenant_id=$1 AND project_id=$2 AND id=$3 AND state='committed' RETURNING object_key`,
		tenant, project, id, (filestore.DownloadTTL + time.Minute).Seconds()).Scan(&key)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM file_objects WHERE tenant_id=$1 AND project_id=$2 AND id=$3`, tenant, project, id)
	return err
}
