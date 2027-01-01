// Тон состояния и форма «пилюли» (запись 007, разделы 3.2 и 3.3). Правило тона: warning — владелец
// должен что-то сделать или сведения могут обманывать; danger — закончилось без успеха или сломано;
// success — закончено; info — идёт процесс и ждать нормально; neutral — состояния нет. Стадия, которой
// таблица не знает, получает neutral — как и подпись «как хранится».

import type { Sync } from './api'

export type Tone = 'info' | 'success' | 'warning' | 'danger' | 'neutral'

/** Стадии работы и ожиданий — тон info. */
const work = new Set(['developing', 'waiting-pr', 'waiting-pr-ci', 'waiting-review', 'reviewing',
	'rework', 'reviewed', 'target-ci', 'closing'])

/** stageTone — тон по значению стадии или статуса попытки: ждёт владельца, завершена, завершена
 * координатором, без успеха, отменена, работа и ожидания; пустая стадия (очередь) и значение вне
 * списка — neutral. Статусы «отменена» и «завершено координатором» — (#251): отмена — не провал
 * службы, а решение владельца, поэтому neutral. */
export function stageTone(stage: string): Tone {
	switch (stage) {
		case 'needs-human':
			return 'warning'
		case 'done':
		case 'done-by-coordinator':
			return 'success'
		case 'unsuccessful':
			return 'danger'
		case 'cancelled':
			return 'neutral'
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

/** actsNextRound и needsRestart — пометки действия ключа настроек, как их несёт модель. */
export const ACTS_NEXT_ROUND = 'действует со следующего раунда службы'
export const NEEDS_RESTART = 'требуется перезапуск службы leader'

/** actionTone — тон «пилюли» пометки действия: перезапуск службы — warning, следующий раунд — neutral. */
export function actionTone(action: string): Tone {
	return action === NEEDS_RESTART ? 'warning' : 'neutral'
}

/** fileTone — тон «пилюли» состояния файла настроек: действителен — success, файла нет — neutral,
 * недействителен или недоступен — danger. */
export function fileTone(valid: boolean, absent: boolean): Tone {
	if (valid && !absent) {
		return 'success'
	}
	return absent ? 'neutral' : 'danger'
}
