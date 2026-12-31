<script lang="ts">
	// Дерево навигации (запись 006, раздел 2; запись 008, раздел 9): ровно <nav aria-label="Навигация">,
	// нарисованное только по модели tree.json: подпись «Проекты», каждый проект с «Задачи» (счётчик из
	// Tree) и «Настройки», «Без проекта» с «Задачи», пока есть задачи без проекта, и последним пунктом
	// «Настройки» программы. Открытый пункт (aria-current="page") — ровно один, по адресу страницы
	// (openAddress); на /projects/new и странице «Проекты не зарегистрированы» открытого пункта нет.
	// У имени проекта с PolicyInvalid стоит пометка «политика недействительна» текстом — «пилюля»
	// danger (запись 006, раздел 2, пункт 2); причина видна на его «Настройках».
	import type { Tree } from './api'
	import { LOOSE_TASKS, SETTINGS, projectAddress } from './addresses'
	import Icon from './Icon.svelte'
	import Pill from './Pill.svelte'

	let { tree, open }: { tree: Tree; open: string } = $props()

	const hasProjects = $derived(tree.Projects.length > 0 || tree.Loose > 0)

	// Адреса пунктов проекта — по имени, как его пишет база.
	const projects = $derived(
		tree.Projects.map((project) => ({
			...project,
			tasks: projectAddress(project.Name, '/tasks'),
			settings: projectAddress(project.Name, '/settings'),
		})),
	)
</script>

<nav aria-label="Навигация">
	{#if hasProjects}
		<p class="nav-caption">Проекты</p>
		<ul>
			{#each projects as project (project.RepoID)}
				<li>
					<span class="nav-name">
					<Icon name="folder" />{project.Name}
					{#if project.PolicyInvalid}
						<Pill tone="danger" class="nav-mark">политика недействительна</Pill>
					{/if}
				</span>
					<ul>
						<li>
							<a class="nav-link" href={project.tasks} aria-current={project.tasks === open ? 'page' : undefined}>
								<span class="nav-label"><Icon name="list-todo" />Задачи</span>
								<Pill tone="neutral" icon={false} class="count">{project.Tasks}</Pill>
							</a>
						</li>
						<li>
							<a class="nav-link" href={project.settings} aria-current={project.settings === open ? 'page' : undefined}>
								<span class="nav-label"><Icon name="settings" />Настройки</span>
							</a>
						</li>
					</ul>
				</li>
			{/each}
			{#if tree.Loose > 0}
				<li>
					<span class="nav-name"><Icon name="folder" />Без проекта</span>
					<ul>
						<li>
							<a class="nav-link" href={LOOSE_TASKS} aria-current={LOOSE_TASKS === open ? 'page' : undefined}>
								<span class="nav-label"><Icon name="list-todo" />Задачи</span>
								<Pill tone="neutral" icon={false} class="count">{tree.Loose}</Pill>
							</a>
						</li>
					</ul>
				</li>
			{/if}
		</ul>
	{/if}
	<ul>
		<li>
			<a class="nav-link" href={SETTINGS} aria-current={SETTINGS === open ? 'page' : undefined}>
				<span class="nav-label"><Icon name="settings" />Настройки</span>
			</a>
		</li>
	</ul>
</nav>
