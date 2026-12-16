FROM node:22-alpine AS frontend

RUN corepack enable && corepack prepare pnpm@11 --activate

WORKDIR /app/web/marmot
COPY web/marmot/package.json web/marmot/pnpm-lock.yaml web/marmot/pnpm-workspace.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/marmot/ ./
RUN node scripts/generate-icon-bundle.mjs && pnpm build

FROM golang:1.27 AS builder

WORKDIR /app
COPY go.mod go.sum ./
COPY sdk/ sdk/
RUN go mod download

COPY . .
COPY --from=frontend /app/web/marmot/build ./internal/staticfiles/build
RUN CGO_ENABLED=0 go build -tags production -ldflags '-s -w' -o marmot ./cmd/main.go

FROM alpine:3.23.3

LABEL io.modelcontextprotocol.server.name="io.github.marmotdata/marmot"

RUN apk upgrade --no-cache && apk add --no-cache ca-certificates tzdata
RUN adduser -D -u 10001 marmot

WORKDIR /app

# The binary belongs to root so the marmot user that runs it cannot change it.
COPY --from=builder /app/marmot /usr/local/bin/
RUN chown root:root /usr/local/bin/marmot && \
    chmod 0755 /usr/local/bin/marmot

USER marmot

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/marmot"]
CMD ["run"]
