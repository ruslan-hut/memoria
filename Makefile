.PHONY: build run test test-short test-mongo-up test-mongo-down vet lint deps docker-up docker-down docker-logs

BINARY_NAME=server
BUILD_DIR=./bin
MAIN_PATH=./cmd/server

build:
	@go build -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_PATH)

run:
	@go run $(MAIN_PATH)

# integration tests need MongoDB: make test-mongo-up (or MEMORIA_TEST_MONGODB_URI)
test:
	@go test -race ./...

test-short:
	@go test -race -short ./...

test-mongo-up:
	@docker compose --profile test up -d --wait mongodb-test

test-mongo-down:
	@docker compose --profile test rm -sf mongodb-test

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
