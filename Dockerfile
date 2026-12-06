FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY config ./config
COPY handler ./handler
COPY infra ./infra
COPY middleware ./middleware
COPY pkg ./pkg
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/sharp-agent-server ./cmd/server

FROM alpine:3.23
RUN apk add --no-cache ca-certificates \
    && install -d -m 0700 -o 65532 -g 65532 /var/lib/sharp-agent
COPY --from=build /out/sharp-agent-server /usr/local/bin/sharp-agent-server
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["sharp-agent-server"]
