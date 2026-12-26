package server

import (
	"encoding/json"
	"errors"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
	crossspaceapi "github.com/AsterLabsHQ/aster-server/internal/service/crossspace"
	planningapi "github.com/AsterLabsHQ/aster-server/internal/service/planning"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
	workitemapi "github.com/AsterLabsHQ/aster-server/internal/service/workitem"
)

type workItemCrossSpaceAttachAdapter struct {
	service crossspaceapi.Service
}

func (a workItemCrossSpaceAttachAdapter) credentialContext(ctx kratoshttp.Context, actor workitemmodel.Actor) kratoshttp.Context {
	return crossspaceapi.WithCredentials(ctx, actor.Subject, actor.Bearer)
}

func (a workItemCrossSpaceAttachAdapter) Preview(ctx kratoshttp.Context, actor workitemmodel.Actor, projectID, recordID string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, items []crossspacemodel.RelatedViewAttachTarget,
) (crossspacemodel.RelatedViewAttachPreview, error) {
	return a.service.PreviewCrossSpaceRelatedViewAttach(a.credentialContext(ctx, actor), actor.Subject, actor.RequestID, projectID, recordID, guard, items)
}

func (a workItemCrossSpaceAttachAdapter) Attach(ctx kratoshttp.Context, actor workitemmodel.Actor, projectID, recordID string,
	guard crossspacemodel.CrossSpaceRelatedViewGuard, items []crossspacemodel.RelatedViewAttachTarget, previewHash string,
) ([]crossspacemodel.CrossSpaceRecordLink, error) {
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
	return workitemapi.NewHandler(svc.workItem, svc.workItemBatches, svc.workItemPresets, svc.workItemSelection, svc.workItemProjects, workitemapi.Hooks{
		JSONBodyLimit:                       maxJSONBody,
		ConfigJSONBodyLimit:                 maxConfigJSONBody,
		RecordValueJSONBodyLimit:            maxRecordValueJSONBody,
		RecordRowsJSONBodyLimit:             maxRecordRowsJSONBody,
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
		ReadRecordPage: func(ctx kratoshttp.Context) (workitembiz.RecordPageQuery, bool) {
			page, ok := readRecordPage(ctx)
			return workitembiz.RecordPageQuery(page), ok
		},
		ReadRecordPageValues: func(ctx kratoshttp.Context, values url.Values, cursorLimit int) (workitembiz.RecordPageQuery, bool) {
			page, ok := readRecordPageValues(ctx, values, cursorLimit)
			return workitembiz.RecordPageQuery(page), ok
		},
		ReadRecycleBinPage: func(ctx kratoshttp.Context) (workitembiz.RecordPageQuery, bool) {
			page, ok := readRecycleBinPage(ctx)
			return workitembiz.RecordPageQuery(page), ok
		},
		CrossSpaceAttach: crossSpaceAttach,
		WriteError:       writeError,
		HandleError:      svc.storeError,
	})
}

func (svc service) bindWorkItem(binding routeauth.Binding, credentials authz.CredentialSet,
	handle func(kratoshttp.Context, workitemmodel.Actor) error, scopes ...[]string,
) authorizationHTTPBinding {
	entry := routeauth.HTTPEntry{Binding: binding, Credentials: credentials, ApplicationScopes: scopes}
	return authorizationHTTPBinding{
		owner: conf.RoleWorkItem,
		entry: entry,
		handler: svc.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, authenticated authenticatedHTTPRequest, subject authz.Subject) error {
			return handle(ctx, workitemmodel.Actor{
				Subject: subject, Bearer: authenticated.bearer, RequestID: authenticated.requestID,
			})
		}),
	}
}

func validateCreateRecordJSON(raw []byte) error {
	var hasBusinessLine, skipBusinessLineDefault bool
	var hasPreset, emptyTitle bool
	var values json.RawMessage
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
		case "presetid":
			var id string
			if json.Unmarshal(value, &id) != nil || !workitemmodel.ValidWorkItemID(id) {
				return errors.New("invalid preset identifier")
			}
			hasPreset = true
		case "title":
			emptyTitle = string(value) == `""`
		case "values":
			values = value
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
	if hasPreset {
		// Only an omitted title inherits the preset title.
		if emptyTitle {
			return errors.New("empty work item title")
		}
		if values != nil {
			if err := validateFieldAssignmentsJSON(values); err != nil {
				return err
			}
		}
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
