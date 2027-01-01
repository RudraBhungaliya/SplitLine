.PHONY: build test vet fmt-check check clean

build:
	CGO_ENABLED=0 go build -o bin/splitline ./cmd/splitline

test:
	go test -race ./...

vet:
	go vet ./...

fmt-check:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }

# Run before every commit.
check: fmt-check vet build test

clean:
	rm -rf bin
