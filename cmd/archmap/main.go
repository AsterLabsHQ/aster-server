// Command archmap generates or verifies architecture reports from the working tree.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/AsterLabsHQ/aster-server/tools/archguard"
	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

func main() {
	repo := flag.String("repo", ".", "repository root")
	output := flag.String("out", "docs/arch", "directory for the generated inventories")
	check := flag.Bool("check", false, "verify existing inventories without writing")
	errorsOnly := flag.Bool("errors", false, "write only "+archguard.ErrorCatalogFile)
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if *errorsOnly {
		content, err := archguard.ErrorCatalog(*repo)
		if err == nil {
			err = deliverReport(filepath.Join(*repo, filepath.FromSlash(archguard.ErrorCatalogFile)), content, *check)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "archmap:", err)
			os.Exit(1)
		}
		return
	}
	if err := run(context.Background(), *repo, *output, *check); err != nil {
		fmt.Fprintln(os.Stderr, "archmap:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, repo, output string, check bool) error {
	grantsPath, err := serviceGrantsPath(repo, output)
	if err != nil {
		return err
	}
	if !check {
		if err := os.MkdirAll(output, 0755); err != nil {
			return err
		}
	}
	var differences []error
	for _, report := range wireReports(ctx) {
		var content bytes.Buffer
		if err := report.generate(repo, &content); err != nil {
			return fmt.Errorf("generate %s: %w", report.file, err)
		}
		path := filepath.Join(output, report.file)
		if report.file == archmap.ServiceGrantsFile {
			path = grantsPath
		}
		if err := deliverReport(path, content.Bytes(), check); err != nil {
			if !check {
				return err
			}
			differences = append(differences, err)
			continue
		}
		fmt.Fprintln(os.Stdout, report.file)
	}
	return errors.Join(differences...)
}

func serviceGrantsPath(repo, output string) (string, error) {
	defaultDir, err := filepath.Abs(filepath.Join(repo, "docs", "arch"))
	if err != nil {
		return "", err
	}
	dir, err := filepath.Abs(output)
	if err != nil {
		return "", err
	}
	// Rel follows platform case rules. A different drive is a custom output.
	if rel, err := filepath.Rel(defaultDir, dir); err == nil && rel == "." {
		return filepath.Join(repo, archmap.ServiceGrantsFile), nil
	}
	return filepath.Join(output, archmap.ServiceGrantsFile), nil
}

type report struct {
	file     string
	generate func(string, io.Writer) error
}

func newReports(ctx context.Context) []report {
	var grants archmap.GrantReports
	return []report{
		{archmap.ServiceCouplingFile, func(root string, writer io.Writer) error {
			return archguard.WriteServiceCoupling(ctx, root, writer, &grants)
		}},
		{archmap.ServiceGrantsFile, func(_ string, writer io.Writer) error {
			_, err := grants.SQL.WriteTo(writer)
			return err
		}},
		{archmap.ServiceExceptionsFile, func(_ string, writer io.Writer) error {
			_, err := grants.Exceptions.WriteTo(writer)
			return err
		}},
		{"table-ownership.yaml", archmap.WriteSQLInventory},
		{"lock-and-cursor-inventory.md", archmap.WriteLockInventory},
	}
}

func deliverReport(path string, generated []byte, check bool) error {
	if !check {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		return os.WriteFile(path, generated, 0644)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if filepath.Base(path) == archmap.ServiceCouplingFile {
		return archmap.CheckServiceCoupling(current, generated)
	}
	if filepath.Base(path) == filepath.Base(archmap.ServiceGrantsFile) {
		return archmap.CheckServiceGrants(current, generated)
	}
	// Git checkouts may convert committed LF to CRLF on Windows.
	if !bytes.Equal(bytes.ReplaceAll(current, []byte("\r\n"), []byte("\n")), generated) {
		return fmt.Errorf("%s differs from the generated inventory", path)
	}
	return nil
}
