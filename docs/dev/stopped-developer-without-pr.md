# Остановленный developer без PR: ожидание ограничено таймаутом ТП и сохраняет снимок диффа

Компоненты и пути: Диспетчер — `cmd/kilo-man/internal/dispatch/dispatch.go` (`findPull`,
`callEnded`, `waitingPull`, `waitPull`, `snapshot`, `fill`, `waitedPull`, `waitedFor`, `waitEnd`,
`waitBound`, `pullWaitEnded`, `keptDiff`, интерфейс `Changes`, поля `Dispatcher.now` и
`Dispatcher.workspace`), `recover.go` (`recoveredDeveloping`); исполнитель ролей —
`cmd/kilo-man/internal/runner/changes.go` (`Changes`, `ErrNoWorktree`, `freshNames`,
`freshFiles`, `readFresh`, пределы `freshFileLimit` и `freshTotalLimit`); хранилище —
`cmd/kilo-man/internal/store/snapshot.go` (таблица `snapshots`, `SaveSnapshot`, `Snapshot`).

## Что случилось

Вызов developer с сессией не подпадает под `failedBeforeStart`, поэтому без PR попытка уходила в
`waiting-pr` «PR не найден» и оставалась там вечно: каждый следующий шаг возвращал сохранённое
состояние, ничего не проверяя, кроме наличия PR. Остановка модели с ошибкой, успешный выход без
PR и вызов, оборванный перезапуском, вели себя одинаково — бесконечным ожиданием (#57).

## Как распознать

Попытка стоит в `waiting-pr` с причиной «вызов developer завершён …, PR … не найден» дольше
таймаута, метки `status:needs-human` нет, в журнале одна запись ожидания. В базе нет таблицы
`snapshots` (база создана прежней схемой до первого открытия координатором этой версии).

## Как правильно

1. Ожидание PR ограничено таймаутом ТП — `dispatch.Config.Timeout` (тот же предел, что и у
   одного вызова, `--timeout`, по умолчанию 30m). Отдельного ключа политики нет: его некуда
   передать без правки `main.go`, а существующий предел уже приходит в диспетчер. Отсчёт — от
   конца вызова (`calls.finished_at`: у вызова, остановку которого подтвердила сверка, это время
   подтверждения); если время в записи пусто — от записи ожидания в журнале. Таймаут считается
   только в шаге `Step` по ответу GitHub «PR нет» (`ErrNotFound`): любой другой сбой GitHub
   возвращает ошибку шага до всех записей — недоступность GitHub не доказывает отсутствие PR.
   До таймаута шаг ничего не пишет и дифф не спрашивает повторно; после — `needs-human` с меткой
   и причиной «таймаут ТП … с конца вызова, PR … не найден: <исходная причина вызова>; снимок
   worktree: …». Дальше — разбор по флагу `human.exception` (#62): обращение к владельцу или
   завершение без успеха, см. `exception-and-limited-retry.md`. Ожидание
   по таймауту — не ожидание неподтверждённой остановки: `Recheck` отвечает
   `ErrNoInterruptedCall`, как для причины вызова.
2. Запасная граница: запись ожидания, не называющая вызова (через диспетчер такие не возникают),
   ограничена временем самой записи плюс таймаут ТП (`waitedFor` отдаёт нулевой вызов и время
   записи, `waitEnd` считает от него); после неё — `needs-human` с причиной «запись ожидания не
   называет вызова developer». Без единой записи в журнале считать не от чего — ожидание стоит.
3. Снимок локального диффа берётся один раз на остановку — когда вызов остановлен и GitHub
   сказал, что PR нет, — и всегда **до всех записей в журнале**. Прямой шаг: `findPull` →
   `waitingPull` (снимок, затем запись ожидания). Сверка `recoveredDeveloping`: GitHub → снимок
   → снятие метки → запись о прерывании → запись ожидания (`waitPull`). Отказ снимка — чтение
   worktree (`Dispatcher.workspace`) или `SaveSnapshot` — даёт ошибку шага без единой записи:
   вызов остаётся без записи, следующий `Step` находит его через `UnjournaledCall` и повторяет
   сверку, а не выдаёт второго developer. Между записью о прерывании и записью ожидания остаётся
   единственная запись стадии, как до правки: окно существовало и не расширено.
4. Содержимое снимка (`runner.Calls.Changes`): `git branch --show-current`, `rev-parse HEAD`,
   `diff HEAD`, затем имена файлов вне индекса (`ls-files --others --exclude-standard -z`:
   разделитель NUL, имя приходит как есть) и содержимое каждого файла под заголовком
   `=== <имя> ===`. Файлы читаются как файлы (`os.Open`), индекс не трогается, права агентов не
   расширяются. Пределы: файл до 64 КиБ (`freshFileLimit`) и всего до 1 МиБ содержимого таких
   файлов на снимок (`freshTotalLimit`); сверх предела, символическая ссылка, не обычный файл и
   не текст (невалидный UTF-8 или NUL) остаются именем с причиной вместо содержимого. Запись
   `snapshots` с ключом по попытке называет вызов, ветку, коммит, дифф и время; повторная запись
   заменяет прежнюю. Дифф, который исполнитель не смог прочитать, **не останавливает ожидание**:
   в `note` снимка остаётся причина, и разбор по таймауту получает её. Ветка, отличная от
   назначенной, тоже попадает в `note`. Снимок не берётся, пока остановка не подтверждена: к PR
   и worktree не прикасаются до подтверждения, слот удержан.
5. Интерфейс исполнителя расширен **необязательной** способностью: `dispatch.Changes` получается
   из `Roles` утверждением типа. Добавить метод в сам `dispatch.Roles` нельзя, не правя тесты
   `cmd/kilo-man` (`fixedRoles` в `deploy_test.go` — подмена исполнителя вне границ задачи);
   подмена без способности оставляет в снимке причину «исполнитель не сообщает локальный дифф».
   Для отказа чтения worktree в тесте служит поле `Dispatcher.workspace` (по умолчанию
   `st.Workspace`), для отказа `SaveSnapshot` — триггер `RAISE(ABORT)` на таблице `snapshots`
   через второе соединение к базе стенда (`refusedSnapshots` в `stopped_test.go`).
6. Контейнерный режим — остаток способа: worktree лежит в контейнере вызова, который запуск
   удаляет после подтверждения остановки, поэтому `Calls.Changes` отвечает `ErrNoWorktree`, и
   снимок хранит причину отсутствия диффа. Считывание диффа внутри исполнителя до удаления
   контейнера — отдельная задача (ждёт решения владельца, раунд 1 ревью PR #96, пункт 1).
7. Таблица `snapshots` добавлена в базовую схему (`snapshotSchema` в списке частей `Open` и
   `referenceSchema`), а не версионной миграцией: тесты `store/migration_test.go` и
   `cmd/kilo-man/main_test.go` закрепляют ровно одну записанную миграцию, а второй файл вне
   границ задачи. Для прежней базы соединение чтения отвечает `ErrSchema`, пока координатор этой
   версии её не открыл, — как для любого нового столбца.
8. Порядок в сверке прежний: исполнитель → GitHub → записи; окно между записью о прерывании и
   записью ожидания (`interrupted` → `waitPull`) существовало и до правки и не расширено.
9. Проверка (`cmd/kilo-man/internal/dispatch/stopped_test.go`):
   `TestStoppedDeveloperWithAPullRequestContinuesTheCycle` (прямой шаг, `Recover`, `Recheck`,
   `Step`: PR и ветка сохранены, без снимка и выдачи),
   `TestStoppedDeveloperWithoutAPullRequestWaitsNoLongerThanTheTimeout` (снимок связан с
   попыткой и вызовом, ожидание до таймаута, разбор с исходной причиной после, PR до таймаута,
   путь после перезапуска),
   `TestDeveloperThatEndedWithoutAPullRequestWaitsUntilTheTimeout` (успешный выход),
   `TestSnapshotOfTheWorktreeNamesWhatItCouldNotRead` (непрочитанный дифф, другая ветка),
   `TestUnknownStopHoldsTheSlotUntilTheStopIsConfirmed` (слот удержан до подтверждения,
   освобождён после, снимок берётся после подтверждения),
   `TestGitHubFailureDoesNotEndTheWaitForAPullRequest` (отказ GitHub до и после записи
   ожидания),
   `TestFailedSnapshotInTheCheckLeavesTheCallToBeFoundAgain` (отказ `SaveSnapshot` и отказ
   чтения worktree при `Recover`, `Recheck`, `Step` и на прямом шаге: ошибка без записей,
   следующий `Step` — к ожиданию PR без второго developer),
   `TestWaitingEntryWithoutACallEndsByTheTimeoutOfTheEntry` (запись без вызова после запасной
   границы — к разбору). Исполнитель: `TestChangesReportTheUncommittedChangesOfTheWorktree`
   и `TestFreshFilesKeepContentsWithinTheTotalLimit`
   (`internal/runner/changes_test.go`). Хранилище:
   `TestSnapshotKeepsTheLocalDiffWithTheAttempt` (`internal/store/snapshot_test.go`).
