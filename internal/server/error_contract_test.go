package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/service/httperr"
)

func TestOpenAPIErrorSchemaMatchesE6Envelope(t *testing.T) {
	var spec struct {
		Components struct {
			Schemas struct {
				Error struct {
					Required   []string       `yaml:"required"`
					Properties map[string]any `yaml:"properties"`
				} `yaml:"Error"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &spec); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	errSchema := spec.Components.Schemas.Error
	for _, required := range []string{"code", "message"} {
		if !slices.Contains(errSchema.Required, required) {
			t.Errorf("OpenAPI Error schema missing required field %q", required)
		}
	}
	for _, field := range []string{"code", "message", "requestId", "details"} {
		if _, ok := errSchema.Properties[field]; !ok {
			t.Errorf("OpenAPI Error schema missing property %q", field)
		}
	}
}

func TestE6HTTPContractHeadersDetailsAndConcealedDenials(t *testing.T) {
	cases := []struct {
		name        string
		err         error
		wantStatus  int
		wantCode    string
		wantWWWAuth string
		wantDetails bool
	}{
		{
			name:        "401 invalid token sets Bearer invalid_token challenge",
			err:         errs.Unauthorized(errs.CodeInvalidMemberAccessToken, "token expired"),
			wantStatus:  http.StatusUnauthorized,
			wantCode:    errs.CodeInvalidMemberAccessToken,
			wantWWWAuth: httperr.WWWAuthenticateInvalidToken,
		},
		{
			name:        "403 insufficient_scope sets Bearer insufficient_scope challenge",
			err:         errs.Forbidden(errs.CodeInsufficientScope, "missing scope"),
			wantStatus:  http.StatusForbidden,
			wantCode:    errs.CodeInsufficientScope,
			wantWWWAuth: httperr.WWWAuthenticateInsufficientScope,
		},
		{
			name:       "404 concealed denial hides resource existence",
			err:        errs.Concealed(errs.CodeRecordNotFound, "工作项不存在或无法访问"),
			wantStatus: http.StatusNotFound,
			wantCode:   errs.CodeRecordNotFound,
		},
		{
			name:        "409 conflict preserves structured details",
			err:         errs.Conflict(errs.CodeConflict, "dependency cycle").WithDetails(map[string]any{"rowIds": []string{"r1"}}),
			wantStatus:  http.StatusConflict,
			wantCode:    errs.CodeConflict,
			wantDetails: true,
		},
		{
			name:       "504 deadline exceeded",
			err:        context.DeadlineExceeded,
			wantStatus: http.StatusGatewayTimeout,
			wantCode:   errs.CodeTimeout,
		},
		{
			name:       "503 cancelled",
			err:        context.Canceled,
			wantStatus: http.StatusServiceUnavailable,
			wantCode:   errs.CodeCancelled,
		},
		{
			name:       "500 internal error masks raw cause",
			err:        errors.New("postgres sensitive internal detail"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   errs.CodeInternal,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := &testStore{createError: tc.err}
			server := signedInTestServer(t, data)
			req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/proj/records", strings.NewReader(`{"typeId":"asset","title":"asset"}`))
			req.Header.Set("Content-Type", "application/json")
			res := httptest.NewRecorder()
			server.ServeHTTP(res, req)

			if res.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.wantStatus, res.Body)
			}
			if gotAuth := res.Header().Get("WWW-Authenticate"); gotAuth != tc.wantWWWAuth {
				t.Fatalf("WWW-Authenticate = %q, want %q", gotAuth, tc.wantWWWAuth)
			}
			var body httperr.ResponseBody
			if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode error envelope: %v (%s)", err, res.Body)
			}
			if body.Code != tc.wantCode {
				t.Fatalf("code = %q, want %q", body.Code, tc.wantCode)
			}
			if body.RequestID == "" || body.RequestID != res.Header().Get("X-Request-ID") {
				t.Fatalf("requestId mismatch: body=%q header=%q", body.RequestID, res.Header().Get("X-Request-ID"))
			}
			if tc.wantDetails && body.Details == nil {
				t.Fatalf("expected structured details in error response: %s", res.Body)
			}
			if strings.Contains(res.Body.String(), "sensitive internal detail") {
				t.Fatalf("internal error detail leaked into HTTP response: %s", res.Body)
			}
		})
	}

	// Verify errs.Error and errs.Error are identical types (zero-conversion alias).
	var err error = errs.NotFound(errs.CodeProjectNotFound, "not found")
	var legacy *errs.Error
	if !errors.As(err, &legacy) || legacy.Code != errs.CodeProjectNotFound {
		t.Fatalf("errs.Error alias did not match *errs.Error: %v", err)
	}
}
