import assert from 'node:assert/strict'
import test from 'node:test'
import { useComposer } from '../src/composer.js'

function editor(t, request, senderAllowed) {
  const timers = new Set()
  t.mock.method(globalThis, 'setTimeout', callback => {
    timers.add(callback)
    return callback
  })
  t.mock.method(globalThis, 'clearTimeout', timer => timers.delete(timer))
  const composer = useComposer(request, () => '', senderAllowed)
  t.after(composer.reset)
  function expireTimers() {
    const pending = [...timers]
    timers.clear()
    for (const callback of pending) callback()
  }
  return { composer, expireTimers }
}

test('sending a new message cancels autosave and ignores a second submit', async t => {
  const calls = []
  const { composer, expireTimers } = editor(t, async path => calls.push(path))
  composer.open({ subject: '新邮件' })
  const sending = composer.finish('send')
  assert.equal(await composer.finish('send'), false)
  assert.equal(await sending, true)
  expireTimers()
  assert.deepEqual(calls, ['/api/send'])
})

test('autosave, manual save and send share the draft ID and the latest text', async t => {
  const calls = []
  let completeFirstSave
  const { composer, expireTimers } = editor(t, (path, { body }) => {
    calls.push([path, body.draft_id, body.text])
    if (path === '/api/drafts') return new Promise(resolve => { completeFirstSave = resolve })
    return { id: 7 }
  })
  composer.open({ text: '初稿' })
  expireTimers()
  await Promise.resolve()
  composer.draft.value.text = '定稿'
  const manual = composer.save()
  const sending = composer.finish('send')
  completeFirstSave({ id: 7 })
  assert.equal(await manual, true)
  assert.equal(await sending, true)
  expireTimers()
  assert.deepEqual(calls, [
    ['/api/drafts', 0, '初稿'], ['/api/drafts/7', 7, '定稿'], ['/api/send', 7, '定稿'],
  ])
})

test('a failed send leaves the message editable and restores pending autosave', async t => {
  const calls = []
  const { composer, expireTimers } = editor(t, (path, { body }) => {
    calls.push([path, body.text])
    if (path === '/api/send') throw new Error('发送失败')
    return { id: 41 }
  })
  composer.open({ text: '准备寄出' })
  assert.equal(await composer.finish('send'), false)
  assert.equal(composer.action.value, '')
  expireTimers()
  await Promise.resolve()
  assert.deepEqual(calls, [['/api/send', '准备寄出'], ['/api/drafts', '准备寄出']])
  assert.equal(composer.error.value, '发送失败')
})

test('close keeps an unsaved draft on error and reopens a saved draft without rewriting it', async t => {
  const writes = []
  const { composer } = editor(t, (path, { body }) => {
    writes.push([path, body.text])
    if (writes.length === 1) throw new Error('暂时离线')
    return { id: 31 }
  })
  composer.open({ text: '需要保留' })
  assert.equal(await composer.finish('close'), false)
  assert.equal(composer.error.value, '暂时离线')
  assert.equal(composer.draft.value.text, '需要保留')
  assert.equal(await composer.finish('close'), true)
  composer.open({ text: '需要保留' }, 31)
  assert.equal(await composer.finish('close'), true)
  composer.open({ text: '需要保留' }, 31)
  composer.draft.value.text = ''
  assert.equal(await composer.finish('close'), true)
  composer.open({})
  assert.equal(await composer.finish('close'), true)
  assert.deepEqual(writes, [
    ['/api/drafts', '需要保留'], ['/api/drafts', '需要保留'], ['/api/drafts/31', ''],
  ])
})

test('a save response cannot assign its ID or status to another editor', async t => {
  let resolveOld
  const paths = []
  const { composer } = editor(t, path => {
    paths.push(path)
    if (paths.length === 1) return new Promise(resolve => { resolveOld = resolve })
    return { id: 23 }
  })
  composer.open({ text: '旧' })
  const oldSave = composer.save()
  await Promise.resolve()
  composer.reset()
  composer.open({ text: '新' })
  resolveOld({ id: 17 })
  assert.equal(await oldSave, false)
  assert.equal(composer.status.value, '')
  assert.equal(await composer.finish('close'), true)
  assert.deepEqual(paths, ['/api/drafts', '/api/drafts'])
})

test('pending and failed files block writes, removed files cannot leak into later mail', async t => {
  const readers = []
  const oldReader = globalThis.FileReader
  globalThis.FileReader = class { readAsDataURL() { readers.push(this) } }
  t.after(() => {
    if (oldReader) globalThis.FileReader = oldReader
    else delete globalThis.FileReader
  })
  const calls = []
  const { composer } = editor(t, (path, { body }) => { calls.push([path, body.attachments]) })
  const file = { name: 'note.txt', type: 'text/plain', size: 2 }
  composer.open({})
  composer.addFiles([file, file])
  assert.equal(composer.draft.value.files.length, 2)
  assert.equal(await composer.finish('send'), false)
  assert.equal(await composer.finish('close'), false)
  readers[0].onerror()
  assert.equal(composer.draft.value.files[0].state, 'failed')
  assert.equal(await composer.save(), false)
  composer.draft.value.files.splice(0)
  assert.equal(await composer.finish('close'), true)
  composer.open({})
  readers[1].result = 'data:text/plain;base64,b2s='
  readers[1].onload()
  assert.equal(composer.draft.value.files.length, 0)
  composer.addFiles([file])
  readers[2].result = 'data:text/plain;base64,b2s='
  readers[2].onload()
  assert.equal(await composer.finish('send'), true)
  assert.deepEqual(calls, [['/api/send', [
    { filename: 'note.txt', content_type: 'text/plain', data: 'b2s=' },
  ]]])
})

test('a revoked draft sender must be explicitly replaced before saving edits or sending', async t => {
  const calls = []
  const { composer } = editor(t, (path, { body }) => {
    calls.push([path, body.from_addr])
    return { id: 9 }
  }, address => address === 'team@example.org')
  composer.open({ from_addr: 'former@example.org', text: '内容' }, 9)
  assert.equal(await composer.finish('send'), false)
  composer.draft.value.text = '新内容'
  assert.equal(await composer.finish('close'), false)
  assert.equal(composer.draft.value.from_addr, 'former@example.org')
  composer.draft.value.from_addr = 'team@example.org'
  assert.equal(await composer.save(), true)
  assert.equal(await composer.finish('send'), true)
  assert.deepEqual(calls, [['/api/drafts/9', 'team@example.org'], ['/api/send', 'team@example.org']])
})
