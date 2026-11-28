package store_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"ones.local/backend/internal/store"
)

func TestNativeUserIdentityMigrationOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openHistoricalModelTestDB(t, ctx, "176_")
	repo := store.New(db)
	const legacyID = "旧账号 / Ω"
	const existingID = "c5fad2f8-ad18-44c1-a215-5c9327d8c4e0"
	const mappedDemoID = "019b76da-a801-7a87-858d-5ed207400001"
	const issuer = "https://migration-identity.example.test/ones"
	namespace := uuid.MustParse("35ede1bd-afbf-46ca-a213-c84300d74907")
	mappedLegacyID := uuid.NewMD5(namespace, []byte(legacyID)).String()

	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id, name) VALUES ('account-a','Tenant A'),('account-b','Tenant B')`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO users (id,name,created_at,updated_at,avatar_url,locale,time_zone)
		VALUES ($1,'Legacy account',NULL,NULL,'https://identity.example.test/avatar','zh-CN','Asia/Singapore'),
			($2,'Existing UUID account','2025-01-01T01:00:00Z','2025-01-02T01:00:00Z',NULL,'en-US','UTC'),
			('demo-producer','Historical demo account',NULL,NULL,NULL,NULL,NULL)`, legacyID, strings.ToUpper(existingID))
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id)
		VALUES ('account-a','shared-member',$1),('account-b','shared-member',$1),('account-a','existing-member',$2),
			('account-b','historical-demo','demo-producer')`, legacyID, strings.ToUpper(existingID))
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO member_oidc_identities (issuer,subject,user_id,created_at)
		VALUES ($1,'legacy-subject',$2,'2025-02-01T01:00:00Z'),($1,'existing-subject',$3,'2025-02-02T01:00:00Z')`,
		issuer, legacyID, strings.ToUpper(existingID))
	must(t, err)

	type binding struct{ tenant, member, subject, userID string }
	bindings := []binding{
		{"account-a", "shared-member", "legacy-subject", mappedLegacyID},
		{"account-b", "shared-member", "legacy-subject", mappedLegacyID},
		{"account-a", "existing-member", "existing-subject", existingID},
	}
	credentials := make([]store.MemberSessionCredential, len(bindings))
	for i, binding := range bindings {
		var entropy [32]byte
		entropy[0] = byte(i + 1)
		credential := store.MemberSessionCredential{
			MemberSession: store.MemberSession{TenantID: binding.tenant, MemberID: binding.member},
			Token:         store.MemberSessionTokenPrefix + base64.RawURLEncoding.EncodeToString(entropy[:]),
		}
		digest := sha256.Sum256([]byte(credential.Token))
		must(t, db.QueryRowContext(ctx, `WITH created AS (
			INSERT INTO member_sessions (digest, tenant_id, member_id, issuer, subject, expires_at)
			VALUES ($1, $2, $3, $4, $5, clock_timestamp() + interval '8 hours') RETURNING created_at, expires_at
		), account AS (
			UPDATE users u SET last_login_at = GREATEST(u.last_login_at, created.created_at)
			FROM tenant_members m, created WHERE (m.tenant_id, m.id, m.user_id) = ($2, $3, u.id) RETURNING u.name
		)
		SELECT account.name, created.expires_at FROM account CROSS JOIN created`,
			digest[:], binding.tenant, binding.member, issuer, binding.subject).Scan(&credential.Name, &credential.ExpiresAt))
		credential.ExpiresAt = credential.ExpiresAt.UTC()
		credentials[i] = credential
	}

	metadata := func() string {
		t.Helper()
		var value string
		must(t, db.QueryRowContext(ctx, `SELECT jsonb_build_object(
			'users', (SELECT jsonb_agg(to_jsonb(u)-'id' ORDER BY name) FROM users u),
			'members', (SELECT jsonb_agg(to_jsonb(m)-'user_id' ORDER BY tenant_id,id) FROM tenant_members m),
			'bindings', (SELECT jsonb_agg(to_jsonb(i)-'user_id' ORDER BY issuer,subject) FROM member_oidc_identities i),
			'sessions', (SELECT jsonb_agg(to_jsonb(s) ORDER BY tenant_id,member_id) FROM member_sessions s)
		)::text`).Scan(&value))
		return value
	}
	before := metadata()
	applyHistoricalModelMigrations(t, ctx, db, "176_", "177_")
	if got := metadata(); got != before {
		t.Fatal("migration changed account profiles, binding timestamps, memberships or issued sessions")
	}
	for range 2 {
		must(t, store.Migrate(ctx, db))
	}
	requireUserIdentityColumnTypes(t, ctx, db, "uuid")
	var demoID string
	must(t, db.QueryRowContext(ctx, `SELECT user_id::text FROM tenant_members
		WHERE (tenant_id,id)=('account-b','historical-demo')`).Scan(&demoID))
	if demoID != mappedDemoID {
		t.Fatalf("historical demo account ID = %q, want %q", demoID, mappedDemoID)
	}
	for i, binding := range bindings {
		t.Run(binding.tenant+"/"+binding.member, func(t *testing.T) {
			var userID string
			must(t, db.QueryRowContext(ctx, `SELECT u.id::text FROM users u
				JOIN tenant_members m ON m.user_id=u.id
				JOIN member_oidc_identities i ON i.user_id=u.id
				WHERE (m.tenant_id,m.id,i.issuer,i.subject)=($1,$2,$3,$4)`,
				binding.tenant, binding.member, issuer, binding.subject).Scan(&userID))
			if userID != binding.userID {
				t.Fatalf("mapped account ID = %q, want %q", userID, binding.userID)
			}
			session, err := repo.ResolveMemberSession(ctx, credentials[i].Token)
			must(t, err)
			if session.TenantID != binding.tenant || session.MemberID != binding.member || session != credentials[i].MemberSession {
				t.Fatal("the existing session no longer resolves to the original membership")
			}
			must(t, repo.BindMemberOIDC(ctx, binding.tenant, binding.member, issuer, binding.subject))
		})
	}
	_, err = repo.CreateMemberSession(ctx, "account-b", issuer, "existing-subject", store.MemberSessionProvider{})
	requireDomainError(t, err, http.StatusForbidden, "member_identity_not_bound")

	for _, tc := range []struct{ name, query, code string }{
		{"malformed account key", `INSERT INTO users (id,display_name) VALUES ('not-a-uuid','Invalid')`, "22P02"},
		{"malformed membership key", `INSERT INTO tenant_members (tenant_id,id,user_id)
			VALUES ('account-a','invalid-member','not-a-uuid')`, "22P02"},
		{"malformed binding key", `INSERT INTO member_oidc_identities (issuer,subject,user_id)
			VALUES ('https://migration-identity.example.test/ones','invalid','not-a-uuid')`, "22P02"},
		{"orphaned membership", `INSERT INTO tenant_members (tenant_id,id,user_id)
			VALUES ('account-a','orphan','2d3e57c0-8df3-4426-85bb-0764056f1498')`, "23503"},
		{"orphaned binding", `INSERT INTO member_oidc_identities (issuer,subject,user_id)
			VALUES ('https://migration-identity.example.test/ones','orphan','2d3e57c0-8df3-4426-85bb-0764056f1498')`, "23503"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.ExecContext(ctx, tc.query)
			var pgError *pgconn.PgError
			if !errors.As(err, &pgError) || pgError.Code != tc.code {
				t.Fatalf("expected SQLSTATE %s, got %v", tc.code, err)
			}
		})
	}
}

func TestNativeUserIdentityMigrationCollisionOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	db := openHistoricalModelTestDB(t, ctx, "176_")
	const lowercase = "c5fad2f8-ad18-44c1-a215-5c9327d8c4e0"
	uppercase := strings.ToUpper(lowercase)

	_, err := db.ExecContext(ctx, `INSERT INTO tenants (id,name) VALUES ('account-collision','Collision tenant')`)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO users (id,name) VALUES ($1,'Lowercase account'),($2,'Uppercase account')`, lowercase, uppercase)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id)
		VALUES ('account-collision','lower-member',$1),('account-collision','upper-member',$2)`, lowercase, uppercase)
	must(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO member_oidc_identities (issuer,subject,user_id)
		VALUES ('https://migration-identity.example.test/ones','lower-subject',$1),
			('https://migration-identity.example.test/ones','upper-subject',$2)`, lowercase, uppercase)
	must(t, err)

	err = store.Migrate(ctx, db)
	var pgError *pgconn.PgError
	if !errors.As(err, &pgError) || pgError.Code != "23505" {
		t.Fatalf("expected account collision SQLSTATE 23505, got %v", err)
	}
	requireUserIdentityColumnTypes(t, ctx, db, "text")
	var preserved, applied bool
	must(t, db.QueryRowContext(ctx, `SELECT count(*)=2,
		EXISTS (SELECT FROM schema_migrations WHERE name='176_native_user_identity.sql')
		FROM (VALUES ($1::text,'Lowercase account','lower-member','lower-subject'),
			($2::text,'Uppercase account','upper-member','upper-subject')) AS expected(user_id,name,member_id,subject)
		JOIN users u ON (u.id,u.name)=(expected.user_id,expected.name)
		JOIN tenant_members m ON (m.tenant_id,m.id,m.user_id)=('account-collision',expected.member_id,expected.user_id)
		JOIN member_oidc_identities i ON (i.issuer,i.subject,i.user_id)
			=('https://migration-identity.example.test/ones',expected.subject,expected.user_id)`, lowercase, uppercase).
		Scan(&preserved, &applied))
	if !preserved || applied {
		t.Fatalf("failed migration changed original identity rows or the ledger: preserved=%t applied=%t", preserved, applied)
	}
}

func requireUserIdentityColumnTypes(t *testing.T, ctx context.Context, db *sql.DB, want string) {
	t.Helper()
	var userType, memberType, identityType string
	must(t, db.QueryRowContext(ctx, `SELECT pg_typeof((SELECT id FROM users LIMIT 1))::text,
		pg_typeof((SELECT user_id FROM tenant_members LIMIT 1))::text,
		pg_typeof((SELECT user_id FROM member_oidc_identities LIMIT 1))::text`).Scan(&userType, &memberType, &identityType))
	if userType != want || memberType != want || identityType != want {
		t.Fatalf("account and reference types are %q, %q and %q, want %q", userType, memberType, identityType, want)
	}
}
