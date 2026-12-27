FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ \
    ./control/cmd/cg-control ./scheduler/cmd/cg-scheduler ./telemetry/cmd/cg-telemetry ./history/cmd/cg-history \
    ./notifier/cmd/cg-notifier ./agent/cmd/cg-agent ./load/cmd/cg-load ./deploy/cmd/cg-stand ./common/cmd/cg-keys \
    && mkdir /data

FROM alpine:3.23 AS tools
COPY --from=build /out/cg-keys /out/cg-stand /out/cg-load /usr/local/bin/

FROM gcr.io/distroless/static-debian12:nonroot AS service
ARG SERVICE
COPY --from=build /out/cg-${SERVICE} /service
# Новый том получает владельца от этой папки.
COPY --from=build --chown=65532:65532 /data /data
ENTRYPOINT ["/service"]
