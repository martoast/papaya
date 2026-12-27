// A model's friendly name for the picker: a resolved id by its family and
// version (claude-opus-5-5 → "Opus 5.5", claude-haiku → "Haiku"), else the id.

const cap = (s) => s.charAt(0).toUpperCase() + s.slice(1)

export function modelName(m) {
  const id = String(m || '')
  const f = /^claude-(opus|sonnet|haiku|fable)(?:-(\d+)(?:-(\d+))?)?(?:-|$)/.exec(id)
  if (!f) return id
  const version = f[2] ? ` ${f[2]}${f[3] ? `.${f[3]}` : ''}` : ''
  return `${cap(f[1])}${version}`
}
