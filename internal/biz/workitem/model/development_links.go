package model

import (
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

const (
	// DevelopmentLinkLimit is the largest number of development links of one work item.
	DevelopmentLinkLimit = 100

	maxDevelopmentLinkItems      = 20
	maxDevelopmentLinkURLBytes   = 2048
	maxDevelopmentLinkTitleRunes = 300
	maxDisplayCodeBytes          = 100
)

// DevelopmentLinkInput reports a branch, commit or pull request of a code host
// and the work items that it names.
type DevelopmentLinkInput struct {
	Kind         string   `json:"kind"`
	URL          string   `json:"url"`
	Title        string   `json:"title"`
	State        string   `json:"state,omitempty"`
	DisplayCodes []string `json:"displayCodes,omitempty"`
	RecordIDs    []string `json:"recordIds,omitempty"`
}

// DevelopmentLink is a branch, commit or pull request on one work item.
type DevelopmentLink struct {
	ID        string    `json:"id"`
	RecordID  string    `json:"recordId"`
	Kind      string    `json:"kind"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	State     string    `json:"state,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// DevelopmentLinkRejection names a work item as the request did.
type DevelopmentLinkRejection struct {
	DisplayCode string `json:"displayCode,omitempty"`
	RecordID    string `json:"recordId,omitempty"`
	Code        string `json:"code"`
}

// DevelopmentLinkReport holds one link for each accepted work item.
type DevelopmentLinkReport struct {
	Items      []DevelopmentLink          `json:"items"`
	Rejections []DevelopmentLinkRejection `json:"rejections"`
}

func invalidDevelopmentLink(message string) error {
	return errs.Invalid("invalid_development_link", message)
}

// Normalize trims the title and checks everything but the work items.
func (input DevelopmentLinkInput) Normalize() (DevelopmentLinkInput, error) {
	switch input.Kind {
	case "branch", "commit":
		if input.State != "" {
			return input, invalidDevelopmentLink("只有合并请求可以带状态")
		}
	case "pull_request":
		if !slices.Contains([]string{"draft", "open", "merged", "closed"}, input.State) {
			return input, invalidDevelopmentLink("合并请求须带有效的状态")
		}
	default:
		return input, invalidDevelopmentLink("请选择分支、提交或合并请求")
	}
	address, err := url.Parse(input.URL)
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Hostname() == "" ||
		address.User != nil || len(input.URL) > maxDevelopmentLinkURLBytes || strings.ContainsAny(input.URL, " \"<>\\") {
		return input, invalidDevelopmentLink("请提供不含账号的 HTTP 或 HTTPS 地址，最长 2048 字节")
	}
	input.Title = strings.TrimSpace(input.Title)
	if input.Title == "" || !utf8.ValidString(input.Title) || utf8.RuneCountInString(input.Title) > maxDevelopmentLinkTitleRunes ||
		strings.ContainsAny(input.Title, "\x00\r\n") {
		return input, invalidDevelopmentLink("标题须为 1 到 300 个字符，且不能换行")
	}
	named := len(input.DisplayCodes) + len(input.RecordIDs)
	if named == 0 || named > maxDevelopmentLinkItems {
		return input, invalidDevelopmentLink("请指定 1 到 20 个工作项")
	}
	for i, code := range input.DisplayCodes {
		if code == "" || len(code) > maxDisplayCodeBytes || !utf8.ValidString(code) || slices.Contains(input.DisplayCodes[:i], code) {
			return input, invalidDevelopmentLink("工作项编号不能为空或重复")
		}
	}
	for i, id := range input.RecordIDs {
		if !ValidWorkItemID(id) || slices.Contains(input.RecordIDs[:i], id) {
			return input, invalidDevelopmentLink("工作项标识无效或重复")
		}
	}
	return input, nil
}

// ParseDisplayCode splits a code such as REQ-1042. Text in a commit message
// may use lower case. It returns false for text that no work item can have.
func ParseDisplayCode(code string) (prefix string, number int64, ok bool) {
	head, digits, found := strings.Cut(code, "-")
	number, err := strconv.ParseInt(digits, 10, 64)
	if !found || head == "" || err != nil || number < 1 || strconv.FormatInt(number, 10) != digits {
		return "", 0, false
	}
	return strings.ToUpper(head), number, true
}
