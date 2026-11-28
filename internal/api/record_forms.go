package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) projectRecordSchema(ctx kratoshttp.Context, actor store.Principal) error {
	result, err := s.storage.ProjectRecordSchema(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) createRecordForm(ctx kratoshttp.Context, actor store.Principal) error {
	projectID, typeID := ctx.Vars().Get("projectId"), ctx.Vars().Get("typeId")
	if !validIdentifier(projectID) || !validIdentifier(typeID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or record type identifier")
	}
	result, err := s.storage.CreateRecordForm(ctx, actor, projectID, typeID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}

func (s service) recordDetailForm(ctx kratoshttp.Context, actor store.Principal) error {
	projectID, recordID := ctx.Vars().Get("projectId"), ctx.Vars().Get("recordId")
	if !validIdentifier(projectID) || !validIdentifier(recordID) {
		return writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid project or record identifier")
	}
	result, err := s.storage.RecordDetailForm(ctx, actor, projectID, recordID)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, result)
}
