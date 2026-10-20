BIN := $(HOME)/.local/bin/vouch
ROOT_BIN := /usr/local/bin/vouch
SIGNER_KEY := /var/lib/vouch/signing_key.pub

.PHONY: build test fmt-check install install-hook
build:
	go build -o bin/vouch ./cmd/vouch
test:
	go test ./...
fmt-check:
	@out=$$(gofmt -l .); test -z "$$out" || { echo "gofmt needed:"; echo "$$out"; exit 1; }
install: build
	install -m 0755 bin/vouch $(BIN)
	sudo install -o root -g root -m 0755 bin/vouch $(ROOT_BIN)
	if [ -f $(SIGNER_KEY) ]; then sudo $(ROOT_BIN) setup-signer; fi
	@echo installed $(BIN) and $(ROOT_BIN)
install-hook: install
	$(BIN) install-hook
