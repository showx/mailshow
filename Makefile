.PHONY: web build test run

web:
	cd web && npm install && npm run build

build: web
	go build -o bin/mailshow ./cmd/mailshow

test:
	go test ./...
	npm --prefix web test

run:
	go run ./cmd/mailshow -config config.yaml
