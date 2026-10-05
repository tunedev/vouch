BIN := $(HOME)/.local/bin/vouch

.PHONY: build test install install-root install-hook
build:
	go build -o bin/vouch ./cmd/vouch
test:
	go test ./...
install:
	go build -o $(BIN) ./cmd/vouch
	@echo installed $(BIN)
install-root:
	go build -o bin/vouch ./cmd/vouch
	sudo install -o root -g root -m 0755 bin/vouch /usr/local/bin/vouch
install-hook: install
	$(BIN) install-hook
