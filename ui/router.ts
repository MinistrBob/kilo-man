// Переходы приложения по History API (запись 008, раздел 3, пункт 7): адрес меняется без перезагрузки
// документа, путь и параметры читаются из location при старте и при событиях истории. Ссылки остаются
// <a href> — закладки и открытие в новой вкладке работают; клик по ссылке того же origin перехватывает
// followLink, остальные браузер открывает сам.

/** Относительный адрес того же документа: путь, параметры и фрагмент. */
export function addressOf(href: string, base: string): string {
	const url = new URL(href, base)
	return url.pathname + url.search + url.hash
}

/** Перехвачен ли клик: ссылка того же origin без клавиш-модификаторов, не «в новой вкладке», не
 * скачивание и не переход к фрагменту той же страницы — его выполняет сам браузер (прокрутка к разделу). */
export function intercepted(link: HTMLAnchorElement, base: string, event: MouseEvent): boolean {
	if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) {
		return false
	}
	if (link.target && link.target !== '_self') {
		return false
	}
	const href = link.getAttribute('href')
	if (href === null || link.hasAttribute('download')) {
		return false
	}
	const url = new URL(href, base)
	if (url.origin !== new URL(base).origin) {
		return false
	}
	const here = new URL(base)
	return url.pathname !== here.pathname || url.search !== here.search
}

/** navigate меняет адрес через History API без перезагрузки; replace — заменить текущую запись истории,
 * как перенаправление 308 сервера. Возвращает относительный адрес, по которому открылась страница. */
export function navigate(href: string, { replace = false, base = location.href }: { replace?: boolean; base?: string } = {}): string {
	const address = addressOf(href, base)
	history[replace ? 'replaceState' : 'pushState']({}, '', address)
	return address
}

/** followLink — обработчик клика по документу: находит ссылку под курсором и, если клик перехвачен,
 * отменяет действие браузера и меняет адрес; возвращает адрес перехода или пустую строку. */
export function followLink(event: MouseEvent): string {
	const target = event.target
	if (!(target instanceof Element)) {
		return ''
	}
	const link = target.closest('a[href]')
	if (!(link instanceof HTMLAnchorElement) || !intercepted(link, location.href, event)) {
		return ''
	}
	event.preventDefault()
	return navigate(link.href)
}
