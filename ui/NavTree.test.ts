import { render, screen } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import { openAddress, parseRoute } from './addresses'
import * as models from './fixtures'
import NavTree from './NavTree.svelte'

// Дерево навигации (запись 006, раздел 2, пункт 6; задача M2-53): ровно <nav aria-label="Навигация">,
// нарисованное по Tree; счётчики — из Tree; aria-current="page" ровно на одном пункте по адресу
// страницы, на /projects/new и «Проекты не зарегистрированы» его нет.
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''

/** Ссылки дерева: адрес и текст. */
function links(container: HTMLElement): [string | null, string][] {
	return [...container.querySelectorAll('nav a')].map((a) => [a.getAttribute('href'), text(a)])
}

it('дерево двух проектов: «Проекты», каждый проект с «Задачи» и «Настройки», «Без проекта» с «Задачи», «Настройки» программы', () => {
	const { container } = render(NavTree, { tree: models.tree, open: '' })
	const nav = screen.getByRole('navigation', { name: 'Навигация' })
	expect(container.querySelectorAll('nav')).toHaveLength(1)
	expect(nav.querySelector('.nav-caption')?.textContent).toBe('Проекты')
	// Имена проектов — текстом, не ссылками.
	expect([...nav.querySelectorAll('.nav-name')].map(text)).toEqual(['MinistrBob/kilo-man', 'example/tp', 'Без проекта'])
	expect(links(container)).toEqual([
		['/projects/MinistrBob/kilo-man/tasks', 'Задачи 1'],
		['/projects/MinistrBob/kilo-man/settings', 'Настройки'],
		['/projects/example/tp/tasks', 'Задачи 5'],
		['/projects/example/tp/settings', 'Настройки'],
		['/tasks', 'Задачи 1'],
		['/settings', 'Настройки'],
	])
	// Счётчики — «пилюли» neutral без значка, с текстом числа.
	const counts = [...nav.querySelectorAll('a .pill')]
	expect(counts.map(text)).toEqual(['1', '5', '1'])
	for (const pill of counts) {
		expect(pill.classList.contains('pill--neutral')).toBe(true)
		expect(pill.querySelector('svg')).toBeNull()
	}
	expect(nav.querySelectorAll('svg[aria-hidden="true"]').length).toBeGreaterThan(0)
})

it('без задач без проекта пункта «Без проекта» нет; в пустой базе — только «Настройки» программы', () => {
	const single = render(NavTree, { tree: models.singleTree, open: '' })
	expect(screen.queryByText('Без проекта')).toBeNull()
	expect(links(single.container)).toEqual([
		['/projects/example/tp/tasks', 'Задачи 5'],
		['/projects/example/tp/settings', 'Настройки'],
		['/settings', 'Настройки'],
	])
	single.unmount()

	const empty = render(NavTree, { tree: models.emptyTree, open: '' })
	expect(screen.queryByText('Проекты')).toBeNull()
	expect(links(empty.container)).toEqual([['/settings', 'Настройки']])
})

it('aria-current="page" — ровно на одном пункте по адресу страницы; на /projects/new и «Проекты не зарегистрированы» его нет', () => {
	const cases: [string, string | null][] = [
		['/projects/MinistrBob/kilo-man/tasks', '/projects/MinistrBob/kilo-man/tasks'],
		['/projects/MinistrBob/kilo-man/tasks?milestone=M1&sort=number', '/projects/MinistrBob/kilo-man/tasks'],
		['/projects/ministrbob/kilo-man/tasks', '/projects/MinistrBob/kilo-man/tasks'],
		['/projects/example/tp/tasks', '/projects/example/tp/tasks'],
		['/projects/example/tp/settings', '/projects/example/tp/settings'],
		['/tasks', '/tasks'],
		['/settings', '/settings'],
		// Карточка задачи проекта — «Задачи» её набора; задачи чужого репозитория — «Задачи» без проекта.
		['/tasks/1', '/projects/example/tp/tasks'],
		['/projects/new', null],
		['/', null],
		['/nowhere', null],
	]
	for (const [path, marked] of cases) {
		const [pathname, search = ''] = path.split('?')
		const route = parseRoute(pathname, search)
		const open = openAddress(route, models.tree, route.page.kind === 'card' ? models.card : null)
		const rendered = render(NavTree, { tree: models.tree, open })
		const current = [...rendered.container.querySelectorAll('[aria-current]')]
		expect(current.map((element) => element.getAttribute('href')), path).toEqual(marked ? [marked] : [])
		expect(current.every((element) => element.getAttribute('aria-current') === 'page'), path).toBe(true)
		rendered.unmount()
	}
	// Пустая база: «Проекты не зарегистрированы» — открытого пункта нет.
	const empty = render(NavTree, { tree: models.emptyTree, open: openAddress(parseRoute('/'), models.emptyTree, null) })
	expect(empty.container.querySelectorAll('[aria-current]')).toHaveLength(0)
})

it('проект с недействительной политикой: у имени пометка «политика недействительна» текстом, «пилюля» danger; у действительного её нет', () => {
	// Запись 006, раздел 2, пункт 2; задача M2-40: признак приходит с Tree.Projects[].PolicyInvalid.
	const { container, unmount } = render(NavTree, { tree: models.invalidPolicyTree, open: '' })
	const names = [...container.querySelectorAll('.nav-name')]
	expect(names.map(text)).toEqual(['MinistrBob/kilo-man политика недействительна', 'example/tp', 'Без проекта'])
	const marks = [...container.querySelectorAll('.nav-name .pill.nav-mark')]
	expect(marks.map(text)).toEqual(['политика недействительна'])
	expect(marks[0].classList.contains('pill--danger')).toBe(true)
	expect(marks[0].classList.contains('pill--action')).toBe(true)
	// Пометка — не ссылка и не пункт: состав ссылок дерева тот же.
	expect(links(container)).toEqual([
		['/projects/MinistrBob/kilo-man/tasks', 'Задачи 1'],
		['/projects/MinistrBob/kilo-man/settings', 'Настройки'],
		['/projects/example/tp/tasks', 'Задачи 5'],
		['/projects/example/tp/settings', 'Настройки'],
		['/tasks', 'Задачи 1'],
		['/settings', 'Настройки'],
	])
	unmount()

	const valid = render(NavTree, { tree: models.tree, open: '' })
	expect(valid.container.querySelectorAll('.nav-mark')).toHaveLength(0)
	expect(screen.queryByText('политика недействительна')).toBeNull()
})
