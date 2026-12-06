package api

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/definition"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
)

// NewDefinitionService connects transactional Identity commands and project access.
func NewDefinitionService(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations) *definition.Service {
	return definition.NewService(tx,
		definition.WithSpacePermissionGroupMutations(identities),
		definition.WithProjectBusinessLineAccess(authorizeDefinitionProjectBusinessLines))
}

func authorizeDefinitionProjectBusinessLines(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID string) error {
	principal := store.Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		var err error
		principal, err = store.PrincipalFromInstallationBearer(actor.Bearer)
		if err != nil {
			return &store.Error{Status: 401, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
		}
		principal.RequestID = actor.RequestID
	}
	return store.AuthorizeProjectBusinessLinesTx(ctx, tx, principal, projectID)
}

// DefinitionActor carries the verified subject and, for applications, the live token proof.
func DefinitionActor(principal store.Principal) definition.Actor {
	subject, _ := principal.AuthorizationSubject()
	actor := definition.Actor{Subject: subject, RequestID: principal.RequestID}
	if principal.IsApplication() {
		actor.Bearer, _ = principal.InstallationBearer()
	}
	return actor
}
