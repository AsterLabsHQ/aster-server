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

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	moveRecordOperation             = "move_record"
	recordMovedTerminationReasonID  = "moved"
	maxRecordMoveFieldMappings      = 200
	maxRecordMoveOptionMappings     = 500
	moveInvalidTargetProjectCode    = "invalid_move_target_project"
	moveInvalidFieldMappingCode     = "invalid_move_field_mapping"
	moveInvalidOptionMappingCode    = "invalid_move_option_mapping"
	moveInvalidPreviewCode          = "invalid_record_move_preview"
	moveStalePreviewCode            = "stale_record_move_preview"
	moveBlockedCode                 = "record_move_blocked"
	moveDeletedCode                 = "record_move_deleted"
	moveArchivedCode                = "record_move_archived"
	moveTerminatedCode              = "record_move_terminated"
	moveFrozenCode                  = "record_move_frozen"
	moveAlreadyCompletedCode        = "record_move_already_completed"
	moveActiveSprintCode            = "record_move_active_sprint"
	moveSubtaskCode                 = "record_move_subtask"
	moveHasActiveSubtasksCode       = "record_move_has_active_subtasks"
	moveTargetTypeMissingCode       = "record_move_target_type_missing"
	moveTargetTypeDisabledCode      = "record_move_target_type_disabled"
	moveMissingRequiredFieldsCode   = "record_move_missing_required_fields"
	moveBusinessLineRequiredCode    = "record_move_business_line_required"
	moveRequiredRoleMissingCode     = "record_move_required_role_missing"
	moveTargetAudienceForbiddenCode = "record_move_target_audience_forbidden"
)

type moveRecordReceipt struct {
	TargetProjectID string `json:"targetProjectId"`
	createRecordReceipt
}

type recordMovePlan struct {
	preview               workitembiz.RecordMovePreview
	blockedErr            error
	collapsedStateBlock   bool
	sourceConfigRev       int64
	targetConfigRev       int64
	sourceSpaceID         string
	targetSpaceID         string
	sourceWorkItemRev     workitembiz.WorkItemRevision
	before                workitembiz.Record
	targetKind            configmodel.ProjectWorkItemType
	targetWorkflowID      string
	targetStatusID        string
	targetBusinessLineID  string
	targetRoleAssignments map[string][]string
	createInput           workitembiz.CreateWorkItemInput
	followers             []string
	comments              []workitembiz.RecordComment
	includeComments       bool
}

func newRecordMovePlan(sourceRev, targetRev int64, includeComments bool) recordMovePlan {
	return recordMovePlan{
		sourceConfigRev: sourceRev,
		targetConfigRev: targetRev,
		includeComments: includeComments,
		preview: workitembiz.RecordMovePreview{
			MappedFields:     []workitemmodel.RecordTypeChangeFieldMappingPreview{},
			DroppedFieldIDs:  []string{},
			DroppedOptions:   []workitemmodel.RecordMoveDroppedOption{},
			MissingFieldIDs:  []string{},
			DroppedMemberIDs: []string{},
			Blockers:         []configmodel.ConfigurationIssue{},
		},
	}
}

func (p *recordMovePlan) block(code, message string) {
	p.preview.Blockers = append(p.preview.Blockers, configmodel.ConfigurationIssue{Code: code, Message: message})
	if p.blockedErr == nil {
		p.blockedErr = conflict(code, message)
	}
}

// Non-administrators receive one uniform dependency blocker so hidden subtasks
// or parent links cannot be distinguished by error code.
func (p *recordMovePlan) blockState(admin bool, code, message string) {
	if admin {
		p.block(code, message)
		return
	}
	if !p.collapsedStateBlock {
		p.collapsedStateBlock = true
		p.block(moveBlockedCode, "此工作项当前存在依赖或状态限制，暂时无法跨项目移动")
	}
}

func recordMoveIncludeComments(input workitembiz.RecordMoveInput) bool {
	return input.IncludeComments == nil || *input.IncludeComments
}

func validateRecordMoveActorAndInput(ctx context.Context, actor workitembiz.Actor, sourceProjectID, recordID string,
	input workitembiz.RecordMoveInput, revision workitembiz.WorkItemRevision, previewHash, idempotencyKey string, apply bool,
) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return automationmodel.AuthorityUnavailable()
	}
	if actor.Kind() != authz.Member {
		return forbidden("tenant_membership_required", "需要组织成员权限")
	}
	if !workitembiz.ConfigIdentifier.MatchString(sourceProjectID) || !workitembiz.ConfigIdentifier.MatchString(input.TargetProjectID) {
		return invalid("invalid_identifier", "请提供有效的项目标识")
	}
	if sourceProjectID == input.TargetProjectID {
		return invalid(moveInvalidTargetProjectCode, "目标项目不能与当前项目相同")
	}
	if !workitembiz.ValidWorkItemID(recordID) {
		return invalid("invalid_record_id", "请提供有效的工作项标识")
	}
	if input.TypeID != "" && !workitembiz.ConfigIdentifier.MatchString(input.TypeID) {
		return invalid("invalid_identifier", "请提供有效的目标工作项类型标识")
	}
	if len(input.FieldMapping) > maxRecordMoveFieldMappings {
		return invalid(moveInvalidFieldMappingCode, "字段映射数量超出限制")
	}
	seenSourceField := make(map[string]bool, len(input.FieldMapping))
	seenTargetField := make(map[string]bool, len(input.FieldMapping))
	for _, mapping := range input.FieldMapping {
		if !workitembiz.ConfigIdentifier.MatchString(mapping.SourceFieldID) ||
			!workitembiz.ConfigIdentifier.MatchString(mapping.TargetFieldID) ||
			seenSourceField[mapping.SourceFieldID] || seenTargetField[mapping.TargetFieldID] {
			return invalid(moveInvalidFieldMappingCode, "字段映射须为一一对应的有效字段标识")
		}
		seenSourceField[mapping.SourceFieldID] = true
		seenTargetField[mapping.TargetFieldID] = true
	}
	if len(input.OptionMapping) > maxRecordMoveOptionMappings {
		return invalid(moveInvalidOptionMappingCode, "选项映射数量超出限制")
	}
	type optionKey struct{ fieldID, optionID string }
	seenOption := make(map[optionKey]bool, len(input.OptionMapping))
	for _, mapping := range input.OptionMapping {
		key := optionKey{fieldID: mapping.SourceFieldID, optionID: mapping.SourceOptionID}
		if !workitembiz.ConfigIdentifier.MatchString(mapping.SourceFieldID) ||
			!workitembiz.ConfigIdentifier.MatchString(mapping.SourceOptionID) ||
			!workitembiz.ConfigIdentifier.MatchString(mapping.TargetOptionID) ||
			seenOption[key] {
			return invalid(moveInvalidOptionMappingCode, "选项映射须包含有效的字段与选项标识且不能重复")
		}
		seenOption[key] = true
	}
	if apply {
		if !revision.Valid() {
			return invalid("invalid_revision", "请提供有效的工作项修订号")
		}
		raw, err := hex.DecodeString(previewHash)
		if len(previewHash) != workflowMigrationDigestLength || err != nil || hex.EncodeToString(raw) != previewHash {
			return invalid(moveInvalidPreviewCode, "请提供有效的移动预览摘要")
		}
		if len(idempotencyKey) > 128 {
			return invalid("invalid_idempotency_key", "幂等键最多 128 字节")
		}
	}
	return nil
}

// PreviewRecordMove dry-runs moving one work item to another project.
func (s *Service) PreviewRecordMove(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.RecordMoveInput,
) (workitembiz.RecordMovePreview, error) {
	if err := validateRecordMoveActorAndInput(ctx, actor, projectID, recordID, input, "", "", "", false); err != nil {
		return workitembiz.RecordMovePreview{}, err
	}
	var preview workitembiz.RecordMovePreview
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
		if err != nil {
			return err
		}
		if !human {
			return forbidden("agent_token_read_only", "智能体成员令牌仅可用于获准的读取操作")
		}
		sourceRev, sourceRole, targetRev, targetRole, err := authorizeRecordMoveProjects(ctx, tx, actor, projectID, input.TargetProjectID, false)
		if err != nil {
			return err
		}
		sourceAccess := newRecordAccess(tx, actor, projectID)
		sourceAccess.admin, sourceAccess.projectEditor, sourceAccess.writing = sourceRole == "admin", sourceRole == "editor", false
		sourceAccess.projectDefinitions = make(recordProjectDefinitions)
		targetAccess := newRecordAccess(tx, actor, input.TargetProjectID)
		targetAccess.admin, targetAccess.projectEditor, targetAccess.writing = targetRole == "admin", targetRole == "editor", false
		targetAccess.projectDefinitions = make(recordProjectDefinitions)

		plan, err := s.planRecordMove(ctx, sourceAccess, targetAccess, sourceRev, targetRev, recordID, input)
		if err != nil {
			return err
		}
		preview = plan.preview
		return nil
	})
	if err != nil {
		return workitembiz.RecordMovePreview{}, err
	}
	return preview, nil
}

// MoveRecord creates the moved work item in the target project and terminates
// the original in one transaction after verifying the preview proof.
func (s *Service) MoveRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.RecordMoveInput, revision workitembiz.WorkItemRevision, previewHash, idempotencyKey string,
) (workitembiz.Record, error) {
	if err := validateRecordMoveActorAndInput(ctx, actor, projectID, recordID, input, revision, previewHash, idempotencyKey, true); err != nil {
		return workitembiz.Record{}, err
	}
	if s.recordCreation == nil {
		return workitembiz.Record{}, errors.New("work item creation use case not configured")
	}
	digestBody, err := json.Marshal(struct {
		SourceRecordID  string                                       `json:"sourceRecordId"`
		TargetProjectID string                                       `json:"targetProjectId"`
		TypeID          string                                       `json:"typeId,omitempty"`
		FieldMapping    []workitemmodel.RecordTypeChangeFieldMapping `json:"fieldMapping,omitempty"`
		OptionMapping   []workitemmodel.RecordMoveOptionMapping      `json:"optionMapping,omitempty"`
		IncludeComments bool                                         `json:"includeComments"`
		Revision        workitembiz.WorkItemRevision                 `json:"revision"`
		PreviewHash     string                                       `json:"previewHash"`
	}{
		SourceRecordID:  recordID,
		TargetProjectID: input.TargetProjectID,
		TypeID:          input.TypeID,
		FieldMapping:    input.FieldMapping,
		OptionMapping:   input.OptionMapping,
		IncludeComments: recordMoveIncludeComments(input),
		Revision:        revision,
		PreviewHash:     previewHash,
	})
	if err != nil {
		return workitembiz.Record{}, invalid("invalid_fields", "请求内容不是有效的 JSON")
	}
	scope := newIdempotencyReceiptScope(actor, projectID, moveRecordOperation, idempotencyKey)
	digest := sha256.Sum256(digestBody)

	var result workitembiz.Record
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		// Two-project lock order matches cross-space links and task templates:
		// tenants FOR SHARE, tenant_members + users FOR SHARE, then projects
		// and project_members FOR UPDATE in ascending project ID (COLLATE "C") order.
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID()); err != nil {
			return err
		}
		human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
		if err != nil {
			return err
		}
		if !human {
			return forbidden("agent_token_read_only", "智能体身份无权执行此操作")
		}
		sourceRev, sourceRole, targetRev, targetRole, err := authorizeRecordMoveProjects(ctx, tx, actor, projectID, input.TargetProjectID, true)
		if err != nil {
			return err
		}
		sourceAccess := newRecordAccess(tx, actor, projectID)
		sourceAccess.admin, sourceAccess.projectEditor, sourceAccess.writing = sourceRole == "admin", sourceRole == "editor", true
		sourceAccess.projectDefinitions = make(recordProjectDefinitions)
		targetAccess := newRecordAccess(tx, actor, input.TargetProjectID)
		targetAccess.admin, targetAccess.projectEditor, targetAccess.writing = targetRole == "admin", targetRole == "editor", true
		targetAccess.projectDefinitions = make(recordProjectDefinitions)

		if scope.key != "" {
			if err := lockIdempotencyReceiptScope(ctx, tx, scope); err != nil {
				return err
			}
			replay, err := s.replayMoveRecord(ctx, targetAccess, scope, digest)
			if err != nil || replay != nil {
				if replay != nil {
					result = *replay
				}
				return err
			}
		}

		plan, err := s.planRecordMove(ctx, sourceAccess, targetAccess, sourceRev, targetRev, recordID, input)
		if err != nil {
			return err
		}
		if plan.blockedErr != nil {
			return plan.blockedErr
		}
		if plan.preview.PreviewHash != previewHash {
			return conflict(moveStalePreviewCode, "移动预览已过期，请重新预览")
		}
		if err := sourceAccess.requireWorkItemRevision(ctx, plan.before.ID, revision); err != nil {
			return err
		}

		normalized, err := s.normalizeCreateRecordInput(actor, input.TargetProjectID, plan.createInput)
		if err != nil {
			return err
		}
		created, _, err := s.runRecordCreation(ctx, targetAccess, targetRev, normalized, recordCreationOptions{origin: "move"}, nil, false)
		if err != nil {
			return err
		}

		if err := copyRecordFollowersForMoveTx(ctx, tx, actor.TenantID(), input.TargetProjectID, created.ID, plan.followers); err != nil {
			return err
		}
		if plan.includeComments && len(plan.comments) > 0 {
			if err := s.copyRecordCommentsForMoveTx(ctx, tx, actor.TenantID(), input.TargetProjectID, created.ID, plan.comments); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_moves
			(tenant_id, source_project_id, source_record_id, target_project_id, target_record_id, moved_by_member_id)
			VALUES ($1, $2, $3::uuid, $4, $5::uuid, $6)`,
			actor.TenantID(), projectID, plan.before.ID, input.TargetProjectID, created.ID, actor.MemberID()); err != nil {
			return err
		}
		if _, err := s.executeRecordTermination(ctx, sourceAccess, plan.before, recordMovedTerminationReasonID, ""); err != nil {
			return err
		}

		projected, err := targetAccess.projectRecord(ctx, created)
		if err != nil {
			return err
		}
		projected.WorkItemRevision, err = targetAccess.workItemRevision(ctx, projected.ID, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		// Persist the receipt before attaching counterpart pointers so replays
		// always re-check live readability of the source item.
		if scope.key != "" {
			receipt := moveRecordReceipt{
				TargetProjectID: input.TargetProjectID,
				createRecordReceipt: createRecordReceipt{
					Record:           recordReceipt(projected, created.Values),
					WorkItemRevision: projected.WorkItemRevision,
				},
			}
			if err := saveIdempotencyReceipt(ctx, tx, scope, digest, receipt); err != nil {
				return err
			}
		}
		projected.MovedFrom, projected.MovedTo, err = loadRecordMoveReferencesTx(ctx, tx, actor, input.TargetProjectID, projected.ID)
		if err != nil {
			return err
		}
		result = projected
		return nil
	})
	if err != nil {
		return workitembiz.Record{}, err
	}
	return result, nil
}

// authorizeRecordMoveProjects locks both projects in ascending ID order when
// writing and ensures the caller has write membership in each published project.
func authorizeRecordMoveProjects(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor,
	sourceProjectID, targetProjectID string, write bool,
) (sourceRev int64, sourceRole string, targetRev int64, targetRole string, err error) {
	ordered := []string{sourceProjectID, targetProjectID}
	slices.Sort(ordered)
	revisions := make(map[string]int64, 2)
	roles := make(map[string]string, 2)
	for _, id := range ordered {
		rev, role, accessErr := projectRoleAccess(ctx, tx, actor, id, write)
		if accessErr != nil {
			return 0, "", 0, "", accessErr
		}
		revisions[id] = rev
		roles[id] = role
	}
	sourceRev, sourceRole = revisions[sourceProjectID], roles[sourceProjectID]
	targetRev, targetRole = revisions[targetProjectID], roles[targetProjectID]
	if sourceRole == "viewer" || targetRole == "viewer" {
		return 0, "", 0, "", forbidden("project_read_only", "当前成员没有项目写权限")
	}
	if sourceRev == 0 || targetRev == 0 {
		return 0, "", 0, "", conflict("project_unpublished", "项目配置尚未发布")
	}
	return sourceRev, sourceRole, targetRev, targetRole, nil
}

func (s *Service) replayMoveRecord(ctx context.Context, targetAccess recordAccess, scope idempotencyReceiptScope, digest [sha256.Size]byte) (*workitembiz.Record, error) {
	accepted, err := lookupIdempotencyReceipt(ctx, targetAccess.tx, scope)
	if err != nil || accepted == nil {
		return nil, err
	}
	var previous moveRecordReceipt
	if err := json.Unmarshal(accepted.response, &previous); err != nil {
		return nil, err
	}
	if previous.TargetProjectID != targetAccess.projectID {
		return nil, conflict("idempotency_conflict", idempotencyConflictMessage)
	}
	record, err := s.projectRecordReplay(ctx, targetAccess.tx, targetAccess, targetAccess.actor.TenantID(), targetAccess.projectID, previous.Record, false, previous.TaskTemplateSelectorFieldID)
	if err != nil {
		return nil, err
	}
	if err := accepted.requireHash(digest, idempotencyConflictMessage); err != nil {
		return nil, err
	}
	if !previous.WorkItemRevision.Valid() {
		return nil, errors.New("move work item receipt has no scoped revision")
	}
	record.MovedFrom, record.MovedTo, err = loadRecordMoveReferencesTx(ctx, targetAccess.tx, targetAccess.actor, targetAccess.projectID, record.ID)
	if err != nil {
		return nil, err
	}
	record.WorkItemRevision = previous.WorkItemRevision
	return &record, nil
}

func (s *Service) planRecordMove(ctx context.Context, sourceAccess, targetAccess recordAccess,
	sourceConfigRev, targetConfigRev int64, recordID string, input workitembiz.RecordMoveInput,
) (recordMovePlan, error) {
	includeComments := recordMoveIncludeComments(input)
	plan := newRecordMovePlan(sourceConfigRev, targetConfigRev, includeComments)

	before, isDeleted, err := loadRecordForTypeChange(ctx, sourceAccess, recordID)
	if err != nil {
		return plan, err
	}
	plan.before = before

	action, err := sourceAccess.loadRecordActionAccess(ctx, before.ID)
	if err != nil {
		return plan, err
	}
	if isDeleted && !sourceAccess.admin {
		canSeeDeleted, err := action.allowsRemoval(ctx, sourceAccess, before, action.policy.Delete, sourceAccess.writing)
		if err != nil {
			return plan, err
		}
		if !canSeeDeleted {
			return plan, invisibleRecord()
		}
	}
	if err := action.requireArchive(ctx, sourceAccess, before); err != nil {
		return plan, err
	}

	sourceDef, err := sourceAccess.projectDefinitions.load(ctx, sourceAccess.tx, sourceAccess.actor.TenantID(), sourceAccess.projectID, sourceConfigRev)
	if err != nil {
		return plan, err
	}
	targetDef, err := targetAccess.projectDefinitions.load(ctx, targetAccess.tx, targetAccess.actor.TenantID(), targetAccess.projectID, targetConfigRev)
	if err != nil {
		return plan, err
	}
	sourceKind, err := configuredProjectType(sourceDef, before.TypeID)
	if err != nil {
		return plan, err
	}
	plan.sourceSpaceID, err = loadProjectSpaceIDTx(ctx, sourceAccess.tx, sourceAccess.actor.TenantID(), sourceAccess.projectID)
	if err != nil {
		return plan, err
	}
	plan.targetSpaceID, err = loadProjectSpaceIDTx(ctx, targetAccess.tx, targetAccess.actor.TenantID(), targetAccess.projectID)
	if err != nil {
		return plan, err
	}

	// Resolve target type and verify target create rights before inspecting
	// target fields or blockers so unauthorized callers cannot probe target schema.
	targetKind, targetMissing, targetDisabled := resolveMoveTargetType(sourceKind, targetDef, input.TypeID)
	if !targetMissing {
		plan.targetKind = targetKind
		plan.preview.TargetType = &workitemmodel.RecordMoveTargetType{
			ID:   targetKind.ID,
			Key:  targetKind.Key,
			Name: targetKind.Name,
		}
		if err := requireTargetTypeCreateAccess(ctx, targetAccess, targetKind); err != nil {
			return plan, err
		}
	}

	if isDeleted {
		plan.block(moveDeletedCode, "回收站中的工作项无法跨项目移动")
	}
	if before.ArchivedAt != nil {
		plan.block(moveArchivedCode, "已归档的工作项无法跨项目移动")
	}
	if before.Termination != nil {
		plan.block(moveTerminatedCode, "已终止的工作项无法跨项目移动")
	}
	if before.Freeze != nil {
		plan.block(moveFrozenCode, "已冻结的工作项无法跨项目移动")
	}
	if !isDeleted && before.ArchivedAt == nil && before.Termination == nil {
		category := statusCategory(before.Workflow, before.Status)
		if category == "done" {
			plan.block(moveAlreadyCompletedCode, "已完成的工作项无法跨项目移动")
		}
		if sourceKind.Sprint != nil && len(sourceKind.Sprint.ItemRelationIDs) > 0 && category == "in_progress" {
			plan.block(moveActiveSprintCode, "进行中的迭代不能跨项目移动")
		}
	}
	if before.OwnerID != "" {
		if sourceAccess.admin {
			plan.block(moveSubtaskCode, "子任务不能跨项目移动")
		} else {
			parentErr := sourceAccess.checkRecordVisibility(ctx, before.OwnerID, authzsql.NotDeleted)
			if parentErr == nil {
				plan.block(moveSubtaskCode, "子任务不能跨项目移动")
			} else if errs.HasCode(parentErr, "record_not_found") {
				plan.blockState(false, moveSubtaskCode, "子任务不能跨项目移动")
			} else {
				return plan, parentErr
			}
		}
	}
	if err := checkRecordTerminationChildren(ctx, sourceAccess.tx, sourceAccess.actor.TenantID(), sourceAccess.projectID, before.ID); err != nil {
		if errs.HasCode(err, "record_has_active_children") {
			plan.blockState(sourceAccess.admin, moveHasActiveSubtasksCode, "请先完成、终止或归档此工作项下尚未结束的子任务")
		} else {
			return plan, err
		}
	}

	if targetMissing {
		plan.block(moveTargetTypeMissingCode, "目标项目中不存在可用的目标工作项类型")
	} else if targetDisabled {
		plan.block(moveTargetTypeDisabledCode, "目标工作项类型已停用，无法移动到此类型")
	}

	if !isDeleted {
		plan.sourceWorkItemRev, err = sourceAccess.workItemRevision(ctx, before.ID, authzsql.NotDeleted)
		if err != nil {
			return plan, err
		}
	}

	staysBehind, err := loadRecordMoveStaysBehindTx(ctx, sourceAccess, action, before)
	if err != nil {
		return plan, err
	}
	if includeComments {
		comments, omitted, err := loadRecordMoveCommentsTx(ctx, sourceAccess.tx, sourceAccess.actor.TenantID(), sourceAccess.projectID, before.ID)
		if err != nil {
			return plan, err
		}
		plan.comments = comments
		staysBehind.OmittedCommentCount = omitted
	}

	// Filter source fields strictly to those the caller can read so hidden
	// fields leave no trace in mappings, dropped lists, file counts, or hash.
	visibleSourceKind, visibleSourceFields, visibleSourceValues, err := filterReadableSourceFieldsForMove(ctx, sourceAccess, sourceDef, sourceKind, before)
	if err != nil {
		return plan, err
	}
	// File bindings are unique per (tenant_id, project_id, file_id), so no
	// attachment file can be rebound across projects.
	staysBehind.FileCount += countAttachmentFilesInValues(visibleSourceFields, visibleSourceValues)

	if targetMissing || targetDisabled {
		plan.preview.StaysBehind = staysBehind
		plan.preview.CanMove = len(plan.preview.Blockers) == 0
		plan.preview.PreviewHash, err = computeRecordMovePreviewHash(sourceAccess, targetAccess, plan, input)
		return plan, err
	}

	allTargetFields := projectTypeFields(targetDef, targetKind)
	readableTargetFields, writableTargetFields, err := loadTargetCreateFieldPermissions(ctx, targetAccess, targetKind, allTargetFields)
	if err != nil {
		return plan, err
	}
	if !targetAccess.admin {
		for _, m := range input.FieldMapping {
			if _, ok := readableTargetFields[m.TargetFieldID]; !ok {
				return plan, invalid(moveInvalidFieldMappingCode, "映射的来源字段和目标字段必须存在且可写")
			}
			if !writableTargetFields[m.TargetFieldID] {
				return plan, forbidden("field_write_forbidden", "当前成员无权在创建时写入目标字段")
			}
		}
	}
	mappableTargetFields := allTargetFields
	if !targetAccess.admin {
		mappableTargetFields = make(map[string]configmodel.Field, len(allTargetFields))
		for id, field := range allTargetFields {
			if writableTargetFields[id] {
				mappableTargetFields[id] = field
			}
		}
	}

	explicitMap, mappingProblem := validateFieldMappings(visibleSourceFields, mappableTargetFields, input.FieldMapping)
	switch mappingProblem {
	case fieldMappingInvalidField:
		return plan, invalid(moveInvalidFieldMappingCode, "映射的来源字段和目标字段必须存在且可写")
	case fieldMappingKindMismatch:
		return plan, invalid(moveInvalidFieldMappingCode, "仅支持将相同类型的字段进行映射")
	}

	fieldTargets := resolveTypeChangeFieldTargets(visibleSourceKind, visibleSourceFields, targetKind, mappableTargetFields, visibleSourceValues, explicitMap)
	optionOverrides, err := validateMoveOptionMappings(visibleSourceFields, mappableTargetFields, fieldTargets, input.OptionMapping)
	if err != nil {
		return plan, err
	}

	sourceFollowers, err := loadRecordFollowersForMoveTx(ctx, sourceAccess.tx, sourceAccess.actor.TenantID(), sourceAccess.projectID, before.ID)
	if err != nil {
		return plan, err
	}
	targetActiveMembers, err := loadTargetActiveMembersForMove(ctx, targetAccess.tx, targetAccess.actor.TenantID(), targetAccess.projectID,
		visibleSourceFields, visibleSourceValues, before, sourceFollowers, plan.comments)
	if err != nil {
		return plan, err
	}
	for i := range plan.comments {
		var keptMentions []string
		for _, memberID := range plan.comments[i].MentionMemberIDs {
			if targetActiveMembers[memberID] {
				keptMentions = append(keptMentions, memberID)
			}
		}
		plan.comments[i].MentionMemberIDs = keptMentions
	}

	droppedMemberSet := make(map[string]bool)
	droppedOptionList := []workitemmodel.RecordMoveDroppedOption{}

	mappedValues, mappedPreviews, droppedFieldIDs := planMoveFieldValues(
		visibleSourceKind, visibleSourceFields, mappableTargetFields,
		visibleSourceValues, fieldTargets, optionOverrides, targetActiveMembers,
		func(opt workitemmodel.RecordMoveDroppedOption) { droppedOptionList = append(droppedOptionList, opt) },
		func(memberID string) { droppedMemberSet[memberID] = true },
	)
	plan.preview.StaysBehind = staysBehind
	plan.preview.MappedFields = mappedPreviews
	plan.preview.DroppedFieldIDs = droppedFieldIDs
	plan.preview.DroppedOptions = droppedOptionList

	effectiveValues := maps.Clone(mappedValues)
	if effectiveValues == nil {
		effectiveValues = make(map[string]json.RawMessage)
	}
	for _, binding := range targetKind.FieldBindings {
		if _, set := effectiveValues[binding.FieldID]; !set && len(binding.DefaultValue) > 0 && !recordValueCleared(binding.DefaultValue) {
			effectiveValues[binding.FieldID] = binding.DefaultValue
		}
	}

	allMissingFieldIDs := collectTypeChangeMissingRequiredFields(targetDef, targetKind, allTargetFields, effectiveValues)
	if targetAccess.admin {
		plan.preview.MissingFieldIDs = allMissingFieldIDs
		if len(allMissingFieldIDs) > 0 {
			plan.block(moveMissingRequiredFieldsCode, "目标类型还有必填字段未填写")
		}
	} else {
		visibleMissing := make([]string, 0, len(allMissingFieldIDs))
		hasHiddenMissing := false
		for _, fieldID := range allMissingFieldIDs {
			if readableTargetFields[fieldID] {
				visibleMissing = append(visibleMissing, fieldID)
			} else {
				hasHiddenMissing = true
			}
		}
		plan.preview.MissingFieldIDs = visibleMissing
		if len(visibleMissing) > 0 {
			plan.block(moveMissingRequiredFieldsCode, "目标类型还有必填字段未填写")
		}
		if hasHiddenMissing {
			plan.blockState(false, moveMissingRequiredFieldsCode, "目标类型还有必填字段未填写")
		}
	}

	// Carry business line only when both projects belong to the same space.
	var carriedBusinessLineID string
	if plan.sourceSpaceID == plan.targetSpaceID && before.BusinessLineID != "" &&
		(targetKind.BusinessLineForm == nil || targetKind.BusinessLineForm.CreateMode != projectBusinessLineCreateHidden) {
		dirRev, dirErr := readCreateBusinessLineDirectoryRevision(ctx, targetAccess.tx, targetAccess.actor.TenantID(), plan.targetSpaceID, targetAccess.writing)
		if dirErr != nil {
			return plan, dirErr
		}
		if dirRev > 0 {
			if _, _, routingErr := readActiveBusinessLineRouting(ctx, targetAccess.tx, targetAccess.actor.TenantID(), plan.targetSpaceID, before.BusinessLineID); routingErr == nil {
				carriedBusinessLineID = before.BusinessLineID
			} else if !errs.HasCode(routingErr, "invalid_business_line") {
				return plan, routingErr
			}
		}
	}

	blSelection, blErr := resolveProjectCreateBusinessLine(ctx, targetAccess.tx, targetAccess.actor.TenantID(), targetAccess.projectID,
		targetKind.BusinessLineForm, effectiveValues, createBusinessLineChoice{lineID: carriedBusinessLineID}, false)
	if blErr != nil {
		var domain *errs.Error
		if errors.As(blErr, &domain) {
			plan.block(moveBusinessLineRequiredCode, domain.Message)
		} else {
			return plan, blErr
		}
	}
	plan.targetBusinessLineID = blSelection.id

	assignees := make([]string, 0, len(before.AssigneeIDs))
	for _, memberID := range before.AssigneeIDs {
		if targetActiveMembers[memberID] {
			assignees = append(assignees, memberID)
		} else {
			droppedMemberSet[memberID] = true
		}
	}
	for _, memberID := range sourceFollowers {
		if targetActiveMembers[memberID] {
			plan.followers = append(plan.followers, memberID)
		}
	}

	roleAssignments, roleOverrides := planMoveRoleAssignments(
		sourceDef, sourceKind, targetDef, targetKind,
		before, targetAccess.admin, blSelection.routingKey, effectiveValues, targetActiveMembers,
		func(memberID string) { droppedMemberSet[memberID] = true },
	)

	plan.preview.DroppedMemberIDs = slices.Sorted(maps.Keys(droppedMemberSet))
	if plan.preview.DroppedMemberIDs == nil {
		plan.preview.DroppedMemberIDs = []string{}
	}

	workflowID := selectRecordCreationWorkflowForBusinessLine(targetKind, "", effectiveValues, blSelection.routingKey)
	targetFlow, err := workitemmodel.BuildRecordFlow(targetDef, targetKind, workflowID, defaultWorkflow())
	if err != nil {
		return plan, err
	}
	plan.targetWorkflowID = workflowID
	plan.targetStatusID = targetFlow.InitialStatusID

	inactiveRoles, err := effectiveInactiveRecordRoleIDs(targetKind, roleOverrides, blSelection.routingKey, effectiveValues)
	if err != nil {
		return plan, err
	}
	probe := workitembiz.Record{
		TypeID:          targetKind.ID,
		Title:           before.Title,
		Status:          targetFlow.InitialStatusID,
		BusinessLineID:  blSelection.id,
		Values:          effectiveValues,
		AssigneeIDs:     assignees,
		RoleAssignments: roleAssignments,
		WorkflowID:      workflowID,
	}
	probe.SetInactiveRoleIDs(inactiveRoles)
	targetFlow.Apply(&probe, workflowID)
	if err := targetAccess.applyRecordRoleDefaults(ctx, targetKind, roleAssignments, &probe, blSelection.routingKey, blSelection.ancestorRoutingKeys...); err != nil {
		return plan, err
	}
	plan.targetRoleAssignments = probe.RoleAssignments
	if err := validateCreateFormRoles(targetDef, targetKind, probe.RoleAssignments, probe.InactiveRoleIDs()...); err != nil {
		var domain *errs.Error
		if errors.As(err, &domain) {
			plan.block(moveRequiredRoleMissingCode, "目标创建表单要求为必填角色分配成员")
		} else {
			return plan, err
		}
	}
	if !targetAccess.admin {
		if err := targetAccess.checkProspectiveNewRecordAudience(ctx, probe); err != nil {
			var domain *errs.Error
			if errors.As(err, &domain) {
				plan.block(moveTargetAudienceForbiddenCode, "目标项目中的新工作项对当前成员不可见")
			} else {
				return plan, err
			}
		}
	}

	createInput := workitembiz.CreateWorkItemInput{
		TypeID:                  targetKind.ID,
		Title:                   before.Title,
		BusinessLineID:          carriedBusinessLineID,
		Values:                  mappedValues,
		AssigneeIDs:             assignees,
		RoleAssignments:         roleAssignments,
		RoleAppearanceOverrides: roleOverrides,
		TaskTemplate:            &workitemmodel.CreateRecordTaskTemplateInput{Skip: true},
	}
	if before.Schedule != nil {
		copied := *before.Schedule
		if before.Schedule.EstimateMinutes != nil {
			minutes := *before.Schedule.EstimateMinutes
			copied.EstimateMinutes = &minutes
		}
		createInput.Schedule = &copied
	}
	plan.createInput = createInput
	plan.preview.CanMove = len(plan.preview.Blockers) == 0
	plan.preview.PreviewHash, err = computeRecordMovePreviewHash(sourceAccess, targetAccess, plan, input)
	return plan, err
}

func resolveMoveTargetType(sourceKind configmodel.ProjectWorkItemType, targetDef configmodel.ProjectDefinition, explicitTypeID string) (configmodel.ProjectWorkItemType, bool, bool) {
	if explicitTypeID != "" {
		for _, kind := range targetDef.Types {
			if kind.ID == explicitTypeID {
				return kind, false, kind.Disabled
			}
		}
		return configmodel.ProjectWorkItemType{}, true, false
	}
	var disabledMatch *configmodel.ProjectWorkItemType
	for i := range targetDef.Types {
		kind := targetDef.Types[i]
		if kind.Key != sourceKind.Key {
			continue
		}
		if !kind.Disabled {
			return kind, false, false
		}
		if disabledMatch == nil {
			disabledMatch = &targetDef.Types[i]
		}
	}
	if disabledMatch != nil {
		return *disabledMatch, false, true
	}
	return configmodel.ProjectWorkItemType{}, true, false
}

func filterReadableSourceFieldsForMove(ctx context.Context, sourceAccess recordAccess, sourceDef configmodel.ProjectDefinition,
	sourceKind configmodel.ProjectWorkItemType, before workitembiz.Record,
) (configmodel.ProjectWorkItemType, map[string]configmodel.Field, map[string]json.RawMessage, error) {
	allFields := projectTypeFields(sourceDef, sourceKind)
	if sourceAccess.admin {
		return sourceKind, allFields, before.Values, nil
	}
	fieldIDSet := make(map[string]struct{}, len(allFields)+len(before.Values))
	for id := range allFields {
		fieldIDSet[id] = struct{}{}
	}
	for id := range before.Values {
		fieldIDSet[id] = struct{}{}
	}
	policies, err := sourceAccess.fieldPoliciesFor(ctx, before.TypeID, slices.Collect(maps.Keys(fieldIDSet)))
	if err != nil {
		return configmodel.ProjectWorkItemType{}, nil, nil, err
	}
	readable := make(map[string]bool, len(fieldIDSet))
	for id := range fieldIDSet {
		policy, exists := policies[id]
		if !exists {
			continue
		}
		allowed, err := sourceAccess.allowsRecordField(ctx, before, policy.read, sourceAccess.writing)
		if err != nil {
			return configmodel.ProjectWorkItemType{}, nil, nil, err
		}
		if allowed {
			readable[id] = true
		}
	}
	filteredKind := sourceKind
	filteredKind.FieldBindings = make([]configmodel.ProjectFieldBinding, 0, len(sourceKind.FieldBindings))
	for _, b := range sourceKind.FieldBindings {
		if readable[b.FieldID] {
			filteredKind.FieldBindings = append(filteredKind.FieldBindings, b)
		}
	}
	filteredFields := make(map[string]configmodel.Field, len(readable))
	for id, field := range allFields {
		if readable[id] {
			filteredFields[id] = field
		}
	}
	filteredValues := make(map[string]json.RawMessage, len(before.Values))
	for id, raw := range before.Values {
		if readable[id] {
			filteredValues[id] = raw
		}
	}
	return filteredKind, filteredFields, filteredValues, nil
}

func loadTargetCreateFieldPermissions(ctx context.Context, targetAccess recordAccess,
	targetKind configmodel.ProjectWorkItemType, targetFields map[string]configmodel.Field,
) (map[string]bool, map[string]bool, error) {
	readable := make(map[string]bool, len(targetFields))
	writable := make(map[string]bool, len(targetFields))
	if targetAccess.admin {
		for id := range targetFields {
			readable[id] = true
			writable[id] = true
		}
		return readable, writable, nil
	}
	policies, err := targetAccess.fieldPoliciesFor(ctx, targetKind.ID, slices.Collect(maps.Keys(targetFields)))
	if err != nil {
		return nil, nil, err
	}
	createProbe := workitembiz.Record{TypeID: targetKind.ID}
	for id := range targetFields {
		policy, exists := policies[id]
		if !exists {
			continue
		}
		canRead, err := targetAccess.allowsRecordField(ctx, createProbe, policy.read, targetAccess.writing)
		if err != nil {
			return nil, nil, err
		}
		if !canRead {
			continue
		}
		readable[id] = true
		canWrite, err := targetAccess.allowsRecordFieldWrite(ctx, createProbe, policy, targetAccess.writing)
		if err != nil {
			return nil, nil, err
		}
		if canWrite {
			writable[id] = true
		}
	}
	return readable, writable, nil
}

func validateMoveOptionMappings(
	sourceFields, targetFields map[string]configmodel.Field,
	fieldTargets map[string]string,
	mappings []workitemmodel.RecordMoveOptionMapping,
) (map[string]map[string]string, error) {
	if len(mappings) == 0 {
		return nil, nil
	}
	overrides := make(map[string]map[string]string)
	for _, mapping := range mappings {
		srcField, srcOK := sourceFields[mapping.SourceFieldID]
		dstID := fieldTargets[mapping.SourceFieldID]
		dstField, dstOK := targetFields[dstID]
		if !srcOK || !dstOK || (srcField.Kind != "select" && srcField.Kind != "multi_select") || srcField.Kind != dstField.Kind {
			return nil, invalid(moveInvalidOptionMappingCode, "选项映射须指向已映射的选择字段")
		}
		if !slices.ContainsFunc(srcField.Options, func(opt configmodel.Option) bool { return opt.ID == mapping.SourceOptionID }) {
			return nil, invalid(moveInvalidOptionMappingCode, "来源选项不存在")
		}
		if !selectableCopyOptions(dstField.Options)[mapping.TargetOptionID] {
			return nil, invalid(moveInvalidOptionMappingCode, "目标选项须为可用且可选的叶子选项")
		}
		if overrides[mapping.SourceFieldID] == nil {
			overrides[mapping.SourceFieldID] = make(map[string]string)
		}
		overrides[mapping.SourceFieldID][mapping.SourceOptionID] = mapping.TargetOptionID
	}
	return overrides, nil
}

func planMoveFieldValues(
	sourceKind configmodel.ProjectWorkItemType,
	sourceFields, targetFields map[string]configmodel.Field,
	sourceValues map[string]json.RawMessage,
	fieldTargets map[string]string,
	optionOverrides map[string]map[string]string,
	targetActiveMembers map[string]bool,
	onDroppedOption func(workitemmodel.RecordMoveDroppedOption),
	onDroppedMember func(string),
) (map[string]json.RawMessage, []workitemmodel.RecordTypeChangeFieldMappingPreview, []string) {
	mappedValues := make(map[string]json.RawMessage)
	mappedPreviews := make([]workitemmodel.RecordTypeChangeFieldMappingPreview, 0, len(sourceKind.FieldBindings))
	droppedSet := make(map[string]bool)

	orderedSources := make([]string, 0, len(sourceKind.FieldBindings)+len(sourceValues))
	seenSource := make(map[string]bool)
	for _, binding := range sourceKind.FieldBindings {
		if field, ok := sourceFields[binding.FieldID]; ok && field.Kind != formulaFieldKind {
			orderedSources = append(orderedSources, binding.FieldID)
			seenSource[binding.FieldID] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(sourceValues)) {
		if !seenSource[id] && sourceFields[id].Kind != formulaFieldKind {
			orderedSources = append(orderedSources, id)
		}
	}

	for _, srcID := range orderedSources {
		dstID := fieldTargets[srcID]
		srcField, hasSrcField := sourceFields[srcID]
		raw := sourceValues[srcID]
		hasValue := len(raw) > 0 && !recordValueCleared(raw)

		if hasSrcField && srcField.Kind == attachmentFieldKind {
			droppedSet[srcID] = true
			continue
		}

		if dstID == "" {
			if hasValue || hasSrcField {
				droppedSet[srcID] = true
			}
			continue
		}

		dstField := targetFields[dstID]
		if !hasValue {
			id := dstID
			mappedPreviews = append(mappedPreviews, workitemmodel.RecordTypeChangeFieldMappingPreview{SourceFieldID: srcID, TargetFieldID: &id})
			continue
		}

		converted, keep, _ := convertFieldValueWithOptions(srcField, dstField, raw, targetActiveMembers, fieldValueConversionOptions{
			optionOverrides: optionOverrides[srcID],
			dropAttachments: true,
			onDroppedOption: func(sourceOptionID, label string) {
				onDroppedOption(workitemmodel.RecordMoveDroppedOption{
					SourceFieldID:  srcID,
					TargetFieldID:  dstID,
					SourceOptionID: sourceOptionID,
					Label:          label,
				})
			},
			onDroppedMember: onDroppedMember,
		})
		if keep {
			mappedValues[dstID] = converted
			id := dstID
			mappedPreviews = append(mappedPreviews, workitemmodel.RecordTypeChangeFieldMappingPreview{SourceFieldID: srcID, TargetFieldID: &id})
		} else {
			droppedSet[srcID] = true
		}
	}

	droppedFieldIDs := slices.Sorted(maps.Keys(droppedSet))
	if droppedFieldIDs == nil {
		droppedFieldIDs = []string{}
	}
	return mappedValues, mappedPreviews, droppedFieldIDs
}

func countAttachmentFilesInValues(fields map[string]configmodel.Field, values map[string]json.RawMessage) int {
	files := make(map[string]bool)
	for fieldID, raw := range values {
		if len(raw) == 0 || recordValueCleared(raw) {
			continue
		}
		field, ok := fields[fieldID]
		if !ok {
			continue
		}
		if field.Kind == attachmentFieldKind {
			if ids, err := parseAttachmentFieldIDs(raw); err == nil {
				for _, id := range ids {
					files[id] = true
				}
			}
		} else if field.Kind == compoundFieldKind {
			if rows, err := parseCompoundFieldRows(raw); err == nil {
				children := indexBy(field.Children, func(c configmodel.CompoundFieldChild) string { return c.ID })
				for _, row := range rows {
					for childID, cell := range row {
						if child, ok := children[childID]; ok && child.Kind == attachmentFieldKind {
							if ids, err := parseAttachmentFieldIDs(cell); err == nil {
								for _, id := range ids {
									files[id] = true
								}
							}
						}
					}
				}
			}
		}
	}
	return len(files)
}

// planMoveRoleAssignments matches source roles to target roles by role key
// under the same creation rule that copyRecord uses.
func planMoveRoleAssignments(
	sourceDef configmodel.ProjectDefinition,
	sourceKind configmodel.ProjectWorkItemType,
	targetDef configmodel.ProjectDefinition,
	targetKind configmodel.ProjectWorkItemType,
	before workitembiz.Record,
	targetAdmin bool,
	businessLineRouting string,
	effectiveValues map[string]json.RawMessage,
	targetActiveMembers map[string]bool,
	onDroppedMember func(string),
) (map[string][]string, map[string]bool) {
	if !targetAdmin || len(before.RoleAssignments) == 0 {
		return nil, nil
	}
	sourceRoles := indexBy(projectWorkflowRoleDefinitions(sourceDef, sourceKind), func(r configmodel.ProjectRoleDefinition) string { return r.ID })
	targetRoles := indexBy(projectWorkflowRoleDefinitions(targetDef, targetKind), func(r configmodel.ProjectRoleDefinition) string { return r.ID })
	targetByKey := make(map[string]configmodel.ProjectRoleDefinition, len(targetKind.RoleIDs))
	for _, roleID := range targetKind.RoleIDs {
		if def, ok := targetRoles[roleID]; ok && def.Key != "" {
			if _, exists := targetByKey[def.Key]; !exists {
				targetByKey[def.Key] = def
			}
		}
	}

	assignments := make(map[string][]string)
	var overrides map[string]bool
	for _, srcRoleID := range slices.Sorted(maps.Keys(before.RoleAssignments)) {
		srcMembers := before.RoleAssignments[srcRoleID]
		if len(srcMembers) == 0 {
			continue
		}
		srcRole, ok := sourceRoles[srcRoleID]
		if !ok || srcRole.Key == "" {
			continue
		}
		dstRole, ok := targetByKey[srcRole.Key]
		if !ok {
			continue
		}
		var active []string
		for _, memberID := range srcMembers {
			if targetActiveMembers[memberID] {
				active = append(active, memberID)
			} else {
				onDroppedMember(memberID)
			}
		}
		if len(active) == 0 {
			continue
		}
		if !dstRole.Multiple && len(active) > 1 {
			active = active[:1]
		}
		policy := targetKind.RoleAppearancePolicies[dstRole.ID]
		if !roleAppearsByDefault(policy, businessLineRouting, effectiveValues) {
			if !canOverrideRecordRoleAppearance(policy) {
				continue
			}
			if overrides == nil {
				overrides = make(map[string]bool)
			}
			overrides[dstRole.ID] = true
		}
		assignments[dstRole.ID] = active
	}
	if len(assignments) == 0 {
		return nil, nil
	}
	return assignments, overrides
}

func loadProjectSpaceIDTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (string, error) {
	var spaceID string
	err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id, id) = ($1, $2)`, tenantID, projectID).Scan(&spaceID)
	return spaceID, err
}

func loadRecordFollowersForMoveTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT member_id FROM record_followers
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid)
		ORDER BY member_id COLLATE "C"`, tenantID, projectID, recordID)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		return id, row.Scan(&id)
	})
}

func loadTargetActiveMembersForMove(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID string,
	sourceFields map[string]configmodel.Field, sourceValues map[string]json.RawMessage,
	before workitembiz.Record, followers []string, comments []workitembiz.RecordComment,
) (map[string]bool, error) {
	candidates := make(map[string]struct{})
	for _, id := range before.AssigneeIDs {
		candidates[id] = struct{}{}
	}
	for _, members := range before.RoleAssignments {
		for _, id := range members {
			candidates[id] = struct{}{}
		}
	}
	for _, id := range followers {
		candidates[id] = struct{}{}
	}
	for _, c := range comments {
		for _, id := range c.MentionMemberIDs {
			candidates[id] = struct{}{}
		}
	}
	for fieldID, raw := range sourceValues {
		if field, ok := sourceFields[fieldID]; ok {
			collectNewFieldMembers(candidates, field, nil, raw)
		}
	}
	return loadActiveProjectMemberSet(ctx, tx, tenantID, targetProjectID, candidates)
}

// loadRecordMoveStaysBehindTx counts only links and work-time entries that the
// caller is authorized to read so hidden peers or team time never leak.
func loadRecordMoveStaysBehindTx(ctx context.Context, access recordAccess, action recordActionAccess, before workitembiz.Record) (workitemmodel.RecordMoveStaysBehind, error) {
	var out workitemmodel.RecordMoveStaysBehind
	tx, tenantID, projectID, recordID := access.tx, access.actor.TenantID(), access.projectID, before.ID
	memberID := access.memberID()

	var localLinks, crossLinks int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_links l
		JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) =
			(l.tenant_id, l.project_id, CASE WHEN l.source_id = $3::uuid THEN l.target_id ELSE l.source_id END)
		WHERE (l.tenant_id, l.project_id) = ($1, $2)
		  AND (l.source_id = $3::uuid OR l.target_id = $3::uuid)
		  AND `+authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted)+`
		  AND ($5::boolean OR NOT EXISTS (
			SELECT 1 FROM relation_defs rd
			WHERE (rd.tenant_id, rd.project_id, rd.id) = (l.tenant_id, l.project_id, l.relation_id)
			  AND rd.target_field_id IS NOT NULL
			  AND NOT EXISTS (
				SELECT 1 FROM field_defs sel
				JOIN records tgt ON (tgt.tenant_id, tgt.project_id, tgt.id) = (l.tenant_id, l.project_id, l.target_id)
				WHERE (sel.tenant_id, sel.project_id, sel.type_id, sel.id) =
					(tgt.tenant_id, tgt.project_id, tgt.type_id, rd.target_field_id)
				  AND `+authzsql.FieldReadable(authzsql.Table("tgt"), authzsql.Table("sel"), authzsql.Param(4), authzsql.Param(5))+`
			  )
		  ))`,
		tenantID, projectID, recordID, memberID, access.admin).Scan(&localLinks); err != nil {
		return out, err
	}
	if err := tx.QueryRowContext(ctx, `WITH `+authzsql.AccessibleProjectsMemberCTE+`
		SELECT count(*) FROM cross_space_record_links l
		JOIN cross_space_relations def ON (def.tenant_id, def.id) = (l.tenant_id, l.relation_id)
		CROSS JOIN LATERAL (SELECT l.source_project_id = $3 AND l.source_record_id = $4::uuid AS outbound) dir
		JOIN accessible_projects peer_project ON peer_project.id = CASE WHEN dir.outbound THEN l.target_project_id ELSE l.source_project_id END
		JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) =
			(l.tenant_id, peer_project.id, CASE WHEN dir.outbound THEN l.target_record_id ELSE l.source_record_id END)
		WHERE l.tenant_id = $1 AND def.state = 'active'
		  AND ((l.source_project_id, l.source_record_id) = ($3, $4::uuid) OR (l.target_project_id, l.target_record_id) = ($3, $4::uuid))
		  AND `+authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(2), authzsql.Ref("peer_project.admin"), authzsql.Active),
		tenantID, memberID, projectID, recordID).Scan(&crossLinks); err != nil {
		return out, err
	}
	out.RelationCount = localLinks + crossLinks

	canReadTeamWorkTime := false
	if action.policy.TeamWorkTime != nil {
		var err error
		canReadTeamWorkTime, err = action.allowsAction(ctx, access, before, action.policy.TeamWorkTime, access.writing, true)
		if err != nil {
			return out, err
		}
	}
	switch {
	case canReadTeamWorkTime && access.admin:
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM work_time_entries
			WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid) AND voided_at IS NULL`,
			tenantID, projectID, recordID).Scan(&out.WorkTimeEntryCount); err != nil {
			return out, err
		}
	case canReadTeamWorkTime:
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM work_time_entries e
			WHERE (e.tenant_id, e.project_id, e.record_id) = ($1, $2, $3::uuid) AND e.voided_at IS NULL
			  AND (e.member_id = $4 OR e.node_id = '' OR COALESCE((
				SELECT NOT COALESCE((node.def->>'restricted')::boolean, false)
				FROM project_record_flows f
				CROSS JOIN LATERAL jsonb_array_elements(f.snapshot #> '{nodeFlow,nodes}') node(def)
				WHERE (f.tenant_id, f.project_id, f.config_revision, f.type_id, f.flow_key) =
					(e.tenant_id, e.project_id, e.workflow_config_revision, e.workflow_type_id, e.workflow_id)
				  AND node.def->>'id' = e.node_id LIMIT 1
			  ), false))`,
			tenantID, projectID, recordID, memberID).Scan(&out.WorkTimeEntryCount); err != nil {
			return out, err
		}
	default:
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM work_time_entries
			WHERE (tenant_id, project_id, record_id, member_id) = ($1, $2, $3::uuid, $4) AND voided_at IS NULL`,
			tenantID, projectID, recordID, memberID).Scan(&out.WorkTimeEntryCount); err != nil {
			return out, err
		}
	}

	if err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM record_plan_revisions WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid))
		OR EXISTS (SELECT 1 FROM record_plan_drafts WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid)),
		(SELECT count(*) FROM record_comment_files f JOIN record_comments c
			ON (c.tenant_id,c.project_id,c.record_id,c.id)=(f.tenant_id,f.project_id,f.record_id,f.comment_id)
			WHERE (f.tenant_id,f.project_id,f.record_id)=($1,$2,$3::uuid) AND c.deleted_at IS NULL)`,
		tenantID, projectID, recordID).Scan(&out.HasPlan, &out.FileCount); err != nil {
		return out, err
	}
	return out, nil
}

func loadRecordMoveCommentsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) ([]workitembiz.RecordComment, int, error) {
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_comments
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid) AND deleted_at IS NULL`,
		tenantID, projectID, recordID).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return nil, 0, nil
	}
	// A recent reply may need a deleted root or one beyond the move limit.
	rows, err := tx.QueryContext(ctx, `WITH newest AS (
		SELECT id, parent_comment_id
		FROM record_comments
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid) AND deleted_at IS NULL
		ORDER BY created_at DESC, id DESC
		LIMIT $4
	)
	SELECT `+recordCommentReadColumns+` FROM record_comments
	WHERE (tenant_id,project_id,record_id)=($1,$2,$3::uuid)
		AND id IN (SELECT id FROM newest UNION SELECT parent_comment_id FROM newest WHERE parent_comment_id IS NOT NULL)
	ORDER BY created_at DESC,record_comments.id DESC`, tenantID, projectID, recordID, workitembiz.MaxMoveComments)
	items, err := scanRows(rows, err, scanRecordComment)
	if err != nil {
		return nil, 0, err
	}
	// Reserve the root before accepting a reply, even at the cap.
	selected := make(map[string]bool, len(items))
	for _, item := range items {
		if len(selected) == workitembiz.MaxMoveComments {
			break
		}
		if item.Deleted {
			continue
		}
		if parent := item.ParentCommentID; parent != "" && !selected[parent] {
			if len(selected)+2 > workitembiz.MaxMoveComments {
				continue
			}
			selected[parent] = true
		}
		selected[item.ID] = true
	}
	omitted := total
	comments := make([]workitembiz.RecordComment, 0, len(selected))
	// Insert roots first so the FK holds even with equal timestamps.
	slices.Reverse(items)
	for _, reply := range []bool{false, true} {
		for _, item := range items {
			if !selected[item.ID] || (item.ParentCommentID != "") != reply {
				continue
			}
			if !item.Deleted {
				omitted--
			}
			comments = append(comments, item)
		}
	}
	return comments, omitted, nil
}

func copyRecordFollowersForMoveTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID, targetRecordID string, followers []string) error {
	for _, memberID := range followers {
		if err := requireRecordFollowerTarget(ctx, tx, tenantID, targetProjectID, targetRecordID, memberID); err != nil {
			if errs.HasCode(err, "record_follower_member_not_found") {
				continue
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_followers (tenant_id, project_id, record_id, member_id)
			VALUES ($1, $2, $3::uuid, $4) ON CONFLICT (tenant_id, project_id, record_id, member_id) DO NOTHING`,
			tenantID, targetProjectID, targetRecordID, memberID); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) copyRecordCommentsForMoveTx(ctx context.Context, tx *sql.Tx, tenantID, targetProjectID, targetRecordID string, comments []workitembiz.RecordComment) error {
	targetIDs := make(map[string]string, len(comments))
	for _, item := range comments {
		newID, err := newSystemID()
		if err != nil {
			return err
		}
		targetIDs[item.ID] = newID
		// Deleted roots need a nonempty storage value without copying the original text.
		if _, err := tx.ExecContext(ctx, `INSERT INTO record_comments
			(id, tenant_id, project_id, record_id, author_member_id, body, revision, created_at, updated_at, parent_comment_id, deleted_at)
			VALUES ($1::uuid, $2, $3, $4::uuid, NULLIF($5, ''), CASE WHEN $10 THEN '-' ELSE $6 END, 1, $7, $8,
				NULLIF($9,'')::uuid, CASE WHEN $10 THEN $8::timestamptz END)`,
			newID, tenantID, targetProjectID, targetRecordID, item.AuthorMemberID, item.Body, item.CreatedAt, item.UpdatedAt,
			targetIDs[item.ParentCommentID], item.Deleted); err != nil {
			return err
		}
		if item.Deleted {
			continue
		}
		if len(item.MentionMemberIDs) > 0 {
			// Retain only mentions of active target members who can read the new item.
			if _, err := tx.ExecContext(ctx, `INSERT INTO record_comment_mentions
				(tenant_id, project_id, record_id, comment_id, member_id, first_mentioned_at, first_mentioned_revision)
				SELECT $1, $2, $3::uuid, $4::uuid, member.id, $6, 1
				FROM records item
				JOIN project_members membership ON (membership.tenant_id, membership.project_id) = (item.tenant_id, item.project_id)
				JOIN tenant_members member ON (member.tenant_id, member.id) = (membership.tenant_id, membership.member_id)
				LEFT JOIN users account ON account.id = member.user_id
				WHERE (item.tenant_id, item.project_id, item.id) = ($1, $2, $3::uuid)
				  AND membership.member_id = ANY($5::text[])
				  AND member.status = 'active' AND (member.user_id IS NULL OR account.status = 'active')
				  AND `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("member.id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
				ON CONFLICT (tenant_id, project_id, record_id, comment_id, member_id) DO NOTHING`,
				tenantID, targetProjectID, targetRecordID, newID, item.MentionMemberIDs, item.CreatedAt); err != nil {
				return err
			}
		}
		item.ID, item.RecordID, item.ParentCommentID, item.Revision = newID, targetRecordID, targetIDs[item.ParentCommentID], 1
		if err := s.syncRecordCommentSearchDocument(ctx, tx, tenantID, targetProjectID, item); err != nil {
			return err
		}
	}
	return nil
}

func computeRecordMovePreviewHash(sourceAccess, targetAccess recordAccess, plan recordMovePlan, input workitembiz.RecordMoveInput) (string, error) {
	type commentDigestItem struct {
		ID               string   `json:"id"`
		ParentCommentID  string   `json:"parentCommentId,omitempty"`
		Deleted          bool     `json:"deleted,omitempty"`
		AuthorMemberID   string   `json:"authorMemberId,omitempty"`
		Revision         int64    `json:"revision"`
		MentionMemberIDs []string `json:"mentionMemberIds,omitempty"`
	}
	commentDigest := make([]commentDigestItem, 0, len(plan.comments))
	for _, c := range plan.comments {
		commentDigest = append(commentDigest, commentDigestItem{
			ID:               c.ID,
			ParentCommentID:  c.ParentCommentID,
			Deleted:          c.Deleted,
			AuthorMemberID:   c.AuthorMemberID,
			Revision:         c.Revision,
			MentionMemberIDs: c.MentionMemberIDs,
		})
	}
	payload := struct {
		Version                string                                              `json:"version"`
		TenantID               string                                              `json:"tenantId"`
		MemberID               string                                              `json:"memberId"`
		SourceAdmin            bool                                                `json:"sourceAdmin"`
		TargetAdmin            bool                                                `json:"targetAdmin"`
		SourceProjectID        string                                              `json:"sourceProjectId"`
		SourceConfigRev        int64                                               `json:"sourceConfigRev"`
		SourceSpaceID          string                                              `json:"sourceSpaceId"`
		SourceRecordID         string                                              `json:"sourceRecordId"`
		SourceWorkItemRevision workitembiz.WorkItemRevision                        `json:"sourceWorkItemRevision,omitempty"`
		SourceTypeID           string                                              `json:"sourceTypeId"`
		SourceStatus           string                                              `json:"sourceStatus"`
		TargetProjectID        string                                              `json:"targetProjectId"`
		TargetConfigRev        int64                                               `json:"targetConfigRev"`
		TargetSpaceID          string                                              `json:"targetSpaceId"`
		TargetType             *workitemmodel.RecordMoveTargetType                 `json:"targetType,omitempty"`
		TargetWorkflowID       string                                              `json:"targetWorkflowId,omitempty"`
		TargetStatusID         string                                              `json:"targetStatusId,omitempty"`
		TargetBusinessLineID   string                                              `json:"targetBusinessLineId,omitempty"`
		TargetRoleAssignments  map[string][]string                                 `json:"targetRoleAssignments,omitempty"`
		FieldMapping           []workitemmodel.RecordTypeChangeFieldMapping        `json:"fieldMapping,omitempty"`
		OptionMapping          []workitemmodel.RecordMoveOptionMapping             `json:"optionMapping,omitempty"`
		IncludeComments        bool                                                `json:"includeComments"`
		CreateInput            workitembiz.CreateWorkItemInput                     `json:"createInput"`
		Followers              []string                                            `json:"followers,omitempty"`
		Comments               []commentDigestItem                                 `json:"comments,omitempty"`
		MappedFields           []workitemmodel.RecordTypeChangeFieldMappingPreview `json:"mappedFields"`
		DroppedFieldIDs        []string                                            `json:"droppedFieldIds"`
		DroppedOptions         []workitemmodel.RecordMoveDroppedOption             `json:"droppedOptions"`
		MissingFieldIDs        []string                                            `json:"missingFieldIds"`
		DroppedMemberIDs       []string                                            `json:"droppedMemberIds"`
		StaysBehind            workitemmodel.RecordMoveStaysBehind                 `json:"staysBehind"`
		Blockers               []configmodel.ConfigurationIssue                    `json:"blockers"`
	}{
		Version:                "record-move-v1",
		TenantID:               sourceAccess.actor.TenantID(),
		MemberID:               sourceAccess.memberID(),
		SourceAdmin:            sourceAccess.admin,
		TargetAdmin:            targetAccess.admin,
		SourceProjectID:        sourceAccess.projectID,
		SourceConfigRev:        plan.sourceConfigRev,
		SourceSpaceID:          plan.sourceSpaceID,
		SourceRecordID:         plan.before.ID,
		SourceWorkItemRevision: plan.sourceWorkItemRev,
		SourceTypeID:           plan.before.TypeID,
		SourceStatus:           plan.before.Status,
		TargetProjectID:        targetAccess.projectID,
		TargetConfigRev:        plan.targetConfigRev,
		TargetSpaceID:          plan.targetSpaceID,
		TargetType:             plan.preview.TargetType,
		TargetWorkflowID:       plan.targetWorkflowID,
		TargetStatusID:         plan.targetStatusID,
		TargetBusinessLineID:   plan.targetBusinessLineID,
		TargetRoleAssignments:  plan.targetRoleAssignments,
		FieldMapping:           input.FieldMapping,
		OptionMapping:          input.OptionMapping,
		IncludeComments:        plan.includeComments,
		CreateInput:            plan.createInput,
		Followers:              plan.followers,
		Comments:               commentDigest,
		MappedFields:           plan.preview.MappedFields,
		DroppedFieldIDs:        plan.preview.DroppedFieldIDs,
		DroppedOptions:         plan.preview.DroppedOptions,
		MissingFieldIDs:        plan.preview.MissingFieldIDs,
		DroppedMemberIDs:       plan.preview.DroppedMemberIDs,
		StaysBehind:            plan.preview.StaysBehind,
		Blockers:               plan.preview.Blockers,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func isRecordMovedSourceTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error) {
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM record_moves WHERE (tenant_id, source_project_id, source_record_id) = ($1, $2, $3::uuid)
	)`, tenantID, projectID, recordID).Scan(&exists)
	return exists, err
}

func loadRecordMoveReferencesTx(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, recordID string) (movedFrom, movedTo *workitemmodel.RecordMoveReference, err error) {
	var targetProjectID, targetRecordID string
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(target_project_id, ''), COALESCE(target_record_id::text, '')
		FROM record_moves WHERE (tenant_id, source_project_id, source_record_id) = ($1, $2, $3::uuid)`,
		actor.TenantID(), projectID, recordID).Scan(&targetProjectID, &targetRecordID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if err == nil && targetProjectID != "" && targetRecordID != "" {
		movedTo, err = loadReadableMoveCounterpartTx(ctx, tx, actor, targetProjectID, targetRecordID)
		if err != nil {
			return nil, nil, err
		}
	}

	var sourceProjectID, sourceRecordID string
	err = tx.QueryRowContext(ctx, `SELECT source_project_id, source_record_id::text
		FROM record_moves WHERE (tenant_id, target_project_id, target_record_id) = ($1, $2, $3::uuid)`,
		actor.TenantID(), projectID, recordID).Scan(&sourceProjectID, &sourceRecordID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	if err == nil {
		movedFrom, err = loadReadableMoveCounterpartTx(ctx, tx, actor, sourceProjectID, sourceRecordID)
		if err != nil {
			return nil, nil, err
		}
	}
	return movedFrom, movedTo, nil
}

func loadReadableMoveCounterpartTx(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, peerProjectID, peerRecordID string) (*workitemmodel.RecordMoveReference, error) {
	peerAccess, _, err := authorizeRecordResourceRead(ctx, tx, actor, peerProjectID, "work_item.read")
	if err != nil {
		var domain *errs.Error
		if errors.As(err, &domain) {
			return nil, nil
		}
		return nil, err
	}
	if err := peerAccess.requireRecordVisibility(ctx, peerRecordID, actor.IsApplication()); err != nil {
		var domain *errs.Error
		if errors.As(err, &domain) {
			return nil, nil
		}
		return nil, err
	}
	var ref workitemmodel.RecordMoveReference
	ref.ProjectID = peerProjectID
	ref.RecordID = peerRecordID
	err = tx.QueryRowContext(ctx, `SELECT r.title, `+recordDisplayCodeSQL+`
		FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3::uuid)
		AND r.deleted_at IS NULL AND (NOT $4::boolean OR r.archived_at IS NULL)`,
		actor.TenantID(), peerProjectID, peerRecordID, actor.IsApplication()).Scan(&ref.Title, &ref.DisplayCode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ref, nil
}
