package files

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"time"
)

// WriteLifecycle prints the dedicated bucket's S3 lifecycle configuration.
// A shorter deployment TTL cannot shorten the lifetime of existing uploads.
func WriteLifecycle(ctx context.Context, db *sql.DB, ttl time.Duration, dst io.Writer) error {
	var longestMicros int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE(max(extract(epoch FROM expires_at-created_at)*1000000),0)::bigint
 FROM file_uploads WHERE state NOT IN ('committed','discarded','discarding')
 AND expires_at>statement_timestamp()`).Scan(&longestMicros)
	if err != nil {
		return err
	}
	// S3 measures these rules in whole days. Leave one full day of grace.
	const day = 24 * time.Hour
	ttl = max(ttl, time.Duration(longestMicros)*time.Microsecond)
	days := int((ttl+day-1)/day) + 1
	return json.NewEncoder(dst).Encode(map[string]any{"Rules": []map[string]any{
		{
			"ID": "aster-incomplete", "Status": "Enabled",
			"Filter":                         map[string]any{"Prefix": "files/"},
			"AbortIncompleteMultipartUpload": map[string]any{"DaysAfterInitiation": days},
		},
		{
			"ID": "aster-pending", "Status": "Enabled",
			"Filter": map[string]any{"And": map[string]any{
				"Prefix": "files/", "Tags": []map[string]string{{"Key": "aster-upload", "Value": "pending"}},
			}},
			"Expiration": map[string]any{"Days": days},
		},
	}})
}
