import { computed, reactive, ref, watch } from 'vue'
import { splitAddresses } from './format.js'

export function useComposer(request, signatureBlock, senderAllowed = () => true) {
  const draft = ref(null)
  const composing = computed(() => draft.value !== null)
  const action = ref('')
  const status = ref('')
  const error = ref('')
  const saveError = ref('')
  const filesReady = computed(() => !draft.value?.files.some(file => file.state !== 'ready'))
  let session = null
  let timer

  function hasContent() {
    const { to, cc, bcc, subject, text, files } = draft.value
    return Boolean(to || cc || bcc || subject || text.replace(signatureBlock(), '').trim() || files.length)
  }

  function open(initial, id = 0) {
    if (session) return false
    draft.value = { from_addr: '', to: '', cc: '', bcc: '', subject: '', text: '', in_reply_to: '', references: '', files: [], ...initial }
    session = { id, revision: 0, savedRevision: id ? 0 : -1, writes: Promise.resolve() }
    error.value = ''
    saveError.value = ''
    status.value = ''
    scheduleSave()
    return true
  }

  function reset() {
    clearTimeout(timer)
    session = null
    action.value = ''
    draft.value = null
  }

  function payload() {
    const { from_addr, to, cc, bcc, subject, text, in_reply_to, references, files } = draft.value
    return {
      to: splitAddresses(to), cc: splitAddresses(cc), bcc: splitAddresses(bcc),
      from_addr, subject, text, in_reply_to, references, draft_id: session.id,
      attachments: files.map(({ filename, content_type, data }) => ({ filename, content_type, data })),
    }
  }

  function queueSave(current, automatic) {
    clearTimeout(timer)
    current.writes = current.writes.then(async () => {
      if (session !== current || !filesReady.value) return false
      const revision = current.revision
      if (revision === current.savedRevision) {
        if (!automatic) status.value = '草稿已保存'
        return true
      }
      if (!senderAllowed(draft.value.from_addr)) {
        saveError.value = '请选择可用的发件地址'
        return false
      }
      status.value = '正在保存草稿…'
      try {
        const path = current.id ? '/api/drafts/' + current.id : '/api/drafts'
        const saved = await request(path, { method: current.id ? 'PUT' : 'POST', body: payload() })
        if (session !== current) return false
        current.id = saved.id
        current.savedRevision = revision
        if (revision === current.revision) {
          saveError.value = ''
          status.value = automatic ? '草稿已自动保存' : '草稿已保存'
        }
        return true
      } catch (err) {
        if (session === current && revision === current.revision) {
          status.value = ''
          saveError.value = err.message
        }
        return false
      }
    })
    return current.writes
  }

  function save(automatic = false) {
    if (!session || action.value || !filesReady.value) return false
    if (!automatic) error.value = ''
    return queueSave(session, automatic)
  }

  function scheduleSave() {
    clearTimeout(timer)
    if (!session || action.value || !filesReady.value || session.revision === session.savedRevision) return
    if (!senderAllowed(draft.value.from_addr) || (!session.id && !hasContent())) return
    const current = session
    timer = setTimeout(() => {
      if (session === current) save(true)
    }, 5000)
  }

  watch(draft, () => {
    if (!session) return
    session.revision++
    status.value = ''
    scheduleSave()
  }, { deep: true, flush: 'sync' })
  watch(() => draft.value && senderAllowed(draft.value.from_addr), scheduleSave)

  async function finish(operation) {
    if (!session || action.value || !filesReady.value) return false
    const current = session
    action.value = operation
    clearTimeout(timer)
    error.value = ''
    try {
      await current.writes
      if (session !== current) return false
      if (operation === 'send') {
        if (!senderAllowed(draft.value.from_addr)) {
          error.value = '请选择可用的发件地址'
          return false
        }
        await request('/api/send', { method: 'POST', body: payload() })
      } else if (hasContent() || current.id) {
        if (!await queueSave(current, false)) return false
      }
      if (session !== current) return false
      reset()
      return true
    } catch (err) {
      if (session === current) error.value = err.message
      return false
    } finally {
      if (session === current) {
        action.value = ''
        scheduleSave()
      }
    }
  }

  function addFiles(list) {
    if (!session || action.value) return
    error.value = ''
    for (const file of list) {
      if (draft.value.files.length >= 10) {
        error.value = '附件不能超过 10 个'
        break
      }
      const entry = reactive({
        filename: file.name, content_type: file.type || 'application/octet-stream',
        size: file.size, data: '', state: 'reading',
      })
      draft.value.files.push(entry)
      const reader = new FileReader()
      reader.onload = () => {
        const raw = String(reader.result || '')
        entry.data = raw.slice(raw.indexOf(',') + 1)
        entry.state = entry.data ? 'ready' : 'empty'
      }
      reader.onerror = reader.onabort = () => { entry.state = 'failed' }
      try {
        reader.readAsDataURL(file)
      } catch {
        entry.state = 'failed'
      }
    }
  }

  const problem = computed(() => error.value || saveError.value)
  return { draft, composing, action, status, error: problem, filesReady, open, reset, save, finish, addFiles }
}
