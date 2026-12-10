package coreclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChannelAPIClientAndTraceparent(t *testing.T) {
	var (
		gotEventPath   string
		gotTraceparent string
		gotOutboxPath  string
		gotAckPath     string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTraceparent = r.Header.Get("traceparent")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/channels/events":
			gotEventPath = r.URL.Path
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/channels/telegram/outbox":
			gotOutboxPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"messages":[{"id":"m1","channel":"telegram","conversation_id":"12345","thread_id":"7","text_markdown":"Готово","actions":[{"id":"approve:1","label":"Утвердить"},{"id":"","label":"Открыть","url":"https://example.com"}]}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/channels/telegram/outbox/m1/ack":
			gotAckPath = r.URL.Path
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	c := New(ts.URL, "tok").WithChannelAPI(true)
	ctx := WithTraceparent(context.Background(), "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")

	if err := c.SendUpdate(ctx, IncomingUpdate{UpdateID: 10, TelegramUserID: 99, ChatID: 12345, Text: "Привет"}); err != nil {
		t.Fatalf("SendUpdate failed: %v", err)
	}
	if gotEventPath != "/internal/v1/channels/events" {
		t.Fatalf("expected channels events path, got %q", gotEventPath)
	}
	if !strings.HasPrefix(gotTraceparent, "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Fatalf("expected propagated traceparent, got %q", gotTraceparent)
	}

	msgs, err := c.FetchOutbox(ctx)
	if err != nil {
		t.Fatalf("FetchOutbox failed: %v", err)
	}
	if gotOutboxPath != "/internal/v1/channels/telegram/outbox" || len(msgs) != 1 {
		t.Fatalf("unexpected outbox result: path=%q len=%d", gotOutboxPath, len(msgs))
	}
	if msgs[0].ChatID != 12345 || msgs[0].MessageThreadID != 7 || msgs[0].Text != "Готово" {
		t.Fatalf("unexpected mapped outbound message: %+v", msgs[0])
	}
	var kb map[string]any
	if err := json.Unmarshal(msgs[0].ReplyMarkup, &kb); err != nil || kb["inline_keyboard"] == nil {
		t.Fatalf("expected rendered inline_keyboard, got %s", string(msgs[0].ReplyMarkup))
	}

	if err := c.AckOutbox(ctx, "m1", true, "", 555); err != nil {
		t.Fatalf("AckOutbox failed: %v", err)
	}
	if gotAckPath != "/internal/v1/channels/telegram/outbox/m1/ack" {
		t.Fatalf("expected channels ack path, got %q", gotAckPath)
	}
}
