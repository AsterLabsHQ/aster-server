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

	// 5xx domain error or plain error must ALWAYS be masked as internal
	for _, unexpected := range []error{
		errors.New("raw postgres error: secret"),
		errs.New(http.StatusInternalServerError, "raw_db", "sensitive sql detail"),
		errs.New(0, "zero_status", "unclassified"),
	} {
		got := MapHTTP(unexpected)
		if !got.Internal || got.Status != http.StatusInternalServerError || got.Code != errs.CodeInternal || got.Details != nil || strings.Contains(got.Message, "secret") || strings.Contains(got.Message, "sensitive") {
			t.Fatalf("internal error was not properly masked for %v: %+v", unexpected, got)
		}
	}
}
