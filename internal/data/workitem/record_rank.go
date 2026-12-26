package workitem

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

const (
	sqlRecordRank = `COALESCE(r.manual_rank, r.id::text) COLLATE "C"`
	sqlRankAnchor = `WITH anchor AS (SELECT ` + sqlRecordRank + ` AS rank FROM records r
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3))`
	sqlRankScope = ` FROM records r WHERE (r.tenant_id, r.project_id) = ($1, $2) AND r.id <> ALL($4::uuid[]) AND `
)

// RankRecords moves work items next to an anchor in the saved order of the
// project. The order is not part of an item's revision or history.
func (s *Service) RankRecords(ctx context.Context, actor workitembiz.Actor, projectID string, input workitembiz.RecordRankInput) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if len(input.RecordIDs) == 0 || len(input.RecordIDs) > maxRecordBatchUpdateItems {
		return invalid("invalid_record_rank", "请选择 1 至 50 条工作项")
	}
	if err := validateRecordPlacement(input.RecordIDs, input.Placement); err != nil {
		return err
	}
	return s.writeProject(ctx, actor, projectID, "", func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		for _, id := range input.RecordIDs {
			if err := access.requireVisible(ctx, id); err != nil {
				return err
			}
		}
		return access.placeRecords(ctx, input.RecordIDs, input.Placement)
	})
}

func validateRecordPlacement(recordIDs []string, placement workitembiz.RecordPlacement) error {
	anchor := placement.AnchorID()
	if (placement.BeforeID == "") == (placement.AfterID == "") || !workitembiz.ValidWorkItemID(anchor) || slices.Contains(recordIDs, anchor) {
		return invalid("invalid_record_placement", "请指定一条未被移动的工作项作为排序位置")
	}
	return nil
}

func (access recordAccess) requirePlacement(ctx context.Context, placement workitembiz.RecordPlacement) error {
	err := access.requireVisible(ctx, placement.AnchorID())
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Code == "record_not_found" {
		return conflict("stale_record_placement", "排序位置所在的工作项已不可用，请刷新后重试")
	}
	return err
}

// placeRecords needs the project lock, so that two moves never use the same gap.
func (access recordAccess) placeRecords(ctx context.Context, recordIDs []string, placement workitembiz.RecordPlacement) error {
	if err := access.requirePlacement(ctx, placement); err != nil {
		return err
	}
	ranks, err := access.ranksFor(ctx, recordIDs, placement)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(ranks, func(rank string) bool { return len(rank) > workitemmodel.MaxRankLength }) {
		if err := access.respaceRecordRanks(ctx); err != nil {
			return err
		}
		if ranks, err = access.ranksFor(ctx, recordIDs, placement); err != nil {
			return err
		}
	}
	_, err = access.tx.ExecContext(ctx, `UPDATE records r SET manual_rank = placed.rank
		FROM unnest($3::uuid[], $4::text[]) AS placed(id, rank)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, placed.id)`, access.actor.TenantID(), access.projectID, recordIDs, ranks)
	return err
}

func (access recordAccess) ranksFor(ctx context.Context, recordIDs []string, placement workitembiz.RecordPlacement) ([]string, error) {
	var after, before string
	if placement.AfterID != "" {
		if err := access.tx.QueryRowContext(ctx, sqlRankAnchor+` SELECT anchor.rank, COALESCE((SELECT min(`+sqlRecordRank+`)`+sqlRankScope+sqlRecordRank+` > anchor.rank), '') FROM anchor`,
			access.actor.TenantID(), access.projectID, placement.AfterID, recordIDs).Scan(&after, &before); err != nil {
			return nil, err
		}
		if before == "" {
			// An item at the end stays before the items that will be created later.
			next, err := newSystemID()
			if err != nil {
				return nil, err
			}
			before = next
			if before <= after {
				before = after + "z"
			}
		}
	} else if err := access.tx.QueryRowContext(ctx, sqlRankAnchor+` SELECT COALESCE((SELECT max(`+sqlRecordRank+`)`+sqlRankScope+sqlRecordRank+` < anchor.rank), ''), anchor.rank FROM anchor`,
		access.actor.TenantID(), access.projectID, placement.BeforeID, recordIDs).Scan(&after, &before); err != nil {
		return nil, err
	}
	return workitemmodel.RanksBetween(after, before, len(recordIDs)), nil
}

// respaceRecordRanks keeps the order and gives every item a short rank again.
func (access recordAccess) respaceRecordRanks(ctx context.Context) error {
	rows, err := access.tx.QueryContext(ctx, `SELECT r.id FROM records r WHERE (r.tenant_id, r.project_id) = ($1, $2)
		ORDER BY `+sqlRecordRank+`, r.id`, access.actor.TenantID(), access.projectID)
	ids, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	ranks := make([]string, len(ids))
	for i := range ids {
		ranks[i] = workitemmodel.SpacedRank(i)
	}
	_, err = access.tx.ExecContext(ctx, `UPDATE records r SET manual_rank = placed.rank
		FROM unnest($3::uuid[], $4::text[]) AS placed(id, rank)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, placed.id)`, access.actor.TenantID(), access.projectID, ids, ranks)
	return err
}
