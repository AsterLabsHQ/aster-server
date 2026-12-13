package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"time"
)

type artifact struct {
	Name string `json:"name"`
	Size int64  `json:"sizeBytes"`
	SHA  string `json:"sha256"`
}
type manifest struct {
	Kind        string     `json:"kind"`
	Metadata    Metadata   `json:"metadata"`
	Files       []artifact `json:"files"`
	FailureCode string     `json:"failureCode,omitempty"`
}
type Metadata struct {
	Width           int     `json:"width,omitempty"`
	Height          int     `json:"height,omitempty"`
	DisplayWidth    int     `json:"displayWidth,omitempty"`
	DisplayHeight   int     `json:"displayHeight,omitempty"`
	Orientation     int     `json:"orientation,omitempty"`
	PageCount       int     `json:"pageCount,omitempty"`
	DurationUs      int64   `json:"durationUs,omitempty"`
	SampleRate      int     `json:"sampleRate,omitempty"`
	Channels        int     `json:"channels,omitempty"`
	FPSNum          int     `json:"fpsNum,omitempty"`
	FPSDen          int     `json:"fpsDen,omitempty"`
	FrameCount      int     `json:"frameCount,omitempty"`
	IsVFR           bool    `json:"isVfr"`
	Timecode        *string `json:"startTimecode"`
	DropFrame       *bool   `json:"dropFrame"`
	TimelineVersion int     `json:"timelineVersion,omitempty"`
	SourceNum       int     `json:"sourceTimeBaseNum,omitempty"`
	SourceDen       int     `json:"sourceTimeBaseDen,omitempty"`
	ProxyNum        int     `json:"proxyTimeBaseNum,omitempty"`
	ProxyDen        int     `json:"proxyTimeBaseDen,omitempty"`
	Space           *string `json:"colorSpace"`
	Primaries       *string `json:"colorPrimaries"`
	Transfer        *string `json:"colorTransfer"`
}

type rule struct {
	limit int64
	mime  string
}

var outputs = map[string]map[string]rule{
	"image": {"thumb.png": {4 << 20, "image/png"}},
	"pdf":   {"page.png": {8 << 20, "image/png"}},
	"audio": {"audio.m4a": {256 << 20, "audio/mp4"}},
	"video": {"proxy.mp4": {2 << 30, "video/mp4"}, "cover.png": {4 << 20, "image/png"}, "frames.bin": {64 << 20, ""}},
}

func (m manifest) total() int64 {
	var sum int64
	for _, f := range m.Files {
		sum += f.Size
	}
	return sum
}

func (m manifest) valid(names []string) bool {
	if m.FailureCode != "" {
		return len(names) == 1 && m.Kind == "" && len(m.Files) == 0 && slices.Contains([]string{"invalid_media", "unsupported", "timeline_invalid", "media_limit"}, m.FailureCode)
	}
	rules := outputs[m.Kind]
	if len(rules) == 0 || len(m.Files) != len(rules) || len(names) != len(rules)+1 {
		return false
	}
	seen := map[string]bool{}
	for _, f := range m.Files {
		_, err := hex.DecodeString(f.SHA)
		if err != nil || len(f.SHA) != 64 || strings.ToLower(f.SHA) != f.SHA || seen[f.Name] || !slices.Contains(names, f.Name) || f.Size <= 0 || f.Size > rules[f.Name].limit {
			return false
		}
		seen[f.Name] = true
		if f.Name == "frames.bin" && f.Size != int64(m.Metadata.FrameCount)*frameBytes {
			return false
		}
	}
	md := m.Metadata
	if md.DurationUs < 0 || md.DurationUs > 7200000000 {
		return false
	}
	dimensions := md.Width > 0 && md.Height > 0 && md.Width <= 40000000/md.Height
	switch m.Kind {
	case "image":
		return dimensions
	case "pdf":
		return md.PageCount > 0
	case "audio":
		return md.DurationUs > 0 && md.SampleRate > 0 && md.Channels > 0
	case "video":
		return dimensions && md.FrameCount > 0 && md.FrameCount <= 2000000 && md.FPSNum > 0 && md.FPSDen > 0 && md.TimelineVersion == 1 && md.SourceDen > 0 && md.ProxyDen > 0 && md.SourceNum > 0 && md.ProxyNum > 0
	}
	return false
}

const frameBytes = 20

type Frame struct {
	Number    int   `json:"number"`
	SourcePTS int64 `json:"sourcePts"`
	ProxyPTS  int64 `json:"proxyPts"`
	KeyFrame  int   `json:"keyFrame"`
}

func decodeFrame(data []byte, number int) Frame {
	return Frame{number, int64(binary.LittleEndian.Uint64(data)), int64(binary.LittleEndian.Uint64(data[8:])), int(binary.LittleEndian.Uint32(data[16:]))}
}

func validFrames(b []byte) bool {
	var prev Frame
	for number := 1; len(b) > 0; number++ {
		f := decodeFrame(b, number)
		if number == 1 {
			if f.ProxyPTS != 0 || f.KeyFrame != 1 {
				return false
			}
		} else if f.SourcePTS <= prev.SourcePTS || f.ProxyPTS <= prev.ProxyPTS || (f.KeyFrame != number && f.KeyFrame != prev.KeyFrame) {
			return false
		}
		prev = f
		b = b[frameBytes:]
	}
	return true
}

func (w Worker) accept(ctx context.Context, t *task, names []string) (*manifest, error) {
	if !slices.Contains(names, "manifest.json") {
		return nil, errInvalid
	}
	resp, err := w.Node.call(ctx, t, "GET", "manifest.json", nil, time.Time{})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil {
		return nil, err
	}
	var m manifest
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 65536 || d.Decode(&m) != nil || d.Decode(new(any)) != io.EOF || !m.valid(names) {
		return nil, errInvalid
	}
	for _, f := range m.Files {
		if err := w.copy(ctx, t, f); err != nil {
			return nil, err
		}
	}
	return &m, nil
}

func (w Worker) copy(ctx context.Context, t *task, f artifact) error {
	resp, err := w.Node.call(ctx, t, "GET", f.Name, nil, time.Time{})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.ContentLength != f.Size {
		return errInvalid
	}
	var src io.Reader = io.LimitReader(resp.Body, f.Size+1)
	if f.Name == "frames.bin" {
		b, err := io.ReadAll(src)
		if err != nil || int64(len(b)) != f.Size || !validFrames(b) {
			return errInvalid
		}
		src = bytes.NewReader(b)
	} else {
		var head [8]byte
		if _, err := io.ReadFull(src, head[:]); err != nil {
			return errInvalid
		}
		if strings.HasSuffix(f.Name, ".png") {
			if string(head[:]) != "\x89PNG\r\n\x1a\n" {
				return errInvalid
			}
		} else if string(head[4:]) != "ftyp" {
			return errInvalid
		}
		src = io.MultiReader(bytes.NewReader(head[:]), src)
	}
	h := sha256.New()
	counted := &io.LimitedReader{R: io.TeeReader(src, h), N: f.Size + 1}
	err = w.Files.PutDerived(ctx, t.prefix()+f.Name, counted, f.Size, f.SHA)
	if err != nil {
		return err
	}
	if counted.N != 1 || hex.EncodeToString(h.Sum(nil)) != f.SHA {
		return errInvalid
	}
	return nil
}
