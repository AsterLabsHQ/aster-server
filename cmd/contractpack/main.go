// Command contractpack builds and checks the five files of a contract artifact.
package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/event"
	"github.com/AsterLabsHQ/aster-server/tools/contractpack"
)

type catalogs struct {
	Permissions []authz.Permission
	Events      []event.EventType
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 2 && args[0] == "resolve-master" {
		return resolveMaster(args[1], os.Stdin, os.Stdout)
	}
	var opts contractpack.Options
	flags := flag.NewFlagSet("contractpack", flag.ContinueOnError)
	verify := flags.String("verify", "", "verify an artifact directory and exit")
	report := flags.String("report-http", "", "normalize a PR-only oasdiff changelog to stdout")
	flags.StringVar(&opts.Root, "root", ".", "repository root")
	flags.StringVar(&opts.Out, "out", "", "empty output directory")
	flags.StringVar(&opts.Commit, "commit", "", "full commit SHA")
	flags.StringVar(&opts.CommittedAt, "committed-at", "", "RFC 3339 commit time")
	flags.StringVar(&opts.Previous, "previous", "", "previous artifact directory")
	flags.StringVar(&opts.PreviousDigest, "previous-digest", "", "previous OCI manifest digest")
	flags.StringVar(&opts.OASDiff, "oasdiff", "", "oasdiff changelog JSON file")
	flags.StringVar(&opts.OASDiffVersion, "oasdiff-version", "", "oasdiff version")
	flags.StringVar(&opts.ORASVersion, "oras-version", "", "ORAS version")
	flags.StringVar(&opts.GoVersion, "go-version", runtime.Version(), "Go version")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || ((*verify != "" || *report != "") && flags.NFlag() != 1) {
		return fmt.Errorf("use packaging flags, -verify DIR or -report-http FILE separately")
	}
	if *verify != "" {
		return contractpack.Verify(*verify)
	}
	if *report != "" {
		data, err := contractpack.ReportHTTP(*report)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		return err
	}

	catalog := wireCatalogs()
	var permissions []string
	for _, point := range catalog.Permissions {
		permissions = append(permissions, point.ID())
	}
	var events []contractpack.Event
	for _, entry := range catalog.Events {
		events = append(events, contractpack.Event{
			Name:          entry.Type,
			SchemaVersion: entry.SchemaVersion,
			RequiredScope: entry.RequiredScope,
			DataSchema:    entry.DataSchema,
		})
	}
	return contractpack.Pack(opts, permissions, events)
}
