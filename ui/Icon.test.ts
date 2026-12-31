import { render, screen } from '@testing-library/svelte'
import { createRawSnippet } from 'svelte'
import { expect, it } from 'vitest'
import Icon, { iconNames } from './Icon.svelte'

// Значок (запись 007, раздел 4; задача M2-53): каждый значок — svg с aria-hidden="true" и без
// доступного имени; перечень — не более 16 имён lucide.
it('значок — декоративный svg: aria-hidden="true", без роли, подписи и title; класс icon', () => {
	const { container } = render(Icon, { name: 'plus' })
	const svg = container.querySelector('svg')
	expect(svg).not.toBeNull()
	expect(svg?.getAttribute('aria-hidden')).toBe('true')
	expect(svg?.getAttribute('aria-label')).toBeNull()
	expect(svg?.getAttribute('aria-labelledby')).toBeNull()
	expect(svg?.getAttribute('role')).toBeNull()
	expect(svg?.querySelector('title')).toBeNull()
	expect(svg?.classList.contains('icon')).toBe(true)
	// Значки lucide — по одному svg на каждый; текста в значке нет.
	expect(svg?.textContent).toBe('')
	expect(screen.queryByRole('img')).toBeNull()
})

it('перечень значков панели — не более 16 имён, каждое — из списка задачи', () => {
	const allowed = ['plus', 'chevron-down', 'external-link', 'folder', 'list-todo', 'settings', 'file-text',
		'refresh-cw', 'clock', 'history', 'terminal', 'info', 'check-circle', 'alert-triangle', 'x-circle', 'minus-circle']
	expect(iconNames.length).toBeLessThanOrEqual(16)
	for (const name of iconNames) {
		expect(allowed, name).toContain(name)
	}
	// Каждый значок перечня рисуется.
	for (const name of iconNames) {
		const rendered = render(Icon, { name })
		expect(rendered.container.querySelector('svg[aria-hidden="true"]'), name).not.toBeNull()
		rendered.unmount()
	}
})
