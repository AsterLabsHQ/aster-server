package api

import (
	"net/http"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"ones.local/backend/internal/store"
)

func (s service) panoramaWorkloadSourceOptions(ctx kratoshttp.Context, actor store.Principal) error {
	options, err := s.storage.PanoramaWorkloadSourceOptions(ctx, actor, ctx.Vars().Get("projectId"))
	if err != nil {
		return s.storeError(ctx, actor.RequestID, err)
	}
	if options.Types == nil {
		options.Types = []store.PanoramaWorkloadSourceOption{}
	}
	for i := range options.Types {
		option := &options.Types[i]
		if option.ScheduleKinds == nil {
			option.ScheduleKinds = []string{}
		}
		if option.Nodes == nil {
			option.Nodes = []store.PanoramaWorkloadSourceNode{}
		}
	}
	return ctx.JSON(http.StatusOK, options)
}
