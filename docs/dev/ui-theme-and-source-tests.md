# Тема, значки и исходники в тестах `ui/`

Заметки задачи M2-53 (каркас интерфейса, запись 008). Код: `ui/theme.svelte.ts`, `ui/style.css`, `ui/Icon.svelte`, `ui/style.test.ts`.

## Переключатель темы без правил по атрибуту в `style.css`

`style.css` держит значения в двух блоках — светлая `:root` и тёмная `:root` внутри `@media (prefers-color-scheme: dark)` — и не содержит селекторов `data-theme`: до скрипта и без него тема следует системе. Носитель темы — атрибут `data-theme` корневого элемента (`dark`, `Light`), его выставляет `startTheme()` в `main.js` до `mount`.

Чтобы выбранный вручную вариант действовал и против системы, `installSwitch()` читает оба блока загруженной таблицы через CSSOM и добавляет в неё же два правила — `:root[data-theme="dark"]` и `:root[data-theme="Light"]` — из тех же объявлений, без второй копии токенов. CSP (`style-src 'self'`) не пускает встроенный элемент стиля, а `insertRule` в свою таблицу — пускает.

- Таблицу даёт `document.querySelector('link[href="/assets/main.css"]').sheet`; если она ещё не загружена — переключатель работает, но вручную выбранный вариант против системы не подействует до перезагрузки.
- Токены `*-soft` заданы через `color-mix(in srgb, …)`: правила переключателя переносят их как текст, `var()` разрешаются в контексте правила.
- Имена значений — как в записи 008 и образце: `dark` и `Light` (с большой буквы).

## `@lucide/svelte`: какую версию брать

Зависимость добавляется записью в `package.json` и `package-lock.json` вручную — цели `make` для `npm install <пакет>` нет, а прямые вызовы `npm` оболочка роли отвергает. Запись в lock берётся из реестра (`dist.tarball`, `dist.integrity`, `peerDependencies`), проверяется `make ui-deps` (`npm ci`).

`@lucide/svelte@1.97.0` не годится: в tarball файлы лежат в `dist/src/…`, а `exports` указывает на `dist/…` — импорт `@lucide/svelte/icons/plus` не разрешается. Рабочая версия — `1.96.0` (собрана `@sveltejs/package` v3 с правильной раскладкой). Перед обновлением проверяйте раскладку `node_modules/@lucide/svelte/dist/`.

Значки импортируются по одному: `@lucide/svelte/icons/<name>`; старые имена (`check-circle`, `alert-triangle`, `x-circle`, `minus-circle`) существуют как псевдонимы. Значок без свойств доступности получает `aria-hidden="true"` сам; `Icon.svelte` передаёт его явно.

## `?raw` для `.css` в Vitest возвращает пустую строку

`import.meta.glob('./style.css', { query: '?raw' })` в Vitest даёт `""`: таблицы стилей подменяются пустыми модулями. `style.test.ts` читает исходник через `node:fs` (`readFileSync('style.css')`, путь относительно каталога `ui/` — оттуда работает `npm test`) с `// @ts-expect-error TS2307`: `@types/node` в `ui/` нет, как и у импорта `main.js` в `main.test.ts`.

## Поиск по исходникам vs DOM

`sources.test.ts` ищет запрещённые записи (`style=`, `{@html`, `transition:`…) по тексту `ui/**/*.svelte` — включая комментарии. Не пишите эти подстроки в комментариях компонентов. Аналогично тест `style.css` ищет `data-theme` и `Midnight` по всему файлу — в комментариях таблицы стилей их быть не должно.
