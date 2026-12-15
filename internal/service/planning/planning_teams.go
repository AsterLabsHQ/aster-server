package planning

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	planningpb "github.com/AsterLabsHQ/aster-proto/business/planning/v1"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	routeauth "github.com/AsterLabsHQ/aster-server/internal/service/route"
)

// PlanningTeamRoutes returns the planning team HTTP route declarations and
// handlers in router registration order.
func (h *Handler) PlanningTeamRoutes() []Route {
	return []Route{
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPIListPlanningTeams), Credentials: authz.MemberCredentials},
			Handler: h.listPlanningTeams,
		},
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPICreatePlanningTeam), Credentials: authz.MemberCredentials},
			Handler: h.createPlanningTeam,
		},
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPIGetPlanningTeam), Credentials: authz.MemberCredentials},
			Handler: h.getPlanningTeam,
		},
		{
			Entry:   routeauth.HTTPEntry{Binding: routeauth.HTTP(planningpb.OperationCalendarsAPIUpdatePlanningTeam), Credentials: authz.MemberCredentials},
			Handler: h.updatePlanningTeam,
		},
	}
}

func (h *Handler) listPlanningTeams(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	query, err := routeauth.Query(ctx)
	spaceID := query.Get("spaceId")
	if err != nil || len(query) > 1 || (len(query) == 1 && (len(query["spaceId"]) != 1 || !planningIdentifierPattern.MatchString(spaceID))) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_query", "supply at most one valid spaceId", nil)
	}
	if h.planningTeams == nil {
		return h.handleError(ctx, requestID, errors.New("planning team service not configured"))
	}
	items, err := h.planningTeams.PlanningTeams(ctx, subject, spaceID)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	if items == nil {
		items = []planningbiz.PlanningTeamSummary{}
	}
	return ctx.JSON(http.StatusOK, struct {
		Items []planningbiz.PlanningTeamSummary `json:"items"`
	}{Items: items})
}

func (h *Handler) getPlanningTeam(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	teamID := ctx.Vars().Get("teamId")
	if !canonicalPlanningUUID(teamID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_planning_team", "supply a canonical lowercase planning team UUID", nil)
	}
	if h.planningTeams == nil {
		return h.handleError(ctx, requestID, errors.New("planning team service not configured"))
	}
	team, err := h.planningTeams.PlanningTeam(ctx, subject, teamID)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, team)
}

func (h *Handler) createPlanningTeam(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	var input planningbiz.CreatePlanningTeamInput
	if !h.readJSONWithValidator(ctx, maxPlanningTeamJSONBody, func(raw []byte) error {
		return validatePlanningTeamJSON(raw, false)
	}, &input) {
		return nil
	}
	if h.planningTeams == nil {
		return h.handleError(ctx, requestID, errors.New("planning team service not configured"))
	}
	team, err := h.planningTeams.CreatePlanningTeam(ctx, subject, requestID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	ctx.Response().Header().Set("Location", "/open/v1/planning-teams/"+url.PathEscape(team.ID))
	return ctx.JSON(http.StatusCreated, team)
}

func (h *Handler) updatePlanningTeam(ctx kratoshttp.Context, subject authz.Subject, requestID string) error {
	teamID := ctx.Vars().Get("teamId")
	if !canonicalPlanningUUID(teamID) {
		return h.writeError(ctx, http.StatusBadRequest, "invalid_planning_team", "supply a canonical lowercase planning team UUID", nil)
	}
	var input planningbiz.UpdatePlanningTeamInput
	if !h.readJSONWithValidator(ctx, maxPlanningTeamJSONBody, func(raw []byte) error {
		return validatePlanningTeamJSON(raw, true)
	}, &input) {
		return nil
	}
	if h.planningTeams == nil {
		return h.handleError(ctx, requestID, errors.New("planning team service not configured"))
	}
	team, err := h.planningTeams.UpdatePlanningTeam(ctx, subject, requestID, teamID, input)
	if err != nil {
		return h.handleError(ctx, requestID, err)
	}
	return ctx.JSON(http.StatusOK, team)
}

func validatePlanningTeamJSON(raw []byte, update bool) error {
	properties := []string{"name", "visibility", "memberIds", "departmentIds", "spaceIds"}
	if update {
		properties = append(properties, "revision", "active")
	}
	if err := validateObjectProperties(raw, properties...); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	var name, visibility string
	if json.Unmarshal(fields["name"], &name) != nil || json.Unmarshal(fields["visibility"], &visibility) != nil {
		return errors.New("planning team requires name and visibility strings")
	}
	if update {
		var revision int64
		var active bool
		if json.Unmarshal(fields["revision"], &revision) != nil || revision < 1 || json.Unmarshal(fields["active"], &active) != nil {
			return errors.New("planning team update requires a positive revision and an active flag")
		}
	}
	if err := validatePlanningIdentifierList(fields["spaceIds"], 1, maxPlanningTeamRosterIDs, planningIdentifierPattern.MatchString); err != nil {
		return err
	}
	if members, ok := fields["memberIds"]; ok {
		if err := validatePlanningIdentifierList(members, 0, maxPlanningTeamRosterIDs, planningIdentifierPattern.MatchString); err != nil {
			return err
		}
	}
	if departments, ok := fields["departmentIds"]; ok {
		if err := validatePlanningIdentifierList(departments, 0, maxPlanningTeamRosterIDs, canonicalPlanningUUID); err != nil {
			return err
		}
	}
	return nil
}

func canonicalPlanningUUID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}

func validatePlanningIdentifierList(raw json.RawMessage, minItems, maxItems int, validID func(string) bool) error {
	var ids []string
	if json.Unmarshal(raw, &ids) != nil || ids == nil || len(ids) < minItems || len(ids) > maxItems {
		return errors.New("expected an identifier array within the allowed size")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validID(id) || seen[id] {
			return errors.New("identifier array entries must be valid and distinct")
		}
		seen[id] = true
	}
	return nil
}
