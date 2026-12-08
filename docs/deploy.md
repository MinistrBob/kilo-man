# Выкладка kilo-man

Порядок для первой вехи следует [ТЗ](spec.md#развёртывание-на-виртуальной-машине) и [правилам dev-pipeline](https://github.com/MinistrBob/dev-pipeline/blob/main/docs/deploy.md). Хосты, домены, учётки и адреса проверки владелец указывает при подготовке окружения.

1. **Тест.** Подготовить Linux-ВМ, Compose-проект и постоянные каталоги координатора и исполнителя. Настроить HTTPS и вход в панель. После успешного CI в `develop` развернуть тестовый образ, проверить доступ из браузера и записать SHA, digest и результат.
2. **Прод.** Подготовить отдельные параметры среды, данные и секреты. Владелец выкладывает по проверенному digest после успешных CI и тестовой проверки на SHA релиза в `main`. Способ выкладки и действия владельца — в разделе [«Прод»](#прод).
3. **Восстановление.** Пересоздать контейнеры после отправки исправления в PR. После запуска панель показывает прежний PR и историю, координатор сверяет текущее состояние перед повторной выдачей. На тесте проверить возврат предыдущего образа и восстановление данных SQLite и рабочих каталогов по инструкции. Зафиксировать фактическую версию и результат. Порядок и результат прогона — в разделе [«Резервное копирование, откат образа и восстановление»](#резервное-копирование-откат-образа-и-восстановление).

## Рабочие каталоги и уборка

При ручном и ночном прогоне задавай абсолютные пути к рабочим данным на постоянном диске, например внутри `~/kilo-work/kilo-man/`. Для Compose запиши, где на хосте хранятся SQLite и журнал координатора, репозитории и worktree, сессии Kilo и полные логи исполнителя. Зафиксируй пути монтирования внутри контейнеров и владельца каталогов. [Хранение Docker](https://docs.docker.com/engine/storage/volumes/)

На тестовой ВМ проверь сохранность при перезагрузке и пересоздании контейнеров на одной незавершённой задаче. Сохрани ссылку на прежний лог, сверенные путь worktree, ID сессии и PR. В резервную копию включи SQLite, журнал и данные активных задач. При переезде сначала останови исполнителя, сохрани рабочие данные и проверь восстановление на новых путях.

Перед ручной уборкой проверь список кандидатов по [правилам ТЗ](spec.md#хранение-и-очистка-рабочих-данных). Для завершённой задачи можно удалить чистый worktree через `git worktree remove` без принудительного режима и после 30 дней убрать полный лог. Сохрани журнал и ссылки на CI и ревью. При открытом разборе сохрани полный лог до его закрытия. [Документация Git](https://git-scm.com/docs/git-worktree)

Каркас первой вехи разворачивается по порядку ниже, его выкладка в прод — по разделу «Прод». Панель и HTTPS — следующие задачи вехи.

## Каркас тестового стенда

Каркас собирается из одного исходника в два образа (`Dockerfile`): `coordinator` — Go-сервис с базой и журналом, `executor` — Kilo CLI со стеком тестового ТП. `compose.yml` запускает сервис `coordinator` и описывает шаблон `executor` для ручных проверок (профиль `manual`); контейнер каждого вызова создаёт координатор через Docker Engine API. [Карта компонента](design/deployment.md)

Контракт образов и Compose:

- **Исполнитель.** `ENTRYPOINT ["kilo-man", "executor"]`, `CMD ["--listen", ":8080", "--logs", "/var/log/kilo-man"]`, пользователь uid 1000, `HOME=/home/kilo`, рабочий каталог `/work`. Внутри контейнера `/work` — рабочие копии Git, `/home/kilo/.config/kilo` — роли и настройки Kilo, `/home/kilo/.local/share/kilo` — сессии Kilo, `/var/log/kilo-man` — полные логи вызовов `call-<id>.log`.
- **Координатор.** `restart: unless-stopped`, данные в `/data/km` (`km.sqlite`), сокет Docker, внутренняя сеть `kilo-man_internal` без опубликованных портов. Команда сервиса: `kilo-man coordinator --db /data/km/km.sqlite --docker /var/run/docker.sock --executor-image <образ> --executor-network kilo-man_internal --executor-user uid:gid --executor-binds <спецификация>… --executor-env-file /run/kilo-man/executor.env`. Список `--executor-binds` повторяет монтирования шаблона `x-executor` из `compose.yml` (якорь `&executor-volumes`).
- **Контейнер вызова.** Имя `kilo-man-call-<id>`, метки `kilo-man.call`, `kilo-man.mark`, `kilo-man.attempt`, `RestartPolicy no`, без capabilities (`CapDrop ALL`) и с `no-new-privileges` — как у шаблона `executor`. Координатор обращается к исполнителю по имени в сети Compose: `http://kilo-man-call-<id>:8080`.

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
| SHA коммита | `309ae950aa36730f4f7363daab499c492de7c464` — образы собраны из него; следующий коммит ветки меняет только этот раздел |
| Digest образа coordinator | `sha256:d6db6568e4b7c14cac0ca3563dfbbefd5458d086b4b3551812cfa0d315696be6` |
| Digest образа executor | `sha256:6232c08f32f51b9576cce4bead36fbc781b321ba46a5bdbe69ad3b33a65c4e05` |
| Хост стенда | `srv-hostinger-us-2-25-65-174`, Debian 13, Docker 29.9.2 (Engine API 1.56), Compose v5.6.1; изолированный проект `kilo-man`, порты не публикуются |
| Команды прогона | сборка из `git archive <SHA>`: `docker build --build-arg REVISION=<SHA> --target coordinator` и `--target executor`; `docker compose up -d coordinator`; одноразовые `docker compose run --rm coordinator run …` и `… confirm …` с флагами исполнителя; Kilo CLI подменён фейком через `KILO_MAN_KILO` и `FAKE_KILO_MODE` в `executor.env`; потомок — `setsid env -i /bin/sh -c 'cd / && while :; do sleep 5; done'` |
| Запуск (критерий 1) | координатор и исполнитель в отдельных контейнерах: вызовы 1, 6, 9 — `{"state":"stopped","session":"ses_fake_…","output":"/var/log/kilo-man/call-N.log","error":""}`, контейнер вызова убран |
| Пересоздание контейнеров с сохранением данных (критерий 2) | подтверждено: каждый `run` — новый контейнер координатора, каждый вызов — новый контейнер исполнителя; база `/data/km/km.sqlite`, worktree `/work/tasks/task-1`, логи `/var/log/kilo-man/call-N.log`, конфигурация и сессии Kilo `/home/kilo/…` доступны по тем же путям (вызовы 2–12 использовали worktree, созданный в вызове 1) |
| Автозапуск после перезагрузки ВМ (критерий 3) | не проверялся фактической перезагрузкой: хост боевой. По конфигурации: `restart: unless-stopped` у координатора, Docker включён при загрузке (`systemctl is-enabled docker` → `enabled`). Осталась проверка на выделенной тестовой ВМ |
| Изоляция исполнителя (критерий 4) | подтверждено: uid 1000, `HOME=/home/kilo`, нет `/data/km` и `/var/run/docker.sock`, свои `/work`, `/home/kilo/.config/kilo`, `/home/kilo/.local/share/kilo`, `/var/log/kilo-man`; учётные данные роли приходят из `executor.env`; у контейнера вызова `CapDrop=[ALL]`, `SecurityOpt=[no-new-privileges:true]`, `RestartPolicy=no`, метки `kilo-man.call`, `kilo-man.mark`, `kilo-man.attempt`; kilo 7.8.32, go 1.27.4, gh 2.106.1 |
| Внутренняя сеть (критерий 5) | подтверждено: `kilo-man_internal` без опубликованных портов; координатор обращается к `http://kilo-man-call-<id>:8080` по имени контейнера (`POST /v1/calls`, `GET /v1/calls/{id}`, `POST /v1/calls/{id}/stop`) |
| Остановка контейнера с потомком после `setsid()` (критерий 6) | подтверждено. Прямой путь (вызовы 7 и 10): исполнитель не подтвердил локально — «остались процессы вызова pid 20 (потомок вне группы процессов), pid 22»; координатор остановил контейнер и подтвердил осмотром: `stopped`, слот освобождён, потомков на хосте нет. Пока контейнер работает (вызовы 8 и 11): координатор аварийно остановлен посреди вызова, `docker top kilo-man-call-11` показывает потомка с собственными SID и PGID, каталогом `/` и пустым окружением; вызов `active`, слот удержан; сервис `coordinator` пишет «роль вызова ещё работает у исполнителя: контейнер вызова kilo-man-call-11 не тронут». После `docker kill kilo-man-call-11` потомок исчез; вызов остановлен раньше срока запуска, поэтому сервис до его истечения пишет «исполнитель ещё не ответил в окне запуска … не тронут», затем «вызов 11: остановка подтверждена» (через 99 с после начала вызова), слот освобождён. Контейнер исчез посреди вызова при живом `run` (вызов 12): `run` завершился через 91 с после `docker kill`, а не по таймауту 300 с — `stopped` с причиной «контейнер вызова kilo-man-call-12 не работает: исполнитель исчез до конца вызова; … остановка подтверждена», слот освобождён |
| Повторная сверка (`confirm`, сервис `coordinator`) | подтверждено: `kilo-man confirm` при работающей роли — `{"state":"active","reason":"роль вызова ещё работает у исполнителя: контейнер вызова kilo-man-call-4 не тронут"}`; после остановки контейнера оператором — `{"state":"stopped","reason":"… остановка подтверждена: контейнер вызова kilo-man-call-4 не работает"}`. Сервис `coordinator` сверяет каждые 10 с и делает то же без участия оператора. Вызов 3 первого прогона вскрыл гонку: сверка останавливала контейнер в окне запуска; после исправления (вызовы 6 и 9 при работающем сервисе) вызовы завершились штатно; сверка вызова `active` не трогает контейнер и при транспортной ошибке, пока не истёк срок запуска (готовность + запас) |

## Резервное копирование, откат образа и восстановление

Порядок проверен на тестовом стенде, результаты — в следующем разделе. В командах: `$S` — каталог стенда с `.env`, `$COMPOSE` — путь к `compose.yml` того же коммита, что и образы стенда, `$C`, `$X` и `$SEC` — значения `KILO_MAN_COORDINATOR_DATA`, `KILO_MAN_EXECUTOR_DATA` и `KILO_MAN_SECRETS_DIR` из `.env`:

```sh
S=<каталог стенда>; COMPOSE=<репозиторий>/compose.yml
C=<KILO_MAN_COORDINATOR_DATA>; X=<KILO_MAN_EXECUTOR_DATA>; SEC=<KILO_MAN_SECRETS_DIR>
```

Копия содержит секреты (`executor.env` и настройки Kilo с ключами провайдеров в `kilo-config`), поэтому каталог копий создаётся с `umask 077`, хранится вне Git и на хранилище, отдельном от стенда.

### Резервная копия

1. Останови координатор и убедись, что контейнеров вызовов нет:

   ```sh
   docker compose -p kilo-man -f "$COMPOSE" --env-file "$S/.env" stop coordinator
   test -z "$(docker ps -q --filter label=kilo-man.call)"     # код 0 — контейнеров вызовов нет
   ```

   Код отличный от 0 означает, что есть контейнер вызова. С остановленным координатором он не исчезнет: после конца роли контейнер убирает только координатор, а исполнитель продолжает работать до его сигнала. Снова запусти координатор (`up -d coordinator`), дождись, пока `docker ps -q --filter label=kilo-man.call` станет пуст, останови координатор и повтори контроль. Копию начинай без идущего вызова.

2. Скопируй базу, данные исполнителя, параметры и секреты, посчитай контрольные суммы. `umask 077` ставится до `mkdir`, чтобы каталог копий был закрыт от других пользователей так же, как его содержимое:

   ```sh
   B=<каталог копий>/$(date -u +%Y%m%dT%H%M%SZ); umask 077; mkdir -p "$B"
   python3 - "$C/km.sqlite" "$B/km.sqlite" <<'PY'
   import sqlite3, sys
   src = sqlite3.connect(sys.argv[1]); dst = sqlite3.connect(sys.argv[2]); src.backup(dst); dst.close(); src.close()
   PY
   tar -C "$X" -czf "$B/executor.tgz" work kilo-config kilo-data kilo-state logs
   cp "$S/.env" "$B/env"; cp "$SEC/executor.env" "$B/executor.env"
   (cd "$B" && sha256sum * > SHA256SUMS)
   ```

   - `km.sqlite` — копия через online backup API SQLite (`Connection.backup`). База открыта в режиме WAL, и API отдаёт согласованный файл целиком, без ручного копирования `-wal` и `-shm`.
   - `executor.tgz` — рабочие копии `work` с worktree, роли и настройки Kilo `kilo-config`, сессии Kilo `kilo-data`, служебное состояние `kilo-state`, полные логи `logs`. Кэши Go (`go`, `go-build`) не копируются и пересоздаются.
   - `env` и `executor.env` — параметры и секреты на момент копии, включая ссылки на образы.
   - `SHA256SUMS` — контрольные суммы файлов копии.

3. Запусти координатор:

   ```sh
   docker compose -p kilo-man -f "$COMPOSE" --env-file "$S/.env" up -d coordinator
   ```

### Откат образа

Откат возвращает предыдущие образы координатора и исполнителя, данные остаются текущими. Предыдущая версия должна читать базу, которую могла мигрировать новая. В прогоне ниже предыдущий образ читал базу новой версии, а откат на версию до миграции схемы не проверялся, поэтому перед откатом сделай резервную копию.

1. Сделай резервную копию по порядку выше.
2. Замени в `$S/.env` обе ссылки — `KILO_MAN_COORDINATOR_IMAGE` и `KILO_MAN_EXECUTOR_IMAGE` — на предыдущие: в проде это digest реестра, на стенде достаточно локального тега. Обе ссылки меняются вместе: координатор передаёт образ исполнителя каждому контейнеру вызова (`--executor-image` в `compose.yml`).
3. Пересоздай координатор и проверь:

   ```sh
   docker compose -p kilo-man -f "$COMPOSE" --env-file "$S/.env" up -d --force-recreate coordinator
   docker inspect --format '{{.Config.Image}} {{.State.Status}}' "$(docker compose -f "$COMPOSE" --env-file "$S/.env" ps -q coordinator)"
   docker compose -f "$COMPOSE" --env-file "$S/.env" logs --tail=50 coordinator
   ```

   Ожидается ссылка на образ из шага 2 и статус `running`, в журнале нет строки «Хранилище недоступно». Затем `kilo-man confirm` отвечает по задаче, а вызов роли по шаблону шага 7 раздела «Каркас тестового стенда» завершается.

### Восстановление

Текущие данные и файлы параметров не удаляются, а переносятся рядом — в каталоги и файлы `.before-restore-<время>`.

1. Проверь копию в отдельном каталоге, не трогая стенд:

   ```sh
   T=$(mktemp -d); tar -C "$T" -xzf "$B/executor.tgz"
   ls "$T"
   (cd "$B" && sha256sum -c)
   rm -rf "$T"     # в $T — распакованные секреты
   ```

   Ожидается `work`, `kilo-config`, `kilo-data`, `kilo-state`, `logs` в `$T` и `OK` для каждого файла копии. Каталог проверки удаляется сразу после сверки: в нём распакованные секреты (`kilo-config`).

2. Останови координатор, перенеси текущие данные и восстанови копию:

   ```sh
   TS=$(date -u +%Y%m%dT%H%M%SZ)
   docker compose -p kilo-man -f "$COMPOSE" --env-file "$S/.env" stop coordinator
   test -z "$(docker ps -q --filter label=kilo-man.call)"
   mv "$C" "$C.before-restore-$TS"
   mv "$X"   "$X.before-restore-$TS"
   mkdir -p "$C" "$X"
   cp "$B/km.sqlite" "$C/km.sqlite"
   tar -C "$X" -xzf "$B/executor.tgz"
   mkdir -p "$X/go" "$X/go-build"
   mv "$S/.env" "$S/.env.before-restore-$TS"
   mv "$SEC/executor.env" "$SEC/executor.env.before-restore-$TS"; chmod 600 "$SEC/executor.env.before-restore-$TS"
   cp "$B/env" "$S/.env"; cp "$B/executor.env" "$SEC/executor.env"; chmod 600 "$SEC/executor.env"
   docker compose -p kilo-man -f "$COMPOSE" --env-file "$S/.env" up -d coordinator
   ```

   Новые `$C` и `$X` должны принадлежать `KILO_MAN_UID:KILO_MAN_GID` — от этого пользователя работает координатор; если команды выполняет другой пользователь, раздай права, как в шаге 2 раздела «Каркас тестового стенда». Прежние `.env` и `executor.env` переносятся до копирования из копии, поэтому токен роли, заменённый после копии, и другие изменения параметров остаются в файлах `.before-restore-<время>`. Восстановленный `.env` возвращает и ссылки на образы на момент копии.

3. Проверь, как после отката: ссылка на образ и статус `running` через `docker inspect`, нет строки «Хранилище недоступно» в журнале, `kilo-man confirm` отвечает, вызов роли завершается. В восстановленной базе — вызовы на момент копии; сделанные позже остались в `.before-restore-<время>`.

4. Каталоги `.before-restore-<время>` и файлы `$S/.env.before-restore-<время>`, `$SEC/executor.env.before-restore-<время>` удаляются только вручную после проверки: это единственная копия данных и параметров между копией и восстановлением.

## Результаты прогона

Прогон 2026-12-07, 19:41–19:44 UTC и дополнение 19:58–20:02 UTC, оператор КМ. Хост тот же, что в таблице выше: `srv-hostinger-us-2-25-65-174` (Debian 13, Docker 29.9.2, Compose v5.6.1), изолированный Compose-проект `kilo-man`. Каталоги стенда — `~/kilo-work/kilo-man/stand/` (`$S`): `data/coordinator` (`$C`), `data/executor/{work,kilo-config,kilo-data,kilo-state,logs,go,go-build}` (`$X`), `secrets/executor.env` (`$SEC`), `.env`; `compose.yml` — из ветки PR #32 (`309ae950`). Команды — команды раздела выше с путями стенда вместо `$C`, `$X` и `$SEC`; чем прогон отличался от порядка выше — сказано перед ограничениями.

ID образов — `docker image inspect --format '{{.Id}}'` образов, собранных на стенде локально; в таблице «Результаты проверки на стенде» те же значения названы digest. Для прода ID образа отличается от digest реестра — «Порядок выкладки», шаг 2.

| Образ | Ревизия | ID образа |
|---|---|---|
| `kilo-man-coordinator:dev` — текущий | `309ae950` | `sha256:d6db6568e4b7c14cac0ca3563dfbbefd5458d086b4b3551812cfa0d315696be6` |
| `kilo-man-executor:dev` — текущий | `309ae950` | `sha256:6232c08f32f51b9576cce4bead36fbc781b321ba46a5bdbe69ad3b33a65c4e05` |
| `kilo-man-coordinator:ab2ba535` — предыдущий, цель отката | `ab2ba535` | `sha256:34f5f3c5eb5f221eadec28d2cfc956c6ef7f943e961d704b5149a3b2914a7d70` |
| `kilo-man-executor:ab2ba535` — предыдущий, цель отката | `ab2ba535` | `sha256:649bf5ab22cb7dc38d71d5eed4308873e950f664e17894be39cc92321ddb9a87` |

| Шаг | Выполнено | Результат |
|---|---|---|
| A. Резервная копия | остановка координатора; контроль `test -z "$(docker ps -q --filter label=kilo-man.call)"`; копия `km.sqlite` через online backup API; `executor.tgz` (`work kilo-config kilo-data kilo-state logs`); `env`, `executor.env`, `SHA256SUMS`; запуск координатора | копия `backup/20261207T194157Z/`: `km.sqlite` 94208 байт (1 задача, 1 попытка, 12 вызовов; копия через online backup API SQLite при остановленном координаторе), `executor.tgz` 974871 байт (worktree `/work/tasks/task-1`, конфигурация и сессии Kilo, логи вызовов `call-1.log` … `call-12.log`), `env`, `executor.env`, `SHA256SUMS`; всего 1,1 МБ. Кэши Go (`go`, `go-build`) в копию не входят |
| B. Откат образа | в `.env` ссылки на образы заменены на предыдущие (`kilo-man-coordinator:ab2ba535`, `kilo-man-executor:ab2ba535`), затем `docker compose … up -d --force-recreate coordinator` | сервис координатора запущен с образом `sha256:34f5f3c5…` (`docker inspect` — status=running), ошибок хранилища нет; `kilo-man confirm --task 1` старым образом отвечает `{"call":0,"state":"","reason":"у задачи нет вызова с неподтверждённой остановкой"}`; вызов роли на откаченных образах (координатор и исполнитель `ab2ba535`) завершился `{"id":13,"state":"stopped","session":"ses_fake_20",…}`. Предыдущий образ читает базу, уже мигрированную новой версией (запросы идут по явным спискам столбцов) |
| C. Проверка копии | в отдельном каталоге `tar -xzf executor.tgz` и `sha256sum -c` | `km.sqlite: OK`, в копии 12 вызовов, логи `call-1.log` … `call-12.log` |
| C. Восстановление | остановка координатора; перенос `data/coordinator` и `data/executor` в `.before-restore-$TS`; копия `km.sqlite` и распаковка `executor.tgz`; `.env` и `executor.env` перезаписаны на месте (`cp` из копии); запуск координатора | сохранены `data/coordinator.before-restore-20261207T194250Z` (96 КБ) и `data/executor.before-restore-20261207T194250Z` (5,1 МБ); сервис запущен с образом из восстановленного `.env` (`sha256:d6db6568…`, running); в восстановленной базе вызовы 1–12 (вызов 13, сделанный после копии, отсутствует — данные откатились к моменту копии), слоты свободны; `kilo-man confirm --task 1` отвечает, как в состоянии шага A; новый вызов на восстановленном стенде завершился `{"id":13,"state":"stopped",…}`. Каталоги `.before-restore-*` удаляются вручную после проверки |

**Дополнение оператора (19:58–20:02 UTC): копия и восстановление с реальной сессией Kilo.** В шагах A–C роли заменены фейковым Kilo CLI (`KILO_MAN_KILO`, `FAKE_KILO_MODE`), поэтому сессии Kilo в первой копии пусты. После вызова 14 настоящего Kilo CLI (сессия `ses_dadf3ad31ffe2Q7skVG88AYsbU` сохранена в `kilo-data/kilo.db`) оператор повторил копию и восстановление:

| Шаг | Выполнено | Результат |
|---|---|---|
| Вторая копия | те же команды резервной копии | копия `backup/20261207T195639Z/`: `km.sqlite` 94208 байт (1 задача, 1 попытка, 14 вызовов, 1 сохранённая сессия), `executor.tgz` 1037201 байт, в том числе `kilo-data/kilo.db` 307200 байт |
| Восстановление | стенд восстановлен из этой копии | текущие данные перенесены в `data/coordinator.before-restore-20261207T195647Z` и `data/executor.before-restore-20261207T195647Z`; всего с первым восстановлением (`…T194250Z`) сохранено 4 таких каталога |
| Вызов по сохранённой сессии | `kilo-man run` без `--fresh` | вызов 15 завершился `{"id":15,"state":"stopped","session":"ses_dadf3ad31ffe2Q7skVG88AYsbU","output":"/var/log/kilo-man/call-15.log","error":""}`; в `kilo-data/kilo.db` после восстановления и вызова 15 — 1 сессия и 4 сообщения, по 2 на вызовы 14 и 15 |

Настоящая сессия Kilo пережила копирование, восстановление и пересоздание контейнера вызова — ограничение «сессии в копии пусты» снято этим дополнением.

Отличия прогона от порядка выше. Порядок исправлен по замечаниям ревью, в прогоне команды были другими: при восстановлении текущие `.env` и `executor.env` перезаписаны на месте (`cp` из копии, прежние файлы не сохранены); `umask 077` стоял после `mkdir -p "$B"`; удаления каталога проверки `$T` в командах прогона не было. Исправленные команды в прогоне не выполнялись.

Ограничения прогона:

- Копия лежит на том же диске, что и стенд: для ВМ копию нужно увозить на отдельное хранилище.
- Откат проверен на одну версию назад (предыдущий образ). Откат на версию до миграции схемы не проверялся.

## Прод

Решение о выкладке принимает владелец, шаги выполняет оператор. Прод — свежая ВМ: с тестом прод не делит каталоги, параметры, данные и секреты.

### Параметры, данные и секреты прода

- **Каталоги** — на постоянном диске прода, свои: `KILO_MAN_COORDINATOR_DATA` (база `km.sqlite`), `KILO_MAN_EXECUTOR_DATA` (с подкаталогами `work`, `kilo-config`, `kilo-data`, `kilo-state`, `logs`, `go`, `go-build`), `KILO_MAN_SECRETS_DIR`. Владелец — `KILO_MAN_UID:KILO_MAN_GID`.
- **`.env`** — свой файл на прод-ВМ, из `.env.example`: пути прода, `DOCKER_GID` этой ВМ (`getent group docker`) и digest образов. `.env` теста не копируется.
- **`executor.env`** — свой, в `KILO_MAN_SECRETS_DIR`, с учётными данными роли прода. Без тестовых данных: без `FAKE_KILO_MODE`, без подмены `KILO_MAN_KILO` и без учётных данных теста.
- **Настройки Kilo и рабочие копии** — свои: роли и ключи провайдера модели в `KILO_MAN_EXECUTOR_DATA/kilo-config`, клон ТП в `work` (шаги 3–4 раздела «Каркас тестового стенда»). Данные теста — база, worktree, сессии Kilo, логи — на прод не переносятся.

### Передача секретов владельцем

`executor.env` и настройки Kilo с ключами провайдеров в Git не попадают. Владелец передаёт их на прод-ВМ по каналу вне Git (SSH) и кладёт `executor.env` в `KILO_MAN_SECRETS_DIR`, настройки — в `KILO_MAN_EXECUTOR_DATA/kilo-config`. Права на `executor.env` — `600`, владелец — `KILO_MAN_UID:KILO_MAN_GID`: от этого пользователя работает координатор, файл смонтирован в него только для чтения. Проверка на ВМ:

```sh
stat -c '%a %u:%g %n' <KILO_MAN_SECRETS_DIR>/executor.env     # 600 <uid>:<gid>
```

### Порядок выкладки

1. **Условия.** В `develop` — успешный CI коммитов релиза. Релизный PR влит в `main`, и на фактическом SHA релиза — коммите в `main` после влития, а не head ветки PR — успешный CI. На тесте проверен этот же SHA: в разделе «Результаты проверки на стенде» записаны SHA, digest и результат.
2. **Образы.** Собраны из `<SHA релиза>` с `--build-arg REVISION=<SHA релиза>` (шаг 1 раздела «Каркас тестового стенда») после зелёного CI этого SHA; метка `org.opencontainers.image.revision` равна `<SHA релиза>`. Образы публикуются один раз, чтобы тест и прод ссылались на один образ. У образа два разных значения:

   - **Digest реестра** — печатает `docker push` после отправки образа. Им образ указывается в `.env` (`kilo-man-coordinator@sha256:…`), и на прод идёт digest, прошедший тестовую проверку.
   - **ID образа** — `docker image inspect --format '{{.Id}}' kilo-man-coordinator@sha256:<digest реестра>`: локальный идентификатор распакованного образа на ВМ. Им заполнены таблицы результатов стенда выше.

   На классическом хранилище Docker значения разные, и ссылка по ID (`@sha256:<ID>`) локально может не разрешиться: она работает только с хранилищем containerd. Поэтому в `.env` всегда digest реестра, а не ID.
3. **Резервная копия прода** — перед выкладкой, если на проде уже есть данные, по разделу «Резервная копия».
4. **`.env` прода.** Обе ссылки — по digest реестра одной ревизии: `KILO_MAN_COORDINATOR_IMAGE=kilo-man-coordinator@sha256:…`, `KILO_MAN_EXECUTOR_IMAGE=kilo-man-executor@sha256:…`.
5. **Первый запуск.**

   ```sh
   docker compose --profile manual pull     # образы из реестра
   docker compose up -d coordinator
   ```

6. **Проверка версии** — по порядку ниже. SHA релиза, digest реестра и ID образа обоих образов, итог проверки запиши в журнал выкладки.

### Проверка версии после выкладки

1. **Образ и метка.** Контейнер координатора создан из ссылки в `.env`, метка образа — SHA релиза:

   ```sh
   docker inspect --format '{{.Config.Image}} {{.Image}} {{.State.Status}}' "$(docker compose ps -q coordinator)"
   docker image inspect --format '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}}' kilo-man-coordinator@sha256:<digest из .env>
   docker image inspect --format '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}}' kilo-man-executor@sha256:<digest из .env>
   ```

   Ожидается: первая строка начинается со ссылки из `.env` (digest реестра), её второе поле — ID образа — равно первому полю второй строки, статус `running`; второе поле второй и третьей строк — полный `<SHA релиза>`. Образ исполнителя проверяется по образу: координатор создаёт контейнеры вызовов из ссылки `--executor-image`.
2. **Координатор открыл хранилище.** `docker compose ps` показывает `coordinator` в состоянии `running`, в `docker compose logs --tail=50 coordinator` нет строки «Хранилище недоступно» — с ней сервис завершается с кодом 1.
3. **`kilo-man confirm` отвечает.** `docker compose exec coordinator kilo-man confirm --db /data/km/km.sqlite --task <id> $E` (шаг 7 раздела «Каркас тестового стенда», `$E` — из `.env` прода) отвечает JSON `{call, state, reason}`; на базе без задачи — код 1 и причина, что запись отсутствует: бинарник читает базу.

### Откат в проде

Верни в `.env` предыдущие digest реестра обоих образов — их записывают при каждой выкладке — и пересоздай координатор по разделу «Откат образа». Данные при этом не меняются. Откат на версию до миграции схемы не проверялся: в этом случае данные восстанавливаются из копии, сделанной перед выкладкой, по разделу «Восстановление».
