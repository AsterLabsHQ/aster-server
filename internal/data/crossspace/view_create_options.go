package crossspace

import (
	"context"
	"database/sql"
	"slices"

	crossspacebiz "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func (s *Service) ListCrossSpaceRelatedViewCreateOptions(ctx context.Context, actor actor, projectID, recordID string,
	input crossspacebiz.CrossSpaceLinkQueryInput) (crossspacebiz.CrossSpaceRelatedViewCreateOptions, error) {
	limit, err := crossSpacePageLimit(input.Limit)
	if err != nil {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, err
	}
	if input.ViewID == "" || !validRelatedViewSource(input.ViewID, input.SourceID) {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, invalid("invalid_view_id", "请选择有效的跨空间关联视图和来源")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, err
	}
	defer tx.Rollback()
	anchor, err := s.readCrossSpaceLinkAnchorAccess(ctx, tx, actor, projectID, recordID, true)
	if err != nil {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, err
	}
	if err := s.collaborators.LinkRead.RequireCreateOptions(ctx, tx, actor, anchor); err != nil {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, err
	}
	view, err := s.collaborators.LinkRead.ResolveView(ctx, tx, actor, anchor, input.ViewID, input.SourceID)
	if err != nil {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, err
	}
	scope := view.Scope("detail_view_create_options", "")
	position, err := crossspacemodel.DecodeCursor(input.Cursor, scope, false)
	if err != nil {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, err
	}
	result := crossspacebiz.CrossSpaceRelatedViewCreateOptions{Items: []crossspacemodel.CrossSpaceRelatedViewCreateOption{}}
	if view.Direction == "" || anchor.TypeDisabled {
		return result, tx.Commit()
	}
	result.Guard = &view.Guard
	if err := s.collectCrossSpaceViewCreateOptions(ctx, tx, actor, view, position.ID, limit+1, &result.Items); err != nil {
		return crossspacebiz.CrossSpaceRelatedViewCreateOptions{}, err
	}
	if len(result.Items) > limit {
		result.Items = result.Items[:limit]
		result.NextCursor = crossspacemodel.EncodeCursor(scope, "", result.Items[limit-1].ProjectID)
	}
	return result, tx.Commit()
}

const relatedCreateOptionsSQL = `
	SELECT project.id,project.name,kind.id,kind.name,project.current_config_revision,project.admin
	FROM accessible_projects project
	JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id) = ($1,project.id,$4)
	WHERE project.editor AND project.space_id = $3 AND project.id = $5
	AND project.id COLLATE "C" > $6::text COLLATE "C" AND NOT kind.disabled
	ORDER BY project.id COLLATE "C" LIMIT $7`

type createOptionRow struct {
	option crossspacemodel.CrossSpaceRelatedViewCreateOption
	admin  bool
}

func scanCreateOption(row platformdb.RowScanner) (createOptionRow, error) {
	var result createOptionRow
	option := &result.option
	err := row.Scan(&option.ProjectID, &option.ProjectName, &option.TypeID, &option.TypeName, &option.ConfigRevision, &result.admin)
	return result, err
}

func (s *Service) collectCrossSpaceViewCreateOptions(ctx context.Context, tx *sql.Tx, actor actor, view crossspacemodel.LinkView,
	after string, count int, options *[]crossspacemodel.CrossSpaceRelatedViewCreateOption) error {
	identity := actor.MemberID
	if actor.IsApplication() {
		identity = actor.InstallationID
	}
	target := view.Peer
	for len(*options) < count {
		const batch = 100
		params := []any{actor.TenantID, identity, target.SpaceID, target.TypeID, target.ProjectID, after, batch}
		var rows *sql.Rows
		var err error
		if actor.IsApplication() {
			rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceApplicationProjectsSQL+relatedCreateOptionsSQL, params...)
		} else {
			rows, err = tx.QueryContext(ctx, `WITH `+crossSpaceMemberProjectsSQL+relatedCreateOptionsSQL, params...)
		}
		if err != nil {
			return err
		}
		items, err := platformdb.ScanRows(rows, scanCreateOption)
		if err != nil {
			return err
		}
		for _, item := range items {
			option := item.option
			after = option.ProjectID
			allowed, err := s.populateCrossSpaceViewCreateOption(ctx, tx, actor, target, view.Relation.ID, &option, item.admin)
			if err != nil {
				return err
			}
			if allowed {
				*options = append(*options, option)
				if len(*options) == count {
					return nil
				}
			}
		}
		if len(items) < batch {
			break
		}
	}
	return nil
}

func (s *Service) populateCrossSpaceViewCreateOption(ctx context.Context, tx *sql.Tx, actor actor, target CrossSpaceRelationEndpoint,
	relationID string, option *crossspacemodel.CrossSpaceRelatedViewCreateOption, admin bool) (bool, error) {
	kind, allowed, err := s.collaborators.LinkRead.ReadCreatableType(ctx, tx, actor, *option, admin)
	if err != nil || !allowed {
		return false, err
	}
	if len(target.WorkflowIDs) != 0 {
		for _, id := range kind.WorkflowIDs {
			if slices.Contains(target.WorkflowIDs, id) {
				option.WorkflowIDs = append(option.WorkflowIDs, id)
			}
		}
		if len(option.WorkflowIDs) == 0 {
			return false, nil
		}
	}
	bindings, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, option.ProjectID)
	if err != nil {
		return false, err
	}
	option.CrossSpaceFieldBindingsRevision = bindings.Revision
	relations := crossspacemodel.FieldRelationIDs(bindings.Bindings, kind.ID)
	for _, field := range kind.Fields {
		if slices.Contains(field.Contexts, "create") && relations[field.ID] == relationID &&
			(len(option.WorkflowIDs) == 0 || len(field.WorkflowIDs) == 0 || slices.ContainsFunc(field.WorkflowIDs, func(id string) bool {
				return slices.Contains(option.WorkflowIDs, id)
			})) {
			option.ImplicitFieldIDs = append(option.ImplicitFieldIDs, field.ID)
			if field.RequiredOnCreate {
				option.LinkedFieldIDs = append(option.LinkedFieldIDs, field.ID)
			}
		}
	}
	return true, nil
}
