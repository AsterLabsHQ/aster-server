package model

import (
	"reflect"
	"testing"
)

func TestSpaceAuditDetailsLeaveOutMissingRoles(t *testing.T) {
	for _, tc := range []struct {
		event, raw string
		want       map[string]any
	}{
		{"space.membership_updated", `{"memberId":"m","action":"added","previousRole":"","role":"admin"}`, map[string]any{"memberId": "m", "action": "added", "role": "admin"}},
		{"space.membership_updated", `{"memberId":"m","action":"removed","previousRole":"member","role":""}`, map[string]any{"memberId": "m", "action": "removed", "previousRole": "member"}},
		{"space.notification_channel_updated", `{"kind":"webhook","enabled":false,"deliveryConfigurationChanged":true}`, map[string]any{"enabled": false}},
	} {
		got, err := ProjectSpaceAuditDetails(tc.event, []byte(tc.raw))
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, %v; want %v", tc.raw, got, err, tc.want)
		}
	}
}
