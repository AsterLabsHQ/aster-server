package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"ones.local/backend/internal/authzsql"
)

func (s *Store) CreateLink(ctx context.Context, principal Principal, projectID string, input CreateLinkInput) (Link, error) {
	if input.RelationID == "" || input.SourceID == "" || input.TargetID == "" || input.SourceID == input.TargetID {
		return Link{}, invalid("invalid_link", "请选择关系及两条不同的工作项")
	}
	err := s.writeProject(ctx, principal, projectID, ApplicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, principal, projectID)
		if err != nil {
			return err
		}
		return createPlanDeliverableLinkInTransaction(ctx, access, input, revision)
	})
	return input, err
}

func createLinkInTransaction(ctx context.Context, access recordAccess, input CreateLinkInput) error {
	return createPlanDeliverableLinkInTransaction(ctx, access, input, 0)
}

func createPlanDeliverableLinkInTransaction(ctx context.Context, access recordAccess, input CreateLinkInput, revision int64) error {
	definition, err := validateLink(ctx, access, input, true)
	if err != nil {
		return err
	}
	if revision != 0 {
		if err := requireDeliverableLinkPublication(ctx, access, revision, input); err != nil {
			return err
		}
	}
	return insertRecordLinkWithEvent(ctx, access, input, definition)
}

func insertRecordLinkWithEvent(ctx context.Context, access recordAccess, input Link, definition Relation) error {
	created, err := insertRecordLink(ctx, access, input, definition, recordLinkCapacity{exactReplay: true})
	if err != nil || !created {
		return err
	}
	return appendLinkEvent(ctx, access.tx, access.actor, access.projectID, "work_item.linked", input)
}

type recordLinkCapacity struct {
	sourceKnown    bool
	targetKnown    bool
	hierarchyKnown bool
	exactReplay    bool
}

func (capacity recordLinkCapacity) covers(definition Relation) bool {
	if definition.Hierarchy {
		return capacity.hierarchyKnown
	}
	return (definition.SourceMax == nil || capacity.sourceKnown) && (definition.TargetMax == nil || capacity.targetKnown)
}

func recordLinkCapacityForbidden() error {
	return &Error{Status: 403, Code: "record_link_capacity_forbidden", Message: "现有端点的有上限关联需要项目管理员权限"}
}

func requireLinkReplayRead(ctx context.Context, access recordAccess) error {
	if access.actor.IsApplication() {
		return appInstallationAccess(ctx, access.tx, access.actor, ApplicationScopeWorkItemsRead, false)
	}
	return nil
}

// The caller has already authorized both ends and the relation selector. An
// exact repeat only checks this edge and cannot observe other occupants.
func replayBoundedRecordLink(ctx context.Context, access recordAccess, input Link) error {
	if err := requireLinkReplayRead(ctx, access); err != nil {
		return err
	}
	var linked bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_links
		WHERE (tenant_id,project_id,relation_id,source_id,target_id)=($1,$2,$3,$4,$5))`,
		access.actor.TenantID, access.projectID, input.RelationID, input.SourceID, input.TargetID).Scan(&linked)
	if err != nil || linked {
		return err
	}
	return recordLinkCapacityForbidden()
}

func insertRecordLink(ctx context.Context, access recordAccess, input Link, definition Relation, capacity recordLinkCapacity) (bool, error) {
	if !access.admin && !capacity.covers(definition) {
		if definition.Hierarchy {
			if capacity.exactReplay {
				return false, replayVisibleHierarchyLink(ctx, access, input)
			}
			return false, recordHierarchyWriteForbidden()
		}
		if capacity.exactReplay {
			return false, replayBoundedRecordLink(ctx, access, input)
		}
		return false, recordLinkCapacityForbidden()
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	var alreadyLinked bool
	var sourceCount, targetCount int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND source_id = $4 AND target_id = $5
		), CASE WHEN $6::boolean THEN (
			SELECT COUNT(*) FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND source_id = $4
		) ELSE 0 END, CASE WHEN $7::boolean THEN (
			SELECT COUNT(*) FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND target_id = $5
		) ELSE 0 END`, tenantID, projectID, input.RelationID, input.SourceID, input.TargetID, definition.SourceMax != nil, definition.TargetMax != nil).
		Scan(&alreadyLinked, &sourceCount, &targetCount); err != nil {
		return false, err
	}
	if alreadyLinked {
		return false, nil
	}
	if definition.Hierarchy {
		if err := checkRecordHierarchyInsert(ctx, access, input); err != nil {
			return false, err
		}
	}
	if (definition.SourceMax != nil && sourceCount >= *definition.SourceMax) ||
		(definition.TargetMax != nil && targetCount >= *definition.TargetMax) {
		return false, conflict("relation_limit", "此关系的关联数量已达到上限")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO record_links
		(tenant_id, project_id, relation_id, source_type_id, target_type_id, source_id, target_id, hierarchy)
		VALUES ($1, $2, $3, $4, $5, $6::uuid, $7::uuid, $8)`,
		tenantID, projectID, input.RelationID,
		definition.SourceTypeID, definition.TargetTypeID, input.SourceID, input.TargetID, definition.Hierarchy)
	if isRecordHierarchyParentConflict(err) {
		err = recordHierarchyParentConflict()
	}
	return err == nil, err
}

func (s *Store) DeleteLink(ctx context.Context, principal Principal, projectID string, link Link) error {
	if !ValidWorkItemID(link.SourceID) || !ValidWorkItemID(link.TargetID) {
		return invalid("invalid_link", "请选择关系及两条不同的工作项")
	}
	return s.writeProject(ctx, principal, projectID, ApplicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, principal, projectID)
		if err != nil {
			return err
		}
		return deleteLinkInTransaction(ctx, access, link, revision)
	})
}

func deleteLinkInTransaction(ctx context.Context, access recordAccess, link Link, revision int64) error {
	if !access.admin {
		// Authorize both endpoints and the selector before looking for this edge.
		if _, err := validateLink(ctx, access, link, false); err != nil {
			return err
		}
	}
	return deleteAuthorizedLinkInTransaction(ctx, access, link, revision)
}

func deleteAuthorizedLinkInTransaction(ctx context.Context, access recordAccess, link Link, revision int64) error {
	tx, principal, projectID := access.tx, access.actor, access.projectID
	var archived, deleted bool
	err := tx.QueryRowContext(ctx, `SELECT source.archived_at IS NOT NULL OR target.archived_at IS NOT NULL,
			source.deleted_at IS NOT NULL OR target.deleted_at IS NOT NULL
			FROM record_links link
			JOIN records source ON (source.tenant_id, source.project_id, source.id) = (link.tenant_id, link.project_id, link.source_id)
			JOIN records target ON (target.tenant_id, target.project_id, target.id) = (link.tenant_id, link.project_id, link.target_id)
			WHERE link.tenant_id = $1 AND link.project_id = $2 AND link.relation_id = $3 AND link.source_id = $4 AND link.target_id = $5`,
		principal.TenantID, projectID, link.RelationID, link.SourceID, link.TargetID).Scan(&archived, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if deleted {
		return invisibleRecord()
	}
	if archived {
		return conflict("record_link_archived", "关联包含已归档工作项，请先恢复再取消关联")
	}
	if err := requireDeliverableLinkPublication(ctx, access, revision, link); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM record_links
			WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND source_id = $4 AND target_id = $5`,
		principal.TenantID, projectID, link.RelationID, link.SourceID, link.TargetID); err != nil {
		return err
	}
	return appendLinkEvent(ctx, tx, principal, projectID, "work_item.unlinked", link)
}

func validateLink(ctx context.Context, access recordAccess, link Link, creating bool) (Relation, error) {
	if err := requireLinkEndpoints(ctx, access, link); err != nil {
		return Relation{}, err
	}
	return validateLinkDefinition(ctx, access, link, creating)
}

func validateLinkDefinition(ctx context.Context, access recordAccess, link Link, creating bool) (Relation, error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	definition, err := scanRelation(tx.QueryRowContext(ctx, `SELECT `+relationColumns+
		` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		tenantID, projectID, link.RelationID))
	if errors.Is(err, sql.ErrNoRows) {
		return Relation{}, invalid("unknown_relation", "请选择项目中可用的关系")
	}
	if err != nil {
		return Relation{}, err
	}
	findEndpoint := findRecord
	if !creating {
		// Members can read archived endpoints. The delete command checks
		// whether an existing edge must be restored after authorizing it.
		findEndpoint = findRecordIncludingArchived
	}
	source, err := findEndpoint(ctx, tx, tenantID, projectID, link.SourceID)
	if err != nil {
		return Relation{}, err
	}
	target, err := findEndpoint(ctx, tx, tenantID, projectID, link.TargetID)
	if err != nil {
		return Relation{}, err
	}
	if source.TypeID != definition.SourceTypeID || target.TypeID != definition.TargetTypeID {
		return Relation{}, invalid("invalid_link_type", "工作项类型与关系定义不匹配")
	}
	if definition.TargetFieldID != "" {
		fields, err := access.fieldPolicies(ctx, target.TypeID)
		if err != nil {
			return Relation{}, err
		}
		field, exists := fields[definition.TargetFieldID]
		allowed, err := access.allowsField(ctx, target, field.read, access.writing)
		if err != nil {
			return Relation{}, err
		}
		if !access.admin && (!exists || !allowed) {
			return Relation{}, &Error{Code: "record_field_read_forbidden", Message: "无权读取此关联的目标筛选字段", Status: 403}
		}
		if creating {
			var option string
			if err := json.Unmarshal(target.Values[definition.TargetFieldID], &option); err != nil || option != definition.TargetOptionID {
				return Relation{}, invalid("invalid_link_category", "目标工作项的分类与关系定义不匹配")
			}
		}
	}
	return definition, nil
}

func requireLinkEndpoints(ctx context.Context, access recordAccess, link Link) error {
	if !ValidWorkItemID(link.SourceID) || !ValidWorkItemID(link.TargetID) {
		return invalid("invalid_link", "请选择关系及两条不同的工作项")
	}
	if access.actor.IsApplication() {
		var bothActiveAndVisible bool
		err := access.tx.QueryRowContext(ctx, `SELECT count(*) = 2 FROM records r
			WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id IN ($3, $4) AND r.archived_at IS NULL
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("false"), authzsql.NotDeleted), access.actor.TenantID, access.projectID, link.SourceID, link.TargetID).Scan(&bothActiveAndVisible)
		if err == nil && !bothActiveAndVisible {
			return missing("record_not_found", "工作项不存在或无法访问")
		}
		return err
	}
	if err := access.requireVisible(ctx, link.SourceID); err != nil {
		return err
	}
	return access.requireVisible(ctx, link.TargetID)
}

func appendLinkEvent(ctx context.Context, tx *sql.Tx, principal Principal, projectID, name string, link Link) error {
	resource := eventResource{Type: "record_link", ID: recordLinkResourceID(principal.TenantID, projectID, link)}
	return appendEvent(ctx, tx, principal, projectID, name, resource, link)
}

func recordLinkResourceID(tenantID, projectID string, link Link) string {
	identity, _ := json.Marshal([5]string{tenantID, projectID, link.RelationID, link.SourceID, link.TargetID})
	return uuid.NewSHA1(uuid.NameSpaceOID, identity).String()
}
