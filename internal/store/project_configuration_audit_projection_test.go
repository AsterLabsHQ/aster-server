package store

import (
	"reflect"
	"testing"
)

func TestProjectProjectConfigurationAuditDetails(t *testing.T) {
	for _, test := range []struct {
		kind string
		raw  string
		want map[string]any
	}{
		{
			kind: "project.created",
			raw:  `{"spaceId":"shared-space","templateId":"private-template","templateParts":["modules"],"spaceReleaseRevision":4,"templateRevision":8,"permissionGroupMappingCount":3,"includeSampleData":true}`,
			want: map[string]any{"spaceReleaseRevision": int64(4), "templateRevision": int64(8), "permissionGroupMappingCount": int64(3), "includeSampleData": true},
		},
		{
			kind: "project.config_published",
			raw:  `{"revision":7,"definitionProjectRevision":7,"restoredFromRevision":2,"peerProjectId":"peer","fields":[{"name":"private"}]}`,
			want: map[string]any{"revision": int64(7), "definitionProjectRevision": int64(7), "restoredFromRevision": int64(2)},
		},
		{
			kind: "project.space_release_adopted",
			raw:  `{"spaceId":"shared-space","spaceReleaseRevision":9,"previousSpaceReleaseRevision":6,"projectRevision":24,"snapshot":{"routes":"private"}}`,
			want: map[string]any{"spaceReleaseRevision": int64(9), "previousSpaceReleaseRevision": int64(6), "projectRevision": int64(24)},
		},
		{
			kind: projectDefinitionDraftRestoredEvent,
			raw:  `{"sourceDefinitionRevision":2,"draftRevision":5,"baseProjectRevision":10,"previewHash":"private","config":{"type":"private"}}`,
			want: map[string]any{"sourceDefinitionRevision": int64(2), "draftRevision": int64(5), "baseProjectRevision": int64(10)},
		},
		{
			kind: "project.template_created",
			raw:  `{"templateId":"private-template","spaceId":"shared-space","configRevision":0,"independentDefinitions":true,"sourceProjectId":"peer-project"}`,
			want: map[string]any{"configRevision": int64(0), "independentDefinitions": true},
		},
		{
			kind: "project.template_published",
			raw:  `{"templateId":"private-template","templateRevision":4,"draftRevision":5,"spaceReleaseRevision":6,"spaceId":"peer-space","sourceProjectConfigRevision":9,"requestId":"private"}`,
			want: map[string]any{"templateRevision": int64(4), "draftRevision": int64(5), "spaceReleaseRevision": int64(6)},
		},
		{
			kind: "project.template_upgraded",
			raw:  `{"templateId":"private-template","templateRevision":3,"projectRevision":2,"sections":["modules","taskTemplates"],"previousTemplateRevisions":{"space":1},"templateRevisions":{"space":3},"resolutions":[{"id":"private"}]}`,
			want: map[string]any{"templateRevision": int64(3), "projectRevision": int64(2), "sections": []string{"modules", "taskTemplates"}},
		},
		{
			kind: "project.member_added",
			raw:  `{"role":"editor","previousRole":"viewer","memberId":"local-user","name":"private"}`,
			want: map[string]any{"role": "editor"},
		},
		{
			kind: "project.member_role_changed",
			raw:  `{"previousRole":"admin","role":"viewer","memberId":"local-user","actorMemberId":"private"}`,
			want: map[string]any{"role": "viewer", "previousRole": "admin"},
		},
		{
			kind: "project.member_removed",
			raw:  `{"previousRole":"editor","role":"viewer","memberId":"departed","requestId":"private"}`,
			want: map[string]any{"previousRole": "editor"},
		},
		{
			kind: "project.role_default_bindings_updated",
			raw:  `{"revision":4,"bindingKeys":["private/role/id"],"memberIds":["private"],"assigneeIds":["private"]}`,
			want: map[string]any{"revision": int64(4)},
		},
		{
			kind: "project.cross_space_field_bindings_updated",
			raw:  `{"revision":3,"sourceSpaceId":"peer","bindings":[{"name":"private"}],"relationId":"private"}`,
			want: map[string]any{"revision": int64(3)},
		},
		{
			kind: "project.cross_project_date_rule_bindings_updated",
			raw:  `{"revision":2,"bindingCount":0,"bindings":{"peerProjectId":"private"}}`,
			want: map[string]any{"revision": int64(2), "bindingCount": int64(0)},
		},
		{
			kind: "automation.template_activated",
			raw:  `{"projectConfigRevision":8,"presetId":"private-preset","installationId":"private-installation","authorizationId":"private-authorization"}`,
			want: map[string]any{"projectConfigRevision": int64(8)},
		},
		{
			kind: "automation.rule_created",
			raw:  `{"revision":1,"previousRevision":0,"enabled":true,"projectConfigRevision":2,"installationId":"private","trigger":{"eventType":"private"},"conditions":[{"value":"private"}],"action":{"values":{"title":"private"}}}`,
			want: map[string]any{"revision": int64(1), "enabled": true, "projectConfigRevision": int64(2)},
		},
		{
			kind: "automation.rule_updated",
			raw:  `{"revision":9223372036854775807,"previousRevision":1,"enabled":true,"projectConfigRevision":2,"authorizationId":"private"}`,
			want: map[string]any{"revision": int64(9223372036854775807), "previousRevision": int64(1), "enabled": true, "projectConfigRevision": int64(2)},
		},
		{
			kind: "automation.rule_paused",
			raw:  `{"revision":3,"previousRevision":2,"enabled":false,"projectConfigRevision":2,"jobId":"private","runId":"private"}`,
			want: map[string]any{"revision": int64(3), "previousRevision": int64(2), "enabled": false, "projectConfigRevision": int64(2)},
		},
		{
			kind: "project.view_deleted",
			raw:  `{"viewId":"local-view","name":"private","filter":{"owner":"private"}}`,
			want: map[string]any{},
		},
		{
			kind: "work_item.status_changed",
			raw:  `{"revision":1,"status":"done","privateChanges":{"name":"private"}}`,
			want: map[string]any{},
		},
		{
			kind: "project.unrecognized",
			raw:  `{"revision":1,"name":"private","projectId":"peer"}`,
			want: map[string]any{},
		},
	} {
		t.Run(test.kind, func(t *testing.T) {
			got, err := projectProjectConfigurationAuditDetails(test.kind, []byte(test.raw))
			if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %#v and %v, want %#v", got, err, test.want)
			}
		})
	}
}

func TestProjectConfigurationAuditDetailInvalidHistoricalFields(t *testing.T) {
	for _, test := range []struct {
		kind string
		raw  string
		want map[string]any
	}{
		{
			kind: "project.template_upgraded",
			raw:  `{"templateRevision":null,"projectRevision":5,"sections":["modules","https://source.invalid"]}`,
			want: map[string]any{"projectRevision": int64(5)},
		},
		{
			kind: "project.template_upgraded",
			raw:  `{"projectRevision":{"token":"private"},"sections":["modules","modules"]}`,
			want: map[string]any{},
		},
		{
			kind: "project.member_role_changed",
			raw:  `{"role":"https://source.invalid","previousRole":{"memberId":"private"}}`,
			want: map[string]any{},
		},
		{
			kind: "automation.rule_paused",
			raw:  `{"revision":-1,"previousRevision":9223372036854775808,"enabled":"false","projectConfigRevision":2.5}`,
			want: map[string]any{},
		},
		{kind: "project.config_published", want: map[string]any{}},
	} {
		got, err := projectProjectConfigurationAuditDetails(test.kind, []byte(test.raw))
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s %s got %#v and %v, want %#v", test.kind, test.raw, got, err, test.want)
		}
	}
}
