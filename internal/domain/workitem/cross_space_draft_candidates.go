package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/kernel/configmodel"
	"ones.local/backend/internal/platform/errs"
)

// PrepareCrossSpaceDraftCandidateForm binds candidate evaluations to the actor's
// current target project and the admitted draft field and path inputs.
func PrepareCrossSpaceDraftCandidateForm(ctx context.Context, tx *sql.Tx, subject crossspacecontract.Actor, projectID, typeID string, scopes crossspacecontract.CandidateScopeEvaluator) (crossspacecontract.DraftCandidateForm, error) {
	actor, err := crossSpaceWorkItemActor(subject)
	if err != nil {
		return crossspacecontract.DraftCandidateForm{}, err
	}
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return crossspacecontract.DraftCandidateForm{}, err
	}
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, applicationScopeWorkItemsRead, false); err != nil {
			return crossspacecontract.DraftCandidateForm{}, err
		}
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return crossspacecontract.DraftCandidateForm{}, err
	}
	_, workflowJSON, err := access.loadCreatableRecordTypeWithWorkflow(ctx, typeID, false)
	if err != nil {
		return crossspacecontract.DraftCandidateForm{}, err
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return crossspacecontract.DraftCandidateForm{}, err
	}
	kind, err := configuredProjectType(definition, typeID)
	if err != nil {
		return crossspacecontract.DraftCandidateForm{}, err
	}

	return crossspacecontract.DraftCandidateForm{
		Revision: revision, DefaultWorkflowID: kind.DefaultWorkflowID, WorkflowIDs: kind.WorkflowIDs, Fields: kind.CrossSpaceFields,
		PrepareSource: func(ctx context.Context, workflowID, businessLineID, title string, draftValues map[string]json.RawMessage) (crossspacecontract.DraftCandidateSource, error) {
			anchor, err := newCrossSpaceFieldAnchor(ctx, access, typeID, workflowID)
			if err != nil {
				return crossspacecontract.DraftCandidateSource{}, err
			}
			if businessLineID != "" {
				if _, _, err := readActiveBusinessLineRouting(ctx, tx, actor.TenantID(), anchor.SpaceID, businessLineID); err != nil {
					var domain *errs.Error
					if errors.As(err, &domain) && domain.Code == "invalid_business_line" {
						return crossspacecontract.DraftCandidateSource{}, crossSpaceLinkUnavailable()
					}
					return crossspacecontract.DraftCandidateSource{}, err
				}
			}
			anchor.businessLineID, anchor.Title = businessLineID, title
			anchor.draftValues, err = crossSpaceCandidateDraftValues(ctx, access, definition, kind, draftValues)
			if err != nil {
				return crossspacecontract.DraftCandidateSource{}, err
			}
			if workflowID == "" {
				workflow, err := decodeWorkflow(workflowJSON)
				if err != nil {
					return crossspacecontract.DraftCandidateSource{}, err
				}
				anchor.Status = workflow.InitialStatusID
			} else {
				index := slices.IndexFunc(definition.Workflows, func(workflow configmodel.ProjectWorkflow) bool { return workflow.ID == workflowID })
				if index < 0 {
					return crossspacecontract.DraftCandidateSource{}, crossSpaceLinkUnavailable()
				}
				anchor.Status = definition.Workflows[index].InitialStatusID
			}

			return crossspacecontract.DraftCandidateSource{
				SpaceID: anchor.SpaceID, ProjectID: anchor.ProjectID, TypeID: anchor.TypeID, WorkflowID: anchor.flowKey,
				Status: anchor.Status, Title: anchor.Title, BusinessLineID: anchor.businessLineID, DraftValues: anchor.draftValues,
			}, nil
		},
		LoadPathLinks: func(ctx context.Context, source crossspacecontract.DraftCandidateSource, bindings map[string]string, relationID string, links map[string][]crossspacecontract.CrossSpaceFieldValue) ([]byte, error) {
			return crossSpaceDraftPathLinks(ctx, access, crossSpaceDraftCandidateAnchor(source), kind, bindings, relationID, links, scopes)
		},
	}, nil
}

func crossSpaceDraftCandidateAnchor(source crossspacecontract.DraftCandidateSource) crossSpaceLinkRecord {
	return crossSpaceLinkRecord{
		CrossSpaceRecordEndpoint: crossspacecontract.CrossSpaceRecordEndpoint{
			RecordLinkEndpoint: RecordLinkEndpoint{TypeID: source.TypeID, Title: source.Title, Status: source.Status},
			ProjectID:          source.ProjectID, SpaceID: source.SpaceID,
		},
		flowKey: source.WorkflowID, businessLineID: source.BusinessLineID, draftValues: source.DraftValues, draftPathLinks: source.DraftPathLinks,
	}
}

// NormalizeCrossSpaceCandidateDraftValues validates the draft values used by candidate policies.
func NormalizeCrossSpaceCandidateDraftValues(values map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(values) > 200 {
		return nil, false
	}
	normalized := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		var draft any
		if !configIdentifier.MatchString(id) || !validFieldJSON(value) || json.Unmarshal(value, &draft) != nil {
			return nil, false
		}
		switch draft := draft.(type) {
		case nil:
		case string:
			if strings.ContainsRune(draft, 0) {
				return nil, false
			}
		case []any:
			for _, item := range draft {
				name, ok := item.(string)
				if !ok || strings.ContainsRune(name, 0) {
					return nil, false
				}
			}
		default:
			return nil, false
		}
		canonical, err := json.Marshal(draft)
		if err != nil {
			return nil, false
		}
		normalized[id] = canonical
	}
	return normalized, true
}

func crossSpaceCandidateDraftValues(ctx context.Context, access recordAccess, config configmodel.ProjectDefinition, kind configmodel.ProjectWorkItemType,
	submitted map[string]json.RawMessage) ([]byte, error) {
	fields := projectTypeFields(config, kind)
	// Required fields that occur later in the creation form must not block candidate lookup.
	bindings := kind.FieldBindings
	kind.FieldBindings = nil
	preview := make(map[string]json.RawMessage)
	for _, binding := range bindings {
		field := fields[binding.FieldID]
		if binding.HasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
			continue
		}
		binding.Required = false
		kind.FieldBindings = append(kind.FieldBindings, binding)
		if value, ok := submitted[binding.FieldID]; ok {
			allowed, err := access.allowsField(ctx, linkRecord{TypeID: kind.ID},
				recordFieldGrant{roles: binding.WriteRoleIDs, groups: binding.WriteGroupIDs}, false)
			if err != nil {
				return nil, err
			}
			if allowed {
				preview[binding.FieldID] = value
			}
		}
	}
	resolved, err := recordDefaults(preview, config, kind)
	if err != nil {
		return nil, err
	}
	return json.Marshal(resolved)
}

func crossSpaceDraftPathLinks(ctx context.Context, access recordAccess, anchor crossSpaceLinkRecord, kind configmodel.ProjectWorkItemType,
	bindings map[string]string, queriedRelation string, values map[string][]crossspacecontract.CrossSpaceFieldValue, scopes crossspacecontract.CandidateScopeEvaluator) ([]byte, error) {
	if len(values) == 0 {
		return nil, nil
	}
	witnesses := make(map[string][]crossspacecontract.CrossSpaceFieldValue)
	for _, field := range kind.CrossSpaceFields {
		inputs := values[field.ID]
		relationID := bindings[field.ID]
		if len(inputs) == 0 || relationID == "" || relationID == queriedRelation || !field.Applies("create", anchor.flowKey) {
			continue
		}
		relation, err := loadCrossSpaceRelation(ctx, access.tx, access.actor.TenantID(), relationID)
		if err != nil {
			if isCrossSpaceDraftPathDenial(err) {
				continue
			}
			return nil, err
		}
		ownerEndpoint, peerEndpoint, ownerMax, peerMax, outbound := relation.Source, relation.Target, relation.SourceMax, relation.TargetMax, true
		if anchor.matches(relation.Target) {
			ownerEndpoint, peerEndpoint, ownerMax, peerMax, outbound = relation.Target, relation.Source, relation.TargetMax, relation.SourceMax, false
		}
		if relation.State != crossSpaceRelationActive || !anchor.matches(ownerEndpoint) || (ownerMax != nil && len(inputs) > *ownerMax) {
			continue
		}
		for _, input := range inputs {
			err := checkCrossSpaceDraftPathWitness(ctx, access, anchor, peerEndpoint, relationID, peerMax, outbound, input, scopes)
			if isCrossSpaceDraftPathDenial(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			witnesses[relationID] = append(witnesses[relationID], input)
		}
	}
	return json.Marshal(witnesses)
}

func isCrossSpaceDraftPathDenial(err error) bool {
	var domain *errs.Error
	return errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)
}

func checkCrossSpaceDraftPathWitness(ctx context.Context, access recordAccess, anchor crossSpaceLinkRecord, peerEndpoint crossspacecontract.CrossSpaceRelationEndpoint,
	relationID string, peerMax *int, outbound bool, input crossspacecontract.CrossSpaceFieldValue, scopes crossspacecontract.CandidateScopeEvaluator) error {
	actor, tx := access.actor, access.tx
	revision, editor, err := authorizeRecordForm(ctx, tx, actor, input.ProjectID, true)
	if err != nil {
		return err
	}
	if !editor || revision == 0 {
		return crossSpaceLinkUnavailable()
	}
	peer, err := readCrossSpaceLinkAnchorAccess(ctx, tx, actor, input.ProjectID, input.RecordID)
	if err != nil {
		return err
	}
	if peer.typeDisabled || !peer.matches(peerEndpoint) {
		return crossSpaceLinkUnavailable()
	}
	peerAccess, err := loadRecordAccess(ctx, tx, actor, input.ProjectID)
	if err != nil {
		return err
	}
	policy, err := peerAccess.loadRecordActionAccess(ctx, peer.ID)
	if err != nil {
		return err
	}
	if policy.policy.Update != nil {
		record, err := findFullRecord(ctx, tx, actor.TenantID(), peer.ProjectID, peer.ID)
		if err != nil {
			return err
		}
		if err := policy.require(ctx, peerAccess, record, policy.policy.Update, false); err != nil {
			return err
		}
	}
	if peerMax != nil {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM cross_space_record_links
			WHERE tenant_id = $1 AND relation_id = $2 AND (
				($5::boolean AND (target_project_id, target_record_id) = ($3, $4)) OR
				(NOT $5::boolean AND (source_project_id, source_record_id) = ($3, $4)))`,
			actor.TenantID(), relationID, peer.ProjectID, peer.ID, outbound).Scan(&count); err != nil {
			return err
		}
		if count >= *peerMax {
			return crossSpaceLinkUnavailable()
		}
	}
	if scopes == nil {
		return errors.New("cross-space candidate scope evaluator not configured")
	}
	allowed, err := scopes(ctx, tx, actor.TenantID(), relationID, crossSpaceLinkRecordValue(anchor), crossSpaceLinkRecordValue(peer.crossSpaceLinkRecord), true, "", nil)
	if err == nil && !allowed {
		return crossSpaceLinkUnavailable()
	}
	return err
}
