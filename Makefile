.PHONY: build run test vet lint deps docker-up docker-down docker-logs

BINARY_NAME=server
BUILD_DIR=./bin
MAIN_PATH=./cmd/server

build:
	@go build -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_PATH)

run:
	@go run $(MAIN_PATH)

test:
	@go test ./...

vet:
	@go vet ./...

lint:
	@golangci-lint run ./...

deps:
	@go mod download
	@go mod tidy

docker-up:
	@docker compose up -d --build

docker-down:
	@docker compose down

docker-logs:
	@docker compose logs -f server
