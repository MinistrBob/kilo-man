import { afterEach, expect, it, vi } from 'vitest'
import { addressOf, followLink, navigate } from './router'

// Переходы по History API (запись 008, раздел 3, пункт 7): клик по ссылке того же origin меняет адрес
// без перезагрузки; ссылки наружу, в новую вкладку, с клавишами-модификаторами, скачивания и к
// фрагменту той же страницы браузер открывает сам.

const page = '/projects/example/tp/tasks?milestone=M1'

/** click — событие клика по ссылке (или по значку внутри неё), как его получит документ. */
function click(href: string, init: { modifiers?: MouseEventInit; target?: string; download?: boolean; onIcon?: boolean } = {}) {
	window.history.replaceState({}, '', page)
	const link = document.createElement('a')
	link.setAttribute('href', href)
	if (init.target) {
		link.setAttribute('target', init.target)
	}
	if (init.download) {
		link.setAttribute('download', '')
	}
	link.innerHTML = '<svg aria-hidden="true"></svg>Задачи'
	document.body.replaceChildren(link)
	const event = new MouseEvent('click', { cancelable: true, bubbles: true, button: 0, ...init.modifiers })
	Object.defineProperty(event, 'target', { value: init.onIcon ? link.firstElementChild : link })
	return event
}

afterEach(() => {
	vi.restoreAllMocks()
	document.body.replaceChildren()
})

it('клик по ссылке того же origin меняет адрес через pushState без перезагрузки', () => {
	const pushState = vi.spyOn(window.history, 'pushState')
	const event = click('/tasks/15')
	expect(followLink(event)).toBe('/tasks/15')
	expect(pushState).toHaveBeenCalledWith({}, '', '/tasks/15')
	expect(event.defaultPrevented).toBe(true)
	expect(location.pathname).toBe('/tasks/15')
})

it('клик по значку внутри ссылки — переход по ссылке; параметры и фрагмент адреса — как есть', () => {
	const event = click('/projects/example/tp/tasks?stage=queue&sort=number#ci', { onIcon: true })
	expect(followLink(event)).toBe('/projects/example/tp/tasks?stage=queue&sort=number#ci')
	expect(location.search + location.hash).toBe('?stage=queue&sort=number#ci')
})

it('не перехватываются: модификаторы, средняя кнопка, новая вкладка, скачивание, чужой origin, фрагмент той же страницы', () => {
	const cases: [string, Parameters<typeof click>[1]][] = [
		['/tasks', { modifiers: { ctrlKey: true } }],
		['/tasks', { modifiers: { metaKey: true } }],
		['/tasks', { modifiers: { shiftKey: true } }],
		['/tasks', { modifiers: { altKey: true } }],
		['/tasks', { modifiers: { button: 1 } }],
		['/tasks', { target: '_blank' }],
		['/tasks', { download: true }],
		['https://github.com/example/tp/issues/15', {}],
		[page, {}],
		['/projects/example/tp/tasks?milestone=M1#ci', {}],
	]
	for (const [href, init] of cases) {
		const event = click(href, init)
		expect(followLink(event), href).toBe('')
		expect(event.defaultPrevented, href).toBe(false)
	}
	expect(location.pathname + location.search).toBe(page)
})

it('navigate с replace заменяет запись истории — как перенаправление 308; адрес — относительный', () => {
	const pushState = vi.spyOn(window.history, 'pushState')
	const replaceState = vi.spyOn(window.history, 'replaceState')
	expect(navigate('/tasks/15?x=1', { replace: true })).toBe('/tasks/15?x=1')
	expect(replaceState).toHaveBeenCalledWith({}, '', '/tasks/15?x=1')
	expect(pushState).not.toHaveBeenCalled()
})

it('addressOf — путь, параметры и фрагмент от адреса и базы', () => {
	expect(addressOf('/tasks/1', 'http://localhost/projects/x/tasks')).toBe('/tasks/1')
	expect(addressOf('?sort=number', 'http://localhost/projects/x/tasks?milestone=M1')).toBe('/projects/x/tasks?sort=number')
	expect(addressOf('https://github.com/example/tp', 'http://localhost/')).toBe('/example/tp')
})
