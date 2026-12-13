package definition_test

import (
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
)

func TestSpaceBusinessLineDirectoryAndNodeGrantsInDomainOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openDefinitionTestDB(t)
	const tenant = "business-line-tenant"
	execDefinition(t, db, `INSERT INTO tenants (id, name, slug) VALUES ($1, $1, $1)`, tenant)
	admin := seedDefinitionMember(t, db, tenant, "business-line-admin")
	target := seedDefinitionMember(t, db, tenant, "business-line-target")
	service := definition.NewService(platformdb.NewTxManager(db))
	space, err := service.CreateSpace(ctx, admin, "Delivery")
	mustDefinition(t, err)

	initial := definitionbiz.ReplaceBusinessLineDirectoryInput{Items: []definitionbiz.BusinessLineDefinition{
		{ID: "child", Name: "Child", ParentID: "root", Active: true},
		{ID: "root", Name: "Root", Active: false},
	}}
	dir, err := service.ReplaceSpaceBusinessLines(ctx, admin, space.ID, initial)
	mustDefinition(t, err)
	if dir.Revision != 1 || len(dir.Items) != 2 || dir.Items[0].ID != "root" || dir.Items[1].ID != "child" || dir.Items[1].EffectiveActive {
		t.Fatalf("incorrect directory hierarchy or inherited activity: %+v", dir)
	}

	before, err := service.SpaceBusinessLineNodeGrants(ctx, admin, space.ID, "root")
	mustDefinition(t, err)
	if before.Revision != 0 || len(before.Candidates) != 2 {
		t.Fatalf("unexpected initial node grant roster: %+v", before)
	}
	grant := definitionbiz.BusinessLineNodeGrant{MemberID: target.MemberID(), Role: "super_admin", IncludeDescendants: true}
	roster := definitionbiz.ReplaceBusinessLineNodeGrantsInput{Grants: []definitionbiz.BusinessLineNodeGrant{grant}}
	grants, err := service.ReplaceSpaceBusinessLineNodeGrants(ctx, admin, space.ID, "root", roster)
	mustDefinition(t, err)
	if grants.Revision != 1 || !reflect.DeepEqual(grants.Grants, roster.Grants) {
		t.Fatalf("unexpected saved node grants: %+v", grants)
	}
	_, err = service.ReplaceSpaceBusinessLineNodeGrants(ctx, admin, space.ID, "root", roster)
	if !errs.HasCode(err, "stale_business_line_node_grants_revision") {
		t.Fatalf("stale grant revision returned %v", err)
	}
	roster.Revision = grants.Revision
	roster.Grants = []definitionbiz.BusinessLineNodeGrant{{MemberID: "missing", Role: "admin"}}
	_, err = service.ReplaceSpaceBusinessLineNodeGrants(ctx, admin, space.ID, "root", roster)
	if !errs.HasCode(err, "invalid_business_line_node_grants") {
		t.Fatalf("missing grant member returned %v", err)
	}
	after, err := service.SpaceBusinessLineNodeGrants(ctx, admin, space.ID, "root")
	mustDefinition(t, err)
	if after.Revision != grants.Revision || !reflect.DeepEqual(after.Grants, grants.Grants) {
		t.Fatalf("rejected updates changed the grant roster: %+v", after)
	}
}

func TestProjectBusinessLinesRejectsMismatchedInstallationBearer(t *testing.T) {
	subject, err := authz.NewInstallationSubject("tenant-a", "application-a", "installation-a")
	mustDefinition(t, err)
	other, err := authz.NewInstallationSubject("tenant-b", "application-b", "installation-b")
	mustDefinition(t, err)
	bearer, err := authz.NewInstallationBearer(other, [32]byte{1})
	mustDefinition(t, err)
	service := definition.NewService(nil)
	_, err = service.ProjectBusinessLines(t.Context(), definitionbiz.Actor{Subject: subject, Bearer: bearer}, "project-a")
	if !errs.HasCode(err, "invalid_token") {
		t.Fatalf("mismatched bearer reached project authorization: %v", err)
	}
}
