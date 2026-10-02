FROM golang:1.26.8 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mcp-telegram ./cmd/mcp-telegram \
    && mkdir /out/data

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/mcp-telegram /mcp-telegram
COPY --from=build --chown=10001:10001 /out/data /data
USER 10001:10001
ENV DATABASE_PATH=/data/publications.sqlite3
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/mcp-telegram", "healthcheck"]
ENTRYPOINT ["/mcp-telegram"]
