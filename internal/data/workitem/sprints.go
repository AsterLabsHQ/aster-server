package workitem

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const maxMoveSprintItems = 200

// ReadSprintAccessTx checks the report target before revealing the published definition.
func ReadSprintAccessTx(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID, recordID string) (workitemtx.SprintAccess, error) {
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "work_item.read")
	if err != nil {
		return workitemtx.SprintAccess{}, err
	}
	if recordID != "" {
		if err := access.requireVisible(ctx, recordID); err != nil {
			return workitemtx.SprintAccess{}, err
		}
	}
	if revision == 0 {
		return workitemtx.SprintAccess{}, nil
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return workitemtx.SprintAccess{}, err
	}
	return workitemtx.SprintAccess{
		TenantID:   actor.TenantID(),
		ProjectID:  projectID,
		MemberID:   access.memberID(),
		Admin:      access.admin,
		Definition: definition,
	}, nil
}

// MoveSprintItems moves linked work items from one sprint to another sprint or out of sprints.
func (s *Service) MoveSprintItems(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.MoveSprintItemsInput) (workitembiz.MoveSprintItemsResult, error) {
	return s.moveSprintItemsWithLimit(ctx, actor, projectID, recordID, input, maxMoveSprintItems)
}

func (s *Service) moveSprintItemsWithLimit(ctx context.Context, actor workitembiz.Actor, projectID, recordID string, input workitembiz.MoveSprintItemsInput, maxMove int) (workitembiz.MoveSprintItemsResult, error) {
	if actor.IsApplication() {
		return workitembiz.MoveSprintItemsResult{}, applicationOperationForbidden()
	}
	if !workitembiz.ValidWorkItemID(recordID) {
		return workitembiz.MoveSprintItemsResult{}, invisibleRecord()
	}
	if !input.Revision.Valid() {
		return workitembiz.MoveSprintItemsResult{}, invalid("invalid_revision", "请提供有效的工作项修订号")
	}
	if input.TargetSprintID != "" && !workitembiz.ValidWorkItemID(input.TargetSprintID) {
		return workitembiz.MoveSprintItemsResult{}, conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
	}
	if input.RecordIDs != nil {
		ids := *input.RecordIDs
		if len(ids) == 0 || len(ids) > maxMoveSprintItems || !validRecordIDs(ids, maxMoveSprintItems) {
			return workitembiz.MoveSprintItemsResult{}, invalid("invalid_sprint_items", "请选择 1 至 200 条不重复的有效工作项")
		}
	}

	result := workitembiz.MoveSprintItemsResult{
		Moved:   []string{},
		Skipped: []workitembiz.MoveSprintItemsSkipped{},
	}
	err := s.writeProject(ctx, actor, projectID, "", func(tx *sql.Tx, configRevision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		sourceSprint, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, recordID)
		if err != nil {
			return err
		}
		if sourceSprint.ArchivedAt != nil {
			return conflict("record_archived", "已归档的工作项不能执行此操作")
		}
		if err := access.requireWorkItemRevision(ctx, sourceSprint.ID, input.Revision); err != nil {
			return err
		}
		if err := requireRecordMutable(sourceSprint); err != nil {
			return err
		}
		if configRevision == 0 {
			return conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}
		definition, err := loadProjectDefinition(ctx, tx, actor.TenantID(), projectID, configRevision)
		if err != nil {
			return err
		}
		cfg := configengine.BuildSprintConfig(definition)
		if !cfg.HasType(sourceSprint.TypeID) {
			return conflict("record_is_not_sprint", "该工作项类型未配置为迭代类型")
		}
		ctx = withSprintConfigContext(ctx, tx, actor.TenantID(), projectID, cfg)
		relationsByID := indexBy(definition.Relations, func(rel configmodel.Relation) string { return rel.ID })

		if input.TargetSprintID != "" {
			if input.TargetSprintID == sourceSprint.ID {
				return conflict("sprint_target_unavailable", "目标迭代不能与当前迭代相同")
			}
			if err := access.requireRecordVisibility(ctx, input.TargetSprintID, true); err != nil {
				return conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
			}
			targetSprint, err := findFullRecord(ctx, tx, actor.TenantID(), projectID, input.TargetSprintID)
			if err != nil {
				return conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
			}
			// Because each item type belongs to at most one sprint relation, the target
			// must share the source sprint's type to accept items across the same relations.
			targetCat := statusCategory(targetSprint.Workflow, targetSprint.Status)
			if targetSprint.TypeID != sourceSprint.TypeID || targetSprint.Termination != nil || targetSprint.Freeze != nil ||
				(targetCat != "todo" && targetCat != "in_progress") {
				return conflict("sprint_target_unavailable", "目标迭代不可用，须为同项目中可访问的待开始或进行中迭代")
			}
		}

		sourceRelIDs, targetRelIDs := cfg.SplitRelations(sourceSprint.TypeID)
		sourceRelIDs, targetRelIDs = sliceOrEmpty(sourceRelIDs), sliceOrEmpty(targetRelIDs)
		type candidateLink struct {
			itemID      string
			relationID  string
			sprintIsSrc bool
		}
		var candidates []candidateLink

		if input.RecordIDs == nil {
			rows, err := tx.QueryContext(ctx, `SELECT linked.item_id::text, linked.relation_id, linked.sprint_is_src
				FROM (
					SELECT link.target_id AS item_id, link.relation_id, true AS sprint_is_src
					FROM record_links link
					WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, $2, $5::uuid)
					  AND link.relation_id = ANY($6::text[])
					UNION ALL
					SELECT link.source_id AS item_id, link.relation_id, false AS sprint_is_src
					FROM record_links link
					WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, $2, $5::uuid)
					  AND link.relation_id = ANY($7::text[])
				) linked
				JOIN records r
				  ON (r.tenant_id, r.project_id, r.id) = ($1, $2, linked.item_id)
				JOIN project_record_flows flow
				  ON (flow.tenant_id, flow.project_id, flow.config_revision, flow.type_id, flow.flow_key)
				   = (r.tenant_id, r.project_id, r.flow_config_revision, r.type_id, r.flow_key)
				LEFT JOIN LATERAL (
					SELECT def->>'category' AS category
					FROM jsonb_array_elements(flow.snapshot->'statuses') AS def
					WHERE def->>'id' = r.status
					LIMIT 1
				) status_def ON true
				WHERE r.terminated_at IS NULL
				  AND COALESCE(status_def.category, 'todo') <> 'done'
				  AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(3), authzsql.Param(4), authzsql.Active)+`
				ORDER BY linked.item_id ASC`,
				actor.TenantID(), projectID, access.memberID(), access.admin,
				sourceSprint.ID, sourceRelIDs, targetRelIDs)
			candidates, err = scanRows(rows, err, func(row scanner) (candidateLink, error) {
				var c candidateLink
				err := row.Scan(&c.itemID, &c.relationID, &c.sprintIsSrc)
				return c, err
			})
			if err != nil {
				return err
			}
			if len(candidates) > maxMove {
				result.Remaining = len(candidates) - maxMove
				candidates = candidates[:maxMove]
			}
		} else {
			namedIDs := slices.Clone(*input.RecordIDs)
			slices.SortFunc(namedIDs, strings.Compare)
			linkedRows, err := tx.QueryContext(ctx, `SELECT linked.item_id::text, linked.relation_id, linked.sprint_is_src
				FROM (
					SELECT link.target_id AS item_id, link.relation_id, true AS sprint_is_src
					FROM record_links link
					WHERE (link.tenant_id, link.project_id, link.source_id) = ($1, $2, $3::uuid)
					  AND link.relation_id = ANY($4::text[])
					  AND link.target_id = ANY($6::uuid[])
					UNION ALL
					SELECT link.source_id AS item_id, link.relation_id, false AS sprint_is_src
					FROM record_links link
					WHERE (link.tenant_id, link.project_id, link.target_id) = ($1, $2, $3::uuid)
					  AND link.relation_id = ANY($5::text[])
					  AND link.source_id = ANY($6::uuid[])
				) linked`,
				actor.TenantID(), projectID, sourceSprint.ID, sourceRelIDs, targetRelIDs, namedIDs)
			linkedList, err := scanRows(linkedRows, err, func(row scanner) (candidateLink, error) {
				var c candidateLink
				err := row.Scan(&c.itemID, &c.relationID, &c.sprintIsSrc)
				return c, err
			})
			if err != nil {
				return err
			}
			linkedByItem := make(map[string]candidateLink, len(linkedList))
			for _, entry := range linkedList {
				linkedByItem[entry.itemID] = entry
			}
			for _, id := range namedIDs {
				if err := access.requireRecordVisibility(ctx, id, false); err != nil {
					code, msg, fatal := rejectionReason(err)
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: id, Code: code, Message: msg})
					continue
				}
				entry, linked := linkedByItem[id]
				if !linked {
					// Already unlinked or moved in an earlier call; repeating is harmless.
					continue
				}
				candidates = append(candidates, entry)
			}
		}

		for _, candidate := range candidates {
			item, err := findFullRecordIncludingArchived(ctx, tx, actor.TenantID(), projectID, candidate.itemID)
			if err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: candidate.itemID, Code: code, Message: msg})
				continue
			}
			if item.ArchivedAt != nil {
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{
					ID: item.ID, Code: "record_link_archived", Message: "关联包含已归档工作项，请先恢复再取消关联",
				})
				continue
			}
			if err := requireRecordMutable(item); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}
			action, err := access.loadRecordActionAccess(ctx, item.ID)
			if err != nil {
				return err
			}
			if err := action.require(ctx, access, item, action.policy.Update, true); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}

			oldLink := workitembiz.Link{RelationID: candidate.relationID, SourceID: item.ID, TargetID: sourceSprint.ID}
			if candidate.sprintIsSrc {
				oldLink = workitembiz.Link{RelationID: candidate.relationID, SourceID: sourceSprint.ID, TargetID: item.ID}
			}
			if _, err := validateLinkDefinition(ctx, access, oldLink, false); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}
			if err := s.requireDeliverableLinkPublication(ctx, access, configRevision, oldLink); err != nil {
				code, msg, fatal := rejectionReason(err)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}

			var newLink workitembiz.Link
			var relDef configmodel.Relation
			var capacity workitemmodel.LinkCapacity
			if input.TargetSprintID != "" {
				newLink = workitembiz.Link{RelationID: candidate.relationID, SourceID: item.ID, TargetID: input.TargetSprintID}
				if candidate.sprintIsSrc {
					newLink = workitembiz.Link{RelationID: candidate.relationID, SourceID: input.TargetSprintID, TargetID: item.ID}
				}
				relDef = relationsByID[candidate.relationID]
				// Removing oldLink proves the item's singleton end is empty for the target link.
				capacity = workitemmodel.LinkCapacity{
					SourceKnown: !candidate.sprintIsSrc,
					TargetKnown: candidate.sprintIsSrc,
				}
				if !access.admin && !linkCapacityCovers(capacity, relDef) {
					code, msg, fatal := rejectionReason(recordLinkCapacityForbidden())
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
					continue
				}
				if _, err := validateLinkDefinition(ctx, access, newLink, true); err != nil {
					code, msg, fatal := rejectionReason(err)
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
					continue
				}
				if err := s.requireDeliverableLinkPublication(ctx, access, configRevision, newLink); err != nil {
					code, msg, fatal := rejectionReason(err)
					if fatal != nil {
						return fatal
					}
					result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
					continue
				}
			}

			if _, err := tx.ExecContext(ctx, `SAVEPOINT move_sprint_item`); err != nil {
				return err
			}
			moveErr := s.deleteAuthorizedLinkInTransaction(ctx, access, oldLink, configRevision)
			if moveErr == nil && input.TargetSprintID != "" {
				var created bool
				created, moveErr = insertRecordLink(ctx, access, newLink, relDef, capacity, nil)
				if moveErr == nil && created {
					moveErr = s.appendLinkEvent(ctx, tx, actor, projectID, "work_item.linked", newLink)
				}
			}
			if moveErr != nil {
				if _, rbErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT move_sprint_item`); rbErr != nil {
					return rbErr
				}
				if _, relErr := tx.ExecContext(ctx, `RELEASE SAVEPOINT move_sprint_item`); relErr != nil {
					return relErr
				}
				code, msg, fatal := rejectionReason(moveErr)
				if fatal != nil {
					return fatal
				}
				result.Skipped = append(result.Skipped, workitembiz.MoveSprintItemsSkipped{ID: item.ID, Code: code, Message: msg})
				continue
			}
			if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT move_sprint_item`); err != nil {
				return err
			}
			result.Moved = append(result.Moved, item.ID)
		}

		if len(result.Moved) > 0 {
			if _, err := (recordCommandWriter{}).TouchRecordHeaderGenerationTx(ctx, tx, actor.TenantID(), projectID, sourceSprint.ID); err != nil {
				return err
			}
		}
		result.Revision, err = access.workItemRevision(ctx, sourceSprint.ID, authzsql.Active)
		return err
	})
	if err != nil {
		return workitembiz.MoveSprintItemsResult{}, err
	}
	return result, nil
}
