package notificationcontract

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

const MaxMetricDigestCellBytes = 128

func WorkItemURL(pattern, projectID, recordID string) string {
	return strings.NewReplacer("{projectId}", url.PathEscape(projectID), "{workItemId}", url.PathEscape(recordID)).Replace(pattern)
}

func TrimMetricDigestText(value string, maxBytes int) string {
	if len(value) <= maxBytes {
		return value
	}
	const ellipsis = "…"
	end := maxBytes - len(ellipsis)
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end] + ellipsis
}

func MetricDigestBaseURL(workItemPattern string) string {
	workItemURL, err := url.Parse(WorkItemURL(workItemPattern, "project", "record"))
	if err != nil || workItemURL == nil {
		return ""
	}
	if workItemURL.Scheme != "https" || workItemURL.Host == "" || len(workItemURL.Host) > 260 {
		return ""
	}
	return "https://" + workItemURL.Host
}
