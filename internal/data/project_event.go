package data

import (
	"github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/projectevents"
	crossspacetx "github.com/AsterLabsHQ/aster-server/internal/data/tx/crossspace"
)

func newProjectEvents(hooks crossspacetx.Hooks) projectevents.Writer {
	return projectevents.NewWriter(hooks, notification.Writer())
}
