# DuckDB's Go driver needs cgo and glibc, so build on Debian, not Alpine.
FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
COPY sdk ./sdk
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/analytics ./cmd/analytics

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && useradd --system --uid 10001 analytics && mkdir /data && chown analytics /data
COPY --from=build /out/analytics /usr/local/bin/analytics
USER analytics
ENV DATA_DIR=/data
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["analytics"]
CMD ["serve"]
