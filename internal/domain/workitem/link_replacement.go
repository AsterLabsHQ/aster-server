package workitem

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/kernel/authzsql"
	"ones.local/backend/internal/kernel/configmodel"
)

const replaceLinkOperation = "replace_link"

func (s *Service) ReplaceLink(ctx context.Context, actor Actor, projectID, relationID string, input ReplaceLinkInput, key string) (Link, error) {
	if input.ExpectedConfigRevision < 1 {
		return Link{}, invalid("invalid_revision", "请提供项目当前配置修订号")
	}
	if (input.Direction != recordLinkOutbound && input.Direction != recordLinkInbound) ||
		!configIdentifier.MatchString(relationID) || !configIdentifier.MatchString(input.AnchorID) ||
		!configIdentifier.MatchString(input.PreviousID) || !configIdentifier.MatchString(input.ReplacementID) ||
		(input.PreviousRelationID != "" && !configIdentifier.MatchString(input.PreviousRelationID)) ||
		input.AnchorID == input.PreviousID || input.AnchorID == input.ReplacementID {
		return Link{}, invalid("invalid_link_replacement", "请选择有效关系、关联方向和工作项")
	}
	previousRelationID := input.PreviousRelationID
	if previousRelationID == "" {
		previousRelationID = relationID
	}
	crossRelation := previousRelationID != relationID
	if (crossRelation && input.Direction != recordLinkInbound) || (!crossRelation && input.PreviousID == input.ReplacementID) {
		return Link{}, invalid("invalid_link_replacement", "跨关系替换仅适用于更换父项，同关系替换须选择不同工作项")
	}
	var digest [32]byte
	if key != "" {
		if !configIdentifier.MatchString(key) {
			return Link{}, invalid("invalid_idempotency_key", "幂等键须为 1 至 128 个字母、数字、点、下划线或连字符")
		}
		var err error
		digest, err = linkReplacementDigest(relationID, input)
		if err != nil {
			return Link{}, err
		}
	}
	previous := Link{RelationID: previousRelationID, SourceID: input.AnchorID, TargetID: input.PreviousID}
	replacement := Link{RelationID: relationID, SourceID: input.AnchorID, TargetID: input.ReplacementID}
	outbound := input.Direction == recordLinkOutbound
	if !outbound {
		previous.SourceID, previous.TargetID = previous.TargetID, previous.SourceID
		replacement.SourceID, replacement.TargetID = replacement.TargetID, replacement.SourceID
	}
	receiptScope := newIdempotencyReceiptScope(actor, projectID, replaceLinkOperation, key)
	var result Link
	err := s.writeProject(ctx, actor, projectID, applicationScopeWorkItemsWrite, func(tx *sql.Tx, configRevision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if key != "" {
			replay, found, err := replayLinkReplacement(ctx, access, receiptScope, digest)
			if err != nil {
				return err
			}
			if found {
				result = replay
				return nil
			}
		}
		if input.ExpectedConfigRevision != configRevision {
			return conflict("stale_config_revision", "项目配置已更新，请重新读取关系后重试")
		}
		var previousDefinition configmodel.Relation
		if access.admin {
			previousDefinition, err = validateLinkForAdminReplacement(ctx, access, previous, outbound)
		} else {
			previousDefinition, err = validateLink(ctx, access, previous, false)
		}
		if err != nil {
			return err
		}
		replacementDefinition, err := validateLink(ctx, access, replacement, false)
		if err != nil {
			return err
		}
		if crossRelation && (!previousDefinition.Hierarchy || !replacementDefinition.Hierarchy) {
			return invalid("invalid_hierarchy_replacement", "跨关系换父要求旧关系和新关系均为父子关系")
		}
		anchorMax := previousDefinition.SourceMax
		if !outbound {
			anchorMax = previousDefinition.TargetMax
		}
		if anchorMax == nil || *anchorMax != 1 {
			return invalid("relation_not_single_valued", "所选方向的关联必须限制为一个工作项")
		}
		for _, link := range []Link{previous, replacement} {
			if err := s.requireDeliverableLinkPublication(ctx, access, configRevision, link); err != nil {
				return err
			}
		}
		var capacity workitemcontract.LinkCapacity
		if previousDefinition.Hierarchy && !access.admin {
			return recordHierarchyWriteForbidden()
		}
		if !previousDefinition.Hierarchy {
			// A valid singleton position contains only this known old edge.
			// The new opposite position has no such proof.
			capacity = workitemcontract.LinkCapacity{SourceKnown: outbound, TargetKnown: !outbound}
			if !access.admin && !linkCapacityCovers(capacity, replacementDefinition) {
				return recordLinkCapacityForbidden()
			}
			if err := requireLinkReplayRead(ctx, access); err != nil {
				return err
			}
		}
		if err := s.removeExpectedLink(ctx, access, previous, outbound, previousDefinition.Hierarchy); err != nil {
			return err
		}
		// Both endpoints were authorized before the old edge was removed. The
		// gap between edges can temporarily remove an inherited permission.
		replacementDefinition, err = validateLinkDefinition(ctx, access, replacement, true)
		if err != nil {
			return err
		}
		created, err := insertRecordLink(ctx, access, replacement, replacementDefinition, capacity, nil)
		if err != nil {
			return err
		}
		if created {
			if err := s.appendLinkEvent(ctx, tx, actor, projectID, "work_item.linked", replacement); err != nil {
				return err
			}
		}
		result = replacement
		if key != "" {
			return saveIdempotencyReceipt(ctx, tx, receiptScope, digest, replacement)
		}
		return nil
	})
	if err != nil {
		return Link{}, err
	}
	return result, nil
}

func (s *Service) removeExpectedLink(ctx context.Context, access recordAccess, previous Link, outbound, hierarchy bool) error {
	// The project write lock and published singleton invariant make the exact
	// edge sufficient for an ordinary relation. Hierarchy keeps its own guard.
	tenantID, projectID := access.actor.TenantID(), access.projectID
	var sourceArchived, targetArchived, sourceDeleted, targetDeleted bool
	checkErr := access.tx.QueryRowContext(ctx, `SELECT source.archived_at IS NOT NULL, target.archived_at IS NOT NULL,
			source.deleted_at IS NOT NULL, target.deleted_at IS NOT NULL
			FROM record_links link
			JOIN records source ON (source.tenant_id, source.project_id, source.id) = (link.tenant_id, link.project_id, link.source_id)
			JOIN records target ON (target.tenant_id, target.project_id, target.id) = (link.tenant_id, link.project_id, link.target_id)
			WHERE (link.tenant_id, link.project_id, link.relation_id, link.source_id, link.target_id) = ($1, $2, $3, $4, $5)`,
		tenantID, projectID, previous.RelationID, previous.SourceID, previous.TargetID).Scan(&sourceArchived, &targetArchived, &sourceDeleted, &targetDeleted)
	if errors.Is(checkErr, sql.ErrNoRows) {
		return conflict("stale_link", "当前关联已变化，请刷新后重试")
	}
	if checkErr != nil {
		return checkErr
	}
	if (sourceArchived && !sourceDeleted) || (targetArchived && !targetDeleted) {
		return conflict("record_link_archived", "关联包含已归档工作项，请先恢复再取消关联")
	}
	var (
		deleted sql.Result
		err     error
	)
	switch {
	case !hierarchy:
		deleted, err = access.tx.ExecContext(ctx, `DELETE FROM record_links
			WHERE (tenant_id, project_id, relation_id, source_id, target_id) = ($1, $2, $3, $4, $5)`,
			tenantID, projectID, previous.RelationID, previous.SourceID, previous.TargetID)
	case outbound:
		deleted, err = access.tx.ExecContext(ctx, `DELETE FROM record_links
			WHERE (tenant_id, project_id, relation_id, source_id, target_id) = ($1, $2, $3, $4, $5)
			AND NOT EXISTS (SELECT 1 FROM record_links other
				WHERE (other.tenant_id, other.project_id, other.relation_id) = ($1, $2, $3)
				  AND other.source_id = $4 AND other.target_id <> $5)`,
			tenantID, projectID, previous.RelationID, previous.SourceID, previous.TargetID)
	default:
		deleted, err = access.tx.ExecContext(ctx, `DELETE FROM record_links
			WHERE (tenant_id, project_id, relation_id, source_id, target_id) = ($1, $2, $3, $4, $5)
			AND NOT EXISTS (SELECT 1 FROM record_links other
				WHERE (other.tenant_id, other.project_id, other.relation_id) = ($1, $2, $3)
				  AND other.target_id = $5 AND other.source_id <> $4)`,
			tenantID, projectID, previous.RelationID, previous.SourceID, previous.TargetID)
	}
	if err != nil {
		return err
	}
	count, err := deleted.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return conflict("stale_link", "当前关联已变化，请刷新后重试")
	}
	return s.appendLinkEvent(ctx, access.tx, access.actor, projectID, "work_item.unlinked", previous)
}

func validateLinkForAdminReplacement(ctx context.Context, access recordAccess, link Link, outbound bool) (configmodel.Relation, error) {
	if !ValidWorkItemID(link.SourceID) || !ValidWorkItemID(link.TargetID) {
		return configmodel.Relation{}, invalid("invalid_link", "请选择关系及两条不同的工作项")
	}
	anchorID := link.TargetID
	if outbound {
		anchorID = link.SourceID
	}
	if err := access.requireVisible(ctx, anchorID); err != nil {
		return configmodel.Relation{}, err
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID(), access.projectID
	definition, err := scanRelation(tx.QueryRowContext(ctx, `SELECT `+relationColumns+
		` FROM relation_defs WHERE tenant_id = $1 AND project_id = $2 AND id = $3`,
		tenantID, projectID, link.RelationID))
	if errors.Is(err, sql.ErrNoRows) {
		return configmodel.Relation{}, invalid("unknown_relation", "请选择项目中可用的关系")
	}
	if err != nil {
		return configmodel.Relation{}, err
	}
	source, err := findRecordIncludingDeleted(ctx, tx, tenantID, projectID, link.SourceID)
	if err != nil {
		return configmodel.Relation{}, err
	}
	target, err := findRecordIncludingDeleted(ctx, tx, tenantID, projectID, link.TargetID)
	if err != nil {
		return configmodel.Relation{}, err
	}
	if source.TypeID != definition.SourceTypeID || target.TypeID != definition.TargetTypeID {
		return configmodel.Relation{}, invalid("invalid_link_type", "工作项类型与关系定义不匹配")
	}
	return definition, nil
}

func linkReplacementDigest(relationID string, input ReplaceLinkInput) ([32]byte, error) {
	request := struct {
		RelationID string           `json:"relationId"`
		Input      ReplaceLinkInput `json:"input"`
	}{RelationID: relationID, Input: input}
	encoded, err := json.Marshal(request)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

// Recheck access to both endpoints before disclosing a saved result or a
// conflicting request hash.
func replayLinkReplacement(ctx context.Context, access recordAccess, scope idempotencyReceiptScope, digest [sha256.Size]byte) (Link, bool, error) {
	receipt, err := lookupIdempotencyReceipt(ctx, access.tx, scope)
	if err != nil || receipt == nil {
		return Link{}, false, err
	}
	var previous Link
	if err := json.Unmarshal(receipt.response, &previous); err != nil {
		return Link{}, false, err
	}
	definition, err := validateLink(ctx, access, previous, false)
	if err != nil {
		return Link{}, false, err
	}
	if err := requireLinkReplayRead(ctx, access); err != nil {
		return Link{}, false, err
	}
	if definition.Hierarchy && !access.admin {
		if err := access.checkRecordVisibility(ctx, previous.SourceID, authzsql.Active); err != nil {
			return Link{}, false, err
		}
		if err := access.checkRecordVisibility(ctx, previous.TargetID, authzsql.Active); err != nil {
			return Link{}, false, err
		}
	}
	if err := receipt.requireHash(digest, idempotencyConflictMessage); err != nil {
		return Link{}, false, err
	}
	return previous, true, nil
}
