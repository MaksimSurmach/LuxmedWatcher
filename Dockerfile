# syntax=docker/dockerfile:1
#
# Targets:
#   (default, last stage)  watcher + built-in headless Chromium worker, one container
#   slim                    without Chromium (Alpine); use with LUXMED_BROWSER_MODE=external
#                           and a separate browser container, or without a browser
#
#   docker build -t luxmed-watcher .
#   docker build --target slim -t luxmed-watcher:slim .

FROM golang:1.26.11-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY watcher ./watcher
COPY adapters ./adapters
RUN CGO_ENABLED=0 go build -trimpath -o /out/ ./cmd/luxmed-watcher ./cmd/luxmed-mcp ./cmd/miniapp

FROM node:24-bookworm-slim AS browser-deps
WORKDIR /deps
COPY tools/browser-session/package.json tools/browser-session/package-lock.json ./
RUN npm ci --omit=dev --ignore-scripts && npm cache clean --force

# Both targets run the same commands. The gateway needs no access to /app.
FROM scratch AS bundle
COPY --from=build /out/ /usr/local/bin/
COPY --chmod=755 deploy/container/entrypoint.sh /usr/local/bin/luxmed-entrypoint
COPY --chmod=755 deploy/container/healthcheck.sh /usr/local/bin/luxmed-healthcheck
COPY --from=browser-deps /deps/node_modules/@novnc/novnc/core /opt/miniapp/vendor/core
COPY --from=browser-deps /deps/node_modules/@novnc/novnc/vendor /opt/miniapp/vendor/vendor
COPY tools/miniapp/web /opt/miniapp/web

# External browser or no browser.
FROM alpine:3.21 AS slim
RUN apk add --no-cache ca-certificates tini \
    && addgroup -S -g 10001 luxmed \
    && adduser -S -D -H -u 10001 -G luxmed -h /app luxmed \
    && install -d -m 750 -o 10001 -g 10001 /app /app/data
WORKDIR /app
COPY --from=bundle / /
ENV LUXMED_BROWSER_MODE=external \
    HEALTH_ADDR=:8080
USER 10001:10001
VOLUME ["/app/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=10s --start-period=30s --retries=3 CMD ["luxmed-healthcheck"]
ENTRYPOINT ["/sbin/tini", "--", "luxmed-entrypoint"]
CMD ["luxmed-watcher"]

# Default: watcher + built-in Chromium worker supervised in one container.
FROM node:24-bookworm-slim AS full
ENV PLAYWRIGHT_BROWSERS_PATH=/ms-playwright \
    NODE_ENV=production \
    LUXMED_PROFILE_DIR=/app/data/browser-profiles \
    HEALTH_ADDR=:8080
COPY --from=browser-deps /deps/node_modules /opt/luxmed-browser/node_modules
COPY tools/browser-session/package.json tools/browser-session/shared-server.mjs tools/browser-session/screencast-server.mjs \
     tools/browser-session/session.mjs tools/browser-session/portal-api.mjs tools/browser-session/direct-session.mjs \
     tools/browser-session/profile-store.mjs tools/browser-session/chromium-provider.mjs tools/browser-session/steel-provider.mjs \
     tools/browser-session/worker-config.mjs /opt/luxmed-browser/
# Chromium headless shell matching the locked Playwright version, its OS libraries and tini.
# Browsers stay root-owned and read-only for the runtime user.
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates tini \
    && node /opt/luxmed-browser/node_modules/playwright/cli.js install --with-deps --only-shell chromium \
    && apt-get clean && rm -rf /var/lib/apt/lists/* /root/.cache /tmp/* \
    && chown -R root:root /ms-playwright /opt/luxmed-browser \
    && chmod -R a+rX,go-w /ms-playwright /opt/luxmed-browser \
    && groupadd -g 10001 luxmed \
    && useradd -u 10001 -g 10001 -d /app -M -s /usr/sbin/nologin luxmed \
    && install -d -m 750 -o 10001 -g 10001 /app /app/data \
    && install -d -m 700 -o 10001 -g 10001 /app/data/browser-profiles
WORKDIR /app
COPY --from=bundle / /
USER 10001:10001
VOLUME ["/app/data"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=10s --start-period=60s --retries=3 CMD ["luxmed-healthcheck"]
ENTRYPOINT ["/usr/bin/tini", "--", "luxmed-entrypoint"]
CMD ["luxmed-watcher"]
