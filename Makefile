BIN := $(HOME)/.local/bin/vouch

.PHONY: build test install install-hook
build:
	go build -o bin/vouch ./cmd/vouch
test:
	go test ./...
install:
	go build -o $(BIN) ./cmd/vouch
	@echo installed $(BIN)
install-hook: install
	$(BIN) install-hook
