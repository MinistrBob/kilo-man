<script lang="ts">
	// Страница «Проекты не зарегистрированы» (запись 006, раздел 7; запись 008, раздел 3, пункт 8):
	// рисуется приложением по tree.json, когда в базе нет ни проекта, ни задачи без проекта, — на корне,
	// куда сервер более не перенаправляет. Заметная панель info с прежним текстом о команде connect и
	// ссылка «Добавить новый проект». Открытого пункта дерева нет.
	import Icon from './Icon.svelte'
	import Notice from './Notice.svelte'
	import PageHeader from './PageHeader.svelte'
</script>

<svelte:head>
	<title>kilo-man — проекты не зарегистрированы</title>
</svelte:head>

<PageHeader title="Проекты не зарегистрированы" />

<Notice tone="info">
	<p>Панель показывает задачи целевых проектов, подключённых к координатору. Чтобы подключить проект, подготовьте файл его политики и выполните команду <code class="sample"><Icon name="terminal" />kilo-man connect --db … --policy …</code>.</p>
	<p><a href="/projects/new">Добавить новый проект</a></p>
</Notice>
