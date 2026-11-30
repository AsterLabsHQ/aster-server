package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"
)

var (
	ErrProviderRejected    = errors.New("webhook provider rejected the message")
	ErrProviderRateLimited = errors.New("webhook provider rate limited the message")
)

type feishuPostElement struct {
	Tag  string `json:"tag"`
	Text string `json:"text"`
	Href string `json:"href,omitempty"`
}

type feishuPostLocale struct {
	Title   string                `json:"title"`
	Content [][]feishuPostElement `json:"content"`
}

type feishuPostMessage struct {
	MessageType string                                 `json:"msg_type"`
	Timestamp   string                                 `json:"timestamp,omitempty"`
	Sign        string                                 `json:"sign,omitempty"`
	Content     map[string]map[string]feishuPostLocale `json:"content"`
}

// SendFeishu sends a rich-text custom bot message. The only structured link is
// the work item URL and all caller-provided lines use plain-text elements.
func (c *Client) SendFeishu(ctx context.Context, endpoint string, secret []byte, title string, lines []string,
	workItemURL string,
) (int, time.Duration, error) {
	content := make([][]feishuPostElement, 0, len(lines)+1)
	for _, line := range lines {
		content = append(content, []feishuPostElement{{Tag: "text", Text: line}})
	}
	content = append(content, []feishuPostElement{{Tag: "a", Text: "查看工作项", Href: workItemURL}})
	message := feishuPostMessage{
		MessageType: "post",
		Content: map[string]map[string]feishuPostLocale{
			"post": {"zh_cn": {Title: title, Content: content}},
		},
	}
	if len(secret) > 0 {
		message.Timestamp = strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(message.Timestamp+"\n"+string(secret)))
		message.Sign = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	payload, err := json.Marshal(message)
	if err != nil {
		return 0, 0, err
	}
	const maxBotRequest = 20 * 1024
	if len(payload) > maxBotRequest {
		return 0, 0, ErrProviderRejected
	}
	response, err := c.postJSON(ctx, endpoint, payload, nil)
	if err != nil {
		return 0, 0, err
	}
	defer response.Body.Close()
	status := response.StatusCode
	delay := retryAfter(response.Header.Get("Retry-After"), time.Now())
	if status < 200 || status >= 300 {
		return status, delay, nil
	}
	const maxBotResponse = 4096
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBotResponse+1))
	if err != nil {
		return status, delay, err
	}
	var result struct {
		Code *int `json:"code"`
	}
	if len(body) > maxBotResponse || json.Unmarshal(body, &result) != nil || result.Code == nil {
		return status, delay, ErrProviderRejected
	}
	switch *result.Code {
	case 0:
		return status, delay, nil
	case 11232: // Custom bot message frequency limit.
		return status, delay, ErrProviderRateLimited
	default:
		return status, delay, ErrProviderRejected
	}
}
