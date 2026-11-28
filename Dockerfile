FROM golang:1.26.11-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ENV CGO_ENABLED=0
RUN go build -o /out/ ./cmd/luxmed-watcher ./cmd/luxmed-mcp && \
    sh tools/copy-go-licenses.sh /licenses ./cmd/luxmed-watcher ./cmd/luxmed-mcp

FROM alpine:3.21
RUN adduser -D -h /app appuser && mkdir -p /app/data && chown -R appuser:appuser /app
WORKDIR /app
COPY --from=build /out/ /usr/local/bin/
COPY --from=build /licenses/ /usr/share/licenses/luxmed-watcher/
USER appuser
VOLUME ["/app/data"]
EXPOSE 8080
ENTRYPOINT ["luxmed-watcher"]
