package cli

import (
	"errors"

	"github.com/google/wire"

	"github.com/AsterLabsHQ/aster-server/internal/conf"
	"github.com/AsterLabsHQ/aster-server/internal/data"
	"github.com/AsterLabsHQ/aster-server/internal/data/files"
	"github.com/AsterLabsHQ/aster-server/internal/data/media"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

// FileSet is initialized after the database readiness check, with its timeout.
var FileSet = wire.NewSet(wire.FieldsOf(new(conf.Config), "FileStore"), data.NewFileStore, data.NewFileLimits, wire.Struct(new(files.Client), "Store", "Limits"))

// MediaSet configures the isolated preview coordinator only for run-media-jobs.
var MediaSet = wire.NewSet(NewMediaQueues)

func NewMediaQueues(cfg conf.Config, resources *data.Resources, client files.Client) ([]jobrunner.Queue, error) {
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
