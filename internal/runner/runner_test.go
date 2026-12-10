package runner_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"personal-assistant/telegram-bot/internal/coreclient"
	"personal-assistant/telegram-bot/internal/runner"
	"personal-assistant/telegram-bot/internal/tgapi"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func TestRunnerOffsetSafetyOutboxAndSafeLogs(t *testing.T) {
	const secretToken = "999999:SUPER_SECRET_BOT_TOKEN_NEVER_LOG"
	var logBuf syncBuffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	var (
		sentMessages atomic.Int32
		ackedOutbox  atomic.Int32
		coreFailMode atomic.Bool
	)

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": []map[string]any{
					{
						"update_id": 500,
						"message": map[string]any{
							"message_id": 1,
							"from":       map[string]any{"id": 42},
							"chat":       map[string]any{"id": 42},
							"text":       "Привет",
						},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/sendChatAction"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": true})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			sentMessages.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 10}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer tgSrv.Close()

	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-internal" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/telegram/updates":
			if coreFailMode.Load() {
				http.Error(w, "db down", http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"accepted": true})
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/telegram/outbox":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"messages": []map[string]any{
					{"id": "msg-1", "chat_id": 42, "text": "Черновик готов"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/telegram/outbox/msg-1/ack":
			ackedOutbox.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer coreSrv.Close()

	tgClient, err := tgapi.NewClient(tgSrv.URL, secretToken, logger)
	if err != nil {
		t.Fatalf("new tg client: %v", err)
	}
	core := coreclient.New(coreSrv.URL, "test-internal")
	r := runner.New(tgClient, core, 1, 100*time.Millisecond, logger)

	// 1. If core fails, offset MUST NOT advance.
	coreFailMode.Store(true)
	if err := r.PollOnce(context.Background()); err == nil {
		t.Fatalf("expected error when core fails")
	}
	if r.Offset() != 0 {
		t.Fatalf("offset must remain 0 on core failure, got %d", r.Offset())
	}

	// 2. When core succeeds, offset advances to 501.
	coreFailMode.Store(false)
	if err := r.PollOnce(context.Background()); err != nil {
		t.Fatalf("poll once failed: %v", err)
	}
	if r.Offset() != 501 {
		t.Fatalf("expected offset 501, got %d", r.Offset())
	}

	// 3. Outbox delivery sends message and acks core.
	if err := r.DeliverOutboxOnce(context.Background()); err != nil {
		t.Fatalf("deliver outbox failed: %v", err)
	}
	if sentMessages.Load() != 1 || ackedOutbox.Load() != 1 {
		t.Fatalf("expected 1 sent and 1 acked, got sent=%d acked=%d", sentMessages.Load(), ackedOutbox.Load())
	}

	// 4. Secret bot token must NEVER appear in logs.
	if strings.Contains(logBuf.String(), secretToken) {
		t.Fatalf("secret telegram bot token leaked into logs!")
	}
}

func TestRunnerGroupTopicsMentionAndReply(t *testing.T) {
	var (
		forwarded   []coreclient.IncomingUpdate
		sentPayload map[string]any
		ackedMsgID  int64
	)

	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getMe"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": map[string]any{"id": 777, "is_bot": true, "username": "assist_bot"},
			})
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": []map[string]any{
					{
						// Ordinary group chatter without mention or reply -> MUST be forwarded as group_passive for context buffering (FR-26).
						"update_id": 601,
						"message": map[string]any{
							"message_id":        10,
							"message_thread_id": 55,
							"from":              map[string]any{"id": 1001, "first_name": "Иван"},
							"chat":              map[string]any{"id": -100123456, "type": "supergroup", "title": "Команда", "is_forum": true},
							"text":              "Нужно добавить экспорт отчёта в CSV",
						},
					},
					{
						// Mention @assist_bot in forum topic 55 -> MUST be forwarded with @assist_bot stripped.
						"update_id": 602,
						"message": map[string]any{
							"message_id":        11,
							"message_thread_id": 55,
							"from":              map[string]any{"id": 1001},
							"chat":              map[string]any{"id": -100123456, "type": "supergroup", "is_forum": true},
							"text":              "@assist_bot Можно ли добавить достижение за год?",
						},
					},
					{
						// Reply to bot's own message (id=900) in topic 55 -> MUST be forwarded with reply_to_message_id=900.
						"update_id": 603,
						"message": map[string]any{
							"message_id":        12,
							"message_thread_id": 55,
							"from":              map[string]any{"id": 1002},
							"chat":              map[string]any{"id": -100123456, "type": "supergroup", "is_forum": true},
							"text":              "Начислять при входе в игру",
							"reply_to_message": map[string]any{
								"message_id": 900,
								"from":       map[string]any{"id": 777, "is_bot": true},
								"chat":       map[string]any{"id": -100123456, "type": "supergroup"},
							},
						},
					},
					{
						// Caption mention in a photo/file message -> MUST be forwarded.
						"update_id": 604,
						"message": map[string]any{
							"message_id":        13,
							"message_thread_id": 55,
							"from":              map[string]any{"id": 1001},
							"chat":              map[string]any{"id": -100123456, "type": "supergroup", "is_forum": true},
							"caption":           "@assist_bot Посмотри этот макет",
						},
					},
					{
						// Bare @assist_bot tag -> forwarded with empty text so assistant-core can pull recent group buffer (FR-26).
						"update_id": 605,
						"message": map[string]any{
							"message_id":        14,
							"message_thread_id": 55,
							"from":              map[string]any{"id": 1001},
							"chat":              map[string]any{"id": -100123456, "type": "supergroup", "title": "Команда", "is_forum": true},
							"text":              "@assist_bot",
						},
					},
					{
						// Bot added to a group -> forwarded as my_chat_member with metadata (FR-26).
						"update_id": 606,
						"my_chat_member": map[string]any{
							"chat":            map[string]any{"id": -100777888, "type": "supergroup", "title": "Стейкхолдеры", "username": "stakeholders_chat"},
							"from":            map[string]any{"id": 1001, "first_name": "Иван"},
							"new_chat_member": map[string]any{"status": "member"},
						},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/sendChatAction"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": true})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			_ = json.NewDecoder(r.Body).Decode(&sentPayload)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":     true,
				"result": map[string]any{"message_id": 901},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer tgSrv.Close()

	coreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/telegram/updates":
			var upd coreclient.IncomingUpdate
			_ = json.NewDecoder(r.Body).Decode(&upd)
			forwarded = append(forwarded, upd)
			_ = json.NewEncoder(w).Encode(map[string]any{"accepted": true})
		case r.Method == http.MethodGet && r.URL.Path == "/internal/v1/telegram/outbox":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"messages": []map[string]any{
					{
						"id":                  "msg-topic-1",
						"chat_id":             -100123456,
						"message_thread_id":   55,
						"reply_to_message_id": 11,
						"text":                "Анализирую...",
					},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/internal/v1/telegram/outbox/msg-topic-1/ack":
			var ack struct {
				TelegramMessageID int64 `json:"telegram_message_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&ack)
			ackedMsgID = ack.TelegramMessageID
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer coreSrv.Close()

	tgClient, _ := tgapi.NewClient(tgSrv.URL, "123:test", slog.Default())
	core := coreclient.New(coreSrv.URL, "test-internal")
	r := runner.New(tgClient, core, 1, 100*time.Millisecond, slog.Default())

	if err := r.PollOnce(context.Background()); err != nil {
		t.Fatalf("poll once failed: %v", err)
	}
	if len(forwarded) != 6 {
		t.Fatalf("expected 6 forwarded updates (passive + mention + reply + caption + bare tag + my_chat_member), got %d: %+v", len(forwarded), forwarded)
	}
	if forwarded[0].EventType != "group_passive" || forwarded[0].Text != "Нужно добавить экспорт отчёта в CSV" || forwarded[0].ChatTitle != "Команда" {
		t.Fatalf("unexpected passive group update: %+v", forwarded[0])
	}
	if forwarded[1].Text != "Можно ли добавить достижение за год?" || forwarded[1].MessageThreadID != 55 {
		t.Fatalf("unexpected mention forwarded update: %+v", forwarded[1])
	}
	if forwarded[2].ReplyToMessageID != 900 || forwarded[2].MessageThreadID != 55 {
		t.Fatalf("unexpected reply update: %+v", forwarded[2])
	}
	if forwarded[3].Text != "Посмотри этот макет" {
		t.Fatalf("unexpected caption mention update: %+v", forwarded[3])
	}
	if forwarded[4].Text != "" || forwarded[4].EventType != "" {
		t.Fatalf("expected bare tag to forward empty text for buffer resolution, got %+v", forwarded[4])
	}
	if forwarded[5].EventType != "my_chat_member" || forwarded[5].ChatTitle != "Стейкхолдеры" || forwarded[5].BotStatus != "member" {
		t.Fatalf("unexpected my_chat_member update: %+v", forwarded[5])
	}

	if err := r.DeliverOutboxOnce(context.Background()); err != nil {
		t.Fatalf("deliver outbox failed: %v", err)
	}
	if sentPayload["message_thread_id"] != float64(55) || sentPayload["reply_to_message_id"] != float64(11) {
		t.Fatalf("expected topic=55 and reply_to=11 in sendMessage payload, got %+v", sentPayload)
	}
	if ackedMsgID != 901 {
		t.Fatalf("expected sent telegram_message_id=901 in ack, got %d", ackedMsgID)
	}
}
