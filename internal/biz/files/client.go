package files

import (
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
)

type Limits struct {
	MaxBytes, ProjectBytes, DerivedBytes int64
	UploadTTL                            time.Duration
	VerifyMinBytesPerSecond              int64
}

func (l Limits) Defaults() Limits {
	if l.MaxBytes == 0 {
		l.MaxBytes = 20 << 30
	}
	if l.ProjectBytes == 0 {
		l.ProjectBytes = 100 << 30
	}
	if l.DerivedBytes == 0 {
		l.DerivedBytes = 50 << 30
	}
	if l.UploadTTL == 0 {
		l.UploadTTL = 24 * time.Hour
	}
	if l.VerifyMinBytesPerSecond == 0 {
		l.VerifyMinBytesPerSecond = 10 << 20
	}
	return l
}

type CreateInput struct {
	FileName  string `json:"fileName"`
	SizeBytes int64  `json:"sizeBytes"`
	// The digest of the whole file is optional, because a browser has to load the
	// file for it. The digests of the parts protect the transfer either way.
	SHA256 string `json:"sha256"`
}

type Upload struct {
	ID           string           `json:"id"`
	State        string           `json:"state"`
	FileName     string           `json:"fileName"`
	SizeBytes    int64            `json:"sizeBytes"`
	SHA256       string           `json:"sha256,omitempty"`
	PartBytes    int64            `json:"partBytes"`
	ExpiresAt    time.Time        `json:"expiresAt"`
	Parts        []filestore.Part `json:"parts,omitempty"`
	MissingParts []int            `json:"missingParts,omitempty"`
	FailureCode  string           `json:"failureCode,omitempty"`
}

type PartInput struct {
	Number int    `json:"number"`
	SHA256 string `json:"sha256"`
}

type SignedPart struct {
	Number int                     `json:"number"`
	Upload filestore.SignedRequest `json:"upload"`
}

type CompletedPart struct {
	Number int    `json:"number"`
	ETag   string `json:"etag"`
}
