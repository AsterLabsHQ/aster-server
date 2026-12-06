package store

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"ones.local/backend/internal/crossspacekit"
)

type CrossSpaceCandidateScope = crossspacekit.CrossSpaceCandidateScope
type CrossSpaceCandidateBusinessLineRule = crossspacekit.CrossSpaceCandidateBusinessLineRule
type CrossSpaceCandidateSourceFieldRule = crossspacekit.CrossSpaceCandidateSourceFieldRule
type CrossSpaceCandidateFieldCondition = crossspacekit.CrossSpaceCandidateFieldCondition
type CrossSpaceCandidateField = crossspacekit.CrossSpaceCandidateField

func validateCrossSpaceCandidateBusinessLines(ctx context.Context, tx *sql.Tx, tenantID, projectID string, bindings []ProjectCrossSpaceFieldBinding) error {
	lineIDs := make(map[string]bool)
	for _, binding := range bindings {
		if binding.CandidateScope != nil {
			for _, rule := range binding.CandidateScope.ByBusinessLine {
				lineIDs[rule.BusinessLineID] = true
			}
		}
	}
	if len(lineIDs) == 0 {
		return nil
	}
	var count int
	// The space directory retains inactive IDs, which still identify historical records.
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM active_projects p JOIN space_business_lines line
		ON (line.tenant_id, line.space_id) = (p.tenant_id, p.space_id)
		WHERE (p.tenant_id, p.id) = ($1, $2) AND line.id = ANY($3::text[])`,
		tenantID, projectID, slices.Collect(maps.Keys(lineIDs))).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(lineIDs) {
		return crossspacekit.InvalidCandidateScope("请选择所属空间的业务线")
	}
	return nil
}
