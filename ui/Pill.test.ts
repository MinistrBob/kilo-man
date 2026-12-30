import { render } from '@testing-library/svelte'
import { createRawSnippet } from 'svelte'
import { expect, it } from 'vitest'
import Pill from './Pill.svelte'
import { pillForm, stageTone, type Tone } from './tones'

// «Пилюля» (запись 007, разделы 3.2 и 3.3; задача M2-53): форма — по тону: заполненная (success), мягкая
// с рамкой и жирным текстом (warning, danger), контурная (info, neutral); всегда с текстом; тон — по
// таблице tones.ts, неизвестная стадия — neutral контурная; значок тона — декоративный.
const text = (value: string) => createRawSnippet(() => ({ render: () => value }))

function pill(tone: Tone, label = 'Состояние', icon: boolean | undefined = undefined) {
	const rendered = render(Pill, { tone, icon, children: text(label) })
	const element = rendered.container.firstElementChild as HTMLElement
	return { element, unmount: rendered.unmount }
}

it('форма по тону: заполненная, мягкая с рамкой и жирным текстом, контурная', () => {
	const cases: [Tone, string][] = [['success', 'pill--filled'], ['warning', 'pill--action'], ['danger', 'pill--action'],
		['info', 'pill--outline'], ['neutral', 'pill--outline']]
	for (const [tone, form] of cases) {
		const { element, unmount } = pill(tone)
		expect(element.classList.contains('pill'), tone).toBe(true)
		expect(element.classList.contains(`pill--${tone}`), tone).toBe(true)
		expect([...element.classList].filter((name) => /^pill--(filled|action|outline)$/.test(name)), tone).toEqual([form])
		unmount()
	}
	expect([pillForm('success'), pillForm('warning'), pillForm('info')]).toEqual(['filled', 'action', 'outline'])
})

it('всегда с текстом; значок тона — декоративный svg, с icon={false} его нет', () => {
	const { element } = pill('warning', 'Ожидание решения владельца')
	expect(element.textContent?.trim()).toBe('Ожидание решения владельца')
	const icon = element.querySelector('svg')
	expect(icon?.getAttribute('aria-hidden')).toBe('true')
	const plain = pill('neutral', '5', false)
	expect(plain.element.textContent?.trim()).toBe('5')
	expect(plain.element.querySelector('svg')).toBeNull()
})

it('тон по значению стадии: needs-human — warning (действие), done — success, неизвестная — neutral контурная', () => {
	const byStage = (stage: string) => pill(stageTone(stage)).element.className
	expect(byStage('needs-human')).toContain('pill--warning')
	expect(byStage('needs-human')).toContain('pill--action')
	expect(byStage('done')).toContain('pill--success')
	expect(byStage('done')).toContain('pill--filled')
	expect(byStage('unsuccessful')).toContain('pill--danger')
	expect(byStage('developing')).toContain('pill--info')
	expect(byStage('some-future-stage')).toContain('pill--neutral')
	expect(byStage('some-future-stage')).toContain('pill--outline')
})
