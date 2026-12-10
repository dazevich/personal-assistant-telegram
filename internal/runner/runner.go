package runner

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"personal-assistant/telegram-bot/internal/coreclient"
	"personal-assistant/telegram-bot/internal/tgapi"
)

type typingKey struct {
	chatID  int64
	topicID int64
}

type Runner struct {
	tg            *tgapi.Client
	core          *coreclient.Client
	pollTimeout   int
	outboxPoll    time.Duration
	logger        *slog.Logger
	currentOffset int64
	botUserID     int64
	botUsername   string
	botLoaded     bool
	typingMu      sync.Mutex
	typingCancels map[typingKey]context.CancelFunc
}

func (r *Runner) SetBotIdentity(id int64, username string) {
	r.botUserID = id
	r.botUsername = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(username)), "@")
	r.botLoaded = true
}

func (r *Runner) ensureBotIdentity(ctx context.Context) {
	if r.botLoaded {
		return
	}
	me, err := r.tg.GetMe(ctx)
	if err != nil {
		return
	}
	r.SetBotIdentity(me.ID, me.Username)
	r.logger.InfoContext(ctx, "loaded telegram bot identity",
		slog.String("event", "telegram.bot.identity"),
		slog.Int64("bot_user_id", r.botUserID),
		slog.String("bot_username", r.botUsername),
	)
}

func New(tg *tgapi.Client, core *coreclient.Client, pollTimeoutSec int, outboxPoll time.Duration, logger *slog.Logger) *Runner {
	if pollTimeoutSec <= 0 {
		pollTimeoutSec = 25
	}
	if outboxPoll <= 0 {
		outboxPoll = 1 * time.Second
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Runner{
		tg:            tg,
		core:          core,
		pollTimeout:   pollTimeoutSec,
		outboxPoll:    outboxPoll,
		logger:        logger,
		typingCancels: make(map[typingKey]context.CancelFunc),
	}
}

func (r *Runner) startTyping(chatID, topicID int64) {
	key := typingKey{chatID: chatID, topicID: topicID}
	r.typingMu.Lock()
	if prev, ok := r.typingCancels[key]; ok {
		prev()
	}
	tCtx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	r.typingCancels[key] = cancel
	r.typingMu.Unlock()

	go func() {
		defer func() {
			cancel()
			r.typingMu.Lock()
			delete(r.typingCancels, key)
			r.typingMu.Unlock()
		}()
		_ = r.tg.SendChatAction(tCtx, chatID, topicID, "typing")
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-tCtx.Done():
				return
			case <-ticker.C:
				_ = r.tg.SendChatAction(tCtx, chatID, topicID, "typing")
			}
		}
	}()
}

func (r *Runner) stopTyping(chatID, topicID int64) {
	key := typingKey{chatID: chatID, topicID: topicID}
	r.typingMu.Lock()
	if cancel, ok := r.typingCancels[key]; ok {
		cancel()
		delete(r.typingCancels, key)
	}
	r.typingMu.Unlock()
}

// PollOnce fetches updates from Telegram and persists each update to assistant-api
// BEFORE advancing currentOffset so no update is ever lost on crash/error.
func (r *Runner) PollOnce(ctx context.Context) error {
	r.ensureBotIdentity(ctx)
	updates, err := r.tg.GetUpdates(ctx, r.currentOffset, r.pollTimeout)
	if err != nil {
		return err
	}
	for _, upd := range updates {
		mapped, cbID, ok, skipReason := mapUpdate(upd, r.botUserID, r.botUsername)
		if ok {
			// Enrich group chat metadata (including description) on activation or membership changes.
			if (mapped.ChatType == "group" || mapped.ChatType == "supergroup" || mapped.ChatID < 0) &&
				(mapped.EventType == "my_chat_member" || strings.HasPrefix(strings.ToLower(strings.TrimSpace(mapped.Text)), "/start")) {
				if fullChat, err := r.tg.GetChat(ctx, mapped.ChatID); err == nil {
					if fullChat.Title != "" {
						mapped.ChatTitle = fullChat.Title
					}
					if fullChat.Username != "" {
						mapped.ChatUsername = fullChat.Username
					}
					if fullChat.Description != "" {
						mapped.ChatDescription = fullChat.Description
					}
					mapped.ChatIsForum = mapped.ChatIsForum || fullChat.IsForum
				}
			}
			if err := r.core.SendUpdate(ctx, mapped); err != nil {
				r.logger.WarnContext(ctx, "failed to forward update to core; offset not advanced",
					slog.String("event", "telegram.update.forward_failed"),
					slog.Int64("update_id", upd.UpdateID),
				)
				return err
			}
			r.logger.InfoContext(ctx, "forwarded telegram update to core",
				slog.String("event", "telegram.update.forwarded"),
				slog.Int64("update_id", upd.UpdateID),
				slog.Int64("chat_id", mapped.ChatID),
				slog.String("chat_type", mapped.ChatType),
				slog.String("event_type", mapped.EventType),
				slog.Int64("message_thread_id", mapped.MessageThreadID),
				slog.Bool("is_callback", cbID != ""),
			)
			if cbID != "" {
				_ = r.tg.AnswerCallbackQuery(ctx, cbID)
			} else if mapped.EventType == "" && !strings.HasPrefix(mapped.Text, "/") && (mapped.Text != "" || mapped.ReplyToText != "" || mapped.ChatID < 0) {
				r.startTyping(mapped.ChatID, mapped.MessageThreadID)
			}
		} else if skipReason != "" && upd.Message != nil {
			r.logger.InfoContext(ctx, "skipped telegram update",
				slog.String("event", "telegram.update.skipped"),
				slog.Int64("update_id", upd.UpdateID),
				slog.Int64("chat_id", upd.Message.Chat.ID),
				slog.String("chat_type", upd.Message.Chat.Type),
				slog.Int64("message_thread_id", upd.Message.MessageThreadID),
				slog.String("reason", skipReason),
			)
		}
		// Advance offset strictly AFTER assistant-api accepted and stored update_id.
		r.currentOffset = upd.UpdateID + 1
	}
	return nil
}

// DeliverOutboxOnce fetches pending messages from assistant-api, sends them via Telegram,
// and acknowledges delivery status + sent message_id back to assistant-api.
func (r *Runner) DeliverOutboxOnce(ctx context.Context) error {
	msgs, err := r.core.FetchOutbox(ctx)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		r.stopTyping(m.ChatID, m.MessageThreadID)
		sentMsgID, sendErr := r.tg.SendMessage(ctx, tgapi.SendMessageOptions{
			ChatID:           m.ChatID,
			MessageThreadID:  m.MessageThreadID,
			ReplyToMessageID: m.ReplyToMessageID,
			Text:             m.Text,
			ReplyMarkup:      m.ReplyMarkup,
		})
		if sendErr != nil {
			_ = r.core.AckOutbox(ctx, m.ID, false, "send_message_failed", 0)
			continue
		}
		_ = r.core.AckOutbox(ctx, m.ID, true, "", sentMsgID)
	}
	return nil
}

func (r *Runner) Offset() int64 {
	return r.currentOffset
}

func (r *Runner) Run(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(r.outboxPoll)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = r.DeliverOutboxOnce(ctx)
			}
		}
	}()

	for {
		if ctx.Err() != nil {
			return
		}
		if err := r.PollOnce(ctx); err != nil && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
	}
}

func formatSenderLabel(u *tgapi.User) string {
	if u == nil {
		return ""
	}
	name := strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
	if name != "" && u.Username != "" {
		return name + " (@" + u.Username + ")"
	}
	if name != "" {
		return name
	}
	if u.Username != "" {
		return "@" + u.Username
	}
	return ""
}

func mapUpdate(upd tgapi.Update, botUserID int64, botUsername string) (coreclient.IncomingUpdate, string, bool, string) {
	if upd.MyChatMember != nil {
		mcm := upd.MyChatMember
		isGroup := mcm.Chat.Type == "group" || mcm.Chat.Type == "supergroup" || mcm.Chat.ID < 0
		if !isGroup {
			return coreclient.IncomingUpdate{}, "", false, "my_chat_member_non_group"
		}
		return coreclient.IncomingUpdate{
			UpdateID:        upd.UpdateID,
			TelegramUserID:  mcm.From.ID,
			ChatID:          mcm.Chat.ID,
			ChatType:        mcm.Chat.Type,
			ChatTitle:       mcm.Chat.Title,
			ChatUsername:    mcm.Chat.Username,
			ChatDescription: mcm.Chat.Description,
			ChatIsForum:     mcm.Chat.IsForum,
			SenderName:      formatSenderLabel(&mcm.From),
			SenderUsername:  mcm.From.Username,
			BotStatus:       mcm.NewChatMember.Status,
			EventType:       "my_chat_member",
		}, "", true, ""
	}
	if upd.CallbackQuery != nil && upd.CallbackQuery.Message != nil {
		msg := upd.CallbackQuery.Message
		return coreclient.IncomingUpdate{
			UpdateID:        upd.UpdateID,
			TelegramUserID:  upd.CallbackQuery.From.ID,
			ChatID:          msg.Chat.ID,
			ChatType:        msg.Chat.Type,
			ChatTitle:       msg.Chat.Title,
			ChatUsername:    msg.Chat.Username,
			ChatIsForum:     msg.Chat.IsForum,
			MessageID:       msg.MessageID,
			MessageThreadID: msg.MessageThreadID,
			SenderName:      formatSenderLabel(&upd.CallbackQuery.From),
			SenderUsername:  upd.CallbackQuery.From.Username,
			CallbackData:    upd.CallbackQuery.Data,
		}, upd.CallbackQuery.ID, true, ""
	}
	if upd.Message != nil && upd.Message.From != nil {
		msg := upd.Message
		if msg.From.IsBot {
			return coreclient.IncomingUpdate{}, "", false, "from_bot"
		}
		text := strings.TrimSpace(msg.Text)
		entities := msg.Entities
		if text == "" {
			text = strings.TrimSpace(msg.Caption)
			entities = msg.CaptionEntities
		}
		if text == "" {
			return coreclient.IncomingUpdate{}, "", false, "empty_text"
		}

		isGroup := msg.Chat.Type == "group" || msg.Chat.Type == "supergroup" || msg.Chat.ID < 0
		var (
			replyToID     int64
			replyToText   string
			replyToSender string
			isReplyToBot  bool
		)
		if msg.ReplyToMessage != nil {
			replyToID = msg.ReplyToMessage.MessageID
			replyToText = strings.TrimSpace(msg.ReplyToMessage.Text)
			if replyToText == "" {
				replyToText = strings.TrimSpace(msg.ReplyToMessage.Caption)
			}
			replyToSender = formatSenderLabel(msg.ReplyToMessage.From)
			if msg.ReplyToMessage.From != nil && botUserID > 0 && msg.ReplyToMessage.From.ID == botUserID {
				isReplyToBot = true
			}
		}

		eventType := ""
		if isGroup {
			if strings.HasPrefix(text, "/") {
				// Ignore commands explicitly targeted to another bot (/cmd@otherbot).
				firstTok := strings.Fields(text)[0]
				if at := strings.Index(firstTok, "@"); at > 0 && botUsername != "" {
					target := strings.ToLower(firstTok[at+1:])
					if target != botUsername {
						return coreclient.IncomingUpdate{}, "", false, "command_for_other_bot"
					}
				}
			} else {
				mentioned, cleaned := stripBotMention(text, botUsername)
				if !mentioned && hasBotTextMention(entities, botUserID) {
					mentioned = true
				}
				if !mentioned && !isReplyToBot {
					// Forward passive group message to assistant-core so it can buffer the last N messages (FR-26).
					eventType = "group_passive"
				} else if mentioned {
					text = cleaned
				}
			}
		}

		return coreclient.IncomingUpdate{
			UpdateID:         upd.UpdateID,
			TelegramUserID:   msg.From.ID,
			ChatID:           msg.Chat.ID,
			ChatType:         msg.Chat.Type,
			ChatTitle:        msg.Chat.Title,
			ChatUsername:     msg.Chat.Username,
			ChatDescription:  msg.Chat.Description,
			ChatIsForum:      msg.Chat.IsForum,
			MessageID:        msg.MessageID,
			MessageThreadID:  msg.MessageThreadID,
			ReplyToMessageID: replyToID,
			ReplyToText:      replyToText,
			ReplyToSender:    replyToSender,
			SenderName:       formatSenderLabel(msg.From),
			SenderUsername:   msg.From.Username,
			EventType:        eventType,
			Text:             text,
		}, "", true, ""
	}
	return coreclient.IncomingUpdate{}, "", false, ""
}

func hasBotTextMention(entities []tgapi.MessageEntity, botUserID int64) bool {
	if botUserID <= 0 {
		return false
	}
	for _, e := range entities {
		if e.Type == "text_mention" && e.User != nil && e.User.ID == botUserID {
			return true
		}
	}
	return false
}

func stripBotMention(text, botUsername string) (bool, string) {
	if botUsername == "" {
		return false, text
	}
	tag := "@" + botUsername
	lower := strings.ToLower(text)
	idx := strings.Index(lower, tag)
	if idx < 0 {
		return false, text
	}
	// Remove all occurrences of @botusername (case-insensitive).
	var b strings.Builder
	rem := text
	for {
		l := strings.ToLower(rem)
		i := strings.Index(l, tag)
		if i < 0 {
			b.WriteString(rem)
			break
		}
		b.WriteString(rem[:i])
		rem = rem[i+len(tag):]
	}
	cleaned := strings.TrimSpace(strings.Join(strings.Fields(b.String()), " "))
	return true, cleaned
}
