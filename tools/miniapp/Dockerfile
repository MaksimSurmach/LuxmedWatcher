FROM golang:1.26.11-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal ./internal
COPY cmd/miniapp ./cmd/miniapp
COPY LICENSE ./
COPY tools/copy-go-licenses.sh ./tools/
ENV CGO_ENABLED=0
RUN go build -trimpath -o /out/miniapp ./cmd/miniapp && \
    sh tools/copy-go-licenses.sh /licenses ./cmd/miniapp

FROM node:24-alpine AS assets
WORKDIR /deps
COPY tools/browser-session/package*.json ./
RUN npm ci --omit=dev --ignore-scripts

FROM alpine:3.21
WORKDIR /app
RUN apk add --no-cache ca-certificates
COPY --from=build /out/miniapp /usr/local/bin/miniapp
COPY --from=build /licenses/ /usr/share/licenses/luxmed-watcher/
COPY --from=assets /deps/node_modules/@novnc/novnc/core ./vendor/core
COPY --from=assets /deps/node_modules/@novnc/novnc/vendor ./vendor/vendor
COPY --from=assets /deps/node_modules/@novnc/novnc/LICENSE.txt /deps/node_modules/@novnc/novnc/AUTHORS /deps/node_modules/@novnc/novnc/docs/LICENSE.* /usr/share/licenses/luxmed-watcher/noVNC/
COPY tools/miniapp/web ./web
USER 65532:65532
ENTRYPOINT ["miniapp"]
