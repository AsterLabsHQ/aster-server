package workitem

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
)

func TestRecordMoveHandlers(t *testing.T) {
	actor := testActor(t)
	const recID = "01961409-0ed9-720a-902a-100000000001"
	const targetID = "01961409-0ed9-720a-902a-100000000002"
	rev := workitembiz.WorkItemRevision(strings.Repeat("a", 64))
	hash := strings.Repeat("b", 64)

	stub := &stubService{
		movePreview: workitembiz.RecordMovePreview{
			PreviewHash:      hash,
			CanMove:          true,
			TargetType:       &workitembiz.RecordMoveTargetType{ID: "req", Key: "req", Name: "需求"},
			MappedFields:     []workitembiz.RecordTypeChangeFieldMappingPreview{},
			DroppedFieldIDs:  []string{},
			DroppedOptions:   []workitembiz.RecordMoveDroppedOption{},
			MissingFieldIDs:  []string{},
			DroppedMemberIDs: []string{},
			Blockers:         []configmodel.ConfigurationIssue{},
		},
		record: workitembiz.Record{
			ID:               targetID,
			Title:            "跨项目移动",
			WorkItemRevision: rev,
			MovedFrom: &workitembiz.RecordMoveReference{
				ProjectID: "p1", RecordID: recID, DisplayCode: "SRC-1", Title: "跨项目移动",
			},
		},
	}
	hooks := testHooks()
	hooks.JSONBodyLimit = 1 << 16
	hooks.ValidateObjectProperties = func(raw []byte, allowed ...string) error {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		for key, value := range obj {
			if !slices.Contains(allowed, key) || string(value) == "null" {
				return errors.New("invalid property: " + key)
			}
		}
		return nil
	}
	hooks.ValidateObjectMembers = func(raw []byte, _ bool, visit func(string, json.RawMessage) error, _ ...string) error {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		for k, v := range obj {
			if visit != nil {
				if err := visit(k, v); err != nil {
					return err
				}
			}
		}
		return nil
	}
	h := NewHandler(stub, nil, nil, nil, nil, hooks)
	srv := kratoshttp.NewServer()
	r := srv.Route("/")
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:preview-move", func(ctx kratoshttp.Context) error {
		return h.PreviewRecordMove(ctx, actor)
	})
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:move", func(ctx kratoshttp.Context) error {
		return h.MoveRecord(ctx, actor)
	})

	previewBody := `{"targetProjectId":"p2","typeId":"req","fieldMapping":[{"sourceFieldId":"f1","targetFieldId":"f2"}],"optionMapping":[{"sourceFieldId":"f1","sourceOptionId":"o1","targetOptionId":"o2"}],"includeComments":false}`
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":preview-move", strings.NewReader(previewBody)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"previewHash":"`+hash+`"`) ||
		stub.lastProjectID != "p1" || stub.lastRecordID != recID || stub.lastMoveInput.TargetProjectID != "p2" ||
		len(stub.lastMoveInput.FieldMapping) != 1 || stub.lastMoveInput.FieldMapping[0].TargetFieldID != "f2" ||
		len(stub.lastMoveInput.OptionMapping) != 1 || stub.lastMoveInput.OptionMapping[0].TargetOptionID != "o2" ||
		stub.lastMoveInput.IncludeComments == nil || *stub.lastMoveInput.IncludeComments {
		t.Fatalf("preview-move got %d %s input=%+v", rec.Code, rec.Body.String(), stub.lastMoveInput)
	}

	stub.movePreview.CanMove = false
	stub.movePreview.PreviewHash = ""
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":preview-move", strings.NewReader(`{"targetProjectId":"p2"}`)))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"previewHash"`) ||
		!strings.Contains(rec.Body.String(), `"canMove":false`) || stub.lastMoveInput.IncludeComments != nil {
		t.Fatalf("blocked preview got %d %s input=%+v", rec.Code, rec.Body.String(), stub.lastMoveInput)
	}

	full := workitembiz.RecordMoveInput{TargetProjectID: "p2"}
	for i := range 500 {
		full.OptionMapping = append(full.OptionMapping, workitembiz.RecordMoveOptionMapping{
			SourceFieldID: "priority", SourceOptionID: strconv.Itoa(i), TargetOptionID: strings.Repeat("x", 128),
		})
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":preview-move", strings.NewReader(string(raw))))
	if rec.Code != http.StatusOK || len(stub.lastMoveInput.OptionMapping) != len(full.OptionMapping) {
		t.Fatalf("full option mapping got %d %s", rec.Code, rec.Body)
	}

	moveBody := `{"targetProjectId":"p2","previewHash":"` + hash + `","revision":"` + string(rev) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":move", strings.NewReader(moveBody))
	req.Header.Set("Idempotency-Key", "move-key-1")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"movedFrom"`) ||
		stub.lastIdempotency != "move-key-1" || stub.lastMoveRevision != rev || stub.lastPreviewHash != hash {
		t.Fatalf("move got %d %s rev=%q hash=%q key=%q", rec.Code, rec.Body.String(), stub.lastMoveRevision, stub.lastPreviewHash, stub.lastIdempotency)
	}

	for _, body := range []string{
		`{}`,
		`{"targetProjectId":"p2","typeId":""}`,
		`{"targetProjectId":"p2","includeComments":null}`,
		`{"targetProjectId":"p2","revision":"` + string(rev) + `"}`,
		`{"targetProjectId":"p2","optionMapping":[{"sourceFieldId":"f1","sourceOptionId":"o1","targetOptionId":"o2","extra":1}]}`,
		`{"targetProjectId":"p2","previewHash":"` + hash + `"}`,
		`{"targetProjectId":"p2","unknown":1}`,
		`{"targetProjectId":"p2","fieldMapping":[{"sourceFieldId":"f1","targetFieldId":"f2","extra":1}]}`,
		`{"targetProjectId":"p2","optionMapping":[{"sourceFieldId":"f1","sourceOptionId":"o1","targetOptionId":"bad id"}]}`,
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":preview-move", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid preview-move %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	for _, body := range []string{
		`{"targetProjectId":"p2","previewHash":"` + hash + `"}`,
		`{"targetProjectId":"p2","revision":"` + string(rev) + `"}`,
		`{"targetProjectId":"p2","previewHash":"short","revision":"` + string(rev) + `"}`,
		`{"targetProjectId":"p2","previewHash":"` + strings.ToUpper(hash) + `","revision":"` + string(rev) + `"}`,
		`{"targetProjectId":"p2","previewHash":"` + hash + `","revision":"not-a-rev"}`,
	} {
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":move", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid move %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	stub.err = errs.Conflict("stale_record_move_preview", "移动预览已过期，请重新预览")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":move", strings.NewReader(moveBody)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"stale_record_move_preview"`) {
		t.Fatalf("stale move got %d %s", rec.Code, rec.Body)
	}
}

func TestUpdateRecordFieldGroupHandler(t *testing.T) {
	actor := testActor(t)
	const recID = "01961409-0ed9-720a-902a-100000000001"
	rev := workitembiz.WorkItemRevision(strings.Repeat("c", 64))

	stub := &stubService{
		record: workitembiz.Record{ID: recID, WorkItemRevision: rev},
	}
	h := NewHandler(stub, nil, nil, nil, nil, testObjectMemberHooks())
	srv := kratoshttp.NewServer()
	r := srv.Route("/")
	r.Handle(http.MethodPost, "/open/v1/projects/{projectId}/records/{recordId}:update-field-group", func(ctx kratoshttp.Context) error {
		return h.UpdateRecordFieldGroup(ctx, actor)
	})

	for _, body := range []string{
		`{"fieldId":"bids","action":"append","group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"replace","index":0,"expected":{"vendor":"A","note":null},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"remove","index":0,"expected":{"vendor":"B"}}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":update-field-group", strings.NewReader(body)))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revision":"`+string(rev)+`"`) {
			t.Fatalf("valid update-field-group %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
	for _, body := range []string{
		`{"fieldId":"bids","action":"append","index":0,"group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"append","expected":{"vendor":"A"},"group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"replace","expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"replace","index":-1,"expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"remove","index":0,"expected":{"vendor":"A"},"group":{"vendor":"B"}}`,
		`{"fieldId":"bids","action":"other","group":{"vendor":"A"}}`,
		`{"fieldId":"bids","action":"append","group":{"vendor":"A"},"extra":1}`,
	} {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/open/v1/projects/p1/records/"+recID+":update-field-group", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid update-field-group %s got %d %s", body, rec.Code, rec.Body.String())
		}
	}
}
