package api_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"slices"
	"testing"

	"ones.local/backend/internal/contracts/workitemcontract"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/platform/filestore"
	"ones.local/backend/internal/tools/testworld"
	"ones.local/backend/internal/tools/testworld/attachmentfixture"
	"ones.local/backend/internal/tools/testworld/projectfixture"
)

const attachmentTypeID = "attachment-entry"
const requiredAttachmentField = "documents"
const optionalAttachmentField = "supporting"

func attachmentFieldValue(t *testing.T, ids ...string) json.RawMessage {
	t.Helper()
	if ids == nil {
		ids = []string{}
	}
	value, err := json.Marshal(ids)
	must(t, err)
	return value
}

func assertAttachmentIDs(t *testing.T, record workitemcontract.Record, fieldID string, want ...string) {
	t.Helper()
	var ids []string
	must(t, json.Unmarshal(record.Values[fieldID], &ids))
	if ids == nil || !slices.Equal(ids, want) {
		t.Fatalf("attachment IDs for %s = %v, want %v", fieldID, ids, want)
	}
}

func uploadAPITestAttachment(t *testing.T, db *sql.DB, store filestore.Store, world *projectfixture.World, actor testworld.Actor, projectID, fileName string, content []byte) domainworkitem.WorkItemAttachment {
	t.Helper()
	return attachmentfixture.Upload(t, db, store, world.WorkItems, workItemActorForAPITest(t, actor), projectID, fileName, content)
}

func assertAttachmentTestDownload(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string, file domainworkitem.WorkItemAttachment, content []byte) {
	t.Helper()
	result, err := world.WorkItems.DownloadWorkItemAttachment(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID, file.ID)
	must(t, err)
	metadata := result.Attachment
	body := attachmentfixture.Download(t, result.Download)
	if metadata != file || !bytes.Equal(body, content) {
		t.Fatalf("download bytes or metadata changed: metadata %+v, length %d, upload %+v, length %d", metadata, len(body), file, len(content))
	}
}
