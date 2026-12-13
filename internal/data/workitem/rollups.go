package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

const (
	rollupCount          = "count"
	rollupSum            = "sum"
	rollupStatusCount    = "status_counts"
	rollupChildrenHop    = "children"
	rollupDescendantsHop = "descendants"
	rollupReverse        = "reverse"
	maxRollupHopRecords  = 10000
)

// RecordRollups computes the caller-authorized rollup metrics for one active work item.
func (s *Service) RecordRollups(ctx context.Context, actor workitembiz.Actor, projectID, recordID string) (workitembiz.RecordRollups, error) {
	var result workitembiz.RecordRollups
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
		if err != nil {
			return err
		}
		var sourceTypeID string
		err = tx.QueryRowContext(ctx, `SELECT r.type_id FROM records r WHERE r.tenant_id = $1 AND r.project_id = $2
			AND r.id = $3 AND r.archived_at IS NULL AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.NotDeleted),
			actor.TenantID(), projectID, recordID, access.memberID(), access.admin).Scan(&sourceTypeID)
		if errors.Is(err, sql.ErrNoRows) {
			return missing("record_not_found", "工作项不存在或无法访问")
		}
		if err != nil {
			return err
		}
		result = workitembiz.RecordRollups{RecordID: recordID, ConfigRevision: revision, Items: []RecordRollupItem{}}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
		if err != nil {
			return err
		}
		if len(definition.Rollups) != 0 {
			// Fast indexed paths still receive large cost estimates when planner statistics are stale.
			// Skip per-statement JIT compilation on this request-oriented path.
			if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
				return err
			}
			for _, rollup := range definition.Rollups {
				if rollup.SourceTypeID != sourceTypeID {
					continue
				}
				value, err := calculateRecordRollup(ctx, access, recordID, rollup)
				if err != nil {
					return err
				}
				item := RecordRollupItem{
					ID: rollup.ID, Name: rollup.Name, Operation: rollup.Operation, Value: value,
				}
				if rollup.Operation == rollupSum && string(value) != "null" {
					// PostgreSQL supplies the decimal as JSON text without a binary float round trip.
					item.ExactValue = string(value)
				}
				result.Items = append(result.Items, item)
			}
		}
		return nil
	})
	return result, err
}

func calculateRecordRollup(ctx context.Context, access recordAccess, recordID string, definition configmodel.ProjectRollup) (json.RawMessage, error) {
	results, err := calculateRecordRollups(ctx, access, []string{recordID}, definition, false)
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		return nil, invisibleRecord()
	}
	result := results[0]
	if result.overflow {
		return nil, conflict("rollup_traversal_limit", "汇总路径的一跳超出 10000 条可见工作项，无法计算完整结果")
	}
	return result.value, nil
}

type calculatedRecordRollup struct {
	id       string
	value    json.RawMessage
	overflow bool
	withheld bool
}

func calculateRecordRollups(ctx context.Context, access recordAccess, recordIDs []string, definition configmodel.ProjectRollup, strictMeasure bool) ([]calculatedRecordRollup, error) {
	scope := authzread.RollupScope{
		TenantID:  access.actor.TenantID(),
		ProjectID: access.projectID,
		MemberID:  access.memberID(),
		Admin:     access.admin,
	}
	calculated, err := authzread.CalculateRecordRollups(ctx, access.tx, scope, recordIDs, definition, strictMeasure)
	if err != nil {
		return nil, err
	}
	results := make([]calculatedRecordRollup, len(calculated))
	for i, item := range calculated {
		results[i] = calculatedRecordRollup{id: item.ID, value: item.Value, overflow: item.Overflow, withheld: item.Withheld}
	}
	return results, nil
}

func rollupTerminalTypes(rollup configmodel.ProjectRollup, types map[string]configmodel.ProjectWorkItemType, relations map[string]configmodel.Relation) (map[string]bool, error) {
	if types[rollup.SourceTypeID].ID == "" {
		return nil, invalid("invalid_project_rollup_path", "汇总起始工作项类型不存在")
	}
	current := map[string]bool{rollup.SourceTypeID: true}
	for _, hop := range rollup.Path {
		switch hop.Kind {
		case rollupChildrenHop:
			if !types[hop.TypeID].IsTask {
				return nil, invalid("invalid_project_rollup_path", "子任务路径的目标须为已定义的子任务类型")
			}
			current = map[string]bool{hop.TypeID: true}
		case rollupDescendantsHop:
			var err error
			current, err = rollupDescendantTypes(current, hop.RelationIDs, types, relations)
			if err != nil {
				return nil, err
			}
		default:
			relation := relations[hop.RelationID]
			from, to := relation.SourceTypeID, relation.TargetTypeID
			if hop.Direction == rollupReverse {
				from, to = to, from
			}
			if relation.ID == "" || !current[from] || types[to].ID == "" {
				return nil, invalid("invalid_project_rollup_path", "汇总路径须使用已定义的关系，且前后类型连续")
			}
			current = map[string]bool{to: true}
		}
	}
	return current, nil
}

func rollupDescendantTypes(start map[string]bool, relationIDs []string, types map[string]configmodel.ProjectWorkItemType, relations map[string]configmodel.Relation) (map[string]bool, error) {
	bySource := make(map[string][]configmodel.Relation)
	for _, id := range relationIDs {
		relation := relations[id]
		source, target := types[relation.SourceTypeID], types[relation.TargetTypeID]
		if relation.ID == "" || !relation.Hierarchy || source.ID == "" || source.Disabled || target.ID == "" || target.Disabled {
			return nil, invalid("invalid_project_rollup_path", "后代路径只能引用连接已启用工作项类型的层级关系")
		}
		bySource[source.ID] = append(bySource[source.ID], relation)
	}
	terminal := make(map[string]bool)
	reachedRelations := make(map[string]bool)
	frontier := start
	for depth := 0; depth < maxRecordHierarchyDepth && len(frontier) != 0; depth++ {
		next := make(map[string]bool)
		for source := range frontier {
			for _, relation := range bySource[source] {
				reachedRelations[relation.ID] = true
				target := relation.TargetTypeID
				if !terminal[target] {
					terminal[target] = true
					next[target] = true
				}
			}
		}
		frontier = next
	}
	if len(terminal) == 0 || len(reachedRelations) != len(relationIDs) {
		return nil, invalid("invalid_project_rollup_path", "后代路径的全部关系须能从前一跳在 10 层深度内到达")
	}
	return terminal, nil
}
