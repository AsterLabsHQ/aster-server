package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const moveRecordOperation = "move_record"

type moveRecordReceipt struct {
	TargetProjectID string `json:"targetProjectId"`
	createRecordReceipt
}

type recordMovePlan struct {
	preview     workitembiz.RecordMovePreview
	before      workitembiz.Record
	createInput workitembiz.CreateWorkItemInput
	followers   []string
	comments    []workitembiz.RecordComment
}

type moveProject struct {
	recordAccess
	revision int64
	spaceID  string
}

func validateRecordMoveActor(ctx context.Context, actor workitembiz.Actor) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return automationmodel.AuthorityUnavailable()
	}
	if actor.Kind() != authz.Member {
		return forbidden("tenant_membership_required", "需要组织成员权限")
	}
	return nil
}

func (s *Service) PreviewRecordMove(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.RecordMoveInput,
) (workitembiz.RecordMovePreview, error) {
	if err := validateRecordMoveActor(ctx, actor); err != nil {
		return workitembiz.RecordMovePreview{}, err
	}
	if err := input.Validate(projectID, recordID); err != nil {
		return workitembiz.RecordMovePreview{}, err
	}
	var preview workitembiz.RecordMovePreview
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		source, target, err := authorizeRecordMoveProjects(ctx, tx, actor, projectID, input.TargetProjectID, false)
		if err != nil {
			return err
		}
		plan, err := s.planRecordMove(ctx, source, target, recordID, input)
		if err != nil {
			return err
		}
		preview = plan.preview
		return nil
	})
	return preview, err
}

func (s *Service) MoveRecord(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	input workitembiz.RecordMoveInput, revision workitembiz.WorkItemRevision, previewHash, idempotencyKey string,
) (workitembiz.Record, error) {
	if err := validateRecordMoveActor(ctx, actor); err != nil {
		return workitembiz.Record{}, err
	}
	if err := input.Validate(projectID, recordID); err != nil {
		return workitembiz.Record{}, err
	}
	if err := workitemmodel.ValidateMoveProof(revision, previewHash, idempotencyKey); err != nil {
		return workitembiz.Record{}, err
	}
	digest, err := input.RequestDigest(recordID, revision, previewHash)
	if err != nil {
		return workitembiz.Record{}, err
	}
	scope := workitemmodel.NewIdempotencyReceiptScope(actor, projectID, moveRecordOperation, idempotencyKey)
	var result workitembiz.Record
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		// Pin eligible follower identities before either project, as in SetRecordFollower.
		pinned, err := lockMoveIdentities(ctx, tx, actor, projectID, input.TargetProjectID, recordID)
		if err != nil {
			return err
		}
		source, target, err := authorizeRecordMoveProjects(ctx, tx, actor, projectID, input.TargetProjectID, true)
		if err != nil {
			return err
		}
		if scope.Key != "" {
			if err := lockIdempotencyReceiptScope(ctx, tx, scope); err != nil {
				return err
			}
			replay, err := s.replayMoveRecord(ctx, source.recordAccess, target.recordAccess, recordID, scope, digest)
			if err != nil || replay != nil {
				if replay != nil {
					result = *replay
				}
				return err
			}
		}

		plan, err := s.planRecordMove(ctx, source, target, recordID, input)
		if err != nil {
			return workitemmodel.MoveRecheckError(err)
		}
		if err := plan.preview.RequireProof(previewHash); err != nil {
			return err
		}
		for _, id := range plan.followers {
			if !pinned[id] {
				return workitemmodel.StaleMovePreview()
			}
		}
		if err := source.requireWorkItemRevision(ctx, plan.before.ID, revision); err != nil {
			return err
		}
		created, _, err := s.runRecordCreation(ctx, target.recordAccess, target.revision, plan.createInput, recordCreationOptions{origin: "move", initialValues: plan.createInput.Values}, nil, false)
		if err != nil {
			return err
		}

		if err := copyRecordFollowersForMoveTx(ctx, tx, actor.TenantID(), input.TargetProjectID, created.ID, plan.followers); err != nil {
			return err
		}
		if len(plan.comments) > 0 {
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
		if _, err := s.executeRecordTermination(ctx, source.recordAccess, plan.before, "moved", ""); err != nil {
			return err
		}

		projected, err := target.projectRecord(ctx, created)
		if err != nil {
			return err
		}
		projected.WorkItemRevision, err = target.workItemRevision(ctx, projected.ID, authzsql.NotDeleted)
		if err != nil {
			return err
		}
		// Replays must resolve links under current permissions.
		if scope.Key != "" {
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

func lockMoveIdentities(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, sourceID, targetID, recordID string) (map[string]bool, error) {
	source, target, err := authorizeRecordMoveProjects(ctx, tx, actor, sourceID, targetID, false)
	if err != nil {
		return nil, err
	}
	ids := []string{actor.MemberID()}
	if target.admin {
		followers, err := loadRecordFollowersForMoveTx(ctx, source.recordAccess, recordID)
		if err != nil {
			return nil, err
		}
		ids = append(ids, followers...)
	}
	if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), ids...); err != nil {
		return nil, err
	}
	pinned := make(map[string]bool, len(ids))
	for _, id := range ids {
		pinned[id] = true
	}
	return pinned, nil
}

func authorizeRecordMoveProjects(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor,
	sourceID, targetID string, write bool,
) (moveProject, moveProject, error) {
	if !write {
		human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
		if err != nil {
			return moveProject{}, moveProject{}, err
		}
		if !human {
			return moveProject{}, moveProject{}, forbidden("agent_token_read_only", "智能体成员令牌仅可用于获准的读取操作")
		}
	}
	// Opposite moves must acquire project and membership locks in the same order.
	ids := []string{sourceID, targetID}
	slices.Sort(ids)
	projects := make(map[string]moveProject, len(ids))
	for _, id := range ids {
		if _, err := recordAuthorizationContext(tx, actor, id, "work_item.move"); err != nil {
			return moveProject{}, moveProject{}, err
		}
		project, revision, role, err := authzread.ProjectRoleAccessWithProject(ctx, tx, actor.Subject, id, write)
		if err != nil {
			return moveProject{}, moveProject{}, err
		}
		access := newRecordAccess(tx, actor, id)
		access.admin, access.projectEditor, access.writing = role == "admin", role == "editor", write
		access.projectDefinitions = make(recordProjectDefinitions)
		projects[id] = moveProject{recordAccess: access, revision: revision, spaceID: project.SpaceID}
	}
	source, target := projects[sourceID], projects[targetID]
	if err := workitemmodel.RequireMoveProjects(source.admin || source.projectEditor, target.admin || target.projectEditor, source.revision, target.revision); err != nil {
		return moveProject{}, moveProject{}, err
	}
	return source, target, nil
}

func (s *Service) replayMoveRecord(ctx context.Context, source, target recordAccess, recordID string,
	scope workitemmodel.IdempotencyReceiptScope, digest [sha256.Size]byte,
) (*workitembiz.Record, error) {
	accepted, err := lookupIdempotencyReceipt(ctx, target.tx, scope)
	if err != nil || accepted == nil {
		return nil, err
	}
	if err := accepted.RequireHash(digest, idempotencyConflictMessage); err != nil {
		return nil, err
	}
	var previous moveRecordReceipt
	if err := json.Unmarshal(accepted.Response, &previous); err != nil {
		return nil, err
	}
	if previous.TargetProjectID != target.projectID {
		return nil, conflict("idempotency_conflict", idempotencyConflictMessage)
	}
	before, err := source.loadLifecycleRecord(ctx, recordID)
	if err != nil {
		return nil, err
	}
	action, err := source.loadRecordActionAccess(ctx, recordID)
	if err != nil {
		return nil, err
	}
	if err := action.requireArchive(ctx, source, before); err != nil {
		return nil, err
	}
	if err := target.loadCreatableRecordType(ctx, previous.TypeID, true); err != nil {
		return nil, err
	}
	record, err := s.projectRecordReplay(ctx, target.tx, target, target.actor.TenantID(), target.projectID, previous.Record, false, previous.TaskTemplateSelectorFieldID)
	if err != nil {
		return nil, err
	}
	if !previous.WorkItemRevision.Valid() {
		return nil, errors.New("move work item receipt has no scoped revision")
	}
	record.MovedFrom, record.MovedTo, err = loadRecordMoveReferencesTx(ctx, target.tx, target.actor, target.projectID, record.ID)
	if err != nil {
		return nil, err
	}
	record.WorkItemRevision = previous.WorkItemRevision
	return &record, nil
}

func (s *Service) planRecordMove(ctx context.Context, source, target moveProject, recordID string,
	input workitembiz.RecordMoveInput,
) (recordMovePlan, error) {
	var plan recordMovePlan
	tx, actor := source.tx, source.actor
	tenantID := actor.TenantID()
	if source.writing {
		// A deleted item may still be visible through the recycle bin.
		if err := source.lockOrdinaryRecordWrite(ctx, recordID); err != nil && !errs.HasCode(err, "record_not_found") {
			return plan, err
		}
	}
	before, deleted, err := loadRecordForTypeChange(ctx, source.recordAccess, recordID)
	if err != nil {
		return plan, err
	}
	plan.before = before
	// Team work time requires an explicit policy even for administrators.
	action, err := source.loadCurrentRecordActionAccess(ctx, recordID)
	if err != nil {
		return plan, err
	}
	if deleted && !source.admin {
		allowed, err := action.allowsRemoval(ctx, source.recordAccess, before, action.policy.Delete, source.writing)
		if err != nil {
			return plan, err
		}
		if !allowed {
			return plan, invisibleRecord()
		}
	}
	if err := action.requireArchive(ctx, source.recordAccess, before); err != nil {
		return plan, err
	}
	sourceDef, err := source.projectDefinitions.load(ctx, tx, tenantID, source.projectID, source.revision)
	if err != nil {
		return plan, err
	}
	targetDef, err := target.projectDefinitions.load(ctx, tx, tenantID, target.projectID, target.revision)
	if err != nil {
		return plan, err
	}
	sourceKind, err := configuredProjectType(sourceDef, before.TypeID)
	if err != nil {
		return plan, err
	}
	targetKind := input.TargetKind(sourceKind, targetDef)
	if targetKind.ID != "" {
		err := requireTargetTypeCreateAccess(ctx, target.recordAccess, targetKind)
		if errs.HasCode(err, "record_type_access_forbidden") {
			// Hidden and unknown types must be indistinguishable.
			targetKind = configmodel.ProjectWorkItemType{}
		} else if err != nil {
			return plan, err
		}
	}

	state := workitemmodel.MoveSourceState{Deleted: deleted, Admin: source.admin}
	if before.OwnerID != "" && !source.admin {
		err := source.checkRecordVisibility(ctx, before.OwnerID, authzsql.NotDeleted)
		if err != nil && !errs.HasCode(err, "record_not_found") {
			return plan, err
		}
		state.ParentVisible = err == nil
	}
	if err := checkRecordTerminationChildren(ctx, tx, tenantID, source.projectID, recordID); err != nil {
		if !errs.HasCode(err, "record_has_active_children") {
			return plan, err
		}
		state.HasActiveChildren = true
	}
	plan.preview = workitemmodel.NewRecordMovePreview(before, sourceKind, targetKind, state)
	if deleted || before.ArchivedAt != nil {
		return plan, nil
	}

	stays, err := s.loadRecordMoveStaysBehindTx(ctx, source, action, before)
	if err != nil {
		return plan, err
	}
	if input.CopyComments() {
		plan.comments, stays.OmittedCommentCount, err = loadRecordMoveCommentsTx(ctx, tx, tenantID, source.projectID, recordID, source.writing)
		if err != nil {
			return plan, err
		}
	}
	sourceFields := projectTypeFields(sourceDef, sourceKind)
	if !source.admin {
		policies, err := source.fieldPoliciesFor(ctx, before.TypeID, slices.Sorted(maps.Keys(sourceFields)))
		if err != nil {
			return plan, err
		}
		for _, id := range slices.Sorted(maps.Keys(sourceFields)) {
			policy, exists := policies[id]
			if !exists {
				delete(sourceFields, id)
				continue
			}
			allowed, err := source.allowsRecordField(ctx, before, policy.read, source.writing)
			if err != nil {
				return plan, err
			}
			if !allowed {
				delete(sourceFields, id)
			}
		}
	}
	stays.FileCount += workitemmodel.CountMoveAttachmentFiles(sourceFields, before.Values)
	plan.preview.StaysBehind = stays
	if targetKind.ID == "" || targetKind.Disabled {
		return plan, nil
	}

	targetFields := projectTypeFields(targetDef, targetKind)
	readable, writable, err := loadTargetCreateFieldPermissions(ctx, target.recordAccess, targetKind, targetFields)
	if err != nil {
		return plan, err
	}
	mappable, err := input.WritableFields(targetFields, readable, writable)
	if err != nil {
		return plan, err
	}
	followers, err := loadRecordFollowersForMoveTx(ctx, source.recordAccess, recordID)
	if err != nil {
		return plan, err
	}
	members, err := loadTargetActiveMembersForMove(ctx, tx, tenantID, target.projectID, sourceFields, before.Values, before, followers, plan.comments)
	if err != nil {
		return plan, err
	}
	fields, err := workitemmodel.PlanMoveFields(sourceKind, targetKind, sourceFields, mappable, before.Values, input, members)
	if err != nil {
		return plan, err
	}
	cfg := workitemmodel.RecordCopyContext{Definition: targetDef, Kind: targetKind, Admin: target.admin, ActiveMembers: members}
	sameSpace := source.spaceID == target.spaceID
	if sameSpace && before.BusinessLineID != "" {
		cfg.ActiveBusinessLines, err = loadActiveBusinessLinesForCopy(ctx, tx, tenantID, target.projectID, []workitembiz.Record{before}, target.writing)
		if err != nil {
			return plan, err
		}
	}
	form := definitionRecordForm(targetDef, targetKind.CreateFormID)
	create := plan.preview.PlanCreation(before, cfg, fields, form, readable, sameSpace)
	if len(plan.preview.Blockers) != 0 {
		return plan, nil
	}
	plan.createInput, err = s.normalizeCreateRecordInput(actor, target.projectID, create)
	if err != nil {
		return plan, err
	}
	// Use the same defaults, required roles and workflow selection as the insert.
	creation, err := s.prepareRecordCreation(ctx, tx, target.recordAccess, actor, target.projectID, target.revision,
		plan.createInput, recordCreationOptions{origin: "move", initialValues: plan.createInput.Values}, target.writing)
	if err == nil {
		err = target.checkProspectiveNewRecordAudience(ctx, creation.Record)
	}
	if err != nil {
		err = plan.preview.CheckCreation(err)
		return plan, err
	}
	rev, err := source.workItemRevision(ctx, recordID, authzsql.Active)
	if err != nil {
		return plan, err
	}
	plan.followers = workitemmodel.MoveFollowers(followers, members, actor.MemberID(), target.admin)
	comments := workitemmodel.MoveCommentRevisions(plan.comments, members)
	err = plan.preview.Seal(workitemmodel.MovePreviewFacts{
		TenantID: tenantID, MemberID: actor.MemberID(), SourceAdmin: source.admin, TargetAdmin: target.admin,
		SourceProjectID: source.projectID, SourceID: recordID, SourceRevision: rev,
		SourceConfigRev: source.revision, TargetConfigRev: target.revision,
		SourceSpaceID: source.spaceID, TargetSpaceID: target.spaceID,
		Request: input, Creation: plan.createInput, WorkflowID: creation.WorkflowID,
		Status: creation.Status, BusinessLineID: creation.BusinessLineID,
		Roles: creation.RoleAssignments, NodeAssignees: creation.nodeAssignees,
		Followers: plan.followers, Comments: comments,
	})
	return plan, err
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
	policies, err := targetAccess.fieldPoliciesFor(ctx, targetKind.ID, slices.Sorted(maps.Keys(targetFields)))
	if err != nil {
		return nil, nil, err
	}
	createProbe := workitembiz.Record{TypeID: targetKind.ID}
	for _, id := range slices.Sorted(maps.Keys(targetFields)) {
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

func loadRecordFollowersForMoveTx(ctx context.Context, access recordAccess, recordID string) ([]string, error) {
	rows, err := access.tx.QueryContext(ctx, `SELECT f.member_id FROM record_followers f
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(f.tenant_id,f.project_id,f.record_id)
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(f.tenant_id,f.project_id,f.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(f.tenant_id,f.member_id)
		LEFT JOIN users u ON u.id=m.user_id
		WHERE (f.tenant_id,f.project_id,f.record_id)=($1,$2,$3::uuid)
		  AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status='active')
		  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
		  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("f.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.Active)+`
		ORDER BY f.member_id COLLATE "C"`, access.actor.TenantID(), access.projectID, recordID, access.memberID(), access.admin)
	return scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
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

// Counts must respect the same visibility rules as the corresponding lists.
func (s *Service) loadRecordMoveStaysBehindTx(ctx context.Context, source moveProject, action recordActionAccess, before workitembiz.Record) (workitemmodel.RecordMoveStaysBehind, error) {
	var out workitemmodel.RecordMoveStaysBehind
	access := source.recordAccess
	tx, tenantID, projectID, recordID := access.tx, access.actor.TenantID(), access.projectID, before.ID
	memberID := access.memberID()

	var localLinks, crossLinks int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_links l
		JOIN records peer ON (peer.tenant_id, peer.project_id, peer.id) =
			(l.tenant_id, l.project_id, CASE WHEN l.source_id = $3::uuid THEN l.target_id ELSE l.source_id END)
		WHERE (l.tenant_id, l.project_id) = ($1, $2)
		  AND (l.source_id = $3::uuid OR l.target_id = $3::uuid)
		  AND `+authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+`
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
		  AND peer.type_id = CASE WHEN dir.outbound THEN l.target_type_id ELSE l.source_type_id END
		WHERE l.tenant_id = $1 AND def.state = 'active'
		  AND ((l.source_project_id, l.source_record_id) = ($3, $4::uuid) OR (l.target_project_id, l.target_record_id) = ($3, $4::uuid))
		  AND (cardinality(CASE WHEN dir.outbound THEN def.source_workflow_ids ELSE def.target_workflow_ids END) = 0
			OR $5 = ANY(CASE WHEN dir.outbound THEN def.source_workflow_ids ELSE def.target_workflow_ids END))
		  AND (cardinality(CASE WHEN dir.outbound THEN def.target_workflow_ids ELSE def.source_workflow_ids END) = 0
			OR peer.flow_key = ANY(CASE WHEN dir.outbound THEN def.target_workflow_ids ELSE def.source_workflow_ids END))
		  AND `+authzsql.RowVisible(authzsql.Table("peer"), authzsql.Param(2), authzsql.Ref("peer_project.admin"), authzsql.Active),
		tenantID, memberID, projectID, recordID, before.WorkflowID).Scan(&crossLinks); err != nil {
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
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM work_time_entries
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid) AND voided_at IS NULL
		  AND (member_id = $4 OR ($5::boolean AND ($6::boolean OR node_id = '')))`,
		tenantID, projectID, recordID, memberID, canReadTeamWorkTime, access.admin).Scan(&out.WorkTimeEntryCount); err != nil {
		return out, err
	}
	if canReadTeamWorkTime && !access.admin {
		rows, err := tx.QueryContext(ctx, `SELECT e.workflow_type_id, e.workflow_id, e.workflow_config_revision,
				e.workflow_epoch=`+workitemtx.RecordWorkflowEpochForRecordSQL+`, e.node_id, count(*)
			FROM records r JOIN work_time_entries e ON `+workitemtx.WorkTimeEntryRecordMatch+`
			WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3::uuid) AND e.node_id<>'' AND e.voided_at IS NULL
			  AND e.member_id<>$4 GROUP BY 1,2,3,4,5`, tenantID, projectID, recordID, memberID)
		nodes, err := scanRows(rows, err, func(row scanner) (planningmodel.WorkTimeNode, error) {
			var node planningmodel.WorkTimeNode
			err := row.Scan(&node.TypeID, &node.WorkflowID, &node.ConfigRevision, &node.Current, &node.NodeID, &node.EntryCount)
			return node, err
		})
		if err != nil {
			return out, err
		}
		readable, err := ReadableWorkTimeNodesTx(ctx, tx, access.actor.Subject, projectID, recordID, nodes)
		if err != nil {
			return out, err
		}
		for i, allowed := range readable {
			if allowed {
				out.WorkTimeEntryCount += int(nodes[i].EntryCount)
			}
		}
	}

	if err := tx.QueryRowContext(ctx, `SELECT count(*) `+committedCommentFiles+`
		JOIN record_comments c ON (c.tenant_id, c.project_id, c.record_id, c.id) = (b.tenant_id, b.project_id, b.record_id, b.comment_id)
		WHERE (b.tenant_id, b.project_id, b.record_id) = ($1, $2, $3::uuid) AND c.deleted_at IS NULL`,
		tenantID, projectID, recordID).Scan(&out.FileCount); err != nil {
		return out, err
	}
	if check := s.planningHooks.PlanDeliverableAndSchedule.HasVisibleRecordPlan; check != nil {
		var err error
		out.HasPlan, err = check(ctx, tx, access.actor, projectID, access.admin, source.revision, before)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func loadRecordMoveCommentsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includeBody bool) ([]workitembiz.RecordComment, int, error) {
	var total int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM record_comments
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid) AND deleted_at IS NULL`,
		tenantID, projectID, recordID).Scan(&total); err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return nil, 0, nil
	}
	// Include roots outside the window without reading comment text during previews.
	rows, err := tx.QueryContext(ctx, `WITH newest AS (
		SELECT id, parent_comment_id FROM record_comments
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid) AND deleted_at IS NULL
		ORDER BY created_at DESC, id DESC
		LIMIT $4
	)
	SELECT `+recordCommentReadColumns+` FROM (
		SELECT id, tenant_id, project_id, record_id, parent_comment_id, deleted_at,
			CASE WHEN $5::boolean THEN body ELSE '' END AS body, author_member_id, revision, created_at, updated_at
		FROM record_comments
		WHERE (tenant_id, project_id, record_id) = ($1, $2, $3::uuid)
		  AND id IN (SELECT id FROM newest UNION SELECT parent_comment_id FROM newest WHERE parent_comment_id IS NOT NULL)
	) record_comments
	ORDER BY created_at DESC, record_comments.id DESC`, tenantID, projectID, recordID, workitembiz.MaxMoveComments, includeBody)
	items, err := scanRows(rows, err, scanRecordComment)
	if err != nil {
		return nil, 0, err
	}
	selected, omitted := workitemmodel.SelectMoveComments(items, total)
	return selected, omitted, nil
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
				  AND `+authzsql.RowVisible(authzsql.Table("item"), authzsql.Ref("member.id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
				  AND membership.member_id = ANY($5::text[])
				  AND member.status = 'active' AND (member.user_id IS NULL OR account.status = 'active')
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
		if errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404) {
			return nil, nil
		}
		return nil, err
	}
	var ref workitemmodel.RecordMoveReference
	ref.ProjectID = peerProjectID
	ref.RecordID = peerRecordID
	err = tx.QueryRowContext(ctx, `SELECT r.title, `+recordDisplayCodeSQL+`
		FROM records r WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3::uuid)
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), recordReadLifecycle(actor.IsApplication())),
		actor.TenantID(), peerProjectID, peerRecordID, peerAccess.memberID(), peerAccess.admin).Scan(&ref.Title, &ref.DisplayCode)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &ref, nil
}
