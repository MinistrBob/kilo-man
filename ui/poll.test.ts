import { afterEach, expect, it, vi } from 'vitest'
import { poll, refreshMs } from './poll'

// Перечитывание (запись 008, раздел 3, пункт 5): модель читается сразу, далее не реже раза в 20 секунд,
// пока вкладка видима; скрытая вкладка не опрашивается, при возврате чтение сразу и отсчёт заново;
// остановка снимает и таймер, и слушатель. Часы поддельные: интервалы идут вперёд на 20 секунд.

/** Tab — вкладка теста с управляемой видимостью: set имитирует уход и возврат. */
interface Tab {
	visibilityState: DocumentVisibilityState
	listeners: (() => void)[]
	addEventListener(type: 'visibilitychange', listener: () => void): void
	removeEventListener(type: 'visibilitychange', listener: () => void): void
	set(state: DocumentVisibilityState): void
}

function page(initial: DocumentVisibilityState = 'visible'): Tab {
	const listeners: (() => void)[] = []
	const tab: Tab = {
		listeners,
		visibilityState: initial,
		addEventListener(_type, listener) {
			listeners.push(listener)
		},
		removeEventListener(_type, listener) {
			const at = listeners.indexOf(listener)
			if (at >= 0) {
				listeners.splice(at, 1)
			}
		},
		set(state) {
			tab.visibilityState = state
			for (const listener of [...listeners]) {
				listener()
			}
		},
	}
	return tab
}

afterEach(() => {
	vi.useRealTimers()
})

it('читает сразу и далее каждые 20 секунд, пока вкладка видима', async () => {
	vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
	const read = vi.fn(async () => {})
	const stop = poll(read, refreshMs, page())
	expect(read).toHaveBeenCalledTimes(1)
	await vi.advanceTimersByTimeAsync(refreshMs)
	expect(read).toHaveBeenCalledTimes(2)
	await vi.advanceTimersByTimeAsync(refreshMs)
	expect(read).toHaveBeenCalledTimes(3)
	// Не чаще: половина интервала чтения не добавляет.
	await vi.advanceTimersByTimeAsync(refreshMs / 2)
	expect(read).toHaveBeenCalledTimes(3)
	stop()
	await vi.advanceTimersByTimeAsync(refreshMs * 2)
	expect(read).toHaveBeenCalledTimes(3)
})

it('скрытая вкладка не опрашивается; при возврате чтение сразу и отсчёт заново', async () => {
	vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
	const read = vi.fn(async () => {})
	const tab = page()
	const stop = poll(read, refreshMs, tab)
	expect(read).toHaveBeenCalledTimes(1)
	// Уход со вкладки: опрос останавливается.
	tab.set('hidden')
	await vi.advanceTimersByTimeAsync(refreshMs * 3)
	expect(read).toHaveBeenCalledTimes(1)
	// Возврат: чтение сразу, далее — через 20 секунд от возврата, а не от прежнего отсчёта.
	tab.set('visible')
	expect(read).toHaveBeenCalledTimes(2)
	await vi.advanceTimersByTimeAsync(refreshMs / 2)
	expect(read).toHaveBeenCalledTimes(2)
	await vi.advanceTimersByTimeAsync(refreshMs / 2)
	expect(read).toHaveBeenCalledTimes(3)
	stop()
})

it('страница, открытая в скрытой вкладке, читается один раз и не опрашивается до возврата', async () => {
	vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
	const read = vi.fn(async () => {})
	const tab = page('hidden')
	const stop = poll(read, refreshMs, tab)
	expect(read).toHaveBeenCalledTimes(1)
	await vi.advanceTimersByTimeAsync(refreshMs * 2)
	expect(read).toHaveBeenCalledTimes(1)
	tab.set('visible')
	expect(read).toHaveBeenCalledTimes(2)
	stop()
})

it('остановка снимает слушатель: после неё возврат на вкладку ничего не читает', () => {
	vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
	const read = vi.fn(async () => {})
	const tab = page()
	const stop = poll(read, refreshMs, tab)
	expect(tab.listeners).toHaveLength(1)
	stop()
	expect(tab.listeners).toHaveLength(0)
	tab.set('hidden')
	tab.set('visible')
	expect(read).toHaveBeenCalledTimes(1)
})
