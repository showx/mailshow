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
const sending = ref(false)
const showCopy = ref(false)
const draft = ref(emptyDraft())
let timer = 0

const frameDoc = computed(() => {
  const html = detail.value?.body_html || ''
  return `<!doctype html><html><head><meta charset="utf-8"><base target="_blank"><style>body{margin:0;font-family:"Segoe UI","PingFang SC","Microsoft YaHei",sans-serif;color:#241c16;line-height:1.7;font-size:15px}img{max-width:100%}a{color:#a33b32}</style></head><body>${html}</body></html>`
})

function emptyDraft() {
  return { to: '', cc: '', bcc: '', subject: '', text: '', in_reply_to: '', references: '', draft_id: 0 }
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
    }
    showCopy.value = Boolean(data.cc_addrs || data.bcc_addrs)
    composing.value = true
    return
  }
  detail.value = data
  showList.value = false
  const found = items.value.find((row) => row.id === item.id)
  if (found) found.is_read = true
  loadFolders()
}

function peer(item) {
  if (folder.value === 'sent' || folder.value === 'drafts') return item.to_addrs || '（无收件人）'
  return item.from_name || item.from_addr || '（未知发件人）'
}

function startCompose() {
  draft.value = emptyDraft()
  showCopy.value = false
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
    text: '\n\n-------- 原文 --------\n' + (detail.value.body_text || ''),
    in_reply_to: detail.value.message_id || '',
    references: detail.value.message_id || '',
    draft_id: 0,
  }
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
    text: '\n\n-------- 转发 --------\n' + (detail.value.body_text || ''),
    in_reply_to: '',
    references: '',
    draft_id: 0,
  }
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
  }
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

async function saveDraft() {
  error.value = ''
  try {
    const body = payload()
    if (draft.value.draft_id) {
      await api('/api/drafts/' + draft.value.draft_id, { method: 'PUT', body })
    } else {
      const saved = await api('/api/drafts', { method: 'POST', body })
      draft.value.draft_id = saved.id
    }
    notice.value = '草稿已保存'
    await loadFolders()
  } catch (err) {
    error.value = err.message
  }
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
  showList.value = true
  navOpen.value = false
  loadList(true)
})

onMounted(async () => {
  await Promise.all([loadFolders(), loadList(true)])
  timer = window.setInterval(async () => {
    await loadFolders()
    if (!composing.value && offset.value === 0) await loadList(true)
  }, 20000)
})

onUnmounted(() => window.clearInterval(timer))
</script>

<template>
  <div class="shell" :class="{ 'nav-open': navOpen, 'show-list': showList, 'show-read': !showList }">
    <aside class="side">
      <div class="brand">
        <div class="mark">邮</div>
        <div>
          <strong>Mailshow</strong>
          <span>域名邮局</span>
        </div>
      </div>
      <button class="compose-btn" type="button" @click="startCompose">写一封信</button>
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
        <RouterLink v-if="session.user?.is_admin" to="/admin">域名与账号</RouterLink>
        <button type="button" @click="signOut">退出</button>
      </div>
    </aside>

    <section class="list">
      <div class="toolbar">
        <div class="spread">
          <h2>{{ folderNames[folder] }}</h2>
          <div class="row">
            <button class="btn-ghost menu-btn" type="button" @click="navOpen = !navOpen">菜单</button>
            <button v-if="folder === 'inbox' || folder === 'spam'" class="btn-ghost" type="button" @click="markAll">全部已读</button>
            <button v-if="folder === 'trash'" class="btn-ghost" type="button" @click="emptyTrash">清空</button>
          </div>
        </div>
        <form class="search" @submit.prevent="loadList(true)">
          <input v-model="query" placeholder="搜索发件人、收件人或主题" />
          <button class="btn" type="submit">搜索</button>
        </form>
        <p v-if="notice" class="ok">{{ notice }}</p>
      </div>
      <div class="messages">
        <p v-if="!items.length" class="empty">这个文件夹还是空的。外部来信会在 MX 指向这台服务器后出现在收件箱。</p>
        <button
          v-for="item in items"
          :key="item.id"
          class="mail"
          :class="{ unread: !item.is_read, active: detail?.id === item.id }"
          type="button"
          @click="openItem(item)"
        >
          <span class="meta">{{ fmtTime(item.created_at) }}</span>
          <span class="peer">{{ peer(item) }}</span>
          <span class="subject">{{ item.subject || '（无主题）' }}</span>
          <span class="snippet">{{ item.snippet }}</span>
        </button>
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
              <button class="btn-ghost" type="button" @click="forward">转发</button>
              <button class="btn-ghost" type="button" @click="toggleStar">{{ detail.is_starred ? '取消星标' : '加星标' }}</button>
              <button class="btn-ghost" type="button" @click="moveTo('spam')">标为垃圾</button>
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

    <div v-if="composing" class="overlay" @click.self="composing = false">
      <form class="composer" @submit.prevent="sendMail">
        <div class="spread">
          <h3>新邮件</h3>
          <button class="btn-ghost" type="button" @click="composing = false">关闭</button>
        </div>
        <label>收件人</label>
        <input v-model="draft.to" placeholder="you@example.com，多个地址用逗号分开" required />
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
        <p class="error">{{ error }}</p>
        <div class="row">
          <button class="btn" type="submit" :disabled="sending">{{ sending ? '正在发送…' : '发送' }}</button>
          <button class="btn-ghost" type="button" @click="saveDraft">存草稿</button>
        </div>
      </form>
    </div>
  </div>
</template>
