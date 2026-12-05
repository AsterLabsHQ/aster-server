package errs

import (
	"net/http"
	"slices"
)

// Standardized E6 error codes shared across platform, domain, and API layers.
const (
	// Authentication and credential boundary errors.
	CodeUnauthenticated            = "unauthenticated"
	CodeInvalidMemberAccessToken   = "invalid_member_access_token"
	CodeInvalidApplicationToken    = "invalid_application_token"
	CodeInvalidClient              = "invalid_client"
	CodeInsufficientScope          = "insufficient_scope"
	CodeCSRFTokenRequired          = "csrf_token_required"
	CodeSessionRequired            = "session_required"
	CodeApplicationOperationDenied = "application_operation_forbidden"

	// Authorization boundary errors.
	CodeTenantMembershipRequired = "tenant_membership_required"
	CodeTenantAdminRequired      = "tenant_admin_required"
	CodePlatformAdminRequired    = "platform_admin_required"
	CodeProjectReadOnly          = "project_read_only"

	// Concealed 404 denial codes (non-interference: unauthorized looks identical to absent).
	CodeProjectNotFound = "project_not_found"
	CodeRecordNotFound  = "record_not_found"
	CodeSpaceNotFound   = "space_not_found"

	// Non-concealed resource lookup codes.
	CodeHolidayCalendarNotFound = "holiday_calendar_not_found"
	CodeTenantMemberNotFound    = "tenant_member_not_found"

	// Request and transport validation codes.
	CodeInvalidPath           = "invalid_path"
	CodeInvalidIdentifier     = "invalid_identifier"
	CodeInvalidQuery          = "invalid_query"
	CodeInvalidJSON           = "invalid_json"
	CodeInvalidRevision       = "invalid_revision"
	CodeInvalidIdempotencyKey = "invalid_idempotency_key"
	CodeBodyTooLarge          = "body_too_large"
	CodeUnsupportedMediaType  = "unsupported_media_type"

	// Planning holiday calendar validation codes.
	CodeInvalidHolidayRegion   = "invalid_holiday_region"
	CodeInvalidHolidayYear     = "invalid_holiday_year"
	CodeInvalidHolidayCalendar = "invalid_holiday_calendar"
	CodeDuplicateHolidayDate   = "duplicate_holiday_date"

	// Conflict and optimistic concurrency codes.
	CodeConflict           = "conflict"
	CodeStaleRevision      = "stale_revision"
	CodeMemberUserRequired = "member_user_required"

	// Server and request lifecycle codes (never expose internal causes).
	CodeInternal  = "internal"
	CodeCancelled = "cancelled"
	CodeTimeout   = "timeout"
)

// Standard WWW-Authenticate header values frozen by the E6 error contract.
const (
	WWWAuthenticateBearer            = "Bearer"
	WWWAuthenticateInvalidToken      = `Bearer error="invalid_token"`
	WWWAuthenticateInsufficientScope = `Bearer error="insufficient_scope"`
	WWWAuthenticateBasicApplications = `Basic realm="ones-applications"`
)

// CatalogEntry freezes the wire contract of a standardized public error code.
type CatalogEntry struct {
	Code            string
	Status          int
	WWWAuthenticate string
	ConcealedDenial bool
	HasDetails      bool
	Summary         string
}

var catalogEntries = []CatalogEntry{
	// 400 Bad Request
	{Code: CodeInvalidPath, Status: http.StatusBadRequest, Summary: "Malformed path parameter or resource identifier"},
	{Code: CodeInvalidIdentifier, Status: http.StatusBadRequest, Summary: "Malformed domain identifier in request body or query"},
	{Code: CodeInvalidQuery, Status: http.StatusBadRequest, Summary: "Unsupported, duplicated, or malformed query parameters"},
	{Code: CodeInvalidJSON, Status: http.StatusBadRequest, Summary: "Malformed JSON object, unknown field, duplicate key, or explicit null"},
	{Code: CodeInvalidRevision, Status: http.StatusBadRequest, Summary: "Missing or invalid optimistic concurrency revision token"},
	{Code: CodeInvalidIdempotencyKey, Status: http.StatusBadRequest, Summary: "Invalid or missing Idempotency-Key header"},
	{Code: CodeInvalidHolidayRegion, Status: http.StatusBadRequest, Summary: "Holiday calendar region does not match uppercase region code format"},
	{Code: CodeInvalidHolidayYear, Status: http.StatusBadRequest, Summary: "Holiday calendar year is outside [1970, 2100]"},
	{Code: CodeInvalidHolidayCalendar, Status: http.StatusBadRequest, Summary: "Holiday calendar day list violates date, year, count, or name constraints"},
	{Code: CodeDuplicateHolidayDate, Status: http.StatusBadRequest, Summary: "Holiday calendar contains duplicate dates within the same year"},

	// 401 Unauthorized
	{Code: CodeUnauthenticated, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateBearer, Summary: "Missing or unrecognized session cookie or bearer credential"},
	{Code: CodeInvalidMemberAccessToken, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateInvalidToken, Summary: "Member personal access token is invalid, expired, or revoked"},
	{Code: CodeInvalidApplicationToken, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateInvalidToken, Summary: "Application installation bearer token is invalid, expired, or revoked"},
	{Code: CodeInvalidClient, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateBasicApplications, Summary: "OAuth client credentials are invalid or unrecognized"},

	// 403 Forbidden
	{Code: CodeInsufficientScope, Status: http.StatusForbidden, WWWAuthenticate: WWWAuthenticateInsufficientScope, Summary: "Application token lacks required OAuth scope"},
	{Code: CodeApplicationOperationDenied, Status: http.StatusForbidden, Summary: "Operation requires a human member identity and forbids application tokens"},
	{Code: CodeCSRFTokenRequired, Status: http.StatusForbidden, Summary: "State-changing browser session request is missing a valid CSRF token"},
	{Code: CodeSessionRequired, Status: http.StatusForbidden, Summary: "Credential management operation requires an interactive browser session"},
	{Code: CodeTenantMembershipRequired, Status: http.StatusForbidden, Summary: "Caller is not an active member of the tenant"},
	{Code: CodeTenantAdminRequired, Status: http.StatusForbidden, Summary: "Operation requires active tenant administrator privileges"},
	{Code: CodePlatformAdminRequired, Status: http.StatusForbidden, Summary: "Operation requires active platform administrator privileges"},
	{Code: CodeProjectReadOnly, Status: http.StatusForbidden, Summary: "Member holds viewer role and cannot mutate project state"},

	// 404 Not Found (concealed denials and missing resources)
	{Code: CodeProjectNotFound, Status: http.StatusNotFound, ConcealedDenial: true, Summary: "Project does not exist, is inactive, or is outside caller authority"},
	{Code: CodeRecordNotFound, Status: http.StatusNotFound, ConcealedDenial: true, Summary: "Work item does not exist or is concealed from caller"},
	{Code: CodeSpaceNotFound, Status: http.StatusNotFound, ConcealedDenial: true, Summary: "Space does not exist, is inactive, or is outside caller authority"},
	{Code: CodeHolidayCalendarNotFound, Status: http.StatusNotFound, Summary: "Regional holiday calendar for the specified region and year does not exist"},
	{Code: CodeTenantMemberNotFound, Status: http.StatusNotFound, Summary: "Tenant member does not exist or is inactive"},

	// 409 Conflict
	{Code: CodeConflict, Status: http.StatusConflict, HasDetails: true, Summary: "Request conflicts with current resource or idempotency state"},
	{Code: CodeStaleRevision, Status: http.StatusConflict, Summary: "Supplied revision no longer matches the persisted version"},
	{Code: CodeMemberUserRequired, Status: http.StatusConflict, Summary: "Member is not bound to an active global user account"},

	// 413 / 415 Transport errors
	{Code: CodeBodyTooLarge, Status: http.StatusRequestEntityTooLarge, Summary: "Request body exceeds the operation byte limit"},
	{Code: CodeUnsupportedMediaType, Status: http.StatusUnsupportedMediaType, Summary: "Request Content-Type is not supported by the operation"},

	// 5xx Lifecycle and masked internal errors
	{Code: CodeInternal, Status: http.StatusInternalServerError, Summary: "Unexpected server failure masked from clients"},
	{Code: CodeCancelled, Status: http.StatusServiceUnavailable, Summary: "Request context was cancelled before completion"},
	{Code: CodeTimeout, Status: http.StatusGatewayTimeout, Summary: "Request exceeded its server deadline"},
}

var catalogIndex = func() map[string]CatalogEntry {
	index := make(map[string]CatalogEntry, len(catalogEntries))
	for _, entry := range catalogEntries {
		index[entry.Code] = entry
	}
	return index
}()

// Catalog returns a defensive copy of all standardized E6 error catalog entries.
func Catalog() []CatalogEntry {
	return slices.Clone(catalogEntries)
}

// Lookup finds a standardized E6 error catalog entry by code.
func Lookup(code string) (CatalogEntry, bool) {
	entry, ok := catalogIndex[code]
	return entry, ok
}
