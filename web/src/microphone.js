// Microphone IDs are scoped to this browser and origin. Never sync them.
const key = 'papaya.dictationMic'
export function dictationMic() {
  try { return localStorage.getItem(key) || '' } catch { return '' }
}

export function chooseMicrophone() {
  if (document.getElementById('mic-picker')) return
  const dialog = document.createElement('dialog')
  dialog.id = 'mic-picker'
  dialog.setAttribute('aria-labelledby', 'mic-title')
  dialog.innerHTML = `
    <h2 id="mic-title">Microphone</h2>
    <p>For chat and terminal dictation in this browser.</p>
    <div role="radiogroup" aria-label="Dictation microphone"></div>
    <p role="status"></p>
    <footer><button type="button" data-refresh>Refresh</button><button type="button" data-close>Done</button></footer>`
  const devices = navigator.mediaDevices
  const list = dialog.querySelector('[role=radiogroup]')
  const status = dialog.querySelector('[role=status]')
  const refresh = dialog.querySelector('[data-refresh]')
  let needsPermission = false
  let revision = 0
  function option(id, label) {
    const row = document.createElement('label')
    const radio = document.createElement('input')
    radio.type = 'radio'
    radio.name = 'dictation-mic'
    radio.checked = id === dictationMic()
    radio.onchange = () => {
      try {
        if (id) localStorage.setItem(key, id)
        else localStorage.removeItem(key)
        status.textContent = 'Saved for your next recording.'
      } catch {
        load()
        status.textContent = 'This browser could not save your choice.'
      }
    }
    row.append(radio, document.createTextNode(label))
    list.append(row)
  }
  async function load(request = false) {
    const current = ++revision
    status.textContent = 'Looking for microphones…'
    refresh.disabled = true
    try {
      if (!devices?.enumerateDevices) throw new Error()
      if (request) {
        const stream = await devices.getUserMedia({ audio: true })
        stream.getTracks().forEach((track) => track.stop())
      }
      const all = await devices.enumerateDevices()
      if (!dialog.open || current !== revision) return
      const inputs = all.filter((d) => d.kind === 'audioinput')
      const mics = inputs.filter((d) => d.deviceId && !['default', 'communications'].includes(d.deviceId))
      const system = inputs.find((d) => d.deviceId === 'default')
      list.replaceChildren()
      option('', system?.label || 'Browser default')
      mics.forEach((d, i) => option(d.deviceId, d.label || 'Microphone ' + (i + 1)))
      needsPermission = !inputs.some((d) => d.label)
      refresh.textContent = needsPermission ? 'Allow microphone access' : 'Refresh'
      status.textContent = needsPermission ? 'Allow brief microphone access to list devices. Nothing is recorded or sent.'
        : dictationMic() && !mics.some((d) => d.deviceId === dictationMic()) ? 'Your saved mic is disconnected. Choose another to dictate.'
        : 'Choose a named mic to keep using it when the default changes.'
    } catch (e) {
      if (current !== revision) return
      status.textContent = e.name === 'NotAllowedError' ? 'Allow microphone access in your browser settings, then retry.' : 'Could not list microphones. Check your browser permissions.'
    } finally {
      if (current === revision) refresh.disabled = false
    }
  }
  const changed = () => load()
  refresh.onclick = () => load(needsPermission)
  dialog.querySelector('[data-close]').onclick = () => dialog.close()
  dialog.onclose = () => {
    devices?.removeEventListener?.('devicechange', changed)
    dialog.remove()
  }
  document.body.append(dialog)
  dialog.showModal()
  devices?.addEventListener?.('devicechange', changed)
  load()
}
