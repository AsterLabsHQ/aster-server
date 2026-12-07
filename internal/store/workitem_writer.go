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
