import { fireEvent, render, screen, within } from '@testing-library/svelte'
import { beforeEach, expect, it, vi } from 'vitest'
import ThemeSwitch from './ThemeSwitch.svelte'
import {
	chooseTheme,
	installSwitch,
	labels,
	readChoice,
	saveChoice,
	startTheme,
	storageKey,
	theme,
	themeOf,
	type Sheet,
	type SheetRule,
} from './theme.svelte'

// Переключатель темы (запись 008, раздел 5, пункт 3; раздел 6, пункт 2): смена варианта меняет
// data-theme корневого элемента и сохраняется в localStorage — перезагрузка сохраняет выбор; без
// записи в хранилище — тема системы, и смена prefers-color-scheme меняет тему только в этом режиме;
// «Тёмная» и «Светлая» не следят системе. Хранилище, matchMedia и таблица стилей — подмены: в jsdom
// их нет.

/** storage — хранилище в памяти; throwing — недоступное. */
function storage(initial: Record<string, string> = {}): Storage {
	const data = new Map(Object.entries(initial))
	return {
		get length() {
			return data.size
		},
		clear: () => data.clear(),
		getItem: (key) => data.get(key) ?? null,
		key: (index) => [...data.keys()][index] ?? null,
		removeItem: (key) => data.delete(key),
		setItem: (key, value) => void data.set(key, String(value)),
	}
}

const unavailable: Storage = {
	get length(): number {
		throw new Error('SecurityError')
	},
	clear: () => void 0,
	getItem: (): string | null => {
		throw new Error('SecurityError')
	},
	key: (): string | null => {
		throw new Error('SecurityError')
	},
	removeItem: () => void 0,
	setItem: () => {
		throw new Error('SecurityError')
	},
}

/** media — MediaQueryList prefers-color-scheme: dark с ручной сменой темы системы: change — тема ОС
 * сменилась на открытой странице. */
function media(dark: boolean) {
	const listeners = new Set<() => void>()
	const mql = {
		matches: dark,
		media: '(prefers-color-scheme: dark)',
		addEventListener: (_type: string, listener: () => void) => void listeners.add(listener),
		removeEventListener: (_type: string, listener: () => void) => void listeners.delete(listener),
	}
	const change = (nowDark: boolean) => {
		mql.matches = nowDark
		for (const listener of [...listeners]) {
			listener()
		}
	}
	return { mql: mql as unknown as MediaQueryList, change }
}

/** sheet — таблица стилей с двумя блоками темы и вставкой правил, как CSSOM. */
function sheet(light: Record<string, string>, dark: Record<string, string>) {
	const declarations = (values: Record<string, string>) => ({
		length: Object.keys(values).length,
		item: (index: number) => Object.keys(values)[index],
		getPropertyValue: (name: string) => values[name] ?? '',
	})
	const rules: SheetRule[] = [
		{ selectorText: ':root', style: declarations(light) },
		{ conditionText: '(prefers-color-scheme: dark)', cssRules: [{ selectorText: ':root', style: declarations(dark) }] },
		{ selectorText: 'body', style: declarations({ margin: '0' }) },
	]
	const insertRule = vi.fn((rule: string) => {
		rules.push({ cssText: rule } as SheetRule)
		return rules.length - 1
	})
	const table: Sheet = { get cssRules() {
		return rules
	}, insertRule }
	return { insertRule, rules, table }
}

const root = () => document.documentElement

beforeEach(() => {
	theme.choice = 'system'
	theme.value = 'Light'
	root().removeAttribute('data-theme')
})

it('выбор читается из хранилища: без записи, с незнакомым значением и без хранилища — «Как в системе»', () => {
	expect(readChoice(storage())).toBe('system')
	expect(readChoice(storage({ [storageKey]: 'dark' }))).toBe('dark')
	expect(readChoice(storage({ [storageKey]: 'light' }))).toBe('light')
	expect(readChoice(storage({ [storageKey]: 'Light' }))).toBe('system')
	expect(readChoice(storage({ [storageKey]: 'midnight' }))).toBe('system')
	expect(readChoice(null)).toBe('system')
	expect(readChoice(unavailable)).toBe('system')
	const to = storage()
	saveChoice('dark', to)
	expect(to.getItem(storageKey)).toBe('dark')
	expect(() => saveChoice('light', unavailable)).not.toThrow()
})

it('themeOf: у «Как в системе» — тема ОС, у выбранного варианта — его тема', () => {
	expect(themeOf('system', true)).toBe('dark')
	expect(themeOf('system', false)).toBe('Light')
	expect(themeOf('dark', false)).toBe('dark')
	expect(themeOf('light', true)).toBe('Light')
})

it('без записи в хранилище — тема системы, и смена prefers-color-scheme меняет тему только в этом режиме', () => {
	const light = media(false)
	const stop = startTheme({ storage: storage(), media: light.mql, sheet: null })
	expect(theme.choice).toBe('system')
	expect(root().dataset.theme).toBe('Light')
	light.change(true)
	expect(root().dataset.theme).toBe('dark')
	light.change(false)
	expect(root().dataset.theme).toBe('Light')

	// «Тёмная» не следит системе.
	chooseTheme('dark', { storage: storage() })
	expect(root().dataset.theme).toBe('dark')
	light.change(true)
	light.change(false)
	expect(root().dataset.theme).toBe('dark')

	// «Светлая» не следит системе.
	chooseTheme('light', { storage: storage() })
	expect(root().dataset.theme).toBe('Light')
	light.change(true)
	expect(root().dataset.theme).toBe('Light')

	// Возврат к «Как в системе» — снова тема ОС.
	chooseTheme('system', { storage: storage() })
	expect(root().dataset.theme).toBe('dark')
	stop()
	light.change(false)
	expect(root().dataset.theme).toBe('dark')
})

it('тёмная система без записи — data-theme dark при старте', () => {
	startTheme({ storage: storage(), media: media(true).mql, sheet: null })
	expect(root().dataset.theme).toBe('dark')
})

it('сохранённый выбор восстанавливается при следующем старте — даже против темы системы', () => {
	const to = storage()
	startTheme({ storage: to, media: media(true).mql, sheet: null })
	chooseTheme('light', { storage: to })
	expect(to.getItem(storageKey)).toBe('light')
	// Перезагрузка: система тёмная, выбор светлый.
	startTheme({ storage: to, media: media(true).mql, sheet: null })
	expect(theme.choice).toBe('light')
	expect(root().dataset.theme).toBe('Light')

	const darkTo = storage({ [storageKey]: 'dark' })
	startTheme({ storage: darkTo, media: media(false).mql, sheet: null })
	expect(theme.choice).toBe('dark')
	expect(root().dataset.theme).toBe('dark')
})

it('недоступное хранилище не мешает: панель работает, выбор действует до перезагрузки и не сохраняется', () => {
	expect(() => startTheme({ storage: unavailable, media: media(false).mql, sheet: null })).not.toThrow()
	expect(root().dataset.theme).toBe('Light')
	expect(() => chooseTheme('dark', { storage: unavailable })).not.toThrow()
	expect(theme.choice).toBe('dark')
	expect(root().dataset.theme).toBe('dark')
	expect(readChoice(unavailable)).toBe('system')
})

it('правила переключателя строятся из блоков таблицы: по атрибуту темы — те же значения, без копии токенов', () => {
	const { insertRule, rules, table } = sheet(
		{ color: 'red', '--background': '#f5f8fa', '--accent-soft': 'color-mix(in srgb, var(--accent) 10%, var(--surface))' },
		{ color: 'blue', '--background': '#0e1218' },
	)
	installSwitch(table)
	expect(insertRule).toHaveBeenCalledTimes(2)
	expect(rules[3]).toMatchObject({
		cssText: ':root[data-theme="Light"]{color: red; --background: #f5f8fa; --accent-soft: color-mix(in srgb, var(--accent) 10%, var(--surface))}',
	})
	expect(rules[4]).toMatchObject({ cssText: ':root[data-theme="dark"]{color: blue; --background: #0e1218}' })
	// Повторно те же правила не добавляются.
	installSwitch(table)
	expect(insertRule).toHaveBeenCalledTimes(2)
	// Таблица без блоков темы остаётся как есть.
	const bare = sheet({}, {})
	installSwitch(bare.table)
	expect(bare.insertRule).not.toHaveBeenCalled()
})

it('переключатель: три варианта с подписью и состоянием; выбор меняет data-theme и сохраняется', async () => {
	const to = storage()
	startTheme({ storage: to, media: media(false).mql, sheet: null })
	render(ThemeSwitch)
	const group = screen.getByRole('group', { name: 'Тема' })
	const buttons = within(group).getAllByRole('button')
	expect(buttons.map((button) => button.textContent?.trim())).toEqual(['Тёмная', 'Светлая', 'Как в системе'])
	expect(buttons.every((button) => button.getAttribute('type') === 'button')).toBe(true)
	const pressed = () => buttons.filter((button) => button.getAttribute('aria-pressed') === 'true').map((button) => button.textContent?.trim())
	expect(pressed()).toEqual([labels.system])

	await fireEvent.click(screen.getByRole('button', { name: 'Тёмная' }))
	expect(root().dataset.theme).toBe('dark')
	expect(to.getItem(storageKey)).toBe('dark')
	expect(pressed()).toEqual(['Тёмная'])

	await fireEvent.click(screen.getByRole('button', { name: 'Светлая' }))
	expect(root().dataset.theme).toBe('Light')
	expect(to.getItem(storageKey)).toBe('light')
	expect(pressed()).toEqual(['Светлая'])

	await fireEvent.click(screen.getByRole('button', { name: 'Как в системе' }))
	expect(root().dataset.theme).toBe('Light')
	expect(to.getItem(storageKey)).toBe('system')
	expect(pressed()).toEqual(['Как в системе'])
})
