<script lang="ts">
	// Вкладки (запись 007, раздел 4): ряд ссылок. Активная — на поверхности с рамкой акцента, текст с
	// aria-current="true" и без адреса; неактивная — ссылка с прежним адресом. С name — видимая подпись
	// ряда («Веха:»), группа с aria-label; с nav — элемент оглавления ровно <nav aria-label="Оглавление">,
	// класс вкладок на внутреннем списке.
	import type { Tab } from './addresses'

	let { label, tabs, name = '', nav = false }: { label: string; tabs: readonly Tab[]; name?: string; nav?: boolean } = $props()
</script>

<svelte:element
	this={nav ? 'nav' : 'div'}
	class={nav ? undefined : 'tabs'}
	aria-label={label}
	role={nav ? undefined : 'group'}
>
	{#if name}
		<span class="tabs-name">{name}</span>
	{/if}
	<ul class="tab-list">
		{#each tabs as tab (tab.href)}
			<li>
				{#if tab.active}
					<span class="tab" aria-current="true">{tab.label}</span>
				{:else}
					<a class="tab" href={tab.href}>{tab.label}</a>
				{/if}
			</li>
		{/each}
	</ul>
</svelte:element>
