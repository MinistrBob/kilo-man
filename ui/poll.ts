// Перечитывание модели (запись 008, раздел 3, пункт 5; «Решения» — перечитывание): <meta http-equiv="refresh">
// ушёл, модель открытой страницы приложение читает тем же запросом, что и первый показ, — не реже раза в
// refreshMs, пока вкладка видима, и сразу при возврате на неё (visibilitychange); скрытая вкладка не
// опрашивается. Требование ТЗ «изменение видно в течение 30 секунд после сохранения» сохраняется.
// Данные заменяются в компонентах на месте — положение прокрутки, раскрытое подменю и ввод не теряются:
// страницы обновляют props, не пересоздаваясь (App.svelte).

/** Перерыв между чтениями: 20 секунд — как прежнее автообновление страницы. */
export const refreshMs = 20_000

/** Страница, как её видит опрос: видима ли вкладка и событие о смене. Удовлетворяет Document. */
export interface VisiblePage {
	readonly visibilityState: DocumentVisibilityState
	addEventListener(type: 'visibilitychange', listener: () => void): void
	removeEventListener(type: 'visibilitychange', listener: () => void): void
}

/** poll читает модель вызовом read сейчас и далее каждые period мс, пока вкладка видима; при возврате на
 * вкладку читает сразу и начинает отсчёт заново. Возвращает функцию остановки — её возвращают из effect
 * как очистку, тогда при переходе на другую страницу прежний опрос останавливается. */
export function poll(read: () => unknown, period: number = refreshMs, page: VisiblePage = document): () => void {
	let timer: ReturnType<typeof setInterval> | undefined
	const stop = () => {
		clearInterval(timer)
		timer = undefined
	}
	const start = () => {
		if (timer === undefined) {
			timer = setInterval(() => void read(), period)
		}
	}
	const onVisibility = () => {
		stop()
		if (page.visibilityState === 'visible') {
			void read()
			start()
		}
	}
	page.addEventListener('visibilitychange', onVisibility)
	void read()
	if (page.visibilityState === 'visible') {
		start()
	}
	return () => {
		stop()
		page.removeEventListener('visibilitychange', onVisibility)
	}
}
