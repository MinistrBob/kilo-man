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
5. Страницы. `commits/{sha}/check-runs` и `commits/{sha}/status` читаются постранично:
   `per_page=100`, `page` растёт до короткой страницы (`forEachPage`, `commitStatuses`).
   Параметры `page` и `per_page` у combined status описаны в документации GitHub; в первой
   редакции заметки говорилось, что нет, из-за чего статус читался одной страницей и терял
   контексты со второй (раунд 1 ревью #94, пункт 2). Список статусов дополнительно сверяется
   с `total_count` ответа: получено меньше — `ErrUnavailable`, иначе обязательный контекст из
   усечённого списка прочитался бы как «отсутствует». Ответ без поля `statuses` — тоже
   `ErrUnavailable`, как ответ check runs без `check_runs`.
6. Check run с `app: null` (схема это допускает) не является проверкой приложения: для
   `github-app` годится только check run, назвавший своё приложение (`app.slug` не пустой и не
   `github-actions`).
7. gofmt в таблице тестов: строка с одним `ключ: значение` выравнивается с первым ключом
   следующей строки, даже если на той несколько пар, а строка с несколькими парами разрывает
   блок. Точный diff показывает временный тест с `go/format` ([make-only-shell.md](make-only-shell.md),
   пункт 2).

Проверка: `TestRequiredChecks` (случаи «a job of Actions listed as a check run is not the check
of the application», «… of one name have a state each», «… passed on B is not the check of the
merge commit M», «check runs continued on the next page», «statuses continued on the next page»,
«a check run without an application is not the check of the application»),
`TestRequiredChecksAccessError` («statuses fewer than total_count», «statuses answer without
statuses»), `TestTheChecksOfAnApplicationReachTheAdapterWithTheirSource`
(`dispatch_test.go`), `TestRegisteredProjectObservesTheCheckOfAnApplicationFromThePolicy`
(`main_test.go`).
