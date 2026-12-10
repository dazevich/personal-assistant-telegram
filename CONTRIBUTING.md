# Contributing to Personal Assistant Telegram Adapter

1. Run Go checks before opening a PR:
   ```bash
   gofmt -w .
   go vet ./...
   go test -race ./...
   ```
2. Verify container build and Compose config:
   ```bash
   docker build -t personal-assistant-telegram:dev .
   docker compose --env-file .env.example config --quiet
   ```
3. Never log Telegram bot tokens, auth headers, or raw user message bodies.
