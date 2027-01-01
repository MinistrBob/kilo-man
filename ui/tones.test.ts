import { expect, it } from 'vitest'
import { callTone, ciTone, pillForm, stageTone, syncTone, type Tone } from './tones'

// Тон по значению — таблица 007, 3.2; форма «пилюли» по тону — 007, 3.3.
const table: [string, Tone][] = [
	['needs-human', 'warning'],
	['done', 'success'],
	['unsuccessful', 'danger'],
	// Статусы попытки apart от стадии (#251): завершённая координатором — тоже закончено; отменённая —
	// решение владельца, а не провал службы.
	['done-by-coordinator', 'success'],
	['cancelled', 'neutral'],
	['developing', 'info'],
	['waiting-pr', 'info'],
	['waiting-pr-ci', 'info'],
	['waiting-review', 'info'],
	['reviewing', 'info'],
	['rework', 'info'],
	['reviewed', 'info'],
	['target-ci', 'info'],
	['closing', 'info'],
	// Очередь и стадия вне списка — neutral.
	['', 'neutral'],
	['queue', 'neutral'],
	['some-future-stage', 'neutral'],
]

it('тон стадии по значению: тринадцать стадий и два статуса stages, пустая и неизвестная', () => {
	for (const [stage, tone] of table) {
		expect(stageTone(stage), stage).toBe(tone)
	}
	// Каждый из пятнадцати пунктов фильтра получает тон (очередь — neutral, остальные — по таблице).
	const stages = ['', 'developing', 'waiting-pr', 'waiting-pr-ci', 'waiting-review', 'reviewing', 'rework',
		'reviewed', 'needs-human', 'target-ci', 'closing', 'unsuccessful', 'cancelled', 'done', 'done-by-coordinator']
	expect(stages.map(stageTone)).toEqual(['neutral', 'info', 'info', 'info', 'info', 'info', 'info', 'info',
		'warning', 'info', 'info', 'danger', 'neutral', 'success', 'success'])
})

it('тон CI, запуска роли и сверки по значению', () => {
	expect([ciTone('success'), ciTone('pending'), ciTone('failure'), ciTone('')]).toEqual(['success', 'info', 'danger', 'neutral'])
	expect([callTone('active'), callTone('stopped'), callTone('unknown'), callTone('')]).toEqual(['info', 'neutral', 'warning', 'neutral'])
	const fresh = { Syncing: false, LastOK: '2026-12-26T10:30:00Z', Failure: null, LastKnown: false }
	expect(syncTone(fresh)).toBe('neutral')
	expect(syncTone({ ...fresh, Syncing: true, LastKnown: true })).toBe('info')
	expect(syncTone({ ...fresh, LastKnown: true })).toBe('warning')
	expect(syncTone({ ...fresh, Failure: { At: '2026-12-26T10:31:00Z', Cause: 'сеть' } })).toBe('danger')
	// Неудача важнее идущей сверки.
	expect(syncTone({ ...fresh, Syncing: true, Failure: { At: '2026-12-26T10:31:00Z', Cause: 'сеть' } })).toBe('danger')
})

it('форма «пилюли» по тону: заполненная, мягкая с рамкой и жирным текстом, контурная', () => {
	expect(pillForm('success')).toBe('filled')
	expect(pillForm('warning')).toBe('action')
	expect(pillForm('danger')).toBe('action')
	expect(pillForm('info')).toBe('outline')
	expect(pillForm('neutral')).toBe('outline')
})
