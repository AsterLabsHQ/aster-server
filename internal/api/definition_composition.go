package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionapi "ones.local/backend/internal/api/definition"
	identityapi "ones.local/backend/internal/api/identity"
	planningapi "ones.local/backend/internal/api/planning"

	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/definitioncontract"
	"ones.local/backend/internal/contracts/identitycontract"
	"ones.local/backend/internal/contracts/notificationcontract"
	"ones.local/backend/internal/contracts/planningcontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/definition"
	domainnotification "ones.local/backend/internal/domain/notification"
	domainplanning "ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
)

// NewDefinitionService wires definition commands to transaction-bound domain collaborators.
func NewDefinitionService(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, hooks crossspacecontract.Hooks, opts ...definition.Option) *definition.Service {
	workItems := newWorkItemPipelineService(tx, hooks)
	events := newProjectEvents(hooks)
	options := []definition.Option{
		definition.WithSpacePermissionGroupMutations(identities),
		definition.WithProjectBusinessLineAccess(func(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID string) error {
			return domainworkitem.AuthorizeProjectWorkItemsReadTx(ctx, tx, definitionWorkItemActor(actor), projectID)
		}),
		definition.WithSearchWriter(domainsearch.Writer()),
		definition.WithNotificationWriter(domainnotification.Writer()),
		definition.WithViewsWriter(domainviews.Writer()),
		definition.WithPlanningWriter(domainplanning.NewDateRuleBindingsWriter(planningcontract.ProjectEventWriterFunc(events.appendPlanningEvent), workItems.Writer().RecordNodeReads)),
		definition.WithRecordNumberSeriesWriter(domainworkitem.PersistRecordNumberSeriesTx),
		definition.WithTemplateSampleSeeder(workItems.TemplateSampleSeeder()),
		definition.WithProjectRoleDefaultCollaborator(domainworkitem.ProjectRoleDefaultCollaborator()),
		definition.WithWorkflowUpgradeBatchExecutor(workItems.WorkflowUpgradeBatchExecutor()),
		definition.WithProjectEventAppender(func(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, eventType string, resource definitioncontract.SpaceEventResource, data any) error {
			return events.AppendProjectEvent(ctx, tx, definitionWorkItemActor(actor), projectID, eventType,
				workitemcontract.ProjectEventResource{Type: resource.Type, ID: resource.ID, Revision: resource.Revision}, data)
		}),
		definition.WithProjectMemberWorkItemCleanup(definitionProjectMemberCleanup{events: events}),
		definition.WithCrossSpaceHooks(hooks),
	}
	return definition.NewService(tx, append(options, opts...)...)
}

func definitionWorkItemActor(actor definition.Actor) workitemcontract.Actor {
	return workitemcontract.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID}
}

type definitionProjectMemberCleanup struct {
	events workitemcontract.ProjectEventWriter
}

func (c definitionProjectMemberCleanup) ClearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	return domainworkitem.ClearInactiveMemberAssignmentsTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	return domainworkitem.ClearMemberRecordRolesTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberNodeAssignees(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	return domainworkitem.ClearMemberNodeAssigneesTx(ctx, tx, c.events, definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) InvalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	ctx = notificationcontract.WithWriter(ctx, domainnotification.Writer())
	return domainworkitem.InvalidateMemberNodeVotesTx(ctx, tx, c.events, domainplanning.NodeStartWriter(), definitionWorkItemActor(actor), projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearProjectRoleDefaultMember(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	return domainworkitem.ClearProjectRoleDefaultMemberTx(ctx, tx, tenantID, projectID, memberID)
}

func (svc service) definitionHandler() *definitionapi.Handler {
	return definitionapi.NewHandler(svc.definition, definitionapi.Hooks{
		JSONBodyLimit:                            maxJSONBody,
		ConfigJSONBodyLimit:                      maxConfigJSONBody,
		ReadJSON:                                 readJSONInto,
		ValidateObject:                           validateObject,
		ValidateObjectMembers:                    validateObjectMembers,
		ValidateObjectProperties:                 validateObjectProperties,
		ValidateConfigurationJSON:                validateConfigurationJSON,
		ReadConfigurationValue:                   readConfigurationValue,
		ValidateDefinitionProperties:             validateDefinitionProperties,
		ValidateCrossProjectDateRuleBindingArray: planningapi.ValidateCrossProjectDateRuleBindingArray,
		ValidateAutomationTemplates:              automationAuthoringValidation().Templates,
		ValidateTemplateSavedViewJSON: func(raw json.RawMessage) error {
			return viewsValidationOnlyHooks().ValidateTemplateSavedViewJSON(raw)
		},
		ValidateRoleAppearanceOverrides: validateRoleAppearanceOverridesJSON,
		NonnegativeJSONRevision:         nonnegativeJSONRevision,
		ValidIdentifier:                 validIdentifier,
		ValidIdentifiers:                validIdentifiers,
		ValidUniqueIdentifiers:          validUniqueIdentifiers,
		ValidRecordPlanPreviewHash:      validRecordPlanPreviewHash,
		ValidNodeConclusionComment:      validNodeConclusionComment,
		ReadIdempotencyKey:              readIdempotencyKey,
		ReadRecordPageValues: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (definition.RecordPageQuery, bool) {
			page, ok := readRecordPageValues(ctx, values, cursorLimit)
			return definition.RecordPageQuery(page), ok
		},
		ReadRecycleBinPage: func(ctx kratoshttp.Context) (definition.RecordPageQuery, bool) {
			page, ok := readRecycleBinPage(ctx)
			return definition.RecordPageQuery(page), ok
		},
		ReadLifecycleDeleteRevision:   readLifecycleDeleteRevision,
		ReadRecycleBinRestoreRevision: readRecycleBinRestoreRevision,
		ReadPermissionGroupCreate: func(ctx kratoshttp.Context) (identitycontract.CreateTenantPermissionGroupInput, bool) {
			return identityapi.ReadPermissionGroupCreate(ctx, readPermissionGroupJSON, writeError)
		},
		ReadPermissionGroupUpdate: func(ctx kratoshttp.Context) (identitycontract.UpdateTenantPermissionGroupInput, bool) {
			return identityapi.ReadPermissionGroupUpdate(ctx, readPermissionGroupJSON, writeError)
		},
		ValidPermissionGroupDepartmentIDs: identityapi.ValidPermissionGroupDepartmentIDs,
		WriteError:                        writeError,
		HandleError:                       svc.storeError,
	})
}

func (svc service) bindDefinition(method, path string, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, definition.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			requestID := authenticated.requestID
			if svc.definition == nil {
				return svc.storeError(ctx, requestID, errors.New("definition service not configured"))
			}
			return handle(ctx, definition.Actor{Subject: subject, Bearer: authenticated.bearer, RequestID: requestID})
		}),
	}
}
