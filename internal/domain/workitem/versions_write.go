package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/platform/files"
	"ones.local/backend/internal/platform/media"
	"ones.local/backend/internal/searchkit"
	"ones.local/backend/internal/workitemkit"
)

const versionField = "sys_media_versions"

func checkVersionInput(in workitemkit.VersionInput) error {
	if !ValidWorkItemID(in.UploadID) || (in.SourceTaskID != "" && !ValidWorkItemID(in.SourceTaskID)) ||
		!utf8.ValidString(in.Description) || strings.ContainsRune(in.Description, 0) || utf8.RuneCountInString(in.Description) > 4096 {
		return invalid("invalid_version", "版本文件、来源或说明无效")
	}
	return nil
}

// Caller holds the project write guard and, for installations, the current editor grant.
func (s *Service) lockVersionWrite(ctx context.Context, tx *sql.Tx, actor Actor, projectID, recordID string) (recordAccess, error) {
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
			return recordAccess{}, err
		}
	}
	a, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return a, err
	}
	if err = a.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
		return a, err
	}
	return a, checkVersionField(ctx, a, recordID, false)
}

// Initial versions use Create admission and the assignments after all creation hooks.
func checkVersionField(ctx context.Context, a recordAccess, id string, initial bool) error {
	if err := a.requireRecordVisibility(ctx, id, true); err != nil {
		return err
	}
	if err := requireVersionRead(ctx, a, id); err != nil {
		return err
	}
	record, err := findFullRecord(ctx, a.tx, a.actor.TenantID(), a.projectID, id)
	if err != nil {
		return err
	}
	if !initial {
		action, err := a.loadRecordActionAccess(ctx, id)
		if err != nil {
			return err
		}
		if err = action.require(ctx, a, record, action.policy.Update, true); err != nil {
			return err
		}
	}
	policies, err := a.fieldPoliciesFor(ctx, record.TypeID, []string{versionField})
	if err != nil {
		return err
	}
	field, ok := policies[versionField]
	if !ok {
		return missingVersion()
	}
	allowed, err := a.allowsRecordFieldWrite(ctx, record, field, true)
	if err != nil {
		return err
	}
	if !allowed {
		return forbidden("field_write_forbidden", "当前身份没有版本写权限")
	}
	return nil
}

func (s *Service) AppendRecordVersion(ctx context.Context, actor Actor, projectID, recordID string, input workitemkit.VersionInput, key string) (RecordVersion, error) {
	if strings.TrimSpace(key) == "" || len(key) > 128 || strings.ContainsRune(key, 0) {
		return RecordVersion{}, invalid("invalid_idempotency_key", "追加版本须提供有效的幂等键")
	}
	if err := checkVersionInput(input); err != nil {
		return RecordVersion{}, err
	}
	var result RecordVersion
	err := s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, input.SourceTaskID == "", func(tx *sql.Tx, _ int64) error {
		scope := newIdempotencyReceiptScope(actor, projectID, "append_record_version", key)
		if err := lockIdempotencyReceiptScope(ctx, tx, scope); err != nil {
			return err
		}
		a, err := s.lockVersionWrite(ctx, tx, actor, projectID, recordID)
		if err != nil {
			return err
		}
		grant, err := fileGrantID(ctx, tx, actor.TenantID(), projectID, actor.InstallationID())
		if err != nil {
			return err
		}
		raw, err := json.Marshal(struct {
			Record string
			Grant  int64
			Input  workitemkit.VersionInput
		}{recordID, grant, input})
		if err != nil {
			return err
		}
		digest := sha256.Sum256(raw)
		receipt, err := lookupIdempotencyReceipt(ctx, tx, scope)
		if err != nil {
			return err
		}
		var id string
		if receipt != nil {
			if err = receipt.requireHash(digest, idempotencyConflictMessage); err != nil {
				return err
			}
			if err = json.Unmarshal(receipt.response, &id); err != nil {
				return err
			}
		} else {
			id, _, err = s.insertVersion(ctx, a, recordID, input, grant)
			if err != nil {
				return err
			}
			if err = saveIdempotencyReceipt(ctx, tx, scope, digest, id); err != nil {
				return err
			}
		}
		result, err = readRecordVersionTx(ctx, a, recordID, id)
		return err
	})
	if err != nil {
		return RecordVersion{}, err
	}
	return result, nil
}

func (c *RecordCreation) AddFirstVersion(ctx context.Context, record *Record) error {
	input := c.input.FirstVersion
	if input == nil {
		return nil
	}
	if err := checkVersionInput(*input); err != nil {
		return err
	}
	a := c.access
	if err := checkVersionField(ctx, a, record.ID, true); err != nil {
		return err
	}
	grant, err := fileGrantID(ctx, a.tx, a.actor.TenantID(), a.projectID, a.actor.InstallationID())
	if err != nil {
		return err
	}
	_, revision, err := c.service.insertVersion(ctx, a, record.ID, *input, grant)
	if err == nil {
		record.Revision = revision
	}
	return err
}

func (s *Service) insertVersion(ctx context.Context, a recordAccess, recordID string, input workitemkit.VersionInput, grant int64) (string, int64, error) {
	tx, tenant, project := a.tx, a.actor.TenantID(), a.projectID
	if source := input.SourceTaskID; source != "" {
		if err := a.requireRecordVisibility(ctx, source, true); err != nil {
			return "", 0, err
		}
		var linked bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM tasks t JOIN record_links l USING(tenant_id,project_id)
 WHERE (t.tenant_id,t.project_id,t.id)=($1,$2,$3)
 AND ((l.source_id,l.target_id)=(t.id,$4::uuid) OR (l.target_id,l.source_id)=(t.id,$4::uuid)))`, tenant, project, source, recordID).Scan(&linked)
		if err != nil {
			return "", 0, err
		}
		if !linked {
			return "", 0, invalid("invalid_version_source", "来源必须是已关联的任务")
		}
	}
	id, err := newSystemID()
	if err != nil {
		return "", 0, err
	}
	var number, revision int64
	err = tx.QueryRowContext(ctx, `UPDATE records SET media_version_no=media_version_no+1,revision=revision+1
 WHERE (tenant_id,project_id,id)=($1,$2,$3) AND deleted_at IS NULL AND archived_at IS NULL
 RETURNING media_version_no,revision`, tenant, project, recordID).Scan(&number, &revision)
	if err != nil {
		return "", 0, err
	}
	err = files.ConsumeVerifiedTx(ctx, tx, tenant, project, input.UploadID, a.actor.MemberID(), a.actor.InstallationID(), "record_version", grant)
	if errors.Is(err, files.ErrNotClaimable) {
		return "", 0, invalid("invalid_version_upload", "上传无效或已过期")
	}
	if err != nil {
		return "", 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_versions(tenant_id,project_id,record_id,id,version_no,file_id,description,source_task_id)
 VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,'')::uuid)`, tenant, project, recordID, id, number, input.UploadID, input.Description, input.SourceTaskID)
	if err != nil {
		return "", 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_field_clocks AS f(tenant_id,project_id,record_id,field_id,generation,changed_at)
 VALUES ($1,$2,$3,'sys_media_versions',1,clock_timestamp())
 ON CONFLICT(tenant_id,project_id,record_id,field_id) DO UPDATE SET generation=f.generation+1,changed_at=greatest(f.changed_at,excluded.changed_at)`, tenant, project, recordID)
	if err != nil {
		return "", 0, err
	}
	if _, err = media.EnqueueTx(ctx, tx, media.File{Tenant: tenant, Project: project, ID: input.UploadID}, media.Recipe, 1); err != nil {
		return "", 0, err
	}
	writer := s.searchWriter
	if writer == nil {
		writer = searchkit.WriterFrom(ctx)
	}
	if writer != nil {
		if err = writer.SyncRecordVersion(ctx, tx, tenant, project, recordID, id); err != nil {
			return "", 0, err
		}
	}
	err = s.appendProjectEvent(ctx, tx, a.actor, project, "asset.version.created", ProjectEventResource{Type: "work_item", ID: recordID, Revision: revision}, map[string]any{"versionId": id, "versionNo": number})
	return id, revision, err
}
