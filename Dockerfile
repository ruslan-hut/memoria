FROM golang:1.25-alpine AS builder

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-w -s" -o /app/server ./cmd/server

FROM alpine:3.20

WORKDIR /app
RUN apk --no-cache add ca-certificates tzdata

COPY --from=builder /app/server .
# mask rules only; keys and the rest come from env
COPY config/obfuscation.yaml ./config/obfuscation.yaml

RUN adduser -D -g '' appuser
USER appuser

EXPOSE 8080

# configured by env: config/config.yaml is not copied, so dev keys never ship;
# OBFUSCATION_RULES_FILE may point to a mounted file to change rules without a release
ENTRYPOINT ["./server"]
