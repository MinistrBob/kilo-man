// Выбор темы (запись 008, раздел 5, пункты 2 и 3; решение владельца 30.12.2026): три варианта —
// «Тёмная», «Светлая», «Как в системе»; выбор хранится в localStorage, без записи действует «Как в
// системе» — тема следует prefers-color-scheme, в том числе при смене темы ОС на открытой странице;
// при выбранной «Тёмной» или «Светлая» тема системы не влияет. Носитель темы — атрибут data-theme
// корневого элемента со значениями dark и Light; приложение выставляет его при старте (startTheme).
//
// Таблица стилей держит значения в двух блоках — светлая :root и тёмная :root внутри
// @media (prefers-color-scheme: dark) — без правил по атрибуту: до скрипта и без него тема следует
// системе. Чтобы выбранный вручную вариант действовал и против системы, installSwitch читает оба
// блока из загруженной таблицы и добавляет в неё же два правила по атрибуту — из тех же значений,
// без второй копии токенов; CSP не пускает встроенный элемент стиля, а CSSOM (insertRule) доступен.

export type ThemeChoice = 'dark' | 'light' | 'system'
export type Theme = 'dark' | 'Light'

export const choices: readonly ThemeChoice[] = ['dark', 'light', 'system']
export const labels: Record<ThemeChoice, string> = { dark: 'Тёмная', light: 'Светлая', system: 'Как в системе' }

/** Ключ записи выбора в localStorage. */
export const storageKey = 'kilo-man-theme'
const darkQuery = '(prefers-color-scheme: dark)'

/** Состояние темы для компонентов: выбранный вариант и действующая тема корневого элемента. */
export const theme = $state({ choice: 'system' as ThemeChoice, value: 'Light' as Theme })

/** themeOf — действующая тема варианта: у «Как в системе» — тема ОС. */
export function themeOf(choice: ThemeChoice, systemDark: boolean): Theme {
	if (choice === 'dark') {
		return 'dark'
	}
	if (choice === 'light') {
		return 'Light'
	}
	return systemDark ? 'dark' : 'Light'
}

/** storage возвращает localStorage или null, когда хранилище недоступно (запись 008: панель работает
 * и без хранилища — выбор действует до перезагрузки и не сохраняется). */
function storage(): Storage | null {
	try {
		return window.localStorage
	} catch {
		return null
	}
}

/** readChoice — сохранённый вариант; без записи, с незнакомым значением или без хранилища — «Как в
 * системе». */
export function readChoice(from: Storage | null = storage()): ThemeChoice {
	let saved: string | null = null
	try {
		saved = from?.getItem(storageKey) ?? null
	} catch {
		saved = null
	}
	return saved === 'dark' || saved === 'light' ? saved : 'system'
}

/** saveChoice записывает вариант; недоступное хранилище не мешает панели. */
export function saveChoice(choice: ThemeChoice, to: Storage | null = storage()): void {
	try {
		to?.setItem(storageKey, choice)
	} catch {
		// Хранилище недоступно: выбор действует до перезагрузки страницы.
	}
}

/** applyTheme выставляет атрибут темы корневого элемента и запоминает действующую тему. */
export function applyTheme(value: Theme, root: HTMLElement = document.documentElement): void {
	root.dataset.theme = value
	theme.value = value
}

/** Правило таблицы стилей — как его читает CSSOM: у правила стиля selectorText и style, у блока
 * @media — conditionText и вложенные правила. */
export interface SheetRule {
	selectorText?: string
	conditionText?: string
	cssRules?: ArrayLike<SheetRule>
	style?: { length: number; item(index: number): string; getPropertyValue(name: string): string }
}

/** Таблица стилей — та часть CSSOM, которой хватает переключателю. */
export interface Sheet {
	cssRules: ArrayLike<SheetRule>
	insertRule(rule: string, index: number): number
}

/** declarations — текст объявлений правила таблицы: токены — тоже свойства стиля. */
export function declarations(style: NonNullable<SheetRule['style']>): string {
	return Array.from({ length: style.length }, (_, index) => style.item(index))
		.map((name) => `${name}: ${style.getPropertyValue(name)}`)
		.join('; ')
}

/** themeBlocks — блоки таблицы, из которых строятся правила переключателя: светлая — первое правило
 * :root, тёмная — :root внутри @media (prefers-color-scheme: dark). */
export function themeBlocks(sheet: Sheet): { light: string; dark: string } {
	let light = ''
	let dark = ''
	for (const rule of Array.from(sheet.cssRules)) {
		if (rule.selectorText === ':root' && rule.style && light === '') {
			light = declarations(rule.style)
		} else if (rule.conditionText?.includes('prefers-color-scheme: dark') && rule.cssRules) {
			for (const inner of Array.from(rule.cssRules)) {
				if (inner.selectorText === ':root' && inner.style && dark === '') {
					dark = declarations(inner.style)
				}
			}
		}
	}
	return { light, dark }
}

const switched = new WeakSet<Sheet>()

/** installSwitch добавляет в таблицу правила по атрибуту темы: :root[data-theme="dark"] со значениями
 * тёмного блока и :root[data-theme="Light"] — светлого. Специфичнее :root, они действуют и против
 * системы; значения — те же, что в блоках. Таблица без блоков остаётся как есть; повторно те же
 * правила не добавляются. */
export function installSwitch(sheet: Sheet): void {
	if (switched.has(sheet)) {
		return
	}
	switched.add(sheet)
	const { light, dark } = themeBlocks(sheet)
	if (light !== '') {
		sheet.insertRule(`:root[data-theme="Light"]{${light}}`, sheet.cssRules.length)
	}
	if (dark !== '') {
		sheet.insertRule(`:root[data-theme="dark"]{${dark}}`, sheet.cssRules.length)
	}
}

/** styleSheet — таблица бандла (/assets/main.css), когда она уже загружена. */
function styleSheet(): Sheet | null {
	const sheet = document.querySelector<HTMLLinkElement>('link[rel="stylesheet"][href="/assets/main.css"]')?.sheet
	if (!sheet) {
		return null
	}
	return { cssRules: sheet.cssRules as unknown as ArrayLike<SheetRule>, insertRule: sheet.insertRule.bind(sheet) }
}

let media: MediaQueryList | null = null
/** Хранилище, с которым панель работает: из startTheme (тест задаёт подмену), иначе localStorage. */
let source: Storage | null | undefined

function mediaQuery(mql?: MediaQueryList | null): MediaQueryList | null {
	if (mql !== undefined) {
		return mql
	}
	return typeof window.matchMedia === 'function' ? window.matchMedia(darkQuery) : null
}

/** startTheme применяется при старте, до первого показа страниц: строит правила переключателя в
 * таблице, восстанавливает выбор из хранилища и выставляет тему; в режиме «Как в системе» следит за
 * темой ОС, пока работает возвращённая функция остановки. Параметры — для тестов. */
export function startTheme(options: {
	storage?: Storage | null
	root?: HTMLElement
	media?: MediaQueryList | null
	sheet?: Sheet | null
} = {}): () => void {
	source = options.storage === undefined ? storage() : options.storage
	const root = options.root ?? document.documentElement
	media = mediaQuery(options.media)
	const sheet = options.sheet === undefined ? styleSheet() : options.sheet
	if (sheet) {
		installSwitch(sheet)
	}
	const choice = readChoice(source)
	theme.choice = choice
	applyTheme(themeOf(choice, media?.matches ?? false), root)
	const follow = () => {
		if (theme.choice === 'system') {
			applyTheme(themeOf('system', media?.matches ?? false), root)
		}
	}
	media?.addEventListener('change', follow)
	return () => {
		media?.removeEventListener('change', follow)
	}
}

/** chooseTheme — выбор варианта переключателем: действует сразу, сохраняется и восстанавливается при
 * следующем открытии панели. */
export function chooseTheme(choice: ThemeChoice, options: { storage?: Storage | null; root?: HTMLElement } = {}): void {
	const from = options.storage === undefined ? (source === undefined ? storage() : source) : options.storage
	theme.choice = choice
	saveChoice(choice, from)
	applyTheme(themeOf(choice, media?.matches ?? false), options.root)
}
