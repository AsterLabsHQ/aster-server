package importexport

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
)

type cancelingImportReader struct {
	reader      io.Reader
	cancel      context.CancelFunc
	readCalls   int
	maxRead     int
	cancelAfter int
}

func (r *cancelingImportReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p[:min(len(p), r.maxRead)])
	r.readCalls++
	if r.readCalls == r.cancelAfter {
		r.cancel()
	}
	return n, err
}

func TestRecordImportStopsReadingAfterCancellation(t *testing.T) {
	file := excelize.NewFile()
	t.Cleanup(func() { _ = file.Close() })
	if err := file.SetCellValue("Sheet1", "A1", "__title"); err != nil {
		t.Fatal(err)
	}
	workbook, err := file.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		format string
		data   []byte
	}{
		{importexportbiz.RecordImportFormatCSV, []byte("__title\nExample\n")},
		{importexportbiz.RecordImportFormatXLSX, workbook.Bytes()},
	} {
		t.Run(tc.format, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reader := &cancelingImportReader{
				reader: bytes.NewReader(tc.data), cancel: cancel, maxRead: 2, cancelAfter: 1,
			}
			emitted := false
			err := StreamRecordImportFileContext(ctx, tc.format, reader, func(_ int, _ []string) error {
				emitted = true
				return nil
			})
			if !errors.Is(err, context.Canceled) || reader.readCalls != 1 || emitted {
				t.Fatalf("canceled import: err=%v, reads=%d, emitted=%t", err, reader.readCalls, emitted)
			}
		})
	}
}

func TestRecordImportCSVDoesNotEmitRowAfterCanceledRead(t *testing.T) {
	const header = "__title\n"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader := &cancelingImportReader{
		reader: strings.NewReader(header + "Example\n"), cancel: cancel, maxRead: len(header), cancelAfter: 2,
	}
	var emitted []int
	err := StreamRecordImportFileContext(ctx, importexportbiz.RecordImportFormatCSV, reader, func(row int, _ []string) error {
		emitted = append(emitted, row)
		return nil
	})
	if !errors.Is(err, context.Canceled) || !slices.Equal(emitted, []int{1}) {
		t.Fatalf("canceled CSV: err=%v, emitted rows=%v", err, emitted)
	}
}
