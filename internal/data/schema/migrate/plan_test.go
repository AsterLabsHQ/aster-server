package migrate

import (
	"strings"
	"testing"
	"testing/fstest"
)

func testChain(extra string) fstest.MapFS {
	return fstest.MapFS{"0001_start.sql": {Data: []byte("SELECT 1;")}, "0002_next.sql": {Data: []byte(extra)}}
}

func TestForwardOnly(t *testing.T) {
	for _, name := range []string{"0001_dup.sql", "0003_gap.sql", "002_short.sql", "0002_x.down.sql", "0002_BAD.sql"} {
		files := testChain("SELECT 1;")
		files[name] = files["0002_next.sql"]
		delete(files, "0002_next.sql")
		if _, err := load(files); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, header := range []string{
		"-- aster:phase=contract",
		"-- aster:min-compatible-version=0",
		"-- aster:min-compatible-version=3",
		"-- aster:phase=expand\n-- aster:min-compatible-version=1",
		"-- aster:phase=other",
		"-- aster:phase=expand\n-- aster:phase=expand",
		"-- aster:no-transaction=yes",
		"-- aster:no-transaction=true",
		"-- aster:down=true",
		"SELECT 1;\n-- aster:phase=expand",
		"-- aster:no-transaction=true\nCREATE INDEX CONCURRENTLY idx ON t(id);",
	} {
		if _, err := load(testChain(header + "\nSELECT 1;")); err == nil {
			t.Errorf("accepted %q", header)
		}
	}
}

func TestChainFloorAndDigest(t *testing.T) {
	const script = "-- aster:phase=contract\n-- aster:no-transaction=true\n-- aster:min-compatible-version=2\nCREATE INDEX CONCURRENTLY idx ON t(id);\n"
	var digest string
	for _, body := range []string{script, strings.ReplaceAll(script, "\n", "\r\n")} {
		files := testChain(body)
		files["0003_expand.sql"] = &fstest.MapFile{Data: []byte("-- aster:phase=expand\nSELECT 3;")}
		p, err := load(files)
		if err != nil {
			t.Fatal(err)
		}
		entries := p.History()
		if len(entries) != 3 || entries[0].Minimum != 0 || entries[1].Minimum != 2 || entries[2].Minimum != 2 || p.steps[1].index == nil {
			t.Fatalf("unexpected chain %+v", entries)
		}
		if digest != "" && digest != entries[1].Checksum {
			t.Fatal("line endings changed digest")
		}
		digest = entries[1].Checksum
	}
}
