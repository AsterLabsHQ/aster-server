package api

import (
	planningapi "ones.local/backend/internal/api/planning"
	"ones.local/backend/internal/app/command/planschedule"
	"ones.local/backend/internal/domain/planning"
	platformdb "ones.local/backend/internal/platform/db"
)

type planningHTTPService struct {
	*planning.Service
	*planschedule.Commands
}

// NewPlanningHTTPService connects scheduling commands alongside the planning domain.
func NewPlanningHTTPService(tx *platformdb.TxManager, service *planning.Service) planningapi.Service {
	return planningHTTPService{Service: service, Commands: planschedule.New(tx, service)}
}
