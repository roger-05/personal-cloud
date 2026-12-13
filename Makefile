VERSION ?= dev
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: test test-backend test-frontend test-desktop test-integration test-e2e test-install dist licenses clean

test: test-backend test-desktop test-frontend

test-backend:
	cd backend && go vet ./... && go test -race -count=1 ./...

test-frontend:
	cd frontend && npm run typecheck && npm test

test-desktop:
	cd desktop && go vet ./... && go test -race -count=1 ./internal/...

# Needs a PostgreSQL the tests may create schemas in, e.g.
#   TEST_DATABASE_URL=postgres://postgres:test@127.0.0.1:55432/postgres?sslmode=disable
test-integration:
	@test -n "$(TEST_DATABASE_URL)" || { echo "set TEST_DATABASE_URL"; exit 1; }
	cd backend && go test -race -count=1 -timeout 15m ./...

test-e2e:
	@test -n "$(TEST_DATABASE_URL)" || { echo "set TEST_DATABASE_URL"; exit 1; }
	cd desktop && go test -race -count=1 -timeout 25m ./e2e/

test-install:
	./tests/install-test.sh

# Desktop binaries. Windows and arm64 need: gcc-mingw-w64-x86-64, gcc-aarch64-linux-gnu
dist:
	mkdir -p dist
	cd desktop && CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o ../dist/pcsync-linux-amd64 ./cmd/pcsync
	cd desktop && CGO_ENABLED=1 GOOS=linux GOARCH=arm64 CC=aarch64-linux-gnu-gcc go build -trimpath -ldflags "$(LDFLAGS)" -o ../dist/pcsync-linux-arm64 ./cmd/pcsync
	cd desktop && CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=x86_64-w64-mingw32-gcc go build -trimpath -ldflags "$(LDFLAGS)" -o ../dist/pcsync-windows-amd64.exe ./cmd/pcsync
	cd dist && sha256sum pcsync-* > SHA256SUMS

licenses:
	python3 tests/license-audit.py

clean:
	rm -rf dist
