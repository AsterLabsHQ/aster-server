package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionapi "ones.local/backend/internal/api/definition"
	identityapi "ones.local/backend/internal/api/identity"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/identitycontract"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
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
			return invalidDefinitionApplicationToken()
		}
		principal.RequestID = actor.RequestID
	}
	return store.AuthorizeProjectBusinessLinesTx(ctx, tx, principal, projectID)
}

func (svc service) definitionHandler() *definitionapi.Handler {
	return definitionapi.NewHandler(svc.definition, definitionapi.Hooks{
		JSONBodyLimit:            maxJSONBody,
		ReadJSON:                 readJSONInto,
		ValidateObject:           validateObject,
		ValidateObjectMembers:    validateObjectMembers,
		ValidateObjectProperties: validateObjectProperties,
		NonnegativeJSONRevision:  nonnegativeJSONRevision,
		ValidIdentifier:          validIdentifier,
		ValidIdentifiers:         validIdentifiers,
		ReadIdempotencyKey:       readIdempotencyKey,
		ReadRecordPageValues: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (definition.RecordPageQuery, bool) {
			page, ok := readRecordPageValues(ctx, values, cursorLimit)
			return definition.RecordPageQuery(page), ok
		},
		ReadRecycleBinPage: func(ctx kratoshttp.Context) (definition.RecordPageQuery, bool) {
			page, ok := readRecycleBinPage(ctx)
			return definition.RecordPageQuery(page), ok
		},
		ReadRecycleBinRestoreRevision: readRecycleBinRestoreRevision,
		ReadPermissionGroupCreate: func(ctx kratoshttp.Context) (identitycontract.CreateTenantPermissionGroupInput, bool) {
			return identityapi.ReadPermissionGroupCreate(ctx, readPermissionGroupJSON, writeError)
		},
		ReadPermissionGroupUpdate: func(ctx kratoshttp.Context) (identitycontract.UpdateTenantPermissionGroupInput, bool) {
			return identityapi.ReadPermissionGroupUpdate(ctx, readPermissionGroupJSON, writeError)
		},
		ValidPermissionGroupDepartmentIDs: identityapi.ValidPermissionGroupDepartmentIDs,
		ReadSpaceAuditQuery: func(ctx kratoshttp.Context) (definition.SpaceAuditQuery, bool) {
			return readConfigurationAuditQuery(ctx, "space_audit")
		},
		WriteError:  writeError,
		HandleError: svc.storeError,
	})
}

func (svc service) bindDefinition(method, path string, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, definition.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			requestID := authenticated.actor.RequestID
			if svc.definition == nil {
				return svc.storeError(ctx, requestID, errors.New("definition service not configured"))
			}
			actor := definition.Actor{Subject: subject, RequestID: requestID}
			if authenticated.credential == authz.CredentialInstallationToken {
				var err error
				actor.Bearer, err = authz.NewInstallationBearer(subject, authenticated.installationTokenDigest)
				if err != nil {
					return svc.storeError(ctx, requestID, invalidDefinitionApplicationToken())
				}
			}
			return handle(ctx, actor)
		}),
	}
}

func invalidDefinitionApplicationToken() error {
	return &errs.Error{Status: http.StatusUnauthorized, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
}
