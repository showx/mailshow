<script setup>
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink } from 'vue-router'
import { useRouter } from 'vue-router'
import { api, downloadFile } from '../api'
import { fmtFull, fmtSize, fmtTime, splitAddresses } from '../format'
import { logout, session } from '../session'

const router = useRouter()
const folderNames = {
  inbox: '收件箱',
  starred: '已加星标',
  sent: '已发送',
  drafts: '草稿',
  spam: '垃圾邮件',
  trash: '废纸篓',
}
const folder = ref('inbox')
const folders = ref([])
const items = ref([])
const query = ref('')
const hasMore = ref(false)
const offset = ref(0)
const detail = ref(null)
const notice = ref('')
const error = ref('')
const navOpen = ref(false)
const showList = ref(true)
const composing = ref(false)
const composeTitle = ref('新邮件')
const sending = ref(false)
const showCopy = ref(false)
const draft = ref(emptyDraft())
const selected = ref([])
const contacts = ref([])
const signature = ref('')
let timer = 0
let autosave = 0

const suggestions = computed(() => {
  if (!composing.value) return []
  const last = String(draft.value.to || '').split(/[,;，；]/).pop().trim().toLowerCase()
  if (last.length < 1) return []
  const used = new Set(splitAddresses(draft.value.to).map((item) => item.toLowerCase()))
  return contacts.value
    .filter((item) => item.email.includes(last) || (item.name || '').toLowerCase().includes(last))
    .filter((item) => item.email !== last && !used.has(item.email))
    .slice(0, 6)
})

const frameDoc = computed(() => {
  const html = detail.value?.body_html || ''
  return `<!doctype html><html><head><meta charset="utf-8"><base target="_blank"><style>body{margin:0;font-family:"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;color:#172033;line-height:1.7;font-size:15px}img{max-width:100%}a{color:#1d4ed8}</style></head><body>${html}</body></html>`
})

function emptyDraft() {
  return { to: '', cc: '', bcc: '', subject: '', text: '', in_reply_to: '', references: '', draft_id: 0, files: [] }
}

async function loadFolders() {
  const data = await api('/api/folders')
  folders.value = data.folders || []
}

async function loadList(reset = true) {
  if (reset) offset.value = 0
  const params = new URLSearchParams()
  if (folder.value === 'starred') params.set('starred', '1')
  else params.set('folder', folder.value)
  if (query.value.trim()) params.set('q', query.value.trim())
  params.set('offset', String(offset.value))
  const data = await api('/api/messages?' + params.toString())
  items.value = reset ? data.items : items.value.concat(data.items)
  hasMore.value = data.has_more
}

async function openItem(item) {
  error.value = ''
  const data = await api('/api/messages/' + item.id)
  if (data.folder === 'drafts') {
    draft.value = {
      to: data.to_addrs || '',
      cc: data.cc_addrs || '',
      bcc: data.bcc_addrs || '',
      subject: data.subject || '',
      text: data.body_text || '',
      in_reply_to: data.in_reply_to || '',
      references: '',
      draft_id: data.id,
      files: (data.files || []).map((file) => ({
        filename: file.filename,
        content_type: file.content_type,
        data: file.data,
        size: Math.floor(((file.data || '').length * 3) / 4),
      })),
    }
    showCopy.value = Boolean(data.cc_addrs || data.bcc_addrs || draft.value.files.length)
    composeTitle.value = '草稿'
    composing.value = true
    return
  }
  detail.value = data
  showList.value = false
  const found = items.value.find((row) => row.id === item.id)
  if (found) found.is_read = true
  loadFolders()
}

function signatureBlock() {
  const sig = signature.value.trim()
  return sig ? '\n\n-- \n' + sig : ''
}

function withSignature(text) {
  const block = signatureBlock()
  if (!block || String(text || '').includes(block)) return text || ''
  return (text || '') + block
}

function meaningful() {
  const text = String(draft.value.text || '').replace(signatureBlock(), '').trim()
  return Boolean(draft.value.to || draft.value.cc || draft.value.bcc || draft.value.subject || text || draft.value.files.length)
}

function peer(item) {
  if (folder.value === 'sent' || folder.value === 'drafts') return item.to_addrs || '（无收件人）'
  return item.from_name || item.from_addr || '（未知发件人）'
}

function startCompose() {
  draft.value = { ...emptyDraft(), text: withSignature('') }
  showCopy.value = false
  composeTitle.value = '新邮件'
  composing.value = true
  error.value = ''
}

function reply() {
  if (!detail.value) return
  const subject = detail.value.subject || ''
  draft.value = {
    to: detail.value.from_addr || '',
    cc: '',
    bcc: '',
    subject: subject.startsWith('Re:') ? subject : 'Re: ' + subject,
    text: withSignature('\n\n-------- 原文 --------\n' + (detail.value.body_text || '')),
    in_reply_to: detail.value.message_id || '',
    references: detail.value.message_id || '',
    draft_id: 0,
    files: [],
  }
  showCopy.value = false
  composeTitle.value = '回复'
  composing.value = true
}

function replyAll() {
  if (!detail.value) return
  const me = (session.user?.email || '').toLowerCase()
  const from = detail.value.from_addr || ''
  const others = [...splitAddresses(detail.value.to_addrs), ...splitAddresses(detail.value.cc_addrs)].filter((addr) => {
    const lower = addr.toLowerCase()
    return lower && lower !== me && lower !== from.toLowerCase()
  })
  const subject = detail.value.subject || ''
  draft.value = {
    to: from,
    cc: others.join(', '),
    bcc: '',
    subject: subject.startsWith('Re:') ? subject : 'Re: ' + subject,
    text: withSignature('\n\n-------- 原文 --------\n' + (detail.value.body_text || '')),
    in_reply_to: detail.value.message_id || '',
    references: detail.value.message_id || '',
    draft_id: 0,
    files: [],
  }
  showCopy.value = others.length > 0
  composeTitle.value = '回复全部'
  composing.value = true
}

function forward() {
  if (!detail.value) return
  const subject = detail.value.subject || ''
  draft.value = {
    to: '',
    cc: '',
    bcc: '',
    subject: subject.startsWith('Fwd:') ? subject : 'Fwd: ' + subject,
    text: withSignature('\n\n-------- 转发 --------\n' + (detail.value.body_text || '')),
    in_reply_to: '',
    references: '',
    draft_id: 0,
    files: [],
  }
  showCopy.value = false
  composeTitle.value = '转发'
  composing.value = true
}

function payload() {
  return {
    to: splitAddresses(draft.value.to),
    cc: splitAddresses(draft.value.cc),
    bcc: splitAddresses(draft.value.bcc),
    subject: draft.value.subject,
    text: draft.value.text,
    in_reply_to: draft.value.in_reply_to,
    references: draft.value.references,
    draft_id: draft.value.draft_id || 0,
    attachments: (draft.value.files || []).filter((file) => file.data).map((file) => ({
      filename: file.filename,
      content_type: file.content_type,
      data: file.data,
    })),
  }
}

function addFiles(event) {
  addFileList(Array.from(event.target.files || []))
  event.target.value = ''
}

function removeFile(index) {
  draft.value.files.splice(index, 1)
}

function addFileList(list) {
  for (const file of list) {
    if (draft.value.files.length >= 10) {
      error.value = '附件不能超过 10 个'
      return
    }
    const reader = new FileReader()
    reader.onload = () => {
      const raw = String(reader.result || '')
      const data = raw.includes(',') ? raw.split(',')[1] : ''
      draft.value.files.push({
        filename: file.name,
        content_type: file.type || 'application/octet-stream',
        data,
        size: file.size,
      })
    }
    reader.readAsDataURL(file)
  }
}

function dropFiles(event) {
  addFileList(Array.from(event.dataTransfer?.files || []))
}

function pickContact(item) {
  const parts = String(draft.value.to || '').split(/[,;，；]/)
  parts[parts.length - 1] = item.email
  draft.value.to = parts.map((part) => part.trim()).filter(Boolean).join(', ')
}

function toggleSelect(id) {
  const index = selected.value.indexOf(id)
  if (index >= 0) selected.value.splice(index, 1)
  else selected.value.push(id)
}

async function starItem(item) {
  const starred = !item.is_starred
  await api('/api/messages/' + item.id + '/star', { method: 'POST', body: { starred } })
  item.is_starred = starred
  if (detail.value?.id === item.id) detail.value.is_starred = starred
}

async function bulk(action, target) {
  if (!selected.value.length) return
  await api('/api/messages/bulk', {
    method: 'POST',
    body: { ids: selected.value, action, folder: target || '' },
  })
  if (detail.value && selected.value.includes(detail.value.id)) {
    detail.value = null
    showList.value = true
  }
  selected.value = []
  await Promise.all([loadFolders(), loadList(true)])
}

async function sendMail() {
  error.value = ''
  sending.value = true
  try {
    await api('/api/send', { method: 'POST', body: payload() })
    composing.value = false
    notice.value = '邮件已交给发送队列'
    folder.value = 'sent'
    await Promise.all([loadFolders(), loadList(true)])
  } catch (err) {
    error.value = err.message
  } finally {
    sending.value = false
  }
}

async function saveDraft(silent = false) {
  error.value = ''
  try {
    const body = payload()
    if (draft.value.draft_id) {
      await api('/api/drafts/' + draft.value.draft_id, { method: 'PUT', body })
    } else {
      const saved = await api('/api/drafts', { method: 'POST', body })
      draft.value.draft_id = saved.id
    }
    notice.value = silent ? '草稿已自动保存' : '草稿已保存'
    await loadFolders()
    return true
  } catch (err) {
    error.value = err.message
    return false
  }
}

async function closeCompose() {
  if (meaningful()) {
    const ok = await saveDraft(true)
    if (!ok) return
  }
  composing.value = false
}

async function toggleStar() {
  if (!detail.value) return
  const starred = !detail.value.is_starred
  await api('/api/messages/' + detail.value.id + '/star', {
    method: 'POST',
    body: { starred },
  })
  detail.value.is_starred = starred
  await loadFolders()
}

async function moveTo(target) {
  if (!detail.value) return
  await api('/api/messages/' + detail.value.id + '/move', {
    method: 'POST',
    body: { folder: target },
  })
  detail.value = null
  showList.value = true
  await Promise.all([loadFolders(), loadList(true)])
}

async function markUnread() {
  if (!detail.value) return
  await api('/api/messages/' + detail.value.id + '/read', {
    method: 'POST',
    body: { read: false },
  })
  detail.value = null
  showList.value = true
  await Promise.all([loadFolders(), loadList(true)])
}

async function blockSender() {
  if (!detail.value?.from_addr) return
  if (!window.confirm('以后来自 ' + detail.value.from_addr + ' 的信会进入垃圾邮件。')) return
  await api('/api/blocks', { method: 'POST', body: { address: detail.value.from_addr } })
  await moveTo('spam')
  notice.value = '已拒收这个发件人'
}

async function removeCurrent() {
  if (!detail.value) return
  await api('/api/messages/' + detail.value.id, { method: 'DELETE' })
  detail.value = null
  showList.value = true
  await Promise.all([loadFolders(), loadList(true)])
}

async function emptyTrash() {
  if (!window.confirm('清空废纸篓？这些邮件会彻底删除。')) return
  await api('/api/trash', { method: 'DELETE' })
  detail.value = null
  await Promise.all([loadFolders(), loadList(true)])
}

async function markAll() {
  await api('/api/messages/read-all', { method: 'POST', body: { folder: folder.value } })
  await Promise.all([loadFolders(), loadList(true)])
}

function more() {
  offset.value += 50
  loadList(false)
}

function signOut() {
  logout()
  router.push('/login')
}

watch(folder, () => {
  detail.value = null
  selected.value = []
  showList.value = true
  navOpen.value = false
  loadList(true)
})

watch(draft, () => {
  window.clearTimeout(autosave)
  if (!composing.value || sending.value || !meaningful()) return
  autosave = window.setTimeout(() => saveDraft(true), 5000)
}, { deep: true })

onMounted(async () => {
  const [prefs, known] = await Promise.all([
    api('/api/preferences'),
    api('/api/contacts'),
    loadFolders(),
    loadList(true),
  ])
  signature.value = prefs.signature || ''
  contacts.value = known.items || []
  timer = window.setInterval(async () => {
    await loadFolders()
    if (!composing.value && offset.value === 0) await loadList(true)
  }, 20000)
})

onUnmounted(() => {
  window.clearInterval(timer)
  window.clearTimeout(autosave)
})
</script>

<template>
  <div class="shell" :class="{ 'nav-open': navOpen, 'show-list': showList, 'show-read': !showList }">
    <aside class="side">
      <div class="brand">
        <div class="logo">M</div>
        <div>
          <strong>Mailshow</strong>
          <span>邮箱</span>
        </div>
      </div>
      <button class="compose-btn" type="button" @click="startCompose">写邮件</button>
      <button
        v-for="item in folders"
        :key="item.id"
        class="folder"
        :class="{ active: folder === item.id }"
        type="button"
        @click="folder = item.id"
      >
        <span>{{ folderNames[item.id] || item.id }}</span>
        <span v-if="item.unread" class="badge">{{ item.unread }}</span>
      </button>
      <div class="side-foot">
        <div class="who">{{ session.user?.display_name || session.user?.email }}</div>
        <RouterLink to="/settings">邮箱设置</RouterLink>
        <RouterLink v-if="session.user?.is_admin" to="/admin">管理控制台</RouterLink>
        <button type="button" @click="signOut">退出</button>
      </div>
    </aside>

    <section class="list">
      <div class="toolbar">
        <div class="spread">
          <h2>{{ folderNames[folder] }}</h2>
          <div class="row">
            <button class="btn-ghost menu-btn" type="button" @click="navOpen = !navOpen">菜单</button>
            <button v-if="selected.length" class="btn-ghost" type="button" @click="bulk('read')">标为已读</button>
            <button v-if="selected.length" class="btn-ghost" type="button" @click="bulk('unread')">标为未读</button>
            <button v-if="selected.length && folder !== 'spam'" class="btn-ghost" type="button" @click="bulk('move', 'spam')">标为垃圾</button>
            <button v-if="selected.length && folder === 'spam'" class="btn-ghost" type="button" @click="bulk('move', 'inbox')">不是垃圾</button>
            <button v-if="selected.length" class="btn-danger" type="button" @click="bulk('delete')">删除所选</button>
            <button v-if="!selected.length && (folder === 'inbox' || folder === 'spam')" class="btn-ghost" type="button" @click="markAll">全部已读</button>
            <button v-if="folder === 'trash'" class="btn-ghost" type="button" @click="emptyTrash">清空</button>
          </div>
        </div>
        <form class="search" @submit.prevent="loadList(true)">
          <input v-model="query" placeholder="搜索发件人、收件人或主题" />
          <button class="btn-ghost" type="submit">搜索</button>
        </form>
        <p v-if="notice" class="ok">{{ notice }}</p>
      </div>
      <div class="messages">
        <p v-if="!items.length" class="empty">这个文件夹还是空的。外部来信会在 MX 指向这台服务器后出现在收件箱。</p>
        <div
          v-for="item in items"
          :key="item.id"
          class="mail"
          :class="{ unread: !item.is_read, active: detail?.id === item.id }"
          role="button"
          tabindex="0"
          @click="openItem(item)"
          @keydown.enter.prevent="openItem(item)"
        >
          <input class="pick" type="checkbox" :checked="selected.includes(item.id)" @click.stop="toggleSelect(item.id)" />
          <span class="avatar">{{ (peer(item) || '?').slice(0, 1).toUpperCase() }}</span>
          <div class="mail-main">
            <span class="meta">{{ fmtTime(item.created_at) }}</span>
            <button class="star" type="button" @click.stop="starItem(item)">{{ item.is_starred ? '★' : '☆' }}</button>
            <span class="peer">{{ peer(item) }}</span>
            <span class="subject">{{ item.subject || '（无主题）' }}<span v-if="item.attachments?.length"> · 附件</span></span>
            <span class="snippet">{{ item.snippet }}</span>
          </div>
        </div>
        <div v-if="hasMore" style="padding: 12px 16px">
          <button class="btn-ghost" type="button" @click="more">继续加载</button>
        </div>
      </div>
    </section>

    <section class="reader">
      <div v-if="!detail" class="empty">选一封信，或从左边写一封新的。</div>
      <template v-else>
        <div class="reader-head">
          <div class="spread">
            <button class="btn-ghost back-btn" type="button" @click="showList = true; detail = null">返回</button>
            <div class="actions">
              <button class="btn-ghost" type="button" @click="reply">回复</button>
              <button class="btn-ghost" type="button" @click="replyAll">回复全部</button>
              <button class="btn-ghost" type="button" @click="forward">转发</button>
              <button class="btn-ghost" type="button" @click="toggleStar">{{ detail.is_starred ? '取消星标' : '加星标' }}</button>
              <button class="btn-ghost" type="button" @click="markUnread">标为未读</button>
              <button v-if="detail.folder === 'spam'" class="btn-ghost" type="button" @click="moveTo('inbox')">不是垃圾</button>
              <button v-else-if="detail.folder === 'trash'" class="btn-ghost" type="button" @click="moveTo('inbox')">恢复</button>
              <button v-else class="btn-ghost" type="button" @click="moveTo('spam')">标为垃圾</button>
              <button v-if="detail.from_addr" class="btn-ghost" type="button" @click="blockSender">拒收</button>
              <button class="btn-danger" type="button" @click="removeCurrent">{{ detail.folder === 'trash' ? '彻底删除' : '删除' }}</button>
            </div>
          </div>
        </div>
        <div class="reader-body">
          <h2 class="letter-title">{{ detail.subject || '（无主题）' }}</h2>
          <p>
            <strong>{{ detail.from_name || detail.from_addr }}</strong>
            <span class="muted"> {{ detail.from_addr }}</span>
          </p>
          <p class="muted">发给 {{ detail.to_addrs || '（无）' }} · {{ fmtFull(detail.created_at) }} · {{ fmtSize(detail.size) }}</p>
          <p v-if="detail.auth_summary" class="auth" :class="{ bad: detail.auth_summary.includes('未通过') }">{{ detail.auth_summary }}</p>
          <p v-if="detail.cc_addrs" class="muted">抄送 {{ detail.cc_addrs }}</p>
          <p v-if="detail.bcc_addrs" class="muted">密送 {{ detail.bcc_addrs }}</p>
          <div v-if="detail.attachments?.length" class="attachments">
            <button
              v-for="file in detail.attachments"
              :key="file.index"
              class="chip"
              type="button"
              @click="downloadFile('/api/messages/' + detail.id + '/attachments/' + file.index, file.filename)"
            >
              {{ file.filename }} · {{ fmtSize(file.size) }}
            </button>
            <button class="chip" type="button" @click="downloadFile('/api/messages/' + detail.id + '/raw', 'message.eml')">下载原文</button>
          </div>
          <button v-else class="chip" type="button" @click="downloadFile('/api/messages/' + detail.id + '/raw', 'message.eml')">下载原文</button>
          <p v-if="detail.truncated" class="muted">正文较长，页面只保留前面一部分，完整内容在原文里。</p>
          <iframe v-if="detail.body_html" class="html-frame" sandbox="allow-popups allow-popups-to-escape-sandbox" :srcdoc="frameDoc"></iframe>
          <pre v-else class="plain">{{ detail.body_text }}</pre>
        </div>
      </template>
    </section>

    <div v-if="composing" class="overlay" @click.self="closeCompose">
      <form class="composer" @submit.prevent="sendMail" @dragover.prevent @drop.prevent="dropFiles">
        <div class="spread">
          <h3>{{ composeTitle }}</h3>
          <button class="btn-ghost" type="button" @click="closeCompose">关闭</button>
        </div>
        <p class="muted">发件人 {{ session.user?.email }}</p>
        <label>收件人</label>
        <input v-model="draft.to" placeholder="you@example.com，多个地址用逗号分开" required />
        <div v-if="suggestions.length" class="suggest">
          <button v-for="item in suggestions" :key="item.email" type="button" @mousedown.prevent="pickContact(item)">
            {{ item.name ? item.name + ' · ' : '' }}{{ item.email }}
          </button>
        </div>
        <button class="btn-ghost" type="button" style="margin-top: 8px" @click="showCopy = !showCopy">{{ showCopy ? '隐藏抄送' : '抄送 / 密送' }}</button>
        <template v-if="showCopy">
          <label>抄送</label>
          <input v-model="draft.cc" />
          <label>密送</label>
          <input v-model="draft.bcc" />
        </template>
        <label>主题</label>
        <input v-model="draft.subject" />
        <label>正文</label>
        <textarea v-model="draft.text" />
        <label>附件</label>
        <input type="file" multiple @change="addFiles" />
        <div v-if="draft.files.length" class="file-list">
          <span v-for="(file, index) in draft.files" :key="file.filename + index" class="chip">
            {{ file.filename }} · {{ fmtSize(file.size) }}
            <button type="button" @click="removeFile(index)">去掉</button>
          </span>
        </div>
        <p class="error">{{ error }}</p>
        <div class="row">
          <button class="btn" type="submit" :disabled="sending">{{ sending ? '正在发送…' : '发送' }}</button>
          <button class="btn-ghost" type="button" @click="saveDraft">存草稿</button>
        </div>
      </form>
    </div>
  </div>
</template>
