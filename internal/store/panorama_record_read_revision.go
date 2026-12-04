package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"ones.local/backend/internal/authzsql"
)

// PanoramaReadRevision identifies the settings effective for an authorized read.
type PanoramaReadRevision string

type panoramaRecordReadMapping struct {
	ColumnID string
	FieldID  string
	Kind     string
	Options  []Option
}

type panoramaRecordReadSource struct {
	ProjectID, TypeID, TypeName, SpaceName string
	Admin, Editor                          bool
	Filter                                 *RecordQueryFilter
	Mappings                               []panoramaRecordReadMapping
}

func panoramaRecordReadRevision(scope string, view PanoramaView, sources []panoramaRecordReadSource,
	operations PanoramaViewOperations, kinds map[string]string, fixedMembers []PanoramaViewRecordRef,
) (PanoramaReadRevision, error) {
	raw, err := json.Marshal(struct {
		Scope, Sort, MembershipMode string
		Sources                     []panoramaRecordReadSource
		Operations                  PanoramaViewOperations
		OperationKinds              map[string]string
		FixedMembers                []PanoramaViewRecordRef
	}{scope, view.Sort, view.Scope, sources, operations, kinds, fixedMembers})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return PanoramaReadRevision(hex.EncodeToString(sum[:])), nil
}

// Keep row-scoped mappings in the query sources for record projection. The
// read-settings fingerprint and shared operations use only source-level grants.
func panoramaRecordReadProjection(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView,
	sources []panoramaQuerySource,
) ([]panoramaRecordReadSource, []panoramaQuerySource, map[string]string, error) {
	groups, err := panoramaRecordMappingGroups(ctx, tx, actor, sources)
	if err != nil {
		return nil, nil, nil, err
	}
	projected := slices.Clone(sources)
	mapped := make(map[[3]string]bool)
	stamps := make([]panoramaRecordReadSource, 0, len(sources))
	for i, source := range sources {
		sourceID := source.source.ProjectID
		readable := func(string) bool { return true }
		if !source.access.admin {
			fields := indexBy(source.catalogFields, func(field Field) string { return field.ID })
			readable = formulaReadabilityWithRollups(fields, func(id string) bool {
				field := fields[id]
				return !field.hasReadRestrictions() || slices.ContainsFunc(field.ReadGroupIDs, func(group string) bool {
					return groups[[2]string{sourceID, group}]
				})
			}, func(formulaRollupRef) bool { return false })
		}
		projected[i].mappings = nil
		stamp := panoramaRecordReadSource{ProjectID: sourceID, TypeID: source.source.TypeID, TypeName: source.typeName,
			SpaceName: source.spaceName, Admin: source.access.admin, Editor: source.access.projectEditor, Filter: source.source.Filter}
		for _, mapping := range source.mappings {
			if !readable(mapping.field.ID) {
				continue
			}
			mapped[[3]string{sourceID, source.source.TypeID, mapping.id}] = true
			projected[i].mappings = append(projected[i].mappings, mapping)
			stamp.Mappings = append(stamp.Mappings, panoramaRecordReadMapping{
				ColumnID: mapping.id, FieldID: mapping.field.ID, Kind: panoramaFieldKind(mapping.field), Options: mapping.field.Options,
			})
		}
		slices.SortFunc(stamp.Mappings, func(a, b panoramaRecordReadMapping) int { return cmp.Compare(a.ColumnID, b.ColumnID) })
		stamps = append(stamps, stamp)
	}
	slices.SortFunc(stamps, func(a, b panoramaRecordReadSource) int {
		if compared := cmp.Compare(a.ProjectID, b.ProjectID); compared != 0 {
			return compared
		}
		return cmp.Compare(a.TypeID, b.TypeID)
	})
	view.Columns = slices.Clone(view.Columns)
	for i, column := range view.Columns {
		view.Columns[i].Mappings = slices.DeleteFunc(slices.Clone(column.Mappings), func(mapping PanoramaViewColumnMapping) bool {
			return !mapped[[3]string{mapping.ProjectID, mapping.TypeID, column.ID}]
		})
	}
	return stamps, projected, panoramaOperationKinds(view, projected), nil
}

func panoramaRecordMappingGroups(ctx context.Context, tx *sql.Tx, actor Principal, sources []panoramaQuerySource) (map[[2]string]bool, error) {
	var projects, groupIDs []string
	seen := make(map[[2]string]bool)
	for _, source := range sources {
		if source.access.admin || len(source.mappings) == 0 {
			continue
		}
		for _, field := range source.catalogFields {
			for _, group := range field.ReadGroupIDs {
				key := [2]string{source.source.ProjectID, group}
				if !seen[key] {
					seen[key] = true
					projects, groupIDs = append(projects, key[0]), append(groupIDs, key[1])
				}
			}
		}
	}
	if len(projects) == 0 {
		return nil, nil
	}
	rows, err := queryRows(ctx, tx, func(row scanner) ([2]string, error) {
		var grant [2]string
		err := row.Scan(&grant[0], &grant[1])
		return grant, err
	}, `SELECT requested.project_id,requested.group_id
		FROM unnest($2::text[],$3::text[]) AS requested(project_id,group_id)
		WHERE `+authzsql.ActivePermissionGroup(authzsql.Param(1), authzsql.Ref("requested.project_id"), authzsql.Param(4), authzsql.OneGroupID(authzsql.Ref("requested.group_id"))),
		actor.TenantID, projects, groupIDs, actor.MemberID)
	if err != nil {
		return nil, err
	}
	grants := make(map[[2]string]bool, len(rows))
	for _, grant := range rows {
		grants[grant] = true
	}
	return grants, nil
}

func panoramaVisibleFixedMembers(ctx context.Context, tx *sql.Tx, sources []panoramaQuerySource) ([]PanoramaViewRecordRef, error) {
	if len(sources) == 0 || sources[0].fixedViewID == "" {
		return nil, nil
	}
	if err := disableWideUnionParallelism(ctx, tx, len(sources)); err != nil {
		return nil, err
	}
	parts := make([]string, 0, len(sources))
	var args []any
	for _, source := range sources {
		query := newPanoramaCandidateQuery(source, len(args))
		query.predicates = append(query.predicates, "r.type_id = "+query.bind(source.source.TypeID))
		if filter := source.source.Filter; filter != nil {
			predicate, err := recordFilterPredicateWithReadAccess(*filter, panoramaPublicFilterFields(filter, source.catalogFields), query.bind, query.fieldReadableSQL("filter_field"))
			if err != nil {
				return nil, err
			}
			query.predicates = append(query.predicates, predicate)
		}
		parts = append(parts, "SELECT r.project_id,r.id FROM records r WHERE "+strings.Join(query.predicates, " AND "))
		args = append(args, query.args...)
	}
	return queryRows(ctx, tx, func(row scanner) (PanoramaViewRecordRef, error) {
		var ref PanoramaViewRecordRef
		err := row.Scan(&ref.ProjectID, &ref.RecordID)
		return ref, err
	}, strings.Join(parts, " UNION ALL ")+" ORDER BY project_id,id", args...)
}
