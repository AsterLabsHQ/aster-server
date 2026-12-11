package main

import (
	"context"
	"log/slog"

	"ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/platform/filestore"
)

func openFileStore(ctx context.Context, cfg config.FileStoreConfig) (filestore.Store, func(), error) {
	switch cfg.Driver {
	case "local":
		local, err := filestore.NewLocal(filestore.LocalConfig{
			Directory:  cfg.LocalDirectory,
			BaseURL:    cfg.LocalBaseURL,
			SigningKey: cfg.LocalSigningKey.Bytes(),
		})
		if err != nil {
			return nil, nil, err
		}
		return local, func() {
			if err := local.Close(); err != nil {
				slog.Warn("could not close local attachment store", "event", "filestore.close_failed")
			}
		}, nil
	case "s3":
		store, err := filestore.NewS3(ctx, filestore.S3Config{
			Region:          cfg.S3Region,
			Bucket:          cfg.S3Bucket,
			Endpoint:        cfg.S3Endpoint,
			PublicEndpoint:  cfg.S3PublicEndpoint,
			PathStyle:       cfg.S3PathStyle,
			AccessKeyID:     cfg.S3AccessKeyID.Value(),
			SecretAccessKey: cfg.S3SecretAccessKey.Value(),
			SessionToken:    cfg.S3SessionToken.Value(),
		})
		if err != nil {
			return nil, nil, err
		}
		return store, func() {}, nil
	default:
		return nil, func() {}, nil
	}
}
