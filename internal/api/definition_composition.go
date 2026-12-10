package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionapi "ones.local/backend/internal/api/definition"
	identityapi "ones.local/backend/internal/api/identity"
	planningapi "ones.local/backend/internal/api/planning"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit"
	"ones.local/backend/internal/domain/definition"
	domainnotification "ones.local/backend/internal/domain/notification"
	domainplanning "ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/identitycontract"
	"ones.local/backend/internal/notificationkit"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/workitemkit"
)

// NewDefinitionService connects transactional Identity commands, domain/search
// catalog indexing, domain/views and domain/planning writers, project access,
// and narrow work-item/event collaborators.
func NewDefinitionService(tx *platformdb.TxManager, identities definition.SpacePermissionGroupMutations, opts ...definition.Option) *definition.Service {
	workItems := newWorkItemPipelineService(tx, nil, crossspacekit.Hooks{})
	all := make([]definition.Option, 0, len(opts)+12)
	all = append(all,
		definition.WithSpacePermissionGroupMutations(identities),
		definition.WithProjectBusinessLineAccess(authorizeDefinitionProjectBusinessLines),
		definition.WithSearchWriter(domainsearch.Writer()),
		definition.WithNotificationWriter(domainnotification.Writer()),
		definition.WithViewsWriter(domainviews.Writer()),
		definition.WithPlanningWriter(domainplanning.NewDateRuleBindingsWriter(planningkit.ProjectEventWriterFunc(store.AppendPlanningProjectEventTx), workItems.Writer().RecordNodeReads)),
		definition.WithRecordNumberSeriesWriter(domainworkitem.PersistRecordNumberSeriesTx),
		definition.WithTemplateSampleSeeder(workItems.TemplateSampleSeeder()),
		definition.WithProjectRoleDefaultCollaborator(domainworkitem.ProjectRoleDefaultCollaborator()),
		definition.WithWorkflowUpgradeBatchExecutor(workItems.WorkflowUpgradeBatchExecutor()),
		definition.WithProjectEventAppender(definitionProjectEventAppender(nil)),
		definition.WithProjectMemberWorkItemCleanup(definitionProjectMemberCleanup{}),
	)
	if tx != nil && tx.DB() != nil {
		all = append(all, definition.WithCrossSpaceHooks(NewCrossSpaceService(tx.DB()).Hooks()))
	}
	all = append(all, opts...)
	return definition.NewService(tx, all...)
}

// WithDefinitionStore binds Definition's narrow project-event and work-item
// collaborators to repo's notification and cross-space event hooks.
func WithDefinitionStore(repo *store.Store) definition.Option {
	return func(svc *definition.Service) {
		workItems := newWorkItemPipelineService(nil, repo, repo.CrossSpaceHooks())
		definition.WithProjectEventAppender(definitionProjectEventAppender(repo))(svc)
		definition.WithProjectMemberWorkItemCleanup(definitionProjectMemberCleanup{repo: repo})(svc)
		definition.WithTemplateSampleSeeder(workItems.TemplateSampleSeeder())(svc)
		definition.WithWorkflowUpgradeBatchExecutor(workItems.WorkflowUpgradeBatchExecutor())(svc)
	}
}

func definitionPrincipal(actor definition.Actor) (store.Principal, error) {
	principal := store.Principal{TenantID: actor.TenantID(), MemberID: actor.MemberID(), RequestID: actor.RequestID}
	if actor.Kind() == authz.Installation {
		var err error
		principal, err = store.PrincipalFromInstallationBearer(actor.Bearer)
		if err != nil {
			return store.Principal{}, invalidDefinitionApplicationToken()
		}
		principal.RequestID = actor.RequestID
	}
	return principal, nil
}

func authorizeDefinitionProjectBusinessLines(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID string) error {
	principal, err := definitionPrincipal(actor)
	if err != nil {
		return err
	}
	return store.AuthorizeProjectBusinessLinesTx(ctx, tx, principal, projectID)
}

func definitionProjectEventAppender(repo *store.Store) definition.ProjectEventAppender {
	return func(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, eventType string, resource definitionkit.SpaceEventResource, data any) error {
		principal, err := definitionPrincipal(actor)
		if err != nil {
			return err
		}
		return store.AppendDefinitionProjectEventTx(ctx, tx, repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
	}
}

type definitionProjectMemberCleanup struct {
	repo *store.Store
}

func (c definitionProjectMemberCleanup) ClearInactiveMemberAssignments(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	principal, err := definitionPrincipal(actor)
	if err != nil {
		return err
	}
	events := workitemkit.ProjectEventWriterFunc(func(ctx context.Context, tx *sql.Tx, _ workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any) error {
		return store.AppendDefinitionProjectEventTx(ctx, tx, c.repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
	})
	return domainworkitem.ClearInactiveMemberAssignmentsTx(ctx, tx, events, workitemkit.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}, projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberRecordRoles(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	principal, err := definitionPrincipal(actor)
	if err != nil {
		return err
	}
	events := workitemkit.ProjectEventWriterFunc(func(ctx context.Context, tx *sql.Tx, _ workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any) error {
		return store.AppendDefinitionProjectEventTx(ctx, tx, c.repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
	})
	return domainworkitem.ClearMemberRecordRolesTx(ctx, tx, events, workitemkit.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}, projectID, memberID)
}

func (c definitionProjectMemberCleanup) ClearMemberNodeAssignees(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	principal, err := definitionPrincipal(actor)
	if err != nil {
		return err
	}
	events := workitemkit.ProjectEventWriterFunc(func(ctx context.Context, tx *sql.Tx, _ workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any) error {
		return store.AppendDefinitionProjectEventTx(ctx, tx, c.repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
	})
	return domainworkitem.ClearMemberNodeAssigneesTx(ctx, tx, events, workitemkit.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}, projectID, memberID)
}

func (c definitionProjectMemberCleanup) InvalidateMemberNodeVotes(ctx context.Context, tx *sql.Tx, actor definition.Actor, projectID, memberID string) error {
	principal, err := definitionPrincipal(actor)
	if err != nil {
		return err
	}
	events := workitemkit.ProjectEventWriterFunc(func(ctx context.Context, tx *sql.Tx, _ workitemkit.Actor, projectID, eventType string, resource workitemkit.ProjectEventResource, data any) error {
		return store.AppendDefinitionProjectEventTx(ctx, tx, c.repo, principal, projectID, eventType, resource.Type, resource.ID, resource.Revision, data)
	})
	ctx = notificationkit.WithWriter(ctx, domainnotification.Writer())
	return domainworkitem.InvalidateMemberNodeVotesTx(ctx, tx, events, domainplanning.NodeStartWriter(), workitemkit.Actor{
		Subject:   actor.Subject,
		Bearer:    actor.Bearer,
		RequestID: actor.RequestID,
	}, projectID, memberID)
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
