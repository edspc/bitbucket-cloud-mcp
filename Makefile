BINARY := bitbucket-cloud-mcp
BINDIR ?= $(HOME)/.local/bin

.PHONY: build install lint test smoke release release-snapshot snyk osv clean

build:
	go build -trimpath -o bin/$(BINARY) ./cmd/server
	go build -trimpath -tags=httpserver -o bin/$(BINARY)-http ./cmd/server

install: build
	mkdir -p "$(BINDIR)"
	install -m 0755 bin/$(BINARY) "$(BINDIR)/$(BINARY)"
	install -m 0755 bin/$(BINARY)-http "$(BINDIR)/$(BINARY)-http"

lint:
	golangci-lint run ./...
	golangci-lint run --build-tags=httpserver ./...

test:
	go test -race ./...
	go test -race -tags=httpserver ./...

smoke:
	go test -count=1 ./cmd/server -run '^TestInstalledBinary$$'

release:
	goreleaser release --clean --skip=publish

release-snapshot:
	goreleaser release --snapshot --clean

snyk:
	snyk test
	snyk code test

# The sources tell the module versions; only the built server tells the Go standard library it
# was built with. Every known vulnerability counts, reachable or not, and both scans report even
# when the first one fails.
osv: build
	status=0; \
	osv-scanner scan source --recursive --no-call-analysis=go . || status=$$?; \
	osv-scanner scan source --experimental-plugins go/binary bin/$(BINARY) bin/$(BINARY)-http || status=$$?; \
	exit $$status

clean:
	rm -rf bin
