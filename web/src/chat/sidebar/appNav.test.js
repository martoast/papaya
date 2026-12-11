import { test } from 'node:test'
import assert from 'node:assert/strict'
import { PAGES, pageOfPath, pathOfPage, places, phoneBar, settingsItems } from './appNav.js'

const menu = [
  { id: 'settings', label: 'Machines', onSelect: () => 'm', dot: true },
  { id: 'accounts', label: 'Accounts', onSelect: () => 'a', hidden: false },
  { id: 'team', label: 'Team', onSelect: () => 't', hidden: true },
  { id: 'themes', label: 'Themes', onSelect: () => {} },
  { id: 'install', label: 'Add to Home Screen', onSelect: () => {}, hidden: true },
  { id: 'update', label: 'Update Papaya', onSelect: () => {}, hidden: false, dot: true },
]

test('the places, in order; Machines, Accounts and Team are in Settings', () => {
  const list = places({ menu })
  assert.deepEqual(
    list.map((p) => p.id),
    ['home', 'conductor', 'chats', 'terminals', 'settings'],
  )
  assert.equal(list.find((p) => p.id === 'settings').dot, true, 'new machines or an update mark Settings')
})

test('no Home, no Conductor, no panels: the rest stands', () => {
  assert.deepEqual(
    places({ menu: [], home: false, conductor: false }).map((p) => p.id),
    ['chats', 'terminals', 'settings'],
  )
  assert.equal(places({ menu: [{ id: 'update', hidden: true, dot: true }] }).find((p) => p.id === 'settings').dot, false)
})

test('Settings holds the controls this person has', () => {
  assert.deepEqual(
    settingsItems(menu).map((m) => m.id),
    ['settings', 'accounts', 'themes', 'update'],
    'Team and Add to Home Screen are hidden for this person',
  )
})

test('addresses', () => {
  assert.deepEqual(PAGES, ['home', 'chats', 'terminals', 'settings'])
  assert.equal(pageOfPath('/'), 'home')
  assert.equal(pageOfPath('/home'), 'home')
  assert.equal(pageOfPath('/chats'), 'chats')
  assert.equal(pageOfPath('/chats/'), 'chats')
  assert.equal(pageOfPath('/terminals'), 'terminals')
  assert.equal(pageOfPath('/settings'), 'settings')
  assert.equal(pageOfPath('/machines'), '', 'a panel has no address yet')
  assert.equal(pageOfPath('/nope'), '')
  assert.equal(pageOfPath(''), 'home')
  assert.equal(pathOfPage('chats'), '/chats')
  assert.equal(pathOfPage('home'), '/')
  assert.equal(pathOfPage('conductor'), '/')
})

test("the phone's bar: Home, Chats, the Conductor", () => {
  assert.deepEqual(
    phoneBar(places({ menu })).map((p) => p.id),
    ['home', 'chats', 'conductor'],
  )
  assert.deepEqual(
    phoneBar(places({ menu, home: false, conductor: false })).map((p) => p.id),
    ['chats'],
  )
})
