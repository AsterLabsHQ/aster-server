package notification

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"time"
	"unicode"

	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	webhookbiz "github.com/AsterLabsHQ/aster-server/internal/biz/webhook"
	"github.com/AsterLabsHQ/aster-server/internal/data/webhook"
)

type notificationChannelSender struct {
	client *webhook.Client
}

func NewNotificationChannelSender() NotificationChannelSender {
	return notificationChannelSender{client: webhook.NewClient()}
}

func (sender notificationChannelSender) SendNotificationChannel(ctx context.Context, kind, endpoint string, secret []byte,
	deliveryID string, content notificationbiz.NotificationContent,
) webhookbiz.DeliveryResult {
	var status int
	var delay time.Duration
	var err error
	switch kind {
	case notificationChannelWebhook:
		if len(secret) == 0 {
			return webhookbiz.DeliveryResult{FailureReason: "signing_unavailable"}
		}
		message := notificationbiz.NotificationContent{Title: content.Title, Paragraphs: content.Paragraphs, Fields: content.Fields,
			MetricDigest: content.MetricDigest}
		if content.Link != nil {
			message.Link = &NotificationLink{
				ProjectID: content.Link.ProjectID, WorkItemID: content.Link.WorkItemID, URL: content.Link.URL,
			}
		}
		var payload []byte
		payload, err = json.Marshal(message)
		if err != nil {
			return webhookbiz.DeliveryResult{FailureReason: "delivery_error"}
		}
		status, delay, err = sender.client.Send(ctx, endpoint, deliveryID, secret, payload)
	case notificationChannelFeishu:
		if content.MetricDigest != nil {
			title := feishuMetricDigestText(content.Title, 160)
			status, delay, err = sender.client.SendFeishuDigest(ctx, endpoint, secret, title, feishuMetricDigestSections(content.MetricDigest))
			break
		}
		if content.Link == nil || content.Link.URL == "" {
			return webhookbiz.DeliveryResult{FailureReason: "delivery_error"}
		}
		lines := slices.Clone(content.Paragraphs)
		for _, field := range content.Fields {
			lines = append(lines, field.Label+"："+field.Value)
		}
		status, delay, err = sender.client.SendFeishu(ctx, endpoint, secret, content.Title, lines, content.Link.URL)
	default:
		return webhookbiz.DeliveryResult{FailureReason: "delivery_error"}
	}
	result := webhookbiz.DeliveryResult{StatusCode: status, RetryAfter: delay}
	if err != nil {
		var networkError net.Error
		switch {
		case errors.Is(err, webhookbiz.ErrUnsafeEndpoint):
			result.FailureReason = "unsafe_endpoint"
		case errors.Is(err, webhook.ErrProviderRateLimited):
			result.FailureReason = "provider_rate_limited"
		case errors.Is(err, webhook.ErrProviderRejected):
			result.FailureReason = "provider_rejected"
		case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkError) && networkError.Timeout():
			result.FailureReason = "timeout"
		default:
			result.FailureReason = "network_error"
		}
	}
	return result
}

func feishuMetricDigestSections(digest *MetricDigestContent) []webhook.FeishuNotificationSection {
	sections := make([]webhook.FeishuNotificationSection, 0, len(digest.Charts))
	for _, chart := range digest.Charts {
		line := webhook.FeishuNotificationSection{Title: feishuMetricDigestText(chart.Name, 100)}
		if strings.HasPrefix(chart.URL, "https://") {
			line.URL = chart.URL
		}
		if chart.Available {
			capacity := len(chart.Rows) + 2
			rows := make([]string, 0, capacity)
			if len(chart.Rows) == 0 {
				rows = append(rows, "无数据")
			} else {
				rows = append(rows, strings.Join(chart.Columns, " | "))
			}
			for _, row := range chart.Rows {
				cells := make([]string, len(row))
				for i, cell := range row {
					if cell != nil {
						cells[i] = feishuMetricDigestText(*cell, notificationmodel.MaxMetricDigestCellBytes)
					}
				}
				rows = append(rows, strings.Join(cells, " | "))
			}
			if chart.Truncated {
				rows = append(rows, "…")
			}
			// Quotes and backslashes can double in JSON. Leave room within Feishu's
			// 20 KiB message limit for ten sections and their separate links.
			line.Text = notificationmodel.TrimMetricDigestText(strings.Join(rows, "\n"), 440)
		}
		sections = append(sections, line)
	}
	return sections
}

func feishuMetricDigestText(value string, maxBytes int) string {
	plain := strings.Map(func(char rune) rune {
		if unicode.IsControl(char) {
			return ' '
		}
		return char
	}, value)
	return notificationmodel.TrimMetricDigestText(plain, maxBytes)
}
