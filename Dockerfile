# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src

RUN --mount=type=bind,source=go.mod,target=go.mod \
    --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/telegram-bot ./cmd/telegram-bot

FROM gcr.io/distroless/static-debian12:nonroot AS runtime

LABEL org.opencontainers.image.title="Personal Assistant Telegram Adapter" \
      org.opencontainers.image.description="Standalone Telegram channel adapter for Personal Assistant Core" \
      org.opencontainers.image.licenses="MIT"

WORKDIR /app
COPY --from=build --link /out/telegram-bot /app/telegram-bot

USER nonroot:nonroot
ENTRYPOINT ["/app/telegram-bot"]
