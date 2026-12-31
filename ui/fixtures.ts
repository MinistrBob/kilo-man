import type { Card, Overview, Tree } from './api'

// Фикстуры моделей — те же данные, что у фикстур Go (cmd/kilo-man/internal/web/reader_test.go:
// fillStore, projectsStore): проект example/tp с задачами 7 и 15–18, второй проект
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

const title15 = 'Задача 15' + hostile
const wait15 = 'новый цикл проверок: HEAD ' + head + hostile

/** Дерево фикстуры двух проектов — ответ /api/tree.json. */
export const tree: Tree = {
	Projects: [
		{ Name: 'MinistrBob/kilo-man', RepoID: 'R2', Tasks: 1 },
		{ Name: 'example/tp', RepoID: 'R', Tasks: 5 },
	],
	Loose: 1,
	Project: '',
}

/** Дерево фикстуры одного проекта (panelFixture Go): проекта без задач без проекта в дереве нет. */
export const singleTree: Tree = {
	Projects: [{ Name: 'example/tp', RepoID: 'R', Tasks: 5 }],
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
