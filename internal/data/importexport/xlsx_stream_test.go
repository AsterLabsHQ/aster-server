package importexport

import (
	"encoding/xml"
	"strings"
	"testing"
)

func TestXLSXPercentageFormatSections(t *testing.T) {
	for _, tc := range []struct {
		code string
		want xlsxPercentStyle
	}{
		{"0.00;0.00%", xlsxMixedPercentage},
		{"0.00%;[Red]0.00", xlsxMixedPercentage},
		{"[>=1]0%;[<1]0%;0", xlsxMixedPercentage},
		{"0.00%;[Red]-0.00%;0%;@", xlsxPercentage},
		{`0";%"0;0\%;0_%;"%"@`, xlsxPlainNumber},
		{`0%;0%\;;0%";"`, xlsxPercentage},
		{`0*%;0;0;@%`, xlsxPlainNumber},
	} {
		if got := xlsxPercentageFormat(tc.code); got != tc.want {
			t.Errorf("format %q = %v, want %v", tc.code, got, tc.want)
		}
	}
}

func TestXLSXPercentageCell(t *testing.T) {
	styles := []xlsxPercentStyle{xlsxPlainNumber, xlsxPercentage, xlsxPercentageFormat("0.00;0.00%")}
	for _, tc := range []struct {
		cellType, style, raw, want string
		wantErr                    bool
	}{
		{"n", "0", "0.5", "0.5", false},
		{"n", "1", "0.12345678901234", "12.345678901234%", false},
		{"", "1", "1.25e-1", "12.5%", false},
		{"n", "1", "1E-15", "0.0000000000001%", false},
		{"n", "1", "-0.000", "0%", false},
		{"n", "1", "1e-9999999999", "", true},
		{"n", "2", "0.5", "", true},
		{"str", "2", "0.5", "0.5", false},
		{"n", "2", "", "", false},
	} {
		decoder := xml.NewDecoder(strings.NewReader("<c><v>" + tc.raw + "</v></c>"))
		if _, err := decoder.Token(); err != nil {
			t.Fatal(err)
		}
		got, err := decodeWorksheetCellValue(decoder, tc.cellType, tc.style, nil, styles)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%+v: got %q, %v", tc, got, err)
		}
	}
}
