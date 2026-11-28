package api

import (
	"encoding/json"
	"net/http"
	"strconv"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) previewTemplateSpaceCopy(ctx kratoshttp.Context, actor store.Principal) error {
	templateID, revision, input, ok := readTemplateSpaceCopy(ctx)
	if !ok {
		return nil
	}
	preview, err := s.storage.PreviewTemplateSpaceCopy(ctx, actor, templateID, revision, input)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusOK, preview)
}

func (s service) copyTemplateToSpace(ctx kratoshttp.Context, actor store.Principal) error {
	templateID, revision, input, ok := readTemplateSpaceCopy(ctx)
	if !ok {
		return nil
	}
	key, ok := readIdempotencyKey(ctx)
	if !ok {
		return nil
	}
	result, err := s.storage.CopyTemplateToSpace(ctx, actor, templateID, revision, input, key)
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	return ctx.JSON(http.StatusCreated, result)
}

func readTemplateSpaceCopy(ctx kratoshttp.Context) (string, int64, store.TemplateSpaceCopyInput, bool) {
	vars := ctx.Vars()
	templateID := vars.Get("templateId")
	if !validIdentifier(templateID) {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_identifier", "invalid template identifier")
		return "", 0, store.TemplateSpaceCopyInput{}, false
	}
	revision, err := strconv.ParseInt(vars.Get("revision"), 10, 64)
	if err != nil || revision < 1 {
		_ = writeError(ctx, http.StatusBadRequest, "invalid_revision", "supply a positive template release revision")
		return "", 0, store.TemplateSpaceCopyInput{}, false
	}
	input, ok := readJSONWithValidator[store.TemplateSpaceCopyInput](ctx, maxConfigJSONBody, func(raw []byte) error {
		if err := validateObjectProperties(raw, "name", "templateParts", "groupMappings"); err != nil {
			return err
		}
		return validateObjectMembers(raw, false, func(name string, value json.RawMessage) error {
			if name == "groupMappings" {
				return validateObjectMembers(value, false, nil)
			}
			return nil
		})
	})
	return templateID, revision, input, ok
}
