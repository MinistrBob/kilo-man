import { render } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import type { Sync } from './api'
import { failedSync, neverSync } from './fixtures'
import SyncBar from './SyncBar.svelte'

// Полоса свежести (запись 007, раздел 3, пункт 5; задача M2-54): «пилюля» состояния сверки — info идёт,
// danger не удалась, warning сведения устарели; текст времени последней успешной сверки и причина сбоя —
// прежние (запись 005).
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''
const classes = (element: Element) => element.className.trim().split(/\s+/).join(' ')
const tones = (element: HTMLElement) => [...element.querySelectorAll('.pill')].map(classes)

it('сверка идёт после одной успешной: «пилюля» info, время успеха, «пилюля» warning — сведения последние известные', () => {
	const sync: Sync = { Syncing: true, LastOK: '2026-12-26T10:30:00Z', Failure: null, LastKnown: true }
	const { container } = render(SyncBar, { sync })
	const bar = container.querySelector('p.sync') as HTMLElement
	expect(bar).not.toBeNull()
	expect(text(bar)).toBe('Идёт сверка с GitHub Последняя успешная сверка с GitHub: 2026-12-26 10:30:00 UTC ' +
		'Сведения GitHub могут быть устаревшими стадия и SHA — последние известные.')
	expect(tones(bar)).toEqual(['pill pill--outline pill--info', 'pill pill--action pill--warning'])
})

it('сверка не удалась: «пилюля» danger с причиной и временем сбоя; неудача важнее идущей сверки', () => {
	const { container } = render(SyncBar, { sync: failedSync })
	const bar = container.querySelector('p.sync') as HTMLElement
	expect(text(bar)).toBe('Сверка с GitHub не удалась GitHub недоступен: статус 503 (2026-12-26 10:29:00 UTC) ' +
		'Последняя успешная сверка с GitHub: 2026-12-26 09:30:00 UTC ' +
		'Сведения GitHub могут быть устаревшими стадия и SHA — последние известные.')
	expect(tones(bar)).toEqual(['pill pill--action pill--danger', 'pill pill--action pill--warning'])
	// Идущая сверка, как и в шаблоне Go, показывается раньше неудачи — одна «пилюля» состояния.
	const both = render(SyncBar, { sync: { ...failedSync, Syncing: true } })
	expect(tones(both.container.querySelector('p.sync') as HTMLElement)).toEqual(['pill pill--outline pill--info', 'pill pill--action pill--warning'])
	both.unmount()
})

it('успешной сверки ещё не было: «пилюли» идущей нет, текст об этом; сведения устарели', () => {
	const { container } = render(SyncBar, { sync: neverSync })
	const bar = container.querySelector('p.sync') as HTMLElement
	expect(text(bar)).toBe('Успешной сверки с GitHub ещё не было. ' +
		'Сведения GitHub могут быть устаревшими стадия и SHA — последние известные.')
	expect(tones(bar)).toEqual(['pill pill--action pill--warning'])
})

it('свежие сведения: только время последней успешной сверки, «пилюль» нет', () => {
	const { container } = render(SyncBar, { sync: { Syncing: false, LastOK: '2026-12-26T10:30:00Z', Failure: null, LastKnown: false } })
	const bar = container.querySelector('p.sync') as HTMLElement
	expect(text(bar)).toBe('Последняя успешная сверка с GitHub: 2026-12-26 10:30:00 UTC')
	expect(bar.querySelectorAll('.pill')).toHaveLength(0)
})
