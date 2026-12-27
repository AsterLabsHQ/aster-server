package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	filestore "github.com/AsterLabsHQ/aster-server/internal/data/files"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// recordFacts belongs to one actor, project and transaction. A writer builds
// a fresh set under the project, record and permission group locks.
type recordFacts struct {
	records      map[string]workitembiz.Record
	actions      map[string]recordActionAccess
	revisions    map[string]workitembiz.WorkItemRevision
	flows        map[string]recordFlowSnapshot
	routing      map[string]string
	fields       map[string]map[string]configmodel.Field
	members      map[string]bool
	filters      map[string][]linkFilter
	uploads      map[string]attachmentUpload
	bindings     *recordAttachmentBindings
	removals     map[string]removalReferences
	gates        map[flowGateKey]flowGate
	planning     *workitemtx.PlanDeliverableAndScheduleHooks
	publications workitemtx.PublicationChecks
	nodes        map[string]*nodeRead
	adminTypes   map[string]bool
	taskTypes    map[string]bool
	human        bool
	moved        map[string]bool
}

type factRequest struct {
	// A board already has projected revisions in this read transaction.
	revisions                            map[string]workitembiz.WorkItemRevision
	capabilities, targets, lifecycleOnly bool
	// Import parsing supplies the active directory of the same transaction.
	members     map[string]bool
	plan        *recordBatchUpdatePlan
	replay      bool
	transitions workitemtx.TransitionGateReader
}

func (access recordAccess) loadRecordFacts(ctx context.Context, ids []string, lifecycle authzsql.Lifecycle, request factRequest) (recordAccess, error) {
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !workitembiz.ValidWorkItemID(id) })
	if access.projectDefinitions == nil {
		access.projectDefinitions = make(recordProjectDefinitions)
	}
	if access.writing {
		if err := access.lockBatchRecords(ctx, ids); err != nil {
			return recordAccess{}, err
		}
		request.revisions = nil
		access.fieldCache = authzread.NewFieldPolicyCache()
	}
	var err error
	revisions := request.revisions
	if revisions == nil {
		revisions, err = access.loadWorkItemRevisions(ctx, ids, lifecycle)
		if err != nil {
			return recordAccess{}, err
		}
	}
	facts := &recordFacts{
		revisions: revisions, records: make(map[string]workitembiz.Record, len(revisions)),
		flows: make(map[string]recordFlowSnapshot), routing: make(map[string]string),
		moved: make(map[string]bool), adminTypes: make(map[string]bool), taskTypes: make(map[string]bool),
		fields: make(map[string]map[string]configmodel.Field), members: request.members,
	}
	access.facts = facts
	if len(revisions) == 0 {
		return access, nil
	}
	ids = slices.Collect(maps.Keys(revisions))
	tenant, project := access.actor.TenantID(), access.projectID
	rows, err := access.tx.QueryContext(ctx, `SELECT COALESCE(line.routing_key,''), kind.is_task, `+workitemtx.NodeRequiresAdministratorSQL+`,
        EXISTS (SELECT 1 FROM record_moves m WHERE (m.tenant_id,m.source_project_id,m.source_record_id)=(r.tenant_id,r.project_id,r.id)),
        `+recordColumns+recordFrom+`
        JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
        LEFT JOIN space_business_lines line ON (line.tenant_id,line.space_id,line.id)=(r.tenant_id,r.business_line_space_id,r.business_line_id)
        WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.id = ANY($3::uuid[]) AND `+
		authzsql.RecordLifecycle(authzsql.Table("r"), lifecycle), tenant, project, ids)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var routing string
		var task, admin, moved bool
		record, err := scanRecordFlow(row, facts.flows, &routing, &task, &admin, &moved)
		if err != nil {
			return struct{}{}, err
		}
		facts.records[record.ID] = record
		facts.taskTypes[record.TypeID] = task
		facts.routing[record.ID], facts.adminTypes[record.TypeID], facts.moved[record.ID] = routing, admin, moved
		return struct{}{}, nil
	})
	if err != nil {
		return recordAccess{}, err
	}
	if !access.admin {
		facts.actions, err = access.loadRecordActions(ctx, ids)
		if err != nil {
			return recordAccess{}, err
		}
	}
	if request.lifecycleOnly || (request.capabilities || request.targets) && !access.admin && !access.projectEditor {
		return access, nil
	}
	if request.capabilities {
		facts.human, err = authzread.IsHumanMemberTx(ctx, access.tx, access.actor.Subject)
		if err != nil {
			return recordAccess{}, err
		}
	}
	if err := access.loadValueFacts(ctx, ids, request); err != nil {
		return recordAccess{}, err
	}
	if request.replay {
		return access, nil
	}
	if len(facts.flows) > 0 && (request.targets || request.plan != nil || request.members != nil) {
		if err := access.readNodes(ctx, request.targets); err != nil {
			return recordAccess{}, err
		}
	}
	if request.targets || request.plan != nil && request.plan.operation == recordBatchTransitionOperation {
		if err := access.loadTransitionFacts(ctx, ids, request); err != nil {
			return recordAccess{}, err
		}
	}
	return access, nil
}

// Shared definitions stay immutable. Conditional forms change requirements
// only on a copy for the record being validated.
func (facts *recordFacts) typeFields(definition configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType) map[string]configmodel.Field {
	if facts == nil {
		return projectTypeFields(definition, kind)
	}
	if fields, ok := facts.fields[kind.ID]; ok {
		return fields
	}
	fields := projectTypeFields(definition, kind)
	facts.fields[kind.ID] = fields
	return fields
}

// Include stored and submitted IDs as well as pinned forms. Missing policies
// for retired fields are negative lookups shared by the whole selection.
func (access recordAccess) loadValueFacts(ctx context.Context, ids []string, request factRequest) error {
	facts := access.facts
	tenant, project := access.actor.TenantID(), access.projectID
	policies := make(map[string]map[string]bool)
	members, files := make(map[string]struct{}), make(map[string]struct{})
	var definition configmodel.ProjectDefinition
	var types map[string]configmodel.ProjectWorkItemType
	if request.plan != nil && !request.replay {
		definition = access.projectDefinitions[request.plan.configRevision]
		types = indexBy(definition.Types, func(t configmodel.ProjectWorkItemType) string { return t.ID })
	}
	collect := func(field configmodel.Field, raw json.RawMessage) {
		collectNewFieldMembers(members, field, nil, raw)
		if field.Kind == attachmentFieldKind {
			ids, _ := parseAttachmentFieldIDs(raw)
			for _, id := range ids {
				files[id] = struct{}{}
			}
		}
	}
	collectForm := func(record workitembiz.Record, form *configmodel.RecordTransitionForm, answers map[string]json.RawMessage) {
		if form == nil {
			return
		}
		for _, field := range form.Fields {
			policies[record.TypeID][field.ID] = true
			if raw, ok := answers[field.ID]; ok {
				collect(field, raw)
			} else if field.Required {
				collect(field, record.Values[field.ID])
			}
		}
	}
	for id, record := range facts.records {
		fields := policies[record.TypeID]
		if fields == nil {
			fields = make(map[string]bool)
			policies[record.TypeID] = fields
			if types != nil {
				facts.typeFields(definition, types[record.TypeID])
			}
		}
		for field := range record.Values {
			fields[field] = true
		}
		if !request.targets {
			continue
		}
		for _, edge := range record.FlowTransitions {
			collectForm(record, edge.Form, nil)
		}
		for _, form := range facts.flows[id].Forms {
			collectForm(record, form, nil)
		}
	}
	if request.plan != nil {
		for _, row := range request.plan.items {
			before, ok := facts.records[row.id]
			if !ok {
				continue
			}
			fields := facts.fields[before.TypeID]
			policy := policies[before.TypeID]
			for id, change := range row.changes.Values {
				policy[id] = true
				if change.Set != nil {
					collect(fields[id], change.Set)
				}
				if fields[id].Kind == "multi_member" {
					for _, member := range change.Add {
						members[member] = struct{}{}
					}
				}
			}
			for id, value := range row.update.Values {
				policy[id] = true
				collect(fields[id], value)
			}
			for id, value := range row.update.TransitionValues {
				policy[id] = true
				collect(fields[id], value)
			}
			if request.replay {
				continue
			}
			for _, edge := range before.FlowTransitions {
				if row.update.Status == nil || edge.From != before.Status || edge.To != *row.update.Status || edge.Form == nil {
					continue
				}
				collectForm(before, edge.Form, row.update.TransitionValues)
			}
			assignees := row.update.AssigneeIDs
			if change := row.changes.AssigneeIDs; change != nil {
				assignees = change.Set
				if change.Set == nil {
					assignees = slices.Concat(before.AssigneeIDs, change.Add)
				}
			}
			for _, id := range assignees {
				members[id] = struct{}{}
			}
		}
	}
	if !access.admin {
		candidates := make(map[string][]string, len(policies))
		for kind, fields := range policies {
			candidates[kind] = slices.Collect(maps.Keys(fields))
		}
		if err := access.fieldCache.Preload(ctx, access.tx, tenant, project, candidates); err != nil {
			return err
		}
	}
	if request.replay {
		return nil
	}
	var err error
	if facts.members == nil {
		for id := range members {
			if !workitembiz.ConfigIdentifier.MatchString(id) {
				delete(members, id)
			}
		}
		facts.members, err = loadActiveProjectMemberSet(ctx, access.tx, tenant, project, members)
		if err != nil {
			return err
		}
	}
	if len(files) > 0 {
		if access.writing {
			if err := filestore.LockQuotaTx(ctx, access.tx, tenant, project); err != nil {
				return err
			}
		}
		facts.uploads, err = loadAttachmentUploads(ctx, access.tx, tenant, project, access.memberID(), access.actor.InstallationID(), slices.Collect(maps.Keys(files)))
		if err != nil {
			return err
		}
	}
	facts.filters = make(map[string][]linkFilter)
	if request.members != nil || slices.ContainsFunc(definition.Relations, func(r configmodel.Relation) bool { return r.TargetFieldID != "" }) {
		facts.filters, err = loadLinkFilters(ctx, access.tx, tenant, project, ids)
	}
	return err
}

func (access recordAccess) loadTransitionFacts(ctx context.Context, ids []string, request factRequest) error {
	facts := access.facts
	tenant, project := access.actor.TenantID(), access.projectID
	var err error
	facts.gates, err = access.readFlowGates(ctx, ids, "", nil, false)
	if err != nil {
		return err
	}
	var archiveIDs []string
	if request.targets {
		archiveIDs = ids
	} else {
		for _, row := range request.plan.items {
			if r, ok := facts.records[row.id]; ok && row.update.Status != nil && statusArchivesOnEnter(r.Workflow, *row.update.Status) {
				archiveIDs = append(archiveIDs, row.id)
			}
		}
	}
	if len(archiveIDs) > 0 {
		facts.removals, err = loadRemovalReferences(ctx, access.tx, tenant, project, archiveIDs, nil, false)
		if err != nil {
			return err
		}
	}
	if request.transitions == nil {
		return errors.New("planning checks for transitions are not configured")
	}
	hooks, err := request.transitions(ctx, access.tx, tenant, project, ids, facts.flows)
	if err != nil {
		return err
	}
	facts.planning = &hooks
	return nil
}

func (access recordAccess) fullRecord(ctx context.Context, recordID string) (workitembiz.Record, error) {
	return access.selectedRecord(ctx, recordID, false)
}

func (access recordAccess) selectedRecord(ctx context.Context, recordID string, includeArchived bool) (workitembiz.Record, error) {
	if access.facts == nil {
		return lookupFullRecord(ctx, access.tx, access.actor.TenantID(), access.projectID, recordID, includeArchived)
	}
	record, found := access.facts.records[recordID]
	if !found {
		return workitembiz.Record{}, invisibleRecord()
	}
	return record, nil
}

func (access recordAccess) selectedRevision(ctx context.Context, id string, lifecycle authzsql.Lifecycle) (workitembiz.WorkItemRevision, error) {
	if access.facts != nil {
		revision, ok := access.facts.revisions[id]
		if !ok {
			return "", invisibleRecord()
		}
		return revision, nil
	}
	return access.workItemRevision(ctx, id, lifecycle)
}

func (access recordAccess) targetNode(id string) *nodeRead {
	if access.writing || access.facts == nil {
		return nil
	}
	return access.facts.nodes[id]
}

func (access recordAccess) humanMember(ctx context.Context) (bool, error) {
	if access.facts != nil {
		return access.facts.human, nil
	}
	return authzread.IsHumanMemberTx(ctx, access.tx, access.actor.Subject)
}

func (access recordAccess) movedSource(ctx context.Context, id string) (bool, error) {
	if access.facts != nil {
		return access.facts.moved[id], nil
	}
	return isRecordMovedSourceTx(ctx, access.tx, access.actor.TenantID(), access.projectID, id)
}

func (facts *recordFacts) routingKey(ctx context.Context, tx *sql.Tx, tenantID, projectID, id string) (string, error) {
	if facts != nil {
		return facts.routing[id], nil
	}
	return readHistoricalRecordBusinessLineRoutingKey(ctx, tx, tenantID, projectID, id)
}

// Bind once per selection, after its record locks and project definition.
// Single-record commands use the same planning rules with their own record.
func (s *Service) publicationChecks(ctx context.Context, access recordAccess, revision int64) (workitemtx.PublicationChecks, error) {
	if s.planningHooks.Publications == nil {
		return nil, nil
	}
	facts := access.facts
	var selection *workitemtx.PublicationSelection
	if facts != nil {
		if facts.publications != nil {
			return facts.publications, nil
		}
		definition, err := access.projectDefinitions.load(ctx, access.tx, access.actor.TenantID(), access.projectID, revision)
		if err != nil {
			return nil, err
		}
		selection = &workitemtx.PublicationSelection{Records: facts.records, Flows: facts.flows, Definition: definition}
	}
	checks, err := s.planningHooks.Publications(ctx, access.tx, access.actor, access.projectID, access.admin, access.writing, selection)
	if err != nil {
		return nil, err
	}
	if facts != nil {
		facts.publications = checks
	}
	return checks, nil
}
