// Before the first paint: whether this page runs with chat on, as the last
// load found it (main.js keeps papaya.chat.mode right once /api/capabilities
// answers). With chat on, the old page's chrome is hidden from the first
// frame (style.css), so a launch never flashes the terminal page first.
try {
  if (localStorage.getItem('papaya.chat.mode') === 'on') document.documentElement.dataset.chat = 'on'
} catch {
  // No storage (private mode): the first frame is the plain page, as before.
}
