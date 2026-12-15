# Задание Actions — тоже check run: проверка приложения различается с ним по источнику

Компоненты и пути: адаптер GitHub — `cmd/kilo-man/internal/github/checks.go` (`RequiredChecks`,
`appChecks`, `commitStatusCheck`); политика — `cmd/kilo-man/internal/policy/policy.go`
(`sources`, `Check`); CLI — `cmd/kilo-man/main.go` (`requiredChecks`, `governed.take`);
диспетчер — `cmd/kilo-man/internal/dispatch/dispatch.go` (`Config.Checks`, `GitHub`).

## Что случилось

При выполнении issue #29 список `GET /repos/{owner}/{repo}/commits/{sha}/check-runs`, по
которому адаптер ищет обязательную проверку стороннего приложения (`"source": "github-app"`),
содержит и задания GitHub Actions: каждое задание — это check run с `app.slug` равным
`github-actions` и именем задания. Сопоставление только по имени засчитало бы одноимённое
задание Actions за проверку приложения, а успех на `B` — за успех на коммите мержа `M`.

## Как распознать

Проверка приложения в причине допуска успешна, хотя приложение ещё не ответило; в сохранённом
наблюдении (`store.Check.Detail`, поле `url` каждой проверки) ссылка ведёт на
`actions/runs/…/job/…`, а не на страницу проверки приложения.

## Как правильно

1. Источник проверки обязателен. `github-actions` сопоставляется с заданиями запусков Actions
   по ключу наблюдения, `github-app` — с check runs и commit statuses коммита. Для
   `github-app` check run приложения `github-actions` и check run другого `head_sha`
   игнорируются: источник и SHA решают, а не имя.
2. Один источник `github-app` на оба способа отчёта: приложение может перейти с commit status
   на check run, и политика от этого не меняется. Когда отчётов два, отказ любого — отказ,
   иначе ожидание, иначе успех. Решает новый check run имени и новый status контекста.
3. Commit status приводится к словарю check run: `pending` даёт `status=in_progress`, остальное
   `status=completed` и `conclusion=state`. Диспетчер читает его той же веткой, что и Actions.
4. CLI передаёт имена проверок строкой `--checks` (`governed.take` → `pol.CheckNames()`), и
   источник в строку не помещается. Для зарегистрированного ТП конфигурация диспетчера берёт
   `pol.Checks` целиком (`requiredChecks` в `main.go`; `policy.Check` — это `github.Required`),
   строка остаётся сверкой имён и формой установки без политики.
5. Пагинация `commits/{sha}/status` в документации GitHub не описана. Адаптер читает один
   ответ с `per_page=100`, чтобы не зациклиться, если GitHub игнорирует `page`; check runs
   читаются постранично, как запуски Actions.
6. gofmt в таблице тестов: строка с одним `ключ: значение` выравнивается с первым ключом
   следующей строки, даже если на той несколько пар, а строка с несколькими парами разрывает
   блок. Точный diff показывает временный тест с `go/format` ([make-only-shell.md](make-only-shell.md),
   пункт 2).

Проверка: `TestRequiredChecks` (случаи «a job of Actions listed as a check run is not the check
of the application», «… of one name have a state each», «… passed on B is not the check of the
merge commit M»), `TestRequiredChecksAccessError`, `TestTheChecksOfAnApplicationReachTheAdapterWithTheirSource`
(`dispatch_test.go`), `TestRegisteredProjectObservesTheCheckOfAnApplicationFromThePolicy`
(`main_test.go`).
