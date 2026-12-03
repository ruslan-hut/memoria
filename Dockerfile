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

RUN adduser -D -g '' appuser
USER appuser

EXPOSE 8080

# configured by env: config/config.yaml is not copied, so dev keys never ship.
# Mask rules are not in the image: mount them at /etc/memoria/obfuscation.yaml
# (or set OBFUSCATION_RULES_FILE); without the file the server does not start.
ENTRYPOINT ["./server"]
