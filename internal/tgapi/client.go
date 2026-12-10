package tgapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const DefaultBaseURL = "https://api.telegram.org"

type Update struct {
	UpdateID      int64              `json:"update_id"`
	Message       *Message           `json:"message,omitempty"`
	CallbackQuery *CallbackQuery     `json:"callback_query,omitempty"`
	MyChatMember  *ChatMemberUpdated `json:"my_chat_member,omitempty"`
}

type ChatMemberUpdated struct {
	Chat          Chat       `json:"chat"`
	From          User       `json:"from"`
	NewChatMember ChatMember `json:"new_chat_member"`
}

type ChatMember struct {
	Status string `json:"status"`
}

type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot,omitempty"`
	Username  string `json:"username,omitempty"`
	FirstName string `json:"first_name,omitempty"`
	LastName  string `json:"last_name,omitempty"`
}

type Chat struct {
	ID          int64  `json:"id"`
	Type        string `json:"type,omitempty"`
	Title       string `json:"title,omitempty"`
	Username    string `json:"username,omitempty"`
	Description string `json:"description,omitempty"`
	IsForum     bool   `json:"is_forum,omitempty"`
}

type MessageEntity struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	User   *User  `json:"user,omitempty"`
}

type Message struct {
	MessageID       int64           `json:"message_id"`
	MessageThreadID int64           `json:"message_thread_id,omitempty"`
	From            *User           `json:"from,omitempty"`
	Chat            Chat            `json:"chat"`
	Text            string          `json:"text"`
	Caption         string          `json:"caption,omitempty"`
	Entities        []MessageEntity `json:"entities,omitempty"`
	CaptionEntities []MessageEntity `json:"caption_entities,omitempty"`
	ReplyToMessage  *Message        `json:"reply_to_message,omitempty"`
}

type SendMessageOptions struct {
	ChatID           int64
	MessageThreadID  int64
	ReplyToMessageID int64
	Text             string
	ReplyMarkup      json.RawMessage
}

type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message,omitempty"`
	Data    string   `json:"data"`
}

type Client struct {
	baseURL     string
	token       string
	proxySecret string
	httpClient  *http.Client
	logger      *slog.Logger
}

func (c *Client) WithProxySecret(secret string) *Client {
	c.proxySecret = strings.TrimSpace(secret)
	return c
}

func NewClient(baseURL, token string, logger *slog.Logger) (*Client, error) {
	if strings.TrimSpace(token) == "" {
		return nil, errors.New("telegram bot token is required")
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = DefaultBaseURL
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   strings.TrimSpace(token),
		httpClient: &http.Client{
			Timeout: 45 * time.Second,
		},
		logger: logger,
	}, nil
}

func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	payload := map[string]any{
		"offset":          offset,
		"timeout":         timeoutSec,
		"limit":           50,
		"allowed_updates": []string{"message", "callback_query", "my_chat_member"},
	}
	var resp struct {
		OK     bool     `json:"ok"`
		Result []Update `json:"result"`
	}
	if err := c.call(ctx, "getUpdates", payload, &resp); err != nil {
		return nil, err
	}
	if !resp.OK {
		return nil, errors.New("telegram getUpdates returned ok=false")
	}
	return resp.Result, nil
}

func (c *Client) GetMe(ctx context.Context) (User, error) {
	var resp struct {
		OK     bool `json:"ok"`
		Result User `json:"result"`
	}
	if err := c.call(ctx, "getMe", map[string]any{}, &resp); err != nil {
		return User{}, err
	}
	if !resp.OK {
		return User{}, errors.New("telegram getMe returned ok=false")
	}
	return resp.Result, nil
}

func (c *Client) GetChat(ctx context.Context, chatID int64) (Chat, error) {
	var resp struct {
		OK     bool `json:"ok"`
		Result Chat `json:"result"`
	}
	if err := c.call(ctx, "getChat", map[string]any{"chat_id": chatID}, &resp); err != nil {
		return Chat{}, err
	}
	if !resp.OK {
		return Chat{}, errors.New("telegram getChat returned ok=false")
	}
	return resp.Result, nil
}

func (c *Client) SendChatAction(ctx context.Context, chatID, messageThreadID int64, action string) error {
	payload := map[string]any{
		"chat_id": chatID,
		"action":  action,
	}
	if messageThreadID > 0 {
		payload["message_thread_id"] = messageThreadID
	}
	var resp struct {
		OK bool `json:"ok"`
	}
	return c.call(ctx, "sendChatAction", payload, &resp)
}

func (c *Client) SendMessage(ctx context.Context, opts SendMessageOptions) (int64, error) {
	payload := map[string]any{
		"chat_id":    opts.ChatID,
		"text":       opts.Text,
		"parse_mode": "HTML",
	}
	if opts.MessageThreadID > 0 {
		payload["message_thread_id"] = opts.MessageThreadID
	}
	if opts.ReplyToMessageID > 0 {
		payload["reply_to_message_id"] = opts.ReplyToMessageID
		payload["allow_sending_without_reply"] = true
	}
	if len(opts.ReplyMarkup) > 0 && string(bytes.TrimSpace(opts.ReplyMarkup)) != "{}" && string(bytes.TrimSpace(opts.ReplyMarkup)) != "null" {
		payload["reply_markup"] = opts.ReplyMarkup
	}
	var resp struct {
		OK     bool `json:"ok"`
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	if err := c.call(ctx, "sendMessage", payload, &resp); err != nil {
		// Fallback without parse_mode in case of unexpected HTML entity syntax.
		delete(payload, "parse_mode")
		if retryErr := c.call(ctx, "sendMessage", payload, &resp); retryErr != nil {
			return 0, err
		}
	}
	if !resp.OK {
		return 0, errors.New("telegram sendMessage returned ok=false")
	}
	return resp.Result.MessageID, nil
}

func (c *Client) AnswerCallbackQuery(ctx context.Context, callbackQueryID string) error {
	if callbackQueryID == "" {
		return nil
	}
	var resp struct {
		OK bool `json:"ok"`
	}
	return c.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": callbackQueryID}, &resp)
}

// call invokes a Telegram Bot API method. Logs ONLY the method name (never the token or full URL).
func (c *Client) call(ctx context.Context, method string, body any, dst any) error {
	start := time.Now()
	raw, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", method, err)
	}

	endpoint := fmt.Sprintf("%s/bot%s/%s", c.baseURL, c.token, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("create request %s", method)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.proxySecret != "" {
		req.Header.Set("X-Telegram-Proxy-Secret", c.proxySecret)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logger.WarnContext(ctx, "telegram api call failed",
			slog.String("event", "telegram.api.error"),
			slog.String("method", method),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			slog.String("error_code", "transport_error"),
		)
		return fmt.Errorf("telegram %s transport error", method)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("read %s response", method)
	}
	if resp.StatusCode != http.StatusOK {
		var errResp struct {
			Description string `json:"description"`
		}
		_ = json.Unmarshal(respBody, &errResp)
		c.logger.WarnContext(ctx, "telegram api non-200 status",
			slog.String("event", "telegram.api.error"),
			slog.String("method", method),
			slog.Int("status_code", resp.StatusCode),
			slog.String("tg_description", errResp.Description),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
		)
		return fmt.Errorf("telegram %s status %d: %s", method, resp.StatusCode, errResp.Description)
	}
	if dst != nil {
		if err := json.Unmarshal(respBody, dst); err != nil {
			return fmt.Errorf("decode %s response: %w", method, err)
		}
	}
	return nil
}
