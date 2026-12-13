package model

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

const (
	maxBusinessLines     = 2000
	MaxBusinessLineDepth = 32
)

var businessLineIdentifier = validate.ConfigIdentifierPattern

type BusinessLineDefinition struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ParentID   string `json:"parentId,omitempty"`
	Position   int    `json:"position"`
	Active     bool   `json:"active"`
	RoutingKey string `json:"routingKey,omitempty"`
}

type BusinessLine struct {
	BusinessLineDefinition
	EffectiveActive bool `json:"effectiveActive"`
}

type BusinessLineDirectory struct {
	Revision int64          `json:"revision"`
	Items    []BusinessLine `json:"items"`
}

// ProjectBusinessLineTree validates a directory and projects it in parent-first order.
func ProjectBusinessLineTree(definitions []BusinessLineDefinition) ([]BusinessLine, error) {
	if len(definitions) > maxBusinessLines {
		return nil, invalidBusinessLineDirectory("一个空间最多配置 2000 条业务线")
	}
	children := make(map[string][]BusinessLineDefinition)
	ids := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		definition.Name = strings.TrimSpace(definition.Name)
		if !businessLineIdentifier.MatchString(definition.ID) || ids[definition.ID] || !validBusinessLineName(definition.Name) ||
			definition.Position < 0 || definition.Position > 1000000 {
			return nil, invalidBusinessLineDirectory("业务线须有唯一有效的标识、名称及排序值")
		}
		if definition.RoutingKey != "" && !businessLineIdentifier.MatchString(definition.RoutingKey) {
			return nil, invalidBusinessLineDirectory("业务线规则键须使用有效的标识")
		}
		ids[definition.ID] = true
		children[definition.ParentID] = append(children[definition.ParentID], definition)
	}
	for parentID, siblings := range children {
		if parentID != "" && !ids[parentID] {
			return nil, invalidBusinessLineDirectory("业务线上级须属于当前目录")
		}
		slices.SortFunc(siblings, func(a, b BusinessLineDefinition) int {
			return cmp.Or(cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
		})
	}
	result := make([]BusinessLine, 0, len(definitions))
	var appendChildren func(string, bool, int) error
	appendChildren = func(parentID string, parentActive bool, depth int) error {
		if len(children[parentID]) != 0 && depth > MaxBusinessLineDepth {
			return invalidBusinessLineDirectory("业务线最多嵌套 32 层")
		}
		for _, child := range children[parentID] {
			active := parentActive && child.Active
			result = append(result, BusinessLine{BusinessLineDefinition: child, EffectiveActive: active})
			if err := appendChildren(child.ID, active, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := appendChildren("", true, 1); err != nil {
		return nil, err
	}
	if len(result) != len(definitions) {
		return nil, invalidBusinessLineDirectory("业务线上级关系不能成环")
	}
	return result, nil
}

func invalidBusinessLineDirectory(message string) error {
	return errs.Invalid("invalid_business_line_directory", message)
}

func validBusinessLineName(name string) bool {
	return name != "" && !strings.ContainsRune(name, 0) && utf8.RuneCountInString(name) <= 120
}
