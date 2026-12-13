package server

import (
	"encoding/json"
	"errors"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	definitionapi "github.com/AsterLabsHQ/aster-server/internal/service/definition"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
	planningapi "github.com/AsterLabsHQ/aster-server/internal/service/planning"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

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
		ReadRecordPageValues: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (definitionbiz.RecordPageQuery, bool) {
			page, ok := readRecordPageValues(ctx, values, cursorLimit)
			return definitionbiz.RecordPageQuery(page), ok
		},
		ReadRecycleBinPage: func(ctx kratoshttp.Context) (definitionbiz.RecordPageQuery, bool) {
			page, ok := readRecycleBinPage(ctx)
			return definitionbiz.RecordPageQuery(page), ok
		},
		ReadLifecycleDeleteRevision:   readLifecycleDeleteRevision,
		ReadRecycleBinRestoreRevision: readRecycleBinRestoreRevision,
		ReadPermissionGroupCreate: func(ctx kratoshttp.Context) (identitymodel.CreateTenantPermissionGroupInput, bool) {
			return identityapi.ReadPermissionGroupCreate(ctx, readPermissionGroupJSON, writeError)
		},
		ReadPermissionGroupUpdate: func(ctx kratoshttp.Context) (identitymodel.UpdateTenantPermissionGroupInput, bool) {
			return identityapi.ReadPermissionGroupUpdate(ctx, readPermissionGroupJSON, writeError)
		},
		ValidPermissionGroupDepartmentIDs: identityapi.ValidPermissionGroupDepartmentIDs,
		WriteError:                        writeError,
		HandleError:                       svc.storeError,
	})
}

func (svc service) bindDefinition(method, path string, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, definitionbiz.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := routeauth.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		owner: conf.RoleProject,
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			requestID := authenticated.requestID
			if svc.definition == nil {
				return svc.storeError(ctx, requestID, errors.New("definition service not configured"))
			}
			return handle(ctx, definitionbiz.Actor{Subject: subject, Bearer: authenticated.bearer, RequestID: requestID})
		}),
	}
}
