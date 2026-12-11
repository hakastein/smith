.PHONY: go prices

go:
	test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }
	CGO_ENABLED=0 go vet ./...
	CGO_ENABLED=0 go test $(TESTFLAGS) ./...

prices:
	go run ./internal/prices/gen internal/prices/prices.json
