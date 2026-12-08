package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/workitemkit"
)

var (
	errMissingWorkItemAttachmentClaimWriter = errors.New("workitem attachment claim writer is required")
	errMissingWorkItemLinkWriter            = errors.New("workitem link writer is required")
	errMissingWorkItemRecordCommandWriter   = errors.New("workitem record command writer is required")
	errMissingWorkItemRecordLifecycleWriter = errors.New("workitem record lifecycle writer is required")
	errMissingWorkItemRecordNumberingWriter = errors.New("workitem record numbering writer is required")
	errMissingWorkItemIdempotencyWriter     = errors.New("workitem idempotency receipt writer is required")
	errMissingWorkItemAssignmentWriter      = errors.New("workitem record assignment writer is required")
	errMissingWorkItemRecordNodeWriter      = errors.New("workitem record node writer is required")
	errMissingWorkItemNodeIntentWriter      = errors.New("workitem record node intent writer is required")
	errMissingWorkItemMigrationWriter       = errors.New("workitem record workflow migration writer is required")
	defaultTestWorkItemWriter               workitemkit.Writer
)

// WithWorkItemWriter injects transaction-bound workitem write contracts owned
// by the workitem domain into legacy Store write transactions.
func WithWorkItemWriter(writer workitemkit.Writer) StoreOption {
	return func(s *Store) { s.workItemWriter = writer }
}

func (s *Store) withWorkItemWriter(ctx context.Context) context.Context {
	writer := s.workItemWriter
	if writer.AttachmentClaims == nil {
		writer.AttachmentClaims = defaultTestWorkItemWriter.AttachmentClaims
	}
	if writer.RoleDefaultBindings == nil {
		writer.RoleDefaultBindings = defaultTestWorkItemWriter.RoleDefaultBindings
	}
	if writer.Links == nil {
		writer.Links = defaultTestWorkItemWriter.Links
	}
	if writer.RecordCommands == nil {
		writer.RecordCommands = defaultTestWorkItemWriter.RecordCommands
	}
	if writer.RecordLifecycle == nil {
		writer.RecordLifecycle = defaultTestWorkItemWriter.RecordLifecycle
	}
	if writer.RecordNumbering == nil {
		writer.RecordNumbering = defaultTestWorkItemWriter.RecordNumbering
	}
	if writer.IdempotencyReceipts == nil {
		writer.IdempotencyReceipts = defaultTestWorkItemWriter.IdempotencyReceipts
	}
	if writer.RecordAssignments == nil {
		writer.RecordAssignments = defaultTestWorkItemWriter.RecordAssignments
	}
	if writer.RecordNodes == nil {
		writer.RecordNodes = defaultTestWorkItemWriter.RecordNodes
	}
	if writer.RecordNodeIntents == nil {
		writer.RecordNodeIntents = defaultTestWorkItemWriter.RecordNodeIntents
	}
	if writer.RecordWorkflowMigrations == nil {
		writer.RecordWorkflowMigrations = defaultTestWorkItemWriter.RecordWorkflowMigrations
	}
	return workitemkit.WithWriter(ctx, writer)
}

func attachmentClaimWriterFrom(ctx context.Context) (workitemkit.AttachmentClaimWriter, error) {
	writer := workitemkit.WriterFrom(ctx).AttachmentClaims
	if writer == nil {
		writer = defaultTestWorkItemWriter.AttachmentClaims
	}
	if writer == nil {
		return nil, errMissingWorkItemAttachmentClaimWriter
	}
	return writer, nil
}

func linkWriterFrom(ctx context.Context) (workitemkit.LinkWriter, error) {
	writer := workitemkit.WriterFrom(ctx).Links
	if writer == nil {
		writer = defaultTestWorkItemWriter.Links
	}
	if writer == nil {
		return nil, errMissingWorkItemLinkWriter
	}
	return writer, nil
}

// workItemWriterFrom resolves one workitem write contract from the ctx writer,
// then the test default, and reports missing explicitly.
func workItemWriterFrom[T comparable](ctx context.Context, pick func(workitemkit.Writer) T, missing error) (T, error) {
	var zero T
	writer := pick(workitemkit.WriterFrom(ctx))
	if writer == zero {
		writer = pick(defaultTestWorkItemWriter)
	}
	if writer == zero {
		return zero, missing
	}
	return writer, nil
}

func recordCommandWriterFrom(ctx context.Context) (workitemkit.RecordCommandWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordCommandWriter { return w.RecordCommands }, errMissingWorkItemRecordCommandWriter)
}

func recordLifecycleWriterFrom(ctx context.Context) (workitemkit.RecordLifecycleWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordLifecycleWriter { return w.RecordLifecycle }, errMissingWorkItemRecordLifecycleWriter)
}

func recordNumberingWriterFrom(ctx context.Context) (workitemkit.RecordNumberingWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordNumberingWriter { return w.RecordNumbering }, errMissingWorkItemRecordNumberingWriter)
}

func idempotencyReceiptWriterFrom(ctx context.Context) (workitemkit.IdempotencyReceiptWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.IdempotencyReceiptWriter { return w.IdempotencyReceipts }, errMissingWorkItemIdempotencyWriter)
}

func recordAssignmentWriterFrom(ctx context.Context) (workitemkit.RecordAssignmentWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordAssignmentWriter { return w.RecordAssignments }, errMissingWorkItemAssignmentWriter)
}

func recordNodeWriterFrom(ctx context.Context) (workitemkit.RecordNodeWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordNodeWriter { return w.RecordNodes }, errMissingWorkItemRecordNodeWriter)
}

func recordNodeIntentWriterFrom(ctx context.Context) (workitemkit.RecordNodeIntentWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordNodeIntentWriter { return w.RecordNodeIntents }, errMissingWorkItemNodeIntentWriter)
}

func recordWorkflowMigrationWriterFrom(ctx context.Context) (workitemkit.RecordWorkflowMigrationWriter, error) {
	return workItemWriterFrom(ctx, func(w workitemkit.Writer) workitemkit.RecordWorkflowMigrationWriter {
		return w.RecordWorkflowMigrations
	}, errMissingWorkItemMigrationWriter)
}

func workItemActorFromPrincipal(principal Principal) (workitemkit.Actor, error) {
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		return workitemkit.Actor{}, err
	}
	actor := workitemkit.Actor{Subject: subject, RequestID: principal.RequestID}
	if principal.IsApplication() {
		if bearer, err := principal.InstallationBearer(); err == nil {
			actor.Bearer = bearer
		}
	}
	return actor, nil
}

func principalFromWorkItemActor(actor workitemkit.Actor) (Principal, error) {
	principal := Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		var err error
		principal, err = PrincipalFromInstallationBearer(actor.Bearer)
		if err != nil {
			return Principal{}, invalidApplicationToken()
		}
		principal.RequestID = actor.RequestID
	}
	return principal, nil
}

// AppendWorkItemProjectEventTx appends a project-scoped audit and outbox event
// (plus follower / mention notification fan-out) inside the caller's write
// transaction until eventkit owns project events.
func AppendWorkItemProjectEventTx(ctx context.Context, tx *sql.Tx, repo *Store, actor Principal, projectID, eventType, resourceType, resourceID string, revision int64, data any) error {
	if repo != nil {
		ctx = repo.withNotificationWriter(ctx)
	}
	return appendEvent(ctx, tx, actor, projectID, eventType, eventResource{Type: resourceType, ID: resourceID, Revision: revision}, data)
}

// WorkItemLinkCollaborators exposes narrow transaction-bound hooks into
// unextracted work-item update, plan deliverable publication, and detail-tree
// query paths until Batch 8 moves the workitem core state machine.
func WorkItemLinkCollaborators(repo *Store) workitemkit.LinkCollaborators {
	return workitemkit.LinkCollaborators{
		UpdateRecordValues: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, input workitemkit.RecordValuesUpdateInput) error {
			if repo != nil {
				ctx = repo.withNotificationWriter(ctx)
			}
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return err
			}
			access, err := loadRecordWriteAccess(ctx, tx, principal, input.ProjectID)
			if err != nil {
				return err
			}
			access.admin = input.Admin
			configRev := input.ConfigRevision
			update, err := normalizeRecordUpdate(principal, UpdateRecordInput{
				Revision:               input.RecordRevision,
				Values:                 input.Values,
				ExpectedConfigRevision: &configRev,
			})
			if err != nil {
				return err
			}
			_, err = updateRecordInTransaction(ctx, access, input.ConfigRevision, input.RecordID, update, input.DryRun)
			return err
		},
		RequireDeliverableLinkPublication: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID string, admin bool, configRevision int64, link workitemkit.Link) error {
			if admin {
				return nil
			}
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return err
			}
			access := newRecordAccess(tx, principal, projectID)
			access.admin = admin
			return requireDeliverableLinkPublication(ctx, access, configRevision, link)
		},
		QueryDetailTree: func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, input workitemkit.DetailTreeQueryInput) (workitemkit.RecordTreePage, error) {
			principal, err := principalFromWorkItemActor(actor)
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			access, err := loadRecordAccess(ctx, tx, principal, input.ProjectID)
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			access.admin = input.Admin
			view := SavedView{ID: input.View.ID, ViewInput: relatedTreeViewInput(input.View, input.AnchorTypeID)}
			tree, _, err := projectTreeViewDefinition(&input.Config, view.ViewInput)
			if err != nil {
				return workitemkit.RecordTreePage{}, conflict("stale_related_tree_view", "详情树或其层级已更改，请重新打开详情")
			}
			digest := sha256.Sum256([]byte("record-related-tree:v1\x00" + input.FormID + "\x00" + string(input.AnchorRevision)))
			viewRevision := ProjectViewReadRevision(hex.EncodeToString(digest[:]))
			page, err := queryRecordTree(ctx, access, tree, view, input.ConfigRevision, viewRevision, input.AnchorID, RecordTreeQuery(input.Query))
			if err != nil {
				return workitemkit.RecordTreePage{}, err
			}
			rows := make([]workitemkit.RecordTreeRow, len(page.Rows))
			for i, row := range page.Rows {
				item := row.Record
				rows[i] = workitemkit.RecordTreeRow{
					Record: workitemkit.WorkItemQuerySnapshot{
						ID:                    item.ID,
						DisplayCode:           item.DisplayCode,
						TypeID:                item.TypeID,
						BusinessLineID:        item.BusinessLineID,
						Title:                 item.Title,
						Status:                item.Status,
						Values:                item.Values,
						AssigneeIDs:           item.AssigneeIDs,
						CreatedAt:             item.CreatedAt,
						CanEdit:               item.CanEdit,
						HasNewWorkflowVersion: item.HasNewWorkflowVersion,
						Revision:              item.WorkItemRevision,
					},
					ProjectID:   row.ProjectID,
					Level:       row.Level,
					ParentID:    row.ParentID,
					ChildCount:  row.ChildCount,
					HasChildren: row.HasChildren,
					Context:     row.Context,
					ChildCursor: row.ChildCursor,
				}
			}
			return workitemkit.RecordTreePage{
				Rows:           rows,
				NextCursor:     page.NextCursor,
				Truncated:      page.Truncated,
				ConfigRevision: page.ConfigRevision,
				ViewRevision:   string(page.ViewRevision),
			}, nil
		},
	}
}
