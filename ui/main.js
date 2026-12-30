import { mount } from 'svelte'
import App from './App.svelte'

// Корневой элемент — во встроенном документе (cmd/kilo-man/internal/web/static/index.html): в нём
// стоит текст «Загрузка панели…» и адреса моделей — их видит владелец, пока бандл не загрузился.
// mount не очищает target, поэтому приложение заменяет текст при старте.
const root = document.getElementById('app')
root.replaceChildren()
mount(App, { target: root })
