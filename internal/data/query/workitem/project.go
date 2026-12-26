package workitem

import (
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

// Authorization and projection must share a read snapshot.
type projectReader struct {
	tx      *platformdb.TxManager
	sprints workitemtx.SprintAccessReader
	history workitemtx.HistoryAccessReader
	presets workitemtx.PresetAccessReader
	myWork  workitemtx.MyWorkAccessReader
}

func NewProjectReader(tx *platformdb.TxManager, sprints workitemtx.SprintAccessReader,
	history workitemtx.HistoryAccessReader, presets workitemtx.PresetAccessReader, myWork workitemtx.MyWorkAccessReader,
) workitemquery.ProjectReader {
	return &projectReader{tx: tx, sprints: sprints, history: history, presets: presets, myWork: myWork}
}
