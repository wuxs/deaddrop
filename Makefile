BIN ?= deaddrop
ADDR ?= 127.0.0.1:8787
DB ?= /tmp/deaddrop.db
PORT ?= 8787

.PHONY: build test vet run smoke compose-up compose-down

build:
	CGO_ENABLED=0 go build -trimpath -o $(BIN) .

test:
	go test ./...

vet:
	go vet ./...

run:
	go run . -addr $(ADDR) -db $(DB)

smoke:
	curl -fsS http://127.0.0.1:$(PORT)/healthz

compose-up:
	docker compose up -d --build

compose-down:
	docker compose down
