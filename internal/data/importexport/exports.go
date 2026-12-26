package importexport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

const (
	recordExportQueue = "record_export"
	recordExportTTL   = 24 * time.Hour
	// A canceled attempt notices it within one heartbeat. Its file is removed
	// after this delay, when nothing can write it any more.
	recordExportCancelDelay = 2 * time.Minute

	maxActiveRecordExports     = 3
	maxListedRecordExports     = 20
	maxTenantRunningExports    = 2
	maxRecordExportAttempts    = 3
	recordExportCleanupBatch   = 20
	recordExportProgressPeriod = 2 * time.Second
	recordExportSignTimeout    = 5 * time.Second

	recordExportCreatedEvent    = "work_item.export_created"
	recordExportDownloadedEvent = "work_item.export_downloaded"
)

// ExportRenderer owns the read snapshot for the whole file.
type ExportRenderer interface {
	RenderRecordExport(context.Context, authz.Subject, string, workitemquery.RecordExportInput, workitemquery.ExportProgress) (workitemquery.RecordExportFile, error)
}

// ExportFiles is the part of the object store that holds export files.
type ExportFiles interface {
	DeleteDerived(ctx context.Context, prefix string) error
	PutDerived(ctx context.Context, key string, body io.Reader, size int64, sha256Hex string) error
	SignDerived(ctx context.Context, key, contentType string) (filestorebiz.SignedRequest, error)
}

// Exports runs work item exports in the background. Without file storage it
// refuses new exports and its worker stays idle.
type Exports struct {
	tx            *platformdb.TxManager
	collaborators importexporttx.ExportCollaborators
	renderer      ExportRenderer
	files         ExportFiles
	derivedPrefix func(tenant, project, id string) string
	ids           platformid.Generator
}

func NewExports(tx *platformdb.TxManager, collaborators importexporttx.ExportCollaborators, renderer ExportRenderer,
	files ExportFiles, derivedPrefix func(tenant, project, id string) string,
) *Exports {
	return &Exports{tx: tx, collaborators: collaborators, renderer: renderer, files: files, derivedPrefix: derivedPrefix, ids: platformid.Default()}
}

func recordExportNotFound() error {
	return missing("record_export_not_found", "导出不存在、已过期或无法访问")
}

func recordExportStorageUnavailable(cause error) error {
	return errs.New(http.StatusServiceUnavailable, errs.CodeFileStorageUnavailable, "文件存储暂不可用").WithCause(cause)
}

const recordExportColumns = `e.id::text,e.status,e.format,e.exported_rows,e.total_rows,e.size_bytes,
	COALESCE(e.error_code,''),COALESCE(e.error_message,''),e.created_at,e.finished_at,e.expires_at`

func scanRecordExport(row scanner) (importexportbiz.RecordExport, error) {
	var export importexportbiz.RecordExport
	err := row.Scan(&export.ID, &export.Status, &export.Format, &export.ExportedRows, &export.TotalRows, &export.SizeBytes,
		&export.ErrorCode, &export.ErrorMessage, &export.CreatedAt, &export.FinishedAt, &export.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return importexportbiz.RecordExport{}, recordExportNotFound()
	}
	return export, err
}

// authorize admits members only. An export outlives its request, and an
// installation token has no lasting identity to check again.
func (s *Exports) authorize(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, projectID string) error {
	if actor.Kind() != authz.Member || !configIdentifier.MatchString(projectID) {
		return missing("project_not_found", "项目不存在或无法访问")
	}
	return s.collaborators.Authorize(ctx, tx, actor.Subject, projectID)
}

// CreateRecordExport checks and queues an export.
func (s *Exports) CreateRecordExport(ctx context.Context, actor importexportbiz.Actor, projectID string, input workitemquery.RecordExportInput) (importexportbiz.RecordExport, error) {
	if s.files == nil {
		return importexportbiz.RecordExport{}, recordExportStorageUnavailable(nil)
	}
	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (importexportbiz.RecordExport, error) {
		var none importexportbiz.RecordExport
		if err := s.authorize(ctx, tx, actor, projectID); err != nil {
			return none, err
		}
		if err := s.collaborators.Check(ctx, tx, actor.Subject, projectID, &input); err != nil {
			return none, err
		}
		request, err := json.Marshal(input)
		if err != nil {
			return none, err
		}
		id, err := s.ids.NewString()
		if err != nil {
			return none, err
		}
		scope := []any{actor.TenantID(), projectID, actor.MemberID()}
		rows, err := tx.QueryContext(ctx, `INSERT INTO record_exports AS e
				(tenant_id,project_id,member_id,id,request,format,expires_at,cleanup_at)
			SELECT $1,$2,$3,$4::uuid,$5::jsonb,$6,now()+$7::bigint*interval '1 microsecond',now()+$7::bigint*interval '1 microsecond'
			WHERE (SELECT count(*) FROM record_exports active
				WHERE (active.tenant_id,active.project_id,active.member_id)=($1,$2,$3)
				AND active.status IN ('queued','running') AND active.expires_at>now())<$8
			RETURNING `+recordExportColumns,
			append(scope, id, string(request), input.Format, recordExportTTL.Microseconds(), maxActiveRecordExports)...)
		if err != nil {
			return none, err
		}
		created, err := platformdb.ScanRows(rows, scanRecordExport)
		if err != nil {
			return none, err
		}
		if len(created) == 0 {
			return none, conflict("record_export_busy", "同一项目中最多同时进行 3 个导出，请等待其中一个完成")
		}
		// Only the listed exports keep a file.
		if _, err := tx.ExecContext(ctx, `UPDATE record_exports SET expires_at=now(),cleanup_at=now()
			WHERE (tenant_id,project_id,member_id)=($1,$2,$3) AND expires_at>now() AND finished_at IS NOT NULL
			AND id NOT IN (SELECT listed.id FROM record_exports listed
				WHERE (listed.tenant_id,listed.project_id,listed.member_id)=($1,$2,$3) AND listed.expires_at>now()
				ORDER BY listed.created_at DESC,listed.id DESC LIMIT $4)`, append(scope, maxListedRecordExports)...); err != nil {
			return none, err
		}
		selection := "query"
		if input.RecordIDs != nil {
			selection = "records"
		}
		return created[0], s.collaborators.AppendEvent(ctx, tx, actor, projectID, recordExportCreatedEvent, id, map[string]any{
			"format": input.Format, "columns": input.Columns, "selection": selection,
		})
	})
}

// RecordExports lists the member's latest exports of a project.
func (s *Exports) RecordExports(ctx context.Context, actor importexportbiz.Actor, projectID string) (importexportbiz.RecordExportList, error) {
	return inTransaction(ctx, s.tx, recordExportReadOnly(), func(tx *sql.Tx) (importexportbiz.RecordExportList, error) {
		if err := s.authorize(ctx, tx, actor, projectID); err != nil {
			return importexportbiz.RecordExportList{}, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+recordExportColumns+` FROM record_exports e
			WHERE (e.tenant_id,e.project_id,e.member_id)=($1,$2,$3) AND e.expires_at>now()
			ORDER BY e.created_at DESC,e.id DESC LIMIT $4`,
			actor.TenantID(), projectID, actor.MemberID(), maxListedRecordExports)
		if err != nil {
			return importexportbiz.RecordExportList{}, err
		}
		items, err := platformdb.ScanRows(rows, scanRecordExport)
		if items == nil {
			items = []importexportbiz.RecordExport{}
		}
		return importexportbiz.RecordExportList{Items: items}, err
	})
}

func recordExportReadOnly() *sql.TxOptions {
	return &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
}

// RecordExport reads one of the member's exports.
func (s *Exports) RecordExport(ctx context.Context, actor importexportbiz.Actor, projectID, exportID string) (importexportbiz.RecordExport, error) {
	return inTransaction(ctx, s.tx, recordExportReadOnly(), func(tx *sql.Tx) (importexportbiz.RecordExport, error) {
		if err := s.authorize(ctx, tx, actor, projectID); err != nil {
			return importexportbiz.RecordExport{}, err
		}
		if !platformid.IsValidUUIDv7(exportID) {
			return importexportbiz.RecordExport{}, recordExportNotFound()
		}
		return scanRecordExport(tx.QueryRowContext(ctx, `SELECT `+recordExportColumns+` FROM record_exports e
			WHERE (e.tenant_id,e.project_id,e.member_id,e.id)=($1,$2,$3,$4::uuid) AND e.expires_at>now()`,
			actor.TenantID(), projectID, actor.MemberID(), exportID))
	})
}

// CancelRecordExport ends an export in any state and gives up its file.
func (s *Exports) CancelRecordExport(ctx context.Context, actor importexportbiz.Actor, projectID, exportID string) (importexportbiz.RecordExport, error) {
	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (importexportbiz.RecordExport, error) {
		var none importexportbiz.RecordExport
		if err := s.authorize(ctx, tx, actor, projectID); err != nil {
			return none, err
		}
		if !platformid.IsValidUUIDv7(exportID) {
			return none, recordExportNotFound()
		}
		scope := []any{actor.TenantID(), projectID, actor.MemberID(), exportID}
		current, err := scanRecordExport(tx.QueryRowContext(ctx, `SELECT `+recordExportColumns+` FROM record_exports e
			WHERE (e.tenant_id,e.project_id,e.member_id,e.id)=($1,$2,$3,$4::uuid) AND e.expires_at>now() FOR UPDATE`, scope...))
		if err != nil || current.Status == importexportbiz.RecordExportCanceled {
			return current, err
		}
		if err := jobs.SettleTx(ctx, tx, recordExportKey(actor.TenantID(), projectID, exportID)); err != nil {
			return none, err
		}
		return scanRecordExport(tx.QueryRowContext(ctx, `UPDATE record_exports e SET status='canceled',
				finished_at=COALESCE(finished_at,now()),error_code=NULL,error_message=NULL,
				object_key=NULL,size_bytes=NULL,sha256=NULL,record_ids=NULL,checked_fields=NULL,hidden_fields=NULL,
				cleanup_at=LEAST(expires_at,now()+$5::bigint*interval '1 microsecond')
			WHERE (e.tenant_id,e.project_id,e.member_id,e.id)=($1,$2,$3,$4::uuid)
			RETURNING `+recordExportColumns, append(scope, recordExportCancelDelay.Microseconds())...))
	})
}

// DownloadRecordExport signs the file of a finished export after checking that
// the member can still read what it contains.
func (s *Exports) DownloadRecordExport(ctx context.Context, actor importexportbiz.Actor, projectID, exportID string) (importexportbiz.RecordExportDownload, error) {
	if s.files == nil {
		return importexportbiz.RecordExportDownload{}, recordExportStorageUnavailable(nil)
	}
	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (importexportbiz.RecordExportDownload, error) {
		var none importexportbiz.RecordExportDownload
		if err := s.authorize(ctx, tx, actor, projectID); err != nil {
			return none, err
		}
		if !platformid.IsValidUUIDv7(exportID) {
			return none, recordExportNotFound()
		}
		var (
			status, format, key, digest string
			size                        int64
			exportedRows                int
			records, fields, hidden     []byte
			file                        workitemquery.RecordExportFile
		)
		err := tx.QueryRowContext(ctx, `SELECT status,format,COALESCE(object_key,''),COALESCE(encode(sha256,'hex'),''),
				COALESCE(size_bytes,0),exported_rows,COALESCE(to_jsonb(record_ids),'[]'),COALESCE(to_jsonb(checked_fields),'[]'),COALESCE(to_jsonb(hidden_fields),'[]')
			FROM record_exports WHERE (tenant_id,project_id,member_id,id)=($1,$2,$3,$4::uuid) AND expires_at>now()`,
			actor.TenantID(), projectID, actor.MemberID(), exportID).
			Scan(&status, &format, &key, &digest, &size, &exportedRows, &records, &fields, &hidden)
		if errors.Is(err, sql.ErrNoRows) {
			return none, recordExportNotFound()
		}
		if err != nil {
			return none, err
		}
		if status != importexportbiz.RecordExportReady {
			return none, conflict("record_export_not_ready", "导出尚未完成或已经结束，没有可下载的文件")
		}
		if err := errors.Join(json.Unmarshal(records, &file.RecordIDs), json.Unmarshal(fields, &file.Fields), json.Unmarshal(hidden, &file.HiddenFields)); err != nil {
			return none, err
		}
		readable, err := s.collaborators.Readable(ctx, tx, actor.Subject, projectID, file)
		if err != nil {
			return none, err
		}
		if !readable || len(file.RecordIDs) != exportedRows {
			return none, conflict("record_export_outdated", "导出内容已无法全部访问，请重新导出")
		}
		if err := s.collaborators.AppendEvent(ctx, tx, actor, projectID, recordExportDownloadedEvent, exportID, map[string]any{
			"format": format, "rows": len(file.RecordIDs), "sizeBytes": size,
		}); err != nil {
			return none, err
		}
		signing, cancel := context.WithTimeout(ctx, recordExportSignTimeout)
		defer cancel()
		signed, err := s.files.SignDerived(signing, key, recordExportContentType(format))
		if err != nil {
			return none, recordExportStorageUnavailable(err)
		}
		return importexportbiz.RecordExportDownload{FileName: path.Base(key), SizeBytes: size, SHA256: digest, Download: signed}, nil
	})
}

func recordExportContentType(format string) string {
	if format == workitemquery.FormatXLSX {
		return workitemquery.ContentTypeXLSX
	}
	return workitemquery.ContentTypeCSV
}

func recordExportKey(tenantID, projectID, exportID string) jobs.Key {
	return jobs.Key{Queue: recordExportQueue, TenantID: tenantID, ScopeID: projectID, ID: exportID}
}

type recordExportJob struct {
	key       jobs.Key
	memberID  string
	request   []byte
	attempts  int
	createdAt time.Time
}

// The live lease of another worker hides a job. A lease that is waiting for
// its next attempt hides it as well.
const recordExportCandidateSQL = `SELECT e.tenant_id,e.project_id,e.id::text FROM record_exports e
	WHERE e.status IN ('queued','running') AND e.expires_at>statement_timestamp()+$2::bigint*interval '1 microsecond'
	AND (e.status='running' OR (SELECT count(*) FROM record_exports running
		WHERE running.tenant_id=e.tenant_id AND running.status='running' AND running.expires_at>statement_timestamp())<$3)
	AND NOT EXISTS (SELECT 1 FROM background_job_leases lease
		WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key)=($1,e.tenant_id,e.project_id,e.id::text)
		AND (lease.blocked_at IS NOT NULL OR lease.available_at>statement_timestamp() OR lease.leased_until>statement_timestamp()))
	ORDER BY e.created_at,e.id LIMIT 16`

// RunNextRecordExport writes the file of one queued export.
func (s *Exports) RunNextRecordExport(ctx context.Context) (bool, error) {
	if s.files == nil {
		return false, nil
	}
	rows, err := s.tx.DB().QueryContext(ctx, recordExportCandidateSQL, recordExportQueue, importexportbiz.RecordExportTimeout.Microseconds(), maxTenantRunningExports)
	if err != nil {
		return false, err
	}
	candidates, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (jobs.Key, error) {
		key := jobs.Key{Queue: recordExportQueue}
		err := row.Scan(&key.TenantID, &key.ScopeID, &key.ID)
		return key, err
	})
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{RetryBase: 10 * time.Second, RetryLimit: 2 * time.Minute})
	for _, key := range candidates {
		job, lease, err := s.claimRecordExport(ctx, store, key)
		if err != nil {
			return false, err
		}
		if lease != nil {
			return true, s.runRecordExport(ctx, store, lease, job)
		}
	}
	return false, nil
}

// claimRecordExport takes the lease and counts the attempt in one transaction.
// Counting at the start also ends a job that stops its process every time.
func (s *Exports) claimRecordExport(ctx context.Context, store *jobs.Store, key jobs.Key) (recordExportJob, *jobs.Lease, error) {
	admission, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	job := recordExportJob{key: key}
	lease, err := inTransaction(admission, s.tx, nil, func(tx *sql.Tx) (*jobs.Lease, error) {
		err := tx.QueryRowContext(admission, `SELECT member_id,request,attempts,created_at FROM record_exports
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) AND status IN ('queued','running')
			AND expires_at>clock_timestamp()+$4::bigint*interval '1 microsecond'
			FOR UPDATE SKIP LOCKED`, key.TenantID, key.ScopeID, key.ID, importexportbiz.RecordExportTimeout.Microseconds()).
			Scan(&job.memberID, &job.request, &job.attempts, &job.createdAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		lease, err := store.ClaimTx(admission, tx, key, time.Time{})
		if err != nil || lease == nil {
			return nil, err
		}
		if job.attempts >= maxRecordExportAttempts {
			if err := store.Complete(admission, tx, lease); err != nil {
				return nil, err
			}
			return nil, failRecordExportTx(admission, tx, key, recordExportFailure())
		}
		job.attempts++
		_, err = tx.ExecContext(admission, `UPDATE record_exports SET status='running',attempts=$4,exported_rows=0
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID, job.attempts)
		return lease, err
	})
	return job, lease, err
}

func recordExportFailure() *Error {
	return invalid("record_export_failed", "导出没有完成，请重试")
}

func failRecordExportTx(ctx context.Context, tx *sql.Tx, key jobs.Key, failure *Error) error {
	_, err := tx.ExecContext(ctx, `UPDATE record_exports SET status='failed',finished_at=now(),error_code=$4,error_message=$5
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID, failure.Code, failure.Message)
	return err
}

type recordExportObject struct {
	key, digest string
	size        int64
	file        workitemquery.RecordExportFile
}

func (s *Exports) runRecordExport(ctx context.Context, store *jobs.Store, lease *jobs.Lease, job recordExportJob) error {
	// A stopping process does not wait for the file. The next one starts over.
	running, abandon := jobrunner.AdmissionContext(ctx)
	defer abandon()
	attempt, stop := store.KeepAlive(running, lease)
	object, runErr := s.writeRecordExport(attempt, lease, job)
	stopping := errors.Is(running.Err(), context.Canceled)
	stop()
	settlement, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	key := job.key
	err := s.tx.ReadWrite(settlement, func(tx *sql.Tx) error {
		// The owner may have canceled the export in the meantime. The cleanup
		// then removes the file.
		var held bool
		err := tx.QueryRowContext(settlement, `SELECT true FROM record_exports
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) AND status='running' FOR UPDATE`, key.TenantID, key.ScopeID, key.ID).Scan(&held)
		if errors.Is(err, sql.ErrNoRows) {
			return jobs.ErrLeaseLost
		}
		if err != nil {
			return err
		}
		if runErr == nil {
			if err := store.Complete(settlement, tx, lease); err != nil {
				return err
			}
			_, err := tx.ExecContext(settlement, `UPDATE record_exports SET status='ready',finished_at=now(),
					exported_rows=$4,total_rows=$4,object_key=$5,size_bytes=$6,sha256=decode($7,'hex'),
					record_ids=COALESCE($8::uuid[],'{}'),checked_fields=COALESCE($9::text[],'{}'),hidden_fields=COALESCE($10::text[],'{}')
				WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID,
				len(object.file.RecordIDs), object.key, object.size, object.digest, object.file.RecordIDs, object.file.Fields, object.file.HiddenFields)
			return err
		}
		if failure, ok := errs.As(runErr); ok && failure.Status < http.StatusInternalServerError {
			if err := store.Complete(settlement, tx, lease); err != nil {
				return err
			}
			return failRecordExportTx(settlement, tx, key, failure)
		}
		if stopping {
			job.attempts-- // Not a failure of the export.
		}
		if job.attempts >= maxRecordExportAttempts {
			if err := store.Complete(settlement, tx, lease); err != nil {
				return err
			}
			return failRecordExportTx(settlement, tx, key, recordExportFailure())
		}
		outcome, err := store.FailTx(settlement, tx, lease, "record_export_failed")
		if err != nil {
			return err
		}
		if outcome.Blocked {
			return failRecordExportTx(settlement, tx, key, recordExportFailure())
		}
		_, err = tx.ExecContext(settlement, `UPDATE record_exports SET status='queued',attempts=$4,exported_rows=0
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID, job.attempts)
		return err
	})
	if errors.Is(err, jobs.ErrLeaseLost) {
		return nil
	}
	if err != nil {
		return err
	}
	if failure, ok := errs.As(runErr); stopping || ok && failure.Status < http.StatusInternalServerError {
		return nil // The owner reads the reason.
	}
	return runErr
}

// writeRecordExport renders the file and stores it under a key of its own, so
// that a late attempt cannot replace the file of its successor.
func (s *Exports) writeRecordExport(ctx context.Context, lease *jobs.Lease, job recordExportJob) (recordExportObject, error) {
	var object recordExportObject
	subject, err := authz.NewMemberSubject(job.key.TenantID, job.memberID)
	if err != nil {
		return object, err
	}
	var input workitemquery.RecordExportInput
	if err := json.Unmarshal(job.request, &input); err != nil {
		return object, err
	}
	var reported time.Time
	object.file, err = s.renderer.RenderRecordExport(ctx, subject, job.key.ScopeID, input, func(ctx context.Context, written, total int) error {
		if time.Since(reported) < recordExportProgressPeriod {
			return nil
		}
		reported = time.Now()
		_, err := s.tx.DB().ExecContext(ctx, `UPDATE record_exports SET exported_rows=$4,total_rows=$5
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) AND status='running'`,
			job.key.TenantID, job.key.ScopeID, job.key.ID, written, total)
		return err
	})
	if err != nil {
		return object, err
	}
	object.size = int64(len(object.file.Content))
	digest := sha256.Sum256(object.file.Content)
	object.digest = hex.EncodeToString(digest[:])
	object.key = fmt.Sprintf("%sexport/%d/%s/work-items-%s.%s",
		s.derivedPrefix(job.key.TenantID, job.key.ScopeID, job.key.ID), job.attempts,
		strings.ReplaceAll(lease.Token, "-", ""), job.createdAt.UTC().Format("20060102-1504"), input.Format)
	err = s.files.PutDerived(ctx, object.key, bytes.NewReader(object.file.Content), object.size, object.digest)
	object.file.Content = nil
	return object, err
}

// CleanupExpiredRecordExports removes the files of canceled and expired
// exports, and the expired exports themselves. Removing files again is
// harmless, so the workers need no lease.
func (s *Exports) CleanupExpiredRecordExports(ctx context.Context) (int64, error) {
	if s.files == nil {
		return 0, nil
	}
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT tenant_id,project_id,id::text FROM record_exports
		WHERE cleanup_at<=statement_timestamp() ORDER BY cleanup_at LIMIT $1`, recordExportCleanupBatch)
	if err != nil {
		return 0, err
	}
	due, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (jobs.Key, error) {
		key := jobs.Key{Queue: recordExportQueue}
		err := row.Scan(&key.TenantID, &key.ScopeID, &key.ID)
		return key, err
	})
	if err != nil {
		return 0, err
	}
	var count int64
	for _, key := range due {
		if err := s.files.DeleteDerived(ctx, s.derivedPrefix(key.TenantID, key.ScopeID, key.ID)); err != nil {
			return count, err
		}
		err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
			result, err := tx.ExecContext(ctx, `DELETE FROM record_exports
				WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) AND expires_at<=now()`, key.TenantID, key.ScopeID, key.ID)
			if err != nil {
				return err
			}
			if deleted, err := result.RowsAffected(); err != nil || deleted == 1 {
				if err != nil {
					return err
				}
				return jobs.SettleTx(ctx, tx, key)
			}
			_, err = tx.ExecContext(ctx, `UPDATE record_exports SET cleanup_at=expires_at
				WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID)
			return err
		})
		if err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}
