SHELL := /bin/bash
export CGO_ENABLED=0
.PHONY: build check release clean
build:
	go build -trimpath -o bin/offload ./cmd/offload
	go build -trimpath -o bin/offloadd ./cmd/offloadd

check:
	test -z "$$(gofmt -l cmd internal deploy)"
	go vet ./...
	CGO_ENABLED=1 go test -race ./...

release:
	bash scripts/release.sh

clean:
	rm -rf bin dist
