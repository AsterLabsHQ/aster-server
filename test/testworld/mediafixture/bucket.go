// Package mediafixture provides an in-memory private store for coordinator tests.
package mediafixture

import (
	"bytes"
	"context"
	"io"
	"strings"
	"time"

	filestorebiz "github.com/AsterLabsHQ/aster-server/internal/biz/filestore"
	"github.com/AsterLabsHQ/aster-server/internal/data/filestore"
)

type Bucket struct {
	filestore.Store
	Data     map[string][]byte
	AfterPut func()
}

func (b *Bucket) OpenSource(_ context.Context, key string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(b.Data[key])), nil
}
func (b *Bucket) PutDerived(_ context.Context, key string, src io.Reader, _ int64, _ string) error {
	data, err := io.ReadAll(src)
	if err == nil {
		b.Data[key] = data
		if b.AfterPut != nil {
			b.AfterPut()
		}
	}
	return err
}
func (b *Bucket) OpenDerived(_ context.Context, key string, offset, length int64) (io.ReadCloser, error) {
	if len(b.Data[key]) < int(offset+length) {
		return nil, io.ErrUnexpectedEOF
	}
	return io.NopCloser(bytes.NewReader(b.Data[key][offset : offset+length])), nil
}
func (b *Bucket) SignDerived(_ context.Context, key, mime string) (filestorebiz.SignedRequest, error) {
	if len(b.Data[key]) == 0 || mime == "" {
		return filestorebiz.SignedRequest{}, filestorebiz.ErrNotFound
	}
	return filestorebiz.SignedRequest{URL: "https://signed.example/preview", ExpiresAt: time.Now().Add(time.Minute)}, nil
}
func (b *Bucket) DeleteDerived(_ context.Context, prefix string) error {
	for k := range b.Data {
		if strings.HasPrefix(k, prefix) {
			delete(b.Data, k)
		}
	}
	return nil
}
