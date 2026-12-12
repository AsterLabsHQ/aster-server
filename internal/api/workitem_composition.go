package api

import (
	"encoding/json"
	"errors"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	crossspaceapi "ones.local/backend/internal/api/crossspace"
	planningapi "ones.local/backend/internal/api/planning"
	workitemapi "ones.local/backend/internal/api/workitem"
	"ones.local/backend/internal/app/command/workitemcreate"
	queryviews "ones.local/backend/internal/app/query/views"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/automation"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/notification"
	domainplanning "ones.local/backend/internal/domain/planning"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
)

func workItemRecordWrites() domainworkitem.RecordWriteCollaborators {
	return domainworkitem.RecordWriteCollaborators{
		AutomationDates: automation.Writer(),
		NodeStarts:      domainplanning.NodeStartWriter(),
	}
}

// WorkItemWriter assembles the transaction-bound work-item commands.
func WorkItemWriter() workitemcontract.Writer {
	return domainworkitem.Writer(workItemRecordWrites())
}

func newEmbeddedPlanningService(tx *platformdb.TxManager, crossSpace crossspacecontract.Hooks) *domainplanning.Service {
	return domainplanning.NewService(tx, domainplanning.WorkTimeCollaborators{},
		domainplanning.WithProjectEvents(planningcontract.ProjectEventWriterFunc(newProjectEvents(crossSpace).appendPlanningEvent)),
		domainplanning.WithWorkItemWriter(WorkItemWriter()),
		domainplanning.WithAutomationWriter(automation.Writer()),
	)
}

// NewWorkItemService assembles work-item commands and their transaction-bound collaborators.
func NewWorkItemService(tx *platformdb.TxManager, crossSpace crossspacecontract.Hooks, opts ...domainworkitem.Option) *domainworkitem.Service {
	return composeWorkItemService(tx, crossSpace, newEmbeddedPlanningService(tx, crossSpace), opts)
}

func newWorkItemPipelineService(tx *platformdb.TxManager, crossSpace crossspacecontract.Hooks, planningServices ...*domainplanning.Service) *domainworkitem.Service {
	var planningSvc *domainplanning.Service
	if len(planningServices) > 0 {
		planningSvc = planningServices[0]
	}
	if planningSvc == nil {
		planningSvc = newEmbeddedPlanningService(tx, crossSpace)
	}
	return composeWorkItemService(tx, crossSpace, planningSvc, nil)
}

func composeWorkItemService(tx *platformdb.TxManager, crossSpace crossspacecontract.Hooks, planningSvc *domainplanning.Service,
	opts []domainworkitem.Option,
) *domainworkitem.Service {
	options := []domainworkitem.Option{
		domainworkitem.WithSearchWriter(domainsearch.Writer()),
		domainworkitem.WithRecordCreation(workitemcreate.New(tx)),
		domainworkitem.WithRecordFlowWriter(definition.RecordFlowWriter()),
		domainworkitem.WithReviewWriter(review.Writer()),
		domainworkitem.WithProjectEvents(newProjectEvents(crossSpace)),
		domainworkitem.WithLinkCollaborators(workitemcontract.LinkCollaborators{
			QueryDetailTree:                   queryviews.QueryDetailTreeTx,
			RequireDeliverableLinkPublication: planningSvc.RequireDeliverableLinkPublication,
		}),
		domainworkitem.WithPlanningHooks(planningSvc.WorkItemPlanningHooks()),
		domainworkitem.WithNotificationWriter(notification.Writer()),
		domainworkitem.WithCrossSpaceHooks(crossSpace),
	}
	svc := domainworkitem.NewService(tx, workItemRecordWrites(), append(options, opts...)...)
	planningSvc.BindWorkItemWriter(svc.Writer())
	return svc
}

type workItemCrossSpaceAttachAdapter struct {
	service crossspaceapi.Service
}

func (a workItemCrossSpaceAttachAdapter) credentialContext(ctx kratoshttp.Context, actor workitemcontract.Actor) kratoshttp.Context {
	if actor.Kind() == authz.Installation {
		return crossSpaceHTTPCredentialContext{Context: ctx, digest: actor.Bearer.TokenDigest()}
	}
	return ctx
}

func (a workItemCrossSpaceAttachAdapter) Preview(ctx kratoshttp.Context, actor workitemcontract.Actor, projectID, recordID string,
	guard crossspacecontract.CrossSpaceRelatedViewGuard, items []crossspacecontract.RelatedViewAttachTarget,
) (crossspacecontract.RelatedViewAttachPreview, error) {
	return a.service.PreviewCrossSpaceRelatedViewAttach(a.credentialContext(ctx, actor), actor.Subject, actor.RequestID, projectID, recordID, guard, items)
}

func (a workItemCrossSpaceAttachAdapter) Attach(ctx kratoshttp.Context, actor workitemcontract.Actor, projectID, recordID string,
	guard crossspacecontract.CrossSpaceRelatedViewGuard, items []crossspacecontract.RelatedViewAttachTarget, previewHash string,
) ([]crossspacecontract.CrossSpaceRecordLink, error) {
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
	handle func(kratoshttp.Context, workitemcontract.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			return handle(ctx, workitemcontract.Actor{
				Subject: subject, Bearer: authenticated.bearer, RequestID: authenticated.requestID,
			})
		}),
	}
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
