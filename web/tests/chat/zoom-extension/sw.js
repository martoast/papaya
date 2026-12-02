// Sets the browser's own page zoom on every tab when asked from the test.
self.setZoomAll = async (factor) => {
  const tabs = await chrome.tabs.query({})
  for (const t of tabs) await chrome.tabs.setZoom(t.id, factor)
  return Promise.all(tabs.map((t) => chrome.tabs.getZoom(t.id)))
}
