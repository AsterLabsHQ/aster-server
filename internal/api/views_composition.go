package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	panoramaapi "ones.local/backend/internal/api/panorama"
	viewsapi "ones.local/backend/internal/api/views"
	querymetrics "ones.local/backend/internal/app/query/metrics"
	querypanorama "ones.local/backend/internal/app/query/panorama"
	"ones.local/backend/internal/contracts/crossspacecontract"
	"ones.local/backend/internal/contracts/viewscontract"
	"ones.local/backend/internal/contracts/workitemcontract"
	"ones.local/backend/internal/domain/definition"
	"ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/planning"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	"ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/kernel/authz"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

const maxPanoramaViewJSONBody = 1 << 20

// NewViewsService connects view commands with the definition, work-item,
// panorama, and metrics owners inside the caller's write transaction.
func NewViewsService(tx *platformdb.TxManager, holidays func(context.Context, *sql.Tx, string) (*planning.RegionalHolidayLookup, error), hooks crossspacecontract.Hooks) *domainviews.Service {
	events := newProjectEvents(hooks)
	return domainviews.NewService(tx, viewscontract.Collaborators{
		SpaceAudit:         definition.AppendSpaceEventTx,
		CatalogSearchTitle: viewscontract.CatalogSearchTitleWriterFunc(domainsearch.Writer().WriteCatalogTitle),
		ProjectEvents: viewscontract.ProjectEventWriterFunc(func(ctx context.Context, tx *sql.Tx, actor viewscontract.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
			return events.AppendProjectEvent(ctx, tx, workitemcontract.Actor{Subject: actor.Subject, Bearer: actor.Bearer, RequestID: actor.RequestID},
				projectID, eventType, workitemcontract.ProjectEventResource{Type: resourceType, ID: resourceID, Revision: revision}, details)
		}),
		SnapshotCalculator: querymetrics.SnapshotCalculator(holidays, definition.AuthorizeDetailMetricSnapshotTx),
		ProjectViews:       domainviews.ProjectViewCommands(definition.ReadProjectViewCatalogTx, identity.RequireTenantAdminTx),
		PanoramaViews:      querypanorama.ViewCommands(domainviews.CheckPanoramaViewRecordsTx),
		Metrics: querymetrics.ViewCommands(workitem.AuthorizeViewInstallationTx, workitem.AuthorizeViewInstallationProjectTx,
			domainviews.FindPanoramaMetricCommandSourceTx),
		RelatedViewSettings: workitem.RelatedViewSettingsCommands(),
	})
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
	hooks.ReadRecycleBinPage = func(ctx kratoshttp.Context) (viewscontract.RecordPageQuery, bool) {
		page, ok := readRecycleBinPage(ctx)
		return viewscontract.RecordPageQuery(page), ok
	}
	hooks.ReadRecycleBinRestoreRev = readRecycleBinRestoreRevision
	hooks.WriteError = writeError
	hooks.WriteJSONError = writeJSONError
	hooks.HandleError = svc.storeError
	return viewsapi.NewWriteHandler(svc.viewsWrite, hooks)
}

func (svc service) bindViews(method, path string, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, viewscontract.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: method, Path: path, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			requestID := authenticated.requestID
			actor := viewscontract.Actor{Subject: subject, RequestID: requestID}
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
