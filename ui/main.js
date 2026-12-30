import { mount } from 'svelte'
import App from './App.svelte'

// Корневой элемент — во встроенном документе (cmd/kilo-man/internal/web/static/index.html).
mount(App, { target: document.getElementById('app') })
