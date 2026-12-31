import { expect, it } from 'vitest'

// Таблица стилей ui/style.css (запись 008, раздел 5, пункт 1; запись 007, разделы 2 и 6): токены двух
// тем — светлая в :root, тёмная в :root внутри @media (prefers-color-scheme: dark) ровно один раз;
// имена токенов 007, 2.2 в обеих темах; вне блоков темы нет литералов цвета; значения визуального языка
// — только токены (без rem и em, px вне блоков — рамки, линии, кольцо фокуса и пороги @media); переходы
// не длиннее 150ms и отключаются при prefers-reduced-motion; фокус — кольцом --focus; в узком окне от
// 360 CSS-px нет ширины больше 360px вне @media (max-width: …); контраст пар 007, 6.4 — AA в обеих
// темах по формуле WCAG.
// Текст читает Node из исходника: import.meta.glob с ?raw для .css в Vitest возвращает пустую строку
// (таблицы стилей подменяются пустыми модулями), а @types/node в ui/ нет — как у импорта main.js в
// main.test.ts, объявление модуля не нужно. Путь относительный: npm test работает из каталога ui/.
// @ts-expect-error TS2307 — импорт без объявления.
const { readFileSync } = await import('node:fs')
const css = readFileSync('style.css', 'utf8') as string

const tones = ['info', 'success', 'warning', 'danger', 'neutral'] as const

/** Блок темы: объявления «имя: значение». */
type Block = Map<string, string>

/** code — таблица без комментариев: по ней ищут блоки и считают правила. */
const code = css.replace(/\/\*[\s\S]*?\*\//g, '')

/** body — тело блока от открывающей скобки до парной закрывающей; end — индекс закрывающей. */
function body(text: string, open: number): { text: string; end: number } {
	if (text[open] !== '{') {
		throw new Error(`нет открывающей скобки на ${open}`)
	}
	let depth = 0
	for (let at = open; at < text.length; at++) {
		if (text[at] === '{') {
			depth++
		} else if (text[at] === '}') {
			if (--depth === 0) {
				return { text: text.slice(open + 1, at), end: at }
			}
		}
	}
	throw new Error('нет закрывающей скобки')
}

/** declarations разбирает тело блока в объявления. */
function declarations(text: string): Block {
	const block: Block = new Map()
	for (const line of text.split(';')) {
		const at = line.indexOf(':')
		if (at > 0) {
			block.set(line.slice(0, at).trim(), line.slice(at + 1).trim())
		}
	}
	return block
}

const lightAt = code.indexOf(':root {')
const lightBlock = body(code, code.indexOf('{', lightAt))
const darkAt = code.indexOf('@media (prefers-color-scheme: dark)')
const darkBlock = body(code, code.indexOf('{', darkAt))
const darkRootAt = darkBlock.text.indexOf(':root {')
const darkRoot = body(darkBlock.text, darkBlock.text.indexOf('{', darkRootAt))
const light = declarations(lightBlock.text)
const dark = declarations(darkRoot.text)

/** Вне блоков темы: таблица без комментариев и без двух блоков темы. */
const outsideTheme = code.slice(0, lightAt) + code.slice(lightBlock.end + 1, darkAt) + code.slice(darkBlock.end + 1)

const count = (text: string, pattern: RegExp) => (text.match(pattern) ?? []).length

it('светлая тема — :root, тёмная — :root внутри @media (prefers-color-scheme: dark) ровно один раз', () => {
	expect(count(code, /@media \(prefers-color-scheme: dark\)/g)).toBe(1)
	expect(count(darkBlock.text, /:root\s*\{/g)).toBe(1)
	// Вне блока тёмной темы :root встречается ровно один раз — светлая тема.
	expect(count(code, /:root\s*\{/g) - count(darkBlock.text, /:root\s*\{/g)).toBe(1)
	expect(lightAt).toBeGreaterThan(0)
	expect(light.get('color-scheme')).toBe('light')
	expect(dark.get('color-scheme')).toBe('dark')
})

it('тёмная тема — палитра образца: фон, панели, линии, акцент и ссылки наружу', () => {
	expect(dark.get('--background')).toBe('#0e1218')
	expect(dark.get('--surface')).toBe('#151c27')
	expect(dark.get('--border')).toBe('#273246')
	expect(dark.get('--accent')).toBe('#5de4c7')
	expect(dark.get('--link-external')).toBe('#7ba8ff')
})

it('имена токенов 007, 2.2 есть в обеих темах, теневых токена два, боковая колонка 224px', () => {
	const colors = ['--background', '--surface', '--text', '--text-muted', '--border', '--border-strong',
		'--accent', '--accent-soft', '--on-accent', '--focus', '--link-external',
		'--surface-inverse', '--on-inverse', '--on-inverse-muted',
		...tones.flatMap((tone) => [`--${tone}`, `--${tone}-soft`, `--on-${tone}-soft`])]
	for (const name of colors) {
		expect(light.has(name), `светлая тема: ${name}`).toBe(true)
		expect(dark.has(name), `тёмная тема: ${name}`).toBe(true)
	}
	for (const block of [light, dark]) {
		const shadows = [...block.keys()].filter((name) => name.startsWith('--shadow'))
		expect(shadows.sort()).toEqual(['--shadow-1', '--shadow-2'])
	}
	// Прочие токены визуального языка — в светлом блоке (тёмная меняет только цвета и тени).
	for (const name of ['--font', '--mono', '--fs-12', '--fs-14', '--fs-16', '--fs-20', '--fs-24', '--fs-32',
		'--leading', '--leading-tight', '--space-1', '--space-2', '--space-3', '--space-4', '--space-6',
		'--space-8', '--space-12', '--radius-s', '--radius-m', '--radius-l', '--radius-pill']) {
		expect(light.has(name), `светлая тема: ${name}`).toBe(true)
	}
	expect(light.get('--side')).toBe('224px')
})

it('признаки образца: tabular-nums, «пилюли» через color-mix(), системный стек шрифтов; без третьей темы и правил по атрибуту темы', () => {
	expect(css).toContain('tabular-nums')
	const filled = body(code, code.indexOf('{', code.indexOf('.pill--filled {'))).text
	expect(filled).toContain('color-mix(')
	expect(light.get('--font')).toContain('system-ui')
	expect(light.get('--font')).not.toMatch(/@|url\(/)
	for (const unwanted of ['@font-face', 'url(', '@import', 'data-theme', 'Midnight']) {
		expect(css, unwanted).not.toContain(unwanted)
	}
})

it('вне блоков темы нет литералов цвета, rem и em; px — только рамки, линии и кольцо фокуса (1–4px) и пороги @media', () => {
	const named = /(?<![\w-])(white|black|red|green|blue|yellow|orange|purple|gray|grey|silver|maroon|navy|teal|olive|lime|aqua|fuchsia|cyan|magenta|indigo|violet|pink|brown|beige|ivory|khaki|gold|coral|crimson|azure|snow)(?![\w-])/i
	const withoutMedia = outsideTheme.replace(/@media\s*\([^)]*\)/g, '')
	expect(withoutMedia, 'литерал #').not.toMatch(/#[0-9a-f]{3,8}\b/i)
	expect(withoutMedia, 'цветовая функция').not.toMatch(/\b(rgb|hsl|hwb|lab|oklab|lch|oklch)a?\(/i)
	expect(named.test(withoutMedia), 'именованный цвет').toBe(false)
	expect(withoutMedia, 'rem или em').not.toMatch(/\d(?:rem|em)\b/)
	for (const [, px] of withoutMedia.matchAll(/(\d+)px/g)) {
		expect(Number(px), `${px}px вне блоков темы`).toBeLessThanOrEqual(4)
		expect(Number(px)).toBeGreaterThanOrEqual(1)
	}
})

it('нет ширины больше 360px вне @media (max-width: …)', () => {
	// Правила узкого окна — с порогом не меньше 360px.
	for (const [, px] of outsideTheme.matchAll(/@media \(max-width: (\d+)px\)/g)) {
		expect(Number(px)).toBeGreaterThanOrEqual(360)
	}
	const wide = outsideTheme.replace(/@media \(max-width: \d+px\) \{[^{}]*([^{}]*\{[^{}]*\}[^{}]*)*\}/g, '')
	for (const [, property, px] of wide.matchAll(/([\w-]+)\s*:[^;{}]*?(\d+)px/g)) {
		if (/^(width|min-width|max-width|grid-template-columns)$/.test(property)) {
			expect(Number(px), `${property}: ${px}px`).toBeLessThanOrEqual(360)
		}
	}
})

it('фокус — кольцом --focus; переходы не длиннее 150ms; prefers-reduced-motion их отключает', () => {
	const focus = css.match(/:focus-visible\s*\{([^}]*)\}/)
	expect(focus).not.toBeNull()
	expect(focus?.[1]).toContain('var(--focus)')
	for (const [, declaration] of css.matchAll(/transition\s*:\s*([^;}]*)/g)) {
		for (const [, ms] of declaration.matchAll(/(\d+)ms/g)) {
			expect(Number(ms)).toBeLessThanOrEqual(150)
		}
	}
	expect(css).toMatch(/@media \(prefers-reduced-motion: reduce\)\s*\{\s*\*,\s*\*::before,\s*\*::after\s*\{\s*transition:\s*none;/)
})

/** Каналы hex-цвета. */
function channels(hex: string): [number, number, number] {
	const value = hex.replace('#', '')
	const full = value.length === 3 ? value.split('').map((c) => c + c).join('') : value
	return [0, 2, 4].map((at) => parseInt(full.slice(at, at + 2), 16)) as [number, number, number]
}

/** Относительная яркость WCAG 2.1. */
function luminance([r, g, b]: [number, number, number]): number {
	const lin = (c: number) => {
		const s = c / 255
		return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4
	}
	return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b)
}

/** Контраст WCAG: (L1 + 0.05) / (L2 + 0.05). */
function contrast(a: string, b: string): number {
	const [hi, lo] = [luminance(channels(a)), luminance(channels(b))].sort((x, y) => y - x)
	return (hi + 0.05) / (lo + 0.05)
}

/** color — значение токена в hex: литерал или color-mix(in srgb, X N%, Y) — смешение в sRGB. */
function color(block: Block, name: string): string {
	const value = block.get(name)
	if (value === undefined) {
		throw new Error(`нет токена ${name}`)
	}
	if (value.startsWith('#')) {
		return value
	}
	const mix = /^color-mix\(in srgb, var\((--[\w-]+)\) (\d+)%, var\((--[\w-]+)\)\)$/.exec(value)
	if (!mix) {
		throw new Error(`неизвестное значение ${name}: ${value}`)
	}
	const [a, b] = [channels(color(block, mix[1])), channels(color(block, mix[3]))]
	const share = Number(mix[2]) / 100
	const blended = a.map((channel, at) => Math.round(channel * share + b[at] * (1 - share)))
	return '#' + blended.map((c) => c.toString(16).padStart(2, '0')).join('')
}

it('контраст AA пар 007, 6.4 в обеих темах, включая пары --link-external', () => {
	const failures: string[] = []
	const check = (theme: string, block: Block, fg: string, bg: string, ratio: number) => {
		const got = contrast(color(block, fg), color(block, bg))
		if (got < ratio) {
			failures.push(`${theme}: ${fg} на ${bg} = ${got.toFixed(2)} < ${ratio}`)
		}
	}
	for (const [name, block] of [['светлая', light], ['тёмная', dark]] as const) {
		// Текст и ссылки — только на фонах из перечня: 4.5:1.
		const backgrounds = ['--background', '--surface', '--accent-soft', ...tones.map((tone) => `--${tone}-soft`)]
		for (const fg of ['--text', '--text-muted', '--accent', '--link-external']) {
			for (const bg of backgrounds) {
				check(name, block, fg, bg, 4.5)
			}
		}
		check(name, block, '--on-accent', '--accent', 4.5)
		for (const tone of tones) {
			check(name, block, `--on-${tone}-soft`, `--${tone}-soft`, 4.5)
			// Текст контурной «пилюли» — на поверхности, фоне и наведённой строке: 4.5:1.
			for (const bg of ['--surface', '--background', '--accent-soft']) {
				check(name, block, `--${tone}`, bg, 4.5)
			}
			// Рамки и линия состояния: 3:1.
			check(name, block, `--${tone}`, `--${tone}-soft`, 3)
		}
		// Рамки элементов управления и кольцо фокуса: 3:1 — на всех фонах перечня.
		check(name, block, '--border-strong', '--surface', 3)
		for (const bg of backgrounds) {
			check(name, block, '--focus', bg, 3)
		}
	}
	// Кольцо рядом с акцентом основной кнопки: 3:1 — в светлой теме. В тёмной пары нет ни у одного
	// цвета: акцент #5de4c7 (яркость 0.62) задан записью 008, кольцо темнее акцента с 3:1 имеет
	// яркость не выше 0.17, а кольцо с 3:1 к мягким фонам темы — не ниже 0.19; кольцо основной кнопки
	// рисуется с отступом на фоне страницы (outline-offset), где пара проверена выше.
	check('светлая', light, '--focus', '--accent', 3)
	// Текст на инверсной поверхности — 4.5:1 в обеих темах (007, 6.4). Остальные пары инверсной
	// поверхности (акцент, тоны, кольцо) относятся к «выразительному» варианту, который каркас не
	// рисует (008, раздел 9); токены заданы в обеих темах, чтобы имена были одни (007, 2.2).
	check('светлая', light, '--on-inverse', '--surface-inverse', 4.5)
	check('светлая', light, '--on-inverse-muted', '--surface-inverse', 4.5)
	check('тёмная', dark, '--on-inverse', '--surface-inverse', 4.5)
	check('тёмная', dark, '--on-inverse-muted', '--surface-inverse', 4.5)
	expect(failures).toEqual([])
})
