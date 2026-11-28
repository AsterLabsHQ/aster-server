package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

func (s *Store) SpaceTemplateSyncLinks(ctx context.Context, actor Principal, spaceID string) ([]SpaceTemplateSyncLink, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	links, err := listSpaceTemplateSyncLinks(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return nil, err
	}
	return links, tx.Commit()
}

func (s *Store) DetachSpaceTemplateSyncLink(ctx context.Context, actor Principal, spaceID, linkID string) (SpaceTemplateSyncLink, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	link, err := loadSpaceTemplateSync(ctx, tx, actor.TenantID, spaceID, linkID, false)
	if err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	if err := lockSpacePair(ctx, tx, actor.TenantID, link.SourceSpaceID, link.TargetSpaceID, false); err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	link, err = loadSpaceTemplateSync(ctx, tx, actor.TenantID, spaceID, linkID, true)
	if err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	if link.Status == "detached" {
		return link.SpaceTemplateSyncLink, tx.Commit()
	}
	if err := detachSpaceTemplateSync(ctx, tx, actor.TenantID, link.TargetSpaceID, linkID); err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	data := map[string]any{
		"linkId": link.ID, "sourceSpaceId": link.SourceSpaceID, "targetSpaceId": link.TargetSpaceID,
		"sourceTemplateId": link.SourceTemplateID, "appliedTemplateRevision": link.AppliedTemplateRevision, "detachedFromSpaceId": spaceID,
	}
	if link.SourceIndependentDefinitions {
		data["sourceIndependentDefinitions"] = true
	}
	if err := appendSpaceConfigEvent(ctx, tx, actor, link.TargetSpaceID, "space.template_sync_detached",
		eventResource{Type: "space_template_sync_link", ID: link.ID}, nil, time.Now().UTC().Truncate(time.Microsecond), data, data); err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	detached, err := loadSpaceTemplateSync(ctx, tx, actor.TenantID, spaceID, linkID, false)
	if err != nil {
		return SpaceTemplateSyncLink{}, err
	}
	return detached.SpaceTemplateSyncLink, tx.Commit()
}

func previewImportedSpaceTemplateSync(ctx context.Context, tx *sql.Tx, tenantID, targetID string, items []SpaceTemplateImportItem) (*SpaceTemplateImportIssue, error) {
	owners, err := spaceTemplateSyncClaims(ctx, tx, tenantID, targetID)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		if owners[SpaceDefinitionRef{Kind: item.Kind, ID: item.TargetID}] != "" {
			return &SpaceTemplateImportIssue{Code: "space_template_sync_component_owned",
				Message: "配置「" + item.TargetName + "」已由另一条同步关系管理"}, nil
		}
	}
	return nil, nil
}

func bindImportedSpaceTemplateSync(ctx context.Context, tx *sql.Tx, actor Principal, targetID string, input SpaceTemplateImportInput, preview SpaceTemplateImportPreview, draftRevision int64) error {
	renamed := make(map[SpaceDefinitionRef]bool, len(input.Renames))
	for _, rename := range input.Renames {
		renamed[rename.SpaceDefinitionRef] = true
	}
	mappings := make([]SpaceTemplateSyncMapping, 0, len(preview.Items))
	claims := make([]SpaceDefinitionRef, 0, len(preview.Items))
	for _, item := range preview.Items {
		mapping := SpaceTemplateSyncMapping{SpaceDefinitionRef: item.SpaceDefinitionRef, TargetID: item.TargetID}
		if renamed[item.SpaceDefinitionRef] {
			mapping.TargetKey, mapping.TargetName = item.TargetKey, item.TargetName
		}
		mappings = append(mappings, mapping)
		claims = append(claims, SpaceDefinitionRef{Kind: item.Kind, ID: item.TargetID})
	}
	link := spaceTemplateSyncState{
		SpaceTemplateSyncLink: SpaceTemplateSyncLink{
			ID: uuid.NewString(), SourceSpaceID: preview.SourceSpaceID, TargetSpaceID: targetID,
			SourceTemplateID: preview.SourceTemplateID, AppliedTemplateRevision: preview.SourceTemplateRevision, Selections: input.Selections,
			SourceIndependentDefinitions: preview.SourceIndependentDefinitions,
		},
		TenantID: actor.TenantID, CreatedByMemberID: actor.MemberID,
		InitialTemplateRevision: preview.SourceTemplateRevision, InitialSpaceReleaseRevision: preview.SourceSpaceReleaseRevision,
		AppliedSpaceReleaseRevision: preview.SourceSpaceReleaseRevision, Mappings: mappings,
	}
	if err := insertSpaceTemplateSync(ctx, tx, link, claims); err != nil {
		return err
	}
	data := map[string]any{
		"linkId": link.ID, "sourceSpaceId": link.SourceSpaceID, "sourceTemplateId": link.SourceTemplateID,
		"appliedTemplateRevision": link.AppliedTemplateRevision,
		"draftRevision":           draftRevision, "selections": input.Selections, "mappings": mappings,
	}
	addSpaceTemplateSyncSourceDetails(data, link.SourceIndependentDefinitions, link.AppliedSpaceReleaseRevision)
	return appendSpaceConfigEvent(ctx, tx, actor, targetID, "space.template_sync_linked",
		eventResource{Type: "space_template_sync_link", ID: link.ID}, nil, time.Now().UTC().Truncate(time.Microsecond), data, data)
}

func checkSpaceTemplateSyncDraftEdit(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, input SpaceConfiguration) error {
	owned, err := spaceTemplateSyncClaims(ctx, tx, tenantID, spaceID)
	if err != nil || len(owned) == 0 {
		return err
	}
	current, err := loadSpaceDraft(ctx, tx, tenantID, spaceID)
	if err != nil {
		return err
	}
	oldDefinitions := spaceSyncComponentIndex(spaceImportComponents(current))
	nextDefinitions := spaceSyncComponentIndex(spaceImportComponents(input))
	for ref := range owned {
		if !sameDefinition(oldDefinitions[ref].Definition, nextDefinitions[ref].Definition) {
			return conflict("space_template_sync_definition_locked", "此配置由跨空间同步管理，请先解除同步后再编辑")
		}
	}
	return nil
}

func (s *Store) RunNextSpaceTemplateSync(ctx context.Context) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	candidate, err := nextDueSpaceTemplateSync(ctx, tx)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var claimed bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`,
		"space-template-sync:"+candidate.TenantID+":"+candidate.ID).Scan(&claimed); err != nil || !claimed {
		return false, err
	}
	if err := lockTenantDirectory(ctx, tx, candidate.TenantID, false); err != nil {
		return false, err
	}
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*) = 2 FROM active_spaces WHERE tenant_id = $1 AND id IN ($2, $3)`,
		candidate.TenantID, candidate.SourceSpaceID, candidate.TargetSpaceID).Scan(&active); err != nil || !active {
		return false, err
	}
	if err := lockSpacePair(ctx, tx, candidate.TenantID, candidate.SourceSpaceID, candidate.TargetSpaceID, true); err != nil {
		return false, err
	}
	link, err := loadSpaceTemplateSync(ctx, tx, candidate.TenantID, "", candidate.ID, true)
	if err != nil {
		return false, err
	}
	if !link.due() {
		return false, nil
	}
	if err := advanceSpaceTemplateSync(ctx, tx, link); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func advanceSpaceTemplateSync(ctx context.Context, tx *sql.Tx, link spaceTemplateSyncState) error {
	stored, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND space_id = $3 AND revision = $4`,
		link.TenantID, link.SourceTemplateID, link.SourceSpaceID, link.LatestTemplateRevision))
	if err != nil {
		return err
	}
	contents, err := decodeProjectTemplateSnapshot(ctx, tx, link.TenantID, stored.SpaceID, stored.SpaceReleaseRevision, stored.snapshot)
	if err != nil {
		return err
	}
	target, err := loadSpaceDraft(ctx, tx, link.TenantID, link.TargetSpaceID)
	if err != nil {
		return err
	}
	owners, err := spaceTemplateSyncClaims(ctx, tx, link.TenantID, link.TargetSpaceID)
	if err != nil {
		return err
	}
	owned, reserved := make([]SpaceDefinitionRef, 0, len(owners)), make(map[SpaceDefinitionRef]bool)
	for ref, owner := range owners {
		if owner == link.ID {
			owned = append(owned, ref)
		} else {
			reserved[ref] = true
		}
	}
	next, imported, mappings, claims, err := planSpaceTemplateSync(contents.release.Configuration, target, link.Selections, link.Mappings, owned, reserved)
	actor := Principal{TenantID: link.TenantID, spaceTemplateSyncLinkID: link.ID}
	data := map[string]any{
		"linkId": link.ID, "sourceSpaceId": link.SourceSpaceID, "sourceTemplateId": link.SourceTemplateID,
		"sourceTemplateRevision": link.LatestTemplateRevision, "draftRevision": target.Revision,
	}
	addSpaceTemplateSyncSourceDetails(data, stored.IndependentDefinitions, stored.SpaceReleaseRevision)
	if err != nil {
		var domain *Error
		if !errors.As(err, &domain) {
			return err
		}
		return recordSpaceTemplateSyncIssue(ctx, tx, actor, link, target.Revision, SpaceTemplateImportIssue{Code: domain.Code, Message: domain.Message}, data)
	}
	valid, issue, err := validateSpaceTemplateImport(ctx, tx, link.TenantID, link.TargetSpaceID, target, &next, &imported)
	if err != nil {
		return err
	}
	if !valid {
		return recordSpaceTemplateSyncIssue(ctx, tx, actor, link, target.Revision, *issue, data)
	}
	if !sameDefinition(target, next) {
		var published bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM space_config_releases WHERE tenant_id = $1 AND space_id = $2 AND draft_revision = $3)`,
			link.TenantID, link.TargetSpaceID, target.Revision).Scan(&published); err != nil {
			return err
		}
		next, err = persistSpaceDraft(ctx, tx, link.TenantID, link.TargetSpaceID, next)
		if err != nil {
			return err
		}
		data["draftRevision"] = next.Revision
		if published && issue == nil {
			release, err := insertSpaceConfigRelease(ctx, tx, actor, link.TargetSpaceID, next)
			if err != nil {
				return err
			}
			data["targetSpaceReleaseRevision"] = release.Revision
		}
	}
	link.AppliedTemplateRevision, link.AppliedSpaceReleaseRevision = link.LatestTemplateRevision, stored.SpaceReleaseRevision
	link.Mappings = mappings
	if err := updateSpaceTemplateSyncApplied(ctx, tx, link, claims); err != nil {
		return err
	}
	return appendSpaceConfigEvent(ctx, tx, actor, link.TargetSpaceID, "space.template_sync_applied",
		eventResource{Type: "space_template_sync_link", ID: link.ID, Revision: link.AppliedTemplateRevision},
		nil, time.Now().UTC().Truncate(time.Microsecond), data, data)
}

func addSpaceTemplateSyncSourceDetails(data map[string]any, independent bool, spaceRevision int64) {
	if independent {
		data["sourceIndependentDefinitions"] = true
	} else {
		data["sourceSpaceReleaseRevision"] = spaceRevision
	}
}

func recordSpaceTemplateSyncIssue(ctx context.Context, tx *sql.Tx, actor Principal, link spaceTemplateSyncState, draftRevision int64, issue SpaceTemplateImportIssue, data map[string]any) error {
	if err := updateSpaceTemplateSyncIssue(ctx, tx, link.TenantID, link.ID, link.LatestTemplateRevision, draftRevision, issue); err != nil {
		return err
	}
	data["issueCode"] = issue.Code
	return appendSpaceConfigEvent(ctx, tx, actor, link.TargetSpaceID, "space.template_sync_blocked",
		eventResource{Type: "space_template_sync_link", ID: link.ID, Revision: link.LatestTemplateRevision},
		nil, time.Now().UTC().Truncate(time.Microsecond), data, data)
}
