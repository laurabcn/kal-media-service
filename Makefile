# Go tooling runs in Docker so a local Go install is optional.
GO   = docker run --rm -v "$(CURDIR)":/app -w /app -v kal-gocache:/go golang:1.25-alpine
LINT = docker run --rm -v "$(CURDIR)":/app -w /app -v kal-gocache:/go -v kal-lintcache:/root/.cache golangci/golangci-lint:v2.15.0

.PHONY: init up down logs tidy test vet lint fmt

init: ; test -f .env || cp .env.example .env
up: init ; docker compose up --build -d
down: ; docker compose down
logs: ; docker compose logs -f api worker

tidy: ; $(GO) go mod tidy
test: ; $(GO) go test ./...
vet: ; $(GO) go vet ./...
lint: ; $(LINT) golangci-lint run
fmt: ; $(LINT) golangci-lint fmt
