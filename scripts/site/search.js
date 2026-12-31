// The search of the documentation: every word has to be there, titles count more.
const q = document.getElementById('q')
const hits = document.getElementById('hits')
let index
const load = () => (index ??= fetch('search.json').then((r) => r.json()))
q.addEventListener('focus', load, { once: true })
q.form.addEventListener('submit', (e) => e.preventDefault())
q.addEventListener('input', async () => {
  const words = q.value.toLowerCase().split(/\s+/).filter(Boolean)
  const all = await load()
  const found = []
  for (const s of words.length ? all : []) {
    const title = s.t.toLowerCase()
    const text = s.x.toLowerCase()
    let score = 0
    for (const w of words) {
      const here = (title.includes(w) ? 10 : 0) + Math.min(5, text.split(w).length - 1)
      if (!here) { score = 0; break }
      score += here
    }
    if (score) found.push([score, s])
  }
  found.sort((a, b) => b[0] - a[0])
  hits.replaceChildren(...found.slice(0, 12).map(([, s]) => {
    const li = document.createElement('li')
    const a = document.createElement('a')
    a.href = '../' + s.u
    a.textContent = s.t
    const at = Math.max(0, s.x.toLowerCase().indexOf(words[0]) - 60)
    const small = document.createElement('small')
    small.textContent = (at ? '… ' : '') + s.x.slice(at, at + 180)
    li.append(a, document.createElement('br'), small)
    return li
  }))
  if (words.length && !found.length) hits.textContent = 'Nothing found.'
})
const start = new URLSearchParams(location.search).get('q')
if (start) { q.value = start; q.dispatchEvent(new Event('input')) }
