import { render, screen } from '@testing-library/svelte'
import { expect, it } from 'vitest'
import App from './App.svelte'

// Дымовой тест каркаса: компонент собирается и рендерится в jsdom (запись 008, раздел 6).
it('App рисует корневой элемент панели', () => {
	render(App)
	expect(screen.getByRole('heading', { level: 1, name: 'kilo-man' })).toBeTruthy()
})
