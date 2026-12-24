package search

import (
	"context"
	"database/sql"
	"regexp"
	"strconv"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// People refer to work items by codes such as STORY-42. A query with this form
// also matches the codes that start with it. These matches come before all text
// matches, the full code first, and the text tiers leave them out.
const (
	scoreRecordCode     = 6
	scoreFullRecordCode = 7

	sqlRecordDisplayCode = `COALESCE((
				SELECT series.prefix || '-' || r.record_number::text
				FROM project_record_number_series series
				WHERE (series.tenant_id,series.project_id,series.id)=(r.tenant_id,r.project_id,r.number_series_id)
			),'')`

	// Numbers that start with the given digits form one range for each length,
	// so the unique index on record numbers finds them.
	sqlRecordCodeHead = `, grouped_hits AS (
		SELECT r.project_id,6 AS base_score,true AS direct,
			array_agg(r.id) AS record_ids,
			array_agg(r.id) FILTER (WHERE r.record_number=`
	sqlRecordCodeSource = `::bigint) AS exact_ids
		FROM project_record_number_series series
		JOIN unnest(`
	sqlRecordCodeJoin = `::bigint[]) AS digits(low,high) ON digits.low<series.next_number
		JOIN records r ON (r.tenant_id,r.project_id,r.number_series_id)=(series.tenant_id,series.project_id,series.id)
			AND r.record_number BETWEEN digits.low AND digits.high
		WHERE series.tenant_id=$1 AND series.project_id=ANY(`

	sqlSuggestRecordCode = sqlRecordCodeHead + `$7` + sqlRecordCodeSource + `$8::bigint[],$9` + sqlRecordCodeJoin +
		`$5::text[]) AND series.prefix=$6
		GROUP BY r.project_id
	)`
	sqlSearchRecordCodeMember = sqlRecordCodeHead + `$28` + sqlRecordCodeSource + `$29::bigint[],$30` + sqlRecordCodeJoin +
		`$23::text[]) AND series.prefix=$27
		GROUP BY r.project_id
	)`
	sqlSearchRecordCodeApp = sqlRecordCodeHead + `$27` + sqlRecordCodeSource + `$28::bigint[],$29` + sqlRecordCodeJoin +
		`$23::text[]) AND series.prefix=$26
		GROUP BY r.project_id
	)`
)

var recordCodePattern = regexp.MustCompile(`^([a-z][a-z0-9]{0,11})-([1-9][0-9]{0,17})$`)

type recordCode struct {
	prefix string
	number int64
	// The numbers that start with the digits of number.
	lows, highs []int64
}

// parseRecordCode reads a normalized query. The result is nil for other texts.
func parseRecordCode(query string) *recordCode {
	match := recordCodePattern.FindStringSubmatch(query)
	if match == nil {
		return nil
	}
	number, err := strconv.ParseInt(match[2], 10, 64)
	if err != nil {
		return nil
	}
	code := &recordCode{prefix: strings.ToUpper(match[1]), number: number}
	low, width := number, int64(1)
	for digits := len(match[2]); digits <= 18; digits++ {
		code.lows, code.highs = append(code.lows, low), append(code.highs, low+width-1)
		low, width = low*10, width*10
	}
	return code
}

// pattern is the LIKE pattern by which the text tiers leave out the matches of
// this code. It is empty without a code.
func (code *recordCode) pattern() string {
	if code == nil {
		return ""
	}
	return code.prefix + "-" + strconv.FormatInt(code.number, 10) + "%"
}

func execRecordCodeSuggest(
	ctx context.Context, tx *sql.Tx, application bool, tenantID, actorID string, limit int,
	projectIDs []string, code *recordCode,
) ([]byte, error) {
	var raw []byte
	args := []any{tenantID, actorID, limit, "", projectIDs, code.prefix, code.number, code.lows, code.highs}
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
		err := tx.QueryRowContext(ctx, sqlScopesAppUnfiltered+sqlSuggestRecordCode+
			sqlSuggestBatchPrefix+typeVis+sqlSuggestBatchMid+fieldTime+sqlSuggestFooter, args...).Scan(&raw)
		return raw, err
	}
	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
	err := tx.QueryRowContext(ctx, sqlScopesMemberUnfiltered+sqlSuggestRecordCode+
		sqlSuggestBatchPrefix+typeVis+sqlSuggestBatchMid+fieldTime+sqlSuggestFooter, args...).Scan(&raw)
	return raw, err
}

// execRecordCodePage returns the capped number of matches and one page of them.
// base holds the shared page parameters with an empty code pattern.
func execRecordCodePage(
	ctx context.Context, tx *sql.Tx, application bool, base []any,
	projectIDs []string, allowDesc, allowComment bool, contains string, code *recordCode,
) (int, []byte, error) {
	var total int
	var raw []byte
	if application {
		typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Ref("''::text"))
		fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("rec.admin"))
		descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Ref("''::text"), authzsql.Ref("page.admin"))
		err := tx.QueryRowContext(ctx, sqlScopesAppFiltered+sqlSearchRecordCodeApp+
			sqlSearchTitleBatchPrefix+typeVis+sqlSearchTitleMatMid+fieldTime+sqlSearchTitleMatSuffix+
			sqlSearchTitleMultiMatPrefix+sqlSearchTitleMultiAppDescMid+descRead+sqlSearchTitleMultiAppSuffix,
			append(base, projectIDs, allowDesc, contains, code.prefix, code.number, code.lows, code.highs)...).Scan(&total, &raw)
		return total, raw, err
	}
	typeVis := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("visible_type"), authzsql.Param(2))
	fieldTime := authzsql.FieldReadable(authzsql.Table("rec"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("rec.admin"))
	descRead := authzsql.FieldReadable(authzsql.Table("r"), authzsql.Table("field"), authzsql.Param(2), authzsql.Ref("page.admin"))
	err := tx.QueryRowContext(ctx, sqlScopesMemberFiltered+sqlSearchRecordCodeMember+
		sqlSearchTitleBatchPrefix+typeVis+sqlSearchTitleMatMid+fieldTime+sqlSearchTitleMatSuffix+
		sqlSearchTitleMultiMatPrefix+sqlSearchTitleMultiMemberDescMid+descRead+sqlSearchTitleMultiMemberCommentSuffix,
		append(base, projectIDs, allowDesc, allowComment, contains, code.prefix, code.number, code.lows, code.highs)...).Scan(&total, &raw)
	return total, raw, err
}
