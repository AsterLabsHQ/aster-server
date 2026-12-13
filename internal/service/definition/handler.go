// Package definition serves the space governance and configuration HTTP contract.
package definition

import (
	"encoding/json"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	identitymodel "github.com/AsterLabsHQ/aster-server/internal/biz/identity/model"
)

// Hooks reuse the primary HTTP adapter's request validation and error format.
type Hooks struct {
	JSONBodyLimit                            int64
	ConfigJSONBodyLimit                      int64
	ReadJSON                                 func(kratoshttp.Context, int64, func([]byte) error, any) bool
	ValidateObject                           func([]byte) error
	ValidateObjectMembers                    func([]byte, bool, func(string, json.RawMessage) error, ...string) error
	ValidateObjectProperties                 func([]byte, ...string) error
	ValidateConfigurationJSON                func([]byte) error
	ReadConfigurationValue                   func(*json.Decoder, int) error
	ValidateDefinitionProperties             func([]byte) error
	ValidateCrossProjectDateRuleBindingArray func(json.RawMessage) error
	ValidateAutomationTemplates              func(json.RawMessage) error
	ValidateTemplateSavedViewJSON            func(json.RawMessage) error
	ValidateRoleAppearanceOverrides          func([]byte, bool) error
	NonnegativeJSONRevision                  func(json.RawMessage) bool
	ValidIdentifier                          func(string) bool
	ValidIdentifiers                         func([]string) bool
	ValidUniqueIdentifiers                   func([]string, int) bool
	ValidRecordPlanPreviewHash               func(string) bool
	ValidNodeConclusionComment               func(string) bool
	ReadIdempotencyKey                       func(kratoshttp.Context) (string, bool)
	ReadRecordPageValues                     func(kratoshttp.Context, url.Values, int) (definitionbiz.RecordPageQuery, bool)
	ReadRecycleBinPage                       func(kratoshttp.Context) (definitionbiz.RecordPageQuery, bool)
	ReadLifecycleDeleteRevision              func(kratoshttp.Context, string) (int64, bool)
	ReadRecycleBinRestoreRevision            func(kratoshttp.Context, string) (int64, bool)
	ReadPermissionGroupCreate                func(kratoshttp.Context) (identitymodel.CreateTenantPermissionGroupInput, bool)
	ReadPermissionGroupUpdate                func(kratoshttp.Context) (identitymodel.UpdateTenantPermissionGroupInput, bool)
	ValidPermissionGroupDepartmentIDs        func([]string) bool
	WriteError                               func(kratoshttp.Context, int, string, string) error
	HandleError                              func(kratoshttp.Context, string, error) error
}

type Handler struct {
	service definitionbiz.Repo
	hooks   Hooks
}

func NewHandler(service definitionbiz.Repo, hooks Hooks) *Handler {
	return &Handler{service: service, hooks: hooks}
}
