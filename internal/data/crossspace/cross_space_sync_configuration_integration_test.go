package crossspace_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestCrossSpaceSyncConfigurationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	crossSpace := world.CrossSpace
	sender := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	receiver := testworld.Actor{TenantID: sender.TenantID, MemberID: "zhou"}
	source, err := world.Definition.CreateSpace(ctx, definitionActor(sender), "同步来源空间")
	must(t, err)
	target, err := world.Definition.CreateSpace(ctx, definitionActor(receiver), "同步接收空间")
	must(t, err)
	outside, err := world.Definition.CreateSpace(ctx, definitionActor(sender), "同步第三空间")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(sender), source.ID, receiver.MemberID, "member")
	must(t, err)
	_, err = world.Definition.SetSpaceMember(ctx, definitionActor(receiver), target.ID, sender.MemberID, "member")
	must(t, err)
	sourceDraft := projectfixture.SampleDefinition()
	sourceDraft.Fields = append(sourceDraft.Fields, configmodel.ProjectField{ID: "sender-secret", Key: "sender-secret", Name: "发送方受限字段", Kind: "text"})
	sourceDraft.Types[0].FieldBindings = append(sourceDraft.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: "sender-secret", ReadRoleIDs: []string{"qa"}})
	targetDraft := projectfixture.SampleDefinition()
	targetDraft.Fields = append(targetDraft.Fields,
		configmodel.ProjectField{ID: "incoming-title", Key: "incoming-title", Name: "接收文本", Kind: "text"},
		configmodel.ProjectField{ID: "incoming-tier", Key: "incoming-tier", Name: "接收优先级", Kind: "select",
			Options: []configmodel.Option{{ID: "fast", Label: "快"}, {ID: "standard", Label: "常规"}}},
		configmodel.ProjectField{ID: "receiver-secret", Key: "receiver-secret", Name: "接收方受限字段", Kind: "text"},
	)
	targetDraft.Types[0].FieldBindings = append(targetDraft.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "incoming-title"}, configmodel.ProjectFieldBinding{FieldID: "incoming-tier"},
		configmodel.ProjectFieldBinding{FieldID: "receiver-secret", WriteRoleIDs: []string{"qa"}},
	)
	sourceProject, err := createConfiguredProject(ctx, world.Definition, sender, configmodel.CreateProjectInput{Name: "同步来源项目", SpaceID: source.ID}, sourceDraft)
	must(t, err)
	targetProject, err := createConfiguredProject(ctx, world.Definition, receiver, configmodel.CreateProjectInput{Name: "同步接收项目", SpaceID: target.ID}, targetDraft)
	must(t, err)
	_, err = world.Definition.SetProjectMember(ctx, definitionActor(receiver), targetProject.ID, sender.MemberID, "viewer")
	must(t, err)
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, crossSpaceActor(sender), source.ID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "双向同步关系", ReverseName: "反向同步关系",
		Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: source.ID, ProjectID: sourceProject.ID, TypeID: "bug", WorkflowIDs: []string{"regular"}},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: target.ID, ProjectID: targetProject.ID, TypeID: "bug", WorkflowIDs: []string{"hotfix"}},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, crossSpaceActor(receiver), target.ID, relation.ID, relation.Revision)
	must(t, err)
	// Once the relationship is approved, neither administrator needs membership in the other space.
	must(t, world.Definition.RemoveSpaceMember(ctx, definitionActor(sender), source.ID, receiver.MemberID))
	must(t, world.Definition.RemoveSpaceMember(ctx, definitionActor(receiver), target.ID, sender.MemberID))
	const outbound = crossspacemodel.CrossSpaceSyncSourceToTarget
	const inbound = crossspacemodel.CrossSpaceSyncTargetToSource
	read := func(actor testworld.Actor, spaceID string) []crossspacemodel.CrossSpaceSyncDirection {
		t.Helper()
		states, err := crossSpace.ListCrossSpaceSync(ctx, crossSpaceActor(actor), spaceID, relation.ID)
		must(t, err)
		if len(states) != 2 || states[0].Direction != outbound || states[1].Direction != inbound {
			t.Fatalf("unexpected direction list: %+v", states)
		}
		return states
	}
	fieldIDs := func(fields []crossspacemodel.CrossSpaceSyncField) []string {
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
	_, err = crossSpace.ListCrossSpaceSync(ctx, crossSpaceActor(sender), outside.ID, relation.ID)
	requireDomainError(t, err, http.StatusNotFound, "cross_space_relation_not_found")
	app := installConfigurationTestApp(t, world, sender, "字段联动权限应用")
	_, err = crossSpace.ListCrossSpaceSync(ctx, crossSpaceActor(app), source.ID, relation.ID)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	grant := crossspacemodel.CrossSpaceSyncGrantInput{Enabled: true, WorkflowIDs: []string{"regular"}, FieldIDs: []string{"priority", "evidence"}}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(receiver), target.ID, relation.ID, outbound, grant)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_sync_side_forbidden")
	invalidGrant := grant
	invalidGrant.WorkflowIDs = []string{"hotfix"}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, outbound, invalidGrant)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_grant")
	invalidGrant = grant
	invalidGrant.FieldIDs = []string{"sender-secret"}
	_, err = crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, outbound, invalidGrant)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_grant")
	concurrentCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	type grantResult struct {
		state crossspacemodel.CrossSpaceSyncDirection
		err   error
	}
	start := make(chan struct{})
	results := make(chan grantResult, 2)
	go func() {
		<-start
		state, err := crossSpace.SetCrossSpaceSyncGrant(concurrentCtx, crossSpaceActor(sender), source.ID, relation.ID, outbound, grant)
		results <- grantResult{state, err}
	}()
	go func() {
		<-start
		state, err := crossSpace.SetCrossSpaceSyncGrant(concurrentCtx, crossSpaceActor(receiver), target.ID, relation.ID, inbound, crossspacemodel.CrossSpaceSyncGrantInput{
			Enabled: true, WorkflowIDs: []string{"hotfix"}, FieldIDs: []string{"incoming-title"},
		})
		results <- grantResult{state, err}
	}()
	close(start)
	var forward, reverse crossspacemodel.CrossSpaceSyncDirection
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
	unchanged, err := crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, outbound, grant)
	must(t, err)
	if unchanged.Grant.Revision != forward.Grant.Revision {
		t.Fatal("equivalent grant advanced its revision")
	}
	view := read(receiver, target.ID)
	if len(view[0].SourceFields) != 0 || len(view[0].SourceWorkflows) != 0 || !reflect.DeepEqual(fieldIDs(view[0].Grant.Fields), []string{"evidence", "priority"}) ||
		slices.Contains(fieldIDs(view[0].TargetFields), "receiver-secret") {
		t.Fatalf("receiver view violated the consent boundary: %+v", view)
	}
	priority := crossspacemodel.CrossSpaceSyncFieldMapping{SourceFieldID: "priority", TargetFieldID: "incoming-tier",
		Options: map[string]string{"urgent": "fast", "normal": "standard"}}
	evidence := crossspacemodel.CrossSpaceSyncFieldMapping{SourceFieldID: "evidence", TargetFieldID: "incoming-title"}
	rule := crossspacemodel.CrossSpaceSyncRuleInput{ExpectedGrantRevision: forward.Grant.Revision, Enabled: true, Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{priority, evidence}}
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(sender), source.ID, relation.ID, outbound, rule)
	requireDomainError(t, err, http.StatusForbidden, "cross_space_sync_side_forbidden")
	incomplete := priority
	incomplete.Options = map[string]string{"urgent": "fast"}
	invalidRule := rule
	invalidRule.Mappings = []crossspacemodel.CrossSpaceSyncFieldMapping{incomplete}
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(receiver), target.ID, relation.ID, outbound, invalidRule)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_mappings")
	forward, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(receiver), target.ID, relation.ID, outbound, rule)
	must(t, err)
	if !forward.Effective || forward.Rule.Revision != 1 || len(forward.Rule.Mappings) != 2 {
		t.Fatalf("valid forward rule not activated: %+v", forward)
	}
	if view := read(sender, source.ID); !view[0].Effective || len(view[0].Rule.Mappings) != 0 || len(view[0].TargetFields) != 0 {
		t.Fatalf("sender received target mapping data: %+v", view)
	}
	reverse, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(sender), source.ID, relation.ID, inbound, crossspacemodel.CrossSpaceSyncRuleInput{
		Enabled: true, ExpectedGrantRevision: reverse.Grant.Revision,
		Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{{SourceFieldID: "incoming-title", TargetFieldID: "evidence"}},
	})
	must(t, err)
	if !reverse.Effective || !read(sender, source.ID)[0].Effective {
		t.Fatal("authorizing the reverse direction changed the forward rule")
	}
	grant.FieldIDs = []string{"priority"}
	forward, err = crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, outbound, grant)
	must(t, err)
	if forward.Grant.Revision != 2 || forward.Effective || !forward.Rule.Enabled || !read(sender, source.ID)[1].Effective {
		t.Fatalf("changed consent did not independently stale the forward rule: %+v", forward)
	}
	if got := read(receiver, target.ID)[0].Rule.Mappings; !reflect.DeepEqual(got, []crossspacemodel.CrossSpaceSyncFieldMapping{priority}) {
		t.Fatalf("narrowed consent leaked old source fields via mappings: %+v", got)
	}
	rule.ExpectedRevision = forward.Rule.Revision
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(receiver), target.ID, relation.ID, outbound, rule)
	requireDomainError(t, err, http.StatusConflict, "stale_cross_space_sync_grant_revision")
	rule.ExpectedGrantRevision = forward.Grant.Revision
	_, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(receiver), target.ID, relation.ID, outbound, rule)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cross_space_sync_mappings")
	rule.Mappings = []crossspacemodel.CrossSpaceSyncFieldMapping{priority}
	forward, err = crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(receiver), target.ID, relation.ID, outbound, rule)
	must(t, err)
	if !forward.Effective || forward.Rule.Revision != 2 || forward.Rule.GrantRevision != 2 {
		t.Fatalf("explicit re-enable against the latest grant failed: %+v", forward)
	}
	// A field that became restricted in the published source definition must stop being exportable.
	sourceDraft = readProjectDefinition(t, world, sender, sourceProject.ID)
	for i := range sourceDraft.Types[0].FieldBindings {
		if sourceDraft.Types[0].FieldBindings[i].FieldID == "priority" {
			sourceDraft.Types[0].FieldBindings[i].ReadRoleIDs = []string{"qa"}
		}
	}
	_, err = publishProjectDefinition(ctx, world.Definition, sender, sourceProject.ID, sourceDraft)
	must(t, err)
	view = read(receiver, target.ID)
	if view[0].Grant.Current || view[0].Effective || len(view[0].Grant.Fields) != 0 || len(view[0].Grant.WorkflowIDs) != 0 ||
		len(view[0].Rule.Mappings) != 0 || !view[1].Effective {
		t.Fatalf("publication did not withdraw stale export metadata: %+v", view)
	}
	_, err = crossSpace.RevokeCrossSpaceRelation(ctx, crossSpaceActor(sender), source.ID, relation.ID, relation.Revision)
	must(t, err)
	view = read(receiver, target.ID)
	if view[0].Effective || view[1].Effective || len(view[0].Rule.Mappings) != 0 || len(view[0].Grant.Fields) != 0 ||
		len(view[1].Rule.Mappings) != 0 {
		t.Fatalf("relation revocation did not stop and redact both directions: %+v", view)
	}
	forward, err = crossSpace.SetCrossSpaceSyncGrant(ctx, crossSpaceActor(sender), source.ID, relation.ID, outbound, crossspacemodel.CrossSpaceSyncGrantInput{ExpectedRevision: forward.Grant.Revision})
	must(t, err)
	stopped, err := crossSpace.SetCrossSpaceSyncRule(ctx, crossSpaceActor(receiver), target.ID, relation.ID, outbound, crossspacemodel.CrossSpaceSyncRuleInput{
		ExpectedRevision: forward.Rule.Revision, ExpectedGrantRevision: 1, Mappings: []crossspacemodel.CrossSpaceSyncFieldMapping{priority},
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
	if slices.ContainsFunc(eventmodel.EventCatalog(), func(event eventmodel.EventType) bool {
		return strings.HasPrefix(event.Type, "project.cross_space_sync_")
	}) {
		t.Fatal("internal sync audit was advertised as a public subscription event")
	}
}
