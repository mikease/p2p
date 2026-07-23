# syntax=docker/dockerfile:1.7
FROM golang:1.23-alpine AS build

ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY . .

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/coordinator ./cmd/coordinator && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/stun-server ./cmd/stun-server && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/relay-server ./cmd/relay-server

FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -g 65532 -S virtual-lan && \
    adduser -u 65532 -S -D -H -G virtual-lan virtual-lan && \
    mkdir -p /data && chown 65532:65532 /data

COPY --from=build /out/coordinator /app/coordinator
COPY --from=build /out/stun-server /app/stun-server
COPY --from=build /out/relay-server /app/relay-server

USER 65532:65532
WORKDIR /app
