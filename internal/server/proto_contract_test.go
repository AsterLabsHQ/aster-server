package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	kratos "github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/proto"

	workitemv1 "github.com/AsterLabsHQ/aster-proto/business/workitem/v1"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func TestProtoHTTPInventory(t *testing.T) {
	baseline, err := os.ReadFile("../../tools/protogen/baseline.tsv")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(baseline)), "\n")[2:]
	endpoints, err := httpEndpoints(service{})
	if err != nil {
		t.Fatal(err)
	}
	policies := authorizationHTTPBindings(service{})
	if len(lines) != len(endpoints) || len(endpoints) != len(policies) {
		t.Fatalf("baseline %d, endpoints %d, policies %d", len(lines), len(endpoints), len(policies))
	}
	special := map[string]string{
		"getOpenAPI": "YAML", "getAccountCenter": "HTML", "getAccountEnter": "HTML", "issueOrganizationSignInTicket": "HTML",
		"startOrganizationSignIn": "REDIRECT", "completeOrganizationSignIn": "FORM", "issueApplicationAccessToken": "FORM",
		"exportMetricChartCSV": "ATTACHMENT", "exportRecords": "ATTACHMENT", "downloadRecordImportTemplate": "ATTACHMENT",
		"createRecordImport": "MULTIPART", "downloadRecordImportErrors": "ATTACHMENT",
		"startConnectionSignIn": "REDIRECT", "completeConnectionSignIn": "REDIRECT",
	}
	var actual string
	seen := map[string]bool{}
	// Intercept the generated method before its action. This exercises real
	// mux selection and Kratos operation naming even on non-gateway endpoints.
	srv := testServer(t, &testStore{}, kratos.Middleware(func(_ middleware.Handler) middleware.Handler {
		return func(ctx context.Context, request any) (any, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok {
				t.Fatal("missing transport")
			}
			actual = tr.Operation()
			if !strings.HasSuffix(string(request.(proto.Message).ProtoReflect().Descriptor().FullName()), "Request") {
				t.Errorf("untyped request %T", request)
			}
			return nil, fmt.Errorf("stop before action")
		}
	}))
	variable := regexp.MustCompile(`\{[^}]+\}`)
	for i, ep := range endpoints {
		entry := policies[i].entry
		row := fmt.Sprintf("%s\t%s\t%s\t%s\t%t\t%t\t%d\t%q", ep.Method, ep.Path, ep.ID, ep.Owner, gatewayAllows(conf.RoleBusinessGateway, entry), gatewayAllows(conf.RoleOpenAPIGateway, entry), entry.Credentials, entry.ApplicationScopes)
		if !strings.HasPrefix(lines[i], row+"\t") {
			t.Errorf("policy %d changed: %s", i, row)
		}
		want := special[ep.ID]
		if want == "" {
			want = "JSON"
		}
		if ep.Adapter != want || seen[ep.RPC] {
			t.Errorf("%s: unexpected binding %s", ep.RPC, ep.Adapter)
		}
		seen[ep.RPC] = true
		actual = ""
		path := variable.ReplaceAllString(ep.Path, httpTestRecordID)
		srv.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(ep.Method, path, nil))
		if actual != ep.RPC {
			t.Errorf("%s %s dispatched %q, want %q", ep.Method, ep.Path, actual, ep.RPC)
		}
	}
}

func TestProtoHTTPAuthenticationBeforeBody(t *testing.T) {
	data := &recordCommentHTTPStore{}
	srv := testServer(t, data)
	for _, authenticated := range []bool{false, true} {
		body := strings.NewReader(`{"body":`)
		req := httptest.NewRequest(http.MethodPost, recordCommentListPath, body)
		req.Header.Set("Content-Type", "application/json")
		want := http.StatusUnauthorized
		if authenticated {
			req.Header.Set("Authorization", "Bearer "+testToken)
			want = http.StatusBadRequest
		}
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		var failure errorResponse
		if res.Code != want || json.Unmarshal(res.Body.Bytes(), &failure) != nil || failure.Code == "" || failure.RequestID != res.Header().Get("X-Request-ID") || data.calls != 0 {
			t.Fatalf("status %d, error %s", res.Code, res.Body)
		}
		if !authenticated && (body.Len() != int(body.Size()) || res.Header().Get("WWW-Authenticate") != "Bearer") {
			t.Error("unauthenticated body consumed or challenge missing")
		}
	}
}

func TestProtoHTTPCommentRoundTrip(t *testing.T) {
	data := &recordCommentHTTPStore{}
	data.comment.ID = recordCommentTestID
	data.comment.Revision = 9007199254740993
	data.comment.Body = "stored"
	data.comment.RecordID = httpTestRecordID
	data.comment.ReplyCount = new(int)
	data.comment.MentionMemberIDs = []string{}
	data.comment.Files = []workitemmodel.RecordCommentFile{}
	data.comment.Reactions = []workitemmodel.RecordCommentReaction{}
	calls := 0
	srv := testServer(t, data, kratos.Middleware(func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, request any) (any, error) {
			calls++
			switch in := request.(type) {
			case *workitemv1.CreateRecordCommentRequest:
				if in.GetProjectId() != "delivery" || in.GetIdempotencyKey() != "once" || in.Body != nil {
					t.Fatal("wrong pre-auth binding")
				}
				in.ProjectId = proto.String("authorized")
				reply, err := next(ctx, in)
				if err != nil || in.GetBody().GetBody() != "from client" || in.GetRecordId() != httpTestRecordID {
					t.Fatalf("JSON binding: %v", err)
				}
				out := reply.(*workitemv1.RecordComment)
				if out.GetRevision() != data.comment.Revision || out.GetBody() != "stored" {
					t.Fatalf("wrong typed reply %v", out)
				}
				out.Body = proto.String("from protobuf")
				return out, nil
			case *workitemv1.ListRecordCommentsRequest:
				if in.GetLimit() != 20 || in.GetCursor() != "before" {
					t.Fatal("query not bound")
				}
				in.Limit = proto.Int64(17)
				in.Cursor = proto.String("after")
				reply, err := next(ctx, in)
				out := reply.(*workitemv1.RecordCommentPage)
				if err != nil || len(out.Items) != 1 || out.GetNextCursor() != "next-page" {
					t.Fatalf("wrong typed page %v", out)
				}
				out.NextCursor = proto.String("from protobuf")
				return out, nil
			}
			t.Fatalf("unexpected request %T", request)
			return nil, nil
		}
	}))
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", recordCommentListPath, `{"body":"from client"}`, 201},
		{"GET", recordCommentListPath + "?cursor=before&limit=20", "", 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+testToken)
		req.Header.Set("Idempotency-Key", "once")
		res := httptest.NewRecorder()
		srv.ServeHTTP(res, req)
		if res.Code != tc.status || !bytes.Contains(res.Body.Bytes(), []byte(`"from protobuf"`)) || !bytes.Contains(res.Body.Bytes(), []byte(`"revision":9007199254740993`)) {
			t.Fatalf("wrong response %d %s", res.Code, res.Body)
		}
		for _, field := range []string{`"replyCount":0`, `"mentionMemberIds":[]`, `"files":[]`, `"reactions":[]`} {
			if !bytes.Contains(res.Body.Bytes(), []byte(field)) {
				t.Fatalf("missing %s in %s", field, res.Body)
			}
		}
		if tc.method == "POST" && (data.body != "from client" || data.projectID != "authorized" || data.idempotencyKey != "once") {
			t.Fatal("write did not consume typed input")
		}
		if tc.method == "GET" && (data.query.Limit != 17 || data.query.Cursor != "after") {
			t.Fatal("read did not consume typed query")
		}
	}
	if data.calls != 2 || calls != 2 {
		t.Fatal("unexpected call count")
	}
}
