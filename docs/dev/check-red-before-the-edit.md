# make check красен до правок: на хосте заняты пути тестов deploy_test.go и нет docker

Компоненты и пути: разработка КМ — цели `make` в `Makefile`, тесты `cmd/kilo-man/deploy_test.go`
(`TestDispatchSendsTheFirstCallTheExecutorEndedBeforeItsProcessToTheHuman`,
`TestComposePublishesThePanelPortOfTheEnvironment`,
`TestComposeGivesTheLeadingServiceTheCloneOfTheProject`), подготовка worktree —
`cmd/kilo-man/internal/runner/workspace.go` (`Workspace.Prepare`, `Verify`)

## Что случилось

При выполнении issue #140 в worktree `/work/issue-140` под управлением КМ `make check` на
нетронутом `origin/develop` (4e09b27) падал в пакете `cmd/kilo-man` на двух тестах, остальные
пакеты были зелёные:

- `TestDispatchSendsTheFirstCallTheExecutorEndedBeforeItsProcessToTheHuman` — причина в результате
  не содержит `fetch`, а содержит `фактические каталог или ветка отличаются от назначенных:
  /work/issue-9 не является рабочим каталогом Git: git rev-parse --show-toplevel: exit status 128:
  fatal: not a git repository: /work/tp/.git/worktrees/issue-9`;
- `TestComposePublishesThePanelPortOfTheEnvironment` — `exec: "docker": executable file not
  found in $PATH`.

Первый тест работает с настоящим исполнителем по фиксированным путям `/work/tp` и
`/work/issue-9` и ждёт, что работа падает на `fetch` в отсутствующем `/work/tp`. На этом хосте
`/work/issue-9` уже есть — по тексту ошибки это оставшийся worktree, чей `.git` смотрит на
исчезнувший `/work/tp/.git/worktrees/issue-9`. `Workspace.Prepare` тогда пропускает `fetch` и
падает позже, в `Verify`, с другим текстом. Сам каталог не смотрели: он вне worktree задачи.
Второму тесту нужен `docker compose` в `PATH`, а его на хосте нет.

С задачей #133 первый тест берёт пути ТП и worktree из `t.TempDir()`: занятый `/work/issue-9` на
него не действует, и на таком хосте без `docker` до правок красен только тест compose. Другой вид
того же отказа был на стенде — «Kilo CLI не ответил на --version» вместо `fetch`: worktree по
фиксированному пути цел и на нужной ветке, `Verify` проходит, до `fetch` дела нет, и отказ даёт
`Kilo.Check` с путём CLI из каталога теста. Этот вид сведён по коду, прогоном подтверждён только
первый. Вернулся один из этих текстов — в тесте снова стоит настоящий путь машины прогона.

К issue #195 (28.12.2026, worktree `/work/issue-195`) на хосте без docker до правок падают уже
два теста compose в `deploy_test.go`: `TestComposePublishesThePanelPortOfTheEnvironment` и
`TestComposeGivesTheLeadingServiceTheCloneOfTheProject` — оба запускают `docker compose config`;
остальные пакеты и `make lint` зелёные. То же после правок: состав отказов не изменился.

## Как распознать

`make check` останавливается на `make test` с `FAIL github.com/MinistrBob/kilo-man/cmd/kilo-man`,
в выводе — те же тесты (`exec: "docker": executable file not found in $PATH`), после задачи #133 —
только тесты compose без docker, с #195 их два. Правок в затронутых файлах при этом может не быть
вовсе.

## Как правильно

1. До первой правки запустить `make check` на нетронутом develop и запомнить, что падает. Это
   база для сравнения: после правок должны остаться те же отказы и не появиться новые.
2. В отчёте и в описании PR писать фактически: какие тесты падают на этом хосте до правок и по
   какой причине, а что подтверждено (`make lint`, `make build`, `make secrets`, остальные тесты).
   Арбитр — CI в чистой среде: он запускает те же цели там, где `/work/issue-9` нет и `docker`
   есть. Писать «make check прошёл», если он не прошёл, нельзя.
3. Не удалять и не менять `/work/issue-9` из сессии роли: каталог вне worktree задачи, и кто его
   держит — неизвестно. Тест, которому мешает такой каталог, переводят на пути из `t.TempDir()`
   (задача #133), а не убирают каталог.
4. Есть ли `docker` на хосте, показывает сама make без команд оболочки — как в
   [make-only-shell.md](make-only-shell.md), пункт 6:
   `make --eval='$(info DOCKER=$(wildcard /usr/bin/docker /usr/local/bin/docker))' -n deps`.
5. Остальное на таком хосте подтверждают пропуском хостовых тестов — имена через `|`
   одним аргументом в кавычках, как `-run` в пункте 7 заметки про make:
   `make test "GOFLAGS=-skip=TestDispatchSendsTheFirstCallTheExecutorEndedBeforeItsProcessToTheHuman|TestComposePublishesThePanelPortOfTheEnvironment|TestComposeGivesTheLeadingServiceTheCloneOfTheProject"`
   (на хосте без docker хватает двух последних имён). Цель `check` останавливается на `test`,
   поэтому `make build` и `make secrets` запускают отдельно. Так сделано в issue #138: оба
   хостовых теста падали до правок и после, все прочие пакеты и три остальные цели зелёные; так
   же в issue #195 — с двумя тестами compose.
