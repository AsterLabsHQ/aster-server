package filestore

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	maxObjectHeaderBytes  = 1024
	localStagingDirectory = ".staging"
)

var (
	errObjectExists = errors.New("filestore: object already exists")
	errLinkExpired  = errors.New("filestore: signed URL expired")

	_ Store        = (*Local)(nil)
	_ Importer     = (*Local)(nil)
	_ http.Handler = (*Local)(nil)
)

type LocalConfig struct {
	Directory  string
	BaseURL    string
	SigningKey []byte
	Now        func() time.Time
}

// Local serves signed development URLs and stores each verified object as a
// single immutable file. Close releases the rooted directory handle.
type Local struct {
	root       *os.Root
	baseURL    url.URL
	signingKey []byte
	now        func() time.Time
}

type linkClaims struct {
	ExpiresAt int64
	Upload    *Object
}

func NewLocal(settings LocalConfig) (*Local, error) {
	baseURL, err := parseEndpoint(settings.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("filestore: local base URL: %w", err)
	}
	prefix := strings.TrimSuffix(baseURL.Path, "/")
	if prefix == "" || path.Clean(prefix) != prefix || !strings.HasPrefix(prefix, "/") {
		return nil, errors.New("filestore: local base URL requires a canonical mount path")
	}
	baseURL.Path = prefix + "/"
	if len(settings.SigningKey) < 32 {
		return nil, errors.New("filestore: local signing key must have at least 32 bytes")
	}
	if err := os.MkdirAll(settings.Directory, 0o700); err != nil {
		return nil, fmt.Errorf("filestore: create local directory: %w", err)
	}
	root, err := os.OpenRoot(settings.Directory)
	if err != nil {
		return nil, fmt.Errorf("filestore: open local directory: %w", err)
	}
	if err := root.MkdirAll(localStagingDirectory, 0o700); err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("filestore: create local staging directory: %w", err)
	}
	if settings.Now == nil {
		settings.Now = time.Now
	}
	return &Local{root: root, baseURL: *baseURL, signingKey: append([]byte(nil), settings.SigningKey...), now: settings.Now}, nil
}

func (store *Local) Close() error {
	return store.root.Close()
}

func (store *Local) PresignUpload(ctx context.Context, key string, want Object) (SignedRequest, error) {
	if err := validateUpload(key, want); err != nil {
		return SignedRequest{}, err
	}
	request, err := store.sign(ctx, http.MethodPut, key, UploadTTL, &want)
	if err != nil {
		return SignedRequest{}, err
	}
	request.Headers = uploadHeaders(want)
	return request, nil
}

func (store *Local) PresignDownload(ctx context.Context, key string) (SignedRequest, error) {
	if err := validateKey(key); err != nil {
		return SignedRequest{}, err
	}
	return store.sign(ctx, http.MethodGet, key, DownloadTTL, nil)
}

func (store *Local) sign(ctx context.Context, method, key string, ttl time.Duration, upload *Object) (SignedRequest, error) {
	if err := ctx.Err(); err != nil {
		return SignedRequest{}, err
	}
	expiresAt := store.now().UTC().Truncate(time.Second).Add(ttl)
	claimsJSON, err := json.Marshal(linkClaims{ExpiresAt: expiresAt.Unix(), Upload: upload})
	if err != nil {
		return SignedRequest{}, err
	}
	claims := base64.RawURLEncoding.EncodeToString(claimsJSON)
	endpoint := store.baseURL
	endpoint.Path += key
	endpoint.RawQuery = url.Values{
		"claims":    {claims},
		"signature": {hex.EncodeToString(store.mac(method, endpoint.Path, claims))},
	}.Encode()
	return SignedRequest{URL: endpoint.String(), ExpiresAt: expiresAt}, nil
}

func (store *Local) mac(method, requestPath, claims string) []byte {
	mac := hmac.New(sha256.New, store.signingKey)
	_, _ = io.WriteString(mac, store.baseURL.Scheme+"://"+store.baseURL.Host+"\n"+method+"\n"+requestPath+"\n"+claims)
	return mac.Sum(nil)
}

func (store *Local) authorize(request *http.Request, key string) (linkClaims, bool) {
	if request.URL.RawPath != "" || validateKey(key) != nil {
		return linkClaims{}, false
	}
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil || len(query) != 2 || len(query["claims"]) != 1 || len(query["signature"]) != 1 {
		return linkClaims{}, false
	}
	encoded := query.Get("claims")
	signature, err := hex.DecodeString(query.Get("signature"))
	if err != nil || len(encoded) > 2*maxObjectHeaderBytes ||
		!hmac.Equal(signature, store.mac(request.Method, request.URL.Path, encoded)) {
		return linkClaims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return linkClaims{}, false
	}
	var claims linkClaims
	if json.Unmarshal(raw, &claims) != nil || !store.now().Before(time.Unix(claims.ExpiresAt, 0)) {
		return linkClaims{}, false
	}
	return claims, true
}

func (store *Local) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", privateNoStore)
	response.Header().Set("X-Content-Type-Options", "nosniff")
	key, matched := strings.CutPrefix(request.URL.Path, store.baseURL.Path)
	if !matched {
		http.NotFound(response, request)
		return
	}
	claims, valid := store.authorize(request, key)
	if !valid {
		http.Error(response, "invalid or expired signed URL", http.StatusForbidden)
		return
	}
	switch request.Method {
	case http.MethodGet:
		store.serveDownload(response, request, key)
	case http.MethodPut:
		if claims.Upload == nil {
			http.Error(response, "invalid signed upload", http.StatusForbidden)
			return
		}
		store.serveUpload(response, request, key, *claims.Upload, time.Unix(claims.ExpiresAt, 0))
	default:
		http.Error(response, "unsupported method", http.StatusMethodNotAllowed)
	}
}

func (store *Local) serveUpload(response http.ResponseWriter, request *http.Request, key string, want Object, expiresAt time.Time) {
	if request.ContentLength != want.SizeBytes {
		http.Error(response, "incorrect signed upload length", http.StatusBadRequest)
		return
	}
	headers := uploadHeaders(want)
	delete(headers, "Content-Length") // net/http exposes the parsed length separately.
	for name, expected := range headers {
		values := request.Header.Values(name)
		if len(values) != 1 || values[0] != expected {
			http.Error(response, "incorrect signed upload headers", http.StatusBadRequest)
			return
		}
	}
	// Once the signed window closes, a stalled PUT must release its file and
	// must never publish afterward. Use the injected clock for policy and the
	// real clock for the network deadline.
	remaining := expiresAt.Sub(store.now())
	if remaining <= 0 {
		http.Error(response, "signed upload expired", http.StatusForbidden)
		return
	}
	controller := http.NewResponseController(response)
	if err := controller.SetReadDeadline(time.Now().Add(remaining)); err == nil {
		defer func() { _ = controller.SetReadDeadline(time.Time{}) }()
	}
	err := store.put(request.Context(), key, want, request.Body, expiresAt)
	switch {
	case err == nil:
		response.WriteHeader(http.StatusOK)
	case errors.Is(err, errObjectExists):
		http.Error(response, "object already exists", http.StatusPreconditionFailed)
	case errors.Is(err, errLinkExpired):
		http.Error(response, "signed upload expired", http.StatusForbidden)
	case errors.Is(err, ErrIntegrityMismatch):
		http.Error(response, "upload integrity check failed", http.StatusBadRequest)
	default:
		http.Error(response, "could not store upload", http.StatusInternalServerError)
	}
}

func (store *Local) serveDownload(response http.ResponseWriter, request *http.Request, key string) {
	file, object, offset, err := store.open(key)
	if errors.Is(err, ErrNotFound) {
		http.NotFound(response, request)
		return
	}
	if err != nil {
		http.Error(response, "could not read object", http.StatusInternalServerError)
		return
	}
	defer file.Close()
	response.Header().Set("Content-Type", object.ContentType)
	response.Header().Set("Content-Disposition", attachmentDisposition)
	http.ServeContent(response, request, "", time.Time{}, io.NewSectionReader(file, offset, object.SizeBytes))
}

func localObjectName(key string) string {
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}

func localStageName(key string, expiresAt time.Time) string {
	state := "import"
	if !expiresAt.IsZero() {
		state = strconv.FormatInt(expiresAt.Unix(), 10)
	}
	return path.Join(localStagingDirectory, localObjectName(key)+"-"+state+"-"+rand.Text())
}

func (store *Local) put(ctx context.Context, key string, want Object, body io.Reader, expiresAt time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	metadata, err := json.Marshal(want)
	if err != nil {
		return err
	}
	tempName := localStageName(key, expiresAt)
	file, err := store.root.OpenFile(tempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("filestore: create staging file: %w", err)
	}
	defer store.root.Remove(tempName)
	fileClosed := false
	defer func() {
		if !fileClosed {
			_ = file.Close()
		}
	}()
	if err := binary.Write(file, binary.BigEndian, uint32(len(metadata))); err != nil {
		return err
	}
	if _, err := file.Write(metadata); err != nil {
		return err
	}
	digest := sha256.New()
	// Read one extra byte so Import detects inputs longer than the declared
	// object length. HTTP requests separately enforce Content-Length.
	reader := &io.LimitedReader{R: contextReader{ctx: ctx, reader: body}, N: want.SizeBytes}
	written, err := io.Copy(io.MultiWriter(file, digest), reader)
	if err != nil {
		// A cancelled or prematurely closed request cannot publish data.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("filestore: write staging payload: %w", err)
	}
	var extra [1]byte
	extraBytes, extraErr := io.ReadFull(contextReader{ctx: ctx, reader: body}, extra[:])
	if written != want.SizeBytes || extraBytes != 0 || extraErr != io.EOF || hex.EncodeToString(digest.Sum(nil)) != want.SHA256 {
		return ErrIntegrityMismatch
	}
	if err := file.Sync(); err != nil {
		return err
	}
	closeErr := file.Close()
	fileClosed = true
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !expiresAt.IsZero() && !store.now().Before(expiresAt) {
		return errLinkExpired
	}
	// Hard-link publication is atomic and fails when another upload has
	// already created the key. The reader sees either the entire file or none.
	if err := store.root.Link(tempName, localObjectName(key)); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errObjectExists
		}
		return fmt.Errorf("filestore: publish local object: %w", err)
	}
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader contextReader) Read(buffer []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(buffer)
}

func (store *Local) open(key string) (*os.File, Object, int64, error) {
	if err := validateKey(key); err != nil {
		return nil, Object{}, 0, err
	}
	file, err := store.root.Open(localObjectName(key))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, Object{}, 0, ErrNotFound
		}
		return nil, Object{}, 0, fmt.Errorf("filestore: open local object: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, Object{}, 0, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, Object{}, 0, ErrIntegrityMismatch
	}
	object, offset, err := readLocalMetadata(file)
	if err != nil || info.Size()-offset != object.SizeBytes {
		_ = file.Close()
		return nil, Object{}, 0, ErrIntegrityMismatch
	}
	return file, object, offset, nil
}

func readLocalMetadata(file io.Reader) (Object, int64, error) {
	var headerSize uint32
	if err := binary.Read(file, binary.BigEndian, &headerSize); err != nil {
		return Object{}, 0, err
	}
	if headerSize == 0 || headerSize > maxObjectHeaderBytes {
		return Object{}, 0, ErrIntegrityMismatch
	}
	raw := make([]byte, headerSize)
	if _, err := io.ReadFull(file, raw); err != nil {
		return Object{}, 0, err
	}
	var object Object
	if err := json.Unmarshal(raw, &object); err != nil {
		return Object{}, 0, err
	}
	if err := validateObject(object); err != nil {
		return Object{}, 0, err
	}
	return object, 4 + int64(headerSize), nil
}

func (store *Local) Stat(ctx context.Context, key string) (Object, error) {
	if err := ctx.Err(); err != nil {
		return Object{}, err
	}
	file, object, _, err := store.open(key)
	if err != nil {
		return Object{}, err
	}
	return object, file.Close()
}

func (store *Local) RetainUpload(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return validateKey(key)
}

func (store *Local) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	// Remove expired incomplete PUTs before removing the committed file, so a
	// PUT concurrent with cleanup cannot publish after its file is deleted.
	if err := store.removeExpiredStages(key); err != nil {
		return err
	}
	if err := store.root.Remove(localObjectName(key)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("filestore: delete local object: %w", err)
	}
	return nil
}

func (store *Local) removeExpiredStages(key string) error {
	stages, err := store.root.Open(localStagingDirectory)
	if err != nil {
		return fmt.Errorf("filestore: open local staging directory: %w", err)
	}
	defer stages.Close()
	names, err := stages.Readdirnames(-1)
	if err != nil {
		return fmt.Errorf("filestore: read local staging directory: %w", err)
	}
	prefix := localObjectName(key) + "-"
	now := store.now().Unix()
	for _, name := range names {
		stage, sameKey := strings.CutPrefix(name, prefix)
		if !sameKey {
			continue
		}
		// A migration Import never holds an HTTP expiry. Leave its staging
		// files alone, even if it shares a key with an upload.
		deadline, _, _ := strings.Cut(stage, "-")
		expiresAt, err := strconv.ParseInt(deadline, 10, 64)
		if err != nil || expiresAt > now {
			continue
		}
		if err := store.root.Remove(path.Join(localStagingDirectory, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("filestore: reclaim expired local upload: %w", err)
		}
	}
	return nil
}

func (store *Local) Import(ctx context.Context, key string, want Object, body io.Reader) error {
	if err := validateUpload(key, want); err != nil {
		return err
	}
	err := store.put(ctx, key, want, body, time.Time{})
	if errors.Is(err, errObjectExists) {
		return checkExisting(ctx, store, key, want)
	}
	return err
}
