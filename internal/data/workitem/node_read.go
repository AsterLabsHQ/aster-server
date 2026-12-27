package workitem

import (
	"context"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	reviewtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/review"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type nodeRead struct {
	state               recordNodeState
	assignments         map[string][]string
	editors, assignable []string
	delegation          string
	requirements        map[string]nodeRequirement
	revisions           map[recordNodeRevisionKey]RecordNodeRevision
}

type nodeRequirement struct{ openIssues, workTime bool }

// The action simulation mutates a private copy of each attempt history. Facts
// for the current attempt, assignees and revisions are shared by its actions.
func (access recordAccess) readTargetNodes(ctx context.Context) error {
	read := access.actionRead
	read.nodes = make(map[string]*nodeRead, len(read.flows))
	definitions := make(map[string][]configmodel.ProjectWorkflowNode, len(read.flows))
	var ids, lineRecords, lines []string
	for id, flow := range read.flows {
		ids = append(ids, id)
		definitions[id] = flow.NodeFlow.Nodes
		if line := access.checking.records[id].BusinessLineID; line != "" {
			lineRecords = append(lineRecords, id)
			lines = append(lines, line)
		}
	}
	states, err := loadNodeStates(ctx, access.tx, access.actor.TenantID(), access.projectID, definitions)
	if err != nil {
		return err
	}
	var grants map[string]string
	if len(lines) != 0 {
		grants, err = access.businessLineNodeGrants(ctx, lineRecords, lines)
		if err != nil {
			return err
		}
	}
	var requests []scopedNodeRevision
	for id, flow := range read.flows {
		state := states[id]
		read.nodes[id] = &nodeRead{state: state, delegation: grants[id],
			assignments: make(map[string][]string), requirements: make(map[string]nodeRequirement)}
		current := state.CurrentAttempts()
		record := access.checking.records[id]
		for _, node := range flow.NodeFlow.Nodes {
			index, exists := current[node.ID]
			if !exists || state.Attempts[index].State != nodeActive || node.Completion == automaticNodeCompletion {
				continue
			}
			request, err := access.nodeSubmissionRevisionRequest(ctx, record, node, state.Attempts[index].Attempt, flow)
			if err != nil {
				return err
			}
			requests = append(requests, nodeRevisionScope(record, request))
		}
	}
	revisions, err := access.readNodeRevisions(ctx, requests)
	if err != nil {
		return err
	}
	for id, facts := range read.nodes {
		facts.revisions = revisions[id]
	}
	if err := access.readNodeEditors(ctx, ids); err != nil {
		return err
	}
	return access.readNodeRequirements(ctx, ids)
}

func (access recordAccess) readNodeEditors(ctx context.Context, ids []string) error {
	// Role-linked owners need an active editor role. Explicit owners must also
	// be able to read the record, using their own role and row visibility.
	rows, err := access.tx.QueryContext(ctx, `SELECT DISTINCT a.record_id, '', pm.member_id
		FROM record_role_assignments a JOIN project_members pm USING (tenant_id,project_id,member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE (a.tenant_id,a.project_id)=($1,$2) AND a.record_id=ANY($3::uuid[]) AND `+activeRecordNodeEditorSQL+`
		UNION ALL
		SELECT owner.record_id, owner.node_id, pm.member_id
		FROM record_node_assignees owner JOIN records r
			ON (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
			 = (owner.tenant_id,owner.project_id,owner.record_id,owner.type_id,owner.flow_config_revision,owner.flow_key)
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(owner.tenant_id,owner.project_id,owner.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND `+activeRecordNodeEditorSQL+` AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted),
		access.actor.TenantID(), access.projectID, ids)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id, node, member string
		if err := row.Scan(&id, &node, &member); err != nil {
			return struct{}{}, err
		}
		facts := access.actionRead.nodes[id]
		if node == "" {
			facts.editors = append(facts.editors, member)
		} else {
			facts.assignments[node] = append(facts.assignments[node], member)
			facts.assignable = append(facts.assignable, member)
		}
		return struct{}{}, nil
	})
	return err
}

func (access recordAccess) readNodeRequirements(ctx context.Context, ids []string) error {
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id, a.current_node_id,
		EXISTS (SELECT 1 FROM record_review_issues receipt
			JOIN records issue ON (issue.tenant_id,issue.project_id,issue.id)=(receipt.tenant_id,receipt.project_id,receipt.issue_record_id)
			WHERE (receipt.tenant_id,receipt.project_id,receipt.source_record_id,receipt.gate_node_id) =
				(r.tenant_id,r.project_id,r.id,a.current_node_id)
			AND receipt.gate_from_attempt<=a.attempt AND `+reviewtx.CurrentReviewIssueSourceSQL+`
			AND NOT `+reviewtx.ReviewIssueClosedSQL+`),
		EXISTS (SELECT 1 FROM work_time_entries e WHERE `+workitemtx.WorkTimeEntryRecordMatch+`
			AND (e.node_id,e.node_attempt)=(a.current_node_id,a.attempt) AND e.voided_at IS NULL
			AND (e.workflow_config_revision,e.workflow_type_id,e.workflow_id,e.workflow_epoch)=
				(r.flow_config_revision,r.type_id,r.flow_key,`+workitemtx.RecordWorkflowEpochForRecordSQL+`))
		FROM records r JOIN record_node_attempts a ON (a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[])
			AND a.current_node_id IS NOT NULL AND a.snapshot->>'state'='active'`, access.actor.TenantID(), access.projectID, ids)
	_, err = scanRows(rows, err, func(row scanner) (struct{}, error) {
		var id, node string
		var requirements nodeRequirement
		if err := row.Scan(&id, &node, &requirements.openIssues, &requirements.workTime); err != nil {
			return struct{}{}, err
		}
		access.actionRead.nodes[id].requirements[node] = requirements
		return struct{}{}, nil
	})
	return err
}
