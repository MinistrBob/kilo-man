import { mount } from 'svelte'
import App from './App.svelte'
import { startTheme } from './theme.svelte'
import './style.css'

// Корневой элемент — во встроенном документе (cmd/kilo-man/internal/web/static/index.html): в нём
// стоит текст «Загрузка панели…» и адреса моделей — их видит владелец, пока бандл не загрузился.
// mount не очищает target, поэтому приложение заменяет текст при старте. Тема выставляется до
// первого показа страниц (запись 008, раздел 5, пункт 3).
const root = document.getElementById('app')
root.replaceChildren()
startTheme()
mount(App, { target: root })
