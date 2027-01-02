# Грабли проекта

Сюда записывается то, на что агент или человек наступил и что неочевидно из кода. Для задачи открой заметки по ссылкам из issue и описания компонента. Если ссылки ещё нет, поищи в этом каталоге название компонента, путь к коду или симптом. Общие для всего проекта правила находятся в `AGENTS.md`.

Один файл на тему. Формат:

```
# <Коротко, что не так>

Компоненты и пути: <названия из карты и пути к затронутому коду>

## Что случилось

## Как распознать

## Как правильно
```

Если грабли можно поймать механически — лучше добавить проверку в `make check`, а здесь оставить ссылку на неё.

Developer указывает новую заметку в описании своего PR. При следующем планировании работ по этому компоненту planner добавляет ссылку в карту. Старые заметки без указания компонента можно привязать тем же способом, когда они понадобятся.

## Заметки

Каталог по файлам; новую заметку добавляют сюда одной строкой.

- [app-checks-vs-actions-check-runs.md](app-checks-vs-actions-check-runs.md) — задание Actions и проверка приложения различаются по источнику.
- [call-output-verdict.md](call-output-verdict.md) — полный вывод вызова читается как JSON-строки событий.
- [call-timeout-counts-from-start.md](call-timeout-counts-from-start.md) — таймаут вызова идёт с начала вызова: под нагрузкой стенд-роль не успевает запустить потомка.
- [check-red-before-the-edit.md](check-red-before-the-edit.md) — make check красен до правок: на хосте заняты пути тестов deploy_test.go и нет docker.
- [coordinator-token.md](coordinator-token.md) — токен координатора: у агентов нет учётных данных КМ.
- [completed-outside-the-service.md](completed-outside-the-service.md) — задача завершена или отменена вне службы: попытка в `needs-human` и `unsuccessful` читает GitHub снова, слитый вручную PR завершает её по трём свидетельствам (Compare, CI push на коммите мержа, событие закрытия), `not planned` — отмена; панель различает стадию и статус.
- [exception-and-limited-retry.md](exception-and-limited-retry.md) — флаг `human.exception`, ограниченный повтор, смысл `approve` и `reject`, комментарии вызовов ролей.
- [exec-shared-writer.md](exec-shared-writer.md) — один буфер на Stdout и Stderr теряет вывод.
- [git-lock-of-the-shared-clone.md](git-lock-of-the-shared-clone.md) — параллельный старт задач в общем клоне: одна блокировка клона (`flock` `.git/kilo-man.lock`) для процессов и контейнеров ТП, блокировка Git — ограниченным повтором с чтением результата сбоя (ветка уже создана → worktree на неё), чужие `.lock` не удаляются.
- [human-decision-answer-format.md](human-decision-answer-format.md) — строка решения и её разбор.
- [issue-closing-after-merge.md](issue-closing-after-merge.md) — закрытие issue после мержа: стадия `closing`, событие закрытия после результата, флаг `human.close_issue`, ссылки закрытия в PR.
- [kilosqlite-readonly-sample.md](kilosqlite-readonly-sample.md) — база Kilo в WAL не блокирует читателя `mode=ro`; ошибка занятости приходит из сверки формата.
- [make-only-shell.md](make-only-shell.md) — в сессии под КМ нет gofmt и rm.
- [merge-admission-by-policy.md](merge-admission-by-policy.md) — допуск к мержу по политике: `human.pr`, `human.protected`, ключ `gates`, защита от подмены PASS.
- [notice-after-policy-change.md](notice-after-policy-change.md) — смена политики не делает обращение нерешаемым: без ответа оно переиздаётся под действующей версией, а решение прежней версии снимается правилом 003 и спрашивается заново.
- [notice-keeps-defaults-and-flags.md](notice-keeps-defaults-and-flags.md) — обращение и решение хранят версию умолчаний и свёртку действующих флагов (миграция 8): правка умолчаний заменяет вопрос только при изменении флагов, пустая свёртка — запись прежней программы.
- [panel-entry-and-readonly-store.md](panel-entry-and-readonly-store.md) — панель открывает базу на каждый запрос: только чтение — кодом (`OpenReadonly`), а каталог данных с записи 006 смонтирован панели на запись — файлы настроек и журнал она пишет.
- [panel-model-address-carries-filter.md](panel-model-address-carries-filter.md) — адрес модели обзора обязан нести `milestone`, `stage`, `sort` адреса страницы, иначе сервис отвечает списком без фильтра; подмена `fetch` в `App.test.ts` ищет адрес строкой целиком — модель в тесте подают по адресу с параметрами.
- [panel-project-fixtures.md](panel-project-fixtures.md) — фикстуры панели содержат «kilo-man» (проект `MinistrBob/kilo-man`) и `owner` (ветка задачи 15) в данных: проверка отсутствия названия программы — на фикстуре одного проекта, имени владельца — со своим именем `NewAuth`; пункты дерева идут с новой строки.
- [panel-rename-over-a-mount-and-form-version.md](panel-rename-over-a-mount-and-form-version.md) — замена файла настроек — переименованием, поэтому каталог данных монтируется `web` целиком, а не файлы по одному (точка монтирования не переживает переименования); версия формы — SHA-256 файла, без поля `version` и с прежней версией — 409.
- [panel-saving-form-and-content-check.md](panel-saving-form-and-content-check.md) — сохранение настроек: `curl -F` шлёт multipart, а файл до записи проверяет `policy` по содержимому (`CheckPolicy`, `CheckDefaults`); 303 — не `moved`; шаблон `GET` рядом с `POST` адреса настроек.
- [reissue-by-label-after-unsuccessful.md](reissue-by-label-after-unsuccessful.md) — метка `status:ready`, поставленная снова после конца попытки без успеха, выдаёт задачу снова: `store.Reissue`, `queue.putAgain`.
- [readonly-command-leaves-wal-files.md](readonly-command-leaves-wal-files.md) — команда только чтения оставляет у базы файлы `-wal` и `-shm`: «база не изменилась» — главный файл, а не снимок каталога.
- [ready-label-poll.md](ready-label-poll.md) — правка тела issue после метки и сверка чтения перед резервом.
- [recover-after-restart.md](recover-after-restart.md) — сверка остановок и прерванные вызовы.
- [remark-outcome-by-stored-records.md](remark-outcome-by-stored-records.md) — исход замечаний по сохранённым записям.
- [reserve-repeat-keeps-identifiers.md](reserve-repeat-keeps-identifiers.md) — повтор резервирования и ключи политики.
- [resource-holds.md](resource-holds.md) — пересекающиеся пути из раздела «Затрагивает» и общий ресурс сериализуют задачи: удержания выводятся из записей попыток, проверка в транзакции резерва; предшественник вне КМ подтверждается закрытием как `completed`, отменённый держит потомков.
- [review-without-verdict.md](review-without-verdict.md) — вызов reviewer без вердикта.
- [role-prompt-outside-its-commands.md](role-prompt-outside-its-commands.md) — задание роли вышло за пределы её команд.
- [second-round-verdict.md](second-round-verdict.md) — вердикт повторного раунда со ссылкой на прежний комментарий: ключ пункта читается по обсуждению PR, FAIL прежнего HEAD не удерживает мерж, «продолжить» не повторяет ревью того же HEAD.
- [service-leading-the-task.md](service-leading-the-task.md) — служба сама ведёт задачу: право на шаг в SQLite, раунды, слот вызова, барьер ветки, обращения при удержаниях допуска; вызов передаётся исполнителю, и раунд не ждёт его конца (`runner.Handover`).
- [sessions-only-export-tests.md](sessions-only-export-tests.md) — проверки исполнителя выгрузки: многоточие в номере сессии примера, стенд Kilo CLI молчит без `KILO_MAN_TEST_KILO`, `Decoder.More` глотает обрыв между строками.
- [runner-tests-parallel.md](runner-tests-parallel.md) — параллельные прогоны тестов runner.
- [stopped-developer-without-pr.md](stopped-developer-without-pr.md) — таймаут ожидания PR и снимок диффа.
- [ui-mount-keeps-target-content.md](ui-mount-keeps-target-content.md) — Svelte mount не очищает корневой элемент: текст загрузки убирает вход; поиск `style=` по исходникам — подстрока.
- [unconfirmed-stop.md](unconfirmed-stop.md) — пустой поиск по /proc не подтверждает остановку.
- [usage-text-after-merge.md](usage-text-after-merge.md) — слияние веток теряет команду из текста использования.
- [versioned-migrations.md](versioned-migrations.md) — версионированные миграции.
- [working-branch-with-slash.md](working-branch-with-slash.md) — рабочая ветка с «/» в имени.
