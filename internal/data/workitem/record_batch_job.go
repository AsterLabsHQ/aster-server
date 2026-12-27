package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

const (
	recordBatchQueue = "record_batch"
	recordBatchTTL   = 24 * time.Hour
	// Every group is one transaction, which holds the write lock of the project.
	recordBatchGroupSize = 50
	// A long batch gives way to the next one after this time.
	recordBatchTurn = 30 * time.Second

	maxRecordBatchItems      = 5000
	maxActiveRecordBatches   = 3
	maxListedRecordBatches   = 20
	maxTenantRunningBatches  = 2
	maxRecordBatchAttempts   = 3
	recordBatchCleanupAmount = 100
)

const recordBatchColumns = `b.id::text,b.action,b.status,cardinality(b.item_ids),b.tried_items-jsonb_array_length(b.rejections),
	jsonb_array_length(b.rejections),COALESCE(b.error_code,''),COALESCE(b.error_message,''),b.created_at,b.finished_at,b.expires_at,b.changes ? 'handover'`

func scanRecordBatch(row scanner) (workitembiz.RecordBatch, error) {
	var batch workitembiz.RecordBatch
	err := row.Scan(&batch.ID, &batch.Action, &batch.Status, &batch.TotalItems, &batch.ChangedItems, &batch.RejectedItems,
		&batch.ErrorCode, &batch.ErrorMessage, &batch.CreatedAt, &batch.FinishedAt, &batch.ExpiresAt, &batch.Handover)
	if errors.Is(err, sql.ErrNoRows) {
		return workitembiz.RecordBatch{}, missing("record_batch_not_found", "批量任务不存在或已过期")
	}
	return batch, err
}

func invalidRecordBatch(message string) error { return invalid("invalid_record_batch", message) }

// normalizeRecordBatch checks everything that does not depend on the work
// items, so that a wrong request fails at once.
func normalizeRecordBatch(actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchInput) error {
	if input.ExpectedConfigRevision < 1 || len(input.Items) == 0 || len(input.Items) > maxRecordBatchItems {
		return invalidRecordBatch("须提供有效的配置修订号和 1 至 5000 条工作项")
	}
	seen := make(map[string]bool, len(input.Items))
	for _, item := range input.Items {
		if !item.Revision.Valid() || !workitembiz.ValidWorkItemID(item.ID) || seen[item.ID] {
			return invalidRecordBatch("工作项标识须有效且不重复，须提供有效的工作项修订号")
		}
		seen[item.ID] = true
	}
	updates := input.Values != nil || input.AssigneeIDs != nil || input.Schedule != nil || input.SprintID.Changed()
	moves := input.Status != "" || input.TransitionValues != nil
	switch input.Action {
	case workitembiz.RecordBatchUpdate:
		if !updates || moves {
			return invalidRecordBatch("批量修改须提供字段、负责人、迭代或排期，且不能指定状态")
		}
	case workitembiz.RecordBatchTransition:
		if updates || input.Status == "" {
			return invalidRecordBatch("批量流转须指定目标状态，且不能同时修改字段、负责人、迭代或排期")
		}
	case workitembiz.RecordBatchArchive, workitembiz.RecordBatchDelete:
		if updates || moves {
			return invalidRecordBatch("批量归档和删除不能同时修改内容")
		}
		return nil
	default:
		return invalidRecordBatch("请选择有效的批量操作")
	}
	_, err := prepareRecordBatchGroup(actor, projectID, input.ExpectedConfigRevision, input.Action, input.RecordBatchChanges, input.Items[:1])
	if err != nil {
		return invalidRecordBatch("批量操作的变更无效")
	}
	return nil
}

// prepareRecordBatchGroup turns a group into the command of the direct batch
// operation, so that both follow the same rules.
func prepareRecordBatchGroup(actor workitembiz.Actor, projectID string, revision int64, action string, changes workitembiz.RecordBatchChanges, items []WorkItemBatchItem) (recordBatchUpdatePlan, error) {
	if action == workitembiz.RecordBatchTransition {
		input := workitembiz.RecordBatchTransitionInput{ExpectedConfigRevision: revision}
		for _, item := range items {
			input.Items = append(input.Items, RecordBatchTransitionItem{ID: item.ID, Revision: item.Revision,
				Status: changes.Status, TransitionValues: changes.TransitionValues})
		}
		return prepareRecordBatchTransition(actor, projectID, input)
	}
	input := workitembiz.RecordBatchUpdateInput{ExpectedConfigRevision: revision,
		Values: changes.Values, AssigneeIDs: changes.AssigneeIDs, Schedule: changes.Schedule, SprintID: changes.SprintID}
	for _, item := range items {
		input.Items = append(input.Items, workitembiz.RecordBatchUpdateItem{ID: item.ID, Revision: item.Revision})
	}
	return prepareRecordBatchUpdate(actor, projectID, input)
}

// authorizeRecordBatches admits members only. A batch outlives its request,
// and an installation token has no lasting identity to check again.
func authorizeRecordBatches(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID string) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	_, _, err := projectRoleAccess(ctx, tx, actor, projectID, false)
	return err
}

// CreateRecordBatch queues the change of up to 5000 work items.
func (s *Service) CreateRecordBatch(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchInput) (workitembiz.RecordBatch, error) {
	var batch workitembiz.RecordBatch
	if actor.IsApplication() {
		return batch, applicationOperationForbidden()
	}
	if err := normalizeRecordBatch(actor, projectID, input); err != nil {
		return batch, err
	}
	changes, err := json.Marshal(input.RecordBatchChanges)
	if err != nil {
		return batch, invalid("invalid_fields", "字段值不是有效的 JSON")
	}
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var revision int64
		if input.Action == workitembiz.RecordBatchDelete {
			_, revision, err = loadRecordRecycleAccess(ctx, tx, actor, projectID, false)
		} else {
			revision, _, err = authorizeRecordForm(ctx, tx, actor, projectID, true)
		}
		if err != nil {
			return err
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		items := input.Items
		if input.Action == workitembiz.RecordBatchArchive || input.Action == workitembiz.RecordBatchDelete {
			if items, err = orderRecordBatchRemoval(ctx, tx, actor.TenantID(), projectID, items); err != nil {
				return err
			}
		}
		batch, err = queueRecordBatch(ctx, tx, actor, projectID, input.Action, changes, items)
		return err
	})
	if err != nil {
		return workitembiz.RecordBatch{}, err
	}
	return batch, nil
}

func queueRecordBatch(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, action string,
	changes []byte, items []WorkItemBatchItem,
) (workitembiz.RecordBatch, error) {
	id, err := platformid.NewString()
	if err != nil {
		return workitembiz.RecordBatch{}, err
	}
	ids, revisions := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		ids[i], revisions[i] = item.ID, string(item.Revision)
	}
	scope := []any{actor.TenantID(), projectID, actor.MemberID()}
	rows, err := tx.QueryContext(ctx, `INSERT INTO record_batches AS b
			(tenant_id,project_id,member_id,id,action,changes,item_ids,item_revisions,expires_at)
		SELECT $1,$2,$3,$4::uuid,$5,$6::jsonb,$7::uuid[],$8::text[],now()+$9::bigint*interval '1 microsecond'
		WHERE (SELECT count(*) FROM record_batches active
			WHERE (active.tenant_id,active.project_id,active.member_id)=($1,$2,$3)
			AND active.status IN ('queued','running') AND active.expires_at>now())<$10
		RETURNING `+recordBatchColumns,
		append(scope, id, action, string(changes), ids, revisions, recordBatchTTL.Microseconds(), maxActiveRecordBatches)...)
	created, err := scanRows(rows, err, scanRecordBatch)
	if err != nil {
		return workitembiz.RecordBatch{}, err
	}
	if len(created) == 0 {
		return workitembiz.RecordBatch{}, conflict("record_batch_busy", "同一项目中最多同时进行 3 个批量任务，请等待其中一个完成")
	}
	return created[0], nil
}

// orderRecordBatchRemoval puts subtasks before their owner and successors
// before their predecessors, because the later one of each pair blocks the
// removal of the earlier one. Otherwise the submitted order stays.
func orderRecordBatchRemoval(ctx context.Context, tx *sql.Tx, tenantID, projectID string, items []WorkItemBatchItem) ([]WorkItemBatchItem, error) {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	rows, err := tx.QueryContext(ctx, `SELECT id::text,owner_id::text FROM tasks
		WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[]) AND owner_id=ANY($3::uuid[])
		UNION SELECT task_id::text,predecessor_id::text FROM task_dependencies
		WHERE (tenant_id,project_id)=($1,$2) AND task_id=ANY($3::uuid[]) AND predecessor_id=ANY($3::uuid[])`, tenantID, projectID, ids)
	edges, err := scanRows(rows, err, func(row scanner) (recordLifecycleEdge, error) {
		var edge recordLifecycleEdge
		err := row.Scan(&edge.before, &edge.after)
		return edge, err
	})
	if err != nil || len(edges) == 0 {
		return items, err
	}
	blockedBy, dependents := make(map[string]int), make(map[string][]string)
	for _, edge := range edges {
		blockedBy[edge.after]++
		dependents[edge.before] = append(dependents[edge.before], edge.after)
	}
	byID := make(map[string]WorkItemBatchItem, len(items))
	ready := make([]string, 0, len(items))
	for _, item := range items {
		byID[item.ID] = item
		if blockedBy[item.ID] == 0 {
			ready = append(ready, item.ID)
		}
	}
	ordered := make([]WorkItemBatchItem, 0, len(items))
	for next := 0; next < len(ready); next++ {
		id := ready[next]
		ordered = append(ordered, byID[id])
		delete(byID, id)
		for _, after := range dependents[id] {
			if blockedBy[after]--; blockedBy[after] == 0 {
				ready = append(ready, after)
			}
		}
	}
	// A cycle is reported on its items when they are tried.
	for _, item := range items {
		if _, left := byID[item.ID]; left {
			ordered = append(ordered, item)
		}
	}
	return ordered, nil
}

// RecordBatches lists the member's latest batches of a project.
func (s *Service) RecordBatches(ctx context.Context, actor workitembiz.Actor, projectID string) (workitembiz.RecordBatchList, error) {
	result := workitembiz.RecordBatchList{Items: []workitembiz.RecordBatch{}}
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := authorizeRecordBatches(ctx, tx, actor, projectID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+recordBatchColumns+` FROM record_batches b
			WHERE (b.tenant_id,b.project_id,b.member_id)=($1,$2,$3) AND b.expires_at>now()
			ORDER BY b.created_at DESC,b.id DESC LIMIT $4`, actor.TenantID(), projectID, actor.MemberID(), maxListedRecordBatches)
		items, err := scanRows(rows, err, scanRecordBatch)
		result.Items = append(result.Items, items...)
		return err
	})
	return result, err
}

// RecordBatch reads one of the member's batches.
func (s *Service) RecordBatch(ctx context.Context, actor workitembiz.Actor, projectID, batchID string) (workitembiz.RecordBatch, error) {
	var batch workitembiz.RecordBatch
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		err := authorizeRecordBatches(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		batch, err = scanRecordBatch(tx.QueryRowContext(ctx, `SELECT `+recordBatchColumns+` FROM record_batches b
			WHERE (b.tenant_id,b.project_id,b.member_id,b.id)=($1,$2,$3,$4::uuid) AND b.expires_at>now()`,
			actor.TenantID(), projectID, actor.MemberID(), batchID))
		return err
	})
	return batch, err
}

// RecordBatchRejections lists the work items that a batch could not change.
func (s *Service) RecordBatchRejections(ctx context.Context, actor workitembiz.Actor, projectID, batchID string) (workitembiz.RecordBatchRejectionList, error) {
	var result workitembiz.RecordBatchRejectionList
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := authorizeRecordBatches(ctx, tx, actor, projectID); err != nil {
			return err
		}
		var rejections []byte
		var handover bool
		err := tx.QueryRowContext(ctx, `SELECT rejections,changes ? 'handover' FROM record_batches
			WHERE (tenant_id,project_id,member_id,id)=($1,$2,$3,$4::uuid) AND expires_at>now()`,
			actor.TenantID(), projectID, actor.MemberID(), batchID).Scan(&rejections, &handover)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("record_batch_not_found", "批量任务不存在或已过期")
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(rejections, &result.Items); err != nil || !handover {
			return err
		}
		return filterHandoverRejections(ctx, tx, actor, projectID, &result)
	})
	if err != nil {
		return workitembiz.RecordBatchRejectionList{}, err
	}
	return result, nil
}

// CancelRecordBatch stops an unfinished batch. A group that is being changed
// at the same time either ends before or is rolled back.
func (s *Service) CancelRecordBatch(ctx context.Context, actor workitembiz.Actor, projectID, batchID string) (workitembiz.RecordBatch, error) {
	var batch workitembiz.RecordBatch
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		err := authorizeRecordBatches(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		scope := []any{actor.TenantID(), projectID, actor.MemberID(), batchID}
		batch, err = scanRecordBatch(tx.QueryRowContext(ctx, `SELECT `+recordBatchColumns+` FROM record_batches b
			WHERE (b.tenant_id,b.project_id,b.member_id,b.id)=($1,$2,$3,$4::uuid) AND b.expires_at>now() FOR UPDATE`, scope...))
		if err != nil || batch.FinishedAt != nil {
			return err
		}
		if err := jobs.SettleTx(ctx, tx, jobs.Key{Queue: recordBatchQueue, TenantID: actor.TenantID(), ScopeID: projectID, ID: batchID}); err != nil {
			return err
		}
		batch, err = scanRecordBatch(tx.QueryRowContext(ctx, `UPDATE record_batches b SET status='canceled',finished_at=now()
			WHERE (b.tenant_id,b.project_id,b.member_id,b.id)=($1,$2,$3,$4::uuid) RETURNING `+recordBatchColumns, scope...))
		return err
	})
	return batch, err
}

// Only the handover command can supply this stored selection.
type recordBatchChanges struct {
	workitembiz.RecordBatchChanges
	Handover *workitembiz.MemberHandoverInput `json:"handover,omitempty"`
}

type recordBatchJob struct {
	project  string
	id       string
	actor    workitembiz.Actor
	action   string
	changes  recordBatchChanges
	items    []WorkItemBatchItem
	tried    int
	attempts int
}

// The live lease of another worker hides a batch. A lease that is waiting for
// its next attempt hides it as well.
const recordBatchCandidateSQL = `SELECT b.tenant_id,b.project_id,b.id::text FROM record_batches b
	WHERE b.status IN ('queued','running') AND b.expires_at>statement_timestamp()
	AND (b.status='running' OR (SELECT count(*) FROM record_batches running
		WHERE running.tenant_id=b.tenant_id AND running.status='running' AND running.expires_at>statement_timestamp())<$2)
	AND NOT EXISTS (SELECT 1 FROM background_job_leases lease
		WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key)=($1,b.tenant_id,b.project_id,b.id::text)
		AND (lease.blocked_at IS NOT NULL OR lease.available_at>statement_timestamp() OR lease.leased_until>statement_timestamp()))
	ORDER BY b.queued_at,b.id LIMIT 16`

// RunNextRecordBatch changes the work items of one due batch, group by group,
// until the batch or its turn ends.
func (s *Service) RunNextRecordBatch(ctx context.Context) (bool, error) {
	rows, err := s.tx.DB().QueryContext(ctx, recordBatchCandidateSQL, recordBatchQueue, maxTenantRunningBatches)
	candidates, err := scanRows(rows, err, func(row scanner) (jobs.Key, error) {
		key := jobs.Key{Queue: recordBatchQueue}
		err := row.Scan(&key.TenantID, &key.ScopeID, &key.ID)
		return key, err
	})
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{RetryBase: 5 * time.Second, RetryLimit: 2 * time.Minute})
	for _, key := range candidates {
		job, lease, err := s.claimRecordBatch(ctx, store, key)
		if err != nil {
			return false, err
		}
		if lease != nil {
			return true, s.runRecordBatch(ctx, store, key, lease, job)
		}
	}
	return false, nil
}

// claimRecordBatch takes the lease and counts the attempt in one transaction.
// Every changed group resets the count, so it only grows without progress.
func (s *Service) claimRecordBatch(ctx context.Context, store *jobs.Store, key jobs.Key) (*recordBatchJob, *jobs.Lease, error) {
	admission, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	var job *recordBatchJob
	var lease *jobs.Lease
	err := s.tx.ReadWrite(admission, func(tx *sql.Tx) error {
		job, lease = &recordBatchJob{project: key.ScopeID, id: key.ID}, nil
		var memberID string
		var changes, items []byte
		err := tx.QueryRowContext(admission, `SELECT member_id,action,changes,tried_items,attempts,
				(SELECT jsonb_agg(jsonb_build_object('id',item.id,'revision',item.revision) ORDER BY item.position)
					FROM unnest(item_ids,item_revisions) WITH ORDINALITY AS item(id,revision,position))
			FROM record_batches WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)
			AND status IN ('queued','running') AND expires_at>clock_timestamp()
			FOR UPDATE SKIP LOCKED`, key.TenantID, key.ScopeID, key.ID).
			Scan(&memberID, &job.action, &changes, &job.tried, &job.attempts, &items)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := errors.Join(json.Unmarshal(changes, &job.changes), json.Unmarshal(items, &job.items)); err != nil {
			return err
		}
		subject, err := authz.NewMemberSubject(key.TenantID, memberID)
		if err != nil {
			return err
		}
		job.actor = workitembiz.Actor{Subject: subject, RequestID: key.ID}
		claimed, err := store.ClaimTx(admission, tx, key, time.Time{})
		if err != nil || claimed == nil {
			return err
		}
		if job.attempts >= maxRecordBatchAttempts {
			if err := store.Complete(admission, tx, claimed); err != nil {
				return err
			}
			return finishRecordBatchTx(admission, tx, key, unexpectedRecordBatchFailure())
		}
		job.attempts++
		lease = claimed
		_, err = tx.ExecContext(admission, `UPDATE record_batches SET status='running',attempts=$4
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID, job.attempts)
		return err
	})
	if err != nil {
		return nil, nil, err
	}
	return job, lease, nil
}

func unexpectedRecordBatchFailure() error {
	return invalid("record_batch_failed", "批量任务没有完成，已经修改的工作项保持不变，请重试其余部分")
}

// finishRecordBatchTx ends a batch, with an error if there is one.
func finishRecordBatchTx(ctx context.Context, tx *sql.Tx, key jobs.Key, failure error) error {
	code, message, err := rejectionReason(failure)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE record_batches SET status=CASE WHEN $4='' THEN 'completed' ELSE 'failed' END,
			finished_at=now(),error_code=NULLIF($4,''),error_message=CASE WHEN $4='' THEN NULL ELSE $5 END
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID, code, message)
	return err
}

func (s *Service) runRecordBatch(ctx context.Context, store *jobs.Store, key jobs.Key, lease *jobs.Lease, job *recordBatchJob) error {
	// A stopping process rolls the current group back. The next one repeats it.
	running, abandon := jobrunner.AdmissionContext(ctx)
	defer abandon()
	attempt, stop := store.KeepAlive(running, lease)
	runErr := s.changeRecordBatchItems(attempt, store, lease, job)
	stopping := errors.Is(running.Err(), context.Canceled)
	stop()
	if errors.Is(runErr, jobs.ErrLeaseLost) {
		return nil // The owner canceled the batch, or another worker has it.
	}
	_, _, unexpected := rejectionReason(runErr)
	settlement, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	err := s.tx.ReadWrite(settlement, func(tx *sql.Tx) error {
		var held bool
		err := tx.QueryRowContext(settlement, `SELECT true FROM record_batches
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) AND status='running' FOR UPDATE`, key.TenantID, key.ScopeID, key.ID).Scan(&held)
		if errors.Is(err, sql.ErrNoRows) {
			return jobs.ErrLeaseLost
		}
		if err != nil {
			return err
		}
		failure := runErr
		attempts := job.attempts
		if unexpected != nil {
			if stopping {
				attempts = max(0, attempts-1) // Not a failure of the batch.
			}
			outcome := jobs.Failure{Blocked: attempts >= maxRecordBatchAttempts}
			if !outcome.Blocked {
				if outcome, err = store.FailTx(settlement, tx, lease, "record_batch_failed"); err != nil {
					return err
				}
				if outcome.Blocked {
					return finishRecordBatchTx(settlement, tx, key, unexpectedRecordBatchFailure())
				}
				// A batch that waits must not hold one of the tenant's places.
				_, err = tx.ExecContext(settlement, `UPDATE record_batches SET status='queued',attempts=$4
					WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID, attempts)
				return err
			}
			failure = unexpectedRecordBatchFailure()
		}
		if err := store.Complete(settlement, tx, lease); err != nil {
			return err
		}
		if failure != nil || job.tried == len(job.items) {
			return finishRecordBatchTx(settlement, tx, key, failure)
		}
		_, err = tx.ExecContext(settlement, `UPDATE record_batches SET status='queued',queued_at=clock_timestamp(),attempts=0
			WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, key.TenantID, key.ScopeID, key.ID)
		return err
	})
	if errors.Is(err, jobs.ErrLeaseLost) {
		return nil
	}
	if err != nil {
		return err
	}
	if stopping {
		return nil
	}
	return unexpected
}

// recordBatchItemError is a rejection that belongs to one item of a group and
// appeared only while the group was being written.
type recordBatchItemError struct{ cause error }

func (err recordBatchItemError) Error() string { return err.cause.Error() }
func (err recordBatchItemError) Unwrap() error { return err.cause }

// changeRecordBatchItems changes group after group. A group that fails while it
// is written is repeated item by item, to find the ones to reject. Other
// rejections concern the batch as a whole and end it.
func (s *Service) changeRecordBatchItems(ctx context.Context, store *jobs.Store, lease *jobs.Lease, job *recordBatchJob) error {
	started, single := time.Now(), 0
	for job.tried < len(job.items) && time.Since(started) < recordBatchTurn {
		size := min(recordBatchGroupSize, len(job.items)-job.tried)
		if single > 0 {
			size = 1
			single--
		}
		items := job.items[job.tried : job.tried+size]
		settle := func(tx *sql.Tx, rejections []workitembiz.RecordBatchRejection) error {
			return job.advanceTx(ctx, tx, store, lease, size, rejections)
		}
		err := s.changeRecordBatchGroup(ctx, job, items, settle)
		var item recordBatchItemError
		if errors.As(err, &item) {
			code, message, unexpected := rejectionReason(item.cause)
			if unexpected != nil {
				return unexpected
			}
			if size > 1 {
				single = size
				continue
			}
			err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
				return settle(tx, []workitembiz.RecordBatchRejection{{ID: items[0].ID, Code: code, Message: message}})
			})
		}
		if err != nil {
			return err
		}
		job.tried += size
		job.attempts = 0
	}
	return nil
}

// advanceTx commits the progress together with the changes of a group, so that
// no group is applied twice or lost.
func (job *recordBatchJob) advanceTx(ctx context.Context, tx *sql.Tx, store *jobs.Store, lease *jobs.Lease, size int, rejections []workitembiz.RecordBatchRejection) error {
	encoded, err := json.Marshal(sliceOrEmpty(rejections))
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE record_batches SET tried_items=tried_items+$5,rejections=rejections||$6::jsonb,attempts=0
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid) AND status='running' AND tried_items=$4`,
		job.actor.TenantID(), job.project, job.id, job.tried, size, string(encoded))
	if err != nil {
		return err
	}
	if updated, err := result.RowsAffected(); err != nil || updated != 1 {
		return errors.Join(err, jobs.ErrLeaseLost)
	}
	return store.Fence(ctx, tx, lease)
}

func (s *Service) changeRecordBatchGroup(ctx context.Context, job *recordBatchJob, items []WorkItemBatchItem,
	settle func(*sql.Tx, []workitembiz.RecordBatchRejection) error,
) error {
	projectID := job.project
	if job.changes.Handover != nil {
		return s.changeHandoverGroup(ctx, job, items, settle)
	}
	if job.action == workitembiz.RecordBatchArchive || job.action == workitembiz.RecordBatchDelete {
		return s.writeRecordBatchLifecycle(ctx, job.actor, projectID, job.action, func(access recordAccess, revision int64) error {
			rejections, err := s.removeRecordBatchGroup(ctx, access, revision, job.action, items)
			if err != nil {
				return err
			}
			return settle(access.tx, rejections)
		})
	}
	guardTenant := job.action == workitembiz.RecordBatchTransition
	return s.writeProjectWithTenantGuard(ctx, job.actor, projectID, applicationScopeWorkItemsWrite, guardTenant, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, job.actor, projectID)
		if err != nil {
			return err
		}
		plan, err := prepareRecordBatchGroup(job.actor, projectID, revision, job.action, job.changes.RecordBatchChanges, items)
		if err != nil {
			return err
		}
		access.projectDefinitions = make(recordProjectDefinitions)
		access, err = s.checkBatch(ctx, access, plan)
		if err != nil {
			return err
		}
		var rejections []workitembiz.RecordBatchRejection
		accepted := make([]recordBatchUpdateEntry, 0, len(plan.items))
		for _, row := range plan.items {
			code, message, err := rejectionReason(row.rejected)
			if err != nil {
				return err
			}
			if code != "" {
				rejections = append(rejections, workitembiz.RecordBatchRejection{ID: row.id, Code: code, Message: message})
				continue
			}
			accepted = append(accepted, row)
		}
		plan.items = accepted
		if _, err := s.writeRecordBatchRows(ctx, access, plan); err != nil {
			return recordBatchItemError{err}
		}
		lifecycle := authzsql.Active
		if plan.operation == recordBatchTransitionOperation {
			lifecycle = authzsql.NotDeleted
		}
		if _, err := access.workItemBatchRevisions(ctx, plan.recordIDs(), lifecycle); err != nil {
			return recordBatchItemError{err}
		}
		return settle(tx, rejections)
	})
}

// removeRecordBatchGroup archives or deletes the items that nothing blocks. An
// item that a rejected one depends on is rejected in the next round.
func (s *Service) removeRecordBatchGroup(ctx context.Context, access recordAccess, revision int64, action string, items []WorkItemBatchItem) ([]workitembiz.RecordBatchRejection, error) {
	var rejections []workitembiz.RecordBatchRejection
	for len(items) > 0 {
		input, err := normalizeRecordBatchLifecycle(workitembiz.RecordBatchLifecycleInput{Action: action, ExpectedConfigRevision: revision, Items: items})
		if err != nil {
			return nil, err
		}
		plan, err := s.planRecordBatchLifecycle(ctx, access, input)
		if err != nil {
			return nil, err
		}
		if plan.blocked == nil {
			if err := s.applyRecordBatchLifecycleChanges(ctx, access, action, plan); err != nil {
				return nil, recordBatchItemError{err}
			}
			break
		}
		items = nil
		for i, item := range plan.preview.Items {
			if item.Allowed {
				items = append(items, input.Items[i])
				continue
			}
			rejections = append(rejections, workitembiz.RecordBatchRejection{ID: item.ID, Code: item.Code, Message: item.Message})
		}
		if len(items) == len(input.Items) {
			return nil, recordBatchItemError{plan.blocked}
		}
	}
	return rejections, nil
}

// CleanupExpiredRecordBatches forgets batches after their last day.
func (s *Service) CleanupExpiredRecordBatches(ctx context.Context) (int64, error) {
	var count int64
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `DELETE FROM record_batches b USING (
				SELECT tenant_id,project_id,id FROM record_batches WHERE expires_at<=now()
				ORDER BY expires_at LIMIT $1 FOR UPDATE SKIP LOCKED) due
			WHERE (b.tenant_id,b.project_id,b.id)=(due.tenant_id,due.project_id,due.id)
			RETURNING b.tenant_id,b.project_id,b.id::text`, recordBatchCleanupAmount)
		expired, err := scanRows(rows, err, func(row scanner) (jobs.Key, error) {
			key := jobs.Key{Queue: recordBatchQueue}
			err := row.Scan(&key.TenantID, &key.ScopeID, &key.ID)
			return key, err
		})
		if err != nil {
			return err
		}
		for _, key := range expired {
			if err := jobs.SettleTx(ctx, tx, key); err != nil {
				return err
			}
		}
		count = int64(len(expired))
		return nil
	})
	return count, err
}
