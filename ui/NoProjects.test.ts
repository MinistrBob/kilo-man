import { render, screen } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import NoProjects from './NoProjects.svelte'

// Страница «Проекты не зарегистрированы» (запись 006, раздел 7; запись 008, раздел 3, пункт 8; прежде —
// TestHomeLeadsToTheTasksWithoutAProjectOrSaysNoProjectIsRegistered в Go): рисуется приложением по
// tree.json, когда нет ни проекта, ни задачи без проекта; текст о команде connect и ссылка «Добавить
// новый проект» — прежние.
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''

it('«Проекты не зарегистрированы»: заголовок, заметная панель info с текстом о connect и ссылкой «Добавить новый проект»', () => {
	const { container } = render(NoProjects)
	expect(document.title).toBe('kilo-man — проекты не зарегистрированы')
	expect(container.querySelector('h1')?.textContent).toBe('Проекты не зарегистрированы')
	const notice = container.querySelector('.notice') as HTMLElement
	expect(notice.className).toBe('card notice notice--info')
	expect(text(notice)).toContain('Панель показывает задачи целевых проектов, подключённых к координатору. Чтобы подключить проект, подготовьте файл его политики и выполните команду')
	expect(notice.querySelector('code.sample')?.textContent).toBe('kilo-man connect --db … --policy …')
	const add = screen.getByRole('link', { name: 'Добавить новый проект' })
	expect(add.getAttribute('href')).toBe('/projects/new')
	expect(notice.contains(add)).toBe(true)
})
