package workitem

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/contracts/viewscontract"
)

// AuthorizeViewInstallationTx checks the live token and installation for a
// view command under its transaction's locking policy.
func AuthorizeViewInstallationTx(ctx context.Context, tx *sql.Tx, actor viewscontract.Actor, scope string, lock bool) error {
	return appInstallationAccess(ctx, tx, Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, scope, lock)
}

// AuthorizeViewInstallationProjectTx checks the live project grant and token
// with the same project-before-installation lock order as work-item commands.
func AuthorizeViewInstallationProjectTx(ctx context.Context, tx *sql.Tx, actor viewscontract.Actor, projectID, scope string, lock bool) (int64, error) {
	return applicationProjectRevision(ctx, tx, Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}, projectID, scope, lock)
}
