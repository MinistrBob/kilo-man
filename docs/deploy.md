# Выкладка kilo-man

Порядок для первой вехи следует [ТЗ](spec.md#развёртывание-на-виртуальной-машине) и [правилам dev-pipeline](https://github.com/MinistrBob/dev-pipeline/blob/main/docs/deploy.md). Хосты, домены, учётки и адреса проверки владелец указывает при подготовке окружения.

1. **Тест.** Подготовить Linux-ВМ, Compose-проект и постоянные каталоги координатора и исполнителя. Настроить HTTPS и вход в панель. После успешного CI в `develop` развернуть тестовый образ, проверить доступ из браузера и записать SHA, digest и результат.
2. **Прод.** Подготовить отдельные параметры среды, данные и секреты: в частности, токен координатора в `coordinator.env` прода — отдельная учётная запись или приложение с правом записи в репозиторий ТП (мерж PR, метки), не токен роли исполнителя. Владелец выкладывает по проверенному digest после успешных CI и тестовой проверки на SHA релиза в `main`. Способ выкладки и действия владельца фиксируются после прогона теста.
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

`KILO_MAN_SECRETS_DIR/executor.env` лежит вне Git с правами `600`; владелец — пользователь `KILO_MAN_UID`, от которого работает координатор. Строки `KEY=VALUE`: пустые строки и комментарии с `#` пропускаются, кавычки не разбираются. Координатор читает файл один раз при старте своей команды — `run`, `coordinator`, `confirm` или `dispatch` — и передаёт значения в окружение контейнера вызова; в логи попадают только имена.

Ограничение M1: файл смонтирован в контейнер координатора только для чтения — так координатор передаёт учётные данные роли контейнеру вызова; исполнителю по-прежнему недоступны база, сокет Docker и секреты координатора. Токен самого координатора для GitHub лежит отдельно — в `KILO_MAN_SECRETS_DIR/coordinator.env` (раздел «Диспетчер в контейнерном режиме»).

```sh
  GH_TOKEN=<токен роли>
  KILO_MAN_KILO=/usr/local/bin/kilo
```

`KILO_MAN_KILO` — необязательная подмена пути к Kilo CLI исполнителя без изменения команды контейнера. Остальные ключи — учётные данные, которых требует роль в профиле тестового ТП; `GH_TOKEN` читают `gh` и `git` через credential helper, идентичность Git для коммитов настоящих ролей приведена в разделе «Диспетчер в контейнерном режиме».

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

### 8. Диспетчер в контейнерном режиме

Диспетчер ведёт задачу по шагам: `dispatch` — один шаг (выдача developer или reviewer, сверка с GitHub, переход стадии), `admit` — проверка допуска к мержу, `merge` — шаг мержа и ожидание обязательного CI целевой ветки. С флагами исполнителя `$E` роли шага запускаются в контейнерах вызовов, как в `run`; без них — через локальный Kilo CLI самого контейнера координатора.

```sh
D="--db /data/km/km.sqlite --task <id> --github <owner/name> --repo /work/tp --worktree /work/issue-<N> \
  --branch feature/<N>-slug --spec <ссылка на принятую редакцию ТЗ> --checks <имена через запятую> \
  --reviewer <учётная запись> --model provider/model"
A="--db /data/km/km.sqlite --task <id> --github <owner/name> --checks <имена через запятую> \
  --reviewer <учётная запись> --allow <путь ТП>"

# Один шаг диспетчера.
docker compose exec coordinator kilo-man dispatch $D $E

# Сверка после перезапуска КМ до повторной выдачи и её повтор по запросу оператора — те же флаги.
docker compose exec coordinator kilo-man dispatch $D --recover $E
docker compose exec coordinator kilo-man dispatch $D --recheck $E

# Допуск к мержу и шаг мержа: роли не запускают, флаги исполнителя принимают, но не используют.
docker compose exec coordinator kilo-man admit $A $E
docker compose exec coordinator kilo-man merge $A --merge-method squash $E
```

- **Пути.** `--repo` и `--worktree` — пути внутри контейнера исполнителя (`/work/tp`, `/work/issue-<N>`): с Git работает исполнитель, координатор хранит назначенные путь и ветку.
- **Рабочая ветка с «/» в имени.** `--base` — полная ссылка для Git (`origin/e2e/m1`, `origin/release/1.0`): от неё исполнитель создаёт worktree. Базой pull request диспетчер считает имя ветки без удалённого хранилища (`e2e/m1`, `release/1.0`) — по нему ищется PR и оно называется роли в сообщении. Первый компонент ссылки считается именем удалённого хранилища, поэтому ветка с «/» в имени указывается только вместе с ним; `develop` без удалённого хранилища остаётся `develop`.
- **`--kilo` в контейнерном режиме не используется.** CLI исполнителя задаёт образ, а путь к нему при необходимости — `KILO_MAN_KILO` в `executor.env`.
- **`executor.env` для настоящих ролей** содержит учётные данные роли и идентичность Git для коммитов, которые роль отправляет в PR:

  ```sh
  GH_TOKEN=<токен роли>
  GIT_AUTHOR_NAME=<имя>
  GIT_AUTHOR_EMAIL=<почта>
  GIT_COMMITTER_NAME=<имя>
  GIT_COMMITTER_EMAIL=<почта>
  KILO_MAN_KILO=/usr/local/bin/kilo
  ```

- **Токен координатора — отдельный секрет.** Команды `connect`, `dispatch`, `admit` и `merge` обращаются к GitHub от имени координатора: клиент берёт токен из переменной `KILO_MAN_GITHUB_TOKEN` (если задана — заголовок `Authorization: Bearer` во всех запросах) и передаёт его в `github.NewClient`; в контейнере сервиса переменную задаёт `env_file: ${KILO_MAN_SECRETS_DIR:?}/coordinator.env` — файл `KEY=VALUE` вне Git с правами `600`, как `executor.env`:

  ```sh
  KILO_MAN_GITHUB_TOKEN=<токен координатора>
  ```

  Токен координатора — не `GH_TOKEN` роли из `executor.env`: роль работает с Git и `gh` в контейнере вызова от своего токена, координатор — с REST API (мерж PR, метки `status:needs-human`, чтение PR и CI) от своего. Без токена запросы идут анонимно: чтение публичного репозитория работает в пределах лимита анонимного доступа (60 запросов в час на источник), а каждая запись — `PUT /pulls/<N>/merge`, постановка и снятие меток — падает с «доступ к GitHub не разрешён: статус 401». Вывод команды токен не содержит.
- **Сверка `--recover` и `--recheck`.** В контейнерном режиме координатор спрашивает исполнителя вызова и осматривает контейнер `kilo-man-call-<id>`. Контейнер не работает или отсутствует в Docker — остановка подтверждена осмотром: слот освобождается, вызов получает запись о прерывании, попытка продолжает работу с прежними PR и историей (после `needs-human` — с возвратом из ожидания и снятием метки). Контейнер работает и исполнитель отвечает, что роль ещё работает, — ничего не выдаётся, шаг возвращает прежнюю стадию с причиной «роль вызова ещё работает». Осмотр не удался или контейнер помечен номером другого вызова — попытка идёт в `needs-human`. В локальном режиме, без `$E`, остановку подтверждает только человек: `--recover` переводит задачу в `needs-human` с меткой `status:needs-human`, слот и worktree остаются удержанными.
- **Окно запуска.** Активный вызов моложе окна запуска (30 с готовности + 1 мин запас с момента записи вызова) сверка не трогает, даже если исполнитель ещё не знает вызова: `dispatch --recover` отвечает ошибкой «исполнитель ещё не ответил в окне запуска» с кодом 1 и прежним состоянием попытки. Повтори сверку после окна или дождись сервиса `coordinator` — он сверяет каждые 10 секунд сам.
- **Кто подтвердил остановку.** Когда `dispatch --recover` сам подтверждает остановку осмотром, запись о прерывании в журнале читается «… прерван перезапуском КМ: остановка подтверждена сверкой». Когда сервис `coordinator` подтвердил её раньше, сверка находит вызов уже остановленным и пишет «… прерван перезапуском КМ: остановка подтверждена сверкой (другим процессом КМ)». Формулировка «шаг повторён после сбоя» остаётся шагу без `--recover`: по записям вызова нельзя отличить вызов, остановленный другим процессом КМ, от вызова, за которым шаг упал до записи в журнале, — диспетчер судит по команде.
- **Неудачный первый вызов.** Вызов developer первой выдачи, завершённый ошибкой до запуска роли (на стенде — неудачная подготовка worktree: вызов `stopped` с причиной и без сессии), переводит попытку в `needs-human` с причиной вызова в журнале и меткой `status:needs-human`: повторный шаг упал бы так же, а PR никто не откроет. Вызов с сессией и причиной (роль работала) объектом этого правила не является — попытка ждёт PR как обычно.
- **Задача в базе.** `dispatch`, `admit` и `merge` работают по задаче и попытке, созданным резервированием `store.Reserve` (`cmd/kilo-man/internal/store`): оно записывает задачу, активную попытку и слот. Команды `connect` и `dispatch` их не создают — CLI подключения issue с резервированием пока нет, это открытый вопрос владельца. На стенде резервирование выполняется одноразовым вызовом `store.Reserve` из Go-кода (программа или тест вне репозитория) с реквизитами подготовленной issue; готового средства в репозитории нет.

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
