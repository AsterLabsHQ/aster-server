package workitem

import (
	"context"
	"database/sql"

	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

// AuthorizeViewInstallationTx checks the live token and installation for a
// view command under its transaction's locking policy.
func AuthorizeViewInstallationTx(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, scope string, lock bool) error {
	return appInstallationAccess(ctx, tx, workitembiz.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, scope, lock)
}

// AuthorizeViewInstallationProjectTx checks the live project grant and token
// with the same project-before-installation lock order as work-item commands.
func AuthorizeViewInstallationProjectTx(ctx context.Context, tx *sql.Tx, actor viewsmodel.Actor, projectID, scope string, lock bool) (int64, error) {
	return applicationProjectRevision(ctx, tx, workitembiz.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, projectID, scope, lock)
}
