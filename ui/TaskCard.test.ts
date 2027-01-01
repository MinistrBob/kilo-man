import { render, screen, within } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import type { Card } from './api'
import * as models from './fixtures'
import TaskCard from './TaskCard.svelte'

// Карточка задачи (запись 007, раздел 5, пункт 2; запись 008, задача M2-54; прежде — TestCardPage… в Go):
// заголовок «Задача #N: <название>», «пилюля» стадии с пометкой «последняя известная», причина ожидания;
// оглавление ровно <nav aria-label="Оглавление"> с #question, #resolution, #ci, #calls, #history в прежнем
// порядке только из существующих <section id>; сводка «метка — значение» с моноширинным SHA; «Вопрос
// владельцу» (warning) и «Решение по исключению» (info) — карточки с полосой 4px; CI «пилюлями»
// success/info/danger; запуски ролей таблицей; история — <ol> у вертикальной линии, виды записи — neutral
// без скобок; пустые состояния с прежними текстами; образец строки ответа — code с переносом.
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''
const classes = (element: Element) => element.className.trim().split(/\s+/).join(' ')
const head = 'bbbb000000000000000000000000000000000000'

function renderCard(card: Card) {
	const rendered = render(TaskCard, { card })
	return { container: rendered.container as HTMLElement, unmount: rendered.unmount }
}

/** props — пары «метка — значение» списка свойств. */
function props(container: HTMLElement, scope = ''): Record<string, string> {
	const entries: Record<string, string> = {}
	for (const dl of container.querySelectorAll(scope + ' dl.props')) {
		for (const dt of dl.querySelectorAll('dt')) {
			entries[text(dt)] = text(dt.nextElementSibling)
		}
	}
	return entries
}

const pill = (element: Element | null | undefined) => ({ text: text(element), class: element ? classes(element) : '' })

it('шапка: заголовок «Задача #15: …», «пилюля» стадии с пометкой «последняя известная», причина ожидания', () => {
	const { container, unmount } = renderCard(models.card)
	expect(document.title).toBe('kilo-man — задача #15')
	const header = container.querySelector('.page-header') as HTMLElement
	expect(header.querySelector('h1')?.textContent).toBe('Задача #15: ' + models.card.Title)
	// Название с разметкой — текстом, не тегом.
	expect(container.querySelector('main script, .page-header script')).toBeNull()
	const facts = header.querySelector('.facts') as HTMLElement
	const pills = [...facts.querySelectorAll('.pill')].map(pill)
	expect(pills).toEqual([
		{ text: 'Ожидание CI в PR', class: 'pill pill--outline pill--info' },
		{ text: 'последняя известная', class: 'pill pill--action pill--warning' },
	])
	expect(text(facts)).toContain('Причина: новый цикл проверок: HEAD ' + head + ' <script>alert(1)</script>')
	// Полоса свежести — под шапкой.
	expect(text(container.querySelector('.sync'))).toContain('Идёт сверка с GitHub')
	unmount()
})

it('оглавление — ровно <nav aria-label="Оглавление">: только существующие разделы, в прежнем порядке, каждый — <section id>', () => {
	const cases: [Card, string[]][] = [
		[models.card, ['#ci', '#calls', '#history']],
		[models.waiting, ['#question', '#resolution', '#ci', '#calls', '#history']],
		[models.closing, ['#question', '#resolution', '#ci', '#calls', '#history']],
		[models.ended, ['#resolution', '#ci', '#calls', '#history']],
		[models.queued, ['#ci', '#calls', '#history']],
	]
	for (const [card, wanted] of cases) {
		const { container, unmount } = renderCard(card)
		const navs = [...container.querySelectorAll('nav')]
		expect(navs, card.Title).toHaveLength(1)
		const nav = navs[0]
		expect(nav.tagName).toBe('NAV')
		expect([...nav.attributes].map((attribute) => attribute.name)).toEqual(['aria-label'])
		expect(nav.getAttribute('aria-label')).toBe('Оглавление')
		const links = [...nav.querySelectorAll('a')]
		expect(links.map((link) => link.getAttribute('href'))).toEqual(wanted)
		expect(links.map(text)).toEqual(wanted.map((id) => ({
			question: 'Вопрос владельцу', resolution: 'Решение по исключению', ci: 'CI', calls: 'Запуски ролей', history: 'История',
		})[id.slice(1)]))
		// Каждый фрагмент ведёт в раздел той же страницы; разделов столько же, сколько ссылок.
		for (const id of wanted) {
			expect(container.querySelector(`section[id="${id.slice(1)}"]`), id).not.toBeNull()
		}
		expect(container.querySelectorAll('section[id]')).toHaveLength(wanted.length)
		unmount()
	}
})

it('сводка «метка — значение»: issue ссылкой наружу, веха, SHA моноширинным с пометкой «последний известный», PR и HEAD PR', () => {
	const { container, unmount } = renderCard(models.card)
	const summary = props(container, '.card:not(.notice):not([id])')
	expect(Object.keys(summary)).toEqual(['Issue', 'Веха', 'Проверяемый SHA', 'PR', 'HEAD PR'])
	const issue = within(container).getByRole('link', { name: '#15 в GitHub' })
	expect(issue.getAttribute('href')).toBe('https://github.com/example/tp/issues/15')
	expect(issue.getAttribute('target')).toBe('_blank')
	expect(issue.getAttribute('rel')).toBe('noopener noreferrer')
	expect(summary['Веха']).toBe('M1')
	expect(summary['Проверяемый SHA']).toBe(head + ' последний известный')
	const sha = [...container.querySelectorAll('.card:not(.notice):not([id]) dd code.sha')][0] as HTMLElement
	expect(sha.className.trim()).toBe('sha')
	const lastKnown = [...container.querySelectorAll('.card dl .pill')].map(pill)
	expect(lastKnown).toEqual([{ text: 'последний известный', class: 'pill pill--action pill--warning' }])
	expect(summary['PR']).toBe('#35 в GitHub (feature/15-owner-web-panel → develop)')
	expect(summary['HEAD PR']).toBe(head)
	unmount()
})

it('после мержа: «SHA после мержа» — коммит, попавший в develop', () => {
	const { container, unmount } = renderCard(models.merged)
	const summary = props(container, '.card:not(.notice):not([id])')
	expect(summary['SHA после мержа']).toBe('dddd000000000000000000000000000000000000 — коммит, попавший в develop')
	expect(summary['PR']).toBe('#36 в GitHub (feature/14-merge-and-target-ci → develop)')
	unmount()
})

it('задача без попытки: очередь, тире вместо вехи и SHA, без PR; пустые состояния истории и запусков', () => {
	const { container, unmount } = renderCard(models.queued)
	const header = container.querySelector('.page-header') as HTMLElement
	const pills = [...header.querySelectorAll('.pill')].map(pill)
	expect(pills).toEqual([
		{ text: 'Очередь', class: 'pill pill--outline pill--neutral' },
		{ text: 'последняя известная', class: 'pill pill--action pill--warning' },
	])
	expect(text(header)).toContain('Причина: —')
	const summary = props(container, '.card:not(.notice):not([id])')
	expect(summary).toEqual({ Issue: '#18 в GitHub', Веха: '—', 'Проверяемый SHA': '—' })
	expect([...container.querySelectorAll('.empty')].map(text)).toEqual(['Наблюдений CI ещё нет.', 'Вызовов ролей ещё не было.', 'Записей истории ещё нет.'])
	expect(container.querySelectorAll('table')).toHaveLength(0)
	expect(container.querySelector('.timeline')).toBeNull()
	unmount()
})

it('«Вопрос владельцу» — заметная панель warning: обращение, причина, вопрос, решения, версия, обсуждение и образец строки ответа', () => {
	const { container, unmount } = renderCard(models.waiting)
	const section = container.querySelector('#question') as HTMLElement
	expect(section.tagName).toBe('SECTION')
	expect(section.className).toBe('card notice notice--warning')
	expect(section.querySelector('h2')?.textContent).toBe('Вопрос владельцу')
	const question = props(container, '#question')
	expect(question).toEqual({
		'Обращение': '#1 (exception)',
		'Причина': 'две правки оставили ошибку повторного импорта <script>alert(1)</script>',
		'Вопрос': 'При совпадении идентификатора обновлять существующий план или пропускать запись? <script>alert(1)</script>',
		'Возможные решения': 'approve — Продолжить; reject — Прекратить',
		'Версия объекта': head,
		'Обсуждение': 'ответить в обсуждении GitHub',
	})
	const options = [...section.querySelectorAll('dd code')].map((code) => code.textContent)
	expect(options).toEqual(['approve', 'reject', head])
	const discussion = within(section).getByRole('link', { name: 'ответить в обсуждении GitHub' })
	expect(discussion.getAttribute('href')).toBe('https://github.com/example/tp/issues/17')
	expect(discussion.getAttribute('rel')).toBe('noopener noreferrer')
	const sample = section.querySelector('code.sample') as HTMLElement
	expect(sample.textContent).toBe('kilo-man decision: 1 approve <версия объекта>')
	expect(text(section.querySelector('p'))).toBe('Ответ — комментарий в обсуждении строкой вида kilo-man decision: 1 approve <версия объекта>.')
	// Вопрос — до решения, решение — до CI.
	const ids = [...container.querySelectorAll('section[id]')].map((element) => element.id)
	expect(ids).toEqual(['question', 'resolution', 'ci', 'calls', 'history'])
	unmount()
})

it('вид close_issue: ссылка «открыть issue в GitHub», ответ — само закрытие issue, образца строки нет', () => {
	const { container, unmount } = renderCard(models.closing)
	const section = container.querySelector('#question') as HTMLElement
	expect(section.className).toBe('card notice notice--warning')
	expect(props(container, '#question')['Обращение']).toBe('#1 (close_issue)')
	expect(within(section).getByRole('link', { name: 'открыть issue в GitHub' }).getAttribute('href')).toBe('https://github.com/example/tp/issues/17')
	expect(text(section)).toContain('Ответ — само закрытие issue как выполненной от учётной записи владельца проекта или его администратора; строка решения не нужна.')
	expect(section.querySelector('code.sample')).toBeNull()
	expect(text(section)).not.toContain('Ответ — комментарий в обсуждении строкой вида')
	unmount()
})

it('ответ не принят: причина — под вопросом', () => {
	const { container, unmount } = renderCard(models.refused)
	expect(props(container, '#question')['Ответ не принят']).toBe(models.refusal17)
	unmount()
})

it('«Решение по исключению» — заметная панель info: источник решения со ссылкой и оставшиеся попытки со сроком и сбоем', () => {
	const { container, unmount } = renderCard(models.ended)
	const section = container.querySelector('#resolution') as HTMLElement
	expect(section.className).toBe('card notice notice--info')
	expect(section.querySelector('h2')?.textContent).toBe('Решение по исключению')
	expect(props(container, '#resolution')).toEqual({
		'Источник решения': 'решение КМ по правилу human.exception = false политики ТП · открыть в GitHub',
		'Оставшиеся попытки': '2 из 3 (потрачено 1); следующий повтор не раньше 2026-12-17 09:30:00 UTC; ' +
			'последний сбой: CI ' + head + ': GitHub недоступен: статус 502',
	})
	expect(within(section).getByRole('link', { name: 'открыть в GitHub' }).getAttribute('href')).toBe('https://github.com/example/tp/issues/17')
	// Попытка завершена без успеха: вопроса нет, «пилюля» стадии — danger, требующая действия.
	expect(container.querySelector('#question')).toBeNull()
	expect(pill(container.querySelector('.page-header .pill'))).toEqual({ text: 'Завершена без успеха', class: 'pill pill--action pill--danger' })
	unmount()
})

it('пока попытка ждёт владельца, источник решения — ожидание с версией политики; без попыток повтора строки счёта нет', () => {
	const { container, unmount } = renderCard(models.waiting)
	expect(props(container, '#resolution')).toEqual({
		'Источник решения': 'ожидание решения владельца: обращение #1, политика policy-1 · открыть в GitHub',
	})
	unmount()
})

it('статус попытки apart от стадии (#251): отменённая задача — «Отменена» neutral, завершённая координатором — «Завершено координатором» success', () => {
	const issue = 'https://github.com/example/tp/issues/17'
	// Задача отменена владельцем: стадия та же, что у попытки без успеха, а «пилюля» — своя.
	const cancelled = renderCard({ ...models.ended, Stage: 'unsuccessful', Status: 'cancelled',
		Reason: 'задача отменена: issue #17 закрыта как отменённая (not planned) вне службы; PR #37 не слит',
		Attempts: null, Resolution: { Source: 'задача отменена — issue закрыта как отменённая (not planned) вне службы; попытку завершил КМ', Link: issue } })
	expect(pill(cancelled.container.querySelector('.page-header .pill')))
		.toEqual({ text: 'Отменена', class: 'pill pill--outline pill--neutral' })
	expect(props(cancelled.container, '#resolution')['Источник решения'])
		.toBe('задача отменена — issue закрыта как отменённая (not planned) вне службы; попытку завершил КМ · открыть в GitHub')
	cancelled.unmount()
	// Координатор влил PR и закрыл issue сам: попытка done со своим статусом.
	const completed = renderCard({ ...models.card, Stage: 'done', Status: 'done-by-coordinator', MergeSHA: 'dddd0000',
		Reason: 'завершено координатором: PR #35 слит вне службы с HEAD ' + head + ' (коммит dddd0000)' })
	expect(pill(completed.container.querySelector('.page-header .pill')))
		.toEqual({ text: 'Завершено координатором', class: 'pill pill--filled pill--success' })
	completed.unmount()
	// Попытка, завершённая службой, показывает стадию: Status совпадает со Stage.
	const done = renderCard({ ...models.card, Stage: 'done', Status: 'done', Reason: 'CI целевой ветки успешен' })
	expect(pill(done.container.querySelector('.page-header .pill'))).toEqual({ text: 'Завершено', class: 'pill pill--filled pill--success' })
	done.unmount()
})

it('CI: наблюдение «пилюлей» состояния, проверки — «пилюлями» success/info/danger, ссылки на проверки коммита и задание', () => {
	const { container, unmount } = renderCard(models.card)
	const ci = container.querySelector('#ci') as HTMLElement
	expect(ci.querySelector('h2')?.textContent).toBe('CI')
	expect(text(ci.querySelector('.observation'))).toBe('Ожидание CI в PR: ' + head + ' — идёт или не запущен (наблюдение 2026-12-26 10:15:00 UTC) · проверки коммита в GitHub')
	expect(ci.querySelector('.observation code.sha')?.textContent).toBe(head)
	expect(within(ci).getByRole('link', { name: 'проверки коммита в GitHub' }).getAttribute('href'))
		.toBe('https://github.com/example/tp/commit/' + head + '/checks')
	const checks = [...ci.querySelectorAll('.checks li')]
	expect(checks.map(text)).toEqual(['check: идёт или не запущен', 'lint: успешен · задание CI'])
	expect([...ci.querySelectorAll('.checks .pill')].map(pill)).toEqual([
		{ text: 'идёт или не запущен', class: 'pill pill--outline pill--info' },
		{ text: 'успешен', class: 'pill pill--filled pill--success' },
	])
	expect(classes(ci.querySelector('.observation .pill') as HTMLElement)).toBe('pill pill--outline pill--info')
	expect(within(ci).getByRole('link', { name: 'задание CI' }).getAttribute('href')).toBe(models.card.Checks[0].Checks[1].URL)
	unmount()
	// После мержа — ожидание CI в целевой ветке на коммите мержа.
	const merged = renderCard(models.merged)
	expect(text(merged.container.querySelector('#ci .observation'))).toBe('Ожидание CI в целевой ветке develop: ' +
		'dddd000000000000000000000000000000000000 — идёт или не запущен (наблюдение 2026-12-26 10:16:00 UTC) · проверки коммита в GitHub')
	merged.unmount()
})

it('CI не прошёл — «пилюля» danger', () => {
	const failed: Card = { ...models.card, Checks: [{ ...models.card.Checks[0], State: 'failure',
		Checks: [{ Name: 'check', State: 'failure', URL: '' }] }] }
	const { container, unmount } = renderCard(failed)
	const pills = [...container.querySelectorAll('#ci .pill')].map(pill)
	expect(pills).toEqual([
		{ text: 'не прошёл', class: 'pill pill--action pill--danger' },
		{ text: 'не прошёл', class: 'pill pill--action pill--danger' },
	])
	unmount()
})

it('запуски ролей — таблицей: линия состояния тона запуска, «пилюля» состояния, начало и конец', () => {
	const { container, unmount } = renderCard(models.card)
	const calls = container.querySelector('#calls') as HTMLElement
	expect(calls.querySelector('h2')?.textContent).toBe('Запуски ролей')
	expect([...calls.querySelectorAll('th')].map(text)).toEqual(['Роль', 'Состояние', 'Начало', 'Конец'])
	const rows = [...calls.querySelectorAll('tbody tr')]
	expect(rows.map((row) => row.className)).toEqual(['line line--neutral', 'line line--info'])
	expect([...rows[0].querySelectorAll('td')].map(text)).toEqual(['developer', 'остановлен', '2026-12-26 10:08:00 UTC', '2026-12-26 10:10:00 UTC'])
	expect([...rows[1].querySelectorAll('td')].map(text)).toEqual(['reviewer', 'работает', '2026-12-26 10:20:00 UTC', '—'])
	expect([...calls.querySelectorAll('.pill')].map(pill)).toEqual([
		{ text: 'остановлен', class: 'pill pill--outline pill--neutral' },
		{ text: 'работает', class: 'pill pill--outline pill--info' },
	])
	unmount()
})

it('история — <ol> у вертикальной линии: время, «пилюля» стадии, вид записи neutral без скобок, причина, SHA короткий, роль; таблицы нет', () => {
	const { container, unmount } = renderCard(models.ended)
	const history = container.querySelector('#history') as HTMLElement
	expect(history.querySelector('h2')?.textContent).toBe('История')
	expect(history.querySelector('table')).toBeNull()
	const list = history.querySelector('ol.timeline') as HTMLOListElement
	expect(list).not.toBeNull()
	const entries = [...list.querySelectorAll('li')]
	expect(entries).toHaveLength(3)
	expect(text(entries[0])).toBe('2026-12-26 10:18:00 UTC Ожидание решения владельца две правки оставили ошибку повторного импорта <script>alert(1)</script> bbbb000 developer')
	// Вид записи — «пилюля» neutral без скобок: «На ревью» и «решение владельца» рядом, не «(решение владельца)».
	expect(text(entries[1])).toBe('2026-12-26 10:20:00 UTC На ревью решение владельца решение MinistrBob: продолжить работу над задачей bbbb000 developer')
	expect([...entries[1].querySelectorAll('.pill')].map(pill)).toEqual([
		{ text: 'На ревью', class: 'pill pill--outline pill--info' },
		{ text: 'решение владельца', class: 'pill pill--outline pill--neutral' },
	])
	// Ни одна «пилюля» вида записи не несёт скобок.
	for (const element of history.querySelectorAll('.pill')) {
		expect(text(element)).not.toMatch(/[()]/)
	}
	expect(entries[0].querySelector('code.sha')?.textContent).toBe('bbbb000')
	// Прежние строки истории сохраняются: прерывание и продолжение — на карточке задачи 15.
	unmount()
	const plain = renderCard(models.card)
	const events = [...plain.container.querySelectorAll('#history .timeline li')]
	expect(events.map((entry) => [...entry.querySelectorAll('.pill')].map(text))).toEqual([
		['Выполнение', 'прерывание'], ['Выполнение', 'продолжение'], ['Ожидание CI в PR'],
	])
	expect(events.map((entry) => text(entry.querySelector('.timeline-reason')))).toEqual([
		'вызов доработки 1 developer прерван перезапуском КМ', 'доработка 1 продолжена, HEAD PR не изменился', models.card.Reason,
	])
	expect(events[2].querySelector('code.sha')?.textContent).toBe('bbbb000')
	plain.unmount()
})

it('«пилюля» всегда с текстом, форма — по тону; значки декоративны; ссылки наружу — в новом окне', () => {
	const { container, unmount } = renderCard(models.waiting)
	for (const element of container.querySelectorAll('.pill')) {
		expect(text(element)).not.toBe('')
		const tone = ['info', 'success', 'warning', 'danger', 'neutral'].find((name) => element.classList.contains(`pill--${name}`))
		const form = ['filled', 'action', 'outline'].find((name) => element.classList.contains(`pill--${name}`))
		expect(form, element.className).toBe(tone === 'success' ? 'filled' : tone === 'warning' || tone === 'danger' ? 'action' : 'outline')
	}
	for (const icon of container.querySelectorAll('svg')) {
		expect(icon.getAttribute('aria-hidden')).toBe('true')
	}
	for (const link of container.querySelectorAll('a.external')) {
		expect(link.getAttribute('target'), link.outerHTML).toBe('_blank')
		expect(link.getAttribute('rel'), link.outerHTML).toBe('noopener noreferrer')
	}
	// Ссылки оглавления — той же страницы, не наружу.
	for (const link of container.querySelectorAll('nav a')) {
		expect(link.getAttribute('href')?.startsWith('#')).toBe(true)
	}
	expect(screen.queryByRole('img')).toBeNull()
	expect(text(container)).toContain('Решения владелец фиксирует в GitHub: панель только показывает сохранённое состояние.')
	unmount()
})
