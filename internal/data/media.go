package data

import (
	"errors"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/media"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// MediaSet configures the isolated preview coordinator only for run-media-jobs.
var MediaSet = wire.NewSet(NewMediaQueues)

func NewMediaQueues(cfg conf.Config, resources *Resources, client files.Client) ([]jobrunner.Queue, error) {
	if client.Store == nil {
		return nil, errors.New("run-media-jobs requires ONES_FILESTORE_DRIVER=s3")
	}
	node, err := media.NewLauncher(cfg.MediaURL, cfg.MediaCA, cfg.MediaCert, cfg.MediaKey)
	if err != nil {
		return nil, err
	}
	worker := media.Worker{DB: resources.DB, Files: client, Node: node, Timeout: cfg.Worker.AttemptTimeout}
	return worker.Queues(), nil
}
