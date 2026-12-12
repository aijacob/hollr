FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /hollr ./cmd/hollr

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 hollr && mkdir /data && chown hollr /data
COPY --from=build /hollr /usr/local/bin/hollr
USER hollr
VOLUME /data
EXPOSE 9000
ENV HOLLR_DATA=/data HOLLR_ADDR=:9000
HEALTHCHECK --interval=30s --timeout=3s CMD wget -qO- http://127.0.0.1:9000/healthz || exit 1
ENTRYPOINT ["hollr"]
