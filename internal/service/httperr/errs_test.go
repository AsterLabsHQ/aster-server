package httperr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestCatalogInvariants(t *testing.T) {
	codePattern := regexp.MustCompile(`^[a-z][a-z0-9_]{1,63}$`)
	entries := Catalog()
	if len(entries) == 0 {
		t.Fatal("error catalog must not be empty")
	}
	seen := make(map[string]bool, len(entries))
	concealedCount := 0
	for _, entry := range entries {
		if seen[entry.Code] {
			t.Fatalf("duplicate error catalog code %q", entry.Code)
		}
		seen[entry.Code] = true
		if !codePattern.MatchString(entry.Code) {
			t.Errorf("error code %q does not match snake_case format", entry.Code)
		}
		if entry.Status < 400 || entry.Status >= 600 {
			t.Errorf("error code %q has non-error HTTP status %d", entry.Code, entry.Status)
		}
		if strings.TrimSpace(entry.Summary) == "" {
			t.Errorf("error code %q is missing a summary", entry.Code)
		}
		if entry.ConcealedDenial {
			concealedCount++
			if entry.Status != http.StatusNotFound {
				t.Errorf("concealed denial %q must use HTTP 404, got %d", entry.Code, entry.Status)
			}
		}
		if entry.PublicServerError {
			if entry.Status < http.StatusInternalServerError || entry.Status >= 600 {
				t.Errorf("public server error %q must use HTTP 5xx, got %d", entry.Code, entry.Status)
			}
			switch entry.Code {
			case errs.CodeInternal, errs.CodeTimeout, errs.CodeCancelled:
				t.Errorf("code %q must never be marked PublicServerError", entry.Code)
			}
		}
		if entry.Status == http.StatusUnauthorized && entry.WWWAuthenticate == "" {
			t.Errorf("401 error %q must declare WWW-Authenticate header", entry.Code)
		}
		if entry.Code == errs.CodeInsufficientScope && entry.WWWAuthenticate != WWWAuthenticateInsufficientScope {
			t.Errorf("insufficient_scope must declare %q, got %q", WWWAuthenticateInsufficientScope, entry.WWWAuthenticate)
		}
		lookedUp, ok := Lookup(entry.Code)
		if !ok || lookedUp != entry {
			t.Errorf("Lookup(%q) = (%+v, %t), want %+v", entry.Code, lookedUp, ok, entry)
		}
		if entry.Status >= 400 && entry.Status < 500 {
			mapped := MapHTTP(errs.New(entry.Status, entry.Code, "sample"))
			if mapped.Status != entry.Status || mapped.Code != entry.Code || mapped.WWWAuthenticate != entry.WWWAuthenticate || mapped.Internal {
				t.Errorf("MapHTTP mismatch for %q: got %+v, want status=%d wwwAuth=%q", entry.Code, mapped, entry.Status, entry.WWWAuthenticate)
			}
		}
		if entry.Status >= http.StatusInternalServerError && entry.Status < 600 {
			mapped := MapHTTP(errs.New(entry.Status, entry.Code, "sensitive sample").WithDetails(map[string]any{"probe": true}))
			if entry.PublicServerError {
				if mapped.Status != entry.Status || mapped.Code != entry.Code || mapped.Message != "sensitive sample" || mapped.WWWAuthenticate != "" || mapped.Internal {
					t.Errorf("MapHTTP mismatch for public 5xx %q: got %+v, want status=%d code=%q", entry.Code, mapped, entry.Status, entry.Code)
				}
				if entry.HasDetails && mapped.Details == nil {
					t.Errorf("MapHTTP stripped details for public 5xx %q with HasDetails=true", entry.Code)
				}
				if !entry.HasDetails && mapped.Details != nil {
					t.Errorf("MapHTTP leaked details for public 5xx %q with HasDetails=false: %+v", entry.Code, mapped.Details)
				}
			} else {
				if !mapped.Internal || mapped.Status != http.StatusInternalServerError || mapped.Code != errs.CodeInternal || mapped.Details != nil || strings.Contains(mapped.Message, "sensitive") {
					t.Errorf("MapHTTP did not mask non-public 5xx %q: got %+v", entry.Code, mapped)
				}
			}
		}
	}
	if concealedCount < 3 {
		t.Fatalf("expected concealed 404 denial entries in catalog, got %d", concealedCount)
	}
}

func TestMapHTTPHeadersDetailsMaskingAndUnwrap(t *testing.T) {
	sentinel := errors.New("db password leak")
	details := map[string]any{"rowIds": []string{"row-1", "row-2"}}

	conflict := errs.Conflict(errs.CodeConflict, "dependency cycle").WithDetails(details).WithCause(sentinel)
	if !errors.Is(conflict, sentinel) {
		t.Fatal("WithCause did not preserve errors.Is unwrap chain")
	}
	if !errs.HasCode(fmt.Errorf("wrapped: %w", conflict), errs.CodeConflict) {
		t.Fatal("HasCode did not unwrap wrapped domain error")
	}
	mapped := MapHTTP(fmt.Errorf("wrapped: %w", conflict))
	if mapped.Status != http.StatusConflict || mapped.Code != errs.CodeConflict || mapped.Internal || mapped.WWWAuthenticate != "" {
		t.Fatalf("unexpected conflict mapping: %+v", mapped)
	}
	raw, err := json.Marshal(mapped.Body("req-123"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, `"code":"conflict"`) || !strings.Contains(body, `"requestId":"req-123"`) || !strings.Contains(body, `"rowIds":["row-1","row-2"]`) {
		t.Fatalf("unexpected JSON response body: %s", body)
	}
	if strings.Contains(body, "db password leak") {
		t.Fatalf("internal cause leaked into JSON body: %s", body)
	}

	// Concealed 404 denial
	concealed := MapHTTP(errs.Concealed(errs.CodeRecordNotFound, "工作项不存在或无法访问"))
	if concealed.Status != http.StatusNotFound || concealed.Code != errs.CodeRecordNotFound || concealed.WWWAuthenticate != "" || concealed.Internal {
		t.Fatalf("unexpected concealed denial mapping: %+v", concealed)
	}

	// 401 and 403 WWW-Authenticate headers
	unauth := MapHTTP(errs.Unauthorized(errs.CodeUnauthenticated, "login required"))
	if unauth.WWWAuthenticate != WWWAuthenticateBearer {
		t.Fatalf("unauthenticated WWW-Authenticate = %q, want %q", unauth.WWWAuthenticate, WWWAuthenticateBearer)
	}
	badToken := MapHTTP(errs.Unauthorized(errs.CodeInvalidMemberAccessToken, "bad token"))
	if badToken.WWWAuthenticate != WWWAuthenticateInvalidToken {
		t.Fatalf("invalid token WWW-Authenticate = %q, want %q", badToken.WWWAuthenticate, WWWAuthenticateInvalidToken)
	}
	badScope := MapHTTP(errs.Forbidden(errs.CodeInsufficientScope, "need scope"))
	if badScope.WWWAuthenticate != WWWAuthenticateInsufficientScope {
		t.Fatalf("insufficient_scope WWW-Authenticate = %q, want %q", badScope.WWWAuthenticate, WWWAuthenticateInsufficientScope)
	}

	// Context deadline / cancel
	deadline := MapHTTP(fmt.Errorf("query: %w", context.DeadlineExceeded))
	if deadline.Status != http.StatusGatewayTimeout || deadline.Code != errs.CodeTimeout || deadline.Internal {
		t.Fatalf("deadline mapping = %+v", deadline)
	}
	cancelled := MapHTTP(fmt.Errorf("query: %w", context.Canceled))
	if cancelled.Status != http.StatusServiceUnavailable || cancelled.Code != errs.CodeCancelled || cancelled.Internal {
		t.Fatalf("cancelled mapping = %+v", cancelled)
	}

	// Registered public 5xx error is exposed verbatim without leaking internal causes
	// or Details when the catalog entry has HasDetails == false.
	searchTimeoutDetails := map[string]any{"scope": "global"}
	searchTimeout := errs.New(http.StatusServiceUnavailable, errs.CodeSearchTimeout, "搜索超时，请缩小搜索范围后重试").
		WithDetails(searchTimeoutDetails).
		WithCause(sentinel)
	mappedTimeout := MapHTTP(fmt.Errorf("search: %w", searchTimeout))
	if mappedTimeout.Status != http.StatusServiceUnavailable || mappedTimeout.Code != errs.CodeSearchTimeout ||
		mappedTimeout.Message != "搜索超时，请缩小搜索范围后重试" || mappedTimeout.Details != nil ||
		mappedTimeout.WWWAuthenticate != "" || mappedTimeout.Internal {
		t.Fatalf("unexpected registered 503 mapping: %+v", mappedTimeout)
	}
	rawTimeout, err := json.Marshal(mappedTimeout.Body("req-503"))
	if err != nil {
		t.Fatal(err)
	}
	timeoutBody := string(rawTimeout)
	if !strings.Contains(timeoutBody, `"code":"search_timeout"`) || !strings.Contains(timeoutBody, `"requestId":"req-503"`) {
		t.Fatalf("unexpected registered 503 JSON body: %s", timeoutBody)
	}
	if strings.Contains(timeoutBody, `"details"`) || strings.Contains(timeoutBody, `"scope"`) {
		t.Fatalf("details leaked into registered 503 body with HasDetails=false: %s", timeoutBody)
	}
	if strings.Contains(timeoutBody, "db password leak") {
		t.Fatalf("internal cause leaked into registered 503 body: %s", timeoutBody)
	}

	// Registered public 5xx wrapping context.DeadlineExceeded keeps its registered code/status
	wrappedDeadlineTimeout := errs.New(http.StatusServiceUnavailable, errs.CodeSearchTimeout, "搜索超时，请缩小搜索范围后重试").
		WithCause(context.DeadlineExceeded)
	mappedWrappedDeadline := MapHTTP(wrappedDeadlineTimeout)
	if mappedWrappedDeadline.Status != http.StatusServiceUnavailable || mappedWrappedDeadline.Code != errs.CodeSearchTimeout || mappedWrappedDeadline.Internal {
		t.Fatalf("registered 503 wrapping deadline exceeded mapped unexpectedly: %+v", mappedWrappedDeadline)
	}

	// Unregistered 5xx, status-mismatched 5xx, non-public 5xx, out-of-range statuses,
	// outer unregistered 500 wrapping a public 5xx, or plain errors must ALWAYS be masked as internal.
	for _, unexpected := range []error{
		errors.New("raw postgres error: secret"),
		errs.New(http.StatusInternalServerError, "raw_db", "sensitive sql detail"),
		errs.New(http.StatusServiceUnavailable, "unregistered_503", "sensitive backend detail"),
		errs.New(http.StatusInternalServerError, errs.CodeSearchTimeout, "sensitive wrong status detail"),
		errs.New(http.StatusGatewayTimeout, errs.CodeSearchTimeout, "sensitive wrong 5xx status detail"),
		errs.New(http.StatusInternalServerError, errs.CodeInternal, "含敏感词的消息"),
		errs.New(0, "zero_status", "unclassified"),
		errs.New(399, errs.CodeSearchTimeout, "sensitive below-4xx detail"),
		errs.New(600, errs.CodeSearchTimeout, "sensitive above-5xx detail"),
		errs.New(http.StatusInternalServerError, "raw_db", "sensitive outer failure").
			WithCause(errs.New(http.StatusServiceUnavailable, errs.CodeSearchTimeout, "搜索超时，请缩小搜索范围后重试")),
	} {
		got := MapHTTP(unexpected)
		if !got.Internal || got.Status != http.StatusInternalServerError || got.Code != errs.CodeInternal || got.Details != nil ||
			got.Message != "an internal error occurred" ||
			strings.Contains(got.Message, "secret") || strings.Contains(got.Message, "sensitive") ||
			strings.Contains(got.Message, "含敏感词") || strings.Contains(got.Message, "搜索超时") {
			t.Fatalf("internal error was not properly masked for %v: %+v", unexpected, got)
		}
	}
}
