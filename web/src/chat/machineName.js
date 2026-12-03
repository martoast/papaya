// The name a person sees for a thread's machine: the hub's thread.machineName,
// never thread.machine (the machine's identity key, "node:…", which says
// nothing to a person). Nothing when the hub sends no name. Every place that
// names a thread's machine goes through this (machineName.test.js checks).

const KEY = /^(node|ssh):/

/** thread.machineName when it is a name, else ''. */
export function threadMachineName(thread) {
  const n = typeof thread?.machineName === 'string' ? thread.machineName.trim() : ''
  return n && !KEY.test(n) ? n : ''
}

/** Whether a string shown to a person carries a machine key. */
export const hasMachineKey = (s) => /\b(node|ssh):/.test(String(s ?? ''))
