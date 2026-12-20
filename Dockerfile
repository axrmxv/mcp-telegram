FROM golang:1.26.8 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mcp-telegram ./cmd/mcp-telegram \
    && mkdir /out/data /out/tmp

FROM scratch AS publisher
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/mcp-telegram /mcp-telegram
COPY --from=build --chown=10001:10001 /out/data /data
COPY --from=build --chown=10001:10001 /out/tmp /tmp
USER 10001:10001
ENV DATABASE_PATH=/data/publications.sqlite3
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/mcp-telegram", "healthcheck"]
ENTRYPOINT ["/mcp-telegram"]

# Full local deployment. The session is created at runtime on the data volume.
FROM node:24-trixie-slim AS reader-base
RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates chromium fonts-liberation fonts-noto-color-emoji \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd -g 10001 bridge && useradd -m -u 10001 -g bridge bridge \
    && install -d -o 10001 -g 10001 -m 700 /data /data/reader
WORKDIR /app/web-reader
COPY web-reader/package.json web-reader/package-lock.json ./
RUN npm ci --omit=dev --ignore-scripts --no-audit --no-fund && npm cache clean --force
COPY web-reader/worker.mjs web-reader/browser.mjs web-reader/reader.mjs ./
ENV HOME=/tmp TELEGRAM_WEB_BROWSER=chromium DATABASE_PATH=/data/publications.sqlite3
USER 10001:10001

FROM reader-base AS reader-test
COPY web-reader/reader.test.mjs ./
CMD ["node", "--test", "reader.test.mjs"]

FROM reader-base AS bridge
WORKDIR /app
COPY --from=build /out/mcp-telegram /mcp-telegram
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/mcp-telegram", "healthcheck"]
ENTRYPOINT ["/mcp-telegram"]
