package media

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/files"
)

// Reader resolves a business reference under current permissions on every
// operation. Never substitute a caller-supplied file or object key.
type Reader struct {
	DB        *sql.DB
	Files     files.Client
	Authorize func(context.Context, *sql.Tx) (File, error)
	Enabled   bool
}
type Preview struct {
	RunID       string    `json:"runId"`
	State       string    `json:"state"`
	FailureCode string    `json:"failureCode,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	Metadata    *Metadata `json:"metadata,omitempty"`
	Outputs     []string  `json:"outputs,omitempty"`
}
type Link struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (r Reader) read(ctx context.Context, run string) (Preview, task, error) {
	var p Preview
	var t task
	if r.Authorize == nil {
		return p, t, sql.ErrNoRows
	}
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return p, t, err
	}
	defer tx.Rollback()
	t.File, err = r.Authorize(ctx, tx)
	if err != nil {
		return p, t, err
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, `SELECT id,recipe,generation,coalesce(attempt_id,''),state,coalesce(failure_code,''),manifest
 FROM media_runs WHERE tenant_id=$1 AND project_id=$2 AND file_id=$3 AND recipe=$4
 AND ($5='' OR id=NULLIF($5,'')::uuid) ORDER BY (state='ready') DESC,generation DESC LIMIT 1 FOR SHARE`,
		t.Tenant, t.Project, t.ID, Recipe, run).Scan(&p.RunID, &t.recipe, &t.generation, &t.attempt, &p.State, &p.FailureCode, &raw)
	if err != nil {
		return p, t, err
	}
	if p.State == "queued" && !r.Enabled {
		p.State = "unavailable"
	}
	if p.State == "ready" {
		var m manifest
		if err = json.Unmarshal(raw, &m); err != nil {
			return p, t, err
		}
		p.Kind, p.Metadata = m.Kind, &m.Metadata
		for _, file := range m.Files {
			if outputs[p.Kind][file.Name].mime != "" {
				p.Outputs = append(p.Outputs, file.Name)
			}
		}
	}
	return p, t, tx.Commit()
}

// Query selects the latest ready generation unless a specific run was pinned.
func (r Reader) Query(ctx context.Context, run string) (Preview, error) {
	p, _, err := r.read(ctx, run)
	if err != nil {
		return Preview{}, err
	}
	return p, nil
}

func (r Reader) Sign(ctx context.Context, run, name string) (Link, error) {
	if run == "" {
		return Link{}, sql.ErrNoRows
	}
	p, t, err := r.read(ctx, run)
	if err != nil {
		return Link{}, err
	}
	for _, allowed := range p.Outputs {
		if name == allowed {
			req, err := r.Files.SignDerived(ctx, t.prefix()+name, outputs[p.Kind][name].mime)
			if err != nil {
				return Link{}, err
			}
			return Link{req.URL, req.ExpiresAt}, nil
		}
	}
	return Link{}, sql.ErrNoRows
}

func (r Reader) Frames(ctx context.Context, run string, first, count int) ([]Frame, error) {
	if run == "" || first < 1 || count < 1 || count > 1000 {
		return nil, errors.New("invalid frame window")
	}
	p, t, err := r.read(ctx, run)
	if err != nil {
		return nil, err
	}
	if p.Kind != "video" || first > p.Metadata.FrameCount {
		return nil, sql.ErrNoRows
	}
	count = min(count, p.Metadata.FrameCount-first+1)
	stream, err := r.Files.OpenDerived(ctx, t.prefix()+"frames.bin", int64(first-1)*frameBytes, int64(count)*frameBytes)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	result := make([]Frame, count)
	var b [frameBytes]byte
	for i := range result {
		if _, err = io.ReadFull(stream, b[:]); err != nil {
			return nil, err
		}
		result[i] = decodeFrame(b[:], first+i)
	}
	return result, nil
}
