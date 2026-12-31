// Подписи состояний и форматы времени и SHA — одна таблица панели (запись 008, раздел 3, пункт 4).
// Эталон таблицы — функции Go в cmd/kilo-man/internal/web/reader.go (StageLabel, KindLabel,
// StateLabel, CallStateLabel); тест Go (labels_test.go) читает labels.json и сверяет каждую
// запись с функциями. Значение, которого таблица не знает, показывается как хранится — как и в Go.
import raw from './labels.json'

type Table = Record<string, string>

/** Таблица подписей по имени функции Go, которой она отвечает. */
export const table: Record<'Stage' | 'Kind' | 'State' | 'CallState', Table> = raw

/** label возвращает подпись значения из таблицы или запасное — когда значения в таблице нет. */
function label(name: keyof typeof table, value: string, fallback: string): string {
	const entries = table[name]
	return Object.hasOwn(entries, value) ? entries[value] : fallback
}

/** StageLabel — стадия попытки; пустая стадия — очередь задачи без попытки. */
export function StageLabel(stage: string): string {
	return label('Stage', stage, stage)
}

/** KindLabel — вид записи истории; обычный переход и неизвестный вид — без подписи. */
export function KindLabel(kind: string): string {
	return label('Kind', kind, '')
}

/** StateLabel — состояние наблюдения обязательных проверок. */
export function StateLabel(state: string): string {
	return label('State', state, state)
}

/** CallStateLabel — состояние процесса вызова роли. */
export function CallStateLabel(state: string): string {
	return label('CallState', state, state)
}

/** Нулевое время Go — каким оно приходит из JSON: времени ещё не было. */
export const zeroTime = '0001-01-01T00:00:00Z'

const pad = (n: number) => String(n).padStart(2, '0')

/** stamp пишет время в UTC для владельца — «2006-01-02 15:04:05 UTC», как stamp в Go; нулевое
 * время — тире. Время приходит из JSON строкой RFC 3339; не разобравшееся показывается как есть. */
export function stamp(time: string): string {
	if (time === zeroTime) {
		return '—'
	}
	const at = new Date(time)
	if (Number.isNaN(at.getTime())) {
		return time
	}
	return `${at.getUTCFullYear()}-${pad(at.getUTCMonth() + 1)}-${pad(at.getUTCDate())}` +
		` ${pad(at.getUTCHours())}:${pad(at.getUTCMinutes())}:${pad(at.getUTCSeconds())} UTC`
}

/** shortSHA сокращает коммит до префикса, который показывает GitHub — первых семи знаков. */
export function shortSHA(sha: string): string {
	return sha.length > 7 ? sha.slice(0, 7) : sha
}
