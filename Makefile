# ForgeAgent 工程命令兼容入口；推荐使用 Taskfile.yml（task --list）。
# 变量：VERSION=dev、BUF_BREAKING_BASE=main。

.PHONY: generate breaking build test vet web lint check

generate:
	buf lint
	buf generate

breaking:
	buf breaking --against '.git#branch=$(or $(BUF_BREAKING_BASE),main)'

build:
	mkdir -p bin
	go build -o bin/forgeagent-relay ./cmd/forgeagent-relay
	go build -o bin/forgeagent-control ./cmd/forgeagent-control
	go build -o bin/forgeagent-worker ./cmd/forgeagent-worker

test:
	go test ./... -count=1

vet:
	go vet ./...

web:
	cd web && npm test && npm run typecheck && npm run build

lint: generate breaking vet

check: lint test web
	git diff --exit-code -- gen web/src/gen
