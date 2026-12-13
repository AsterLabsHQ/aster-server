package server

import planningapi "github.com/AsterLabsHQ/aster-server/internal/service/planning"

func validRecordPlanPreviewHash(value string) bool {
	return planningapi.ValidRecordPlanPreviewHash(value)
}
