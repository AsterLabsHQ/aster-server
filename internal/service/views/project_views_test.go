package views

import "testing"

func TestValidateSavedViewBoardJSON(t *testing.T) {
	hooks := testWriteHooks()
	if err := hooks.validateSavedViewJSON([]byte(`{"mode":"board"}`), savedViewCreate); err != nil {
		t.Errorf("board creation requires settings: %v", err)
	}
	if err := hooks.validateSavedViewJSON([]byte(`{"mode":"list"}`), savedViewUpdate); err != nil {
		t.Errorf("list edit requires board settings: %v", err)
	}
	for _, raw := range []string{`{"mode":"board"}`, `{"mode":"board","board":null}`} {
		if err := hooks.validateSavedViewJSON([]byte(raw), savedViewUpdate); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{
		`{"mode":"board","board":{"swimlaneBy":{"property":"assignee"}}}`,
		`{"mode":"board","typeId":"issue","board":{"swimlaneBy":{"fieldId":"priority"},"columnLimits":[{"statusId":"open","limit":2}]}}`,
		`{"mode":"list","board":{}}`,
		`{"mode":"board","board":{}}`,
		`{"mode":"board","board":{"columnLimits":[]}}`,
	} {
		if err := hooks.validateSavedViewJSON([]byte(raw), savedViewUpdate); err != nil {
			t.Errorf("rejected %s: %v", raw, err)
		}
		if err := hooks.ValidateTemplateSavedViewJSON([]byte(raw)); err == nil {
			t.Errorf("accepted template settings %s", raw)
		}
	}
	for _, raw := range []string{
		`{"Board":{}}`, `{"board":null}`, `{"board":[]}`, `{"board":{"unexpected":true}}`,
		`{"board":{"swimlaneBy":{}}}`, `{"board":{"swimlaneBy":{"Property":"assignee"}}}`,
		`{"board":{"swimlaneBy":{"property":"assignee","fieldId":""}}}`,
		`{"board":{"swimlaneBy":{"fieldId":"bad id"}}}`, `{"board":{"swimlaneBy":{"property":"type"}}}`,
		`{"board":{"columnLimits":null}}`, `{"board":{"columnLimits":[null]}}`,
		`{"board":{"columnLimits":[{"statusId":"open"}]}}`, `{"board":{"columnLimits":[{"limit":1}]}}`,
		`{"board":{"columnLimits":[{"statusId":"open","limit":1.5}]}}`,
		`{"board":{"columnLimits":[{"statusId":"open","limit":2,"extra":true}]}}`,
	} {
		if err := hooks.validateSavedViewJSON([]byte(raw), savedViewCreate); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestValidateSavedViewGroupByJSON(t *testing.T) {
	hooks := testWriteHooks()
	for _, raw := range []string{`{"groupBy":{"property":"assignee"}}`, `{"typeId":"issue","groupBy":{"fieldId":"priority"}}`} {
		if err := hooks.validateSavedViewJSON([]byte(raw), savedViewUpdate); err != nil {
			t.Errorf("rejected %s: %v", raw, err)
		}
		if err := hooks.ValidateTemplateSavedViewJSON([]byte(raw)); err != nil {
			t.Errorf("rejected template settings %s: %v", raw, err)
		}
	}
	for _, raw := range []string{
		`{"GroupBy":{"property":"type"}}`, `{"groupBy":null}`, `{"groupBy":{}}`, `{"groupBy":{"property":"priority"}}`,
		`{"groupBy":{"property":"type","fieldId":"priority"}}`, `{"groupBy":{"fieldId":"bad id"}}`, `{"groupBy":{"property":"type","order":1}}`,
	} {
		if err := hooks.validateSavedViewJSON([]byte(raw), savedViewCreate); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
