package review_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/review"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	platformid "ones.local/backend/internal/platform/id"
	"ones.local/backend/internal/reviewkit"
	"ones.local/backend/internal/testworld/reviewfixture"
)

func TestReviewDomainLifecycleGatesAndNonInterferenceOnPostgres(t *testing.T) {
	db := openReviewTestDB(t)
	ctx := t.Context()

	const (
		tenantID   = "review-domain-tenant"
		spaceID    = "space-1"
		projectID  = "proj-1"
		adminID    = "admin"
		viewerID   = "viewer"
		sourceType = "requirement"
		issueType  = "issue"
		elemType   = "element"
		relID      = "rel-issue"
		sourceFlow = "review-flow"
		issueFlow  = "issue-flow"
	)

	execReviewFixture(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenantID)
	execReviewFixture(t, db, `INSERT INTO spaces (tenant_id,id,name) VALUES ($1,$2,$2)`, tenantID, spaceID)
	execReviewFixture(t, db, `INSERT INTO projects (tenant_id,id,name,space_id) VALUES ($1,$2,$2,$3)`, tenantID, projectID, spaceID)
	for _, memberID := range []string{adminID, viewerID} {
		userID, err := platformid.NewString()
		mustReviewFixture(t, err)
		execReviewFixture(t, db, `INSERT INTO users (id,name) VALUES ($1,$2)`, userID, memberID)
		execReviewFixture(t, db, `INSERT INTO tenant_members (tenant_id,id,user_id,name) VALUES ($1,$2,$3,$2)`, tenantID, memberID, userID)
	}
	execReviewFixture(t, db, `INSERT INTO project_members (tenant_id,project_id,member_id,role) VALUES ($1,$2,$3,'admin'),($1,$2,$4,'viewer')`, tenantID, projectID, adminID, viewerID)
	execReviewFixture(t, db, `INSERT INTO project_config_revisions (tenant_id,project_id,revision,snapshot,definition) VALUES ($1,$2,1,'{}'::jsonb,'{}'::jsonb)`, tenantID, projectID)
	execReviewFixture(t, db, `UPDATE projects SET current_config_revision=1 WHERE (tenant_id,id)=($1,$2)`, tenantID, projectID)
	execReviewFixture(t, db, `INSERT INTO entity_types (tenant_id,project_id,id,key,name,visibility) VALUES
		($1,$2,$3,$3,'Requirement','project'),
		($1,$2,$4,$4,'Issue','participants'),
		($1,$2,$5,$5,'Element','project')`, tenantID, projectID, sourceType, issueType, elemType)
	execReviewFixture(t, db, `INSERT INTO relation_defs (tenant_id,project_id,id,name,reverse_name,source_type_id,target_type_id)
		VALUES ($1,$2,$3,'Issues','Source',$4,$5)`, tenantID, projectID, relID, issueType, sourceType)

	sourceFlowSnap := `{"statuses":[{"id":"todo","name":"Todo","category":"todo"},{"id":"in_progress","name":"Active","category":"in_progress"},{"id":"done","name":"Done","category":"done"}],"nodeFlow":{"startNodeId":"review","inProgressStatusId":"in_progress","completedStatusId":"done","nodes":[{"id":"review","name":"Review","completion":"any"},{"id":"assessment","name":"Assessment","completion":"any"}]}}`
	issueFlowSnap := `{"statuses":[{"id":"open","name":"Open","category":"todo"},{"id":"closed","name":"Closed","category":"done"}]}`
	execReviewFixture(t, db, `INSERT INTO project_record_flows (tenant_id,project_id,config_revision,type_id,flow_key,snapshot) VALUES
		($1,$2,1,$3,$4,$5::jsonb),
		($1,$2,1,$6,$7,$8::jsonb),
		($1,$2,1,$9,$7,$8::jsonb)`,
		tenantID, projectID, sourceType, sourceFlow, sourceFlowSnap, issueType, issueFlow, issueFlowSnap, elemType)

	sourceID, err := platformid.NewString()
	mustReviewFixture(t, err)
	deliverableID, err := platformid.NewString()
	mustReviewFixture(t, err)
	execReviewFixture(t, db, `INSERT INTO records (tenant_id,project_id,id,type_id,title,status,revision,config_revision,flow_key,created_by_member_id)
		VALUES ($1,$2,$3,$4,'Review target','in_progress',1,1,$5,$6),
		       ($1,$2,$7,$8,'Checklist element','open',1,1,$9,$6)`,
		tenantID, projectID, sourceID, sourceType, sourceFlow, adminID, deliverableID, elemType, issueFlow)
	execReviewFixture(t, db, `INSERT INTO record_node_attempts (tenant_id,project_id,record_id,node_id,attempt,snapshot)
		VALUES ($1,$2,$3,'review',1,'{"nodeId":"review","attempt":1,"state":"active"}'::jsonb)`, tenantID, projectID, sourceID)
	execReviewFixture(t, db, `INSERT INTO record_plan_generated_deliverables
		(tenant_id,project_id,source_id,source_node_id,source_workflow_id,source_workflow_epoch,binding_id,source_config_revision,deliverable_id,element_key,trimmable,binding_state)
		VALUES ($1,$2,$3,'review',$4,0,'checklist-slot',1,$5,'checklist',true,'attached')`,
		tenantID, projectID, sourceID, sourceFlow, deliverableID)

	adminSubject, err := authz.NewMemberSubject(tenantID, adminID)
	mustReviewFixture(t, err)
	viewerSubject, err := authz.NewMemberSubject(tenantID, viewerID)
	mustReviewFixture(t, err)
	adminActor := review.Actor{Subject: adminSubject, RequestID: "review-req-1"}
	viewerActor := review.Actor{Subject: viewerSubject, RequestID: "review-req-2"}

	currentStamp := func(purpose review.RevisionPurpose) review.RecordNodeRevision {
		var stamp string
		err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT stamp::text FROM record_node_review_stamps
			WHERE (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose)=($1,$2,$3,'review',1,$4,$5)), 'initial')`,
			tenantID, projectID, sourceID, adminID, purpose).Scan(&stamp)
		mustReviewFixture(t, err)
		sum := sha256.Sum256([]byte(string(purpose) + ":" + stamp))
		return review.RecordNodeRevision(fmt.Sprintf("%x", sum))
	}

	var trimmedEvents, addedEvents, raisedEvents []string
	var createdDeliverableID string
	var trimFailure, issueFailure error
	svc := reviewfixture.New(db, review.Collaborators{
		NormalizeTitle:     func(v string) (string, error) { return strings.TrimSpace(v), nil },
		NormalizeAssignees: func(ids []string) ([]string, error) { return ids, nil },
		BeginCompleteReviewNodeWrite: func(ctx context.Context, tx *sql.Tx, actor review.Actor, projID, recID, nodeID string, attempt int, purpose review.RevisionPurpose) (reviewkit.ReviewNodeWriteScope, error) {
			return reviewkit.ReviewNodeWriteScope{
				SourceID: recID, SourceTypeID: sourceType, SourceWorkflowID: sourceFlow,
				FlowConfigRevision: 1, WorkflowEpoch: 0, MemberID: actor.MemberID(), Admin: true,
				RequireRecordVisibility: func(context.Context, string, bool) error { return nil },
				CheckRecordVisibility:   func(context.Context, string, bool) error { return nil },
				RequireReviewRevision: func(_ context.Context, expected review.RecordNodeRevision) error {
					var stamp string
					if err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT stamp::text FROM record_node_review_stamps
						WHERE (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose)=($1,$2,$3,$4,$5,$6,$7)), 'initial')`,
						actor.TenantID(), projID, recID, nodeID, attempt, actor.MemberID(), purpose).Scan(&stamp); err != nil {
						return err
					}
					sum := sha256.Sum256([]byte(string(purpose) + ":" + stamp))
					if review.RecordNodeRevision(fmt.Sprintf("%x", sum)) != expected {
						return errs.Conflict("stale_revision", "stale revision")
					}
					return nil
				},
				PrepareTrimDeliverable: func(_ context.Context, id string) (reviewkit.PreparedReviewElementTrim, error) {
					return reviewkit.PreparedReviewElementTrim{
						TrimBinding: func(ctx context.Context) error {
							_, err := tx.ExecContext(ctx, `UPDATE record_plan_generated_deliverables SET binding_state='trimmed',trimmed_node_attempt=$4
								WHERE (tenant_id,project_id,deliverable_id)=($1,$2,$3)`, actor.TenantID(), projID, id, attempt)
							return err
						},
						DeleteDeliverable: func(context.Context) error { return trimFailure },
					}, nil
				},
				PrepareAddReviewElement: func(_ context.Context, elementKey string) (reviewkit.PreparedReviewElementAdd, error) {
					return reviewkit.PreparedReviewElementAdd{
						CreateDeliverable: func(ctx context.Context) (string, error) {
							childID, err := platformid.NewString()
							if err != nil {
								return "", err
							}
							createdDeliverableID = childID
							if _, err := tx.ExecContext(ctx, `INSERT INTO records (tenant_id,project_id,id,type_id,title,status,revision,config_revision,flow_key,created_by_member_id)
								VALUES ($1,$2,$3,$4,$5,'open',1,1,$6,$7)`,
								actor.TenantID(), projID, childID, elemType, "Added "+elementKey, issueFlow, actor.MemberID()); err != nil {
								return "", err
							}
							_, err = tx.ExecContext(ctx, `INSERT INTO record_plan_generated_deliverables
								(tenant_id,project_id,source_id,source_node_id,source_workflow_id,source_workflow_epoch,binding_id,source_config_revision,deliverable_id,element_key,trimmable,binding_state)
								VALUES ($1,$2,$3,$4,$5,0,$6,1,$7,$8,true,'attached')`,
								actor.TenantID(), projID, recID, nodeID, sourceFlow, elementKey+"-slot", childID, elementKey)
							return childID, err
						},
					}, nil
				},
				FinalizeReviewElementWrite: func(_ context.Context, eventType, id string) (json.RawMessage, error) {
					if strings.HasSuffix(eventType, "trimmed") {
						trimmedEvents = append(trimmedEvents, id)
					} else {
						addedEvents = append(addedEvents, id)
					}
					return json.RawMessage(`{"recordId":"` + recID + `","state":"active"}`), nil
				},
			}, nil
		},
		BeginReviewIssueWrite: func(ctx context.Context, tx *sql.Tx, actor review.Actor, projID, recID, nodeID string, attempt int) (reviewkit.ReviewNodeWriteScope, error) {
			readStamp := func() (review.RecordNodeRevision, error) {
				var stamp string
				err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT stamp::text FROM record_node_review_stamps
					WHERE (tenant_id,project_id,record_id,node_id,attempt,member_id,purpose)=($1,$2,$3,$4,$5,$6,$7)), 'initial')`,
					actor.TenantID(), projID, recID, nodeID, attempt, actor.MemberID(), review.RevisionPurposeIssue).Scan(&stamp)
				if err != nil {
					return "", err
				}
				sum := sha256.Sum256([]byte(string(review.RevisionPurposeIssue) + ":" + stamp))
				return review.RecordNodeRevision(fmt.Sprintf("%x", sum)), nil
			}
			return reviewkit.ReviewNodeWriteScope{
				SourceID: recID, SourceTypeID: sourceType, SourceWorkflowID: sourceFlow,
				FlowConfigRevision: 1, WorkflowEpoch: 0, MemberID: actor.MemberID(), Admin: true,
				IssueConfig:             &reviewkit.ReviewIssueConfig{TypeID: issueType, RelationID: relID},
				RequireRecordVisibility: func(context.Context, string, bool) error { return nil },
				RequireReviewRevision: func(_ context.Context, expected review.RecordNodeRevision) error {
					got, err := readStamp()
					if err != nil {
						return err
					}
					if got != expected {
						return errs.Conflict("stale_revision", "stale revision")
					}
					return nil
				},
				CurrentReviewRevision: func(context.Context) (review.RecordNodeRevision, error) { return readStamp() },
				PrepareIssueRecord: func(_ context.Context, input reviewkit.CreateIssueRecordInput) (reviewkit.PreparedReviewIssueRecord, error) {
					if input.Direction != "forward" {
						return reviewkit.PreparedReviewIssueRecord{}, fmt.Errorf("expected forward direction, got %q", input.Direction)
					}
					var issueID string
					return reviewkit.PreparedReviewIssueRecord{
						StageRecordAndLinks: func(ctx context.Context) (string, error) {
							var err error
							issueID, err = platformid.NewString()
							if err != nil {
								return "", err
							}
							if _, err := tx.ExecContext(ctx, `INSERT INTO records (tenant_id,project_id,id,type_id,title,status,revision,config_revision,flow_key,created_by_member_id)
								VALUES ($1,$2,$3,$4,$5,'open',1,1,$6,$7)`,
								actor.TenantID(), projID, issueID, input.TypeID, input.Title, issueFlow, actor.MemberID()); err != nil {
								return "", err
							}
							for _, assignee := range input.AssigneeIDs {
								if _, err := tx.ExecContext(ctx, `INSERT INTO record_assignees (tenant_id,project_id,record_id,member_id) VALUES ($1,$2,$3,$4)`,
									actor.TenantID(), projID, issueID, assignee); err != nil {
									return "", err
								}
							}
							return issueID, nil
						},
						FinishAndEmitEvent: func(_ context.Context) error {
							if issueFailure != nil {
								return issueFailure
							}
							raisedEvents = append(raisedEvents, issueID)
							return nil
						},
					}, nil
				},
			}, nil
		},
		AuthorizeReviewIssueRead: func(_ context.Context, _ *sql.Tx, actor review.Actor, _, _ string) (reviewkit.ReviewIssueReadScope, error) {
			return reviewkit.ReviewIssueReadScope{
				MemberID: actor.MemberID(),
				Admin:    actor.MemberID() == adminID,
				LoadCurrentNodeJSON: func(context.Context, string) ([]byte, error) {
					return []byte(`{"id":"review","restricted":false}`), nil
				},
				CanReadNodeJSON: func(context.Context, []byte) (bool, error) { return true, nil },
			}, nil
		},
	})

	// 1. Add and trim review elements, verifying stamp consumption and stale-revision conflict.
	initialAddRev := currentStamp(review.RevisionPurposeAdd)
	addedRaw, err := svc.AddRecordReviewElement(ctx, adminActor, projectID, sourceID, "review", review.AddRecordReviewElementInput{
		Revision: initialAddRev, Attempt: 1, ElementKey: "supplement",
	})
	mustReviewFixture(t, err)
	if !strings.Contains(string(addedRaw), sourceID) || len(addedEvents) != 1 || createdDeliverableID == "" {
		t.Fatalf("unexpected add result: raw=%s events=%v", addedRaw, addedEvents)
	}
	if _, err := svc.AddRecordReviewElement(ctx, adminActor, projectID, sourceID, "review", review.AddRecordReviewElementInput{
		Revision: initialAddRev, Attempt: 1, ElementKey: "other",
	}); !errs.HasCode(err, "stale_revision") {
		t.Fatalf("reusing consumed add stamp should conflict, got %v", err)
	}
	if _, err := svc.AddRecordReviewElement(ctx, adminActor, projectID, sourceID, "review", review.AddRecordReviewElementInput{
		Revision: currentStamp(review.RevisionPurposeAdd), Attempt: 1, ElementKey: "supplement",
	}); !errs.HasCode(err, "review_element_already_generated") {
		t.Fatalf("duplicate element key should conflict, got %v", err)
	}

	trimRev := currentStamp(review.RevisionPurposeTrim)
	trimInput := review.TrimRecordReviewElementInput{
		Revision: trimRev, Attempt: 1, DeliverableID: createdDeliverableID,
	}
	trimFailure = errors.New("deliverable cleanup failed")
	if _, err := svc.TrimRecordReviewElement(ctx, adminActor, projectID, sourceID, "review", trimInput); !errors.Is(err, trimFailure) {
		t.Fatalf("trim should return the cleanup failure, got %v", err)
	}
	var bindingState string
	mustReviewFixture(t, db.QueryRowContext(ctx, `SELECT binding_state FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,deliverable_id)=($1,$2,$3)`, tenantID, projectID, createdDeliverableID).Scan(&bindingState))
	if bindingState != "attached" || currentStamp(review.RevisionPurposeTrim) != trimRev || len(trimmedEvents) != 0 {
		t.Fatal("failed trim changed the planning binding, revision, or events")
	}
	trimFailure = nil
	_, err = svc.TrimRecordReviewElement(ctx, adminActor, projectID, sourceID, "review", trimInput)
	mustReviewFixture(t, err)
	if len(trimmedEvents) != 1 || trimmedEvents[0] != createdDeliverableID {
		t.Fatalf("expected trim event for %s, got %v", createdDeliverableID, trimmedEvents)
	}
	if _, err := svc.TrimRecordReviewElement(ctx, adminActor, projectID, sourceID, "review", review.TrimRecordReviewElementInput{
		Revision: trimRev, Attempt: 1, DeliverableID: deliverableID,
	}); !errs.HasCode(err, "stale_revision") {
		t.Fatalf("reusing consumed trim stamp should conflict, got %v", err)
	}

	// 2. Raise two review issues: one assigned to viewer (visible), one admin-only (hidden from viewer).
	issueRev := currentStamp(review.RevisionPurposeIssue)
	issueFailure = errors.New("review event write failed")
	if _, err := svc.RaiseRecordReviewIssue(ctx, adminActor, projectID, sourceID, "review", review.RaiseRecordReviewIssueInput{
		Revision: issueRev, Attempt: 1, Title: "Rolled-back finding",
	}); !errors.Is(err, issueFailure) {
		t.Fatalf("issue creation should return the event failure, got %v", err)
	}
	var issueRolledBack bool
	mustReviewFixture(t, db.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM records WHERE (tenant_id,project_id)=($1,$2) AND title='Rolled-back finding')
		AND NOT EXISTS (SELECT 1 FROM record_review_issues WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3))`,
		tenantID, projectID, sourceID).Scan(&issueRolledBack))
	if !issueRolledBack || currentStamp(review.RevisionPurposeIssue) != issueRev || len(raisedEvents) != 0 {
		t.Fatal("failed event write left an issue, gate, revision, or event")
	}
	issueFailure = nil
	visibleIssue, err := svc.RaiseRecordReviewIssue(ctx, adminActor, projectID, sourceID, "review", review.RaiseRecordReviewIssueInput{
		Revision: issueRev, Attempt: 1, Title: "Visible finding", AssigneeIDs: []string{viewerID}, ElementRecordID: deliverableID,
	})
	mustReviewFixture(t, err)
	if !visibleIssue.SourceNodeRevision.Valid() || visibleIssue.SourceNodeRevision == issueRev || visibleIssue.Issue.ElementRecordID != deliverableID || visibleIssue.Issue.Closed {
		t.Fatalf("unexpected visible issue: %+v", visibleIssue)
	}
	beforeHiddenPage, err := svc.RecordReviewIssues(ctx, viewerActor, projectID, sourceID, "review", 1, review.RecordReviewIssueQuery{Limit: 10})
	mustReviewFixture(t, err)

	// Two-world non-interference: raising an admin-only participants-scoped issue must not change viewer's page.
	hiddenIssue, err := svc.RaiseRecordReviewIssue(ctx, adminActor, projectID, sourceID, "review", review.RaiseRecordReviewIssueInput{
		Revision: visibleIssue.SourceNodeRevision, Attempt: 1, Title: "Private admin finding",
	})
	mustReviewFixture(t, err)
	afterHiddenPage, err := svc.RecordReviewIssues(ctx, viewerActor, projectID, sourceID, "review", 1, review.RecordReviewIssueQuery{Limit: 10})
	mustReviewFixture(t, err)
	if !reflect.DeepEqual(beforeHiddenPage, afterHiddenPage) || len(afterHiddenPage.Items) != 1 || afterHiddenPage.Items[0].RecordID != visibleIssue.Issue.RecordID {
		t.Fatalf("two-world non-interference violated: before=%+v after=%+v", beforeHiddenPage, afterHiddenPage)
	}
	adminPage, err := svc.RecordReviewIssues(ctx, adminActor, projectID, sourceID, "review", 1, review.RecordReviewIssueQuery{Limit: 1})
	mustReviewFixture(t, err)
	if len(adminPage.Items) != 1 || adminPage.Items[0].RecordID != hiddenIssue.Issue.RecordID || adminPage.NextCursor == "" {
		t.Fatalf("admin should paginate newest hidden issue first: %+v", adminPage)
	}
	adminNext, err := svc.RecordReviewIssues(ctx, adminActor, projectID, sourceID, "review", 1, review.RecordReviewIssueQuery{Limit: 1, Cursor: adminPage.NextCursor})
	mustReviewFixture(t, err)
	if len(adminNext.Items) != 1 || adminNext.Items[0].RecordID != visibleIssue.Issue.RecordID || adminNext.NextCursor != "" {
		t.Fatalf("admin second page mismatch: %+v", adminNext)
	}

	// 3. Gate queries: open issues block node completion until closed.
	txManager := platformdb.NewTxManager(db)
	checkOpen := func(node string, attempt int) bool {
		var open bool
		mustReviewFixture(t, txManager.ReadOnly(ctx, func(tx *sql.Tx) error {
			var err error
			open, err = review.HasOpenReviewIssuesTx(ctx, tx, tenantID, projectID, sourceID, node, attempt)
			return err
		}))
		return open
	}
	if !checkOpen("review", 1) {
		t.Fatal("open review issues should block review attempt 1")
	}

	// 4. Workflow migration moves gates atomically while retaining immutable creation origin.
	execReviewFixture(t, db, `UPDATE records SET revision=2 WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenantID, projectID, sourceID)
	execReviewFixture(t, db, `INSERT INTO record_workflow_migrations
		(tenant_id,project_id,record_id,id,type_id,record_revision,source_config_revision,target_config_revision,source_workflow_id,target_workflow_id,source_status_id,target_status_id,actor_member_id,details)
		VALUES ($1,$2,$3,'mig-1',$4,2,1,1,$5,$5,'in_progress','in_progress',$6,'{}'::jsonb)`,
		tenantID, projectID, sourceID, sourceType, sourceFlow, adminID)
	execReviewFixture(t, db, `INSERT INTO record_node_attempts (tenant_id,project_id,record_id,node_id,attempt,snapshot)
		VALUES ($1,$2,$3,'assessment',1,'{"nodeId":"assessment","attempt":1,"state":"active"}'::jsonb)`, tenantID, projectID, sourceID)
	mustReviewFixture(t, txManager.ReadWrite(ctx, func(tx *sql.Tx) error {
		return review.MoveReviewIssueGatesTx(ctx, tx, review.MoveReviewIssueGatesInput{
			TenantID: tenantID, ProjectID: projectID, SourceRecordID: sourceID, NewWorkflowEpoch: 2,
			Moves: []review.ReviewIssueGateMove{{SourceNodeID: "review", TargetNodeID: "assessment", FromAttempt: 1}},
		})
	}))
	if checkOpen("review", 1) || !checkOpen("assessment", 1) {
		t.Fatal("workflow migration did not relocate review issue gate from review to assessment")
	}

	// 5. Closing both issues unblocks the migrated gate and reports source/gate wakeups.
	execReviewFixture(t, db, `UPDATE records SET status='closed' WHERE (tenant_id,project_id)=($1,$2) AND id IN ($3,$4)`,
		tenantID, projectID, visibleIssue.Issue.RecordID, hiddenIssue.Issue.RecordID)
	if checkOpen("assessment", 1) {
		t.Fatal("closed issues still blocked assessment attempt 1")
	}
	mustReviewFixture(t, txManager.ReadOnly(ctx, func(tx *sql.Tx) error {
		sources, err := review.ClosedIssueSourcesTx(ctx, tx, tenantID, projectID, []string{visibleIssue.Issue.RecordID})
		if err != nil {
			return err
		}
		if len(sources) != 1 || sources[0] != sourceID {
			t.Fatalf("ClosedIssueSourcesTx = %v, want [%s]", sources, sourceID)
		}
		gate, err := review.LoadClosedReviewGateTx(ctx, tx, tenantID, projectID, visibleIssue.Issue.RecordID)
		if err != nil {
			return err
		}
		if !gate.Present || gate.RecordID != sourceID || gate.NodeID != "assessment" || gate.Attempt != 1 {
			t.Fatalf("LoadClosedReviewGateTx = %+v, want present assessment attempt 1", gate)
		}
		return nil
	}))
	if len(raisedEvents) != 2 {
		t.Fatalf("expected 2 raised events, got %d", len(raisedEvents))
	}
}

func openReviewTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable review domain PostgreSQL integration tests")
	}
	cfg, err := pgx.ParseConfig(dsn)
	mustReviewFixture(t, err)
	admin := stdlib.OpenDB(*cfg.Copy())
	t.Cleanup(func() { _ = admin.Close() })

	id, err := platformid.NewString()
	mustReviewFixture(t, err)
	schema := pgx.Identifier{"ones_review_" + strings.ReplaceAll(id, "-", "")}.Sanitize()
	execReviewFixture(t, admin, `CREATE SCHEMA `+schema)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, `DROP SCHEMA `+schema+` CASCADE`); err != nil {
			t.Errorf("drop isolated review schema: %v", err)
		}
	})
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	cfg.RuntimeParams["search_path"] = schema + ",extensions,public"
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { _ = db.Close() })

	baseline, err := os.ReadFile(filepath.Join("..", "..", "platform", "schema", "migrations", "0001_baseline.sql"))
	mustReviewFixture(t, err)
	tx, err := db.BeginTx(t.Context(), nil)
	mustReviewFixture(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(t.Context(), `SELECT pg_advisory_xact_lock(49464612282)`)
	mustReviewFixture(t, err)
	_, err = tx.ExecContext(t.Context(), `CREATE TABLE schema_migrations (
		name text PRIMARY KEY, checksum text NOT NULL, applied_at timestamptz NOT NULL DEFAULT now()
	)`)
	mustReviewFixture(t, err)
	_, err = tx.ExecContext(t.Context(), string(baseline))
	mustReviewFixture(t, err)
	_, err = tx.ExecContext(t.Context(), `INSERT INTO schema_migrations (name,checksum) VALUES ($1,$2)`,
		"0001_baseline.sql", fmt.Sprintf("%x", sha256.Sum256(baseline)))
	mustReviewFixture(t, err)
	mustReviewFixture(t, tx.Commit())
	return db
}

func mustReviewFixture(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func execReviewFixture(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), query, args...)
	mustReviewFixture(t, err)
}
