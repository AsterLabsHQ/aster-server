package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const maxRecordHierarchyDepth = 10

type linkWriter struct{}

func (linkWriter) InsertLink(ctx context.Context, tx *sql.Tx, input workitemmodel.InsertLinkInput) (bool, error) {
	access := newRecordAccess(tx, input.Actor, input.ProjectID)
	access.admin = input.Admin
	access.writing = true
	definition := configmodel.Relation{
		ID:           input.Link.RelationID,
		SourceTypeID: input.SourceTypeID,
		TargetTypeID: input.TargetTypeID,
		SourceMax:    input.SourceMax,
		TargetMax:    input.TargetMax,
		Hierarchy:    input.Hierarchy,
	}
	return insertRecordLink(ctx, access, input.Link, definition, input.Capacity, input.RequireReplayRead)
}

func (linkWriter) DeleteLink(ctx context.Context, tx *sql.Tx, tenantID, projectID string, link workitembiz.Link) error {
	res, err := tx.ExecContext(ctx, `DELETE FROM record_links
		WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND source_id = $4 AND target_id = $5`,
		tenantID, projectID, link.RelationID, link.SourceID, link.TargetID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return syncSprintScopeOnLinkChangeTx(ctx, tx, tenantID, projectID, link, false)
	}
	return nil
}

func (s *Service) CreateLink(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.CreateLinkInput) (workitembiz.Link, error) {
	if input.RelationID == "" || input.SourceID == "" || input.TargetID == "" || input.SourceID == input.TargetID {
		return workitembiz.Link{}, invalid("invalid_link", "请选择关系及两条不同的工作项")
	}
	err := s.writeProject(ctx, actor, projectID, applicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := requireLinkEndpoints(ctx, access, input); err != nil {
			return err
		}
		checked, err := validateLinkDefinition(ctx, access, input, true)
		if err != nil {
			return err
		}
		if revision != 0 {
			if err := s.requireDeliverableLinkPublication(ctx, access, revision, input); err != nil {
				return err
			}
		}
		return s.insertRecordLinkWithEvent(ctx, access, checked)
	})
	return input, err
}

func (s *Service) DeleteLink(ctx context.Context, actor workitembiz.Actor, projectID string, link workitembiz.Link) error {
	if !workitembiz.ValidWorkItemID(link.SourceID) || !workitembiz.ValidWorkItemID(link.TargetID) {
		return invalid("invalid_link", "请选择关系及两条不同的工作项")
	}
	return s.writeProject(ctx, actor, projectID, applicationScopeWorkItemsWrite, func(tx *sql.Tx, revision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if !access.admin {
			// Authorize both endpoints and the selector before looking for this edge.
			if _, err := validateLink(ctx, access, link, false); err != nil {
				return err
			}
		}
		return s.deleteAuthorizedLinkInTransaction(ctx, access, link, revision)
	})
}

// Read the endpoints and selector together with the lifecycle guards before
// removing the edge. The delete does not change the records themselves.
func linkForRemoval(ctx context.Context, access recordAccess, link workitembiz.Link, replacing bool) (workitemmodel.LinkEvent, error) {
	edge := workitemmodel.LinkEvent{Link: link}
	a, b, d := &edge.Source, &edge.Target, &edge.Definition
	a.ProjectID, b.ProjectID = access.projectID, access.projectID
	a.ID, b.ID, d.ID = link.SourceID, link.TargetID, link.RelationID
	var sourceValues, targetValues []byte
	var sourceTerminated, targetTerminated, sourceFrozen, targetFrozen bool
	err := access.tx.QueryRowContext(ctx, `SELECT source.archived_at IS NOT NULL, target.archived_at IS NOT NULL,
        source.deleted_at, target.deleted_at, source.terminated_at IS NOT NULL, target.terminated_at IS NOT NULL,
        source.frozen_at IS NOT NULL, target.frozen_at IS NOT NULL,
        source.type_id,target.type_id,source.attributes,target.attributes,
        rel.source_type_id,rel.target_type_id,COALESCE(rel.target_field_id,'')
        FROM record_links link
        JOIN records source ON (source.tenant_id,source.project_id,source.id)=(link.tenant_id,link.project_id,link.source_id)
        JOIN records target ON (target.tenant_id,target.project_id,target.id)=(link.tenant_id,link.project_id,link.target_id)
        JOIN relation_defs rel ON (rel.tenant_id,rel.project_id,rel.id)=(link.tenant_id,link.project_id,link.relation_id)
        WHERE (link.tenant_id,link.project_id,link.relation_id,link.source_id,link.target_id)=($1,$2,$3,$4,$5)`,
		access.actor.TenantID(), access.projectID, link.RelationID, link.SourceID, link.TargetID).
		Scan(&a.Archived, &b.Archived, &a.DeletedAt, &b.DeletedAt, &sourceTerminated, &targetTerminated, &sourceFrozen, &targetFrozen, &a.TypeID, &b.TypeID, &sourceValues, &targetValues,
			&d.SourceTypeID, &d.TargetTypeID, &d.TargetFieldID)
	if err != nil {
		return edge, err
	}
	// Replacement authorizes the previous edge before taking this step.
	if !replacing && ((a.DeletedAt != nil && b.DeletedAt != nil) || (!access.admin && (a.DeletedAt != nil || b.DeletedAt != nil))) {
		return edge, invisibleRecord()
	}
	if (a.Archived && a.DeletedAt == nil) || (b.Archived && b.DeletedAt == nil) {
		return edge, conflict("record_link_archived", "关联包含已归档工作项，请先恢复再取消关联")
	}
	if err := workitemmodel.RequireRecordMutable((sourceTerminated && a.DeletedAt == nil) || (targetTerminated && b.DeletedAt == nil),
		(sourceFrozen && a.DeletedAt == nil) || (targetFrozen && b.DeletedAt == nil)); err != nil {
		return edge, err
	}
	if err := json.Unmarshal(sourceValues, &a.Values); err != nil {
		return edge, err
	}
	if err := json.Unmarshal(targetValues, &b.Values); err != nil {
		return edge, err
	}
	return edge, nil
}

func (s *Service) deleteAuthorizedLinkInTransaction(ctx context.Context, access recordAccess, link workitembiz.Link, revision int64) error {
	tx, actor, projectID := access.tx, access.actor, access.projectID
	checked, err := linkForRemoval(ctx, access, link, false)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.requireDeliverableLinkPublication(ctx, access, revision, link); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM record_links
			WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND source_id = $4 AND target_id = $5`,
		actor.TenantID(), projectID, link.RelationID, link.SourceID, link.TargetID); err != nil {
		return err
	}
	if err := syncSprintScopeOnLinkChangeTx(ctx, tx, actor.TenantID(), projectID, link, false); err != nil {
		return err
	}
	return s.appendLinkEvent(ctx, tx, actor, projectID, "work_item.unlinked", checked)
}

func (s *Service) insertRecordLinkWithEvent(ctx context.Context, access recordAccess, input workitemmodel.LinkEvent) error {
	created, err := insertRecordLink(ctx, access, input.Link, input.Definition, workitemmodel.LinkCapacity{ExactReplay: true}, nil)
	if err != nil || !created {
		return err
	}
	return s.appendLinkEvent(ctx, access.tx, access.actor, access.projectID, "work_item.linked", input)
}

func linkCapacityCovers(capacity workitemmodel.LinkCapacity, definition configmodel.Relation) bool {
	if definition.Hierarchy {
		return capacity.HierarchyKnown
	}
	return (definition.SourceMax == nil || capacity.SourceKnown) && (definition.TargetMax == nil || capacity.TargetKnown)
}

func recordLinkCapacityForbidden() error {
	return forbidden("record_link_capacity_forbidden", "现有端点的有上限关联需要项目管理员权限")
}

func recordHierarchyParentConflict() error {
	return conflict("record_hierarchy_parent_exists", "此工作项已有父项，请先解除现有关系或换父")
}

func isRecordHierarchyParentConflict(err error) bool {
	var violation *pgconn.PgError
	return errors.As(err, &violation) && violation.Code == "23505" &&
		violation.ConstraintName == "record_links_hierarchy_single_parent"
}

func recordHierarchyWriteForbidden() error {
	return forbidden("record_hierarchy_write_forbidden", "当前授权无法确认层级写入所需的完整结构")
}

func requireLinkReplayRead(ctx context.Context, access recordAccess) error {
	if access.actor.IsApplication() {
		return appInstallationAccess(ctx, access.tx, access.actor, applicationScopeWorkItemsRead, false)
	}
	return nil
}

// Both endpoints have already passed the command's visibility check. This
// exact read also enforces the active edge projection used by the link list.
func visibleHierarchyLinkExists(ctx context.Context, access recordAccess, edge workitembiz.Link) (bool, error) {
	var visible bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_links l
		JOIN relation_defs definition ON (definition.tenant_id, definition.project_id, definition.id) = (l.tenant_id, l.project_id, l.relation_id)
		JOIN records anchor ON (anchor.tenant_id, anchor.project_id, anchor.type_id, anchor.id) = (l.tenant_id, l.project_id, l.source_type_id, l.source_id)
		JOIN records r ON (r.tenant_id, r.project_id, r.type_id, r.id) = (l.tenant_id, l.project_id, l.target_type_id, l.target_id)
		WHERE l.tenant_id = $1 AND l.project_id = $2 AND l.source_id = $5 AND anchor.archived_at IS NULL AND r.archived_at IS NULL
		AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.NotDeleted)+`
		AND (definition.target_field_id IS NULL OR $4::boolean OR EXISTS (
			SELECT 1 FROM field_defs selector WHERE (selector.tenant_id, selector.project_id, selector.type_id, selector.id) =
				(r.tenant_id, r.project_id, r.type_id, definition.target_field_id)
			AND `+authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("selector"), authzsql.Param(3), authzsql.Param(4))+`))
		AND anchor.deleted_at IS NULL
		AND l.hierarchy AND l.relation_id=$6 AND l.target_id=$7)`,
		access.actor.TenantID(), access.projectID, access.memberID(), access.admin,
		edge.SourceID, edge.RelationID, edge.TargetID).Scan(&visible)
	return visible, err
}

func replayVisibleHierarchyLink(ctx context.Context, access recordAccess, edge workitembiz.Link, checkReplayRead func(context.Context) error) error {
	if checkReplayRead != nil {
		if err := checkReplayRead(ctx); err != nil {
			return err
		}
	} else if err := requireLinkReplayRead(ctx, access); err != nil {
		return err
	}
	visible, err := visibleHierarchyLinkExists(ctx, access, edge)
	if err != nil || visible {
		return err
	}
	return recordHierarchyWriteForbidden()
}

// The caller has already authorized both ends and the relation selector. An
// exact repeat only checks this edge and cannot observe other occupants.
func replayBoundedRecordLink(ctx context.Context, access recordAccess, input workitembiz.Link, checkReplayRead func(context.Context) error) error {
	if checkReplayRead != nil {
		if err := checkReplayRead(ctx); err != nil {
			return err
		}
	} else if err := requireLinkReplayRead(ctx, access); err != nil {
		return err
	}
	var linked bool
	err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_links
		WHERE (tenant_id,project_id,relation_id,source_id,target_id)=($1,$2,$3,$4,$5))`,
		access.actor.TenantID(), access.projectID, input.RelationID, input.SourceID, input.TargetID).Scan(&linked)
	if err != nil || linked {
		return err
	}
	return recordLinkCapacityForbidden()
}

// Hold the project write lock for the check and insertion. Archived and deleted
// records retain their links, so restoring them must leave a valid hierarchy.
func checkRecordHierarchyInsert(ctx context.Context, access recordAccess, edge workitembiz.Link) error {
	var hasParent, hasCycle bool
	var depth int
	err := access.tx.QueryRowContext(ctx, `WITH RECURSIVE
		ancestors(id, depth) AS (
			SELECT $3::uuid, 0
			UNION ALL
			SELECT link.source_id, ancestors.depth+1 FROM ancestors
			JOIN record_links link ON link.target_id=ancestors.id
			WHERE (link.tenant_id,link.project_id)=($1,$2) AND link.hierarchy AND ancestors.depth<$5
		),
		descendants(id, depth) AS (
			SELECT $4::uuid, 0
			UNION ALL
			SELECT link.target_id, descendants.depth+1 FROM descendants
			JOIN record_links link ON link.source_id=descendants.id
			WHERE (link.tenant_id,link.project_id)=($1,$2) AND link.hierarchy AND descendants.depth<$5
		)
		SELECT EXISTS (SELECT 1 FROM record_links
			WHERE (tenant_id,project_id,target_id)=($1,$2,$4) AND hierarchy),
			EXISTS (SELECT 1 FROM ancestors WHERE id=$4),
			(SELECT max(depth) FROM ancestors) + 1 + (SELECT max(depth) FROM descendants)`,
		access.actor.TenantID(), access.projectID, edge.SourceID, edge.TargetID, maxRecordHierarchyDepth).Scan(&hasParent, &hasCycle, &depth)
	if err != nil {
		return err
	}
	if hasCycle {
		return conflict("record_hierarchy_cycle", "父子关系不能形成循环")
	}
	if hasParent {
		return recordHierarchyParentConflict()
	}
	if depth > maxRecordHierarchyDepth {
		return conflict("record_hierarchy_too_deep", "父子关系最多支持 10 层父子链接")
	}
	return nil
}

func insertRecordLink(ctx context.Context, access recordAccess, input workitembiz.Link, definition configmodel.Relation,
	capacity workitemmodel.LinkCapacity, checkReplayRead func(context.Context) error,
) (bool, error) {
	if !access.admin && !linkCapacityCovers(capacity, definition) {
		if definition.Hierarchy {
			if capacity.ExactReplay {
				return false, replayVisibleHierarchyLink(ctx, access, input, checkReplayRead)
			}
			return false, recordHierarchyWriteForbidden()
		}
		if capacity.ExactReplay {
			return false, replayBoundedRecordLink(ctx, access, input, checkReplayRead)
		}
		return false, recordLinkCapacityForbidden()
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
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
	if err != nil {
		return false, err
	}
	if err := syncSprintScopeOnLinkChangeTx(ctx, tx, tenantID, projectID, input, true); err != nil {
		return false, err
	}
	return true, nil
}

func validateLink(ctx context.Context, access recordAccess, link workitembiz.Link, creating bool) (configmodel.Relation, error) {
	if err := requireLinkEndpoints(ctx, access, link); err != nil {
		return configmodel.Relation{}, err
	}
	checked, err := validateLinkDefinition(ctx, access, link, creating)
	return checked.Definition, err
}

func validateLinkDefinition(ctx context.Context, access recordAccess, link workitembiz.Link, creating bool) (workitemmodel.LinkEvent, error) {
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	definition, err := scanRelation(tx.QueryRowContext(ctx, `SELECT `+relationColumns+
		` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		tenantID, projectID, link.RelationID))
	if errors.Is(err, sql.ErrNoRows) {
		return workitemmodel.LinkEvent{}, invalid("unknown_relation", "请选择项目中可用的关系")
	}
	if err != nil {
		return workitemmodel.LinkEvent{}, err
	}
	findEndpoint := findRecord
	if !creating {
		// Members can read archived endpoints. The delete command checks
		// whether an existing edge must be restored after authorizing it.
		findEndpoint = findRecordIncludingArchived
	}
	source, err := findEndpoint(ctx, tx, tenantID, projectID, link.SourceID)
	if err != nil {
		return workitemmodel.LinkEvent{}, err
	}
	target, err := findEndpoint(ctx, tx, tenantID, projectID, link.TargetID)
	if err != nil {
		return workitemmodel.LinkEvent{}, err
	}
	return checkLinkEndpoints(ctx, access, link, definition, source, target, creating)
}

func checkLinkEndpoints(ctx context.Context, access recordAccess, link workitembiz.Link, definition configmodel.Relation, source, target linkRecord, creating bool) (workitemmodel.LinkEvent, error) {
	projectID := access.projectID
	if creating {
		if err := workitemmodel.RequireRecordMutable(
			source.TerminatedAt != nil || target.TerminatedAt != nil,
			source.FrozenAt != nil || target.FrozenAt != nil,
		); err != nil {
			return workitemmodel.LinkEvent{}, err
		}
	}
	if source.TypeID != definition.SourceTypeID || target.TypeID != definition.TargetTypeID {
		return workitemmodel.LinkEvent{}, invalid("invalid_link_type", "工作项类型与关系定义不匹配")
	}
	if definition.TargetFieldID != "" {
		fields, err := access.fieldPolicies(ctx, target.TypeID)
		if err != nil {
			return workitemmodel.LinkEvent{}, err
		}
		field, exists := fields[definition.TargetFieldID]
		allowed, err := access.allowsField(ctx, target, field.read, access.writing)
		if err != nil {
			return workitemmodel.LinkEvent{}, err
		}
		if !access.admin && (!exists || !allowed) {
			return workitemmodel.LinkEvent{}, forbidden("record_field_read_forbidden", "无权读取此关联的目标筛选字段")
		}
		if creating {
			var option string
			if err := json.Unmarshal(target.Values[definition.TargetFieldID], &option); err != nil || option != definition.TargetOptionID {
				return workitemmodel.LinkEvent{}, invalid("invalid_link_category", "目标工作项的分类与关系定义不匹配")
			}
		}
	}
	endpoint := func(r linkRecord) event.RecordFacts {
		return event.RecordFacts{ProjectID: projectID, ID: r.ID, TypeID: r.TypeID, Revision: r.Revision, Archived: r.ArchivedAt != nil, Values: r.Values}
	}
	return workitemmodel.LinkEvent{Link: link, Definition: definition, Source: endpoint(source), Target: endpoint(target)}, nil
}

func requireLinkEndpoints(ctx context.Context, access recordAccess, link workitembiz.Link) error {
	if !workitembiz.ValidWorkItemID(link.SourceID) || !workitembiz.ValidWorkItemID(link.TargetID) {
		return invalid("invalid_link", "请选择关系及两条不同的工作项")
	}
	if access.actor.IsApplication() {
		var bothActiveAndVisible bool
		err := access.tx.QueryRowContext(ctx, `SELECT count(*) = 2 FROM records r
			WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id IN ($3, $4) AND r.archived_at IS NULL
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("''"), authzsql.Ref("false"), authzsql.NotDeleted),
			access.actor.TenantID(), access.projectID, link.SourceID, link.TargetID).Scan(&bothActiveAndVisible)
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

func directedInitialLink(relationID, direction, recordID, peerID string) workitembiz.Link {
	if direction == "reverse" {
		recordID, peerID = peerID, recordID
	}
	return workitembiz.Link{RelationID: relationID, SourceID: recordID, TargetID: peerID}
}
