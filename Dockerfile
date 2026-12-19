# Build stage. SQLite is the pure-Go modernc.org/sqlite driver, so no C
# toolchain is needed.
FROM golang:1.27-alpine AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
# VERSION matches the -X main.version stamp that actions.yaml's build task uses,
# so `haunt version` reports the same identity from either build path. Pass it at
# deploy time: fly deploy --build-arg VERSION="$(git rev-parse --short HEAD)"
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/haunt ./cmd/haunt

# Runtime stage. tzdata matters: reservation cutoffs and "today" resolve through
# HAUNT_TZ via time.LoadLocation. ca-certificates matters: OAuth discovery and
# the Resend API are HTTPS.
FROM alpine:3.25
RUN apk add --no-cache ca-certificates su-exec tzdata \
 && adduser -D -H -u 10001 haunt

COPY --from=build /out/haunt /usr/local/bin/haunt
COPY scripts/docker-entrypoint.sh /entrypoint.sh
RUN chmod 755 /entrypoint.sh

# The database directory. Fly mounts a persistent volume here; local `docker run`
# passes -v haunt-data:/data.
RUN mkdir -p /data

ENV HAUNT_ADDR=0.0.0.0:8080 \
    HAUNT_DB=/data/haunt.db

EXPOSE 8080

# The entrypoint starts as root to hand the mounted volume to the service user,
# then execs the server unprivileged as PID 1 so SIGTERM reaches it.
ENTRYPOINT ["/entrypoint.sh"]
CMD ["serve"]
