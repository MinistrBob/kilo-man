// Тон состояния и форма «пилюли» (запись 007, разделы 3.2 и 3.3). Правило тона: warning — владелец
// должен что-то сделать или сведения могут обманывать; danger — закончилось без успеха или сломано;
// success — закончено; info — идёт процесс и ждать нормально; neutral — состояния нет. Стадия, которой
// таблица не знает, получает neutral — как и подпись «как хранится».

import type { Sync } from './api'

export type Tone = 'info' | 'success' | 'warning' | 'danger' | 'neutral'

/** Стадии работы и ожиданий — тон info. */
const work = new Set(['developing', 'waiting-pr', 'waiting-pr-ci', 'waiting-review', 'reviewing',
	'rework', 'reviewed', 'target-ci', 'closing'])

/** stageTone — тон по значению стадии: ждёт владельца, завершена, без успеха, работа и ожидания;
 * пустая стадия (очередь) и значение вне списка — neutral. */
export function stageTone(stage: string): Tone {
	switch (stage) {
		case 'needs-human':
			return 'warning'
		case 'done':
			return 'success'
		case 'unsuccessful':
			return 'danger'
		case '':
			return 'neutral'
	}
	return work.has(stage) ? 'info' : 'neutral'
}

/** ciTone — тон состояния наблюдения проверок: успешен, идёт или не запущен, не прошёл. */
export function ciTone(state: string): Tone {
	switch (state) {
		case 'success':
			return 'success'
		case 'pending':
			return 'info'
		case 'failure':
			return 'danger'
	}
	return 'neutral'
}

/** callTone — тон состояния вызова роли: работает, остановлен, состояние неизвестно. */
export function callTone(state: string): Tone {
	switch (state) {
		case 'active':
			return 'info'
		case 'stopped':
			return 'neutral'
		case 'unknown':
			return 'warning'
	}
	return 'neutral'
}

/** syncTone — тон сверки с GitHub: не удалась или прервана (danger) важнее идущей (info); сведения
 * последние известные без идущей сверки — устарели (warning); иначе neutral. */
export function syncTone(sync: Sync): Tone {
	if (sync.Failure) {
		return 'danger'
	}
	if (sync.Syncing) {
		return 'info'
	}
	return sync.LastKnown ? 'warning' : 'neutral'
}

/** Форма «пилюли» по тону (007, 3.3): заполненная — мягкий фон тона с текстом; требующая действия —
 * мягкий фон, рамка цветом тона и жирный текст; контурная — прозрачный фон, рамка и текст цветом тона. */
export type PillForm = 'filled' | 'action' | 'outline'

export function pillForm(tone: Tone): PillForm {
	switch (tone) {
		case 'success':
			return 'filled'
		case 'warning':
		case 'danger':
			return 'action'
	}
	return 'outline'
}
