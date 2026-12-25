package server

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	yaml "gopkg.in/yaml.v3"

	contract "github.com/AsterLabsHQ/aster-server/api"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

type openAPIHTTPAuthorization struct {
	OperationID string `yaml:"operationId"`
	Security    *[]map[string][]string
	Parameters  []struct {
		Name     string
		In       string
		Required bool
	}
	RequestBody struct {
		Required bool
		Content  map[string]struct {
			Schema struct {
				Required []string
			}
		}
	} `yaml:"requestBody"`
}

func TestOpenAPIMatchesRegisteredRoutes(t *testing.T) {
	var spec struct {
		OpenAPI  string
		Security []map[string][]string
		Paths    map[string]map[string]yaml.Node
	}
	if err := yaml.Unmarshal(contract.OpenAPI(), &spec); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	if !strings.HasPrefix(spec.OpenAPI, "3.1.") {
		t.Fatalf("unexpected OpenAPI version %q", spec.OpenAPI)
	}

	entries := make(map[kratoshttp.RouteInfo]routeauth.HTTPEntry)
	for _, entry := range AuthorizationHTTPEntries() {
		key := kratoshttp.RouteInfo{Path: entry.Path, Method: entry.Method}
		if _, exists := entries[key]; exists {
			t.Fatalf("duplicate authorization entry %s %s", entry.Method, entry.Path)
		}
		entries[key] = entry
	}
	server := signedInTestServer(t, &testStore{})
	if err := server.WalkRoute(func(route kratoshttp.RouteInfo) error {
		entry, exists := entries[route]
		if !exists {
			t.Errorf("%s %s has no authorization entry", route.Method, route.Path)
		}
		delete(entries, route)

		method := strings.ToLower(route.Method)
		node, exists := spec.Paths[route.Path][method]
		if !exists {
			t.Errorf("%s %s is not documented", route.Method, route.Path)
			return nil
		}
		delete(spec.Paths[route.Path], method)

		var operation openAPIHTTPAuthorization
		if err := node.Decode(&operation); err != nil {
			t.Errorf("authorization for %s %s: %v", route.Method, route.Path, err)
			return nil
		}
		requirements := spec.Security
		if operation.Security != nil {
			requirements = *operation.Security
		}
		credentials, scopeAlternatives := documentedHTTPAuthorization(t, operation, requirements)
		if credentials != entry.Credentials {
			t.Errorf("%s %s OpenAPI credentials %v, entry credentials %v", route.Method, route.Path, credentials.Names(), entry.Credentials.Names())
		}
		if !slices.Equal(canonicalScopeAlternatives(scopeAlternatives), canonicalScopeAlternatives(entry.ApplicationScopes)) {
			t.Errorf("%s %s OpenAPI application scopes %v, entry scopes %v", route.Method, route.Path, scopeAlternatives, entry.ApplicationScopes)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for key := range entries {
		t.Errorf("authorization entry %s %s has no route", key.Method, key.Path)
	}
	for path, item := range spec.Paths {
		for key := range item {
			if key != "parameters" {
				t.Errorf("documented operation %s %s has no route", key, path)
			}
		}
	}
}

func TestOpenAPIComponentSchemaReferencesResolve(t *testing.T) {
	var document yaml.Node
	if err := yaml.Unmarshal(contract.OpenAPI(), &document); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	var components struct {
		Components struct {
			Schemas map[string]yaml.Node
		}
	}
	if err := document.Decode(&components); err != nil {
		t.Fatalf("read OpenAPI components: %v", err)
	}
	var inspect func(*yaml.Node)
	inspect = func(node *yaml.Node) {
		if node.Kind == yaml.MappingNode {
			for index := 0; index < len(node.Content); index += 2 {
				key, value := node.Content[index], node.Content[index+1]
				if key.Value != "$ref" {
					continue
				}
				name, local := strings.CutPrefix(value.Value, "#/components/schemas/")
				name, _, _ = strings.Cut(name, "/")
				if _, found := components.Components.Schemas[name]; local && !found {
					t.Errorf("OpenAPI line %d references undefined schema %q", value.Line, name)
				}
			}
		}
		for _, child := range node.Content {
			inspect(child)
		}
	}
	inspect(&document)
}

func documentedHTTPAuthorization(t *testing.T, operation openAPIHTTPAuthorization, requirements []map[string][]string) (authz.CredentialSet, [][]string) {
	t.Helper()
	if len(requirements) == 0 {
		switch operation.OperationID {
		case "getAccountEnter":
			operation.assertRequiredQueryParameters(t, "state")
			return authz.CredentialAnonymous, nil
		case "createPasswordSession", "createAccountSession":
			operation.assertBodyFields(t, "application/json", "login", "password")
			return authz.CredentialPassword, nil
		case "inspectPasswordSetup", "inspectAccountPasswordSetup":
			operation.assertBodyFields(t, "application/json", "token")
			return authz.CredentialPasswordSetupToken, nil
		case "completePasswordSetup", "completeAccountPasswordSetup":
			operation.assertBodyFields(t, "application/json", "token", "password")
			return authz.CredentialPasswordSetupToken, nil
		case "createAccountSessionByCode", "registerAccount", "resetAccountPassword":
			operation.assertBodyFields(t, "application/json", "challengeId", "code")
			return authz.CredentialVerificationCode, nil
		default:
			return authz.CredentialAnonymous, nil
		}
	}

	var credentials authz.CredentialSet
	var scopeAlternatives [][]string
	for _, requirement := range requirements {
		if len(requirement) == 0 {
			credentials |= authz.CredentialAnonymous
		}
		if len(requirement) > 1 {
			t.Fatalf("%s has compound OpenAPI credential requirements", operation.OperationID)
		}
		for scheme, scopes := range requirement {
			switch scheme {
			case "bearerAuth":
				credentials |= authz.CredentialMemberToken
			case "agentRuntimeAuth":
				credentials |= authz.CredentialAgentRuntime
			case "agentRunAuth":
				credentials |= authz.CredentialAgentRun
			case "memberSessionCookie":
				credentials |= authz.CredentialMemberSession
			case "applicationClientSecret":
				credentials |= authz.CredentialInstallationSecret
			case "accountSessionCookie":
				credentials |= authz.CredentialAccountSession
			case "signInBrowserCookie":
				operation.assertBodyFields(t, "application/x-www-form-urlencoded", "state", "ticket")
				credentials |= authz.CredentialSignInTicket
			case "applicationOAuth":
				credentials |= authz.CredentialInstallationToken
				scopeAlternatives = append(scopeAlternatives, scopes)
			default:
				t.Fatalf("%s has unexpected OpenAPI security scheme %q", operation.OperationID, scheme)
			}
			if len(scopes) != 0 && scheme != "applicationOAuth" {
				t.Errorf("%s has OAuth scopes on %s", operation.OperationID, scheme)
			}
		}
	}
	return credentials, scopeAlternatives
}

func (operation openAPIHTTPAuthorization) assertBodyFields(t *testing.T, mediaType string, fields ...string) {
	t.Helper()
	if !operation.RequestBody.Required {
		t.Errorf("%s must document a required %s request body", operation.OperationID, mediaType)
	}
	required := operation.RequestBody.Content[mediaType].Schema.Required
	for _, field := range fields {
		if !slices.Contains(required, field) {
			t.Errorf("%s must document required credential field %q", operation.OperationID, field)
		}
	}
}

func (operation openAPIHTTPAuthorization) assertRequiredQueryParameters(t *testing.T, names ...string) {
	t.Helper()
	for _, wanted := range names {
		found := false
		for _, parameter := range operation.Parameters {
			if parameter.Name == wanted && parameter.In == "query" && parameter.Required {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s must document required query credential %q", operation.OperationID, wanted)
		}
	}
}

func canonicalScopeAlternatives(alternatives [][]string) []string {
	keys := make([]string, 0, len(alternatives))
	for _, scopes := range alternatives {
		keys = append(keys, strings.Join(slices.Sorted(slices.Values(scopes)), " "))
	}
	slices.Sort(keys)
	return keys
}

func TestAuthorizationHTTPBoundariesRejectUnacceptedCredentials(t *testing.T) {
	server := testServer(t, &applicationHTTPTestStore{})
	templateParameter := regexp.MustCompile(`\{[^}]+\}`)
	for _, entry := range AuthorizationHTTPEntries() {
		path := templateParameter.ReplaceAllString(entry.Path, httpTestRecordID)
		switch entry.Credentials {
		case authz.MemberCredentials, authz.CredentialMemberSession:
			unauthorized := httptest.NewRecorder()
			server.ServeHTTP(unauthorized, httptest.NewRequest(entry.Method, path, nil))
			if unauthorized.Code != http.StatusUnauthorized {
				t.Errorf("%s %s without a credential returned %d, %s", entry.Method, entry.Path, unauthorized.Code, unauthorized.Body)
			}

			request := httptest.NewRequest(entry.Method, path, nil)
			request.Header.Set("Authorization", "Bearer "+oauthTestAccessToken)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			expectedStatus, expectedCode := http.StatusForbidden, `"code":"application_operation_forbidden"`
			ownSession := strings.HasPrefix(entry.Path, "/open/v1/auth/session")
			if ownSession {
				expectedStatus, expectedCode = http.StatusUnauthorized, `"code":"unauthenticated"`
			}
			if response.Code != expectedStatus || !strings.Contains(response.Body.String(), expectedCode) {
				t.Errorf("%s %s with an installation credential returned %d, %s", entry.Method, entry.Path, response.Code, response.Body)
			}

			if entry.Credentials == authz.CredentialMemberSession {
				request = httptest.NewRequest(entry.Method, path, nil)
				request.Header.Set("Authorization", "Bearer "+testToken)
				response = httptest.NewRecorder()
				server.ServeHTTP(response, request)
				if !ownSession {
					expectedCode = `"code":"session_required"`
				}
				if response.Code != expectedStatus || !strings.Contains(response.Body.String(), expectedCode) {
					t.Errorf("%s %s with a member access token returned %d, %s", entry.Method, entry.Path, response.Code, response.Body)
				}
			}
		case authz.CredentialAccountSession:
			for _, token := range []string{"", "Bearer " + testToken, "Bearer " + oauthTestAccessToken} {
				request := httptest.NewRequest(entry.Method, path, nil)
				if token != "" {
					request.Header.Set("Authorization", token)
				}
				response := httptest.NewRecorder()
				server.ServeHTTP(response, request)
				if response.Code != http.StatusUnauthorized {
					t.Errorf("%s %s accepted non-account credentials: %d", entry.Method, entry.Path, response.Code)
				}
			}
		case authz.MemberOrInstallationCredentials:
			unauthorized := httptest.NewRecorder()
			server.ServeHTTP(unauthorized, httptest.NewRequest(entry.Method, path, nil))
			if unauthorized.Code != http.StatusUnauthorized {
				t.Errorf("%s %s without a credential returned %d, %s", entry.Method, entry.Path, unauthorized.Code, unauthorized.Body)
			}
		}
	}
}
