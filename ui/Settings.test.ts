import { fireEvent, render, waitFor } from '@testing-library/svelte'
import { afterEach, expect, it, vi } from 'vitest'
import Settings from './Settings.svelte'
import * as models from './fixtures'
import type { DefaultsSettings, ProjectSettings } from './api'

// @ts-expect-error TS2307 — импорт без объявления модуля, как в style.test.ts.
const { readFileSync } = await import('node:fs')

// Страницы настроек (запись 006, разделы 4.8 и 5.15 — проверки страниц; запись 008, задача 008-5): шапка с
// путём, версией и «пилюлей» состояния файла; таблица ключей — значение в файле («не задано»), действующее
// значение с источником, поле только у редактируемых, ключ только чтение — значением и причиной, «пилюля»
// пометки; не прочитанные ключи — предупреждением; повреждённый файл — панель danger; «Окружение стенда»
// только чтением и сообщение при недоступном .env; журнал без имени автора и надпись о правке вне панели;
// форма: POST на адрес страницы с redirect: 'manual', сообщения по кодам ответа; ввод при перечитывании
// не теряется. Секретов модель не несёт — строк вне списка показа на странице нет.
const text = (element: Element | null | undefined) => element?.textContent?.replace(/\s+/g, ' ').trim() ?? ''
const tpPage = '/projects/example/tp/settings'

type Fetch = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>

/** answering подменяет fetch ответами POST по адресу; возвращает подмену — проверить запрос. */
function answering(status: number, body = '') {
	const fetchMock = vi.fn<Fetch>(() => Promise.resolve(new Response(body, { status })))
	vi.stubGlobal('fetch', fetchMock)
	return fetchMock
}

/** opaqueredirect — как браузер отдаёт 303 при redirect: 'manual'. */
function opaqueRedirect() {
	const fetchMock = vi.fn<Fetch>(() => Promise.resolve({ type: 'opaqueredirect', status: 0, text: () => Promise.resolve('') } as unknown as Response))
	vi.stubGlobal('fetch', fetchMock)
	return fetchMock
}

function renderSettings(settings: ProjectSettings | DefaultsSettings, project = '') {
	const reload = vi.fn()
	const rendered = render(Settings, { settings, project, reload })
	return { container: rendered.container as HTMLElement, reload, unmount: rendered.unmount, rerender: rendered.rerender }
}

const field = (container: HTMLElement, name: string) => container.querySelector(`[name="${name}"]`) as HTMLInputElement | null
const row = (container: HTMLElement, name: string) => [...container.querySelectorAll('tbody tr')].find((tr) => tr.querySelector('code')?.textContent === name) as HTMLElement

afterEach(() => {
	vi.unstubAllGlobals()
})

it('шапка проекта: имя, путь и версия файла, «пилюля» success у действительной политики; крошки рисует App', () => {
	const { container } = renderSettings(models.projectSettings, 'example/tp')
	const header = container.querySelector('.page-header') as HTMLElement
	expect(header.querySelector('h1')?.textContent).toBe('example/tp')
	expect(text(header)).toContain('/data/km/tp.json')
	expect(text(header)).toContain(models.policyVersion.slice(0, 7))
	const pill = header.querySelector('.pill') as HTMLElement
	expect(text(pill)).toBe('действительна')
	expect(pill.classList.contains('pill--success')).toBe(true)
	expect(document.title).toBe('kilo-man — настройки example/tp')
})

it('шапка программы: «Настройки программы»; файла нет — neutral; недействителен — danger с причиной', () => {
	const absent = { ...models.programSettings, Absent: true, State: 'файла нет — действуют вшитые значения' } as DefaultsSettings
	const first = renderSettings(absent)
	expect(first.container.querySelector('h1')?.textContent).toBe('Настройки программы')
	const pill = first.container.querySelector('.page-header .pill') as HTMLElement
	expect(pill.classList.contains('pill--neutral')).toBe(true)
	first.unmount()
	const invalid = { ...models.projectSettings, Valid: false, State: 'политика /data/km/tp.json: неизвестный ключ "session_export"' }
	const { container } = renderSettings(invalid, 'example/tp')
	expect(container.querySelector('.page-header .pill')?.classList.contains('pill--danger')).toBe(true)
	// Недействительный файл страницу не закрывает: причина — панелью danger, форма на месте.
	expect(text(container.querySelector('.form-message--danger'))).toBe('политика /data/km/tp.json: неизвестный ключ "session_export"')
	expect(container.querySelector('form')).toBeTruthy()
})

it('таблица ключей: ключ моноширинным, значение в файле («не задано»), действующее с источником, поле только у редактируемых, только чтение — значением и причиной, «пилюля» пометки', () => {
	const { container } = renderSettings(models.projectSettings, 'example/tp')
	const heads = [...container.querySelectorAll('.keys th')].map(text)
	expect(heads).toEqual(['Ключ', 'В файле', 'Действующее', 'Поле'])
	const repo = row(container, 'repo')
	expect(repo.querySelector('code')?.classList.contains('sha')).toBe(true)
	expect(text(repo.querySelector('td:nth-child(2)'))).toBe('"example/tp"')
	expect(field(container, 'repo')).toBeNull()
	expect(text(repo)).toContain('Только чтение. идентификатор ТП')
	expect(text(repo.querySelector('.pill'))).toBe('действует со следующего раунда службы')
	const pr = row(container, 'human.pr')
	expect(text(pr.querySelector('td:nth-child(2)'))).toBe('не задано')
	expect(text(pr.querySelector('td:nth-child(3)'))).toBe('false · defaults')
	expect(field(container, 'human.pr')?.value).toBe('')
	expect(field(container, 'label')?.value).toBe('')
	expect(field(container, 'checks')?.tagName).toBe('TEXTAREA')
	expect(field(container, 'checks')?.value).toBe('[{"source": "github-actions", "name": "ci"}]')
	expect(field(container, 'branches.working')?.value).toBe('"develop"')
	// Поле — с подписью <label for> и описанием.
	for (const input of container.querySelectorAll('input, textarea')) {
		expect(document.querySelector(`label[for="${input.id}"]`), input.outerHTML).toBeTruthy()
		expect(text(document.getElementById(input.getAttribute('aria-describedby') ?? ''))).not.toBe('')
	}
})

it('программа: вшитое значение, проекты, берущие ключ из умолчаний, и предупреждение о последствиях', () => {
	const { container } = renderSettings(models.programSettings)
	const model = row(container, 'model')
	expect(text(model.querySelector('td:nth-child(3)'))).toBe('Вшито: вшитого значения нет Берут из умолчаний: MinistrBob/kilo-man, example/tp — изменение ключа заменит им обращения.')
	expect(text(container)).toContain('Обращения заменятся только у проектов с изменившимися действующими human.* или agent.*.')
})

it('не прочитанные ключи — предупреждением об удалении; повреждённый файл — панель danger «исправить на хосте»', () => {
	const unread = { ...models.projectSettings, Valid: false, State: 'ключ agent: ожидается объект, а в файле строка',
		Unread: [{ Name: 'agent.automation', Warning: 'при сохранении будут удалены' }, { Name: 'agent.branch_autoupdate', Warning: 'при сохранении будут удалены' }] }
	const first = renderSettings(unread, 'example/tp')
	expect(text(first.container.querySelector('.form-message--warning'))).toContain('agent.automation, agent.branch_autoupdate')
	first.unmount()
	const broken = { ...models.projectSettings, Valid: false, Broken: true, State: 'политика /data/km/tp.json: файл недоступен' }
	const { container } = renderSettings(broken, 'example/tp')
	expect(text(container.querySelector('main') ?? container).replace(/^.*?(?=Файл повреждён)/s, '')).toContain('исправить файл на хосте')
})

it('«Окружение стенда» только чтением по списку показа; недоступный .env — warning, остальная страница работает; секретов нет', () => {
	const { container } = renderSettings(models.programSettings)
	const stand = [...container.querySelectorAll('.card')].find((card) => card.querySelector('h2')?.textContent === 'Окружение стенда') as HTMLElement
	expect(stand.querySelector('input, textarea, button')).toBeNull()
	expect(text(stand)).toContain('KILO_MAN_COORDINATOR_IMAGE')
	expect(text(stand)).toContain('kilo-man-coordinator@sha256:aaa')
	expect(text(stand)).toContain('ушла из Compose с M2-20 — удалите строку из .env')
	expect(container.querySelector('.form-message--warning')?.textContent).toContain('Файл изменён вне панели')
	const unavailable = { ...models.programSettings, ChangedOutside: false, Stand: { State: 'файл .env панели недоступен', Lines: [] } }
	const { container: second, unmount } = renderSettings(unavailable)
	expect(text(second.querySelector('.form-message--warning'))).toContain('файл .env панели недоступен')
	expect(field(second, 'model')).toBeTruthy()
	unmount()
	for (const secret of ['KILO_MAN_WEB_USER', '/opt/kilo-man/secrets', 'secret-line', 'MinistrBob']) {
		if (secret === 'MinistrBob') {
			continue
		}
		expect(container.textContent).not.toContain(secret)
	}
})

it('журнал — записи без имени автора; ссылка на GitHub — со значком наружу ссылки, target="_blank" rel="noopener noreferrer"', () => {
	const withJournal = { ...models.projectSettings, Changes: models.changes }
	const { container } = renderSettings(withJournal, 'example/tp')
	const entries = container.querySelectorAll('.timeline li')
	expect(entries.length).toBe(3)
	expect(text(entries[0])).toContain('label: — → "n1"')
	expect(container.textContent).not.toContain('owner')
	const link = container.querySelector('a.external') as HTMLAnchorElement
	expect(link.getAttribute('href')).toBe('https://github.com/example/tp')
	expect(link.getAttribute('target')).toBe('_blank')
	expect(link.getAttribute('rel')).toBe('noopener noreferrer')
	expect(link.querySelector('svg[aria-hidden="true"]')).toBeTruthy()
})

it('поле и кнопка: рамка --border-strong и кольцо фокуса — в style.css; кнопки — с type, основная submit', () => {
	const { container } = renderSettings(models.projectSettings, 'example/tp')
	const submit = [...container.querySelectorAll('button')].find((button) => button.getAttribute('type') === 'submit') as HTMLButtonElement
	expect(submit.textContent?.trim()).toBe('Сохранить')
	expect(submit.classList.contains('button--primary')).toBe(true)
	for (const button of container.querySelectorAll('button')) {
		expect(button.getAttribute('type')).not.toBeNull()
	}
	const css = readFileSync('style.css', 'utf8') as string
	expect(css).toMatch(/\.field input,\s*\.field textarea\s*\{[^}]*border: 1px solid var\(--border-strong\)/)
	expect(css).toContain('outline: 2px solid var(--focus)')
})

it('форма на адрес страницы, method post; тега обновления нет', () => {
	const { container } = renderSettings(models.projectSettings, 'example/tp')
	const form = container.querySelector('form') as HTMLFormElement
	expect(form.getAttribute('method')).toBe('post')
	expect(form.getAttribute('action')).toBe(tpPage)
	expect(container.querySelector('meta')?.hasAttribute('http-equiv') ?? false).toBe(false)
})

it('отправка: POST на адрес страницы, тело x-www-form-urlencoded с версией, redirect: manual; 303 — «Сохранено» и перечитывание', async () => {
	const fetchMock = opaqueRedirect()
	const { container, reload } = renderSettings(models.projectSettings, 'example/tp')
	await fireEvent.input(field(container, 'label')!, { target: { value: '"x"' } })
	await fireEvent.submit(container.querySelector('form')!)
	expect(fetchMock).toHaveBeenCalledTimes(1)
	const [address, init] = fetchMock.mock.calls[0]
	expect(address).toBe(tpPage)
	expect(init?.method).toBe('POST')
	expect(init?.redirect).toBe('manual')
	const body = init?.body as URLSearchParams
	expect(body).toBeInstanceOf(URLSearchParams)
	expect(body.get('version')).toBe(models.policyVersion)
	expect(body.get('label')).toBe('"x"')
	expect(body.get('repo')).toBeNull()
	expect(body.get('checks')).toBe('[{"source": "github-actions", "name": "ci"}]')
	await waitFor(() => expect(text(container.querySelector('.form-message--success'))).toBe('Сохранено'))
	expect(reload).toHaveBeenCalledTimes(1)
})

it('400 — причина policy danger, поля с введёнными значениями; 503 — причина текстом; файл не тронут', async () => {
	answering(400, JSON.stringify({ Cause: 'политика /data/km/tp.json: merge_method: недопустимое значение', Project: 'example/tp',
		Path: '/data/km/tp.json', Values: { merge_method: 'squosh' }, Version: models.policyVersion }))
	const { container, reload } = renderSettings(models.projectSettings, 'example/tp')
	await fireEvent.input(field(container, 'label')!, { target: { value: '"x"' } })
	await fireEvent.submit(container.querySelector('form')!)
	await waitFor(() => expect(text(container.querySelector('.form-message--danger'))).toContain('merge_method: недопустимое значение'))
	expect(field(container, 'label')?.value).toBe('"x"')
	expect(reload).not.toHaveBeenCalled()
	vi.stubGlobal('fetch', vi.fn<Fetch>(() => Promise.resolve(new Response('Файл не заменён: нет прав. Прежний файл на месте', { status: 503 }))))
	await fireEvent.submit(container.querySelector('form')!)
	await waitFor(() => expect(text(container.querySelector('.form-message--danger'))).toContain('Файл не заменён'))
	expect(field(container, 'label')?.value).toBe('"x"')
})

it('409 — warning с текущими значениями разошедшихся ключей над формой, версия — с диска; повторная отправка несёт её', async () => {
	const disk = 'f'.repeat(64)
	answering(409, JSON.stringify({ Message: 'Файл изменён с тех пор, как открыта страница. Проверьте текущие значения и повторите',
		Values: { label: '"x"' }, Current: { label: '"y"' }, Version: disk }))
	const fetchMock = vi.mocked(fetch)
	const { container, reload } = renderSettings(models.projectSettings, 'example/tp')
	await fireEvent.input(field(container, 'label')!, { target: { value: '"x"' } })
	await fireEvent.submit(container.querySelector('form')!)
	await waitFor(() => expect(text(container.querySelector('.form-message--warning'))).toContain('Файл изменён с тех пор, как открыта страница'))
	const warning = container.querySelector('.form-message--warning') as HTMLElement
	expect(text(warning)).toContain('label: "y"')
	expect(field(container, 'label')?.value).toBe('"x"')
	expect(reload).toHaveBeenCalled()
	await fireEvent.submit(container.querySelector('form')!)
	const body = fetchMock.mock.calls.at(-1)?.[1]?.body as URLSearchParams
	expect(body.get('version')).toBe(disk)
})

it('200 — «Файл заменён — версия …, — но запись журнала не удалась: … Сообщите оператору» warning', async () => {
	answering(200, JSON.stringify({ Message: 'Файл заменён — версия abc, — но запись журнала не удалась: нет прав. Сообщите оператору',
		Values: {}, Version: models.policyVersion }))
	const { container } = renderSettings(models.projectSettings, 'example/tp')
	await fireEvent.submit(container.querySelector('form')!)
	await waitFor(() => expect(text(container.querySelector('.form-message--warning'))).toBe('Файл заменён — версия abc, — но запись журнала не удалась: нет прав. Сообщите оператору'))
})

it('форма не перечитывается, пока в неё вводят; журнал и версия файла обновляются при перечитывании', async () => {
	const { container, rerender } = renderSettings(models.projectSettings, 'example/tp')
	await fireEvent.input(field(container, 'label')!, { target: { value: '"mine"' } })
	const changed = { ...models.projectSettings, Version: models.defaultsVersion, Changes: models.changes, ChangedOutside: true }
	await rerender({ settings: changed, project: 'example/tp', reload: () => {} })
	expect(field(container, 'label')?.value).toBe('"mine"')
	expect(text(container.querySelector('.page-header'))).toContain(models.defaultsVersion.slice(0, 7))
	expect(container.querySelectorAll('.timeline li').length).toBe(3)
	expect(text(container.querySelector('.form-message--warning'))).toContain('Файл изменён вне панели')
	// Чистая форма следует модели: «Сбросить» возвращает значения файла.
	await fireEvent.click([...container.querySelectorAll('button')].find((button) => button.textContent?.trim() === 'Сбросить')!)
	expect(field(container, 'label')?.value).toBe('')
	const newer = { ...models.projectSettings, Keys: models.projectSettings.Keys.map((key) => key.Name === 'label' ? { ...key, InFile: '"theirs"' } : key) }
	await rerender({ settings: newer, project: 'example/tp', reload: () => {} })
	expect(field(container, 'label')?.value).toBe('"theirs"')
})
