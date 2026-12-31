# Панель открывает базу на каждый запрос и не мигрирует её, а entry считает хэш из stdin

С 26.12.2026 точка входа — Angie, а не Caddy: `deploy/entry.sh` собирает `deploy/entry.conf.in`
в `/etc/angie/http.d/kilo-man.conf` и пишет файл паролей с crypt-хэшем. Пункты 3–5 и первые два
признака ниже описывают прежний контейнер Caddy; для Angie действуют те же правила и новые
ограничения — см. «Angie вместо Caddy».

Компоненты и пути: Веб-панель владельца — `cmd/kilo-man/internal/web/` (`source.go`, `reader.go`,
`auth.go`, `server.go`), хранилище — `cmd/kilo-man/internal/store/store.go` (`OpenReadonly`),
`store/schema.go` (сверка схемы), `store/meta.go` (отметки сверки `Freshness`); развёртывание —
`compose.yml` (сервисы `web`, `entry`), `deploy/entry.sh`, `deploy/entry.conf.in`.

## Что случилось

1. Панель не пишет в базу координатора, а в Compose её каталог данных смонтирован только для
   чтения. `store.Open` не годится: он выполняет DDL схемы и миграцию. `OpenReadonly` открывает
   соединение `mode=ro` с `_pragma=query_only(1)`, и соединение живёт один запрос (`web.Source`):
   запрос открыл базу, прочитал и закрыл. Держать соединение нельзя: после чистого закрытия
   писателя служебные файлы `-wal` и `-shm` исчезают, а на каталоге `:ro` соединение чтения не
   может создать `-shm`. Поэтому отказ открытия стоит одного ответа 503 с причиной, а следующий
   запрос пробует снова — сервис не завершается и не уходит в цикл перезапуска (решение КМ,
   монтирование `:ro` сохранено).
   **С записи 006 (M2-41, PR #239, 2026-12-31) каталог данных монтируется сервису `web` на
   запись целиком** — панель пишет файлы настроек (политику ТП и `defaults.json`, атомарной заменой)
   и журнал `settings-changes.jsonl` ([заметка](panel-rename-over-a-mount-and-form-version.md)),
   а `.env` каталога Compose — только для чтения (`/run/kilo-man/env`, блок «Окружение стенда»).
   «Только для чтения» теперь относится к базе и держится кодом — `OpenReadonly`, `mode=ro`,
   `query_only(1)`, тест `TestDatabaseBeforeMetaOpensAndReadOnlyNeverWrites` (`store/meta_test.go`)
   и `TestComposeGivesThePanelTheDataDirectoryForWriting` (`cmd/kilo-man/deploy_test.go`), — а не
   флагом монтирования. Соединение по-прежнему живёт один запрос; на каталоге для записи
   соединение `mode=ro` может создать `-wal` и `-shm` у закрытой чисто базы и не удаляет их при
   закрытии ([заметка](readonly-command-leaves-wal-files.md)) — базу это не меняет.
2. База прежней схемы. Соединение чтения её не мигрирует: `OpenReadonly` сверяет таблицы и
   столбцы с опорной схемой (база в памяти, созданная текущим кодом) и отказывает с
   `store.ErrSchema`, называя первую недостающую часть. Без сверки те же запросы падали с
   «no such column: merge_sha» — причина та же, но владельцу непонятная. Порядок запуска:
   сначала координатор этой версии, затем панель.
3. `entry`: у образа caddy `ENTRYPOINT ["caddy"]`, поэтому сценарий запускается через
   `entrypoint: ["/bin/sh", "-c"]`, а `command` — список с одним элементом-блоком. Строковый
   `command` (folded `>-`) Compose при exec-форме entrypoint разбивает по пробелам и кавычкам:
   `sh -c export` печатает окружение и выходит с кодом 0 — цикл перезапуска.
4. `entry`: `.env` в Compose служит только для подстановки в YAML. Чтобы Caddyfile развернул
   `{$KILO_MAN_WEB_HOST}` и `{$KILO_MAN_WEB_USER}`, переменные передаются в контейнер через
   `environment`; с пустым адресом Caddy отвечает «unrecognized global option: tls».
5. `caddy hash-password --plaintext` получает пароль аргументом, который виден в `/proc`. Без
   флага команда читает пароль из stdin (документация Caddy, `caddy hash-password`), поэтому
   сценарий подаёт `printf '%s\n' "$(cat web.passwd)" | caddy hash-password`.
6. Шаблоны из `embed.FS` называются по имени файла: `template.New("list").ParseFS(…,
   "templates/list.html")` оставляет шаблон `list` пустым, а `ExecuteTemplate` отвечает
   «incomplete template». Имя шаблона должно совпадать с базовым именем файла.

## Как распознать

- `docker compose ps` показывает `entry` в постоянном перезапуске, в логе — строки окружения:
  строковый `command`. Проверка: `docker inspect "$(docker compose ps -q entry)" --format
  '{{json .Config.Cmd}}'` даёт одну строку с `export` и `exec caddy run`. У Angie образ без
  ENTRYPOINT: `entrypoint` — `["/bin/sh", "/etc/kilo-man/entry.sh"]`, а `docker compose exec
  entry angie -t` отвечает `successful`.
- Caddy: `unrecognized global option: tls` — пустой `KILO_MAN_WEB_HOST` в контейнере.
- Панель: 503 «База недоступна: unable to open database file» — координатор закрыл базу или её
  ещё нет; 503 «база создана прежней схемой: нет столбца …» — запусти координатор этой версии.
  В обоих случаях `web` остаётся `running` без перезапусков.
- Панель: показ работает, а сохранение настроек — 503 «Файл не заменён: … Прежний файл на месте;
  проверьте, что каталог данных смонтирован панели на запись, и повторите отправку»; блок
  «Окружение стенда» — «файл .env панели недоступен». Стенд не пересоздал `web` по `compose.yml`
  записи 006: у контейнера каталог данных ещё `:ro`, а `.env` не смонтирован. Проверка:
  `docker inspect "$(docker compose ps -q web)" --format '{{range .Mounts}}{{.Destination}} rw={{.RW}}{{"\n"}}{{end}}'`
  — `/data/km rw=true`, `/run/kilo-man/env rw=false`; иначе `docker compose up -d --force-recreate web entry`.
- Страницы 500 «Страница не собрана», в логе — `incomplete template`.

## Как правильно

- Чужую базу читай отдельным соединением `store.OpenReadonly` на запрос, без DDL; отказ — 503
  с причиной и повтор на следующем запросе, а не выход сервиса.
- «Только чтение» базы держи кодом (`OpenReadonly`), а не флагом `:ro` всего каталога: с записи 006
  панель пишет в каталог данных файлы настроек и журнал, каталог смонтирован ей на запись.
  Файлы, которые панель заменяет переименованием, не монтируй по одному — каталог целиком
  ([заметка](panel-rename-over-a-mount-and-form-version.md)).
- Схему не мигрируй соединением чтения: сверь с опорной и скажи, что обновляет её координатор.
- С exec-формой `entrypoint` давай `command` списком из одного блока; переменные конфигурации
  передавай через `environment`; секрет сторонней программе — через stdin.

## Angie вместо Caddy

- В образе `docker.angie.software/angie` нет ENTRYPOINT и сценария входа: `entrypoint` задаёт
  `compose.yml` — `/bin/sh /etc/kilo-man/entry.sh`, сценарий в конце делает `exec angie -g
  'daemon off;'`. Поэтому строковый `command` и обход через `sh -c` больше не нужны.
- Директива `user` для `basic_auth` есть только в Angie Pro: базовый образ на 1.12.7 отвечает
  «"user" directive is not allowed here» на уровне http и server. Используется штатный
  `auth_basic_user_file` — файл `/run/kilo-man/htpasswd` пишет сценарий при старте.
- В alpine-сборке BusyBox `cryptpw -m bcrypt` молча выдаёт хэш `$1$` (MD5), поэтому сценарий
  берёт `-m sha512` и проверяет префикс `$6$`: Angie сверяет хэши системным `crypt()`.
- Файл паролей читает рабочий процесс от учётной записи `angie`: сценарий делает `chown angie`
  и `600`.
- `/etc/angie/http.d/default.conf` образа слушает порт 80; сценарий его удаляет, чтобы в
  контейнере оставался один сервер панели на 443.
