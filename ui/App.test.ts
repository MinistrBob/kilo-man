import { fireEvent, render, screen, waitFor } from '@testing-library/svelte'
import { afterEach, expect, it, vi } from 'vitest'
import App from './App.svelte'
import * as models from './fixtures'

// Каркас (запись 008, разделы 3 и 5; задача M2-53) и страницы (задача M2-54): <header> первым элементом тела,
// дерево по tree.json, <main> с крошками первой строкой; History API — путь и параметры читаются при старте
// и при переходе, адрес меняется без перезагрузки, а параметры списка (milestone, stage, sort) уходят в адрес
// модели state.json — как их читает filterOf сервиса; модель с ошибкой — текст причины состоянием страницы,
// макет на месте; каждая кнопка с type, каждый значок aria-hidden="true", каждое поле с label (полей пока
// нет — проверка на будущее). Страницы задач, карточки и заглушек — компоненты по моделям state.json;
// модель открытой страницы перечитывается не реже раза в 20 секунд, пока вкладка видима, и сразу при
// возврате (visibilitychange), заменяя узлы на месте; /tasks/15#ci открывается у раздела и не смещается.
// Модели — фикстуры через подмену fetch; часы — поддельные (только интервалы, чтобы waitFor работал).

type Route = { status?: number; body: string }

const json = (model: unknown): Route => ({ body: JSON.stringify(model) })

/** filtered — модель обзора, какую отвечает сервис по параметрам адреса модели (filterOf в server.go, matches
 * в reader.go): Filter — как в запросе, список — строки фикстуры выбранной вехи и стадии (queue — задачи без
 * попытки, Stage пуст); порядок фикстуры — по номеру. */
function filtered(milestone: string, stage: string): Route {
	return json({ ...models.overview, Filter: { Milestone: milestone, Stage: stage, Sort: 'number' },
		Tasks: models.overview.Tasks.filter((task) => (milestone === '' || task.Milestone === milestone) &&
			(stage === '' || (stage === 'queue' ? '' : stage) === task.Stage)) })
}

/** serving подменяет fetch, как отвечал бы сервис web (api.test.ts); возвращает подмену — адреса и число
 * чтений. Ответ по адресу может зависеть от номера чтения — так тесты меняют модель между перечитываниями. */
function serving(routes: Record<string, Route | ((call: number) => Route)>) {
	const calls: Record<string, number> = {}
	const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
		const address = String(input)
		const call = calls[address] = (calls[address] ?? 0) + 1
		const route = routes[address]
		const answered = typeof route === 'function' ? route(call) : route ?? { status: 404, body: 'Задача отсутствует\n' }
		const ok = (answered.status ?? 200) === 200
		return new Response(answered.body, { status: answered.status ?? 200,
			headers: { 'Content-Type': ok ? 'application/json; charset=utf-8' : 'text/plain; charset=utf-8' } })
	})
	vi.stubGlobal('fetch', fetchMock)
	return Object.assign(fetchMock, { reads: (address: string) => calls[address] ?? 0 })
}

const tree = json(models.tree)
const card = json(models.card)
const tpState = '/projects/example/tp/state.json'
const tpPage = '/projects/example/tp/settings'

/** at — страница открыта по этому адресу (старт или переход). */
function at(path: string) {
	window.history.replaceState({}, '', path)
}

const where = () => window.location.pathname + window.location.search
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''
const marked = (container: HTMLElement) => [...container.querySelectorAll('[aria-current="page"]')].map((e) => e.getAttribute('href'))
/** taskRows — строки таблицы задач: последняя таблица страницы (первая — «Текущие запуски»). */
const taskRows = (container: HTMLElement) => [...container.querySelectorAll('main table')].at(-1)?.querySelectorAll('tbody tr').length ?? 0
/** taskLinks — адреса задач из первых ячеек строк таблицы задач (последняя таблица страницы). */
const taskLinks = (container: HTMLElement) => [...[...container.querySelectorAll('main table')].at(-1)?.querySelectorAll('tbody tr td:first-child a') ?? []].map((a) => a.getAttribute('href'))
/** activeTab — текст активной вкладки ряда (aria-current="true"). */
const activeTab = (container: HTMLElement, label: string) => text(container.querySelector(`[aria-label="${label}"] [aria-current="true"]`))

/** onlyIntervals — поддельные часы для перечитывания: интервалы идут вперёд, таймауты waitFor — настоящие. */
function onlyIntervals() {
	vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
}

/** scrollIntoView в jsdom нет: тесты ставят подмену, afterEach возвращает как было. */
const scrollIntoViewOf = Element.prototype.scrollIntoView

afterEach(() => {
	vi.useRealTimers()
	vi.restoreAllMocks()
	vi.unstubAllGlobals()
	Element.prototype.scrollIntoView = scrollIntoViewOf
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
	// Карточка задачи example/tp — открыты «Задачи» её проекта; карточка нарисована по модели.
	expect(marked(container)).toEqual(['/projects/example/tp/tasks'])
	expect(main.querySelector('h1')?.textContent).toBe('Задача #15: ' + models.card.Title)
	expect(main.querySelector('#history .timeline li')).toBeTruthy()
})

it('закладка после 308 открывает задачи первого проекта с параметрами: модель прочитана с ними, крошек нет, открыты «Задачи» проекта, список по модели', async () => {
	at('/projects/MinistrBob/kilo-man/tasks?milestone=M1&stage=queue&sort=number')
	const kmState = '/projects/MinistrBob/kilo-man/state.json'
	const fetchMock = serving({ '/api/tree.json': tree, [kmState]: json(models.overview),
		[kmState + '?milestone=M1&stage=queue&sort=number']: filtered('M1', 'queue') })
	const { container } = render(App)
	await waitFor(() => expect(marked(container)).toEqual(['/projects/MinistrBob/kilo-man/tasks']))
	// Модель — по адресу с параметрами адреса страницы, как её читает filterOf сервиса; без параметров её не спрашивают.
	expect(fetchMock.mock.calls.map(([input]) => String(input))).toEqual(['/api/tree.json', kmState + '?milestone=M1&stage=queue&sort=number'])
	expect(container.querySelector('main nav')).toBeNull()
	// Заголовок — по имени проекта из базы (имя в адресе могло быть в другом регистре).
	expect(container.querySelector('main h1')?.textContent).toBe('Задачи — MinistrBob/kilo-man')
	// Фильтры — как в модели: активны «M1», «Очередь» и «По номеру»; по фильтру задач нет — пустое состояние.
	for (const [label, active] of [['Веха', 'M1'], ['Стадия', 'Очередь'], ['Порядок', 'По номеру']] as const) {
		expect(activeTab(container, label), label).toBe(active)
	}
	expect(text(container.querySelector('main .empty'))).toBe('По фильтру задач нет.')
})

it('клик по вкладке вехи и стадии применяет фильтр: адрес получает параметр, модель читается с ним, в списке — задачи выбора, вкладка подсвечена', async () => {
	at('/projects/example/tp/tasks')
	const tpTasks = '/projects/example/tp/tasks'
	const fetchMock = serving({ '/api/tree.json': tree, [tpState]: json(models.overview),
		[tpState + '?milestone=M1&sort=number']: filtered('M1', ''),
		[tpState + '?milestone=M1&stage=target-ci&sort=number']: filtered('M1', 'target-ci'),
		[tpState + '?stage=target-ci&sort=number']: filtered('', 'target-ci') })
	const { container } = render(App)
	await waitFor(() => expect(taskRows(container)).toBe(5))
	expect(activeTab(container, 'Веха')).toBe('Все вехи')
	expect(activeTab(container, 'Стадия')).toBe('Все стадии')
	// Вкладка «M1» — ссылка на ту же страницу с параметром вехи: адрес изменился, модель прочитана с параметром.
	await fireEvent.click(container.querySelector(`[aria-label="Веха"] a[href="${tpTasks}?milestone=M1&sort=number"]`) as HTMLElement)
	expect(where()).toBe(tpTasks + '?milestone=M1&sort=number')
	await waitFor(() => expect(activeTab(container, 'Веха')).toBe('M1'))
	expect(fetchMock.reads(tpState + '?milestone=M1&sort=number')).toBe(1)
	expect(taskLinks(container)).toEqual(['/tasks/1', '/tasks/2'])
	// Вкладка стадии при выбранной вехе: параметр стадии добавляется, веха сохраняется.
	await fireEvent.click(container.querySelector(`[aria-label="Стадия"] a[href="${tpTasks}?milestone=M1&stage=target-ci&sort=number"]`) as HTMLElement)
	expect(where()).toBe(tpTasks + '?milestone=M1&stage=target-ci&sort=number')
	await waitFor(() => expect(activeTab(container, 'Стадия')).toBe('Ожидание CI в целевой ветке'))
	expect(activeTab(container, 'Веха')).toBe('M1')
	expect(fetchMock.reads(tpState + '?milestone=M1&stage=target-ci&sort=number')).toBe(1)
	expect(taskLinks(container)).toEqual(['/tasks/2'])
	// «Все вехи» снимает веху, стадию сохраняет.
	await fireEvent.click(container.querySelector(`[aria-label="Веха"] a[href="${tpTasks}?stage=target-ci&sort=number"]`) as HTMLElement)
	expect(where()).toBe(tpTasks + '?stage=target-ci&sort=number')
	await waitFor(() => expect(activeTab(container, 'Веха')).toBe('Все вехи'))
	expect(activeTab(container, 'Стадия')).toBe('Ожидание CI в целевой ветке')
	expect(fetchMock.reads(tpState + '?stage=target-ci&sort=number')).toBe(1)
	expect(taskLinks(container)).toEqual(['/tasks/2'])
	// Модель без параметров прочитана один раз — при старте.
	expect(fetchMock.reads(tpState)).toBe(1)
})

it('задачи без проекта: /tasks читает /tasks/state.json, заголовок «Задачи без проекта», открыт пункт «Без проекта»', async () => {
	at('/tasks')
	const fetchMock = serving({ '/api/tree.json': tree, '/tasks/state.json': json(models.looseOverview) })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Задачи без проекта'))
	expect(fetchMock.reads('/tasks/state.json')).toBe(1)
	expect(marked(container)).toEqual(['/tasks'])
	const rows = [...container.querySelectorAll('main table tbody tr')]
	expect(rows.map((row) => text(row.querySelector('td')))).toEqual(['#7 Задача 7 без проекта'])
	expect(text(container.querySelector('main .empty'))).toBe('Роли не запущены.')
})

it('корень с параметрами открывается на задачах первого проекта с теми же параметрами — как 308 сервера', async () => {
	at('/?milestone=M1&stage=queue&sort=number')
	const replaceState = vi.spyOn(window.history, 'replaceState')
	const kmState = '/projects/MinistrBob/kilo-man/state.json'
	const fetchMock = serving({ '/api/tree.json': tree, [kmState]: json(models.overview),
		[kmState + '?milestone=M1&stage=queue&sort=number']: filtered('M1', 'queue') })
	const { container } = render(App)
	await waitFor(() => expect(where()).toBe('/projects/MinistrBob/kilo-man/tasks?milestone=M1&stage=queue&sort=number'))
	expect(replaceState).toHaveBeenCalledWith({}, '', '/projects/MinistrBob/kilo-man/tasks?milestone=M1&stage=queue&sort=number')
	expect(container.querySelector('main nav')).toBeNull()
	// Модель — с теми же параметрами, как 308 сервера для /state.json; без параметров её не спрашивают.
	await waitFor(() => expect(activeTab(container, 'Веха')).toBe('M1'))
	expect(fetchMock.reads(kmState + '?milestone=M1&stage=queue&sort=number')).toBe(1)
	expect(fetchMock.reads(kmState)).toBe(0)
})

it('корень без проектов и задач остаётся корнем: страница «Проекты не зарегистрированы» по tree.json, открытого пункта нет', async () => {
	at('/')
	const fetchMock = serving({ '/api/tree.json': json(models.emptyTree) })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Проекты не зарегистрированы'))
	expect(where()).toBe('/')
	expect(marked(container)).toEqual([])
	expect(container.querySelector('main nav')).toBeNull()
	// Модели страницы у корня без набора нет — приложение её не спрашивает.
	expect(fetchMock.mock.calls.map(([input]) => String(input))).toEqual(['/api/tree.json'])
	expect(text(container.querySelector('main .notice'))).toContain('kilo-man connect --db … --policy …')
	expect(container.querySelector('main a[href="/projects/new"]')?.textContent).toBe('Добавить новый проект')
})

it('/projects/new — заглушка приложения: тексты M2-39, в дереве отмеченного пункта нет', async () => {
	at('/projects/new')
	const fetchMock = serving({ '/api/tree.json': tree })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Добавление проекта'))
	expect(marked(container)).toEqual([])
	expect(container.querySelector('main nav')).toBeNull()
	expect(text(container.querySelector('main'))).toContain('kilo-man connect --db … --policy …')
	expect(text(container.querySelector('main'))).toContain('Создание проекта в панели — задача M4-08.')
	expect(fetchMock.mock.calls.map(([input]) => String(input))).toEqual(['/api/tree.json'])
})

it('переход по ссылке — History API: адрес меняется без перезагрузки, дерево перечитывается, пункт отмечается', async () => {
	at('/projects/example/tp/tasks')
	const fetchMock = serving({ '/api/tree.json': tree, [tpState]: json(models.overview), '/tasks/state.json': json(models.looseOverview) })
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
	serving({ '/api/tree.json': tree, [tpState]: json(models.overview), [tpState + '?milestone=M1&sort=number']: filtered('M1', ''),
		'/projects/MinistrBob/kilo-man/state.json': json(models.overview), '/projects/MinistrBob/kilo-man/state.json?milestone=M1': filtered('M1', '') })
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
	serving({ '/api/tree.json': tree, '/tasks/1/state.json': card, '/projects/MinistrBob/kilo-man/state.json': json(models.overview) })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('navigation', { name: 'Хлебные крошки' })).toBeTruthy())
	await fireEvent.click(container.querySelector('a.brand') as HTMLElement)
	await waitFor(() => expect(where()).toBe('/projects/MinistrBob/kilo-man/tasks'))
	await waitFor(() => expect(container.querySelector('main nav')).toBeNull())
	// Карточка ушла со страницей, список нарисован.
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Задачи — MinistrBob/kilo-man'))
})

it('переход список → карточка → список: модель каждой страницы читается при переходе, прежняя страница уходит', async () => {
	at('/projects/example/tp/tasks')
	const fetchMock = serving({ '/api/tree.json': tree, [tpState]: json(models.overview), '/tasks/1/state.json': card })
	const { container } = render(App)
	await waitFor(() => expect(taskRows(container)).toBe(5))
	// Клик по задаче в таблице — карточка без перезагрузки.
	await fireEvent.click(container.querySelector('main table a[href="/tasks/1"]') as HTMLElement)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Задача #15: ' + models.card.Title))
	expect(where()).toBe('/tasks/1')
	expect(container.querySelector('main table a[href="/tasks/1"]')).toBeNull()
	expect(container.querySelector('main .timeline')).toBeTruthy()
	// Крошка «Задачи» — назад к списку проекта; модель списка прочитана заново.
	await fireEvent.click(container.querySelector('nav[aria-label="Хлебные крошки"] a') as HTMLElement)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Задачи — example/tp'))
	expect(fetchMock.reads(tpState)).toBe(2)
	expect(fetchMock.reads('/tasks/1/state.json')).toBe(1)
	expect(marked(container)).toEqual(['/projects/example/tp/tasks'])
})

it('перечитывание: модель списка читается каждые 20 секунд и заменяет узлы на месте — заголовок, таблица, раскрытое подменю сохраняются', async () => {
	at('/projects/example/tp/tasks')
	onlyIntervals()
	const changed = { ...models.overview, Tasks: models.overview.Tasks.map((task, index) => index === 0 ? { ...task, Title: 'Задача 7 ТП (переименована)' } : task) }
	const fetchMock = serving({ '/api/tree.json': tree, [tpState]: (call) => json(call === 1 ? models.overview : changed) })
	const { container } = render(App)
	await waitFor(() => expect(taskRows(container)).toBe(5))
	// Подменю «Проекты» раскрыто до перечитывания.
	await fireEvent.click(screen.getByRole('button', { name: 'Проекты' }))
	expect(screen.getByRole('button', { name: 'Проекты' }).getAttribute('aria-expanded')).toBe('true')
	const h1 = container.querySelector('main h1') as HTMLElement
	const table = container.querySelectorAll('main table')[1] as HTMLElement
	const firstRow = table.querySelector('tbody tr') as HTMLElement
	const menuLink = screen.getByRole('link', { name: 'Добавить новый проект' })
	// Через 10 секунд чтения нет; через 20 — модель прочитана тем же адресом, дерево — нет.
	await vi.advanceTimersByTimeAsync(10_000)
	expect(fetchMock.reads(tpState)).toBe(1)
	await vi.advanceTimersByTimeAsync(10_000)
	await waitFor(() => expect(text([...container.querySelectorAll('main table')].at(-1)?.querySelector('tbody tr td'))).toBe('#7 Задача 7 ТП (переименована)'))
	expect(fetchMock.reads(tpState)).toBe(2)
	expect(fetchMock.reads('/api/tree.json')).toBe(1)
	// Узлы заменены на месте: те же элементы заголовка, таблицы и строки; подменю осталось раскрытым.
	expect(container.querySelector('main h1')).toBe(h1)
	expect(container.querySelectorAll('main table')[1]).toBe(table)
	expect(table.querySelector('tbody tr')).toBe(firstRow)
	expect(screen.getByRole('button', { name: 'Проекты' }).getAttribute('aria-expanded')).toBe('true')
	expect(screen.getByRole('link', { name: 'Добавить новый проект' })).toBe(menuLink)
	// Ещё 20 секунд — ещё одно чтение.
	await vi.advanceTimersByTimeAsync(20_000)
	await waitFor(() => expect(fetchMock.reads(tpState)).toBe(3))
})

it('перечитывание карточки: каждые 20 секунд; скрытая вкладка не опрашивается, при возврате чтение сразу', async () => {
	at('/tasks/1')
	onlyIntervals()
	const fetchMock = serving({ '/api/tree.json': tree, '/tasks/1/state.json': card })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Задача #15: ' + models.card.Title))
	const h1 = container.querySelector('main h1') as HTMLElement
	const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
	await vi.advanceTimersByTimeAsync(20_000)
	await waitFor(() => expect(fetchMock.reads('/tasks/1/state.json')).toBe(2))
	// Вкладка скрыта — чтений нет.
	visibility.mockReturnValue('hidden')
	document.dispatchEvent(new Event('visibilitychange'))
	await vi.advanceTimersByTimeAsync(60_000)
	expect(fetchMock.reads('/tasks/1/state.json')).toBe(2)
	// Возврат — чтение сразу, узлы на месте.
	visibility.mockReturnValue('visible')
	document.dispatchEvent(new Event('visibilitychange'))
	await waitFor(() => expect(fetchMock.reads('/tasks/1/state.json')).toBe(3))
	expect(container.querySelector('main h1')).toBe(h1)
	await vi.advanceTimersByTimeAsync(20_000)
	await waitFor(() => expect(fetchMock.reads('/tasks/1/state.json')).toBe(4))
})

it('перечитывание останавливается при уходе со страницы: адрес прежней модели больше не читается', async () => {
	at('/tasks/1')
	onlyIntervals()
	const fetchMock = serving({ '/api/tree.json': tree, '/tasks/1/state.json': card, '/tasks/state.json': json(models.looseOverview) })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Задача #15: ' + models.card.Title))
	// Ссылка «Без проекта» в дереве — на /tasks; карточка больше не перечитывается.
	await fireEvent.click(container.querySelector('nav[aria-label="Навигация"] a[href="/tasks"]') as HTMLElement)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Задачи без проекта'))
	await vi.advanceTimersByTimeAsync(60_000)
	expect(fetchMock.reads('/tasks/1/state.json')).toBe(1)
	expect(fetchMock.reads('/tasks/state.json')).toBe(4)
})

it('/tasks/1#ci открывается у раздела CI — один раз; перечитывание не смещает', async () => {
	at('/tasks/1#ci')
	onlyIntervals()
	const scrollIntoView = vi.fn()
	Element.prototype.scrollIntoView = scrollIntoView
	const fetchMock = serving({ '/api/tree.json': tree, '/tasks/1/state.json': card })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('#ci')).toBeTruthy())
	await waitFor(() => expect(scrollIntoView).toHaveBeenCalledTimes(1))
	expect(scrollIntoView.mock.instances[0]).toBe(container.querySelector('#ci'))
	// Раздел модели прочитан ещё дважды — узлы обновлены на месте, владелец остаётся у раздела.
	await vi.advanceTimersByTimeAsync(40_000)
	await waitFor(() => expect(fetchMock.reads('/tasks/1/state.json')).toBe(3))
	expect(scrollIntoView).toHaveBeenCalledTimes(1)
	expect(container.querySelector('#ci')).toBeTruthy()
	expect(where() + window.location.hash).toBe('/tasks/1#ci')
})

it('карточка без фрагмента адреса не прокручивается; клик по оглавлению приложение не перехватывает и не прокручивает само', async () => {
	at('/tasks/1')
	onlyIntervals()
	const scrollIntoView = vi.fn()
	Element.prototype.scrollIntoView = scrollIntoView
	const pushState = vi.spyOn(window.history, 'pushState')
	const fetchMock = serving({ '/api/tree.json': tree, '/tasks/1/state.json': card })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('#ci')).toBeTruthy())
	// Клик по оглавлению — фрагмент той же страницы: браузер прокручивает сам (router.test.ts), приложение
	// адрес не меняет; и после перечитывания владелец остаётся там, куда прокрутил.
	const toc = container.querySelector('nav[aria-label="Оглавление"] a[href="#history"]') as HTMLElement
	expect(toc.getAttribute('href')).toBe('#history')
	await fireEvent.click(toc)
	await vi.advanceTimersByTimeAsync(20_000)
	await waitFor(() => expect(fetchMock.reads('/tasks/1/state.json')).toBe(2))
	expect(pushState).not.toHaveBeenCalled()
	expect(scrollIntoView).not.toHaveBeenCalled()
	expect(container.querySelector('#history')).toBeTruthy()
})

it('дерево недоступно (503): текст причины — состоянием страницы, макет на месте', async () => {
	at('/projects/example/tp/tasks')
	serving({ '/api/tree.json': { status: 503, body: 'База недоступна: unable to open database file. Панель повторит.\n' },
		[tpState]: { status: 503, body: 'База недоступна: unable to open database file. Панель повторит.\n' } })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('База недоступна'))
	expect(container.firstElementChild?.tagName).toBe('HEADER')
	expect(container.querySelector('nav[aria-label="Навигация"]')).toBeTruthy()
	expect(container.querySelector('main > [role="alert"]')?.textContent).toBe('База недоступна: unable to open database file. Панель повторит.\n')
})

it('модель страницы недоступна (503): текст причины — состоянием страницы, макет на месте, страницы нет', async () => {
	at('/projects/example/tp/tasks')
	serving({ '/api/tree.json': tree, [tpState]: { status: 503, body: 'База недоступна: unavailable.\n' } })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('alert')?.textContent).toBe('База недоступна: unavailable.\n'))
	expect(container.querySelector('main .page-header')).toBeNull()
	expect(container.querySelector('main table')).toBeNull()
	expect(container.firstElementChild?.tagName).toBe('HEADER')
	expect(marked(container)).toEqual(['/projects/example/tp/tasks'])
})

it('проект, которого нет (404): «Проект не зарегистрирован» — состоянием страницы, списка нет', async () => {
	at('/projects/example/unknown/tasks')
	serving({ '/api/tree.json': tree, '/projects/example/unknown/state.json': { status: 404, body: 'Проект не зарегистрирован\n' } })
	const { container } = render(App)
	await waitFor(() => expect(screen.getByRole('alert')?.textContent).toBe('Проект не зарегистрирован\n'))
	expect(container.querySelector('main .page-header')).toBeNull()
	expect(container.querySelector('main table')).toBeNull()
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

// Страницы настроек в каркасе (запись 008, задача 008-5): адрес страницы читает settings.json и рисует
// Settings; крошки «<owner/name> › Настройки»; перечитывание раз в 20 секунд не трогает ввод; модель 503 —
// текст причины состоянием страницы; каждое поле — с подписью.
const tpSettings = '/projects/example/tp/settings.json'

it('прямая ссылка на настройки проекта: модель прочитана, крошки первой строкой, открыты «Настройки» проекта; /settings — «Настройки программы» без крошек', async () => {
	at(tpPage)
	const fetchMock = serving({ '/api/tree.json': tree, [tpSettings]: json(models.projectSettings), '/settings.json': json(models.programSettings) })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('example/tp'))
	expect(fetchMock.mock.calls.map(([input]) => String(input))).toEqual(['/api/tree.json', tpSettings])
	const crumbs = container.querySelector('main nav[aria-label="Хлебные крошки"]') as HTMLElement
	expect(text(crumbs)).toBe('example/tp › Настройки')
	expect(crumbs.querySelector('a')?.getAttribute('href')).toBe('/projects/example/tp/tasks')
	expect(marked(container)).toEqual([tpPage])
	expect(container.querySelector('main form')?.getAttribute('action')).toBe(tpPage)
	at('/settings')
	await fireEvent(window, new PopStateEvent('popstate'))
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('Настройки программы'))
	expect(marked(container)).toEqual(['/settings'])
	expect(container.querySelector('main nav')).toBeNull()
	expect(container.querySelector('main form')?.getAttribute('action')).toBe('/settings')
})

it('перечитывание настроек: каждые 20 секунд; ввод в поле не теряется, журнал обновляется; 503 — причина состоянием страницы', async () => {
	at(tpPage)
	onlyIntervals()
	const later = { ...models.projectSettings, Changes: models.changes }
	const fetchMock = serving({ '/api/tree.json': tree, [tpSettings]: (call) => json(call === 1 ? { ...models.projectSettings, Changes: [] } : later) })
	const { container } = render(App)
	await waitFor(() => expect(container.querySelector('main h1')?.textContent).toBe('example/tp'))
	const label = container.querySelector('main [name="label"]') as HTMLInputElement
	await fireEvent.input(label, { target: { value: '"mine"' } })
	expect(container.querySelectorAll('main .timeline li').length).toBe(0)
	await vi.advanceTimersByTimeAsync(20_000)
	await waitFor(() => expect(fetchMock.reads(tpSettings)).toBe(2))
	await waitFor(() => expect(container.querySelectorAll('main .timeline li').length).toBe(3))
	expect((container.querySelector('main [name="label"]') as HTMLInputElement).value).toBe('"mine"')
	vi.useRealTimers()
	vi.stubGlobal('fetch', vi.fn(async () => new Response('База недоступна: unavailable.\n', { status: 503 })))
	at('/settings')
	await fireEvent(window, new PopStateEvent('popstate'))
	await waitFor(() => expect(screen.getByRole('alert')?.textContent).toContain('База недоступна: unavailable.'))
	expect(container.querySelector('main form')).toBeNull()
})
