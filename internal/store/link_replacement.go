package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authzsql"
)

type ReplaceLinkInput struct {
	Direction              string `json:"direction"`
	AnchorID               string `json:"anchorId"`
	PreviousID             string `json:"previousId"`
	PreviousRelationID     string `json:"previousRelationId,omitempty"`
	ReplacementID          string `json:"replacementId"`
	ExpectedConfigRevision int64  `json:"expectedConfigRevision"`
}

func (s *Store) ReplaceLink(ctx context.Context, actor Principal, projectID, relationID string, input ReplaceLinkInput, key string) (Link, error) {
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
	var result Link
	err := s.writeProject(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, func(tx *sql.Tx, configRevision int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		replay, found, err := loadLinkReplacementReceipt(ctx, tx, actor, projectID, key, digest, func(link Link) error {
			definition, err := validateLink(ctx, access, link, false)
			if err != nil {
				return err
			}
			if err := requireLinkReplayRead(ctx, access); err != nil {
				return err
			}
			if definition.Hierarchy && !access.admin {
				if err := access.checkRecordVisibility(ctx, link.SourceID, authzsql.Active); err != nil {
					return err
				}
				return access.checkRecordVisibility(ctx, link.TargetID, authzsql.Active)
			}
			return nil
		})
		if err != nil {
			return err
		}
		if found {
			result = replay
			return nil
		}
		if input.ExpectedConfigRevision != configRevision {
			return conflict("stale_config_revision", "项目配置已更新，请重新读取关系后重试")
		}
		previousDefinition, err := validateLink(ctx, access, previous, false)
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
			if err := requireDeliverableLinkPublication(ctx, access, configRevision, link); err != nil {
				return err
			}
		}
		var capacity recordLinkCapacity
		if previousDefinition.Hierarchy && !access.admin {
			return recordHierarchyWriteForbidden()
		}
		if !previousDefinition.Hierarchy {
			// A valid singleton position contains only this known old edge.
			// The new opposite position has no such proof.
			capacity = recordLinkCapacity{sourceKnown: outbound, targetKnown: !outbound}
			if !access.admin && !capacity.covers(replacementDefinition) {
				return recordLinkCapacityForbidden()
			}
			if err := requireLinkReplayRead(ctx, access); err != nil {
				return err
			}
		}
		if err := removeExpectedLink(ctx, access, previous, outbound, previousDefinition.Hierarchy); err != nil {
			return err
		}
		// Both endpoints were authorized before the old edge was removed. The
		// gap between edges can temporarily remove an inherited permission.
		replacementDefinition, err = validateLinkDefinition(ctx, access, replacement, true)
		if err != nil {
			return err
		}
		created, err := insertRecordLink(ctx, access, replacement, replacementDefinition, capacity)
		if err != nil {
			return err
		}
		if created {
			if err := appendLinkEvent(ctx, tx, actor, projectID, "work_item.linked", replacement); err != nil {
				return err
			}
		}
		if err := saveLinkReplacementReceipt(ctx, tx, actor, projectID, key, digest, replacement); err != nil {
			return err
		}
		result = replacement
		return nil
	})
	if err != nil {
		return Link{}, err
	}
	return result, nil
}

func removeExpectedLink(ctx context.Context, access recordAccess, previous Link, outbound, hierarchy bool) error {
	// The project write lock and published singleton invariant make the exact
	// edge sufficient for an ordinary relation. Hierarchy keeps its own guard.
	var hierarchyGuard string
	if hierarchy {
		otherEdge := "other.target_id = $5 AND other.source_id <> $4"
		if outbound {
			otherEdge = "other.source_id = $4 AND other.target_id <> $5"
		}
		hierarchyGuard = `
		AND NOT EXISTS (SELECT 1 FROM record_links other
			WHERE (other.tenant_id, other.project_id, other.relation_id) = ($1, $2, $3) AND ` + otherEdge + `)`
	}
	tenantID, projectID := access.actor.TenantID, access.projectID
	deleted, err := access.tx.ExecContext(ctx, `DELETE FROM record_links
		WHERE (tenant_id, project_id, relation_id, source_id, target_id) = ($1, $2, $3, $4, $5)`+hierarchyGuard,
		tenantID, projectID, previous.RelationID, previous.SourceID, previous.TargetID)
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
	return appendLinkEvent(ctx, access.tx, access.actor, projectID, "work_item.unlinked", previous)
}
