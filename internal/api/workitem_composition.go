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
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/workitemkit"
)

// NewWorkItemService connects the workitem domain directly to domain/search,
// domain/definition record flow pinning, domain/review issue gates,
// domain/crossspace hooks, narrow unextracted planning hooks, and the remaining
// Phase-2 command hooks, and binds its transactional RecordPipeline onto repo.
func NewWorkItemService(tx *platformdb.TxManager, repo *store.Store, opts ...domainworkitem.Option) *domainworkitem.Service {
	all := make([]domainworkitem.Option, 0, len(opts)+8)
	all = append(all,
		domainworkitem.WithSearchWriter(domainsearch.Writer()),
		domainworkitem.WithRecordFlowWriter(definition.RecordFlowWriter()),
		domainworkitem.WithReviewWriter(review.Writer()),
		domainworkitem.WithProjectEvents(workItemProjectEventWriter{repo: repo}),
		domainworkitem.WithLinkCollaborators(store.WorkItemLinkCollaborators(repo)),
		domainworkitem.WithPlanningHooks(store.WorkItemPlanningHooks(repo)),
		domainworkitem.WithRecordCommandEngine(store.WorkItemCommandEngine(repo)),
	)
	if repo != nil {
		if hooks := repo.CrossSpaceHooks(); hooks.Writer.WriteInitialLinks != nil || hooks.OnProjectEvent != nil {
			all = append(all, domainworkitem.WithCrossSpaceHooks(hooks))
		}
	} else if tx != nil && tx.DB() != nil {
		all = append(all, domainworkitem.WithCrossSpaceHooks(NewCrossSpaceService(tx.DB()).Hooks()))
	}
	all = append(all, opts...)
	svc := domainworkitem.NewService(tx, all...)
	if repo != nil {
		repo.BindWorkItemPipeline(svc.Pipeline())
	}
	return svc
}

func newWorkItemPipelineService(tx *platformdb.TxManager, repo *store.Store, crossSpace crossspacekit.Hooks) *domainworkitem.Service {
	opts := []domainworkitem.Option{
		domainworkitem.WithSearchWriter(domainsearch.Writer()),
		domainworkitem.WithRecordFlowWriter(definition.RecordFlowWriter()),
		domainworkitem.WithReviewWriter(review.Writer()),
		domainworkitem.WithProjectEvents(workItemProjectEventWriter{repo: repo}),
		domainworkitem.WithPlanningHooks(store.WorkItemPlanningHooks(repo)),
	}
	if crossSpace.Writer.WriteInitialLinks != nil || crossSpace.OnProjectEvent != nil {
		opts = append(opts, domainworkitem.WithCrossSpaceHooks(crossSpace))
	}
	return domainworkitem.NewService(tx, opts...)
}

func workItemPrincipal(actor workitemkit.Actor) (store.Principal, error) {
	if actor.IsSystem() {
		return store.Principal{TenantID: actor.SystemTenantID, RequestID: actor.RequestID}, nil
	}
	principal := store.Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		if actor.Bearer != (authz.InstallationBearer{}) {
			var err error
			principal, err = store.PrincipalFromInstallationBearer(actor.Bearer)
			if err != nil {
				return store.Principal{}, invalidWorkItemApplicationToken()
			}
			principal.RequestID = actor.RequestID
		} else {
			principal.AppID = actor.Subject.ApplicationID()
			principal.InstallationID = actor.Subject.InstallationID()
		}
	}
	return principal, nil
}

type workItemProjectEventWriter struct {
	repo *store.Store
}

func (w workItemProjectEventWriter) AppendProjectEvent(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any) error {
	return w.AppendProjectEventWithChanges(ctx, tx, actor, projectID, eventType, resource, data, nil, nil)
}

func (w workItemProjectEventWriter) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any, changes []workitemkit.RecordHistoryChange, syncAudit *workitemkit.CrossSpaceStatusAudit) error {
	principal, err := workItemPrincipal(actor)
	if err != nil {
		return err
	}
	return store.AppendWorkItemProjectEventWithChangesTx(ctx, tx, w.repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data, changes, syncAudit)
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
