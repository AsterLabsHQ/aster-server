package crossspace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/crossspacekit"
	platformid "ones.local/backend/internal/platform/id"
)

func TestRelationTransitionRollsBackBothEndpointsOnPostgres(t *testing.T) {
	db := openCrossSpaceIntegrationDB(t)
	ctx := t.Context()
	member := crossspacekit.Actor{TenantID: "relation-tenant", MemberID: "relation-member", RequestID: "relation-transaction-test"}
	userID, err := platformid.NewString()
	mustCrossSpaceTest(t, err)
	execCrossSpaceTest(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, member.TenantID)
	execCrossSpaceTest(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, member.MemberID)
	execCrossSpaceTest(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, member.TenantID, member.MemberID, userID)

	source := CrossSpaceRelationEndpoint{SpaceID: "source-space", ProjectID: "source-project", TypeID: "source-type"}
	target := CrossSpaceRelationEndpoint{SpaceID: "target-space", ProjectID: "target-project", TypeID: "target-type"}
	for _, endpoint := range []CrossSpaceRelationEndpoint{source, target} {
		execCrossSpaceTest(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, member.TenantID, endpoint.SpaceID)
		execCrossSpaceTest(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`,
			member.TenantID, endpoint.ProjectID, endpoint.SpaceID)
	}

	const acceptedEvent = "project.cross_space_relation_accepted"
	eventFailure := errors.New("target event rejected")
	failTarget := true
	spaceCheck := func(context.Context, *sql.Tx, actor, string) error { return nil }
	endpointCheck := func(context.Context, *sql.Tx, actor, CrossSpaceRelationEndpoint) error { return nil }
	service := NewService(db, Collaborators{Relations: crossspacekit.RelationCollaborators{
		LockTenantDirectory:         func(context.Context, *sql.Tx, string) error { return nil },
		RequireSpaceAdmin:           spaceCheck,
		RequireSpaceAccess:          spaceCheck,
		RequireEndpointProjectAdmin: endpointCheck,
		RequireProposalTargetRead:   endpointCheck,
		ValidateEndpoint:            endpointCheck,
		LockSpacePair:               func(context.Context, *sql.Tx, string, string, string, bool) error { return nil },
		AppendEvent: func(ctx context.Context, tx *sql.Tx, actor actor, projectID, eventType, resourceType, resourceID string, revision int64, details map[string]any) error {
			var writtenState string
			var writtenRevision int64
			err := tx.QueryRowContext(ctx, `SELECT state,revision FROM cross_space_relations WHERE (tenant_id,id)=($1,$2)`,
				actor.TenantID, resourceID).Scan(&writtenState, &writtenRevision)
			if err != nil {
				return err
			}
			if writtenState != details["state"] || writtenRevision != revision {
				return fmt.Errorf("event saw relationship state %s at revision %d", writtenState, writtenRevision)
			}
			if failTarget && projectID == target.ProjectID && eventType == acceptedEvent {
				return eventFailure
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO audit_events
				(id,tenant_id,project_id,actor_member_id,request_id,event_type,resource_type,resource_id,resource_revision,details)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'{}')`, projectID+"-"+eventType, actor.TenantID, projectID,
				actor.MemberID, actor.RequestID, eventType, resourceType, resourceID, revision)
			return err
		},
	}})

	input := CreateCrossSpaceRelationInput{Name: "Relates to", ReverseName: "Referenced by", Source: source, Target: target}
	proposal, err := service.CreateCrossSpaceRelation(ctx, member, source.SpaceID, input)
	mustCrossSpaceTest(t, err)
	_, err = service.AcceptCrossSpaceRelation(ctx, member, target.SpaceID, proposal.ID, proposal.Revision)
	if !errors.Is(err, eventFailure) {
		t.Fatalf("expected target event failure, got %v", err)
	}
	relations, err := service.CrossSpaceRelations(ctx, member, target.SpaceID)
	mustCrossSpaceTest(t, err)
	if len(relations) != 1 || relations[0].State != crossSpaceRelationPending || relations[0].Revision != proposal.Revision {
		t.Fatalf("failed transition changed the relation: %+v", relations)
	}
	var acceptedAudits int
	mustCrossSpaceTest(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE resource_id=$1 AND event_type=$2`,
		proposal.ID, acceptedEvent).Scan(&acceptedAudits))
	if acceptedAudits != 0 {
		t.Fatalf("failed transition left %d acceptance events", acceptedAudits)
	}

	failTarget = false
	accepted, err := service.AcceptCrossSpaceRelation(ctx, member, target.SpaceID, proposal.ID, proposal.Revision)
	mustCrossSpaceTest(t, err)
	if accepted.State != crossSpaceRelationActive || accepted.Revision != proposal.Revision+1 {
		t.Fatalf("unexpected accepted relation: %+v", accepted)
	}
	mustCrossSpaceTest(t, db.QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE resource_id=$1 AND event_type=$2`,
		proposal.ID, acceptedEvent).Scan(&acceptedAudits))
	if acceptedAudits != 2 {
		t.Fatalf("successful transition wrote %d acceptance events, want 2", acceptedAudits)
	}
}

func openCrossSpaceIntegrationDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable CrossSpace PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	mustCrossSpaceTest(t, err)
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })
	id, err := platformid.NewString()
	mustCrossSpaceTest(t, err)
	schema := pgx.Identifier{"ones_crossspace_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execCrossSpaceTest(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated cross-space schema: %v", err)
		}
	})
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	baseline, err := os.ReadFile(filepath.Join("..", "..", "platform", "schema", "migrations", "0001_baseline.sql"))
	mustCrossSpaceTest(t, err)
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	mustCrossSpaceTest(t, err)
	defer tx.Rollback()
	// Serialize extension setup with the other PostgreSQL fixtures.
	_, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(49464612282)`)
	mustCrossSpaceTest(t, err)
	_, err = tx.ExecContext(ctx, `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	mustCrossSpaceTest(t, err)
	_, err = tx.ExecContext(ctx, string(baseline))
	mustCrossSpaceTest(t, err)
	mustCrossSpaceTest(t, tx.Commit())
	return db
}

func execCrossSpaceTest(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustCrossSpaceTest(t, err)
}

func mustCrossSpaceTest(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
