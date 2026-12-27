package archmap

import (
	"reflect"
	"testing"
)

func TestSQLWritesDistinguishesMutationsFromQuotedContentAndLocks(t *testing.T) {
	source := `/* DELETE FROM hidden; /* nested */ */
WITH changed AS (UPDATE ONLY public."records" AS r SET title=$1 RETURNING id),
       removed AS (DELETE FROM search_documents USING changed RETURNING object_id)
INSERT INTO records SELECT id, 'DROP TABLE x; UPDATE other SET ok=false' FROM changed
ON CONFLICT (id) DO UPDATE SET title=EXCLUDED.title;
SELECT * FROM records FOR UPDATE;
SELECT * FROM records FOR NO KEY UPDATE;
SELECT $$INSERT INTO not_a_write$$;
COPY records(id) FROM STDIN;
MERGE INTO views USING changed ON true WHEN MATCHED THEN DELETE;
TRUNCATE TABLE ONLY message_quarantine, public.message_inbox;
DELETE FROM `
	writes, err := SQLWrites(source)
	want := []SQLWrite{
		{Operation: "update", Table: "public.records", Line: 2},
		{Operation: "delete", Table: "search_documents", Line: 3},
		{Operation: "insert", Table: "records", Line: 4},
		{Operation: "copy", Table: "records", Line: 9},
		{Operation: "merge", Table: "views", Line: 10},
		{Operation: "truncate", Table: "message_quarantine", Line: 11},
		{Operation: "truncate", Table: "public.message_inbox", Line: 11},
		{Operation: "delete", Line: 12},
	}
	if err != nil || !reflect.DeepEqual(writes, want) {
		t.Fatalf("SQLWrites = %#v, %v, want %#v", writes, err, want)
	}
}
