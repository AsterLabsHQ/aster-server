package server_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"slices"
	"testing"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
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

func assertAttachmentIDs(t *testing.T, record workitemmodel.Record, fieldID string, want ...string) {
	t.Helper()
	var ids []string
	must(t, json.Unmarshal(record.Values[fieldID], &ids))
	if ids == nil || !slices.Equal(ids, want) {
		t.Fatalf("attachment IDs for %s = %v, want %v", fieldID, ids, want)
	}
}

func uploadAPITestAttachment(t *testing.T, db *sql.DB, store filestore.Store, world *projectfixture.World, actor testworld.Actor, projectID, fileName string, content []byte) workitembiz.WorkItemAttachment {
	t.Helper()
	return attachmentfixture.Upload(t, db, store, world.WorkItems, workItemActorForAPITest(t, actor), projectID, fileName, content)
}

func assertAttachmentTestDownload(t *testing.T, world *projectfixture.World, actor testworld.Actor, projectID, recordID string, file workitembiz.WorkItemAttachment, content []byte) {
	t.Helper()
	result, err := world.WorkItems.DownloadWorkItemAttachment(t.Context(), workItemActorForAPITest(t, actor), projectID, recordID, file.ID)
	must(t, err)
	metadata := result.Attachment
	body := attachmentfixture.Download(t, result.Download)
	if metadata != file || !bytes.Equal(body, content) {
		t.Fatalf("download bytes or metadata changed: metadata %+v, length %d, upload %+v, length %d", metadata, len(body), file, len(content))
	}
	if _, ok := workitemmodel.AttachmentPreviewType(file.FileName); ok != (result.Preview != nil) || ok && !bytes.Equal(attachmentfixture.Download(t, *result.Preview), content) {
		t.Fatalf("wrong preview of %s: %+v", file.FileName, result.Preview)
	}
}
