FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=
ARG COMMIT=
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w ${VERSION:+-X github.com/aijacob/hollr/internal/core.Version=${VERSION}} ${COMMIT:+-X github.com/aijacob/hollr/internal/core.Commit=${COMMIT}}" -o /hollr ./cmd/hollr

FROM alpine:3.25
# The Postgres client is for "hollr backup" and "hollr restore".
RUN apk add --no-cache ca-certificates tzdata postgresql18-client && adduser -D -u 10001 hollr && mkdir /data && chown hollr /data
COPY --from=build /hollr /usr/local/bin/hollr
USER hollr
WORKDIR /data
VOLUME /data
EXPOSE 9000
ENV HOLLR_DATA=/data HOLLR_ADDR=:9000
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://127.0.0.1:9000/healthz || exit 1
ENTRYPOINT ["hollr"]
