package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

const maxSpaceConfigurationBytes = 1 << 20

func (s *Store) SpaceDraft(ctx context.Context, actor Principal, spaceID string) (SpaceConfiguration, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceConfiguration{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceConfiguration{}, err
	}
	draft, err := loadSpaceDraft(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	return draft, tx.Commit()
}

func (s *Store) SaveSpaceDraft(ctx context.Context, actor Principal, spaceID string, input SpaceConfiguration) (SpaceConfiguration, error) {
	if input.Revision < 1 {
		return SpaceConfiguration{}, invalid("invalid_revision", "请提供空间草稿的修订号")
	}
	if err := normalizeSpaceConfiguration(&input); err != nil {
		return SpaceConfiguration{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return SpaceConfiguration{}, err
	}
	var current int64
	err = tx.QueryRowContext(ctx, `SELECT revision FROM space_config_drafts WHERE tenant_id = $1 AND space_id = $2`, actor.TenantID, spaceID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		current = 1
	} else if err != nil {
		return SpaceConfiguration{}, err
	}
	if input.Revision != current {
		return SpaceConfiguration{}, staleSpaceDraft()
	}
	if err := checkSpaceTemplateSyncDraftEdit(ctx, tx, actor.TenantID, spaceID, input); err != nil {
		return SpaceConfiguration{}, err
	}
	draft, err := persistSpaceDraft(ctx, tx, actor.TenantID, spaceID, input)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	return draft, tx.Commit()
}

func persistSpaceDraft(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, input SpaceConfiguration) (SpaceConfiguration, error) {
	input.Revision++
	snapshot, err := json.Marshal(input)
	if err != nil {
		return SpaceConfiguration{}, err
	}
	if len(snapshot) > maxSpaceConfigurationBytes {
		return SpaceConfiguration{}, invalid("space_configuration_limit", "空间配置草稿超出 1 MiB 上限")
	}
	return scanSpaceDraft(tx.QueryRowContext(ctx, `INSERT INTO space_config_drafts (tenant_id, space_id, revision, snapshot)
		VALUES ($1, $2, $3, $4) ON CONFLICT (tenant_id, space_id) DO UPDATE
		SET revision = excluded.revision, snapshot = excluded.snapshot
		RETURNING revision, snapshot`, tenantID, spaceID, input.Revision, string(snapshot)))
}

func (s *Store) PublishSpaceDraft(ctx context.Context, actor Principal, spaceID string, expectedDraftRevision int64) (SpaceRelease, error) {
	if expectedDraftRevision < 1 {
		return SpaceRelease{}, invalid("invalid_revision", "请提供待发布空间草稿的修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceRelease{}, err
	}
	defer tx.Rollback()
	tenantID := actor.TenantID
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return SpaceRelease{}, err
	}
	release, err := scanSpaceRelease(tx.QueryRowContext(ctx, `SELECT revision, draft_revision, published_at, snapshot
		FROM space_config_releases WHERE tenant_id = $1 AND space_id = $2 AND draft_revision = $3`, tenantID, spaceID, expectedDraftRevision))
	if err == nil {
		return release, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SpaceRelease{}, err
	}
	draft, err := loadSpaceDraft(ctx, tx, tenantID, spaceID)
	if err != nil {
		return SpaceRelease{}, err
	}
	if draft.Revision != expectedDraftRevision {
		return SpaceRelease{}, staleSpaceDraft()
	}
	if err := validateSpacePublicationInScope(ctx, tx, tenantID, spaceID, draft); err != nil {
		return SpaceRelease{}, err
	}
	release, err = insertSpaceConfigRelease(ctx, tx, actor, spaceID, draft)
	if err != nil {
		return SpaceRelease{}, err
	}
	return release, tx.Commit()
}

func validateSpacePublicationInScope(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, draft SpaceConfiguration) error {
	if err := validateSpacePublication(draft); err != nil {
		return err
	}
	return validateSpacePermissionGroupReferences(ctx, tx, tenantID, spaceID, draft)
}

func validateSpacePermissionGroupReferences(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, draft SpaceConfiguration) error {
	if err := validateSpaceActionPolicyGroups(ctx, tx, tenantID, spaceID, draft); err != nil {
		return err
	}
	return validateSpaceReadWriteGroupReferences(ctx, tx, tenantID, spaceID, draft)
}

func insertSpaceConfigRelease(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string, draft SpaceConfiguration) (SpaceRelease, error) {
	snapshot, err := json.Marshal(draft)
	if err != nil {
		return SpaceRelease{}, err
	}
	release, err := scanSpaceRelease(tx.QueryRowContext(ctx, `INSERT INTO space_config_releases
		(tenant_id, space_id, revision, draft_revision, snapshot, published_at)
		SELECT $1, $2, COALESCE(MAX(revision), 0) + 1, $3, $4, clock_timestamp()
		FROM space_config_releases WHERE tenant_id = $1 AND space_id = $2
		RETURNING revision, draft_revision, published_at, snapshot`, actor.TenantID, spaceID, draft.Revision, string(snapshot)))
	if err != nil {
		return SpaceRelease{}, err
	}
	if err := appendSpaceConfigPublished(ctx, tx, actor, spaceID, release.SpaceReleaseSummary); err != nil {
		return SpaceRelease{}, err
	}
	return release, nil
}

func (s *Store) SpaceReleases(ctx context.Context, actor Principal, spaceID string) ([]SpaceReleaseSummary, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	items, err := queryRows(ctx, tx, scanSpaceReleaseSummary, `SELECT revision, draft_revision, published_at
		FROM space_config_releases WHERE tenant_id = $1 AND space_id = $2 ORDER BY revision DESC`, actor.TenantID, spaceID)
	if err != nil {
		return nil, err
	}
	return items, tx.Commit()
}

func (s *Store) SpaceRelease(ctx context.Context, actor Principal, spaceID string, revision int64) (SpaceRelease, error) {
	if revision < 1 {
		return SpaceRelease{}, invalid("invalid_revision", "请提供有效的空间发布版本号")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceRelease{}, err
	}
	defer tx.Rollback()
	space, err := spaceAccess(ctx, tx, actor, spaceID, false)
	if err != nil {
		return SpaceRelease{}, err
	}
	release, err := loadScopedSpaceRelease(ctx, tx, actor.TenantID, spaceID, revision)
	if err != nil {
		return SpaceRelease{}, err
	}
	if space.Role != "admin" {
		redactRestrictedDefinitionData(&release)
	}
	return release, tx.Commit()
}

func loadSpaceDraft(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (SpaceConfiguration, error) {
	draft, err := scanSpaceDraft(tx.QueryRowContext(ctx, `SELECT revision, snapshot FROM space_config_drafts WHERE tenant_id = $1 AND space_id = $2`,
		tenantID, spaceID))
	if errors.Is(err, sql.ErrNoRows) {
		draft.Revision = 1
		draft.initializeLists()
		return draft, nil
	}
	return draft, err
}

func scanSpaceDraft(row scanner) (SpaceConfiguration, error) {
	var draft SpaceConfiguration
	var revision int64
	var snapshot []byte
	if err := row.Scan(&revision, &snapshot); err != nil {
		return SpaceConfiguration{}, err
	}
	if len(snapshot) > maxSpaceConfigurationBytes {
		return SpaceConfiguration{}, invalid("space_configuration_limit", "空间配置草稿超出 1 MiB 上限")
	}
	err := json.Unmarshal(snapshot, &draft)
	draft.Revision = revision
	return draft, err
}

func scanSpaceReleaseSummary(row scanner) (SpaceReleaseSummary, error) {
	var item SpaceReleaseSummary
	err := row.Scan(&item.Revision, &item.DraftRevision, &item.PublishedAt)
	item.PublishedAt = item.PublishedAt.UTC()
	return item, err
}

func scanSpaceRelease(row scanner) (SpaceRelease, error) {
	var item SpaceRelease
	var snapshot []byte
	if err := row.Scan(&item.Revision, &item.DraftRevision, &item.PublishedAt, &snapshot); err != nil {
		return SpaceRelease{}, err
	}
	item.PublishedAt = item.PublishedAt.UTC()
	err := json.Unmarshal(snapshot, &item.Configuration)
	item.Configuration.Revision = item.DraftRevision
	return item, err
}

func staleSpaceDraft() error {
	return conflict("stale_space_draft_revision", "空间草稿已更新，请刷新后重试")
}

func appendSpaceConfigPublished(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string, release SpaceReleaseSummary) error {
	return appendSpaceConfigEvent(ctx, tx, actor, spaceID, "space.config_published",
		eventResource{Type: "space_configuration", ID: spaceID, Revision: release.Revision}, &release.Revision, release.PublishedAt,
		map[string]any{"revision": release.Revision},
		map[string]any{"revision": release.Revision, "draftRevision": release.DraftRevision})
}

func appendSpaceConfigEvent(ctx context.Context, tx *sql.Tx, actor Principal, spaceID, eventType string, resource eventResource, releaseRevision *int64, occurredAt time.Time, data, auditDetails map[string]any) error {
	event := struct {
		EventID       string         `json:"event_id"`
		Type          string         `json:"type"`
		SchemaVersion int            `json:"schema_version"`
		OccurredAt    time.Time      `json:"occurred_at"`
		TenantID      string         `json:"tenant_id"`
		SpaceID       string         `json:"space_id"`
		Actor         eventActor     `json:"actor"`
		Resource      eventResource  `json:"resource"`
		Data          map[string]any `json:"data"`
	}{
		EventID: uuid.NewString(), Type: eventType, SchemaVersion: 1, OccurredAt: occurredAt,
		TenantID: actor.TenantID, SpaceID: spaceID, Actor: principalEventActor(actor),
		Resource: resource, Data: data,
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	details, err := json.Marshal(auditDetails)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO space_config_audit_events
		(id, tenant_id, space_id, release_revision, actor_member_id, actor_space_template_sync_link_id, request_id, event_type, details, occurred_at,
		 resource_type, resource_id, resource_revision)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NULLIF($11, ''), NULLIF($12, ''), NULLIF($13::bigint, 0))`,
		event.EventID, actor.TenantID, spaceID, releaseRevision, eventActorID(actor.MemberID), eventActorID(actor.spaceTemplateSyncLinkID),
		actor.RequestID, eventType, string(details), event.OccurredAt, resource.Type, resource.ID, resource.Revision); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO space_config_outbox
		(event_id, tenant_id, space_id, event_type, schema_version, payload, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, event.EventID, actor.TenantID, spaceID, eventType, event.SchemaVersion, string(payload), event.OccurredAt)
	return err
}
