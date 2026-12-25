package httperr

import (
	"net/http"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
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
	// PublicServerError reports whether this 5xx error code and its message
	// may be returned verbatim to clients instead of being masked as 500 internal.
	// Details are forwarded only when HasDetails is also true; otherwise MapHTTP
	// strips Details to nil.
	PublicServerError bool
	Summary           string
}

var catalogEntries = []CatalogEntry{
	// 400 Bad Request
	{Code: errs.CodeInvalidPath, Status: http.StatusBadRequest, Summary: "Malformed path parameter or resource identifier"},
	{Code: errs.CodeInvalidIdentifier, Status: http.StatusBadRequest, Summary: "Malformed domain identifier in request body or query"},
	{Code: errs.CodeInvalidQuery, Status: http.StatusBadRequest, Summary: "Unsupported, duplicated, or malformed query parameters"},
	{Code: errs.CodeInvalidJSON, Status: http.StatusBadRequest, Summary: "Malformed JSON object, unknown field, duplicate key, or explicit null"},
	{Code: errs.CodeInvalidRevision, Status: http.StatusBadRequest, Summary: "Missing or invalid optimistic concurrency revision token"},
	{Code: errs.CodeInvalidIdempotencyKey, Status: http.StatusBadRequest, Summary: "Invalid or missing Idempotency-Key header"},
	{Code: errs.CodeInvalidHolidayRegion, Status: http.StatusBadRequest, Summary: "Holiday calendar region does not match uppercase region code format"},
	{Code: errs.CodeInvalidHolidayYear, Status: http.StatusBadRequest, Summary: "Holiday calendar year is outside [1970, 2100]"},
	{Code: errs.CodeInvalidHolidayCalendar, Status: http.StatusBadRequest, Summary: "Holiday calendar day list violates date, year, count, or name constraints"},
	{Code: errs.CodeDuplicateHolidayDate, Status: http.StatusBadRequest, Summary: "Holiday calendar contains duplicate dates within the same year"},

	// 401 Unauthorized
	{Code: errs.CodeUnauthenticated, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateBearer, Summary: "Missing or unrecognized session cookie or bearer credential"},
	{Code: errs.CodeInvalidMemberAccessToken, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateInvalidToken, Summary: "Member personal access token is invalid, expired, or revoked"},
	{Code: errs.CodeInvalidApplicationToken, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateInvalidToken, Summary: "Application installation bearer token is invalid, expired, or revoked"},
	{Code: errs.CodeInvalidClient, Status: http.StatusUnauthorized, WWWAuthenticate: WWWAuthenticateBasicApplications, Summary: "OAuth client credentials are invalid or unrecognized"},

	// 403 Forbidden
	{Code: errs.CodeInsufficientScope, Status: http.StatusForbidden, WWWAuthenticate: WWWAuthenticateInsufficientScope, Summary: "Application token lacks required OAuth scope"},
	{Code: errs.CodeApplicationOperationDenied, Status: http.StatusForbidden, Summary: "Operation requires a human member identity and forbids application tokens"},
	{Code: errs.CodeCSRFTokenRequired, Status: http.StatusForbidden, Summary: "State-changing browser session request is missing a valid CSRF token"},
	{Code: errs.CodeSessionRequired, Status: http.StatusForbidden, Summary: "Credential management operation requires an interactive browser session"},
	{Code: errs.CodeTenantMembershipRequired, Status: http.StatusForbidden, Summary: "Caller is not an active member of the tenant"},
	{Code: errs.CodeTenantAdminRequired, Status: http.StatusForbidden, Summary: "Operation requires active tenant administrator privileges"},
	{Code: errs.CodePlatformAdminRequired, Status: http.StatusForbidden, Summary: "Operation requires active platform administrator privileges"},
	{Code: errs.CodeProjectReadOnly, Status: http.StatusForbidden, Summary: "Member holds viewer role and cannot mutate project state"},

	// 404 Not Found (concealed denials and missing resources)
	{Code: errs.CodeProjectNotFound, Status: http.StatusNotFound, ConcealedDenial: true, Summary: "Project does not exist, is inactive, or is outside caller authority"},
	{Code: errs.CodeRecordNotFound, Status: http.StatusNotFound, ConcealedDenial: true, Summary: "Work item does not exist or is concealed from caller"},
	{Code: errs.CodeSpaceNotFound, Status: http.StatusNotFound, ConcealedDenial: true, Summary: "Space does not exist, is inactive, or is outside caller authority"},
	{Code: errs.CodeHolidayCalendarNotFound, Status: http.StatusNotFound, Summary: "Regional holiday calendar for the specified region and year does not exist"},
	{Code: errs.CodeTenantMemberNotFound, Status: http.StatusNotFound, Summary: "Tenant member does not exist or is inactive"},

	// 409 Conflict
	{Code: errs.CodeConflict, Status: http.StatusConflict, HasDetails: true, Summary: "Request conflicts with current resource or idempotency state"},
	{Code: errs.CodeStaleRevision, Status: http.StatusConflict, Summary: "Supplied revision no longer matches the persisted version"},
	{Code: errs.CodeMemberUserRequired, Status: http.StatusConflict, Summary: "Member is not bound to an active global user account"},

	// 413 / 415 Transport errors
	{Code: errs.CodeBodyTooLarge, Status: http.StatusRequestEntityTooLarge, Summary: "Request body exceeds the operation byte limit"},
	{Code: errs.CodeUnsupportedMediaType, Status: http.StatusUnsupportedMediaType, Summary: "Request Content-Type is not supported by the operation"},

	// 5xx Lifecycle, public server errors, and masked internal errors
	{Code: errs.CodeInternal, Status: http.StatusInternalServerError, Summary: "Unexpected server failure masked from clients"},
	{Code: errs.CodeCancelled, Status: http.StatusServiceUnavailable, Summary: "Request context was cancelled before completion"},
	{Code: errs.CodeTimeout, Status: http.StatusGatewayTimeout, Summary: "Request exceeded its server deadline"},
	{Code: errs.CodeSearchTimeout, Status: http.StatusServiceUnavailable, PublicServerError: true, Summary: "Global search or suggestion query exceeded its server deadline"},
	{Code: errs.CodeFileStorageUnavailable, Status: http.StatusServiceUnavailable, PublicServerError: true, Summary: "The service has no file storage, or it does not answer"},
	{Code: errs.CodeDomainLookupFailed, Status: http.StatusServiceUnavailable, PublicServerError: true, Summary: "DNS TXT lookup for domain verification failed or timed out"},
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
