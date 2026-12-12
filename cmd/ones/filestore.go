package main

import (
	"context"

	"ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/platform/filestore"
)

func openFileStore(ctx context.Context, cfg config.FileStoreConfig) (filestore.Store, error) {
	switch cfg.Driver {
	case "s3":
		return filestore.NewS3(ctx, filestore.S3Config{
			Region:          cfg.S3Region,
			Bucket:          cfg.S3Bucket,
			Endpoint:        cfg.S3Endpoint,
			PublicEndpoint:  cfg.S3PublicEndpoint,
			PathStyle:       cfg.S3PathStyle,
			AccessKeyID:     cfg.S3AccessKeyID.Value(),
			SecretAccessKey: cfg.S3SecretAccessKey.Value(),
			SessionToken:    cfg.S3SessionToken.Value(),
		})
	default:
		return nil, nil
	}
}
