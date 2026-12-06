# Go tooling runs in Docker so a local Go install is optional.
GO   = docker run --rm -v "$(CURDIR)":/app -w /app -v kal-gocache:/go golang:1.25-alpine
REDOCLY = docker run --rm -v "$(CURDIR)":/spec -w /spec node:22-alpine npx --yes @redocly/cli@2.87.0
LINT = docker run --rm -v "$(CURDIR)":/app -w /app -v kal-gocache:/go -v kal-lintcache:/root/.cache golangci/golangci-lint:v2.15.0

.PHONY: init up down logs tidy test test-integration vet lint fmt openapi

init: ; test -f .env || cp .env.example .env
up: init ; docker compose up --build -d
down: ; docker compose down
logs: ; docker compose logs -f api worker

tidy: ; $(GO) go mod tidy
# vips-tools and ffmpeg let the media tests run instead of being skipped.
test: ; $(GO) sh -c 'apk add -q --no-cache vips-tools vips-heif ffmpeg && go test ./...'
# Real Postgres and S3 in Docker; slower than `make test`.
test-integration: ; docker compose --profile test run --rm integration
vet: ; $(GO) go vet ./...
lint: ; $(LINT) golangci-lint run
fmt: ; $(LINT) golangci-lint fmt
openapi: ; $(REDOCLY) lint openapi.yaml
