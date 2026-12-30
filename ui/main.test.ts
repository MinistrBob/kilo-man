import { expect, it } from 'vitest'

// Встроенный документ (cmd/kilo-man/internal/web/static/index.html) держит в корневом элементе
// текст «Загрузка панели…» и адреса моделей — их видит владелец, если бандл не загрузился (запись
// 008, «Ошибки и граничные случаи»). Приложение заменяет их при старте: mount не очищает target,
// поэтому вход делает это сам.
it('вход заменяет текст загрузки в корневом элементе при старте', async () => {
	document.body.innerHTML = '<div id="app"><p>Загрузка панели…</p><p>/tasks/state.json</p></div>'
	// main.js — файл JavaScript вне tsconfig (include — *.ts и *.svelte): объявления модуля нет.
	// @ts-expect-error TS7016 — импорт без объявления.
	await import('./main.js')
	const root = document.getElementById('app')
	expect(root?.textContent).not.toContain('Загрузка панели…')
	expect(root?.textContent).not.toContain('/tasks/state.json')
	expect(root?.querySelector('h1')?.textContent).toBe('kilo-man')
})
