<script module lang="ts">
	// Значок (запись 007, раздел 4; запись 008, раздел 5, пункт 5): @lucide/svelte, декоративный —
	// смысл несёт соседний текст. Перечень панели — не более 16 имён lucide (Icon.test.ts); здесь —
	// значки каркаса (меню, дерево), тонов «пилюли», ссылок наружу и команды connect в заглушках.
	import AlertTriangle from '@lucide/svelte/icons/alert-triangle'
	import ChevronDown from '@lucide/svelte/icons/chevron-down'
	import CheckCircle from '@lucide/svelte/icons/check-circle'
	import ExternalLink from '@lucide/svelte/icons/external-link'
	import Folder from '@lucide/svelte/icons/folder'
	import Info from '@lucide/svelte/icons/info'
	import ListTodo from '@lucide/svelte/icons/list-todo'
	import MinusCircle from '@lucide/svelte/icons/minus-circle'
	import Plus from '@lucide/svelte/icons/plus'
	import Settings from '@lucide/svelte/icons/settings'
	import Terminal from '@lucide/svelte/icons/terminal'
	import XCircle from '@lucide/svelte/icons/x-circle'

	const icons = {
		'alert-triangle': AlertTriangle,
		'chevron-down': ChevronDown,
		'check-circle': CheckCircle,
		'external-link': ExternalLink,
		folder: Folder,
		info: Info,
		'list-todo': ListTodo,
		'minus-circle': MinusCircle,
		plus: Plus,
		settings: Settings,
		terminal: Terminal,
		'x-circle': XCircle,
	} as const

	export type IconName = keyof typeof icons

	/** Имена значков панели — не более 16 (запись 008, раздел 5, пункт 5). */
	export const iconNames: readonly IconName[] = Object.keys(icons) as IconName[]
</script>

<script lang="ts">
	let { name }: { name: IconName } = $props()

	const Glyph = $derived(icons[name])
</script>

<Glyph class="icon" stroke-width={1.75} aria-hidden="true" />
