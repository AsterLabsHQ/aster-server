package api

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspaceapi "ones.local/backend/internal/api/crossspace"
	workitemapi "ones.local/backend/internal/api/workitem"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/workitemkit"
)

// NewWorkItemService connects the workitem domain directly to domain/search
// comment indexing and narrow transaction-bound project event, link, and
// command collaborators.
func NewWorkItemService(tx *platformdb.TxManager, repo *store.Store, opts ...domainworkitem.Option) *domainworkitem.Service {
	all := make([]domainworkitem.Option, 0, len(opts)+4)
	all = append(all,
		domainworkitem.WithSearchWriter(domainsearch.Writer()),
		domainworkitem.WithProjectEvents(workitemkit.ProjectEventWriterFunc(workItemProjectEventAppender(repo))),
		domainworkitem.WithLinkCollaborators(store.WorkItemLinkCollaborators(repo)),
		domainworkitem.WithRecordCommandEngine(store.WorkItemCommandEngine(repo)),
	)
	all = append(all, opts...)
	return domainworkitem.NewService(tx, all...)
}

func workItemPrincipal(actor workitemkit.Actor) (store.Principal, error) {
	principal := store.Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		var err error
		principal, err = store.PrincipalFromInstallationBearer(actor.Bearer)
		if err != nil {
			return store.Principal{}, invalidWorkItemApplicationToken()
		}
		principal.RequestID = actor.RequestID
	}
	return principal, nil
}

func workItemProjectEventAppender(repo *store.Store) func(context.Context, *sql.Tx, workitemkit.Actor, string, string, workitemkit.ProjectEventResource, any) error {
	return func(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any) error {
		principal, err := workItemPrincipal(actor)
		if err != nil {
			return err
		}
		return store.AppendWorkItemProjectEventTx(ctx, tx, repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
	}
}

type workItemCrossSpaceAttachAdapter struct {
	service crossspaceapi.Service
}

func (a workItemCrossSpaceAttachAdapter) credentialContext(ctx kratoshttp.Context, actor workitemkit.Actor) kratoshttp.Context {
	if actor.Kind() == authz.Installation {
		return crossSpaceHTTPCredentialContext{Context: ctx, digest: actor.Bearer.TokenDigest()}
	}
	return ctx
}

func (a workItemCrossSpaceAttachAdapter) Preview(ctx kratoshttp.Context, actor workitemkit.Actor, projectID, recordID string,
	guard crossspacekit.CrossSpaceRelatedViewGuard, items []crossspacekit.RelatedViewAttachTarget,
) (crossspacekit.RelatedViewAttachPreview, error) {
	return a.service.PreviewCrossSpaceRelatedViewAttach(a.credentialContext(ctx, actor), actor.Subject, actor.RequestID, projectID, recordID, guard, items)
}

func (a workItemCrossSpaceAttachAdapter) Attach(ctx kratoshttp.Context, actor workitemkit.Actor, projectID, recordID string,
	guard crossspacekit.CrossSpaceRelatedViewGuard, items []crossspacekit.RelatedViewAttachTarget, previewHash string,
) ([]crossspacekit.CrossSpaceRecordLink, error) {
	credCtx := a.credentialContext(ctx, actor)
	if previewHash == "" {
		return a.service.BatchCreateCrossSpaceLinksFromView(credCtx, actor.Subject, actor.RequestID, projectID, recordID, guard, items)
	}
	return a.service.ConfirmCrossSpaceRelatedViewAttach(credCtx, actor.Subject, actor.RequestID, projectID, recordID, guard, items, previewHash)
}

func (svc service) workItemHandler() *workitemapi.Handler {
	var crossSpaceAttach workitemapi.CrossSpaceAttachService
	if svc.crossSpace != nil {
		crossSpaceAttach = workItemCrossSpaceAttachAdapter{service: svc.crossSpace}
	}
	return workitemapi.NewHandler(svc.workItem, workitemapi.Hooks{
		JSONBodyLimit:                       maxJSONBody,
		ConfigJSONBodyLimit:                 maxConfigJSONBody,
		RecordValueJSONBodyLimit:            maxRecordValueJSONBody,
		ReadJSON:                            readJSONInto,
		ValidateObject:                      validateObject,
		ValidateObjectMembers:               validateObjectMembers,
		ValidateObjectProperties:            validateObjectProperties,
		ValidateCreateRecordJSON:            validateCreateRecordJSON,
		ValidateUpdateRecordJSON:            validateUpdateRecordJSON,
		ValidateFieldAssignmentsJSON:        validateFieldAssignmentsJSON,
		ValidateConfigurationJSON:           validateConfigurationJSON,
		ValidateMappedViewOperationProperty: viewsValidationOnlyHooks().ValidateMappedViewOperationProperty,
		ValidateRecordTreeQueryProperty:     validateRecordTreeQueryProperty,
		ValidIdentifier:                     validIdentifier,
		ValidIdentifiers:                    validIdentifiers,
		ValidRoleAssignments:                validRoleAssignments,
		ValidRecordPlanPreviewHash:          validRecordPlanPreviewHash,
		LimitRequestBody:                    limitRequestBody,
		RequestHasBody:                      requestHasBody,
		ReadIdempotencyKey:                  readIdempotencyKey,
		ReadRecordPage: func(ctx kratoshttp.Context) (domainworkitem.RecordPageQuery, bool) {
			page, ok := readRecordPage(ctx)
			return domainworkitem.RecordPageQuery(page), ok
		},
		ReadRecordPageValues: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (domainworkitem.RecordPageQuery, bool) {
			page, ok := readRecordPageValues(ctx, values, cursorLimit)
			return domainworkitem.RecordPageQuery(page), ok
		},
		ReadRecycleBinPage: func(ctx kratoshttp.Context) (domainworkitem.RecordPageQuery, bool) {
			page, ok := readRecycleBinPage(ctx)
			return domainworkitem.RecordPageQuery(page), ok
		},
		CrossSpaceAttach: crossSpaceAttach,
		WriteError:       writeError,
		HandleError:      svc.storeError,
	})
}

func (svc service) bindWorkItem(method, path string, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, workitemkit.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			requestID := authenticated.actor.RequestID
			actor := workitemkit.Actor{Subject: subject, RequestID: requestID}
			if authenticated.credential == authz.CredentialInstallationToken {
				var err error
				actor.Bearer, err = authz.NewInstallationBearer(subject, authenticated.installationTokenDigest)
				if err != nil {
					return svc.storeError(ctx, requestID, invalidWorkItemApplicationToken())
				}
			}
			return handle(ctx, actor)
		}),
	}
}

func invalidWorkItemApplicationToken() error {
	return &errs.Error{Status: http.StatusUnauthorized, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
}
