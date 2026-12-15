# Рабочая ветка с «/» в имени: для Git — полная ссылка, для GitHub — имя без удалённого хранилища

Компоненты и пути: CLI — `cmd/kilo-man/main.go` (`prBranch`, флаг `--base` команд `dispatch`,
`admit`, `merge`); диспетчер — `cmd/kilo-man/internal/dispatch/dispatch.go` (`Config.Base`,
`findPull`, `savePull`), `message.go` (`firstMessage`); исполнитель —
`cmd/kilo-man/internal/runner/workspace.go` (`Workspace.Base`, `Prepare`).

## Что случилось

На стенде сквозной приёмки рабочая ветка ТП — `e2e/m1`, флаги `--base origin/e2e/m1`. Роль
developer открыла PR #40 с базой `e2e/m1`, а шаг диспетчера ответил «вызов developer завершён,
PR с веткой feature/37-e2e-m1 в origin/e2e/m1 не найден» и оставил попытку в `waiting-pr` до
человека. `prBranch` отделял первый компонент ссылки, только если в остатке не было «/»
(`origin/develop` → `develop`), а для `origin/e2e/m1` возвращал всю ссылку: поиск PR шёл с базой
`origin/e2e/m1`, и роль получала в сообщении «базовая ветка PR: origin/e2e/m1». То же ждало любую
рабочую ветку вида `release/1.0`.

## Как распознать

Попытка стоит в `waiting-pr` с причиной «PR … не найден», хотя PR существует; в причине и в
сообщении роли база названа ссылкой с удалённым хранилищем (`origin/…`); подмена GitHub видит
запрос `GET /pulls?base=origin%2Fe2e%2Fm1`.

## Как правильно

`--base` — одна ссылка для двух потребителей. Git получает её целиком: `Workspace.Prepare` делает
`fetch origin` и `worktree add` от `origin/e2e/m1`. GitHub получает имя ветки без удалённого
хранилища: `PullRequestByHead` и `BranchHead` ищут по `e2e/m1`, и это же имя уходит в сообщение
роли. `prBranch` отрезает первый компонент ссылки с «/» как имя удалённого хранилища, имя без
«/» остаётся как есть (`develop` → `develop`). Поэтому ветка с «/» в имени указывается только
вместе с удалённым хранилищем: `--base release/1.0` дало бы базу PR `1.0` — без клона под рукой
диспетчер не отличит удалённое хранилище от части имени ветки, а в контейнерном режиме клона у
координатора нет. Оговорка стоит в описании флага.

Проверка: `TestPrBranchNamesTheBranchWithoutTheRemote` (таблица) и
`TestDispatchFindsThePullRequestOfASlashedWorkingBranch` (`cmd/kilo-man/main_test.go`) — подмена
GitHub отвечает PR только на базу `e2e/m1`; со старым правилом тест даёт ту же причину, что и
стенд.
