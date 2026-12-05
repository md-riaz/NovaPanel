FROM node:24.13.0-bookworm-slim AS assets
WORKDIR /src/next
COPY next/package*.json ./
RUN npm ci
COPY next/assets ./assets
COPY next/internal ./internal
RUN npm run build

FROM golang:1.27.4-bookworm AS build
WORKDIR /src/next
COPY next/go.mod next/go.sum ./
RUN go mod download
COPY next/ ./
COPY --from=assets /src/next/assets/dist ./assets/dist
RUN CGO_ENABLED=0 go build -trimpath -o /out/novapanel ./cmd/novapanel
RUN export GOBIN=/out CGO_ENABLED=0; \
    go install github.com/letsencrypt/pebble/v2/cmd/pebble@v2.8.0 && \
    go install github.com/letsencrypt/pebble/v2/cmd/pebble-challtestsrv@v2.8.0 && \
    cp -r "$(go env GOMODCACHE)/github.com/letsencrypt/pebble/v2@v2.8.0/test/certs" /out/pebble-certs

FROM ubuntu:24.04
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    nginx php8.3-fpm certbot acl ca-certificates curl python3 supervisor util-linux && rm -rf /var/lib/apt/lists/* \
    && test "$(readlink /etc/nginx/sites-enabled/default)" = /etc/nginx/sites-available/default \
    && unlink /etc/nginx/sites-enabled/default \
    && sed -i 's/^worker_processes auto;$/worker_processes 2;/' /etc/nginx/nginx.conf
RUN mv /usr/sbin/nginx /usr/sbin/nginx-real
COPY --chmod=0755 next/lab/nginx-fixture.sh /usr/sbin/nginx
COPY next/deploy /lab/deploy
RUN bash /lab/deploy/provision.sh && mkdir -p /run/php
COPY --from=build /out/novapanel /out/pebble /out/pebble-challtestsrv /usr/local/bin/
COPY --from=build /out/pebble-certs /lab/pebble-certs
COPY next/lab/entry.sh next/lab/supervisor.conf next/lab/pebble.json next/lab/scenario.py /lab/
ENTRYPOINT ["/bin/bash", "/lab/entry.sh"]
