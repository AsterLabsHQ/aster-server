package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type RecordFormCrossSpaceField struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Required          bool     `json:"required"`
	ReadOnly          bool     `json:"readOnly"`
	RelationID        string   `json:"relationId,omitempty"`
	Max               *int     `json:"max,omitempty"`
	WorkflowIDs       []string `json:"workflowIds,omitempty"`
	PathSourceFieldID string   `json:"pathSourceFieldId,omitempty"`
}

type CrossSpaceFieldCandidateQueryInput struct {
	Search         string
	WorkflowID     string
	BusinessLineID string
	SourceTitle    string
	SourceValues   map[string]json.RawMessage
	SourceLinks    map[string][]CrossSpaceFieldValue
	Limit          int
	Cursor         string
}

func (s *Store) CrossSpaceFieldCandidates(ctx context.Context, actor Principal, projectID, typeID, fieldID string,
	input CrossSpaceFieldCandidateQueryInput) (CrossSpaceCandidatePage, error) {
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	input.Search = strings.TrimSpace(input.Search)
	input.SourceTitle = strings.TrimSpace(input.SourceTitle)
	draftValues, validDraft := normalizeCrossSpaceCandidateDraftValues(input.SourceValues)
	if !configIdentifier.MatchString(projectID) || !configIdentifier.MatchString(typeID) || !configIdentifier.MatchString(fieldID) ||
		(input.WorkflowID != "" && !configIdentifier.MatchString(input.WorkflowID)) ||
		(input.BusinessLineID != "" && !configIdentifier.MatchString(input.BusinessLineID)) ||
		!validCrossSpaceCandidateText(input.Search) || !validCrossSpaceCandidateText(input.SourceTitle) ||
		!validDraft {
		return CrossSpaceCandidatePage{}, invalid("invalid_cross_space_link_query", "请选择有效的字段、工作流、业务线和搜索条件")
	}
	draftLinks, err := normalizeCrossSpaceFieldValues(projectID, input.SourceLinks)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if actor.automation != nil {
		return CrossSpaceCandidatePage{}, applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	defer tx.Rollback()
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if actor.IsApplication() {
		if err := appInstallationAccess(ctx, tx, actor, ApplicationScopeWorkItemsRead, false); err != nil {
			return CrossSpaceCandidatePage{}, err
		}
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	_, workflowJSON, err := access.loadCreatableRecordType(ctx, typeID, false)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if _, _, supported := crossSpaceDefinitionEndpoint(release); !supported {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	kind, err := configuredSpaceType(release.Configuration, typeID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	workflowID := input.WorkflowID
	if workflowID == "" {
		workflowID = kind.DefaultWorkflowID
	}
	if workflowID != "" && !slices.Contains(kind.WorkflowIDs, workflowID) {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	if !slices.ContainsFunc(kind.CrossSpaceFields, func(field SpaceCrossSpaceField) bool {
		return field.ID == fieldID && field.applies("create", workflowID)
	}) {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	bindings := crossSpaceFieldRelationIDs(snapshot.Bindings, typeID)
	relationID := bindings[fieldID]
	if relationID == "" {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	anchor, err := newCrossSpaceFieldAnchor(ctx, access, release, typeID, workflowID)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if input.BusinessLineID != "" {
		if _, _, err := readActiveBusinessLineRouting(ctx, tx, actor.TenantID, anchor.SpaceID, input.BusinessLineID); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "invalid_business_line" {
				return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
			}
			return CrossSpaceCandidatePage{}, err
		}
	}
	anchor.businessLineID, anchor.Title = input.BusinessLineID, input.SourceTitle
	anchor.draftValues, err = crossSpaceCandidateDraftValues(ctx, access, release.Configuration, kind, draftValues)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	if workflowID == "" {
		workflow, err := decodeWorkflow(workflowJSON)
		if err != nil {
			return CrossSpaceCandidatePage{}, err
		}
		anchor.Status = workflow.InitialStatusID
	} else {
		index := slices.IndexFunc(release.Configuration.Workflows, func(workflow SpaceWorkflow) bool { return workflow.ID == workflowID })
		if index < 0 {
			return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
		}
		anchor.Status = release.Configuration.Workflows[index].InitialStatusID
	}
	options, err := crossSpaceLinkOptionsForAccess(ctx, tx, actor, anchor, true)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	index := slices.IndexFunc(options, func(relation CrossSpaceRelation) bool { return relation.ID == relationID })
	if index < 0 {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	relation := options[index]
	target := relation.Source
	if anchor.matches(relation.Source) {
		target = relation.Target
	} else if !anchor.matches(relation.Target) {
		return CrossSpaceCandidatePage{}, crossSpaceLinkUnavailable()
	}
	anchor.draftPathLinks, err = crossSpaceDraftPathLinks(ctx, access, anchor, kind, bindings, relationID, draftLinks)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	payload, err := json.Marshal([]string{"cross_space_field_candidates", actor.TenantID, actor.MemberID, actor.AppID, actor.InstallationID,
		projectID, typeID, fieldID, relationID, workflowID, input.Search, anchor.businessLineID, anchor.Title, string(anchor.draftValues), string(anchor.draftPathLinks),
		strconv.FormatInt(revision, 10), strconv.FormatInt(snapshot.Revision, 10), strconv.FormatInt(relation.Revision, 10)})
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	scope := recordQueryChecksum(payload)
	position, err := decodeCrossSpaceCursor(input.Cursor, scope, true)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	page, err := crossSpaceCandidateItems(ctx, tx, actor, anchor, relation.ID, target, input.Search, position, limit, scope, true, "", nil)
	if err != nil {
		return CrossSpaceCandidatePage{}, err
	}
	return page, tx.Commit()
}

func validCrossSpaceCandidateText(value string) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= 200 && !strings.ContainsRune(value, 0)
}

func normalizeCrossSpaceCandidateDraftValues(values map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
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

func crossSpaceCandidateDraftValues(ctx context.Context, access recordAccess, config SpaceConfiguration, kind SpaceType,
	submitted map[string]json.RawMessage) ([]byte, error) {
	fields := spaceTypeFields(config, kind)
	// Required fields that occur later in the creation form must not block candidate lookup.
	bindings := kind.FieldBindings
	kind.FieldBindings = nil
	preview := make(map[string]json.RawMessage)
	for _, binding := range bindings {
		field := fields[binding.FieldID]
		if binding.hasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
			continue
		}
		binding.Required = false
		kind.FieldBindings = append(kind.FieldBindings, binding)
		if value, ok := submitted[binding.FieldID]; ok {
			allowed, err := access.allowsField(ctx, Record{TypeID: kind.ID},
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

func newCrossSpaceFieldAnchor(ctx context.Context, access recordAccess, release *SpaceRelease, typeID, workflowID string) (crossSpaceLinkRecord, error) {
	var anchor crossSpaceLinkRecord
	definitionProjectID, templateID, supported := crossSpaceDefinitionEndpoint(release)
	if !supported {
		return anchor, crossSpaceLinkUnavailable()
	}
	if err := access.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`,
		access.actor.TenantID, access.projectID).Scan(&anchor.SpaceID); err != nil {
		return anchor, err
	}
	anchor.ProjectID, anchor.TypeID, anchor.flowKey = access.projectID, typeID, workflowID
	anchor.definitionProjectID, anchor.templateID = definitionProjectID, templateID
	anchor.native = definitionProjectID == "" && templateID == ""
	return anchor, nil
}

func populateCrossSpaceRecordForm(ctx context.Context, access recordAccess, result *RecordForm, record Record,
	release *SpaceRelease, kind SpaceType, create, canEdit bool) error {
	if _, _, supported := crossSpaceDefinitionEndpoint(release); !supported {
		return nil
	}
	showsField := func(field SpaceCrossSpaceField) bool {
		return (create && slices.Contains(field.Contexts, crossSpaceFieldCreate)) || (!create && field.applies(crossSpaceFieldDetail, record.WorkflowID))
	}
	if !slices.ContainsFunc(kind.CrossSpaceFields, showsField) {
		return nil
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID, access.projectID)
	if err != nil {
		return err
	}
	result.CrossSpaceFieldBindingsRevision = &snapshot.Revision
	bindings := crossSpaceFieldRelationIDs(snapshot.Bindings, kind.ID)
	canReadPeer := record.ArchivedAt == nil
	if canReadPeer && access.actor.IsApplication() {
		if err := appInstallationAccess(ctx, access.tx, access.actor, ApplicationScopeWorkItemsRead, false); err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "insufficient_scope" {
				return err
			}
			canReadPeer = false
		}
	}
	var anchor crossSpaceLinkRecord
	if canReadPeer {
		if create {
			anchor, err = newCrossSpaceFieldAnchor(ctx, access, release, kind.ID, kind.DefaultWorkflowID)
		} else {
			anchor, err = loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
		}
		if err != nil {
			return err
		}
	}
	readOptions := make(map[string]map[string]CrossSpaceRelation)
	writeOptions := make(map[string]map[string]CrossSpaceRelation)
	for _, field := range kind.CrossSpaceFields {
		if !showsField(field) {
			continue
		}
		projected := RecordFormCrossSpaceField{ID: field.ID, Name: field.Name, Required: create && field.RequiredOnCreate,
			ReadOnly: true, WorkflowIDs: field.WorkflowIDs}
		if relationID := bindings[field.ID]; canReadPeer && relationID != "" {
			if create {
				anchor.flowKey = kind.DefaultWorkflowID
				if len(field.WorkflowIDs) > 0 {
					anchor.flowKey = field.WorkflowIDs[0]
				}
			}
			if readOptions[anchor.flowKey] == nil {
				options, err := crossSpaceLinkOptionsForAccess(ctx, access.tx, access.actor, anchor, create)
				if err != nil {
					return err
				}
				readOptions[anchor.flowKey] = indexBy(options, func(relation CrossSpaceRelation) string { return relation.ID })
			}
			if relation := readOptions[anchor.flowKey][relationID]; relation.ID != "" {
				projected.RelationID = relation.ID
				if create {
					projected.PathSourceFieldID = crossSpacePathSourceField(kind, snapshot.Bindings, bindings, field.ID)
				}
				projected.Max = relation.TargetMax
				if anchor.matches(relation.Source) {
					projected.Max = relation.SourceMax
				}
				if create && canEdit {
					projected.ReadOnly = false
				} else if canEdit {
					if writeOptions[anchor.flowKey] == nil {
						options, err := crossSpaceLinkOptionsForAccess(ctx, access.tx, access.actor, anchor, true)
						if err != nil {
							return err
						}
						writeOptions[anchor.flowKey] = indexBy(options, func(relation CrossSpaceRelation) string { return relation.ID })
					}
					projected.ReadOnly = writeOptions[anchor.flowKey][relationID].ID == ""
				}
			}
		}
		result.CrossSpaceFields = append(result.CrossSpaceFields, projected)
	}
	return nil
}

func crossSpacePathSourceField(kind SpaceType, projectBindings []ProjectCrossSpaceFieldBinding, relationIDs map[string]string, fieldID string) string {
	for _, binding := range projectBindings {
		if binding.TypeID != kind.ID || binding.FieldID != fieldID || binding.CandidateScope == nil || binding.CandidateScope.SharedPath == nil {
			continue
		}
		for _, field := range kind.CrossSpaceFields {
			if field.ID != fieldID && slices.Contains(field.Contexts, crossSpaceFieldCreate) &&
				relationIDs[field.ID] == binding.CandidateScope.SharedPath.SourceRelationID {
				return field.ID
			}
		}
	}
	return ""
}
