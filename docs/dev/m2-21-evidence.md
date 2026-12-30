# Свидетельства протокола M2-21 (стенд по записи 003)

Выводы команд оператора на хосте `bobr55` (стенд `kilo-man`, образы `ef52472`), 2026-12-27 UTC. Оригиналы — каталог оператора `/home/bobrovsky/kilo-work/kilo-man/scratch/m2-21/` на хосте. Секретов нет: пароли и токены в выводы не попадают.

## Среда

### `00-env.txt`

```text
SHA ef52472b5564fae2dfb29b29238799cf9acf6b7a
coordinator sha256:c6f81385532379ea1413bb877dba0ce4202c6187509b4be6945543e917356f0c
executor sha256:5a36a4a45bb331fe300b331ad0fbf763ee021bda978d5432ac6bdbcb2d105df2
bobr55
PRETTY_NAME="Debian GNU/Linux 13 (trixie)"
Docker 29.6.1
5.2.0
29:KILO_MAN_WEB_HOST=kilo-man.dmz.dear.com.ru
36:KILO_MAN_WEB_PORT=443
40:KILO_MAN_SLOTS=3
51:KILO_MAN_LEAD_PROJECT=MinistrBob/kilo-man
d8524c994e9ae0de5d198f3f0c8ac1c0adb176a45f31ab7c999453d2dea56e11  /opt/kilo-man/coordinator/defaults.json
{
  "human": {
    "spec": true,
    "change": true,
    "plan": true,
    "pr": true,
    "close_issue": true,
    "exception": true,
    "milestone": true,
    "release": true,
    "protected": true,
    "production": true,
    "cleanup": true
  },
  "agent": {
    "automation": false,
    "branch_autoupdate": false
  },
  "app_checks": false,
  "label": "status:ready",
  "merge_method": "merge",
  "interval": "30s",
  "worktrees": "/work",
  "model": "zai-coding-plan/glm-5.4"
}
```

## Обновление: policy после включения файла умолчаний

### `01-policy.txt`

```text
## 2026-12-27T21:28:17Z policy --project
 Container kilo-man-leader-1 Running 
 Container kilo-man-coordinator-1 Running 
 Container kilo-man-web-1 Running 
 Container kilo-man-entry-1 Running 
 Container kilo-man-coordinator-run-8b07e4ca9943 Creating 
 Container kilo-man-coordinator-run-8b07e4ca9943 Created 
{"repo":"MinistrBob/kilo-man","policy_path":"/data/km/policy-kilo-man.json","policy_version":"665ab39c3583e04678116ef83e498f3245232a4ecb681f082aaed0ff170d13d5","defaults_path":"/data/km/defaults.json","defaults_version":"d8524c994e9ae0de5d198f3f0c8ac1c0adb176a45f31ab7c999453d2dea56e11","settings":{"agent.automation":{"value":true,"source":"policy"},"agent.branch_autoupdate":{"value":false,"source":"defaults"},"app_checks":{"value":false,"source":"defaults"},"human.change":{"value":true,"source":"defaults"},"human.cleanup":{"value":true,"source":"defaults"},"human.close_issue":{"value":false,"source":"policy"},"human.exception":{"value":true,"source":"defaults"},"human.milestone":{"value":true,"source":"defaults"},"human.plan":{"value":true,"source":"defaults"},"human.pr":{"value":false,"source":"policy"},"human.production":{"value":true,"source":"defaults"},"human.protected":{"value":true,"source":"defaults"},"human.release":{"value":true,"source":"defaults"},"human.spec":{"value":true,"source":"defaults"},"interval":{"value":"30s","source":"defaults"},"label":{"value":"status:ready","source":"defaults"},"merge_method":{"value":"merge","source":"defaults"},"model":{"value":"zai-coding-plan/glm-5.4","source":"defaults"},"worktrees":{"value":"/work","source":"defaults"}}}
```

## Критерий 1: правка interval в работающей службе

### `02-leader-started-before.txt`

```text
2026-12-27T21:27:59.867547985Z
```

### `02-interval-edit.txt`

```text
## 2026-12-27T21:29:41Z правка interval 30s→20s в работающей службе
leader-1  | умолчания: файл /data/km/defaults.json, версия d8524c994e9ae0de5d198f3f0c8ac1c0adb176a45f31ab7c999453d2dea56e11
leader-1  | умолчания: файл /data/km/defaults.json, версия 3839a6ce771f8e017b99e14d72cd8aca7cd0eb41d510a6773d5020dc67ef9698, было d8524c994e9ae0de5d198f3f0c8ac1c0adb176a45f31ab7c999453d2dea56e11
--- StartedAt после:
2026-12-27T21:27:59.867547985Z
--- пауза: метки времени последовательных раундов
2026-12-27T21:28:40
2026-12-27T21:29:03
2026-12-27T21:29:25
```

## Критерий 3

### `03-no-defaults-file.txt`

```text
## 2026-12-27T21:30:09Z файл умолчаний убран (переименован в defaults.json.off), служба запущена с прежними флагами compose
leader-1  | Служба не запущена: не задана модель ролей: назовите model в файле умолчаний /data/km/defaults.json или в политике ТП /data/km/policy-kilo-man.json.
leader-1  | Служба не запущена: не задана модель ролей: назовите model в файле умолчаний /data/km/defaults.json или в политике ТП /data/km/policy-kilo-man.json.
leader-1  | Служба не запущена: не задана модель ролей: назовите model в файле умолчаний /data/km/defaults.json или в политике ТП /data/km/policy-kilo-man.json.
--- расходящийся флаг --interval 10s (без файла: вшитое 30s):
Неизвестный аргумент "--db".
kilo-man — координатор разработки

kilo-man [--help]
kilo-man check-spec --repo <репозиторий> --path <путь в Git> --ref <ссылка> --accepted <SHA>
--- расходящийся --model:
Неизвестный аргумент "--db".
kilo-man — координатор разработки

--- (продолжение, файл возвращён на место) расходящийся флаг --interval 10s при файле 30s:
Служба не запущена: аргумент --interval "10s" расходится с умолчаниями установки для ТП MinistrBob/kilo-man: в файле умолчаний /data/km/defaults.json задано "30s".

--- расходящийся --model other/model:
Служба не запущена: аргумент --model "other/model" расходится с умолчаниями установки для ТП MinistrBob/kilo-man: в файле умолчаний /data/km/defaults.json задано "zai-coding-plan/glm-5.4".

--- расходящийся --merge-method squash:
Служба не запущена: аргумент --merge-method "squash" расходится с умолчаниями установки для ТП MinistrBob/kilo-man: в файле умолчаний /data/km/defaults.json задано "merge".
```

### `03b-no-file-flags.txt`

```text
## 2026-12-27T22:18:57Z критерий 3: без файла умолчаний — служба с прежними флагами (--model, --worktrees), 12 секунд
умолчания: файл /data/km/defaults.json отсутствует, действуют вшитые значения
опрос метки не выполнен: ТЗ "docs/spec.md": не удалось разрешить проверяемую ссылку "origin/develop": exit status 128 (fatal: cannot change to '/work/tp': No such file or directory)
задача 2: unsuccessful таймаут ТП 30m0s с конца вызова, PR с веткой feature/66-issue в develop не найден: вызов developer остановлен с ошибкой: run ended with an auto-rejected permission; pass --auto for autonomous use; снимок w
задача 15: done issue #120 закрыта после результата на 0160fcab42281ed844219675edb802c462551953: событие CE_lADOWIpBLs8AAAABqx7dAc8AAAAJgQzGjg в 2026-12-26T20:36:53Z (учётная запись MinistrBob) — задача выполнена
--- расходящийся --interval 10s:
Служба не запущена: аргумент --interval "10s" расходится с действующим для ТП MinistrBob/kilo-man значением "30s", вшитым в программу: назовите interval в политике /data/km/policy-kilo-man.json или в файле умолчаний /data/km/defaults.json, чтобы его изменить.
```

## Критерий 4: опечатка в файле умолчаний

### `04-typo.txt`

```text
## 2026-12-27T21:31:11Z опечатка "lable" в defaults.json: запуск службы
leader-1  | Конфигурация недействительна, служба не запущена: ТП MinistrBob/kilo-man: умолчания /data/km/defaults.json: недействительны: неизвестный ключ "lable"
leader-1  | Конфигурация недействительна, служба не запущена: ТП MinistrBob/kilo-man: умолчания /data/km/defaults.json: недействительны: неизвестный ключ "lable"
--- команда policy:
умолчания /data/km/defaults.json: недействительны: неизвестный ключ "lable"

EXIT=1
--- служба leader: состояние и число перезапусков
restarting restarts=7
```

## Критерий 5: полный вывод policy

### `05-policy-full.txt`

```text
## 2026-12-27T22:18:48Z критерий 5: полный вывод policy
{"repo":"MinistrBob/kilo-man","policy_path":"/data/km/policy-kilo-man.json","policy_version":"2afea18bac0cd9a0a43a705933f4143ccbee7a5f6d8378f6e5188225b8deafd3","defaults_path":"/data/km/defaults.json","defaults_version":"d8524c994e9ae0de5d198f3f0c8ac1c0adb176a45f31ab7c999453d2dea56e11","settings":{"agent.automation":{"value":true,"source":"policy"},"agent.branch_autoupdate":{"value":false,"source":"defaults"},"app_checks":{"value":false,"source":"defaults"},"human.change":{"value":true,"source":"defaults"},"human.cleanup":{"value":true,"source":"defaults"},"human.close_issue":{"value":false,"source":"policy"},"human.exception":{"value":true,"source":"defaults"},"human.milestone":{"value":true,"source":"defaults"},"human.plan":{"value":true,"source":"defaults"},"human.pr":{"value":true,"source":"policy"},"human.production":{"value":true,"source":"defaults"},"human.protected":{"value":true,"source":"defaults"},"human.release":{"value":true,"source":"defaults"},"human.spec":{"value":true,"source":"defaults"},"interval":{"value":"30s","source":"defaults"},"label":{"value":"status:ready","source":"defaults"},"merge_method":{"value":"merge","source":"defaults"},"model":{"value":"zai-coding-plan/glm-5.4","source":"defaults"},"worktrees":{"value":"/work","source":"defaults"}}}
```

## Критерий 2: human.pr

### `05-human-pr.txt`

```text
## 2026-12-27T21:32:28Z критерий 2: в политике ТП human.pr: true (файл умолчаний: human.pr: true) — PR после PASS должен ждать одобрения
2026-12-27T21:32:28Z
```

### `06-human-pr-false-merge.txt`

```text
## 2026-12-27T22:23:02Z критерий 2: в файле умолчаний human.pr: false; в политике ТП нет ключа human; ручной merge --task 25 при попытке в стадии needs-human вернул сохранённое состояние без оценки допуска (dispatch/merge.go) — наблюдением мержа без одобрения не является
human.pr: {'value': False, 'source': 'defaults'} defaults_version: ed4cd5178961f8d50fb74b9c5bf94b2da239ddbdc93dd3a961f88a744e312ec9
--- merge --task 25:
{"stage":"needs-human","reason":"допуск к мержу выполнен: PR #188 на b48fee4180df0ca97f6b912dc0dd7d331a52c20b — обязательный CI успешен, независимый PASS reviewer, исход каждого замечания подтверждён, база не менялась; нужно одобрение владельца (human.pr = true, политика 2afea18bac0cd9a0a43a705933f4143ccbee7a5f6d8378f6e5188225b8deafd3)","sha":"b48fee4180df0ca97f6b912dc0dd7d331a52c20b","merge":""}
```

## Критерий 6

### `07-notices.txt`

```text
## 2026-12-27T22:27:52Z критерий 6 (обращения): открыто обращение 37 (issue #126); ТП берёт human.pr из умолчаний (в политике ключа human нет)
--- до правок:
(33, 29, 'superseded', '9bd6185145a0')
(34, 29, 'resolved', '9bd6185145a0')
(37, 29, 'superseded', 'ed2cee839afa')
(40, 29, 'open', 'ed2cee839afa')
--- правка 1: interval 30s → 25s в defaults.json
(33, 29, 'superseded', '9bd6185145a0')
(34, 29, 'resolved', '9bd6185145a0')
(37, 29, 'superseded', 'ed2cee839afa')
(40, 29, 'open', 'ed2cee839afa')
--- (после правки interval: обращения те же, открыты)
--- правка 2: human.pr false → true в defaults.json
(33, 29, 'superseded', '9bd6185145a0')
(34, 29, 'resolved', '9bd6185145a0')
(37, 29, 'superseded', 'ed2cee839afa')
(40, 29, 'superseded', 'ed2cee839afa')
(42, 29, 'open', 'ed2cee839afa')
--- (после правки human.pr: прежнее обращение заменено новым)
```

### `08-worktrees.txt`
```text
## 2026-12-27T22:29:54Z критерий 6 (worktrees): в политике ТП worktrees: /work/wt-003
код 0; worktrees: {'value': '/work/wt-003', 'source': 'policy'} human.pr: {'value': False, 'source': 'policy'}

## 2026-12-27T22:35:01Z рабочая копия задачи #194 (M2-38), выданной после правки политики:
/work/wt-003/issue-194
/work/wt-003/issue-194  385501a [feature/194-issue]
```text
## 2026-12-27T22:29:54Z критерий 6 (worktrees): в политике ТП worktrees: /work/wt-003
код 0; worktrees: {'value': '/work/wt-003', 'source': 'policy'} human.pr: {'value': False, 'source': 'policy'}
```

## 2026-12-30T04:20:21Z критерий 3 (дополнение по четвёртому вердикту): служба без файла умолчаний с прежними флагами — три раунда

Одноразовый запуск сервиса `leader` с `/work` (файл `/opt/kilo-man/coordinator/defaults.json` переименован на время запуска, затем возвращён; сервис `leader` на время проверки остановлен и запущен снова):

```
docker compose -p kilo-man -f compose.yml --env-file .env --profile lead run -d --name m221-c3 leader coordinator --db /data/km/km.sqlite --lead --project MinistrBob/kilo-man --slots 3 --worktrees /work --model zai-coding-plan/glm-5.4 --label status:ready --merge-method merge
docker logs -t m221-c3
```

`docker logs -t` (метки времени Docker): начало раунда — строка состояния задачи 31 в каждом раунде; пауза между раундами — `interval` 30 с плюс длительность обхода.

```
2026-12-30T04:20:21.500536598Z умолчания: файл /data/km/defaults.json отсутствует, действуют вшитые значения
2026-12-30T04:20:21.500669587Z задача 31: needs-human таймаут ТП 30m0s с конца вызова, PR с веткой feature/205-issue в develop не найден: вызов developer завершился без ошибки; снимок worktree: локальный дифф не получен: worktree задачи недоступен координатору: в контейнерном режиме worktree задачи лежит в контейнере вызова
2026-12-30T04:20:58.945625249Z задача 31: needs-human таймаут ТП 30m0s с конца вызова, PR с веткой feature/205-issue в develop не найден: вызов developer завершился без ошибки; снимок worktree: локальный дифф не получен: worktree задачи недоступен координатору: в контейнерном режиме worktree задачи лежит в контейнере вызова
2026-12-30T04:21:32.522083971Z задача 31: needs-human таймаут ТП 30m0s с конца вызова, PR с веткой feature/205-issue в develop не найден: вызов developer завершился без ошибки; снимок worktree: локальный дифф не получен: worktree задачи недоступен координатору: в контейнерном режиме worktree задачи лежит в контейнере вызова
```

Три раунда: `04:20:21Z` → `04:20:58Z` → `04:21:32Z` (37 и 34 секунды — пауза 30 с и обход GitHub); строка «умолчания: файл /data/km/defaults.json отсутствует, действуют вшитые значения» — та же, что в `03-no-defaults-file.txt`.

Прежняя политика из копии — SHA-256:

```
665ab39c3583e04678116ef83e498f3245232a4ecb681f082aaed0ff170d13d5  /home/bobrovsky/kilo-work/kilo-man/scratch/db-backup/m2-21-20261228/coordinator/policy-kilo-man.json
```

`policy` на момент дополнения (30.12, после проверок критериев 2 и 6 и standing-политики `human.pr: false`, `human.close_issue: false`): код 0.

```
## 2026-12-30T04:22:19Z policy --db /data/km/km.sqlite --project MinistrBob/kilo-man
 Container kilo-man-leader-1 Running 
 Container kilo-man-coordinator-1 Running 
 Container kilo-man-web-1 Running 
 Container kilo-man-entry-1 Running 
 Container kilo-man-coordinator-run-c7c3965b4b38 Creating 
 Container kilo-man-coordinator-run-c7c3965b4b38 Created 
{"repo":"MinistrBob/kilo-man","policy_path":"/data/km/policy-kilo-man.json","policy_version":"9f3b59258cd0a299744f92aa5e57057ac6ace2c94faa0ff6f20150d1091c7a66","defaults_path":"/data/km/defaults.json","defaults_version":"ed4cd5178961f8d50fb74b9c5bf94b2da239ddbdc93dd3a961f88a744e312ec9","settings":{"agent.automation":{"value":true,"source":"policy"},"agent.branch_autoupdate":{"value":false,"source":"defaults"},"app_checks":{"value":false,"source":"defaults"},"human.change":{"value":true,"source":"defaults"},"human.cleanup":{"value":true,"source":"defaults"},"human.close_issue":{"value":false,"source":"policy"},"human.exception":{"value":true,"source":"defaults"},"human.milestone":{"value":true,"source":"defaults"},"human.plan":{"value":true,"source":"defaults"},"human.pr":{"value":false,"source":"policy"},"human.production":{"value":true,"source":"defaults"},"human.protected":{"value":true,"source":"defaults"},"human.release":{"value":true,"source":"defaults"},"human.spec":{"value":true,"source":"defaults"},"interval":{"value":"30s","source":"defaults"},"label":{"value":"status:ready","source":"defaults"},"merge_method":{"value":"merge","source":"defaults"},"model":{"value":"zai-coding-plan/glm-5.4","source":"defaults"},"worktrees":{"value":"/work","source":"policy"}}}
```

## 2026-12-30 решения владельца (сессия координатора, дословно)

Критерий 2: «Критерий 2 - принимаю» — мерж без одобрения выполнен службой (запись попытки 26: «…решение КМ: human.pr = false (умолчания ed4cd517…); одобрение не требуется, шаг мержа оценит допуск по правилу политики» → «PR #188 слит…»), ручного мержа не было; принято как расхождение с протоколом. Вид обращения 41 — `protected` (PR #188 изменяет гейты, `human.protected = true`).

Критерий 7: «Критерий 7 - да» — `compose.override.yml` в каталоге Compose пуст (0 байт): секций и секретов нет, флагов службе не передаёт.
