import { fireEvent, render, screen, waitFor } from '@testing-library/svelte'
import { afterEach, expect, it, vi } from 'vitest'
import App from './App.svelte'
import * as models from './fixtures'

// Каркас (запись 008, разделы 3 и 5; задача M2-53): <header> первым элементом тела, дерево по tree.json,
// <main> с крошками первой строкой; History API — путь и параметры читаются при старте и при переходе,
// адрес меняется без перезагрузки; модель с ошибкой — текст причины состоянием страницы, макет на
// месте; каждая кнопка с type, каждый значок aria-hidden="true", каждое поле с label (полей в каркасе
// нет — проверка на будущее). Модели — фикстуры через подмену fetch.

type Route = { status?: number; body: string }

const json = (model: unknown): Route => ({ body: JSON.stringify(model) })

/** serving подменяет fetch, как отвечал бы сервис web (api.test.ts); возвращает подмену — адреса. */
function serving(routes: Record<string, Route>) {
	const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
		const route = routes[String(input)] ?? { status: 404, body: 'Задача отсутствует\n' }
		const ok = (route.status ?? 200) === 200
		return new Response(route.body, { status: route.status ?? 200,
			headers: { 'Content-Type': ok ? 'application/json; charset=utf-8' : 'text/plain; charset=utf-8' } })
	})
	vi.stubGlobal('fetch', fetchMock)
	return fetchMock
}

const tree = json(models.tree)
const card = json(models.card)

/** at — страница открыта по этому адресу (старт или переход). */
function at(path: string) {
	window.history.replaceState({}, '', path)
}

const where = () => window.location.pathname + window.location.search
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''
const marked = (container: HTMLElement) => [...container.querySelectorAll('[aria-current]')].map((e) => e.getAttribute('href'))

afterEach(() => {
	vi.restoreAllMocks()
	vi.unstubAllGlobals()
})

it('<header> — первый элемент, дальше дерево и <main>; ровно один <main> и одна навигация', async () => {
	at('/projects/example/tp/tasks')
	serving({ '/api/tree.json': tree })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('nav[aria-label="Навигация"] .nav-caption')).toBeTruthy())
	expect(container.firstElementChild?.tagName).toBe('HEADER')
	const order = [...container.children].map((child) => child.tagName + (child.getAttribute('aria-label') ?? ''))
	expect(order).toEqual(['HEADER', 'DIV'])
	const layout = [...container.querySelector('.layout')?.children ?? []].map((child) => child.tagName + (child.getAttribute('aria-label') ?? ''))
	expect(layout).toEqual(['NAVНавигация', 'MAIN'])
	expect(container.querySelectorAll('main')).toHaveLength(1)
	expect(container.querySelectorAll('nav[aria-label="Навигация"]')).toHaveLength(1)
	expect(container.querySelector('header')?.textContent).toContain('kilo-man')
})

it('прямая ссылка на карточку: адрес читается при старте, модель читана, крошки — первой строкой <main>', async () => {
	at('/tasks/1')
	const fetchMock = serving({ '/api/tree.json': tree, '/tasks/1/state.json': card })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('navigation', { name: 'Хлебные крошки' })).toBeTruthy())
	expect(fetchMock.mock.calls.map(([input]) => String(input))).toEqual(['/api/tree.json', '/tasks/1/state.json'])
	const main = container.querySelector('main') as HTMLElement
	const crumbs = main.firstElementChild as HTMLElement
	expect(crumbs.tagName).toBe('NAV')
	expect(crumbs.getAttribute('aria-label')).toBe('Хлебные крошки')
	expect(text(crumbs)).toBe('Задачи › #15 ' + models.card.Title)
	expect(crumbs.querySelector('a')?.getAttribute('href')).toBe('/projects/example/tp/tasks')
	// Карточка задачи example/tp — открыты «Задачи» её проекта.
	expect(marked(container)).toEqual(['/projects/example/tp/tasks'])
})

it('закладка после 308 открывает задачи первого проекта с параметрами: крошек нет, открыты «Задачи» проекта', async () => {
	at('/projects/MinistrBob/kilo-man/tasks?milestone=M1&stage=queue&sort=number')
	serving({ '/api/tree.json': tree })
	const { container } = render(App)
	await waitFor(() => expect(marked(container)).toEqual(['/projects/MinistrBob/kilo-man/tasks']))
	expect(container.querySelector('main nav')).toBeNull()
	expect(container.querySelector('main')?.children).toHaveLength(0)
})

it('корень с параметрами открывается на задачах первого проекта с теми же параметрами — как 308 сервера', async () => {
	at('/?milestone=M1&stage=queue&sort=number')
	const replaceState = vi.spyOn(window.history, 'replaceState')
	serving({ '/api/tree.json': tree })
	const { container } = render(App)
	await waitFor(() => expect(where()).toBe('/projects/MinistrBob/kilo-man/tasks?milestone=M1&stage=queue&sort=number'))
	expect(replaceState).toHaveBeenCalledWith({}, '', '/projects/MinistrBob/kilo-man/tasks?milestone=M1&stage=queue&sort=number')
	expect(container.querySelector('main nav')).toBeNull()
})

it('корень без проектов и задач остаётся корнем: открытого пункта нет, крошек нет', async () => {
	at('/')
	serving({ '/api/tree.json': json(models.emptyTree) })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('nav[aria-label="Навигация"] a[href="/settings"]')).toBeTruthy())
	expect(where()).toBe('/')
	expect(marked(container)).toEqual([])
	expect(container.querySelector('main nav')).toBeNull()
})

it('переход по ссылке — History API: адрес меняется без перезагрузки, дерево перечитывается, пункт отмечается', async () => {
	at('/projects/example/tp/tasks')
	const fetchMock = serving({ '/api/tree.json': tree })
	const pushState = vi.spyOn(window.history, 'pushState')
	const { container } = render(App)
	await waitFor(() => expect(marked(container)).toEqual(['/projects/example/tp/tasks']))
	const settings = container.querySelector('nav[aria-label="Навигация"] a[href="/projects/example/tp/settings"]') as HTMLElement
	await fireEvent.click(settings)
	expect(pushState).toHaveBeenCalledWith({}, '', '/projects/example/tp/settings')
	expect(where()).toBe('/projects/example/tp/settings')
	expect(pushState.mock.calls.length).toBe(1)
	// Дерево перечитывается при переходе; открытый пункт — «Настройки» проекта.
	await waitFor(() => expect(marked(container)).toEqual(['/projects/example/tp/settings']))
	expect(fetchMock.mock.calls.filter(([input]) => String(input) === '/api/tree.json')).toHaveLength(2)
	// Клик по значку внутри ссылки — тот же переход. Модификаторы, новая вкладка и чужой origin —
	// браузер открывает сам (router.test.ts).
	await fireEvent.click(container.querySelector('nav[aria-label="Навигация"] a[href="/tasks"] svg') as HTMLElement)
	expect(where()).toBe('/tasks')
	expect(pushState.mock.calls.length).toBe(2)
})

it('возврат по истории: popstate перечитывает адрес и параметры', async () => {
	at('/projects/example/tp/settings?milestone=M1')
	serving({ '/api/tree.json': tree })
	const { container } = render(App)
	await waitFor(() => expect(marked(container)).toEqual(['/projects/example/tp/settings']))
	at('/projects/example/tp/tasks?milestone=M1&sort=number')
	await fireEvent(window, new PopStateEvent('popstate'))
	expect(marked(container)).toEqual(['/projects/example/tp/tasks'])
	// Корень, открытый по истории с параметрами, — на первый проект с теми же параметрами.
	at('/?milestone=M1')
	await fireEvent(window, new PopStateEvent('popstate'))
	await waitFor(() => expect(where()).toBe('/projects/MinistrBob/kilo-man/tasks?milestone=M1'))
	// Ссылка «kilo-man» — на корень без параметров: как 308 сервера для GET / без параметров.
	at('/projects/example/tp/tasks?milestone=M1&sort=number')
	await fireEvent(window, new PopStateEvent('popstate'))
	await waitFor(() => expect(marked(container)).toEqual(['/projects/example/tp/tasks']))
	await fireEvent.click(container.querySelector('a.brand') as HTMLElement)
	await waitFor(() => expect(where()).toBe('/projects/MinistrBob/kilo-man/tasks'))
})

it('ссылка «kilo-man» с карточки ведёт на корень — и на задачи первого проекта', async () => {
	at('/tasks/1')
	serving({ '/api/tree.json': tree, '/tasks/1/state.json': card })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('navigation', { name: 'Хлебные крошки' })).toBeTruthy())
	await fireEvent.click(container.querySelector('a.brand') as HTMLElement)
	await waitFor(() => expect(where()).toBe('/projects/MinistrBob/kilo-man/tasks'))
	await waitFor(() => expect(container.querySelector('main nav')).toBeNull())
})

it('дерево недоступно (503): текст причины — состоянием страницы, макет на месте', async () => {
	at('/projects/example/tp/tasks')
	serving({ '/api/tree.json': { status: 503, body: 'База недоступна: unable to open database file. Панель повторит.\n' } })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('База недоступна'))
	expect(container.firstElementChild?.tagName).toBe('HEADER')
	expect(container.querySelector('nav[aria-label="Навигация"]')).toBeTruthy()
	expect(container.querySelector('main > [role="alert"]')?.textContent).toBe('База недоступна: unable to open database file. Панель повторит.\n')
})

it('карточка, которой нет (404): «Задача отсутствует» — состоянием страницы, открытого пункта нет', async () => {
	at('/tasks/999')
	serving({ '/api/tree.json': tree })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('alert')?.textContent).toBe('Задача отсутствует\n'))
	expect(container.querySelector('main nav')).toBeNull()
	expect(marked(container)).toEqual([])
})

it('каждый значок — aria-hidden="true" без доступного имени; каждая кнопка — с type; каждая «пилюля» — с текстом', async () => {
	at('/tasks/1')
	serving({ '/api/tree.json': tree, '/tasks/1/state.json': card })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('navigation', { name: 'Хлебные крошки' })).toBeTruthy())
	const icons = [...container.querySelectorAll('svg')]
	expect(icons.length).toBeGreaterThan(5)
	for (const icon of icons) {
		expect(icon.getAttribute('aria-hidden'), icon.outerHTML).toBe('true')
		expect(icon.getAttribute('aria-label')).toBeNull()
		expect(icon.getAttribute('aria-labelledby')).toBeNull()
		expect(icon.getAttribute('role')).toBeNull()
		expect(icon.querySelector('title')).toBeNull()
	}
	for (const button of container.querySelectorAll('button')) {
		expect(button.getAttribute('type'), button.outerHTML).toBe('button')
	}
	for (const field of container.querySelectorAll('input, select, textarea')) {
		expect(document.querySelector(`label[for="${field.id}"]`), field.outerHTML).toBeTruthy()
	}
	for (const pill of container.querySelectorAll('.pill')) {
		expect(text(pill)).not.toBe('')
	}
	expect(screen.queryByRole('img')).toBeNull()
})
