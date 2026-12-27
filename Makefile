.PHONY: help check mod-check fmt fmt-check vet build test test-base

help: ## Muestra esta ayuda
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
	awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

check: mod-check fmt-check vet build test test-base ## Lo mismo que el CI

mod-check: ## Verifica que go.mod y go.sum estén ordenados
	go mod verify
	@go mod tidy -diff >/dev/null || (echo "Ejecuta go mod tidy"; exit 1)

fmt: ## Formatea el código (base/ es una copia y no se toca)
	gofmt -w cmd internal

fmt-check: ## Falla si algún archivo no tiene formato gofmt
	@out=$$(gofmt -l cmd internal); test -z "$$out" || (echo "Sin formato (ejecuta make fmt):"; echo "$$out"; exit 1)

vet: ## go vet
	go vet ./...

build: ## Compila todos los paquetes
	go build ./...

test: ## Pruebas de Orbit con detector de carreras; no necesitan RabbitMQ
	go test -race -count=1 ./...

test-base: ## Pruebas de la librería copiada en base/
	cd base && go test -count=1 ./...
