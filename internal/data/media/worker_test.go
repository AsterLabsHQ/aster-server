package media

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/test/testworld/mediafixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestMain(m *testing.M) { os.Exit(pgfixture.Run(m)) }
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func sum(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

type fixture struct {
	Worker
	f      File
	b      *mediafixture.Bucket
	reader Reader
	run    string
}

func attach(t *testing.T, db *sql.DB, node *Launcher, data []byte) *fixture {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	f := File{ID: uuid.NewString()}
	var member, record string
	must(t, tx.QueryRowContext(ctx, `SELECT r.tenant_id,r.project_id,p.member_id,r.id FROM records r JOIN project_members p USING (tenant_id,project_id) LIMIT 1`).Scan(&f.Tenant, &f.Project, &member, &record))
	must(t, files.LockQuotaTx(ctx, tx, f.Tenant, f.Project))
	key := strings.Split(files.DerivedPrefix(f.Tenant, f.Project, f.ID), "derived/")[0] + "source/" + f.ID
	_, err = tx.ExecContext(ctx, `INSERT INTO file_uploads(tenant_id,project_id,id,member_id,idempotency_key,original_name,object_key,size_bytes,sha256,state,charge,verified_at,expires_at)
 VALUES ($1,$2,$3,$4,$5,'test',$6,$7,$8,'verified','reserved',now(),now()+interval '1 hour')`, f.Tenant, f.Project, f.ID, member, f.ID, key, len(data), hashBytes(data))
	must(t, err)
	_, err = tx.ExecContext(ctx, `UPDATE file_quotas SET reserved_bytes=reserved_bytes+$3 WHERE tenant_id=$1 AND project_id=$2`, f.Tenant, f.Project, len(data))
	must(t, err)
	must(t, files.ConsumeVerifiedTx(ctx, tx, f.Tenant, f.Project, f.ID, member, "", "attachment"))
	_, err = tx.ExecContext(ctx, `INSERT INTO record_file_bindings(tenant_id,project_id,record_id,field_id,file_id) VALUES ($1,$2,$3,'fixture',$4)`, f.Tenant, f.Project, record, f.ID)
	must(t, err)
	run, err := EnqueueTx(ctx, tx, f, Recipe, 1)
	must(t, err)
	again, err := EnqueueTx(ctx, tx, f, Recipe, 1)
	must(t, err)
	if run != again {
		t.Fatal("non-idempotent enqueue")
	}
	must(t, tx.Commit())
	b := &mediafixture.Bucket{Data: map[string][]byte{key: data}}
	c := files.Client{Store: b}
	return &fixture{Worker{DB: db, Node: node, Files: c}, f, b, Reader{DB: db, Files: c, Enabled: true, Authorize: func(ctx context.Context, tx *sql.Tx) (File, error) {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT file_id FROM record_file_bindings WHERE tenant_id=$1 AND project_id=$2 AND file_id=$3`, f.Tenant, f.Project, f.ID).Scan(&id)
		return f, err
	}}, run}
}

func hashBytes(b []byte) []byte { s := sha256.Sum256(b); return s[:] }
func (f *fixture) charged(t *testing.T) int64 {
	var n int64
	must(t, f.DB.QueryRowContext(t.Context(), `SELECT derived_bytes FROM file_quotas WHERE tenant_id=$1 AND project_id=$2`, f.f.Tenant, f.f.Project).Scan(&n))
	return n
}
func (f *fixture) revoke(t *testing.T) {
	ctx := t.Context()
	tx, err := f.DB.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	must(t, jobs.SettleTx(ctx, tx, (&task{File: f.f, run: f.run}).job()))
	must(t, tx.Commit())
}

func TestTransactionalPublication(t *testing.T) {
	for _, test := range []string{"ready", "stolen", "quota", "hash", "limit", "wrong-recipe", "wrong-size", "unlisted", "magic"} {
		t.Run(test, func(t *testing.T) {
			var canceled atomic.Bool
			data := []byte("\x89PNG\r\n\x1a\npreview")
			if test == "magic" {
				data = []byte("not a media file")
			}
			m := manifest{Kind: "image", Metadata: Metadata{Width: 1, Height: 1}, Files: []artifact{{"thumb.png", int64(len(data)), sum(data)}}}
			if test == "hash" {
				m.Files[0].SHA = sum(nil)
			}
			if test == "wrong-size" {
				m.Files[0].Size++
			}
			node := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				parts := strings.Split(r.URL.Path, "/")
				if r.Method == "DELETE" {
					canceled.Store(true)
				}
				if r.Method == "PUT" && test == "limit" {
					w.WriteHeader(413)
					return
				}
				switch r.URL.Query().Get("file") {
				case "manifest.json":
					mustJSON(w, m)
				case "thumb.png":
					w.Write(data)
				default:
					s := remoteState{"ready", []string{"thumb.png", "manifest.json"}, parts[4], parts[3]}
					if test == "unlisted" {
						s.Files = append(s.Files, "extra")
					}
					if test == "wrong-recipe" {
						s.Recipe = "unregistered"
					}
					mustJSON(w, s)
				}
			}))
			defer node.Close()
			ctx := t.Context()
			f := attach(t, pgfixture.Open(t, ctx), &Launcher{node.URL, node.Client()}, []byte("source"))
			if test == "stolen" {
				f.b.AfterPut = func() { f.revoke(t) }
			}
			if test == "quota" {
				f.Files.Limits.DerivedBytes = 1
			}
			worked, err := f.RunNext(ctx)
			if test == "stolen" {
				if !errors.Is(err, jobs.ErrLeaseLost) {
					t.Fatalf("stolen lease: %v", err)
				}
			} else {
				must(t, err)
			}
			if !worked || !canceled.Load() {
				t.Fatal("attempt not released")
			}
			result, err := f.reader.Query(ctx, f.run)
			must(t, err)
			if test == "ready" {
				if result.State != "ready" || f.charged(t) != int64(len(data)) {
					t.Fatal(result)
				}
				if _, err := f.reader.Sign(ctx, f.run, "thumb.png"); err != nil {
					t.Fatal(err)
				}
				if _, err := f.reader.Sign(ctx, f.run, "../thumb.png"); err == nil {
					t.Fatal("escaped manifest")
				}
				if worked, err = f.RunNext(ctx); worked || err != nil {
					t.Fatal("recharged", err)
				}
				denied := f.reader
				denied.Authorize = nil
				if _, err = denied.Sign(ctx, f.run, "thumb.png"); err == nil {
					t.Fatal("unsigned authorization")
				}
				tx, err := f.DB.BeginTx(ctx, nil)
				must(t, err)
				defer tx.Rollback()
				_, err = tx.ExecContext(ctx, "DELETE FROM record_file_bindings WHERE file_id=$1", f.f.ID)
				must(t, err)
				must(t, RetireTx(ctx, tx, f.f))
				must(t, files.RetireTx(ctx, tx, f.f.Tenant, f.f.Project, f.f.ID))
				must(t, tx.Commit())
				if _, err = f.reader.Query(ctx, f.run); err == nil {
					t.Fatal("retired run visible")
				}
				if f.charged(t) == 0 {
					t.Fatal("refunded before GC")
				}
				return
			}
			if result.State == "ready" || f.charged(t) != 0 {
				t.Fatal("unsafe publication", result)
			}
			if test == "limit" && result.State != "unsupported" {
				t.Fatal(result)
			}
			if test == "quota" && result.FailureCode != "derived_quota" {
				t.Fatal(result)
			}
			_, err = f.DB.ExecContext(ctx, "UPDATE media_staging SET cleanup_after=now()")
			must(t, err)
			_, err = f.sweep(ctx)
			must(t, err)
			if len(f.b.Data) != 1 {
				t.Fatal("uncommitted output leaked")
			}
		})
	}
}
func mustJSON(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

func TestRejectMalformedLauncherAndManifest(t *testing.T) {
	for _, endpoint := range []string{"http://media", "https://example.com/p", "https://user@example.com", "https://example.com?x=y"} {
		if _, err := NewLauncher(endpoint, "", "", ""); err == nil {
			t.Fatal(endpoint)
		}
	}
	m := manifest{Kind: "image", Metadata: Metadata{Width: 1, Height: 1}, Files: []artifact{{"../source", 10, sum(nil)}}}
	if m.valid([]string{"manifest.json", "../source"}) {
		t.Fatal("path accepted")
	}
	m.Files[0].Name = "thumb.png"
	m.Files[0].Size = 4<<20 + 1
	if m.valid([]string{"manifest.json", "thumb.png"}) {
		t.Fatal("oversized image accepted")
	}
}
