package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspaceapi "ones.local/backend/internal/api/crossspace"
	planningapi "ones.local/backend/internal/api/planning"
	workitemapi "ones.local/backend/internal/api/workitem"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/usecase/workitemcreate"
	"ones.local/backend/internal/workitemkit"
)

func workItemRecordWrites() domainworkitem.RecordWriteCollaborators {
	return domainworkitem.RecordWriteCollaborators{
		AutomationDates: automation.Writer(),
		NodeStarts:      domainplanning.NodeStartWriter(),
	}
}

// WorkItemWriter assembles the transaction-bound work-item commands.
func WorkItemWriter() workitemkit.Writer {
	return domainworkitem.Writer(workItemRecordWrites())
}

func newEmbeddedPlanningService(tx *platformdb.TxManager, crossSpace crossspacekit.Hooks) *domainplanning.Service {
	var svc *domainplanning.Service
	svc = domainplanning.NewService(tx, domainplanning.WorkTimeCollaborators{},
		domainplanning.WithProjectEvents(planningkit.ProjectEventWriterFunc(func(ctx context.Context, sqlTx *sql.Tx, actor planningkit.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
			if _, ok := notificationkit.WriterFrom(ctx); !ok {
				ctx = notificationkit.WithWriter(ctx, notification.Writer())
			}
			if svc != nil && planningkit.WriterFrom(ctx).PlanCore == nil {
				ctx = planningkit.WithWriter(ctx, svc.Writer())
			}
			if crossSpace.OnProjectEvent != nil && crossspacekit.HooksFrom(ctx).OnProjectEvent == nil {
				ctx = crossspacekit.WithHooks(ctx, crossSpace)
			}
			return store.AppendPlanningProjectEventTx(ctx, sqlTx, actor, projectID, eventType, resourceType, resourceID, revision, details)
		})),
		domainplanning.WithWorkItemWriter(WorkItemWriter()),
		domainplanning.WithAutomationWriter(automation.Writer()),
	)
	return svc
}

// NewWorkItemService connects the workitem domain directly to domain/search,
// domain/definition record flow pinning, domain/review issue gates,
// domain/crossspace hooks, and domain/planning hooks, and binds its
// transactional RecordPipeline onto repo.
func NewWorkItemService(tx *platformdb.TxManager, repo *store.Store, opts ...domainworkitem.Option) *domainworkitem.Service {
	var crossSpace crossspacekit.Hooks
	if repo != nil {
		crossSpace = repo.CrossSpaceHooks()
	} else if tx != nil && tx.DB() != nil {
		crossSpace = NewCrossSpaceService(tx.DB()).Hooks()
	}
	embeddedPlanning := newEmbeddedPlanningService(tx, crossSpace)
	linkCollabs := store.WorkItemLinkCollaborators(repo)
	linkCollabs.RequireDeliverableLinkPublication = embeddedPlanning.RequireDeliverableLinkPublication
	all := make([]domainworkitem.Option, 0, len(opts)+8)
	all = append(all,
		domainworkitem.WithSearchWriter(domainsearch.Writer()),
		domainworkitem.WithRecordCreation(workitemcreate.New(tx)),
		domainworkitem.WithRecordFlowWriter(definition.RecordFlowWriter()),
		domainworkitem.WithReviewWriter(review.Writer()),
		domainworkitem.WithProjectEvents(workItemProjectEventWriter{repo: repo}),
		domainworkitem.WithLinkCollaborators(linkCollabs),
		domainworkitem.WithPlanningHooks(embeddedPlanning.WorkItemPlanningHooks()),
		domainworkitem.WithNotificationWriter(notification.Writer()),
	)
	if crossSpace.Writer.WriteInitialLinks != nil || crossSpace.OnProjectEvent != nil {
		all = append(all, domainworkitem.WithCrossSpaceHooks(crossSpace))
	}
	all = append(all, opts...)
	svc := domainworkitem.NewService(tx, workItemRecordWrites(), all...)
	embeddedPlanning.BindWorkItemWriter(svc.Writer())
	if repo != nil {
		repo.BindWorkItemPipeline(svc.Pipeline())
	}
	return svc
}

func newWorkItemPipelineService(tx *platformdb.TxManager, repo *store.Store, crossSpace crossspacekit.Hooks, planningServices ...*domainplanning.Service) *domainworkitem.Service {
	var planningSvc *domainplanning.Service
	if len(planningServices) > 0 {
		planningSvc = planningServices[0]
	}
	if planningSvc == nil {
		planningSvc = newEmbeddedPlanningService(tx, crossSpace)
	}
	linkCollabs := store.WorkItemLinkCollaborators(repo)
	linkCollabs.RequireDeliverableLinkPublication = planningSvc.RequireDeliverableLinkPublication
	opts := []domainworkitem.Option{
		domainworkitem.WithSearchWriter(domainsearch.Writer()),
		domainworkitem.WithRecordCreation(workitemcreate.New(tx)),
		domainworkitem.WithRecordFlowWriter(definition.RecordFlowWriter()),
		domainworkitem.WithReviewWriter(review.Writer()),
		domainworkitem.WithProjectEvents(workItemProjectEventWriter{repo: repo}),
		domainworkitem.WithLinkCollaborators(linkCollabs),
		domainworkitem.WithPlanningHooks(planningSvc.WorkItemPlanningHooks()),
		domainworkitem.WithNotificationWriter(notification.Writer()),
	}
	if crossSpace.Writer.WriteInitialLinks != nil || crossSpace.OnProjectEvent != nil {
		opts = append(opts, domainworkitem.WithCrossSpaceHooks(crossSpace))
	}
	svc := domainworkitem.NewService(tx, workItemRecordWrites(), opts...)
	planningSvc.BindWorkItemWriter(svc.Writer())
	return svc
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

func (w workItemProjectEventWriter) AppendProjectEventWithChanges(ctx context.Context, tx *sql.Tx, actor workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any, changes []workitemkit.RecordHistoryChange, syncAudit workitemkit.CrossSpaceEventAudit) error {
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

func validateCreateRecordJSON(raw []byte) error {
	var hasBusinessLine, skipBusinessLineDefault bool
	err := validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		for _, character := range name {
			if character > 0x7f {
				return errors.New("work item property names must be ASCII")
			}
		}
		switch name {
		case "ownernodeid":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid owner node identifier")
			}
		case "businesslineid":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid business line identifier")
			}
			hasBusinessLine = true
		case "expectedbusinesslinedirectoryrevision":
			if !nonnegativeJSONRevision(value) {
				return errors.New("expected business line directory revision must be nonnegative")
			}
		case "skipbusinesslinedefault":
			if err := json.Unmarshal(value, &skipBusinessLineDefault); err != nil {
				return err
			}
		case "roleappearanceoverrides":
			return validateRoleAppearanceOverridesJSON(value, false)
		case "tasktemplate":
			return planningapi.ValidateTaskTemplateRequestJSON(value)
		case "crossspacefieldvalues":
			return crossSpaceJSONValidation().ValidateCrossSpaceFieldValuesJSON(value)
		case "crossspacerelatedview":
			return crossSpaceJSONValidation().ValidateCreateRecordCrossSpaceViewJSON(value)
		case "initiallinks":
			var links []json.RawMessage
			if err := json.Unmarshal(value, &links); err != nil {
				return err
			}
			for _, link := range links {
				if err := validateCreateRecordInitialLinkJSON(link); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if hasBusinessLine && skipBusinessLineDefault {
		return errors.New("supply a business line identifier or skip the default")
	}
	return nil
}

func validateCreateRecordInitialLinkJSON(raw json.RawMessage) error {
	if err := validateObjectProperties(raw, "relationId", "direction", "recordId", "viewId", "sourceId", "expectedFormId", "expectedAnchorRevision"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	view := fields["viewId"] != nil
	if (fields["sourceId"] != nil) != view || (fields["expectedFormId"] != nil) != view || (fields["expectedAnchorRevision"] != nil) != view {
		return errors.New("initial links require the view, source, expected form and expected anchor revision together")
	}
	return nil
}

func validateUpdateRecordJSON(raw []byte) error {
	return validateObjectMembers(raw, true, func(name string, value json.RawMessage) error {
		for _, character := range name {
			if character > 0x7f {
				return errors.New("work item property names must be ASCII")
			}
		}
		if name == "roleappearanceoverrides" {
			return validateRoleAppearanceOverridesJSON(value, true)
		}
		return nil
	})
}
