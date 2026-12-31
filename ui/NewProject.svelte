<script lang="ts">
	// Заглушка «Добавление проекта» (задача M2-39, запись 006, раздел 6.5; запись 007, раздел 5, пункт 4):
	// заметная панель info с прежним текстом — панель проект не создаёт, его регистрирует команда connect,
	// создание в панели — задача M4-08. Формы здесь нет. Страница вне дерева навигации — в приложении её
	// отмечает App: открытого пункта нет.
	import Icon from './Icon.svelte'
	import Notice from './Notice.svelte'
	import PageHeader from './PageHeader.svelte'
</script>

<svelte:head>
	<title>kilo-man — добавление проекта</title>
</svelte:head>

<PageHeader title="Добавление проекта" />

<Notice tone="info">
	<p>Создание проекта в панели пока не реализовано. Чтобы подключить ТП, подготовьте файл политики и выполните команду <code class="sample"><Icon name="terminal" />kilo-man connect --db … --policy …</code> — порядок в docs/deploy.md. Создание проекта в панели — задача M4-08.</p>
</Notice>
