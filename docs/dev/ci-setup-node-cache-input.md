# actions/setup-node: вход `cache` — строка, а не булево; `cache: false` падает на шаге

Компоненты и пути: сборка и CI — `.github/workflows/ci.yml` (шаг `actions/setup-node`), гейт —
правит координатор.

## Что случилось

При выполнении issue #219 (30.12.2026) в `ci.yml` шаг `actions/setup-node@v6` получил
`cache: false` по аналогии с `actions/setup-go@v6`, у которого вход `cache` булев. У
`setup-node` вход `cache` — имя менеджера пакетов (`npm`, `yarn`, `pnpm`), и YAML `false`
приходит в действие строкой `"false"`: `core.getInput('cache')` истинно, `restoreCache('false')`
вызывает `getPackageManagerInfo('false')`, получает `null` и бросает `Caching for 'false' is
not supported` — шаг, а с ним и `make check`, заканчиваются до тестов (работа CI — около 18 с
вместо 2,5 минут). Установлено по исходнику действия v6 (`src/main.ts`, `src/cache-restore.ts`,
`src/cache-utils.ts`) и времени работы; лог CI роль не читала.

## Как распознать

Работа `check` в `gh pr checks` падает за секунды, не доходя до `make test`; шаг
`Setup Node.js environment` красный с текстом `Caching for 'false' is not supported`.

## Как правильно

- У `setup-node` не задавать `cache`, если кэш не нужен: автоматическое кэширование включается
  только при полях `packageManager` или `devEngines.packageManager` в `package.json`; при
  необходимости его отключают входом `package-manager-cache: false`.
- Булевы входы сверять по `action.yml` конкретного действия: у `setup-go` `cache` булев, у
  `setup-node` — перечисление.
