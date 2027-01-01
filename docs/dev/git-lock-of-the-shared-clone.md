# Параллельный старт задач: общий клон под одной блокировкой, блокировка Git — ограниченным повтором

Компоненты и пути: Рабочее окружение — `cmd/kilo-man/internal/runner/workspace.go`
(`Workspace.Prepare`, `create`, `exclusive`, `lockClone`, `gitLocked`, `gitEnvironment`,
`onRepeat`, `lockPace`, `cloneLockPace`, `ErrCloneBusy`, `ErrGitLocked`), `runner/update.go`
(`UpdateBranch` — prune, add и fetch под той же блокировкой; `gitOfTheCoordinator` — та же среда
команд), `runner/executor.go` (поле `lock` — темп ожиданий исполнителя); служба —
`cmd/kilo-man/internal/dispatch/dispatch.go` (`develop` — причина `Assign` в ошибке шага,
`failedFirstCall` — вызов, упавший до роли с причиной блокировки, к человеку),
`dispatch/service.go` (`Round` — шаг с ошибкой не останавливает раунд). Смежные заметки:
[recover-after-restart](recover-after-restart.md) (первый вызов, упавший до роли),
[resource-holds](resource-holds.md) (сериализация задач по ресурсу — про очередь, не про Git),
[runner-tests-parallel](runner-tests-parallel.md).

## Что случилось

До #261 две задачи, стартующие одновременно, готовили свои worktree в общем клоне `/work/tp`
каждая своим `git fetch` и `git worktree add -b`. Взаимная блокировка — `.git/config.lock`:
`worktree add -b` записывает в конфигурацию клона upstream новой ветки и берёт эту блокировку
на миллисекунды. На стенде 3–4 из 12 параллельных подготовок падали с
`error: could not lock config file .git/config: File exists` /
`error: unable to write upstream branch configuration`, выход 255. В контейнерном режиме такой
вызов кончается до роли → `failedFirstCall` → попытка уходит к человеку с первой же блокировки
(ночной пример — старт #242 в общем клоне).

Вторая ловушка: после сбоя на `config.lock` ветка **уже создана**, а каталога worktree нет.
Наивный повтор той же команды падает навсегда: `fatal: a branch named '…' already exists`.

Третья: `git fetch` падает от чужой блокировки (`cannot lock ref 'refs/remotes/origin/develop':
… File exists`, выход 1) только когда база реально подвинулась и ref нужно обновить; прочие
`.lock` (`FETCH_HEAD.lock`, `packed-refs.lock`, `shallow.lock`, `index.lock`) fetch не мешают.

## Как распознать

- Причина вызова или шага содержит `could not lock config file .git/config: File exists`,
  `cannot lock ref …: Unable to create '…lock': File exists` или `Unable to create '…lock':
  File exists` — это блокировка Git другого процесса (роль, человек, gc в клоне), а не сбой КМ.
- `Git не освободил блокировку другого процесса: повторов N с паузой P: <вывод git>` —
  `runner.ErrGitLocked`: повторы исчерпаны, блокировка осталась на месте, причина видна в
  шаге и в записи вызова.
- `общий клон занят: блокировка <клон>/.git/kilo-man.lock удержана дольше W` —
  `runner.ErrCloneBusy`: другой координатор или контейнер ТП держал клон дольше ожидания.
- В клоне появился файл `.git/kilo-man.lock` — это блокировка КМ, не Git: она пустая, её никто
  не удаляет, и Git она не мешает. Убивать контейнер ради неё не нужно.

## Как правильно

1. **Одна блокировка на клон.** `Prepare` (и prune/add/fetch в `UpdateBranch`) идёт под
   `flock` файла `<клон>/.git/kilo-man.lock` (`lockClone`). Файл лежит в клоне, поэтому каждый
   процесс и контейнер ТП, видящий `/work/tp`, видит один и тот же inode, и ядро отдаёт
   блокировку одному; с концом держателя — хоть по SIGKILL — ядро забирает её само, остаётся
   ничего. Ожидание ограничено `lockPace.wait` (прод: 2 минуты) и ctx. Клон, которого нет, не
   запирается: делить нечего, операция сама назовёт отсутствующий клон (прежняя причина
   `fetch в <клон>: …` сохранена — на неё смотрят тесты первого вызова).
2. **Блокировка Git — ограниченный повтор.** Вывод git с `File exists` и `lock`/`Unable to create`
   (`gitLocked`) даёт повтор: не более `lockPace.retries` (прод: 3) с паузой `pause` (прод: 5 с).
   Другие ошибки возвращаются как есть. На исчерпании — `ErrGitLocked` с числом повторов и
   выводом git. Попытка при этом не трогается: в контейнерном режиме вызов повторяется внутри
   исполнителя, в локальном — `Assign` падает причиной шага, а следующий раунд службы идёт
   дальше по другим задачам.
3. **Перед повтором результат читается.** `create` каждый раз смотрит состояние: каталог уже
   есть — только `Verify`; ветка уже есть — `worktree add <путь> <ветка>` без `-b`. Поэтому
   блокировка `config.lock`, не снимаясь, перестаёт мешать после первой же неудачи: ветка
   создана, worktree на существующую ветку конфигурацию не пишет.
4. **Чужие блокировки не удаляются.** КМ не отличает блокировку активного процесса от
   оставленной мёртвым (файлы `.lock` Git пусты, держателя в них нет), поэтому не трогает ни ту,
   ни другую: только ждёт ограниченно и называет причину. Удаляет их тот, кто их оставил.
5. **После подготовки роли работают параллельно.** Блокировка клона держится только на время
   fetch/add: свои index, HEAD и `FETCH_HEAD` у worktree свои, роли в независимых worktree друг
   другу не мешают.
6. **Среда команд Git — `LC_ALL=C`** (`gitEnvironment`, обе функции запуска git): `gitLocked`
   читает английское «File exists», а git переводит сообщения по локали исполнителя. `LC_ALL`
   и `LC_MESSAGES` окружения выбрасываются: glibc читает первую запись имени, дописанная в конец
   не победила бы.
7. **Темп в тестах.** `Workspace{Lock: lockPace{…}}` и `Executor.lock` (нулевое значение —
   прод-темп `cloneLockPace`). Число повторов тест читает через `onRepeat` (пакетная переменная,
   `countRepeats` в `workspace_test.go` ставит и восстанавливает её): без него тест на
   `config.lock` прошёл бы и без повтора на версии git, где `worktree add -b` не пишет
   конфигурацию. Держатель блокировки в другом процессе — `TestLockHelperProcess` через
   `os.Args[0] -test.run`, как стенд Kilo: держатель, убитый в удержании, ничего не оставляет.
   Стенд контейнеров с настоящими исполнителями — `standFixture` (`container_stand_test.go`):
   адрес исполнителя выбирается по номеру вызова, рестарт координатора — новый `Calls` над тем же
   стендом, а `now = +час` закрывает окно запуска, чтобы `Recheck` не ждал его. Сценарий `hold`
   стенда Kilo держит `--version` (проверка после подготовки, до роли) и пишет pid в `prepared`:
   рестарт стенда убивает этот процесс `SIGKILL` и ждёт, пока в worktree никого не останется —
   иначе подтверждение остановки следующего вызова найдёт его по каталогу. Два стенда Kilo в
   одном тесте — `pinnedKilo`: сценарий закреплён в обёртке, а не в `KILO_TEST_CLI` процесса.
   В тестах службы вызов, упавший до роли с причиной, собирает `endedBeforeTheRole`: отчёт
   (`SaveCallReport`) записывает причину, а `SettleCall` пишет её поверх — причину нужно дать и
   туда, как `settle` исполнителя делает с отчётом; иначе диспетчер видит вызов без причины и
   уходит в `waiting-pr`, а не к человеку.

Проверки: `runner/workspace_test.go` — `TestPrepareReadsTheResultOfTheRunThatFailedOnALockOfGit`
(`config.lock` не снимается, работа завершена, одна ветка, ровно один повтор),
`TestPrepareReportsTheLockKeptAfterTheRepeats` (блокировка ref при подвинувшейся базе →
`ErrGitLocked` после двух повторов, блокировка сохранена, ничего не создано; после её конца —
успех), `TestTheCloneLockIsSharedByTheProcessesOfTheProject` (другой процесс: ожидание,
`ErrCloneBusy` с путём, мёртвый держатель), `TestPrepareOfManyTasksInOneClone` (12 задач сразу,
база подвинута — каждый fetch обновляет ref); `runner/container_stand_test.go` —
`TestTheStandStartsTwoTasksAtOnceInOneClone`, `TestTheStandKeepsTheTaskThroughALockOfGit`,
`TestTheStandRestartsBetweenThePreparationAndTheRole`; `dispatch/parallel_test.go` —
`TestTheServiceGoesOnWithTheIndependentTaskWhileAGitLockStopsAnother` (локальный режим: причина
в шаге, попытка в developing, независимая выдана) и
`TestTheServiceGivesTheFreedSlotToTheIndependentTaskWhenAGitLockEndsTheFirstCall`
(контейнерный режим: вызов A упал до роли с причиной блокировки → A к человеку, слот свободен,
B зарезервирована в него и выдана).
