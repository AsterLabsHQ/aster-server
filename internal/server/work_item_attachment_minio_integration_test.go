//go:build minio

package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/google/uuid"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

// Exercise both persistence boundaries together. Use only a disposable MinIO.
func TestMultipartRecordOnPostgresAndMinIO(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	cfg := filestore.S3Config{
		Endpoint:        os.Getenv("ONES_FILESTORE_TEST_S3_ENDPOINT"),
		AccessKeyID:     os.Getenv("ONES_FILESTORE_TEST_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("ONES_FILESTORE_TEST_S3_SECRET_KEY"),
		Bucket:          "aster-record-" + uuid.NewString(), Region: "us-east-1", PathStyle: true,
	}
	if cfg.Endpoint == "" || cfg.AccessKeyID == "" || cfg.SecretAccessKey == "" {
		t.Fatal("configure disposable ONES_FILESTORE_TEST_S3_* storage")
	}
	store, err := filestore.NewS3(ctx, cfg)
	must(t, err)
	client := s3.New(s3.Options{Region: cfg.Region, BaseEndpoint: aws.String(cfg.Endpoint), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretAccessKey, "")})
	_, err = client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: &cfg.Bucket})
	must(t, err)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		// Only keys in this test's newly created bucket can be removed.
		if err := store.ScanSources(cleanup, func(page []filestore.Source) error {
			for _, obj := range page {
				if obj.MPU != "" {
					if err := store.Abort(cleanup, obj.Key, obj.MPU); err != nil {
						return err
					}
				} else if err := store.Delete(cleanup, obj.Key); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Error(err)
		}
		if _, err := client.DeleteBucket(cleanup, &s3.DeleteBucketInput{Bucket: &cfg.Bucket}); err != nil {
			t.Error(err)
		}
	})

	repo := projectfixture.New(db, workitem.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	actor := workItemActorForAPITest(t, admin)
	p := makeLegacyAttachmentProject(t, repo, admin, "分片上传")
	data := append(bytes.Repeat([]byte("frame000"), 2<<20), 0xff)
	a := uploadAPITestAttachment(t, db, store, repo, admin, p.ID, "多片.bin", data)
	b := uploadAPITestAttachment(t, db, store, repo, admin, p.ID, "单片.bin", []byte("a"))
	item, err := repo.WorkItems.CreateWorkItem(ctx, actor, p.ID, workitemmodel.CreateWorkItemInput{
		TypeID: attachmentTypeID, Title: "文件回归",
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, b.ID, a.ID)},
	}, "create-with-files")
	must(t, err)
	assertAttachmentTestDownload(t, repo, admin, p.ID, item.ID, a, data)
	_, err = repo.WorkItems.UpdateRecord(ctx, actor, p.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
		Values: map[string]json.RawMessage{requiredAttachmentField: attachmentFieldValue(t, b.ID)}})
	must(t, err)
	assertAttachmentTestMissing(t, repo, admin, p.ID, item.ID, a.ID)
	var key string
	must(t, db.QueryRowContext(ctx, `UPDATE file_uploads SET delete_after=now() WHERE id=$1 AND state='discarding' RETURNING object_key`, a.ID).Scan(&key))
	ok, err := (files.Client{Store: store}).RunNext(ctx, db)
	must(t, err)
	exists, err := store.Exists(ctx, key)
	must(t, err)
	var used, reserved int64
	must(t, db.QueryRowContext(ctx, `SELECT used_bytes,reserved_bytes FROM file_quotas WHERE tenant_id=$1 AND project_id=$2`, admin.TenantID, p.ID).Scan(&used, &reserved))
	if !ok || exists || used != 1 || reserved != 0 {
		t.Fatalf("gc=%v exists=%v used=%d reserved=%d", ok, exists, used, reserved)
	}
	assertAttachmentTestDownload(t, repo, admin, p.ID, item.ID, b, []byte("a"))
}
