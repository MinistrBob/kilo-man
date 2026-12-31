import { render, screen } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import NewProject from './NewProject.svelte'

// Заглушка /projects/new (задача M2-39; запись 007, раздел 5, пункт 4; прежде —
// TestTheNewProjectIsAStubThatNamesTheConnectCommand в Go): заметная панель info с прежним текстом
// M2-39 и командой connect в блоке code; формы нет.
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''

it('заглушка: заголовок «Добавление проекта», заметная панель info с командой connect и текстом о задаче M4-08; формы нет', () => {
	const { container } = render(NewProject)
	expect(document.title).toBe('kilo-man — добавление проекта')
	expect(container.querySelector('h1')?.textContent).toBe('Добавление проекта')
	const notice = container.querySelector('.notice') as HTMLElement
	expect(notice.className).toBe('card notice notice--info')
	expect(text(notice)).toContain('Создание проекта в панели пока не реализовано. Чтобы подключить ТП, подготовьте файл политики и выполните команду')
	expect(notice.querySelector('code.sample')?.textContent).toBe('kilo-man connect --db … --policy …')
	expect(text(notice)).toContain('— порядок в docs/deploy.md. Создание проекта в панели — задача M4-08.')
	expect(container.querySelector('form, input, button')).toBeNull()
	expect(screen.queryByRole('link')).toBeNull()
})
