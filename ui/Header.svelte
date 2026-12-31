<script lang="ts">
	// Верхнее меню (запись 006, раздел 6; запись 008, раздел 5, пункт 3): полоса на всю ширину над
	// навигацией и рабочей областью; слева название программы — ссылка на /, за ним меню «Проекты» —
	// раскрывается кликом и Enter, подменю «Добавить новый проект»; справа переключатель темы и текст
	// «Login» — заглушка с подсказкой при наведении и фокусе. Крошек, имени владельца и выхода здесь нет.
	import Icon from './Icon.svelte'
	import ThemeSwitch from './ThemeSwitch.svelte'

	let { menuId = 'project-menu' }: { menuId?: string } = $props()

	let open = $state(false)

	function toggle() {
		open = !open
	}

	// Enter раскрывает меню: preventDefault отменяет щелчок, который браузер сделал бы по клавише, —
	// иначе меню раскрылось и тут же закрылось. Пробел работает как у всякой кнопки.
	function onKeydown(event: KeyboardEvent) {
		if (event.key === 'Enter') {
			event.preventDefault()
			toggle()
		}
	}
</script>

<header class="top">
	<a class="brand" href="/">kilo-man</a>
	<div class="menu">
		<button
			type="button"
			class="menu-button"
			aria-expanded={open}
			aria-controls={menuId}
			onclick={toggle}
			onkeydown={onKeydown}
		>
			<span class="menu-label">Проекты</span>
			<Icon name="chevron-down" />
		</button>
		{#if open}
			<ul id={menuId} class="submenu">
				<li>
					<a href="/projects/new" onclick={() => (open = false)}>
						<Icon name="plus" />
						Добавить новый проект
					</a>
				</li>
			</ul>
		{/if}
	</div>
	<ThemeSwitch />
	<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
	<span class="login" tabindex="0">
		Login
		<span class="hint">Вход и имя владельца появятся с записью о входе</span>
	</span>
</header>
