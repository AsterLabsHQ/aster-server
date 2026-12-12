package main

import (
	platformconfig "ones.local/backend/internal/platform/config"
	"ones.local/backend/internal/platform/files"
)

func fileLimits(cfg platformconfig.Config) files.Limits {
	return files.Limits{
		MaxBytes: cfg.FileMaxBytes, ProjectBytes: cfg.FileProjectBytes, DerivedBytes: cfg.FileDerivedBytes,
		UploadTTL: cfg.FileUploadTTL, VerifyMinBytesPerSecond: cfg.FileVerifyMinBytesPerSecond,
	}
}
