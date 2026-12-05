package store

import (
	"context"
	"database/sql"
)

// Reserved two-key advisory lock namespace for work-time entry authors.
const workTimeDailyLimitLockNamespace = 20261128

func (s *Store) writeWorkTimeEntry(ctx context.Context, actor Principal, projectID string, fn func(*sql.Tx, int64) error) error {
	return s.writeProjectWithTenantGuardOptions(ctx, actor, projectID, "", true,
		&sql.TxOptions{Isolation: sql.LevelReadCommitted}, fn)
}

// The shared tenant guard keeps this policy fixed through the write. Reserve the
// author before querying their ledger so a separate READ COMMITTED statement
// sees entries committed by the previous lock holder.
func (access recordAccess) lockWorkTimeDailyLimit(ctx context.Context, holidays RegionalHolidayReader) (*int, error) {
	calendar, err := loadTenantWorkCalendarWithHolidays(ctx, access.tx, holidays, access.actor.TenantID)
	if err != nil || calendar.DailyWorkTimeLimitMinutes == nil {
		return nil, err
	}
	_, err = access.tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1::integer,
		hashtext(jsonb_build_array($2::text,$3::text)::text))`,
		workTimeDailyLimitLockNamespace, access.actor.TenantID, access.actor.MemberID)
	if err != nil {
		return nil, err
	}
	return calendar.DailyWorkTimeLimitMinutes, nil
}

func (access recordAccess) requireWorkTimeDailyCapacity(ctx context.Context, limit *int, workDate string, added int) error {
	if limit == nil || added <= 0 {
		return nil
	}
	// Include all active entries by this author, including entries whose
	// work items the author can no longer read. Return only the policy result.
	var exceeded bool
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(sum(minutes),0) > $4::integer
		FROM work_time_entries WHERE (tenant_id,member_id,work_date)=($1,$2,$3::text::date)
		AND voided_at IS NULL`, access.actor.TenantID, access.actor.MemberID, workDate, *limit-added).Scan(&exceeded)
	if err != nil {
		return err
	}
	if exceeded {
		return conflict("work_time_daily_limit_exceeded", "本次操作会超过每日工时登记上限")
	}
	return nil
}
