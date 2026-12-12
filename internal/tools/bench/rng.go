package bench

import (
	"encoding/binary"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
)

// benchBaseTime anchors all deterministically generated timestamps so identical seeds produce
// identical database states across runs.
var benchBaseTime = time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)

type seedRNG struct {
	r *rand.Rand
}

func newSeedRNG(seed int64) *seedRNG {
	s1 := uint64(seed)
	s2 := s1 ^ 0x9e3779b97f4a7c15
	if s1 == 0 && s2 == 0 {
		s2 = 1
	}
	return &seedRNG{r: rand.New(rand.NewPCG(s1, s2))}
}

func (g *seedRNG) intN(n int) int {
	if n <= 1 {
		return 0
	}
	return g.r.IntN(n)
}

func (g *seedRNG) float64() float64 {
	return g.r.Float64()
}

// nextUUIDv7 constructs a deterministic RFC 9562 UUIDv7 embedding ts (UTC milliseconds)
// and 74 deterministic random bits so PostgreSQL uuid_extract_version(id) = 7 always holds.
func (g *seedRNG) nextUUIDv7(ts time.Time) uuid.UUID {
	var id uuid.UUID
	ms := uint64(ts.UTC().UnixMilli())
	id[0] = byte(ms >> 40)
	id[1] = byte(ms >> 32)
	id[2] = byte(ms >> 24)
	id[3] = byte(ms >> 16)
	id[4] = byte(ms >> 8)
	id[5] = byte(ms)

	hi := g.r.Uint64()
	lo := g.r.Uint64()
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], hi)
	binary.BigEndian.PutUint64(buf[8:16], lo)
	copy(id[6:16], buf[0:10])

	// Version 7 (0111xxxx) and RFC 4122 variant (10xxxxxx).
	id[6] = (id[6] & 0x0f) | 0x70
	id[8] = (id[8] & 0x3f) | 0x80
	return id
}

// pickWeighted returns an option using skewed cumulative probabilities.
func (g *seedRNG) pickWeighted(options []string, weights []float64) string {
	x := g.float64()
	var sum float64
	for i, w := range weights {
		sum += w
		if x < sum {
			return options[i]
		}
	}
	return options[len(options)-1]
}
