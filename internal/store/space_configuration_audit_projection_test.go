package store

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestProjectSpaceConfigurationAuditDetails(t *testing.T) {
	for _, test := range []struct {
		name, kind, raw, want string
	}{
		{
			name: "settings keep supported local before and after fields",
			kind: "space.settings_updated",
			raw: `{
				"before":{"spaceId":"local","name":"制作","iconKey":"","baseTimeZone":"UTC","showLateNodes":false,"revision":1,"privateUrl":"https://peer.invalid"},
				"after":{"spaceId":"local","name":"审核","iconKey":"film","baseTimeZone":"Asia/Shanghai","showLateNodes":true,"revision":2,"token":"hidden"},
				"changedFields":["name","iconKey","baseTimeZone","showLateNodes"],"actor":{"id":"peer"}
			}`,
			want: `{
				"before":{"spaceId":"local","name":"制作","iconKey":"","baseTimeZone":"UTC","showLateNodes":false,"revision":1},
				"after":{"spaceId":"local","name":"审核","iconKey":"film","baseTimeZone":"Asia/Shanghai","showLateNodes":true,"revision":2},
				"changedFields":["name","iconKey","baseTimeZone","showLateNodes"]
			}`,
		},
		{
			name: "created group has no before snapshot",
			kind: "space.user_group_created",
			raw:  `{"before":null,"after":{"id":"g","spaceId":"local","name":"审核","revision":1,"active":true,"memberIds":[],"departmentIds":["department"],"space":{"name":"peer"}}}`,
			want: `{"after":{"id":"g","spaceId":"local","name":"审核","revision":1,"active":true,"memberIds":[],"departmentIds":["department"]}}`,
		},
		{
			name: "system grants retain revision zero and empty lists",
			kind: spaceSystemDepartmentGrantsUpdatedEvent,
			raw:  `{"revision":1,"before":{"revision":0,"adminDepartmentIds":[],"memberDepartmentIds":[]},"after":{"revision":1,"adminDepartmentIds":["dept"],"memberDepartmentIds":[],"members":["private"]}}`,
			want: `{"revision":1,"before":{"revision":0,"adminDepartmentIds":[],"memberDepartmentIds":[]},"after":{"revision":1,"adminDepartmentIds":["dept"],"memberDepartmentIds":[]}}`,
		},
		{
			name: "direct removal retains local target member and previous role",
			kind: "space.membership_updated",
			raw:  `{"memberId":"member","action":"removed","previousRole":"admin","role":"","actorMemberId":"peer","roles":{"other":"private"}}`,
			want: `{"memberId":"member","action":"removed","previousRole":"admin","role":""}`,
		},
		{
			name: "configuration publication keeps only revisions",
			kind: "space.config_published",
			raw:  `{"revision":3,"draftRevision":7,"snapshot":{"sources":["sensitive"]}}`,
			want: `{"revision":3,"draftRevision":7}`,
		},
		{
			name: "template copy keeps only local target metadata",
			kind: "space.project_template_copied",
			raw:  `{"templateId":"local-template","templateRevision":2,"spaceReleaseRevision":1,"sourceSpaceId":"peer","sourceProjectId":"private-project","sourceTemplateId":"private-template","sourceTemplateRevision":9,"name":"private name"}`,
			want: `{"templateId":"local-template","templateRevision":2,"spaceReleaseRevision":1}`,
		},
		{
			name: "configuration import omits peer and imported content",
			kind: "space.config_template_imported",
			raw:  `{"draftRevision":4,"sourceTemplateId":"private","added":[{"name":"private name"}],"mappings":{"source":"peer"}}`,
			want: `{"draftRevision":4}`,
		},
		{
			name: "panorama keeps only target metadata",
			kind: "space.panorama_view_created",
			raw:  `{"viewId":"local-view","revision":1,"sources":["peer-project"],"name":"private name"}`,
			want: `{"viewId":"local-view","revision":1}`,
		},
		{
			name: "mirrored relation keeps no peer actor or scope",
			kind: "space.cross_space_relation_accepted",
			raw:  `{"relationId":"relation","revision":2,"initiatedHere":false,"state":"active","actorMemberId":"peer-user","sourceSpaceId":"peer-space","targetProjectId":"peer-project"}`,
			want: `{"relationId":"relation","revision":2,"initiatedHere":false,"state":"active"}`,
		},
		{
			name: "node sync direction uses typed local values",
			kind: "space.cross_space_node_sync_rules_updated",
			raw:  `{"relationId":"relation","direction":"source_to_target","revision":3,"initiatedHere":true,"enabled":false,"rules":{"name":"private"}}`,
			want: `{"relationId":"relation","direction":"source_to_target","revision":3,"initiatedHere":true,"enabled":false}`,
		},
		{
			name: "template sync keeps only local draft and release revisions",
			kind: "space.template_sync_applied",
			raw:  `{"linkId":"local-link","draftRevision":8,"targetSpaceReleaseRevision":5,"sourceSpaceId":"peer","sourceTemplateId":"private-template","sourceTemplateRevision":4,"mappings":{"source":"private"},"issueCode":"private"}`,
			want: `{"draftRevision":8,"targetSpaceReleaseRevision":5}`,
		},
		{
			name: "template detach has resource metadata only",
			kind: "space.template_sync_detached",
			raw:  `{"linkId":"local-link","detachedFromSpaceId":"peer","sourceSpaceId":"peer","sourceTemplateId":"private-template","appliedTemplateRevision":4}`,
			want: `{}`,
		},
		{
			name: "malformed historical fields are omitted without hiding valid siblings",
			kind: "space.settings_updated",
			raw:  `{"before":"legacy","after":{"spaceId":null,"revision":"1","name":{"token":"private"},"showLateNodes":false,"baseTimeZone":"https://peer.invalid"},"changedFields":["name","sourceToken"]}`,
			want: `{"after":{"showLateNodes":false}}`,
		},
		{
			name: "arrays cannot carry arbitrary objects or invalid member IDs",
			kind: "space.user_group_updated",
			raw:  `{"after":{"active":false,"memberIds":["member",null],"departmentIds":[{"id":"private"}],"revision":4}}`,
			want: `{"after":{"active":false,"revision":4}}`,
		},
		{
			name: "unknown event is metadata only",
			kind: "space.future_event",
			raw:  `{"revision":1,"name":"private","memberId":"peer","after":{"name":"private"}}`,
			want: `{}`,
		},
		{
			name: "missing historical details are empty",
			kind: "space.settings_updated",
			want: `{}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := projectSpaceConfigurationAuditDetails(test.kind, []byte(test.raw))
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var expected map[string]any
			if err := json.Unmarshal([]byte(test.want), &expected); err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(expected)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(want, encoded) {
				t.Fatalf("got %s, want %s", encoded, want)
			}
		})
	}
}
