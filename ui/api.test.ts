import type { Mock } from 'vitest'
import { afterEach, expect, it, vi } from 'vitest'
import { card, ModelError, overview, tree } from './api'
import * as models from './fixtures'

type Fetch = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>

// serving подменяет fetch, как отвечал бы сервис web над базой фикстур: адрес модели — JSON
// с кодом 200, адрес с кодом — текстом, иной адрес — 404 текстом. Возвращает подмену — проверить
// адреса запросов.
function serving(routes: Record<string, { status?: number; body: string }>): Mock<Fetch> {
	const fetchMock = vi.fn<Fetch>((input) => {
		const route = routes[String(input)] ?? { status: 404, body: 'Задача отсутствует\n' }
		const ok = (route.status ?? 200) === 200
		return Promise.resolve(new Response(route.body, { status: route.status ?? 200,
			headers: { 'Content-Type': ok ? 'application/json; charset=utf-8' : 'text/plain; charset=utf-8' } }))
	})
	vi.stubGlobal('fetch', fetchMock)
	return fetchMock
}

afterEach(() => {
	vi.unstubAllGlobals()
})

it('tree читает /api/tree.json и возвращает дерево проектов с задачами без проекта', async () => {
	const fetchMock = serving({ '/api/tree.json': { body: JSON.stringify(models.tree) } })
	await expect(tree()).resolves.toEqual(models.tree)
	expect(fetchMock).toHaveBeenCalledExactlyOnceWith('/api/tree.json')
})

it('overview читает модель обзора по адресу списка — с параметрами фильтра и порядка как есть', async () => {
	const address = '/projects/example/tp/state.json?milestone=M1&sort=number'
	const fetchMock = serving({ [address]: { body: JSON.stringify(models.overview) } })
	await expect(overview(address)).resolves.toEqual(models.overview)
	expect(fetchMock).toHaveBeenCalledExactlyOnceWith(address)
})

it('card читает модель карточки по /tasks/<id>/state.json', async () => {
	const fetchMock = serving({ '/tasks/1/state.json': { body: JSON.stringify(models.card) } })
	await expect(card(1)).resolves.toEqual(models.card)
	expect(fetchMock).toHaveBeenCalledExactlyOnceWith('/tasks/1/state.json')
})

// Не 200 — отказ с кодом и текстом ответа: страница покажет текст причины состоянием
// (запись 008, раздел 4, пункт 4): 404 «Задача отсутствует», 503 — причина базы и следующий шаг.
it('модель с ошибкой — отказ ModelError с кодом и текстом причины, как ответил сервис', async () => {
	serving({
		'/tasks/999/state.json': { status: 404, body: 'Задача отсутствует\n' },
		'/api/tree.json': { status: 503, body: 'База недоступна: unable to open database file. ' +
			'Панель повторит открытие при следующем запросе; если координатор остановлен, запустите его.\n' },
	})
	const missing = await card(999).catch((error: unknown) => error)
	expect(missing).toBeInstanceOf(ModelError)
	expect(missing).toMatchObject({ address: '/tasks/999/state.json', status: 404, text: 'Задача отсутствует\n' })
	const unavailable = await tree().catch((error: unknown) => error)
	expect(unavailable).toBeInstanceOf(ModelError)
	expect(unavailable).toMatchObject({ address: '/api/tree.json', status: 503 })
	expect((unavailable as ModelError).text).toContain('запустите его')
})
