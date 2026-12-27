package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const recordBatchLifecycleOperation = "batch_record_lifecycle"

func normalizeRecordBatchLifecycle(input workitembiz.RecordBatchLifecycleInput) (workitembiz.RecordBatchLifecycleInput, error) {
	if (input.Action != "archive" && input.Action != "restore" && !isRecordRecycleAction(input.Action)) || input.ExpectedConfigRevision < 1 ||
		len(input.Items) == 0 || len(input.Items) > maxRecordBatchUpdateItems {
		return workitembiz.RecordBatchLifecycleInput{}, invalid("invalid_record_batch_lifecycle", "请选择有效操作，并提供配置修订号及 1 至 50 条工作项")
	}
	input.Items = slices.Clone(input.Items)
	slices.SortFunc(input.Items, func(a, b WorkItemBatchItem) int { return strings.Compare(a.ID, b.ID) })
	for i, item := range input.Items {
		if !item.Revision.Valid() || !workitembiz.ConfigIdentifier.MatchString(item.ID) || (i > 0 && input.Items[i-1].ID == item.ID) {
			return workitembiz.RecordBatchLifecycleInput{}, invalid("invalid_record_batch_lifecycle", "工作项标识须有效且不重复，修订号须有效")
		}
	}
	return input, nil
}

func recordBatchLifecycleHash(actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchLifecycleInput, order []string, confirmedPreview string) ([sha256.Size]byte, error) {
	encoded, err := json.Marshal(struct {
		TenantID, ProjectID, MemberID, Action string
		ConfigRevision                        int64
		Items                                 []WorkItemBatchItem
		ExecutionOrder                        []string
		ConfirmedPreview                      string
	}{actor.TenantID(), projectID, actor.MemberID(), input.Action, input.ExpectedConfigRevision, input.Items, order, confirmedPreview})
	if err != nil {
		return [sha256.Size]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

func invalidRecordBatchLifecyclePreview() error {
	return conflict("invalid_record_batch_lifecycle_preview", "批量操作的工作项、修订号或执行顺序已变化，请重新预检")
}

// PreviewRecordBatchLifecycle dry-runs a batch archive, restore, delete, or recover.
func (s *Service) PreviewRecordBatchLifecycle(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchLifecycleInput) (workitembiz.RecordBatchLifecyclePreview, error) {
	if actor.IsApplication() {
		return workitembiz.RecordBatchLifecyclePreview{}, applicationOperationForbidden()
	}
	input, err := normalizeRecordBatchLifecycle(input)
	if err != nil {
		return workitembiz.RecordBatchLifecyclePreview{}, err
	}
	var preview workitembiz.RecordBatchLifecyclePreview
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		var access recordAccess
		var revision int64
		if isRecordRecycleAction(input.Action) {
			access, revision, err = loadRecordRecycleAccess(ctx, tx, actor, projectID, false)
		} else {
			revision, _, err = authorizeRecordForm(ctx, tx, actor, projectID, true)
			if err == nil && revision == input.ExpectedConfigRevision {
				access, err = loadRecordAccess(ctx, tx, actor, projectID)
			}
		}
		if err != nil {
			return err
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		plan, err := s.planRecordBatchLifecycle(ctx, access, input)
		if err != nil {
			return err
		}
		preview = plan.preview
		return nil
	})
	if err != nil {
		return workitembiz.RecordBatchLifecyclePreview{}, err
	}
	return preview, nil
}

// ApplyRecordBatchLifecycle applies a previewed batch lifecycle change.
func (s *Service) ApplyRecordBatchLifecycle(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordBatchLifecycleInput) (workitembiz.RecordBatchLifecycleResult, error) {
	if actor.IsApplication() {
		return workitembiz.RecordBatchLifecycleResult{}, applicationOperationForbidden()
	}
	input, err := normalizeRecordBatchLifecycle(input)
	if err != nil {
		return workitembiz.RecordBatchLifecycleResult{}, err
	}
	previewBytes, err := hex.DecodeString(input.PreviewHash)
	if err != nil || len(previewBytes) != sha256.Size || input.PreviewHash != hex.EncodeToString(previewBytes) {
		return workitembiz.RecordBatchLifecycleResult{}, invalidRecordBatchLifecyclePreview()
	}
	if input.IdempotencyKey != "" && !workitembiz.ConfigIdentifier.MatchString(input.IdempotencyKey) {
		return workitembiz.RecordBatchLifecycleResult{}, invalid("invalid_idempotency_key", "幂等键须使用 1 至 128 个有效字符")
	}
	requestDigest, err := recordBatchLifecycleHash(actor, projectID, input, nil, input.PreviewHash)
	if err != nil {
		return workitembiz.RecordBatchLifecycleResult{}, err
	}
	receiptScope := workitemmodel.NewIdempotencyReceiptScope(actor, projectID, recordBatchLifecycleOperation, input.IdempotencyKey)
	var result workitembiz.RecordBatchLifecycleResult
	err = s.writeRecordBatchLifecycle(ctx, actor, projectID, input.Action, func(access recordAccess, revision int64) error {
		if input.IdempotencyKey != "" {
			replayed, err := access.replayRecordBatchLifecycle(ctx, receiptScope, requestDigest, &result)
			if err != nil || replayed {
				return err
			}
		}
		if revision != input.ExpectedConfigRevision {
			return staleRecordBatchConfig()
		}
		plan, err := s.planRecordBatchLifecycle(ctx, access, input)
		if err != nil {
			return err
		}
		if plan.blocked != nil {
			return plan.blocked
		}
		if plan.preview.PreviewHash != input.PreviewHash {
			return invalidRecordBatchLifecyclePreview()
		}
		if err := s.applyRecordBatchLifecycleChanges(ctx, access, input.Action, plan); err != nil {
			return err
		}
		ids := make([]string, 0, len(input.Items))
		for _, item := range input.Items {
			ids = append(ids, item.ID)
		}
		var revisions []WorkItemBatchItem
		if input.Action == recordDeleteAction {
			// These work items passed the delete action on the original graph.
			// Only their tombstone stamps enter the receipt after deletion.
			revisions, err = access.workItemRecycleBatchRevisions(ctx, ids)
		} else {
			revisions, err = access.lifecycleResultRevisions(ctx, ids)
		}
		if err != nil {
			return err
		}
		result = workitembiz.RecordBatchLifecycleResult{Action: input.Action, ConfigRevision: revision, Items: revisions}
		if input.IdempotencyKey != "" {
			return saveIdempotencyReceipt(ctx, access.tx, receiptScope, requestDigest,
				recordBatchLifecycleReceipt{RecordBatchLifecycleResult: result, ChangedIDs: plan.preview.ExecutionOrder})
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordBatchLifecycleResult{}, err
	}
	return result, nil
}

func (s *Service) writeRecordBatchLifecycle(ctx context.Context, actor workitembiz.Actor, projectID, action string,
	write func(recordAccess, int64) error,
) error {
	if isRecordRecycleAction(action) {
		return s.writeRecordRecycleTransaction(ctx, actor, projectID, write)
	}
	return s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		return write(access, revision)
	})
}

func (s *Service) applyRecordBatchLifecycleChanges(ctx context.Context, access recordAccess, action string, plan recordBatchLifecyclePlan) error {
	for _, id := range plan.preview.ExecutionOrder {
		record := plan.changes[id]
		var err error
		switch action {
		case recordDeleteAction:
			_, err = s.writeRecordDeleted(ctx, access, record)
		case recordRecoverAction:
			_, err = s.writeRecordRecovered(ctx, access, record)
		default:
			_, err = s.writeLifecycleChange(ctx, access, record, action == "archive")
		}
		if err != nil {
			return err
		}
	}
	switch action {
	case "restore":
		_, err := s.reconcileDeliverableAutomaticNodes(ctx, access.tx, access.actor, access.projectID, plan.preview.ExecutionOrder...)
		return err
	case "archive", recordDeleteAction:
		return s.reconcileClosedReviewIssues(ctx, access, plan.preview.ExecutionOrder...)
	default:
		return nil
	}
}

type recordBatchLifecyclePlan struct {
	preview workitembiz.RecordBatchLifecyclePreview
	changes map[string]workitembiz.Record
	blocked error
}

func (plan *recordBatchLifecyclePlan) blockItem(index int, err error) error {
	var domain *errs.Error
	if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
		return err
	}
	item := &plan.preview.Items[index]
	item.Allowed, item.WillChange, item.Code, item.Message = false, false, domain.Code, domain.Message
	if plan.blocked == nil {
		plan.blocked = err
	}
	return nil
}

func (s *Service) planRecordBatchLifecycle(ctx context.Context, access recordAccess, input workitembiz.RecordBatchLifecycleInput) (recordBatchLifecyclePlan, error) {
	plan := recordBatchLifecyclePlan{
		preview: workitembiz.RecordBatchLifecyclePreview{Action: input.Action, ConfigRevision: input.ExpectedConfigRevision,
			Items: make([]RecordBatchLifecyclePreviewItem, len(input.Items))},
		changes: make(map[string]workitembiz.Record, len(input.Items)),
	}
	archived := input.Action == "archive"
	recycle := isRecordRecycleAction(input.Action)
	var err error
	if archived || input.Action == recordDeleteAction {
		ids := make([]string, 0, len(input.Items))
		for _, item := range input.Items {
			ids = append(ids, item.ID)
		}
		access, err = access.loadRecordFacts(ctx, ids, authzsql.NotDeleted, factRequest{lifecycleOnly: true})
		if err != nil {
			return recordBatchLifecyclePlan{}, err
		}
	}
	for index, item := range input.Items {
		plan.preview.Items[index] = RecordBatchLifecyclePreviewItem{ID: item.ID, Allowed: true}
		record, err := access.loadRecordRecycleTarget(ctx, item.ID, input.Action == recordRecoverAction)
		if err == nil && recycle {
			err = access.requireRecordRecycleAction(ctx, record, input.Action, true)
		}
		if err == nil && !recycle {
			err = access.requireLifecycleAction(ctx, record, archived, true)
		}
		if err == nil {
			err = access.requireLifecycleRevision(ctx, record.ID, input.Action, item.Revision)
		}
		changes := recycle || (record.ArchivedAt != nil) != archived
		if err != nil {
			if err := plan.blockItem(index, err); err != nil {
				return recordBatchLifecyclePlan{}, err
			}
			continue
		}
		if changes {
			plan.changes[record.ID] = record
		}
	}
	if access.facts != nil && len(plan.changes) > 0 {
		// Only changing records can cease to be blockers in execution order.
		ids := slices.Collect(maps.Keys(plan.changes))
		access.facts.removals, err = loadRemovalReferences(ctx, access.tx, access.actor.TenantID(), access.projectID, ids, ids, recycle)
		if err != nil {
			return recordBatchLifecyclePlan{}, err
		}
		indexRemovalOrder(access.facts.removals, plan.changes)
	}
	if recycle {
		err = planRecordBatchOrder(&plan, input.Action == recordDeleteAction, true, func(record workitembiz.Record, earlier []string) error {
			return s.checkRecordRecycleChange(ctx, access, record, input.Action, earlier, plan.changes)
		})
	} else {
		err = s.planRecordLifecycleOrder(ctx, access, &plan, archived)
	}
	if err != nil {
		return recordBatchLifecyclePlan{}, err
	}
	if plan.blocked == nil {
		digest, err := recordBatchLifecycleHash(access.actor, access.projectID, input, plan.preview.ExecutionOrder, "")
		if err != nil {
			return recordBatchLifecyclePlan{}, err
		}
		plan.preview.CanApply = true
		plan.preview.PreviewHash = hex.EncodeToString(digest[:])
	} else {
		plan.preview.ExecutionOrder = nil
	}
	return plan, nil
}

func (access recordAccess) replayRecordBatchLifecycle(ctx context.Context, scope workitemmodel.IdempotencyReceiptScope, digest [sha256.Size]byte,
	result *workitembiz.RecordBatchLifecycleResult,
) (bool, error) {
	accepted, err := lookupIdempotencyReceipt(ctx, access.tx, scope)
	if err != nil || accepted == nil {
		return false, err
	}
	var receipt recordBatchLifecycleReceipt
	if err := json.Unmarshal(accepted.Response, &receipt); err != nil {
		return false, err
	}
	*result = receipt.RecordBatchLifecycleResult
	if !isRecordRecycleAction(result.Action) {
		ids := make([]string, 0, len(result.Items))
		for _, row := range result.Items {
			ids = append(ids, row.ID)
		}
		access, err = access.loadRecordFacts(ctx, ids, authzsql.NotDeleted, factRequest{lifecycleOnly: true})
		if err != nil {
			return false, err
		}
	}
	for _, row := range result.Items {
		if isRecordRecycleAction(result.Action) {
			if err := access.authorizeRecordRecycleReplay(ctx, row.ID, result.Action); err != nil {
				return false, err
			}
			continue
		}
		record, err := access.loadLifecycleRecord(ctx, row.ID)
		if err != nil {
			return false, err
		}
		if err := access.requireLifecycleAction(ctx, record, result.Action == "archive", true); err != nil {
			return false, err
		}
	}
	if err := accepted.RequireHash(digest, idempotencyConflictMessage); err != nil {
		return false, err
	}
	return true, nil
}

type recordBatchLifecycleReceipt struct {
	workitembiz.RecordBatchLifecycleResult
	ChangedIDs []string `json:"changedIds,omitempty"`
}

type recordLifecycleEdge struct {
	before, after string
}

func (s *Service) planRecordLifecycleOrder(ctx context.Context, access recordAccess, plan *recordBatchLifecyclePlan, archived bool) error {
	return planRecordBatchOrder(plan, archived, false, func(record workitembiz.Record, earlier []string) error {
		return s.checkLifecycleChange(ctx, access, record, archived, earlier)
	})
}

func planRecordBatchOrder(plan *recordBatchLifecyclePlan, removing, recycle bool,
	check func(workitembiz.Record, []string) error,
) error {
	if len(plan.changes) == 0 {
		return nil
	}
	blockedBy, dependents := recordBatchLifecycleDependencies(plan.changes, removing, recycle)
	processed := make(map[string]bool, len(plan.changes))
	// The items are sorted by ID. Pick the lowest ready ID at each step, and
	// expose only earlier successful changes to each ordinary lifecycle guard.
	for len(processed) < len(plan.changes) {
		next := -1
		for index, item := range plan.preview.Items {
			if _, changing := plan.changes[item.ID]; changing && !processed[item.ID] && blockedBy[item.ID] == 0 {
				next = index
				break
			}
		}
		if next < 0 {
			message := "所选工作项的归档或恢复顺序受循环依赖阻塞"
			if recycle {
				message = "所选工作项的删除或恢复顺序受循环依赖阻塞"
			}
			issue := conflict("record_batch_lifecycle_dependency_cycle", message)
			for index, item := range plan.preview.Items {
				if _, changing := plan.changes[item.ID]; changing && !processed[item.ID] {
					if err := plan.blockItem(index, issue); err != nil {
						return err
					}
				}
			}
			break
		}
		item := &plan.preview.Items[next]
		if err := check(plan.changes[item.ID], plan.preview.ExecutionOrder); err != nil {
			if err := plan.blockItem(next, err); err != nil {
				return err
			}
		} else {
			item.WillChange = true
			plan.preview.ExecutionOrder = append(plan.preview.ExecutionOrder, item.ID)
		}
		processed[item.ID] = true
		for _, dependent := range dependents[item.ID] {
			blockedBy[dependent]--
		}
	}
	return nil
}

func recordBatchLifecycleDependencies(changes map[string]workitembiz.Record, removing, recycle bool) (map[string]int, map[string][]string) {
	blockedBy := make(map[string]int, len(changes))
	dependents := make(map[string][]string, len(changes))
	seen := make(map[recordLifecycleEdge]bool)
	add := func(before, after string) {
		if removing {
			before, after = after, before
		}
		edge := recordLifecycleEdge{before: before, after: after}
		if !seen[edge] {
			seen[edge] = true
			blockedBy[after]++
			dependents[before] = append(dependents[before], after)
		}
	}
	for _, record := range changes {
		if owner, exists := changes[record.OwnerID]; exists {
			add(owner.ID, record.ID)
		}
		if !recycle && !removing && statusCategory(record.Workflow, record.Status) == "todo" {
			continue
		}
		for _, predecessorID := range record.PredecessorIDs {
			if predecessor, exists := changes[predecessorID]; exists && (recycle || statusCategory(predecessor.Workflow, predecessor.Status) != "done") {
				add(predecessor.ID, record.ID)
			}
		}
	}
	return blockedBy, dependents
}
