import { waitFor } from '@testing-library/svelte'
import { expect, it, vi } from 'vitest'

// Встроенный документ (cmd/kilo-man/internal/web/static/index.html) держит в корневом элементе
// текст «Загрузка панели…» и адреса моделей — их видит владелец, если бандл не загрузился (запись
// 008, «Ошибки и граничные случаи»). Приложение заменяет их при старте: mount не очищает target,
// поэтому вход делает это сам. Модели — подмена: дерево отвечает 503, чтобы вход не ходил в сеть.
it('вход заменяет текст загрузки в корневом элементе при старте', async () => {
	document.body.innerHTML = '<div id="app"><p>Загрузка панели…</p><p>/tasks/state.json</p></div>'
	vi.stubGlobal('fetch', vi.fn(async () => new Response('База недоступна\n', { status: 503,
		headers: { 'Content-Type': 'text/plain; charset=utf-8' } })))
	try {
		// main.js — файл JavaScript вне tsconfig (include — *.ts и *.svelte): объявления модуля нет.
		// @ts-expect-error TS7016 — импорт без объявления.
		await import('./main.js')
		const root = document.getElementById('app') as HTMLElement
		// Каркас: <header> с названием программы и дерево навигации; текст причины — состоянием страницы.
		await waitFor(() => expect(root.querySelector('main > [role="alert"]')?.textContent).toBe('База недоступна\n'))
		expect(root.textContent).not.toContain('Загрузка панели…')
		expect(root.textContent).not.toContain('/tasks/state.json')
		expect(root.firstElementChild?.tagName).toBe('HEADER')
		expect(root.querySelector('header a[href="/"]')?.textContent?.trim()).toBe('kilo-man')
		expect(root.querySelector('nav[aria-label="Навигация"]')).toBeTruthy()
	} finally {
		vi.unstubAllGlobals()
	}
})
