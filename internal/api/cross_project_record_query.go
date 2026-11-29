package api

import (
	"encoding/json"
	"errors"
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) queryRecordsAcrossProjects(ctx kratoshttp.Context, actor store.Principal) error {
	input, ok := readJSONWithValidator[store.CrossProjectRecordQueryInput](ctx, maxRecordValueJSONBody, validateCrossProjectRecordQueryJSON)
	if !ok {
		return nil
	}
	result, err := s.storage.QueryRecordsAcrossProjects(ctx, actor, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func validateCrossProjectRecordQueryJSON(raw []byte) error {
	var hasProjects bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projects":
			hasProjects = true
			var projects []json.RawMessage
			if json.Unmarshal(value, &projects) != nil || len(projects) < 1 || len(projects) > store.MaxCrossRecordProjects {
				return errors.New("supply between one and ten projects")
			}
			for _, project := range projects {
				if err := validateCrossRecordProjectJSON(project); err != nil {
					return err
				}
			}
		case "limit":
			var limit int
			if json.Unmarshal(value, &limit) != nil || limit < 1 || limit > 100 {
				return errors.New("invalid record query page size")
			}
		case "cursor":
		default:
			return errors.New("unknown cross-project record query property")
		}
		return nil
	})
	if err == nil && !hasProjects {
		return errors.New("projects is required")
	}
	return err
}

func validateCrossRecordProjectJSON(raw []byte) error {
	var hasID bool
	err := validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
		switch name {
		case "projectId":
			var id string
			if json.Unmarshal(value, &id) != nil || !validIdentifier(id) {
				return errors.New("invalid project identifier")
			}
			hasID = true
		case "query":
			if err := validateObjectProperties(value, "typeIds", "statusIds", "search", "displayCode", "assigneeId",
				"businessLineId", "businessLineFilter", "filter", "fieldIds"); err != nil {
				return err
			}
			return validateRecordQueryJSON(value)
		default:
			return errors.New("unknown project query property")
		}
		return nil
	})
	if err == nil && !hasID {
		return errors.New("projectId is required")
	}
	return err
}
