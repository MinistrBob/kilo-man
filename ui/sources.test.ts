import { expect, it } from 'vitest'

// Запись 008, раздел 4, пункт 5: что запрещено в исходниках компонентов и как это проверяется —
// поиском по тексту ui/**/*.svelte, а не в DOM. {@html} вставил бы данные модели разметкой — панель
// показывает их текстом; style= — буквальный встроенный стиль, которого CSP не пускает (style-src
// 'self' без 'unsafe-inline'); bind:clientWidth и bind:clientHeight создают iframe — его запрещает
// default-src 'none'; transition: и animate: — анимаций нет (раздел 5, пункт 7). Директива style:
// допускается: в исходнике она пишется через двоеточие, и поиск её не задевает.
const forbidden = ['{@html', 'style=', 'bind:clientWidth', 'bind:clientHeight', 'transition:', 'animate:']

// sources — текст всех компонентов ui/ (без node_modules), прочитанный при сборке теста.
const sources = import.meta.glob(['./**/*.svelte', '!./node_modules/**'], {
	query: '?raw',
	import: 'default',
	eager: true,
}) as Record<string, string>

// found возвращает запрещённые записи, которые есть в исходнике.
function found(source: string): string[] {
	return forbidden.filter((pattern) => source.includes(pattern))
}

it('поиск находит каждую запрещённую запись и пропускает директиву style:', () => {
	expect(found('<b>{@html task.Title}</b>')).toEqual(['{@html'])
	expect(found('<main style="padding: 1rem">')).toEqual(['style='])
	expect(found('<div bind:clientWidth={w} bind:clientHeight={h}>')).toEqual(['bind:clientWidth', 'bind:clientHeight'])
	expect(found('<p transition:fade>')).toEqual(['transition:'])
	expect(found('<li animate:flip>')).toEqual(['animate:'])
	expect(found('<b>{@html a}</b><i style="x"></i><p transition:fade>').length).toBe(3)
	// Директива style: — не style=: проходит.
	expect(found('<main style:color="--accent" style:width="224px">')).toEqual([])
})

it('в исходниках ui/**/*.svelte нет ни одной запрещённой записи', () => {
	// Поиск не пуст: компоненты найдены.
	expect(Object.keys(sources)).toContain('./App.svelte')
	const hits = Object.entries(sources)
		.filter(([, source]) => found(source).length > 0)
		.map(([file, source]) => `${file}: ${found(source).join(', ')}`)
	expect(hits).toEqual([])
})
