package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/workitemkit"
)

func createLinkInTransaction(ctx context.Context, access recordAccess, input CreateLinkInput) error {
	definition, err := validateLink(ctx, access, input, true)
	if err != nil {
		return err
	}
	return insertRecordLinkWithEvent(ctx, access, input, definition)
}

func insertRecordLinkWithEvent(ctx context.Context, access recordAccess, input Link, definition Relation) error {
	created, err := insertRecordLink(ctx, access, input, definition, workitemkit.LinkCapacity{ExactReplay: true})
	if err != nil || !created {
		return err
	}
	return appendLinkEvent(ctx, access.tx, access.actor, access.projectID, "work_item.linked", input)
}

func requireLinkReplayRead(ctx context.Context, access recordAccess) error {
	if access.actor.IsApplication() {
		return appInstallationAccess(ctx, access.tx, access.actor, ApplicationScopeWorkItemsRead, false)
	}
	return nil
}

func insertRecordLink(ctx context.Context, access recordAccess, input Link, definition Relation, capacity workitemkit.LinkCapacity) (bool, error) {
	writer, err := linkWriterFrom(ctx)
	if err != nil {
		return false, err
	}
	actor, err := workItemActorFromPrincipal(access.actor)
	if err != nil {
		return false, err
	}
	return writer.InsertLink(ctx, access.tx, workitemkit.InsertLinkInput{
		Actor:        actor,
		ProjectID:    access.projectID,
		Admin:        access.admin,
		Link:         input,
		SourceTypeID: definition.SourceTypeID,
		TargetTypeID: definition.TargetTypeID,
		SourceMax:    definition.SourceMax,
		TargetMax:    definition.TargetMax,
		Hierarchy:    definition.Hierarchy,
		Capacity:     capacity,
		RequireReplayRead: func(callCtx context.Context) error {
			return requireLinkReplayRead(callCtx, access)
		},
	})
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
	writer, err := linkWriterFrom(ctx)
	if err != nil {
		return err
	}
	if err := writer.DeleteLink(ctx, tx, principal.TenantID, projectID, link); err != nil {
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
	return eventkit.RecordLinkResourceID(tenantID, projectID, link.RelationID, link.SourceID, link.TargetID)
}
