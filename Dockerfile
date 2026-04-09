FROM golang:1.24-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY server/ server/
RUN CGO_ENABLED=0 go build -o /vk-turn-proxy-v2 ./server/

FROM alpine:3.20
COPY --from=builder /vk-turn-proxy-v2 /usr/local/bin/vk-turn-proxy-v2
ENTRYPOINT ["vk-turn-proxy-v2"]
CMD ["-listen", "0.0.0.0:56000"]
