package data

import (
	filesbiz "github.com/AsterLabsHQ/aster-server/internal/biz/files"
	"github.com/AsterLabsHQ/aster-server/internal/conf"
)

func NewFileLimits(cfg conf.Config) filesbiz.Limits {
	return filesbiz.Limits{
		MaxBytes: cfg.FileMaxBytes, ProjectBytes: cfg.FileProjectBytes, DerivedBytes: cfg.FileDerivedBytes,
		UploadTTL: cfg.FileUploadTTL, VerifyMinBytesPerSecond: cfg.FileVerifyMinBytesPerSecond,
	}
}
