import type { Card, Overview, Question, Sync, Tree } from './api'

// Фикстуры моделей — те же данные, что у фикстур Go (cmd/kilo-man/internal/web/reader_test.go:
// fillStore, projectsStore, waitingStore): проект example/tp с задачами 7 и 15–18, второй проект
// MinistrBob/kilo-man с задачей 7 и задача 7 без проекта. Время в Go зависит от момента запуска
// теста, здесь оно фиксированное. Название и причина задачи 15 несут разметку: панель показывает
// её текстом, и это проверяют тесты компонентов.

const head = 'bbbb000000000000000000000000000000000000'
const mergeSHA = 'dddd000000000000000000000000000000000000'
const jobURL = 'https://github.com/example/tp/actions/runs/1/job/2'
const hostile = ' <script>alert(1)</script>'
/** Нулевое время Go. */
const never = '0001-01-01T00:00:00Z'

/** Свежесть фикстур панели: сверка идёт после одной успешной — обе отметки сразу. */
const sync = { Syncing: true, LastOK: '2026-12-26T10:30:00Z', Failure: null, LastKnown: true }

/** Сверка не удалась: сведения — последние известные. */
export const failedSync: Sync = { Syncing: false, LastOK: '2026-12-26T09:30:00Z',
	Failure: { At: '2026-12-26T10:29:00Z', Cause: 'GitHub недоступен: статус 503' }, LastKnown: true }

/** Успешной сверки ещё не было. */
export const neverSync: Sync = { Syncing: false, LastOK: never, Failure: null, LastKnown: true }

/** Свежие сведения: сверка прошла после старта координатора. */
export const freshSync: Sync = { Syncing: false, LastOK: '2026-12-26T10:30:00Z', Failure: null, LastKnown: false }

const title15 = 'Задача 15' + hostile
const wait15 = 'новый цикл проверок: HEAD ' + head + hostile
const wait17 = 'две правки оставили ошибку повторного импорта' + hostile
const question17 = 'При совпадении идентификатора обновлять существующий план или пропускать запись?' + hostile
const issue17 = 'https://github.com/example/tp/issues/17'

/** Дерево фикстуры двух проектов — ответ /api/tree.json: обе политики действительны. */
export const tree: Tree = {
	Projects: [
		{ Name: 'MinistrBob/kilo-man', RepoID: 'R2', Tasks: 1, PolicyInvalid: false },
		{ Name: 'example/tp', RepoID: 'R', Tasks: 5, PolicyInvalid: false },
	],
	Loose: 1,
	Project: '',
}

/** Дерево фикстуры проекта с недействительной политикой (brokenPolicyFixture Go): у MinistrBob/kilo-man
 * файл политики не читается кодом policy, у example/tp — действителен. */
export const invalidPolicyTree: Tree = {
	Projects: [
		{ Name: 'MinistrBob/kilo-man', RepoID: 'R2', Tasks: 1, PolicyInvalid: true },
		{ Name: 'example/tp', RepoID: 'R', Tasks: 5, PolicyInvalid: false },
	],
	Loose: 1,
	Project: '',
}

/** Дерево фикстуры одного проекта (panelFixture Go): проекта без задач без проекта в дереве нет. */
export const singleTree: Tree = {
	Projects: [{ Name: 'example/tp', RepoID: 'R', Tasks: 5, PolicyInvalid: false }],
	Loose: 0,
	Project: '',
}

/** Дерево пустой базы (emptyFixture Go): ни проектов, ни задач без проекта. */
export const emptyTree: Tree = {
	Projects: [],
	Loose: 0,
	Project: '',
}

/** Обзор проекта example/tp по номеру — /projects/example/tp/state.json?sort=number. */
export const overview: Overview = {
	Sync: sync,
	Milestone: 'M1',
	Milestones: ['M1'],
	Slots: { Limit: 3, Busy: 3, Free: 0 },
	Runs: [{ CallID: 2, TaskID: 1, Number: 15, Title: title15, Role: 'reviewer', State: 'active',
		StartedAt: '2026-12-26T10:20:00Z', FinishedAt: never }],
	Filter: { Milestone: '', Stage: '', Sort: 'number' },
	Tasks: [
		{ TaskID: 5, Number: 7, Title: 'Задача 7 ТП', URL: 'https://github.com/example/tp/issues/7',
			Milestone: '', CreatedAt: '2026-12-26T10:06:00Z', Stage: '', Reason: '', SHA: '', ChangedAt: never,
			Pull: 0, PullURL: '' },
		{ TaskID: 1, Number: 15, Title: title15, URL: 'https://github.com/example/tp/issues/15', Milestone: 'M1',
			CreatedAt: '2026-12-26T10:00:00Z', Stage: 'waiting-pr-ci', Reason: wait15, SHA: head,
			ChangedAt: '2026-12-26T10:15:00Z', Pull: 35, PullURL: 'https://github.com/example/tp/pull/35' },
		{ TaskID: 2, Number: 16, Title: 'Задача 16', URL: 'https://github.com/example/tp/issues/16', Milestone: 'M1',
			CreatedAt: '2026-12-26T10:05:00Z', Stage: 'target-ci',
			Reason: 'Ожидание CI в develop на ' + mergeSHA + ': PR #36 слит с HEAD ' + head, SHA: head,
			ChangedAt: '2026-12-26T10:16:00Z', Pull: 36, PullURL: 'https://github.com/example/tp/pull/36' },
		{ TaskID: 3, Number: 17, Title: 'Задача 17', URL: 'https://github.com/example/tp/issues/17', Milestone: '',
			CreatedAt: '2026-12-26T10:01:00Z', Stage: 'developing', Reason: '', SHA: '',
			ChangedAt: '2026-12-26T10:01:00Z', Pull: 0, PullURL: '' },
		{ TaskID: 4, Number: 18, Title: 'Подключена, но не выдана', URL: 'https://github.com/example/tp/issues/18',
			Milestone: '', CreatedAt: '2026-12-26T10:03:00Z', Stage: '', Reason: '', SHA: '', ChangedAt: never,
			Pull: 0, PullURL: '' },
	],
	Nav: { Tasks: 5, Stages: [
		{ Stage: 'queue', Count: 2 }, { Stage: 'developing', Count: 1 }, { Stage: 'waiting-pr', Count: 0 },
		{ Stage: 'waiting-pr-ci', Count: 1 }, { Stage: 'waiting-review', Count: 0 }, { Stage: 'reviewing', Count: 0 },
		{ Stage: 'rework', Count: 0 }, { Stage: 'reviewed', Count: 0 }, { Stage: 'needs-human', Count: 0 },
		{ Stage: 'target-ci', Count: 1 }, { Stage: 'closing', Count: 0 }, { Stage: 'unsuccessful', Count: 0 },
		{ Stage: 'done', Count: 0 },
	] },
}

/** Карточка задачи 15 — ответ /tasks/1/state.json. */
export const card: Card = {
	Sync: sync,
	TaskID: 1, Number: 15, Title: title15, URL: 'https://github.com/example/tp/issues/15', Milestone: 'M1',
	Stage: 'waiting-pr-ci', Reason: wait15, SHA: head, MergeSHA: '', BaseBranch: 'develop',
	Pull: { Number: 35, URL: 'https://github.com/example/tp/pull/35', HeadBranch: 'feature/15-owner-web-panel',
		BaseBranch: 'develop', HeadSHA: head, BaseSHA: 'cccc0000' },
	Checks: [{ Event: 'pull_request', Branch: 'feature/15-owner-web-panel', SHA: head, State: 'pending',
		ChecksURL: 'https://github.com/example/tp/commit/' + head + '/checks', ObservedAt: '2026-12-26T10:15:00Z',
		Checks: [{ Name: 'check', State: 'pending', URL: '' }, { Name: 'lint', State: 'success', URL: jobURL }] }],
	Events: [
		{ ID: 1, Stage: 'developing', Reason: 'вызов доработки 1 developer прерван перезапуском КМ', SHA: head,
			Role: 'developer', Kind: 'interrupt', CreatedAt: '2026-12-26T10:10:00Z' },
		{ ID: 2, Stage: 'developing', Reason: 'доработка 1 продолжена, HEAD PR не изменился', SHA: head,
			Role: 'developer', Kind: 'resume', CreatedAt: '2026-12-26T10:12:00Z' },
		{ ID: 3, Stage: 'waiting-pr-ci', Reason: wait15, SHA: head, Role: 'developer', Kind: '',
			CreatedAt: '2026-12-26T10:15:00Z' },
	],
	Calls: [
		{ CallID: 1, TaskID: 1, Number: 15, Title: title15, Role: 'developer', State: 'stopped',
			StartedAt: '2026-12-26T10:08:00Z', FinishedAt: '2026-12-26T10:10:00Z' },
		{ CallID: 2, TaskID: 1, Number: 15, Title: title15, Role: 'reviewer', State: 'active',
			StartedAt: '2026-12-26T10:20:00Z', FinishedAt: never },
	],
	Question: null,
	Attempts: null,
	Resolution: null,
}

/** Обзор задач без проекта (/tasks/state.json): одна задача без вехи и запусков, слоты те же. */
export const looseOverview: Overview = {
	Sync: freshSync,
	Milestone: '',
	Milestones: [],
	Slots: { Limit: 3, Busy: 3, Free: 0 },
	Runs: [],
	Filter: { Milestone: '', Stage: '', Sort: 'newest' },
	Tasks: [{ TaskID: 6, Number: 7, Title: 'Задача 7 без проекта', URL: 'https://github.com/stranger/repo/issues/7',
		Milestone: '', CreatedAt: '2026-12-26T10:00:00Z', Stage: 'developing', Reason: '', SHA: '',
		ChangedAt: '2026-12-26T10:01:00Z', Pull: 0, PullURL: '' }],
	Nav: { Tasks: 1, Stages: overview.Nav.Stages.map(({ Stage }) => ({ Stage, Count: Stage === 'developing' ? 1 : 0 })) },
}

/** Обзор с пустым списком: по фильтру задач нет, запусков нет, есть свободные слоты. */
export const emptyOverview: Overview = {
	...overview,
	Sync: freshSync,
	Slots: { Limit: 3, Busy: 2, Free: 1 },
	Runs: [],
	Filter: { Milestone: 'M1', Stage: 'queue', Sort: 'number' },
	Tasks: [],
}

/** Карточка задачи 16 — после мержа: ожидание CI в целевой ветке на коммите мержа. */
export const merged: Card = {
	Sync: sync,
	TaskID: 2, Number: 16, Title: 'Задача 16', URL: 'https://github.com/example/tp/issues/16', Milestone: 'M1',
	Stage: 'target-ci', Reason: 'Ожидание CI в develop на ' + mergeSHA + ': PR #36 слит с HEAD ' + head, SHA: head,
	MergeSHA: mergeSHA, BaseBranch: 'develop',
	Pull: { Number: 36, URL: 'https://github.com/example/tp/pull/36', HeadBranch: 'feature/14-merge-and-target-ci',
		BaseBranch: 'develop', HeadSHA: head, BaseSHA: 'cccc0000' },
	Checks: [{ Event: 'push', Branch: 'develop', SHA: mergeSHA, State: 'pending',
		ChecksURL: 'https://github.com/example/tp/commit/' + mergeSHA + '/checks', ObservedAt: '2026-12-26T10:16:00Z',
		Checks: [{ Name: 'check', State: 'pending', URL: '' }] }],
	Events: [{ ID: 4, Stage: 'target-ci', Reason: 'Ожидание CI в develop на ' + mergeSHA + ': PR #36 слит с HEAD ' + head,
		SHA: head, Role: '', Kind: '', CreatedAt: '2026-12-26T10:16:00Z' }],
	Calls: [], Question: null, Attempts: null, Resolution: null,
}

/** Карточка задачи 18 — подключена, но не выдана: очередь без попытки. */
export const queued: Card = {
	Sync: sync,
	TaskID: 4, Number: 18, Title: 'Подключена, но не выдана', URL: 'https://github.com/example/tp/issues/18',
	Milestone: '', Stage: '', Reason: '', SHA: '', MergeSHA: '', BaseBranch: '', Pull: null,
	Checks: [], Events: [], Calls: [], Question: null, Attempts: null, Resolution: null,
}

/** Открытое обращение об исключении попытки задачи 17. */
const notice17: Question = { ID: 1, Kind: 'exception', Reason: wait17, Question: question17,
	Options: [{ action: 'approve', title: 'Продолжить' }, { action: 'reject', title: 'Прекратить' }],
	Version: head, Discussion: issue17, PolicyVersion: 'policy-1', Refusal: '', CreatedAt: '2026-12-26T10:18:00Z' }

/** Карточка задачи 17 — ждёт решения владельца по обращению об исключении (waitingStore Go). */
export const waiting: Card = {
	Sync: sync,
	TaskID: 3, Number: 17, Title: 'Задача 17', URL: issue17, Milestone: '',
	Stage: 'needs-human', Reason: wait17, SHA: head, MergeSHA: '', BaseBranch: '', Pull: null,
	Checks: [],
	Events: [{ ID: 5, Stage: 'needs-human', Reason: wait17, SHA: head, Role: 'developer', Kind: '',
		CreatedAt: '2026-12-26T10:18:00Z' }],
	Calls: [],
	Question: notice17,
	Attempts: null,
	Resolution: { Source: 'ожидание решения владельца: обращение #1, политика policy-1', Link: issue17 },
}

/** Причина, по которой ответ владельца не принят — под вопросом карточки. */
export const refusal17 = 'комментарий ' + issue17 + '#issuecomment-9: написан во время вызова 5 роли reviewer ' +
	'(2026-12-17T09:00:00Z — 2026-12-17T09:20:00Z): комментарий вызова роли КМ ответом владельца не является — ' +
	'повторите ответ, когда ни одна роль КМ не работает'

/** Карточка задачи 17 — ответ владельца не принят: причина стоит под вопросом. */
export const refused: Card = { ...waiting, Question: { ...notice17, Refusal: refusal17 } }

const confirmed17 = 'результат подтверждён: CI целевой ветки в develop на ' + head +
	' успешен; нужно закрытие issue владельцем (human.close_issue = true, политика policy-1)'

/** Карточка задачи 17 — ждёт закрытия issue владельцем: обращение вида close_issue, ответ — само закрытие. */
export const closing: Card = {
	...waiting,
	Reason: confirmed17,
	Question: { ...notice17, Kind: 'close_issue', Reason: confirmed17,
		Question: 'Закрыть issue #17 как выполненную после результата на ' + head + '?',
		Options: [{ action: 'approve', title: 'Закрыть issue как выполненная' }] },
}

const stopped17 = 'исчерпан предел повторов ревью: 3 из 3; решение КМ: human.exception = false (политика policy-1)'
const cause17 = 'CI ' + head + ': GitHub недоступен: статус 502'

/** Карточка задачи 17 — завершена без успеха: решения владельца нет, источник — правило политики, счёт
 * повторов остался у попытки; в истории есть запись решения владельца. */
export const ended: Card = {
	...waiting,
	Stage: 'unsuccessful', Reason: stopped17, Question: null,
	Resolution: { Source: 'решение КМ по правилу human.exception = false политики ТП', Link: issue17 },
	Attempts: { Spent: 1, Repeats: 3, Left: 2, DueAt: '2026-12-17T09:30:00Z', Cause: cause17 },
	Events: [
		...waiting.Events,
		{ ID: 6, Stage: 'reviewing', Reason: 'решение MinistrBob: продолжить работу над задачей', SHA: head,
			Role: 'developer', Kind: 'decision', CreatedAt: '2026-12-26T10:20:00Z' },
		{ ID: 7, Stage: 'unsuccessful', Reason: stopped17, SHA: head, Role: '', Kind: '', CreatedAt: '2026-12-26T10:25:00Z' },
	],
}
