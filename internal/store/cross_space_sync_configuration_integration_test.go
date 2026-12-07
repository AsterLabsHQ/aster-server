package store_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/store"
)

func TestCrossSpaceSyncConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.AttachCrossSpaceForTest(newIdentityStoreForTest(db))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	sender := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	receiver := store.Principal{TenantID: sender.TenantID, MemberID: "zhou"}
	source, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(sender), "同步来源空间")
	must(t, err)
	target, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(receiver), "同步接收空间")
	must(t, err)
	outside, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(sender), "同步第三空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(sender), source.ID, receiver.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(receiver), target.ID, sender.MemberID, "member")
	must(t, err)
	sourceDraft := sampleProjectDefinition()
	sourceDraft.Revision = 1
	sourceDraft.Fields = append(sourceDraft.Fields, store.ProjectField{ID: "sender-secret", Key: "sender-secret", Name: "发送方受限字段", Kind: "text"})
	sourceDraft.Types[0].FieldBindings = append(sourceDraft.Types[0].FieldBindings, store.ProjectFieldBinding{FieldID: "sender-secret", ReadRoleIDs: []string{"qa"}})
	sourceRelease := publishDefinitionFixture(t, repo, sender, source.ID, sourceDraft)
	targetDraft := sampleProjectDefinition()
	targetDraft.Revision = 1
	targetDraft.Fields = append(targetDraft.Fields,
		store.ProjectField{ID: "incoming-title", Key: "incoming-title", Name: "接收文本", Kind: "text"},
		store.ProjectField{ID: "incoming-tier", Key: "incoming-tier", Name: "接收优先级", Kind: "select",
			Options: []store.Option{{ID: "fast", Label: "快"}, {ID: "standard", Label: "常规"}}},
		store.ProjectField{ID: "receiver-secret", Key: "receiver-secret", Name: "接收方受限字段", Kind: "text"},
	)
	targetDraft.Types[0].FieldBindings = append(targetDraft.Types[0].FieldBindings,
		store.ProjectFieldBinding{FieldID: "incoming-title"}, store.ProjectFieldBinding{FieldID: "incoming-tier"},
		store.ProjectFieldBinding{FieldID: "receiver-secret", WriteRoleIDs: []string{"qa"}},
	)
	targetRelease := publishDefinitionFixture(t, repo, receiver, target.ID, targetDraft)
	sourceProject, err := createProjectFromDefinition(ctx, repo, sender, store.CreateProjectInput{Name: "同步来源项目", SpaceID: source.ID}, sourceRelease.Revision)
	must(t, err)
	targetProject, err := createProjectFromDefinition(ctx, repo, receiver, store.CreateProjectInput{Name: "同步接收项目", SpaceID: target.ID}, targetRelease.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(receiver), targetProject.ID, sender.MemberID, "viewer")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(sender), source.ID, store.CreateCrossSpaceRelationInput{
		Name: "双向同步关系", ReverseName: "反向同步关系",
		Source: store.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: sourceProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: target.ID, ProjectID: targetProject.ID, TypeID: "bug", WorkflowIDs: []string{"hotfix"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, relation.Revision)
	must(t, err)
	// Once the relationship is approved, neither administrator needs membership in the other space.
	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(sender), source.ID, receiver.MemberID))
	must(t, definitionServiceForTest(repo).RemoveSpaceMember(ctx, definitionActorForTest(receiver), target.ID, sender.MemberID))
	const outbound = store.CrossSpaceSyncSourceToTarget
	const inbound = store.CrossSpaceSyncTargetToSource
	read := func(actor store.Principal, spaceID string) []store.CrossSpaceSyncDirection {
		t.Helper()
		states, err := crossSpace.ListCrossSpaceSync(ctx, store.CrossSpaceActorForTest(actor), spaceID, relation.ID)
		must(t, err)
		if len(states) != 2 || states[0].Direction != outbound || states[1].Direction != inbound {
			t.Fatalf("unexpected direction list: %+v", states)
		}
		return states
	}
	fieldIDs := func(fields []store.CrossSpaceSyncField) []string {
		var ids []string
		for _, field := range fields {
			ids = append(ids, field.ID)
		}
		return ids
	}
	initial := read(sender, source.ID)
	if initial[0].Grant.Revision != 0 || initial[0].Rule.Revision != 0 || initial[0].Effective || initial[1].Effective ||
		len(initial[0].TargetFields) != 0 || !reflect.DeepEqual(fieldIDs(initial[0].SourceFields), []string{"priority", "evidence"}) ||
		len(initial[0].SourceWorkflows) != 1 || initial[0].SourceWorkflows[0].ID != "regular" {
		t.Fatalf("sender initial catalogue leaked data or ignored relation workflow scope: %+v", initial)
	}
	_, err = crossSpace.ListCrossSpaceSync(ctx, store.CrossSpaceActorForTest(sender), outside.ID, relation.ID)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_not_found")
	app := installConfigurationTestApp(t, repo, sender, "字段联动权限应用")
	_, err = crossSpace.ListCrossSpaceSync(ctx, store.CrossSpaceActorForTest(app), source.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	grant := store.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"priority", "evidence"}}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, outbound, grant)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_sync_side_forbidden")
	invalidGrant := grant
	invalidGrant.WorkflowIDs = []string{"hotfix"}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, outbound, invalidGrant)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_grant")
	invalidGrant = grant
	invalidGrant.FieldIDs = []string{"sender-secret"}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, outbound, invalidGrant)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_grant")
	concurrentCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	type grantResult struct {
		state store.CrossSpaceSyncDirection
		err   error
	}
	start := make(chan struct{})
	results := make(chan grantResult, 2)
	go func() {
		<-start
		state, err := crossSpace.SetCrossSpaceSyncGrant(concurrentCtx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, outbound, grant)
		results <- grantResult{state, err}
	}()
	go func() {
		<-start
		state, err := crossSpace.SetCrossSpaceSyncGrant(concurrentCtx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, inbound, store.CrossSpaceSyncGrantInput{
			Enabled: true, WorkflowIDs: []string{"hotfix"}, FieldIDs: []string{"incoming-title"},
		})
		results <- grantResult{state, err}
	}()
	close(start)
	var forward, reverse store.CrossSpaceSyncDirection
	for range 2 {
		select {
		case result := <-results:
			must(t, result.err)
			if result.state.Direction == outbound {
				forward = result.state
			} else {
				reverse = result.state
			}
		case <-concurrentCtx.Done():
			t.Fatal("opposite-space synchronization updates did not finish")
		}
	}
	if reverse.Grant.Revision != 1 || !reverse.Grant.Current {
		t.Fatalf("unexpected reverse consent: %+v", reverse)
	}
	if forward.Grant.Revision != 1 || !forward.Grant.Current || forward.Effective || len(forward.TargetFields) != 0 {
		t.Fatalf("unexpected forward consent: %+v", forward)
	}
	grant.ExpectedRevision, grant.FieldIDs = forward.Grant.Revision, []string{"evidence", "priority"}
	unchanged, err := crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, outbound, grant)
	must(t, err)
	if unchanged.Grant.Revision != forward.Grant.Revision {
		t.Fatal("equivalent grant advanced its revision")
	}
	view := read(receiver, target.ID)
	if len(view[0].SourceFields) != 0 || len(view[0].SourceWorkflows) != 0 || !reflect.DeepEqual(fieldIDs(view[0].Grant.Fields), []string{"evidence", "priority"}) ||
		slices.Contains(fieldIDs(view[0].TargetFields), "receiver-secret") {
		t.Fatalf("receiver view violated the consent boundary: %+v", view)
	}
	priority := store.CrossSpaceSyncFieldMapping{SourceFieldID: "priority", TargetFieldID: "incoming-tier",
		Options: map[string]string{"urgent": "fast", "normal": "standard"}}
	evidence := store.CrossSpaceSyncFieldMapping{SourceFieldID: "evidence", TargetFieldID: "incoming-title"}
	rule := store.CrossSpaceSyncRuleInput{ExpectedGrantRevision: forward.Grant.Revision, Enabled: true, Mappings: []store.CrossSpaceSyncFieldMapping{priority, evidence}}
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, outbound, rule)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_sync_side_forbidden")
	incomplete := priority
	incomplete.Options = map[string]string{"urgent": "fast"}
	invalidRule := rule
	invalidRule.Mappings = []store.CrossSpaceSyncFieldMapping{incomplete}
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, outbound, invalidRule)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_mappings")
	forward, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, outbound, rule)
	must(t, err)
	if !forward.Effective || forward.Rule.Revision != 1 || len(forward.Rule.Mappings) != 2 {
		t.Fatalf("valid forward rule not activated: %+v", forward)
	}
	if view := read(sender, source.ID); !view[0].Effective || len(view[0].Rule.Mappings) != 0 || len(view[0].TargetFields) != 0 {
		t.Fatalf("sender received target mapping data: %+v", view)
	}
	reverse, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, inbound, store.CrossSpaceSyncRuleInput{
		Enabled: true, ExpectedGrantRevision: reverse.Grant.Revision,
		Mappings: []store.CrossSpaceSyncFieldMapping{{SourceFieldID: "incoming-title", TargetFieldID: "evidence"}},
	})
	must(t, err)
	if !reverse.Effective || !read(sender, source.ID)[0].Effective {
		t.Fatal("authorizing the reverse direction changed the forward rule")
	}
	grant.FieldIDs = []string{"priority"}
	forward, err = crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, outbound, grant)
	must(t, err)
	if forward.Grant.Revision != 2 || forward.Effective || !forward.Rule.Enabled || !read(sender, source.ID)[1].Effective {
		t.Fatalf("changed consent did not independently stale the forward rule: %+v", forward)
	}
	if got := read(receiver, target.ID)[0].Rule.Mappings; !reflect.DeepEqual(got, []store.CrossSpaceSyncFieldMapping{priority}) {
		t.Fatalf("narrowed consent leaked old source fields via mappings: %+v", got)
	}
	rule.ExpectedRevision = forward.Rule.Revision
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, outbound, rule)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_sync_grant_revision")
	rule.ExpectedGrantRevision = forward.Grant.Revision
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, outbound, rule)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_mappings")
	rule.Mappings = []store.CrossSpaceSyncFieldMapping{priority}
	forward, err = crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, outbound, rule)
	must(t, err)
	if !forward.Effective || forward.Rule.Revision != 2 || forward.Rule.GrantRevision != 2 {
		t.Fatalf("explicit re-enable against the latest grant failed: %+v", forward)
	}
	// A field that became restricted in the published source definition must stop being exportable.
	sourceDraft, err = definitionFixtureDraft(ctx, repo, sender, source.ID)
	must(t, err)
	for i := range sourceDraft.Types[0].FieldBindings {
		if sourceDraft.Types[0].FieldBindings[i].FieldID == "priority" {
			sourceDraft.Types[0].FieldBindings[i].ReadRoleIDs = []string{"qa"}
		}
	}
	publishToProject(t, repo, sender, sourceProject, sourceDraft)
	view = read(receiver, target.ID)
	if view[0].Grant.Current || view[0].Effective || len(view[0].Grant.Fields) != 0 || len(view[0].Grant.WorkflowIDs) != 0 ||
		len(view[0].Rule.Mappings) != 0 || !view[1].Effective {
		t.Fatalf("publication did not withdraw stale export metadata: %+v", view)
	}
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, relation.Revision)
	must(t, err)
	view = read(receiver, target.ID)
	if view[0].Effective || view[1].Effective || len(view[0].Rule.Mappings) != 0 || len(view[0].Grant.Fields) != 0 ||
		len(view[1].Rule.Mappings) != 0 {
		t.Fatalf("relation revocation did not stop and redact both directions: %+v", view)
	}
	forward, err = crossSpace.SetCrossSpaceSyncGrant(ctx, store.CrossSpaceActorForTest(sender), source.ID, relation.ID, outbound, store.CrossSpaceSyncGrantInput{ExpectedRevision: forward.Grant.Revision})
	must(t, err)
	stopped, err := crossSpace.SetCrossSpaceSyncRule(ctx, store.CrossSpaceActorForTest(receiver), target.ID, relation.ID, outbound, store.CrossSpaceSyncRuleInput{
		ExpectedRevision: forward.Rule.Revision, ExpectedGrantRevision: 1, Mappings: []store.CrossSpaceSyncFieldMapping{priority},
	})
	must(t, err)
	if stopped.Grant.Enabled || stopped.Rule.Enabled || len(stopped.Rule.Mappings) != 0 {
		t.Fatalf("revoked direction could not be stopped without deleting history: %+v", stopped)
	}
	var storedMappings, auditCount, unsafe int
	must(t, db.QueryRowContext(ctx, `SELECT jsonb_array_length(rule_mappings) FROM cross_space_sync_directions
		WHERE (tenant_id, relation_id, direction) = ($1, $2, $3)`, sender.TenantID, relation.ID, outbound).Scan(&storedMappings))
	if storedMappings != 1 {
		t.Fatal("redacting a revoked rule deleted its stored configuration")
	}
	must(t, db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE details ?| ARRAY['fields','fieldIds','workflowIds','mappings','options','sourceFieldId','targetFieldId'])
		FROM audit_events WHERE tenant_id = $1 AND event_type LIKE 'project.cross_space_sync_%' AND details->>'relationId' = $2`, sender.TenantID, relation.ID).Scan(&auditCount, &unsafe))
	if auditCount != 16 || unsafe != 0 {
		t.Fatalf("expected two redacted audit entries for each of eight changes: count=%d unsafe=%d", auditCount, unsafe)
	}
	if slices.ContainsFunc(eventkit.EventCatalog(), func(event eventkit.EventType) bool { return strings.HasPrefix(event.Type, "project.cross_space_sync_") }) {
		t.Fatal("internal sync audit was advertised as a public subscription event")
	}
}
