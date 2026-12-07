package api

import (
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	panoramaapi "ones.local/backend/internal/api/panorama"
	viewsapi "ones.local/backend/internal/api/views"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/definition"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/viewskit"
)

const maxPanoramaViewJSONBody = 1 << 20

// NewViewsService constructs the L3 views write domain service wired with
// definition space audit writers, domain/search catalog title writer, and
// legacy read/metrics collaborators.
func NewViewsService(tx *platformdb.TxManager, holidays store.RegionalHolidayReader) *domainviews.Service {
	collaborators := store.ViewsCollaborators(holidays)
	collaborators.SpaceAudit = definition.AppendSpaceEventTx
	collaborators.CatalogSearchTitle = viewskit.CatalogSearchTitleWriterFunc(domainsearch.Writer().WriteCatalogTitle)
	return domainviews.NewService(tx, collaborators)
}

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
			nodes := 32
			return validateRecordFilterJSON(raw, 1, &nodes)
		},
		ValidateFormulaSort:      validateRecordFormulaSortJSON,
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
	hooks.ReadRecycleBinPage = func(ctx kratoshttp.Context) (viewskit.RecordPageQuery, bool) {
		page, ok := readRecycleBinPage(ctx)
		return viewskit.RecordPageQuery(page), ok
	}
	hooks.ReadRecycleBinRestoreRev = readRecycleBinRestoreRevision
	hooks.WriteError = writeError
	hooks.WriteJSONError = writeJSONError
	hooks.HandleError = svc.storeError
	return viewsapi.NewWriteHandler(svc.viewsWrite, hooks)
}

func (svc service) bindViews(method, path string, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, viewskit.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			requestID := authenticated.actor.RequestID
			actor := viewskit.Actor{Subject: subject, RequestID: requestID}
			if authenticated.credential == authz.CredentialInstallationToken {
				var err error
				actor.Bearer, err = authz.NewInstallationBearer(subject, authenticated.installationTokenDigest)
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
