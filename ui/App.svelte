<script lang="ts">
	// Каркас панели (запись 008, задача 008-3): <header>, дерево навигации по tree.json и <main>, где
	// крошки — первая строка. Страницы (008-4): задачи, карточка, заглушки — компоненты по моделям
	// state.json. Адрес читается при старте и при каждом переходе (popstate); клик по ссылке того же origin
	// меняет адрес через History API без перезагрузки (followLink). Модель, ответившая ошибкой, — текст
	// причины состоянием страницы, макет на месте.
	//
	// Перечитывание (запись 008, раздел 3, пункт 5): модель открытой страницы читается при переходе и далее
	// не реже раза в 20 секунд, пока вкладка видима, и сразу при возврате на неё (poll). Ответ более раннего
	// чтения, пришедший позже последнего, отбрасывается. Перечитывание заменяет данные на месте: страница
	// получает новую модель через props и не пересоздаётся — прокрутка и раскрытое подменю сохраняются.
	import { card, overview, programSettings, projectSettings, tree, ModelError, type Card, type DefaultsSettings, type Overview, type ProjectSettings, type Tree } from './api'
	import { cardCrumbs, filterLinkOf, openAddress, parseRoute, projectName, scopeFirst, stateAddress, tasksAddress, type Crumb } from './addresses'
	import { followLink } from './router'
	import { poll } from './poll'
	import Header from './Header.svelte'
	import NavTree from './NavTree.svelte'
	import Crumbs from './Crumbs.svelte'
	import Tasks from './Tasks.svelte'
	import TaskCard from './TaskCard.svelte'
	import NewProject from './NewProject.svelte'
	import NoProjects from './NoProjects.svelte'
	import Settings from './Settings.svelte'

	const empty: Tree = { Projects: [], Loose: 0, Project: '' }

	function address() {
		return { path: window.location.pathname, search: window.location.search }
	}

	/** reason — текст причины отказа модели состоянием страницы: ModelError несёт текст ответа. */
	function reason(error: unknown): string {
		return error instanceof ModelError ? error.text : String(error)
	}

	let path = $state(address().path)
	let search = $state(address().search)
	const route = $derived(parseRoute(path, search))

	// Дерево — на каждой странице: при старте и при каждом переходе. Ответ более раннего запроса,
	// пришедший позже последнего, отбрасывается.
	let treeModel = $state<Tree | null>(null)
	let treeError = $state('')
	let treeRequest = 0
	$effect(() => {
		void path + search
		const request = ++treeRequest
		loadTree(request)
	})
	async function loadTree(request: number) {
		try {
			const model = await tree()
			if (request === treeRequest) {
				treeModel = model
				treeError = ''
			}
		} catch (error) {
			if (request === treeRequest) {
				treeError = reason(error)
			}
		}
	}

	// Обзор — модель страницы задач набора адреса; адрес модели строится по имени из адреса — сервис
	// находит проект, игнорируя регистр, как и страницу — и несёт параметры вехи, стадии и порядка
	// адреса страницы, как их читает filterOf сервиса: модель отвечает списком выбранной вехи и стадии,
	// подсветка вкладок — по её Filter. Без параметров сервис ответил бы списком без фильтра.
	let overviewModel = $state<Overview | null>(null)
	let overviewError = $state('')
	let overviewRequest = 0
	let overviewRead = 0
	$effect(() => {
		overviewModel = null
		overviewError = ''
		if (route.page.kind !== 'tasks') {
			return
		}
		const request = ++overviewRequest
		const at = filterLinkOf(stateAddress(route.page.project), route.filter)
		return poll(() => loadOverview(at, request))
	})
	async function loadOverview(at: string, request: number) {
		const read = ++overviewRead
		try {
			const model = await overview(at)
			if (request === overviewRequest && read === overviewRead) {
				overviewModel = model
				overviewError = ''
			}
		} catch (error) {
			if (request === overviewRequest && read === overviewRead) {
				overviewError = reason(error)
			}
		}
	}

	// Карточка — по адресу страницы; когда модель прочитана, дерево отмечает «Задачи» её набора и
	// рабочая область начинает крошка.
	let cardModel = $state<Card | null>(null)
	let cardError = $state('')
	let cardRequest = 0
	let cardRead = 0
	// openedWith — фрагмент адреса, с которым карточка открыта (закладка /tasks/15#ci): раздел появляется
	// на странице, когда модель прочитана, и владелец оказывается у него — один раз на открытие. Клик по
	// оглавлению прокручивает сам браузер, и перечитывание тогда не смещает: узлы обновляются на месте.
	let openedWith = ''
	let scrolled = false
	$effect(() => {
		cardModel = null
		cardError = ''
		scrolled = false
		if (route.page.kind !== 'card') {
			return
		}
		openedWith = window.location.hash
		const request = ++cardRequest
		const id = route.page.id
		return poll(() => loadCard(id, request))
	})
	async function loadCard(id: number, request: number) {
		const read = ++cardRead
		try {
			const model = await card(id)
			if (request === cardRequest && read === cardRead) {
				cardModel = model
				cardError = ''
			}
		} catch (error) {
			if (request === cardRequest && read === cardRead) {
				cardError = reason(error)
			}
		}
	}
	$effect(() => {
		if (cardModel === null || scrolled || openedWith === '') {
			return
		}
		scrolled = true
		document.getElementById(openedWith.slice(1))?.scrollIntoView()
	})

	// Настройки — модель страницы настроек проекта или программы по адресу страницы; перечитывается
	// как список: пока в форму вводят, страница не заменяет поля — обновляются шапка и журнал (Settings).
	let settingsModel = $state<ProjectSettings | DefaultsSettings | null>(null)
	let settingsError = $state('')
	let settingsRequest = 0
	let settingsRead = 0
	// reload — текущее чтение модели настроек: его вызывает страница после отправки формы (303, 409, 200).
	const settingsReload = { current: () => {} }
	$effect(() => {
		settingsModel = null
		settingsError = ''
		if (route.page.kind !== 'settings') {
			return
		}
		const request = ++settingsRequest
		const project = route.page.project
		const read = () => loadSettings(project, request)
		settingsReload.current = read
		return poll(read)
	})
	async function loadSettings(project: string, request: number) {
		const read = ++settingsRead
		try {
			const model = await (project ? projectSettings(project) : programSettings())
			if (request === settingsRequest && read === settingsRead) {
				settingsModel = model
				settingsError = ''
			}
		} catch (error) {
			if (request === settingsRequest && read === settingsRead) {
				settingsError = reason(error)
			}
		}
	}

	// Корень: сервер отвечает 308 на задачи первого набора с теми же параметрами — то же делает
	// приложение, когда дерево прочитано; без проектов и задач без проекта остаётся страница «Проекты
	// не зарегистрированы».
	$effect(() => {
		if (route.page.kind !== 'home' || treeModel === null) {
			return
		}
		const first = scopeFirst(treeModel)
		if (!first.ok) {
			return
		}
		history.replaceState({}, '', filterLinkOf(tasksAddress(first.project), route.filter))
		onPopState()
	})

	const open = $derived(openAddress(route, treeModel ?? empty, cardModel))
	const crumbs = $derived.by(() => {
		if (route.page.kind === 'card' && cardModel) {
			return cardCrumbs(cardModel, treeModel ?? empty)
		}
		// Настройки проекта — «<owner/name> › Настройки», первое звено — на задачи проекта (запись 006, 7.7).
		if (route.page.kind === 'settings' && route.page.project) {
			const name = projectName(treeModel ?? empty, route.page.project)
			return [{ label: name, href: tasksAddress(name) }, { label: 'Настройки' }] as Crumb[]
		}
		return []
	})
	const problem = $derived(treeError || overviewError || cardError || settingsError)
	const heading = $derived(route.page.kind === 'tasks' ? projectName(treeModel ?? empty, route.page.project) : '')
	const settingsName = $derived(route.page.kind === 'settings' ? projectName(treeModel ?? empty, route.page.project) : '')
	const noProjects = $derived(route.page.kind === 'home' && treeModel !== null && !scopeFirst(treeModel).ok)

	function onPopState() {
		const at = address()
		path = at.path
		search = at.search
	}

	function onClick(event: MouseEvent) {
		if (followLink(event)) {
			onPopState()
		}
	}
</script>

<svelte:window onpopstate={onPopState} onclick={onClick} />

<Header />
<div class="layout">
	<NavTree tree={treeModel ?? empty} {open} />
	<main>
		{#if crumbs.length > 0}
			<Crumbs {crumbs} />
		{/if}
		{#if problem}
			<p class="state" role="alert">{problem}</p>
		{/if}
		{#if route.page.kind === 'tasks' && overviewModel}
			<Tasks overview={overviewModel} project={heading} />
		{:else if route.page.kind === 'card' && cardModel}
			<TaskCard card={cardModel} />
		{:else if route.page.kind === 'new-project'}
			<NewProject />
		{:else if route.page.kind === 'settings' && settingsModel}
			<Settings settings={settingsModel} project={settingsName} reload={() => settingsReload.current()} />
		{:else if noProjects}
			<NoProjects />
		{/if}
	</main>
</div>
