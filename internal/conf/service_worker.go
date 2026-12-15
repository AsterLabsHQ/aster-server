package conf

import "time"

// LoadServiceWorker validates a service worker without requiring HTTP,
// discovery or object storage configuration for unrelated API handlers.
func LoadServiceWorker(role Role, getenv func(string) string) (Config, error) {
	cfg := Config{Role: role, Database: DefaultDatabaseConfig(role), Telemetry: DefaultTelemetryConfig(role)}
	// A service worker runs in its own process even when it shares the API role.
	cfg.Database.MaxOpenConns, cfg.Database.MaxIdleConns = 8, 4
	var issues []Issue
	add := func(key, message string) { issues = append(issues, Issue{EnvVar: key, Message: message}) }
	loadWorkerConfig(&cfg.Worker, 20*time.Second, time.Second, getenv, add)
	loadMetricTenants(&cfg.Worker, getenv, add)
	loadDatabaseConfig(&cfg.Database, getenv, add)
	loadTelemetryConfig(&cfg.Telemetry, getenv, add)
	if len(issues) > 0 {
		return Config{}, &ValidationError{Role: role, Issues: issues}
	}
	return cfg, nil
}
