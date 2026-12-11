package config

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

const LocalFileStorePath = "/internal/filestore/"

// FileStoreConfig selects the backend for directly uploaded work item attachments.
type FileStoreConfig struct {
	Driver            string
	LocalDirectory    string
	LocalBaseURL      string
	LocalSigningKey   SecretBytes
	S3Region          string
	S3Bucket          string
	S3Endpoint        string
	S3PublicEndpoint  string
	S3PathStyle       bool
	S3AccessKeyID     SecretString
	S3SecretAccessKey SecretString
	S3SessionToken    SecretString
}

func loadFileStoreConfig(cfg *FileStoreConfig, getenv func(string) string, addIssue func(string, string)) {
	cfg.Driver = strings.TrimSpace(getenv("ONES_FILESTORE_DRIVER"))
	switch cfg.Driver {
	case "":
		return
	case "local":
		cfg.LocalDirectory = strings.TrimSpace(getenv("ONES_FILESTORE_LOCAL_DIRECTORY"))
		cfg.LocalBaseURL = strings.TrimSpace(getenv("ONES_FILESTORE_LOCAL_BASE_URL"))
		if cfg.LocalDirectory == "" {
			addIssue("ONES_FILESTORE_LOCAL_DIRECTORY", "a filestore directory is required for the local driver")
		}
		if endpoint := fileStoreEndpoint(cfg.LocalBaseURL, false); endpoint == nil || endpoint.Path != LocalFileStorePath {
			addIssue("ONES_FILESTORE_LOCAL_BASE_URL", "use an absolute HTTPS URL ending in /internal/filestore/ or HTTP on loopback")
		}
		key, err := ParseWebhookSigningKey(getenv("ONES_FILESTORE_LOCAL_SIGNING_KEY"))
		if err != nil || len(key) == 0 {
			addIssue("ONES_FILESTORE_LOCAL_SIGNING_KEY", "a base64 encoded 32-byte key is required for the local driver")
		} else {
			cfg.LocalSigningKey = NewSecretBytes(key)
		}
	case "s3":
		loadS3FileStoreConfig(cfg, getenv, addIssue)
	default:
		addIssue("ONES_FILESTORE_DRIVER", "ONES_FILESTORE_DRIVER must be local, s3 or unset")
	}
}

func loadS3FileStoreConfig(cfg *FileStoreConfig, getenv func(string) string, addIssue func(string, string)) {
	cfg.S3Region = strings.TrimSpace(getenv("ONES_FILESTORE_S3_REGION"))
	cfg.S3Bucket = strings.TrimSpace(getenv("ONES_FILESTORE_S3_BUCKET"))
	cfg.S3Endpoint = strings.TrimSpace(getenv("ONES_FILESTORE_S3_ENDPOINT"))
	cfg.S3PublicEndpoint = strings.TrimSpace(getenv("ONES_FILESTORE_S3_PUBLIC_ENDPOINT"))
	cfg.S3AccessKeyID = NewSecretString(getenv("ONES_FILESTORE_S3_ACCESS_KEY_ID"))
	cfg.S3SecretAccessKey = NewSecretString(getenv("ONES_FILESTORE_S3_SECRET_ACCESS_KEY"))
	cfg.S3SessionToken = NewSecretString(getenv("ONES_FILESTORE_S3_SESSION_TOKEN"))
	if cfg.S3Region == "" {
		addIssue("ONES_FILESTORE_S3_REGION", "a signing region is required for the s3 driver")
	}
	if cfg.S3Bucket == "" {
		addIssue("ONES_FILESTORE_S3_BUCKET", "a bucket is required for the s3 driver")
	}
	if cfg.S3AccessKeyID.IsEmpty() != cfg.S3SecretAccessKey.IsEmpty() || (!cfg.S3SessionToken.IsEmpty() && cfg.S3AccessKeyID.IsEmpty()) {
		addIssue("ONES_FILESTORE_S3_ACCESS_KEY_ID", "provide a complete static credential pair or let the AWS SDK resolve credentials")
	}
	if raw := getenv("ONES_FILESTORE_S3_PATH_STYLE"); raw != "" {
		pathStyle, err := strconv.ParseBool(raw)
		if err != nil {
			addIssue("ONES_FILESTORE_S3_PATH_STYLE", "use a boolean value for S3 path-style addressing")
		} else {
			cfg.S3PathStyle = pathStyle
		}
	}
	if cfg.S3Endpoint != "" && fileStoreEndpoint(cfg.S3Endpoint, true) == nil {
		addIssue("ONES_FILESTORE_S3_ENDPOINT", "use an absolute HTTP or HTTPS S3 endpoint")
	}
	switch {
	case cfg.S3PublicEndpoint != "" && fileStoreEndpoint(cfg.S3PublicEndpoint, false) == nil:
		addIssue("ONES_FILESTORE_S3_PUBLIC_ENDPOINT", "use an absolute HTTPS S3 endpoint or HTTP on loopback for public signed URLs")
	case cfg.S3PublicEndpoint == "" && cfg.S3Endpoint != "" && fileStoreEndpoint(cfg.S3Endpoint, false) == nil:
		addIssue("ONES_FILESTORE_S3_PUBLIC_ENDPOINT", "provide an HTTPS endpoint for public signed URLs when the internal endpoint uses HTTP")
	}
}

func fileStoreEndpoint(raw string, allowPrivateHTTP bool) *url.URL {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" ||
		endpoint.RawQuery != "" || endpoint.ForceQuery {
		return nil
	}
	ip := net.ParseIP(endpoint.Hostname())
	isLoopback := (ip != nil && ip.IsLoopback()) || strings.EqualFold(endpoint.Hostname(), "localhost")
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (allowPrivateHTTP || isLoopback)) {
		return nil
	}
	return endpoint
}
