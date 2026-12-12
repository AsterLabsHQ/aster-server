package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/platform/files"
	"ones.local/backend/internal/platform/filestore"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/platform/media"
)

// RecordVersion identifies a fixed deliverable. Its media run may change on retry.
type RecordVersion struct {
	Kind         string    `json:"kind"`
	RecordID     string    `json:"recordId"`
	VersionID    string    `json:"versionId"`
	VersionNo    int64     `json:"versionNo"`
	FileName     string    `json:"fileName"`
	SizeBytes    int64     `json:"sizeBytes"`
	SHA256       string    `json:"sha256"`
	Description  string    `json:"description"`
	SourceTaskID string    `json:"sourceTaskId,omitempty"`
	RunID        string    `json:"runId"`
	State        string    `json:"state"`
	CreatedAt    time.Time `json:"createdAt"`
}

type RecordVersionPage struct {
	Items      []RecordVersion `json:"items"`
	NextCursor string          `json:"nextCursor,omitempty"`
}

type versionCursor struct {
	Scope  string
	Before int64
}

func missingVersion() error {
	return missing("record_version_not_found", "工作项版本不存在或无法访问")
}

// An enabled type alone never grants access. Require the live field policy
// even for an empty history or an idempotent replay on a pinned workflow.
func requireVersionRead(ctx context.Context, access recordAccess, recordID string) error {
	if !ValidWorkItemID(recordID) {
		return invalid("invalid_identifier", "工作项标识无效")
	}
	var permitted bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT FROM records r
        JOIN entity_types t ON (t.tenant_id,t.project_id,t.id)=(r.tenant_id,r.project_id,r.type_id)
        JOIN field_defs f ON (f.tenant_id,f.project_id,f.type_id)=(t.tenant_id,t.project_id,t.id)
        WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
        AND t.versioned_media AND f.id='sys_media_versions' AND f.kind='media_versions'
        AND ($4::text<>'' OR (project_public_field_allows(f.read_role_ids,f.read_group_ids)
            AND `+authzsql.PublicAudience(authzsql.Table("r"), authzsql.Table("t"))+`))
        AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
        AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("f"), authzsql.Param(4), authzsql.Param(5))+`)`,
		access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin).Scan(&permitted)
	if err == nil && !permitted {
		return missingVersion()
	}
	return err
}

func readVersionsTx(ctx context.Context, access recordAccess, recordID, versionID string, before int64, limit int) ([]RecordVersion, error) {
	if err := requireVersionRead(ctx, access, recordID); err != nil {
		return nil, err
	}
	// Resolve the run within the exact version file. Visibility of the source
	// only controls the optional reference, never the deliverable itself.
	rows, err := access.tx.QueryContext(ctx, `SELECT v.id,v.version_no,u.original_name,u.size_bytes,
        encode(u.sha256,'hex'),v.description,COALESCE(source.id::text,''),run.id,run.state,v.created_at
        FROM record_versions v
        JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(v.tenant_id,v.project_id,v.file_id)
        JOIN LATERAL (
            SELECT id,state FROM media_runs m
            WHERE (m.tenant_id,m.project_id,m.file_id,m.recipe)=(v.tenant_id,v.project_id,v.file_id,$8)
            ORDER BY m.generation DESC LIMIT 1
        ) run ON true
        LEFT JOIN records source ON (source.tenant_id,source.project_id,source.id)=(v.tenant_id,v.project_id,v.source_task_id)
            AND ($4::text<>'' OR `+authzsql.PublicRowVisible(authzsql.Table("source"), authzsql.Active)+`)
            AND (`+authzsql.RowVisible(authzsql.Table("source"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`)
        WHERE (v.tenant_id,v.project_id,v.record_id)=($1,$2,$3) AND u.state='committed'
            AND ($6='' OR v.id=NULLIF($6,'')::uuid)
            AND ($7::bigint=0 OR v.version_no<$7)
        ORDER BY v.version_no DESC LIMIT $9`,
		access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin, versionID, before, media.Recipe, limit)
	return scanRows(rows, err, func(row scanner) (RecordVersion, error) {
		version := RecordVersion{Kind: "record_version", RecordID: recordID}
		err := row.Scan(&version.VersionID, &version.VersionNo, &version.FileName, &version.SizeBytes, &version.SHA256,
			&version.Description, &version.SourceTaskID, &version.RunID, &version.State, &version.CreatedAt)
		return version, err
	})
}

func readRecordVersionTx(ctx context.Context, access recordAccess, recordID, versionID string) (RecordVersion, error) {
	if !platformid.IsValidUUIDv7(versionID) {
		return RecordVersion{}, invalid("invalid_identifier", "版本标识无效")
	}
	versions, err := readVersionsTx(ctx, access, recordID, versionID, 0, 1)
	if err != nil {
		return RecordVersion{}, err
	}
	if len(versions) == 0 {
		return RecordVersion{}, missingVersion()
	}
	return versions[0], nil
}

func (s *Service) RecordVersion(ctx context.Context, actor Actor, projectID, recordID, versionID string) (RecordVersion, error) {
	var result RecordVersion
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_version.read")
		if err != nil {
			return err
		}
		result, err = readRecordVersionTx(ctx, access, recordID, versionID)
		return err
	})
	return result, err
}

func (s *Service) RecordVersions(ctx context.Context, actor Actor, projectID, recordID string, input RecordPageQuery) (RecordVersionPage, error) {
	var page RecordVersionPage
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return page, err
	}
	scope := recordQueryChecksum([]byte(actor.TenantID() + "\x00" + projectID + "\x00" + recordID + "\x00" + actor.MemberID() + "\x00" + actor.InstallationID()))
	var pos versionCursor
	if input.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(input.Cursor)
		if len(input.Cursor) > 512 || err != nil || json.Unmarshal(raw, &pos) != nil || pos.Scope != scope || pos.Before < 1 {
			return page, invalid("invalid_cursor", "版本分页标识无效")
		}
	}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_version.read")
		if err != nil {
			return err
		}
		items, err := readVersionsTx(ctx, access, recordID, "", pos.Before, limit+1)
		if err != nil {
			return err
		}
		if len(items) > limit {
			items = items[:limit]
			raw, err := json.Marshal(versionCursor{scope, items[limit-1].VersionNo})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		page.Items = sliceOrEmpty(items)
		return nil
	})
	return page, err
}

// Resolve the immutable upload only after checking both the parent row and
// version field. Neither a file ID nor a storage key is client supplied.
func versionFileTx(ctx context.Context, access recordAccess, recordID, versionID string) (media.File, string, error) {
	if !platformid.IsValidUUIDv7(versionID) {
		return media.File{}, "", invalid("invalid_identifier", "版本标识无效")
	}
	if err := requireVersionRead(ctx, access, recordID); err != nil {
		return media.File{}, "", err
	}
	file := media.File{Tenant: access.actor.TenantID(), Project: access.projectID}
	var key string
	err := access.tx.QueryRowContext(ctx, `SELECT v.file_id,u.object_key
        FROM record_versions v
        JOIN file_uploads u ON (u.tenant_id,u.project_id,u.id)=(v.tenant_id,v.project_id,v.file_id)
        WHERE (v.tenant_id,v.project_id,v.record_id,v.id)=($1,$2,$3,$4) AND u.state='committed'`,
		file.Tenant, file.Project, recordID, versionID).Scan(&file.ID, &key)
	if errors.Is(err, sql.ErrNoRows) {
		err = missingVersion()
	}
	return file, key, err
}

func (s *Service) DownloadRecordVersion(ctx context.Context, actor Actor, projectID, recordID, versionID string) (filestore.SignedRequest, error) {
	var key string
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		const permission = "work_item_version.download"
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, permission)
		if err != nil {
			return err
		}
		if actor.IsApplication() {
			p, ok := authz.PermissionByID(permission)
			if !ok || p.AdditionalInstallationScope != "work_items:download_originals" {
				return applicationOperationForbidden()
			}
			if err := appInstallationAccess(ctx, tx, actor, p.AdditionalInstallationScope, false); err != nil {
				return err
			}
		}
		_, key, err = versionFileTx(ctx, access, recordID, versionID)
		return err
	})
	if err != nil {
		return filestore.SignedRequest{}, err
	}
	if s.files == nil {
		return filestore.SignedRequest{}, unavailableAttachmentStorage(nil)
	}
	signCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := s.files.PresignDownload(signCtx, key)
	if err != nil {
		return filestore.SignedRequest{}, unavailableAttachmentStorage(err)
	}
	return request, nil
}

func (s *Service) versionReader(actor Actor, projectID, recordID, versionID string) media.Reader {
	_, enabled := s.files.(filestore.MediaStore)
	return media.Reader{DB: s.tx.DB(), Files: files.Client{Store: s.files}, Enabled: enabled,
		Authorize: func(ctx context.Context, tx *sql.Tx) (media.File, error) {
			access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item_version.read")
			if err != nil {
				return media.File{}, err
			}
			file, _, err := versionFileTx(ctx, access, recordID, versionID)
			return file, err
		},
	}
}

func validVersionRun(run string) bool {
	id, err := uuid.Parse(run)
	return err == nil && id.String() == run && id.Version() == 4 && id.Variant() == uuid.RFC4122
}

func versionMediaError(err error) error {
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, filestore.ErrNotFound) {
		return missingVersion()
	}
	return err
}

func (s *Service) RecordVersionMedia(ctx context.Context, actor Actor, projectID, recordID, versionID, run string) (media.Preview, error) {
	if run != "" && !validVersionRun(run) {
		return media.Preview{}, invalid("invalid_run", "媒体运行标识无效")
	}
	preview, err := s.versionReader(actor, projectID, recordID, versionID).Query(ctx, run)
	return preview, versionMediaError(err)
}

func (s *Service) PreviewRecordVersion(ctx context.Context, actor Actor, projectID, recordID, versionID, run, name string) (media.Link, error) {
	if !validVersionRun(run) || name == "" || len(name) > 96 {
		return media.Link{}, invalid("invalid_preview", "媒体运行标识或产物名称无效")
	}
	link, err := s.versionReader(actor, projectID, recordID, versionID).Sign(ctx, run, name)
	return link, versionMediaError(err)
}

func (s *Service) RecordVersionFrames(ctx context.Context, actor Actor, projectID, recordID, versionID, run string, first, count int) ([]media.Frame, error) {
	if !validVersionRun(run) || first < 1 || count < 1 || count > 1000 {
		return nil, invalid("invalid_frame_window", "请指定运行、起始帧和 1 至 1000 的帧数")
	}
	frames, err := s.versionReader(actor, projectID, recordID, versionID).Frames(ctx, run, first, count)
	return frames, versionMediaError(err)
}

// Retry uses the failed run as its idempotency coordinate. Under the record
// lock an existing successor is replayed, never superseded by a second retry.
func (s *Service) RetryRecordVersion(ctx context.Context, actor Actor, projectID, recordID, versionID, run string) (string, error) {
	if !validVersionRun(run) {
		return "", invalid("invalid_run", "媒体运行标识无效")
	}
	var next string
	err := s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, true, func(tx *sql.Tx, _ int64) error {
		access, err := s.lockVersionWrite(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		file, _, err := versionFileTx(ctx, access, recordID, versionID)
		if err != nil {
			return err
		}
		var generation int
		var state string
		err = tx.QueryRowContext(ctx, `SELECT prev.generation,prev.state,COALESCE(successor.id::text,'')
            FROM media_runs prev LEFT JOIN media_runs successor ON
                (successor.tenant_id,successor.project_id,successor.file_id,successor.recipe,successor.generation)=
                (prev.tenant_id,prev.project_id,prev.file_id,prev.recipe,prev.generation+1)
            WHERE (prev.tenant_id,prev.project_id,prev.file_id,prev.recipe,prev.id)=($1,$2,$3,$4,$5)`,
			file.Tenant, file.Project, file.ID, media.Recipe, run).Scan(&generation, &state, &next)
		if err != nil {
			return versionMediaError(err)
		}
		if state != "failed" {
			return conflict("run_not_failed", "只能重试处理失败的媒体运行")
		}
		if next != "" {
			return nil
		}
		if err := files.LockQuotaTx(ctx, tx, file.Tenant, file.Project); err != nil {
			return err
		}
		next, err = media.EnqueueTx(ctx, tx, file, media.Recipe, generation+1)
		return err
	})
	if err != nil {
		return "", err
	}
	return next, nil
}
