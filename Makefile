VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)
LDFLAGS := -s -w -X github.com/fndiamd/aveska-collector/internal/buildinfo.Version=$(VERSION)
BINS := aveska aveska-watcher
ARCHES := amd64 arm64

.PHONY: build check

build:
	@for b in $(BINS); do for a in $(ARCHES); do \
		echo "dist/$$b-linux-$$a"; \
		CGO_ENABLED=0 GOOS=linux GOARCH=$$a go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$$b-linux-$$a ./cmd/$$b || exit 1; \
	done; done

check:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...
	CGO_ENABLED=1 go test -race ./...
