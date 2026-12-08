# Выкладка kilo-man

Порядок для первой вехи следует [ТЗ](spec.md#развёртывание-на-виртуальной-машине) и [правилам dev-pipeline](https://github.com/MinistrBob/dev-pipeline/blob/main/docs/deploy.md). Хосты, домены, учётки и адреса проверки владелец указывает при подготовке окружения.

1. **Тест.** Подготовить Linux-ВМ, Compose-проект и постоянные каталоги координатора и исполнителя. Настроить HTTPS и вход в панель. После успешного CI в `develop` развернуть тестовый образ, проверить доступ из браузера и записать SHA, digest и результат.
2. **Прод.** Подготовить отдельные параметры среды, данные и секреты. Владелец выкладывает по проверенному digest после успешных CI и тестовой проверки на SHA релиза в `main`. Способ выкладки и действия владельца фиксируются после прогона теста.
3. **Восстановление.** Пересоздать контейнеры после отправки исправления в PR. После запуска панель показывает прежний PR и историю, координатор сверяет текущее состояние перед повторной выдачей. На тесте проверить возврат предыдущего образа и восстановление данных SQLite и рабочих каталогов по инструкции. Зафиксировать фактическую версию и результат.

## Рабочие каталоги и уборка

При ручном и ночном прогоне задавай абсолютные пути к рабочим данным на постоянном диске, например внутри `~/kilo-work/kilo-man/`. Для Compose запиши, где на хосте хранятся SQLite и журнал координатора, репозитории и worktree, сессии Kilo и полные логи исполнителя. Зафиксируй пути монтирования внутри контейнеров и владельца каталогов. [Хранение Docker](https://docs.docker.com/engine/storage/volumes/)

На тестовой ВМ проверь сохранность при перезагрузке и пересоздании контейнеров на одной незавершённой задаче. Сохрани ссылку на прежний лог, сверенные путь worktree, ID сессии и PR. В резервную копию включи SQLite, журнал и данные активных задач. При переезде сначала останови исполнителя, сохрани рабочие данные и проверь восстановление на новых путях.

Перед ручной уборкой проверь список кандидатов по [правилам ТЗ](spec.md#хранение-и-очистка-рабочих-данных). Для завершённой задачи можно удалить чистый worktree через `git worktree remove` без принудительного режима и после 30 дней убрать полный лог. Сохрани журнал и ссылки на CI и ревью. При открытом разборе сохрани полный лог до его закрытия. [Документация Git](https://git-scm.com/docs/git-worktree)

Каркас первой вехи разворачивается по порядку ниже. Панель, HTTPS и прод — следующие задачи вехи.

## Каркас тестового стенда

Каркас собирается из одного исходника в два образа (`Dockerfile`): `coordinator` — Go-сервис с базой и журналом, `executor` — Kilo CLI со стеком тестового ТП. `compose.yml` запускает сервис `coordinator` и описывает шаблон `executor` для ручных проверок (профиль `manual`); контейнер каждого вызова создаёт координатор через Docker Engine API. [Карта компонента](design/deployment.md)

Контракт образов и Compose:

- **Исполнитель.** `ENTRYPOINT ["kilo-man", "executor"]`, `CMD ["--listen", ":8080", "--logs", "/var/log/kilo-man"]`, пользователь uid 1000, `HOME=/home/kilo`, рабочий каталог `/work`. Внутри контейнера `/work` — рабочие копии Git, `/home/kilo/.config/kilo` — роли и настройки Kilo, `/home/kilo/.local/share/kilo` — сессии Kilo, `/var/log/kilo-man` — полные логи вызовов `call-<id>.log`.
- **Координатор.** `restart: unless-stopped`, данные в `/data/km` (`km.sqlite`), сокет Docker, внутренняя сеть `kilo-man_internal` без опубликованных портов. Команда сервиса: `kilo-man coordinator --db /data/km/km.sqlite --docker /var/run/docker.sock --executor-image <образ> --executor-network kilo-man_internal --executor-user uid:gid --executor-binds <спецификация>… --executor-env-file /run/kilo-man/executor.env`. Список `--executor-binds` повторяет монтирования шаблона `x-executor` из `compose.yml` (якорь `&executor-volumes`).
- **Контейнер вызова.** Имя `kilo-man-call-<id>`, метки `kilo-man.call`, `kilo-man.mark`, `kilo-man.attempt`, `RestartPolicy no`, без capabilities (`CapDrop ALL`) и с `no-new-privileges` — как у шаблона `executor`. Координатор обращается к исполнителю по имени в сети Compose: `http://kilo-man-call-<id>:8080`. Клиент Docker обращается к Engine API без версии в пути — проверено на Docker 29.9.2 (API 1.56); при смене демона версию зафиксировать в путях.

### 1. Сборка образов

На ВМ с Docker и исходниками нужного коммита, из корня репозитория:

```sh
docker build --target coordinator --build-arg REVISION="$(git rev-parse HEAD)" -t kilo-man-coordinator:"$(git rev-parse --short HEAD)" .
docker build --target executor --build-arg REVISION="$(git rev-parse HEAD)" -t kilo-man-executor:"$(git rev-parse --short HEAD)" .
```

Версии стека фиксируются аргументами `Dockerfile` (`GO_VERSION`, `KILO_VERSION`, `GH_VERSION`). Для стенда достаточно локального тега; после выкладки в реестр образ указывается по digest.

### 2. Каталоги и .env

```sh
sudo mkdir -p /opt/kilo-man/coordinator \
  /opt/kilo-man/executor/work /opt/kilo-man/executor/kilo-config /opt/kilo-man/executor/kilo-data \
  /opt/kilo-man/executor/kilo-state \
  /opt/kilo-man/executor/logs /opt/kilo-man/executor/go /opt/kilo-man/executor/go-build \
  /opt/kilo-man/secrets
sudo chown -R 1000:1000 /opt/kilo-man/coordinator /opt/kilo-man/executor
cp .env.example .env
```

Заполни `.env` по образцу: образы, `KILO_MAN_COORDINATOR_DATA`, `KILO_MAN_EXECUTOR_DATA`, `KILO_MAN_SECRETS_DIR`, `KILO_MAN_UID` и `KILO_MAN_GID` (владелец данных исполнителя), `DOCKER_GID` (`getent group docker`). Пути — абсолютные, каталоги существуют и доступны на запись.

### 3. Файл executor.env

`KILO_MAN_SECRETS_DIR/executor.env` лежит вне Git с правами `600`; владелец — пользователь `KILO_MAN_UID`, от которого работает координатор. Строки `KEY=VALUE`: пустые строки и комментарии с `#` пропускаются, кавычки не разбираются. Координатор читает файл один раз при старте своей команды — `run`, `coordinator` или `confirm` — и передаёт значения в окружение контейнера вызова; в логи попадают только имена.

Ограничение M1: файл смонтирован в контейнер координатора только для чтения — так координатор передаёт учётные данные роли контейнеру вызова; исполнителю по-прежнему недоступны база, сокет Docker и секреты координатора.

```sh
GITHUB_TOKEN=<токен роли>
KILO_MAN_KILO=/usr/local/bin/kilo
```

`KILO_MAN_KILO` — необязательная подмена пути к Kilo CLI исполнителя без изменения команды контейнера. Остальные ключи — учётные данные, которых требует роль в профиле тестового ТП.

### 4. Клон тестового ТП и настройки Kilo

Рабочие копии живут в `/work` исполнителя. Клон ТП готовится один раз через шаблон `executor`:

```sh
docker compose --profile manual run --rm executor git clone <адрес ТП> /work/tp
docker compose --profile manual run --rm executor git -C /work/tp branch --list
```

Роли и настройки Kilo CLI кладутся в `KILO_MAN_EXECUTOR_DATA/kilo-config` (в контейнере — `/home/kilo/.config/kilo`), сессии сохраняются в `KILO_MAN_EXECUTOR_DATA/kilo-data`, служебное состояние Kilo — в `KILO_MAN_EXECUTOR_DATA/kilo-state`.

### 5. Запуск

```sh
docker compose up -d coordinator
docker compose ps
docker compose logs --tail=50 coordinator
```

Сервис проверяет хранилище при старте: при недоступной базе он пишет причину и завершается с ненулевым кодом. Затем каждые 10 секунд (`--interval`) он сверяет каждый вызов без подтверждённой остановки и пишет по одной строке на результат в stderr.

### 6. Проверки критериев стенда

Ниже `<id>` — номер задачи в базе, `$E` — флаги исполнителя из шаблона в конце раздела.

- **Пересоздание контейнеров с сохранением данных.** Запусти вызов по шаблону из следующего раздела и дождись конца. Пересоздай службы: `docker compose up -d --force-recreate coordinator`. База, сессии и worktree остаются по тем же путям: `docker compose exec coordinator kilo-man confirm --db /data/km/km.sqlite --task <id> $E` отвечает про прежний вызов, `docker compose --profile manual run --rm executor git -C /work/<каталог> branch --show-current` показывает прежнюю ветку, полный лог лежит в `KILO_MAN_EXECUTOR_DATA/logs/call-<id>.log`.
- **Автозапуск после перезагрузки ВМ.** `systemctl is-enabled docker` отвечает `enabled`; после перезагрузки `docker compose ps` показывает координатор запущенным. Вызов, прерванный работой роли на момент перезагрузки, подтверждается сверкой в пределах интервала: контейнер вызова не перезапускается (`RestartPolicy no`), координатор осматривает его и освобождает слот.
- **Изоляция исполнителя.** У исполнителя нет сокета Docker и данных координатора, своя учётка и свой каталог:

  ```sh
  docker compose --profile manual run --rm --entrypoint sh executor -c 'id; ls -l /var/run/docker.sock /data/km; ls /work'
  ```

  Ожидаются uid и gid из `.env` и `No such file or directory` для сокета и `/data/km`. Учётные данные роли контейнер вызова получает только от координатора; шаблон `executor` их не имеет — для ручных проверок добавь `--env-file "$KILO_MAN_SECRETS_DIR/executor.env"` к `docker compose run`.
- **Внутренняя сеть.** Порты не публикуются: `docker compose ps` не показывает портов, `docker port "$(docker compose ps -q coordinator)"` пуст. Сеть `kilo-man_internal` соединяет только координатор и контейнеры вызовов (`docker network inspect kilo-man_internal`); исходящие соединения исполнителя к GitHub и провайдеру модели остаются.
- **Ограничение M1.** Внутренний HTTP-интерфейс исполнителя (`:8080`) не аутентифицируется: сеть Compose закрыта снаружи, но доступна с самой ВМ, а при `--slots` больше 1 процессы роли одного вызова достают до исполнителей других вызовов в этой сети. Закрывается задачей панели и HTTPS.

### 7. Запуск роли и повторная сверка

Одна повторная сверка задачи — stdout JSON `{call, state, reason}`, код выхода 0, когда остановка подтверждена:

```sh
docker compose exec coordinator kilo-man confirm --db /data/km/km.sqlite --task <id> $E
```

Сервис `coordinator` делает ту же сверку по интервалу для всех вызовов без подтверждения. В локальном режиме (без флагов исполнителя) сверка ничего не подтверждает: без границы контейнера остановку подтверждает только человек.

Запуск роли в контейнере вызова:

```sh
docker compose exec coordinator kilo-man run --db /data/km/km.sqlite --task <id> \
  --repo /work/tp --worktree /work/issue-<N> --branch feature/<N>-slug --role developer \
  --model provider/model --timeout 30m --message "<текст>" $E
```

`--repo` и `--worktree` — пути внутри контейнера исполнителя: с Git работает исполнитель, координатор хранит назначенные путь и ветку и не готовит worktree локально.

Окно запуска вызова — 120 с с момента записи вызова: готовность исполнителя (30 с) и запас (90 с) — два запроса к Docker и запрос, отправляющий вызов. Внутри окна сверка не останавливает контейнер, пока исполнитель не отвечает или не знает вызова, кроме случая, когда контейнер уже не работает: тогда остановка подтверждается сразу. По истечении окна — осмотр, остановка, осмотр.

Шаблон флагов исполнителя для оболочки оператора; значения — из `.env`, список монтирований — как в `compose.yml`:

```sh
E="--docker /var/run/docker.sock --executor-image $KILO_MAN_EXECUTOR_IMAGE --executor-network kilo-man_internal \
  --executor-user ${KILO_MAN_UID}:${KILO_MAN_GID} \
  --executor-binds $KILO_MAN_EXECUTOR_DATA/work:/work \
  --executor-binds $KILO_MAN_EXECUTOR_DATA/kilo-config:/home/kilo/.config/kilo \
  --executor-binds $KILO_MAN_EXECUTOR_DATA/kilo-data:/home/kilo/.local/share/kilo \
  --executor-binds $KILO_MAN_EXECUTOR_DATA/kilo-state:/home/kilo/.local/state/kilo \
  --executor-binds $KILO_MAN_EXECUTOR_DATA/logs:/var/log/kilo-man \
  --executor-binds $KILO_MAN_EXECUTOR_DATA/go:/home/kilo/go \
  --executor-binds $KILO_MAN_EXECUTOR_DATA/go-build:/home/kilo/.cache \
  --executor-env-file /run/kilo-man/executor.env"
```

## Результаты проверки на стенде

Прогон 2026-12-07, оператор КМ. Пустое поле означает, что проверка ещё не выполнена.

| Поле | Значение |
|---|---|
| SHA коммита | `2358f7144bd9b44841b6b1717f40065a5d7027fa` — образы собраны из него; следующий коммит ветки меняет только этот раздел. Первая часть прогона (вызовы 1–13) шла на образах из `a274f8e8`, `ab2ba535` и `309ae950`, повторная (вызовы 16–19) — из `2358f714` |
| Digest образа coordinator | `sha256:b66f409b0f49b759ae53c99f415d70c588d1229e736a9ad69868bbea9f5f92fa` |
| Digest образа executor | `sha256:359329c9b8b6013074b76b935879bb530d0276910db7d6c4d3927e7d87c958d6` |
| Хост стенда | `srv-hostinger-us-2-25-65-174`, Debian 13, Docker 29.9.2 (Engine API 1.56), Compose v5.6.1; изолированный проект `kilo-man`, порты не публикуются |
| Команды прогона | сборка из `git archive <SHA>`: `docker build --build-arg REVISION=<SHA> --target coordinator` и `--target executor`; `docker compose up -d coordinator`; одноразовые `docker compose run --rm coordinator run …` и `… confirm …` с флагами исполнителя; Kilo CLI подменён фейком через `KILO_MAN_KILO` и `FAKE_KILO_MODE` в `executor.env`; потомок — `setsid env -i /bin/sh -c 'cd / && while :; do sleep 5; done'` |
| Запуск (критерий 1) | координатор и исполнитель в отдельных контейнерах: вызовы 1, 6, 9, 16 — `{"state":"stopped","session":"ses_fake_…","output":"/var/log/kilo-man/call-N.log","error":""}`, контейнер вызова убран |
| Пересоздание контейнеров с сохранением данных (критерий 2) | подтверждено: каждый `run` — новый контейнер координатора, каждый вызов — новый контейнер исполнителя; база `/data/km/km.sqlite`, worktree `/work/tasks/task-1`, логи `/var/log/kilo-man/call-N.log`, конфигурация и сессии Kilo `/home/kilo/…` доступны по тем же путям (вызовы 2–19 использовали worktree, созданный в вызове 1; вызов 14 — настоящий Kilo CLI в контейнере исполнителя, сессия сохранена в `/home/kilo/.local/share/kilo` и продолжена в вызове 15) |
| Автозапуск после перезагрузки ВМ (критерий 3) | не проверялся фактической перезагрузкой: хост боевой. По конфигурации: `restart: unless-stopped` у координатора, Docker включён при загрузке (`systemctl is-enabled docker` → `enabled`). Осталась проверка на выделенной тестовой ВМ |
| Изоляция исполнителя (критерий 4) | подтверждено: uid 1000, `HOME=/home/kilo`, нет `/data/km` и `/var/run/docker.sock`, свои `/work`, `/home/kilo/.config/kilo`, `/home/kilo/.local/share/kilo`, `/var/log/kilo-man`; учётные данные роли приходят из `executor.env`; у контейнера вызова `CapDrop=[ALL]`, `SecurityOpt=[no-new-privileges:true]`, `RestartPolicy=no`, метки `kilo-man.call`, `kilo-man.mark`, `kilo-man.attempt`; kilo 7.8.32, go 1.27.4, gh 2.106.1 |
| Внутренняя сеть (критерий 5) | подтверждено: `kilo-man_internal` без опубликованных портов; координатор обращается к `http://kilo-man-call-<id>:8080` по имени контейнера (`POST /v1/calls`, `GET /v1/calls/{id}`, `POST /v1/calls/{id}/stop`) |
| Остановка контейнера с потомком после `setsid()` (критерий 6) | подтверждено. Прямой путь (вызовы 7, 10 и 17): исполнитель не подтвердил локально — «остались процессы вызова pid 20 (потомок вне группы процессов), pid 22»; координатор остановил контейнер и подтвердил осмотром: `stopped`, слот освобождён, потомков на хосте нет. Пока контейнер работает (вызовы 8 и 11): координатор аварийно остановлен посреди вызова, `docker top kilo-man-call-11` показывает потомка с собственными SID и PGID, каталогом `/` и пустым окружением; вызов `active`, слот удержан; сервис `coordinator` пишет «роль вызова ещё работает у исполнителя: контейнер вызова kilo-man-call-11 не тронут». После `docker kill kilo-man-call-11` потомок исчез; вызов остановлен раньше срока запуска, поэтому сервис до его истечения пишет «исполнитель ещё не ответил в окне запуска … не тронут», затем «вызов 11: остановка подтверждена» (98,8 с от начала вызова по меткам базы), слот освобождён. Контейнер исчез посреди вызова при живом `run` (вызов 12, образ `309ae950`): по меткам времени базы вызов длился 85,3 с от начала до записи `stopped` — меньше таймаута команды 300 с; причина записана самим `run`: «контейнер вызова kilo-man-call-12 не работает: исполнитель исчез до конца вызова; … остановка подтверждена», слот освобождён. Точное время между `docker kill` и концом `run` в том прогоне не зафиксировано; в вызове 19 на образе `2358f714` оно измерено по меткам UTC (строка сверки) |
| Повторная сверка (`confirm`, сервис `coordinator`) | подтверждено: `kilo-man confirm` при работающей роли — `{"state":"active","reason":"роль вызова ещё работает у исполнителя: контейнер вызова kilo-man-call-4 не тронут"}`; после остановки контейнера оператором — `{"state":"stopped","reason":"… остановка подтверждена: контейнер вызова kilo-man-call-4 не работает"}`. Сервис `coordinator` сверяет каждые 10 с и делает то же без участия оператора. Вызов 3 первого прогона вскрыл гонку: сверка останавливала контейнер в окне запуска; после исправления (вызовы 6, 9 и 16 при работающем сервисе) вызовы завершились штатно. Окно запуска (120 с от начала вызова): вызов `active` не трогается, пока исполнитель не ответил. На `2358f714`: вызов 18 — координатор аварийно остановлен посреди вызова, сервис пишет «роль вызова ещё работает … не тронут»; `docker kill` после истечения срока запуска — «вызов 18: остановка подтверждена» через 6 с (124,8 с от начала вызова по меткам базы), слот освобождён, потомков нет. Вызов 19 (образ `2358f714`, окно запуска 120 с) — контейнер убит при живом `run` внутри окна запуска: по меткам времени UTC вызов начат в 03:57:59.09Z, `docker kill` выполнен около 03:58:10Z, запись `stopped` поставлена в 03:58:11.45Z, одноразовый `run` напечатал результат в 03:58:11.6Z — `run` закончился через 1–2 с после гибели контейнера, не дожидаясь срока запуска и не по таймауту команды 400 с; причина записана самим `run`: «контейнер вызова kilo-man-call-19 не работает: исполнитель исчез до конца вызова; …». Окно запуска удерживает только сверку (`Recheck`), а не `run`. Ранние формулировки «через 91 с» и «через 151 с» были ошибкой измерения оператора (верхняя граница цикла ожидания) и заменены метками базы и журнала |
