# Токен координатора: у агентов нет учётных данных КМ

Компоненты и пути: CLI — `cmd/kilo-man/main.go` (`githubTokenEnv`, `githubClient`); адаптер —
`cmd/kilo-man/internal/github/issue.go` (`Client.WithToken`, `send`); исполнитель —
`cmd/kilo-man/internal/runner/kilo.go` (`environment`, `Kilo.output`), `env.go`
(`CoordinatorTokenEnv`, `ReadEnv`); развёртывание — `compose.yml` (`env_file` сервиса
`coordinator`), `docs/deploy.md` (разделы 3 и 8).

## Что случилось

До доработки 2 PR #39 клиент GitHub не принимал токен: запросы шли анонимно, и `kilo-man merge`
на стенде отвечал «доступ к GitHub не разрешён: статус 401». Токен дали через переменную
`KILO_MAN_GITHUB_TOKEN`, и в раунде 3 ревью нашло утечку в локальном режиме: `Kilo.Run` ставил
`cmd.Env = environment(mark)` — окружение самого координатора без метки вызова, а `Kilo.output`
(`--version`, `agent list`) наследовал его целиком; `githubClient()` читал токен из того же
окружения. В контейнере координатора переменная приходит из `coordinator.env` — значит,
`kilo-man dispatch` без флагов исполнителя запускал developer/reviewer с токеном КМ, и агент с
оболочкой читал его через `env`.

## Как распознать

В окружении процесса роли (или CLI-подменки) есть `KILO_MAN_GITHUB_TOKEN`; в `executor.env` —
строка с этим ключом; в описании режима — слова «наследует окружение координатора».

## Как правильно

Один источник имени — `runner.CoordinatorTokenEnv`; `githubTokenEnv` в `main.go` ссылается на
него. Три барьера, по одному на путь:

1. Локальный режим — `environment(mark)` убирает из `os.Environ()` и метку чужого вызова, и
   переменную токена; `Kilo.output` получает `environment("")`. Проверка:
   `TestEnvironmentCarriesOnlyTheMarkOfTheCall` и `TestTheCoordinatorTokenStaysOutOfTheProcessesOfTheCli`
   (`kilo_test.go`; подмена CLI записывает в файл `token` сценария `<args[0]>=absent|present` для
   каждого запуска — `--version`, `agent`, `run`).
2. Контейнерный режим — контейнер вызова получает `Env` только из `ExecutorSpec.Env`
   (`--executor-env-file`), окружение координатора ему не передаётся; строка
   `KILO_MAN_GITHUB_TOKEN` в файле отклоняется `ReadEnv` с ошибкой «не передаётся ролям» —
   `TestReadEnvKeepsValuesAsTheyAre` (случай «coordinator token») и
   `TestRunRefusesTheCoordinatorTokenInTheEnvFileOfTheExecutor` (`deploy_test.go`; значение
   токена в сообщении не называется).
3. Развёртывание — `coordinator.env` читает Compose на хосте (`env_file`), в контейнер попадают
   только значения; при слиянии с #38 сервис `web` не должен получить этот файл (замечание
   ревью раунда 3).

Ошибка `ReadEnv` называет только ключ и номер строки, ошибка транспорта GitHub — `url.Error` без
заголовков: токен не попадает ни в журнал, ни в вывод CLI
(`TestClientSendsTheTokenOfTheCoordinator`, `TestDispatchRecoverSendsTheTokenOfTheCoordinator`).
