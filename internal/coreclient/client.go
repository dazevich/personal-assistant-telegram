package coreclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type traceparentKey struct{}

// WithTraceparent attaches a W3C traceparent header value to the context for propagation to assistant-api.
func WithTraceparent(ctx context.Context, traceparent string) context.Context {
	return context.WithValue(ctx, traceparentKey{}, strings.TrimSpace(traceparent))
}

// NewTraceparent generates a valid W3C Trace Context traceparent header (version 00, sampled flag 01).
func NewTraceparent() string {
	var tid [16]byte
	var sid [8]byte
	_, _ = rand.Read(tid[:])
	_, _ = rand.Read(sid[:])
	return fmt.Sprintf("00-%s-%s-01", hex.EncodeToString(tid[:]), hex.EncodeToString(sid[:]))
}

type IncomingUpdate struct {
	UpdateID         int64  `json:"update_id"`
	TelegramUserID   int64  `json:"telegram_user_id"`
	ChatID           int64  `json:"chat_id"`
	ChatType         string `json:"chat_type,omitempty"`
	ChatTitle        string `json:"chat_title,omitempty"`
	ChatUsername     string `json:"chat_username,omitempty"`
	ChatDescription  string `json:"chat_description,omitempty"`
	ChatIsForum      bool   `json:"chat_is_forum,omitempty"`
	MessageID        int64  `json:"message_id,omitempty"`
	MessageThreadID  int64  `json:"message_thread_id,omitempty"`
	ReplyToMessageID int64  `json:"reply_to_message_id,omitempty"`
	ReplyToText      string `json:"reply_to_text,omitempty"`
	ReplyToSender    string `json:"reply_to_sender,omitempty"`
	SenderName       string `json:"sender_name,omitempty"`
	SenderUsername   string `json:"sender_username,omitempty"`
	BotStatus        string `json:"bot_status,omitempty"`
	EventType        string `json:"event_type,omitempty"`
	Text             string `json:"text,omitempty"`
	CallbackData     string `json:"callback_data,omitempty"`
}

type OutboundMessage struct {
	ID               string          `json:"id"`
	ChatID           int64           `json:"chat_id"`
	MessageThreadID  int64           `json:"message_thread_id,omitempty"`
	ReplyToMessageID int64           `json:"reply_to_message_id,omitempty"`
	Text             string          `json:"text"`
	ReplyMarkup      json.RawMessage `json:"reply_markup,omitempty"`
}

type channelEventPayload struct {
	Channel          string            `json:"channel"`
	ExternalEventID  string            `json:"external_event_id"`
	ExternalUserID   string            `json:"external_user_id"`
	SenderName       string            `json:"sender_name,omitempty"`
	SenderUsername   string            `json:"sender_username,omitempty"`
	ConversationID   string            `json:"conversation_id"`
	ConversationType string            `json:"conversation_type,omitempty"`
	ConversationName string            `json:"conversation_name,omitempty"`
	ThreadID         string            `json:"thread_id,omitempty"`
	MessageID        string            `json:"message_id,omitempty"`
	ReplyToID        string            `json:"reply_to_id,omitempty"`
	ReplyToText      string            `json:"reply_to_text,omitempty"`
	ReplyToSender    string            `json:"reply_to_sender,omitempty"`
	EventType        string            `json:"event_type,omitempty"`
	Text             string            `json:"text,omitempty"`
	ActionID         string            `json:"action_id,omitempty"`
	Metadata         map[string]string `json:"metadata,omitempty"`
}

type channelAction struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Style string `json:"style,omitempty"`
	URL   string `json:"url,omitempty"`
}

type channelOutboundPayload struct {
	ID             string          `json:"id"`
	Channel        string          `json:"channel"`
	ConversationID string          `json:"conversation_id"`
	ThreadID       string          `json:"thread_id,omitempty"`
	ReplyToID      string          `json:"reply_to_id,omitempty"`
	TextMarkdown   string          `json:"text_markdown"`
	Actions        []channelAction `json:"actions,omitempty"`
}

type Client struct {
	baseURL       string
	token         string
	useChannelAPI bool
	httpClient    *http.Client
}

func New(baseURL, internalToken string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   strings.TrimSpace(internalToken),
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

// WithChannelAPI switches the client to the channel-agnostic /internal/v1/channels/* endpoints.
func (c *Client) WithChannelAPI(enabled bool) *Client {
	c.useChannelAPI = enabled
	return c
}

func (c *Client) applyHeaders(ctx context.Context, req *http.Request, hasBody bool) {
	req.Header.Set("Authorization", "Bearer "+c.token)
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
	tp, _ := ctx.Value(traceparentKey{}).(string)
	if tp == "" {
		tp = NewTraceparent()
	}
	req.Header.Set("traceparent", tp)
}

func (c *Client) SendUpdate(ctx context.Context, upd IncomingUpdate) error {
	var (
		endpoint string
		payload  any
	)
	if c.useChannelAPI {
		endpoint = c.baseURL + "/internal/v1/channels/events"
		payload = mapIncomingToChannelEvent(upd)
	} else {
		endpoint = c.baseURL + "/internal/v1/telegram/updates"
		payload = upd
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	c.applyHeaders(ctx, req, true)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("core update status %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) FetchOutbox(ctx context.Context) ([]OutboundMessage, error) {
	endpoint := c.baseURL + "/internal/v1/telegram/outbox"
	if c.useChannelAPI {
		endpoint = c.baseURL + "/internal/v1/channels/telegram/outbox"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	c.applyHeaders(ctx, req, false)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("core outbox status %d", resp.StatusCode)
	}

	if !c.useChannelAPI {
		var parsed struct {
			Messages []OutboundMessage `json:"messages"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&parsed); err != nil {
			return nil, err
		}
		return parsed.Messages, nil
	}

	var parsed struct {
		Messages []channelOutboundPayload `json:"messages"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	out := make([]OutboundMessage, 0, len(parsed.Messages))
	for _, m := range parsed.Messages {
		out = append(out, mapChannelOutboundToTelegram(m))
	}
	return out, nil
}

func (c *Client) AckOutbox(ctx context.Context, msgID string, success bool, errCode string, sentTelegramMsgID int64) error {
	var (
		endpoint string
		body     map[string]any
	)
	if c.useChannelAPI {
		endpoint = c.baseURL + "/internal/v1/channels/telegram/outbox/" + msgID + "/ack"
		extID := ""
		if sentTelegramMsgID > 0 {
			extID = strconv.FormatInt(sentTelegramMsgID, 10)
		}
		body = map[string]any{
			"success":             success,
			"error_code":          errCode,
			"external_message_id": extID,
		}
	} else {
		endpoint = c.baseURL + "/internal/v1/telegram/outbox/" + msgID + "/ack"
		body = map[string]any{
			"success":             success,
			"error_code":          errCode,
			"telegram_message_id": sentTelegramMsgID,
		}
	}

	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	c.applyHeaders(ctx, req, true)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("core outbox ack status %d", resp.StatusCode)
	}
	return nil
}

func mapIncomingToChannelEvent(upd IncomingUpdate) channelEventPayload {
	ev := channelEventPayload{
		Channel:          "telegram",
		ExternalEventID:  strconv.FormatInt(upd.UpdateID, 10),
		ExternalUserID:   strconv.FormatInt(upd.TelegramUserID, 10),
		SenderName:       upd.SenderName,
		SenderUsername:   upd.SenderUsername,
		ConversationID:   strconv.FormatInt(upd.ChatID, 10),
		ConversationType: upd.ChatType,
		ConversationName: upd.ChatTitle,
		ReplyToText:      upd.ReplyToText,
		ReplyToSender:    upd.ReplyToSender,
		EventType:        upd.EventType,
		Text:             upd.Text,
		ActionID:         upd.CallbackData,
	}
	if upd.MessageID > 0 {
		ev.MessageID = strconv.FormatInt(upd.MessageID, 10)
	}
	if upd.MessageThreadID > 0 {
		ev.ThreadID = strconv.FormatInt(upd.MessageThreadID, 10)
	}
	if upd.ReplyToMessageID > 0 {
		ev.ReplyToID = strconv.FormatInt(upd.ReplyToMessageID, 10)
	}
	meta := map[string]string{}
	if upd.ChatUsername != "" {
		meta["chat_username"] = upd.ChatUsername
	}
	if upd.ChatDescription != "" {
		meta["chat_description"] = upd.ChatDescription
	}
	if upd.ChatIsForum {
		meta["chat_is_forum"] = "true"
	}
	if upd.BotStatus != "" {
		meta["bot_status"] = upd.BotStatus
	}
	if len(meta) > 0 {
		ev.Metadata = meta
	}
	return ev
}

func mapChannelOutboundToTelegram(m channelOutboundPayload) OutboundMessage {
	chatID, _ := strconv.ParseInt(m.ConversationID, 10, 64)
	threadID, _ := strconv.ParseInt(m.ThreadID, 10, 64)
	replyToID, _ := strconv.ParseInt(m.ReplyToID, 10, 64)

	out := OutboundMessage{
		ID:               m.ID,
		ChatID:           chatID,
		MessageThreadID:  threadID,
		ReplyToMessageID: replyToID,
		Text:             m.TextMarkdown,
	}
	if len(m.Actions) > 0 {
		type tgBtn struct {
			Text         string `json:"text"`
			CallbackData string `json:"callback_data,omitempty"`
			URL          string `json:"url,omitempty"`
		}
		var rows [][]tgBtn
		for _, a := range m.Actions {
			btn := tgBtn{Text: a.Label}
			if a.URL != "" {
				btn.URL = a.URL
			} else {
				btn.CallbackData = a.ID
			}
			rows = append(rows, []tgBtn{btn})
		}
		if raw, err := json.Marshal(map[string]any{"inline_keyboard": rows}); err == nil {
			out.ReplyMarkup = raw
		}
	}
	return out
}
