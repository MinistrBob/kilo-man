import { render, screen, within } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import { cardCrumbs } from './addresses'
import * as models from './fixtures'
import Crumbs from './Crumbs.svelte'

// Хлебные крошки (запись 005, раздел 4; запись 006, раздел 7, пункт 7; задача M2-53): на фикстуре Card —
// «Задачи › #<номер> <название>», «Задачи» — ссылка на задачи проекта задачи (запись 006, 3.3 и 7.7),
// название — текстом (разметка из модели не исполняется).
const text = (element: Element) => element.textContent?.replace(/\s+/g, ' ').trim() ?? ''

it('крошки карточки: <nav aria-label="Хлебные крошки">, «Задачи › #15 <название>», «Задачи» — на задачи проекта', () => {
	const { container } = render(Crumbs, { crumbs: cardCrumbs(models.card, models.tree) })
	const nav = screen.getByRole('navigation', { name: 'Хлебные крошки' })
	expect(container.querySelector('nav')?.firstElementChild?.tagName).toBe('P')
	expect(text(nav)).toBe('Задачи › #15 ' + models.card.Title)
	const tasks = within(nav).getByRole('link', { name: 'Задачи' })
	expect(tasks.getAttribute('href')).toBe('/projects/example/tp/tasks')
	const current = nav.querySelector('.current')
	expect(current?.textContent).toBe(`#15 ${models.card.Title}`)
	// Разметка из названия — текст, не элемент.
	expect(nav.querySelector('script')).toBeNull()
})

it('без крошек навигации нет', () => {
	const { container } = render(Crumbs, { crumbs: [] })
	expect(container.querySelector('nav')).toBeNull()
})
