package files

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
)

var ErrDerivedQuota = errors.New("project derived storage quota exceeded")

func DerivedPrefix(tenant, project, id string) string {
	encode := base64.RawURLEncoding.EncodeToString
	return "files/" + encode([]byte(tenant)) + "/" + encode([]byte(project)) + "/derived/" + id + "/"
}

// SourceTx locks the immutable file's business lifetime. A retired upload
// cannot authorize a new run, even before the storage grace period ends.
func SourceTx(ctx context.Context, tx *sql.Tx, tenant, project, id string) (key string, size int64, sha string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT u.object_key,u.size_bytes,encode(u.sha256,'hex')
 FROM file_objects o JOIN file_uploads u USING (tenant_id,project_id,id)
 WHERE (o.tenant_id,o.project_id,o.id)=($1,$2,$3) AND u.state='committed'
 FOR UPDATE OF o`, tenant, project, id).Scan(&key, &size, &sha)
	return
}

// ChargeDerivedTx runs once per ready manifest under the caller's quota and
// object locks. A rejected charge leaves both ledgers untouched.
func ChargeDerivedTx(ctx context.Context, tx *sql.Tx, tenant, project, id string, bytes, limit int64) error {
	if bytes <= 0 || limit <= 0 {
		return errors.New("invalid derived charge or limit")
	}
	var charged int64
	err := tx.QueryRowContext(ctx, `WITH charged AS (
 UPDATE file_uploads u SET derived_bytes=u.derived_bytes+$4
 FROM file_quotas q WHERE (u.tenant_id,u.project_id,u.id)=($1,$2,$3) AND u.state='committed'
 AND (q.tenant_id,q.project_id)=(u.tenant_id,u.project_id) AND q.derived_bytes <= $5::bigint-$4::bigint
 RETURNING u.tenant_id,u.project_id)
 UPDATE file_quotas q SET derived_bytes=q.derived_bytes+$4 FROM charged c
 WHERE (q.tenant_id,q.project_id)=(c.tenant_id,c.project_id) RETURNING q.derived_bytes`,
		tenant, project, id, bytes, limit).Scan(&charged)
	if errors.Is(err, sql.ErrNoRows) {
		if _, _, _, err := SourceTx(ctx, tx, tenant, project, id); err != nil {
			return err
		}
		return ErrDerivedQuota
	}
	return err
}

func (c Client) OpenSource(ctx context.Context, key string) (io.ReadCloser, error) {
	store, ok := c.Store.(filestore.MediaStore)
	if !ok {
		return nil, unavailable(nil)
	}
	return store.OpenSource(ctx, key)
}

func (c Client) PutDerived(ctx context.Context, key string, src io.Reader, size int64, sha string) error {
	store, ok := c.Store.(filestore.MediaStore)
	if !ok {
		return unavailable(nil)
	}
	return store.PutDerived(ctx, key, src, size, sha)
}

func (c Client) OpenDerived(ctx context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	store, ok := c.Store.(filestore.MediaStore)
	if !ok {
		return nil, unavailable(nil)
	}
	return store.OpenDerived(ctx, key, offset, length)
}

func (c Client) SignDerived(ctx context.Context, key, mime string) (filestorebiz.SignedRequest, error) {
	store, ok := c.Store.(filestore.MediaStore)
	if !ok {
		return filestorebiz.SignedRequest{}, unavailable(nil)
	}
	return store.SignDerived(ctx, key, mime)
}

func (c Client) DeleteDerived(ctx context.Context, prefix string) error {
	store, ok := c.Store.(filestore.DerivedCleaner)
	if !ok {
		return unavailable(nil)
	}
	return store.DeleteDerived(ctx, prefix)
}
