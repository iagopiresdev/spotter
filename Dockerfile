FROM golang:1.26.4-alpine3.23@sha256:18b460dd17542c2ba43299a633cf6ebfc1115101509531471d7cfce1019af083 AS build

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal
COPY pkg ./pkg

RUN CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w" -o /out/tracker ./cmd/tracker && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w" -o /out/alert-relay ./cmd/alert-relay && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w" -o /out/spotter-cli ./cmd/spotter-cli

RUN go mod download github.com/pressly/goose/v3@v3.27.2 && \
    cd "$(go env GOMODCACHE)/github.com/pressly/goose/v3@v3.27.2" && \
    CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" \
      go build -trimpath \
        -tags="no_clickhouse no_libsql no_mssql no_mysql no_sqlite3 no_vertica no_ydb" \
        -ldflags="-s -w -X main.version=v3.27.2" -o /out/goose ./cmd/goose

FROM alpine:3.23.3@sha256:25109184c71bdad752c8312a8623239686a9a2071e8825f20acb8f2198c3f659 AS runtime

WORKDIR /app

COPY --from=build /out/tracker /usr/local/bin/tracker
COPY --from=build /out/alert-relay /usr/local/bin/alert-relay
COPY --from=build /out/spotter-cli /usr/local/bin/spotter-cli
COPY --from=build /out/goose /usr/local/bin/goose
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --chmod=0555 deploy/render/alert-entrypoint.sh /usr/local/bin/spotter-alert-entrypoint
COPY --chmod=0555 deploy/render/service-entrypoint.sh /usr/local/bin/spotter-service-entrypoint
COPY migrations ./migrations
RUN chmod -R a=rX /app/migrations && \
    addgroup -S -g 65532 spotter && \
    addgroup -S -g 1000 render && \
    adduser -S -D -H -u 65532 -G spotter spotter && \
    addgroup spotter render

USER spotter
STOPSIGNAL SIGTERM

CMD ["/usr/local/bin/spotter-service-entrypoint", "/usr/local/bin/tracker"]
