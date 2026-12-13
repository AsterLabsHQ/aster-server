package notification

import (
	"context"
	"database/sql"
	"testing"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
)

func TestWorkItemLinkUsesDeliveryOrganization(t *testing.T) {
	channels, err := NewChannelConfig(nil, "https://links.example.test/projects/{projectId}/records/{workItemId}?view=detail")
	if err != nil {
		t.Fatal(err)
	}
	channels = channels.WithOrganizationOrigin(func(_ context.Context, _ *sql.Tx, tenant string) (string, error) {
		return "https://" + tenant + ".ones.example.test", nil
	})
	for _, slug := range []string{"alpha", "beta"} {
		template, err := channels.workItemTemplate(context.Background(), nil, slug)
		if err != nil {
			t.Fatal(err)
		}
		want := "https://" + slug + ".ones.example.test/projects/project/records/item?view=detail"
		if got := notificationmodel.WorkItemURL(template, "project", "item"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}
