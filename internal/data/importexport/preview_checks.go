package importexport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
)

type importCachedRecord struct {
	visible bool
	record  Record
}

type importPeerProjectAccess struct {
	allowed bool
	access  recordAccess
}

type recordImportPreviewChecker struct {
	service                 *Service
	tx                      *sql.Tx
	access                  recordAccess
	actor                   importexportbiz.Actor
	projectID               string
	localRecords            map[string]importCachedRecord
	codeRecordIDs           map[string]string
	parentDepths            map[string]int
	relationCounts          map[string]int
	peerProjects            map[string]importPeerProjectAccess
	crossSpaceRelations     map[string]CrossSpaceRelation
	crossSpacePeerRecords   map[string]bool
	crossSpacePeerEndpoints map[string]crossSpaceLinkRecord
}

func (s *Service) newRecordImportPreviewChecker(tx *sql.Tx, actor importexportbiz.Actor, projectID string, access recordAccess) *recordImportPreviewChecker {
	return &recordImportPreviewChecker{
		service:                 s,
		tx:                      tx,
		access:                  access,
		actor:                   actor,
		projectID:               projectID,
		localRecords:            make(map[string]importCachedRecord),
		codeRecordIDs:           make(map[string]string),
		parentDepths:            make(map[string]int),
		relationCounts:          make(map[string]int),
		peerProjects:            make(map[string]importPeerProjectAccess),
		crossSpaceRelations:     make(map[string]CrossSpaceRelation),
		crossSpacePeerRecords:   make(map[string]bool),
		crossSpacePeerEndpoints: make(map[string]crossSpaceLinkRecord),
	}
}

func (c *recordImportPreviewChecker) resolveVisibleRecordByCode(ctx context.Context, code string) (string, bool, error) {
	if cached, ok := c.codeRecordIDs[code]; ok {
		return cached, cached != "", nil
	}
	if len(c.codeRecordIDs) >= recordImportCacheCap {
		clear(c.codeRecordIDs)
	}
	id, err := c.access.ResolveRecordByCode(ctx, code)
	if err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Status == 404 {
			c.codeRecordIDs[code] = ""
			return "", false, nil
		}
		return "", false, err
	}
	c.codeRecordIDs[code] = id
	return id, true, nil
}

func (c *recordImportPreviewChecker) loadVisibleLocalRecord(ctx context.Context, recordID string) (Record, bool, error) {
	if cached, ok := c.localRecords[recordID]; ok {
		return cached.record, cached.visible, nil
	}
	if len(c.localRecords) >= recordImportCacheCap {
		clear(c.localRecords)
	}
	rec, err := c.access.VisibleRecord(ctx, recordID)
	if err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Status == 404 {
			c.localRecords[recordID] = importCachedRecord{visible: false}
			return Record{}, false, nil
		}
		return Record{}, false, err
	}
	c.localRecords[recordID] = importCachedRecord{visible: true, record: rec}
	return rec, true, nil
}

func (c *recordImportPreviewChecker) hierarchyAncestorDepth(ctx context.Context, recordID string) (int, error) {
	if depth, ok := c.parentDepths[recordID]; ok {
		return depth, nil
	}
	const query = `WITH RECURSIVE ancestors(id, depth) AS (
		SELECT $3::uuid, 0
		UNION ALL
		SELECT link.source_id, ancestors.depth + 1
		FROM ancestors
		JOIN record_links link ON (link.tenant_id, link.project_id, link.target_id) = ($1, $2, ancestors.id)
		WHERE link.hierarchy AND ancestors.depth < $4
	)
	SELECT COALESCE(max(depth), 0) FROM ancestors`
	var depth int
	if err := c.tx.QueryRowContext(ctx, query, c.actor.TenantID(), c.projectID, recordID, maxRecordHierarchyDepth+1).Scan(&depth); err != nil {
		return 0, err
	}
	c.parentDepths[recordID] = depth
	return depth, nil
}

func (c *recordImportPreviewChecker) existingRelationCount(ctx context.Context, relationID, side, recordID string) (int, error) {
	key := relationID + ":" + side + ":" + recordID
	if count, ok := c.relationCounts[key]; ok {
		return count, nil
	}
	var count int
	var err error
	if side == "source" {
		err = c.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND source_id = $4::uuid`,
			c.actor.TenantID(), c.projectID, relationID, recordID).Scan(&count)
	} else {
		err = c.tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND target_id = $4::uuid`,
			c.actor.TenantID(), c.projectID, relationID, recordID).Scan(&count)
	}
	if err != nil {
		return 0, err
	}
	c.relationCounts[key] = count
	return count, nil
}

func (c *recordImportPreviewChecker) validateCrossSpaceTarget(ctx context.Context, link parsedImportCrossSpaceLink) error {
	peerAuth, ok := c.peerProjects[link.PeerProjectID]
	if !ok {
		revision, err := c.service.collaborators.AuthorizeRecordForm(ctx, c.tx, c.actor, link.PeerProjectID)
		var domain *Error
		if (errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)) || (err == nil && revision == 0) {
			c.peerProjects[link.PeerProjectID] = importPeerProjectAccess{allowed: false}
			return invisibleRecord()
		}
		if err != nil {
			return err
		}
		peerAccess, err := c.service.collaborators.LoadAccess(ctx, c.tx, c.actor, link.PeerProjectID)
		if err != nil {
			var dom *Error
			if errors.As(err, &dom) && (dom.Status == 403 || dom.Status == 404) {
				c.peerProjects[link.PeerProjectID] = importPeerProjectAccess{allowed: false}
				return invisibleRecord()
			}
			return err
		}
		peerAuth = importPeerProjectAccess{allowed: true, access: peerAccess}
		c.peerProjects[link.PeerProjectID] = peerAuth
	}
	if !peerAuth.allowed {
		return invisibleRecord()
	}

	peerKey := link.PeerProjectID + ":" + link.TargetRecordID
	visible, checked := c.crossSpacePeerRecords[peerKey]
	if !checked {
		if len(c.crossSpacePeerRecords) >= recordImportCacheCap {
			clear(c.crossSpacePeerRecords)
			clear(c.crossSpacePeerEndpoints)
		}
		endpoint, err := peerAuth.access.CrossSpaceEndpoint(ctx, link.TargetRecordID)
		if err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Status == 404 {
				c.crossSpacePeerRecords[peerKey] = false
				return invisibleRecord()
			}
			return err
		}
		c.crossSpacePeerRecords[peerKey] = true
		c.crossSpacePeerEndpoints[peerKey] = endpoint
		visible = true
	}
	if !visible {
		return invisibleRecord()
	}

	rel, relCached := c.crossSpaceRelations[link.RelationID]
	if !relCached {
		loaded, err := c.service.collaborators.LoadCrossSpaceRelation(ctx, c.tx, c.actor.TenantID(), link.RelationID)
		if err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Status == 404 {
				return invisibleRecord()
			}
			return err
		}
		rel = loaded
		c.crossSpaceRelations[link.RelationID] = rel
	}
	if !rel.Active {
		return invisibleRecord()
	}
	peerEndpoint := c.crossSpacePeerEndpoints[peerKey]
	if peerEndpoint.Disabled {
		return invisibleRecord()
	}
	if !matchesCrossSpaceEndpoint(peerEndpoint, rel.Source) && !matchesCrossSpaceEndpoint(peerEndpoint, rel.Target) {
		return invalid("invalid_cross_space_link_endpoint", "工作项类型、定义来源或流程不符合跨空间关系")
	}
	return nil
}

func applyImportFieldDefaults(values map[string]json.RawMessage, kind ProjectWorkItemType) map[string]json.RawMessage {
	merged := make(map[string]json.RawMessage, len(values)+len(kind.FieldBindings))
	for k, v := range values {
		merged[k] = v
	}
	for _, binding := range kind.FieldBindings {
		if _, provided := values[binding.FieldID]; !provided && binding.DefaultValue != nil {
			merged[binding.FieldID] = binding.DefaultValue
		}
	}
	return merged
}

func checkImportRequiredFields(ctx context.Context, access recordAccess, revision int64, schema recordImportSchemaContext, merged map[string]json.RawMessage, parsed *parsedImportRow) error {
	reportedHidden := false
	reportedField := make(map[string]bool)
	reportMissing := func(fieldID string) {
		if reportedField[fieldID] || parsed.erroredColumns[fieldID] {
			return
		}
		reportedField[fieldID] = true
		target, ok := schema.byID[fieldID]
		if !ok {
			if !reportedHidden {
				reportedHidden = true
				parsed.addError("", "required_field", "请填写所有必填字段")
			}
			return
		}
		parsed.addError(fieldID, "required_field", "必填字段「"+target.Name+"」不能为空")
	}
	for _, binding := range schema.kind.FieldBindings {
		if binding.Required && merged[binding.FieldID] == nil {
			reportMissing(binding.FieldID)
		}
	}
	missingFields, err := access.MissingRequiredFormFields(ctx, revision, schema.typeID, merged)
	if err != nil {
		return err
	}
	for _, fieldID := range missingFields {
		reportMissing(fieldID)
	}
	return nil
}

func checkRelationTargetFilterMatch(values map[string]json.RawMessage, rel Relation) bool {
	if rel.TargetFieldID == "" {
		return true
	}
	raw := values[rel.TargetFieldID]
	if len(raw) == 0 {
		return false
	}
	var opt string
	return json.Unmarshal(raw, &opt) == nil && opt == rel.TargetOptionID
}

func mapPrepareErrorColumn(err error) string {
	var domain *Error
	if !errors.As(err, &domain) {
		return ""
	}
	if details, ok := domain.Details.(map[string]any); ok {
		if fieldIDs, ok := details["fieldIds"].([]string); ok && len(fieldIDs) > 0 {
			return fieldIDs[0]
		}
	}
	switch domain.Code {
	case "invalid_title":
		return importexportbiz.ImportColTitle
	case "invalid_owner", "task_fields_only":
		return importexportbiz.ImportColParent
	case "invalid_assignee", "too_many_assignees":
		return importexportbiz.ImportColAssignees
	case "invalid_schedule", "invalid_schedule_date", "invalid_schedule_range", "invalid_estimate_minutes":
		return importexportbiz.ImportColSchedule
	default:
		return ""
	}
}

func mapUpdateErrorColumn(err error, idCol string) string {
	var domain *Error
	if !errors.As(err, &domain) {
		return ""
	}
	switch domain.Code {
	case "record_not_found", "record_type_mismatch", "record_terminated", "record_frozen", "record_action_forbidden":
		return idCol
	default:
		return mapPrepareErrorColumn(err)
	}
}

func computeRecordImportPreviewHash(tenantID, projectID, importID string, actor importexportbiz.Actor, mode, typeID string,
	configRevision, mappingRevision int64, columns []importexportbiz.RecordImportColumn, totalRows, creatableRows, updatableRows, unchangedRows, errorRows int,
) (string, error) {
	// Omit update-only fields in create mode so create preview hashes remain identical.
	hashMode := ""
	if mode == importexportbiz.RecordImportModeUpdate {
		hashMode = mode
	}
	payload, err := json.Marshal(struct {
		TenantID        string                               `json:"tenantId"`
		ProjectID       string                               `json:"projectId"`
		ImportID        string                               `json:"importId"`
		MemberID        string                               `json:"memberId,omitempty"`
		InstallationID  string                               `json:"installationId,omitempty"`
		Mode            string                               `json:"mode,omitempty"`
		TypeID          string                               `json:"typeId"`
		ConfigRevision  int64                                `json:"configRevision"`
		MappingRevision int64                                `json:"mappingRevision"`
		Columns         []importexportbiz.RecordImportColumn `json:"columns"`
		TotalRows       int                                  `json:"totalRows"`
		CreatableRows   int                                  `json:"creatableRows"`
		UpdatableRows   int                                  `json:"updatableRows,omitempty"`
		UnchangedRows   int                                  `json:"unchangedRows,omitempty"`
		ErrorRows       int                                  `json:"errorRows"`
	}{
		TenantID:        tenantID,
		ProjectID:       projectID,
		ImportID:        importID,
		MemberID:        actor.MemberID(),
		InstallationID:  actor.InstallationID(),
		Mode:            hashMode,
		TypeID:          typeID,
		ConfigRevision:  configRevision,
		MappingRevision: mappingRevision,
		Columns:         columns,
		TotalRows:       totalRows,
		CreatableRows:   creatableRows,
		UpdatableRows:   updatableRows,
		UnchangedRows:   unchangedRows,
		ErrorRows:       errorRows,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func matchesCrossSpaceEndpoint(record crossSpaceLinkRecord, endpoint importexportmodel.CrossSpaceRelationEndpoint) bool {
	return record.SpaceID == endpoint.SpaceID && record.ProjectID == endpoint.ProjectID && record.TypeID == endpoint.TypeID &&
		(len(endpoint.WorkflowIDs) == 0 || slices.Contains(endpoint.WorkflowIDs, record.FlowKey))
}
