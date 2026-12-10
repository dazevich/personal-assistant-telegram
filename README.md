# Personal Assistant — Telegram Channel Adapter

Lightweight, standalone Telegram channel adapter for **Personal Assistant Core** ([dazevich/personal-assistant](https://github.com/dazevich/personal-assistant)).

Built as a static Go binary on `gcr.io/distroless/static-debian12:nonroot` (~3.5 MB compressed, `<64 MB` RAM) with zero database or LLM dependencies — it translates Telegram updates and outbound replies over the Core's **Channel Messaging API**.

## Features

- **Decoupled from Core:** Communicates strictly over HTTP (`/internal/v1/channels/events`, `/internal/v1/channels/telegram/outbox`, `/ack`).
- **Crash-safe polling:** Advances the Telegram update offset only after the Core acknowledges persistence.
- **Adapter-side rendering:** Converts neutral `actions` from Core outbox into Telegram `InlineKeyboardMarkup`, supports direct chats, groups, forum topics, replies, typing indicators, and custom Telegram Bot API proxies (`TELEGRAM_API_BASE_URL`).
- **Distributed tracing:** Propagates W3C `traceparent` headers on every request to Core.

## Quick Start

### Option 1: Alongside Personal Assistant Core

In the `personal-assistant` repository, enable the `telegram` Compose profile:

```bash
docker compose --profile telegram up -d
```

### Option 2: Standalone Container

```bash
cp .env.example .env
# Set CORE_API_URL, INTERNAL_API_TOKEN, and TELEGRAM_BOT_TOKEN
docker compose up -d
```

## Configuration

| Variable | Required | Default | Description |
| :--- | :--- | :--- | :--- |
| `TELEGRAM_BOT_TOKEN` | Yes | — | Bot token from `@BotFather` |
| `CORE_API_URL` | Yes | `http://localhost:8080` | Base URL of Personal Assistant Core |
| `INTERNAL_API_TOKEN` | Yes | — | Bearer token matching Core's `INTERNAL_API_TOKEN` |
| `CORE_API_MODE` | No | `channels` | `channels` (default Channel Messaging API) or `legacy` |
| `TELEGRAM_API_BASE_URL` | No | `https://api.telegram.org` | Optional custom Telegram Bot API proxy URL |
| `TELEGRAM_PROXY_SECRET` | No | — | Optional secret header for Telegram API proxy |
| `GOMEMLIMIT` | No | `48MiB` | Go runtime memory limit |

## Local Development

```bash
go vet ./...
go test -race ./...
docker build -t personal-assistant-telegram:dev .
```

## License

[MIT](LICENSE)
