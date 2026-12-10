package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"personal-assistant/telegram-bot/internal/coreclient"
	"personal-assistant/telegram-bot/internal/runner"
	"personal-assistant/telegram-bot/internal/tgapi"
)

func main() {
	handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
				a.Value = slog.TimeValue(a.Value.Time().UTC())
			}
			return a
		},
	})
	logger := slog.New(handler).With(slog.String("service", "telegram-bot"))

	botToken := os.Getenv("TELEGRAM_BOT_TOKEN")
	tgBaseURL := os.Getenv("TELEGRAM_API_BASE_URL")
	tgProxySecret := os.Getenv("TELEGRAM_PROXY_SECRET")
	coreURL := os.Getenv("CORE_API_URL")
	if coreURL == "" {
		coreURL = "http://localhost:8080"
	}
	internalToken := os.Getenv("INTERNAL_API_TOKEN")

	tgClient, err := tgapi.NewClient(tgBaseURL, botToken, logger)
	if err != nil {
		logger.Error("telegram bot startup failed", slog.String("event", "startup.failed"), slog.String("error_code", "missing_bot_token"))
		os.Exit(1)
	}
	tgClient.WithProxySecret(tgProxySecret)
	useChannelAPI := os.Getenv("CORE_API_MODE") != "legacy"
	coreClient := coreclient.New(coreURL, internalToken).WithChannelAPI(useChannelAPI)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	logger.Info("telegram bot started", slog.String("event", "bot.started"))
	r := runner.New(tgClient, coreClient, 25, 1*time.Second, logger)
	r.Run(ctx)
	logger.Info("telegram bot stopped", slog.String("event", "bot.stopped"))
}
