# Задание Actions — тоже check run: проверка приложения различается с ним по источнику

Компоненты и пути: адаптер GitHub — `cmd/kilo-man/internal/github/checks.go` (`RequiredChecks`,
`appChecks`, `commitStatuses`, `commitStatus.app`, `commitStatusCheck`); политика —
`cmd/kilo-man/internal/policy/policy.go` (`sources`, `parse`, `checksOf`, `applicationOf`,
`Check`, `Policy.AppChecks`); CLI — `cmd/kilo-man/main.go` (`requiredChecks`, `governed.take`);
диспетчер — `cmd/kilo-man/internal/dispatch/dispatch.go` (`Config.Checks`, `GitHub`).

## Что случилось

При выполнении issue #29 список `GET /repos/{owner}/{repo}/commits/{sha}/check-runs`, по
которому адаптер ищет обязательную проверку стороннего приложения (`"source": "github-app"`),
содержит и задания GitHub Actions: каждое задание — это check run с `app.slug` равным
`github-actions` и именем задания. Сопоставление только по имени засчитало бы одноимённое
задание Actions за проверку приложения, а успех на `B` — за успех на коммите мержа `M`.

После #29 проверка `github-app` засчитывалась за любым приложением, кроме Actions, а commit
status — за любым создателем (раунд 1 ревью #94, пункт 3). Commit status может поставить любой,
у кого есть push-доступ к репозиторию ([документация](https://docs.github.com/en/rest/commits/statuses#create-a-commit-status)):
одноимённый статус из воркфлоу ветки PR закрыл бы чужую проверку. В #101 проверка закреплена
за приложением политики — см. раздел ниже.

## Как распознать

Проверка приложения в причине допуска успешна, хотя приложение ещё не ответило; в сохранённом
наблюдении (`store.Check.Detail`, поле `url` каждой проверки) ссылка ведёт на
`actions/runs/…/job/…`, а не на страницу проверки приложения.

## Как правильно

1. Источник проверки обязателен. `github-actions` сопоставляется с заданиями запусков Actions
   по ключу наблюдения, `github-app` — с check runs и commit statuses коммита, которые создало
   приложение проверки. Check run другого `head_sha`, check run и commit status другого
   приложения и задание Actions игнорируются даже с тем же именем: решают приложение, источник
   и SHA, а не имя.
2. Один источник `github-app` на оба способа отчёта: приложение может перейти с commit status
   на check run, и политика от этого не меняется. Когда отчётов два, отказ любого — отказ,
   иначе ожидание, иначе успех. Решает новый check run приложения и имени и новый status
   создателя и контекста.
3. Commit status приводится к словарю check run: `pending` даёт `status=in_progress`, остальное
   `status=completed` и `conclusion=state`. Диспетчер читает его той же веткой, что и Actions.
4. CLI передаёт имена проверок строкой `--checks` (`governed.take` → `pol.CheckNames()`), и
   источник в строку не помещается. Для зарегистрированного ТП конфигурация диспетчера берёт
   `pol.Checks` целиком (`requiredChecks` в `main.go`; `policy.Check` — это `github.Required`),
   строка остаётся сверкой имён и формой установки без политики.
5. Страницы. `commits/{sha}/check-runs` и `commits/{sha}/statuses` читаются постранично:
   `per_page=100`, `page` растёт до короткой страницы (`forEachPage`). Параметры `page` и
   `per_page` описаны в документации GitHub для обоих списков; в первой редакции заметки
   говорилось, что для статусов их нет, из-за чего статус читался одной страницей и терял
   контексты со второй (раунд 1 ревью #94, пункт 2). Список статусов — голый массив, поэтому
   сверки с `total_count` больше нет: у ответа-массива счётчика нет. Ответ, который не массив
   (объект), оборванный JSON и элемент, который не разбирается как статус, — `ErrUnavailable`,
   как ответ check runs без `check_runs`.
6. Check run с `app: null` (схема это допускает) не является проверкой приложения: для
   `github-app` годится только check run, назвавший в `app.slug` приложение проверки.
7. gofmt в таблице тестов: строка с одним `ключ: значение` выравнивается с первым ключом
   следующей строки, даже если на той несколько пар, а строка с несколькими парами разрывает
   блок. Точный diff показывает временный тест с `go/format` ([make-only-shell.md](make-only-shell.md),
   пункт 2); когда временные файлы в worktree запрещены — двоичный поиск по таблице: убрать
   половину новых случаев, `make lint`, оставить ту половину, с которой он падает, и так до
   строки (в #101 так найдена строка `commits: ` с одним пробелом вместо трёх).

## Проверка закреплена за приложением (#101)

Политика называет приложение проверки ключом `app` — slug приложения GitHub:

```json
"checks": [{"source": "github-actions", "name": "check"},
           {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]
```

1. Политика (`applicationOf`). Проверке `github-app` ключ `app` обязателен, иначе `ErrInvalid`
   с путём и причиной `ключ checks[i].app: у проверки источника github-app не названо
   приложение`. `app` у задания `github-actions` и `app` равный `github-actions` — тоже
   `ErrInvalid`: иначе проверка приложения превратилась бы в задание Actions другим источником.
   Адаптер отказывает так же (`ErrNotFound` без запросов): проверка `github-app` без приложения
   и с приложением `github-actions`.
2. Check run — отчёт приложения проверки тогда, когда `app.slug` равен `app` и имя совпадает
   точно. Поле `app` в ответе — приложение или `null`; по документации check run создаёт только
   GitHub App ([List check runs](https://docs.github.com/en/rest/checks/runs#list-check-runs-for-a-git-reference)),
   поэтому пустой `app.slug` никогда не равен приложению политики.
3. Commit status — отчёт приложения проверки тогда, когда `creator.login` равен `<app>[bot]` и
   `creator.type` равен `Bot`: запросы от установки приложения приписываются приложению
   ([документация](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/authenticating-as-a-github-app-installation)),
   а учётная запись бота называется по slug приложения. Ответ
   `GET /users/github-actions%5Bbot%5D` (16.12.2026): `login` = `github-actions[bot]`,
   `type` = `Bot`, `html_url` = `https://github.com/apps/github-actions` — тот же slug, что
   `app.slug` заданий Actions из #29. Статус пользователя (`type` = `User`), статус без
   `creator` и бот с логином вида `<app>[bot]`, но типом пользователя — не отчёт приложения.
4. **Создателя статуса нужно читать из списка статусов, а не из combined status.** По
   документации (редакция API 2026-03-10) `GET …/commits/{ref}/status` отдаёт в `statuses`
   объекты `Simple Commit Status` без `creator`, а `GET …/commits/{ref}/statuses` — массив
   объектов `Status` с полем `creator` (`null` или пользователь с `login` и `type`). Фактический
   ответ (16.12.2026, открытый репозиторий): combined status отдаёт статус без `creator`, список
   статусов того же коммита — с `creator`. Поэтому адаптер читает `commits/{sha}/statuses`
   (`forEachPage` с пустым именем поля — список отдаёт сам массив). Отсутствие `creator`
   прочиталось бы как «не отчёт приложения», то есть как ожидание, а не как ложный успех.
5. **Статус, поставленный от учётной записи человека, проверкой приложения не является.** В
   том же открытом репозитории статусы CircleCI и Semaphore создали пользователи (`type` =
   `User`, логины людей): сервис, который отчитывается токеном пользователя, под источник
   `github-app` с приложением не подходит, как его ни назови в политике. Это следствие решения
   владельца проверять создателя, а не ошибка адаптера; при подключении такого сервиса вопрос
   возвращается к владельцу.
6. Не проверено на живом ответе: статус, созданный ботом стороннего приложения (`type` = `Bot`,
   login `<slug>[bot]`), в открытых репозиториях не найден. При первом подключении приложения,
   которое отчитывается статусом, сверить `creator` в `commits/{sha}/statuses` с `app` политики.
7. Наблюдение `Check` (результат для диспетчера) приложение не переносит: источник и имя
   обязательной проверки приходят из политики, формат наблюдения не менялся.

## Учёт проверок приложений включается явно (#102)

Владелец ТП решает ключом политики `app_checks`, учитывать ли проверки сторонних приложений.
Ключ логический, по умолчанию «нет»: опущенный ключ равен `false`. Пока он «нет», наблюдается
только то, что приходит заданиями GitHub Actions, — как в M2-01: запросов к
`commits/{sha}/check-runs` и `commits/{sha}/statuses` нет, даже если приложение что-то отчитало.

«Нет» — в списке проверок только задания Actions, ключ опущен или равен `false`:

```json
"checks": [{"source": "github-actions", "name": "check"}]
```

«Да» — проверка приложения закреплена за приложением (ключ `app`, M2-13) и ключ включён:

```json
"app_checks": true,
"checks": [{"source": "github-actions", "name": "check"},
           {"source": "github-app", "name": "GitGuardian", "app": "gitguardian"}]
```

1. Проверка `github-app` в списке при выключенном ключе — политика недействительна (`ErrInvalid`),
   а не молчаливый пропуск: список настроен, но его никто не читает. Причина называет путь, ключ
   и проверку: `политика <путь>: недействительна: ключ app_checks: учёт проверок приложений
   выключен, а в списке есть проверка "GitGuardian" источника github-app (checks[1]); включите
   "app_checks": true или уберите проверку из checks`. Ошибка видна до первого действия: `connect`
   и команды диспетчера читают политику до обращения к GitHub.
2. Ключ иного типа — строка, число, `null` — `ErrInvalid`: `ключ app_checks: ожидается
   логическое значение, а в файле строка`.
3. Ключ `true` без проверки `github-app` в списке — действительная политика: наблюдать нечего.
   Убрать проверку приложения на время можно одним элементом списка, не трогая ключ.
4. Ключ знает только политика (`parse` читает его, `checksOf` сверяет со списком). Адаптер
   (`RequiredChecks`) ключа не получает и по-прежнему идёт к check runs и статусам, когда в
   списке есть `github-app`: до адаптера такая проверка доходит только при включённом ключе.
   Допуск к мержу (M2-09) читает список проверок политики, а ключ не определяет.
5. Сам элемент списка проверяется до сверки с ключом: у `{"source": "github-app", "name": "x"}`
   без `app` при выключенном ключе причина — про `checks[0].app`, а не про `app_checks`.
6. Прежние тесты с проверкой `github-app` в политике после введения ключа падают с причиной
   про `app_checks`: им нужен `"app_checks": true`, ослаблять проверку ключа ради них не нужно.

## Проверка

`TestRequiredChecks` (случаи «a job of Actions listed as a check run is not the check
of the application», «… of one name have a state each», «… passed on B is not the check of the
merge commit M», «check runs continued on the next page», «statuses continued on the next page»,
«a check run without an application is not the check of the application», «check runs of another
application and of Actions are not the check bound to the application», «the success of another
application does not cover the failure of the application bound», «a commit status set by a
person is not the check of the application», «a commit status made by Actions …», «every check
takes the reports of the application it is bound to alone»), `TestRequiredChecksAccessError`
(«statuses answer is an object, not a list», «statuses answer with an item that is not a
status», «statuses forbidden next to the passed check run of the application»),
`TestRequiredChecksInvalidInputMakesNoRequest` («application missing», «application is
Actions»), `TestLoadRefusesWhatCannotBeUsed` (`policy_test.go`: «check of an application
without an application», «… bound to Actions», «application next to a job of Actions»),
`TestLoadKeepsTheSourceOfEveryCheck`, `TestTheChecksOfAnApplicationReachTheAdapterWithTheirSource`
(`dispatch_test.go`), `TestRegisteredProjectObservesTheCheckOfAnApplicationFromThePolicy`
(`main_test.go`).

Ключ `app_checks` (#102): `TestLoadTurnsTheChecksOfApplicationsOnByTheKey`,
`TestLoadRefusesWhatCannotBeUsed` («app_checks of the wrong type», «app_checks a number»,
«app_checks missing its value»), `TestLoadReturnsTheManualDefaultsForTheFlagsThatAreAbsent`
(`policy_test.go`); `TestRegisteredProjectObservesTheCheckOfAnApplicationFromThePolicy` —
первая фаза с выключенным ключом: только запуски и задания Actions,
`TestPolicyThatCannotBeUsedBlocksTheNewActionsOfTheProject` («check of an application while
their observation is off», «app_checks of the wrong type»),
`TestConnectRegistersTheProjectWithItsPolicy` («check of an application while their observation
is off») (`main_test.go`).
