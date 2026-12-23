BINARY  := orchestrator
PKG     := ./cmd/orchestrator
BIN_DIR := bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X orchestrator/cli.Version=$(VERSION)
GOFLAGS := -trimpath

.PHONY: all build vet fmt tidy clean

all: vet build

build:
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(PKG)

vet:
	GOOS=linux go vet ./...

fmt:
	gofmt -s -w .

tidy:
	go mod tidy

clean:
	rm -rf $(BIN_DIR)
