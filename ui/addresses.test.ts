import { expect, it } from 'vitest'
import * as models from './fixtures'
import {
	cardCrumbs,
	cardAddress,
	filterLink,
	filterLinkOf,
	openAddress,
	parseRoute,
	projectAddress,
	projectOfCard,
	scopeFirst,
	stateAddress,
	tasksAddress,
} from './addresses'

// Адреса фильтров — в порядке milestone, stage, sort, как filterLink сервера; адрес страницы читается
// при старте и при переходе (запись 008, раздел 3, пункт 7): прямая ссылка и закладка открывают ту же
// страницу.
it('адреса фильтров: параметры в порядке milestone, stage, sort; пустые пропущены; порядок — только по номеру', () => {
	expect(filterLink('/tasks', 'M1', 'queue', 'number')).toBe('/tasks?milestone=M1&stage=queue&sort=number')
	expect(filterLink('/projects/example/tp/tasks', '', 'queue', 'number')).toBe('/projects/example/tp/tasks?stage=queue&sort=number')
	expect(filterLink('/projects/example/tp/tasks', 'M1', '', 'newest')).toBe('/projects/example/tp/tasks?milestone=M1')
	expect(filterLink('/projects/example/tp/tasks', '', '', 'newest')).toBe('/projects/example/tp/tasks')
	expect(filterLink('/tasks', '', '', '')).toBe('/tasks')
	// Значение кодируется как параметр запроса.
	expect(filterLink('/tasks', 'Веха 1', '', '')).toBe('/tasks?milestone=%D0%92%D0%B5%D1%85%D0%B0%201')
	expect(filterLinkOf('/tasks', { Milestone: 'M1', Stage: '', Sort: 'number' })).toBe('/tasks?milestone=M1&sort=number')
})

it('адреса страниц и моделей проекта: имя из базы, две части имени — два сегмента', () => {
	expect(projectAddress('example/tp', '/tasks')).toBe('/projects/example/tp/tasks')
	expect(projectAddress('example/tp', '/settings')).toBe('/projects/example/tp/settings')
	expect(projectAddress('MinistrBob/kilo-man', '/state.json')).toBe('/projects/MinistrBob/kilo-man/state.json')
	// Части имени экранируются порознь: пробел и знак — кодом.
	expect(projectAddress('a/b', '/tasks')).toBe('/projects/a/b/tasks')
	expect(projectAddress('ex ample/tp+x', '/tasks')).toBe('/projects/ex%20ample/tp%2Bx/tasks')
	expect(tasksAddress('example/tp')).toBe('/projects/example/tp/tasks')
	expect(tasksAddress('')).toBe('/tasks')
	expect(stateAddress('')).toBe('/tasks/state.json')
	expect(cardAddress(15)).toBe('/tasks/15')
})

it('адрес страницы читается при старте: путь и параметры', () => {
	const direct = parseRoute('/tasks/15')
	expect(direct.page).toEqual({ kind: 'card', id: 15 })
	expect(direct.filter).toEqual({ Milestone: '', Stage: '', Sort: 'newest' })

	// Закладка после 308: /?milestone=M1&stage=queue&sort=number → задачи первого проекта с параметрами.
	const bookmark = parseRoute('/projects/MinistrBob/kilo-man/tasks', '?milestone=M1&stage=queue&sort=number')
	expect(bookmark.page).toEqual({ kind: 'tasks', project: 'MinistrBob/kilo-man' })
	expect(bookmark.filter).toEqual({ Milestone: 'M1', Stage: 'queue', Sort: 'number' })
	expect(parseRoute('/', '?milestone=M1&stage=queue&sort=number').filter).toEqual(bookmark.filter)

	expect(parseRoute('/tasks').page).toEqual({ kind: 'tasks', project: '' })
	expect(parseRoute('/tasks/', '?sort=other').filter).toEqual({ Milestone: '', Stage: '', Sort: 'newest' })
	expect(parseRoute('/projects/example/tp/settings').page).toEqual({ kind: 'settings', project: 'example/tp' })
	expect(parseRoute('/projects/EXAMPLE/TP/tasks').page).toEqual({ kind: 'tasks', project: 'EXAMPLE/TP' })
	expect(parseRoute('/settings').page).toEqual({ kind: 'settings', project: '' })
	expect(parseRoute('/projects/new').page).toEqual({ kind: 'new-project' })
	expect(parseRoute('/').page).toEqual({ kind: 'home' })
	expect(parseRoute('/tasks/abc').page).toEqual({ kind: 'unknown' })
	expect(parseRoute('/nowhere').page).toEqual({ kind: 'unknown' })
})

it('открытый пункт дерева: ровно один по адресу страницы, кроме /projects/new и корня без набора', () => {
	const { tree } = models
	const at = (path: string, search = '') => parseRoute(path, search)
	// Страница задач проекта и карточка его задачи — «Задачи» проекта.
	expect(openAddress(at('/projects/example/tp/tasks'), tree, null)).toBe('/projects/example/tp/tasks')
	expect(openAddress(at('/projects/example/tp/tasks', '?milestone=M1&sort=number'), tree, null)).toBe('/projects/example/tp/tasks')
	expect(openAddress(at('/tasks/1'), tree, models.card)).toBe('/projects/example/tp/tasks')
	// Регистр имени в адресе не важен — пункт строится по имени из базы.
	expect(openAddress(at('/projects/EXAMPLE/tp/tasks'), tree, null)).toBe('/projects/example/tp/tasks')
	// Первый проект, задачи без проекта и их карточка, настройки.
	expect(openAddress(at('/projects/MinistrBob/kilo-man/tasks'), tree, null)).toBe('/projects/MinistrBob/kilo-man/tasks')
	expect(openAddress(at('/tasks'), tree, null)).toBe('/tasks')
	expect(openAddress(at('/projects/example/tp/settings'), tree, null)).toBe('/projects/example/tp/settings')
	expect(openAddress(at('/settings'), tree, null)).toBe('/settings')
	// Вне дерева: заглушка нового проекта и корень — ни одного.
	expect(openAddress(at('/projects/new'), tree, null)).toBe('')
	expect(openAddress(at('/'), tree, null)).toBe('')
	expect(openAddress(at('/nowhere'), tree, null)).toBe('')
	// Карточка, модель которой ещё не прочитана, ничего не отмечает.
	expect(openAddress(at('/tasks/1'), tree, null)).toBe('')
})

it('набор задачи карточки выводится из ссылки её issue по дереву; задача чужого репозитория — без проекта', () => {
	const { tree } = models
	expect(projectOfCard(models.card, tree)).toBe('example/tp')
	const loose = { ...models.card, TaskID: 6, Number: 7, URL: 'https://github.com/stranger/repo/issues/7' }
	expect(projectOfCard(loose, tree)).toBe('')
	expect(projectOfCard({ ...loose, URL: '' }, tree)).toBe('')
	expect(openAddress(parseRoute('/tasks/6'), tree, loose)).toBe('/tasks')
})

it('крошки карточки: «Задачи › #<номер> <название>», первое звено — на задачи проекта задачи', () => {
	// Задача example/tp — «Задачи» её проекта.
	expect(cardCrumbs(models.card, models.tree)).toEqual([
		{ label: 'Задачи', href: '/projects/example/tp/tasks' },
		{ label: `#15 ${models.card.Title}` },
	])
	// Задача без проекта — «Задачи» без проекта.
	const loose = { ...models.card, TaskID: 6, Number: 7, URL: 'https://github.com/stranger/repo/issues/7' }
	expect(cardCrumbs(loose, models.tree)[0]).toEqual({ label: 'Задачи', href: '/tasks' })
})

it('корень ведёт на первый по имени проект, иначе — на задачи без проекта, когда они есть', () => {
	expect(scopeFirst(models.tree)).toEqual({ project: 'MinistrBob/kilo-man', ok: true })
	expect(scopeFirst({ Projects: [], Loose: 4, Project: '' })).toEqual({ project: '', ok: true })
	expect(scopeFirst(models.emptyTree)).toEqual({ project: '', ok: false })
})
