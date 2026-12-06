# Контракт с конвейером dev-pipeline: роли агентов знают только эти цели.

.PHONY: deps build test lint secrets check

deps:
	go mod download

build:
	mkdir -p bin
	go build -o bin/kilo-man ./cmd/kilo-man

test:
	go test ./...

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

check: lint test build secrets
	@echo "check: ok"
