package server

import "testing"

func TestRecordRelatedViewSettingsInput(t *testing.T) {
	const prefix = `{"expectedFormId":"delivery-detail","expectedConfigRevision":1,"expectedRevision":0,`
	for _, test := range []struct {
		name, body string
		valid      bool
	}{
		{"save empty override", prefix + `"operations":{}}`, true},
		{"save sort", prefix + `"operations":{"sortColumnId":"title","sortDirection":"desc"}}`, true},
		{"reset", prefix + `"resetToDefaults":true}`, true},
		{"missing settings revision", `{"expectedFormId":"detail","expectedConfigRevision":1,"operations":{}}`, false},
		{"missing form", `{"expectedConfigRevision":1,"expectedRevision":0,"operations":{}}`, false},
		{"negative revision", `{"expectedFormId":"detail","expectedConfigRevision":1,"expectedRevision":-1,"operations":{}}`, false},
		{"null config revision", `{"expectedFormId":"detail","expectedConfigRevision":null,"expectedRevision":0,"operations":{}}`, false},
		{"operations and reset", prefix + `"operations":{},"resetToDefaults":true}`, false},
		{"missing operations", prefix + `"resetToDefaults":false}`, false},
		{"null operations", prefix + `"operations":null}`, false},
		{"null reset", prefix + `"operations":{},"resetToDefaults":null}`, false},
		{"duplicate operations member", prefix + `"operations":{"sortColumnId":"title","sortColumnId":"type"}}`, false},
		{"invalid sort", prefix + `"operations":{"sortDirection":"desc"}}`, false},
		{"unknown operations", prefix + `"operations":{"skipViewDefaults":true}}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := viewsValidationOnlyHooks().ValidateRecordRelatedViewSettingsJSON([]byte(test.body)); (err == nil) != test.valid {
				t.Fatalf("valid=%t: got %v", test.valid, err)
			}
		})
	}
}
