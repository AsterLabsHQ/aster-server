package errs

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
	CodeInternal      = "internal"
	CodeCancelled     = "cancelled"
	CodeTimeout       = "timeout"
	CodeSearchTimeout = "search_timeout"

	CodeFileStorageUnavailable = "file_storage_unavailable"
	CodeDomainLookupFailed     = "domain_lookup_failed"
)
