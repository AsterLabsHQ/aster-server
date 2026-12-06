package definition_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"ones.local/backend/internal/domain/definition"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
)

func TestSpaceLifecycleAndRosterInDomainOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openDefinitionTestDB(t)
	const tenant = "lifecycle-tenant"
	execDefinition(t, db, `INSERT INTO tenants (id, name) VALUES ($1, $1)`, tenant)
	admin := seedDefinitionMember(t, db, tenant, "space-admin")
	member := seedDefinitionMember(t, db, tenant, "space-member")
	manager := platformdb.NewTxManager(db)
	service := definition.NewService(manager)

	space, err := service.CreateSpace(ctx, admin, "  Delivery  ")
	mustDefinition(t, err)
	if !platformid.IsValidUUIDv7(space.ID) || space.Name != "Delivery" || space.Role != "admin" || space.LifecycleRevision != 1 {
		t.Fatalf("unexpected new space: %+v", space)
	}
	candidates, err := service.SpaceMemberCandidates(ctx, admin, space.ID)
	mustDefinition(t, err)
	if len(candidates) != 1 || candidates[0].ID != member.MemberID() {
		t.Fatalf("unexpected member candidates: %+v", candidates)
	}
	_, err = service.SetSpaceMember(ctx, admin, space.ID, member.MemberID(), "member")
	mustDefinition(t, err)
	_, err = service.SetSpaceMember(ctx, admin, space.ID, admin.MemberID(), "member")
	if !errs.HasCode(err, "last_space_admin") {
		t.Fatalf("last administrator demotion returned %v", err)
	}

	before, err := service.SpaceSettings(ctx, member, space.ID)
	mustDefinition(t, err)
	input := definition.UpdateSpaceSettingsInput{
		Name: "Delivery North", IconKey: "rocket", BaseTimeZone: "America/Toronto",
		ShowLateNodes: true, ExpectedRevision: before.Revision,
	}
	_, err = service.UpdateSpaceSettings(ctx, member, space.ID, input)
	if !errs.HasCode(err, "space_admin_required") {
		t.Fatalf("ordinary member settings mutation returned %v", err)
	}
	settings, err := service.UpdateSpaceSettings(ctx, admin, space.ID, input)
	mustDefinition(t, err)
	if settings.Revision != before.Revision+1 || settings.BaseTimeZone != input.BaseTimeZone || settings.Name != input.Name {
		t.Fatalf("unexpected settings after update: %+v", settings)
	}
	_, err = service.UpdateSpaceSettings(ctx, admin, space.ID, input)
	if !errs.HasCode(err, "stale_space_settings_revision") {
		t.Fatalf("stale settings revision returned %v", err)
	}

	cleanupFailure := errors.New("test group update failed")
	remover := definition.NewService(manager, definition.WithSpaceGroupMemberRemoval(
		func(ctx context.Context, tx *sql.Tx, actor definition.Actor, spaceID, memberID string) error {
			var role string
			err := tx.QueryRowContext(ctx, `SELECT role FROM space_members WHERE (tenant_id, space_id, member_id) = ($1, $2, $3)`,
				actor.TenantID(), spaceID, memberID).Scan(&role)
			if err != nil {
				return err
			}
			if role != "member" {
				t.Fatalf("unexpected member role in removal transaction: %q", role)
			}
			return cleanupFailure
		},
	))
	if err := remover.RemoveSpaceMember(ctx, admin, space.ID, member.MemberID()); !errors.Is(err, cleanupFailure) {
		t.Fatalf("group cleanup error was not propagated: %v", err)
	}
	roster, err := service.SpaceMembers(ctx, admin, space.ID)
	mustDefinition(t, err)
	roles := make(map[string]string, len(roster))
	for _, entry := range roster {
		roles[entry.ID] = entry.Role
	}
	if roles[admin.MemberID()] != "admin" || roles[member.MemberID()] != "member" {
		t.Fatalf("membership changed after a failed transaction: %+v", roster)
	}

	_, err = service.DeleteSpace(ctx, admin, space.ID, definition.DeleteSpaceInput{Revision: 1, ConfirmName: space.Name})
	if !errs.HasCode(err, "space_confirmation_mismatch") {
		t.Fatalf("old name accepted as deletion confirmation: %v", err)
	}
	deleted, err := service.DeleteSpace(ctx, admin, space.ID, definition.DeleteSpaceInput{Revision: 1, ConfirmName: settings.Name})
	mustDefinition(t, err)
	if deleted.Revision != 2 || deleted.DeletedAt == nil || deleted.DeletedByMemberID != admin.MemberID() {
		t.Fatalf("wrong deletion result: %+v", deleted)
	}
	page, err := service.SpaceRecycleBin(ctx, admin, definition.RecordPageQuery{Limit: 1})
	mustDefinition(t, err)
	if len(page.Items) != 1 || page.Items[0].ID != space.ID {
		t.Fatalf("deleted space not found in recycle bin: %+v", page)
	}
	_, err = service.SpaceSettings(ctx, member, space.ID)
	if !errs.HasCode(err, "space_not_found") {
		t.Fatalf("recycled space visible in active settings: %v", err)
	}
	restored, err := service.RestoreSpaceFromRecycleBin(ctx, admin, space.ID, deleted.Revision)
	mustDefinition(t, err)
	if restored.Revision != 3 || restored.DeletedAt != nil {
		t.Fatalf("wrong restoration result: %+v", restored)
	}

	var audits, outbox int
	mustDefinition(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_audit_events WHERE (tenant_id, space_id) = ($1, $2)),
		(SELECT count(*) FROM space_event_outbox WHERE (tenant_id, space_id) = ($1, $2))`,
		tenant, space.ID).Scan(&audits, &outbox))
	if audits != 4 || outbox != audits {
		t.Fatalf("expected four committed mutation events in both stores, got audit=%d outbox=%d", audits, outbox)
	}
}
