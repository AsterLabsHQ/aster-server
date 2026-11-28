package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

type CopySpaceFromReleaseInput struct {
	Name                  string `json:"name"`
	SourceSpaceID         string `json:"sourceSpaceId"`
	SourceReleaseRevision int64  `json:"sourceReleaseRevision"`
}

func (s *Store) CopySpaceFromRelease(ctx context.Context, actor Principal, input CopySpaceFromReleaseInput, key string) (Space, error) {
	input.Name = strings.TrimSpace(input.Name)
	if !configText(input.Name, 120) {
		return Space{}, invalid("invalid_space_name", "空间名称须为 1 至 120 字")
	}
	if !configIdentifier.MatchString(input.SourceSpaceID) {
		return Space{}, invalid("invalid_space_id", "请提供有效的来源空间标识")
	}
	if input.SourceReleaseRevision < 1 {
		return Space{}, invalid("invalid_revision", "请提供有效的来源空间发布版本号")
	}
	if key != "" && !configIdentifier.MatchString(key) {
		return Space{}, invalid("invalid_idempotency_key", "幂等键须为 1 至 128 个字母、数字、点、下划线或连字符")
	}
	// After waiting on the key, a retry needs to see the winning transaction.
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Space{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return Space{}, err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return Space{}, err
	}
	if key != "" {
		prior, err := spaceCopyReplay(ctx, tx, actor, input, key)
		if err != nil {
			return Space{}, err
		}
		if prior.ID != "" {
			return prior, tx.Commit()
		}
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, input.SourceSpaceID, true); err != nil {
		return Space{}, err
	}
	release, err := loadScopedSpaceRelease(ctx, tx, actor.TenantID, input.SourceSpaceID, input.SourceReleaseRevision)
	if err != nil {
		return Space{}, err
	}
	draft := release.Configuration
	draft.Revision = 1 // The new space starts from the implicit empty draft at revision 1.
	if err := normalizeSpaceConfiguration(&draft); err != nil {
		return Space{}, err
	}
	if err := validateSpacePermissionGroupReferences(ctx, tx, actor.TenantID, "", draft); err != nil {
		var domain *Error
		if errors.As(err, &domain) {
			return Space{}, invalid("space_copy_requires_group_mapping", "此版本使用空间自定义组，请通过项目模板复制并映射为可用的租户权限组")
		}
		return Space{}, err
	}
	target := Space{ID: uuid.NewString(), Name: input.Name, Role: "admin", LifecycleRevision: 1}
	if err := insertSpace(ctx, tx, actor, target.ID, target.Name); err != nil {
		return Space{}, err
	}
	draft, err = persistSpaceDraft(ctx, tx, actor.TenantID, target.ID, draft)
	if err != nil {
		return Space{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_config_copies
		(tenant_id, target_space_id, source_space_id, source_release_revision, actor_member_id, name, idempotency_key)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''))`, actor.TenantID, target.ID,
		input.SourceSpaceID, input.SourceReleaseRevision, actor.MemberID, input.Name, key); err != nil {
		return Space{}, err
	}
	details := map[string]any{
		"sourceSpaceId": input.SourceSpaceID, "sourceReleaseRevision": input.SourceReleaseRevision,
		"draftRevision": draft.Revision,
	}
	if err := appendSpaceConfigEvent(ctx, tx, actor, target.ID, "space.config_copied",
		eventResource{Type: "space_configuration_draft", ID: target.ID, Revision: draft.Revision},
		nil, time.Now().UTC().Truncate(time.Microsecond), details, details); err != nil {
		return Space{}, err
	}
	return target, tx.Commit()
}

func spaceCopyReplay(ctx context.Context, tx *sql.Tx, actor Principal, input CopySpaceFromReleaseInput, key string) (Space, error) {
	if err := lockCreationKey(ctx, tx, "copy_space_from_release", actor, key); err != nil {
		return Space{}, err
	}
	var targetID string
	var previous CopySpaceFromReleaseInput
	err := tx.QueryRowContext(ctx, `SELECT target_space_id, name, source_space_id, source_release_revision
		FROM space_config_copies WHERE tenant_id = $1 AND actor_member_id = $2 AND idempotency_key = $3`,
		actor.TenantID, actor.MemberID, key).
		Scan(&targetID, &previous.Name, &previous.SourceSpaceID, &previous.SourceReleaseRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return Space{}, nil
	}
	if err != nil {
		return Space{}, err
	}
	target, err := requireSpaceAdminPair(ctx, tx, actor, previous.SourceSpaceID, targetID, true)
	if err != nil {
		return Space{}, err
	}
	if previous != input {
		return Space{}, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	return target, nil
}
