// Package conf loads, validates, and redacts structured per-process-role
// configuration from environment variables.
package conf

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Role identifies an independently tunable backend process role.
type Role string

const (
	RoleServe         Role = "serve"
	RoleWorkflowJobs  Role = "run-workflow-jobs"
	RoleFileJobs      Role = "run-file-jobs"
	RoleMediaJobs     Role = "run-media-jobs"
	RoleAutomation    Role = "run-automation"
	RoleDeliverEvents Role = "deliver-events"
	RoleRelayEvents   Role = "relay-events"
	RoleRelayMessages Role = "relay-messages"
	RoleProjectEvents Role = "project-events"
	RoleMigrate       Role = "migrate"
	RoleOperator      Role = "operator"
)

// RoleForCommand maps a cmd/server CLI subcommand to its runtime configuration role.
func RoleForCommand(command string) (Role, bool) {
	switch command {
	case "", "serve":
		return RoleServe, true
	case "run-workflow-jobs":
		return RoleWorkflowJobs, true
	case "run-media-jobs":
		return RoleMediaJobs, true
	case "run-file-jobs", "file-lifecycle":
		return RoleFileJobs, true
	case "run-automation":
		return RoleAutomation, true
	case "deliver-events":
		return RoleDeliverEvents, true
	case "relay-events":
		return RoleRelayEvents, true
	case "relay-messages":
		return RoleRelayMessages, true
	case "project-events":
		return RoleProjectEvents, true
	case "migrate":
		return RoleMigrate, true
	case "seed-demo", "search-reindex", "rebuild-event-projection", "inspect-event-pipeline",
		"create-tenant", "issue-password-setup", "create-platform-admin", "set-account-contact",
		"disable-sso-required", "import-holidays",
		"bench-seed", "bench-run", "bench-write", "bench-fast":
		return RoleOperator, true
	default:
		return "", false
	}
}

// Issue records one static, secret-free configuration validation error.
type Issue struct {
	EnvVar  string
	Message string
}

// ValidationError collects one or more static configuration failures for a role.
// Its Error string never echoes raw secret values.
type ValidationError struct {
	Role   Role
	Issues []Issue
}

func (e *ValidationError) Error() string {
	if e == nil || len(e.Issues) == 0 {
		return "invalid configuration"
	}
	if len(e.Issues) == 1 {
		return e.Issues[0].Message
	}
	messages := make([]string, 0, len(e.Issues))
	for _, issue := range e.Issues {
		messages = append(messages, issue.Message)
	}
	return strings.Join(messages, "; ")
}

// DatabaseConfig holds PostgreSQL connection and pool settings for a process role.
type DatabaseConfig struct {
	URL             SecretString
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
	ConnectTimeout  time.Duration
}

// RedactedURL returns a credential-stripped database target safe for logs.
func (d DatabaseConfig) RedactedURL() string {
	return RedactDSN(d.URL.Value())
}

// HTTPConfig holds HTTP listener settings for the serve role.
type HTTPConfig struct {
	Addr                  string
	Timeout               time.Duration
	PlainHTTP             bool
	TrustedAuthProxyCIDRs []netip.Prefix
	TenantAddresses       TenantAddresses
}

// ServeConfig holds serve-specific execution toggles.
type ServeConfig struct {
	InlineWorkflowJobs bool
}

// SingleSignOnConfig protects the credentials of sign-in services and lists the
// private networks where these services may run.
type SingleSignOnConfig struct {
	Key          SecretBytes
	PrivateCIDRs []netip.Prefix
}

// MailConfig holds SMTP delivery settings for account verification messages.
type MailConfig struct {
	SMTPAddr     string
	SMTPUser     string
	SMTPPassword SecretString
	From         string
}

// Configured reports whether outbound SMTP delivery is enabled.
func (m MailConfig) Configured() bool {
	return m.SMTPAddr != ""
}

// WebhookConfig holds webhook signing and notification channel link configuration.
type WebhookConfig struct {
	SigningKey                      SecretBytes
	NotificationWorkItemURLTemplate string
}

// WorkerConfig holds worker execution limits and the ordered metric slot mapping.
type WorkerConfig struct {
	AttemptTimeout  time.Duration
	PollInterval    time.Duration
	ShutdownTimeout time.Duration
	MetricTenants   SecretString
	DisabledQueues  []string
	Queues          []string
}

// MigrateConfig holds migration timeout settings for the migrate role.
type MigrateConfig struct {
	Timeout time.Duration
}

// TelemetryConfig holds optional OpenTelemetry tracing, metrics, and slow-operation settings.
type TelemetryConfig struct {
	Enabled             bool
	ServiceName         string
	BacklogDatabase     string
	OTLPEndpoint        string
	OTLPTracesEndpoint  string
	OTLPMetricsEndpoint string
	Headers             SecretString
	Insecure            bool
	MetricInterval      time.Duration
	SampleRatio         float64
	SlowQueryThreshold  time.Duration
}

// EffectiveTracesEndpoint returns the configured traces endpoint or falls back to the base OTLP endpoint.
func (t TelemetryConfig) EffectiveTracesEndpoint() string {
	if t.OTLPTracesEndpoint != "" {
		return t.OTLPTracesEndpoint
	}
	return t.OTLPEndpoint
}

// EffectiveMetricsEndpoint returns the configured metrics endpoint or falls back to the base OTLP endpoint.
func (t TelemetryConfig) EffectiveMetricsEndpoint() string {
	if t.OTLPMetricsEndpoint != "" {
		return t.OTLPMetricsEndpoint
	}
	return t.OTLPEndpoint
}

// RedactedTracesEndpoint returns a credential-free diagnostic endpoint for traces.
func (t TelemetryConfig) RedactedTracesEndpoint() string {
	return RedactEndpoint(t.EffectiveTracesEndpoint())
}

// RedactedMetricsEndpoint returns a credential-free diagnostic endpoint for metrics.
func (t TelemetryConfig) RedactedMetricsEndpoint() string {
	return RedactEndpoint(t.EffectiveMetricsEndpoint())
}

// DefaultTelemetryConfig returns safe-by-default telemetry settings (disabled / noop).
func DefaultTelemetryConfig(role Role) TelemetryConfig {
	name := "ones"
	database := "shared"
	if !isLegacyRole(role) {
		name += "-" + string(role)
		if !role.Backend() {
			database = string(role)
		}
	}
	return TelemetryConfig{
		Enabled:            false,
		ServiceName:        name,
		BacklogDatabase:    database,
		Insecure:           false,
		MetricInterval:     30 * time.Second,
		SampleRatio:        1.0,
		SlowQueryThreshold: 200 * time.Millisecond,
	}
}

// Config is the validated, role-scoped configuration tree.
type Config struct {
	Role                                             Role
	Upstreams                                        map[Role]*url.URL
	Discovery                                        DiscoveryConfig
	Database                                         DatabaseConfig
	HTTP                                             HTTPConfig
	Serve                                            ServeConfig
	Webhook                                          WebhookConfig
	SingleSignOn                                     SingleSignOnConfig
	Mail                                             MailConfig
	Worker                                           WorkerConfig
	Migrate                                          MigrateConfig
	FileStore                                        FileStoreConfig
	FileMaxBytes, FileProjectBytes, FileDerivedBytes int64
	MediaURL, MediaCA, MediaCert, MediaKey           string
	FileUploadTTL                                    time.Duration
	FileVerifyMinBytesPerSecond                      int64
	Telemetry                                        TelemetryConfig
}

// DefaultDatabaseConfig returns the tuned PostgreSQL pool defaults for role.
func DefaultDatabaseConfig(role Role) DatabaseConfig {
	base := DatabaseConfig{
		MaxOpenConns:    4,
		MaxIdleConns:    2,
		ConnMaxLifetime: 30 * time.Minute,
		ConnMaxIdleTime: 5 * time.Minute,
		ConnectTimeout:  30 * time.Second,
	}
	switch role {
	case RoleServe, RoleIdentity, RoleProject, RoleWorkItem, RolePlanning, RoleInsights:
		base.MaxOpenConns = 16
		base.MaxIdleConns = 8
	case RoleWorkflowJobs:
		base.MaxOpenConns = 12
		base.MaxIdleConns = 6
	case RoleAutomation, RoleDeliverEvents, RoleFileJobs, RoleMediaJobs:
		base.MaxOpenConns = 8
		base.MaxIdleConns = 4
	case RoleRelayEvents, RoleRelayMessages, RoleProjectEvents:
		base.MaxOpenConns = 6
		base.MaxIdleConns = 3
	case RoleMigrate:
		base.MaxOpenConns = 2
		base.MaxIdleConns = 1
	}
	return base
}

// Load parses and validates configuration for role using getenv (defaulting to os.Getenv).
func Load(role Role, getenv func(string) string) (Config, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if !role.Backend() && !isLegacyRole(role) {
		return Config{}, &ValidationError{
			Role:   role,
			Issues: []Issue{{EnvVar: "ROLE", Message: fmt.Sprintf("unsupported process role %q", role)}},
		}
	}

	cfg := Config{
		Role:      role,
		Database:  DefaultDatabaseConfig(role),
		Telemetry: DefaultTelemetryConfig(role),
	}
	var issues []Issue
	addIssue := func(envVar, message string) {
		issues = append(issues, Issue{EnvVar: envVar, Message: message})
	}

	// Validate role-specific settings first so misconfigured role flags fail
	// cleanly even before database credentials are inspected.
	switch role {
	case RoleIdentity, RoleProject, RoleWorkItem, RolePlanning, RoleInsights:
		loadHTTPConfig(&cfg, getenv, addIssue)
		loadUpstreams(&cfg, getenv, addIssue)
	case RoleServe:
		loadServeConfig(&cfg, getenv, addIssue)
		if cfg.Serve.InlineWorkflowJobs {
			loadWorkerConfig(&cfg.Worker, 20*time.Second, time.Second, getenv, addIssue)
		}
	case RoleWorkflowJobs:
		loadWorkerConfig(&cfg.Worker, 20*time.Second, time.Second, getenv, addIssue)
	case RoleMediaJobs:
		loadWorkerConfig(&cfg.Worker, 30*time.Minute, time.Second, getenv, addIssue)
		cfg.MediaURL = getenv("ONES_MEDIA_LAUNCHER_URL")
		cfg.MediaCA = getenv("ONES_MEDIA_CA")
		cfg.MediaCert = getenv("ONES_MEDIA_CERT")
		cfg.MediaKey = getenv("ONES_MEDIA_KEY")
		if cfg.MediaURL == "" || cfg.MediaCA == "" || cfg.MediaCert == "" || cfg.MediaKey == "" {
			addIssue("ONES_MEDIA_LAUNCHER_URL", "media launcher HTTPS origin, CA and client certificate pair are required")
		}
	case RoleFileJobs:
		loadWorkerConfig(&cfg.Worker, 11*time.Minute, time.Second, getenv, addIssue)
	case RoleMigrate:
		loadMigrateConfig(&cfg, getenv, addIssue)
	case RoleDeliverEvents:
		loadDeliverEventsConfig(&cfg, getenv, addIssue)
	case RoleAutomation:
		loadWorkerConfig(&cfg.Worker, 15*time.Second, time.Second, getenv, addIssue)
	}

	plainHTTP := cfg.HTTP.PlainHTTP
	if role != RoleServe && !role.Backend() {
		plainHTTP, _ = parseConfigBool(getenv("ONES_PLAIN_HTTP"))
	}
	var addressErr error
	cfg.HTTP.TenantAddresses, addressErr = NewTenantAddresses(getenv("ONES_TENANT_ADDRESS_MODE"), getenv("ONES_PRIMARY_DOMAIN"), plainHTTP)
	if addressErr != nil {
		addIssue("ONES_PRIMARY_DOMAIN", addressErr.Error())
	}
	switch role {
	case RoleWorkflowJobs:
		loadFileStoreConfig(&cfg.FileStore, getenv, addIssue)
	case RoleServe, RoleWorkItem, RoleProject, RolePlanning, RoleFileJobs, RoleMediaJobs:
		loadFileStoreConfig(&cfg.FileStore, getenv, addIssue)
		cfg.FileUploadTTL = 24 * time.Hour
		if raw := strings.TrimSpace(getenv("ONES_FILES_UPLOAD_TTL")); raw != "" {
			ttl, err := time.ParseDuration(raw)
			if err != nil || ttl <= 0 || ttl > 7*24*time.Hour {
				addIssue("ONES_FILES_UPLOAD_TTL", "ONES_FILES_UPLOAD_TTL must be a positive Go duration at most 168h")
			} else {
				// PostgreSQL timestamps have microsecond precision.
				cfg.FileUploadTTL = (ttl + time.Microsecond - 1).Truncate(time.Microsecond)
			}
		}
		for _, limit := range []struct {
			key      string
			dest     *int64
			fallback int64
		}{
			{"ONES_FILES_MAX_BYTES", &cfg.FileMaxBytes, 20 << 30},
			{"ONES_FILES_PROJECT_BYTES", &cfg.FileProjectBytes, 100 << 30},
			{"ONES_FILES_DERIVED_BYTES", &cfg.FileDerivedBytes, 50 << 30},
			{"ONES_FILES_VERIFY_MIN_BYTES_PER_SECOND", &cfg.FileVerifyMinBytesPerSecond, 10 << 20},
		} {
			*limit.dest = limit.fallback
			if raw := strings.TrimSpace(getenv(limit.key)); raw != "" {
				n, err := strconv.ParseInt(raw, 10, 64)
				if err != nil || n <= 0 {
					addIssue(limit.key, limit.key+" must be a positive number of bytes")
				} else {
					*limit.dest = n
				}
			}
		}
	}
	switch role {
	case RoleServe, RoleWorkflowJobs, RoleFileJobs, RoleMediaJobs, RoleAutomation, RoleDeliverEvents:
		disabled, err := ParseWorkerQueues(getenv("ONES_WORKER_DISABLED_QUEUES"))
		if err != nil {
			addIssue("ONES_WORKER_DISABLED_QUEUES", "ONES_WORKER_DISABLED_QUEUES "+err.Error())
		}
		cfg.Worker.DisabledQueues = disabled
	}
	switch role {
	case RoleServe, RoleWorkflowJobs, RoleFileJobs, RoleAutomation, RoleDeliverEvents:
		loadMetricTenants(&cfg.Worker, getenv, addIssue)
	}
	loadDatabaseConfig(&cfg.Database, getenv, addIssue)
	loadTelemetryConfig(&cfg.Telemetry, getenv, addIssue)

	if len(issues) > 0 {
		return Config{}, &ValidationError{Role: role, Issues: issues}
	}
	return cfg, nil
}

// LogAttrs returns safe, secret-redacted structured attributes for startup logs.
func (c Config) LogAttrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.String("role", string(c.Role)),
		slog.String("filestore_driver", c.FileStore.Driver),
		slog.String("db_target", c.Database.RedactedURL()),
		slog.Int("db_max_open_conns", c.Database.MaxOpenConns),
		slog.Int("db_max_idle_conns", c.Database.MaxIdleConns),
		slog.Duration("db_conn_max_lifetime", c.Database.ConnMaxLifetime),
		slog.Duration("db_conn_max_idle_time", c.Database.ConnMaxIdleTime),
		slog.Duration("db_connect_timeout", c.Database.ConnectTimeout),
		slog.Bool("otel_enabled", c.Telemetry.Enabled),
		slog.String("otel_service_name", c.Telemetry.ServiceName),
		slog.Bool("otel_traces_configured", c.Telemetry.EffectiveTracesEndpoint() != ""),
		slog.Bool("otel_metrics_configured", c.Telemetry.EffectiveMetricsEndpoint() != ""),
		slog.Bool("otel_headers_configured", !c.Telemetry.Headers.IsEmpty()),
		slog.Duration("otel_metric_interval", c.Telemetry.MetricInterval),
		slog.Float64("otel_sample_ratio", c.Telemetry.SampleRatio),
		slog.Duration("db_slow_query_threshold", c.Telemetry.SlowQueryThreshold),
	}
	switch c.Role {
	case RoleServe, RoleIdentity, RoleProject, RoleWorkItem, RolePlanning, RoleInsights:
		attrs = append(attrs,
			slog.String("http_addr", c.HTTP.Addr),
			slog.Duration("http_timeout", c.HTTP.Timeout),
			slog.Bool("plain_http", c.HTTP.PlainHTTP),
			slog.Bool("inline_workflow_jobs", c.Serve.InlineWorkflowJobs),
			slog.Bool("webhook_signing_key_configured", !c.Webhook.SigningKey.IsEmpty()),
		)
		if c.Role == RoleServe || c.Role == RoleIdentity {
			attrs = append(attrs, slog.Bool("identity_key_configured", !c.SingleSignOn.Key.IsEmpty()))
		}
	case RoleDeliverEvents:
		attrs = append(attrs,
			slog.Bool("webhook_signing_key_configured", !c.Webhook.SigningKey.IsEmpty()),
			slog.Bool("identity_key_configured", !c.SingleSignOn.Key.IsEmpty()),
			slog.Bool("smtp_configured", c.Mail.Configured()),
			slog.Duration("worker_attempt_timeout", c.Worker.AttemptTimeout),
			slog.Duration("worker_poll_interval", c.Worker.PollInterval),
		)
	case RoleAutomation:
		attrs = append(attrs,
			slog.Duration("worker_attempt_timeout", c.Worker.AttemptTimeout),
			slog.Duration("worker_poll_interval", c.Worker.PollInterval),
		)
	case RoleMigrate:
		attrs = append(attrs, slog.Duration("migration_timeout", c.Migrate.Timeout))
	}
	return attrs
}

// ParseWorkflowJobsInline parses ONES_WORKFLOW_JOBS ("" / "inline" / "external").
func ParseWorkflowJobsInline(value string) (bool, error) {
	switch value {
	case "", "inline":
		return true, nil
	case "external":
		return false, nil
	default:
		return false, &ValidationError{
			Role:   RoleServe,
			Issues: []Issue{{EnvVar: "ONES_WORKFLOW_JOBS", Message: "ONES_WORKFLOW_JOBS must be inline or external"}},
		}
	}
}

// ParseMigrationTimeout parses ONES_MIGRATION_TIMEOUT (default 30s).
func ParseMigrationTimeout(value string) (time.Duration, error) {
	if value == "" {
		return 30 * time.Second, nil
	}
	timeout, err := time.ParseDuration(value)
	if err != nil || timeout <= 0 {
		return 0, &ValidationError{
			Role:   RoleMigrate,
			Issues: []Issue{{EnvVar: "ONES_MIGRATION_TIMEOUT", Message: "ONES_MIGRATION_TIMEOUT must be a positive Go duration"}},
		}
	}
	return timeout, nil
}

// ParseWebhookSigningKey decodes a strict base64 32-byte key. Empty input returns nil, nil.
func ParseWebhookSigningKey(raw string) ([]byte, error) {
	if raw == "" {
		return nil, nil
	}
	key, err := base64.StdEncoding.Strict().DecodeString(raw)
	if err != nil || len(key) != 32 {
		return nil, &ValidationError{
			Issues: []Issue{{EnvVar: "ONES_WEBHOOK_SIGNING_KEY", Message: "ONES_WEBHOOK_SIGNING_KEY must be a base64 encoded 32-byte key"}},
		}
	}
	return key, nil
}

// ParsePlainHTTP validates ONES_PLAIN_HTTP against the parsed listener host.
func ParsePlainHTTP(value, host string) (bool, error) {
	switch value {
	case "":
		return false, nil
	case "1":
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return false, &ValidationError{
				Role:   RoleServe,
				Issues: []Issue{{EnvVar: "ONES_PLAIN_HTTP", Message: "ONES_PLAIN_HTTP=1 requires a loopback IP in ONES_HTTP_ADDR"}},
			}
		}
		return true, nil
	default:
		return false, &ValidationError{
			Role:   RoleServe,
			Issues: []Issue{{EnvVar: "ONES_PLAIN_HTTP", Message: "ONES_PLAIN_HTTP must be 1 or unset"}},
		}
	}
}

func loadServeConfig(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	inline, err := ParseWorkflowJobsInline(getenv("ONES_WORKFLOW_JOBS"))
	if err != nil {
		addIssue("ONES_WORKFLOW_JOBS", "ONES_WORKFLOW_JOBS must be inline or external")
	} else {
		cfg.Serve.InlineWorkflowJobs = inline
	}

	loadHTTPConfig(cfg, getenv, addIssue)
}

func loadHTTPConfig(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	addrKey, addr := cfg.Role.listener(getenv)
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	host, _, splitErr := net.SplitHostPort(addr)
	if splitErr != nil {
		addIssue(addrKey, "invalid "+addrKey)
	} else {
		cfg.HTTP.Addr = addr
		plainHTTP, err := ParsePlainHTTP(getenv("ONES_PLAIN_HTTP"), host)
		if err != nil {
			addIssue("ONES_PLAIN_HTTP", strings.ReplaceAll(err.Error(), "ONES_HTTP_ADDR", addrKey))
		} else {
			cfg.HTTP.PlainHTTP = plainHTTP
		}
	}

	cfg.HTTP.TrustedAuthProxyCIDRs = loadCIDRs("ONES_AUTH_TRUSTED_PROXY_CIDRS", getenv, addIssue)
	if cfg.Role == RoleServe || cfg.Role == RoleIdentity {
		loadSingleSignOnConfig(cfg, getenv, addIssue)
	}

	cfg.HTTP.Timeout = 10 * time.Second
	if rawTimeout := strings.TrimSpace(getenv("ONES_HTTP_TIMEOUT")); rawTimeout != "" {
		timeout, err := time.ParseDuration(rawTimeout)
		if err != nil || timeout <= 0 {
			addIssue("ONES_HTTP_TIMEOUT", "ONES_HTTP_TIMEOUT must be a positive Go duration")
		} else {
			cfg.HTTP.Timeout = timeout
		}
	}

	if cfg.Role != RoleServe && cfg.Role != RoleIdentity && cfg.Role != RoleProject {
		return
	}
	if key, err := ParseWebhookSigningKey(getenv("ONES_WEBHOOK_SIGNING_KEY")); err != nil {
		addIssue("ONES_WEBHOOK_SIGNING_KEY", "ONES_WEBHOOK_SIGNING_KEY must be a base64 encoded 32-byte key")
	} else if len(key) > 0 {
		cfg.Webhook.SigningKey = NewSecretBytes(key)
	}
	cfg.Webhook.NotificationWorkItemURLTemplate = getenv("ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE")

}

func loadSingleSignOnConfig(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	loadIdentityKey(cfg, getenv, addIssue)
	cfg.SingleSignOn.PrivateCIDRs = loadCIDRs("ONES_SSO_PRIVATE_CIDRS", getenv, addIssue)
}

func loadIdentityKey(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	key, err := base64.StdEncoding.Strict().DecodeString(getenv("ONES_IDENTITY_KEY"))
	if err != nil || len(key) != 0 && len(key) != 32 {
		addIssue("ONES_IDENTITY_KEY", "ONES_IDENTITY_KEY must be a base64 encoded 32-byte key")
	}
	cfg.SingleSignOn.Key = NewSecretBytes(key)
}

func loadMailConfig(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	addr := strings.TrimSpace(getenv("ONES_SMTP_ADDR"))
	user := strings.TrimSpace(getenv("ONES_SMTP_USER"))
	password := getenv("ONES_SMTP_PASSWORD")
	from := strings.TrimSpace(getenv("ONES_MAIL_FROM"))
	if addr == "" {
		if user != "" || password != "" || from != "" {
			addIssue("ONES_SMTP_ADDR", "ONES_SMTP_ADDR is required when mail settings are configured")
		}
		return
	}
	host, portText, err := net.SplitHostPort(addr)
	port, portErr := strconv.Atoi(portText)
	if hasControlRune(addr) || err != nil || host == "" || strings.ContainsAny(host, " \t") || portErr != nil || port < 1 || port > 65535 {
		addIssue("ONES_SMTP_ADDR", "ONES_SMTP_ADDR must be a valid host:port")
	}
	if hasControlRune(from) {
		addIssue("ONES_MAIL_FROM", "ONES_MAIL_FROM must be a valid sender email address")
	} else if parsed, err := mail.ParseAddress(from); err != nil || parsed.Address == "" || !strings.Contains(parsed.Address, "@") || hasControlRune(parsed.Address) {
		addIssue("ONES_MAIL_FROM", "ONES_MAIL_FROM must be a valid sender email address")
	}
	if hasControlRune(user) {
		addIssue("ONES_SMTP_USER", "ONES_SMTP_USER must not contain control characters")
	}
	if hasControlRune(password) {
		addIssue("ONES_SMTP_PASSWORD", "ONES_SMTP_PASSWORD must not contain control characters")
	}
	if user == "" && password != "" {
		addIssue("ONES_SMTP_USER", "ONES_SMTP_USER is required when ONES_SMTP_PASSWORD is set")
	} else if user != "" && password == "" {
		addIssue("ONES_SMTP_PASSWORD", "ONES_SMTP_PASSWORD is required when ONES_SMTP_USER is set")
	}
	cfg.Mail = MailConfig{
		SMTPAddr:     addr,
		SMTPUser:     user,
		SMTPPassword: NewSecretString(password),
		From:         from,
	}
}

func loadCIDRs(name string, getenv func(string) string, addIssue func(string, string)) []netip.Prefix {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return nil
	}
	var prefixes []netip.Prefix
	for raw := range strings.SplitSeq(value, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(raw))
		if err != nil || prefix.Addr().Is4In6() {
			addIssue(name, "expected comma-separated IPv4 or IPv6 CIDRs (use IPv4 CIDRs for mapped addresses)")
			return nil
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes
}

func loadMigrateConfig(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	timeout, err := ParseMigrationTimeout(getenv("ONES_MIGRATION_TIMEOUT"))
	if err != nil {
		addIssue("ONES_MIGRATION_TIMEOUT", "ONES_MIGRATION_TIMEOUT must be a positive Go duration")
		return
	}
	cfg.Migrate.Timeout = timeout
}

func loadDeliverEventsConfig(cfg *Config, getenv func(string) string, addIssue func(string, string)) {
	rawKey := getenv("ONES_WEBHOOK_SIGNING_KEY")
	if rawKey == "" {
		addIssue("ONES_WEBHOOK_SIGNING_KEY", "ONES_WEBHOOK_SIGNING_KEY is required to deliver events")
	} else if key, err := ParseWebhookSigningKey(rawKey); err != nil {
		addIssue("ONES_WEBHOOK_SIGNING_KEY", "ONES_WEBHOOK_SIGNING_KEY must be a base64 encoded 32-byte key")
	} else {
		cfg.Webhook.SigningKey = NewSecretBytes(key)
	}
	cfg.Webhook.NotificationWorkItemURLTemplate = getenv("ONES_NOTIFICATION_WORK_ITEM_URL_TEMPLATE")
	loadIdentityKey(cfg, getenv, addIssue)
	loadMailConfig(cfg, getenv, addIssue)
	if cfg.Mail.Configured() && cfg.SingleSignOn.Key.IsEmpty() {
		addIssue("ONES_IDENTITY_KEY", "ONES_IDENTITY_KEY is required when ONES_SMTP_ADDR is configured")
	}
	loadWorkerConfig(&cfg.Worker, 20*time.Second, time.Second, getenv, addIssue)
}

// ParseWorkerQueues parses a queue selection. The caller owns its queue catalog.
func ParseWorkerQueues(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	names := strings.Split(raw, ",")
	seen := make(map[string]bool, len(names))
	for i, name := range names {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] || strings.ContainsAny(name, "\x00\r\n") {
			return nil, fmt.Errorf("expects distinct, non-empty queue names")
		}
		names[i], seen[name] = name, true
	}
	return names, nil
}

func loadMetricTenants(worker *WorkerConfig, getenv func(string) string, addIssue func(string, string)) {
	if raw := strings.TrimSpace(getenv("ONES_WORKER_METRIC_TENANTS")); raw != "" {
		ids := strings.Split(raw, ",")
		seen := make(map[string]bool)
		for i, id := range ids {
			id = strings.TrimSpace(id)
			if len(ids) > 16 || id == "" || seen[id] || strings.ContainsAny(id, "\x00\r\n") {
				addIssue("ONES_WORKER_METRIC_TENANTS", "ONES_WORKER_METRIC_TENANTS expects at most 16 distinct, non-empty tenant IDs")
				break
			}
			ids[i], seen[id] = id, true
		}
		worker.MetricTenants = NewSecretString(strings.Join(ids, ","))
	}
}

func loadWorkerConfig(worker *WorkerConfig, defaultAttempt, defaultPoll time.Duration, getenv func(string) string, addIssue func(string, string)) {
	worker.AttemptTimeout = defaultAttempt
	worker.PollInterval = defaultPoll
	if raw := strings.TrimSpace(getenv("ONES_WORKER_ATTEMPT_TIMEOUT")); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout <= 0 {
			addIssue("ONES_WORKER_ATTEMPT_TIMEOUT", "ONES_WORKER_ATTEMPT_TIMEOUT must be a positive Go duration")
		} else {
			worker.AttemptTimeout = timeout
		}
	}
	if raw := strings.TrimSpace(getenv("ONES_WORKER_POLL_INTERVAL")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval <= 0 {
			addIssue("ONES_WORKER_POLL_INTERVAL", "ONES_WORKER_POLL_INTERVAL must be a positive Go duration")
		} else {
			worker.PollInterval = interval
		}
	}
	if raw := strings.TrimSpace(getenv("ONES_WORKER_SHUTDOWN_TIMEOUT")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval <= 0 {
			addIssue("ONES_WORKER_SHUTDOWN_TIMEOUT", "ONES_WORKER_SHUTDOWN_TIMEOUT must be a positive Go duration")
		} else {
			worker.ShutdownTimeout = interval
		}
	}
}

func loadDatabaseConfig(dbCfg *DatabaseConfig, getenv func(string) string, addIssue func(string, string)) {
	dsn := getenv("ONES_DATABASE_URL")
	if dsn == "" {
		addIssue("ONES_DATABASE_URL", "ONES_DATABASE_URL is required")
	} else {
		dbCfg.URL = NewSecretString(dsn)
	}

	maxOpenExplicit := false
	if raw := strings.TrimSpace(getenv("ONES_DB_MAX_OPEN_CONNS")); raw != "" {
		val, err := strconv.Atoi(raw)
		if err != nil || val <= 0 {
			addIssue("ONES_DB_MAX_OPEN_CONNS", "ONES_DB_MAX_OPEN_CONNS must be a positive integer")
		} else {
			dbCfg.MaxOpenConns = val
			maxOpenExplicit = true
		}
	}

	maxIdleExplicit := false
	if raw := strings.TrimSpace(getenv("ONES_DB_MAX_IDLE_CONNS")); raw != "" {
		val, err := strconv.Atoi(raw)
		if err != nil || val < 0 {
			addIssue("ONES_DB_MAX_IDLE_CONNS", "ONES_DB_MAX_IDLE_CONNS must be a non-negative integer")
		} else {
			dbCfg.MaxIdleConns = val
			maxIdleExplicit = true
		}
	}

	if maxOpenExplicit && !maxIdleExplicit && dbCfg.MaxIdleConns > dbCfg.MaxOpenConns {
		dbCfg.MaxIdleConns = dbCfg.MaxOpenConns
	}
	if dbCfg.MaxIdleConns > dbCfg.MaxOpenConns {
		addIssue("ONES_DB_MAX_IDLE_CONNS", "ONES_DB_MAX_IDLE_CONNS must not exceed ONES_DB_MAX_OPEN_CONNS")
	}

	if raw := strings.TrimSpace(getenv("ONES_DB_CONN_MAX_LIFETIME")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			addIssue("ONES_DB_CONN_MAX_LIFETIME", "ONES_DB_CONN_MAX_LIFETIME must be a non-negative Go duration")
		} else {
			dbCfg.ConnMaxLifetime = d
		}
	}
	if raw := strings.TrimSpace(getenv("ONES_DB_CONN_MAX_IDLE_TIME")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < 0 {
			addIssue("ONES_DB_CONN_MAX_IDLE_TIME", "ONES_DB_CONN_MAX_IDLE_TIME must be a non-negative Go duration")
		} else {
			dbCfg.ConnMaxIdleTime = d
		}
	}
	if raw := strings.TrimSpace(getenv("ONES_DB_CONNECT_TIMEOUT")); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			addIssue("ONES_DB_CONNECT_TIMEOUT", "ONES_DB_CONNECT_TIMEOUT must be a positive Go duration")
		} else {
			dbCfg.ConnectTimeout = d
		}
	}
}

var backlogDatabaseName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func loadTelemetryConfig(tel *TelemetryConfig, getenv func(string) string, addIssue func(string, string)) {
	if raw := strings.TrimSpace(getenv("ONES_OTEL_BACKLOG_DATABASE")); raw != "" {
		if !backlogDatabaseName.MatchString(raw) {
			addIssue("ONES_OTEL_BACKLOG_DATABASE", "ONES_OTEL_BACKLOG_DATABASE must be a short logical database name matching [a-z][a-z0-9_-]{0,31}")
		} else {
			tel.BacklogDatabase = raw
		}
	}
	if raw := strings.TrimSpace(getenv("ONES_OTEL_ENABLED")); raw != "" {
		enabled, ok := parseConfigBool(raw)
		if !ok {
			addIssue("ONES_OTEL_ENABLED", "ONES_OTEL_ENABLED must be true, false, 1, or 0")
		} else {
			tel.Enabled = enabled
		}
	}

	if raw := strings.TrimSpace(getenv("ONES_OTEL_SERVICE_NAME")); raw != "" {
		if len(raw) > 128 || hasControlRune(raw) {
			addIssue("ONES_OTEL_SERVICE_NAME", "ONES_OTEL_SERVICE_NAME must be a non-empty printable service name up to 128 bytes")
		} else {
			tel.ServiceName = raw
		}
	}

	for _, entry := range []struct {
		envVar string
		target *string
	}{
		{"ONES_OTEL_EXPORTER_OTLP_ENDPOINT", &tel.OTLPEndpoint},
		{"ONES_OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", &tel.OTLPTracesEndpoint},
		{"ONES_OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", &tel.OTLPMetricsEndpoint},
	} {
		raw := strings.TrimSpace(getenv(entry.envVar))
		if raw == "" {
			continue
		}
		if !validOTLPEndpoint(raw) {
			addIssue(entry.envVar, entry.envVar+" must be a valid http/https URL or host:port")
		} else {
			*entry.target = raw
		}
	}

	if raw := strings.TrimSpace(getenv("ONES_OTEL_EXPORTER_OTLP_HEADERS")); raw != "" {
		if !validOTLPHeaders(raw) {
			addIssue("ONES_OTEL_EXPORTER_OTLP_HEADERS", "ONES_OTEL_EXPORTER_OTLP_HEADERS must be comma-separated key=value header pairs")
		} else {
			tel.Headers = NewSecretString(raw)
		}
	}

	if raw := strings.TrimSpace(getenv("ONES_OTEL_INSECURE")); raw != "" {
		insecure, ok := parseConfigBool(raw)
		if !ok {
			addIssue("ONES_OTEL_INSECURE", "ONES_OTEL_INSECURE must be true, false, 1, or 0")
		} else {
			tel.Insecure = insecure
		}
	}

	if raw := strings.TrimSpace(getenv("ONES_OTEL_METRIC_INTERVAL")); raw != "" {
		interval, err := time.ParseDuration(raw)
		if err != nil || interval <= 0 {
			addIssue("ONES_OTEL_METRIC_INTERVAL", "ONES_OTEL_METRIC_INTERVAL must be a positive Go duration")
		} else {
			tel.MetricInterval = interval
		}
	}

	if raw := strings.TrimSpace(getenv("ONES_OTEL_SAMPLE_RATIO")); raw != "" {
		ratio, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(ratio) || math.IsInf(ratio, 0) || ratio < 0 || ratio > 1 {
			addIssue("ONES_OTEL_SAMPLE_RATIO", "ONES_OTEL_SAMPLE_RATIO must be a number between 0 and 1")
		} else {
			tel.SampleRatio = ratio
		}
	}

	if raw := strings.TrimSpace(getenv("ONES_DB_SLOW_QUERY_THRESHOLD")); raw != "" {
		threshold, err := time.ParseDuration(raw)
		if err != nil || threshold < 0 {
			addIssue("ONES_DB_SLOW_QUERY_THRESHOLD", "ONES_DB_SLOW_QUERY_THRESHOLD must be a non-negative Go duration")
		} else {
			tel.SlowQueryThreshold = threshold
		}
	}
}

func parseConfigBool(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true":
		return true, true
	case "0", "false":
		return false, true
	default:
		return false, false
	}
}

func hasControlRune(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func validOTLPEndpoint(raw string) bool {
	if hasControlRune(raw) {
		return false
	}
	if strings.Contains(raw, "://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" {
			return false
		}
		scheme := strings.ToLower(parsed.Scheme)
		return scheme == "http" || scheme == "https"
	}
	host, port, err := net.SplitHostPort(raw)
	return err == nil && host != "" && port != ""
}

func validOTLPHeaders(raw string) bool {
	if hasControlRune(raw) {
		return false
	}
	pairs := strings.Split(raw, ",")
	count := 0
	for _, pair := range pairs {
		trimmed := strings.TrimSpace(pair)
		if trimmed == "" {
			continue
		}
		key, val, ok := strings.Cut(trimmed, "=")
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if !ok || key == "" || val == "" || strings.ContainsAny(key, " \t") {
			return false
		}
		count++
	}
	return count > 0
}

// isLegacyRole identifies commands hosted by the original ones executable.
func isLegacyRole(role Role) bool {
	switch role {
	case RoleServe, RoleWorkflowJobs, RoleFileJobs, RoleMediaJobs, RoleAutomation, RoleDeliverEvents,
		RoleRelayEvents, RoleRelayMessages, RoleProjectEvents, RoleMigrate, RoleOperator:
		return true
	default:
		return false
	}
}
