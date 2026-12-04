package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/authzsql"
)

// RecordNodeRevision is opaque and bound to one admitted node operation.
type RecordNodeRevision string

func (revision RecordNodeRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

type recordNodeRevisionPurpose string

const (
	recordNodeActionRevision      recordNodeRevisionPurpose = "action"
	recordNodeSubmitRevision      recordNodeRevisionPurpose = "submit"
	recordNodeAssigneeRevision    recordNodeRevisionPurpose = "assignees"
	recordNodeReviewTrimRevision  recordNodeRevisionPurpose = "review_trim"
	recordNodeReviewAddRevision   recordNodeRevisionPurpose = "review_add"
	recordNodeReviewIssueRevision recordNodeRevisionPurpose = "review_issue"
)

type recordNodeRevisionKey struct {
	NodeID  string                    `json:"node_id"`
	Attempt int                       `json:"attempt"`
	Purpose recordNodeRevisionPurpose `json:"purpose"`
	RoleID  string                    `json:"role_id"`
}

type recordNodeRevisionRequest struct {
	recordNodeRevisionKey
	FieldIDs  []string `json:"field_ids"`
	MemberIDs []string `json:"member_ids"`
}

// Call after checking the current node command and its actor. Reuse the pinned
// form policy and effective field policy used by the write.
func (access recordAccess) nodeActionRevisionRequest(ctx context.Context, record Record, node ProjectWorkflowNode,
	attempt int, flow recordFlowSnapshot,
) (recordNodeRevisionRequest, error) {
	request := recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{
		NodeID: node.ID, Attempt: attempt, Purpose: recordNodeActionRevision,
	}}
	form := flow.Forms[node.FormID]
	policies, err := access.fieldPolicies(ctx, record.TypeID)
	if err != nil {
		return recordNodeRevisionRequest{}, err
	}
	var fields []Field
	if form != nil {
		fields = form.Fields
	}
	for _, field := range fields {
		current, exists := policies[field.ID]
		if !exists || field.Kind == "formula" {
			continue
		}
		allowed, err := access.allowsFieldWrite(ctx, record, current, false)
		if err != nil {
			return recordNodeRevisionRequest{}, err
		}
		if !allowed {
			continue
		}
		allowed, err = access.allowsFieldWrite(ctx, record, fieldDefinitionAccess(field), false)
		if err != nil {
			return recordNodeRevisionRequest{}, err
		}
		if allowed {
			request.FieldIDs = append(request.FieldIDs, field.ID)
		}
	}
	for _, edge := range flow.NodeFlow.Edges {
		if edge.From != node.ID || edge.Condition == nil {
			continue
		}
		field, exists := policies[edge.Condition.FieldID]
		if !exists {
			continue
		}
		readable, err := access.allowsField(ctx, record, field.read, false)
		if err != nil {
			return recordNodeRevisionRequest{}, err
		}
		if readable {
			request.FieldIDs = append(request.FieldIDs, edge.Condition.FieldID)
		}
	}
	request.FieldIDs = normalizeRecordNodeRevisionIDs(request.FieldIDs)
	return request, nil
}

// For a manual roster, members must be the candidate projection already
// authorized and displayed for this node. Linked edits bind the selected role.
func nodeAssigneeRevisionRequest(nodeID string, attempt int, roleID string, members []string) recordNodeRevisionRequest {
	return recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{
		NodeID: nodeID, Attempt: attempt, Purpose: recordNodeAssigneeRevision, RoleID: roleID,
	}, MemberIDs: normalizeRecordNodeRevisionIDs(members)}
}

func nodeReviewRevisionRequest(nodeID string, attempt int, purpose recordNodeRevisionPurpose) recordNodeRevisionRequest {
	return recordNodeRevisionRequest{recordNodeRevisionKey: recordNodeRevisionKey{NodeID: nodeID, Attempt: attempt, Purpose: purpose}}
}

type recordNodeRevisionFacts struct {
	recordNodeRevisionKey
	typeID, workflow, migration, lifecycle, phase, action, ownOpinion, reviewStamp string
	configRevision, roleGeneration                                                 int64
	fields, roster                                                                 json.RawMessage
}

func (facts recordNodeRevisionFacts) revision(tenantID, projectID, recordID, memberID string) (RecordNodeRevision, error) {
	// No evidence from other nodes, private prerequisites, or the record row
	// revision contributes to the stamp.
	payload, err := json.Marshal(struct {
		Domain, TenantID, ProjectID, RecordID, MemberID, TypeID, Workflow, Migration, Lifecycle, Phase, Action, OwnOpinion string
		ReviewStamp                                                                                                        string `json:",omitempty"`
		Key                                                                                                                recordNodeRevisionKey
		ConfigRevision, RoleGeneration                                                                                     int64
		Fields, Roster                                                                                                     json.RawMessage
	}{
		Domain: "work-item-node-mutation-v1", TenantID: tenantID, ProjectID: projectID, RecordID: recordID, MemberID: memberID,
		TypeID: facts.typeID, Workflow: facts.workflow, Migration: facts.migration, Lifecycle: facts.lifecycle, Phase: facts.phase,
		Action: facts.action, OwnOpinion: facts.ownOpinion, ReviewStamp: facts.reviewStamp, Key: facts.recordNodeRevisionKey,
		ConfigRevision: facts.configRevision, RoleGeneration: facts.roleGeneration, Fields: facts.fields, Roster: facts.roster,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return RecordNodeRevision(hex.EncodeToString(digest[:])), nil
}

// Read admitted coordinates on the caller's existing transaction. A flow GET
// can load all admitted nodes in one query, while each command asks for the
// exact coordinate it is about to consume while holding the project write lock.
func (access recordAccess) loadRecordNodeRevisions(ctx context.Context, record Record, requests []recordNodeRevisionRequest) (map[recordNodeRevisionKey]RecordNodeRevision, error) {
	result := make(map[recordNodeRevisionKey]RecordNodeRevision, len(requests))
	if len(requests) == 0 {
		return result, nil
	}
	subject, err := recordAuthorizationSubject(access.actor)
	if err != nil {
		return nil, err
	}
	if subject.MemberID() == "" {
		return nil, applicationOperationForbidden()
	}
	if access.tx == nil || access.projectID == "" || !ValidWorkItemID(record.ID) {
		return nil, errors.New("invalid node revision scope")
	}
	raw, err := json.Marshal(requests)
	if err != nil {
		return nil, err
	}
	facts, err := queryRows(ctx, access.tx, func(row scanner) (recordNodeRevisionFacts, error) {
		var fact recordNodeRevisionFacts
		err := row.Scan(&fact.NodeID, &fact.Attempt, &fact.Purpose, &fact.RoleID, &fact.typeID, &fact.workflow, &fact.configRevision,
			&fact.migration, &fact.lifecycle, &fact.phase, &fact.action, &fact.ownOpinion, &fact.reviewStamp, &fact.roleGeneration, &fact.fields, &fact.roster)
		return fact, err
	}, `WITH pinned AS MATERIALIZED (
		SELECT r.tenant_id,r.project_id,r.id,r.type_id,r.flow_key,r.flow_config_revision,r.node_lifecycle_stamp,f.snapshot,
			COALESCE((SELECT m.id FROM record_workflow_migrations m
				WHERE (m.tenant_id,m.project_id,m.record_id)=(r.tenant_id,r.project_id,r.id)
				ORDER BY m.record_revision DESC LIMIT 1),'') AS migration
		FROM records r
		JOIN project_record_flows f ON (f.tenant_id,f.project_id,f.config_revision,f.type_id,f.flow_key)
			=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
		WHERE (r.tenant_id,r.project_id,r.id,r.type_id,r.flow_key)=($1,$2,$3,$4,$5)
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(6), authzsql.Ref("$8::boolean"), authzsql.Active)+`
			AND f.snapshot ? 'nodeFlow'
	)
	SELECT request.node_id,request.attempt,request.purpose,request.role_id,pin.type_id,pin.flow_key,pin.flow_config_revision,
		pin.migration,pin.node_lifecycle_stamp::text,COALESCE(attempt.snapshot->>'state','inactive'),
		CASE WHEN request.purpose='action' THEN COALESCE(attempt.action_stamp::text,'') ELSE '' END,
		CASE WHEN request.purpose IN ('action','submit') THEN COALESCE(attempt.opinion_stamps->>$6,'') ELSE '' END,
		COALESCE(review_stamp.stamp::text,''),
		COALESCE(role_clock.generation,0),
		COALESCE((
			SELECT jsonb_agg(jsonb_build_array(chosen.field_id,COALESCE(clock.generation,0)) ORDER BY chosen.field_id COLLATE "C")
			FROM unnest(request.field_ids) chosen(field_id)
			LEFT JOIN record_field_clocks clock ON (clock.tenant_id,clock.project_id,clock.record_id,clock.field_id)
				=(pin.tenant_id,pin.project_id,pin.id,chosen.field_id)
		),'[]'::jsonb),
		COALESCE((
			SELECT jsonb_agg(jsonb_build_array(clock.member_id,clock.stamp) ORDER BY clock.member_id COLLATE "C")
			FROM record_node_roster_stamps clock
			WHERE (clock.tenant_id,clock.project_id,clock.record_id,clock.flow_config_revision,clock.flow_key,clock.node_id)
				=(pin.tenant_id,pin.project_id,pin.id,pin.flow_config_revision,pin.flow_key,request.node_id)
				AND clock.member_id=ANY(request.member_ids)
		),'[]'::jsonb)
	FROM pinned pin
	CROSS JOIN jsonb_to_recordset($7::jsonb) AS request(node_id text,attempt integer,purpose text,role_id text,field_ids text[],member_ids text[])
	LEFT JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
		=(pin.tenant_id,pin.project_id,pin.id,request.node_id)
	LEFT JOIN record_node_review_stamps review_stamp
		ON (review_stamp.tenant_id,review_stamp.project_id,review_stamp.record_id,review_stamp.node_id,review_stamp.attempt,review_stamp.member_id,review_stamp.purpose)
		=(attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.node_id,attempt.attempt,$6,request.purpose)
	LEFT JOIN record_assignment_clocks role_clock ON (role_clock.tenant_id,role_clock.project_id,role_clock.record_id,role_clock.role_id)
		=(pin.tenant_id,pin.project_id,pin.id,request.role_id) AND request.role_id<>''
	WHERE COALESCE(attempt.attempt,0)=request.attempt
		AND EXISTS (SELECT 1 FROM jsonb_array_elements(pin.snapshot->'nodeFlow'->'nodes') definition
			WHERE definition->>'id'=request.node_id)
		AND (request.purpose='assignees' OR (request.purpose IN ('action','submit','review_trim','review_add','review_issue') AND attempt.snapshot->>'state'='active'))`,
		subject.TenantID(), access.projectID, record.ID, record.TypeID, record.WorkflowID, subject.MemberID(), string(raw), access.admin)
	if err != nil {
		return nil, err
	}
	for _, fact := range facts {
		revision, err := fact.revision(subject.TenantID(), access.projectID, record.ID, subject.MemberID())
		if err != nil {
			return nil, err
		}
		result[fact.recordNodeRevisionKey] = revision
	}
	return result, nil
}

func (access recordAccess) requireRecordNodeRevision(ctx context.Context, record Record, request recordNodeRevisionRequest,
	expected RecordNodeRevision,
) error {
	if !expected.Valid() {
		return invalid("invalid_revision", "须提供当前节点修订号")
	}
	revisions, err := access.loadRecordNodeRevisions(ctx, record, []recordNodeRevisionRequest{request})
	if err != nil {
		return err
	}
	if revisions[request.recordNodeRevisionKey] != expected {
		return conflict("stale_revision", "流程节点已更新，请刷新后重试")
	}
	return nil
}

// Keep these coordinates sorted before they are passed to the batched loader.
func normalizeRecordNodeRevisionIDs(ids []string) []string {
	normalized := slices.Clone(ids)
	slices.Sort(normalized)
	return slices.Compact(normalized)
}
