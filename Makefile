# Контракт с конвейером dev-pipeline: роли агентов знают только эти цели.

.PHONY: deps build test test-go lint secrets check ui-deps ui-build ui-lint ui-test ui-verify

deps:
	go mod download

build:
	mkdir -p bin
	go build -o bin/kilo-man ./cmd/kilo-man

test:
	go test ./...

# Точечный прогон одного пакета или теста: make test-go PKG=./cmd/kilo-man/internal/web [RUN=TestName]
# В командах роли developer нет go в PATH — только цели make знают, где он лежит.
test-go:
	go test $$(if [ -n "$$(RUN)" ]; then printf -- '-run %s ' "$$(RUN)"; fi)$(PKG)

lint:
	@files=$$(gofmt -l ./cmd) && \
		if [ -n "$$files" ]; then printf 'Нужно отформатировать:\n%s\n' "$$files"; exit 1; fi
	go vet ./...

# Механическая проверка: поиск похожих на секреты строк, вывод только имён файлов.
# Ключи GitHub, Anthropic, AWS и приватные ключи. Makefile исключён — шаблоны лежат в нём.
secrets:
	@if git grep --name-only -IE '(-----BEGIN [A-Z ]*PRIVATE KEY-----|ghp_[A-Za-z0-9]{36}|github_pat_[A-Za-z0-9_]{20,}|sk-ant-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16})' -- . ':!Makefile'; then \
		echo "secrets: проверь перечисленные файлы"; exit 1; \
	else \
		status=$$?; \
		if [ "$$status" -ne 1 ]; then exit "$$status"; fi; \
		echo "secrets: ok"; \
	fi

check: lint test build secrets ui-lint ui-test ui-verify
	@echo "check: ok"

# Интерфейс панели (ui/, запись 008). Нужен Node версии engines из ui/package.json и make ui-deps;
# на машине без Node make check останавливается на ui-lint, а make build и go test работают —
# собранный бандл закоммичен в cmd/kilo-man/internal/web/static/.
ui-deps:
	cd ui && npm ci

ui-build:
	cd ui && npm run build

ui-lint:
	@command -v node >/dev/null || { echo "ui-lint: нет Node — нужна версия engines из ui/package.json"; exit 1; }
	cd ui && npm run lint

ui-test:
	cd ui && npm test

# Пересборка и побайтное сравнение с закоммиченным бандлом: расхождение — отказ.
ui-verify: ui-build
	git diff --exit-code -- cmd/kilo-man/internal/web/static/main.js cmd/kilo-man/internal/web/static/main.css
