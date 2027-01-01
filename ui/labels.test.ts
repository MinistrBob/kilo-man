import { expect, it } from 'vitest'
import { CallStateLabel, KindLabel, StageLabel, StateLabel, shortSHA, stamp, table } from './labels'

// Подписи состояний — таблица labels.ts, эталон — функции Go в reader.go (тест Go labels_test.go
// сверяет каждую запись labels.json с функцией); здесь — поведение функций по таблице и форматы
// времени и SHA (запись 008, раздел 3, пункт 4).
it('StageLabel: пустая стадия — «Очередь», тринадцать стадий и два статуса попытки — по таблице, неизвестная — как хранится', () => {
	expect(table.Stage).toEqual({
		'': 'Очередь',
		developing: 'Выполнение',
		'waiting-pr': 'Ожидание PR',
		'waiting-pr-ci': 'Ожидание CI в PR',
		'waiting-review': 'Ожидание ревью',
		reviewing: 'На ревью',
		rework: 'Доработка',
		reviewed: 'Ревью пройдено, ожидание мержа',
		'needs-human': 'Ожидание решения владельца',
		'target-ci': 'Ожидание CI в целевой ветке',
		closing: 'Ожидание закрытия issue',
		unsuccessful: 'Завершена без успеха',
		// Статусы попытки apart от стадии (#251): отменённая задача и завершённая координатором.
		cancelled: 'Отменена',
		done: 'Завершено',
		'done-by-coordinator': 'Завершено координатором',
	})
	expect(StageLabel('')).toBe('Очередь')
	expect(StageLabel('needs-human')).toBe('Ожидание решения владельца')
	expect(StageLabel('some-future-stage')).toBe('some-future-stage')
	// Имя, совпадающее со свойством прототипа, — не подпись.
	expect(StageLabel('toString')).toBe('toString')
})

it('KindLabel, StateLabel, CallStateLabel — по таблице; неизвестное значение — как в Go', () => {
	expect(table.Kind).toEqual({ interrupt: 'прерывание', resume: 'продолжение', decision: 'решение владельца' })
	expect(table.State).toEqual({ success: 'успешен', pending: 'идёт или не запущен', failure: 'не прошёл' })
	expect(table.CallState).toEqual({ active: 'работает', stopped: 'остановлен', unknown: 'состояние неизвестно' })
	expect(KindLabel('interrupt')).toBe('прерывание')
	expect(KindLabel('')).toBe('')
	expect(KindLabel('unknown-kind')).toBe('')
	expect(StateLabel('pending')).toBe('идёт или не запущен')
	expect(StateLabel('error')).toBe('error')
	expect(CallStateLabel('unknown')).toBe('состояние неизвестно')
	expect(CallStateLabel('paused')).toBe('paused')
})

it('время — «2006-01-02 15:04:05 UTC», нулевое — «—»; короткий SHA — 7 знаков', () => {
	expect(stamp('2026-12-26T10:04:05Z')).toBe('2026-12-26 10:04:05 UTC')
	// Часовой пояс и доли секунды RFC 3339Nano из JSON уходят: время пишется в UTC.
	expect(stamp('2026-12-26T13:04:05.123456789+03:00')).toBe('2026-12-26 10:04:05 UTC')
	expect(stamp('2026-01-01T23:59:59.5Z')).toBe('2026-01-01 23:59:59 UTC')
	expect(stamp('0001-01-01T00:00:00Z')).toBe('—')
	expect(shortSHA('bbbb000000000000000000000000000000000000')).toBe('bbbb000')
	expect(shortSHA('cccc0000')).toBe('cccc000')
	expect(shortSHA('abc')).toBe('abc')
})
