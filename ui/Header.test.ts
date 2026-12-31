import { fireEvent, render, screen, within } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import Header from './Header.svelte'

// Верхнее меню (запись 006, раздел 6, пункт 5; задача M2-53): первым элементом — <header>: «kilo-man» —
// ссылка на /, меню «Проекты» с подменю «Добавить новый проект» (/projects/new), справа «Login» с
// подсказкой; без крошек, «Выйти» и имени владельца.
it('<header>: «kilo-man» — ссылка на /, меню «Проекты», «Login» с подсказкой; без крошек и выхода', () => {
	const { container } = render(Header)
	const header = container.firstElementChild as HTMLElement
	expect(header.tagName).toBe('HEADER')
	const brand = within(header).getByRole('link', { name: 'kilo-man' })
	expect(brand.getAttribute('href')).toBe('/')
	const menu = within(header).getByRole('button', { name: 'Проекты' })
	expect(menu.getAttribute('type')).toBe('button')
	expect(menu.getAttribute('aria-expanded')).toBe('false')
	// Подменю закрыто: пункта «Добавить новый проект» в дереве нет.
	expect(within(header).queryByRole('link', { name: 'Добавить новый проект' })).toBeNull()
	expect(within(header).getByText('Login').textContent?.trim()).toContain('Login')
	// Подсказка — в DOM, показывается при наведении и фокусе правилом таблицы стилей.
	expect(header.textContent).toContain('Вход и имя владельца появятся с записью о входе')
	expect(header.querySelector('nav')).toBeNull()
	expect(header.textContent).not.toContain('Выйти')
	// Переключатель темы — в верхней полосе, на каждой странице (запись 008, раздел 5, пункт 3).
	const switcher = within(header).getByRole('group', { name: 'Тема' })
	expect(header.contains(switcher)).toBe(true)
	expect(within(switcher).getAllByRole('button').map((button) => button.textContent?.trim()))
		.toEqual(['Тёмная', 'Светлая', 'Как в системе'])
})

it('меню «Проекты» раскрывается по клику и Enter; подменю — «Добавить новый проект» на /projects/new', async () => {
	render(Header)
	const menu = screen.getByRole('button', { name: 'Проекты' })
	await fireEvent.click(menu)
	expect(menu.getAttribute('aria-expanded')).toBe('true')
	const item = screen.getByRole('link', { name: 'Добавить новый проект' })
	expect(item.getAttribute('href')).toBe('/projects/new')
	// Повторный клик закрывает.
	await fireEvent.click(menu)
	expect(screen.queryByRole('link', { name: 'Добавить новый проект' })).toBeNull()
	expect(menu.getAttribute('aria-expanded')).toBe('false')
	// Enter раскрывает и закрывает.
	await fireEvent.keyDown(menu, { key: 'Enter' })
	expect(screen.getByRole('link', { name: 'Добавить новый проект' })).toBeTruthy()
	expect(menu.getAttribute('aria-expanded')).toBe('true')
	await fireEvent.keyDown(menu, { key: 'Enter' })
	expect(screen.queryByRole('link', { name: 'Добавить новый проект' })).toBeNull()
})
