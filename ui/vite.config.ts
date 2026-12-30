import { svelte } from '@sveltejs/vite-plugin-svelte'
import { svelteTesting } from '@testing-library/svelte/vite'
import { defineConfig } from 'vitest/config'

// Панель собирается одним модулем main.js и одной таблицей стилей main.css — прямо в дерево
// embed сервиса web (docs/changes/008-panel-svelte.md, раздел 2). base — адрес, по которому web
// отдаёт файлы: /assets/{file}. Каталог не очищается: в нём лежат и другие файлы embed.
// svelteTesting действует только под Vitest (условие резолва browser, авто-очистка DOM) — на
// сборку не влияет; без него в jsdom модуль svelte резолвится в серверную сборку.
export default defineConfig({
	plugins: [svelte(), svelteTesting()],
	base: '/assets/',
	build: {
		modulePreload: false,
		outDir: '../cmd/kilo-man/internal/web/static',
		emptyOutDir: false,
		rolldownOptions: {
			input: 'main.js',
			output: { entryFileNames: 'main.js', assetFileNames: '[name][extname]' },
		},
	},
	test: {
		environment: 'jsdom',
		include: ['*.test.ts'],
	},
})
