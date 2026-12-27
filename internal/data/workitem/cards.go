package workitem

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// NewCardReader evaluates both projections against the same authorized records.
// Only the public capability and transition requests have separate request limits.
func NewCardReader(gates workitemtx.TransitionGateReader) workitemtx.CardReader {
	return func(ctx context.Context, tx *sql.Tx, scope workitemtx.CardScope, ids []string) (map[string]workitemtx.CardActions, error) {
		access := newRecordAccess(tx, workitembiz.Actor{Subject: scope.Subject}, scope.ProjectID)
		access.admin, access.projectEditor = scope.Admin, scope.Editor
		access, err := access.forActionRead(ctx, ids, authzsql.Active, scope.Revisions)
		if err != nil {
			return nil, err
		}
		check := recordCapabilityCheck{access: access, configRevision: scope.ConfigRevision, canEdit: access.admin || access.projectEditor}
		reader, err := access.targetReader(ctx, gates)
		if err != nil {
			return nil, err
		}
		result := make(map[string]workitemtx.CardActions, len(ids))
		for _, id := range ids {
			capabilities, err := check.item(ctx, id)
			if err != nil {
				return nil, err
			}
			targets, err := reader.transitionItem(ctx, access, scope.ConfigRevision, id)
			if err != nil {
				return nil, err
			}
			result[id] = workitemtx.CardActions{Capabilities: capabilities, TransitionTargets: targets}
		}
		return result, nil
	}
}

type attachmentKey struct{ record, field, file string }

// actionRead is transaction-local. No command may use its preview facts as
// authorization for a write.
type actionRead struct {
	human      bool
	moved      map[string]bool
	routing    map[string]string
	bindings   map[attachmentKey]bool
	members    map[string]bool
	archive    map[string]archiveReferences
	gates      map[flowGateKey]flowGate
	flows      map[string]recordFlowSnapshot
	nodes      map[string]*nodeRead
	adminTypes map[string]bool
}

func (access recordAccess) forActionRead(ctx context.Context, ids []string, lifecycle authzsql.Lifecycle, revisions map[string]workitembiz.WorkItemRevision) (recordAccess, error) {
	read := &actionRead{
		flows: make(map[string]recordFlowSnapshot), moved: make(map[string]bool),
		routing: make(map[string]string), bindings: make(map[attachmentKey]bool), adminTypes: make(map[string]bool),
	}
	access.actionRead = read
	access.projectDefinitions = make(recordProjectDefinitions)
	var err error
	if revisions == nil {
		access, err = access.forBatchRead(ctx, ids, lifecycle)
	} else {
		access, err = access.loadBatchRows(ctx, ids, lifecycle, revisions)
	}
	if err != nil {
		return recordAccess{}, err
	}
	if !access.admin && !access.projectEditor || len(access.checking.revisions) == 0 {
		return access, nil
	}
	tenantID, projectID := access.actor.TenantID(), access.projectID
	read.human, err = authzread.IsHumanMemberTx(ctx, access.tx, access.actor.Subject)
	if err != nil {
		return recordAccess{}, err
	}
	visible := slices.Collect(maps.Keys(access.checking.revisions))
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id, r.type_id, `+workitemtx.NodeRequiresAdministratorSQL+`, COALESCE(line.routing_key, ''), EXISTS (
		SELECT 1 FROM record_moves m WHERE (m.tenant_id, m.source_project_id, m.source_record_id) = (r.tenant_id, r.project_id, r.id))
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		LEFT JOIN space_business_lines line ON (line.tenant_id,line.space_id,line.id) =
			(r.tenant_id,r.business_line_space_id,r.business_line_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])`, tenantID, projectID, visible)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id, typeID, routing string
		var admin, moved bool
		err := row.Scan(&id, &typeID, &admin, &routing, &moved)
		read.adminTypes[typeID] = admin
		read.routing[id], read.moved[id] = routing, moved
		return struct{}{}, err
	})
	if err != nil {
		return recordAccess{}, err
	}
	// Pinned forms and stored values can still refer to a retired field. Prime
	// all involved types together, including negative lookups for such fields.
	candidates := make(map[string]map[string]bool)
	members := make(map[string]struct{})
	for _, id := range visible {
		record := access.checking.records[id]
		fields := candidates[record.TypeID]
		if fields == nil {
			fields = make(map[string]bool)
			candidates[record.TypeID] = fields
		}
		for id := range record.Values {
			fields[id] = true
		}
		collect := func(form *configmodel.RecordTransitionForm) {
			if form == nil {
				return
			}
			for _, field := range form.Fields {
				fields[field.ID] = true
				// Required values on retired member fields still need an active membership.
				if field.Required {
					collectNewFieldMembers(members, field, nil, record.Values[field.ID])
				}
			}
		}
		for _, edge := range record.FlowTransitions {
			collect(edge.Form)
		}
		for _, form := range read.flows[id].Forms {
			collect(form)
		}
	}
	read.members, err = loadActiveProjectMemberSet(ctx, access.tx, tenantID, projectID, members)
	if err != nil {
		return recordAccess{}, err
	}
	if err := access.fieldCache.Preload(ctx, access.tx, tenantID, projectID, candidates); err != nil {
		return recordAccess{}, err
	}
	return access, nil
}

func (access recordAccess) humanMember(ctx context.Context) (bool, error) {
	if access.actionRead != nil {
		return access.actionRead.human, nil
	}
	return authzread.IsHumanMemberTx(ctx, access.tx, access.actor.Subject)
}

func (access recordAccess) movedSource(ctx context.Context, id string) (bool, error) {
	if access.actionRead != nil {
		return access.actionRead.moved[id], nil
	}
	return isRecordMovedSourceTx(ctx, access.tx, access.actor.TenantID(), access.projectID, id)
}

func (read *actionRead) detailFormID(ctx context.Context, tx *sql.Tx, tenantID, projectID string, kind configmodel.ProjectWorkItemType, memberID string, record workitembiz.Record) (string, error) {
	if read != nil {
		return workitemmodel.SelectedDetailFormID(kind, memberID, record.RoleAssignments, read.routing[record.ID]), nil
	}
	return readFullRecordDetailFormID(ctx, tx, tenantID, projectID, kind, memberID, record)
}

// targetReader binds the dry-run checks to batched facts instead of taking a
// new snapshot or reading dependencies for each outgoing edge.
func (access recordAccess) targetReader(ctx context.Context, gates workitemtx.TransitionGateReader) (*Service, error) {
	reader := &Service{}
	if !access.admin && !access.projectEditor || len(access.checking.revisions) == 0 {
		return reader, nil
	}
	read := access.actionRead
	tenantID, projectID := access.actor.TenantID(), access.projectID
	ids := slices.Collect(maps.Keys(access.checking.revisions))
	var err error
	read.gates, err = access.readFlowGates(ctx, ids, "", nil, false)
	if err != nil {
		return nil, err
	}
	read.archive, err = loadArchiveReferences(ctx, access.tx, tenantID, projectID, ids, nil)
	if err != nil {
		return nil, err
	}
	rows, err := access.tx.QueryContext(ctx, `SELECT record_id, field_id, file_id FROM record_file_bindings
		WHERE (tenant_id, project_id) = ($1, $2) AND record_id = ANY($3::uuid[])`, tenantID, projectID, ids)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var key attachmentKey
		err := row.Scan(&key.record, &key.field, &key.file)
		read.bindings[key] = true
		return struct{}{}, err
	})
	if err != nil {
		return nil, err
	}
	if len(read.flows) > 0 {
		if err := access.readTargetNodes(ctx); err != nil {
			return nil, err
		}
	}
	if gates == nil {
		return nil, errors.New("planning checks for transition targets are not configured")
	}
	reader.planningHooks.PlanDeliverableAndSchedule, err = gates(ctx, access.tx, tenantID, projectID, ids, read.flows)
	if err != nil {
		return nil, err
	}
	return reader, nil
}
