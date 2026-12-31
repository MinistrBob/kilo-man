// Адреса панели (записи 005 и 006, раздел 7; переносятся из server.go: filterLink, projectAddress,
// tasksAddress, stateAddress) и чтение адреса страницы приложением (запись 008, раздел 3, пункт 7):
// путь и параметры читаются при старте и при переходе, прямая ссылка и закладка открывают ту же
// страницу. Крошки, оглавление и пункты фильтров — производные модели (запись 008, раздел 3, пункт 4):
// их строит приложение из тех же данных, адреса — те же.

import type { Card, Filter, StageCount, Tree } from './api'
import { StageLabel } from './labels'

/** Значения фильтра списка, как их хранит диспетчер и читает сервис (Queue, SortNumber, SortNewest). */
export const QUEUE = 'queue'
export const SORT_NUMBER = 'number'
export const SORT_NEWEST = 'newest'

/** Адреса страниц вне проектов. */
export const HOME = '/'
export const LOOSE_TASKS = '/tasks'
export const SETTINGS = '/settings'
export const NEW_PROJECT = '/projects/new'

/** projectAddress — адрес проекта под путем: /projects/<owner>/<name>, две части имени экранированы
 * порознь, чтобы каждая осталась одним сегментом; имя — как его пишет база. */
export function projectAddress(name: string, path: string): string {
	const [owner, repo] = name.split('/')
	return '/projects/' + encodeURIComponent(owner) + '/' + encodeURIComponent(repo ?? '') + path
}

/** tasksAddress — страница задач проекта без фильтров; без имени — задачи без проекта. */
export function tasksAddress(project: string): string {
	return project ? projectAddress(project, '/tasks') : LOOSE_TASKS
}

/** stateAddress — модель обзора того же набора. */
export function stateAddress(project: string): string {
	return project ? projectAddress(project, '/state.json') : LOOSE_TASKS + '/state.json'
}

/** cardAddress — страница карточки задачи по её идентификатору в базе. */
export function cardAddress(taskID: number): string {
	return `${LOOSE_TASKS}/${taskID}`
}

/** filterLink — адрес списка набора с фильтрами и порядком; base — адрес списка без них. Пустое
 * значение снимает фильтр, порядок named только по номеру — умолчанию параметр не нужен. Параметры
 * стоят в порядке milestone, stage, sort — как в filterLink сервера (URLSearchParams кодировал бы их
 * по алфавиту, с sort перед stage). */
export function filterLink(base: string, milestone: string, stage: string, sort: string): string {
	const parameters: string[] = []
	const add = (name: string, value: string) => {
		if (value !== '') {
			parameters.push(name + '=' + encodeURIComponent(value))
		}
	}
	add('milestone', milestone)
	add('stage', stage)
	if (sort === SORT_NUMBER) {
		add('sort', sort)
	}
	return parameters.length === 0 ? base : base + '?' + parameters.join('&')
}

/** filterLinkOf — адрес списка набора с фильтром целиком. */
export function filterLinkOf(base: string, filter: Filter): string {
	return filterLink(base, filter.Milestone, filter.Stage, filter.Sort)
}

/** Tab — вкладка: текст, адрес и отмечена ли она как активная (aria-current="true", текст без адреса). */
export interface Tab {
	label: string
	href: string
	active: boolean
}

/** orderTabs — переключатель порядка: две вкладки — «По номеру» и «Сначала новые»; каждая стоит на адресе
 * списка и несёт прежние фильтры вехи и стадии (как прежняя единственная ссылка переключателя). */
export function orderTabs(base: string, filter: Filter): Tab[] {
	return [
		{ label: 'По номеру', href: filterLink(base, filter.Milestone, filter.Stage, SORT_NUMBER), active: filter.Sort === SORT_NUMBER },
		{ label: 'Сначала новые', href: filterLink(base, filter.Milestone, filter.Stage, ''), active: filter.Sort !== SORT_NUMBER },
	]
}

/** milestoneTabs — вкладки фильтра по вехе: «Все вехи» и каждая веха набора; связка «Все вехи» снимает веху,
 * каждая вкладка сохраняет стадию и порядок. */
export function milestoneTabs(base: string, filter: Filter, milestones: readonly string[]): Tab[] {
	return [
		{ label: 'Все вехи', href: filterLink(base, '', filter.Stage, filter.Sort), active: filter.Milestone === '' },
		...milestones.map((milestone) => ({
			label: milestone,
			href: filterLink(base, milestone, filter.Stage, filter.Sort),
			active: milestone === filter.Milestone,
		})),
	]
}

/** stageTabs — вкладки фильтра по стадии: «Все стадии» и каждый пункт стадии в порядке модели (Nav.Stages —
 * счётчики пунктов в порядке сервиса); связка «Все стадии» снимает стадию, каждая вкладка сохраняет веху и
 * порядок. Пункт очереди подписан как пустая стадия задачи — «Очередь». */
export function stageTabs(base: string, filter: Filter, counters: readonly StageCount[]): Tab[] {
	const label = (stage: string) => StageLabel(stage === QUEUE ? '' : stage)
	return [
		{ label: 'Все стадии', href: filterLink(base, filter.Milestone, '', filter.Sort), active: filter.Stage === '' },
		...counters.map(({ Stage }) => ({
			label: label(Stage),
			href: filterLink(base, filter.Milestone, Stage, filter.Sort),
			active: Stage === filter.Stage,
		})),
	]
}

/** Section — раздел карточки: якорь на странице — адрес оглавления — и заголовок. */
export interface Section {
	id: string
	title: string
}

/** sectionsOf — разделы карточки в порядке оглавления: «Вопрос владельцу» — когда есть обращение,
 * «Решение по исключению» — когда есть источник решения или счёт повторов, CI, «Запуски ролей» и «История» —
 * всегда. Оглавление перечисляет только существующие разделы, у отдельных адресов их нет. */
export function sectionsOf(card: Card): Section[] {
	const sections: Section[] = []
	if (card.Question) {
		sections.push({ id: 'question', title: 'Вопрос владельцу' })
	}
	if (card.Resolution || card.Attempts) {
		sections.push({ id: 'resolution', title: 'Решение по исключению' })
	}
	return [...sections, { id: 'ci', title: 'CI' }, { id: 'calls', title: 'Запуски ролей' },
		{ id: 'history', title: 'История' }]
}

/** Страница, которую показывает адрес: задачи набора, карточка, настройки, заглушка нового проекта,
 * корень (перенаправляется сервером на первый набор) или неизвестная страница. */
export type Page =
	| { kind: 'tasks'; project: string }
	| { kind: 'card'; id: number }
	| { kind: 'settings'; project: string }
	| { kind: 'new-project' }
	| { kind: 'home' }
	| { kind: 'unknown' }

export interface Route {
	/** Путь без параметров, с одним ведущим слешем и без завершающего. */
	path: string
	query: URLSearchParams
	/** Параметры списка, прочитанные как их читает filterOf сервиса: неизвестный порядок — умолчание. */
	filter: Filter
	page: Page
}

const projectPage = /^\/projects\/([^/]+)\/([^/]+)\/(tasks|settings)$/
const cardPage = /^\/tasks\/(\d+)$/

/** decode читает сегмент пути; не разобравшийся — как есть. */
function decode(segment: string): string {
	try {
		return decodeURIComponent(segment)
	} catch {
		return segment
	}
}

/** parseRoute читает страницу и параметры из пути и строки запроса — при старте и при переходе. */
export function parseRoute(path: string, search = ''): Route {
	const query = new URLSearchParams(search)
	const route: Route = {
		path,
		query,
		filter: {
			Milestone: query.get('milestone') ?? '',
			Stage: query.get('stage') ?? '',
			Sort: query.get('sort') === SORT_NUMBER ? SORT_NUMBER : SORT_NEWEST,
		},
		page: { kind: 'unknown' },
	}
	const pathname = path.replace(/\/+$/, '') || HOME
	if (pathname === HOME) {
		route.page = { kind: 'home' }
	} else if (pathname === LOOSE_TASKS) {
		route.page = { kind: 'tasks', project: '' }
	} else if (pathname === SETTINGS) {
		route.page = { kind: 'settings', project: '' }
	} else if (pathname === NEW_PROJECT) {
		route.page = { kind: 'new-project' }
	}
	const project = projectPage.exec(pathname)
	if (project) {
		const name = decode(project[1]) + '/' + decode(project[2])
		route.page = project[3] === 'tasks' ? { kind: 'tasks', project: name } : { kind: 'settings', project: name }
		return route
	}
	const task = cardPage.exec(pathname)
	if (task) {
		route.page = { kind: 'card', id: Number(task[1]) }
	}
	return route
}

/** projectName — имя проекта из дерева, каким его пишет база, по имени из адреса (регистр не важен,
 * как и ProjectByName сервиса); чужое имя — как в адресе. */
export function projectName(tree: Tree, name: string): string {
	return tree.Projects.find((project) => project.Name.toLowerCase() === name.toLowerCase())?.Name ?? name
}

/** projectOfCard — набор задачи карточки: модель карточки не называет проект, но ссылка issue задачи
 * идёт на <owner>/<name>/issues/<n>; проект с таким именем зарегистрирован в дереве — задача его
 * набора (имя — как пишет база), иначе задача без проекта (пустая строка). */
export function projectOfCard(card: Card, tree: Tree): string {
	let owner = ''
	let repo = ''
	try {
		;[, owner, repo] = new URL(card.URL).pathname.split('/')
	} catch {
		return ''
	}
	if (owner === '' || repo === '') {
		return ''
	}
	const name = owner + '/' + repo
	return tree.Projects.find((project) => project.Name.toLowerCase() === name.toLowerCase())?.Name ?? ''
}

/** openAddress — адрес пункта дерева, который отмечен как открытая страница (запись 006, раздел 2,
 * пункт 4): задачи набора и карточка его задачи — «Задачи» набора; настройки — «Настройки» своего
 * уровня; заглушка нового проекта, корень и неизвестная страница не отмечают ничего (пустая строка).
 * Адрес карточки становится известен, когда прочитана её модель. */
export function openAddress(route: Route, tree: Tree, card: Card | null): string {
	switch (route.page.kind) {
		case 'tasks':
			return tasksAddress(projectName(tree, route.page.project))
		case 'card':
			return card ? tasksAddress(projectOfCard(card, tree)) : ''
		case 'settings':
			return route.page.project ? projectAddress(projectName(tree, route.page.project), '/settings') : SETTINGS
	}
	return ''
}

/** Crumb — звено хлебных крошек: текст и адрес; последнее звено — текст без адреса. */
export interface Crumb {
	label: string
	href?: string
}

/** cardCrumbs — крошки карточки: «Задачи › #<номер> <название>», первое звено — на задачи набора
 * задачи: её проекта, если проект зарегистрирован (projectOfCard), иначе на задачи без проекта. */
export function cardCrumbs(card: Card, tree: Tree): Crumb[] {
	return [{ label: 'Задачи', href: tasksAddress(projectOfCard(card, tree)) }, { label: `#${card.Number} ${card.Title}` }]
}

/** scopeFirst — набор, на который корень перенаправляет (308): первый по имени проект, иначе задачи
 * без проекта, когда они есть; ok — false, когда нет ни того, ни другого («Проекты не зарегистрированы»). */
export function scopeFirst(tree: Tree): { project: string; ok: boolean } {
	if (tree.Projects.length > 0) {
		return { project: tree.Projects[0].Name, ok: true }
	}
	return { project: '', ok: tree.Loose > 0 }
}
