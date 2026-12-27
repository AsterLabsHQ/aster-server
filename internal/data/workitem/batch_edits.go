package workitem

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// batchEdits belongs to one project snapshot. No resolved replacement is
// persisted in the job or used as the caller's confirmation.
type batchEdits struct {
	fields        map[string]map[string]configmodel.Field
	members       map[string]bool
	filters       map[string][]batchFilter
	routing       map[string]string
	uploads       map[string]string
	prerequisites map[string]crossSpacePrerequisiteCheck
	activities    map[string]bool
	tasks         map[string]bool
	bindings      *recordAttachmentBindings
}

type batchFilter struct {
	link          workitembiz.Link
	field, option string
}

func (s *Service) checkBatch(ctx context.Context, access recordAccess, plan recordBatchUpdatePlan) (recordAccess, error) {
	definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, plan.configRevision)
	if err != nil {
		return access, err
	}
	ids, err := access.batchSprintEndpoints(ctx, definition, plan)
	if err != nil {
		return access, err
	}
	if access.writing {
		if err := access.lockBatchRecords(ctx, ids); err != nil {
			return access, err
		}
	}
	access, err = access.forBatchCheck(ctx, ids)
	if err != nil {
		return access, err
	}
	edits := &batchEdits{fields: make(map[string]map[string]configmodel.Field)}
	access.checking.edits = edits
	types := indexBy(definition.Types, func(t configmodel.ProjectWorkItemType) string { return t.ID })
	for _, record := range access.checking.records {
		if edits.fields[record.TypeID] == nil {
			edits.fields[record.TypeID] = projectTypeFields(definition, types[record.TypeID])
		}
	}
	if err := access.loadBatchFieldPolicies(ctx, plan); err != nil {
		return access, err
	}
	if err := edits.load(ctx, access, plan, definition); err != nil {
		return access, err
	}
	claims := plan.newAttachmentClaims()
	for i := range plan.items {
		row := &plan.items[i]
		if plan.operation == recordBatchUpdateOperation {
			if row.rejected = row.resolve(ctx, access, plan.configRevision); row.rejected != nil {
				continue
			}
		}
		before := access.checking.records[row.id]
		if row.sprintOnly() {
			row.proposed = before
			continue
		}
		kind := types[before.TypeID]
		row.update.edits = edits
		row.update.activeMembers = edits.members
		row.update.recordType = &kind
		update := row.update
		update.batchTransitionAttachmentClaims = claims
		row.proposed, row.rejected = s.updateRecordInTransaction(ctx, access, plan.configRevision, row.id, update, true)
	}
	for _, row := range plan.items {
		if _, _, err := rejectionReason(row.rejected); err != nil {
			return access, err
		}
	}
	if err := access.checkBatchAudience(ctx, plan); err != nil {
		return access, err
	}
	if err := s.checkBatchSprints(ctx, access, plan); err != nil {
		return access, err
	}
	return access, nil
}

// The project write lock stabilizes the link graph. Acquire every record in
// one order, then fence the original audience groups before reading revisions.
func (access recordAccess) lockBatchRecords(ctx context.Context, ids []string) error {
	tenant, project := access.actor.TenantID(), access.projectID
	if _, err := access.tx.ExecContext(ctx, `SELECT id FROM records
		WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[]) ORDER BY id FOR NO KEY UPDATE`,
		tenant, project, ids); err != nil {
		return err
	}
	if access.admin || access.actor.IsApplication() {
		return nil
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT DISTINCT unnest(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`)
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, tenant, project, ids)
	groups, err := scanRows(rows, err, func(row scanner) (string, error) { var id string; err := row.Scan(&id); return id, err })
	if err != nil {
		return err
	}
	// Pin the grants used by every action and field in the same lock order
	// as row visibility. A membership granted concurrently cannot authorize
	// an edit unless its group was part of this lock set.
	active, err := activePermissionGroupIDs(ctx, access.tx, access.actor, project, "")
	if err != nil {
		return err
	}
	if err := access.lockRecordVisibilityGroups(ctx, append(groups, active...)); err != nil {
		return err
	}
	if len(active) > 0 {
		current, err := activePermissionGroupIDs(ctx, access.tx, access.actor, project, "")
		if err != nil {
			return err
		}
		active = slices.DeleteFunc(active, func(id string) bool { return !slices.Contains(current, id) })
	}
	access.groupAccess.ids, access.groupAccess.loaded = active, true
	return nil
}

// Include retired fields from pinned transitions in the same policy lookup
// as ordinary edits, including when a receipt is being reauthorized.
func (access recordAccess) loadBatchFieldPolicies(ctx context.Context, plan recordBatchUpdatePlan) error {
	if access.admin {
		return nil
	}
	byType := make(map[string]map[string]bool)
	for _, row := range plan.items {
		kind := access.checking.records[row.id].TypeID
		if kind == "" {
			continue
		}
		ids := byType[kind]
		if ids == nil {
			ids = make(map[string]bool)
			byType[kind] = ids
		}
		for id := range row.changes.Values {
			ids[id] = true
		}
		for id := range row.update.Values {
			ids[id] = true
		}
		for id := range row.update.TransitionValues {
			ids[id] = true
		}
	}
	for kind, ids := range byType {
		if len(ids) > 0 {
			if _, err := access.fieldPoliciesFor(ctx, kind, slices.Collect(maps.Keys(ids))); err != nil {
				return err
			}
		}
	}
	return nil
}

func (edits *batchEdits) load(ctx context.Context, access recordAccess, plan recordBatchUpdatePlan, definition configmodel.ProjectDefinition) error {
	tenant, project := access.actor.TenantID(), access.projectID
	candidates := make(map[string]struct{})
	uploads := make(map[string]struct{})
	ids := plan.recordIDs()
	var routed, from, to []string
	for _, row := range plan.items {
		before := access.checking.records[row.id]
		if row.update.Status != nil {
			from = append(from, before.Status)
			to = append(to, *row.update.Status)
		}
		if before.ID == "" {
			continue
		}
		if before.BusinessLineID != "" {
			routed = append(routed, row.id)
		}
		fields := edits.fields[before.TypeID]
		collect := func(field configmodel.Field, raw json.RawMessage) {
			collectNewFieldMembers(candidates, field, nil, raw)
			if field.Kind == attachmentFieldKind {
				files, _ := parseAttachmentFieldIDs(raw)
				for _, id := range files {
					uploads[id] = struct{}{}
				}
			}
		}
		for id, c := range row.changes.Values {
			if c.Set != nil {
				collect(fields[id], c.Set)
			}
			if fields[id].Kind == "multi_member" {
				for _, member := range c.Add {
					candidates[member] = struct{}{}
				}
			}
		}
		for id, value := range row.update.Values {
			collect(fields[id], value)
		}
		for id, value := range row.update.TransitionValues {
			collect(fields[id], value)
		}
		for _, edge := range before.FlowTransitions {
			if row.update.Status == nil || edge.From != before.Status || edge.To != *row.update.Status || edge.Form == nil {
				continue
			}
			for _, field := range edge.Form.Fields {
				if raw, ok := row.update.TransitionValues[field.ID]; ok {
					collect(field, raw)
				}
				if field.Kind == attachmentFieldKind && field.Required {
					collect(field, before.Values[field.ID])
				}
			}
		}
		assignees := row.update.AssigneeIDs
		if row.changes.AssigneeIDs != nil {
			// Gather the possible members without resolving an operation before
			// checking the scoped revision.
			change := row.changes.AssigneeIDs
			assignees = change.Set
			if change.Set == nil {
				assignees = slices.Concat(before.AssigneeIDs, change.Add)
			}
		}
		for _, id := range assignees {
			candidates[id] = struct{}{}
		}
	}
	// Malformed identifiers are rejected by field validation, never sent as SQL text.
	for id := range candidates {
		if !workitembiz.ConfigIdentifier.MatchString(id) {
			delete(candidates, id)
		}
	}
	members, err := loadActiveProjectMemberSet(ctx, access.tx, tenant, project, candidates)
	if err != nil {
		return err
	}
	edits.members = members
	if len(to) > 0 {
		// Ordinary status flows need the planning checks only for actual tasks
		// or activity targets. Read the existence of both for the selection.
		edits.activities, edits.tasks = map[string]bool{}, map[string]bool{}
		rows, err := access.tx.QueryContext(ctx, `SELECT id, true FROM tasks
			WHERE (tenant_id,project_id)=($1,$2) AND id=ANY($3::uuid[])
			UNION ALL SELECT target_record_id,false FROM record_plan_activity_dependencies
			WHERE (tenant_id,project_id,target_node_id)=($1,$2,'') AND target_record_id=ANY($3::uuid[])
			UNION ALL SELECT target_record_id,false FROM cross_project_plan_dependencies
			WHERE (tenant_id,target_project_id,target_node_id)=($1,$2,'') AND target_record_id=ANY($3::uuid[])`, tenant, project, ids)
		_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
			var id string
			var task bool
			if err := row.Scan(&id, &task); err != nil {
				return struct{}{}, err
			}
			if task {
				edits.tasks[id] = true
			} else {
				edits.activities[id] = true
			}
			return struct{}{}, nil
		})
		if err != nil {
			return err
		}
		edits.prerequisites, err = access.crossSpacePrerequisites(ctx, ids, from, to, "", false, "")
		if err != nil {
			return err
		}
	}
	if len(routed) > 0 {
		rows, err := access.tx.QueryContext(ctx, `SELECT r.id,line.routing_key FROM records r JOIN space_business_lines line
			ON (line.tenant_id,line.space_id,line.id)=(r.tenant_id,r.business_line_space_id,r.business_line_id)
			WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, tenant, project, routed)
		edits.routing = make(map[string]string)
		_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
			var id, key string
			err := row.Scan(&id, &key)
			edits.routing[id] = key
			return struct{}{}, err
		})
		if err != nil {
			return err
		}
	}
	if slices.ContainsFunc(definition.Relations, func(r configmodel.Relation) bool { return r.TargetFieldID != "" }) {
		rows, err := access.tx.QueryContext(ctx, `SELECT l.relation_id,l.source_id,l.target_id,d.target_field_id,d.target_option_id
			FROM record_links l JOIN relation_defs d ON (d.tenant_id,d.project_id,d.id)=(l.tenant_id,l.project_id,l.relation_id)
			WHERE (l.tenant_id,l.project_id)=($1,$2) AND l.target_id=ANY($3::uuid[]) AND d.target_field_id IS NOT NULL`, tenant, project, ids)
		edits.filters = make(map[string][]batchFilter)
		_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
			var f batchFilter
			err := row.Scan(&f.link.RelationID, &f.link.SourceID, &f.link.TargetID, &f.field, &f.option)
			edits.filters[f.link.TargetID] = append(edits.filters[f.link.TargetID], f)
			return struct{}{}, err
		})
		if err != nil {
			return err
		}
	}
	if len(uploads) > 0 && plan.operation == recordBatchTransitionOperation {
		rows, err := access.tx.QueryContext(ctx, `SELECT u.id,COALESCE(b.record_id::text,''),COALESCE(b.field_id,'')
			FROM file_uploads u LEFT JOIN record_file_bindings b ON (b.tenant_id,b.project_id,b.file_id)=(u.tenant_id,u.project_id,u.id)
			WHERE (u.tenant_id,u.project_id)=($1,$2) AND u.id=ANY($3::uuid[])
			AND ((u.state='committed' AND b.record_id IS NOT NULL) OR
				(u.state='verified' AND u.expires_at>clock_timestamp() AND u.member_id=$4))`,
			tenant, project, slices.Collect(maps.Keys(uploads)), access.memberID())
		edits.uploads = make(map[string]string)
		_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
			var id, record, field string
			err := row.Scan(&id, &record, &field)
			slot := ""
			if record != "" {
				slot = record + "\x00" + field
			}
			edits.uploads[id] = slot
			return struct{}{}, err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (edits *batchEdits) checkFilters(recordID string, values map[string]json.RawMessage, removed []workitembiz.Link) error {
	for _, f := range edits.filters[recordID] {
		if slices.Contains(removed, f.link) {
			continue
		}
		var option string
		if json.Unmarshal(values[f.field], &option) != nil || option != f.option {
			return conflict("relation_filter_conflict", "字段修改会使已有的关联失效，请先调整关联")
		}
	}
	return nil
}

func (edits *batchEdits) checkAssignees(ids []string) error {
	for _, id := range ids {
		if !edits.members[id] {
			return invalid("invalid_assignee", "执行人员必须是当前项目的成员")
		}
	}
	return nil
}

func (edits *batchEdits) checkMembers(ids map[string]struct{}) error {
	for id := range ids {
		if !edits.members[id] {
			return invalid("invalid_member_reference", "人员字段新引用的人员必须是当前项目的有效成员")
		}
	}
	return nil
}

// Evaluate all proposed rows against the original graph with the same
// participant and audience predicates as an ordinary preview.
func (access recordAccess) checkBatchAudience(ctx context.Context, plan recordBatchUpdatePlan) error {
	if access.admin {
		return nil
	}
	type candidate struct {
		ID        string                     `json:"id"`
		Assigned  bool                       `json:"assigned"`
		Values    map[string]json.RawMessage `json:"attrs"`
		Assignees []string                   `json:"assignees"`
		Roles     map[string][]string        `json:"roles"`
	}
	var candidates []candidate
	member := access.memberID()
	for _, row := range plan.items {
		if row.rejected != nil || access.checking.actions[row.id].projectVisible {
			continue
		}
		r := row.proposed
		assigned := member != "" && slices.Contains(r.AssigneeIDs, member)
		for _, role := range r.RoleAssignments {
			assigned = assigned || member != "" && slices.Contains(role, member)
		}
		candidates = append(candidates, candidate{r.ID, assigned, r.Values, sliceOrEmpty(r.AssigneeIDs), r.RoleAssignments})
	}
	if len(candidates) == 0 {
		return nil
	}
	raw, err := json.Marshal(candidates)
	if err != nil {
		return err
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id FROM jsonb_to_recordset($4::jsonb)
		AS patch(id uuid,assigned boolean,attrs jsonb,assignees text[],roles jsonb)
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,patch.id)
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		CROSS JOIN LATERAL (SELECT NULLIF($3,'') IS NOT NULL AND (COALESCE(r.created_by_member_id=$3,false) OR patch.assigned) AS participant) candidate
		WHERE ((kind.visibility='project' OR candidate.participant)
			AND project_record_audience_path_allows_with_candidate(r.tenant_id,r.project_id,r.id,
				r.created_by_member_id,patch.attrs,kind.visibility_rules,$3,ARRAY[r.id],candidate.participant,patch.assignees,COALESCE(patch.roles,'null'::jsonb))) IS NOT TRUE`,
		access.actor.TenantID(), access.projectID, member, string(raw))
	rejected, err := scanRows(rows, err, func(row scanner) (string, error) { var id string; err := row.Scan(&id); return id, err })
	if err != nil {
		return err
	}
	for i := range plan.items {
		if slices.Contains(rejected, plan.items[i].id) {
			plan.items[i].rejected = recordAudienceForbidden()
		}
	}
	return nil
}
