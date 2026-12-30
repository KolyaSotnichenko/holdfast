// Маленька модель: чотири комп'ютери, три копії. Час стиснуто, насправді заміна
// починається через десять хвилин.
const WANT = 3
const DELAY = 1500
const box = document.querySelector('#nodes')
const say = document.querySelector('#say')
const nodes = ['Перший', 'Другий', 'Третій', 'Четвертий'].map((name, i) => ({ name, on: true, copy: i < WANT, copying: false }))
let timer

for (const n of nodes) {
  n.button = document.createElement('button')
  n.button.type = 'button'
  n.button.textContent = n.name
  n.button.onclick = () => { n.on = !n.on; n.copying = false; step() }
  box.append(n.button)
}

const alive = () => nodes.filter(n => n.on && n.copy).length

function step () {
  clearTimeout(timer)
  for (const n of nodes) n.copying = false
  const spare = nodes.find(n => n.on && !n.copy)
  if (alive() > 0 && alive() < WANT && spare !== undefined) {
    spare.copying = true
    timer = setTimeout(() => { spare.copy = true; step() }, DELAY)
  }
  // Зайву копію прибирають, лише коли решти вистачає.
  while (alive() > WANT) nodes.findLast(n => n.on && n.copy).copy = false
  draw()
}

function draw () {
  for (const n of nodes) {
    n.button.className = [n.copy && 'copy', n.copying && 'copying', !n.on && 'off'].filter(Boolean).join(' ')
    n.button.setAttribute('aria-pressed', String(n.on))
    n.button.setAttribute('aria-label', `${n.name}: ${!n.on ? 'вимкнено' : n.copy ? 'має копію' : n.copying ? 'забирає копію' : 'запасний'}`)
  }
  const count = alive()
  const copying = nodes.find(n => n.copying)
  say.textContent = count === 0 ? 'Усі копії недоступні, і сайт не відкривається. Увімкніть хоч один комп\'ютер із копією.'
    : copying !== undefined ? `Сайт працює, копій зараз ${count}. ${copying.name} комп'ютер забирає ще одну.`
      : count === WANT ? 'Сайт у прикладі працює, копій три.'
        : `Сайт працює, але копій лише ${count}: запасних комп'ютерів більше немає.`
}
step()
