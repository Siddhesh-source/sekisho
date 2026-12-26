.PHONY: verify test guards check lint fmt run help

## verify: everything CI requires, except the scans
verify: lint check test guards
	go build ./... ./sdk/go/...
	go vet ./... ./sdk/go/...

## guards: take away each safety rule and expect a test to fail
guards:
	go run ./cmd/guards

## test: tests with the race detector; needs Docker
test:
	go test -race -count=1 -skip '^TestOutageUnderLoad$$' ./... ./sdk/go/...
	go test -race -count=1 -run '^TestOutageUnderLoad$$' ./internal/node # it measures time: alone

## check: documents, requirements, targets and results
check:
	go run ./cmd/repocheck
	go run ./cmd/guards -look

## lint: format and static checks
lint:
	golangci-lint run ./... ./sdk/go/...
	golangci-lint fmt --diff ./... ./sdk/go/...

## fmt: format the code
fmt:
	golangci-lint fmt

## run: one node on :8080
run:
	go run ./cmd/seki

help:
	@sed -n 's/^## //p' Makefile
