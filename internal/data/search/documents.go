package search

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mozillazg/go-pinyin"
	"github.com/yuin/goldmark"
	"golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"

	searchmodel "github.com/AsterLabsHQ/aster-server/internal/biz/search/model"
	searchtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/search"
)

const maxSearchDocumentRunes = 4096

type searchDocumentKey struct {
	tenantID, projectID, objectKind, objectID string
	fragmentKind, fragmentID                  string
}

type searchDocumentWrite struct {
	key  searchDocumentKey
	raw  string
	rich bool
}

type documentWriter struct{}

var _ searchtx.Writer = documentWriter{}

func (documentWriter) WriteCatalogTitle(ctx context.Context, tx *sql.Tx, tenantID, projectID, kind, id, title string) error {
	return writeCatalogSearchTitle(ctx, tx, tenantID, projectID, kind, id, title)
}

func (documentWriter) SyncRecordText(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	record searchmodel.RecordTextInput, titleChanged bool, fieldIDs []string,
) error {
	return syncRecordSearchText(ctx, tx, tenantID, projectID, record, titleChanged, fieldIDs)
}

func (documentWriter) SyncRecordComment(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	comment searchmodel.RecordCommentInput,
) error {
	return syncRecordCommentSearchDocument(ctx, tx, tenantID, projectID, comment)
}

func (documentWriter) RemoveRecordDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	recordIDs []string,
) error {
	return removeRecordSearchDocuments(ctx, tx, tenantID, projectID, recordIDs)
}

func (documentWriter) SyncRecordDocumentsBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	recordIDs []string,
) error {
	return syncRecordSearchDocumentsBatch(ctx, tx, tenantID, projectID, recordIDs)
}

func (documentWriter) SeedDemoRecordDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error {
	return seedDemoRecordSearchDocuments(ctx, tx, tenantID, projectID)
}

func (documentWriter) SeedDemoCatalogDocuments(ctx context.Context, tx *sql.Tx, tenantID, projectID string) error {
	return seedDemoCatalogSearchDocuments(ctx, tx, tenantID, projectID)
}

func upsertSearchDocument(ctx context.Context, tx *sql.Tx, key searchDocumentKey, raw string, rich bool) error {
	return upsertSearchDocuments(ctx, tx, []searchDocumentWrite{{key: key, raw: raw, rich: rich}})
}

func upsertSearchDocuments(ctx context.Context, tx *sql.Tx, documents []searchDocumentWrite) error {
	if len(documents) == 0 {
		return nil
	}
	var columns [9][]string
	for index := range columns {
		columns[index] = make([]string, 0, len(documents))
	}
	for _, document := range documents {
		content, err := searchDocumentContent(document.raw, document.rich)
		if err != nil {
			return err
		}
		var full, initials string
		if document.key.fragmentKind == "title" {
			full, initials = searchTitlePinyin(content)
		}
		key := document.key
		row := [9]string{key.tenantID, key.projectID, key.objectKind, key.objectID, key.fragmentKind, key.fragmentID, content, full, initials}
		for index, value := range row {
			columns[index] = append(columns[index], value)
		}
	}
	_, err := tx.ExecContext(ctx, `WITH incoming AS (
		SELECT tenant_id,NULLIF(project_id,'') AS project_id,object_kind,object_id,fragment_kind,fragment_id,content,pinyin,initials
		FROM unnest($1::text[],$2::text[],$3::text[],$4::text[],$5::text[],$6::text[],$7::text[],$8::text[],$9::text[])
			AS document(tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id,content,pinyin,initials)
	), removed AS (
		DELETE FROM search_documents existing USING incoming
		WHERE incoming.content=''
			AND (existing.tenant_id,existing.object_kind,existing.object_id,existing.fragment_kind,existing.fragment_id)
				=(incoming.tenant_id,incoming.object_kind,incoming.object_id,incoming.fragment_kind,incoming.fragment_id)
			AND existing.project_id IS NOT DISTINCT FROM incoming.project_id
	)
	INSERT INTO search_documents AS existing (tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id,content,pinyin,initials)
	SELECT tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id,content,pinyin,initials
	FROM incoming WHERE content<>''
	ON CONFLICT (tenant_id,project_id,object_kind,object_id,fragment_kind,fragment_id) DO UPDATE
	SET content=excluded.content,pinyin=excluded.pinyin,initials=excluded.initials
	WHERE (existing.content,existing.pinyin,existing.initials) IS DISTINCT FROM (excluded.content,excluded.pinyin,excluded.initials)`,
		columns[0], columns[1], columns[2], columns[3], columns[4], columns[5], columns[6], columns[7], columns[8])
	return err
}

func searchDocumentContent(raw string, rich bool) (string, error) {
	if rich {
		var rendered bytes.Buffer
		if err := goldmark.Convert([]byte(raw), &rendered); err != nil {
			return "", err
		}
		var plain strings.Builder
		tokens := html.NewTokenizer(&rendered)
		for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
			switch kind {
			case html.TextToken:
				plain.Write(tokens.Text())
			case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
				tag, _ := tokens.TagName()
				switch string(tag) {
				case "hr", "br", "p", "li", "pre", "td", "th", "h1", "h2", "h3", "h4", "h5", "h6":
					plain.WriteByte(' ')
				case "img":
					for name, value, more := tokens.TagAttr(); name != nil; name, value, more = tokens.TagAttr() {
						if string(name) == "alt" {
							plain.Write(value)
							break
						}
						if !more {
							break
						}
					}
				}
			}
		}
		raw = plain.String()
	}
	content := normalizeSearchText(raw)
	count := 0
	for index := range content {
		if count == maxSearchDocumentRunes {
			return strings.TrimSpace(content[:index]), nil
		}
		count++
	}
	return content, nil
}

func normalizeSearchText(value string) string {
	normalized := strings.ToLower(norm.NFKC.String(value))
	return strings.Join(strings.FieldsFunc(normalized, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
}

func searchTitlePinyin(title string) (string, string) {
	full, initials := searchTitlePhonetics(title, false)
	return full.value, initials.value
}

type searchPhoneticText struct {
	value     string
	positions []int
}

func searchTitlePhonetics(title string, positions bool) (searchPhoneticText, searchPhoneticText) {
	var full, initials searchPhoneticText
	if !strings.ContainsFunc(title, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return full, initials
	}
	var fullText, initialsText strings.Builder
	args := pinyin.NewArgs()
	inWord := false
	sourceIndex := 0
	for _, r := range title {
		if chars := pinyin.SinglePinyin(r, args); len(chars) != 0 && chars[0] != "" {
			syllable := chars[0]
			fullText.WriteString(syllable)
			first, _ := utf8.DecodeRuneInString(syllable)
			initialsText.WriteRune(first)
			if positions {
				for range syllable {
					full.positions = append(full.positions, sourceIndex)
				}
				initials.positions = append(initials.positions, sourceIndex)
			}
			inWord = false
		} else if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			fullText.WriteRune(r)
			if positions {
				full.positions = append(full.positions, sourceIndex)
			}
			if !inWord {
				initialsText.WriteRune(r)
				if positions {
					initials.positions = append(initials.positions, sourceIndex)
				}
			}
			inWord = true
		} else {
			inWord = false
		}
		sourceIndex++
	}
	full.value, initials.value = fullText.String(), initialsText.String()
	return full, initials
}
