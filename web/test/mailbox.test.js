import assert from 'node:assert/strict'
import test from 'node:test'
import { api, mailboxClient } from '../src/api.js'
import { replyHeaders, replySender } from '../src/format.js'

test('mailbox requests and downloads keep their scope, account requests use the login identity', async t => {
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'sessionStorage')
  Object.defineProperty(globalThis, 'sessionStorage', { configurable: true, value: { getItem: () => 'test' } })
  t.after(() => {
    if (descriptor) Object.defineProperty(globalThis, 'sessionStorage', descriptor)
    else delete globalThis.sessionStorage
  })
  const calls = []
  t.mock.method(globalThis, 'fetch', async (path, options) => {
    calls.push([path, options.headers.get('X-Mailbox-ID'), options.signal])
    return path.endsWith('/raw') ? new Response(null, { status: 403 }) : Response.json({})
  })
  const { signal } = new AbortController()
  const mailbox = mailboxClient(11, signal)
  await mailbox.request('/api/messages')
  await mailbox.request('/api/drafts', { method: 'POST', body: {} })
  await assert.rejects(mailbox.download('/api/messages/27/raw', 'message.eml'), { status: 403 })
  await api('/api/me')
  assert.deepEqual(calls, [
    ['/api/messages', '11', signal], ['/api/drafts', '11', signal],
    ['/api/messages/27/raw', '11', signal], ['/api/me', null, undefined],
  ])
})

test('reply prefers an authorized recipient alias and otherwise uses the current mailbox', () => {
  const primary = 'team@example.org'
  const senders = [primary, 'info@example.org', 'work@example.org']
  assert.equal(replySender(primary, senders, { to_addrs: primary, cc_addrs: 'WORK@example.org' }), 'work@example.org')
  assert.equal(replySender(primary, senders, { to_addrs: 'old@example.org' }), primary)
})

test('reply preserves ancestors and appends the original message ID', () => {
  const message = { message_id: '<third>', in_reply_to: '<second>', references: '<first> <second>' }
  assert.deepEqual(replyHeaders(message), { in_reply_to: '<third>', references: '<first> <second> <third>' })
  assert.equal(replyHeaders({ ...message, references: '' }).references, '<second> <third>')
  assert.equal(replyHeaders({ message_id: '<first>' }).references, '<first>')
})
