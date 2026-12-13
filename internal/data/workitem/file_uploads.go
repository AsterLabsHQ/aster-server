package workitem

import (
	"context"
	"database/sql"

	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
)

// Each operation rechecks live membership or the installation's token and
// project grant in the same transaction as the upload state change.
func (s *Service) fileClient(actor workitembiz.Actor, projectID string) files.Client {
	c := files.Client{
		Store: s.files, Limits: s.fileLimits, Tenant: actor.TenantID(), Project: projectID,
		Write: func(ctx context.Context, fn func(*sql.Tx) error) error {
			return s.writeOrdinaryProjectRecord(ctx, actor, projectID, applicationScopeWorkItemsWrite, true,
				func(tx *sql.Tx, _ int64) error { return fn(tx) })
		},
	}
	if actor.IsApplication() {
		c.Installation = actor.InstallationID()
		c.Grant = func(ctx context.Context, tx *sql.Tx) (int64, error) {
			return fileGrantID(ctx, tx, actor.TenantID(), projectID, actor.InstallationID())
		}
	} else {
		c.Member = actor.MemberID()
	}
	return c
}

func (s *Service) CreateFileUpload(ctx context.Context, actor workitembiz.Actor, projectID string, input filesbiz.CreateInput, key string) (filesbiz.Upload, error) {
	return s.fileClient(actor, projectID).Create(ctx, input, key)
}

func (s *Service) GetFileUpload(ctx context.Context, actor workitembiz.Actor, projectID, id string) (filesbiz.Upload, error) {
	return s.fileClient(actor, projectID).Get(ctx, id)
}

func (s *Service) CancelFileUpload(ctx context.Context, actor workitembiz.Actor, projectID, id string) error {
	return s.fileClient(actor, projectID).Cancel(ctx, id)
}

func (s *Service) SignFileUploadParts(ctx context.Context, actor workitembiz.Actor, projectID, id string, parts []filesbiz.PartInput) ([]filesbiz.SignedPart, error) {
	return s.fileClient(actor, projectID).Sign(ctx, id, parts)
}

func (s *Service) CompleteFileUpload(ctx context.Context, actor workitembiz.Actor, projectID, id string, parts []filesbiz.CompletedPart) (filesbiz.Upload, error) {
	return s.fileClient(actor, projectID).Complete(ctx, id, parts)
}
