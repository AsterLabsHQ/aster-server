// Command archmap regenerates the active SQL and frozen architecture inventories.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/AsterLabsHQ/aster-server/tools/archguard"
	"github.com/AsterLabsHQ/aster-server/tools/archmap"
)

const frozenBaseline = "0fbf046dd4dd3e15ed7c62a4e078aa89d94a58f5"

func main() {
	repo := flag.String("repo", ".", "Git checkout containing the frozen baseline")
	output := flag.String("out", "docs/arch", "directory for the generated inventories")
	check := flag.Bool("check", false, "verify existing inventories without writing")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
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
	reports, cleanup, err := wireReports(ctx, repo)
	if err != nil {
		return err
	}
	defer cleanup()
	if !check {
		if err := os.MkdirAll(output, 0755); err != nil {
			return err
		}
	}
	var differences []error
	for _, report := range reports {
		var content bytes.Buffer
		if err := report.generate(report.source, &content); err != nil {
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

type baselineDir string

func extractBaseline(ctx context.Context, repo string) (baselineDir, func(), error) {
	work, err := os.MkdirTemp("", "ones-archmap-")
	if err != nil {
		return "", nil, err
	}
	// work belongs exclusively to this invocation and comes from MkdirTemp.
	cleanup := func() { _ = os.RemoveAll(work) }
	archive := filepath.Join(work, "baseline.zip")
	if feedback, err := exec.CommandContext(ctx, "git", "-C", repo, "archive", "--format=zip", "--output="+archive, frozenBaseline).CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("archive freeze commit: %w: %s", err, feedback)
	}
	source := filepath.Join(work, "source")
	if err := unpackBaseline(archive, source); err != nil {
		cleanup()
		return "", nil, err
	}
	return baselineDir(source), cleanup, nil
}

type report struct {
	file     string
	source   string
	generate func(string, io.Writer) error
}

func newReports(ctx context.Context, repo string, baseline baselineDir) []report {
	source := string(baseline)
	var grants archmap.GrantReports
	return []report{
		{archmap.ServiceCouplingFile, repo, func(root string, writer io.Writer) error {
			return archguard.WriteServiceCoupling(ctx, root, writer, &grants)
		}},
		{archmap.ServiceGrantsFile, repo, func(_ string, writer io.Writer) error {
			_, err := grants.SQL.WriteTo(writer)
			return err
		}},
		{archmap.ServiceExceptionsFile, repo, func(_ string, writer io.Writer) error {
			_, err := grants.Exceptions.WriteTo(writer)
			return err
		}},
		{"dependency-map.md", source, func(root string, writer io.Writer) error {
			return archmap.WriteGoDependencyMap(ctx, root, frozenBaseline, writer)
		}},
		{"table-ownership-frozen.yaml", source, archmap.WriteFrozenSQLInventory},
		{"table-ownership.yaml", repo, archmap.WriteSQLInventory},
		{"lock-and-cursor-inventory.md", repo, archmap.WriteLockInventory},
	}
}

func unpackBaseline(path, target string) error {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer archive.Close()
	for _, entry := range archive.File {
		if !filepath.IsLocal(filepath.FromSlash(entry.Name)) {
			return fmt.Errorf("unexpected archive path %q", entry.Name)
		}
		destination := filepath.Join(target, filepath.FromSlash(entry.Name))
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(destination, 0755); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("unexpected archive file type %q", entry.Name)
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0755); err != nil {
			return err
		}
		if err := copyArchiveFile(entry, destination); err != nil {
			return err
		}
	}
	return nil
}

func copyArchiveFile(entry *zip.File, destination string) error {
	reader, err := entry.Open()
	if err != nil {
		return err
	}
	defer reader.Close()
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(output, reader)
	closeErr := output.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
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
