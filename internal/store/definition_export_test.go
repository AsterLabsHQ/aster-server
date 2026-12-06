package store

import (
	"database/sql"

	"ones.local/backend/internal/definitionkit"
)

func DefinitionDBForTest(s *Store) *sql.DB { return s.db }

// AttachSpaceAuditWriterForTest completes a pre-existing Store fixture before
// it starts using Definition. Some suites supply their own Store options.
func AttachSpaceAuditWriterForTest(s *Store, writer definitionkit.SpaceAuditWriter) {
	if s.spaceAuditWriter == nil {
		s.spaceAuditWriter = writer
	}
}
