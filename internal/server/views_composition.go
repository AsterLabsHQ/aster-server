package server

import (
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	panoramaapi "github.com/AsterLabsHQ/aster-server/internal/service/panorama"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
	viewsapi "github.com/AsterLabsHQ/aster-server/internal/service/views"
)

const maxPanoramaViewJSONBody = 1 << 20

func viewsValidationOnlyHooks() viewsapi.Hooks {
	return viewsapi.Hooks{
		JSONBodyLimit:             maxJSONBody,
		RecordValueJSONBodyLimit:  maxRecordValueJSONBody,
		PanoramaViewJSONBodyLimit: maxPanoramaViewJSONBody,
		ValidateObject:            validateObject,
		ValidateObjectMembers:     validateObjectMembers,
		ValidateObjectProperties:  validateObjectProperties,
		ValidIdentifier:           validIdentifier,
		ValidIdentifiers:          validIdentifiers,
		RequestHasBody:            requestHasBody,
		ValidateRecordFilter: func(raw json.RawMessage) error {
			nodes := viewsmodel.MaxRecordFilterNodes
			return validateRecordFilterJSON(raw, 1, &nodes)
		},
		ValidateFormulaSort:      validateRecordFormulaSortJSON,
		ValidateFieldSorts:       validateRecordFieldSortsJSON,
		ValidateBusinessLine:     validateBusinessLineFilterJSON,
		ValidateTreeSettings:     validateProjectTreeViewSettingsJSON,
		ValidateScheduleSettings: validateProjectViewScheduleSettingsJSON,
		ValidateWorkloadDefaults: panoramaapi.ValidateWorkloadTimelineDefaultsJSON,
		ValidateMetricDisplay: func(raw json.RawMessage) error {
			return validateMetricChartDisplayJSON(raw)
		},
		ValidateTeamIDs: func(raw json.RawMessage) error {
			return validatePlanningIdentifierList(raw, 1, 20, canonicalPlanningUUID)
		},
	}
}

func (svc service) viewsWriteHandler() *viewsapi.WriteHandler {
	hooks := viewsValidationOnlyHooks()
	hooks.ReadJSON = func(ctx kratoshttp.Context, limit int64, dst any, validate func([]byte) error) bool {
		return readJSONInto(ctx, limit, validate, dst)
	}
	hooks.ReadRecycleBinPage = func(ctx kratoshttp.Context) (viewsmodel.RecordPageQuery, bool) {
		page, ok := readRecycleBinPage(ctx)
		return viewsmodel.RecordPageQuery(page), ok
	}
	hooks.ReadRecycleBinRestoreRev = readRecycleBinRestoreRevision
	hooks.WriteError = writeError
	hooks.WriteJSONError = writeJSONError
	hooks.HandleError = svc.storeError
	return viewsapi.NewWriteHandler(svc.viewsWrite, hooks)
}

func (svc service) bindViews(binding routeauth.Binding, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, viewsmodel.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := routeauth.HTTPEntry{Binding: binding, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		owner: conf.RoleInsights,
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			requestID := authenticated.requestID
			actor := viewsmodel.Actor{Subject: subject, RequestID: requestID}
			if authenticated.credential == authz.CredentialInstallationToken {
				var err error
				actor.Bearer, err = authz.NewInstallationBearer(subject, authenticated.bearer.TokenDigest())
				if err != nil {
					return svc.storeError(ctx, requestID, invalidViewsApplicationToken())
				}
			}
			return handle(ctx, actor)
		}),
	}
}

func invalidViewsApplicationToken() error {
	return &errs.Error{Status: http.StatusUnauthorized, Code: "invalid_token", Message: "应用访问令牌无效或已过期"}
}
