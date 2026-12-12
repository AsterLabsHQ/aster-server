package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/platform/validate"
	"ones.local/backend/internal/workitemkit"
)

// WriteToolTx runs inside the agent service's fenced transaction. The caller
// locks the project, both identities and the Run's record and supplies the live
// policy and target. The tool payload cannot select a project, actor or record.
func (s *Service) WriteToolTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, requestID, recordID string,
	edges []workitemkit.ToolEdge, in workitemkit.ToolWriteInput,
) error {
	if subject.Kind() != authz.AgentDelegated || requestID == "" || !ValidWorkItemID(recordID) || s.projectEvents == nil {
		return toolWriteDenied()
	}
	ctx = workitemkit.WithToolWrite(ctx)
	defs := make(recordProjectDefinitions)
	agent, rev, err := toolWriter(ctx, tx, subject, subject.MemberID(), requestID, recordID, defs)
	if err != nil {
		return err
	}
	human, _, err := toolWriter(ctx, tx, subject, subject.RepresentedMemberID(), requestID, recordID, defs)
	if err != nil {
		return err
	}
	before, err := findFullRecord(ctx, tx, subject.TenantID(), subject.ProjectID(), recordID)
	if err != nil {
		return err
	}
	mutation, err := loadToolMutation(ctx, agent, before)
	if err != nil {
		return err
	}
	input := workitemkit.UpdateRecordTxInput{Revision: before.Revision}
	switch in.Tool {
	case "comment_add":
		if in.Values != nil || in.To != "" || in.Form != nil || in.WorkItemRevision != "" {
			return toolWriteDenied()
		}
		if err := checkToolCommentAccess(tx, human, agent); err != nil {
			return err
		}
		body, err := normalizeRecordCommentBody(in.Body)
		if err != nil {
			return err
		}
		_, err = s.insertRecordComment(ctx, agent, recordID, body, nil)
		return err
	case "record_patch":
		if in.Body != "" || in.To != "" || in.Form != nil || len(in.Values) == 0 {
			return errs.Unprocessable("invalid_patch", "仅允许提交普通字段")
		}
		input.Values, mutation.values = in.Values, in.Values
	case "record_transition":
		if in.Body != "" || in.Values != nil || in.To == "" {
			return toolWriteDenied()
		}
		input.Status, input.TransitionValues, mutation.values = &in.To, in.Form, in.Form
		mutation.edge.To = in.To
		if !slices.Contains(edges, mutation.edge) || !workitemkit.ReviewEdge(mutation.flow, mutation.edge) {
			return toolWriteDenied()
		}
	default:
		return toolWriteDenied()
	}
	if !slices.Equal(before.AssigneeIDs, []string{subject.MemberID()}) {
		return toolWriteDenied()
	}
	visible, err := s.readToolMutation(ctx, tx, subject, recordID, mutation)
	if err != nil {
		return err
	}
	if visible.Record.WorkItemRevision != in.WorkItemRevision {
		return conflict("stale_revision", "工作项已更新，请刷新后重试")
	}
	if err := mutation.authorizeFields(ctx, before, rev, agent, human); err != nil {
		return err
	}
	if err := mutation.checkScheduledEffects(ctx, agent); err != nil {
		return err
	}
	update, err := normalizeRecordUpdate(agent.actor, input)
	if err != nil {
		return err
	}
	update.tool = &mutation
	// Run the full command against the represented member first. Both paths
	// enforce the original action, role, form, prerequisites and field policy.
	if _, err := s.applyRecordUpdate(ctx, human, rev, recordID, update, true, nil); err != nil {
		return err
	}
	if _, err := s.applyRecordUpdate(ctx, agent, rev, recordID, update, false, nil); err != nil {
		return err
	}
	// applyRecordUpdate has already checked the agent against persisted data.
	return human.requireRecordAudienceAfterWrite(ctx, recordID)
}

func checkToolCommentAccess(tx *sql.Tx, human, agent recordAccess) error {
	for _, access := range []recordAccess{human, agent} {
		if _, err := recordAuthorizationContext(tx, access.actor, access.projectID, "comment.write"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) readToolMutation(ctx context.Context, tx *sql.Tx, subject authz.Subject, recordID string, m toolMutation) (workitemkit.ToolReadResult, error) {
	fields := mapKeys(m.values)
	if !validate.ValidDefinitionIDs(fields, 50) {
		return workitemkit.ToolReadResult{}, errs.Unprocessable("invalid_arguments", "字段标识无效或数量超过限制")
	}
	return s.ReadToolTx(ctx, tx, subject, workitemkit.ToolReadInput{Tool: "record_read", RecordID: recordID, Fields: fields})
}

// RecheckToolTx authorizes disclosure of a matching receipt under current
// permissions. Never replay a mutation or require its pre-write revision.
func (s *Service) RecheckToolTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, recordID, eventID string,
	edges []workitemkit.ToolEdge, in workitemkit.ToolWriteInput,
) (err error) {
	if subject.Kind() != authz.AgentDelegated || eventID == "" || !ValidWorkItemID(recordID) {
		return toolWriteDenied()
	}
	defer func() {
		if e, ok := errs.As(err); ok && e.Status < 500 {
			err = toolWriteDenied()
		}
	}()
	defs := make(recordProjectDefinitions)
	agent, rev, err := toolWriter(ctx, tx, subject, subject.MemberID(), "", recordID, defs)
	if err != nil {
		return err
	}
	human, _, err := toolWriter(ctx, tx, subject, subject.RepresentedMemberID(), "", recordID, defs)
	if err != nil {
		return err
	}
	record, err := findFullRecord(ctx, tx, subject.TenantID(), subject.ProjectID(), recordID)
	if err != nil {
		return err
	}
	m, err := loadToolMutation(ctx, agent, record)
	if err != nil {
		return err
	}
	if in.Tool == "comment_add" {
		return checkToolCommentAccess(tx, human, agent)
	}
	if !slices.Equal(record.AssigneeIDs, []string{subject.MemberID()}) {
		return toolWriteDenied()
	}
	switch in.Tool {
	case "record_patch":
		m.values = in.Values
	case "record_transition":
		// The live row has already moved. Recover the original source from
		// the committed event and never substitute a newly approved edge.
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(e.details->>'previousStatus','') FROM audit_events e
			WHERE (e.tenant_id,e.project_id,e.id,e.actor_member_id,e.resource_id)=($1,$2,$3,$4,$5)
				AND e.resource_type='work_item' AND e.event_type='work_item.status_changed'
				AND e.details->>'status'=$6 AND NOT EXISTS (SELECT 1 FROM audit_events migration
					WHERE (migration.tenant_id,migration.project_id,migration.resource_type,migration.resource_id)=
						(e.tenant_id,e.project_id,e.resource_type,e.resource_id)
					AND migration.event_type='work_item.workflow_migrated' AND migration.resource_revision>e.resource_revision)`,
			subject.TenantID(), subject.ProjectID(), eventID, subject.MemberID(), recordID, in.To).Scan(&m.edge.From)
		if errors.Is(err, sql.ErrNoRows) {
			return toolWriteDenied()
		}
		if err != nil {
			return err
		}
		m.edge.To, m.values, record.Status = in.To, in.Form, m.edge.From
		if !slices.Contains(edges, m.edge) || !workitemkit.ReviewEdge(m.flow, m.edge) {
			return toolWriteDenied()
		}
	default:
		return toolWriteDenied()
	}
	if _, err := s.readToolMutation(ctx, tx, subject, recordID, m); err != nil {
		return err
	}
	if err := m.authorizeFields(ctx, record, rev, agent, human); err != nil {
		return err
	}
	for _, access := range []recordAccess{human, agent} {
		action, err := access.loadRecordActionAccess(ctx, record.ID)
		if err != nil {
			return err
		}
		if len(m.values) > 0 {
			if err := action.require(ctx, access, record, action.policy.Update, true); err != nil {
				return err
			}
		}
		var form *configmodel.RecordTransitionForm
		if in.Tool == "record_transition" {
			if err := action.require(ctx, access, record, action.policy.Transition, true); err != nil {
				return err
			}
			form, err = authorizeRecordTransition(access.actor, record, in.To)
			if err != nil {
				return err
			}
		}
		if err := access.checkPinnedFieldWrites(ctx, record, form, m.values); err != nil {
			return err
		}
	}
	return nil
}

func toolWriter(ctx context.Context, tx *sql.Tx, subject authz.Subject, memberID, requestID, recordID string,
	defs recordProjectDefinitions,
) (recordAccess, int64, error) {
	member, err := authz.NewMemberSubject(subject.TenantID(), memberID)
	if err != nil {
		return recordAccess{}, 0, err
	}
	access, revision, err := authorizeRecordResourceRead(ctx, tx, Actor{Subject: member, RequestID: requestID}, subject.ProjectID(), "work_item.read")
	if err != nil {
		return recordAccess{}, 0, err
	}
	if !access.admin && !access.projectEditor {
		return recordAccess{}, 0, toolWriteDenied()
	}
	access.writing, access.projectDefinitions = true, defs
	return access, revision, access.requireRecordVisibility(ctx, recordID, true)
}

func toolWriteDenied() error {
	return forbidden("agent_write_forbidden", "当前委托不能执行此工作项操作")
}

type toolMutation struct {
	edge   workitemkit.ToolEdge
	flow   recordFlowSnapshot
	values map[string]json.RawMessage
}

func loadToolMutation(ctx context.Context, access recordAccess, before Record) (toolMutation, error) {
	var m toolMutation
	var raw []byte
	err := access.tx.QueryRowContext(ctx, `SELECT r.flow_config_revision,r.flow_key,f.snapshot
		FROM records r JOIN project_record_flows f ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`,
		access.actor.TenantID(), access.projectID, before.ID).Scan(&m.edge.FlowConfigRevision, &m.edge.FlowKey, &raw)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m.flow); err != nil {
		return m, err
	}
	m.edge.TypeID, m.edge.From = before.TypeID, before.Status
	for _, status := range m.flow.Statuses {
		if status.ID == before.Status && !status.ArchiveOnEnter && (status.Category == "todo" || status.Category == "in_progress") {
			return m, nil
		}
	}
	return m, toolWriteDenied()
}

func (m toolMutation) authorizeFields(ctx context.Context, before Record, current int64, agent, human recordAccess) error {
	if len(m.values) == 0 {
		return nil
	}
	// ReadToolTx checks the live ordinary-kind allowlist for every requested
	// field. Require both snapshots to describe that same kind and disallow
	// structural inputs even when each actor could edit them independently.
	var pinned map[string]configmodel.Field
	for _, rev := range []int64{m.edge.FlowConfigRevision, current} {
		def, err := agent.projectDefinitions.load(ctx, agent.tx, agent.actor.TenantID(), agent.projectID, rev)
		if err != nil {
			return err
		}
		kind, err := configuredProjectType(def, before.TypeID)
		if err != nil {
			return err
		}
		fields := projectTypeFields(def, kind)
		if pinned == nil {
			pinned = fields
		}
		for id := range m.values {
			if fields[id].ID == "" || fields[id].Kind != pinned[id].Kind || m.drivesWorkflow(kind, id) {
				return toolWriteDenied()
			}
			for _, access := range []recordAccess{human, agent} {
				ok, err := access.allowsRecordFieldWrite(ctx, before, fieldDefinitionAccess(fields[id]), true)
				if err != nil {
					return err
				}
				if !ok {
					return fieldWriteForbidden()
				}
			}
		}
	}
	for id := range m.values {
		field, err := recordFieldKind(ctx, agent.tx, agent.actor.TenantID(), agent.projectID, before.TypeID, id)
		if err != nil {
			return err
		}
		if field.Kind != pinned[id].Kind {
			return toolWriteDenied()
		}
	}
	return nil
}

func (m toolMutation) drivesWorkflow(kind configmodel.ProjectWorkItemType, id string) bool {
	for _, rule := range kind.VisibilityRules {
		for _, condition := range rule.Conditions {
			if condition.FieldID == id {
				return true
			}
		}
	}
	if plan := kind.PlanDeliverables; plan != nil && slices.Contains(plan.FieldIDs, id) {
		return true
	}
	graph := m.flow.NodeFlow
	if graph == nil {
		return false
	}
	for _, edge := range graph.Edges {
		if edge.Condition != nil && edge.Condition.FieldID == id {
			return true
		}
	}
	for _, node := range graph.Nodes {
		if plan := node.PlanDeliverables; plan != nil && slices.Contains(plan.FieldIDs, id) {
			return true
		}
		if form := m.flow.Forms[node.FormID]; form != nil && slices.ContainsFunc(form.Fields, func(f configmodel.Field) bool { return f.ID == id }) {
			return true
		}
		if node.AssigneeDefaults != nil {
			for _, rule := range node.AssigneeDefaults.Rules {
				for _, condition := range rule.Conditions {
					if condition.FieldID == id {
						return true
					}
				}
			}
		}
	}
	return false
}

// Unlike event consumers, scheduled automations can rediscover changes from
// live rows without an originating event. Fail closed on mutating rules for
// this type, including when an ordinary field might satisfy their conditions.
func (m toolMutation) checkScheduledEffects(ctx context.Context, access recordAccess) error {
	var unsafe bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM automation_rules a JOIN automation_rule_revisions v ON
			(v.tenant_id,v.project_id,v.rule_id,v.revision)=(a.tenant_id,a.project_id,a.id,a.current_revision)
		WHERE (a.tenant_id,a.project_id)=($1,$2) AND a.deleted_at IS NULL AND v.enabled
			AND v.trigger_event_type IN ('work_item.date_reached','work_item.dwell_elapsed','automation.collection_scheduled')
			AND COALESCE(NULLIF(v.trigger->>'typeId',''),$3)=$3
			AND COALESCE(v.action->>'kind','') NOT IN ('send_notification','send_channel_message','send_metric_digest')
	)`, access.actor.TenantID(), access.projectID, m.edge.TypeID).Scan(&unsafe)
	if err == nil && unsafe {
		return toolWriteDenied()
	}
	return err
}

// Check the complete unprojected candidate immediately before the command
// writes. A transition may only take the approved edge. A patch may not move.
func (m toolMutation) checkResult(before, result Record, changed []string, refills map[string][]string, historical []RecordHistoryChange) error {
	if result.ArchivedAt != nil || result.Title != before.Title || result.TypeID != before.TypeID ||
		result.WorkflowID != before.WorkflowID || result.BusinessLineID != before.BusinessLineID ||
		!schedulesEqual(before.Schedule, result.Schedule) || !slices.Equal(before.AssigneeIDs, result.AssigneeIDs) ||
		!maps.EqualFunc(before.RoleAssignments, result.RoleAssignments, slices.Equal[[]string]) ||
		!slices.Equal(before.InactiveRoleIDs(), result.InactiveRoleIDs()) || len(refills) != 0 || len(historical) != 0 {
		return toolWriteDenied()
	}
	for _, id := range changed {
		if _, ok := m.values[id]; !ok {
			return toolWriteDenied()
		}
	}
	if m.edge.To != "" {
		if before.Status != m.edge.From || result.Status != m.edge.To || !workitemkit.ReviewEdge(m.flow, m.edge) {
			return toolWriteDenied()
		}
	} else if result.Status != before.Status {
		return toolWriteDenied()
	} else if len(changed) == 0 {
		return errs.Unprocessable("no_changes", "未发生实际变更")
	}
	return nil
}
