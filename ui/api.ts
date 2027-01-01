// Интерфейс данных панели (запись 008, раздел 3): модели чтения сервиса web. Сервис кодирует
// структуры Go с именами полей Go и без тегов — типы ниже повторяют reader.go по именам; время
// идёт строкой RFC 3339, нулевое время Go — «0001-01-01T00:00:00Z» (подписи и форматы —
// labels.ts). Адреса моделей: дерево — /api/tree.json; обзор и карточка — state.json по адресам
// страниц; модели настроек — settings.json (запись 006).

/** Sync — что панель знает о сверке координатора с GitHub. */
export interface Sync {
	/** Сверка идёт. */
	Syncing: boolean
	/** Время последней успешной сверки, нулевое — успешной не было. */
	LastOK: string
	/** Последняя сверка, которая не удалась или была прервана; null, когда последняя успешна. */
	Failure: SyncFailure | null
	/** Стадия и SHA — последние известные: сверки с GitHub с ними не было. */
	LastKnown: boolean
}

/** SyncFailure — сверка, которая не удалась или была прервана. */
export interface SyncFailure {
	At: string
	Cause: string
}

/** Slots — общий предел одновременно работающих агентов. */
export interface Slots {
	Limit: number
	Busy: number
	Free: number
}

/** Run — один вызов роли: идентификатор, задача, роль, состояние, начало и конец. */
export interface Run {
	CallID: number
	TaskID: number
	Number: number
	Title: string
	Role: string
	/** active, stopped или unknown. */
	State: string
	StartedAt: string
	/** Нулевое, пока вызов не закончился. */
	FinishedAt: string
}

/** Filter — что показывает список: веха, стадия (пусто — все) и порядок: number либо newest. */
export interface Filter {
	Milestone: string
	Stage: string
	Sort: string
}

/** TaskRow — задача списка: issue, веха, время появления, стадия с причиной и SHA, PR. */
export interface TaskRow {
	TaskID: number
	Number: number
	Title: string
	URL: string
	Milestone: string
	CreatedAt: string
	/** Пусто у задачи без попытки — очередь. */
	Stage: string
	/** Статус попытки, как его читает владелец: стадия, а для отменённой задачи — «cancelled», для
	 * завершённой координатором вне службы — «done-by-coordinator» (#251); подпись, тон и фильтр — по нему. */
	Status: string
	Reason: string
	SHA: string
	ChangedAt: string
	/** Номер PR, 0 без PR. */
	Pull: number
	PullURL: string
}

/** StageCount — счётчик одного пункта стадии: число задач, которые откроются по его ссылке. */
export interface StageCount {
	Stage: string
	Count: number
}

/** Nav — счётчики панели навигации, посчитанные в рамках обзора — проекта или задач без проекта. */
export interface Nav {
	Tasks: number
	Stages: StageCount[]
}

/** Pull — PR попытки с HEAD, о котором GitHub сообщил последним. */
export interface Pull {
	Number: number
	URL: string
	HeadBranch: string
	BaseBranch: string
	HeadSHA: string
	BaseSHA: string
}

/** Check — одна обязательная проверка наблюдения со ссылкой на задание, пустой без ссылки. */
export interface Check {
	Name: string
	State: string
	URL: string
}

/** Observation — сохранённое наблюдение обязательных проверок коммита. */
export interface Observation {
	Event: string
	Branch: string
	SHA: string
	State: string
	ChecksURL: string
	ObservedAt: string
	Checks: Check[]
}

/** Event — запись истории: стадия, причина, SHA и роль; Kind — прерывание, продолжение или решение. */
export interface Event {
	ID: number
	Stage: string
	Reason: string
	SHA: string
	Role: string
	/** interrupt, resume или decision; пусто у обычного перехода. */
	Kind: string
	CreatedAt: string
}

/** Option — возможное решение обращения: слово ответа и что оно значит. Единственное поле с
 * тегами JSON (action, title) — оно приходит из store, а не из модели чтения. */
export interface Option {
	action: string
	title: string
}

/** Question — открытое обращение попытки, ждущей решения владельца. */
export interface Question {
	ID: number
	Kind: string
	Reason: string
	Question: string
	Options: Option[]
	Version: string
	Discussion: string
	PolicyVersion: string
	/** Почему последнее чтение обсуждения не приняло ответ; пусто, пока ответа не было. */
	Refusal: string
	CreatedAt: string
}

/** Attempts — счёт повторов действия, неудавшегося из-за GitHub. */
export interface Attempts {
	Spent: number
	Repeats: number
	Left: number
	DueAt: string
	Cause: string
}

/** Resolution — кто решил или решает, как задача завершится или ждёт, и где это записано. */
export interface Resolution {
	Source: string
	Link: string
}

/** Card — задача с её активной попыткой; модель по адресу /tasks/<id>/state.json. */
export interface Card {
	Sync: Sync
	TaskID: number
	Number: number
	Title: string
	URL: string
	Milestone: string
	Stage: string
	/** Статус попытки, как у строки списка (TaskRow.Status). */
	Status: string
	Reason: string
	SHA: string
	/** Пусто, пока мерж не подтверждён. */
	MergeSHA: string
	BaseBranch: string
	Pull: Pull | null
	Checks: Observation[]
	Events: Event[]
	Calls: Run[]
	/** null, пока задача не ждёт решения. */
	Question: Question | null
	/** null, пока ни одно действие попытки не неудалось из-за GitHub. */
	Attempts: Attempts | null
	Resolution: Resolution | null
}

/** Project — зарегистрированный проект: имя owner/name, идентификатор репозитория, число задач и
 * признак политики, которую панель не может прочитать кодом policy (файл недоступен, недействителен
 * или относится к другому ТП): дерево рисует у имени пометку «политика недействительна». */
export interface Project {
	Name: string
	RepoID: string
	Tasks: number
	PolicyInvalid: boolean
}

/** Tree — дерево навигации: проекты с числом задач и задачи без проекта; модель по адресу
 * /api/tree.json. Project — проект открытой страницы, у дерева по этому адресу пуст. */
export interface Tree {
	Projects: Project[]
	Loose: number
	Project: string
}

/** Overview — состояние одного набора задач; модель по адресам state.json списков. */
export interface Overview {
	Sync: Sync
	Milestone: string
	Milestones: string[]
	Slots: Slots
	Runs: Run[]
	Filter: Filter
	/** В порядке, который задал сервис — массив показывают как есть. */
	Tasks: TaskRow[]
	Nav: Nav
}

/** Effective — действующее значение настройки приложения с источником: policy, defaults или built-in. */
export interface Effective {
	Value: unknown
	Source: string
}

/** PolicyKey — ключ политики проекта: значение в файле текстом JSON («не задано», пусто у не прочитанного),
 * действующее значение с источником (null у ключей проекта), доступ — редактируемый либо только чтение с
 * причиной — и пометка действия. */
export interface PolicyKey {
	Name: string
	InFile: string
	Effective: Effective | null
	Editable: boolean
	ReadOnly: string
	Action: string
}

/** UnreadKey — ключ, значение которого не удалось прочитать: сохранение его удалит. */
export interface UnreadKey {
	Name: string
	Warning: string
}

/** ChangedKey — ключ записи журнала: значение до и после текстом JSON (null — ключа не было / нет). */
export interface ChangedKey {
	Name: string
	Before: unknown
	After: unknown
}

/** Change — запись журнала изменений настроек без имени автора. */
export interface Change {
	At: string
	Path: string
	Before: string
	After: string
	Changed: ChangedKey[]
}

/** ProjectSettings — модель настроек проекта по адресу /projects/<owner>/<name>/settings.json. */
export interface ProjectSettings {
	Project: string
	RepoID: string
	Path: string
	Version: string
	State: string
	Valid: boolean
	BecauseOfDefaults: boolean
	Broken: boolean
	Keys: PolicyKey[]
	Unread: UnreadKey[]
	Changes: Change[]
	ChangedOutside: boolean
}

/** DefaultsKey — ключ файла умолчаний: значение в файле, вшитое значение и проекты, берущие ключ из умолчаний. */
export interface DefaultsKey {
	Name: string
	InFile: string
	BuiltIn: unknown
	Projects: string[]
	Editable: boolean
	ReadOnly: string
	Action: string
}

/** StandLine — строка блока «Окружение стенда». */
export interface StandLine {
	Name: string
	Value: string
	Mark: string
	Note: string
}

/** Stand — блок «Окружение стенда»: State пусто, когда .env прочитан. */
export interface Stand {
	State: string
	Lines: StandLine[]
}

/** DefaultsSettings — модель настроек программы по адресу /settings.json. */
export interface DefaultsSettings {
	Path: string
	Version: string
	State: string
	Absent: boolean
	Valid: boolean
	Broken: boolean
	Keys: DefaultsKey[]
	Unread: UnreadKey[]
	Changes: Change[]
	ChangedOutside: boolean
	Stand: Stand
}

/** SaveResult — исход отправки формы: saved — 303; refused — 400 с причиной policy; conflict — 409 с
 * введёнными и текущими значениями; replaced — 200 (файл заменён, журнал не удался); failed — иной код
 * (403, 503, сеть) с текстом. */
export type SaveResult =
	| { kind: 'saved' }
	| { kind: 'refused'; Cause: string; Project: string; Path: string; Values: Record<string, string>; Version: string }
	| { kind: 'conflict'; Message: string; Values: Record<string, string>; Current: Record<string, string>; Version: string }
	| { kind: 'replaced'; Message: string; Values: Record<string, string>; Version: string }
	| { kind: 'failed'; status: number; text: string }

/** ModelError — модель недоступна: сервис ответил не 200. Код и текст причина — состоянием
 * страницы (запись 008, раздел 4, пункт 4): 404 «Задача отсутствует», 503 — причина базы и
 * следующий шаг. */
export class ModelError extends Error {
	constructor(
		readonly address: string,
		readonly status: number,
		readonly text: string,
	) {
		super(`${address}: ${status} ${text}`)
		this.name = 'ModelError'
	}
}

/** model читает модель по её адресу — с того же origin и за тем же входом, что и страница;
 * перенаправление 308 fetch проходит сам. Иной код, чем 200, — отказ ModelError с текстом ответа. */
export async function model<T>(address: string): Promise<T> {
	const response = await fetch(address)
	if (!response.ok) {
		throw new ModelError(address, response.status, await response.text())
	}
	return (await response.json()) as T
}

/** tree — дерево навигации: по нему приложение рисует дерево и верхнее меню на каждой странице. */
export function tree(): Promise<Tree> {
	return model('/api/tree.json')
}

/** overview — модель обзора набора по адресу его списка с параметрами milestone, stage, sort:
 * /projects/<owner>/<name>/state.json либо /tasks/state.json. */
export function overview(address: string): Promise<Overview> {
	return model(address)
}

/** card — модель карточки задачи. */
export function card(taskID: number): Promise<Card> {
	return model(`/tasks/${taskID}/state.json`)
}

/** projectSettings — модель настроек проекта по имени из адреса (регистр не важен, как у сервиса). */
export function projectSettings(project: string): Promise<ProjectSettings> {
	return model(`/projects/${encodeURIComponent(project.split('/')[0])}/${encodeURIComponent(project.split('/')[1] ?? '')}/settings.json`)
}

/** programSettings — модель настроек программы. */
export function programSettings(): Promise<DefaultsSettings> {
	return model('/settings.json')
}

/** save отправляет форму настроек POST на адрес страницы с телом application/x-www-form-urlencoded —
 * URLSearchParams браузер кодирует так сам; Origin браузер добавляет свой. Перенаправления не
 * выполняются (redirect: 'manual'): 303 приходит ответом opaqueredirect со статусом 0 — успех.
 * 400, 409 и 200 несут JSON; 403 и 503 — текст. */
export async function save(address: string, fields: Record<string, string>): Promise<SaveResult> {
	let response: Response
	try {
		response = await fetch(address, { method: 'POST', body: new URLSearchParams(fields), redirect: 'manual' })
	} catch (error) {
		return { kind: 'failed', status: 0, text: String(error) }
	}
	if (response.type === 'opaqueredirect' || response.status === 0 || response.status === 303) {
		return { kind: 'saved' }
	}
	const body = await response.text()
	if (response.status === 400 || response.status === 409 || response.status === 200) {
		try {
			const answer = JSON.parse(body)
			if (response.status === 400 && typeof answer.Cause === 'string') {
				return { kind: 'refused', Cause: answer.Cause, Project: answer.Project ?? '', Path: answer.Path ?? '',
					Values: answer.Values ?? {}, Version: answer.Version ?? '' }
			}
			if (response.status === 409 && typeof answer.Current === 'object') {
				return { kind: 'conflict', Message: answer.Message ?? '', Values: answer.Values ?? {},
					Current: answer.Current ?? {}, Version: answer.Version ?? '' }
			}
			if (response.status === 200 && typeof answer.Message === 'string') {
				return { kind: 'replaced', Message: answer.Message, Values: answer.Values ?? {}, Version: answer.Version ?? '' }
			}
		} catch {
			// не JSON — текстом, как 503
		}
	}
	return { kind: 'failed', status: response.status, text: body }
}
