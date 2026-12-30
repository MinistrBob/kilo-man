# svelte-check не находит типы компонента без `lang="ts"`, а Vitest в jsdom берёт серверную сборку Svelte

Компоненты и пути: Веб-панель владельца — `ui/` (`App.svelte`, `*.test.ts`, `vite.config.ts`,
`tsconfig.json`); цели `make ui-lint`, `make ui-test`, `make ui-verify` — `Makefile`.

## Что случилось

При выполнении issue #219 (30.12.2026) первый каркас `ui/` упал на двух целях `make check`:

1. `make ui-lint` (`svelte-check --fail-on-warnings`): `Error: Could not find a declaration
   file for module './App.svelte'. '…/ui/App.svelte' implicitly has an 'any' type` (TS7016) в
   `App.test.ts`, где компонент импортируется из TypeScript. Причина: `App.svelte` не имел блока
   `<script lang="ts">` — svelte2tsx создаёт объявления только для компонентов на TypeScript;
   компонент без `lang="ts"` для импорта из `.ts` — модуль JavaScript без объявлений, а при
   `strict` это ошибка. Снятие ограничения `"types"` в `tsconfig.json` не помогло (проверено) —
   дело не в нём.
2. `make ui-test` (Vitest, `environment: 'jsdom'`): `Svelte error: lifecycle_function_unavailable:
   `mount(...)` is not available on the server`. Причина: в Node условие экспорта `browser` не
   действует, и пакет `svelte` резолвится в серверную сборку (`src/index-server.js`), где `mount`
   нет.

## Как распознать

- `make ui-lint` падает с TS7016 на строке импорта `.svelte`-компонента в `.ts`-файле; путь в
  сообщении — реальный путь компонента.
- `make ui-test` падает в `render(...)` с `lifecycle_function_unavailable`; в стеке —
  `svelte/src/internal/server/errors.js`, `index-server.js`.
- Оба отказа не видны в `make ui-build`: сборка проходит и с ними.

## Как правильно

1. Каждый компонент `ui/`, который импортируется из TypeScript — в том числе из теста, — имеет
   `<script lang="ts">`, даже пустой с комментарием: это метка языка для svelte2tsx, а не место
   для кода.
2. В `vite.config.ts` после `svelte()` стоит `svelteTesting()` из `@testing-library/svelte/vite`
   (настройка из README библиотеки): под Vitest (`process.env.VITEST`) плагин ставит условие
   резолва `browser` перед `node`, добавляет авто-очистку DOM (`cleanup` после каждого теста) и
   `ssr.noExternal` для пакетов библиотеки; вне Vitest ничего не делает, поэтому на `vite build`
   не влияет. То же вручную: `resolve: process.env.VITEST ? { conditions: ['browser'] } :
   undefined` — как в документации SvelteKit.
3. Правку `ui/` подтверждать тремя целями — `make ui-lint`, `make ui-test`, `make ui-verify`:
   зелёная сборка не означает, что линт и тесты зелёные.
4. `make ui-verify` пересобирает бандл и сверяет его с закоммиченным (`git diff --exit-code`);
   после правки `ui/` пересобранные `main.js` и `main.css` (`make ui-build`) входят в тот же PR
   (AGENTS.md).
