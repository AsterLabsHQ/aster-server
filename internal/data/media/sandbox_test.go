//go:build media_sandbox

package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

// The VM starts the exact infra systemd service with the production recipe.
// No launcher mocks or locally executed decoders are used here.
func TestSandbox(t *testing.T) {
	root := os.Getenv("MEDIA_TEST_DIR")
	if root == "" {
		t.Fatal("run scripts/media-test/ci.sh")
	}
	path := func(name string) string { return filepath.Join(root, name) }
	node, err := NewLauncher("https://127.0.0.1:9443", path("coordinator-ca.crt"), path("coordinator.crt"), path("coordinator.key"))
	must(t, err)
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	samples := map[string]string{
		"bad-pts.mp4": "timeline_invalid",
		"image.png":   "image", "rotated.jpg": "image", "image.webp": "image", "audio.wav": "audio", "audio.aac": "audio", "audio.mp3": "audio", "document.pdf": "pdf",
		"cfr.mp4": "video", "vfr.mp4": "video", "webm.webm": "video", "bomb.png": "media_limit", "huge.png": "media_limit",
		"external.pdf": "unsupported", "external.mp4": "unsupported", "broken.mp4": "invalid_media", "playlist": "unsupported", "concat": "unsupported",
	}
	for sample, want := range samples {
		t.Run(sample, func(t *testing.T) {
			data, err := os.ReadFile(path("samples/" + sample))
			must(t, err)
			f := attach(t, db, node, data)
			before := f.charged(t)
			p := processSandbox(t, f)
			if outputs[want] == nil {
				if p.FailureCode != want || p.State == "ready" || len(p.Outputs) > 0 || f.charged(t) != before {
					t.Fatal(p)
				}
				return
			}
			if p.State != "ready" || p.Kind != want || len(p.Outputs) == 0 || f.charged(t) <= before {
				t.Fatalf("sample did not publish: %+v", p)
			}
			for _, name := range p.Outputs {
				if _, err := f.reader.Sign(ctx, f.run, name); err != nil {
					t.Fatal(err)
				}
			}
			m := p.Metadata
			if sample == "rotated.jpg" && m.Orientation != 6 || want == "pdf" && m.PageCount != 2 {
				t.Fatal(m)
			}
			if sample == "cfr.mp4" || sample == "vfr.mp4" {
				vfr := sample == "vfr.mp4"
				if m.IsVFR != vfr || m.FrameCount != 72 || vfr != (m.Timecode == nil) || !vfr && *m.Timecode != "00:00:00:00" {
					t.Fatal(m)
				}
				frames, err := f.reader.Frames(ctx, f.run, 72, 10)
				must(t, err)
				expected := int64(71)
				if vfr {
					expected = 74
				}
				if len(frames) != 1 || frames[0].Number != 72 || frames[0].SourcePTS*int64(m.SourceNum)*24 != expected*int64(m.SourceDen) ||
					frames[0].ProxyPTS*int64(m.ProxyNum)*24 != expected*int64(m.ProxyDen) {
					t.Fatal(frames, m)
				}
				if _, err = f.reader.Sign(ctx, f.run, "frames.bin"); err == nil {
					t.Fatal("private index signed")
				}
			}
		})
	}
	// Steal the exact token after transferring the last artifact, before commit.
	data, err := os.ReadFile(path("samples/image.png"))
	must(t, err)
	f := attach(t, db, node, data)
	before := f.charged(t)
	f.b.AfterPut = func() { f.revoke(t) }
	time.Sleep(500 * time.Millisecond)
	_, err = f.RunNext(ctx)
	if !errors.Is(err, jobs.ErrLeaseLost) || f.charged(t) != before {
		t.Fatal("missing fence", err)
	}
	p, err := f.reader.Query(ctx, f.run)
	must(t, err)
	if p.State == "ready" || p.Outputs != nil {
		t.Fatal(p)
	}
	var attempt string
	must(t, db.QueryRowContext(ctx, "SELECT attempt_id FROM media_runs WHERE id=$1", f.run).Scan(&attempt))
	state, err := node.control(ctx, &task{attempt: attempt, recipe: Recipe}, "GET", nil, time.Time{})
	must(t, err)
	if state.State != "canceled" || len(state.Files) != 0 {
		t.Fatal(state)
	}
}

func processSandbox(t *testing.T, f *fixture) Preview {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		_, err := f.RunNext(ctx)
		must(t, err)
		p, err := f.reader.Query(ctx, f.run)
		must(t, err)
		if p.State != "queued" {
			return p
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal(ctx.Err())
	return Preview{}
}
