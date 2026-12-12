package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/agent"
)

const agentQuestionsPath = agentRunPath + "/questions"

func allowsRunBearer(entry authz.HTTPEntry) bool {
	return entry.Method == http.MethodPost && entry.Credentials == authz.CredentialAgentRun &&
		(entry.Path == agentQuestionsPath || entry.Path == agentMCPPath)
}

// Guard all bindings, including public, session and credential-exchange routes
// that don't normally inspect Authorization. A cookie cannot rescue a request
// carrying an out-of-scope run token.
func restrictRunBearer(binding authorizationHTTPBinding) kratoshttp.HandlerFunc {
	if allowsRunBearer(binding.entry) {
		return binding.handler
	}
	return func(ctx kratoshttp.Context) error {
		for _, value := range ctx.Header().Values("Authorization") {
			for part := range strings.SplitSeq(value, ",") {
				fields := strings.Fields(part)
				if len(fields) > 1 && strings.EqualFold(fields[0], "Bearer") && strings.HasPrefix(fields[1], "aru1_") {
					ctx.Response().Header().Set("Cache-Control", "no-store")
					ctx.Response().Header().Set("WWW-Authenticate", "Bearer")
					if _, err := ensureRequestID(ctx); err != nil {
						return err
					}
					return writeError(ctx, http.StatusUnauthorized, "unauthenticated", "run credential is not accepted on this route")
				}
			}
		}
		return binding.handler(ctx)
	}
}

func (s service) runAction(path, action string, credentials authz.CredentialSet, fields ...string) authorizationHTTPBinding {
	entry := authz.HTTPEntry{Method: http.MethodPost, Path: path, Credentials: credentials}
	handler := s.authorizeAuthenticated(entry, func(ctx kratoshttp.Context, req authenticatedHTTPRequest, subject authz.Subject) error {
		if ctx.Request().URL.RawQuery != "" {
			return writeError(ctx, 400, "invalid_query", "query parameters are not accepted")
		}
		key, ok := readIdempotencyKey(ctx)
		if !ok {
			return nil
		}
		if key == "" {
			return writeError(ctx, 400, "invalid_idempotency_key", "supply one Idempotency-Key")
		}
		project, run := ctx.Vars().Get("projectId"), ctx.Vars().Get("runId")
		if entry.Path == agentQuestionsPath {
			if subject.ProjectID() != project || subject.RunID() != run {
				return writeError(ctx, 404, "agent_run_not_found", "run not found")
			}
			input, ok := readJSONWithValidator[agent.AskInput](ctx, maxJSONBody, agentFields(fields...))
			if !ok {
				return nil
			}
			// Pass the original proof for a second check inside the write transaction.
			_, token, _ := strings.Cut(ctx.Header().Get("Authorization"), " ")
			out, err := s.agents.Ask(ctx, subject, token, key, project, run, input)
			return s.runtimeResponse(ctx, req.requestID, out, err)
		}
		if credentials == authz.CredentialMemberSession {
			origins := ctx.Request().Header.Values("Origin")
			if len(origins) != 1 || origins[0] != req.origin {
				return writeError(ctx, 403, "invalid_origin", "send the current organization origin")
			}
		}
		input, ok := readJSONWithValidator[agent.ActionInput](ctx, maxJSONBody, agentFields(fields...))
		if !ok {
			return nil
		}
		if action == "answer" || action == "confirm-stopped" {
			name, bits := "seq", 64
			if action == "confirm-stopped" {
				name, bits = "attempt", 32
			}
			raw := ctx.Vars().Get(name)
			n, err := strconv.ParseInt(raw, 10, bits)
			if err != nil || n < 1 || strconv.FormatInt(n, 10) != raw {
				return writeError(ctx, 400, "invalid_path", "expected a positive sequence or attempt number")
			}
			if name == "seq" {
				input.QuestionSeq = n
			} else {
				input.Attempt = int(n)
			}
		}
		if s.agents == nil {
			return s.storeError(ctx, req.requestID, errors.New("agent service unavailable"))
		}
		cmd := agent.Command{Subject: subject, RequestID: req.requestID, IdempotencyKey: key}
		out, err := s.agents.ActOnRun(ctx, cmd, project, run, action, input)
		if err != nil {
			return s.storeError(ctx, req.requestID, err)
		}
		return ctx.JSON(http.StatusOK, out)
	})
	return authorizationHTTPBinding{entry: entry, handler: handler}
}

func validateActivities(raw []byte) error {
	var report struct{ Items []json.RawMessage }
	if agentFields("items")(raw) != nil || json.Unmarshal(raw, &report) != nil {
		return errInvalidAgentBody
	}
	check := agentFields("kind", "summary")
	for _, item := range report.Items {
		if err := check(item); err != nil {
			return err
		}
	}
	return nil
}

func validateUsage(raw []byte) error {
	var sample map[string]json.RawMessage
	if json.Unmarshal(raw, &sample) != nil {
		return errInvalidAgentBody
	}
	required := []string{"sampleNo", "inputTokens", "outputTokens"}
	if sample["costMicros"] != nil || sample["currency"] != nil {
		required = append(required, "costMicros", "currency")
	}
	return agentFields(required...)(raw)
}

func validateFinish(raw []byte) error {
	var fields map[string]json.RawMessage
	if validateObjectProperties(raw, "status", "reason", "summary", "usage") != nil || json.Unmarshal(raw, &fields) != nil || fields["status"] == nil {
		return errInvalidAgentBody
	}
	if usage := fields["usage"]; usage != nil {
		return validateUsage(usage)
	}
	return nil
}
