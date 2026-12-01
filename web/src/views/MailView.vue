<script setup>
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { onBeforeRouteLeave, onBeforeRouteUpdate, RouterLink, useRouter } from 'vue-router'
import { api as accountApi, mailboxClient } from '../api'
import { useComposer } from '../composer'
import { fmtFull, fmtSize, fmtTime, replyHeaders, replySender, splitAddresses } from '../format'
import { logout, session } from '../session'

const router = useRouter()
const props = defineProps({ mailbox: { type: Object, required: true }, mailboxes: { type: Array, required: true } })
const emit = defineEmits(['refresh-access'])
const controller = new AbortController()
const { request: api, download: downloadFile } = mailboxClient(props.mailbox.id, controller.signal)
const senders = ref([])
const mailError = ref('')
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
const appliedQuery = ref('')
const hasMore = ref(false)
const offset = ref(0)
const detail = ref(null)
const notice = ref('')
const navOpen = ref(false)
const showList = ref(true)
const composeTitle = ref('新邮件')
const showCopy = ref(false)
const composer = useComposer(writeMail, signatureBlock, address => senders.value.includes(address))
const { draft, composing, action, status, error, filesReady } = composer
const selected = ref([])
const contacts = ref([])
const signature = ref('')
let timer = 0
let openRequest = 0
let listRequest = 0
let sendersRequest = 0
const loadingList = ref(false)
const senderAvailable = computed(() => senders.value.includes(draft.value?.from_addr))

function report(err) {
  if (controller.signal.aborted) return
  mailError.value = err.message
  if (err.status === 403) emit('refresh-access')
}

function run(operation, ...args) {
  return operation(...args).catch(report)
}

async function loadSenders() {
  const current = ++sendersRequest
  const data = await api('/api/senders')
  if (current === sendersRequest) senders.value = data.items
}

async function writeMail(path, options) {
  try {
    return await api(path, options)
  } catch (err) {
    if (err.status === 403) {
      emit('refresh-access')
      await run(loadSenders)
    }
    throw err
  }
}

function switchMailbox(event) {
  const id = event.target.value
  event.target.value = String(props.mailbox.id)
  router.push({ path: '/mail', query: { mailbox: id } })
}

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

async function loadFolders() {
  const data = await api('/api/folders')
  folders.value = data.folders || []
}

async function loadList(reset = true) {
  if (!reset && loadingList.value) return
  const current = ++listRequest
  loadingList.value = true
  if (reset) offset.value = 0
  const params = new URLSearchParams()
  if (folder.value === 'starred') params.set('starred', '1')
  else params.set('folder', folder.value)
  if (appliedQuery.value) params.set('q', appliedQuery.value)
  const nextOffset = reset ? 0 : items.value.length
  params.set('offset', String(nextOffset))
  try {
    const data = await api('/api/messages?' + params.toString())
    if (current !== listRequest) return
    offset.value = nextOffset
    items.value = reset ? data.items : items.value.concat(data.items)
    hasMore.value = data.has_more
    if (reset && selected.value.length) {
      const visible = new Set(items.value.map(item => item.id))
      selected.value = selected.value.filter(id => visible.has(id))
    }
  } catch (err) {
    if (current === listRequest) throw err
  } finally {
    if (current === listRequest) loadingList.value = false
  }
}

function resetList() {
  openRequest++
  items.value = []
  selected.value = []
  hasMore.value = false
  detail.value = null
  showList.value = true
  return loadList(true)
}

function search() {
  appliedQuery.value = query.value.trim()
  return resetList()
}

async function openItem(item) {
  if (composing.value) return
  const request = ++openRequest
  const data = await api('/api/messages/' + item.id)
  if (request !== openRequest) return
  if (data.folder === 'drafts') {
    beginCompose('草稿', {
      from_addr: data.from_addr || props.mailbox.email,
      to: data.to_addrs || '',
      cc: data.cc_addrs || '',
      bcc: data.bcc_addrs || '',
      subject: data.subject || '',
      text: data.body_text || '',
      in_reply_to: data.in_reply_to || '',
      references: data.references || '',
      files: (data.files || []).map((file) => ({
        filename: file.filename,
        content_type: file.content_type,
        data: file.data,
        state: 'ready',
        size: Math.floor(((file.data || '').length * 3) / 4),
      })),
    }, Boolean(data.cc_addrs || data.bcc_addrs), data.id)
    return
  }
  detail.value = data
  showList.value = false
  const found = items.value.find((row) => row.id === item.id)
  if (found) found.is_read = true
  await loadFolders()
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

function peer(item) {
  if (folder.value === 'sent' || folder.value === 'drafts') return item.to_addrs || '（无收件人）'
  return item.from_name || item.from_addr || '（未知发件人）'
}

function beginCompose(title, initial, copy = false, id = 0) {
  if (!composer.open({ from_addr: props.mailbox.email, ...initial }, id)) return
  openRequest++
  showCopy.value = copy
  composeTitle.value = title
}

function startCompose() {
  beginCompose('新邮件', { text: withSignature('') })
}

function reply() {
  if (!detail.value) return
  const subject = detail.value.subject || ''
  beginCompose('回复', {
    from_addr: replySender(props.mailbox.email, senders.value, detail.value),
    to: detail.value.from_addr || '',
    subject: subject.startsWith('Re:') ? subject : 'Re: ' + subject,
    text: withSignature('\n\n-------- 原文 --------\n' + (detail.value.body_text || '')),
    ...replyHeaders(detail.value),
  })
}

function replyAll() {
  if (!detail.value) return
  const ownAddresses = new Set(senders.value.map(address => address.toLowerCase()))
  const from = detail.value.from_addr || ''
  const others = [...splitAddresses(detail.value.to_addrs), ...splitAddresses(detail.value.cc_addrs)].filter((addr) => {
    const lower = addr.toLowerCase()
    return lower && !ownAddresses.has(lower) && lower !== from.toLowerCase()
  })
  const subject = detail.value.subject || ''
  beginCompose('回复全部', {
    from_addr: replySender(props.mailbox.email, senders.value, detail.value),
    to: from,
    cc: others.join(', '),
    subject: subject.startsWith('Re:') ? subject : 'Re: ' + subject,
    text: withSignature('\n\n-------- 原文 --------\n' + (detail.value.body_text || '')),
    ...replyHeaders(detail.value),
  }, others.length > 0)
}

function forward() {
  if (!detail.value) return
  const subject = detail.value.subject || ''
  beginCompose('转发', {
    subject: subject.startsWith('Fwd:') ? subject : 'Fwd: ' + subject,
    text: withSignature('\n\n-------- 转发 --------\n' + (detail.value.body_text || '')),
  })
}

function addFiles(event) {
  composer.addFiles(event.target.files || [])
  event.target.value = ''
}

function dropFiles(event) {
  composer.addFiles(event.dataTransfer?.files || [])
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
  const ids = [...selected.value]
  await api('/api/messages/bulk', {
    method: 'POST',
    body: { ids, action, folder: target || '' },
  })
  if (detail.value && ids.includes(detail.value.id)) {
    detail.value = null
    showList.value = true
  }
  selected.value = selected.value.filter(id => !ids.includes(id))
  await Promise.all([loadFolders(), loadList(true)])
}

async function sendMail() {
  if (!await composer.finish('send')) return
  notice.value = '邮件已交给发送队列'
  if (folder.value === 'sent') await loadList(true)
  else folder.value = 'sent'
  await loadFolders()
}

async function closeCompose() {
  if (await composer.finish('close') && folder.value === 'drafts') await loadList(true)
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
  if (props.mailbox.id !== session.user?.id || !detail.value?.from_addr) return
  const { id, from_addr } = detail.value
  if (!window.confirm('以后来自 ' + from_addr + ' 的信会进入垃圾邮件。')) return
  await accountApi('/api/blocks', { method: 'POST', body: { address: from_addr }, signal: controller.signal })
  await api('/api/messages/' + id + '/move', { method: 'POST', body: { folder: 'spam' } })
  if (detail.value?.id === id) {
    detail.value = null
    showList.value = true
  }
  await Promise.all([loadFolders(), loadList(true)])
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

async function signOut() {
  if (composing.value && !await composer.finish('close')) return
  logout()
  router.push('/login')
}

watch(folder, () => {
  navOpen.value = false
  run(resetList)
})

onBeforeRouteLeave(() => composing.value ? composer.finish('close') : true)
onBeforeRouteUpdate((to, from) => {
  if (to.query.mailbox !== from.query.mailbox && composing.value) return composer.finish('close')
})

async function initialize() {
  mailError.value = ''
  await Promise.all([
    api('/api/preferences').then(prefs => { signature.value = prefs.signature || '' }),
    api('/api/contacts').then(known => { contacts.value = known.items || [] }),
    loadSenders(), loadFolders(), loadList(true),
  ])
}

function refreshSenders() {
  run(loadSenders)
}

onMounted(() => {
  run(initialize)
  window.addEventListener('focus', refreshSenders)
  timer = window.setInterval(() => {
    run(loadFolders)
    if (!composing.value && !loadingList.value && offset.value === 0) run(loadList, true)
  }, 20000)
})

onUnmounted(() => {
  openRequest++
  controller.abort()
  window.removeEventListener('focus', refreshSenders)
  window.clearInterval(timer)
  composer.reset()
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
      <div class="mailbox-picker">
        <label for="current-mailbox">当前邮箱</label>
        <select id="current-mailbox" :value="mailbox.id" @change="switchMailbox">
          <option v-for="box in mailboxes" :key="box.id" :value="box.id">{{ box.email }}</option>
        </select>
      </div>
      <button class="compose-btn" type="button" :disabled="!senders.length" @click="startCompose">写邮件</button>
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
        <div class="who">登录账号 {{ session.user?.email }}</div>
        <RouterLink to="/settings">账号设置</RouterLink>
        <RouterLink v-if="session.user?.is_admin" to="/admin">管理控制台</RouterLink>
        <button type="button" @click="run(signOut)">退出</button>
      </div>
    </aside>

    <section class="list">
      <div class="toolbar">
        <div class="spread">
          <h2>{{ folderNames[folder] }}</h2>
          <div class="row">
            <button class="btn-ghost menu-btn" type="button" @click="navOpen = !navOpen">菜单</button>
            <button v-if="selected.length" class="btn-ghost" type="button" @click="run(bulk, 'read')">标为已读</button>
            <button v-if="selected.length" class="btn-ghost" type="button" @click="run(bulk, 'unread')">标为未读</button>
            <button v-if="selected.length && folder !== 'spam'" class="btn-ghost" type="button" @click="run(bulk, 'move', 'spam')">标为垃圾</button>
            <button v-if="selected.length && folder === 'spam'" class="btn-ghost" type="button" @click="run(bulk, 'move', 'inbox')">不是垃圾</button>
            <button v-if="selected.length" class="btn-danger" type="button" @click="run(bulk, 'delete')">删除所选</button>
            <button v-if="!selected.length && (folder === 'inbox' || folder === 'spam')" class="btn-ghost" type="button" @click="run(markAll)">全部已读</button>
            <button v-if="folder === 'trash'" class="btn-ghost" type="button" @click="run(emptyTrash)">清空</button>
          </div>
        </div>
        <form class="search" @submit.prevent="run(search)">
          <input v-model="query" placeholder="搜索发件人、收件人或主题" />
          <button class="btn-ghost" type="submit">搜索</button>
        </form>
        <p v-if="notice" class="ok">{{ notice }}</p>
        <div v-if="mailError" class="row" role="alert">
          <span class="error">{{ mailError }}</span>
          <button class="btn-ghost" type="button" @click="run(initialize)">重新加载</button>
        </div>
      </div>
      <div class="messages">
        <p v-if="!items.length" class="empty">{{ loadingList ? '正在加载邮件…' : appliedQuery ? '没有找到匹配的邮件。' : '这个文件夹还没有邮件。' }}</p>
        <div
          v-for="item in items"
          :key="item.id"
          class="mail"
          :class="{ unread: !item.is_read, active: detail?.id === item.id }"
          role="button"
          tabindex="0"
          @click="run(openItem, item)"
          @keydown.enter.prevent="run(openItem, item)"
        >
          <input class="pick" type="checkbox" :checked="selected.includes(item.id)" @click.stop="toggleSelect(item.id)" />
          <span class="avatar">{{ (peer(item) || '?').slice(0, 1).toUpperCase() }}</span>
          <div class="mail-main">
            <span class="meta">{{ fmtTime(item.created_at) }}</span>
            <button class="star" type="button" @click.stop="run(starItem, item)">{{ item.is_starred ? '★' : '☆' }}</button>
            <span class="peer">{{ peer(item) }}</span>
            <span class="subject">{{ item.subject || '（无主题）' }}<span v-if="item.attachments?.length"> · 附件</span></span>
            <span class="snippet">{{ item.snippet }}</span>
          </div>
        </div>
        <div v-if="hasMore" style="padding: 12px 16px">
          <button class="btn-ghost" type="button" :disabled="loadingList" @click="run(loadList, false)">继续加载</button>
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
              <button class="btn-ghost" type="button" :disabled="!senders.length" @click="reply">回复</button>
              <button class="btn-ghost" type="button" :disabled="!senders.length" @click="replyAll">回复全部</button>
              <button class="btn-ghost" type="button" :disabled="!senders.length" @click="forward">转发</button>
              <button class="btn-ghost" type="button" @click="run(toggleStar)">{{ detail.is_starred ? '取消星标' : '加星标' }}</button>
              <button class="btn-ghost" type="button" @click="run(markUnread)">标为未读</button>
              <button v-if="detail.folder === 'spam'" class="btn-ghost" type="button" @click="run(moveTo, 'inbox')">不是垃圾</button>
              <button v-else-if="detail.folder === 'trash'" class="btn-ghost" type="button" @click="run(moveTo, 'inbox')">恢复</button>
              <button v-else class="btn-ghost" type="button" @click="run(moveTo, 'spam')">标为垃圾</button>
              <button v-if="detail.from_addr && mailbox.id === session.user?.id" class="btn-ghost" type="button" @click="run(blockSender)">拒收</button>
              <button class="btn-danger" type="button" @click="run(removeCurrent)">{{ detail.folder === 'trash' ? '彻底删除' : '删除' }}</button>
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
              @click="run(downloadFile, '/api/messages/' + detail.id + '/attachments/' + file.index, file.filename)"
            >
              {{ file.filename }} · {{ fmtSize(file.size) }}
            </button>
            <button class="chip" type="button" @click="run(downloadFile, '/api/messages/' + detail.id + '/raw', 'message.eml')">下载原文</button>
          </div>
          <button v-else class="chip" type="button" @click="run(downloadFile, '/api/messages/' + detail.id + '/raw', 'message.eml')">下载原文</button>
          <p v-if="detail.truncated" class="muted">正文较长，页面只保留前面一部分，完整内容在原文里。</p>
          <iframe v-if="detail.body_html" class="html-frame" sandbox="allow-popups allow-popups-to-escape-sandbox" :srcdoc="frameDoc"></iframe>
          <pre v-else class="plain">{{ detail.body_text }}</pre>
        </div>
      </template>
    </section>

    <div v-if="composing" class="overlay" @click.self="run(closeCompose)">
      <form class="composer" @submit.prevent="run(sendMail)" @dragover.prevent @drop.prevent="dropFiles">
        <fieldset :disabled="Boolean(action)">
          <div class="spread">
            <h3>{{ composeTitle }}</h3>
            <button class="btn-ghost" type="button" :disabled="!filesReady" @click="run(closeCompose)">{{ action === 'close' ? '保存中…' : '关闭' }}</button>
          </div>
          <label for="compose-from">发件人</label>
          <select id="compose-from" v-model="draft.from_addr">
            <option v-if="!senderAvailable" :value="draft.from_addr" disabled>{{ draft.from_addr }}</option>
            <option v-for="sender in senders" :key="sender" :value="sender">{{ sender }}</option>
          </select>
          <p v-if="senders.length && !senderAvailable" class="error" role="alert">此前的发件地址已不可用，请重新选择。</p>
          <label for="compose-to">收件人</label>
          <input id="compose-to" v-model="draft.to" placeholder="you@example.com，多个地址用逗号分开"
            :required="!draft.cc.trim() && !draft.bcc.trim()" />
          <div v-if="suggestions.length" class="suggest">
            <button v-for="item in suggestions" :key="item.email" type="button" @mousedown.prevent="pickContact(item)">
              {{ item.name ? item.name + ' · ' : '' }}{{ item.email }}
            </button>
          </div>
          <button class="btn-ghost" type="button" style="margin-top: 8px" @click="showCopy = !showCopy">{{ showCopy ? '隐藏抄送' : '抄送 / 密送' }}</button>
          <template v-if="showCopy">
            <label for="compose-cc">抄送</label>
            <input id="compose-cc" v-model="draft.cc" />
            <label for="compose-bcc">密送</label>
            <input id="compose-bcc" v-model="draft.bcc" />
          </template>
          <label for="compose-subject">主题</label>
          <input id="compose-subject" v-model="draft.subject" />
          <label for="compose-text">正文</label>
          <textarea id="compose-text" v-model="draft.text" />
          <label for="compose-files">附件</label>
          <input id="compose-files" type="file" multiple @change="addFiles" />
          <div v-if="draft.files.length" class="file-list">
            <span v-for="(file, index) in draft.files" :key="file.filename + index" class="chip">
              {{ file.filename }} · {{ fmtSize(file.size) }}
              <span v-if="file.state === 'reading'"> · 读取中…</span>
              <span v-else-if="file.state === 'failed'"> · 读取失败，请移除后重选</span>
              <span v-else-if="file.state === 'empty'"> · 文件为空，请移除</span>
              <button type="button" @click="draft.files.splice(index, 1)">去掉</button>
            </span>
          </div>
          <p v-if="error" class="error" role="alert">{{ error }}</p>
          <p v-else-if="status" class="ok" role="status">{{ status }}</p>
          <div class="row">
            <button class="btn" type="submit" :disabled="!filesReady || !senderAvailable">{{ action === 'send' ? '正在发送…' : '发送' }}</button>
            <button class="btn-ghost" type="button" :disabled="!filesReady || !senderAvailable" @click="composer.save()">存草稿</button>
          </div>
        </fieldset>
      </form>
    </div>
  </div>
</template>
