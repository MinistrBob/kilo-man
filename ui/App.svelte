<script lang="ts">
	// Каркас панели (запись 008, задача 008-3): <header>, дерево навигации по tree.json и <main>, где
	// крошки — первая строка. Страницы задач, карточки и настроек — задачи 008-4 и 008-5. Адрес
	// читается при старте и при каждом переходе (popstate); клик по ссылке того же origin меняет адрес
	// через History API без перезагрузки (followLink). Модель, ответившая ошибкой, — текст причины
	// состоянием страницы, макет на месте.
	import { card, tree, ModelError, type Card, type Tree } from './api'
	import { cardCrumbs, filterLinkOf, openAddress, parseRoute, scopeFirst, tasksAddress } from './addresses'
	import { followLink } from './router'
	import Header from './Header.svelte'
	import NavTree from './NavTree.svelte'
	import Crumbs from './Crumbs.svelte'

	const empty: Tree = { Projects: [], Loose: 0, Project: '' }

	function address() {
		return { path: window.location.pathname, search: window.location.search }
	}

	let path = $state(address().path)
	let search = $state(address().search)
	const route = $derived(parseRoute(path, search))

	let treeModel = $state<Tree | null>(null)
	let treeError = $state('')
	let cardModel = $state<Card | null>(null)
	let cardError = $state('')

	// Дерево — на каждой странице: при старте и при каждом переходе. Ответ более раннего запроса,
	// пришедший позже последнего, отбрасывается.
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
				treeError = error instanceof ModelError ? error.text : String(error)
			}
		}
	}

	// Карточка — по адресу страницы; когда модель прочитана, дерево отмечает «Задачи» её набора и
	// рабочая область начинает крошка.
	let cardRequest = 0
	$effect(() => {
		cardModel = null
		cardError = ''
		if (route.page.kind !== 'card') {
			return
		}
		const request = ++cardRequest
		loadCard(route.page.id, request)
	})
	async function loadCard(id: number, request: number) {
		try {
			const model = await card(id)
			if (request === cardRequest) {
				cardModel = model
				cardError = ''
			}
		} catch (error) {
			if (request === cardRequest) {
				cardError = error instanceof ModelError ? error.text : String(error)
			}
		}
	}

	// Корень: сервер отвечает 308 на задачи первого набора с теми же параметрами — то же делает
	// приложение, когда дерево прочитано; без проектов и задач без проекта остаётся страница «Проекты
	// не зарегистрированы» (задача 008-4).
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
	const crumbs = $derived(route.page.kind === 'card' && cardModel ? cardCrumbs(cardModel, treeModel ?? empty) : [])
	const problem = $derived(treeError || cardError)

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
	</main>
</div>
